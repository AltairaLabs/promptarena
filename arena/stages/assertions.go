package stages

import (
	"context"
	"fmt"

	"github.com/AltairaLabs/promptarena/v2/arena/assertions"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// TurnEvalRunner is an interface for running assertions as evals during turn execution.
// EvalOrchestrator in the engine package implements this interface.
type TurnEvalRunner interface {
	RunAssertionsAsEvals(
		ctx context.Context,
		assertionConfigs []assertions.AssertionConfig,
		messages []types.Message,
		turnIndex int,
		sessionID string,
		trigger evals.EvalTrigger,
	) []evals.EvalResult
}

const roleAssistant = "assistant"

// Map keys used in the assertion-result summaries attached to message metadata.
const (
	assertKeyResults = "results"
	assertKeyPassed  = "passed"
	assertKeyTotal   = "total"
	assertKeyFailed  = "failed"
	assertKeyType    = "type"
	assertKeyMessage = "message"
	assertKeyDetails = "details"
	assertKeyConfig  = "config"
	assertKeyParams  = "params"
	assertKeySkipped = "skipped"

	assertKeyPassThreshold = "pass_threshold"

	// assertionsMetaKey is the message metadata a turn's results are kept under.
	assertionsMetaKey = "assertions"
)

// ArenaAssertionStage validates assertions after LLM responses.
type ArenaAssertionStage struct {
	stage.BaseStage
	assertionConfigs []assertions.AssertionConfig
	turnEvalRunner   TurnEvalRunner // Eval runner for assertion execution
	sessionID        string         // Session ID for eval context
}

// NewArenaAssertionStage creates a new assertion stage.
func NewArenaAssertionStage(
	assertionConfigs []assertions.AssertionConfig,
) *ArenaAssertionStage {
	return &ArenaAssertionStage{
		BaseStage:        stage.NewBaseStage("arena_assertions", stage.StageTypeTransform),
		assertionConfigs: assertionConfigs,
	}
}

// WithTurnEvalRunner sets the eval runner for assertion execution.
func (s *ArenaAssertionStage) WithTurnEvalRunner(runner TurnEvalRunner, sessionID string) *ArenaAssertionStage {
	s.turnEvalRunner = runner
	s.sessionID = sessionID
	return s
}

// Process validates assertions on the stream elements.
func (s *ArenaAssertionStage) Process(
	ctx context.Context,
	input <-chan stage.StreamElement,
	output chan<- stage.StreamElement,
) error {
	defer close(output)

	// A canceled turn still ends with the reply the model had started and its
	// error, emitted after the cancellation. They must reach the save stage
	// and the result, so this stage reads its input to the end and forwards
	// with a bounded wait rather than returning on ctx.Done.
	var fwd cancelForwarder

	// Skip if no assertions configured
	if len(s.assertionConfigs) == 0 {
		for elem := range input {
			fwd.forward(ctx, output, elem)
		}
		return ctx.Err()
	}

	// Collect all elements. Per-element metadata is typed (elem.Meta);
	// the when-evaluator's _metadata parameter is left nil and the
	// evaluator tolerates that.
	var elements []stage.StreamElement
	var metadata map[string]interface{}

	for elem := range input {
		elements = append(elements, elem)
	}

	// A turn that failed has no reply to judge — at most a fragment of one,
	// marked interrupted. Judging it would replace the turn's real error
	// with an assertion failure, so its elements pass through unjudged.
	if turnFailed(elements) {
		for i := range elements {
			fwd.forward(ctx, output, elements[i])
		}
		return ctx.Err()
	}

	// Build messages list from elements for assertion execution
	messages := s.extractMessagesFromElements(elements)

	// Find the last assistant element to attach assertion results
	lastAssistantElemIdx := s.findLastAssistantElementIndex(elements)

	// Run assertions - this will return results and any errors
	validationErrors := s.runAssertionsOnElements(ctx, elements, messages, metadata, lastAssistantElemIdx)

	// Forward all elements (now with assertions attached to assistant message)
	for i := range elements {
		fwd.forward(ctx, output, elements[i])
	}

	// Emit error element if validation failed (pipeline collects errors from elements)
	if len(validationErrors) > 0 {
		validationErr := fmt.Errorf("validation failed: %v", validationErrors)
		fwd.forward(ctx, output, stage.NewErrorElement(validationErr))
		return validationErr
	}

	return ctx.Err()
}

// turnFailed reports whether a turn's elements carry its failure: an error
// element, or a reply kept from a stream that died partway.
func turnFailed(elements []stage.StreamElement) bool {
	for i := range elements {
		if elements[i].Error != nil {
			return true
		}
		if m := elements[i].Message; m != nil && m.FinishReason == types.FinishReasonInterrupted {
			return true
		}
	}
	return false
}

// extractMessagesFromElements extracts messages from elements for assertion validation.
func (s *ArenaAssertionStage) extractMessagesFromElements(elements []stage.StreamElement) []types.Message {
	var messages []types.Message
	for i := range elements {
		if elements[i].Message != nil {
			messages = append(messages, *elements[i].Message)
		}
	}
	return messages
}

// findLastAssistantElementIndex finds the index of the last assistant message element.
func (s *ArenaAssertionStage) findLastAssistantElementIndex(elements []stage.StreamElement) int {
	for i := len(elements) - 1; i >= 0; i-- {
		if elements[i].Message != nil && elements[i].Message.Role == roleAssistant {
			return i
		}
	}
	return -1
}

// runAssertionsOnElements executes assertions and attaches results to the original element.
func (s *ArenaAssertionStage) runAssertionsOnElements(
	ctx context.Context,
	elements []stage.StreamElement,
	messages []types.Message,
	metadata map[string]interface{},
	lastAssistantElemIdx int,
) []error {
	if lastAssistantElemIdx < 0 {
		return nil
	}

	// Get pointer to the actual message in the element (not a copy)
	lastAssistantMsg := elements[lastAssistantElemIdx].Message

	// Prepare validation context
	turnMessages := s.extractTurnMessages(messages)

	// Execute all assertions
	_, errors := s.executeAssertions(ctx, lastAssistantMsg, turnMessages, messages, metadata)

	return errors
}

// extractTurnMessages extracts messages from the current turn (not from StateStore).
func (s *ArenaAssertionStage) extractTurnMessages(messages []types.Message) []types.Message {
	var turnMessages []types.Message
	for i := range messages {
		if messages[i].Source != "statestore" {
			turnMessages = append(turnMessages, messages[i])
		}
	}
	return turnMessages
}

// executeAssertions runs all configured assertions via TurnEvalRunner and returns results and errors.
func (s *ArenaAssertionStage) executeAssertions(
	ctx context.Context,
	lastAssistantMsg *types.Message,
	turnMessages []types.Message,
	allMessages []types.Message,
	metadata map[string]interface{},
) (map[string]interface{}, []error) {
	if s.turnEvalRunner == nil {
		return s.handleMissingEvalRunner(lastAssistantMsg)
	}

	// Pre-filter assertions by when-condition
	filteredConfigs, skippedResults := s.filterAssertionsByWhen(turnMessages, allMessages, metadata)

	// Run filtered assertions through eval runner
	evalResults := s.turnEvalRunner.RunAssertionsAsEvals(
		ctx, filteredConfigs, allMessages,
		len(allMessages)-1, s.sessionID,
		evals.TriggerEveryTurn,
	)

	// Convert eval results to map format for message metadata
	convResults := assertions.ConvertEvalResults(evalResults)
	results, validationErrors := buildAssertionResults(convResults, filteredConfigs, skippedResults)

	// Build summary map and attach to message metadata
	resultsMap := map[string]interface{}{
		assertKeyResults: results,
		assertKeyPassed:  len(validationErrors) == 0,
		assertKeyTotal:   len(results),
		assertKeyFailed:  len(validationErrors),
	}
	s.attachResultsToMessage(lastAssistantMsg, resultsMap)

	logger.Debug("Turn assertions evaluated via eval path",
		assertKeyTotal, len(results),
		"eval_results", len(evalResults),
		assertKeySkipped, len(skippedResults))

	return resultsMap, validationErrors
}

// handleMissingEvalRunner produces the result summary for the case where no
// TurnEvalRunner is wired. With no configured assertions this is a passing
// no-op; otherwise every assertion is marked failed and an error is returned.
func (s *ArenaAssertionStage) handleMissingEvalRunner(
	lastAssistantMsg *types.Message,
) (map[string]interface{}, []error) {
	if len(s.assertionConfigs) == 0 {
		return map[string]interface{}{
			assertKeyResults: []interface{}{},
			assertKeyPassed:  true,
			assertKeyTotal:   0,
			assertKeyFailed:  0,
		}, nil
	}
	logger.Warn("Assertions defined but eval runner not configured — marking all as failed",
		"assertion_count", len(s.assertionConfigs))
	failedResults := make([]interface{}, len(s.assertionConfigs))
	for i, ac := range s.assertionConfigs {
		failedResults[i] = map[string]interface{}{
			assertKeyType:    ac.Type,
			assertKeyPassed:  false,
			assertKeyMessage: ac.Message,
			assertKeyDetails: map[string]interface{}{"error": "eval runner not configured"},
		}
	}
	resultsMap := map[string]interface{}{
		assertKeyResults: failedResults,
		assertKeyPassed:  false,
		assertKeyTotal:   len(s.assertionConfigs),
		assertKeyFailed:  len(s.assertionConfigs),
	}
	s.attachResultsToMessage(lastAssistantMsg, resultsMap)
	return resultsMap, []error{fmt.Errorf("assertions defined but eval runner not configured")}
}

// filterAssertionsByWhen partitions the configured assertions into those that
// should run (returned as filteredConfigs) and those skipped by an unmet
// when-condition (returned as pre-built skippedResults entries).
func (s *ArenaAssertionStage) filterAssertionsByWhen(
	turnMessages, allMessages []types.Message,
	metadata map[string]interface{},
) ([]assertions.AssertionConfig, []interface{}) {
	var filteredConfigs []assertions.AssertionConfig
	var skippedResults []interface{}
	for _, ac := range s.assertionConfigs {
		if ac.When != nil {
			params := s.buildWhenParams(ac.Params, turnMessages, allMessages, metadata)
			if shouldRun, reason := assertions.NewWhenEvaluator(ac.When).ShouldRun(params); !shouldRun {
				skippedResults = append(skippedResults, map[string]interface{}{
					assertKeyType:    ac.Type,
					assertKeyPassed:  true,
					assertKeySkipped: true,
					assertKeyMessage: ac.Message,
					assertKeyDetails: map[string]interface{}{"skip_reason": reason},
					assertKeyConfig:  reportConfig(&ac),
				})
				continue
			}
		}
		filteredConfigs = append(filteredConfigs, ac)
	}
	return filteredConfigs, skippedResults
}

// buildAssertionResults converts eval results into report-friendly result maps
// (prepended with any skippedResults) and collects validation errors for
// failed assertions. The original assertion type/message override the
// pack_eval: prefixed eval type so reports label each turn assertion
// meaningfully; the handler explanation is kept under details.explanation.
func buildAssertionResults(
	convResults []assertions.ConversationValidationResult,
	filteredConfigs []assertions.AssertionConfig,
	skippedResults []interface{},
) ([]interface{}, []error) {
	results := make([]interface{}, 0, len(skippedResults)+len(convResults))
	results = append(results, skippedResults...)

	var validationErrors []error
	for i, cr := range convResults {
		var cfg *assertions.AssertionConfig
		if i < len(filteredConfigs) {
			cfg = &filteredConfigs[i]
		}
		resultMap, displayType := buildSingleAssertionResult(cr, cfg)
		results = append(results, resultMap)

		if !cr.Passed {
			validationErrors = append(validationErrors,
				fmt.Errorf("assertion %d (%s) failed: %s", i, displayType, cr.Message))
		}
	}
	return results, validationErrors
}

// buildSingleAssertionResult builds one report result map from a converted
// eval result and its originating assertion config (nil when the eval has no
// matching config). The original assertion type/message override the
// pack_eval: prefixed eval fields; the handler explanation is preserved under
// details.explanation. Returns the result map and the display type used for
// the failure error message.
func buildSingleAssertionResult(
	cr assertions.ConversationValidationResult,
	cfg *assertions.AssertionConfig,
) (map[string]interface{}, string) {
	displayType := cr.Type
	displayMessage := cr.Message
	details := cr.Details
	if cfg != nil {
		displayType = cfg.Type
		if cfg.Message != "" {
			if details == nil {
				details = map[string]interface{}{}
			}
			if cr.Message != "" {
				details["explanation"] = cr.Message
			}
			displayMessage = cfg.Message
		}
	}
	resultMap := map[string]interface{}{
		assertKeyType:    displayType,
		assertKeyPassed:  cr.Passed,
		assertKeyDetails: details,
		assertKeyMessage: displayMessage,
	}
	// Attach the original assertion config so reports can show what was tested
	if cfg != nil {
		resultMap[assertKeyConfig] = reportConfig(cfg)
	}
	return resultMap, displayType
}

// reportConfig is the assertion config attached to a turn result. It carries
// the configured message and pass_threshold when set, which trial aggregation
// reads back to name and judge the assertion across trials.
func reportConfig(cfg *assertions.AssertionConfig) map[string]interface{} {
	m := map[string]interface{}{
		assertKeyType:   cfg.Type,
		assertKeyParams: cfg.Params,
	}
	if cfg.Message != "" {
		m[assertKeyMessage] = cfg.Message
	}
	if cfg.PassThreshold != nil {
		m[assertKeyPassThreshold] = *cfg.PassThreshold
	}
	return m
}

// buildWhenParams builds parameters for when-condition evaluation.
func (s *ArenaAssertionStage) buildWhenParams(
	configParams map[string]interface{},
	turnMessages []types.Message,
	allMessages []types.Message,
	metadata map[string]interface{},
) map[string]interface{} {
	params := make(map[string]interface{})

	for k, v := range configParams {
		params[k] = v
	}

	params["_turn_messages"] = deepCloneMessages(turnMessages)
	params["_execution_context_messages"] = deepCloneMessages(allMessages)
	if metadata != nil {
		params["_metadata"] = shallowCopyMap(metadata)
	}

	if len(turnMessages) > 0 {
		for i := len(turnMessages) - 1; i >= 0; i-- {
			if turnMessages[i].Role == roleAssistant {
				params["_assistant_message"] = turnMessages[i]
				break
			}
		}
	}

	return params
}

// attachResultsToMessage attaches validation results to the message metadata.
func (s *ArenaAssertionStage) attachResultsToMessage(msg *types.Message, results map[string]interface{}) {
	// The message may be one the conversation already holds.
	meta := shallowCopyMap(msg.Meta)
	if meta == nil {
		meta = make(map[string]interface{})
	}
	earlier, _ := meta[assertionsMetaKey].(map[string]interface{})
	meta[assertionsMetaKey] = joinResults(earlier, results)
	msg.Meta = meta
}

// joinResults adds a turn's results to those an earlier turn left on the same
// message. That happens when a turn adds no message of its own: a composition
// that was waiting still waits for the same things.
func joinResults(earlier, results map[string]interface{}) map[string]interface{} {
	before, ok := earlier[assertKeyResults].([]interface{})
	if !ok {
		return results
	}
	now, _ := results[assertKeyResults].([]interface{})
	passedBefore, _ := earlier[assertKeyPassed].(bool)
	passed, _ := results[assertKeyPassed].(bool)
	failedBefore, _ := earlier[assertKeyFailed].(int)
	failed, _ := results[assertKeyFailed].(int)
	return map[string]interface{}{
		assertKeyResults: append(append([]interface{}{}, before...), now...),
		assertKeyPassed:  passedBefore && passed,
		assertKeyTotal:   len(before) + len(now),
		assertKeyFailed:  failedBefore + failed,
	}
}

// deepCloneMessages creates a deep copy of messages.
func deepCloneMessages(messages []types.Message) []types.Message {
	if messages == nil {
		return nil
	}

	cloned := make([]types.Message, len(messages))
	for i := range messages {
		msg := &messages[i]
		cloned[i] = types.Message{
			Role:         msg.Role,
			Content:      msg.Content,
			Timestamp:    msg.Timestamp,
			LatencyMs:    msg.LatencyMs,
			Source:       msg.Source,
			FinishReason: msg.FinishReason,
		}

		if len(msg.ToolCalls) > 0 {
			cloned[i].ToolCalls = make([]types.MessageToolCall, len(msg.ToolCalls))
			copy(cloned[i].ToolCalls, msg.ToolCalls)
		}

		if msg.ToolResult != nil {
			result := *msg.ToolResult
			cloned[i].ToolResult = &result
		}

		if msg.Meta != nil {
			cloned[i].Meta = make(map[string]interface{})
			for k, v := range msg.Meta {
				cloned[i].Meta[k] = v
			}
		}

		if msg.CostInfo != nil {
			costInfo := *msg.CostInfo
			cloned[i].CostInfo = &costInfo
		}

		if len(msg.Validations) > 0 {
			cloned[i].Validations = make([]types.ValidationResult, len(msg.Validations))
			copy(cloned[i].Validations, msg.Validations)
		}
	}

	return cloned
}

// shallowCopyMap creates a shallow copy of a map with interface values.
// Note: nested values are not deep-cloned; callers must ensure nested maps are not mutated.
func shallowCopyMap(src map[string]interface{}) map[string]interface{} {
	if src == nil {
		return nil
	}
	dst := make(map[string]interface{}, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}
