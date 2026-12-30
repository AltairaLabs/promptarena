package main

import (
	"errors"
	"fmt"
	"log"

	"github.com/AltairaLabs/promptarena/v2/arena/engine"
	"github.com/AltairaLabs/promptarena/v2/arena/results"
	jsonrepo "github.com/AltairaLabs/promptarena/v2/arena/results/json"
)

const flagRerunInconclusive = "rerun-inconclusive"

const (
	exitCodeFailure = 1
	// exitCodeInconclusive is `run --ci`'s exit code when no run failed but
	// some reached no verdict, so a pipeline can tell a fault of the harness
	// from one of the agent. 2 is left alone: a Go panic exits with it.
	exitCodeInconclusive = 3
)

// errInconclusive marks a `run --ci` error that is only about inconclusive
// runs.
var errInconclusive = errors.New("inconclusive")

// exitCodeFor is the exit code a command's error ends the process with.
func exitCodeFor(err error) int {
	if errors.Is(err, errInconclusive) {
		return exitCodeInconclusive
	}
	return exitCodeFailure
}

// ciFailure is the error `run --ci` ends with, or nil when every run passed.
// Any failed run decides it; inconclusive runs alone, or a run that stopped
// before finishing its plan, give errInconclusive.
func ciFailure(runs []engine.RunResult, stop *engine.RunStop) error {
	_, errorCount := countResultsByStatus(runs)
	failedAssertions := countFailedAssertions(runs)
	inconclusive := results.CountInconclusive(runs)
	suffix := ""
	if inconclusive > 0 {
		suffix = fmt.Sprintf(" (and %d runs were inconclusive)", inconclusive)
	}
	switch {
	case errorCount > 0 && failedAssertions > 0:
		return fmt.Errorf("execution failed: %d runs had errors, %d assertions failed%s",
			errorCount, failedAssertions, suffix)
	case errorCount > 0:
		return fmt.Errorf("execution failed: %d runs had errors%s", errorCount, suffix)
	case failedAssertions > 0:
		return fmt.Errorf("test failures: %d assertions failed%s", failedAssertions, suffix)
	case stop != nil:
		return fmt.Errorf("%w: the run stopped early (%s) and %d runs were not run; run them with --%s <results dir>",
			errInconclusive, stop.Detail, stop.RunsNotRun, flagRerunInconclusive)
	case inconclusive > 0:
		return fmt.Errorf("%w: %d of %d runs reached no verdict; re-run them with --%s <results dir>",
			errInconclusive, inconclusive, len(runs), flagRerunInconclusive)
	}
	return nil
}

// rerun is what --rerun-inconclusive re-runs: the runs of an earlier run's
// results that reached no verdict, inconclusive or skipped. A nil rerun leaves the plan and the results alone.
type rerun struct {
	prior  []engine.RunResult
	groups map[engine.TrialGroupKey]bool
}

// loadRerun reads an earlier run's JSON results from dir, or returns nil when
// dir is empty. A result listed in index.json that can't be read is an error:
// leaving it out would drop it from the merged report.
func loadRerun(dir string) (*rerun, error) {
	if dir == "" {
		return nil, nil
	}
	prior, err := loadResultsDir(dir)
	if err != nil {
		return nil, fmt.Errorf("--%s: %w", flagRerunInconclusive, err)
	}
	r := &rerun{prior: prior, groups: map[engine.TrialGroupKey]bool{}}
	for i := range prior {
		if prior[i].Inconclusive || prior[i].Skipped {
			r.groups[prior[i].GroupKey()] = true
		}
	}
	return r, nil
}

// loadResultsDir reads the results of an earlier run. A result that index.json
// lists and can't be read is an error, not a gap.
func loadResultsDir(dir string) ([]engine.RunResult, error) {
	repo := jsonrepo.NewJSONResultRepository(dir)
	runs, err := repo.LoadResults()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	index, err := repo.GetSummary()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	if ids, _ := index["run_ids"].([]interface{}); len(ids) != len(runs) {
		return nil, fmt.Errorf("%s: read %d of the %d results index.json lists", dir, len(runs), len(ids))
	}
	return runs, nil
}

// narrow keeps the plan's runs that reached no verdict. One the plan no longer
// has (a renamed scenario, a --scenario filter) keeps its earlier result.
func (r *rerun) narrow(plan *engine.RunPlan) *engine.RunPlan {
	if r == nil {
		return plan
	}
	plan = plan.Only(r.groups)
	planned := map[engine.TrialGroupKey]bool{}
	for i := range plan.Combinations {
		c := &plan.Combinations[i]
		planned[engine.TrialGroupKey{
			ScenarioID: c.ScenarioID, DataRowID: c.DataRowID, ProviderID: c.ProviderID, Region: c.Region,
		}] = true
	}
	if missing := len(r.groups) - len(planned); missing > 0 {
		log.Printf("Warning: %d runs to re-run are not in this config or its filters; keeping their earlier results",
			missing)
	}
	return plan
}

// merge returns the earlier results with each re-run one replaced.
func (r *rerun) merge(runs []engine.RunResult) []engine.RunResult {
	if r == nil {
		return runs
	}
	fresh := make(map[engine.TrialGroupKey]engine.RunResult, len(runs))
	for i := range runs {
		fresh[runs[i].GroupKey()] = runs[i]
	}
	merged := make([]engine.RunResult, len(r.prior))
	for i := range r.prior {
		merged[i] = r.prior[i]
		if again, ok := fresh[r.prior[i].GroupKey()]; ok && r.groups[r.prior[i].GroupKey()] {
			merged[i] = again
		}
	}
	return merged
}
