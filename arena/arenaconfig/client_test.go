package arenaconfig

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const clientArena = `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Arena
metadata: {name: client}
spec:
  tools:
    - {file: ask.tool.yaml}
    - {file: loc.tool.yaml}
    - {file: lookup.tool.yaml}
  providers:
    - {file: mock.provider.yaml}
  scenarios:
    - {file: s.scenario.yaml}
  defaults: {temperature: 0, max_tokens: 10}
`

func clientTool(name, mode string) string {
	return `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Tool
metadata: {name: ` + name + `}
spec:
  name: ` + name + `
  description: d
  mode: ` + mode + `
  input_schema: {type: object}
  output_schema: {type: object}
  mock_result: {ok: true}
`
}

// loadClientScenario loads an arena whose one scenario has the given spec body.
func loadClientScenario(t *testing.T, spec string) (*Config, error) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"config.arena.yaml": clientArena,
		"mock.provider.yaml": "apiVersion: promptkit.altairalabs.ai/v1alpha1\nkind: Provider\n" +
			"metadata: {name: mock}\nspec: {id: mock, type: mock, model: m}\n",
		"ask.tool.yaml":    clientTool("ask", "client"),
		"loc.tool.yaml":    clientTool("loc", "client"),
		"lookup.tool.yaml": clientTool("lookup", "mock"),
		"s.scenario.yaml": "apiVersion: promptkit.altairalabs.ai/v1alpha1\nkind: Scenario\nmetadata: {name: s}\n" +
			"spec:\n  id: s\n  task_type: t\n  description: d\n" + spec,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600))
	}
	return LoadConfig(filepath.Join(dir, "config.arena.yaml"))
}

const (
	scriptedTurn = "  turns:\n    - {role: user, content: hi}\n"
	selfPlayTurn = "  turns:\n    - {role: shopper, persona: p, turns: 2}\n"
)

const pageCheck = "{type: client_state, params: {path: page, equals: /}}"

func TestClient_Loads(t *testing.T) {
	cfg, err := loadClientScenario(t, `  client:
    state:
      location: {lat: 51.5}
    tools:
      loc: {sets: {seen: true, at: args.when}, returns: {where: state.location, seen: state.seen}}
      ask: {answered_by: persona}
  turns:
    - role: user
      content: hi
      client_state: {location: {lat: 53.8}}
    - {role: shopper, persona: p, turns: 2}
`)
	require.NoError(t, err)
	s := cfg.LoadedScenarios["s"]
	require.NotNil(t, s)
	assert.Equal(t, &ClientConfig{
		State: map[string]any{"location": map[string]any{"lat": 51.5}},
		Tools: map[string]ClientToolConfig{
			"loc": {Sets: map[string]any{"seen": true, "at": "args.when"},
				Returns: map[string]any{"where": "state.location", "seen": "state.seen"}},
			"ask": {AnsweredBy: ClientAnsweredByPersona},
		},
	}, s.Client)
	assert.EqualValues(t, map[string]any{"location": map[string]any{"lat": 53.8}}, s.Turns[0].ClientState)
}

func TestClient_LoadsInAVoiceScenario(t *testing.T) {
	cfg, err := loadClientScenario(t, "  client: {state: {a: 1}}\n  duplex: {timeout: 1m}\n"+scriptedTurn)
	require.NoError(t, err)
	s := cfg.LoadedScenarios["s"]
	require.NotNil(t, s)
	assert.Equal(t, "1m", s.Duplex.Timeout)
	assert.EqualValues(t, map[string]any{"a": 1}, s.Client.State)
}

