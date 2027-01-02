package engine

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A lead asks something, takes it back, asks for more workers than the limit allows, and
// finishes.
const teamScript = `scenarios:
  s:
    steps:
      solve/lead-1:
        - tool_calls: [{name: team__post, arguments: {type: question, body: 'Is it the network?', cites: []}}]
        - tool_calls: [{name: team__revise, arguments: {post_id: lead-1/post-1, withdraw: true, reason: It is not}}]
        - tool_calls: [{name: team__add, arguments: {role: worker, count: 5}}]
        - tool_calls: [{name: team__finish, arguments: {output: {answer: disk}}}]
`

func TestTeamChecks(t *testing.T) {
	scenario := waitingKitHead + `Scenario
metadata: {name: s}
spec:
  id: s
  description: d
  providers: [PROVIDER]
  limits: {team_members: 3, team_concurrency: 2}
  turns:
    - role: user
      content: '{}'
      assertions: [{type: cost_budget, params: {max_cost_usd: 1000}}]
  conversation_assertions:
    - {type: composition_team_posts, params: {step: solve, withdrawn: true, contains: network, max: 1, min: 1}}
    - {type: composition_team_posts, params: {step: solve, type: question, max: 0}}
    - {type: composition_team_members, params: {step: solve, present: true, min: 3, max: 3}}
    - {type: composition_tool_calls, params: {step: slove, max: 0}}
`
	for name, files := range map[string]map[string]string{
		"on the mock": {"s.scenario.yaml": strings.Replace(scenario, "PROVIDER", "mock", 1)},
		// The scenario's own provider would fail, and nothing runs on it.
		"with roles on the mock": {
			"s.scenario.yaml":    strings.Replace(scenario, "PROVIDER", "down", 1),
			"lead.prompt.yaml":   strings.Replace(teamKit["lead.prompt.yaml"], "task_type: lead,", "task_type: lead, provider: mock,", 1),
			"worker.prompt.yaml": strings.Replace(teamKit["worker.prompt.yaml"], "task_type: worker,", "task_type: worker, provider: mock,", 1),
		},
	} {
		t.Run(name, func(t *testing.T) {
			files["mock-responses.yaml"] = teamScript
			run := runTeam(t, "", files)
			require.Empty(t, run.Error)

			results := run.ConversationAssertions.Results
			require.Len(t, results, 4)
			for i, passed := range []bool{true, true, true, false} {
				assert.Equal(t, passed, results[i].Passed, "%d: %+v", i, results[i])
			}
			explained, _ := results[3].Details["explanation"].(string)
			assert.Contains(t, explained+results[3].Message, `no composition has a step "slove"`)

			// The calls of every member are in what a turn has cost.
			assertions, _ := lastReply(t, run).Meta["assertions"].(map[string]interface{})
			checks, _ := assertions["results"].([]interface{})
			require.Len(t, checks, 1, "%+v", assertions)
			details, _ := checks[0].(map[string]interface{})["details"].(map[string]interface{})
			assert.Positive(t, run.Cost.TotalCost)
			assert.InDelta(t, run.Cost.TotalCost, details["total_cost_usd"], 1e-9)
		})
	}
}
