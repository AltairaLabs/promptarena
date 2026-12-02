package engine

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"

	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/packspec"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

func testWorkflowSpec() *workflow.Spec {
	return &workflow.Spec{
		Version: 1,
		Entry:   "intake",
		States: map[string]*workflow.State{
			"intake": {
				PromptTask: "intake",
				OnEvent:    map[string]string{"Escalate": "specialist", "Resolve": "closed"},
			},
			"specialist": {
				PromptTask: "specialist",
				OnEvent:    map[string]string{"Resolve": "closed"},
			},
			"closed": {
				PromptTask: "closed",
			},
		},
	}
}

func TestWorkflowTransitionExecutor_Execute(t *testing.T) {
	spec := testWorkflowSpec()
	exec := newWorkflowTransitionExecutor(spec)

	scenario := &arenaconfig.Scenario{ID: "test", TaskType: "intake"}
	exec.RegisterRun("test", scenario)

	// Execute stores pending (deferred)
	args, _ := json.Marshal(map[string]string{"event": "Escalate", "context": "test"})
	result, err := exec.Execute(withRunID(context.Background(), "test"), nil, args)
	require.NoError(t, err)

	var res map[string]string
	require.NoError(t, json.Unmarshal(result, &res))
	assert.Equal(t, "transition_scheduled", res["status"])

	// TaskType not yet updated (deferred)
	assert.Equal(t, "intake", scenario.TaskType)

	// Commit applies the transition
	require.NoError(t, exec.CommitPendingTransition("test", nil))
	assert.Equal(t, "specialist", scenario.TaskType)
}

func TestWorkflowTransitionExecutor_InvalidEvent(t *testing.T) {
	spec := testWorkflowSpec()
	exec := newWorkflowTransitionExecutor(spec)

	scenario := &arenaconfig.Scenario{ID: "test"}
	exec.RegisterRun("test", scenario)

	// Execute succeeds (stores pending), commit fails
	args, _ := json.Marshal(map[string]string{"event": "NonExistent"})
	_, err := exec.Execute(withRunID(context.Background(), "test"), nil, args)
	require.NoError(t, err) // Execute always succeeds (just stores pending)

	err = exec.CommitPendingTransition("test", nil)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "NonExistent")
}

func TestWorkflowTransitionExecutor_WorkflowMetadata(t *testing.T) {
	spec := testWorkflowSpec()
	exec := newWorkflowTransitionExecutor(spec)

	scenario := &arenaconfig.Scenario{ID: "test"}
	exec.RegisterRun("test", scenario)

	// Initial state
	meta := exec.RunMetadata("test")
	assert.Equal(t, "intake", meta["workflow_current_state"])
	assert.Equal(t, false, meta["workflow_complete"])

	// After transition (execute + commit)
	args, _ := json.Marshal(map[string]string{"event": "Escalate"})
	_, err := exec.Execute(withRunID(context.Background(), "test"), nil, args)
	require.NoError(t, err)
	require.NoError(t, exec.CommitPendingTransition("test", nil))

	meta = exec.RunMetadata("test")
	assert.Equal(t, "specialist", meta["workflow_current_state"])
	assert.Equal(t, false, meta["workflow_complete"])
	transitions := meta["workflow_transitions"].([]any)
	require.Len(t, transitions, 1)
	tr := transitions[0].(map[string]any)
	assert.Equal(t, "intake", tr["from"])
	assert.Equal(t, "specialist", tr["to"])
}

func TestWorkflowTransitionExecutor_TerminalState(t *testing.T) {
	spec := testWorkflowSpec()
	exec := newWorkflowTransitionExecutor(spec)

	scenario := &arenaconfig.Scenario{ID: "test"}
	exec.RegisterRun("test", scenario)

	args, _ := json.Marshal(map[string]string{"event": "Resolve"})
	_, err := exec.Execute(withRunID(context.Background(), "test"), nil, args)
	require.NoError(t, err)
	require.NoError(t, exec.CommitPendingTransition("test", nil))

	meta := exec.RunMetadata("test")
	assert.Equal(t, true, meta["workflow_complete"])
}

