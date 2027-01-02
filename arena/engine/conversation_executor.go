package engine

// import block above

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	asrt "github.com/AltairaLabs/promptarena/v2/arena/assertions"
	"github.com/AltairaLabs/promptarena/v2/arena/selfplay"
	"github.com/AltairaLabs/promptarena/v2/arena/turnexecutors"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/hooks"
	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/safe"
	"github.com/AltairaLabs/PromptKit/runtime/v2/statestore"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

const (
	errUnsupportedRole = "unsupported role: %s"
	roleUser           = "user"
)

// DefaultConversationExecutor implements ConversationExecutor interface
type DefaultConversationExecutor struct {
	scriptedExecutor turnexecutors.TurnExecutor
	selfPlayExecutor turnexecutors.TurnExecutor
	externalExecutor turnexecutors.TurnExecutor
	selfPlayRegistry *selfplay.Registry
	promptRegistry   *prompt.Registry
	evalOrchestrator *EvalOrchestrator
	// searchJudge returns an objective search's judge; nil builds it from
	// spec.judges. It is a pointer so the struct stays comparable, as it was
	// in v2.4.0.
	searchJudge *searchJudgeFunc
}

// NewDefaultConversationExecutor creates a new conversation executor
func NewDefaultConversationExecutor(
	scriptedExecutor turnexecutors.TurnExecutor,
	selfPlayExecutor turnexecutors.TurnExecutor,
	selfPlayRegistry *selfplay.Registry,
	promptRegistry *prompt.Registry,
	evalOrchestrator *EvalOrchestrator,
) *DefaultConversationExecutor {
	return &DefaultConversationExecutor{
		scriptedExecutor: scriptedExecutor,
		selfPlayExecutor: selfPlayExecutor,
		selfPlayRegistry: selfPlayRegistry,
		promptRegistry:   promptRegistry,
		evalOrchestrator: evalOrchestrator,
	}
}

// ExecuteConversation runs a complete conversation based on scenario using the new Turn model
func (ce *DefaultConversationExecutor) ExecuteConversation(ctx context.Context, req ConversationRequest) *ConversationResult {
	if req.Scenario == nil {
		return &ConversationResult{
			Error:  fmt.Sprintf("scenario is nil for conversation %s", req.ConversationID),
			Failed: true,
		}
	}

	// Enrich context with scenario and session information for structured logging
	ctx = logger.WithLoggingContext(ctx, &logger.LoggingFields{
		Scenario:  req.Scenario.ID,
		SessionID: req.ConversationID,
		Stage:     "execution",
	})

	var emitter *events.Emitter
	if req.EventBus != nil {
		emitter = events.NewEmitter(req.EventBus, req.RunID, req.RunID, req.ConversationID)
	}
	if req.objectives == nil {
		req.objectives = &objectiveRecorder{}
	}
	if req.fidelity == nil {
		req.fidelity = &fidelityRecorder{}
	}
	if req.personaState == nil {
		req.personaState = &personaStateRecorder{}
	}
	if req.contextBuilder == nil {
		req.contextBuilder = turnexecutors.NewConversationContextBuilder()
	}
	req.clock = newRunClock(req.Config, req.Scenario)
	req.heldCalls = turnexecutors.NewHeldCalls()
	req.teamBoard = turnexecutors.NewSeededBoard(req.Scenario.SeedPosts)
	if err := ce.objectiveRoleError(req.Scenario); err != nil {
		return &ConversationResult{Error: err.Error(), Failed: true}
	}

	// Check if scenario uses streaming - if so, use streaming path
	if req.Scenario.Streaming {
		// Any turn uses streaming, use streaming executor
		return ce.executeWithStreaming(ctx, &req, emitter)
	}

	// Use non-streaming execution
	return ce.executeWithoutStreaming(ctx, &req, emitter)
}

// executeWithoutStreaming runs conversation without streaming (original implementation)
func (ce *DefaultConversationExecutor) executeWithoutStreaming(
	ctx context.Context,
	req *ConversationRequest,
	emitter *events.Emitter,
) *ConversationResult {
	// Execute each turn in the scenario
	for turnIdx, scenarioTurn := range req.Scenario.Turns {
		if result := ce.runNonStreamingTurn(ctx, req, emitter, turnIdx, scenarioTurn); result != nil {
			return result
		}
	}

	// Load final conversation state from StateStore
	return ce.finish(ctx, req)
}

// runNonStreamingTurn executes a single non-streaming turn and its surrounding
// bookkeeping (workflow-state stamping, post-turn hook, session update events).
// It returns a non-nil ConversationResult only when the turn failed and the
// caller should stop the conversation early; nil means continue to the next turn.
func (ce *DefaultConversationExecutor) runNonStreamingTurn(
	ctx context.Context,
	req *ConversationRequest,
	emitter *events.Emitter,
	turnIdx int,
	scenarioTurn arenaconfig.TurnDefinition,
) *ConversationResult {
	// Enrich context with turn information
	turnCtx := logger.WithTurnID(ctx, fmt.Sprintf("turn-%d", turnIdx))
	if req.ContextEnricher != nil {
		turnCtx = req.ContextEnricher(turnCtx)
	}

	ce.notifyTurnStarted(emitter, turnIdx, scenarioTurn.Role, req.Scenario.ID)
	ce.debugOnUserTurnAssertions(scenarioTurn, turnIdx)

	// Issue #1374: capture the live workflow state at TURN START (the state
	// whose prompt drives this turn) and the current assistant-message count,
	// so after the turn succeeds we can stamp current_workflow_state onto the
	// new assistant message — and only when one was actually produced.
	var turnStartState map[string]interface{}
	var preAssistantCount int
	if req.CurrentWorkflowState != nil && req.StampWorkflowState != nil {
		turnStartState = req.CurrentWorkflowState()
		preAssistantCount = ce.countAssistantMessages(ctx, req)
	}

	err := settleTurn(ctx, req, &scenarioTurn, ce.executeNonStreamingTurn(turnCtx, req, turnIdx, scenarioTurn))

	if err != nil {
		logger.Error("Turn execution failed",
			"turn", turnIdx,
			"role", scenarioTurn.Role,
			"error", err)
		ce.notifyTurnCompleted(emitter, turnIdx, scenarioTurn.Role, req.Scenario.ID, err)
		req.objectives.recordUnreached(req.Scenario)

		// Load messages from StateStore (they were saved before validation failed)
		result := ce.buildResultFromStateStore(ctx, req)
		result.Failed = true
		result.Error = err.Error()
		result.StopReason, result.StopLimit = stopFor(err)
		return result
	}

	// Commit deferred workflow transitions after the pipeline completes
	if req.PostTurnHook != nil {
		if hookErr := req.PostTurnHook(); hookErr != nil {
			if errors.Is(hookErr, limits.ErrBudgetExhausted) {
				return ce.failAtBudget(ctx, req, emitter, turnIdx, scenarioTurn, hookErr)
			}
			logger.Error("Post-turn hook failed", "turn", turnIdx, "error", hookErr)
		}
	}

	// Issue #1374: stamp the turn-start workflow state onto the assistant
	// message this turn produced. Order vs PostTurnHook is irrelevant —
	// turnStartState was captured before the turn ran. Skip plain user turns
	// that produced no new assistant message. Side-effect-only.
	if req.StampWorkflowState != nil && ce.countAssistantMessages(ctx, req) > preAssistantCount {
		req.StampWorkflowState(turnStartState)
	}

	ce.notifyTurnCompleted(emitter, turnIdx, scenarioTurn.Role, req.Scenario.ID, nil)
	logger.Debug("Turn completed",
		"turn", turnIdx,
		"role", scenarioTurn.Role)

	// Fire SessionHook.OnSessionUpdate for each completed turn.
	// Reads messages from the state store so the event carries the
	// current transcript, not just the turn's input.
	ce.fireSessionUpdate(turnCtx, req, turnIdx)
	return nil
}

