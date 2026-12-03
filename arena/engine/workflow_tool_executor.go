package engine

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"

	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

// workflowRunState holds per-run workflow state for concurrent scenario execution.
type workflowRunState struct {
	transExec   *workflow.TransitionExecutor
	scenario    *arenaconfig.Scenario
	transitions []map[string]any
	emitter     *events.Emitter
	// compositionRecorder captures per-step outputs for RFC 0010 testability; nil for non-composition runs.
	compositionRecorder *stage.CompositionRecorder
	// onStateChange runs after each commit, outside the executor's lock: the
	// run recomputes its tools for the new state.
	onStateChange func()
	// budgetErr is the budget error a commit hit. A commit clears the pending
	// transition before it can fail, so a failure on a path that only logs (the
	// assertions' metadata read) would otherwise be lost: the post-turn hook
	// returns this instead, and the turn ends at the limit.
	budgetErr error
}

// workflowTransitionExecutor holds each run's workflow: its own
// TransitionExecutor, registered by RegisterRun, and the bookkeeping Arena
// keeps around it (transition history, events, composition recorder). The
// workflow capability binds a run's workflow__transition and
// workflow__set_artifact to that run's TransitionExecutor (runTools), which
// defers ProcessEvent until CommitPendingTransition is called after the
// turn/pipeline completes.
type workflowTransitionExecutor struct {
	mu     sync.Mutex
	wfSpec *workflow.Spec
	// promptRegistry renders a destination state's prompt mid-turn for
	// ResolverForRun. Nil disables in-turn handoff: the machine still advances
	// and the destination state speaks on the next scripted turn, which is how
	// arena behaved before the resolver existed.
	promptRegistry *prompt.Registry
	runs           map[string]*workflowRunState // keyed by scenario ID
}

func newWorkflowTransitionExecutor(wfSpec *workflow.Spec) *workflowTransitionExecutor {
	return &workflowTransitionExecutor{
		wfSpec: wfSpec,
		runs:   make(map[string]*workflowRunState),
	}
}

// setPromptRegistry supplies the registry ResolverForRun renders destination
// prompts from. Kept off the constructor because it is optional — every test
// that builds an executor directly is exercising transition bookkeeping rather
// than in-turn handoff, and would only have a nil to pass.
func (e *workflowTransitionExecutor) setPromptRegistry(r *prompt.Registry) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.promptRegistry = r
}

// RegisterRun creates a fresh TransitionExecutor for a scenario run with no
// observability emitter. Use RegisterRunWithEmitter when events should be
// emitted on commits.
func (e *workflowTransitionExecutor) RegisterRun(runID string, scenario *arenaconfig.Scenario) {
	e.RegisterRunWithEmitter(runID, scenario, nil)
}

// RegisterRunWithEmitter creates a fresh TransitionExecutor for a scenario run
// and captures the per-run emitter.
//
// The emitter is used by the OnCommit hook wired here, which fires when the
// deferred transition commits via CommitPendingTransition. Pass nil for runs
// that don't need observability events.
func (e *workflowTransitionExecutor) RegisterRunWithEmitter(
	runID string, scenario *arenaconfig.Scenario, emitter *events.Emitter,
) {
	e.RegisterRunAtState(runID, scenario, emitter, e.wfSpec.Entry)
}

// RegisterRunAtState is like RegisterRunWithEmitter but starts the per-run state
// machine at startState instead of the workflow entry. Used to pin a scenario to
// a single stage for unit testing. Passing the entry is equivalent to
// RegisterRunWithEmitter.
func (e *workflowTransitionExecutor) RegisterRunAtState(
	runID string, scenario *arenaconfig.Scenario, emitter *events.Emitter, startState string,
) {
	e.mu.Lock()
	defer e.mu.Unlock()
	sm := workflow.NewStateMachineFromContext(e.wfSpec, workflow.NewContext(startState, time.Now()))
	// The run's scenario limits bound its workflow. Without them the machine
	// keeps the runtime defaults, and the pack's engine.budget stays off until
	// the scenario sets use_pack_limits.
	if scenario != nil {
		sm.SetLimits(scenario.Limits.RuntimeLimits())
	}
	transExec := workflow.NewTransitionExecutor(sm, e.wfSpec)
	run := &workflowRunState{
		transExec: transExec,
		scenario:  scenario,
		emitter:   emitter,
	}
	e.runs[runID] = run

	transExec.SetOnCommit(func(tr *workflow.TransitionResult) {
		e.applyPostCommit(runID, tr)
		if onChange := e.stateChangeHook(runID); onChange != nil && tr != nil {
			onChange()
		}
	})
	// OnCommitError fires on deferred ProcessEvent failures, so
	// max_visits_exceeded / budget_exhausted events emit when a commit trips.
	transExec.SetOnCommitError(func(event string, err error) {
		e.mu.Lock()
		run := e.runs[runID]
		e.mu.Unlock()
		if run == nil {
			return
		}
		e.emitWorkflowError(run, run.emitter, event, err)
	})
}

