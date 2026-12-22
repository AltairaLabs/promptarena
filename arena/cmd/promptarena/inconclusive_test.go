package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/engine"
	"github.com/AltairaLabs/promptarena/v2/arena/results"
	jsonrepo "github.com/AltairaLabs/promptarena/v2/arena/results/json"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"
)

func namedRun(id, scenario string) engine.RunResult {
	return engine.RunResult{
		RunID: id, ScenarioID: scenario, ProviderID: "p", Region: "default",
		ConversationAssertions: engine.AssertionsSummary{Passed: true},
	}
}

func inconclusiveNamed(id, scenario string) engine.RunResult {
	r := namedRun(id, scenario)
	r.Error, r.Inconclusive = "provider 503", true
	return r
}

func TestCIFailure_ExitCodes(t *testing.T) {
	passed, inconclusive := namedRun("a", "a"), inconclusiveNamed("b", "b")
	errored := namedRun("c", "c")
	errored.Error = "validation failed"
	failed := namedRun("d", "d")
	failed.ConversationAssertions = engine.AssertionsSummary{Failed: 1, Total: 1}

	assert.NoError(t, ciFailure([]engine.RunResult{passed}, nil))

	err := ciFailure([]engine.RunResult{passed, inconclusive}, nil)
	assert.EqualError(t, err,
		"inconclusive: 1 of 2 runs reached no verdict; re-run them with --rerun-inconclusive <results dir>")
	assert.Equal(t, 3, exitCodeFor(err))

	err = ciFailure([]engine.RunResult{inconclusive, errored}, nil)
	assert.EqualError(t, err, "execution failed: 1 runs had errors (and 1 runs were inconclusive)")
	assert.Equal(t, 1, exitCodeFor(err), "a failed run decides the exit code")

	err = ciFailure([]engine.RunResult{inconclusive, failed}, nil)
	assert.EqualError(t, err, "test failures: 1 assertions failed (and 1 runs were inconclusive)")
	assert.Equal(t, 1, exitCodeFor(err))

	err = ciFailure([]engine.RunResult{errored, failed}, nil)
	assert.EqualError(t, err, "execution failed: 1 runs had errors, 1 assertions failed")

	assert.Equal(t, 1, exitCodeFor(errors.New("bad config")))
}

func TestConvertToEngineRunResult_CarriesInconclusive(t *testing.T) {
	assert.True(t, convertToEngineRunResult(&statestore.RunResult{Inconclusive: true}).Inconclusive)
}

func saveRuns(t *testing.T, runs ...engine.RunResult) string {
	t.Helper()
	dir := t.TempDir()
	repo := jsonrepo.NewJSONResultRepository(dir)
	require.NoError(t, repo.SaveResults(runs))
	require.NoError(t, repo.SaveSummary(results.NewSummaryBuilder("c").BuildSummary(runs)))
	return dir
}

func TestRerun_ReplacesOnlyTheInconclusiveRuns(t *testing.T) {
	r, err := loadRerun(saveRuns(t,
		namedRun("a1", "a"), inconclusiveNamed("b1", "b"), inconclusiveNamed("gone1", "gone")))
	require.NoError(t, err)

	combo := func(s string) engine.RunCombination {
		return engine.RunCombination{ScenarioID: s, ProviderID: "p", Region: "default"}
	}
	plan := r.narrow(&engine.RunPlan{Combinations: []engine.RunCombination{combo("a"), combo("b")}})
	assert.Equal(t, []engine.RunCombination{combo("b")}, plan.Combinations)

	merged := r.merge([]engine.RunResult{namedRun("b2", "b")})
	assert.Equal(t, []string{"a1", "b2", "gone1"}, results.ExtractRunIDs(merged))
	assert.Equal(t, 1, results.CountInconclusive(merged), "a run the config no longer has keeps its result")
}

func TestRerun_NotRequestedChangesNothing(t *testing.T) {
	r, err := loadRerun("")
	require.NoError(t, err)
	plan := &engine.RunPlan{Combinations: []engine.RunCombination{{ScenarioID: "a"}}}
	runs := []engine.RunResult{namedRun("a1", "a")}
	assert.Same(t, plan, r.narrow(plan))
	assert.Equal(t, runs, r.merge(runs))
}

func TestLoadRerun_RefusesResultsItCannotReadInFull(t *testing.T) {
	_, err := loadRerun(t.TempDir())
	assert.ErrorContains(t, err, "--rerun-inconclusive")
	assert.ErrorContains(t, err, "index file not found")

	dir := saveRuns(t, namedRun("a1", "a"), inconclusiveNamed("b1", "b"))
	require.NoError(t, os.Remove(filepath.Join(dir, "a1.json")))
	_, err = loadRerun(dir)
	assert.ErrorContains(t, err, "read 1 of the 2 results index.json lists")
}

// The exit code reaches the process, through cobra.
func TestExecute_ExitsWithTheErrorsCode(t *testing.T) {
	var cmdErr error
	cmd := &cobra.Command{
		Use: "exit-code-test", SilenceUsage: true, SilenceErrors: true,
		RunE: func(*cobra.Command, []string) error { return cmdErr },
	}
	rootCmd.AddCommand(cmd)
	args, exit := os.Args, exitProcess
	t.Cleanup(func() {
		rootCmd.RemoveCommand(cmd)
		os.Args, exitProcess = args, exit
		rootCmd.SetArgs(nil)
	})
	os.Args = []string{"promptarena", "exit-code-test"}
	code := 0
	exitProcess = func(c int) { code = c }

	Execute()
	assert.Equal(t, 0, code)
	cmdErr = ciFailure([]engine.RunResult{inconclusiveNamed("b", "b")}, nil)
	Execute()
	assert.Equal(t, 3, code)
	cmdErr = errors.New("bad config")
	Execute()
	assert.Equal(t, 1, code)
}

// A subcommand with its own non-bool --verbose still runs: the root command
// reports that it can't read the flag and carries on.
func TestRootPreRun_NonBoolVerboseIsReportedNotFatal(t *testing.T) {
	cmd := &cobra.Command{Use: "x"}
	cmd.Flags().String("verbose", "", "")
	require.NoError(t, cmd.Flags().Set("verbose", "very"))

	read, write, err := os.Pipe()
	require.NoError(t, err)
	stderr := os.Stderr
	os.Stderr = write
	rootCmd.PersistentPreRun(cmd, nil)
	os.Stderr = stderr
	require.NoError(t, write.Close())
	out, err := io.ReadAll(read)
	require.NoError(t, err)
	assert.Contains(t, string(out), "Error getting verbose flag: trying to get bool value of flag of type string")
}
