// Package compositionteam provides the evals that read what a composition's
// team steps did (RFC 0022): composition_team_posts, composition_team_members,
// composition_team_proposals and composition_tool_calls. Each counts what its
// params describe. It has no arena dependencies, so any package can use it.
package compositionteam

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition/team"
	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
)

// The eval types.
const (
	PostsType     = "composition_team_posts"
	MembersType   = "composition_team_members"
	ProposalsType = "composition_team_proposals"
	ToolCallsType = "composition_tool_calls"
)

// Reads reports whether an eval type is one of this package's.
func Reads(evalType string) bool {
	switch evalType {
	case PostsType, MembersType, ProposalsType, ToolCallsType:
		return true
	}
	return false
}

// Params.
const (
	paramStep      = "step"
	paramAuthor    = "author"
	paramType      = "type"
	paramStatus    = "status"
	paramCitesTool = "cites_tool"
	paramContains  = "contains"
	paramMember    = "member"
	paramRole      = "role"
	paramAddedBy   = "added_by"
	paramEnded     = "ended"
	paramPresent   = "present"
	paramWithdrawn = "withdrawn"
	paramGate      = "gate"
	paramTool      = "tool"
	paramMin       = "min"
	paramMax       = "max"
)

// teamsKey is the eval metadata PromptKit's composition recorder gives the
// records of teams under, by step ID.
const teamsKey = "composition_teams"

// DeclaredStepsKey is the eval metadata with the IDs of the steps that the
// compositions of the run declare, as a []string. A check of another step is
// refused. Without it, none is.
const DeclaredStepsKey = "composition_declared_steps"

// values are what a param can be, for those that take a fixed set.
var values = map[string][]string{
	paramType:   {string(team.Fact), string(team.Finding), string(team.Task), string(team.Question), string(team.Notice)},
	paramStatus: {string(team.TaskOpen), string(team.TaskClaimed), string(team.TaskDone), string(team.TaskDropped)},
	paramEnded:  {string(team.MemberRetired), string(team.MemberLost)},
	paramGate: {
		string(team.GatePassed), string(team.GateFailed), string(team.GateHeld),
		string(team.GateError), string(team.GateDenied),
	},
}

// flags are the params that take true or false.
var flags = []string{paramPresent, paramWithdrawn}

// item is one thing that an eval counts: what each param sees of it. A param
// can see several values, and matches one of them.
type item map[string][]string

// counter is an eval that counts the items its params describe.
type counter struct {
	name string // the eval type
	noun string // what it counts, in the singular
	by   []string
	// unless is what a param asks for when it is not given.
	unless map[string]string
	items  func(evalCtx *evals.EvalContext, step string) ([]item, error)
}

// Type returns the eval type.
func (c *counter) Type() string { return c.name }

// ParamNames lists the params the eval takes.
func (c *counter) ParamNames() []string {
	return slices.Concat([]string{paramStep}, c.by, []string{paramMin, paramMax})
}

// ValidateParams refuses params that no run could be checked against.
func (c *counter) ValidateParams(params map[string]any) error {
	if _, _, _, err := c.read(params); err != nil {
		return err
	}
	_, _, err := bounds(params)
	return err
}

// Eval scores 1 when as many items match every param given as min and max
// allow: at least one, when neither is given.
func (c *counter) Eval(
	_ context.Context, evalCtx *evals.EvalContext, params map[string]any,
) (*evals.EvalResult, error) {
	step, want, words, err := c.read(params)
	if err != nil {
		return &evals.EvalResult{Type: c.name, Error: c.name + ": " + err.Error()}, nil
	}
	least, most, err := bounds(params)
	if err != nil {
		return &evals.EvalResult{Type: c.name, Error: c.name + ": " + err.Error()}, nil
	}
	declared, _ := evalCtx.Metadata[DeclaredStepsKey].([]string)
	if err = CheckStep(declared, step); err != nil {
		return c.scored(false, err.Error()), nil
	}
	items, err := c.items(evalCtx, step)
	if err != nil {
		return c.scored(false, err.Error()), nil
	}
	count := 0
	for _, it := range items {
		if it.matches(want) {
			count++
		}
	}
	found := fmt.Sprintf("step %q has %d %s", step, count, c.noun)
	if count != 1 {
		found += "s"
	}
	if len(words) > 0 {
		found += " with " + strings.Join(words, ", ")
	}
	switch {
	case count < least:
		return c.scored(false, fmt.Sprintf("%s, want at least %d", found, least)), nil
	case count > most:
		return c.scored(false, fmt.Sprintf("%s, want at most %d", found, most)), nil
	}
	return c.scored(true, found), nil
}

