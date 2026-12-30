package turnexecutors

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"
)

const threeDays = 3 * 24 * 60 * 60

// countingExecutor returns its arguments, and counts its calls.
type countingExecutor struct {
	calls  atomic.Int32
	hang   bool
	hangOn string // the tool that hangs, when only one does
	fail   error

	mu      sync.Mutex
	origins []tools.CallOrigin // of each call
}

func (*countingExecutor) Name() string { return "counting" }
func (c *countingExecutor) Execute(
	ctx context.Context, d *tools.ToolDescriptor, args json.RawMessage,
) (json.RawMessage, error) {
	c.calls.Add(1)
	if c.hang || c.hangOn == d.Name {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return args, c.fail
}

func (c *countingExecutor) ExecuteCall(
	ctx context.Context, d *tools.ToolDescriptor, call tools.ToolCall,
) (json.RawMessage, []types.ContentPart, error) {
	c.mu.Lock()
	c.origins = append(c.origins, call.Origin)
	c.mu.Unlock()
	raw, err := c.Execute(ctx, d, call.Args)
	return raw, nil, err
}

// waiting is a conversation in a composition that waits.
type waiting struct {
	t     *testing.T
	store *statestore.ArenaStateStore
	now   time.Time
	req   TurnRequest
	exec  *ExternalExecutor
	tools *countingExecutor
}

// newWaiting is a conversation whose composition is comp. A step's
// payload_schema is decision.json, which needs a boolean "approved".
func newWaiting(t *testing.T, comp *composition.Composition) *waiting {
	t.Helper()
	w := &waiting{
		t: t, store: statestore.NewArenaStateStore(), tools: &countingExecutor{},
		now: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	reg := tools.NewRegistry()
	for _, name := range []string{"echo", "pay"} {
		require.NoError(t, reg.Register(&tools.ToolDescriptor{
			Name: name, Description: name, Mode: "counting", InputSchema: json.RawMessage(`{"type":"object"}`),
		}))
	}
	reg.RegisterExecutor(w.tools)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "decision.json"), []byte(
		`{"type":"object","properties":{"approved":{"type":"boolean"}},"required":["approved"]}`), 0o600))
	bus := events.NewEventBus()
	t.Cleanup(bus.Close)
	w.req = TurnRequest{
		Provider: &mockNonMockProvider{}, Scenario: &arenaconfig.Scenario{ID: "x"}, ActiveComposition: comp,
		BaseDir: dir, ConversationID: "c1", RunID: "c1", EventBus: bus,
		CompositionRecorder: stage.NewCompositionRecorder(),
		StateStoreConfig:    &StateStoreConfig{Store: w.store},
		HeldCalls:           NewHeldCalls(),
		Now:                 func() time.Time { return w.now },
	}
	w.exec = NewExternalExecutor(NewPipelineExecutor(reg, nil))
	return w
}

// user sends a message, which starts a run of the composition.
func (w *waiting) user(content string) {
	w.t.Helper()
	w.req.CompositionRecorder.Reset()
	require.NoError(w.t, w.exec.pipelineExecutor.Execute(
		context.Background(), &w.req, &types.Message{Role: "user", Content: content}))
}

// external runs an external turn, as the engine does.
func (w *waiting) external(turn arenaconfig.TurnDefinition) error {
	w.t.Helper()
	d, err := turn.AfterDuration()
	require.NoError(w.t, err)
	w.now = w.now.Add(d)
	req := w.req
	req.External = &turn
	return w.exec.ExecuteTurn(context.Background(), req)
}

func (w *waiting) history() []types.Message {
	w.t.Helper()
	state, err := w.store.Load(context.Background(), "c1")
	require.NoError(w.t, err)
	return state.Messages
}

func (w *waiting) last() *types.Message {
	h := w.history()
	return &h[len(h)-1]
}

// waitsFor returns the paths of the steps that wait for an event.
func (w *waiting) waitsFor() []string {
	var steps []string
	for _, s := range w.last().WaitingSteps() {
		steps = append(steps, s.StepID)
	}
	return steps
}

