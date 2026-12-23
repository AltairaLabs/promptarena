package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/selftest"
)

// selfTestKit writes a kit whose one scenario has the given turn, and returns
// its arena config. extra goes at the end of the scenario's spec.
func selfTestKit(t *testing.T, turn, extra string) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, kind, id, body string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(fmt.Sprintf(
			"apiVersion: promptkit.altairalabs.ai/v1alpha1\nkind: %s\nmetadata:\n  name: %s\nspec:\n%s", kind, id, body)), 0o600))
	}
	write("s.yaml", "Scenario", "total", "  id: total\n  task_type: p\n  description: d\n"+extra+"  turns:\n"+turn)
	write("p.yaml", "PromptConfig", "p",
		"  task_type: p\n  version: v1.0.0\n  description: d\n  system_template: \"You help.\"\n")
	write("m.yaml", "Provider", "m", "  id: m\n  type: mock\n  model: m\n")
	write("config.arena.yaml", "Arena", "a", "  prompt_configs:\n    - {id: p, file: p.yaml}\n  providers:\n"+
		"    - file: m.yaml\n  scenarios:\n    - file: s.yaml\n  defaults:\n    temperature: 0\n")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "rows.jsonl"),
		[]byte("{\"id\":\"r1\",\"total\":\"42\",\"wrong\":\"41\"}\n"), 0o600))
	return filepath.Join(dir, "config.arena.yaml")
}

func selfTest(t *testing.T, turn, extra string) *validateJSONReport {
	t.Helper()
	report, err := collectValidation(context.Background(), selfTestKit(t, turn, extra), "auto", validateOptions{selfTest: true})
	require.NoError(t, err)
	return report
}

const askTotal = "    - role: user\n      content: What is the total?\n"

func TestSelfTest_CounterexampleCaughtAndMissed(t *testing.T) {
	r := selfTest(t, askTotal+`      assertions:
        - {type: content_matches, params: {pattern: "total is \\d+"}, message: gives a total}
        - {type: content_includes, params: {patterns: ["42"]}}
      counterexamples:
        - {reply: "The total is 41.", why: off by one}
        - {reply: "The total is 142.", why: extra digit}
`, "")

	assert.False(t, r.Valid)
	assert.Contains(t, r.Stages, stageCounterexamples)
	assert.Equal(t, []selftest.Outcome{
		{Scenario: "total", Turn: 1, Name: "off by one", Status: selftest.StatusCaught,
			CaughtBy: []string{"assertion 2 (content_includes)"}},
		{Scenario: "total", Turn: 1, Name: "extra digit", Status: selftest.StatusMissed},
	}, r.SelfTest.Outcomes)
	require.Len(t, r.Errors, 1)
	assert.Equal(t, `total turn 1: no assertion catches "extra digit"`, r.Errors[0].Description)
	require.NotEmpty(t, r.Warnings)
	assert.Contains(t, r.Warnings[len(r.Warnings)-1].Description, `assertion 1 (content_matches) "gives a total" passed every counterexample`)
}

// A reply with no tool calls fails every assertion that a tool was called.
// Counting that would show a kit can fail when it can't.
func TestSelfTest_ToolAssertionsNeedToolCalls(t *testing.T) {
	turn := askTotal + `      assertions:
        - {type: tools_called, params: {tools: [add]}}
        - {type: content_includes, params: {patterns: ["total"]}}
        - {type: content_includes, params: {patterns: ["never"]}, when: {any_tool_called: true}}
        - {type: cost_budget, params: {max_cost_usd: 1}}
      counterexamples:
`
	r := selfTest(t, turn+"        - {reply: \"The total is 41.\", why: wrong}\n", "")
	assert.Equal(t, selftest.StatusMissed, r.SelfTest.Outcomes[0].Status)
	assert.Len(t, r.SelfTest.Outcomes[0].Reasons, 3, "the tool, when and cost assertions gave no verdict")
	assert.Equal(t, []string{"total turn 1 assertion 2 (content_includes)"}, r.SelfTest.NeverFailed)

	r = selfTest(t, turn+"        - {reply: \"The total is 41.\", why: no lookup, tool_calls: []}\n", "")
	assert.True(t, r.Valid, r.Errors)
	assert.Equal(t, []string{"assertion 1 (tools_called)"}, r.SelfTest.Outcomes[0].CaughtBy,
		"an empty list says no tool was called; the when condition is then unmet")
}

func TestSelfTest_JudgesTheToolCallsGiven(t *testing.T) {
	r := selfTest(t, askTotal+`      assertions:
        - {type: tools_called, params: {tools: [refund]}}
        - {type: tool_calls_with_args, params: {tool_name: refund, expected_args: {amount: 10}}}
      counterexamples:
        - reply: Refunded.
          why: refunds too much
          tool_calls: [{name: refund, args: {amount: 100}, result: done}]
        - reply: Refunded.
          why: refund failed
          tool_calls: [{name: refund, args: {amount: 10}, error: declined}]
`, "")
	assert.True(t, r.Valid, r.Errors)
	assert.Equal(t, []string{"assertion 2 (tool_calls_with_args)"}, r.SelfTest.Outcomes[0].CaughtBy)
	assert.Contains(t, r.SelfTest.Outcomes[1].CaughtBy, "assertion 1 (tools_called)")
}

