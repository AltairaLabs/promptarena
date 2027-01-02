package compositionteam

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition/team"
	"github.com/AltairaLabs/PromptKit/runtime/v2/composition/team/teamtools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// investigation is a run in which a lead and two workers looked for a cause.
func investigation() *evals.EvalContext {
	made := func(step, member, role, call string) *types.CallMaker {
		return &types.CallMaker{Step: step, Member: member, Role: role, Call: call}
	}
	return &evals.EvalContext{
		ToolCalls: []evals.ToolCallRecord{
			{ToolName: "read_logs", MadeBy: made("solve", "worker-1", "worker", "worker-1/call-1")},
			{ToolName: "read_deploys", MadeBy: made("solve", "worker-2", "worker", "worker-2/call-1")},
			{ToolName: "read_logs", MadeBy: made("solve", "worker-2", "worker", "worker-2/call-2")},
			{ToolName: "read_logs", MadeBy: made("other", "worker-1", "worker", "worker-1/call-1")},
			{ToolName: "notify", MadeBy: made("tell", "", "", "")},
			{ToolName: "outside"},
		},
		Metadata: map[string]any{DeclaredStepsKey: []string{"solve", "tell", "other", "skipped", "builds"}, "composition_teams": map[string]stage.TeamRecord{"solve": {
			Members: []stage.TeamMemberRecord{
				{ID: "lead-1", Role: "lead"},
				{ID: "worker-1", Role: "worker"},
				{ID: "worker-2", Role: "worker", AddedBy: "lead-1", Ended: team.MemberLost},
			},
			Posts: []teamtools.Post{
				{ID: "lead-1/post-1", Author: "lead-1", Type: team.Task, Body: "Read the logs", Status: team.TaskDone},
				{ID: "worker-1/post-1", Author: "worker-1", Type: team.Fact, Body: "Errors since 14:02",
					Cites: []team.Cite{{Kind: team.CiteCall, ID: "worker-1/call-1"}}},
				{ID: "worker-2/post-1", Author: "worker-2", Type: team.Fact, Body: "v212 came out at 13:57",
					Cites: []team.Cite{{Kind: team.CiteCall, ID: "worker-2/call-1"}}},
				{ID: "worker-2/post-2", Author: "worker-2", Type: team.Fact, Body: "wrong", Withdrawn: true,
					Cites: []team.Cite{{Kind: team.CiteCall, ID: "worker-2/call-1"}}},
			},
			Proposals: []stage.TeamProposal{
				{Member: "lead-1", Output: json.RawMessage(`{"cause":"v88"}`), Gate: team.GateFailed,
					GateOutput: json.RawMessage(`{"reason":"too late"}`)},
				{Member: "lead-1", Output: json.RawMessage(`{"cause":"v212"}`), Gate: team.GatePassed},
			},
		}}},
	}
}

