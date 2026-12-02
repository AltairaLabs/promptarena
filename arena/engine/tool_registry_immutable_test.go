package engine

import (
	"context"
	"encoding/json"
	"sort"
	"testing"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/packspec"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/toolset"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

// snapshotRegistry renders every registered tool to a stable string so two
// points in time can be compared exactly — names, modes and full parameter
// schemas. Comparing only names would miss the bug this guards against, which
// rewrote a descriptor's event enum while leaving its name alone.
func snapshotRegistry(t *testing.T, registry *tools.Registry) []string {
	t.Helper()
	var out []string
	for name, desc := range registry.GetTools() {
		out = append(out, name+"|"+desc.Mode+"|"+string(desc.InputSchema))
	}
	sort.Strings(out)
	return out
}

// snapshotCatalog does the same for every tool the catalog holds.
func snapshotCatalog(t *testing.T, cat *toolset.Catalog) []string {
	t.Helper()
	var out []string
	for _, name := range cat.Names() {
		d := cat.Get(name)
		out = append(out, name+"|"+d.Mode+"|"+string(d.InputSchema))
	}
	return out
}

// twoStateSpec is a workflow whose states have DIFFERENT event sets, which is
// the configuration that exposes shared-state mutation: whichever run
// transitioned last would leave its own state's events in place for everyone.
func twoStateSpec() *workflow.Spec {
	return &workflow.Spec{
		Entry: "triage",
		States: map[string]*workflow.State{
			"triage":     {PromptTask: "triage", OnEvent: map[string]string{"Escalate": "specialist"}},
			"specialist": {PromptTask: "specialist", OnEvent: map[string]string{"Resolve": "closed"}},
			"closed":     {PromptTask: "closed", Terminal: packspec.Ptr(true)},
		},
	}
}

// The tool registry and the catalog are shared by every concurrent run, so
// neither may change once built. This is the property, asserted directly:
// snapshot both, then drive real runs through registration and transitions
// and confirm both are byte-identical afterwards, while each run's own
// toolset follows its own state.
//
// A comment saying "don't mutate this" does not survive contact with a future
// change. This test does: anything that re-registers, narrows or removes a
// shared descriptor during a run fails here with a diff.
func TestToolRegistryIsImmutableAcrossRuns(t *testing.T) {
	spec := twoStateSpec()
	exec := newWorkflowTransitionExecutor(spec)
	eng := &Engine{toolRegistry: mockPackTools(t, "lookup"), workflowSpec: spec, workflowTransExec: exec}

	cat := eng.toolCatalog()
	beforeRegistry := snapshotRegistry(t, eng.toolRegistry)
	beforeCatalog := snapshotCatalog(t, cat)
	require.Contains(t, cat.Names(), workflow.TransitionToolName, "the catalog holds the transition tool")
	require.Nil(t, eng.toolRegistry.Get(workflow.TransitionToolName),
		"the transition tool is the workflow capability's, never the registry's")

	unchanged := func(msg string) {
		t.Helper()
		require.Equal(t, beforeRegistry, snapshotRegistry(t, eng.toolRegistry), msg)
		require.Equal(t, beforeCatalog, snapshotCatalog(t, cat), msg)
	}

	// Two concurrent runs starting in different states — the shape that used to
	// corrupt the descriptor, because each run's transitions rewrote the enum
	// the other depended on.
	runA := startWorkflowRun(eng, "run-a", "triage")
	runB := startWorkflowRun(eng, "run-b", "specialist")
	unchanged("registering a run must not touch the shared tools")

	// Each run is offered only its own state's events.
	assert.Equal(t, []string{"Escalate"}, offeredEvents(t, runA))
	assert.Equal(t, []string{"Resolve"}, offeredEvents(t, runB))

	// Drive each run through a transition, including into a terminal state.
	commit(t, exec, runA, "run-a", "Escalate")
	unchanged("committing a transition must not touch the shared tools")
	assert.Equal(t, []string{"Resolve"}, offeredEvents(t, runA), "run A now offers specialist's events")
	assert.Equal(t, []string{"Resolve"}, offeredEvents(t, runB))

	commit(t, exec, runB, "run-b", "Resolve")
	unchanged("transitioning into a terminal state must not touch the shared tools")
	assert.False(t, runB.toolset().Allows(workflow.TransitionToolName),
		"a terminal state offers no transition")
	assert.True(t, runA.toolset().Allows(workflow.TransitionToolName),
		"run B reaching a terminal state must not take the tool from run A")

	exec.UnregisterRun("run-a")
	exec.UnregisterRun("run-b")
	unchanged("unregistering a run must not touch the shared tools")
}

// startWorkflowRun registers a run at startState and builds its tools, as
// executeRun does.
func startWorkflowRun(eng *Engine, runID, startState string) *runTools {
	eng.workflowTransExec.RegisterRunAtState(runID, &arenaconfig.Scenario{ID: runID}, nil, startState)
	rt := eng.buildRunTools("scenario-"+runID, runID)
	eng.workflowTransExec.SetOnStateChange(runID, rt.stateChanged)
	rt.startToolset("", eng.workflowTransExec.TransitionExecutor(runID), nil)
	return rt
}

// offeredEvents returns the events the run's workflow__transition offers.
func offeredEvents(t *testing.T, rt *runTools) []string {
	t.Helper()
	entry, ok := rt.toolset().Lookup(workflow.TransitionToolName)
	require.True(t, ok, "the run must be offered workflow__transition")
	var schema struct {
		Properties struct {
			Event struct {
				Enum []string `json:"enum"`
			} `json:"event"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(entry.Descriptor.InputSchema, &schema))
	return schema.Properties.Event.Enum
}

// commit drives a run through the real workflow__transition path: the run's
// toolset entry defers the event, then the commit fires the OnCommit hook and
// everything hung off it, the run's toolset recompute included.
//
// Calling StateMachine.ProcessEvent directly would be simpler and useless — it
// bypasses applyPostCommit and the state-change hook, the code that used to
// mutate shared state. A guard that never reaches that code cannot catch it.
func commit(t *testing.T, exec *workflowTransitionExecutor, rt *runTools, runID, event string) {
	t.Helper()
	args := []byte(`{"event":"` + event + `","context":"test"}`)
	_, err := executeToolsetTool(context.Background(), rt.toolset(), workflow.TransitionToolName, args)
	require.NoError(t, err, "deferring event %q for run %q", event, runID)
	require.NoError(t, exec.CommitPendingTransition(runID, nil),
		"committing event %q for run %q", event, runID)
}

// Each run's legal events come from its own state machine, not from shared
// state: the run in triage rejects an event that belongs to specialist.
func TestEventValidityIsPerRunNotPerRegistry(t *testing.T) {
	spec := twoStateSpec()

	exec := newWorkflowTransitionExecutor(spec)
	exec.RegisterRunAtState("in-triage", &arenaconfig.Scenario{ID: "a"}, nil, "triage")
	exec.RegisterRunAtState("in-specialist", &arenaconfig.Scenario{ID: "b"}, nil, "specialist")

	// "Resolve" belongs to specialist. The run sitting in triage must reject it.
	_, err := exec.StateMachine("in-triage").ProcessEvent("Resolve")
	require.Error(t, err, "triage must reject an event that belongs to another state")

	// ...and the run that IS in specialist accepts the same event.
	_, err = exec.StateMachine("in-specialist").ProcessEvent("Resolve")
	require.NoError(t, err, "specialist must accept its own event")
}
