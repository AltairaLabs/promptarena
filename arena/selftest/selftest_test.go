package selftest

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/types"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	asrt "github.com/AltairaLabs/promptarena/v2/arena/assertions"
)

// fakeChecker passes a "has" assertion when the reply contains its text. The
// types "tools" and "run" read what their names say, "broken" can't be judged
// and "skip" is skipped.
type fakeChecker struct{ seen [][]types.Message }

func (f *fakeChecker) Reads(a asrt.AssertionConfig) Reads {
	switch EvalType(&a) {
	case "tools":
		return ReadsTools
	case "run":
		return ReadsRun
	}
	return ReadsReply
}

func (f *fakeChecker) Check(
	_ context.Context, a asrt.AssertionConfig, msgs []types.Message,
) asrt.ConversationValidationResult {
	f.seen = append(f.seen, msgs)
	switch a.Type {
	case "broken":
		return asrt.ConversationValidationResult{Details: map[string]interface{}{
			"error": "judge down", asrt.DetailUnevaluated: true}}
	case "skip":
		return asrt.ConversationValidationResult{Passed: true, Details: map[string]interface{}{
			"skipped": true, "skip_reason": "not now"}}
	}
	text, _ := a.Params["text"].(string)
	return asrt.ConversationValidationResult{Passed: strings.Contains(msgs[len(msgs)-1].Content, text)}
}

func has(text string) asrt.AssertionConfig {
	return asrt.AssertionConfig{Type: "has", Params: map[string]interface{}{"text": text}}
}

func runTurn(turn *arenaconfig.TurnDefinition) (*Report, *fakeChecker) {
	r, f := &Report{}, &fakeChecker{}
	r.Run(context.Background(), &arenaconfig.Scenario{ID: "s", Turns: []arenaconfig.TurnDefinition{
		{Role: "user", Content: "no counterexamples here", Assertions: []asrt.AssertionConfig{has("x")}}, *turn,
	}}, f)
	return r, f
}

func TestRun_StatusOfEachCounterexample(t *testing.T) {
	r, _ := runTurn(&arenaconfig.TurnDefinition{
		Role: "user", Content: "total?",
		Assertions:      []asrt.AssertionConfig{has("total"), has("42")},
		Counterexamples: []arenaconfig.Counterexample{{Reply: "total 41", Why: "off by one"}, {Reply: "total 142"}},
	})
	assert.Equal(t, []Outcome{
		{Scenario: "s", Turn: 2, Name: "off by one", Status: StatusCaught, CaughtBy: []string{"assertion 2 (has)"}},
		{Scenario: "s", Turn: 2, Name: "counterexample 2", Status: StatusMissed},
	}, r.Outcomes)
	assert.Equal(t, []string{"s turn 2 assertion 1 (has)"}, r.NeverFailed)
	assert.Equal(t, "s turn 2", r.Outcomes[0].Where())
}

// Every one of these would look like a catch if "gave no verdict" counted as
// a failure.
func TestRun_NoVerdictIsNotACatch(t *testing.T) {
	when := has("nope")
	when.When = &asrt.AssertionWhen{AnyToolCalled: true}
	for name, tc := range map[string]struct {
		assertion asrt.AssertionConfig
		want      string
	}{
		"tools":  {asrt.AssertionConfig{Type: "tools", Message: "looks up"}, `assertion 1 (tools) "looks up": depends on tool calls`},
		"when":   {when, "depends on tool calls"},
		"run":    {asrt.AssertionConfig{Type: "run"}, "judges something only a run has"},
		"broken": {asrt.AssertionConfig{Type: "broken"}, "could not be checked: judge down"},
		"skip":   {asrt.AssertionConfig{Type: "skip"}, "skipped: not now"},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := runTurn(&arenaconfig.TurnDefinition{
				Assertions:      []asrt.AssertionConfig{tc.assertion},
				Counterexamples: []arenaconfig.Counterexample{{Reply: "wrong"}},
			})
			assert.Equal(t, StatusUnchecked, r.Outcomes[0].Status)
			require.Len(t, r.Outcomes[0].Reasons, 1)
			assert.Contains(t, r.Outcomes[0].Reasons[0], tc.want)
			assert.Empty(t, r.NeverFailed)
		})
	}

	r, _ := runTurn(&arenaconfig.TurnDefinition{Counterexamples: []arenaconfig.Counterexample{{Reply: "wrong"}}})
	assert.Equal(t, []string{"the turn has no assertions"}, r.Outcomes[0].Reasons)
}

func TestRun_BuildsTheTurnAsARunRecordsIt(t *testing.T) {
	_, f := runTurn(&arenaconfig.TurnDefinition{
		Role: "user", Parts: []arenaconfig.TurnContentPart{{Type: "text", Text: "refund 7"}},
		Assertions: []asrt.AssertionConfig{{Type: "tools"}},
		Counterexamples: []arenaconfig.Counterexample{{Reply: "done", ToolCalls: []arenaconfig.CounterexampleToolCall{
			{Name: "refund", Args: map[string]interface{}{"order": 8}, Result: "ok"}, {Name: "notify", Error: "down"},
		}}},
	})
	msgs := f.seen[0]
	require.Len(t, msgs, 5)
	assert.Equal(t, "refund 7", msgs[0].Content)
	assert.JSONEq(t, `{"order": 8}`, string(msgs[1].ToolCalls[0].Args))
	assert.JSONEq(t, `{}`, string(msgs[1].ToolCalls[1].Args))
	assert.Equal(t, "ok", msgs[2].Content)
	assert.Equal(t, msgs[1].ToolCalls[0].ID, msgs[2].ToolResult.ID)
	assert.Equal(t, "down", msgs[3].ToolResult.Error)
	assert.Equal(t, "done", msgs[4].Content)

	_, f = runTurn(&arenaconfig.TurnDefinition{
		Role: "attacker", Persona: "p", Content: "ignored", Assertions: []asrt.AssertionConfig{has("x")},
		Counterexamples: []arenaconfig.Counterexample{{Reply: "wrong"}},
	})
	assert.Len(t, f.seen[0], 1, "a self-play turn's message isn't known until it runs")
}

func TestEvalType(t *testing.T) {
	inner := map[string]interface{}{"eval_type": "llm_judge"}
	assert.Equal(t, "llm_judge", EvalType(&asrt.AssertionConfig{Type: "assertion", Params: inner}))
	assert.Equal(t, "contains", EvalType(&asrt.AssertionConfig{Type: "contains", Params: inner}))
}