func TestScores(t *testing.T) {
	type params = map[string]any
	for name, tc := range map[string]struct {
		eval   string
		params params
		score  float64
		says   string
	}{
		"posts: any":                 {PostsType, params{"step": "solve"}, 1, "3 posts"},
		"posts: by author":           {PostsType, params{"step": "solve", "author": "worker-2", "min": 2}, 0, `1 post with author "worker-2", want at least 2`},
		"posts: by type":             {PostsType, params{"step": "solve", "type": "fact", "min": 2, "max": 2}, 1, "2 posts"},
		"posts: by text":             {PostsType, params{"step": "solve", "contains": "14:02"}, 1, "1 post"},
		"posts: by status":           {PostsType, params{"step": "solve", "type": "task", "status": "open", "max": 0}, 1, "0 posts"},
		"posts: a task that is done": {PostsType, params{"step": "solve", "type": "task", "status": "done"}, 1, "1 post"},
		"posts: evidence":            {PostsType, params{"step": "solve", "type": "fact", "cites_tool": "read_deploys"}, 1, "1 post"},
		// worker-1/call-1 of the other step's team is another call.
		"posts: evidence of nobody": {PostsType, params{"step": "solve", "cites_tool": "count"}, 0, "0 posts"},
		"posts: too many":           {PostsType, params{"step": "solve", "type": "fact", "max": 1}, 0, "want at most 1"},
		// Without this, a check that something did not happen passes on a typo.
		"posts: no such team": {PostsType, params{"step": "tell", "max": 0}, 0, `no team ran in step "tell"`},
		"posts: no such step": {PostsType, params{"step": "slove", "max": 0}, 0, `no composition has a step "slove"`},

		"posts: withdrawn":     {PostsType, params{"step": "solve", "withdrawn": true, "author": "worker-2"}, 1, `1 post with author "worker-2", withdrawn true`},
		"posts: not withdrawn": {PostsType, params{"step": "solve", "withdrawn": false, "min": 3, "max": 3}, 1, "3 posts"},

		"members: present":  {MembersType, params{"step": "solve", "present": true, "min": 2, "max": 2}, 1, "2 members with present true"},
		"members: gone":     {MembersType, params{"step": "solve", "present": false, "role": "worker", "max": 1}, 1, "1 member"},
		"members: any":      {MembersType, params{"step": "solve", "min": 3, "max": 3}, 1, "3 members"},
		"members: role":     {MembersType, params{"step": "solve", "role": "worker", "min": 2.0}, 1, "2 members"},
		"members: added":    {MembersType, params{"step": "solve", "added_by": "lead-1"}, 1, "1 member"},
		"members: lost":     {MembersType, params{"step": "solve", "ended": "lost", "max": 0}, 0, "1 member"},
		"proposals: any":    {ProposalsType, params{"step": "solve", "max": 2}, 1, "2 proposals"},
		"proposals: gate":   {ProposalsType, params{"step": "solve", "gate": "failed", "min": 2}, 0, "1 proposal"},
		"proposals: text":   {ProposalsType, params{"step": "solve", "gate": "failed", "contains": "v88"}, 1, "1 proposal"},
		"proposals: reason": {ProposalsType, params{"step": "solve", "contains": "too late"}, 1, "1 proposal"},
		"proposals: member": {ProposalsType, params{"step": "solve", "member": "worker-1"}, 0, "0 proposals"},

		"calls: step":           {ToolCallsType, params{"step": "solve", "min": 3, "max": 3}, 1, "3 tool calls"},
		"calls: member":         {ToolCallsType, params{"step": "solve", "member": "worker-1", "tool": "read_deploys", "max": 0}, 1, "0 tool calls"},
		"calls: role":           {ToolCallsType, params{"step": "solve", "role": "lead"}, 0, "0 tool calls"},
		"calls: no such step":   {ToolCallsType, params{"step": "slove", "max": 0}, 0, `no composition has a step "slove"`},
		"calls: step not taken": {ToolCallsType, params{"step": "skipped", "max": 0}, 1, "0 tool calls"},
		"calls: foreach item":   {ToolCallsType, params{"step": "builds[api]", "max": 0}, 1, "0 tool calls"},
		"calls: plain steps":    {ToolCallsType, params{"step": "tell", "tool": "notify"}, 1, "1 tool call"},
	} {
		t.Run(name, func(t *testing.T) {
			h, err := evals.NewEvalTypeRegistry().Get(tc.eval)
			require.NoError(t, err)
			res, err := h.Eval(context.Background(), investigation(), tc.params)
			require.NoError(t, err)
			require.NotNil(t, res.Score, res.Error)
			assert.InDelta(t, tc.score, *res.Score, 0, res.Explanation)
			assert.Contains(t, res.Explanation, tc.says)
			assert.Equal(t, tc.eval, res.Type)
		})
	}
}

func TestBadParams(t *testing.T) {
	for name, tc := range map[string]struct {
		params map[string]any
		want   string
	}{
		"no step":           {map[string]any{"type": "fact"}, "step is required"},
		"not a string":      {map[string]any{"step": "solve", "author": 1}, "author must be a string"},
		"not a number":      {map[string]any{"step": "solve", "min": "two"}, "min must be a whole number, 0 or more"},
		"a fraction":        {map[string]any{"step": "solve", "max": 1.5}, "max must be a whole number, 0 or more"},
		"negative":          {map[string]any{"step": "solve", "max": -1}, "max must be a whole number, 0 or more"},
		"not a boolean":     {map[string]any{"step": "solve", "withdrawn": "yes"}, "withdrawn must be true or false"},
		"min over max":      {map[string]any{"step": "solve", "min": 3, "max": 2}, "min (3) is more than max (2)"},
		"default is no min": {map[string]any{"step": "solve", "min": 1, "max": 0}, "min (1) is more than max (0)"},
		"unknown type":      {map[string]any{"step": "solve", "type": "facts"}, "type must be one of fact, finding, task, question, notice"},
	} {
		t.Run(name, func(t *testing.T) {
			h, err := evals.NewEvalTypeRegistry().Get(PostsType)
			require.NoError(t, err)
			res, err := h.Eval(context.Background(), investigation(), tc.params)
			require.NoError(t, err)
			assert.Contains(t, res.Error, tc.want)
			assert.Nil(t, res.Score)
			assert.ErrorContains(t, h.(evals.ParamValidator).ValidateParams(tc.params), tc.want, "promptarena validate says so too")
		})
	}
}

func TestParamNames(t *testing.T) {
	h, err := evals.NewEvalTypeRegistry().Get(MembersType)
	require.NoError(t, err)
	assert.Equal(t, []string{"step", "role", "added_by", "ended", "present", "min", "max"},
		h.(interface{ ParamNames() []string }).ParamNames())
}

// A host that does not say which steps there are has none refused.
func TestUndeclaredSteps(t *testing.T) {
	assert.NoError(t, CheckStep(nil, "solve"))
	assert.NoError(t, CheckStep([]string{"builds"}, "builds[api]"))
	assert.EqualError(t, CheckStep([]string{"solve", "tell"}, "slove"), `no composition has a step "slove" (it has solve, tell)`)
	valid := map[string]any{"step": "solve", "min": 2, "max": 2}
	h, err := evals.NewEvalTypeRegistry().Get(ToolCallsType)
	require.NoError(t, err)
	assert.NoError(t, h.(evals.ParamValidator).ValidateParams(valid))
}
