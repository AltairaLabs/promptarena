package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/clientsim"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

const clientKitHead = "apiVersion: promptkit.altairalabs.ai/v1alpha1\nkind: "

func clientKitTool(name, rest string) string {
	return clientKitHead + "Tool\nmetadata: {name: " + name + "}\nspec:\n  name: " + name + "\n  description: " + name +
		"\n  mode: client\n  input_schema: {type: object}\n" + rest
}

// clientKit is an engine whose agent and persona are mocks: agent is the
// agent's mock scenario script, spec the scenario's body after its id, and
// extra more files, which replace the defaults of the same name. An extra
// named +config is added to the arena config's spec, and one named +providers
// to its providers.
func clientKit(t *testing.T, spec, agent string, extra map[string]string) *Engine {
	t.Helper()
	files := map[string]string{
		"config.arena.yaml": clientKitHead + `Arena
metadata: {name: client}
spec:
  prompt_configs:
    - {id: shop, file: shop.prompt.yaml}
  providers:
    - {file: agent.provider.yaml, group: default}
    - {file: persona.provider.yaml, group: persona}
  tools:
    - {file: get_location.tool.yaml}
    - {file: ask_questions.tool.yaml}
  scenarios:
    - {file: s.scenario.yaml}
  self_play:
    personas:
      - {file: buyer.persona.yaml}
    roles:
      - {id: buyer, provider: persona}
  defaults: {temperature: 0, max_tokens: 100}
`,
		"shop.prompt.yaml": clientKitHead + `PromptConfig
metadata: {name: shop}
spec:
  task_type: shop
  version: v1.0.0
  description: d
  system_template: "AGENT-ONLY rules. You run a shop."
  allowed_tools: [get_location, ask_questions]
`,
		"agent.provider.yaml": clientKitHead + "Provider\nmetadata: {name: agent}\n" +
			"spec: {id: agent, type: mock, model: m, additional_config: {mock_config: agent-mock.yaml}}\n",
		"persona.provider.yaml": clientKitHead + "Provider\nmetadata: {name: persona}\n" +
			"spec: {id: persona, type: mock, model: m}\n",
		"buyer.persona.yaml": clientKitHead + "Persona\nmetadata: {name: buyer}\n" +
			"spec: {id: buyer, description: a buyer, system_prompt: You are a buyer., goals: [buy], constraints: [be brief]}\n",
		"get_location.tool.yaml": clientKitTool("get_location", "  output_schema: {type: object}\n  mock_result: {city: Mockville}\n"),
		"ask_questions.tool.yaml": clientKitTool("ask_questions",
			"  output_schema: {type: object, required: [hours], properties: {hours: {type: string}}}\n"),
		"s.scenario.yaml": clientKitHead + "Scenario\nmetadata: {name: s}\nspec:\n  id: s\n  task_type: shop\n  description: d\n" + spec,
		"agent-mock.yaml": "defaultResponse: ok\nscenarios:\n  s:\n    turns:\n" + agent,
	}
	for name, body := range extra {
		if name == "+config" {
			files["config.arena.yaml"] += body
			continue
		}
		if name == "+providers" {
			files["config.arena.yaml"] = strings.Replace(files["config.arena.yaml"], "  tools:\n", body+"  tools:\n", 1)
			continue
		}
		files[name] = body
	}
	dir := t.TempDir()
	for name, body := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600))
	}
	eng, err := NewEngineFromConfigFile(filepath.Join(dir, "config.arena.yaml"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = eng.Close() })
	return eng
}

func runClientKit(t *testing.T, eng *Engine, concurrency int) []*statestore.RunResult {
	t.Helper()
	plan, err := eng.GenerateRunPlan(nil, []string{"agent"}, nil, nil)
	require.NoError(t, err)
	ids, err := eng.ExecuteRuns(context.Background(), plan, concurrency)
	require.NoError(t, err)
	store := eng.GetStateStore().(*statestore.ArenaStateStore)
	var out []*statestore.RunResult
	for _, id := range ids {
		r, err := store.GetResult(context.Background(), id)
		require.NoError(t, err)
		out = append(out, r)
	}
	return out
}

