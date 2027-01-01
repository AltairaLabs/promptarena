package arenaconfig

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
)

// RoleExternal is the role of a turn that is not a message: something that
// happens outside the conversation while a composition waits.
const RoleExternal = "external"

// Values of ExternalEvent.Expect.
const (
	EventExpectAccepted = "accepted"
	EventExpectRejected = "rejected"
)

// AuthoringSupport is what a composition may use to pass `promptarena validate`
// and packc: everything the spec has, since another runtime may run the pack.
// What `promptarena run` itself cannot do, the engine refuses.
var AuthoringSupport = composition.RuntimeSupport{Events: true, Timeouts: true, Durable: true, Gates: true, Teams: true}

// ExternalEvent is an event delivered to a composition that awaits it.
type ExternalEvent struct {
	// Name is the event's name, as the await_event step gives it.
	Name string `json:"name" yaml:"name"`
	// Payload is the event's payload, which the step's payload_schema checks.
	Payload interface{} `json:"payload,omitempty" yaml:"payload,omitempty"`
	// Step is the path of the waiting step the event is for, such as
	// approvals[web]. Needed only when several wait for the same event.
	Step string `json:"step,omitempty" yaml:"step,omitempty"`
	// ID names the delivery. Give two deliveries the same ID to test a
	// repeated one. Without it each delivery gets its own.
	ID string `json:"id,omitempty" yaml:"id,omitempty"`
	// Expect is what must become of the event: "accepted" (the default) or
	// "rejected". Anything else fails the turn.
	Expect string `json:"expect,omitempty" yaml:"expect,omitempty" jsonschema:"enum=accepted,enum=rejected"`
}

// ToolApproval approves the calls of a tool that a composition holds.
type ToolApproval struct {
	// Tool is the tool whose held calls are approved. The calls then run.
	Tool string `json:"tool" yaml:"tool"`
	// Args narrows the calls to those whose arguments have these values.
	Args map[string]interface{} `json:"args,omitempty" yaml:"args,omitempty"`
}

// ToolRejection refuses the calls of a tool that a composition holds.
type ToolRejection struct {
	// Tool is the tool whose held calls are refused. The calls do not run.
	Tool string `json:"tool" yaml:"tool"`
	// Args narrows the calls to those whose arguments have these values.
	Args map[string]interface{} `json:"args,omitempty" yaml:"args,omitempty"`
	// Reason is why, as the model of an agent step is told.
	Reason string `json:"reason,omitempty" yaml:"reason,omitempty"`
	// ExpectFailure says that the refusal must fail the composition, with an
	// error that contains this text. Only on the scenario's last turn.
	ExpectFailure string `json:"expect_failure,omitempty" yaml:"expect_failure,omitempty"`
}

// ApprovalPolicy says which tool calls a composition must have approved.
type ApprovalPolicy struct {
	// Tools are the tools whose calls are held until an external turn approves
	// or rejects them.
	Tools []string `json:"tools" yaml:"tools"`
}

// AfterDuration is how far the turn moves the scenario's clock.
func (t *TurnDefinition) AfterDuration() (time.Duration, error) {
	if t.After == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(t.After)
	if err != nil {
		return 0, fmt.Errorf("after: %w", err)
	}
	if d < 0 {
		return 0, fmt.Errorf("after: %q is negative", t.After)
	}
	return d, nil
}

// MapExternalStrings applies fn to every string of what the turn says happens,
// and of the failure it expects, on copies of its own.
func (t *TurnDefinition) MapExternalStrings(fn func(string) string) {
	args := func(in map[string]interface{}) map[string]interface{} {
		if in == nil {
			return nil
		}
		out, _ := mapTemplateValue(in, fn).(map[string]interface{})
		return out
	}
	t.ExpectFailure = fn(t.ExpectFailure)
	if t.Event != nil {
		e := *t.Event
		e.Name, e.Step, e.ID = fn(e.Name), fn(e.Step), fn(e.ID)
		e.Payload = mapTemplateValue(e.Payload, fn)
		t.Event = &e
	}
	if t.Approve != nil {
		a := *t.Approve
		a.Args = args(a.Args)
		t.Approve = &a
	}
	if t.Reject != nil {
		r := *t.Reject
		r.Args = args(r.Args)
		r.Reason, r.ExpectFailure = fn(r.Reason), fn(r.ExpectFailure)
		t.Reject = &r
	}
}

// setField is a field of a turn, and whether the turn sets it.
type setField struct {
	name string
	set  bool
}

// externalFields are the fields only an external turn has.
func (t *TurnDefinition) externalFields() []setField {
	return []setField{
		{"after", t.After != ""}, {"event", t.Event != nil},
		{"approve", t.Approve != nil}, {"reject", t.Reject != nil},
	}
}

// messageFields are the fields about a message, which an external turn has none of.
func (t *TurnDefinition) messageFields() []setField {
	return []setField{
		{"content", t.Content != ""}, {"parts", len(t.Parts) > 0},
		{"persona", t.Persona != ""}, {"turns", t.Turns != 0}, {"max_turns", t.MaxTurns != 0},
		{"objective", t.Objective != nil}, {"transforms", len(t.Transforms) > 0},
		{"audio_transforms", len(t.AudioTransforms) > 0}, {"counterexamples", len(t.Counterexamples) > 0},
	}
}

