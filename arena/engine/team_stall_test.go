package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	arenastore "github.com/AltairaLabs/promptarena/v2/arena/statestore"
)

// teamKit has a team of a lead and a worker find a cause. Without a script, both
// answer with a text and wait.
var teamKit = map[string]string{
	"config.arena.yaml": waitingKitHead + `Arena
metadata: {name: team}
spec:
  prompt_configs:
    - {id: lead, file: lead.prompt.yaml}
    - {id: worker, file: worker.prompt.yaml}
  providers: [{file: mock.provider.yaml}, {file: down.provider.yaml}]
  scenarios: [{file: s.scenario.yaml}]
  workflow:
    version: 1
    entry: outage
    states:
      outage: {orchestration: composition, composition: investigate, terminal: true}
  compositions:
    investigate:
      version: 1
      output: solve
      steps:
        - {id: solve, kind: team, goal: Find the cause., roles: [lead, worker], start: [lead, worker], output_schema: out.json}
  defaults: {temperature: 0, max_tokens: 64}
`,
	"lead.prompt.yaml": waitingKitHead + `PromptConfig
metadata: {name: lead}
spec: {task_type: lead, version: v1.0.0, description: d, system_template: You lead.}
`,
	"worker.prompt.yaml": waitingKitHead + `PromptConfig
metadata: {name: worker}
spec: {task_type: worker, version: v1.0.0, description: d, system_template: You work.}
`,
	"mock.provider.yaml": waitingKitHead + `Provider
metadata: {name: mock}
spec: {id: mock, type: mock, model: m, additional_config: {mock_config: mock-responses.yaml}}
`,
	// Every call of it fails. URL is the test's server.
	"down.provider.yaml": waitingKitHead + `Provider
metadata: {name: down}
spec: {id: down, type: openai, model: m, base_url: URL}
`,
	"mock-responses.yaml": "scenarios: {s: {steps: {}}}\n",
	"out.json":            `{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"]}`,
}

// runTeam runs the team kit, with files over its own, and returns its one run.
// extra is more of the scenario's spec.
func runTeam(t *testing.T, extra string, files map[string]string) *arenastore.RunResult {
	t.Helper()
	t.Setenv("PROMPTKIT_SCHEMA_SOURCE", "local")
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":{"message":"the model is down"}}`, http.StatusBadRequest)
	}))
	t.Cleanup(down.Close)

	dir := t.TempDir()
	write := func(name, content string) {
		content = strings.ReplaceAll(content, "base_url: URL", "base_url: "+down.URL)
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	write("s.scenario.yaml", waitingKitHead+"Scenario\nmetadata: {name: s}\nspec:\n  id: s\n  description: d\n"+
		"  providers: [mock]\n  turns: [{role: user, content: '{}'}]\n"+extra)
	for name, content := range teamKit {
		write(name, content)
	}
	for name, content := range files {
		write(name, content)
	}
	cfg, err := arenaconfig.LoadConfig(filepath.Join(dir, "config.arena.yaml"))
	require.NoError(t, err)
	eng, err := NewEngineFromConfig(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = eng.Close() })
	plan, err := eng.GenerateRunPlan(nil, nil, nil, nil)
	require.NoError(t, err)
	ids, err := eng.ExecuteRuns(context.Background(), plan, 1)
	require.NoError(t, err)
	require.Len(t, ids, 1)
	run, err := eng.GetStateStore().(*arenastore.ArenaStateStore).GetResult(context.Background(), ids[0])
	require.NoError(t, err)
	return run
}

// A team that stalls failed. Only when it lost a member to something that is not
// the agents' doing does the run reach no verdict.
func TestStalledTeamVerdict(t *testing.T) {
	downWorker := map[string]string{
		"worker.prompt.yaml": strings.Replace(teamKit["worker.prompt.yaml"], "task_type: worker,", "task_type: worker, provider: down,", 1),
	}
	busyWorker := map[string]string{"mock-responses.yaml": `scenarios:
  s:
    steps:
      solve/worker-1:
        - tool_calls: [{name: team__post, arguments: {type: finding, body: Still looking.}}]
`}
	for name, tc := range map[string]struct {
		extra        string
		files        map[string]string
		reason       string
		inconclusive bool
	}{
		"everybody waits":                  {"", nil, "team_stalled", false},
		"everybody waits, streaming":       {"  streaming: true\n", nil, "team_stalled", false},
		"a worker's provider failed":       {"", downWorker, "", true},
		"a worker used up its tool rounds": {"  limits: {agent_step_max_rounds: 1}\n", busyWorker, "team_stalled", false},
	} {
		t.Run(name, func(t *testing.T) {
			run := runTeam(t, tc.extra, tc.files)
			require.Contains(t, run.Error, "the team stalled")
			assert.Equal(t, tc.reason, run.StopReason)
			assert.Empty(t, run.StopLimit)
			assert.Equal(t, tc.inconclusive, run.Inconclusive)
		})
	}
}
