package arenaconfig

import (
	"fmt"
	"slices"
	"strings"
)

// Counterexample is a reply that is wrong in a known way: a changed value, a
// missing line, a refund that should have been refused.
type Counterexample struct {
	// Reply is the wrong reply.
	Reply string `json:"reply,omitempty" yaml:"reply,omitempty"`
	// Why says what is wrong with it, e.g. "total off by one".
	Why string `json:"why,omitempty" yaml:"why,omitempty"`
	// ToolCalls are the tool calls the agent made before the reply. Without
	// them, assertions about tool calls are not checked against this
	// counterexample, since they would fail any reply. An empty list says the
	// agent called none.
	ToolCalls []CounterexampleToolCall `json:"tool_calls,omitempty" yaml:"tool_calls,omitempty"`
}

// CounterexampleToolCall is one tool call a counterexample makes.
type CounterexampleToolCall struct {
	// Name is the tool's name, as the agent calls it.
	Name string `json:"name" yaml:"name"`
	// Args are the arguments of the call.
	Args map[string]interface{} `json:"args,omitempty" yaml:"args,omitempty"`
	// Result is the text the tool returned.
	Result string `json:"result,omitempty" yaml:"result,omitempty"`
	// Error is set instead of result when the call failed.
	Error string `json:"error,omitempty" yaml:"error,omitempty"`
}

// validateCounterexamples checks the turn at turnIndex's counterexamples.
func validateCounterexamples(turn *TurnDefinition, turnIndex int) error {
	for i := range turn.Counterexamples {
		c := &turn.Counterexamples[i]
		where := fmt.Sprintf("turns[%d].counterexamples[%d]", turnIndex, i)
		if strings.TrimSpace(c.Reply) == "" && c.ToolCalls == nil {
			return fmt.Errorf("%s needs a reply or tool_calls", where)
		}
		for j := range c.ToolCalls {
			switch call := &c.ToolCalls[j]; {
			case strings.TrimSpace(call.Name) == "":
				return fmt.Errorf("%s.tool_calls[%d].name is required", where, j)
			case call.Result != "" && call.Error != "":
				return fmt.Errorf("%s.tool_calls[%d]: set result or error, not both", where, j)
			}
		}
	}
	return nil
}

// cloneCounterexamples copies in, keeping an empty list of tool calls apart
// from none given.
func cloneCounterexamples(in []Counterexample) []Counterexample {
	out := slices.Clone(in)
	for i := range out {
		out[i].ToolCalls = slices.Clone(in[i].ToolCalls)
	}
	return out
}

// walkCounterexampleTemplates applies fn to every string of a counterexample
// that takes dataset row values.
func walkCounterexampleTemplates(list []Counterexample, fn func(string) string) {
	for i := range list {
		c := &list[i]
		c.Reply, c.Why = fn(c.Reply), fn(c.Why)
		for j := range c.ToolCalls {
			call := &c.ToolCalls[j]
			call.Result, call.Error = fn(call.Result), fn(call.Error)
			if call.Args != nil {
				call.Args, _ = mapTemplateValue(call.Args, fn).(map[string]interface{})
			}
		}
	}
}
