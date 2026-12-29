package stages

import (
	"context"
	"testing"

	"github.com/AltairaLabs/promptarena/v2/arena/assertions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/pkg/v2/testutil"
	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// mockTurnEvalRunner implements TurnEvalRunner for testing.
type mockTurnEvalRunner struct {
	results []evals.EvalResult
}

func (m *mockTurnEvalRunner) RunAssertionsAsEvals(
	_ context.Context,
	assertionConfigs []assertions.AssertionConfig,
	_ []types.Message,
	_ int,
	_ string,
	_ evals.EvalTrigger,
) []evals.EvalResult {
	return m.results
}

func TestArenaAssertionStage_NoAssertions(t *testing.T) {
	s := NewArenaAssertionStage(nil)

	inputs := []stage.StreamElement{
		newTestMessageElement("user", "Hello"),
		newTestMessageElement("assistant", "Hi there!"),
	}

	results := runStage(t, s, inputs)

	// Should forward all elements unchanged
	require.Len(t, results, 2)
	assert.Equal(t, "Hello", results[0].Message.Content)
	assert.Equal(t, "Hi there!", results[1].Message.Content)
}

func TestArenaAssertionStage_EmptyAssertionConfigs(t *testing.T) {
	s := NewArenaAssertionStage([]assertions.AssertionConfig{})

	inputs := []stage.StreamElement{
		newTestMessageElement("assistant", "Response"),
	}

	results := runStage(t, s, inputs)

	require.Len(t, results, 1)
	assert.Equal(t, "Response", results[0].Message.Content)
}

func TestArenaAssertionStage_WithPassingAssertion(t *testing.T) {
	assertionConfigs := []assertions.AssertionConfig{
		{
			Type:    "always_pass",
			Message: "Should always pass",
		},
	}

	runner := &mockTurnEvalRunner{
		results: []evals.EvalResult{
			{
				Type:    "always_pass",
				Score:   testutil.Ptr(1.0),
				Message: "Should always pass",
				Value:   true,
				Details: map[string]any{"status": "passed"},
			},
		},
	}

	s := NewArenaAssertionStage(assertionConfigs).WithTurnEvalRunner(runner, "test-session")

	inputs := []stage.StreamElement{
		newTestMessageElement("user", "Hello"),
		newTestMessageElement("assistant", "Hi there!"),
	}

	results := runStage(t, s, inputs)

	require.Len(t, results, 2)

	// Check that assertions were attached to assistant message
	assistantElem := results[1]
	require.NotNil(t, assistantElem.Message.Meta)
	assertionsResult, ok := assistantElem.Message.Meta["assertions"].(map[string]interface{})
	require.True(t, ok)
	assert.True(t, assertionsResult["passed"].(bool))
}

func TestArenaAssertionStage_WithFailingAssertion(t *testing.T) {
	assertionConfigs := []assertions.AssertionConfig{
		{
			Type:    "always_fail",
			Message: "Should always fail",
		},
	}

	runner := &mockTurnEvalRunner{
		results: []evals.EvalResult{
			{
				Type:    "always_fail",
				Score:   testutil.Ptr(0.0),
				Message: "Should always fail",
				Details: map[string]any{"status": "failed", "reason": "always fails"},
			},
		},
	}

	s := NewArenaAssertionStage(assertionConfigs).WithTurnEvalRunner(runner, "test-session")

	inputs := []stage.StreamElement{
		newTestMessageElement("assistant", "Response"),
	}

	input := make(chan stage.StreamElement, len(inputs))
	for _, elem := range inputs {
		input <- elem
	}
	close(input)

	output := make(chan stage.StreamElement, 100)
	ctx := context.Background()

	// Process should return error for failed assertion
	err := s.Process(ctx, input, output)

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "validation failed")
}

