package engine

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	arenastore "github.com/AltairaLabs/promptarena/v2/arena/statestore"
)

// DefaultGuardMinSample is how many runs must finish before RunGuards.MaxErrored
// is checked, when MinSample is not set.
const DefaultGuardMinSample = 10

// What a recorded eval's run stores where a scenario's has its own: the
// provider is in the recording.
const (
	defaultRegion   = "default"
	evalRunProvider = "eval"
)

// Reasons a run guard stopped a dispatch, in RunStop.Reason.
const (
	RunStopMaxCost    = "max_cost"
	RunStopMaxErrored = "max_errored"
)

// RunGuards stop a dispatch early: no new run starts once one is met, and the
// runs in flight finish. The zero value never stops one.
type RunGuards struct {
	// MaxCostUSD stops once the finished runs have cost this much.
	MaxCostUSD float64
	// MaxErrored stops once this share (0 to 1) of the finished runs reached
	// no verdict: an error, a timeout or a transient provider failure stopped
	// them. A run that failed its assertions has a verdict and doesn't count.
	MaxErrored float64
	// MinSample is how many runs must finish before MaxErrored is checked;
	// 0 means DefaultGuardMinSample.
	MinSample int
}

// Validate rejects limits that could never apply.
func (g RunGuards) Validate() error {
	switch {
	case g.MaxCostUSD < 0:
		return fmt.Errorf("max cost must not be negative, got %v", g.MaxCostUSD)
	case g.MaxErrored < 0 || g.MaxErrored > 1:
		return fmt.Errorf("max errored is a share from 0 to 1, got %v", g.MaxErrored)
	case g.MinSample < 0:
		return fmt.Errorf("min sample must not be negative, got %d", g.MinSample)
	}
	return nil
}

// RunStop reports why a dispatch stopped early.
type RunStop struct {
	// Reason is "max_cost" or "max_errored".
	Reason string `json:"reason"`
	// Detail says what was reached, e.g. "max cost $5.00 reached ($5.12 spent)".
	Detail string `json:"detail"`
	// RunsCompleted and RunsNotRun count the plan's runs, each trial on its own.
	RunsCompleted int `json:"runs_completed"`
	RunsNotRun    int `json:"runs_not_run"`
}

// SetRunGuards sets the limits ExecuteRuns stops at.
func (e *Engine) SetRunGuards(g RunGuards) error {
	if err := g.Validate(); err != nil {
		return err
	}
	e.runGuards = g
	return nil
}

// RunStop reports why the last ExecuteRuns stopped early, or nil when it ran
// its whole plan.
func (e *Engine) RunStop() *RunStop {
	return e.runStop
}

// runGuard applies RunGuards to one dispatch. It is safe for the concurrent
// run workers.
type runGuard struct {
	cfg RunGuards

	mu       sync.Mutex
	finished int
	errored  int
	cost     float64
	reason   string
	detail   string
	notRun   []RunCombination
}

// skip reports whether combo must not start because a guard was met, and
// records it as not run.
func (g *runGuard) skip(combo RunCombination) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.reason == "" {
		return false
	}
	g.notRun = append(g.notRun, combo)
	return true
}

// record counts a finished run and checks the limits.
func (g *runGuard) record(cost float64, errored bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.finished++
	g.cost += cost
	if errored {
		g.errored++
	}
	if g.reason != "" {
		return
	}
	minSample := g.cfg.MinSample
	if minSample == 0 {
		minSample = DefaultGuardMinSample
	}
	switch {
	case g.cfg.MaxCostUSD > 0 && g.cost >= g.cfg.MaxCostUSD:
		g.reason = RunStopMaxCost
		g.detail = fmt.Sprintf("max cost $%s reached ($%.4f spent)",
			strconv.FormatFloat(g.cfg.MaxCostUSD, 'f', -1, 64), g.cost)
	case g.cfg.MaxErrored > 0 && g.finished >= minSample &&
		float64(g.errored) >= g.cfg.MaxErrored*float64(g.finished):
		g.reason = RunStopMaxErrored
		g.detail = fmt.Sprintf("%d of %d runs errored, at or over the max errored share %s",
			g.errored, g.finished, strconv.FormatFloat(g.cfg.MaxErrored, 'f', -1, 64))
	}
}

// stop returns why the dispatch stopped, or nil when every run was started.
// A limit met by the last runs stopped nothing.
func (g *runGuard) stop() *RunStop {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.notRun) == 0 {
		return nil
	}
	return &RunStop{Reason: g.reason, Detail: g.detail, RunsCompleted: g.finished, RunsNotRun: len(g.notRun)}
}

// recordFinished counts a finished run against the guards.
func (e *Engine) recordFinished(ctx context.Context, guard *runGuard, runID string) {
	store, ok := e.stateStore.(*arenastore.ArenaStateStore)
	if !ok {
		return
	}
	rr, err := store.GetResult(ctx, runID)
	if err != nil {
		guard.record(0, true)
		return
	}
	trial := loadTrialResults(store, []string{runID}, nil)[0]
	guard.record(rr.Cost.TotalCost, rr.Skipped || trial.withoutVerdict())
}

// reportNotRun accounts for the runs a guard kept from starting. A trial group
// that did start is reported short of its trials (trialBudgets.notRun). Every
// other run, or whole group, gets a skipped result of its own, whose run ID is
// returned, so the reports list everything the plan had.
func (e *Engine) reportNotRun(
	ctx context.Context, guard *runGuard, plan []RunCombination, runIDs []string, batchID string, budgets *trialBudgets,
) []string {
	stop := guard.stop()
	e.runStop = stop
	if stop == nil {
		return nil
	}
	started := map[TrialGroupKey]bool{}
	for i := range plan {
		if runIDs[i] != "" && plan[i].TotalTrials > 1 {
			started[trialGroupKey(plan[i])] = true
		}
	}

	var ids []string
	reported := map[TrialGroupKey]bool{}
	for i := range guard.notRun {
		combo := &guard.notRun[i]
		key := trialGroupKey(*combo)
		e.reportSkippedTrials(key, TrialBudgetResult{TrialsSkipped: 1, StoppedBy: stop.Reason})
		if started[key] {
			budgets.addNotRun(key)
			continue
		}
		if combo.TotalTrials > 1 && reported[key] {
			continue
		}
		reported[key] = true
		if id := e.saveNotRun(ctx, combo, batchID, "not run: "+stop.Detail); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// saveNotRun stores a skipped result for a run that never started.
func (e *Engine) saveNotRun(ctx context.Context, combo *RunCombination, batchID, reason string) string {
	store, ok := e.stateStore.(*arenastore.ArenaStateStore)
	if !ok {
		return ""
	}
	now := time.Now()
	meta := &arenastore.RunMetadata{
		RunID: generateRunID(*combo, batchID), Region: combo.Region, ScenarioID: combo.ScenarioID,
		ProviderID: combo.ProviderID, Labels: e.runLabels(*combo), Params: e.runParams(*combo),
		StartTime: now, EndTime: now, Skipped: true, SkipReason: reason,
	}
	if combo.EvalID != "" {
		// As executeEvalRun stores one.
		meta.ScenarioID, meta.ProviderID, meta.Region = combo.EvalID, evalRunProvider, defaultRegion
	}
	if err := store.SaveMetadata(ctx, meta.RunID, meta); err != nil {
		return ""
	}
	return meta.RunID
}