func decision(payload string) *arenaconfig.ExternalEvent {
	var v any
	if err := json.Unmarshal([]byte(payload), &v); err != nil {
		panic(err)
	}
	return &arenaconfig.ExternalEvent{Name: "decision", Payload: v}
}

// decisionComposition waits three days for a decision, then echoes it. Without
// one it escalates. output is the step whose output is the composition's.
func decisionComposition(output string) *composition.Composition {
	return &composition.Composition{Version: 1, Output: output, Steps: []*composition.Step{
		{
			ID: "wait", Kind: composition.KindAwaitEvent, Event: "decision", PayloadSchema: "decision.json",
			Modifiers: &composition.StepModifiers{
				Timeout: &composition.TimeoutModifier{Seconds: threeDays, OnTimeout: "late"},
			},
		},
		{
			ID: "after", Kind: composition.KindTool, Tool: "echo", DependsOn: []string{"wait"},
			Args: map[string]any{"got": "${wait.output}"},
		},
		{ID: "late", Kind: composition.KindTool, Tool: "echo", Args: map[string]any{"escalated": true}},
	}}
}

func TestExternal_EventResumes(t *testing.T) {
	w := newWaiting(t, decisionComposition("after"))
	w.user(`{"x":1}`)
	require.Equal(t, []string{"wait"}, w.waitsFor())

	require.NoError(t, w.external(arenaconfig.TurnDefinition{After: "48h", Event: decision(`{"approved":true}`)}))

	assert.JSONEq(t, `{"got":{"approved":true}}`, w.last().Content)
	assert.EqualValues(t, 1, w.tools.calls.Load())
}

func TestExternal_BadPayloadFailsTheTurn(t *testing.T) {
	w := newWaiting(t, decisionComposition("after"))
	w.user(`{"x":1}`)

	err := w.external(arenaconfig.TurnDefinition{Event: decision(`{"approved":"yes"}`)})

	require.ErrorContains(t, err, `event "decision" was rejected`)
	assert.ErrorContains(t, err, "does not conform")
	assert.Zero(t, w.tools.calls.Load())
}

func TestExternal_ExpectedRejectionPasses(t *testing.T) {
	w := newWaiting(t, decisionComposition("after"))
	w.user(`{"x":1}`)
	event := decision(`{"approved":"yes"}`)
	event.Expect = arenaconfig.EventExpectRejected

	require.NoError(t, w.external(arenaconfig.TurnDefinition{Event: event}))

	assert.Equal(t, []string{"wait"}, w.waitsFor())
}

func TestExternal_UnexpectedAcceptanceFails(t *testing.T) {
	w := newWaiting(t, decisionComposition("after"))
	w.user(`{"x":1}`)
	event := decision(`{"approved":true}`)
	event.Expect = arenaconfig.EventExpectRejected

	err := w.external(arenaconfig.TurnDefinition{Event: event})

	assert.ErrorContains(t, err, "was accepted, but the turn expects it to be rejected")
}

func TestExternal_RepeatedDeliveryIsAcceptedOnce(t *testing.T) {
	comp := decisionComposition("again")
	comp.Steps = append(comp.Steps, &composition.Step{
		ID: "again", Kind: composition.KindAwaitEvent, Event: "decision", PayloadSchema: "decision.json",
		DependsOn: []string{"after"},
	})
	w := newWaiting(t, comp)
	w.user(`{"x":1}`)
	event := decision(`{"approved":true}`)
	event.ID = "d1"

	require.NoError(t, w.external(arenaconfig.TurnDefinition{Event: event}))
	require.NoError(t, w.external(arenaconfig.TurnDefinition{Event: event}))

	assert.EqualValues(t, 1, w.tools.calls.Load())
	assert.Equal(t, []string{"again"}, w.waitsFor(), "the repeat is not taken for the next event")
}

