package engine

import (
	"errors"

	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

// emitWorkflowError emits the typed workflow error event (max_visits_exceeded
// or budget_exhausted) for a ProcessEvent / CommitPending error. No-op when
// emitter is nil or err doesn't match a known workflow error type.
func (e *workflowTransitionExecutor) emitWorkflowError(
	run *workflowRunState, emitter *events.Emitter, _ string, err error,
) {
	if emitter == nil || err == nil {
		return
	}
	var mvErr *workflow.MaxVisitsExceededError
	if errors.As(err, &mvErr) {
		emitter.WorkflowMaxVisitsExceeded(&events.WorkflowMaxVisitsExceededData{
			FromState:      mvErr.FromState,
			OriginalTarget: mvErr.OriginalTarget,
			Event:          mvErr.Event,
			VisitCount:     mvErr.VisitCount,
			MaxVisits:      mvErr.MaxVisits,
			Terminated:     true,
		})
		return
	}
	var bErr *workflow.BudgetExhaustedError
	if errors.As(err, &bErr) {
		transitions := 0
		if run != nil {
			transitions = run.transExec.StateMachine().Context().TransitionCount()
		}
		emitter.WorkflowBudgetExhausted(&events.WorkflowBudgetExhaustedData{
			Limit:           bErr.Limit,
			Current:         bErr.Current,
			Max:             bErr.Max,
			CurrentState:    bErr.CurrentState,
			TransitionCount: transitions,
		})
		return
	}
}

// maxVisitsForWorkflowState returns the max_visits cap declared on a state
// in the given spec, or 0 if not set.
func maxVisitsForWorkflowState(spec *workflow.Spec, name string) int {
	if spec == nil {
		return 0
	}
	return workflow.MaxVisitsOf(spec.States[name])
}
