// Package compare sets two result sets side by side, scenario by scenario,
// and reports held-out scenarios apart from the rest: a gain on the scenarios
// an agent was tuned on says little unless the ones it was not tuned on hold.
package compare

import (
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"

	"github.com/AltairaLabs/promptarena/v2/arena/engine"
	"github.com/AltairaLabs/promptarena/v2/arena/results"
)

// The ways a scenario's verdict can change from baseline to candidate.
const (
	FlipBroke = "now fails"
	FlipFixed = "now passes"
)

// Label picks the held-out scenarios: those carrying Key, with Value when it
// is set. The zero Label holds nothing out.
type Label struct {
	Key   string `json:"key"`
	Value string `json:"value,omitempty"`
}

// ParseLabel reads "key" or "key=value".
func ParseLabel(s string) Label {
	key, value, _ := strings.Cut(s, "=")
	return Label{Key: key, Value: value}
}

func (l Label) matches(labels map[string]string) bool {
	v, ok := labels[l.Key]
	return ok && l.Key != "" && (l.Value == "" || v == l.Value)
}

// Report compares a candidate's results with a baseline's.
type Report struct {
	// HoldoutLabel is the label that marks held-out scenarios, nil when none
	// was given.
	HoldoutLabel *Label     `json:"holdout_label,omitempty"`
	Scenarios    []Scenario `json:"scenarios"`
	// HeldOut and Practice total the held-out scenarios and the others.
	HeldOut   Total `json:"held_out"`
	Practice  Total `json:"other"`
	Baseline  Usage `json:"baseline"`
	Candidate Usage `json:"candidate"`
	// BudgetsDiffer are the scenarios that ran under a different cost cap on
	// each side, which makes the comparison uneven.
	BudgetsDiffer []string `json:"budgets_differ,omitempty"`
}

// Scenario is one scenario on both sides, over every provider and region it
// ran on. A side it did not run on is nil.
type Scenario struct {
	ID        string `json:"id"`
	HeldOut   bool   `json:"held_out"`
	Baseline  *Side  `json:"baseline"`
	Candidate *Side  `json:"candidate"`
	// Change is the candidate's pass rate less the baseline's, nil unless both
	// have one.
	Change *float64 `json:"change"`
	// Flip is set when the verdict changed: FlipBroke or FlipFixed.
	Flip string `json:"flip,omitempty"`
}

// Side is one scenario's results in one result set.
type Side struct {
	Trials int `json:"trials"`
	Passed int `json:"passed"`
	// Errored is the number of trials that ended in an error, and Inconclusive
	// those that reached no verdict. A trial can be both.
	Errored      int `json:"errored"`
	Inconclusive int `json:"inconclusive"`
	// PassRate is the share that passed of the trials that reached a verdict,
	// nil when none did.
	PassRate *float64 `json:"pass_rate"`
	// Flaky reports that trials disagreed.
	Flaky bool `json:"flaky"`
	// VerdictPassed is the scenario's own verdict, by its pass thresholds.
	VerdictPassed bool `json:"verdict_passed"`
}

func (s *Side) judged() int { return s.Trials - s.Inconclusive }

// Total is the mean pass rate of the scenarios that have one on both sides.
// Each scenario counts once, so one with many trials doesn't outweigh others.
type Total struct {
	Scenarios int `json:"scenarios"`
	Compared  int `json:"compared"`
	// NotCompared are the scenarios without a pass rate on one of the sides.
	NotCompared []string `json:"not_compared,omitempty"`
	Baseline    *float64 `json:"baseline_pass_rate"`
	Candidate   *float64 `json:"candidate_pass_rate"`
	Change      *float64 `json:"change"`
	// ChangeLow and ChangeHigh are the 90% range of Change, nil with fewer than
	// MinScenariosForRange scenarios compared. A low end above zero means that a
	// gain is unlikely to be chance.
	ChangeLow  *float64 `json:"change_low"`
	ChangeHigh *float64 `json:"change_high"`
}

// MinScenariosForRange is how many scenarios the range of a change needs. In
// simulations, with fewer than this a change that does nothing looks like a
// gain up to 16% of the time; from here on, 2 to 9%.
const MinScenariosForRange = 5