func TestArenaAssertionStage_NoAssistantMessage(t *testing.T) {
	assertionConfigs := []assertions.AssertionConfig{
		{Type: "always_pass"},
	}

	runner := &mockTurnEvalRunner{
		results: []evals.EvalResult{
			{Type: "always_pass", Score: testutil.Ptr(1.0)},
		},
	}

	s := NewArenaAssertionStage(assertionConfigs).WithTurnEvalRunner(runner, "test-session")

	// Only user messages, no assistant
	inputs := []stage.StreamElement{
		newTestMessageElement("user", "Hello"),
		newTestMessageElement("user", "World"),
	}

	results := runStage(t, s, inputs)

	// Should forward all elements (no assertions run without assistant message)
	require.Len(t, results, 2)
}

func TestArenaAssertionStage_NoTurnEvalRunner(t *testing.T) {
	// When no TurnEvalRunner is set but assertions are defined,
	// they should be marked as failed (not silently skipped).
	assertionConfigs := []assertions.AssertionConfig{
		{
			Type:    "some_validator",
			Message: "Should fail",
		},
	}

	s := NewArenaAssertionStage(assertionConfigs)

	inputs := []stage.StreamElement{
		newTestMessageElement("assistant", "Response"),
	}

	input := make(chan stage.StreamElement, len(inputs))
	for _, elem := range inputs {
		input <- elem
	}
	close(input)

	output := make(chan stage.StreamElement, 100)
	err := s.Process(context.Background(), input, output)

	// Should return an error since assertions can't execute
	require.Error(t, err)

	var results []stage.StreamElement
	for elem := range output {
		results = append(results, elem)
	}

	// Should have the original element + an error element
	require.GreaterOrEqual(t, len(results), 1)

	// The assistant message should have failed assertions attached
	assistantMsg := results[0].Message
	require.NotNil(t, assistantMsg)
	require.NotNil(t, assistantMsg.Meta)
	assertionResults, ok := assistantMsg.Meta["assertions"]
	require.True(t, ok, "Expected assertions in message metadata")
	assertionMap, ok := assertionResults.(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, false, assertionMap["passed"])
}

func TestArenaAssertionStage_ExtractsMessagesFromElements(t *testing.T) {
	s := NewArenaAssertionStage(nil)

	elements := []stage.StreamElement{
		newTestMessageElement("user", "User message"),
		newTestMessageElement("assistant", "Assistant message"),
		{}, // Element without message
	}

	messages := s.extractMessagesFromElements(elements)

	require.Len(t, messages, 2)
	assert.Equal(t, "User message", messages[0].Content)
	assert.Equal(t, "Assistant message", messages[1].Content)
}

func TestArenaAssertionStage_FindLastAssistantElementIndex(t *testing.T) {
	s := NewArenaAssertionStage(nil)

	elements := []stage.StreamElement{
		newTestMessageElement("user", "User 1"),
		newTestMessageElement("assistant", "Assistant 1"),
		newTestMessageElement("user", "User 2"),
		newTestMessageElement("assistant", "Assistant 2"),
	}

	idx := s.findLastAssistantElementIndex(elements)

	assert.Equal(t, 3, idx) // Last assistant is at index 3
}

func TestArenaAssertionStage_FindLastAssistantElementIndex_NotFound(t *testing.T) {
	s := NewArenaAssertionStage(nil)

	elements := []stage.StreamElement{
		newTestMessageElement("user", "User 1"),
		newTestMessageElement("user", "User 2"),
	}

	idx := s.findLastAssistantElementIndex(elements)

	assert.Equal(t, -1, idx)
}

func TestArenaAssertionStage_ExtractTurnMessages(t *testing.T) {
	s := NewArenaAssertionStage(nil)

	messages := []types.Message{
		{Role: "user", Content: "User 1", Source: "statestore"},
		{Role: "assistant", Content: "Assistant 1", Source: "statestore"},
		{Role: "user", Content: "User 2", Source: ""},
		{Role: "assistant", Content: "Assistant 2", Source: ""},
	}

	turnMessages := s.extractTurnMessages(messages)

	// Should only include messages not from statestore
	require.Len(t, turnMessages, 2)
	assert.Equal(t, "User 2", turnMessages[0].Content)
	assert.Equal(t, "Assistant 2", turnMessages[1].Content)
}