func TestExternal_DeadlinePasses(t *testing.T) {
	w := newWaiting(t, decisionComposition("late"))
	w.user(`{"x":1}`)

	require.NoError(t, w.external(arenaconfig.TurnDefinition{After: "71h"}))
	require.Equal(t, []string{"wait"}, w.waitsFor(), "the deadline has not come")
	require.NoError(t, w.external(arenaconfig.TurnDefinition{After: "2h"}))

	assert.JSONEq(t, `{"escalated":true}`, w.last().Content)
}

func TestExternal_LateEventIsRejected(t *testing.T) {
	w := newWaiting(t, decisionComposition("late"))
	w.user(`{"x":1}`)
	event := decision(`{"approved":true}`)
	event.Expect = arenaconfig.EventExpectRejected

	require.NoError(t, w.external(arenaconfig.TurnDefinition{After: "73h", Event: event}))

	assert.JSONEq(t, `{"escalated":true}`, w.last().Content)
}

func TestExternal_EventForAnAbandonedRun(t *testing.T) {
	comp := decisionComposition("again")
	comp.Steps = append(comp.Steps, &composition.Step{
		ID: "again", Kind: composition.KindAwaitEvent, Event: "decision", PayloadSchema: "decision.json",
		DependsOn: []string{"after"},
	})
	w := newWaiting(t, comp)
	w.user(`{"x":1}`)
	event := decision(`{"approved":true}`)
	event.ID = "d1"
	require.NoError(t, w.external(arenaconfig.TurnDefinition{Event: event}))

	w.user(`{"x":2}`)
	require.NoError(t, w.external(arenaconfig.TurnDefinition{Event: event}))

	assert.Equal(t, []string{"wait"}, w.waitsFor(), "the second run was not given the first one's event")
	assert.EqualValues(t, 1, w.tools.calls.Load())
}

func TestExternal_NothingWaits(t *testing.T) {
	w := newWaiting(t, decisionComposition("after"))
	w.user(`{"x":1}`)
	require.NoError(t, w.external(arenaconfig.TurnDefinition{Event: decision(`{"approved":true}`)}))

	err := w.external(arenaconfig.TurnDefinition{Event: decision(`{"approved":true}`)})

	assert.ErrorContains(t, err, "no step waits for")
}

func TestExternal_HangingToolIsCutByRealTime(t *testing.T) {
	w := newWaiting(t, &composition.Composition{Version: 1, Output: "wait", Steps: []*composition.Step{
		{
			ID: "slow", Kind: composition.KindTool, Tool: "pay", Args: map[string]any{},
			Modifiers: &composition.StepModifiers{Timeout: &composition.TimeoutModifier{Seconds: 1, OnTimeout: "wait"}},
		},
		{ID: "wait", Kind: composition.KindAwaitEvent, Event: "decision", PayloadSchema: "decision.json"},
	}})
	w.tools.hang = true

	start := time.Now()
	w.user(`{"x":1}`)

	assert.Less(t, time.Since(start), 10*time.Second)
	assert.Equal(t, []string{"wait"}, w.waitsFor())
	assert.Equal(t, map[string]string{"slow": "timed_out"},
		w.req.CompositionRecorder.CompositionMetadata()["composition_step_errors"])
}

func TestExternal_ForeachItem(t *testing.T) {
	var comp composition.Composition
	require.NoError(t, json.Unmarshal([]byte(`{"version":1,"output":"approvals","steps":[
		{"id":"approvals","kind":"foreach","items":"${input.services}","as":"service","key":"${service}",
		 "max_items":5,"reduce":{"strategy":"append","into":"decisions"},
		 "step":{"id":"one","kind":"await_event","event":"decision","payload_schema":"decision.json"}}]}`), &comp))
	w := newWaiting(t, &comp)
	w.user(`{"services":["api","web"]}`)
	require.ElementsMatch(t, []string{"approvals[api]", "approvals[web]"}, w.waitsFor())

	event := decision(`{"approved":true}`)
	require.ErrorContains(t, w.external(arenaconfig.TurnDefinition{Event: event}), "2 steps wait")
	event.Step = "approvals[web]"
	require.NoError(t, w.external(arenaconfig.TurnDefinition{Event: event}))

	assert.Equal(t, []string{"approvals[api]"}, w.waitsFor())
}