// Usage is what one result set took, and what it got for it.
type Usage struct {
	Trials       int     `json:"trials"`
	TotalCost    float64 `json:"total_cost"`
	CostPerTrial float64 `json:"cost_per_trial"`
	// AverageSeconds is the mean duration of the trials. Results written before
	// trials recorded theirs give the one trial that stands for its group.
	AverageSeconds float64 `json:"average_seconds"`

	// Passed counts the trials that passed, and Inconclusive those that reached
	// no verdict.
	Passed       int `json:"passed"`
	Inconclusive int `json:"inconclusive"`
	// BudgetStopped counts the trials stopped at their cost cap. They count as
	// failures.
	BudgetStopped int `json:"budget_stopped"`
	// PassRate is the share that passed of all trials that reached a verdict,
	// nil when none did. Unlike Total, a scenario with more trials weighs more.
	// PassRateLow and PassRateHigh are its 95% Wilson score interval.
	PassRate     *float64 `json:"pass_rate"`
	PassRateLow  *float64 `json:"pass_rate_low"`
	PassRateHigh *float64 `json:"pass_rate_high"`
	// CostPerSuccess is the cost of every trial, failed ones included, over the
	// number that passed; nil when none did.
	CostPerSuccess *float64 `json:"cost_per_success"`
	// MinCostCapUSD and MaxCostCapUSD are the lowest and highest cost cap a run
	// was given, 0 when the results record none.
	MinCostCapUSD float64 `json:"min_cost_cap_usd,omitempty"`
	MaxCostCapUSD float64 `json:"max_cost_cap_usd,omitempty"`
}