// countAssistantMessages returns the number of assistant messages currently
// persisted for the conversation. Used by the issue #1374 stamp guard to detect
// whether a turn actually produced a new assistant message. Returns 0 on any
// load error (the guard then simply skips stamping).
func (ce *DefaultConversationExecutor) countAssistantMessages(ctx context.Context, req *ConversationRequest) int {
	messages, err := ce.loadMessagesFromStateStore(ctx, req)
	if err != nil {
		return 0
	}
	count := 0
	for i := range messages {
		if messages[i].Role == roleAssistant {
			count++
		}
	}
	return count
}

// failAtBudget ends the run at a workflow limit a post-turn commit hit. The
// result is the failure a turn error would give, so it reports stop_reason
// budget_exhausted and the limit.
func (ce *DefaultConversationExecutor) failAtBudget(
	ctx context.Context, req *ConversationRequest, emitter *events.Emitter, turnIdx int,
	scenarioTurn arenaconfig.TurnDefinition, err error,
) *ConversationResult {
	logger.Error("Turn ended at workflow limit", "turn", turnIdx, "role", scenarioTurn.Role, "error", err)
	ce.notifyTurnCompleted(emitter, turnIdx, scenarioTurn.Role, req.Scenario.ID, err)
	req.objectives.recordUnreached(req.Scenario)
	result := ce.buildResultFromStateStore(ctx, req)
	result.Failed = true
	result.Error = err.Error()
	result.StopReason, result.StopLimit = stopFor(err)
	return result
}

// executeNonStreamingTurn executes a single turn without streaming
func (ce *DefaultConversationExecutor) executeNonStreamingTurn(
	ctx context.Context,
	req *ConversationRequest,
	turnIdx int,
	scenarioTurn arenaconfig.TurnDefinition,
) error {
	if err := applyClientState(ctx, req, &scenarioTurn); err != nil {
		return err
	}
	if scenarioTurn.Role == arenaconfig.RoleExternal {
		return ce.executeExternalTurn(ctx, req, turnIdx, &scenarioTurn)
	}
	turnReq := ce.buildTurnRequest(*req, scenarioTurn)

	if ce.isSelfPlayRole(scenarioTurn.Role) {
		return ce.executeNonStreamingSelfPlayTurn(ctx, req, turnIdx, turnReq, scenarioTurn)
	}

	if scenarioTurn.Role == roleUser {
		return ce.scriptedExecutor.ExecuteTurn(ctx, turnReq)
	}

	return fmt.Errorf(errUnsupportedRole, scenarioTurn.Role)
}

// executeNonStreamingSelfPlayTurn executes self-play turns without streaming
func (ce *DefaultConversationExecutor) executeNonStreamingSelfPlayTurn(
	ctx context.Context,
	req *ConversationRequest,
	turnIdx int,
	turnReq turnexecutors.TurnRequest,
	scenarioTurn arenaconfig.TurnDefinition,
) error {
	if searches(&scenarioTurn) {
		return ce.runTreeSearch(ctx, req, turnIdx, &scenarioTurn)
	}
	_, _, naturalTermination := selfPlayTurnBounds(&scenarioTurn)

	turnReq.SelfPlayRole = scenarioTurn.Role
	turnReq.SelfPlayPersona = scenarioTurn.Persona
	if naturalTermination {
		if turnReq.Metadata == nil {
			turnReq.Metadata = make(map[string]interface{})
		}
		turnReq.Metadata["natural_termination_enabled"] = true
	}

	return ce.runSelfPlayExchanges(ctx, req, turnIdx, &scenarioTurn, func(vars map[string]string) error {
		turnReq.SelfPlayVars = vars
		return ce.selfPlayExecutor.ExecuteTurn(ctx, turnReq)
	})
}

// executeWithStreaming runs conversation with streaming enabled, using per-turn overrides
func (ce *DefaultConversationExecutor) executeWithStreaming(
	ctx context.Context,
	req *ConversationRequest,
	emitter *events.Emitter,
) *ConversationResult {
	for turnIdx, scenarioTurn := range req.Scenario.Turns {
		// Enrich context with turn information
		turnCtx := logger.WithTurnID(ctx, fmt.Sprintf("turn-%d", turnIdx))
		turnCtx = logger.WithStage(turnCtx, "streaming")

		ce.notifyTurnStarted(emitter, turnIdx, scenarioTurn.Role, req.Scenario.ID)

		err := applyClientState(turnCtx, req, &scenarioTurn)
		switch {
		case err != nil:
		case scenarioTurn.Role == arenaconfig.RoleExternal:
			err = ce.executeExternalTurn(turnCtx, req, turnIdx, &scenarioTurn)
		case ce.isSelfPlayRole(scenarioTurn.Role):
			err = ce.executeStreamingSelfPlayTurns(turnCtx, req, turnIdx, scenarioTurn)
		default:
			err = ce.executeStreamingTurn(turnCtx, *req, turnIdx, scenarioTurn)
		}
		err = settleTurn(ctx, req, &scenarioTurn, err)

		if err != nil {
			ce.notifyTurnCompleted(emitter, turnIdx, scenarioTurn.Role, req.Scenario.ID, err)
			return ce.handleTurnExecutionError(ctx, req, err, turnIdx, scenarioTurn)
		}

		// Commit deferred workflow transitions, as the non-streaming path does.
		if req.PostTurnHook != nil {
			if hookErr := req.PostTurnHook(); hookErr != nil {
				if errors.Is(hookErr, limits.ErrBudgetExhausted) {
					return ce.failAtBudget(ctx, req, emitter, turnIdx, scenarioTurn, hookErr)
				}
				logger.Error("Post-turn hook failed", "turn", turnIdx, "error", hookErr)
			}
		}

		ce.notifyTurnCompleted(emitter, turnIdx, scenarioTurn.Role, req.Scenario.ID, nil)
		ce.logTurnCompletion(turnIdx, scenarioTurn, req.Scenario.ShouldStreamTurn(turnIdx))

		// Fire SessionHook.OnSessionUpdate for each completed turn.
		ce.fireSessionUpdate(turnCtx, req, turnIdx)
	}

	return ce.finish(ctx, req)
}

