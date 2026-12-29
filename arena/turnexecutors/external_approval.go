package turnexecutors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/AltairaLabs/PromptKit/runtime/v2/hooks"
	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/statestore"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/toolset"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"

	"github.com/AltairaLabs/promptarena/v2/arena/assertions/compositionwait"
)

// defaultRejection is what a rejection without a reason says.
const defaultRejection = "rejected"

// approvalChecker holds the calls of the tools the scenario says need
// approval, or is nil when it names none.
func approvalChecker(req *TurnRequest) tools.ApprovalChecker {
	if req.Scenario == nil || req.Scenario.Approvals == nil {
		return nil
	}
	held := req.Scenario.Approvals.Tools
	return func(_ context.Context, _, name string, _ map[string]any) *tools.PendingToolInfo {
		if !slices.Contains(held, name) {
			return nil
		}
		return &tools.PendingToolInfo{
			Reason: "requires_approval", Message: name + " needs approval", ToolName: name,
		}
	}
}

// heldOutsideComposition is the error of a turn that ended on held calls no
// external turn could answer, or nil when it held none.
func heldOutsideComposition(req *TurnRequest, pending []tools.PendingToolExecution) error {
	if len(pending) == 0 || req.ActiveComposition != nil {
		return nil
	}
	return fmt.Errorf("approvals.tools holds %q, but Arena can hold a call only inside a composition",
		pending[0].ToolName)
}

// heldCalls returns the calls of tool that the conversation's composition
// holds, narrowed to those whose arguments have the values in args.
func heldCalls(
	ctx context.Context, req *TurnRequest, tool string, args map[string]any,
) ([]compositionwait.Wait, error) {
	if !hasStateStore(req) {
		return nil, errors.New("answering a held call needs a state store")
	}
	store, ok := req.StateStoreConfig.Store.(statestore.Store)
	if !ok {
		return nil, fmt.Errorf("state store %T cannot hold a call", req.StateStoreConfig.Store)
	}
	history, err := conversationMessages(ctx, store, req.ConversationID)
	if err != nil {
		return nil, err
	}
	var matched []compositionwait.Wait
	var others []string
	for _, w := range compositionwait.Waits(history) {
		switch {
		case w.Tool != tool:
		case hasArgs(w.Args, args):
			matched = append(matched, w)
		default:
			others = append(others, string(w.Args))
		}
	}
	switch {
	case len(matched) > 0:
		return matched, nil
	case len(others) > 0:
		return nil, fmt.Errorf("no held call of %q has the arguments given; it is held with %s",
			tool, strings.Join(others, ", "))
	}
	return nil, fmt.Errorf("no held call of %q", tool)
}

// hasArgs reports whether a call's arguments have every value in want. Values
// are compared as JSON, so 5 equals 5.0.
func hasArgs(call json.RawMessage, want map[string]any) bool {
	if len(want) == 0 {
		return true
	}
	raw, err := json.Marshal(want)
	if err != nil {
		return false
	}
	var got, wanted map[string]any
	if json.Unmarshal(call, &got) != nil || json.Unmarshal(raw, &wanted) != nil {
		return false
	}
	for k, v := range wanted {
		if have, ok := got[k]; !ok || !reflect.DeepEqual(have, v) {
			return false
		}
	}
	return true
}

// approve runs the held calls an external turn approves, and returns their
// answers.
func (e *PipelineExecutor) approve(
	ctx context.Context, req *TurnRequest, tool string, args map[string]any,
) ([]types.Message, error) {
	calls, err := heldCalls(ctx, req, tool, args)
	if err != nil {
		return nil, err
	}
	now := req.now()
	for i := range calls {
		if d := calls[i].Deadline; !d.IsZero() && !now.Before(d) {
			return nil, fmt.Errorf("the approval of %q came after its deadline, %s", tool, d.Format(time.RFC3339))
		}
	}
	ctx = e.turnContext(ctx, req)
	run := &approvedCalls{
		req: req, registry: e.compositionRegistry(req), hooks: buildHookRegistry(req, nil),
		only: []string{tool},
	}
	answers := make([]types.Message, len(calls))
	for i := range calls {
		answers[i] = run.answer(ctx, &calls[i])
	}
	return answers, nil
}