// CommitPendingTransition commits any pending deferred transition for a run.
// Called from the PostTurnHook after the pipeline turn completes and from
// WorkflowMetadata reads inside the pipeline. Returns nil and is a no-op when
// nothing is pending.
//
// Post-commit work (transition history, observability events, scenario
// TaskType update, then the run's tools recomputed for the new state) runs via
// the OnCommit hook wired in RegisterRunAtState. OnCommitError handles the
// failure-path observability symmetrically.
//
// The emitter parameter is kept for source compatibility with older callers
// but is no longer consulted — the per-run emitter captured at registration
// is used for both success and failure events.
func (e *workflowTransitionExecutor) CommitPendingTransition(
	runID string, _ *events.Emitter,
) error {
	e.mu.Lock()
	run := e.runs[runID]
	e.mu.Unlock()

	if run == nil {
		return nil
	}
	e.mu.Lock()
	budgetErr := run.budgetErr
	e.mu.Unlock()
	if budgetErr != nil {
		return fmt.Errorf("transition commit failed: %w", budgetErr)
	}
	if run.transExec.Pending() == nil {
		return nil
	}

	if _, err := run.transExec.CommitPending(); err != nil {
		if errors.Is(err, limits.ErrBudgetExhausted) {
			e.mu.Lock()
			run.budgetErr = err
			e.mu.Unlock()
		}
		// OnCommitError already emitted the observability event; just wrap
		// the underlying error for the caller.
		return fmt.Errorf("transition commit failed: %w", err)
	}
	return nil
}

// applyPostCommit runs Arena's bookkeeping for every successful commit: record
// the transition, log it, fire observability events and update the scenario's
// TaskType. The run's tools for the new state are recomputed after it, by the
// run's state-change hook.
//
// Wired into the runtime TransitionExecutor's OnCommit hook from RegisterRun.
func (e *workflowTransitionExecutor) applyPostCommit(
	runID string, tr *workflow.TransitionResult,
) {
	if tr == nil {
		return
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	run := e.runs[runID]
	if run == nil {
		return
	}

	transitionRecord := map[string]any{
		"from": tr.From, "to": tr.To, "event": tr.Event,
	}
	if tr.Redirected {
		transitionRecord["redirected"] = true
		transitionRecord["redirect_reason"] = tr.RedirectReason
		transitionRecord["original_target"] = tr.OriginalTarget
	}
	run.transitions = append(run.transitions, transitionRecord)
	logger.Info("workflow state transition", "from", tr.From, "to", tr.To,
		"event", tr.Event, "redirected", tr.Redirected)

	if run.emitter != nil {
		if tr.Redirected {
			run.emitter.WorkflowMaxVisitsExceeded(&events.WorkflowMaxVisitsExceededData{
				FromState:      tr.From,
				OriginalTarget: tr.OriginalTarget,
				Event:          tr.Event,
				VisitCount:     run.transExec.StateMachine().Context().VisitCounts[tr.OriginalTarget],
				MaxVisits:      maxVisitsForWorkflowState(e.wfSpec, tr.OriginalTarget),
				RedirectedTo:   tr.To,
				Terminated:     false,
			})
		}
		run.emitter.WorkflowTransitioned(tr.From, tr.To, tr.Event, "")
		if newState := e.wfSpec.States[tr.To]; newState != nil && workflow.IsTerminal(newState) {
			run.emitter.WorkflowCompleted(
				tr.To, run.transExec.StateMachine().Context().TransitionCount())
		}
	}

	if newState := e.wfSpec.States[tr.To]; newState != nil && run.scenario != nil {
		run.scenario.TaskType = newState.PromptTask
	}
}

// SetOnStateChange sets what runs after each of a run's commits, outside the
// executor's lock. The run's tools use it to follow its state.
func (e *workflowTransitionExecutor) SetOnStateChange(runID string, fn func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if run := e.runs[runID]; run != nil {
		run.onStateChange = fn
	}
}

// stateChangeHook returns the run's state-change hook, nil when it has none.
func (e *workflowTransitionExecutor) stateChangeHook(runID string) func() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if run := e.runs[runID]; run != nil {
		return run.onStateChange
	}
	return nil
}