// executeStreamingTurn executes a single turn with streaming support
func (ce *DefaultConversationExecutor) executeStreamingTurn(
	ctx context.Context, req ConversationRequest, turnIdx int, scenarioTurn arenaconfig.TurnDefinition,
) error {
	ce.debugOnUserTurnAssertions(scenarioTurn, turnIdx)

	turnReq := ce.buildTurnRequest(req, scenarioTurn)
	shouldStream := req.Scenario.ShouldStreamTurn(turnIdx)

	return ce.executeTurnByRole(ctx, turnReq, scenarioTurn, shouldStream)
}

// debugOnUserTurnAssertions logs debug message if assertions are specified on user turns
func (ce *DefaultConversationExecutor) debugOnUserTurnAssertions(scenarioTurn arenaconfig.TurnDefinition, turnIdx int) {
	if scenarioTurn.Role == roleUser && len(scenarioTurn.Assertions) > 0 {
		logger.Debug("Assertions on user turn will validate next assistant response",
			"turn", turnIdx)
	}
}

func (ce *DefaultConversationExecutor) notifyTurnStarted(
	emitter *events.Emitter, turnIdx int, role, scenarioID string,
) {
	if emitter != nil {
		emitter.EmitCustom(
			events.EventType("arena.turn.started"),
			"ArenaEngine",
			"turn_started",
			map[string]interface{}{
				"turn_index": turnIdx,
				"role":       role,
				"scenario":   scenarioID,
			},
			fmt.Sprintf("Turn %d started", turnIdx),
		)
	}
}

func (ce *DefaultConversationExecutor) notifyTurnCompleted(
	emitter *events.Emitter, turnIdx int, role, scenarioID string, err error,
) {
	if emitter != nil {
		eventType := events.EventType("arena.turn.completed")
		eventName := "turn_completed"
		if err != nil {
			eventType = events.EventType("arena.turn.failed")
			eventName = "turn_failed"
		}
		emitter.EmitCustom(
			eventType,
			"ArenaEngine",
			eventName,
			map[string]interface{}{
				"turn_index": turnIdx,
				"role":       role,
				"scenario":   scenarioID,
				"error":      err,
			},
			fmt.Sprintf("Turn %d completed", turnIdx),
		)
	}
}

// buildTurnRequest creates a TurnRequest from the conversation request and scenario turn
func (ce *DefaultConversationExecutor) buildTurnRequest(
	req ConversationRequest, scenarioTurn arenaconfig.TurnDefinition,
) turnexecutors.TurnRequest {
	baseDir := ""
	metadata := make(map[string]interface{})
	if req.Config != nil {
		baseDir = req.Config.ConfigDir
		attachJudgeMetadata(metadata, req.Config)
	}
	if ce.promptRegistry != nil {
		metadata["prompt_registry"] = ce.promptRegistry
	}

	temperature := resolveTurnTemperature(req, &scenarioTurn)
	maxTokens := resolveTurnMaxTokens(req)
	promptVars := buildTurnPromptVars(req)
	activeComposition := resolveActiveComposition(req, scenarioTurn.Role)

	var now func() time.Time
	if req.clock != nil {
		now = req.clock.Now
	}

	return turnexecutors.TurnRequest{
		Now:                   now,
		Provider:              turnProvider(&req),
		RunProvider:           req.Provider,
		PromptCallProviders:   req.PromptCallProviders,
		Scenario:              req.Scenario,
		PromptRegistry:        ce.promptRegistry,
		WorkflowStateResolver: req.WorkflowStateResolver,
		TaskType:              req.Scenario.TaskType,
		Region:                req.Region,
		PromptVars:            promptVars,
		BaseDir:               baseDir,
		Temperature:           temperature,
		MaxTokens:             maxTokens,
		Seed:                  seedOrNil(req.Config.Defaults.Seed),
		StateStoreConfig:      convertStateStoreConfig(req.StateStoreConfig),
		ConversationID:        req.ConversationID,
		RunID:                 req.RunID,
		RunDeadline:           req.RunDeadline,
		EventBus:              req.EventBus,
		ScriptedContent:       scenarioTurn.Content, // Legacy text content (for backward compatibility)
		ScriptedParts:         scenarioTurn.Parts,   // Multimodal content parts (takes precedence over ScriptedContent)
		ConsentOverrides:      scenarioTurn.ConsentOverrides,
		ChaosConfig:           scenarioTurn.Chaos,
		Assertions:            scenarioTurn.Assertions,
		TurnEvalRunner:        ce.resolveEvalOrchestrator(&req),
		RecordingConfig:       req.RecordingConfig,
		EventStore:            req.EventStore,
		AudioRouter:           req.AudioRouter,
		Metadata:              metadata,
		ActiveComposition:     activeComposition,
		CompositionRecorder:   req.CompositionRecorder,
		HeldCalls:             req.heldCalls,
		TeamBoard:             req.teamBoard,
		ContextBuilder:        req.contextBuilder,
		PromptProviders:       req.PromptProviders,
		Toolset:               req.Toolset,
		Client:                req.Client,
		ToolCatalog:           req.ToolCatalog,
		ToolScope:             req.ToolScope,
		SkillInstructions:     req.SkillInstructions,

		ForgetDeactivatedSkills: req.ForgetDeactivatedSkills,

		ToolRegistry:       req.ToolRegistry,    //nolint:staticcheck // forwards the deprecated v2.9.0 field
		SkillToolGrants:    req.SkillToolGrants, //nolint:staticcheck // forwards the deprecated v2.9.0 field
		SelfPlayUserTemp:   positiveFloat32OrNil(scenarioTurn.UserTemp),
		SelfPlaySeed:       seedOrNil(scenarioTurn.Seed),
		SelfPlayTransforms: scenarioTurn.Transforms,
		SelfPlayTrial:      req.TrialIndex,
		SelfPlayRunSeed:    req.Config.Defaults.Seed,
	}
}

// turnProvider returns the provider a turn runs on: the one its prompt's
// provider key binds to (RFC 0017), else the run's own. In a workflow the
// task is the current state's prompt, so each state runs on its prompt's.
func turnProvider(req *ConversationRequest) providers.Provider {
	if req.Scenario != nil {
		if p := req.PromptCallProviders[req.Scenario.TaskType]; p != nil {
			return p
		}
	}
	return req.Provider
}

// resolveTurnTemperature determines the temperature for a turn: a per-request
// override wins, then the turn's assistant_temp, otherwise the config default
// (0 lets the provider decide).
func resolveTurnTemperature(req ConversationRequest, scenarioTurn *arenaconfig.TurnDefinition) float64 {
	if req.Temperature != nil {
		return *req.Temperature
	}
	if scenarioTurn != nil && scenarioTurn.AssistantTemp > 0 {
		return float64(scenarioTurn.AssistantTemp)
	}
	return float64(req.Config.Defaults.Temperature)
}

// positiveFloat32OrNil returns a pointer to v, or nil when v is not positive.
// The turn's temperature overrides are plain float32 with omitempty, so zero
// means "not set" rather than "temperature 0".
func positiveFloat32OrNil(v float32) *float32 {
	if v <= 0 {
		return nil
	}
	return &v
}

