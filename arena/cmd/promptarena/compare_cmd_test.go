package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/engine"
	"github.com/AltairaLabs/promptarena/v2/arena/results"
	"github.com/AltairaLabs/promptarena/v2/arena/results/compare"
	jsonrepo "github.com/AltairaLabs/promptarena/v2/arena/results/json"
)

// resultsDir writes a results directory as `run --formats json` does. rates
// maps a scenario to how many of its ten trials passed; those starting with
// "held" are labeled split=holdout.
func resultsDir(t *testing.T, rates map[string]int) string {
	t.Helper()
	dir := t.TempDir()
	var runs []engine.RunResult
	for id, passed := range rates {
		r := engine.RunResult{RunID: "run-" + id, ScenarioID: id, ProviderID: "mock", TrialResults: &engine.TrialResults{
			TrialCount: 10, PassRate: float64(passed) / 10, Passed: passed == 10, TotalCost: 1,
		}}
		if passed < 0 { // no trial reached a verdict
			r.Inconclusive = true
			r.TrialResults = &engine.TrialResults{TrialCount: 10, InconclusiveTrials: 10, Inconclusive: true}
		}
		if id[:4] == "held" {
			r.Labels = map[string]string{"split": "holdout"}
		}
		runs = append(runs, r)
	}
	repo := jsonrepo.NewJSONResultRepository(dir)
	require.NoError(t, repo.SaveResults(runs))
	require.NoError(t, repo.SaveSummary(results.NewSummaryBuilder("c.yaml").BuildSummary(runs)))
	return dir
}

func compareWith(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newCompareCmd()
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func TestCompareCmd_PrintsTheTableAndWritesBothReports(t *testing.T) {
	base := resultsDir(t, map[string]int{"easy": 5, "held": 9})
	cand := resultsDir(t, map[string]int{"easy": 10, "held": 6})
	outDir := filepath.Join(t.TempDir(), "cmp")

	out, err := compareWith(t, base, cand, "--holdout-label", "split=holdout", "--out", outDir)
	require.NoError(t, err, "without --max-regression a regression is only reported")
	assert.Contains(t, out, "| Held-out | 1 of 1 | 90% | 60% | -30 pts |")
	assert.Contains(t, out, "| Other | 1 of 1 | 50% | 100% | +50 pts |")

	md, err := os.ReadFile(filepath.Join(outDir, "comparison.md"))
	require.NoError(t, err)
	assert.Equal(t, out, string(md))
	data, err := os.ReadFile(filepath.Join(outDir, "comparison.json"))
	require.NoError(t, err)
	var r compare.Report
	require.NoError(t, json.Unmarshal(data, &r))
	assert.InDelta(t, -0.3, *r.HeldOut.Change, 1e-9)
	assert.Equal(t, "holdout", r.HoldoutLabel.Value)
}

func TestCompareCmd_JSONToStdoutWritesNoFiles(t *testing.T) {
	base := resultsDir(t, map[string]int{"easy": 5})
	out, err := compareWith(t, base, base, "--json")
	require.NoError(t, err)
	var r compare.Report
	require.NoError(t, json.Unmarshal([]byte(out), &r))
	assert.Equal(t, 1, r.Practice.Compared)
}

func TestCompareCmd_MaxRegression(t *testing.T) {
	base := resultsDir(t, map[string]int{"easy": 10, "held": 9})
	for name, tc := range map[string]struct {
		cand map[string]int
		args []string
		want string // empty: no error
		code int
	}{
		"held-out within the limit":   {map[string]int{"easy": 10, "held": 8}, []string{"--max-regression", "0.1"}, "", 0},
		"held-out beyond it":          {map[string]int{"easy": 10, "held": 7}, []string{"--max-regression", "0.1"}, "fell 20 points", 1},
		"zero allows no drop":         {map[string]int{"easy": 10, "held": 8}, []string{"--max-regression", "0"}, "fell 10 points", 1},
		"only the others regressed":   {map[string]int{"easy": 0, "held": 9}, []string{"--max-regression", "0"}, "", 0},
		"held-out not run":            {map[string]int{"easy": 10}, []string{"--max-regression", "0"}, "held", 3},
		"held-out reached no verdict": {map[string]int{"easy": 10, "held": -1}, []string{"--max-regression", "0"}, "held", 3},
		"out of range":                {map[string]int{"easy": 10, "held": 9}, []string{"--max-regression", "10"}, "between 0 and 1", 1},
	} {
		t.Run(name, func(t *testing.T) {
			args := append([]string{base, resultsDir(t, tc.cand), "--holdout-label", "split"}, tc.args...)
			_, err := compareWith(t, args...)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, tc.code, exitCodeFor(err))
		})
	}
}

// A gate that has no held-out scenarios to look at must not pass.
func TestCompareCmd_ALabelNothingCarriesIsAnError(t *testing.T) {
	base := resultsDir(t, map[string]int{"easy": 10})
	_, err := compareWith(t, base, base, "--holdout-label", "splt")
	require.ErrorContains(t, err, `no scenario carries the label "splt"`)
	_, err = compareWith(t, base, base, "--max-regression", "0")
	require.ErrorContains(t, err, "--max-regression needs --holdout-label")
}

