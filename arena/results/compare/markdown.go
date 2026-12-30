package compare

import (
	"fmt"
	"math"
	"strings"
)

const (
	none    = "–"
	percent = 100
)

// Markdown renders the report as tables: each scenario, the held-out ones
// apart from the others in the totals, then cost and time.
func Markdown(r *Report) string {
	var b strings.Builder
	b.WriteString("| Scenario | Baseline (trials) | Candidate (trials) | Change | Notes |\n|---|---|---|---|---|\n")
	for _, heldOut := range []bool{true, false} {
		for i := range r.Scenarios {
			if s := &r.Scenarios[i]; s.HeldOut == heldOut {
				fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n",
					strings.ReplaceAll(s.ID, "|", `\|`), side(s.Baseline), side(s.Candidate), points(s.Change), notes(s))
			}
		}
	}
	b.WriteString("\n| Total | Compared | Baseline | Candidate | Change | 90% range of the change |\n" +
		"|---|---|---|---|---|---|\n")
	if r.HoldoutLabel != nil {
		writeTotal(&b, "Held-out", &r.HeldOut)
		writeTotal(&b, "Other", &r.Practice)
	} else {
		writeTotal(&b, "All", &r.Practice)
	}
	b.WriteString("\n| | Baseline | Candidate |\n|---|---|---|\n")
	fmt.Fprintf(&b, "| Trials | %d | %d |\n", r.Baseline.Trials, r.Candidate.Trials)
	fmt.Fprintf(&b, "| Cost | $%.4f | $%.4f |\n", r.Baseline.TotalCost, r.Candidate.TotalCost)
	fmt.Fprintf(&b, "| Cost per trial | $%.4f | $%.4f |\n", r.Baseline.CostPerTrial, r.Candidate.CostPerTrial)
	fmt.Fprintf(&b, "| Average run time | %.1fs | %.1fs |\n", r.Baseline.AverageSeconds, r.Candidate.AverageSeconds)
	fmt.Fprintf(&b, "| Pass rate (95%% range) | %s | %s |\n", rateRange(&r.Baseline), rateRange(&r.Candidate))
	fmt.Fprintf(&b, "| Cost per success | %s | %s |\n",
		dollars(r.Baseline.CostPerSuccess), dollars(r.Candidate.CostPerSuccess))
	fmt.Fprintf(&b, "| Stopped at budget | %d | %d |\n", r.Baseline.BudgetStopped, r.Candidate.BudgetStopped)
	fmt.Fprintf(&b, "| Inconclusive | %d | %d |\n", r.Baseline.Inconclusive, r.Candidate.Inconclusive)
	fmt.Fprintf(&b, "| Budget per run | %s | %s |\n", costCap(&r.Baseline), costCap(&r.Candidate))
	if len(r.BudgetsDiffer) > 0 {
		fmt.Fprintf(&b, "\nWarning: the budget per run differs for: %s\n", strings.Join(r.BudgetsDiffer, ", "))
	}
	return b.String()
}

// rateRange is the pass rate over all trials, with its 95% interval.
func rateRange(u *Usage) string {
	if u.PassRate == nil {
		return none
	}
	return fmt.Sprintf("%s (%s to %s)", rate(u.PassRate), rate(u.PassRateLow), rate(u.PassRateHigh))
}

func dollars(f *float64) string {
	if f == nil {
		return none
	}
	return fmt.Sprintf("$%.4f", *f)
}

// costCap is the cap each run was given, or the range of them.
func costCap(u *Usage) string {
	switch {
	case u.MaxCostCapUSD == 0:
		return none
	case u.MinCostCapUSD == u.MaxCostCapUSD:
		return dollars(&u.MaxCostCapUSD)
	}
	return dollars(&u.MinCostCapUSD) + " to " + dollars(&u.MaxCostCapUSD)
}

func writeTotal(b *strings.Builder, name string, t *Total) {
	fmt.Fprintf(b, "| %s | %d of %d | %s | %s | %s | %s |\n",
		name, t.Compared, t.Scenarios, rate(t.Baseline), rate(t.Candidate), points(t.Change), changeRangeText(t))
}

func changeRangeText(t *Total) string {
	if t.ChangeLow == nil {
		return none
	}
	return points(t.ChangeLow) + " to " + points(t.ChangeHigh)
}

// side is a pass rate and the number of trials behind it.
func side(s *Side) string {
	if s == nil || s.Trials == 0 {
		return "not run"
	}
	return fmt.Sprintf("%s (%d)", rate(s.PassRate), s.judged())
}

func rate(f *float64) string {
	if f == nil {
		return none
	}
	return fmt.Sprintf("%.0f%%", *f*percent)
}

func points(f *float64) string {
	if f == nil {
		return none
	}
	p := math.Round(*f * percent)
	if p == 0 {
		return "0 pts" // never "-0"
	}
	return fmt.Sprintf("%+.0f pts", p)
}

// notes flags a changed verdict, and what the candidate's rate leaves out.
func notes(s *Scenario) string {
	var out []string
	if s.Flip != "" {
		out = append(out, s.Flip)
	}
	if c := s.Candidate; c != nil {
		if c.Flaky {
			out = append(out, "flaky")
		}
		if c.Inconclusive > 0 {
			out = append(out, fmt.Sprintf("%d inconclusive", c.Inconclusive))
		}
	}
	return strings.Join(out, ", ")
}
