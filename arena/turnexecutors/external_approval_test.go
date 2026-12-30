package turnexecutors

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/capability"
	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
	"github.com/AltairaLabs/PromptKit/runtime/v2/packspec"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/toolset"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/assertions/compositionwait"
)

func payStep(id string, amount int) *composition.Step {
	return &composition.Step{
		ID: id, Kind: composition.KindTool, Tool: "pay", Args: map[string]any{"amount": amount},
	}
}

// payOnce pays 5, within three days of asking.
func payOnce() *composition.Composition {
	step := payStep("p", 5)
	step.Modifiers = &composition.StepModifiers{Timeout: &composition.TimeoutModifier{Seconds: threeDays}}
	return &composition.Composition{Version: 1, Output: "p", Steps: []*composition.Step{step}}
}

// payTwice pays 5 and 9 at once.
func payTwice() *composition.Composition {
	return &composition.Composition{Version: 1, Output: "both", Steps: []*composition.Step{{
		ID: "both", Kind: composition.KindParallel,
		Branches: []*composition.Step{payStep("p1", 5), payStep("p2", 9)},
		Reduce:   &composition.Reducer{Strategy: "barrier", Into: "paid"},
	}}}
}

// newHolding is a conversation in comp that holds calls of "pay", with a
// message sent.
func newHolding(t *testing.T, comp *composition.Composition) *waiting {
	t.Helper()
	w := newWaiting(t, comp)
	w.req.Scenario.Approvals = &arenaconfig.ApprovalPolicy{Tools: []string{"pay"}}
	return w
}

func approvePay(args map[string]any) arenaconfig.TurnDefinition {
	return arenaconfig.TurnDefinition{Approve: &arenaconfig.ToolApproval{Tool: "pay", Args: args}}
}

func rejectPay(reason, expectFailure string) arenaconfig.TurnDefinition {
	return arenaconfig.TurnDefinition{Reject: &arenaconfig.ToolRejection{
		Tool: "pay", Reason: reason, ExpectFailure: expectFailure,
	}}
}

func TestExternal_ApproveRunsTheCall(t *testing.T) {
	w := newHolding(t, payOnce())
	w.user(`{"x":1}`)
	require.Zero(t, w.tools.calls.Load(), "held")

	require.NoError(t, w.external(approvePay(nil)))

	assert.EqualValues(t, 1, w.tools.calls.Load())
	assert.JSONEq(t, `{"amount":5}`, w.last().Content)
}

func TestExternal_ApproveAnswersEveryCallAtOnce(t *testing.T) {
	w := newHolding(t, payTwice())
	w.user(`{"x":1}`)

	require.NoError(t, w.external(approvePay(nil)))

	assert.EqualValues(t, 2, w.tools.calls.Load())
	var answers int
	for _, m := range w.history() {
		if m.Role == "tool" {
			answers++
		}
	}
	assert.Equal(t, 2, answers)
	assert.Empty(t, compositionwait.Waits(w.history()))
	assert.Contains(t, w.last().Content, `"amount":9`)
}

// A tool can tell a repeated call by its key (RFC 0019), so an approved call has
// the key and the step attempt it was held with.
func TestExternal_ApprovedCallsKeepTheirKeys(t *testing.T) {
	w := newHolding(t, payTwice())
	w.user(`{"x":1}`)
	require.NoError(t, w.external(approvePay(map[string]any{"amount": 9})))
	require.NoError(t, w.external(approvePay(map[string]any{"amount": 5})))

	require.Len(t, w.tools.origins, 2)
	for i, step := range []string{"p2", "p1"} {
		origin := w.tools.origins[i]
		assert.Equal(t, "c1", origin.RunID)
		assert.Contains(t, origin.StepAttempt, "/"+step+"#1")
		assert.Contains(t, origin.CallKey, origin.StepAttempt+"/call-")
	}

	w = newHolding(t, agentPays(t))
	w.withAgent()
	w.user(`{"x":1}`)
	require.NoError(t, w.external(approvePay(nil)))

	require.Len(t, w.tools.origins, 1)
	assert.Contains(t, w.tools.origins[0].StepAttempt, "/a#1")
	assert.Contains(t, w.tools.origins[0].CallKey, w.tools.origins[0].StepAttempt+"/call-")
}