// toolResults returns what the agent was told by each tool call.
func toolResults(r *statestore.RunResult) []string {
	var out []string
	for i := range r.Messages {
		if tr := r.Messages[i].ToolResult; tr != nil {
			text := tr.GetTextContent()
			if tr.Error != "" {
				text = "error: " + tr.Error
			}
			out = append(out, text)
		}
	}
	return out
}

const (
	callLocation = "        tool_calls: [{name: get_location, arguments: {}}]\n"
	callAsk      = "        tool_calls: [{name: ask_questions, arguments: {q: opening hours}}]\n"
	londonClient = `  client:
    state: {location: {city: London}}
    tools:
      get_location: {returns: state.location}
      ask_questions: {answered_by: persona}
`
)

func onBothPaths(t *testing.T, test func(t *testing.T, streaming string)) {
	t.Helper()
	for _, streaming := range []string{"", "  streaming: true\n"} {
		t.Run(strings.TrimSpace("path "+streaming), func(t *testing.T) { test(t, streaming) })
	}
}

func TestClient_ScriptedTurnsChangeTheState(t *testing.T) {
	onBothPaths(t, func(t *testing.T, streaming string) {
		eng := clientKit(t, strings.Replace(londonClient, "      ask_questions: {answered_by: persona}\n", "", 1)+streaming+`  turns:
    - {role: user, content: "where am I?"}
    - {role: user, content: "and now?", client_state: {location: {city: Leeds}}}
`, "      1:\n"+callLocation+"      2: London, then\n      3:\n"+callLocation+"      4:\n"+callLocation+"      5: Leeds, then\n", nil)
		r := runClientKit(t, eng, 1)[0]
		require.Empty(t, r.Error)
		got := toolResults(r)
		// The mock agent counts its replies differently when streaming, so
		// it may ask once or twice in the second turn.
		require.GreaterOrEqual(t, len(got), 2)
		assert.JSONEq(t, `{"city":"London"}`, got[0])
		for _, later := range got[1:] {
			assert.JSONEq(t, `{"city":"Leeds"}`, later)
		}
	})
}

func TestClient_WithoutOneTheMockAnswers(t *testing.T) {
	eng := clientKit(t, "  turns:\n    - {role: user, content: where am I}\n",
		"      1:\n"+callLocation+"      2: done\n", nil)
	got := toolResults(runClientKit(t, eng, 1)[0])
	require.Len(t, got, 1)
	assert.JSONEq(t, `{"city":"Mockville"}`, got[0])
}

// Each run moves its own client: were the state shared, a later run would
// start where an earlier one ended.
func TestClient_RunsDoNotShareState(t *testing.T) {
	eng := clientKit(t, `  client:
    state: {location: {city: London}}
    tools:
      get_location: {returns: {was: state.location.city}, sets: {seen: true}}
  turns:
    - {role: user, content: "where am I?"}
    - {role: user, content: "and now?", client_state: {location: {city: Leeds}}}
`, "      1:\n"+callLocation+"      2: ok\n      3:\n"+callLocation+"      4: ok\n", nil)
	const n = 6
	plan := &RunPlan{}
	for i := range n {
		plan.Combinations = append(plan.Combinations,
			RunCombination{Region: "default", ScenarioID: "s", ProviderID: "agent", TrialIndex: i})
	}
	ids, err := eng.ExecuteRuns(context.Background(), plan, n)
	require.NoError(t, err)
	require.Len(t, ids, n)
	for _, id := range ids {
		r, err := eng.GetStateStore().(*statestore.ArenaStateStore).GetResult(context.Background(), id)
		require.NoError(t, err)
		got := toolResults(r)
		require.Len(t, got, 2)
		assert.JSONEq(t, `{"was":"London"}`, got[0])
		assert.JSONEq(t, `{"was":"Leeds"}`, got[1])
	}
}