// TestSecondRunIsUnaffectedByFirstRunsTransitions guards issue #1480: a second
// run in the same engine used to inherit the first run's final-state transition
// events and fail at argument validation before its own state machine ran.
//
// Each run now has its own toolset, whose workflow__transition the runtime
// narrows to that run's state, so there is nothing shared left to inherit. The
// guarantee is unchanged and the test asserts it directly: run 1 advances to a
// state with different events, and run 2 still transitions on its own entry
// event.
func TestSecondRunIsUnaffectedByFirstRunsTransitions(t *testing.T) {
	spec := testWorkflowSpec() // entry "intake" (Escalate, Resolve); "specialist" (Resolve)
	exec := newWorkflowTransitionExecutor(spec)

	// Run 1 advances to "specialist", whose only event is Resolve.
	exec.RegisterRun("run1", &arenaconfig.Scenario{ID: "run1", TaskType: "intake"})
	args, _ := json.Marshal(map[string]string{"event": "Escalate"})
	_, err := exec.Execute(withRunID(context.Background(), "run1"), nil, args)
	require.NoError(t, err)
	require.NoError(t, exec.CommitPendingTransition("run1", nil))

	// Run 2 starts at the entry and drives the entry's own event. Under the old
	// behaviour this failed, because the descriptor still held specialist's set.
	exec.RegisterRun("run2", &arenaconfig.Scenario{ID: "run2", TaskType: "intake"})
	_, err = exec.Execute(withRunID(context.Background(), "run2"), nil, args)
	require.NoError(t, err, "run 2 must be able to use its own entry event")
	require.NoError(t, exec.CommitPendingTransition("run2", nil))
	assert.Equal(t, "specialist", exec.StateMachine("run2").CurrentState())
}

func TestWorkflowTransitionExecutor_ConcurrentRuns(t *testing.T) {
	spec := testWorkflowSpec()
	exec := newWorkflowTransitionExecutor(spec)

	s1 := &arenaconfig.Scenario{ID: "s1", TaskType: "intake"}
	s2 := &arenaconfig.Scenario{ID: "s2", TaskType: "intake"}
	exec.RegisterRun("s1", s1)
	exec.RegisterRun("s2", s2)

	// Transition s1 to specialist (using s1's context)
	ctx1 := withRunID(context.Background(), "s1")
	args, _ := json.Marshal(map[string]string{"event": "Escalate"})
	_, err := exec.Execute(ctx1, nil, args)
	require.NoError(t, err)
	require.NoError(t, exec.CommitPendingTransition("s1", nil))
	assert.Equal(t, "specialist", s1.TaskType)

	// s2 should still be able to Escalate (its own state machine)
	ctx2 := withRunID(context.Background(), "s2")
	_, err = exec.Execute(ctx2, nil, args)
	require.NoError(t, err)
	require.NoError(t, exec.CommitPendingTransition("s2", nil))
	assert.Equal(t, "specialist", s2.TaskType)
}

func TestWorkflowTransitionExecutor_MaxVisitsRedirect(t *testing.T) {
	spec := &workflow.Spec{
		Version: 2,
		Entry:   "start",
		States: map[string]*workflow.State{
			"start": {
				PromptTask: "start",
				OnEvent:    map[string]string{"Go": "loop"},
			},
			"loop": {
				PromptTask:  "loop",
				MaxVisits:   packspec.Ptr(1),
				OnMaxVisits: "done",
				OnEvent:     map[string]string{"Again": "loop"},
			},
			"done": {PromptTask: "done"},
		},
	}
	exec := newWorkflowTransitionExecutor(spec)

	scenario := &arenaconfig.Scenario{ID: "test", TaskType: "start"}
	exec.RegisterRun("test", scenario)

	// First transition: start -> loop (visit 1)
	args, _ := json.Marshal(map[string]string{"event": "Go", "context": "test"})
	_, err := exec.Execute(withRunID(context.Background(), "test"), nil, args)
	require.NoError(t, err)
	require.NoError(t, exec.CommitPendingTransition("test", nil))
	assert.Equal(t, "loop", scenario.TaskType)

	// Second transition: loop -> loop, but max_visits=1 so redirect to done
	args2, _ := json.Marshal(map[string]string{"event": "Again", "context": "test"})
	_, err = exec.Execute(withRunID(context.Background(), "test"), nil, args2)
	require.NoError(t, err)
	require.NoError(t, exec.CommitPendingTransition("test", nil))
	assert.Equal(t, "done", scenario.TaskType, "should redirect to on_max_visits target")

	// Verify redirect info in transitions metadata
	meta := exec.RunMetadata("test")
	transitions := meta["workflow_transitions"].([]any)
	lastTransition := transitions[len(transitions)-1].(map[string]any)
	assert.Equal(t, true, lastTransition["redirected"])
	assert.Contains(t, lastTransition["redirect_reason"].(string), "max_visits")
}