func TestCompareCmd_UnreadableResults(t *testing.T) {
	base := resultsDir(t, map[string]int{"easy": 10, "hard": 10})
	_, err := compareWith(t, base, t.TempDir())
	require.ErrorContains(t, err, "candidate")

	require.NoError(t, os.Remove(filepath.Join(base, "run-hard.json")))
	_, err = compareWith(t, base, base)
	require.ErrorContains(t, err, "read 1 of the 2 results")
}

func TestCompareCmd_IsRegistered(t *testing.T) {
	found, _, err := rootCmd.Find([]string{"compare"})
	require.NoError(t, err)
	assert.Equal(t, "compare", found.Name())
	assert.False(t, errors.Is(err, errInconclusive))
	assert.IsType(t, &cobra.Command{}, found)
}

func TestCompareCmd_SeveralCandidates(t *testing.T) {
	base := resultsDir(t, map[string]int{"easy": 5, "held": 9})
	better := resultsDir(t, map[string]int{"easy": 10, "held": 10})
	worse := resultsDir(t, map[string]int{"easy": 2, "held": 4})

	out, err := compareWith(t, base, better, worse)
	require.NoError(t, err)
	assert.Contains(t, out, "## "+better+"\n")
	assert.Contains(t, out, "## "+worse+"\n")
	assert.Contains(t, out, "| easy | 50% (10) | 20% (10) | -30 pts |")

	out, err = compareWith(t, base, better, worse, "--json")
	require.NoError(t, err)
	var got struct {
		Comparisons []struct {
			CandidateDir string `json:"candidate_dir"`
			compare.Report
		} `json:"comparisons"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	require.Len(t, got.Comparisons, 2)
	assert.Equal(t, worse, got.Comparisons[1].CandidateDir)
	assert.InDelta(t, 0.3, *got.Comparisons[1].Candidate.PassRate, 1e-9)
}

// The gate holds for every candidate, and a regression outranks a candidate
// that could not be compared.
func TestCompareCmd_MaxRegressionJudgesEveryCandidate(t *testing.T) {
	base := resultsDir(t, map[string]int{"held": 9})
	unsure := resultsDir(t, map[string]int{"held": -1})
	worse := resultsDir(t, map[string]int{"held": 4})
	gate := []string{"--holdout-label", "split", "--max-regression", "0"}

	_, err := compareWith(t, append([]string{base, base, unsure, worse}, gate...)...)
	require.ErrorContains(t, err, worse+": the held-out pass rate fell 50 points")
	assert.Equal(t, 1, exitCodeFor(err))

	_, err = compareWith(t, append([]string{base, base, unsure}, gate...)...)
	require.ErrorContains(t, err, unsure)
	assert.Equal(t, 3, exitCodeFor(err))
}

func TestCompareCmd_RequireGain(t *testing.T) {
	held := func(passed ...int) map[string]int {
		out := map[string]int{"easy": 5}
		for i, n := range passed {
			out[fmt.Sprintf("held%d", i)] = n
		}
		return out
	}
	base := resultsDir(t, held(5, 5, 5, 5, 5, 0))
	for name, tc := range map[string]struct {
		cand map[string]int
		args []string
		want string // empty: no error
		code int
	}{
		"a gain across the board":     {held(8, 8, 7, 8, 8, 3), nil, "", 0},
		"a gain that could be chance": {held(6, 4, 6, 4, 10, 10), nil, "could be chance", 1},
		"no change":                   {held(5, 5, 5, 5, 5, 0), nil, "did not rise", 1},
		"a loss":                      {held(1, 1, 1, 1, 1, 0), nil, "did not rise", 1},
		"a loss is a regression first": {held(1, 1, 1, 1, 1, 0),
			[]string{"--max-regression", "0.05"}, "more than --max-regression", 1},
		"a scenario without a verdict": {held(8, 8, 7, 8, 8, -1), nil, "held5", 3},
	} {
		t.Run(name, func(t *testing.T) {
			args := append([]string{base, resultsDir(t, tc.cand), "--holdout-label", "split", "--require-gain"}, tc.args...)
			_, err := compareWith(t, args...)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, tc.code, exitCodeFor(err))
		})
	}
}

func TestCompareCmd_RequireGainNeedsEnoughHeldOutScenarios(t *testing.T) {
	base := resultsDir(t, map[string]int{"held0": 1, "held1": 1})
	cand := resultsDir(t, map[string]int{"held0": 9, "held1": 9})

	_, err := compareWith(t, base, cand, "--holdout-label", "split", "--require-gain")
	require.ErrorContains(t, err, "at least 5 held-out scenarios, got 2")
	assert.Equal(t, 3, exitCodeFor(err))

	_, err = compareWith(t, base, cand, "--require-gain")
	require.ErrorContains(t, err, "--require-gain needs --holdout-label")
}