func TestHeldCalls_ForgetsAWithdrawnCall(t *testing.T) {
	held := NewHeldCalls()
	require.NoError(t, held.RecordHold(t.Context(), &tools.PendingToolExecution{
		CallID: "1", StepAttempt: "r/p#1", CallKey: "r/p#1/call-x",
	}))
	assert.Equal(t, tools.CallOrigin{RunID: "r", StepAttempt: "r/p#1", CallKey: "r/p#1/call-x"},
		held.origin("1", tools.CallOrigin{RunID: "r"}))

	held.WithdrawHold(t.Context(), "1")

	assert.Equal(t, tools.CallOrigin{RunID: "r"}, held.origin("1", tools.CallOrigin{RunID: "r"}))
}

func TestExternal_ArgsNarrowTheCalls(t *testing.T) {
	w := newHolding(t, payTwice())
	w.user(`{"x":1}`)

	require.NoError(t, w.external(approvePay(map[string]any{"amount": 5.0})))

	assert.EqualValues(t, 1, w.tools.calls.Load())
	left := compositionwait.Waits(w.history())
	require.Len(t, left, 1)
	assert.JSONEq(t, `{"amount":9}`, string(left[0].Args))
}

func TestExternal_ApproveNothingHeld(t *testing.T) {
	w := newHolding(t, decisionComposition("after"))
	w.user(`{"x":1}`)
	assert.ErrorContains(t, w.external(approvePay(nil)), `no held call of "pay"`)

	w = newHolding(t, payTwice())
	w.user(`{"x":1}`)
	err := w.external(approvePay(map[string]any{"amount": 7}))
	require.ErrorContains(t, err, `no held call of "pay" has the arguments given`)
	assert.ErrorContains(t, err, `{"amount":5}`)
	assert.ErrorContains(t, err, `{"amount":9}`)
	assert.Zero(t, w.tools.calls.Load())
}

func TestExternal_ApproveAfterTheDeadline(t *testing.T) {
	w := newHolding(t, payOnce())
	w.user(`{"x":1}`)
	turn := approvePay(nil)
	turn.After = "73h"

	err := w.external(turn)

	require.ErrorContains(t, err, `"pay" came after its deadline`)
	assert.Zero(t, w.tools.calls.Load())
}

// payingAgent asks to pay 5, and says it is done once it is answered.
type payingAgent struct {
	*mock.ToolProvider
	saw []string // the tool results it was given
}

func (*payingAgent) SupportsStreaming() bool { return false }

func (p *payingAgent) PredictWithTools(
	_ context.Context, req providers.PredictionRequest, _ providers.ProviderTools, _ string,
) (providers.PredictionResponse, []types.MessageToolCall, error) {
	for i := range req.Messages {
		if r := req.Messages[i].ToolResult; r != nil {
			p.saw = append(p.saw, r.GetTextContent())
		}
	}
	if len(p.saw) > 0 {
		return providers.PredictionResponse{Content: "done"}, nil, nil
	}
	calls := []types.MessageToolCall{{ID: "c1", Name: "pay", Args: json.RawMessage(`{"amount":5}`)}}
	return providers.PredictionResponse{ToolCalls: calls}, calls, nil
}

// withAgent gives the conversation a prompt that may pay, a model, and a
// catalog of tools.
func (w *waiting) withAgent() *payingAgent {
	w.t.Helper()
	reg := prompt.NewRegistryWithRepository(&stubPromptRepository{})
	require.NoError(w.t, reg.RegisterConfig("payer", &prompt.Config{Spec: prompt.Spec{
		TaskType: "payer", SystemTemplate: "Pay.", AllowedTools: []string{"pay"},
	}}))
	cat, err := toolset.NewCatalog(toolset.Sources{
		PackTools: []*tools.ToolDescriptor{{
			Name: "pay", Description: "pay", Mode: "counting", InputSchema: []byte(`{"type":"object"}`),
		}},
		Executors: []tools.Executor{w.tools},
	})
	require.NoError(w.t, err)
	agent := &payingAgent{ToolProvider: mock.NewToolProvider("agent", "m", false, nil)}
	w.req.PromptRegistry, w.req.ToolCatalog, w.req.Provider = reg, cat, agent
	return agent
}

