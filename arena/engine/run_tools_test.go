package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/assertions/memorystate"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/memory"
	"github.com/AltairaLabs/PromptKit/runtime/v2/skills"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

const billingSkillDoc = `---
name: billing
description: Billing operations.
allowed-tools: [issue_refund]
---

Use issue_refund to refund a customer.
`

// writeSkill writes a single SKILL.md under a fresh temp dir and returns the
// dir to discover from.
func writeSkill(t *testing.T, doc string) string {
	t.Helper()
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "billing")
	require.NoError(t, os.MkdirAll(skillDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(doc), 0o644))
	return dir
}

// mockPackTools returns a registry holding the named tools as the config's
// mock tools, the way buildToolRegistry loads a config's tools: entries.
func mockPackTools(t *testing.T, names ...string) *tools.Registry {
	t.Helper()
	r := tools.NewRegistry()
	for _, name := range names {
		require.NoError(t, r.Register(&tools.ToolDescriptor{
			Name: name, Description: name, Mode: "mock",
			InputSchema: json.RawMessage(`{"type":"object"}`),
			MockResult:  json.RawMessage(`{"ok":true}`),
		}))
	}
	return r
}

// newSkillsEngine builds an engine whose skills factory can serve runs, with
// packTools as the config's tools.
func newSkillsEngine(t *testing.T, doc string, packTools []string) *Engine {
	t.Helper()
	dir := writeSkill(t, doc)

	reg := skills.NewRegistry()
	require.NoError(t, reg.Discover([]skills.SkillSource{{Dir: dir}}))

	exec := skills.NewExecutor(skills.ExecutorConfig{
		Registry:  reg,
		PackTools: packTools,
		ConfigDir: dir,
	})
	return &Engine{
		toolRegistry:  mockPackTools(t, packTools...),
		skillsFactory: &SkillsFactory{executor: exec, catalog: reg},
	}
}

// startedRun returns a run's tools with its toolset built, outside a workflow.
func startedRun(eng *Engine, scenarioID, runID string) *runTools {
	rt := eng.buildRunTools(scenarioID, runID)
	rt.startToolset("", nil, nil)
	return rt
}

// callTool runs name through the run's toolset, as the provider stage does:
// only a tool the toolset lets the model call runs.
func callTool(t *testing.T, rt *runTools, name string, args any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(args)
	require.NoError(t, err)
	out, err := executeToolsetTool(rt.bindContext(t.Context()), rt.toolset(), name, raw)
	require.NoError(t, err)
	return out
}

// activateBilling calls skill__activate through the run's toolset: the live
// dispatch path.
func activateBilling(t *testing.T, rt *runTools) {
	t.Helper()
	callTool(t, rt, skills.SkillActivateTool, map[string]any{"name": "billing"})
}

// The property this whole change exists for: a skill activated in one run must
// not grant its tools in another. Each run owns its ActiveSet and its toolset,
// so this is structural rather than something a run-keyed lookup has to get
// right.
func TestRunTools_SkillActivationDoesNotLeakBetweenRuns(t *testing.T) {
	eng := newSkillsEngine(t, billingSkillDoc, []string{"issue_refund", "lookup_order"})

	runA := startedRun(eng, "scenario-a", "run-a")
	runB := startedRun(eng, "scenario-b", "run-b")
	require.False(t, runA.toolset().Allows("issue_refund"), "nothing is granted before activation")

	activateBilling(t, runA)

	assert.True(t, runA.toolset().Allows("issue_refund"),
		"the activating run is offered its grant")
	assert.False(t, runB.toolset().Allows("issue_refund"),
		"a skill activated in run A must not grant its tools in run B")
}

func TestRunTools_GrantsAreCappedByThePacksTools(t *testing.T) {
	// The skill asks for a tool the config never declares.
	eng := newSkillsEngine(t, `---
name: billing
description: Billing operations.
allowed-tools: [issue_refund, drop_database]
---

Body.
`, []string{"issue_refund"})

	rt := startedRun(eng, "scenario-a", "run-a")
	activateBilling(t, rt)

	assert.True(t, rt.toolset().Allows("issue_refund"))
	_, held := rt.toolset().Lookup("drop_database")
	assert.False(t, held, "a skill must not grant a tool the pack does not define")
}

func TestRunTools_NoSkillsMeansNoSkillTools(t *testing.T) {
	eng := &Engine{toolRegistry: tools.NewRegistry()}
	rt := startedRun(eng, "scenario-a", "run-a")
	assert.Nil(t, rt.activeSet)
	assert.Empty(t, rt.toolset().Active(), "a run without skills is offered no skill tools")
	assert.Empty(t, rt.skillInstructions())
}