func TestArenaAssertionStage_BuildWhenParams(t *testing.T) {
	s := NewArenaAssertionStage(nil)

	configParams := map[string]interface{}{
		"custom_param": "custom_value",
	}
	turnMessages := []types.Message{
		{Role: "assistant", Content: "Response"},
	}
	allMessages := []types.Message{
		{Role: "user", Content: "Hello"},
		{Role: "assistant", Content: "Response"},
	}
	metadata := map[string]interface{}{
		"test_key": "test_value",
	}

	params := s.buildWhenParams(configParams, turnMessages, allMessages, metadata)

	assert.Equal(t, "custom_value", params["custom_param"])
	assert.NotNil(t, params["_turn_messages"])
	assert.NotNil(t, params["_execution_context_messages"])
	assert.NotNil(t, params["_metadata"])
	assert.NotNil(t, params["_assistant_message"])
}

func TestArenaAssertionStage_BuildWhenParams_NoAssistant(t *testing.T) {
	s := NewArenaAssertionStage(nil)

	turnMessages := []types.Message{
		{Role: "user", Content: "Hello"},
	}

	params := s.buildWhenParams(nil, turnMessages, turnMessages, nil)

	// Should not have assistant message
	_, hasAssistant := params["_assistant_message"]
	assert.False(t, hasAssistant)
}

func TestArenaAssertionStage_AttachResultsToMessage(t *testing.T) {
	s := NewArenaAssertionStage(nil)

	msg := &types.Message{
		Role:    "assistant",
		Content: "Response",
	}

	results := map[string]interface{}{
		"passed": true,
		"total":  1,
	}

	s.attachResultsToMessage(msg, results)

	require.NotNil(t, msg.Meta)
	assert.Equal(t, results, msg.Meta["assertions"])
}

func TestArenaAssertionStage_AttachResultsToMessage_NilMeta(t *testing.T) {
	s := NewArenaAssertionStage(nil)

	msg := &types.Message{
		Role:    "assistant",
		Content: "Response",
		Meta:    nil,
	}

	results := map[string]interface{}{
		"passed": true,
	}

	s.attachResultsToMessage(msg, results)

	require.NotNil(t, msg.Meta)
	assert.Equal(t, results, msg.Meta["assertions"])
}

func TestArenaAssertionStage_FilterAssertionsByWhen_Skips(t *testing.T) {
	// A when-condition that requires a tool call that never happened must be
	// skipped, and the matching assertion filtered out.
	configs := []assertions.AssertionConfig{
		{Type: "always", Message: "runs"},
		{Type: "gated", Message: "gated", When: &assertions.AssertionWhen{ToolCalled: "search"}},
	}
	s := NewArenaAssertionStage(configs)

	turnMessages := []types.Message{{Role: "assistant", Content: "Hello"}}
	filtered, skipped := s.filterAssertionsByWhen(turnMessages, turnMessages, nil)

	require.Len(t, filtered, 1)
	assert.Equal(t, "always", filtered[0].Type)
	require.Len(t, skipped, 1)
	skippedMap := skipped[0].(map[string]interface{})
	assert.Equal(t, "gated", skippedMap["type"])
	assert.Equal(t, true, skippedMap["skipped"])
}

func TestArenaAssertionStage_FilterAssertionsByWhen_AllRun(t *testing.T) {
	configs := []assertions.AssertionConfig{
		{Type: "a"},
		{Type: "b"},
	}
	s := NewArenaAssertionStage(configs)

	turnMessages := []types.Message{{Role: "assistant", Content: "Hello"}}
	filtered, skipped := s.filterAssertionsByWhen(turnMessages, turnMessages, nil)

	require.Len(t, filtered, 2)
	assert.Empty(t, skipped)
}