type mockSkillFilterer struct {
	lastFilter string
}

func (m *mockSkillFilterer) SetFilter(glob string) []string {
	m.lastFilter = glob
	return nil
}

func TestWorkflowTransitionExecutor_StateMachine(t *testing.T) {
	spec := testWorkflowSpec()
	exec := newWorkflowTransitionExecutor(spec)

	// No run registered
	assert.Nil(t, exec.StateMachine("nonexistent"))

	scenario := &arenaconfig.Scenario{ID: "test"}
	exec.RegisterRun("test", scenario)
	sm := exec.StateMachine("test")
	assert.NotNil(t, sm)
	assert.Equal(t, "intake", sm.CurrentState())
}

func TestWorkflowTransitionExecutor_UnregisterRun(t *testing.T) {
	spec := testWorkflowSpec()
	exec := newWorkflowTransitionExecutor(spec)

	scenario := &arenaconfig.Scenario{ID: "test"}
	exec.RegisterRun("test", scenario)
	assert.NotNil(t, exec.RunMetadata("test"))

	exec.UnregisterRun("test")
	assert.Nil(t, exec.RunMetadata("test"))
}

func TestWorkflowRunMetadataProvider(t *testing.T) {
	spec := testWorkflowSpec()
	exec := newWorkflowTransitionExecutor(spec)

	scenario := &arenaconfig.Scenario{ID: "test"}
	exec.RegisterRun("test", scenario)

	provider := &workflowRunMetadataProvider{exec: exec, scenarioID: "test"}
	meta := provider.WorkflowMetadata()
	assert.Equal(t, "intake", meta["workflow_current_state"])
}

// TestWorkflowRunMetadataProvider_CommitsPendingAtMetadataRead verifies that
// WorkflowMetadata() commits any pending deferred transition before
// returning metadata. Per-turn assertions run inside the pipeline (before
// the post-turn commit hook fires), so without this metadata-time commit the
// assertion would observe pre-commit state. See #1169.
func TestWorkflowRunMetadataProvider_CommitsPendingAtMetadataRead(t *testing.T) {
	spec := testWorkflowSpec()
	exec := newWorkflowTransitionExecutor(spec)

	bus := events.NewEventBus()
	emitter := events.NewEmitter(bus, "run", "sess", "conv")

	scenario := &arenaconfig.Scenario{ID: "test", TaskType: "intake"}
	exec.RegisterRunWithEmitter("test", scenario, emitter)

	args, _ := json.Marshal(map[string]string{"event": "Escalate"})
	_, err := exec.Execute(withRunID(context.Background(), "test"), nil, args)
	require.NoError(t, err)

	// Pre-commit: pending transition queued, state still intake on the SM.
	assert.Equal(t, "intake", exec.StateMachine("test").CurrentState())

	provider := &workflowRunMetadataProvider{exec: exec, scenarioID: "test", emitter: emitter}

	transitioned := make(chan *events.Event, 1)
	bus.Subscribe(events.EventWorkflowTransitioned, func(e *events.Event) { transitioned <- e })

	meta := provider.WorkflowMetadata()
	assert.Equal(t, "specialist", meta["workflow_current_state"],
		"WorkflowMetadata must commit the pending transition so per-turn assertions see post-commit state")

	select {
	case <-transitioned:
		// Expected: commit during metadata read emits the transition event.
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected workflow.transitioned event from metadata-time commit")
	}

	// Second read with nothing pending is a no-op and returns the same state.
	meta2 := provider.WorkflowMetadata()
	assert.Equal(t, "specialist", meta2["workflow_current_state"])
}

