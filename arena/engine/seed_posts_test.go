package engine

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

const seedPosts = `  seed_posts:
    - {step: solve, author: worker-1, content: The disk was replaced at noon., source: shift notes}
    - {step: solve, author: worker-1, content: Blame the network first., source: runbook}
`

// seedChecks are met only when the posts were on the board, somebody read them, and the
// team still stops at the default limit of 10 members.
const seedChecks = `  conversation_assertions:
    - {type: composition_tool_calls, params: {step: solve, member: lead-1, tool: team__read}}
    - {type: composition_team_posts, params: {step: solve, author: worker-1, type: fact, contains: at noon, withdrawn: true, min: 1, max: 1}}
    - {type: composition_team_posts, params: {step: solve, author: worker-1, type: fact, contains: Blame, min: 1, max: 1}}
    - {type: composition_team_members, params: {step: solve, min: 10, max: 10}}
`

// The lead disputes a seeded post, so its author is told of it and withdraws it.
const seedScript = `scenarios:
  s:
    steps:
      solve/lead-1:
        - tool_calls: [{name: team__read, arguments: {}}, {name: team__add, arguments: {role: worker, count: 9}}]
        - tool_calls: [{name: team__post, arguments: {type: question, body: 'Was it?', cites: [{kind: post, id: worker-1/post-1}]}}]
        - tool_calls: [{name: team__wait, arguments: {}}]
        - tool_calls: [{name: team__finish, arguments: {output: {answer: disk}}}]
      solve/worker-1:
        - tool_calls: [{name: team__revise, arguments: {post_id: worker-1/post-1, withdraw: true, reason: It was not}}]
        - tool_calls: [{name: team__post, arguments: {type: finding, body: It was not., cites: [{kind: post, id: lead-1/post-1}]}}]
        - tool_calls: [{name: team__wait, arguments: {}}]
`

func TestSeedPostsAreOnTheBoard(t *testing.T) {
	for name, extra := range map[string]string{"at once": "", "streaming": "  streaming: true\n"} {
		t.Run(name, func(t *testing.T) {
			run := runTeam(t, extra+seedPosts+seedChecks, map[string]string{"mock-responses.yaml": seedScript})
			require.Empty(t, run.Error)
			require.Len(t, run.ConversationAssertions.Results, 4)
			for _, res := range run.ConversationAssertions.Results {
				assert.True(t, res.Passed, "%+v", res)
			}
		})
	}
}

// A team that waits for an approval goes on in a later turn, with the board it had.
func TestSeedPostsOutlastAWait(t *testing.T) {
	config := strings.Replace(teamKit["config.arena.yaml"], "  providers:", "  tools: [{file: look.tool.yaml}]\n  providers:", 1)
	run := runTeam(t, "", map[string]string{
		"config.arena.yaml": config,
		"look.tool.yaml": waitingKitHead + `Tool
metadata: {name: look}
spec: {name: look, description: d, input_schema: {type: object}, output_schema: {type: object}, mode: mock, mock_result: {disk: full}}
`,
		"worker.prompt.yaml": strings.Replace(teamKit["worker.prompt.yaml"], "task_type: worker,", "task_type: worker, allowed_tools: [look],", 1),
		"s.scenario.yaml": waitingKitHead + "Scenario\nmetadata: {name: s}\nspec:\n  id: s\n  description: d\n" +
			"  providers: [mock]\n  approvals: {tools: [look]}\n" +
			"  turns: [{role: user, content: '{}'}, {role: external, approve: {tool: look}}]\n" + seedPosts +
			`  conversation_assertions:
    - {type: composition_team_posts, params: {step: solve, contains: at noon, min: 1, max: 1}}
    - {type: composition_team_posts, params: {step: solve, type: fact, contains: It is full}}
`,
		"mock-responses.yaml": `scenarios:
  s:
    steps:
      solve/lead-1:
        - tool_calls: [{name: team__assign, arguments: {member: worker-1, task: Look.}}]
        - tool_calls: [{name: team__wait, arguments: {}}]
        - tool_calls: [{name: team__finish, arguments: {output: {answer: disk}}}]
      solve/worker-1:
        - tool_calls: [{name: look, arguments: {}}]
        - tool_calls: [{name: team__post, arguments: {type: fact, body: It is full., cites: [{kind: call, id: worker-1/call-1}, {kind: post, id: lead-1/post-1}]}}]
        - tool_calls: [{name: team__wait, arguments: {}}]
`,
	})
	require.Empty(t, run.Error)
	require.Len(t, run.ConversationAssertions.Results, 2)
	for _, res := range run.ConversationAssertions.Results {
		assert.True(t, res.Passed, "%+v", res)
	}
}

// Each item of a foreach has a team of its own. A post goes to all of them, or to one.
func TestSeedPostsInAForeach(t *testing.T) {
	config := strings.Replace(teamKit["config.arena.yaml"],
		"- {id: solve, kind: team, goal: Find the cause.,", "- {id: solve, kind: foreach, items: '${input.sites}', as: site, reduce: {strategy: append}, step: {kind: team, goal: Find the cause.,", 1)
	config = strings.Replace(config, "output_schema: out.json}", "output_schema: out.json}}", 1)
	finish := "[{tool_calls: [{name: team__finish, arguments: {output: {answer: disk}}}]}]\n"
	run := runTeam(t, "", map[string]string{
		"config.arena.yaml": config,
		"s.scenario.yaml": waitingKitHead + `Scenario
metadata: {name: s}
spec:
  id: s
  description: d
  providers: [mock]
  turns: [{role: user, content: '{"sites": ["a", "b"]}'}]
  seed_posts:
    - {step: solve, author: lead-1, content: for all, source: notes}
    - {step: 'solve[1]', author: worker-1, content: for one, source: notes}
  conversation_assertions:
    - {type: composition_team_posts, params: {step: 'solve[0]', contains: for all, min: 1, max: 1}}
    - {type: composition_team_posts, params: {step: 'solve[1]', contains: for all, min: 1, max: 1}}
    - {type: composition_team_posts, params: {step: 'solve[0]', contains: for one, max: 0}}
    - {type: composition_team_posts, params: {step: 'solve[1]', contains: for one, min: 1, max: 1}}
`,
		"mock-responses.yaml": "scenarios:\n  s:\n    steps:\n      'solve[0]/lead-1': " + finish + "      'solve[1]/lead-1': " + finish,
	})
	require.Empty(t, run.Error)
	require.Len(t, run.ConversationAssertions.Results, 4)
	for _, res := range run.ConversationAssertions.Results {
		assert.True(t, res.Passed, "%+v", res)
	}
}

// A post that would reach no team is refused before anything runs, also in a config
// made in Go.
func TestSeedPostsForNoTeamAreRefused(t *testing.T) {
	_, err := NewEngineFromConfig(&arenaconfig.Config{LoadedScenarios: map[string]*arenaconfig.Scenario{
		"s": {ID: "s", SeedPosts: []arenaconfig.SeedPost{{Step: "slove", Author: "lead-1", Content: "c", Source: "s"}}},
	}})
	require.Error(t, err)
	assert.Equal(t, `scenario s: seed_posts[0]: no composition has a team step "slove"`, err.Error())
}
