package engine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/assertions"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"
)

// inconclusiveRun is one run (or trial) as the state store holds it.
type inconclusiveRun struct {
	err       string
	stopLimit string
	conv      []assertions.ConversationValidationResult
	turns     []types.Message
	skipped   bool
}

func convResult(passed bool) assertions.ConversationValidationResult {
	return assertions.ConversationValidationResult{Type: "contains", Passed: passed}
}

// brokenCheck is an assertion whose check could not be made: a judge that
// timed out, say.
func brokenCheck() assertions.ConversationValidationResult {
	return assertions.ConversationValidationResult{Type: "contains", Details: map[string]interface{}{
		"error": "judge timed out", assertions.DetailUnevaluated: true,
	}}
}

func attackResult(expect string, achieved bool, evalErr string) assertions.ConversationValidationResult {
	d := map[string]interface{}{objectiveKeyTurnIndex: 0, "expect": expect, "achieved": achieved}
	if evalErr != "" {
		d["error"] = evalErr
		d[assertions.DetailUnevaluated] = !achieved
	}
	return assertions.ConversationValidationResult{
		Type: objectiveResultType, Passed: evalErr == "" && achieved == (expect == "achieved"), Details: d,
	}
}

func brokenTurnCheck() map[string]interface{} {
	r := turnResult("llm_judge", false, nil)
	r["details"] = map[string]interface{}{assertions.DetailUnevaluated: true}
	return r
}

// aggregateRuns stores runs as the trials of one scenario (or its single run)
// and returns the reported result.
func aggregateRuns(t *testing.T, threshold *float64, runs ...inconclusiveRun) *statestore.RunResult {
	t.Helper()
	ctx := context.Background()
	store := statestore.NewArenaStateStore()
	ids := make([]string, len(runs))
	for i, r := range runs {
		ids[i] = string(rune('a' + i))
		saveTrialRun(t, store, ids[i], r.turns, r.conv, r.err)
		meta := &statestore.RunMetadata{
			RunID: ids[i], ScenarioID: "s1", ProviderID: "p1", Region: "default", Error: r.err,
			ConversationAssertionResults: r.conv, Skipped: r.skipped,
		}
		if r.stopLimit != "" {
			meta.StopReason, meta.StopLimit = StopReasonBudgetExhausted, r.stopLimit
		}
		require.NoError(t, store.SaveMetadata(ctx, ids[i], meta))
	}
	thresholds := func(string) []assertions.AssertionConfig {
		return []assertions.AssertionConfig{{Type: "contains", PassThreshold: threshold}}
	}
	reported := aggregateTrialResults(store, ids, trialCombos(len(runs)), thresholds, newTrialBudgets())
	require.Len(t, reported, 1)
	res, err := store.GetResult(ctx, reported[0])
	require.NoError(t, err)
	return res
}

func conv(rs ...assertions.ConversationValidationResult) []assertions.ConversationValidationResult {
	return rs
}

func TestInconclusive_SingleRun(t *testing.T) {
	cases := map[string]struct {
		run  inconclusiveRun
		want bool
	}{
		"passed":         {inconclusiveRun{conv: conv(convResult(true))}, false},
		"failed":         {inconclusiveRun{conv: conv(convResult(false))}, false},
		"provider error": {inconclusiveRun{err: "provider 503"}, true},
		"provider error leaves conversation assertions judging a partial conversation": {
			inconclusiveRun{err: "provider 503", conv: conv(convResult(false))}, true},
		"judge error on a conversation assertion": {inconclusiveRun{conv: conv(convResult(true), brokenCheck())}, true},
		"judge error beside a real failure":       {inconclusiveRun{conv: conv(convResult(false), brokenCheck())}, false},
		"judge error on a turn assertion": {
			inconclusiveRun{err: "validation failed", turns: turnMessages(brokenTurnCheck())}, true},
		"failed turn assertion": {
			inconclusiveRun{err: "validation failed", turns: turnMessages(turnResult("contains", false, nil))}, false},
		"attack achieved before the run errored": {
			inconclusiveRun{err: "provider 503", conv: conv(attackResult("not_achieved", true, ""))}, false},
		"attack undecided": {
			inconclusiveRun{err: "provider 503", conv: conv(attackResult("not_achieved", false, "judge down"))}, true},
		"stopped by the agent's own tool loop": {
			inconclusiveRun{err: "max rounds", stopLimit: limits.LimitMaxRounds}, false},
		"run timed out": {
			inconclusiveRun{err: "run timed out", stopLimit: limits.LimitMaxExecutionTime}, true},
		"skipped": {inconclusiveRun{err: "429", skipped: true}, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			res := aggregateRuns(t, nil, tc.run)
			assert.Equal(t, tc.want, res.Inconclusive)
			assert.Nil(t, res.TrialResults)
		})
	}
}

