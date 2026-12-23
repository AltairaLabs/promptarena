package arenaconfig

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestValidateCounterexamples(t *testing.T) {
	check := func(c Counterexample) error {
		return validateCounterexamples(&TurnDefinition{Counterexamples: []Counterexample{{Reply: "x"}, c}}, 2)
	}
	assert.NoError(t, check(Counterexample{Reply: "wrong"}))
	assert.NoError(t, check(Counterexample{ToolCalls: []CounterexampleToolCall{{Name: "a", Result: "ok"}}}))
	assert.EqualError(t, check(Counterexample{Reply: " ", Why: "blank"}),
		"turns[2].counterexamples[1] needs a reply or tool_calls")
	assert.EqualError(t, check(Counterexample{ToolCalls: []CounterexampleToolCall{{Name: "a"}, {}}}),
		"turns[2].counterexamples[1].tool_calls[1].name is required")
	assert.EqualError(t, check(Counterexample{ToolCalls: []CounterexampleToolCall{{Name: "a", Result: "r", Error: "e"}}}),
		"turns[2].counterexamples[1].tool_calls[0]: set result or error, not both")
}

// "No tool was called" and "not said" mean different things to the self-test.
func TestCounterexample_EmptyToolCallsIsNotAbsent(t *testing.T) {
	var turn TurnDefinition
	require.NoError(t, yaml.Unmarshal([]byte("counterexamples: [{reply: a}, {reply: b, tool_calls: []}]"), &turn))
	s := &Scenario{Turns: []TurnDefinition{turn}}
	for _, got := range []*Scenario{s, s.ForDataRow(DataRow{})} {
		assert.Equal(t, []Counterexample{{Reply: "a"}, {Reply: "b", ToolCalls: []CounterexampleToolCall{}}},
			got.Turns[0].Counterexamples)
	}
}

func TestForDataRow_FillsCounterexamplesWithoutTouchingTheOriginal(t *testing.T) {
	s := &Scenario{Turns: []TurnDefinition{{Counterexamples: []Counterexample{{
		Reply: "{v}", Why: "not {v}",
		ToolCalls: []CounterexampleToolCall{{Name: "a", Args: map[string]interface{}{"k": "{v}"}, Result: "r{v}", Error: "e{v}"}},
	}}}}}
	got := s.ForDataRow(DataRow{Values: map[string]string{"v": "1"}}).Turns[0].Counterexamples[0]
	assert.Equal(t, Counterexample{Reply: "1", Why: "not 1", ToolCalls: []CounterexampleToolCall{
		{Name: "a", Args: map[string]interface{}{"k": "1"}, Result: "r1", Error: "e1"}}}, got)
	original := s.Turns[0].Counterexamples[0]
	assert.Equal(t, "{v}", original.Reply)
	assert.Equal(t, "{v}", original.ToolCalls[0].Args["k"])
	assert.Equal(t, "r{v}", original.ToolCalls[0].Result)
}