// resolveTurnMaxTokens determines the max_tokens for a turn: a per-request
// override wins, otherwise the config default (0 lets the provider decide).
func resolveTurnMaxTokens(req ConversationRequest) int {
	if req.MaxTokens != nil {
		return *req.MaxTokens
	}
	return req.Config.Defaults.MaxTokens
}

// buildTurnPromptVars builds the template vars for a turn: arena.yaml
// prompt-config vars (matched by task_type) overlaid with the scenario's own
// Variables block (scenario wins), with a workflow run's artifacts and brief
// layered on as the handoff binds them, all over the run's clock variables
// (current_date and the rest; see clockVariables). Issue #1292: Scenario.Variables was
// previously ignored here. Values are copied into a fresh map so the shared
// LoadedPromptConfigs vars are never mutated.
func buildTurnPromptVars(req ConversationRequest) map[string]string {
	promptVars := promptConfigVarsForTask(req)
	if scenarioVars := scenarioVariables(req.Scenario); len(scenarioVars) > 0 {
		if promptVars == nil {
			promptVars = make(map[string]string, len(scenarioVars))
		}
		for k, v := range scenarioVars {
			promptVars[k] = v
		}
	}
	if req.workflowPromptVars != nil {
		promptVars = req.workflowPromptVars(promptVars)
	}
	if req.clock != nil {
		return withClockAt(req.clock.Now(), promptVars)
	}
	return withClockVariables(req.Config, req.Scenario, promptVars)
}

// promptConfigVarsForTask returns a fresh copy of the arena.yaml prompt-config
// vars whose task_type matches the scenario, or nil when there is no match.
func promptConfigVarsForTask(req ConversationRequest) map[string]string {
	if req.Scenario == nil {
		return nil
	}
	return promptConfigVars(req.Config, req.Scenario.TaskType)
}

// promptConfigVars returns a fresh copy of the arena.yaml prompt-config vars
// for taskType, or nil when cfg has no prompt config for it.
func promptConfigVars(cfg *arenaconfig.Config, taskType string) map[string]string {
	if cfg == nil {
		return nil
	}
	for _, promptConfigData := range cfg.LoadedPromptConfigs {
		if promptConfigData.TaskType != taskType {
			continue
		}
		promptVars := make(map[string]string, len(promptConfigData.Vars))
		for k, v := range promptConfigData.Vars {
			promptVars[k] = v
		}
		return promptVars
	}
	return nil
}

// resolveActiveComposition resolves the active composition for the current
// workflow state (RFC 0010) and resets the per-run composition recorder so
// stale outputs from the previous turn do not bleed into this turn's assertion
// context. An external turn's executor resets it itself, when the composition
// goes on: one that has finished keeps what its steps came to.
// Non-workflow / non-composition runs leave both nil-safe no-ops.
func resolveActiveComposition(req ConversationRequest, role string) *composition.Composition {
	var activeComposition *composition.Composition
	if req.ActiveCompositionResolver != nil {
		activeComposition = req.ActiveCompositionResolver()
	}
	if req.CompositionRecorder != nil && role != arenaconfig.RoleExternal {
		req.CompositionRecorder.Reset()
	}
	return activeComposition
}

// resolveEvalOrchestrator returns the per-run orchestrator from the request if set,
// falling back to the shared orchestrator. This supports per-run workflow metadata
// without data races on the shared orchestrator.
func (ce *DefaultConversationExecutor) resolveEvalOrchestrator(req *ConversationRequest) *EvalOrchestrator {
	if req.EvalOrchestrator != nil {
		return req.EvalOrchestrator
	}
	return ce.evalOrchestrator
}

// executeTurnByRole executes a turn based on its role (self-play or scripted)
func (ce *DefaultConversationExecutor) executeTurnByRole(
	ctx context.Context, turnReq turnexecutors.TurnRequest, scenarioTurn arenaconfig.TurnDefinition, shouldStream bool,
) error {
	if ce.isSelfPlayRole(scenarioTurn.Role) {
		return ce.executeSelfPlayTurn(ctx, turnReq, scenarioTurn, shouldStream)
	}

	if scenarioTurn.Role == roleUser {
		return ce.executeScriptedTurn(ctx, turnReq, scenarioTurn, shouldStream)
	}

	return fmt.Errorf(errUnsupportedRole, scenarioTurn.Role)
}

// executeStreamingSelfPlayTurns handles multi-turn self-play with natural termination in streaming mode.
//
//nolint:gocritic // scenarioTurn value receiver matches range variable from caller
func (ce *DefaultConversationExecutor) executeStreamingSelfPlayTurns(
	ctx context.Context,
	req *ConversationRequest,
	turnIdx int,
	scenarioTurn arenaconfig.TurnDefinition,
) error {
	// A tree search drafts and sends each branch itself, without streaming.
	if searches(&scenarioTurn) {
		return ce.runTreeSearch(ctx, req, turnIdx, &scenarioTurn)
	}
	_, _, naturalTermination := selfPlayTurnBounds(&scenarioTurn)
	shouldStream := req.Scenario.ShouldStreamTurn(turnIdx)

	return ce.runSelfPlayExchanges(ctx, req, turnIdx, &scenarioTurn, func(vars map[string]string) error {
		turnReq := ce.buildSelfPlayTurnRequest(req, &scenarioTurn, naturalTermination)
		turnReq.SelfPlayVars = vars
		if shouldStream {
			return ce.executeTurnWithStreaming(ctx, turnReq, ce.selfPlayExecutor)
		}
		return ce.selfPlayExecutor.ExecuteTurn(ctx, turnReq)
	})
}

// runSelfPlayExchanges runs a self-play turn's exchanges, calling exchange
// once per exchange, up to the turn's bounds, with the persona's template
// variables for that exchange. When the turn has an objective it is checked
// after every completed exchange; reaching it ends the turn early (unless
// the objective says otherwise), and the outcome is recorded on the
// conversation whatever happens.
func (ce *DefaultConversationExecutor) runSelfPlayExchanges(
	ctx context.Context,
	req *ConversationRequest,
	turnIdx int,
	scenarioTurn *arenaconfig.TurnDefinition,
	exchange func(vars map[string]string) error,
) error {
	minTurns, maxTurns, _ := selfPlayTurnBounds(scenarioTurn)
	tracker := ce.newObjectiveTracker(req, turnIdx, scenarioTurn)
	defer tracker.finish()
	fidelity := ce.newFidelityTracker(req, turnIdx, scenarioTurn)
	defer fidelity.finish()
	state := ce.newStateTracker(req, turnIdx, scenarioTurn)
	defer state.finish()
	if state.stoppedAtStart() {
		tracker.stoppedByPersona(state.stop.OutcomeLabel())
		return nil
	}

	for i := 0; i < maxTurns; i++ {
		tracker.beforeExchange(ctx)
		vars := tracker.personaVariables(i + 1)
		state.addVariables(vars)
		err := exchange(vars)
		// Fidelity first, and whatever the exchange returned: an exchange the
		// objective then rewinds, or that the agent failed on, is still checked.
		fidelity.afterExchange(ctx, i+1)
		exchanged := err == nil || errors.Is(err, selfplay.ErrConversationComplete)
		if exchanged && !errors.Is(err, selfplay.ErrEndedWithoutMessage) {
			stop, rewound := tracker.afterExchange(ctx, i+1)
			if rewound {
				fidelity.rewound()
				// The persona ending the conversation was part of the
				// exchange that was removed, so the turn carries on, and the
				// persona's state is as it was before it.
				continue
			}
			// The state is updated even when the objective ends the turn,
			// but a stop condition only ends a turn the objective did not.
			if state.afterExchange(ctx, i+1, !stop) {
				tracker.stoppedByPersona(state.stop.OutcomeLabel())
				return nil
			}
			if stop {
				return nil
			}
		}
		if done, loopErr := handleCompletionError(err, i, minTurns, maxTurns); done {
			if loopErr != nil {
				tracker.interrupted()
			}
			return loopErr
		}
	}
	return nil
}

