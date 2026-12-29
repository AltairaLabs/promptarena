package arenaconfig

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
)

func waitingScenario(t *testing.T, body string) *Scenario {
	t.Helper()
	var s Scenario
	require.NoError(t, yaml.Unmarshal([]byte(body), &s))
	s.ID = "s1"
	return &s
}

func TestScenarioValidate_ExternalTurnsAccepted(t *testing.T) {
	for name, body := range map[string]string{
		"event": `
turns:
  - {role: user, content: hi}
  - role: external
    after: 48h
    event: {name: release_approved, payload: {approver: sam}}
    client_state: {page: home}
    chaos: {tool_failures: [{tool: pay, mode: error}]}
    assertions: [{type: composition_output, params: {contains: sam}}]
client: {state: {page: start}}`,
		"time only": `
turns: [{role: user, content: hi}, {role: external, after: 73h}]`,
		"approve": `
approvals: {tools: [pay]}
turns: [{role: user, content: hi}, {role: external, approve: {tool: pay, args: {amount: 5}}}]`,
		"reject that fails the composition": `
approvals: {tools: [pay]}
turns: [{role: user, content: hi}, {role: external, reject: {tool: pay, reason: no, expect_failure: no}}]`,
	} {
		t.Run(name, func(t *testing.T) {
			s := waitingScenario(t, body)
			require.Equal(t, RoleExternal, s.Turns[1].Role)
			assert.NoError(t, s.Validate())
		})
	}
}

func TestScenarioValidate_ExternalTurnsRefused(t *testing.T) {
	const user = "{role: user, content: hi}"
	turn := func(fields string) string {
		return "approvals: {tools: [pay]}\nturns: [" + user + ", {role: external, " + fields + "}]"
	}
	for name, tc := range map[string]struct{ body, want string }{
		"first turn":        {"turns: [{role: external, after: 1h}]", "turns[0]: an external turn needs a turn before it"},
		"nothing happens":   {"turns: [" + user + ", {role: external}]", "turns[1]: an external turn needs after, event, approve or reject"},
		"two things happen": {turn("event: {name: e}, approve: {tool: pay}"), "turns[1]: set only one of event, approve and reject"},
		"after no duration": {turn("after: soon"), "turns[1].after"},
		"after negative":    {turn("after: -1h"), "turns[1].after"},
		"event unnamed":     {turn("event: {payload: {a: 1}}"), "turns[1].event.name is required"},
		"expect":            {turn("event: {name: e, expect: maybe}"), `turns[1].event.expect: "maybe" (want accepted or rejected)`},
		"approve no tool":   {turn("approve: {args: {a: 1}}"), "turns[1].approve.tool is required"},
		"reject no tool":    {turn("reject: {reason: no}"), "turns[1].reject.tool is required"},
		"approve not held":  {turn("approve: {tool: ship}"), `turns[1].approve.tool: "ship" is not in approvals.tools`},
		"reject no policy": {"turns: [" + user + ", {role: external, reject: {tool: pay}}]",
			`turns[1].reject.tool: "pay" is not in approvals.tools`},
		"expect_failure early": {"approvals: {tools: [pay]}\nturns: [" + user +
			", {role: external, reject: {tool: pay, expect_failure: no}}, {role: external, after: 1h}]",
			"turns[1].reject.expect_failure: only on the last turn"},
		"expect_failure judged": {turn("reject: {tool: pay, expect_failure: no}, assertions: [{type: contains}]"),
			"turns[1].reject.expect_failure: the turn's assertions would not run"},
		"duplex": {"duplex: {timeout: 1m}\nturns: [" + user + ", {role: external, after: 1h}]",
			"external turns are not supported in duplex scenarios"},
		"content":         {turn("after: 1h, content: hi"), "turns[1].content: not on an external turn"},
		"parts":           {turn("after: 1h, parts: [{type: text, text: hi}]"), "turns[1].parts: not on an external turn"},
		"persona":         {turn("after: 1h, persona: p"), "turns[1].persona: not on an external turn"},
		"turns":           {turn("after: 1h, turns: 2"), "turns[1].turns: not on an external turn"},
		"objective":       {turn("after: 1h, objective: {success: [{type: contains}]}"), "turns[1].objective: not on an external turn"},
		"transforms":      {turn("after: 1h, transforms: [{type: base64}]"), "turns[1].transforms: not on an external turn"},
		"counterexamples": {turn("after: 1h, counterexamples: [{content: x}]"), "turns[1].counterexamples: not on an external turn"},
		"after on user":   {"turns: [{role: user, content: hi, after: 1h}]", "turns[0].after: only on an external turn"},
		"event on user":   {"turns: [{role: user, content: hi, event: {name: e}}]", "turns[0].event: only on an external turn"},
		"approve on user": {"turns: [{role: user, content: hi, approve: {tool: pay}}]", "turns[0].approve: only on an external turn"},
		"reject on user":  {"turns: [{role: user, content: hi, reject: {tool: pay}}]", "turns[0].reject: only on an external turn"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.ErrorContains(t, waitingScenario(t, tc.body).Validate(), tc.want)
		})
	}
}

