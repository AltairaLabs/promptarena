// Package selftest checks that a scenario's turn assertions can fail. It runs
// them over the turn's counterexamples, replies known to be wrong, and reports
// each one that no assertion catches. No agent is called.
package selftest

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	asrt "github.com/AltairaLabs/promptarena/v2/arena/assertions"
)

const (
	roleUser      = "user"
	roleAssistant = "assistant"
	roleTool      = "tool"
)

// Reads is what an assertion judges beyond the reply's text.
type Reads int

const (
	// ReadsReply is the reply's text alone.
	ReadsReply Reads = iota
	// ReadsTools is the turn's tool calls, which a counterexample may give.
	ReadsTools
	// ReadsRun is something only a run has, such as its cost or media.
	ReadsRun
)

// Checker runs assertions outside a run.
type Checker interface {
	// Reads returns what the assertion judges.
	Reads(check asrt.AssertionConfig) Reads
	// Check judges the last reply of messages.
	Check(ctx context.Context, check asrt.AssertionConfig, messages []types.Message) asrt.ConversationValidationResult
}

// Status is how a counterexample fared.
type Status string

const (
	// StatusCaught means an assertion failed it, as it should.
	StatusCaught Status = "caught"
	// StatusMissed means every assertion that judged it passed it.
	StatusMissed Status = "missed"
	// StatusUnchecked means no assertion could judge it.
	StatusUnchecked Status = "unchecked"
)

// Outcome is what a turn's assertions made of one counterexample.
type Outcome struct {
	Scenario string `json:"scenario"`
	// Turn is the turn's 1-based position in the scenario.
	Turn int `json:"turn"`
	// Name is the counterexample's why, or its position when it gives none.
	Name   string `json:"counterexample"`
	Status Status `json:"status"`
	// CaughtBy names the assertions that failed it.
	CaughtBy []string `json:"caught_by,omitempty"`
	// Reasons says, for an unchecked one, why each assertion did not judge it.
	Reasons []string `json:"reasons,omitempty"`
}

// Report is the result for every turn with counterexamples.
type Report struct {
	Outcomes []Outcome `json:"outcomes"`
	// NeverFailed names the assertions that judged at least one of their
	// turn's counterexamples and passed every one they judged.
	NeverFailed []string `json:"never_failed,omitempty"`
}

// Where names the turn an outcome is for.
func (o *Outcome) Where() string { return where(o.Scenario, o.Turn) }

func where(scenario string, turn int) string { return fmt.Sprintf("%s turn %d", scenario, turn) }

// Run checks every turn of the scenario that has counterexamples and adds the
// outcomes to the report.
func (r *Report) Run(ctx context.Context, scenario *arenaconfig.Scenario, checker Checker) {
	for i := range scenario.Turns {
		if len(scenario.Turns[i].Counterexamples) > 0 {
			r.runTurn(ctx, scenario.ID, i+1, &scenario.Turns[i], checker)
		}
	}
}

func (r *Report) runTurn(
	ctx context.Context, scenario string, number int, turn *arenaconfig.TurnDefinition, checker Checker,
) {
	// tally counts, per assertion, the counterexamples it judged and failed.
	tally := make([]struct{ judged, failed int }, len(turn.Assertions))
	for i := range turn.Counterexamples {
		c := &turn.Counterexamples[i]
		out := Outcome{Scenario: scenario, Turn: number, Name: c.Why}
		if out.Name == "" {
			out.Name = fmt.Sprintf("counterexample %d", i+1)
		}
		judged := 0
		messages := conversation(turn, c)
		for j := range turn.Assertions {
			name := assertionName(j, &turn.Assertions[j])
			passed, reason := judge(ctx, turn.Assertions[j], c, messages, checker)
			if reason != "" {
				out.Reasons = append(out.Reasons, name+": "+reason)
				continue
			}
			judged++
			tally[j].judged++
			if !passed {
				tally[j].failed++
				out.CaughtBy = append(out.CaughtBy, name)
			}
		}
		out.settle(judged, len(turn.Assertions))
		r.Outcomes = append(r.Outcomes, out)
	}
	for j := range tally {
		if tally[j].judged > 0 && tally[j].failed == 0 {
			r.NeverFailed = append(r.NeverFailed, where(scenario, number)+" "+assertionName(j, &turn.Assertions[j]))
		}
	}
}