// Compare compares candidate with baseline.
func Compare(baseline, candidate []engine.RunResult, holdout Label) *Report {
	r := &Report{Baseline: usage(baseline), Candidate: usage(candidate), Scenarios: []Scenario{},
		BudgetsDiffer: budgetsDiffer(baseline, candidate)}
	if holdout.Key != "" {
		r.HoldoutLabel = &holdout
	}
	base, cand := sides(baseline), sides(candidate)
	held := map[string]bool{}
	for _, set := range [][]engine.RunResult{baseline, candidate} {
		for i := range set {
			held[set[i].ScenarioID] = held[set[i].ScenarioID] || holdout.matches(set[i].Labels)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(held)) {
		s := Scenario{ID: id, HeldOut: held[id], Baseline: base[id], Candidate: cand[id]}
		if b, c := s.Baseline, s.Candidate; b != nil && c != nil && b.PassRate != nil && c.PassRate != nil {
			s.Change = ptr(*c.PassRate - *b.PassRate)
			switch {
			case b.VerdictPassed && !c.VerdictPassed:
				s.Flip = FlipBroke
			case !b.VerdictPassed && c.VerdictPassed:
				s.Flip = FlipFixed
			}
		}
		r.Scenarios = append(r.Scenarios, s)
	}
	r.HeldOut, r.Practice = total(r.Scenarios, true), total(r.Scenarios, false)
	return r
}

// sides folds a result set into one Side per scenario.
func sides(set []engine.RunResult) map[string]*Side {
	out := map[string]*Side{}
	for i := range set {
		r := &set[i]
		s := out[r.ScenarioID]
		if s == nil {
			s = &Side{VerdictPassed: true}
			out[r.ScenarioID] = s
		}
		s.add(r)
	}
	for _, s := range out {
		if n := s.judged(); n > 0 {
			s.PassRate = ptr(float64(s.Passed) / float64(n))
			s.Flaky = s.Passed > 0 && s.Passed < n
		}
	}
	return out
}

func (s *Side) add(r *engine.RunResult) {
	if r.Skipped {
		return
	}
	if t := r.TrialResults; t != nil {
		s.Trials += t.TrialCount
		s.Passed += int(math.Round(t.PassRate * float64(t.TrialCount)))
		s.Errored += t.ErroredTrials
		s.Inconclusive += t.InconclusiveTrials
		s.VerdictPassed = s.VerdictPassed && (t.Passed || t.Inconclusive)
		return
	}
	s.Trials++
	if r.Error != "" {
		s.Errored++
	}
	switch {
	case r.Inconclusive:
		s.Inconclusive++
	case results.RunPassed(r):
		s.Passed++
	default:
		s.VerdictPassed = false
	}
}

func total(scenarios []Scenario, heldOut bool) Total {
	var t Total
	var base, cand float64
	var changes []float64
	for i := range scenarios {
		s := &scenarios[i]
		if s.HeldOut != heldOut {
			continue
		}
		t.Scenarios++
		if s.Change == nil {
			t.NotCompared = append(t.NotCompared, s.ID)
			continue
		}
		t.Compared++
		base += *s.Baseline.PassRate
		cand += *s.Candidate.PassRate
		changes = append(changes, *s.Change)
	}
	if t.Compared > 0 {
		n := float64(t.Compared)
		t.Baseline, t.Candidate, t.Change = ptr(base/n), ptr(cand/n), ptr((cand-base)/n)
	}
	if t.Compared >= MinScenariosForRange {
		low, high := changeRange(changes)
		t.ChangeLow, t.ChangeHigh = &low, &high
	}
	return t
}

// changeRange is the 90% range of the mean of changes, one per scenario, from
// means of the scenarios drawn again at random (a paired bootstrap). It draws
// scenarios rather than trials, so many trials of a few scenarios don't pass
// for many scenarios. The seed is fixed: the same results give the same range.
func changeRange(changes []float64) (low, high float64) {
	const draws, tail = 10_000, 0.05
	rng := rand.New(rand.NewPCG(1, 1)) //nolint:gosec // sampling, not security
	means := make([]float64, draws)
	for i := range means {
		var sum float64
		for range changes {
			sum += changes[rng.IntN(len(changes))]
		}
		means[i] = sum / float64(len(changes))
	}
	slices.Sort(means)
	return means[int(draws*tail)], means[draws-1-int(draws*tail)]
}

func usage(set []engine.RunResult) Usage {
	var u Usage
	var seconds float64
	all := &Side{}
	for i := range set {
		r := &set[i]
		if r.Skipped {
			continue
		}
		before := all.Trials
		all.add(r)
		n := all.Trials - before
		u.addCostCap(r.CostCapUSD)
		if t := r.TrialResults; t != nil {
			average := t.AverageSeconds
			if average == 0 {
				average = r.Duration.Seconds()
			}
			seconds += average * float64(n)
			u.TotalCost += t.TotalCost
			u.BudgetStopped += t.BudgetStoppedTrials
			continue
		}
		seconds += r.Duration.Seconds()
		u.TotalCost += r.Cost.TotalCost
		if r.StopLimit == limits.LimitMaxCostUSD {
			u.BudgetStopped++
		}
	}
	u.Trials, u.Passed, u.Inconclusive = all.Trials, all.Passed, all.Inconclusive
	if u.Trials > 0 {
		u.CostPerTrial = u.TotalCost / float64(u.Trials)
		u.AverageSeconds = seconds / float64(u.Trials)
	}
	if n := all.judged(); n > 0 {
		low, high := wilson(u.Passed, n)
		u.PassRate, u.PassRateLow, u.PassRateHigh = ptr(float64(u.Passed)/float64(n)), &low, &high
	}
	if u.Passed > 0 {
		u.CostPerSuccess = ptr(u.TotalCost / float64(u.Passed))
	}
	return u
}

func (u *Usage) addCostCap(limit float64) {
	if limit <= 0 {
		return
	}
	if u.MinCostCapUSD == 0 || limit < u.MinCostCapUSD {
		u.MinCostCapUSD = limit
	}
	u.MaxCostCapUSD = max(u.MaxCostCapUSD, limit)
}

// wilson returns the 95% Wilson score interval for passed out of n. It stays
// within 0 and 1 and holds up with few trials.
func wilson(passed, n int) (low, high float64) {
	const z = 1.959964
	p, count := float64(passed)/float64(n), float64(n)
	scale := 1 + z*z/count
	center := (p + z*z/(2*count)) / scale //nolint:mnd // the formula
	margin := z / scale * math.Sqrt(p*(1-p)/count+z*z/(4*count*count))
	return max(0, center-margin), min(1, center+margin)
}

// costCaps returns the cost cap of each scenario whose results record one.
func costCaps(set []engine.RunResult) map[string]float64 {
	caps := map[string]float64{}
	for i := range set {
		if limit := set[i].CostCapUSD; limit > 0 {
			caps[set[i].ScenarioID] = limit
		}
	}
	return caps
}

// budgetsDiffer returns the scenarios whose cost cap is known on both sides and
// is not the same.
func budgetsDiffer(baseline, candidate []engine.RunResult) []string {
	var ids []string
	base, cand := costCaps(baseline), costCaps(candidate)
	for _, id := range slices.Sorted(maps.Keys(base)) {
		if limit, ok := cand[id]; ok && limit != base[id] {
			ids = append(ids, id)
		}
	}
	return ids
}

func ptr(f float64) *float64 { return &f }
