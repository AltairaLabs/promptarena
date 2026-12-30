package compare

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/engine"

	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// trials is one scenario's group of n trials, passed of which passed, on one
// provider.
func trials(scenario, provider string, n, passed, inconclusive int, labels map[string]string) engine.RunResult {
	return engine.RunResult{
		RunID: scenario + "-" + provider, ScenarioID: scenario, ProviderID: provider, Labels: labels,
		Duration: 2 * time.Second,
		TrialResults: &engine.TrialResults{
			TrialCount: n, PassRate: float64(passed) / float64(n), InconclusiveTrials: inconclusive,
			ErroredTrials: inconclusive, Passed: passed == n, TotalCost: 0.1 * float64(n),
		},
	}
}

var heldOut = map[string]string{"split": "holdout"}

func one(scenario, errMsg string, cost float64) engine.RunResult {
	return engine.RunResult{
		RunID: scenario, ScenarioID: scenario, Error: errMsg, Duration: time.Second,
		Cost: types.CostInfo{TotalCost: cost},
	}
}

// A practice gain and a held-out loss are reported apart, not averaged away.
func TestCompare_HeldOutApartFromTheRest(t *testing.T) {
	base := []engine.RunResult{trials("a", "p", 10, 5, 0, nil), trials("h", "p", 10, 9, 0, heldOut)}
	cand := []engine.RunResult{trials("a", "p", 10, 10, 0, nil), trials("h", "p", 10, 6, 0, heldOut)}

	r := Compare(base, cand, Label{Key: "split", Value: "holdout"})

	require.Len(t, r.Scenarios, 2)
	assert.InDelta(t, 0.5, *r.Practice.Change, 1e-9)
	assert.InDelta(t, -0.3, *r.HeldOut.Change, 1e-9)
	assert.False(t, r.Scenarios[0].HeldOut)
	assert.True(t, r.Scenarios[1].HeldOut)
	assert.InDelta(t, -0.3, *r.Scenarios[1].Change, 1e-9)
	assert.True(t, r.Scenarios[1].Candidate.Flaky)
	assert.InDelta(t, 2.0, r.Baseline.TotalCost, 1e-9)
	assert.InDelta(t, 0.1, r.Baseline.CostPerTrial, 1e-9)
	assert.InDelta(t, 2.0, r.Candidate.AverageSeconds, 1e-9)
}

// A scenario counts once in a total, whatever its number of trials.
func TestCompare_TotalsWeighScenariosEqually(t *testing.T) {
	base := []engine.RunResult{trials("a", "p", 100, 100, 0, nil), trials("b", "p", 2, 0, 0, nil)}
	r := Compare(base, base, Label{})
	assert.InDelta(t, 0.5, *r.Practice.Baseline, 1e-9)
	assert.InDelta(t, 0.0, *r.Practice.Change, 1e-9)
	assert.Equal(t, 2, r.Practice.Compared)
	assert.Zero(t, r.HeldOut.Scenarios)
}

// A trial that reached no verdict is left out of the pass rate and counted
// apart: an outage must not read as a regression.
func TestCompare_InconclusiveTrialsAreNotFailures(t *testing.T) {
	base := []engine.RunResult{trials("a", "p", 4, 4, 0, heldOut), trials("b", "p", 4, 4, 0, heldOut)}
	cand := []engine.RunResult{trials("a", "p", 4, 2, 2, heldOut), trials("b", "p", 4, 0, 4, heldOut)}

	r := Compare(base, cand, Label{Key: "split"})

	a, b := r.Scenarios[0], r.Scenarios[1]
	assert.InDelta(t, 1.0, *a.Candidate.PassRate, 1e-9)
	assert.Equal(t, 2, a.Candidate.Inconclusive)
	assert.Equal(t, 2, a.Candidate.Errored)
	assert.Nil(t, b.Candidate.PassRate, "no trial of b reached a verdict")
	assert.Nil(t, b.Change)
	assert.Empty(t, b.Flip)
	assert.Equal(t, 1, r.HeldOut.Compared)
	assert.Equal(t, []string{"b"}, r.HeldOut.NotCompared)
}

// A scenario run on several providers is one row, and a flip is a change of
// verdict.
func TestCompare_ProvidersFoldIntoTheScenarioAndFlips(t *testing.T) {
	base := []engine.RunResult{
		trials("a", "p1", 2, 2, 0, nil), trials("a", "p2", 2, 2, 0, nil),
		one("fixed", "boom", 0), one("gone", "", 0), one("same", "", 0),
	}
	cand := []engine.RunResult{
		trials("a", "p1", 2, 2, 0, nil), trials("a", "p2", 2, 1, 0, nil),
		one("fixed", "", 0), one("new", "", 0), one("same", "", 0),
	}
	r := Compare(base, cand, Label{})

	rows := map[string]Scenario{}
	for _, s := range r.Scenarios {
		rows[s.ID] = s
	}
	assert.Equal(t, 4, rows["a"].Candidate.Trials)
	assert.InDelta(t, 0.75, *rows["a"].Candidate.PassRate, 1e-9)
	assert.Equal(t, FlipBroke, rows["a"].Flip)
	assert.Equal(t, FlipFixed, rows["fixed"].Flip)
	assert.Empty(t, rows["same"].Flip)
	assert.Nil(t, rows["gone"].Candidate)
	assert.Nil(t, rows["new"].Baseline)
	assert.Equal(t, []string{"gone", "new"}, r.Practice.NotCompared)
}

