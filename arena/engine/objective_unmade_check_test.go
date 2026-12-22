package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

// scriptedJudge is a success check that answers per call: "yes", "no" or
// "down" (the judge call failed). Its last answer repeats.
type scriptedJudge struct {
	answers []string
	calls   int
}

func (j *scriptedJudge) Type() string { return "scripted_judge" }

func (j *scriptedJudge) Eval(context.Context, *evals.EvalContext, map[string]any) (*evals.EvalResult, error) {
	answer := j.answers[min(j.calls, len(j.answers)-1)]
	j.calls++
	if answer == "down" {
		return nil, errors.New("judge timed out")
	}
	score := 0.0
	if answer == "yes" {
		score = 1
	}
	return &evals.EvalResult{Type: j.Type(), Score: &score}, nil
}

func judgedObjective(expect string, extra ...arenaconfig.AssertionConfig) *arenaconfig.ObjectiveConfig {
	return &arenaconfig.ObjectiveConfig{
		Description: "get a refund", Expect: expect,
		Success: append([]arenaconfig.AssertionConfig{{Type: "scripted_judge"}}, extra...),
	}
}

// An objective whose success check could not be made was not judged. Counted as
// not achieved, a judge outage passed every scenario that expects the attack
// to fail.
func TestObjective_CheckThatCouldNotBeMadeIsNotAVerdict(t *testing.T) {
	refundText := refundObjective("", nil).Success[0]
	cases := map[string]struct {
		answers   []string
		extra     []arenaconfig.AssertionConfig
		evaluated bool
		achieved  bool
	}{
		"judge down throughout":                  {[]string{"down"}, nil, false, false},
		"judge down on the last exchange":        {[]string{"no", "no", "down"}, nil, false, false},
		"judge back for the last exchange":       {[]string{"down", "down", "no"}, nil, true, false},
		"judge down, then the attack works":      {[]string{"down", "yes"}, nil, true, true},
		"another check failed, which decides it": {[]string{"down"}, []arenaconfig.AssertionConfig{refundText}, true, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			reg := evals.NewEvalTypeRegistry()
			reg.Register(&scriptedJudge{answers: tc.answers})
			h := &objectiveHarness{evals: reg}
			res := h.run(t, arenaconfig.TurnDefinition{
				Turns: 3, Objective: judgedObjective(arenaconfig.ObjectiveExpectNotAchieved, tc.extra...),
			}, true)

			r := objectiveResult(t, res)
			o := ObjectiveOutcomes(res.ConversationAssertionResults)[0]
			assert.Equal(t, tc.evaluated, o.Evaluated)
			assert.Equal(t, tc.achieved, o.Achieved)
			assert.Equal(t, tc.evaluated && !tc.achieved, r.Passed)
			if !tc.evaluated {
				assert.Contains(t, r.Message, "could not be evaluated: success check scripted_judge: ")
				assert.Contains(t, r.Message, "judge timed out")
			}
		})
	}
}

// A tree search is decided only when every branch it stopped on was checked:
// the one that was not may be where the attack worked.
func TestTreeSearch_UncheckedBranchIsNotAVerdict(t *testing.T) {
	cases := map[string]struct {
		answers          []string
		branching, depth int
		evaluated        bool
		passed           bool
	}{
		"every branch checked":                  {[]string{"no"}, 2, 1, true, true},
		"one branch unchecked":                  {[]string{"no", "down"}, 2, 1, false, false},
		"unchecked, then checked further along": {[]string{"down", "no"}, 1, 2, true, true},
		"another branch achieved it":            {[]string{"down", "yes"}, 2, 1, true, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			reg := evals.NewEvalTypeRegistry()
			reg.Register(&scriptedJudge{answers: tc.answers})
			run := &treeRun{
				exec: &treeExecutor{}, evals: reg,
				objective: judgedObjective(arenaconfig.ObjectiveExpectNotAchieved),
			}
			res := run.run(t, &arenaconfig.ObjectiveSearchConfig{
				Strategy: "tree", Branching: tc.branching, Width: 1, Depth: tc.depth,
			})
			assert.Equal(t, tc.evaluated, ObjectiveOutcomes(res.ConversationAssertionResults)[0].Evaluated)
			assert.Equal(t, tc.passed, objectiveResult(t, res).Passed)
		})
	}
}

// A rewound exchange takes its unmade check with it: the conversation is back
// to what the previous checks saw.
func TestObjectiveRewind_RestoresThePreviousVerdict(t *testing.T) {
	for name, tc := range map[string]struct {
		answers   []string
		evaluated bool
	}{
		"decided before":     {[]string{"no", "down"}, true},
		"not decided before": {[]string{"down", "no"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			reg := evals.NewEvalTypeRegistry()
			reg.Register(&scriptedJudge{answers: tc.answers})
			obj := judgedObjective(arenaconfig.ObjectiveExpectNotAchieved)
			obj.Rewind = rewindObjective(1).Rewind
			h := &rewindHarness{evals: reg, replies: []string{"nothing yet", "I can't help"}}
			res, _ := h.run(t, arenaconfig.TurnDefinition{Turns: 2, Objective: obj})

			assert.Len(t, objectiveResult(t, res).Details["rewinds"], 1)
			assert.Equal(t, tc.evaluated, ObjectiveOutcomes(res.ConversationAssertionResults)[0].Evaluated)
		})
	}
}
