package compositionwait

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

var deadline = time.Date(2030, 1, 4, 0, 0, 0, 0, time.UTC)

// paused is the message that pauses a composition on steps and calls.
func paused(t *testing.T, steps []types.WaitingStep, calls ...types.MessageToolCall) types.Message {
	t.Helper()
	m := types.Message{Role: "assistant", ToolCalls: calls, Meta: map[string]any{types.MetaCompositionRun: "{}"}}
	if len(steps) > 0 {
		raw, err := json.Marshal(steps)
		require.NoError(t, err)
		m.Meta[types.MetaWaitingSteps] = string(raw)
	}
	if len(calls) > 0 {
		raw, err := json.Marshal(map[string]time.Time{calls[0].ID: deadline})
		require.NoError(t, err)
		m.Meta[types.MetaCallDeadlines] = string(raw)
	}
	return m
}

func answer(id string) types.Message {
	return types.NewToolResultMessage(types.NewTextToolResult(id, "pay", "ok"))
}

func approvalStep() []types.WaitingStep {
	return []types.WaitingStep{{StepID: "approval", Event: "release_approved", Deadline: deadline}}
}

func TestWaits(t *testing.T) {
	user := types.Message{Role: "user", Content: "hi"}
	five := types.MessageToolCall{ID: "a", Name: "pay", Args: json.RawMessage(`{"amount":5}`)}
	nine := types.MessageToolCall{ID: "b", Name: "pay", Args: json.RawMessage(`{"amount":9}`)}
	heldAgain := answer("a")
	heldAgain.Meta = map[string]any{types.MetaHeldAgain: true}
	fiveWaits := Wait{Tool: "pay", CallID: "a", Args: five.Args, Deadline: deadline}
	nineWaits := Wait{Tool: "pay", CallID: "b", Args: nine.Args}

	for name, tc := range map[string]struct {
		messages []types.Message
		want     []Wait
	}{
		"an event": {[]types.Message{user, paused(t, approvalStep())},
			[]Wait{{Step: "approval", Event: "release_approved", Deadline: deadline}}},
		"two calls":           {[]types.Message{user, paused(t, nil, five, nine)}, []Wait{fiveWaits, nineWaits}},
		"one call answered":   {[]types.Message{user, paused(t, nil, five, nine), answer("a")}, []Wait{nineWaits}},
		"held again":          {[]types.Message{user, paused(t, nil, five, nine), heldAgain}, []Wait{fiveWaits, nineWaits}},
		"ordinary tool call":  {[]types.Message{user, {Role: "assistant", ToolCalls: []types.MessageToolCall{five}}}, nil},
		"abandoned":           {[]types.Message{user, paused(t, approvalStep()), user}, nil},
		"finished":            {[]types.Message{user, paused(t, approvalStep()), {Role: "assistant", Content: "{}"}}, nil},
		"nothing said at all": {nil, nil},
		"every call answered": {[]types.Message{user, paused(t, nil, five), answer("a")}, nil},
		"an event and a call": {[]types.Message{user, paused(t, approvalStep(), nine)}, []Wait{{Step: "approval", Event: "release_approved", Deadline: deadline}, {Tool: "pay", CallID: "b", Args: nine.Args, Deadline: deadline}}},
	} {
		t.Run(name, func(t *testing.T) { assert.Equal(t, tc.want, Waits(tc.messages)) })
	}
}

func TestDescribe(t *testing.T) {
	assert.Equal(t, `event "release_approved" (step approval), approval of "pay"`,
		Describe([]Wait{{Step: "approval", Event: "release_approved"}, {Tool: "pay"}}))
}

func TestCompositionWaiting_Scores(t *testing.T) {
	both := []types.Message{paused(t, approvalStep(), types.MessageToolCall{ID: "a", Name: "pay"})}
	for name, tc := range map[string]struct {
		messages []types.Message
		params   map[string]any
		score    float64
		says     string
	}{
		"waiting":       {both, nil, 1, `waits for event "release_approved" (step approval)`},
		"not waiting":   {nil, nil, 0, "the composition is not waiting"},
		"step":          {both, map[string]any{"step": "approval"}, 1, "waits for"},
		"other step":    {both, map[string]any{"step": "sign"}, 0, `not for step "sign"`},
		"event":         {both, map[string]any{"event": "release_approved"}, 1, "waits for"},
		"other event":   {both, map[string]any{"event": "x"}, 0, `not for event "x"`},
		"tool":          {both, map[string]any{"tool": "pay"}, 1, "waits for"},
		"other tool":    {both, map[string]any{"tool": "ship"}, 0, `not for tool "ship"`},
		"step and tool": {both, map[string]any{"step": "approval", "tool": "pay"}, 0, "not for"},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := (&WaitingHandler{}).Eval(context.Background(), &evals.EvalContext{Messages: tc.messages}, tc.params)
			require.NoError(t, err)
			require.NotNil(t, res.Score, res.Error)
			assert.InDelta(t, tc.score, *res.Score, 0)
			assert.Contains(t, res.Explanation, tc.says)
		})
	}
	res, err := (&WaitingHandler{}).Eval(context.Background(), &evals.EvalContext{}, map[string]any{"step": 1})
	require.NoError(t, err)
	assert.Contains(t, res.Error, "step must be a string")
	assert.Nil(t, res.Score)
}

func TestCompositionStepError_Scores(t *testing.T) {
	meta := map[string]any{"composition_step_errors": map[string]string{"approval": "timed_out"}}
	for name, tc := range map[string]struct {
		params map[string]any
		score  float64
		says   string
	}{
		"same kind":  {map[string]any{"step": "approval", "kind": "timed_out"}, 1, `step "approval" ended with timed_out`},
		"other kind": {map[string]any{"step": "approval", "kind": "budget_exhausted"}, 0, `step "approval" ended with timed_out, want budget_exhausted`},
		"no error":   {map[string]any{"step": "merge", "kind": "timed_out"}, 0, `step "merge" ended without an error`},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := (&StepErrorHandler{}).Eval(context.Background(), &evals.EvalContext{Metadata: meta}, tc.params)
			require.NoError(t, err)
			require.NotNil(t, res.Score, res.Error)
			assert.InDelta(t, tc.score, *res.Score, 0)
			assert.Contains(t, res.Explanation, tc.says)
		})
	}
	for name, tc := range map[string]struct {
		params map[string]any
		want   string
	}{
		"no step":      {map[string]any{"kind": "timed_out"}, "step is required"},
		"no kind":      {map[string]any{"step": "a"}, "kind must be timed_out or budget_exhausted"},
		"unknown kind": {map[string]any{"step": "a", "kind": "late"}, "kind must be timed_out or budget_exhausted"},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := (&StepErrorHandler{}).Eval(context.Background(), &evals.EvalContext{Metadata: meta}, tc.params)
			require.NoError(t, err)
			assert.Contains(t, res.Error, tc.want)
			assert.Nil(t, res.Score)
		})
	}
}

func TestRegistered(t *testing.T) {
	registry := evals.NewEvalTypeRegistry()
	for _, name := range []string{"composition_waiting", "composition_step_error"} {
		h, err := registry.Get(name)
		require.NoError(t, err)
		assert.Equal(t, name, h.Type())
	}
}