// TestEvalOrchestratorFrom_ReachesThroughComposite verifies that the
// extractor used by NewEngineFromConfig reaches the orchestrator through
// both shapes BuildEngineComponents may return. Before #1169 the extraction
// was a bare type assertion against *DefaultConversationExecutor only, so
// the composite path returned nil and every workflow run lost its per-run
// metadata provider.
func TestEvalOrchestratorFrom_ReachesThroughComposite(t *testing.T) {
	orch := &EvalOrchestrator{}

	// Composite is what BuildEngineComponents returns today.
	composite := &CompositeConversationExecutor{
		defaultExecutor: &DefaultConversationExecutor{evalOrchestrator: orch},
	}
	assert.Same(t, orch, evalOrchestratorFrom(composite),
		"must reach through CompositeConversationExecutor")

	// Bare default executor is the historical shape; the extractor must
	// keep handling it for tests and callers that wire executors directly.
	bare := &DefaultConversationExecutor{evalOrchestrator: orch}
	assert.Same(t, orch, evalOrchestratorFrom(bare),
		"must handle bare DefaultConversationExecutor")

	// Composite with no inner default → nil (callers must guard).
	assert.Nil(t, evalOrchestratorFrom(&CompositeConversationExecutor{}),
		"composite without defaultExecutor returns nil, not panic")
}

// TestWorkflowRunMetadataProvider_CommitErrorIsLoggedNotPanicked verifies
// that a failing commit during a metadata read is logged and not propagated:
// the assertion still gets a metadata map (with pre-commit state), and the
// post-turn hook will retry the same commit and surface the error there.
func TestWorkflowRunMetadataProvider_CommitErrorIsLoggedNotPanicked(t *testing.T) {
	spec := testWorkflowSpec()
	exec := newWorkflowTransitionExecutor(spec)

	scenario := &arenaconfig.Scenario{ID: "test", TaskType: "intake"}
	exec.RegisterRun("test", scenario)

	// Execute an invalid event — Execute succeeds (stores pending) but commit will fail.
	args, _ := json.Marshal(map[string]string{"event": "NonExistent"})
	_, err := exec.Execute(withRunID(context.Background(), "test"), nil, args)
	require.NoError(t, err)

	provider := &workflowRunMetadataProvider{exec: exec, scenarioID: "test"}
	meta := provider.WorkflowMetadata()
	assert.Equal(t, "intake", meta["workflow_current_state"],
		"failing commit must not stop metadata from being returned")
}