// selfPlayTurnBounds computes the min/max turn counts and whether natural termination is active.
func selfPlayTurnBounds(turn *arenaconfig.TurnDefinition) (minTurns, maxTurns int, naturalTermination bool) {
	minTurns = turn.Turns
	if minTurns == 0 {
		minTurns = 1
	}
	maxTurns = minTurns
	if turn.MaxTurns > minTurns {
		maxTurns = turn.MaxTurns
	}
	naturalTermination = maxTurns > minTurns
	return
}

// buildSelfPlayTurnRequest creates a TurnRequest configured for self-play execution.
func (ce *DefaultConversationExecutor) buildSelfPlayTurnRequest(
	req *ConversationRequest,
	scenarioTurn *arenaconfig.TurnDefinition,
	naturalTermination bool,
) turnexecutors.TurnRequest {
	turnReq := ce.buildTurnRequest(*req, *scenarioTurn)
	turnReq.SelfPlayRole = scenarioTurn.Role
	turnReq.SelfPlayPersona = scenarioTurn.Persona
	if naturalTermination {
		if turnReq.Metadata == nil {
			turnReq.Metadata = make(map[string]interface{})
		}
		turnReq.Metadata["natural_termination_enabled"] = true
	}
	return turnReq
}

// handleCompletionError processes an error from a self-play turn and determines
// whether the loop should exit. Returns (shouldExit, error).
func handleCompletionError(err error, turnIndex, minTurns, maxTurns int) (bool, error) {
	if errors.Is(err, selfplay.ErrConversationComplete) {
		if turnIndex+1 >= minTurns {
			logger.Debug("Natural conversation termination",
				"turn", turnIndex+1, "min", minTurns, "max", maxTurns)
			return true, nil
		}
		return false, nil // Below minimum — continue
	}
	if err != nil {
		return true, err
	}
	return false, nil
}

// executeSelfPlayTurn executes a self-play turn
func (ce *DefaultConversationExecutor) executeSelfPlayTurn(
	ctx context.Context, turnReq turnexecutors.TurnRequest, scenarioTurn arenaconfig.TurnDefinition, shouldStream bool,
) error {
	turnReq.SelfPlayRole = scenarioTurn.Role
	turnReq.SelfPlayPersona = scenarioTurn.Persona

	if shouldStream {
		return ce.executeTurnWithStreaming(ctx, turnReq, ce.selfPlayExecutor)
	}
	return ce.selfPlayExecutor.ExecuteTurn(ctx, turnReq)
}

// executeScriptedTurn executes a scripted user turn
func (ce *DefaultConversationExecutor) executeScriptedTurn(
	ctx context.Context, turnReq turnexecutors.TurnRequest, scenarioTurn arenaconfig.TurnDefinition, shouldStream bool,
) error {
	turnReq.ScriptedContent = scenarioTurn.Content
	// Preserve multimodal parts for scripted turns (streaming and non-streaming)
	turnReq.ScriptedParts = scenarioTurn.Parts

	if shouldStream {
		return ce.executeTurnWithStreaming(ctx, turnReq, ce.scriptedExecutor)
	}
	return ce.scriptedExecutor.ExecuteTurn(ctx, turnReq)
}

// handleTurnExecutionError records a turn's error on the run. A provider outage
// (a 503, a dropped connection) is an error like any other: it leaves the run
// without a verdict, which is reported as inconclusive (see inconclusive.go).
// It used to mark the run skipped, and a suite whose every run was skipped
// passed --ci having tested nothing.
//
//nolint:gocritic // scenarioTurn value receiver matches range variable from caller
func (ce *DefaultConversationExecutor) handleTurnExecutionError(
	ctx context.Context, req *ConversationRequest, err error, turnIdx int, scenarioTurn arenaconfig.TurnDefinition,
) *ConversationResult {
	req.objectives.recordUnreached(req.Scenario)
	result := ce.buildResultFromStateStore(ctx, req)

	logger.Error("Turn execution failed",
		"turn", turnIdx,
		"role", scenarioTurn.Role,
		"streaming", req.Scenario.ShouldStreamTurn(turnIdx),
		"error", err)
	result.Failed = true
	result.Error = err.Error()
	result.StopReason, result.StopLimit = stopFor(err)
	return result
}

// logTurnCompletion logs successful turn completion
func (ce *DefaultConversationExecutor) logTurnCompletion(
	turnIdx int, scenarioTurn arenaconfig.TurnDefinition, shouldStream bool,
) {
	logger.Debug("Turn completed",
		"turn", turnIdx,
		"role", scenarioTurn.Role,
		"streaming", shouldStream)
}

// executeTurnWithStreaming executes a turn using streaming and returns the complete messages
func (ce *DefaultConversationExecutor) executeTurnWithStreaming(
	ctx context.Context,
	req turnexecutors.TurnRequest,
	executor turnexecutors.TurnExecutor,
) error {
	stream, err := executor.ExecuteTurnStream(ctx, req)
	if err != nil {
		return err
	}

	// Consume the stream (messages are saved to StateStore during streaming)
	for chunk := range stream {
		if chunk.Error != nil {
			return chunk.Error
		}

		// Note: We're consuming the stream but not doing anything with deltas
		// This is intentional for non-streaming ExecuteConversation
		// The streaming version (ExecuteConversationStream) handles deltas
		// Messages are saved to StateStore, not collected here
	}

	return nil
}

// ExecuteConversationStream runs a complete conversation with streaming
func (ce *DefaultConversationExecutor) ExecuteConversationStream(ctx context.Context, req ConversationRequest) (<-chan ConversationStreamChunk, error) {
	outChan := make(chan ConversationStreamChunk)

	go func() {
		defer close(outChan)
		// Recover any panic so a malformed turn can't crash the process; the
		// deferred close(outChan) still runs so the consumer sees EOF.
		safe.Run("arena-conversation-stream", func() {
			ce.executeStreamingConversation(ctx, req, outChan)
		}, nil)
	}()

	return outChan, nil
}