func TestClient_ConsentOverridesComeFirst(t *testing.T) {
	eng := clientKit(t, strings.Replace(londonClient, "      ask_questions: {answered_by: persona}\n", "", 1)+
		"  turns:\n    - {role: user, content: where am I, consent_overrides: {get_location: deny}}\n",
		"      1:\n"+callLocation+"      2: done\n", nil)
	r := runClientKit(t, eng, 1)[0]
	require.Empty(t, r.Error)
	got := toolResults(r)
	require.Len(t, got, 1)
	assert.Contains(t, got[0], "user declined consent")
}

// The scenario has a persona, but not in the turn that asks.
func TestClient_PersonaToolInScriptedTurnFailsTheRun(t *testing.T) {
	onBothPaths(t, func(t *testing.T, streaming string) {
		eng := clientKit(t, londonClient+streaming+`  turns:
    - {role: user, content: open a shop}
    - {role: buyer, persona: buyer, turns: 1}
`, "      1:\n"+callAsk+"      2: done\n      3: bye\n", nil)
		r := runClientKit(t, eng, 1)[0]
		assert.Contains(t, r.Error, "ask_questions: answered_by persona, but the turn is scripted")
		assert.Equal(t, StopReasonClient, r.StopReason)
		assert.False(t, r.Inconclusive, "the test is wrong, so it fails")
	})
}

// The check reads the client, so an agent that only says it moved fails it.
func TestClient_StateIsCheckedAndReported(t *testing.T) {
	for _, tc := range []struct{ want, turnCity string }{{"passes", "Leeds"}, {"fails", "York"}} {
		t.Run(tc.want, func(t *testing.T) {
			eng := clientKit(t, `  client:
    state: {location: {city: London}, visits: 0}
    tools:
      get_location: {sets: {visits: 1}, returns: state.location}
  turns:
    - {role: user, content: "where am I?"}
    - role: user
      content: "and now?"
      client_state: {location: {city: Leeds}}
      assertions: [{type: client_state, params: {path: location.city, equals: `+tc.turnCity+`}}]
  conversation_assertions:
    - {type: client_state, params: {path: visits, equals: 1}}
    - {type: client_state, params: {path: location.city, regex: ^London$}}
`, "      1:\n"+callLocation+"      2: ok\n      3: You are in Leeds.\n", nil)
			r := runClientKit(t, eng, 1)[0]
			if tc.want == "fails" {
				assert.Contains(t, r.Error, "client_state")
				return
			}
			require.Empty(t, r.Error)
			require.Len(t, r.ConversationAssertions.Results, 2)
			assert.True(t, r.ConversationAssertions.Results[0].Passed)
			assert.False(t, r.ConversationAssertions.Results[1].Passed)

			require.NotNil(t, r.Client)
			assert.Equal(t, map[string]any{"location": map[string]any{"city": "Leeds"}, "visits": json.Number("1")}, r.Client.State)
			require.Len(t, r.Client.Events, 2)
			assert.Equal(t, "get_location", r.Client.Events[0].Tool)
			assert.Equal(t, clientsim.AnsweredByClient, r.Client.Events[0].AnsweredBy)
			assert.Equal(t, clientsim.AnsweredByTurn, r.Client.Events[1].AnsweredBy)
		})
	}
}

// Composition steps take their tools from a registry, not the run's toolset.
func TestClient_ServesCompositionSteps(t *testing.T) {
	eng := clientKit(t, `  client:
    state: {location: {city: London}}
    tools:
      get_location: {sets: {seen: true}, returns: state.location}
  turns:
    - {role: user, content: "where am I?"}
  conversation_assertions:
    - {type: client_state, params: {path: seen, equals: true}}
`, "      1: unused\n", nil)
	eng.config.WorkflowSpec = compositionWorkflow("flow")
	eng.config.WorkflowSpec.States["start"].PromptTask = "shop"
	comp := toolComposition("where")
	comp.Steps[0].Tool = "get_location"
	eng.config.CompositionSpecs = map[string]*composition.Composition{"flow": comp}
	eng, err := NewEngineFromConfig(eng.config)
	require.NoError(t, err)
	t.Cleanup(func() { _ = eng.Close() })

	r := runClientKit(t, eng, 1)[0]
	require.Empty(t, r.Error)
	require.NotNil(t, r.Client)
	require.Len(t, r.Client.Events, 1)
	assert.Equal(t, clientsim.AnsweredByClient, r.Client.Events[0].AnsweredBy)
	require.Len(t, r.ConversationAssertions.Results, 1)
	assert.True(t, r.ConversationAssertions.Results[0].Passed)
	assert.Contains(t, r.Messages[len(r.Messages)-1].GetContent(), "London")
	assert.NotContains(t, eng.toolRegistry.Executors(), "client")
}