func TestAfterDuration(t *testing.T) {
	d, err := (&TurnDefinition{After: "48h"}).AfterDuration()
	require.NoError(t, err)
	assert.Equal(t, 48*time.Hour, d)
	d, err = (&TurnDefinition{}).AfterDuration()
	require.NoError(t, err)
	assert.Zero(t, d)
}

func TestConfigValidator_ExternalTurns(t *testing.T) {
	waiting := map[string]*composition.Composition{"release": {Version: 1}}
	for name, tc := range map[string]struct {
		body   string
		change func(*Config)
		want   string // empty: no error about external turns
	}{
		"fine": {body: "approvals: {tools: [pay]}"},
		"unknown tool": {body: "approvals: {tools: [nope]}",
			want: `approvals.tools: unknown tool "nope"`},
		"mcp tool": {body: "approvals: {tools: [mcp__git__push]}"},
		"tools known only at run time": {body: "approvals: {tools: [push]}",
			change: func(c *Config) { c.MCPServers = []config.MCPServerConfig{{Name: "git", Source: "docker"}} }},
		"reserved role": {body: "description: x",
			change: func(c *Config) {
				c.SelfPlay = &SelfPlayConfig{Roles: []SelfPlayRoleGroup{{ID: RoleExternal}}}
			},
			want: `"external" is reserved`},
		"no composition": {body: "description: x",
			change: func(c *Config) { c.CompositionSpecs = nil },
			want:   "external turns need a composition"},
		"approvals without composition": {body: "approvals: {tools: [pay]}\nturns: []",
			change: func(c *Config) { c.CompositionSpecs = nil },
			want:   "approvals needs a composition"},
		"ends_waiting without composition": {body: "ends_waiting: true\nturns: []",
			change: func(c *Config) { c.CompositionSpecs = nil },
			want:   "ends_waiting needs a composition"},
	} {
		t.Run(name, func(t *testing.T) {
			s := waitingScenario(t, tc.body)
			if s.Turns == nil {
				s.Turns = []TurnDefinition{{Role: "user", Content: "hi"}, {Role: RoleExternal, After: "1h"}}
			}
			cfg := &Config{
				CompositionSpecs: waiting,
				LoadedScenarios:  map[string]*Scenario{"s1": s},
				LoadedTools: []config.ToolData{{FilePath: "pay.yaml", Data: []byte(
					"apiVersion: promptkit.altairalabs.ai/v1alpha1\nkind: Tool\nmetadata: {name: pay}\n" +
						"spec: {name: pay, description: Pays, mode: mock, mock_result: {}, input_schema: {type: object}, output_schema: {type: object}}\n")}},
			}
			if tc.change != nil {
				tc.change(cfg)
			}
			v := NewConfigValidatorWithPath(cfg, "")
			_ = v.Validate()
			errs := v.GetErrors()
			if tc.want == "" {
				for _, e := range errs {
					assert.NotContains(t, e, "approvals")
					assert.NotContains(t, e, "external")
				}
				return
			}
			assert.Contains(t, strings.Join(errs, "\n"), tc.want)
		})
	}
}

func TestForDataRow_ExternalTurn(t *testing.T) {
	s := waitingScenario(t, `
turns:
  - {role: user, content: hi}
  - role: external
    event: {name: "{ev}", step: "s[{who}]", id: "{who}-1", payload: {by: [{name: "{who}"}], n: 1}}
  - role: external
    approve: {tool: pay, args: {to: "{who}"}}
  - role: external
    reject: {tool: pay, args: {to: "{who}"}, reason: "ask {who}", expect_failure: "{who}"}`)

	got := s.ForDataRow(DataRow{ID: "1", Values: map[string]string{"who": "sam", "ev": "ok"}})

	assert.Equal(t, &ExternalEvent{Name: "ok", Step: "s[sam]", ID: "sam-1",
		Payload: map[string]any{"by": []any{map[string]any{"name": "sam"}}, "n": 1}}, got.Turns[1].Event)
	assert.Equal(t, &ToolApproval{Tool: "pay", Args: map[string]any{"to": "sam"}}, got.Turns[2].Approve)
	assert.Equal(t, &ToolRejection{Tool: "pay", Args: map[string]any{"to": "sam"},
		Reason: "ask sam", ExpectFailure: "sam"}, got.Turns[3].Reject)
	assert.Equal(t, map[string]any{"by": []any{map[string]any{"name": "{who}"}}, "n": 1}, s.Turns[1].Event.Payload)
	assert.Equal(t, "{who}", s.Turns[2].Approve.Args["to"])
	assert.Equal(t, "ask {who}", s.Turns[3].Reject.Reason)
}
