// Package compositionwait reads what a conversation's composition waits for
// (RFC 0019), and provides the composition_waiting and composition_step_error
// evals. It has no arena dependencies, so any package can use it.
package compositionwait

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// The eval types.
const (
	WaitingType   = "composition_waiting"
	StepErrorType = "composition_step_error"
)

// Params.
const (
	paramStep  = "step"
	paramEvent = "event"
	paramTool  = "tool"
	paramKind  = "kind"
)

// stepErrorsKey is the eval metadata PromptKit's composition recorder gives
// the kinds of error that steps ended with under, by step ID.
const stepErrorsKey = "composition_step_errors"

// Roles of messages.
const (
	roleUser      = "user"
	roleAssistant = "assistant"
	roleTool      = "tool"
)

// stepErrorKinds are the kinds of error a step's record tells apart.
var stepErrorKinds = []string{"timed_out", "budget_exhausted"}

// Wait is one thing a paused composition waits for: an event for a step, or an
// answer to a held tool call.
type Wait struct {
	// Step is the path of the step that waits for Event.
	Step, Event string
	// Tool, CallID and Args are the held call's.
	Tool, CallID string
	Args         json.RawMessage
	// Deadline is when the step's timeout runs out, zero without one.
	Deadline time.Time
}

func (w *Wait) String() string {
	if w.Event != "" {
		return fmt.Sprintf("event %q (step %s)", w.Event, w.Step)
	}
	return fmt.Sprintf("approval of %q", w.Tool)
}

// Describe lists waits in words.
func Describe(waits []Wait) string {
	words := make([]string, len(waits))
	for i := range waits {
		words[i] = waits[i].String()
	}
	return strings.Join(words, ", ")
}

// Waits returns what the conversation's composition waits for, nil when it
// does not wait.
func Waits(messages []types.Message) []Wait {
	answered := map[string]bool{}
	for i := len(messages) - 1; i >= 0; i-- {
		m := &messages[i]
		switch m.Role {
		case roleUser:
			return nil // it has abandoned any run that waited
		case roleTool:
			if m.ToolResult != nil && m.Meta[types.MetaHeldAgain] == nil {
				answered[m.ToolResult.ID] = true
			}
		case roleAssistant:
			return waitsIn(m, answered)
		}
	}
	return nil
}

func waitsIn(held *types.Message, answered map[string]bool) []Wait {
	if held.Meta[types.MetaCompositionRun] == nil {
		return nil
	}
	var waits []Wait
	for _, s := range held.WaitingSteps() {
		if s.Event != "" {
			waits = append(waits, Wait{Step: s.StepID, Event: s.Event, Deadline: s.Deadline})
		}
	}
	deadlines := held.CallDeadlines()
	for _, call := range held.ToolCalls {
		if !answered[call.ID] {
			waits = append(waits, Wait{
				Tool: call.Name, CallID: call.ID, Args: call.Args, Deadline: deadlines[call.ID],
			})
		}
	}
	return waits
}

// WaitingHandler is the composition_waiting eval.
//
// Params, all optional; one wait must match every one given:
//   - step (string): the path of the step that waits for an event.
//   - event (string): the event it waits for.
//   - tool (string): the tool whose call waits for approval.
type WaitingHandler struct{}

// Type returns the eval type.
func (*WaitingHandler) Type() string { return WaitingType }

// ParamNames lists the params the eval takes.
func (*WaitingHandler) ParamNames() []string { return []string{paramStep, paramEvent, paramTool} }

// Eval scores 1 when the composition waits for what the params say.
func (h *WaitingHandler) Eval(
	_ context.Context, evalCtx *evals.EvalContext, params map[string]any,
) (*evals.EvalResult, error) {
	want := map[string]string{}
	var asked []string
	for _, name := range h.ParamNames() {
		v, given := params[name]
		if !given {
			continue
		}
		text, ok := v.(string)
		if !ok {
			return failed(WaitingType, name+" must be a string"), nil
		}
		want[name] = text
		asked = append(asked, fmt.Sprintf("%s %q", name, text))
	}
	waits := Waits(evalCtx.Messages)
	matches := func(w Wait) bool {
		for name, got := range map[string]string{paramStep: w.Step, paramEvent: w.Event, paramTool: w.Tool} {
			if text, given := want[name]; given && text != got {
				return false
			}
		}
		return true
	}
	matched := slices.ContainsFunc(waits, matches)
	explanation := "the composition is not waiting"
	if len(waits) > 0 {
		explanation = "the composition waits for " + Describe(waits)
		if !matched {
			explanation += ", not for " + strings.Join(asked, " and ")
		}
	}
	return scored(WaitingType, matched, explanation), nil
}

// StepErrorHandler is the composition_step_error eval.
//
// Params, both required:
//   - step (string): the ID of the step.
//   - kind (string): how it must have ended: timed_out or budget_exhausted.
type StepErrorHandler struct{}

// Type returns the eval type.
func (*StepErrorHandler) Type() string { return StepErrorType }

// ParamNames lists the params the eval takes.
func (*StepErrorHandler) ParamNames() []string { return []string{paramStep, paramKind} }

// Eval scores 1 when the step ended with an error of the kind.
func (*StepErrorHandler) Eval(
	_ context.Context, evalCtx *evals.EvalContext, params map[string]any,
) (*evals.EvalResult, error) {
	step, _ := params[paramStep].(string)
	if step == "" {
		return failed(StepErrorType, "step is required"), nil
	}
	kind, _ := params[paramKind].(string)
	if !slices.Contains(stepErrorKinds, kind) {
		return failed(StepErrorType, "kind must be "+strings.Join(stepErrorKinds, " or ")), nil
	}
	kinds, _ := evalCtx.Metadata[stepErrorsKey].(map[string]string)
	got := kinds[step]
	explanation := fmt.Sprintf("step %q ended without an error", step)
	if got != "" {
		explanation = fmt.Sprintf("step %q ended with %s", step, got)
		if got != kind {
			explanation += ", want " + kind
		}
	}
	return scored(StepErrorType, got == kind, explanation), nil
}

func scored(evalType string, matched bool, explanation string) *evals.EvalResult {
	score := 0.0
	if matched {
		score = 1
	}
	return &evals.EvalResult{Type: evalType, Score: &score, MetricValue: &score, Explanation: explanation}
}

func failed(evalType, problem string) *evals.EvalResult {
	return &evals.EvalResult{Type: evalType, Error: evalType + ": " + problem}
}

func init() { //nolint:gochecknoinits // handler self-registration, as PromptKit's handlers do
	evals.RegisterDefault(&WaitingHandler{})
	evals.RegisterDefault(&StepErrorHandler{})
}