func TestBuildSingleAssertionResult_ConfigOverride(t *testing.T) {
	cr := assertions.ConversationValidationResult{
		Type:    "pack_eval:handler",
		Passed:  false,
		Message: "handler explanation",
		Details: map[string]interface{}{"score": 0.2},
	}
	cfg := &assertions.AssertionConfig{
		Type:    "toxicity",
		Message: "must not be toxic",
		Params:  map[string]interface{}{"threshold": 0.5},
	}

	resultMap, displayType := buildSingleAssertionResult(cr, cfg)

	assert.Equal(t, "toxicity", displayType)
	assert.Equal(t, "toxicity", resultMap["type"])
	assert.Equal(t, "must not be toxic", resultMap["message"])
	details := resultMap["details"].(map[string]interface{})
	assert.Equal(t, "handler explanation", details["explanation"])
	cfgMap := resultMap["config"].(map[string]interface{})
	assert.Equal(t, "toxicity", cfgMap["type"])
}

func TestBuildSingleAssertionResult_NoConfig(t *testing.T) {
	cr := assertions.ConversationValidationResult{
		Type:    "handler",
		Passed:  true,
		Message: "ok",
	}

	resultMap, displayType := buildSingleAssertionResult(cr, nil)

	assert.Equal(t, "handler", displayType)
	assert.Equal(t, "ok", resultMap["message"])
	_, hasConfig := resultMap["config"]
	assert.False(t, hasConfig)
}

func TestBuildAssertionResults_PrependsSkipped(t *testing.T) {
	skipped := []interface{}{map[string]interface{}{"type": "skipped", "skipped": true}}
	convResults := []assertions.ConversationValidationResult{
		{Type: "fail", Passed: false, Message: "nope"},
	}
	filtered := []assertions.AssertionConfig{{Type: "fail", Message: "must pass"}}

	results, errs := buildAssertionResults(convResults, filtered, skipped)

	require.Len(t, results, 2)
	assert.Equal(t, "skipped", results[0].(map[string]interface{})["type"])
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Error(), "fail")
}

func TestBuildAssertionResults_SkippedPackEvalRaisesNoError(t *testing.T) {
	// The seam the bug actually crossed: a pack eval skipped by its `when`
	// precondition travels through ConvertEvalResults into buildAssertionResults,
	// where a false Passed became a validation error and failed the turn
	// (PromptKit #1931).
	convResults := assertions.ConvertEvalResults([]evals.EvalResult{
		{EvalID: "gated", Type: "contains", Skipped: true, SkipReason: "tool not called"},
	})
	filtered := []assertions.AssertionConfig{{Type: "contains", Message: "must pass"}}

	results, errs := buildAssertionResults(convResults, filtered, nil)

	require.Len(t, results, 1)
	assert.Empty(t, errs, "a skipped pack eval must not raise a validation error")
	assert.Equal(t, true, results[0].(map[string]interface{})["passed"])
}

func TestArenaAssertionStage_HandleMissingEvalRunner_NoConfigs(t *testing.T) {
	s := NewArenaAssertionStage(nil)
	msg := &types.Message{Role: "assistant", Content: "hi"}

	resultsMap, errs := s.handleMissingEvalRunner(msg)

	assert.Nil(t, errs)
	assert.Equal(t, true, resultsMap["passed"])
	assert.Equal(t, 0, resultsMap["total"])
}

func TestArenaAssertionStage_MultipleAssertions(t *testing.T) {
	assertionConfigs := []assertions.AssertionConfig{
		{Type: "pass1", Message: "First assertion"},
		{Type: "pass2", Message: "Second assertion"},
	}

	runner := &mockTurnEvalRunner{
		results: []evals.EvalResult{
			{
				Type:    "pass1",
				Score:   testutil.Ptr(1.0),
				Message: "First assertion",
				Value:   true,
				Details: map[string]any{"status": "passed"},
			},
			{
				Type:    "pass2",
				Score:   testutil.Ptr(1.0),
				Message: "Second assertion",
				Value:   true,
				Details: map[string]any{"status": "passed"},
			},
		},
	}

	s := NewArenaAssertionStage(assertionConfigs).WithTurnEvalRunner(runner, "test-session")

	inputs := []stage.StreamElement{
		newTestMessageElement("assistant", "Response"),
	}

	results := runStage(t, s, inputs)

	require.Len(t, results, 1)

	// Check assertions result
	assertionsResult := results[0].Message.Meta["assertions"].(map[string]interface{})
	assert.True(t, assertionsResult["passed"].(bool))
	assert.Equal(t, 2, assertionsResult["total"])
	assert.Equal(t, 0, assertionsResult["failed"])
}