func TestSelfTest_NothingJudgedIsAnError(t *testing.T) {
	for name, tc := range map[string]struct{ turn, want string }{
		"only tool assertions": {askTotal + "      assertions:\n        - {type: tools_called, params: {tools: [add]}}\n" +
			"      counterexamples:\n        - {reply: x, why: w}\n", "the counterexample gives no tool_calls"},
		"a check that can't run": {askTotal + "      assertions:\n        - {type: regex, params: {pattern: \"(\"}}\n" +
			"      counterexamples:\n        - {reply: x, why: w}\n", "could not be checked: invalid regex"},
		"no assertions": {askTotal + "      counterexamples:\n        - {reply: x}\n",
			`no assertion could judge "counterexample 1": the turn has no assertions`},
		"no counterexamples": {askTotal, "no turn has counterexamples"},
	} {
		t.Run(name, func(t *testing.T) {
			r := selfTest(t, tc.turn, "")
			assert.False(t, r.Valid)
			require.NotEmpty(t, r.Errors)
			assert.Contains(t, r.Errors[len(r.Errors)-1].Description, tc.want)
		})
	}
}

func TestSelfTest_DatasetUsesTheFirstRow(t *testing.T) {
	r := selfTest(t, askTotal+`      assertions:
        - {type: content_includes, params: {patterns: ["{total}"]}}
      counterexamples:
        - {reply: "It is {wrong}.", why: "{wrong} for {total}"}
        - {reply: "It is {total}.", why: right}
`, "  data: {file: rows.jsonl}\n")
	assert.Equal(t, "41 for 42", r.SelfTest.Outcomes[0].Name)
	assert.Equal(t, selftest.StatusCaught, r.SelfTest.Outcomes[0].Status)
	assert.Equal(t, selftest.StatusMissed, r.SelfTest.Outcomes[1].Status)
}

func TestSelfTest_InvalidCounterexampleIsReportedByValidate(t *testing.T) {
	for body, want := range map[string]string{
		"{why: nothing}":                                       "turns[0].counterexamples[0] needs a reply or tool_calls",
		"{tool_calls: [{name: \"\"}]}":                         "tool_calls[0].name is required",
		"{tool_calls: [{name: a, result: ok, error: failed}]}": "set result or error, not both",
	} {
		r := selfTest(t, askTotal+"      counterexamples:\n        - "+body+"\n", "")
		require.False(t, r.Valid)
		assert.Contains(t, r.Errors[0].Description, want)
		assert.Contains(t, r.Notes, "counterexamples not checked: fix the problems above first")
	}
}

func TestSelfTest_OnlyWhenAsked(t *testing.T) {
	cfg := selfTestKit(t, askTotal+"      counterexamples:\n        - {reply: x}\n", "")
	report, err := collectValidation(context.Background(), cfg, "auto", validateOptions{})
	require.NoError(t, err)
	assert.True(t, report.Valid)
	assert.NotContains(t, report.Stages, stageCounterexamples)

	_, err = collectValidation(context.Background(), cfg, "auto", validateOptions{selfTest: true, schemaOnly: true})
	assert.ErrorContains(t, err, "can't be combined with --schema-only")
	_, err = collectValidation(context.Background(), filepath.Join(filepath.Dir(cfg), "s.yaml"), "auto",
		validateOptions{selfTest: true})
	assert.ErrorContains(t, err, "--assertions needs an arena config")
}

func TestSelfTest_JSONCarriesTheOutcomes(t *testing.T) {
	cfg := selfTestKit(t, askTotal+"      assertions:\n        - {type: content_includes, params: {patterns: [\"42\"]}}\n"+
		"      counterexamples:\n        - {reply: \"41\", why: wrong}\n", "")
	var buf bytes.Buffer
	require.NoError(t, writeValidateJSON(context.Background(), &buf, cfg, "auto", validateOptions{selfTest: true}))
	var got struct {
		SelfTest struct {
			Outcomes []map[string]any `json:"outcomes"`
		} `json:"self_test"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	assert.Equal(t, "caught", got.SelfTest.Outcomes[0]["status"])
	assert.Equal(t, "wrong", got.SelfTest.Outcomes[0]["counterexample"])
}

// An alias, or an eval inside the assertion wrapper, reads what the eval does.
func TestSelfTest_WrappedToolAssertionNeedsToolCallsToo(t *testing.T) {
	r := selfTest(t, askTotal+`      assertions:
        - {type: assertion, params: {eval_type: tool_called, eval_params: {tools: [add]}, min_score: 1}}
        - {type: content_includes, params: {patterns: ["42"]}}
      counterexamples:
        - {reply: "41", why: wrong}
`, "")
	assert.Equal(t, []string{"assertion 2 (content_includes)"}, r.SelfTest.Outcomes[0].CaughtBy, r.Errors)
}