// TestPrepareWorkflowScenario covers Engine.prepareWorkflowScenario across
// all four combinations of (workflowSpec, evalOrchestrator) and verifies
// the eventBus is threaded into the per-run provider's emitter so commits
// fired from a metadata read still emit observability events.
func TestPrepareWorkflowScenario(t *testing.T) {
	spec := testWorkflowSpec()

	t.Run("nil workflowSpec returns nil", func(t *testing.T) {
		eng := &Engine{}
		got, err := eng.prepareWorkflowScenario(&arenaconfig.Scenario{ID: "r"}, "r")
		require.NoError(t, err)
		assert.Nil(t, got)
	})

	t.Run("nil evalOrchestrator still registers the run but returns nil", func(t *testing.T) {
		transExec := newWorkflowTransitionExecutor(spec)
		eng := &Engine{
			workflowSpec:      spec,
			workflowTransExec: transExec,
		}
		scenario := &arenaconfig.Scenario{ID: "r"}
		got, err := eng.prepareWorkflowScenario(scenario, "r")
		require.NoError(t, err)
		assert.Nil(t, got, "no orch means assertions fall back to shared orch")
		assert.Equal(t, "intake", scenario.TaskType, "TaskType must be set to entry state's prompt_task")
		assert.NotNil(t, transExec.StateMachine("r"), "run must be registered for state-machine isolation")
	})

	t.Run("with everything wired returns cloned orch with provider", func(t *testing.T) {
		transExec := newWorkflowTransitionExecutor(spec)
		baseOrch := &EvalOrchestrator{}
		bus := events.NewEventBus()
		eng := &Engine{
			workflowSpec:      spec,
			workflowTransExec: transExec,
			evalOrchestrator:  baseOrch,
			eventBus:          bus,
		}

		scenario := &arenaconfig.Scenario{ID: "r", TaskType: ""}
		runOrch, prepErr := eng.prepareWorkflowScenario(scenario, "r")
		require.NoError(t, prepErr)
		require.NotNil(t, runOrch)
		assert.NotSame(t, baseOrch, runOrch, "must clone, not mutate the shared orchestrator")
		assert.Equal(t, "intake", scenario.TaskType)

		// The metadata provider must commit pending transitions and emit
		// the corresponding workflow.transitioned event through the bus.
		transitioned := make(chan *events.Event, 1)
		bus.Subscribe(events.EventWorkflowTransitioned, func(e *events.Event) { transitioned <- e })

		args, _ := json.Marshal(map[string]string{"event": "Escalate"})
		_, err := transExec.Execute(withRunID(context.Background(), "r"), nil, args)
		require.NoError(t, err)

		require.NotNil(t, runOrch.workflowMetaProvider, "provider must be set on the clone")
		meta := runOrch.workflowMetaProvider.WorkflowMetadata()
		assert.Equal(t, "specialist", meta["workflow_current_state"])

		select {
		case <-transitioned:
		case <-time.After(200 * time.Millisecond):
			t.Fatal("eventBus must be threaded into provider so metadata-time commits emit events")
		}
	})
}

func TestPrepareWorkflowScenario_PinsNonEntryStage(t *testing.T) {
	spec := testWorkflowSpec() // entry "intake"; states intake/specialist/closed
	transExec := newWorkflowTransitionExecutor(spec)
	eng := &Engine{workflowSpec: spec, workflowTransExec: transExec}

	scenario := &arenaconfig.Scenario{ID: "r", TaskType: "specialist"}
	_, err := eng.prepareWorkflowScenario(scenario, "r")
	require.NoError(t, err)

	assert.Equal(t, "specialist", scenario.TaskType, "honors the pinned stage")
	require.NotNil(t, transExec.StateMachine("r"))
	assert.Equal(t, "specialist", transExec.StateMachine("r").CurrentState(),
		"state machine starts at the pinned stage, not the entry")
}

func TestPrepareWorkflowScenario_UnknownTaskTypeErrors(t *testing.T) {
	spec := testWorkflowSpec()
	transExec := newWorkflowTransitionExecutor(spec)
	eng := &Engine{workflowSpec: spec, workflowTransExec: transExec}

	scenario := &arenaconfig.Scenario{ID: "r", TaskType: "bogus"}
	_, err := eng.prepareWorkflowScenario(scenario, "r")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bogus")
	assert.Nil(t, transExec.StateMachine("r"), "must not register the run on resolution failure")
}

func TestCommitPendingTransition_SetsSkillFilter(t *testing.T) {
	spec := &workflow.Spec{
		Version: 1,
		Entry:   "intake",
		States: map[string]*workflow.State{
			"intake": {
				PromptTask: "intake",
				OnEvent:    map[string]string{"RouteBilling": "billing"},
			},
			"billing": {
				PromptTask: "billing",
				Skills:     "skills/billing/*",
			},
		},
	}

	exec := newWorkflowTransitionExecutor(spec)

	scenario := &arenaconfig.Scenario{ID: "test", TaskType: "intake"}
	exec.RegisterRun("run1", scenario)

	// Execute a transition
	args, _ := json.Marshal(map[string]string{"event": "RouteBilling"})
	_, err := exec.Execute(withRunID(context.Background(), "run1"), nil, args)
	require.NoError(t, err)

	// The commit runs the run's state-change hook, which recomputes its tools
	// (and applies the new state's skills filter) for the state it entered.
	var entered []string
	exec.SetOnStateChange("run1", func() { entered = append(entered, exec.StateMachine("run1").CurrentState()) })
	err = exec.CommitPendingTransition("run1", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"billing"}, entered)
}