// CheckStep returns an error when step is none of the declared steps, so that a
// check that something did not happen cannot pass on a typo. An item of a foreach
// is a step by its foreach: builds[api] is declared as builds. Without declared
// steps there is nothing to check against.
func CheckStep(declared []string, step string) error {
	id, _, _ := strings.Cut(step, "[")
	if len(declared) == 0 || slices.Contains(declared, id) {
		return nil
	}
	return fmt.Errorf("no composition has a step %q (it has %s)", step, strings.Join(declared, ", "))
}

// read returns the step, and what the other params but min and max ask for, also in words.
func (c *counter) read(params map[string]any) (step string, want map[string]string, words []string, err error) {
	want = maps.Clone(c.unless)
	if want == nil {
		want = map[string]string{}
	}
	for _, name := range append([]string{paramStep}, c.by...) {
		given, ok := params[name]
		if !ok {
			continue
		}
		if slices.Contains(flags, name) {
			flag, isFlag := given.(bool)
			if !isFlag {
				return "", nil, nil, fmt.Errorf("%s must be true or false", name)
			}
			want[name] = strconv.FormatBool(flag)
			words = append(words, name+" "+want[name])
			continue
		}
		text, ok := given.(string)
		if !ok {
			return "", nil, nil, fmt.Errorf("%s must be a string", name)
		}
		if known := values[name]; known != nil && !slices.Contains(known, text) {
			return "", nil, nil, fmt.Errorf("%s must be one of %s", name, strings.Join(known, ", "))
		}
		if name == paramStep {
			step = text
			continue
		}
		want[name] = text
		words = append(words, fmt.Sprintf("%s %q", name, text))
	}
	if step == "" {
		return "", nil, nil, fmt.Errorf("%s is required", paramStep)
	}
	return step, want, words, nil
}

func (c *counter) scored(matched bool, explanation string) *evals.EvalResult {
	score := 0.0
	if matched {
		score = 1
	}
	return &evals.EvalResult{Type: c.name, Score: &score, MetricValue: &score, Explanation: explanation}
}

func (it item) matches(want map[string]string) bool {
	for name, text := range want {
		same := func(got string) bool { return got == text }
		if name == paramContains {
			same = func(got string) bool { return strings.Contains(got, text) }
		}
		if !slices.ContainsFunc(it[name], same) {
			return false
		}
	}
	return true
}

// bounds reads min and max. With only max, none is enough.
func bounds(params map[string]any) (least, most int, err error) {
	least, most = 1, math.MaxInt
	if _, given := params[paramMax]; given {
		least = 0
	}
	for name, into := range map[string]*int{paramMin: &least, paramMax: &most} {
		given, ok := params[name]
		if !ok {
			continue
		}
		n, ok := whole(given)
		if !ok {
			return 0, 0, fmt.Errorf("%s must be a whole number, 0 or more", name)
		}
		*into = n
	}
	if least > most {
		return 0, 0, fmt.Errorf("%s (%d) is more than %s (%d), so nothing can pass", paramMin, least, paramMax, most)
	}
	return least, most, nil
}

// whole reads a count as YAML and JSON give it.
func whole(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, n >= 0
	case float64:
		return int(n), n >= 0 && n == math.Trunc(n)
	}
	return 0, false
}

