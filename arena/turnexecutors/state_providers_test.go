package turnexecutors

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"
)

// fakeResolver returns a fixed handoff and records the tool-call bookkeeping
// forwarded to it.
type fakeResolver struct {
	handoff  stage.Handoff
	recorded int
}

func (f *fakeResolver) ResolveCurrentState(context.Context) (stage.Handoff, error) {
	return f.handoff, nil
}
func (f *fakeResolver) CurrentStateMeta() map[string]any { return nil }
func (f *fakeResolver) RecordToolCalls(n int)            { f.recorded += n }
func (f *fakeResolver) CheckToolCall(int) error          { return nil }
func (f *fakeResolver) ReserveToolCall() (stage.ToolCallReservation, error) {
	return stage.ReserveToolCallOn(nil)
}

// bareResolver has no tool-call bookkeeping.
type bareResolver struct{ stage.WorkflowStateResolver }

func handoffTo(t *testing.T, task string, req *TurnRequest) *stage.HandoffCall {
	t.Helper()
	inner := &fakeResolver{handoff: stage.Handoff{Valid: true, PromptTask: task}}
	wrapped := withStateProviders(inner, req, prompt.CallParams{MaxTokens: 64})
	h, err := wrapped.ResolveCurrentState(context.Background())
	require.NoError(t, err)
	return h.Call
}

// A handoff carries the destination prompt's provider, with the turn's own
// sampling parameters; a destination whose prompt names none goes back to the
// run's provider.
func TestStateProviders_HandoffCarriesThePromptsProvider(t *testing.T) {
	run := mock.NewProvider("run", "m", false)
	drafter := mock.NewProvider("drafter-model", "m", false)
	req := &TurnRequest{
		Provider: drafter, RunProvider: run,
		PromptCallProviders: map[string]providers.Provider{"reply": drafter},
	}

	call := handoffTo(t, "reply", req)
	require.NotNil(t, call)
	assert.Same(t, drafter, call.Provider)
	assert.Equal(t, 64, call.Params.MaxTokens)

	call = handoffTo(t, "intake", req)
	require.NotNil(t, call)
	assert.Same(t, run, call.Provider, "a prompt naming no provider runs on the run's")
}

// What the wrapper leaves alone: no handoff, no prompt task, or a call the
// resolver already chose.
func TestStateProviders_LeavesOtherHandoffsAlone(t *testing.T) {
	drafter := mock.NewProvider("drafter-model", "m", false)
	req := &TurnRequest{PromptCallProviders: map[string]providers.Provider{"reply": drafter}}
	chosen := &stage.HandoffCall{Provider: mock.NewProvider("chosen", "m", false)}

	for name, h := range map[string]stage.Handoff{
		"invalid":  {Valid: false, PromptTask: "reply"},
		"no task":  {Valid: true},
		"has call": {Valid: true, PromptTask: "reply", Call: chosen},
	} {
		got, err := withStateProviders(&fakeResolver{handoff: h}, req, prompt.CallParams{}).
			ResolveCurrentState(context.Background())
		require.NoError(t, err, name)
		assert.Equal(t, h.Call, got.Call, name)
	}
}

// The runtime type-asserts the resolver for its tool-call bookkeeping, so the
// wrapper passes it through; with nothing to route, there is no wrapper.
func TestStateProviders_WrapsOnlyWhenThereIsSomethingToRoute(t *testing.T) {
	inner := &fakeResolver{}
	req := &TurnRequest{PromptCallProviders: map[string]providers.Provider{"reply": mock.NewProvider("d", "m", false)}}

	wrapped := withStateProviders(inner, req, prompt.CallParams{})
	rec, ok := wrapped.(stage.ToolCallRecorder)
	require.True(t, ok, "the wrapper keeps the recorder")
	rec.RecordToolCalls(3)
	assert.Equal(t, 3, inner.recorded)
	_, ok = wrapped.(stage.ToolCallReserver)
	assert.True(t, ok, "the wrapper keeps the reserver")
	_, ok = wrapped.(stage.ToolCallLimiter)
	assert.True(t, ok, "the wrapper keeps the limiter")

	assert.Same(t, inner, withStateProviders(inner, &TurnRequest{}, prompt.CallParams{}),
		"no prompt names a provider")
	bare := bareResolver{inner}
	assert.Equal(t, bare, withStateProviders(bare, req, prompt.CallParams{}),
		"a resolver without the bookkeeping is not wrapped, so nothing is hidden")
}