func TestArenaAssertionStage_AllAssertionsRunOnFailure(t *testing.T) {
	// The eval runner runs all assertions at once (no fail-fast behavior).
	assertionConfigs := []assertions.AssertionConfig{
		{Type: "fail_first", Message: "Will fail"},
		{Type: "also_runs", Message: "Also runs"},
	}

	runner := &mockTurnEvalRunner{
		results: []evals.EvalResult{
			{
				Type:    "fail_first",
				Score:   testutil.Ptr(0.0),
				Message: "Will fail",
				Details: map[string]any{"status": "failed"},
			},
			{
				Type:    "also_runs",
				Score:   testutil.Ptr(1.0),
				Message: "Also runs",
				Value:   true,
				Details: map[string]any{"status": "passed"},
			},
		},
	}

	s := NewArenaAssertionStage(assertionConfigs).WithTurnEvalRunner(runner, "test-session")

	inputs := []stage.StreamElement{
		newTestMessageElement("assistant", "Response"),
	}

	input := make(chan stage.StreamElement, len(inputs))
	for _, elem := range inputs {
		input <- elem
	}
	close(input)

	output := make(chan stage.StreamElement, 100)
	ctx := context.Background()

	err := s.Process(ctx, input, output)

	// Should still fail because one assertion failed
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "validation failed")

	// Collect output elements
	var results []stage.StreamElement
	for elem := range output {
		results = append(results, elem)
	}

	// Should have the original element + error element
	// The first element should have assertions attached with both results
	require.GreaterOrEqual(t, len(results), 1)
	assertionsResult := results[0].Message.Meta["assertions"].(map[string]interface{})
	assert.Equal(t, 2, assertionsResult["total"])
	assert.Equal(t, 1, assertionsResult["failed"])
}

func TestReportConfig_PassThreshold(t *testing.T) {
	threshold := 0.8
	with := reportConfig(&assertions.AssertionConfig{Type: "min_length", PassThreshold: &threshold})
	assert.Equal(t, 0.8, with["pass_threshold"])

	without := reportConfig(&assertions.AssertionConfig{Type: "min_length"})
	_, has := without["pass_threshold"]
	assert.False(t, has, "an unset pass_threshold is omitted so the default applies")
}

func TestReportConfig_Message(t *testing.T) {
	got := reportConfig(&assertions.AssertionConfig{Type: "contains", Message: "mentions the window"})
	assert.Equal(t, "mentions the window", got["message"])
}

func TestArenaAssertionStage_AttachResults_KeepsEarlierResults(t *testing.T) {
	s := NewArenaAssertionStage(nil)
	first := map[string]interface{}{"type": "a", "passed": true}
	second := map[string]interface{}{"type": "b", "passed": false}
	original := map[string]interface{}{"assertions": map[string]interface{}{
		"results": []interface{}{first}, "passed": true, "total": 1, "failed": 0,
	}}
	msg := &types.Message{Role: "assistant", Meta: original}

	s.attachResultsToMessage(msg, map[string]interface{}{
		"results": []interface{}{second}, "passed": false, "total": 1, "failed": 1,
	})

	assert.Equal(t, map[string]interface{}{
		"results": []interface{}{first, second}, "passed": false, "total": 2, "failed": 1,
	}, msg.Meta["assertions"])
	assert.Equal(t, 1, original["assertions"].(map[string]interface{})["total"], "the stored message is not changed")
}