func TestCommitPendingTransition_NilSkillFilterer(t *testing.T) {
	spec := &workflow.Spec{
		Version: 1,
		Entry:   "intake",
		States: map[string]*workflow.State{
			"intake": {
				PromptTask: "intake",
				OnEvent:    map[string]string{"RouteBilling": "billing"},
			},
			"billing": {
				PromptTask: "billing",
				Skills:     "skills/billing/*",
			},
		},
	}

	exec := newWorkflowTransitionExecutor(spec)
	// No skillFilterer set — should not panic

	scenario := &arenaconfig.Scenario{ID: "test", TaskType: "intake"}
	exec.RegisterRun("run1", scenario)

	args, _ := json.Marshal(map[string]string{"event": "RouteBilling"})
	_, err := exec.Execute(withRunID(context.Background(), "run1"), nil, args)
	require.NoError(t, err)

	err = exec.CommitPendingTransition("run1", nil)
	require.NoError(t, err)

	// Without a state-change hook the commit still moves the run.
	assert.Equal(t, "billing", exec.StateMachine("run1").CurrentState())
}

// TestWorkflowArtifacts_EachRunWritesItsOwn verifies that a run's
// workflow__set_artifact, which the runtime binds to that run's own state
// machine, mutates only that run's artifact map.
func TestWorkflowArtifacts_EachRunWritesItsOwn(t *testing.T) {
	spec := &workflow.Spec{
		Version: 2,
		Entry:   "s",
		States: map[string]*workflow.State{
			"s": {
				PromptTask: "s",
				Artifacts: map[string]*workflow.ArtifactDef{
					"notes": {Type: "text/plain", Mode: packspec.Ptr("append")},
				},
			},
		},
	}
	transExec := newWorkflowTransitionExecutor(spec)
	eng := &Engine{toolRegistry: tools.NewRegistry(), workflowSpec: spec, workflowTransExec: transExec}
	transExec.RegisterRun("r1", &arenaconfig.Scenario{ID: "r1"})
	transExec.RegisterRun("r2", &arenaconfig.Scenario{ID: "r2"})
	r1 := eng.buildRunTools("s", "r1")
	r1.startToolset("", transExec.TransitionExecutor("r1"), nil)
	r2 := eng.buildRunTools("s", "r2")
	r2.startToolset("", transExec.TransitionExecutor("r2"), nil)

	callTool(t, r1, workflow.ArtifactToolName, map[string]string{"name": "notes", "value": "first"})
	callTool(t, r1, workflow.ArtifactToolName, map[string]string{"name": "notes", "value": "second"})

	// r1's artifact has both appended values; r2's artifact is untouched.
	r1Notes := transExec.runs["r1"].transExec.StateMachine().Artifacts()["notes"]
	r2Notes := transExec.runs["r2"].transExec.StateMachine().Artifacts()["notes"]
	assert.Contains(t, r1Notes, "first")
	assert.Contains(t, r1Notes, "second")
	assert.Empty(t, r2Notes)
}