func TestClient_LoadErrors(t *testing.T) {
	cases := map[string]struct{ spec, want string }{
		"not a client tool": {"  client: {tools: {lookup: {returns: 1}}}\n" + scriptedTurn,
			"scenario s: client.tools.lookup: not a client tool"},
		"unknown tool": {"  client: {tools: {nope: {returns: 1}}}\n" + scriptedTurn,
			"client.tools.nope: not a client tool"},
		"unknown answerer": {"  client: {tools: {ask: {answered_by: user}}}\n" + selfPlayTurn,
			`spec.client.tools.ask.answered_by must be one of the following: "persona"`},
		"answered_by with returns": {"  client: {tools: {ask: {answered_by: persona, returns: 1}}}\n" + selfPlayTurn,
			"answered_by can't be combined with returns or sets"},
		"answered_by with sets": {"  client: {tools: {ask: {answered_by: persona, sets: {a: 1}}}}\n" + selfPlayTurn,
			"answered_by can't be combined with returns or sets"},
		"empty": {"  client: {tools: {ask: {}}}\n" + scriptedTurn,
			"client.tools.ask: needs returns, sets or answered_by"},
		"unknown state": {"  client: {state: {page: /}, tools: {loc: {returns: {p: [state.pge]}}}}\n" + scriptedTurn,
			"client.tools.loc: state.pge: no such state"},
		"persona without self-play": {"  client: {tools: {ask: {answered_by: persona}}}\n" + scriptedTurn,
			"client.tools.ask: answered_by: persona needs a self-play turn"},
		"persona without self-play in voice": {"  client: {tools: {ask: {answered_by: persona}}}\n" +
			"  duplex: {timeout: 1m}\n" + scriptedTurn, "client.tools.ask: answered_by: persona needs a self-play turn"},
		"search": {"  client: {state: {a: 1}}\n  turns:\n    - {role: shopper, persona: p, objective: " +
			"{success: [{type: content_includes, params: {patterns: [x]}}], search: {strategy: tree}}}\n",
			"client can't be used with objective.search"},
		"rewind": {"  client: {state: {a: 1}}\n  turns:\n    - {role: shopper, persona: p, turns: 2, objective: " +
			"{success: [{type: content_includes, params: {patterns: [x]}}], rewind: " +
			"{when: [{type: content_includes, params: {patterns: [no]}}]}}}\n",
			"client can't be used with objective.rewind"},
		"client_state alone": {"  turns:\n    - {role: user, content: hi, client_state: {a: 1}}\n",
			"turns[0].client_state needs a client block"},
		"conversation check alone": {scriptedTurn + "  conversation_assertions: [" + pageCheck + "]\n",
			"conversation_assertions[0]: client_state needs a client block"},
		"turn check alone": {"  turns:\n    - {role: user, content: hi, assertions: [" + pageCheck + "]}\n",
			"turns[0].assertions[0]: client_state needs a client block"},
		"objective check alone": {"  turns:\n    - {role: shopper, persona: p, turns: 2, objective: {success: [" + pageCheck + "]}}\n",
			"turns[0].objective.success[0]: client_state needs a client block"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := loadClientScenario(t, tc.spec)
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

// The schema catches it in YAML; a config built in Go has no schema.
func TestValidateClientTool_UnknownAnswerer(t *testing.T) {
	err := validateClientTool(&ClientToolConfig{AnsweredBy: "user"}, nil)
	assert.EqualError(t, err, `answered_by: unknown value "user" (want persona)`)
}

// A state only a turn sets is known, so returning it is not a typo.
func TestClient_StateFromATurn(t *testing.T) {
	cfg, err := loadClientScenario(t, "  client: {tools: {loc: {returns: state.gps}}}\n"+
		"  turns:\n    - {role: user, content: hi, client_state: {gps: on}}\n")
	require.NoError(t, err)
	assert.Equal(t, "state.gps", cfg.LoadedScenarios["s"].Client.Tools["loc"].Returns)
}

// YAML reads an unquoted date as a time; a client holds what was written.
func TestClient_KeepsDatesAsWritten(t *testing.T) {
	cfg, err := loadClientScenario(t, `  client:
    state: {day: 2026-01-05, days: [2026-01-06]}
    tools: {loc: {returns: {at: 2026-01-07T00:00:00Z}, sets: {seen: 2026-01-08}}}
  turns:
    - {role: user, content: hi, client_state: {day: 2026-01-09}}
`)
	require.NoError(t, err)
	s := cfg.LoadedScenarios["s"]
	assert.Equal(t, map[string]any{"day": "2026-01-05", "days": []any{"2026-01-06"}}, s.Client.State)
	assert.Equal(t, map[string]any{"at": "2026-01-07T00:00:00Z"}, s.Client.Tools["loc"].Returns)
	assert.Equal(t, map[string]any{"seen": "2026-01-08"}, s.Client.Tools["loc"].Sets)
	assert.EqualValues(t, map[string]any{"day": "2026-01-09"}, s.Turns[0].ClientState)
}

func TestClients_Checks(t *testing.T) {
	shop := config.MCPServerConfig{Name: "shop", Source: "docker"}
	with := func(change func(*config.MCPServerConfig)) *Config {
		s := shop
		change(&s)
		return &Config{Clients: []config.MCPServerConfig{s}}
	}
	ok := with(func(*config.MCPServerConfig) {})
	require.NoError(t, ok.ValidateClients())
	assert.Empty(t, ok.Clients[0].Scope, "checking does not change the config")
	assert.Equal(t, "docker", ok.FindClient("shop").Source)
	assert.Nil(t, ok.FindClient("other"))

	for want, cfg := range map[string]*Config{
		"clients: shop: scope run: each run has its own client": with(func(s *config.MCPServerConfig) { s.Scope = "run" }),
		"clients: shop is listed twice":                         {Clients: []config.MCPServerConfig{shop, shop}},
		"invalid clients":                                       with(func(s *config.MCPServerConfig) { s.URL = "http://x" }),
		"a mount with when: eval is for mcp_servers": with(func(s *config.MCPServerConfig) {
			s.SourceArgs = map[string]any{"mounts": []any{map[string]any{"source": "a", "target": "/a", "when": "eval"}}}
		}),
		"when: eval is for mcp_servers": with(func(s *config.MCPServerConfig) {
			s.SourceArgs = map[string]any{"mounts": []map[string]any{{"source": "a", "target": "/a", "when": "eval"}}}
		}),
	} {
		assert.ErrorContains(t, cfg.ValidateClients(), want)
	}
}

func TestClient_Use(t *testing.T) {
	cfg, err := loadClientScenario(t, "  client: {use: shop}\n"+scriptedTurn)
	assert.ErrorContains(t, err, `client.use: no client named "shop"`)
	assert.Nil(t, cfg)

	built := &Config{
		Clients:         []config.MCPServerConfig{{Name: "shop", Command: "shop"}},
		LoadedScenarios: map[string]*Scenario{"s": {Client: &ClientConfig{Use: "shop"}}},
		LoadedTools:     []config.ToolData{{Data: []byte("spec: {name: loc, mode: client}")}},
	}
	require.NoError(t, built.ValidateClients())
	built.LoadedScenarios["s"].Client.Tools = map[string]ClientToolConfig{"loc": {Returns: 1}}
	assert.ErrorContains(t, built.ValidateClients(), "client.tools.loc: returns and sets are for the built-in client")
}

// Only a scenario that uses the client has to fill in its mounts.
func TestValidateMCPMounts_ClientScenarios(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), nil, 0o600))
	cfg := &Config{
		ConfigDir: dir,
		Clients: []config.MCPServerConfig{{Name: "shop", Source: "docker", SourceArgs: map[string]any{
			"mounts": []any{map[string]any{"source": "{{scenario.file}}", "target": "/a"}}}}},
		LoadedScenarios: map[string]*Scenario{
			"plain": {},
			"shops": {Client: &ClientConfig{Use: "shop"}, Variables: map[string]string{"file": "a.txt"}},
		},
	}
	v := &ConfigValidator{config: cfg}
	v.validateMCPMounts()
	assert.Empty(t, v.errors)

	cfg.LoadedScenarios["shops"].Variables["file"] = "gone.txt"
	v.validateMCPMounts()
	require.Len(t, v.errors, 1)
	assert.ErrorContains(t, v.errors[0], `scenario shops: client "shop"`)
}