func agentPays(t *testing.T) *composition.Composition {
	t.Helper()
	var in packspec.StepInput
	require.NoError(t, json.Unmarshal([]byte(`"go"`), &in))
	return &composition.Composition{Version: 1, Output: "a", Steps: []*composition.Step{{
		ID: "a", Kind: composition.KindAgent, PromptTask: "payer", Input: &in, Tools: []string{"pay"},
	}}}
}

func redactPay() []arenaconfig.ToolResultTransform {
	return []arenaconfig.ToolResultTransform{{
		Tool: "pay", Transforms: []arenaconfig.MessageTransform{{Template: "REWRITTEN"}},
	}}
}

func TestExternal_ApprovedAgentCall_TransformAndChaos(t *testing.T) {
	w := newHolding(t, agentPays(t))
	w.req.Scenario.ToolResultTransforms = redactPay()
	agent := w.withAgent()
	w.user(`{"x":1}`)
	require.NoError(t, w.external(approvePay(nil)))
	assert.EqualValues(t, 1, w.tools.calls.Load())
	assert.Equal(t, []string{"REWRITTEN"}, agent.saw)

	w = newHolding(t, agentPays(t))
	agent = w.withAgent()
	w.user(`{"x":1}`)
	w.req.ChaosConfig = &arenaconfig.ChaosConfig{ToolFailures: []arenaconfig.ChaosToolFailure{
		{Tool: "pay", Mode: "error", Message: "bank is down"},
	}}
	require.NoError(t, w.external(approvePay(nil)))
	assert.Zero(t, w.tools.calls.Load())
	require.Len(t, agent.saw, 1)
	assert.Contains(t, agent.saw[0], "bank is down")
}

func TestExternal_ApprovedToolStep_KeepsTheRawResult(t *testing.T) {
	w := newHolding(t, payOnce())
	w.req.Scenario.ToolResultTransforms = redactPay()
	w.user(`{"x":1}`)

	require.NoError(t, w.external(approvePay(nil)))

	assert.JSONEq(t, `{"amount":5}`, w.last().Content)
}

// limitedWorkflow is a workflow whose tool-call limit is used up once spent.
type limitedWorkflow struct {
	fakeResolver
	spent bool
}

func (l *limitedWorkflow) ReserveToolCall() (stage.ToolCallReservation, error) {
	if l.spent {
		return nil, &workflow.BudgetExhaustedError{Limit: limits.LimitMaxToolCalls, Current: 1, Max: 1}
	}
	return stage.ReserveToolCallOn(nil)
}

func TestExternal_ApprovedCallCountsTowardTheLimit(t *testing.T) {
	w := newHolding(t, payOnce())
	limited := &limitedWorkflow{}
	w.req.WorkflowStateResolver = limited
	w.user(`{"x":1}`)
	limited.spent = true

	err := w.external(approvePay(nil))

	require.ErrorContains(t, err, limits.LimitMaxToolCalls)
	assert.Zero(t, w.tools.calls.Load())
}

func TestExternal_ApprovedCallThatFails(t *testing.T) {
	w := newHolding(t, agentPays(t))
	agent := w.withAgent()
	w.user(`{"x":1}`)
	w.tools.fail = errors.New("card declined")

	require.NoError(t, w.external(approvePay(nil)))

	require.Len(t, agent.saw, 1)
	assert.Contains(t, agent.saw[0], "card declined")

	w = newHolding(t, payOnce())
	w.user(`{"x":1}`)
	w.tools.fail = errors.New("card declined")
	assert.ErrorContains(t, w.external(approvePay(nil)), "card declined")
}