// executeStreamingConversation handles the main streaming conversation logic
func (ce *DefaultConversationExecutor) executeStreamingConversation(ctx context.Context, req ConversationRequest, outChan chan<- ConversationStreamChunk) {
	result := ce.initializeStreamResult(req)
	if req.contextBuilder == nil {
		req.contextBuilder = turnexecutors.NewConversationContextBuilder()
	}
	req.clock = newRunClock(req.Config, req.Scenario)
	req.heldCalls = turnexecutors.NewHeldCalls()
	req.teamBoard = turnexecutors.NewSeededBoard(req.Scenario.SeedPosts)

	// This path runs one exchange per self-play turn and has no objective
	// check, so an objective here would be silently skipped.
	if hasObjectives(req.Scenario) {
		result.Failed = true
		ce.sendErrorChunk(outChan, result, fmt.Errorf(
			"scenario %s: self-play objectives are not supported on the streaming conversation path", req.Scenario.ID))
		return
	}

	for turnIdx, scenarioTurn := range req.Scenario.Turns {
		if !ce.executeStreamingTurnAndSendChunks(ctx, req, turnIdx, scenarioTurn, result, outChan) {
			return // Error occurred, goroutine should exit
		}
	}

	ce.sendFinalStreamResult(ctx, &req, outChan)
}

// initializeStreamResult creates the initial conversation result for streaming
func (ce *DefaultConversationExecutor) initializeStreamResult(req ConversationRequest) *ConversationResult {
	return &ConversationResult{
		Messages: []types.Message{},
		Cost:     types.CostInfo{},
		SelfPlay: ce.containsSelfPlay(req.Scenario),
	}
}

// executeStreamingTurnAndSendChunks executes a turn and sends chunks to output channel
func (ce *DefaultConversationExecutor) executeStreamingTurnAndSendChunks(
	ctx context.Context,
	req ConversationRequest,
	turnIdx int,
	scenarioTurn arenaconfig.TurnDefinition,
	result *ConversationResult,
	outChan chan<- ConversationStreamChunk,
) bool {
	if err := applyClientState(ctx, &req, &scenarioTurn); err != nil {
		ce.sendErrorChunk(outChan, result, err)
		return false
	}
	if scenarioTurn.Role == arenaconfig.RoleExternal {
		if err := ce.executeExternalTurn(ctx, &req, turnIdx, &scenarioTurn); err != nil {
			ce.sendTurnErrorChunk(outChan, turnIdx, result, err)
			return false
		}
		return true
	}
	turnReq := ce.buildTurnRequest(req, scenarioTurn)

	stream, err := ce.getStreamForRole(ctx, turnReq, scenarioTurn)
	if err != nil {
		ce.sendErrorChunk(outChan, result, err)
		return false
	}

	return ce.consumeStreamAndSendChunks(stream, turnIdx, result, outChan)
}

// getStreamForRole gets the appropriate stream based on the turn's role
func (ce *DefaultConversationExecutor) getStreamForRole(
	ctx context.Context,
	turnReq turnexecutors.TurnRequest,
	scenarioTurn arenaconfig.TurnDefinition,
) (<-chan turnexecutors.MessageStreamChunk, error) {
	if ce.isSelfPlayRole(scenarioTurn.Role) {
		turnReq.SelfPlayRole = scenarioTurn.Role
		turnReq.SelfPlayPersona = scenarioTurn.Persona
		return ce.selfPlayExecutor.ExecuteTurnStream(ctx, turnReq)
	}

	if scenarioTurn.Role == roleUser {
		turnReq.ScriptedContent = scenarioTurn.Content
		return ce.scriptedExecutor.ExecuteTurnStream(ctx, turnReq)
	}

	return nil, fmt.Errorf(errUnsupportedRole, scenarioTurn.Role)
}

// consumeStreamAndSendChunks consumes a turn stream and sends chunks to output
func (ce *DefaultConversationExecutor) consumeStreamAndSendChunks(
	stream <-chan turnexecutors.MessageStreamChunk,
	turnIdx int,
	result *ConversationResult,
	outChan chan<- ConversationStreamChunk,
) bool {
	for chunk := range stream {
		if chunk.Error != nil {
			ce.sendTurnErrorChunk(outChan, turnIdx, result, chunk.Error)
			return false
		}

		ce.sendTurnChunk(outChan, turnIdx, chunk, result)
	}
	return true
}

// sendErrorChunk sends an error chunk to the output channel
func (ce *DefaultConversationExecutor) sendErrorChunk(outChan chan<- ConversationStreamChunk, result *ConversationResult, err error) {
	result.Failed = true
	result.StopReason, result.StopLimit = stopFor(err)
	outChan <- ConversationStreamChunk{
		Result: result,
		Error:  err,
	}
}

// sendTurnErrorChunk sends a turn-specific error chunk to the output channel
func (ce *DefaultConversationExecutor) sendTurnErrorChunk(outChan chan<- ConversationStreamChunk, turnIdx int, result *ConversationResult, err error) {
	result.Failed = true
	result.StopReason, result.StopLimit = stopFor(err)
	outChan <- ConversationStreamChunk{
		TurnIndex: turnIdx,
		Result:    result,
		Error:     err,
	}
}

// sendTurnChunk sends a regular turn chunk to the output channel
func (ce *DefaultConversationExecutor) sendTurnChunk(outChan chan<- ConversationStreamChunk, turnIdx int, chunk turnexecutors.MessageStreamChunk, result *ConversationResult) {
	outChan <- ConversationStreamChunk{
		TurnIndex:    turnIdx,
		Delta:        chunk.Delta,
		TokenCount:   chunk.TokenCount,
		FinishReason: chunk.FinishReason,
		Result:       result,
	}
}

// sendFinalStreamResult sends the final result with complete conversation state
func (ce *DefaultConversationExecutor) sendFinalStreamResult(
	ctx context.Context, req *ConversationRequest, outChan chan<- ConversationStreamChunk,
) {
	finalResult := ce.finish(ctx, req)
	outChan <- ConversationStreamChunk{
		Result: finalResult,
	}
}

// attachJudgeMetadata injects judge targets/defaults into metadata map as plain structs to avoid cycles.
func attachJudgeMetadata(metadata map[string]interface{}, cfg *arenaconfig.Config) {
	if cfg == nil {
		return
	}
	if len(cfg.LoadedJudges) > 0 {
		targets := make(map[string]providers.ProviderSpec, len(cfg.LoadedJudges))
		for name, jt := range cfg.LoadedJudges {
			if jt == nil || jt.Provider == nil {
				continue
			}
			spec, err := resolvedProviderSpec(cfg.ConfigDir, jt.Provider)
			if err != nil {
				// Without its credential the judge would call its vendor
				// unauthenticated; leaving it out reports the judge as missing.
				logger.Warn("judge provider could not be resolved; llm_judge checks cannot use it",
					"judge", name, "provider", jt.Provider.ID, "error", err)
				continue
			}
			targets[name] = spec
		}
		if len(targets) > 0 {
			metadata["judge_targets"] = targets
		}
	}
	if cfg.JudgeDefaults != nil {
		metadata["judge_defaults"] = map[string]interface{}{
			"prompt":          cfg.JudgeDefaults.Prompt,
			"prompt_registry": cfg.JudgeDefaults.PromptRegistry,
		}
	}
}

