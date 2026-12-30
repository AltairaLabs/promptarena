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
	b.WriteString("\n| Total | Compared | Baseline | Candidate | Change |\n|---|---|---|---|---|\n")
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
	return b.String()
}

func writeTotal(b *strings.Builder, name string, t *Total) {
	fmt.Fprintf(b, "| %s | %d of %d | %s | %s | %s |\n",
		name, t.Compared, t.Scenarios, rate(t.Baseline), rate(t.Candidate), points(t.Change))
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