// reject refuses the held calls an external turn rejects, and returns their
// answers.
func reject(
	ctx context.Context, req *TurnRequest, tool, reason string, args map[string]any,
) ([]types.Message, error) {
	calls, err := heldCalls(ctx, req, tool, args)
	if err != nil {
		return nil, err
	}
	if reason == "" {
		reason = defaultRejection
	}
	answers := make([]types.Message, len(calls))
	for i := range calls {
		result := types.NewTextToolResult(calls[i].CallID, tool, "Tool call rejected: "+reason)
		result.Error, result.ErrorType = reason, types.ToolErrorApproval
		answers[i] = types.NewToolResultMessage(result)
		answers[i].SetCallAnswer(&types.CallAnswer{Rejected: true})
	}
	return answers, nil
}

// approvedCalls runs calls that were held, as the step that made them would have.
type approvedCalls struct {
	req      *TurnRequest
	registry *tools.Registry
	hooks    *hooks.Registry
	only     []string
}

// answer runs one call. Whatever stops it is what the step is told.
func (a *approvedCalls) answer(ctx context.Context, held *compositionwait.Wait) types.Message {
	result, raw, err := a.run(ctx, held)
	if err != nil {
		result = tools.ErrorResult(held.CallID, held.Tool, err)
	}
	msg := types.NewToolResultMessage(result)
	msg.SetCallAnswer(&types.CallAnswer{
		Result: raw, Budget: errors.Is(err, limits.ErrBudgetExhausted), Limit: limits.ExhaustedLimit(err),
	})
	return msg
}

func (a *approvedCalls) run(
	ctx context.Context, held *compositionwait.Wait,
) (result types.MessageToolResult, raw json.RawMessage, err error) {
	hookReq := hooks.ToolRequest{Name: held.Tool, Args: held.Args, CallID: held.CallID}
	if d := a.hooks.RunBeforeToolExecution(ctx, hookReq); !d.Allow {
		return result, nil, errors.New(d.Reason)
	}
	slot, err := a.reserve()
	if err != nil {
		return result, nil, err
	}
	start := time.Now()
	done, err := a.execute(tools.WithCallID(ctx, held.CallID), held)
	if err != nil {
		slot.Release()
		return result, nil, err
	}
	slot.Confirm()
	switch done.Status {
	case tools.ToolStatusPending:
		return result, nil, fmt.Errorf("tool %q waits for a client, which Arena cannot give an answer from", held.Tool)
	case tools.ToolStatusFailed:
		result = types.NewTextToolResult(held.CallID, held.Tool, "Tool execution failed: "+done.Error)
		result.Error, result.ErrorType = done.Error, types.ToolErrorExecution
	case tools.ToolStatusComplete:
		told, err := tools.BuildModelResult(done.Content, done.Parts, tools.ModelResultOptions{
			ToolName: held.Tool, Indent: a.registry.IndentsResults(),
			Rewrite: func(text string) (string, error) { return a.hooks.RunToolResultRewriters(ctx, hookReq, text) },
		})
		if err != nil {
			return result, nil, err
		}
		result = types.NewTextToolResult(held.CallID, held.Tool, told.Text)
		if len(told.Parts) > 0 {
			result.Parts = told.Parts
		}
		raw = done.Content
	}
	result.Outputs = done.Outputs
	a.hooks.RunAfterToolExecution(ctx, hookReq, hooks.ToolResponse{
		Name: held.Tool, CallID: held.CallID, Content: result.GetTextContent(), Error: result.Error,
		LatencyMs: time.Since(start).Milliseconds(),
	})
	return result, raw, nil
}

// reserve takes the call's place in the workflow's tool-call limit.
func (a *approvedCalls) reserve() (stage.ToolCallReservation, error) {
	rec, _ := a.req.WorkflowStateResolver.(stage.ToolCallRecorder)
	return stage.ReserveToolCallOn(rec)
}

// execute runs the call on the catalog's entry for its tool, or on the
// registry by name, as a composition's step does.
func (a *approvedCalls) execute(ctx context.Context, held *compositionwait.Wait) (*tools.ToolExecutionResult, error) {
	call := tools.ToolCall{
		Name: held.Tool, Args: held.Args, ID: held.CallID, AnswerID: held.CallID,
		Origin: CallOriginFor(a.req.RunID, a.req.ConversationID),
	}
	if a.req.ToolCatalog != nil {
		entry, ok := toolset.NewStepToolset(a.req.ToolCatalog, toolset.StepInputs{
			StepTools: a.only, PromptTools: a.only, Scope: a.req.ToolScope, Executors: a.registry.Executors(),
		}).Lookup(held.Tool)
		if ok {
			return a.registry.ExecuteCallWith(ctx, entry.Descriptor, entry.Executor, call, nil)
		}
	}
	return a.registry.ExecuteCallAsyncAdmitted(ctx, call, nil)
}