// fireSessionUpdate emits a hooks.SessionEvent for the completed turn if a
// hooks.Registry was threaded into ctx via withSessionHookContext. When no
// registry is present — e.g. the Engine has no session hooks — this is a
// guaranteed no-op and adds zero overhead on the hot turn path.
func (ce *DefaultConversationExecutor) fireSessionUpdate(ctx context.Context, req *ConversationRequest, turnIdx int) {
	reg, sessionID, meta, ok := sessionHookContextFrom(ctx)
	if !ok {
		return
	}
	// Best-effort message snapshot: load current messages from the state store
	// so the event carries the transcript up to and including this turn.
	// Failures here are non-fatal — we emit the update with an empty slice
	// rather than silently dropping the event.
	messages, _ := ce.loadMessagesFromStateStore(ctx, req)
	_ = reg.RunSessionUpdate(ctx, hooks.SessionEvent{
		SessionID:      sessionID,
		ConversationID: sessionID,
		TurnIndex:      turnIdx,
		Messages:       messages,
		Metadata:       meta,
	})
}

// buildResultFromStateStore loads the final conversation state from StateStore and builds the result
func (ce *DefaultConversationExecutor) buildResultFromStateStore(
	ctx context.Context, req *ConversationRequest,
) *ConversationResult {
	messages, err := ce.loadMessagesFromStateStore(ctx, req)
	if err != nil {
		return ce.createErrorResult(err.Error())
	}

	totalCost, toolStats := ce.calculateTotalsFromMessages(messages)
	convMeta := ce.conversationMetadata(ctx, req)
	addCostFromMetaKey(&totalCost, convMeta, rewoundCostMetaKey)
	addCostFromMetaKey(&totalCost, convMeta, searchCostMetaKey)
	addCostFromMetaKey(&totalCost, convMeta, failedTurnCostMetaKey)
	isSelfPlay, personaID := ce.extractSelfPlayInfo(req.Scenario)

	// Collect media outputs from assistant messages
	mediaOutputs := CollectMediaOutputs(messages)

	// A run that hit its timeout is still scored on what it did: the run
	// context is already canceled, so evaluate on a detached one. Each eval
	// stays bounded by its own timeout.
	ctx = scoringContext(ctx)

	// Copy any when: eval mounts in now that the agent is done, so the evals
	// below find files the agent never saw.
	if err := deliverEvalFiles(ctx); err != nil {
		return ce.createErrorResult(err.Error())
	}

	// Evaluate conversation-level assertions, if any, then add each
	// self-play objective's outcome alongside them.
	convAssertionResults := ce.evaluateConversationAssertions(ctx, req, messages, &totalCost, failedTurnCalls(convMeta))
	convAssertionResults = append(convAssertionResults, req.objectives.results()...)
	convAssertionResults = append(convAssertionResults, req.fidelity.all()...)
	convAssertionResults = append(convAssertionResults, req.personaState.all()...)

	// Run pack-level evals for every trigger (turn, session, conversation).
	// These are non-gating observations — same machinery that fires in
	// production. They land on EvalResults (raw runtime EvalResult), not in
	// the assertion bucket, so the report can render them without
	// pretending they have pass/fail semantics.
	var packEvalResults []evals.EvalResult
	orch := ce.resolveEvalOrchestrator(req)
	if orch != nil && orch.HasEvals() {
		packEvalResults = orch.RunPackEvals(ctx, messages, req.ConversationID)
	}

	return &ConversationResult{
		Messages:                     messages,
		Cost:                         totalCost,
		ToolStats:                    toolStats,
		Violations:                   []types.ValidationError{},
		SelfPlay:                     isSelfPlay,
		PersonaID:                    personaID,
		MediaOutputs:                 mediaOutputs,
		ConversationAssertionResults: convAssertionResults,
		EvalResults:                  packEvalResults,
	}
}

// globalConversationAssertions returns the arena-level conversation
// assertions configured under spec.globals.conversation_assertions.
// These apply to every scenario in addition to its own assertions.
// Returns nil when no globals are set.
func globalConversationAssertions(cfg *arenaconfig.Config) []asrt.AssertionConfig {
	if cfg == nil || cfg.Globals == nil {
		return nil
	}
	return cfg.Globals.ConversationAssertions
}

// mergeAssertionConfigs merges arena-level globals with source-level
// (scenario / eval) assertions into a single slice. Globals come first
// so per-scenario assertions can build on them.
func mergeAssertionConfigs(cfg *arenaconfig.Config, sourceAssertions []asrt.AssertionConfig) []asrt.AssertionConfig {
	globals := globalConversationAssertions(cfg)
	if len(globals) == 0 && len(sourceAssertions) == 0 {
		return nil
	}
	merged := make([]asrt.AssertionConfig, 0, len(globals)+len(sourceAssertions))
	merged = append(merged, globals...)
	merged = append(merged, sourceAssertions...)
	return merged
}

// collectConversationAssertions merges arena-level globals with
// source-level (scenario or eval) assertions into a single slice of
// ConversationAssertion. Globals come first, followed by source.
func collectConversationAssertions(
	cfg *arenaconfig.Config, sourceAssertions []asrt.AssertionConfig,
) []asrt.ConversationAssertion {
	globals := globalConversationAssertions(cfg)
	if len(globals) == 0 && len(sourceAssertions) == 0 {
		return nil
	}
	assertions := make([]asrt.ConversationAssertion, 0, len(globals)+len(sourceAssertions))
	for _, a := range globals {
		assertions = append(assertions, asrt.ConversationAssertion(a))
	}
	for _, a := range sourceAssertions {
		assertions = append(assertions, asrt.ConversationAssertion(a))
	}
	return assertions
}

// evaluateConversationAssertions evaluates scenario-level conversation assertions after all turns complete.
// Uses the eval-only path via EvalOrchestrator.
func (ce *DefaultConversationExecutor) evaluateConversationAssertions(
	ctx context.Context,
	req *ConversationRequest,
	messages []types.Message,
	cost *types.CostInfo,
	failed *types.Message,
) []asrt.ConversationValidationResult {
	// Collect conversation assertions from pack + scenario (evaluated after conversation completes)
	var scenarioAssertions []asrt.AssertionConfig
	if req.Scenario != nil {
		scenarioAssertions = req.Scenario.ConversationAssertions
	}
	assertionConfigs := mergeAssertionConfigs(req.Config, scenarioAssertions)

	scenarioID := ""
	if req.Scenario != nil {
		scenarioID = req.Scenario.ID
	}
	logger.Debug("Evaluating conversation assertions",
		"scenario_id", scenarioID,
		"assertion_count", len(assertionConfigs))

	if len(assertionConfigs) == 0 {
		logger.Debug("No conversation assertions to evaluate")
		return nil
	}

	orch := ce.resolveEvalOrchestrator(req)
	if orch == nil {
		logger.Warn("Assertions defined but eval runner not configured — marking all as failed",
			"assertion_count", len(assertionConfigs))
		results := make([]asrt.ConversationValidationResult, len(assertionConfigs))
		for i, ac := range assertionConfigs {
			results[i] = asrt.ConversationValidationResult{
				Type:    ac.Type,
				Passed:  false,
				Message: ac.Message,
				Details: map[string]interface{}{"error": "eval runner not configured"},
			}
		}
		return results
	}

	// Run assertions through the eval pipeline and convert to ConversationValidationResult
	results := orch.withRunTotals(cost, failed).RunAssertionsAsConversationResults(
		ctx, assertionConfigs, messages,
		len(messages)-1, req.ConversationID,
		evals.TriggerOnConversationComplete,
	)

	logger.Debug("Conversation assertion results",
		"result_count", len(results),
		"results", results)

	return results
}