// A single run that was skipped or inconclusive has no verdict.
func TestCompare_SingleRunsWithoutAVerdict(t *testing.T) {
	skipped, unsure := one("s", "", 0), one("i", "timeout", 0)
	skipped.Skipped, unsure.Inconclusive = true, true
	r := Compare([]engine.RunResult{skipped, unsure}, nil, Label{})
	assert.Equal(t, 1, r.Scenarios[0].Baseline.Inconclusive)
	assert.Equal(t, 1, r.Scenarios[0].Baseline.Errored)
	assert.Equal(t, 0, r.Scenarios[1].Baseline.Trials, "a skipped run never ran")
	assert.Nil(t, r.Scenarios[1].Baseline.PassRate)
}

func TestParseLabel(t *testing.T) {
	assert.Equal(t, Label{Key: "split", Value: "holdout"}, ParseLabel("split=holdout"))
	assert.Equal(t, Label{Key: "holdout"}, ParseLabel("holdout"))
	assert.False(t, Label{}.matches(map[string]string{"": "x"}), "no label holds nothing out")
	assert.False(t, Label{Key: "split", Value: "holdout"}.matches(map[string]string{"split": "train"}))
}

func TestMarkdown(t *testing.T) {
	base := []engine.RunResult{trials("a", "p", 10, 10, 0, nil), trials("h", "p", 10, 9, 0, heldOut), one("gone", "", 0)}
	cand := []engine.RunResult{trials("a", "p", 10, 5, 1, nil), trials("h", "p", 10, 10, 0, heldOut)}
	md := Markdown(Compare(base, cand, Label{Key: "split"}))

	assert.Contains(t, md, "| a | 100% (10) | 56% (9) | -44 pts | now fails, flaky, 1 inconclusive |")
	assert.Contains(t, md, "| h | 90% (10) | 100% (10) | +10 pts | now passes |")
	assert.Contains(t, md, "| gone | 100% (1) | not run | – |")
	assert.Contains(t, md, "| Held-out | 1 of 1 | 90% | 100% | +10 pts | – |")
	assert.Contains(t, md, "| Other | 1 of 2 | 100% | 56% | -44 pts | – |")
}

// budgeted is a group of trials that ran under a cost cap.
func budgeted(scenario string, n, passed, stopped, inconclusive int, cost, budget float64) engine.RunResult {
	r := trials(scenario, "p", n, passed, inconclusive, nil)
	r.CostCapUSD = budget
	r.TrialResults.TotalCost = cost
	r.TrialResults.BudgetStoppedTrials = stopped
	return r
}

// Failed trials cost money too, so they count toward the price of a success. An
// outage is left out of the pass rate, and a stop at the budget is not.
func TestCompare_UsageForAnEqualBudget(t *testing.T) {
	base := []engine.RunResult{budgeted("a", 5, 2, 2, 1, 1.0, 0.5)}
	r := Compare(base, []engine.RunResult{budgeted("a", 5, 0, 5, 0, 2.5, 0.5)}, Label{})

	b, c := r.Baseline, r.Candidate
	assert.Equal(t, 2, b.Passed)
	assert.Equal(t, 1, b.Inconclusive)
	assert.Equal(t, 2, b.BudgetStopped)
	assert.InDelta(t, 0.5, *b.PassRate, 1e-9)
	assert.InDelta(t, 0.5, *b.CostPerSuccess, 1e-9)
	assert.InDelta(t, 0.1500, *b.PassRateLow, 1e-4)
	assert.InDelta(t, 0.8500, *b.PassRateHigh, 1e-4)
	assert.InDelta(t, 0.0, *c.PassRate, 1e-9)
	assert.InDelta(t, 0.4345, *c.PassRateHigh, 1e-4)
	assert.Nil(t, c.CostPerSuccess, "nothing succeeded")
	assert.Empty(t, r.BudgetsDiffer)
}

func TestCompare_UsageWithoutAVerdict(t *testing.T) {
	u := Compare([]engine.RunResult{trials("a", "p", 3, 0, 3, nil)}, nil, Label{}).Baseline
	assert.Equal(t, 3, u.Inconclusive)
	assert.Nil(t, u.PassRate)
	assert.Nil(t, u.PassRateLow)
}

// A single run stopped at the cost cap counts; one stopped at another limit
// does not.
func TestCompare_SingleRunsStoppedAtTheBudget(t *testing.T) {
	cost, rounds := one("a", "over", 1), one("b", "over", 1)
	cost.StopLimit, rounds.StopLimit = "max_cost_usd", "max_rounds"
	u := Compare([]engine.RunResult{cost, rounds, one("c", "", 1)}, nil, Label{}).Baseline
	assert.Equal(t, 1, u.BudgetStopped)
	assert.Equal(t, 1, u.Passed)
	assert.InDelta(t, 3.0, *u.CostPerSuccess, 1e-9)
}

