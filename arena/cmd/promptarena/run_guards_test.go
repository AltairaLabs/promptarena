package main

import (
	"bytes"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/engine"
	"github.com/AltairaLabs/promptarena/v2/arena/results"
	jsonrepo "github.com/AltairaLabs/promptarena/v2/arena/results/json"
)

func guardParams(t *testing.T, args ...string) (*RunParameters, error) {
	t.Helper()
	cmd := &cobra.Command{Use: "run"}
	registerGuardFlags(cmd)
	require.NoError(t, cmd.ParseFlags(args))
	params := &RunParameters{}
	return params, extractGuardFlags(cmd, params)
}

func TestGuardFlags(t *testing.T) {
	p, err := guardParams(t, "--max-cost", "5", "--max-errored", "0.2", "--min-sample", "4", "--estimate")
	require.NoError(t, err)
	assert.Equal(t, engine.RunGuards{MaxCostUSD: 5, MaxErrored: 0.2, MinSample: 4}, p.Guards)
	assert.True(t, p.Estimate)

	p, err = guardParams(t)
	require.NoError(t, err)
	assert.Equal(t, engine.RunGuards{MinSample: engine.DefaultGuardMinSample}, p.Guards)

	_, err = guardParams(t, "--max-cost", "0")
	assert.EqualError(t, err, "--max-cost must be more than 0")
	_, err = guardParams(t, "--max-errored", "20")
	assert.ErrorContains(t, err, "a share from 0 to 1")
	assert.NoError(t, extractGuardFlags(&cobra.Command{}, &RunParameters{}), "a command without the flags")
}

func TestCIFailure_StoppedEarlyIsNotAPass(t *testing.T) {
	skipped := namedRun("b", "b")
	skipped.Skipped = true
	stop := &engine.RunStop{Reason: engine.RunStopMaxCost, Detail: "max cost $5 reached", RunsNotRun: 1}

	err := ciFailure([]engine.RunResult{namedRun("a", "a"), skipped}, stop)
	assert.Equal(t, 3, exitCodeFor(err))
	assert.ErrorContains(t, err, "the run stopped early (max cost $5 reached) and 1 runs were not run")

	failed := namedRun("c", "c")
	failed.ConversationAssertions = engine.AssertionsSummary{Failed: 1, Total: 1}
	assert.Equal(t, 1, exitCodeFor(ciFailure([]engine.RunResult{failed, skipped}, stop)))
}

func TestRerun_IncludesRunsThatNeverRan(t *testing.T) {
	skipped := namedRun("b1", "b")
	skipped.Skipped = true
	r, err := loadRerun(saveRuns(t, namedRun("a1", "a"), skipped))
	require.NoError(t, err)
	merged := r.merge([]engine.RunResult{namedRun("b2", "b")})
	assert.Equal(t, []string{"a1", "b2"}, results.ExtractRunIDs(merged))
}

func TestIndex_SaysWhyTheRunStopped(t *testing.T) {
	repo := jsonrepo.NewJSONResultRepository(t.TempDir())
	summary := results.NewSummaryBuilder("c").BuildSummary([]engine.RunResult{namedRun("a", "a")})
	require.NoError(t, repo.SaveSummary(summary))
	index, err := repo.GetSummary()
	require.NoError(t, err)
	assert.NotContains(t, index, "stopped_early")

	summary.StoppedEarly = &engine.RunStop{Reason: "max_cost", Detail: "d", RunsCompleted: 1, RunsNotRun: 2}
	require.NoError(t, repo.SaveSummary(summary))
	index, err = repo.GetSummary()
	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{
		"reason": "max_cost", "detail": "d", "runs_completed": 1.0, "runs_not_run": 2.0,
	}, index["stopped_early"])
}

func TestPrintEstimate(t *testing.T) {
	var out bytes.Buffer
	printEstimate(&out, engine.PlanEstimate{
		Runs: 6, Exchanges: 12, CostUSD: 1.5, AssumedMaxTokens: true, Duplex: true,
		Providers: []engine.ProviderEstimate{
			{ProviderID: "claude", Calls: 12, InputTokens: 100, OutputTokens: 50, CostUSD: 1.5},
			{ProviderID: "local", Calls: 1},
		},
	})
	for _, want := range []string{
		"Planned runs:     6", "up to 12", "up to $1.5000",
		"claude: 12 calls, 100 input and 50 output tokens, $1.5000",
		"local: 1 calls, 0 input and 0 output tokens, free, or no price known",
		"counted at 1024 tokens", "Voice scenarios",
	} {
		assert.Contains(t, out.String(), want)
	}
}