// TransitionExecutor returns the run's TransitionExecutor, nil for a run that
// is not registered.
func (e *workflowTransitionExecutor) TransitionExecutor(runID string) *workflow.TransitionExecutor {
	e.mu.Lock()
	defer e.mu.Unlock()
	if run := e.runs[runID]; run != nil {
		return run.transExec
	}
	return nil
}

// StateMachine returns the per-run state machine for direct access (e.g., metadata).
func (e *workflowTransitionExecutor) StateMachine(runID string) *workflow.StateMachine {
	e.mu.Lock()
	defer e.mu.Unlock()
	if run := e.runs[runID]; run != nil {
		return run.transExec.StateMachine()
	}
	return nil
}

// RunMetadata returns workflow metadata for a specific run.
func (e *workflowTransitionExecutor) RunMetadata(runID string) map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	run := e.runs[runID]
	return buildRunMetadata(run)
}

// SetCompositionRecorder stores the per-run composition recorder on the run state.
// Called from prepareWorkflowScenario after the run is registered.
func (e *workflowTransitionExecutor) SetCompositionRecorder(runID string, rec *stage.CompositionRecorder) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if run := e.runs[runID]; run != nil {
		run.compositionRecorder = rec
	}
}

// CompositionRecorder returns the per-run composition recorder, or nil if not set.
func (e *workflowTransitionExecutor) CompositionRecorder(runID string) *stage.CompositionRecorder {
	e.mu.Lock()
	defer e.mu.Unlock()
	if run := e.runs[runID]; run != nil {
		return run.compositionRecorder
	}
	return nil
}

// UnregisterRun removes a completed run's state to prevent unbounded map growth.
func (e *workflowTransitionExecutor) UnregisterRun(runID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.runs, runID)
}

func buildRunMetadata(run *workflowRunState) map[string]any {
	if run == nil {
		return nil
	}
	sm := run.transExec.StateMachine()
	transitions := make([]any, len(run.transitions))
	for i, t := range run.transitions {
		transitions[i] = t
	}
	return map[string]any{
		"workflow_current_state": sm.CurrentState(),
		"workflow_complete":      sm.IsTerminal(),
		"workflow_transitions":   transitions,
	}
}

// workflowRunMetadataProvider wraps the executor for a specific scenario run.
//
// emitter is wired per-run when the provider is created so any commit
// that fires from WorkflowMetadata() emits the same observability events
// that a post-turn-hook commit would emit.
type workflowRunMetadataProvider struct {
	exec       *workflowTransitionExecutor
	scenarioID string
	emitter    *events.Emitter
}

// WorkflowMetadata returns metadata for the specific run.
//
// If a transition was queued earlier in this turn (the LLM called
// workflow__transition and the executor deferred the commit), this
// commits it eagerly before returning the metadata. Per-turn workflow
// assertions (state_is, transitioned_to, workflow_complete) need to
// see the result of the agent's just-fired transition; without this,
// they observe pre-commit state because the assertion stage runs
// inside the pipeline while the standard post-turn commit hook fires
// after the pipeline returns.
//
// CommitPendingTransition is a no-op when nothing is pending, so the
// post-turn hook still runs harmlessly. Errors during commit are
// non-fatal here and are logged, except an exhausted budget: the run
// remembers it, and the post-turn hook returns it so the turn ends at the
// limit (a commit clears the pending transition, so the hook never retries).
func (p *workflowRunMetadataProvider) WorkflowMetadata() map[string]any {
	if err := p.exec.CommitPendingTransition(p.scenarioID, p.emitter); err != nil {
		logger.Warn("workflow commit at metadata read time failed",
			"scenario_id", p.scenarioID, "error", err)
	}
	return p.exec.RunMetadata(p.scenarioID)
}