func TestExternal_Streamed(t *testing.T) {
	w := newWaiting(t, decisionComposition("after"))
	w.user(`{"x":1}`)
	stream := func(event *arenaconfig.ExternalEvent) []MessageStreamChunk {
		req := w.req
		req.External = &arenaconfig.TurnDefinition{Event: event}
		out, err := w.exec.ExecuteTurnStream(context.Background(), req)
		require.NoError(t, err)
		var chunks []MessageStreamChunk
		for c := range out {
			chunks = append(chunks, c)
		}
		return chunks
	}

	refused := stream(decision(`{"approved":"yes"}`))
	require.Len(t, refused, 1)
	assert.ErrorContains(t, refused[0].Error, `event "decision" was rejected`)

	done := stream(decision(`{"approved":true}`))
	require.Len(t, done, 1)
	require.NotNil(t, done[0].FinishReason)
	assert.Equal(t, "stop", *done[0].FinishReason)
	assert.JSONEq(t, `{"got":{"approved":true}}`, w.last().Content)
}

func TestExternal_CannotRun(t *testing.T) {
	event := &arenaconfig.TurnDefinition{Event: decision(`{"approved":true}`)}
	for name, tc := range map[string]struct {
		change func(*TurnRequest)
		want   string
	}{
		"nothing said":   {func(r *TurnRequest) { r.External = nil }, "needs TurnRequest.External"},
		"no composition": {func(r *TurnRequest) { r.ActiveComposition = nil }, "the conversation is not in one"},
		"no store":       {func(r *TurnRequest) { r.StateStoreConfig = nil }, "needs a state store"},
		"not a store": {func(r *TurnRequest) { r.StateStoreConfig = &StateStoreConfig{Store: "x"} },
			"state store string cannot keep a composition's events"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWaiting(t, decisionComposition("after"))
			w.user(`{"x":1}`)
			req := w.req
			req.External = event
			tc.change(&req)
			assert.ErrorContains(t, w.exec.ExecuteTurn(context.Background(), req), tc.want)
		})
	}
}

func TestTurnRequest_NowIsTheWallClockByDefault(t *testing.T) {
	assert.WithinDuration(t, time.Now(), (&TurnRequest{}).now(), time.Second)
}

func TestExternal_DeliveriesAfterTheRunHasFinished(t *testing.T) {
	refused := decision(`{"approved":true}`)
	refused.Expect = arenaconfig.EventExpectRejected
	repeated := decision(`{"approved":true}`)
	repeated.ID = "d1"
	for name, tc := range map[string]struct {
		output, want string
		finish       arenaconfig.TurnDefinition
		then         *arenaconfig.ExternalEvent
	}{
		"too late":        {"late", `{"escalated":true}`, arenaconfig.TurnDefinition{After: "73h"}, refused},
		"second approver": {"after", `{"got":{"approved":true}}`, arenaconfig.TurnDefinition{Event: repeated}, refused},
		"repeated":        {"after", `{"got":{"approved":true}}`, arenaconfig.TurnDefinition{Event: repeated}, repeated},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWaiting(t, decisionComposition(tc.output))
			w.user(`{"x":1}`)
			require.NoError(t, w.external(tc.finish))
			before := len(w.history())

			require.NoError(t, w.external(arenaconfig.TurnDefinition{Event: tc.then}))

			assert.Len(t, w.history(), before, "nothing was added")
			assert.JSONEq(t, tc.want, w.last().Content)
			assert.EqualValues(t, 1, w.tools.calls.Load())
		})
	}
}

func TestExternal_TimePassesAfterTheRunHasFinished(t *testing.T) {
	w := newWaiting(t, decisionComposition("after"))
	w.user(`{"x":1}`)
	require.NoError(t, w.external(arenaconfig.TurnDefinition{Event: decision(`{"approved":true}`)}))

	err := w.external(arenaconfig.TurnDefinition{After: "1h"})

	var verdict *UnmetExpectationError
	require.ErrorAs(t, err, &verdict)
	assert.EqualError(t, err, "the composition is not waiting, so there is nothing for the time to end")
}