// settle sets the status, given how many of the turn's assertions judged the
// counterexample.
func (o *Outcome) settle(judged, assertions int) {
	switch {
	case len(o.CaughtBy) > 0:
		o.Status, o.Reasons = StatusCaught, nil
	case judged > 0:
		o.Status = StatusMissed
	default:
		o.Status = StatusUnchecked
		if assertions == 0 {
			o.Reasons = []string{"the turn has no assertions"}
		}
	}
}

// judge runs one assertion on a counterexample. reason is set when it gave no
// verdict: it reads something the counterexample doesn't have, its when
// condition isn't met, or the check itself failed (a judge call, say).
func judge(
	ctx context.Context, check asrt.AssertionConfig, c *arenaconfig.Counterexample, messages []types.Message,
	checker Checker,
) (passed bool, reason string) {
	reads := checker.Reads(check)
	if check.When != nil && reads == ReadsReply {
		// Every when condition is about the turn's tool calls.
		reads = ReadsTools
	}
	switch {
	case reads == ReadsRun:
		return false, "judges something only a run has"
	case reads == ReadsTools && c.ToolCalls == nil:
		return false, "depends on tool calls, and the counterexample gives no tool_calls"
	}
	res := checker.Check(ctx, check, messages)
	if why, skipped := asrt.IsSkipped(res.Details); skipped {
		return false, "skipped: " + why
	}
	if errMsg, _ := res.Details["error"].(string); asrt.Unevaluated(res.Details) || (errMsg != "" && res.Message == "") {
		return false, "could not be checked: " + errMsg
	}
	return res.Passed, ""
}

// conversation is the turn as a run records it: the user's message, any tool
// calls with their results, and the reply.
func conversation(turn *arenaconfig.TurnDefinition, c *arenaconfig.Counterexample) []types.Message {
	var msgs []types.Message
	if text := userText(turn); text != "" {
		msgs = append(msgs, types.Message{Role: roleUser, Content: text})
	}
	if len(c.ToolCalls) > 0 {
		calls := types.Message{Role: roleAssistant}
		var results []types.Message
		for i := range c.ToolCalls {
			call := &c.ToolCalls[i]
			id := fmt.Sprintf("counterexample-call-%d", i+1)
			args, err := json.Marshal(call.Args)
			if err != nil || call.Args == nil {
				args = []byte("{}")
			}
			calls.ToolCalls = append(calls.ToolCalls, types.MessageToolCall{ID: id, Name: call.Name, Args: args})
			results = append(results, types.Message{
				Role: roleTool, Content: call.Result,
				ToolResult: &types.MessageToolResult{ID: id, Name: call.Name, Error: call.Error},
			})
		}
		msgs = append(append(msgs, calls), results...)
	}
	return append(msgs, types.Message{Role: roleAssistant, Content: c.Reply})
}

// userText is a scripted turn's text. A self-play turn has none until it runs.
func userText(turn *arenaconfig.TurnDefinition) string {
	if turn.Persona != "" {
		return ""
	}
	text := turn.Content
	for i := range turn.Parts {
		if turn.Parts[i].Type == "text" {
			text = turn.Parts[i].Text
		}
	}
	return text
}

// EvalType is the type of the check an assertion makes: its own, or that of
// the eval an "assertion" wrapper holds.
func EvalType(a *asrt.AssertionConfig) string {
	if inner, ok := a.Params["eval_type"].(string); ok && a.Type == evals.WrapperTypeAssertion {
		return inner
	}
	return a.Type
}

// assertionName names an assertion by position, type and message.
func assertionName(i int, a *asrt.AssertionConfig) string {
	name := fmt.Sprintf("assertion %d (%s)", i+1, EvalType(a))
	if a.Message != "" {
		name += fmt.Sprintf(" %q", a.Message)
	}
	return name
}