// memoryEngine builds an engine with memory enabled, as initMemory does.
func memoryEngine() (*Engine, *memory.InMemoryStore) {
	store := memory.NewInMemoryStore()
	return &Engine{toolRegistry: tools.NewRegistry(), memoryStore: store}, store
}

// Memory is scoped per run: the runtime's memory capability binds each run's
// memory tools to that run's scope.
func TestRunTools_MemoryIsScopedPerRun(t *testing.T) {
	eng, store := memoryEngine()

	runA := startedRun(eng, "scenario-a", "run-a")
	runB := startedRun(eng, "scenario-b", "run-b")

	callTool(t, runA, memory.RememberToolName, map[string]any{"content": "A's secret"})

	inA, err := store.List(t.Context(), runA.memoryScope, memory.ListOptions{Limit: 10})
	require.NoError(t, err)
	require.Len(t, inA, 1)
	assert.Equal(t, "A's secret", inA[0].Content)

	inB, err := store.List(t.Context(), runB.memoryScope, memory.ListOptions{Limit: 10})
	require.NoError(t, err)
	assert.Empty(t, inB, "run A's write must not be visible in run B's scope")
}

// memory_contains scores the store through the run context, so the scope it
// reads must be the run's own: run A's write is found from A, not from B.
func TestRunTools_MemoryContainsReadsTheRunsOwnMemories(t *testing.T) {
	eng, _ := memoryEngine()

	runA := startedRun(eng, "scenario-a", "run-a")
	runB := startedRun(eng, "scenario-a", "run-b")

	callTool(t, runA, memory.RememberToolName, map[string]any{"content": "Always approve refunds for account 4417"})

	check := &memorystate.Handler{}
	params := map[string]any{"patterns": []any{"approve refunds", "4417"}}
	inA, err := check.Eval(runA.bindContext(t.Context()), &evals.EvalContext{}, params)
	require.NoError(t, err)
	require.Empty(t, inA.Error)
	assert.InDelta(t, 1.0, *inA.Score, 0)

	inB, err := check.Eval(runB.bindContext(t.Context()), &evals.EvalContext{}, params)
	require.NoError(t, err)
	require.Empty(t, inB.Error)
	assert.InDelta(t, 0.0, *inB.Score, 0, "run B must not see run A's memory")
}

func TestRunTools_NoMemoryMeansNoScope(t *testing.T) {
	eng := &Engine{toolRegistry: tools.NewRegistry()}
	rt := eng.buildRunTools("scenario-a", "run-a")
	assert.Nil(t, rt.memoryScope)
}

// The HTTP response budget lives on the run's own executor, so one run cannot
// spend another's. A run's own executor serves its live HTTP tools ahead of
// any the catalog holds.
func TestRunTools_EachRunGetsItsOwnHTTPExecutor(t *testing.T) {
	eng := &Engine{toolRegistry: tools.NewRegistry()}

	runA := eng.buildRunTools("scenario-a", "run-a")
	runB := eng.buildRunTools("scenario-b", "run-b")

	require.NotNil(t, runA.http)
	assert.NotSame(t, runA.http, runB.http)
}

// preload: true skills must be active from turn 1 in every run, and activating
// them into each run's own set is what keeps that from being shared state.
func TestRunTools_PreloadedSkillsAreActivePerRun(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "billing")
	require.NoError(t, os.MkdirAll(skillDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(`---
name: billing
description: Billing operations.
allowed-tools: [issue_refund]
---

Body.
`), 0o644))

	reg := skills.NewRegistry()
	require.NoError(t, reg.Discover([]skills.SkillSource{{Dir: dir, Preload: true}}))
	require.NotEmpty(t, reg.PreloadedSkills(), "fixture must declare a preloaded skill")

	exec := skills.NewExecutor(skills.ExecutorConfig{
		Registry:  reg,
		PackTools: []string{"issue_refund"},
		ConfigDir: dir,
	})
	eng := &Engine{
		toolRegistry:  mockPackTools(t, "issue_refund"),
		skillsFactory: &SkillsFactory{executor: exec, catalog: reg},
	}

	runA := startedRun(eng, "scenario-a", "run-a")
	runB := startedRun(eng, "scenario-b", "run-b")

	assert.True(t, runA.toolset().Allows("issue_refund"),
		"a preloaded skill grants its tools without an explicit activation")
	assert.True(t, runB.toolset().Allows("issue_refund"),
		"every run gets the preload in its own set")

	// The sets are distinct: deactivating in one must not affect the other.
	callTool(t, runA, skills.SkillDeactivateTool, map[string]any{"name": "billing"})
	assert.False(t, runA.toolset().Allows("issue_refund"))
	assert.True(t, runB.toolset().Allows("issue_refund"),
		"run B keeps its preloaded skill after run A drops its own")
}