// The average is over every trial, not the one trial that stands for the group.
func TestCompare_AverageSecondsCoversEveryTrial(t *testing.T) {
	a, b := trials("a", "p", 3, 3, 0, nil), one("b", "", 0)
	a.TrialResults.AverageSeconds = 5
	u := Compare([]engine.RunResult{a, b}, nil, Label{}).Baseline
	assert.InDelta(t, 4.0, u.AverageSeconds, 1e-9)
}

// Only a cap known on both sides can differ: older results do not record one.
func TestCompare_BudgetsDiffer(t *testing.T) {
	base := []engine.RunResult{
		budgeted("a", 1, 1, 0, 0, 1, 0.5), budgeted("b", 1, 1, 0, 0, 1, 0.5), budgeted("c", 1, 1, 0, 0, 1, 0),
	}
	cand := []engine.RunResult{
		budgeted("a", 1, 1, 0, 0, 1, 0.5), budgeted("b", 1, 1, 0, 0, 1, 0.25), budgeted("c", 1, 1, 0, 0, 1, 0.5),
	}
	r := Compare(base, cand, Label{})
	assert.Equal(t, []string{"b"}, r.BudgetsDiffer)
	assert.InDelta(t, 0.25, r.Candidate.MinCostCapUSD, 1e-9)
	assert.InDelta(t, 0.5, r.Candidate.MaxCostCapUSD, 1e-9)

	md := Markdown(r)
	assert.Contains(t, md, "| Budget per run | $0.5000 | $0.2500 to $0.5000 |")
	assert.Contains(t, md, "Warning: the budget per run differs for: b")
}

func TestMarkdown_Usage(t *testing.T) {
	md := Markdown(Compare(
		[]engine.RunResult{budgeted("a", 5, 2, 2, 1, 1.0, 0.5)},
		[]engine.RunResult{budgeted("a", 5, 0, 5, 0, 2.5, 0.5)}, Label{}))
	assert.Contains(t, md, "| Pass rate (95% range) | 50% (15% to 85%) | 0% (0% to 43%) |")
	assert.Contains(t, md, "| Cost per success | $0.5000 | – |")
	assert.Contains(t, md, "| Stopped at budget | 2 | 5 |")
	assert.Contains(t, md, "| Inconclusive | 1 | 0 |")
	assert.Contains(t, md, "| Budget per run | $0.5000 | $0.5000 |")
	assert.NotContains(t, md, "Warning")
}

// set is held-out scenarios h0, h1, ... of 10 trials, passed[i] of which passed.
func set(passed ...int) []engine.RunResult {
	var out []engine.RunResult
	for i, n := range passed {
		out = append(out, trials(fmt.Sprintf("h%d", i), "p", 10, n, 0, heldOut))
	}
	return out
}

// The range of a change says whether it could be chance: it depends on how far
// the scenarios agree, not only on the mean.
func TestCompare_RangeOfTheChange(t *testing.T) {
	split := Label{Key: "split"}

	steady := Compare(set(5, 5, 5, 5, 5, 5), set(7, 8, 7, 8, 7, 8), split).HeldOut
	require.NotNil(t, steady.ChangeLow)
	assert.InDelta(t, 0.25, *steady.Change, 1e-9)
	assert.Greater(t, *steady.ChangeLow, 0.15)
	assert.Less(t, *steady.ChangeHigh, 0.35)

	// The same mean gain from one scenario out of six.
	lucky := Compare(set(5, 5, 5, 5, 5, 0), set(6, 4, 6, 4, 10, 10), split).HeldOut
	assert.InDelta(t, 0.25, *lucky.Change, 1e-9)
	assert.LessOrEqual(t, *lucky.ChangeLow, 0.01)
	assert.Greater(t, *lucky.ChangeHigh, 0.45)

	again := Compare(set(5, 5, 5, 5, 5, 0), set(6, 4, 6, 4, 10, 10), split).HeldOut
	assert.Equal(t, *lucky.ChangeLow, *again.ChangeLow, "the same results give the same range")
}

func TestCompare_NoRangeFromTooFewScenarios(t *testing.T) {
	four := Compare(set(1, 1, 1, 1), set(9, 9, 9, 9), Label{Key: "split"})
	assert.InDelta(t, 0.8, *four.HeldOut.Change, 1e-9)
	assert.Nil(t, four.HeldOut.ChangeLow)
	assert.Nil(t, four.HeldOut.ChangeHigh)
	assert.Contains(t, Markdown(four), "| Held-out | 4 of 4 | 10% | 90% | +80 pts | – |")

	five := Compare(set(1, 1, 1, 1, 1), set(9, 9, 9, 9, 9), Label{Key: "split"})
	assert.Contains(t, Markdown(five), "| Held-out | 5 of 5 | 10% | 90% | +80 pts | +80 pts to +80 pts |")
}