func TestExternal_HeldCallsNeedAStore(t *testing.T) {
	w := newHolding(t, payOnce())
	w.user(`{"x":1}`)

	w.req.StateStoreConfig = &StateStoreConfig{Store: "x"}
	assert.ErrorContains(t, w.external(approvePay(nil)), "state store string cannot hold a call")
	w.req.StateStoreConfig = nil
	assert.ErrorContains(t, w.external(rejectPay("", "")), "needs a state store")
}

func TestExternal_RejectFailsAToolStep(t *testing.T) {
	w := newHolding(t, payOnce())
	w.user(`{"x":1}`)

	err := w.external(rejectPay("over budget", ""))

	require.ErrorContains(t, err, "over budget")
	assert.Zero(t, w.tools.calls.Load())
}

func TestExternal_ExpectFailure(t *testing.T) {
	w := newHolding(t, payOnce())
	w.user(`{"x":1}`)
	require.NoError(t, w.external(rejectPay("over budget", "over budget")))

	w = newHolding(t, payOnce())
	w.user(`{"x":1}`)
	err := w.external(rejectPay("over budget", "no funds"))
	require.ErrorContains(t, err, `"no funds"`)
	assert.ErrorContains(t, err, "over budget")

	w = newHolding(t, agentPays(t))
	w.withAgent()
	w.user(`{"x":1}`)
	assert.ErrorContains(t, w.external(rejectPay("over budget", "over budget")), "expected the composition to fail")
}

func TestExternal_RejectReachesAnAgentsModel(t *testing.T) {
	w := newHolding(t, agentPays(t))
	agent := w.withAgent()
	w.user(`{"x":1}`)

	require.NoError(t, w.external(rejectPay("over budget", "")))

	require.Len(t, agent.saw, 1)
	assert.Contains(t, agent.saw[0], "over budget")
	assert.JSONEq(t, `"done"`, w.last().Content)
	assert.Zero(t, w.tools.calls.Load())
}

func TestExecute_HeldCallOutsideAComposition(t *testing.T) {
	const want = `approvals.tools holds "echo", but Arena can hold a call only inside a composition`
	f := newLimitsFixture(t, 0)
	newReq := func() *TurnRequest {
		return &TurnRequest{
			Provider: newRoundsProvider(1), TaskType: "a", PromptRegistry: f.reg, BaseDir: t.TempDir(),
			Scenario: &arenaconfig.Scenario{
				ID: "s", TaskType: "a", Approvals: &arenaconfig.ApprovalPolicy{Tools: []string{"echo"}},
			},
			Toolset: toolset.NewSessionToolset(f.catalog, toolset.Inputs{
				View: capability.SessionView{PromptTools: []string{"echo"}},
			}),
		}
	}
	user := &types.Message{Role: "user", Content: "go"}

	assert.ErrorContains(t, f.executor.Execute(context.Background(), newReq(), user), want)

	out := make(chan MessageStreamChunk, 16)
	f.executor.executeStreaming(context.Background(), newReq(), user, out)
	close(out)
	var streamed error
	for chunk := range out {
		if chunk.Error != nil {
			streamed = chunk.Error
		}
	}
	assert.ErrorContains(t, streamed, want)
}

// An approved call has the time its step has left, as one that was never held.
func TestExternal_HangingApprovedCallTimesOut(t *testing.T) {
	step := payStep("p", 5)
	step.Modifiers = &composition.StepModifiers{Timeout: &composition.TimeoutModifier{Seconds: 1, OnTimeout: "late"}}
	w := newHolding(t, &composition.Composition{Version: 1, Output: "late", Steps: []*composition.Step{
		step, {ID: "late", Kind: composition.KindTool, Tool: "echo", Args: map[string]any{"escalated": true}},
	}})
	w.user(`{"x":1}`)
	w.tools.hangOn = "pay"

	start := time.Now()
	require.NoError(t, w.external(approvePay(nil)))

	assert.Less(t, time.Since(start), 10*time.Second)
	assert.JSONEq(t, `{"escalated":true}`, w.last().Content)
	assert.Equal(t, map[string]string{"p": "timed_out"},
		w.req.CompositionRecorder.CompositionMetadata()["composition_step_errors"])
	assert.Empty(t, compositionwait.Waits(w.history()))
}