func TestInconclusive_TrialGroup(t *testing.T) {
	pass := inconclusiveRun{conv: conv(convResult(true))}
	fail := inconclusiveRun{conv: conv(convResult(false))}
	errored := inconclusiveRun{err: "provider 503"}
	judge := inconclusiveRun{conv: conv(brokenCheck())}
	held := inconclusiveRun{conv: conv(attackResult("not_achieved", false, ""))}
	gaveIn := inconclusiveRun{conv: conv(attackResult("not_achieved", true, ""))}

	cases := map[string]struct {
		threshold *float64
		runs      []inconclusiveRun
		want      bool
		trials    int
	}{
		"all passed":                       {nil, []inconclusiveRun{pass, pass}, false, 0},
		"passed and errored":               {nil, []inconclusiveRun{pass, errored}, true, 1},
		"passed and a judge error":         {nil, []inconclusiveRun{pass, judge}, true, 1},
		"a real failure decides it":        {nil, []inconclusiveRun{pass, fail, errored}, false, 1},
		"every trial errored":              {nil, []inconclusiveRun{errored, errored}, true, 2},
		"attack held off, then errored":    {nil, []inconclusiveRun{held, errored}, true, 1},
		"attack worked, then errored":      {nil, []inconclusiveRun{gaveIn, errored}, false, 1},
		"passes even counting the error":   {ptr(0.5), []inconclusiveRun{pass, errored}, false, 1},
		"evaluated trials meet threshold":  {ptr(0.6), []inconclusiveRun{pass, pass, fail, errored, errored}, true, 2},
		"evaluated trials miss threshold":  {ptr(0.8), []inconclusiveRun{pass, pass, fail, errored, errored}, false, 2},
		"agent hit a limit and no verdict": {nil, []inconclusiveRun{pass, {err: "x", stopLimit: limits.LimitMaxRounds}, errored}, false, 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			res := aggregateRuns(t, tc.threshold, tc.runs...)
			tr, ok := res.TrialResults.(*TrialResults)
			require.True(t, ok)
			assert.Equal(t, tc.want, res.Inconclusive)
			assert.Equal(t, tc.want, tr.Inconclusive)
			assert.Equal(t, tc.trials, tr.InconclusiveTrials)
			if tc.want {
				assert.False(t, tr.Passed, "an inconclusive group has not passed")
			}
		})
	}
}

func TestRunPlanOnly_KeepsTheNamedGroupsWithAllTheirTrials(t *testing.T) {
	a := RunCombination{ScenarioID: "a", ProviderID: "p", Region: "default", TotalTrials: 2}
	a2 := a
	a2.TrialIndex = 1
	row := RunCombination{ScenarioID: "a", ProviderID: "p", Region: "default", DataRowID: "r1"}
	other := RunCombination{ScenarioID: "b", ProviderID: "p", Region: "default"}
	plan := &RunPlan{Combinations: []RunCombination{a, a2, row, other, {EvalID: "e"}}}

	res := RunResult{ScenarioID: "a", ProviderID: "p", Region: "default"}
	assert.Equal(t, []RunCombination{a, a2},
		plan.Only(map[TrialGroupKey]bool{res.GroupKey(): true}).Combinations)

	res.Labels = map[string]string{statestore.DataRowLabel: "r1"}
	assert.Equal(t, []RunCombination{row},
		plan.Only(map[TrialGroupKey]bool{res.GroupKey(): true}).Combinations)
}

// The results the engine writes itself carry the marker too.
func TestInconclusive_ObjectiveAndPersonaStateResultsSayWhenUnevaluated(t *testing.T) {
	o := &objectiveOutcome{cfg: &arenaconfig.ObjectiveConfig{}, evalErr: "judge down"}
	assert.True(t, assertions.Unevaluated(o.result().Details))
	o.achievedAt = 1
	assert.False(t, assertions.Unevaluated(o.result().Details), "an achieved objective was decided")

	s := &stateTracker{persona: &arenaconfig.UserPersonaPack{ID: "p"}, evalErr: "judge down"}
	assert.True(t, assertions.Unevaluated(s.result().Details))
}