// teamOf is the record of the team that ran as step. It is an error when none
// did, so that a check that something did not happen cannot pass on a typo.
func teamOf(evalCtx *evals.EvalContext, step string) (*stage.TeamRecord, error) {
	teams, _ := evalCtx.Metadata[teamsKey].(map[string]stage.TeamRecord)
	record, ok := teams[step]
	if !ok {
		return nil, fmt.Errorf("no team ran in step %q", step)
	}
	return &record, nil
}

// posts are those on the team's board, the withdrawn ones included.
func posts(evalCtx *evals.EvalContext, step string) ([]item, error) {
	record, err := teamOf(evalCtx, step)
	if err != nil {
		return nil, err
	}
	toolOf := map[string]string{} // by the ID the board gave the call
	for i := range evalCtx.ToolCalls {
		if by := evalCtx.ToolCalls[i].MadeBy; by != nil && by.Step == step && by.Call != "" {
			toolOf[by.Call] = evalCtx.ToolCalls[i].ToolName
		}
	}
	var items []item
	for i := range record.Posts {
		p := &record.Posts[i]
		var cited []string
		for _, cite := range p.Cites {
			if tool := toolOf[cite.ID]; tool != "" && cite.Kind == team.CiteCall {
				cited = append(cited, tool)
			}
		}
		items = append(items, item{
			paramAuthor: {p.Author}, paramType: {string(p.Type)}, paramStatus: {string(p.Status)},
			paramCitesTool: cited, paramContains: {p.Body}, paramWithdrawn: {strconv.FormatBool(p.Withdrawn)},
		})
	}
	return items, nil
}

func members(evalCtx *evals.EvalContext, step string) ([]item, error) {
	record, err := teamOf(evalCtx, step)
	if err != nil {
		return nil, err
	}
	var items []item
	for _, m := range record.Members {
		items = append(items, item{
			paramRole: {m.Role}, paramAddedBy: {m.AddedBy}, paramEnded: {string(m.Ended)},
			paramPresent: {strconv.FormatBool(m.Ended == "")},
		})
	}
	return items, nil
}

func proposals(evalCtx *evals.EvalContext, step string) ([]item, error) {
	record, err := teamOf(evalCtx, step)
	if err != nil {
		return nil, err
	}
	var items []item
	for i := range record.Proposals {
		p := &record.Proposals[i]
		items = append(items, item{
			paramMember: {p.Member}, paramGate: {string(p.Gate)},
			paramContains: {string(p.Output), string(p.GateOutput), p.Reason},
		})
	}
	return items, nil
}

func toolCalls(evalCtx *evals.EvalContext, step string) ([]item, error) {
	var items []item
	for i := range evalCtx.ToolCalls {
		if by := evalCtx.ToolCalls[i].MadeBy; by != nil && by.Step == step {
			items = append(items, item{
				paramMember: {by.Member}, paramRole: {by.Role}, paramTool: {evalCtx.ToolCalls[i].ToolName},
			})
		}
	}
	return items, nil
}

func init() { //nolint:gochecknoinits // handler self-registration, as PromptKit's handlers do
	evals.RegisterDefault(&counter{
		name: PostsType, noun: "post", items: posts,
		by:     []string{paramAuthor, paramType, paramStatus, paramCitesTool, paramContains, paramWithdrawn},
		unless: map[string]string{paramWithdrawn: strconv.FormatBool(false)},
	})
	evals.RegisterDefault(&counter{
		name: MembersType, noun: "member", items: members,
		by: []string{paramRole, paramAddedBy, paramEnded, paramPresent},
	})
	evals.RegisterDefault(&counter{
		name: ProposalsType, noun: "proposal", items: proposals,
		by: []string{paramMember, paramGate, paramContains},
	})
	evals.RegisterDefault(&counter{
		name: ToolCallsType, noun: "tool call", items: toolCalls,
		by: []string{paramMember, paramRole, paramTool},
	})
}