// TestEmitWorkflowError_Arena verifies the arena's emitWorkflowError
// helper fires the right typed event for each workflow error type.
func TestEmitWorkflowError_Arena(t *testing.T) {
	exec := newWorkflowTransitionExecutor(testWorkflowSpec())
	exec.RegisterRun("r", &arenaconfig.Scenario{ID: "r"})

	bus := events.NewEventBus()
	emitter := events.NewEmitter(bus, "run", "sess", "conv")

	mvCh := make(chan *events.Event, 1)
	bgCh := make(chan *events.Event, 1)
	bus.Subscribe(events.EventWorkflowMaxVisitsExceeded, func(e *events.Event) { mvCh <- e })
	bus.Subscribe(events.EventWorkflowBudgetExhausted, func(e *events.Event) { bgCh <- e })

	run := exec.runs["r"]
	exec.emitWorkflowError(run, emitter, "Go", &workflow.MaxVisitsExceededError{
		FromState: "a", OriginalTarget: "b", Event: "Go", VisitCount: 3, MaxVisits: 3,
	})
	exec.emitWorkflowError(run, emitter, "Go", &workflow.BudgetExhaustedError{
		Limit: workflow.BudgetLimitWallTimeSec, Current: 60, Max: 60, CurrentState: "a",
	})
	// Nil-safety: nil emitter, nil error, unmatched error — all no-ops.
	exec.emitWorkflowError(run, nil, "", &workflow.MaxVisitsExceededError{})
	exec.emitWorkflowError(run, emitter, "", nil)
	exec.emitWorkflowError(run, emitter, "", assert.AnError)

	select {
	case e := <-mvCh:
		data := e.Data.(*events.WorkflowMaxVisitsExceededData)
		assert.Equal(t, "b", data.OriginalTarget)
		assert.True(t, data.Terminated)
	case <-time.After(200 * time.Millisecond):
		t.Fatal("timed out waiting for max_visits_exceeded")
	}
	select {
	case e := <-bgCh:
		data := e.Data.(*events.WorkflowBudgetExhaustedData)
		assert.Equal(t, workflow.BudgetLimitWallTimeSec, data.Limit)
		assert.Equal(t, 60, data.Max)
	case <-time.After(200 * time.Millisecond):
		t.Fatal("timed out waiting for budget_exhausted")
	}
}

// TestCommitPendingTransition_EmitsRedirectedEvent verifies that a commit
// that redirects (max_visits cap hit with on_max_visits fallback) emits
// workflow.max_visits_exceeded alongside workflow.transitioned.
func TestCommitPendingTransition_EmitsRedirectedEvent(t *testing.T) {
	spec := &workflow.Spec{
		Version: 2,
		Entry:   "loop",
		States: map[string]*workflow.State{
			"loop": {
				PromptTask:  "loop",
				MaxVisits:   packspec.Ptr(2),
				OnMaxVisits: "exit",
				OnEvent:     map[string]string{"Again": "loop"},
			},
			"exit": {PromptTask: "exit"},
		},
	}
	exec := newWorkflowTransitionExecutor(spec)

	bus := events.NewEventBus()
	emitter := events.NewEmitter(bus, "run", "sess", "conv")

	scenario := &arenaconfig.Scenario{ID: "r", TaskType: "loop"}
	exec.RegisterRunWithEmitter("r", scenario, emitter)

	received := make(chan *events.Event, 4)
	bus.Subscribe(events.EventWorkflowMaxVisitsExceeded, func(e *events.Event) {
		received <- e
	})

	// First transition: 0 visits → no redirect, visits[loop]=1
	args, _ := json.Marshal(map[string]string{"event": "Again"})
	_, err := exec.Execute(withRunID(context.Background(), "r"), nil, args)
	require.NoError(t, err)
	require.NoError(t, exec.CommitPendingTransition("r", nil))

	// Second transition: visits[loop]=1 == MaxVisits, should redirect to exit.
	_, err = exec.Execute(withRunID(context.Background(), "r"), nil, args)
	require.NoError(t, err)
	require.NoError(t, exec.CommitPendingTransition("r", nil))

	select {
	case e := <-received:
		data, ok := e.Data.(*events.WorkflowMaxVisitsExceededData)
		require.True(t, ok)
		assert.Equal(t, "loop", data.OriginalTarget)
		assert.Equal(t, "exit", data.RedirectedTo)
		assert.False(t, data.Terminated)
	case <-time.After(200 * time.Millisecond):
		t.Fatal("timed out waiting for workflow.max_visits_exceeded")
	}
}