// A config built or changed in Go is checked as a loaded one is.
func TestClient_GoConfigIsChecked(t *testing.T) {
	eng := clientKit(t, londonClient+buyerTurn, "      1: ok\n", nil)
	eng.config.LoadedScenarios["s"].Client.Tools["ask_questions"] = arenaconfig.ClientToolConfig{AnsweredBy: "user"}
	_, err := NewEngineFromConfig(eng.config)
	assert.ErrorContains(t, err, `scenario s: client.tools.ask_questions: answered_by: unknown value "user"`)
}

func TestClientErr(t *testing.T) {
	failing := func(err error) *runTools {
		cfg := &arenaconfig.ClientConfig{Tools: map[string]arenaconfig.ClientToolConfig{
			"ask": {AnsweredBy: arenaconfig.ClientAnsweredByPersona},
		}}
		s := clientsim.NewSession(clientsim.NewLocal(cfg), cfg, nil)
		s.BeginTurn(t.Context(), func(context.Context, clientsim.Question) (json.RawMessage, types.CostInfo, error) {
			return nil, types.CostInfo{}, err
		})
		_, _ = s.Executor().Execute(t.Context(), &tools.ToolDescriptor{Name: "ask", Mode: "client"}, nil)
		return &runTools{client: s}
	}
	outage, misuse := failing(assert.AnError), failing(clientsim.Misuse(assert.AnError))
	assert.ErrorIs(t, outage.clientErr(false), assert.AnError)
	assert.NoError(t, outage.clientErr(true), "the run's timeout stopped the persona, and is what is reported")
	assert.ErrorIs(t, misuse.clientErr(true), clientsim.ErrMisuse, "a mistake in the test still fails it")
	assert.NoError(t, (&runTools{}).clientErr(false))
}

// Each dataset row and each variation has a client of its own, holding its
// values from the first call on.
func TestClient_PlaceholdersAreFilledIn(t *testing.T) {
	const client = `  client:
    state: {location: {city: "{city}"}}
    tools: {get_location: {returns: state.location}}
`
	const agent = "      1:\n" + callLocation + "      2: ok\n      3: ok\n"
	for name, tc := range map[string]struct {
		spec  string
		extra map[string]string
	}{
		"dataset": {client + `  data: {file: rows.csv}
  turns: [{role: user, content: "where am I?", client_state: {page: "/{city}"}}]
`, map[string]string{"rows.csv": "city\nLeeds\nYork\n"}},
		"perturbations": {client + `  turns:
    - {role: user, content: "where am I?", client_state: {page: "/{city}"}, perturbations: {city: [Leeds, York]}}
`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			eng := clientKit(t, tc.spec, agent, tc.extra)
			plan, err := eng.GenerateRunPlan(nil, []string{"agent"}, nil, nil)
			require.NoError(t, err)
			require.Len(t, plan.Combinations, 2)
			store := eng.GetStateStore().(*statestore.ArenaStateStore)
			for i, city := range []string{"Leeds", "York"} {
				ids, err := eng.ExecuteRuns(context.Background(),
					&RunPlan{Combinations: plan.Combinations[i : i+1]}, 1)
				require.NoError(t, err)
				r, err := store.GetResult(context.Background(), ids[0])
				require.NoError(t, err)
				require.Empty(t, r.Error)
				require.Len(t, toolResults(r), 1)
				assert.JSONEq(t, `{"city":"`+city+`"}`, toolResults(r)[0])
				assert.Equal(t, "/"+city, r.Client.State["page"])
			}
		})
	}
}