// buildConversationContext constructs a conversation context from messages and request metadata.
func buildConversationContext(
	req *ConversationRequest,
	messages []types.Message,
	promptRegistry *prompt.Registry,
) *asrt.ConversationContext {
	meta := &asrt.ConversationMetadata{
		ScenarioID:     req.Scenario.ID,
		PromptConfigID: req.Scenario.TaskType,
		Extras:         buildMetadataExtras(req, promptRegistry),
	}
	return asrt.BuildConversationContextFromMessages(messages, meta)
}

func buildMetadataExtras(req *ConversationRequest, promptRegistry *prompt.Registry) map[string]interface{} {
	extras := make(map[string]interface{})
	if req.Config != nil {
		attachJudgeMetadata(extras, req.Config)
	}
	if promptRegistry != nil {
		extras["prompt_registry"] = promptRegistry
	}
	if len(extras) == 0 {
		return nil
	}
	return extras
}

// stateStoreFor returns the request's state store.
func stateStoreFor(req *ConversationRequest) (statestore.Store, error) {
	if req.StateStoreConfig == nil || req.StateStoreConfig.Store == nil {
		return nil, errors.New("StateStore is required but not configured")
	}
	store, ok := req.StateStoreConfig.Store.(statestore.Store)
	if !ok {
		return nil, errors.New("invalid StateStore implementation")
	}
	return store, nil
}

// conversationMetadata returns the stored conversation's metadata, or nil
// when it cannot be loaded.
func (ce *DefaultConversationExecutor) conversationMetadata(
	ctx context.Context, req *ConversationRequest,
) map[string]interface{} {
	store, err := stateStoreFor(req)
	if err != nil {
		return nil
	}
	state, err := store.Load(ctx, req.ConversationID)
	if err != nil {
		return nil
	}
	return state.Metadata
}

// loadMessagesFromStateStore loads messages from the state store
func (ce *DefaultConversationExecutor) loadMessagesFromStateStore(
	ctx context.Context, req *ConversationRequest,
) ([]types.Message, error) {
	store, err := stateStoreFor(req)
	if err != nil {
		return nil, err
	}

	state, err := store.Load(ctx, req.ConversationID)
	if err != nil && !errors.Is(err, statestore.ErrNotFound) {
		return nil, fmt.Errorf("failed to load conversation from StateStore: %v", err)
	}

	var messages []types.Message
	if state != nil {
		messages = state.Messages
	}

	return messages, nil
}

// createErrorResult creates a ConversationResult for error cases
func (ce *DefaultConversationExecutor) createErrorResult(errorMsg string) *ConversationResult {
	return &ConversationResult{
		Messages: []types.Message{},
		Cost:     types.CostInfo{},
		Failed:   true,
		Error:    errorMsg,
	}
}

// calculateTotalsFromMessages calculates cost and tool statistics from messages
func (ce *DefaultConversationExecutor) calculateTotalsFromMessages(messages []types.Message) (types.CostInfo, *types.ToolStats) {
	var totalCost types.CostInfo
	toolStats := &types.ToolStats{
		TotalCalls: 0,
		ByTool:     make(map[string]int),
	}

	for i := range messages {
		ce.aggregateMessageCost(&totalCost, messages[i].CostInfo)
		// Self-play user turns store their LLM spend in Meta —
		// folded into the same total so it shows up in the headline
		// cost rather than hiding in per-turn metadata.
		addSelfPlayCostFromMeta(&totalCost, messages[i].Meta)
		ce.aggregateToolStats(toolStats, messages[i].ToolCalls)
	}

	if toolStats.TotalCalls == 0 {
		toolStats = nil
	}

	return totalCost, toolStats
}

// aggregateMessageCost adds message cost information to the total. The
// run-level Breakdown is built from messages by statestore.computeTotalCost
// (which is what surfaces in the JSON report); this engine-side rollup is
// kept lean.
func (ce *DefaultConversationExecutor) aggregateMessageCost(totalCost, msgCost *types.CostInfo) {
	if msgCost == nil {
		return
	}
	addCost(totalCost, msgCost)
}

// aggregateToolStats counts tool calls from the message
func (ce *DefaultConversationExecutor) aggregateToolStats(toolStats *types.ToolStats, toolCalls []types.MessageToolCall) {
	for _, tc := range toolCalls {
		toolStats.TotalCalls++
		toolStats.ByTool[tc.Name]++
	}
}

// extractSelfPlayInfo detects self-play and extracts persona ID
func (ce *DefaultConversationExecutor) extractSelfPlayInfo(scenario *arenaconfig.Scenario) (bool, string) {
	isSelfPlay := ce.containsSelfPlay(scenario)
	var personaID string

	if isSelfPlay {
		personaID = ce.findFirstSelfPlayPersona(scenario)
	}

	return isSelfPlay, personaID
}

// findFirstSelfPlayPersona finds the persona ID from the first self-play turn
func (ce *DefaultConversationExecutor) findFirstSelfPlayPersona(scenario *arenaconfig.Scenario) string {
	for _, turn := range scenario.Turns {
		if ce.isSelfPlayRole(turn.Role) && turn.Persona != "" {
			return turn.Persona
		}
	}
	return ""
}

// isSelfPlayRole checks if a role is configured for self-play
func (ce *DefaultConversationExecutor) isSelfPlayRole(role string) bool {
	if ce.selfPlayRegistry == nil {
		return false
	}
	return ce.selfPlayRegistry.IsValidRole(role)
}

// containsSelfPlay checks if scenario uses self-play
func (ce *DefaultConversationExecutor) containsSelfPlay(scenario *arenaconfig.Scenario) bool {
	for _, turn := range scenario.Turns {
		if ce.isSelfPlayRole(turn.Role) {
			return true
		}
	}
	return false
}

// convertStateStoreConfig converts engine.StateStoreConfig to turnexecutors.StateStoreConfig
func convertStateStoreConfig(cfg *StateStoreConfig) *turnexecutors.StateStoreConfig {
	if cfg == nil {
		return nil
	}
	return &turnexecutors.StateStoreConfig{
		Store:    cfg.Store,
		UserID:   cfg.UserID,
		Metadata: cfg.Metadata,
	}
}

// seedOrNil returns a pointer to seed, or nil when no seed was configured.
//
// Defaults.Seed is a plain int whose YAML tag is omitempty, so "unset" and
// "zero" are the same value. Taking its address unconditionally turned an
// absent seed into an explicit seed=0 on every request — meaningless as a seed,
// and a hard 400 on OpenAI's Responses API, which rejects the parameter
// outright ("Unknown parameter: 'seed'"). Sending nothing when nothing was
// asked for is both the intent of omitempty and what lets reasoning models on
// that API run at all.
func seedOrNil(seed int) *int {
	if seed == 0 {
		return nil
	}
	return &seed
}
