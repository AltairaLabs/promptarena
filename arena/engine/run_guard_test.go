package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"
)

const guardKitHead = `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: %s
metadata:
  name: %s
spec:
`

// guardKit is an engine with one scenario per entry of trials (s0, s1, ...),
// each a single "hi" to the agent that the provider spec describes.
func guardKit(t *testing.T, provider string, trials ...int) *Engine {
	t.Helper()
	dir := t.TempDir()
	write := func(name, kind, id, body string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name),
			[]byte(fmt.Sprintf(guardKitHead, kind, id)+body), 0o600))
	}
	scenarios := ""
	for i, n := range trials {
		id := fmt.Sprintf("s%d", i)
		write(id+".yaml", "Scenario", id, fmt.Sprintf(
			"  id: %s\n  task_type: p\n  description: d\n  trials: %d\n  turns:\n    - {role: user, content: hi}\n", id, n))
		scenarios += "    - file: " + id + ".yaml\n"
	}
	write("p.yaml", "PromptConfig", "p",
		"  task_type: p\n  version: v1.0.0\n  description: d\n  system_template: \"You help.\"\n")
	write("agent.yaml", "Provider", "agent", "  id: agent\n"+provider)
	write("arena.yaml", "Arena", "a", "  prompt_configs:\n    - {id: p, file: p.yaml}\n  providers:\n    - file: agent.yaml\n"+
		"  scenarios:\n"+scenarios+"  defaults:\n    temperature: 0\n    max_tokens: 100\n")
	eng, err := NewEngineFromConfigFile(filepath.Join(dir, "arena.yaml"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = eng.Close() })
	return eng
}

const (
	workingAgent = "  type: mock\n  model: m\n"
	brokenAgent  = "  type: ollama\n  model: m\n  base_url: http://127.0.0.1:9\n"
)

func runGuarded(t *testing.T, eng *Engine, g RunGuards) []*statestore.RunResult {
	t.Helper()
	require.NoError(t, eng.SetRunGuards(g))
	plan, err := eng.GenerateRunPlan(nil, nil, nil, nil)
	require.NoError(t, err)
	ids, err := eng.ExecuteRuns(context.Background(), plan, 1)
	require.NoError(t, err)
	out := make([]*statestore.RunResult, len(ids))
	for i, id := range ids {
		out[i], err = eng.GetStateStore().(*statestore.ArenaStateStore).GetResult(context.Background(), id)
		require.NoError(t, err)
	}
	return out
}

func TestRunGuards_MaxCostSkipsTheRunsLeft(t *testing.T) {
	eng := guardKit(t, workingAgent, 1, 1, 1)
	skipped := 0
	eng.RegisterTrialsSkippedHook(func(n int) { skipped += n })

	res := runGuarded(t, eng, RunGuards{MaxCostUSD: 1e-9})

	require.Len(t, res, 3, "every planned run is in the results")
	assert.False(t, res[0].Skipped)
	assert.Positive(t, res[0].Cost.TotalCost)
	for i, r := range res[1:] {
		assert.True(t, r.Skipped)
		assert.Equal(t, fmt.Sprintf("s%d", i+1), r.ScenarioID)
		assert.Contains(t, r.SkipReason, "not run: max cost $0.000000001 reached")
	}
	stop := eng.RunStop()
	require.NotNil(t, stop)
	assert.Equal(t, []any{RunStopMaxCost, 1, 2}, []any{stop.Reason, stop.RunsCompleted, stop.RunsNotRun})
	assert.Equal(t, 2, skipped, "progress displays take the runs off their total")
}

// A trial group cut short passed fewer trials than its scenario asks for, so
// it must not read as a pass.
func TestRunGuards_TrialGroupCutShortIsInconclusive(t *testing.T) {
	eng := guardKit(t, workingAgent, 3, 2)
	res := runGuarded(t, eng, RunGuards{MaxCostUSD: 1e-9})

	require.Len(t, res, 2)
	tr := res[0].TrialResults.(*TrialResults)
	assert.Equal(t, []int{1, 2}, []int{tr.TrialCount, tr.TrialsNotRun})
	assert.False(t, tr.Passed)
	assert.True(t, res[0].Inconclusive)
	assert.Equal(t, "2 of 3 trials were not run: the run stopped early", res[0].Error)

	assert.True(t, res[1].Skipped, "a group that never started is one skipped result")
	assert.Equal(t, "s1", res[1].ScenarioID)
	assert.Equal(t, 4, eng.RunStop().RunsNotRun)
}

func TestTrialResultsCutShort_FailedGroupStaysFailed(t *testing.T) {
	tr := &TrialResults{}
	tr.cutShort(2)
	assert.False(t, tr.Inconclusive)
	assert.Equal(t, 2, tr.TrialsNotRun)
}

func TestRunGuards_BudgetedTrialsStopToo(t *testing.T) {
	eng := guardKit(t, workingAgent, 3)
	eng.scenarios["s0"].TrialBudget = &arenaconfig.TrialBudget{MaxCostUSD: 100}
	res := runGuarded(t, eng, RunGuards{MaxCostUSD: 1e-9})
	require.Len(t, res, 1)
	assert.Equal(t, 2, res[0].TrialResults.(*TrialResults).TrialsNotRun)
}

func TestRunGuards_MaxErroredWaitsForItsSample(t *testing.T) {
	eng := guardKit(t, brokenAgent, 1, 1, 1, 1)
	res := runGuarded(t, eng, RunGuards{MaxErrored: 0.5, MinSample: 2})

	assert.Equal(t, []bool{false, false, true, true},
		[]bool{res[0].Skipped, res[1].Skipped, res[2].Skipped, res[3].Skipped})
	assert.Equal(t, RunStopMaxErrored, eng.RunStop().Reason)
	assert.Equal(t, "2 of 2 runs errored, at or over the max errored share 0.5", eng.RunStop().Detail)
}

func TestRunGuards_NothingLeftToStop(t *testing.T) {
	eng := guardKit(t, workingAgent, 1)
	res := runGuarded(t, eng, RunGuards{MaxCostUSD: 1e-9})
	assert.False(t, res[0].Skipped)
	assert.Nil(t, eng.RunStop(), "a limit met by the last run stopped nothing")

	eng = guardKit(t, workingAgent, 2, 1)
	res = runGuarded(t, eng, RunGuards{MaxCostUSD: 100, MaxErrored: 0.1, MinSample: 1})
	assert.Len(t, res, 2)
	assert.Nil(t, eng.RunStop())
}

func TestRunGuards_Validate(t *testing.T) {
	assert.NoError(t, RunGuards{MaxCostUSD: 1, MaxErrored: 1, MinSample: 1}.Validate())
	assert.ErrorContains(t, (&Engine{}).SetRunGuards(RunGuards{MaxErrored: 20}), "a share from 0 to 1, got 20")
	assert.ErrorContains(t, RunGuards{MaxCostUSD: -1}.Validate(), "max cost must not be negative")
	assert.ErrorContains(t, RunGuards{MinSample: -1}.Validate(), "min sample must not be negative")
}