// validateExternalTurns checks the scenario's external turns, as far as they
// can be checked without the config.
func (s *Scenario) validateExternalTurns() error {
	for i := range s.Turns {
		turn := &s.Turns[i]
		if turn.Role != RoleExternal {
			for _, f := range turn.externalFields() {
				if f.set {
					return fmt.Errorf("turns[%d].%s: only on an external turn (role: external)", i, f.name)
				}
			}
			continue
		}
		if s.Duplex != nil {
			return fmt.Errorf("turns[%d]: external turns are not supported in duplex scenarios", i)
		}
		if err := s.validateExternalTurn(turn, i); err != nil {
			return err
		}
	}
	return nil
}

func (s *Scenario) validateExternalTurn(turn *TurnDefinition, i int) error {
	if i == 0 {
		return errors.New("turns[0]: an external turn needs a turn before it that the composition waits in")
	}
	for _, f := range turn.messageFields() {
		if f.set {
			return fmt.Errorf("turns[%d].%s: not on an external turn, which sends no message", i, f.name)
		}
	}
	var happens int
	for _, f := range turn.externalFields() {
		if f.set && f.name != "after" {
			happens++
		}
	}
	switch {
	case happens > 1:
		return fmt.Errorf("turns[%d]: set only one of event, approve and reject", i)
	case happens == 0 && turn.After == "":
		return fmt.Errorf("turns[%d]: an external turn needs after, event, approve or reject", i)
	}
	if _, err := turn.AfterDuration(); err != nil {
		return fmt.Errorf("turns[%d].%w", i, err)
	}
	switch {
	case turn.Event != nil:
		return turn.Event.validate(i)
	case turn.Approve != nil:
		return s.validateHeldTool(fmt.Sprintf("turns[%d].approve", i), turn.Approve.Tool)
	case turn.Reject != nil:
		return s.validateRejection(turn, i)
	}
	return nil
}

func (e *ExternalEvent) validate(i int) error {
	if e.Name == "" {
		return fmt.Errorf("turns[%d].event.name is required", i)
	}
	if !slices.Contains([]string{"", EventExpectAccepted, EventExpectRejected}, e.Expect) {
		return fmt.Errorf("turns[%d].event.expect: %q (want accepted or rejected)", i, e.Expect)
	}
	return nil
}

func (s *Scenario) validateRejection(turn *TurnDefinition, i int) error {
	where := fmt.Sprintf("turns[%d].reject", i)
	if err := s.validateHeldTool(where, turn.Reject.Tool); err != nil {
		return err
	}
	switch {
	case turn.Reject.ExpectFailure == "":
		return nil
	case i != len(s.Turns)-1:
		return fmt.Errorf("%s.expect_failure: only on the last turn, because the composition has failed", where)
	case len(turn.Assertions) > 0:
		return fmt.Errorf("%s.expect_failure: the turn's assertions would not run, because a failed turn is not judged; "+
			"use conversation_assertions", where)
	}
	return nil
}

// validateHeldTool checks that an answer is for a tool whose calls are held.
func (s *Scenario) validateHeldTool(where, tool string) error {
	if tool == "" {
		return fmt.Errorf("%s.tool is required", where)
	}
	if s.Approvals == nil || !slices.Contains(s.Approvals.Tools, tool) {
		return fmt.Errorf("%s.tool: %q is not in approvals.tools, so its calls are not held", where, tool)
	}
	return nil
}

// validateExternalUse checks what the scenario says about a waiting
// composition against the config.
func (v *ConfigValidator) validateExternalUse(id string, scenario *Scenario) {
	report := func(format string, args ...interface{}) {
		v.errors = append(v.errors, fmt.Errorf("scenario "+id+": "+format, args...))
	}
	external := slices.ContainsFunc(scenario.Turns, func(t TurnDefinition) bool { return t.Role == RoleExternal })
	if len(v.config.RunCompositions()) == 0 {
		if external {
			report("external turns need a composition, and this config has none")
		}
		if scenario.Approvals != nil {
			report("approvals needs a composition, and this config has none")
		}
		if scenario.EndsWaiting {
			report("ends_waiting needs a composition, and this config has none")
		}
	}
	if scenario.Approvals == nil {
		return
	}
	for _, s := range v.config.MCPServers {
		if s.Source != "" {
			return // its tools have bare names known only at run time
		}
	}
	defined := v.getDefinedToolNames()
	for _, tool := range scenario.Approvals.Tools {
		if !defined[tool] && !strings.HasPrefix(tool, "mcp__") {
			report("approvals.tools: unknown tool %q", tool)
		}
	}
}

// validateExpectFailure checks the turn that says it must fail.
func (s *Scenario) validateExpectFailure() error {
	for i := range s.Turns {
		turn := &s.Turns[i]
		if turn.ExpectFailure == "" {
			continue
		}
		var problem string
		switch {
		case turn.Role != "user" && turn.Role != RoleExternal:
			problem = "only on a user or external turn"
		case s.Duplex != nil:
			problem = "not supported in duplex scenarios"
		case turn.Reject != nil && turn.Reject.ExpectFailure != "":
			problem = "reject.expect_failure says it already"
		case s.EndsWaiting:
			problem = "not with ends_waiting, because a turn that failed does not wait"
		case i != len(s.Turns)-1:
			problem = "only on the last turn, because the turn has failed"
		case len(turn.Assertions) > 0:
			problem = "the turn's assertions would not run, because a failed turn is not judged; use conversation_assertions"
		default:
			continue
		}
		return fmt.Errorf("turns[%d].expect_failure: %s", i, problem)
	}
	return nil
}
