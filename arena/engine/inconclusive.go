package engine

import (
	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"

	arenastore "github.com/AltairaLabs/promptarena/v2/arena/statestore"
)

// A run is inconclusive when it did not pass and nothing it evaluated failed:
// a provider, self-play or judge error, or a timeout, kept it from reaching a
// verdict. This file is the one place that decides it. The answer is stored on
// the run (RunResult.Inconclusive), and every report reads it from there.

// stoppedByAgent reports whether a run error is a stop at a limit the agent
// ran into, such as the tool loop's rounds. That is a verdict on the agent. A
// run out of wall time is not: a slow provider does that too.
func stoppedByAgent(rr *arenastore.RunResult) bool {
	return rr.StopReason != "" && rr.StopLimit != limits.LimitMaxExecutionTime
}

// cutShort reports whether an error other than the agent's own doing (a failed
// turn assertion, a limit) ended the trial.
func (t *trialRunResult) cutShort() bool {
	if !t.conversationError || t.stoppedByAgent {
		return false
	}
	for _, o := range t.assertionResults {
		if o.turn && !o.passed && !o.unevaluated {
			return false
		}
	}
	return true
}

// judged returns the verdict one assertion reached in the trial. ok is false
// when there is none: its check could not be made, or the trial was cut short.
// A conversation assertion on a trial cut short judged only part of the
// conversation, so it counts only when it is an objective, whose result says
// whether it was decided.
func (t *trialRunResult) judged(key string) (passed, ok bool) {
	o, found := t.assertionResults[key]
	switch {
	case !found:
		return false, t.stoppedByAgent
	case o.unevaluated:
		return false, false
	case t.cutShort() && !o.turn && o.assertionType != objectiveResultType:
		return false, false
	}
	return o.passed, true
}

// withoutVerdict reports whether the trial was cut short or has a check that
// could not be made, and nothing it did evaluate failed.
func (t *trialRunResult) withoutVerdict() bool {
	missing := t.cutShort()
	for key, o := range t.assertionResults {
		if passed, ok := t.judged(key); ok && !passed {
			return false
		}
		missing = missing || o.unevaluated
	}
	return missing
}

// countWithoutVerdict counts the trials that reached no verdict.
func countWithoutVerdict(trials []trialRunResult) int {
	n := 0
	for i := range trials {
		if trials[i].withoutVerdict() {
			n++
		}
	}
	return n
}

// inconclusive reports whether trials that did not pass as a group (or one run
// that did not pass) are inconclusive: some trial reached no verdict, and the
// verdicts the others reached meet every assertion's pass_threshold.
func inconclusive(trials []trialRunResult) bool {
	if countWithoutVerdict(trials) == 0 {
		return false
	}
	keys := collectAssertionTypes(trials)
	for i := range trials {
		t := &trials[i]
		if t.unexplainedViolation || (t.stoppedByAgent && len(keys) == 0) {
			return false
		}
	}
	for _, key := range keys {
		if !verdictsMeetThreshold(trials, key) {
			return false
		}
	}
	return true
}

// verdictsMeetThreshold reports whether the verdicts reached on one assertion
// meet its pass_threshold. An assertion no trial decided meets it.
func verdictsMeetThreshold(trials []trialRunResult, key string) bool {
	passCount, total, threshold := 0, 0, defaultPassThreshold
	for i := range trials {
		if o, found := trials[i].assertionResults[key]; found {
			threshold = o.threshold
		}
		passed, ok := trials[i].judged(key)
		if !ok {
			continue
		}
		total++
		if passed {
			passCount++
		}
	}
	return total == 0 || float64(passCount)/float64(total)+thresholdEpsilon >= threshold
}

// GroupKey is the scenario, dataset row, provider and region the run is of.
func (r *RunResult) GroupKey() TrialGroupKey {
	return TrialGroupKey{
		ScenarioID: r.ScenarioID,
		DataRowID:  r.Labels[arenastore.DataRowLabel],
		ProviderID: r.ProviderID,
		Region:     r.Region,
	}
}

// Only returns a plan with just the scenario runs of the given groups, each
// with all its trials. Runs of recorded evals are left out.
func (p *RunPlan) Only(groups map[TrialGroupKey]bool) *RunPlan {
	kept := &RunPlan{}
	for i := range p.Combinations {
		if c := p.Combinations[i]; c.EvalID == "" && groups[trialGroupKey(c)] {
			kept.Combinations = append(kept.Combinations, c)
		}
	}
	return kept
}
