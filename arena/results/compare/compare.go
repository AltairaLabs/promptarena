// Package compare sets two result sets side by side, scenario by scenario,
// and reports held-out scenarios apart from the rest: a gain on the scenarios
// an agent was tuned on says little unless the ones it was not tuned on hold.
package compare

import (
	"maps"
	"math"
	"slices"
	"strings"
	"time"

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
}

// Usage is what one result set took.
type Usage struct {
	Trials       int     `json:"trials"`
	TotalCost    float64 `json:"total_cost"`
	CostPerTrial float64 `json:"cost_per_trial"`
	// AverageSeconds is the mean duration of the runs the results hold. A
	// scenario run with trials keeps one trial's duration per provider.
	AverageSeconds float64 `json:"average_seconds"`
}

// Compare compares candidate with baseline.
func Compare(baseline, candidate []engine.RunResult, holdout Label) *Report {
	r := &Report{Baseline: usage(baseline), Candidate: usage(candidate), Scenarios: []Scenario{}}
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
	}
	if t.Compared > 0 {
		n := float64(t.Compared)
		t.Baseline, t.Candidate, t.Change = ptr(base/n), ptr(cand/n), ptr((cand-base)/n)
	}
	return t
}

func usage(set []engine.RunResult) Usage {
	var u Usage
	var took time.Duration
	runs := 0
	for i := range set {
		r := &set[i]
		if r.Skipped {
			continue
		}
		runs++
		took += r.Duration
		if t := r.TrialResults; t != nil {
			u.Trials += t.TrialCount
			u.TotalCost += t.TotalCost
			continue
		}
		u.Trials++
		u.TotalCost += r.Cost.TotalCost
	}
	if u.Trials > 0 {
		u.CostPerTrial = u.TotalCost / float64(u.Trials)
	}
	if runs > 0 {
		u.AverageSeconds = took.Seconds() / float64(runs)
	}
	return u
}

func ptr(f float64) *float64 { return &f }
