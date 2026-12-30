package claudecode

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// toolsSection describes the tools the model may call, and the reply format
// that calls them. active follows PredictionRequest.ActiveTools: nil offers
// every tool, an empty list offers none.
//
// The CLI gets no StructuredOutput tool on a tool turn: with any tool defined,
// the model tries to call the described operations as real tools, finds none
// and gives up.
func toolsSection(descs []*providers.ToolDescriptor, active []string) string {
	allowed := make(map[string]bool, len(active))
	for _, n := range active {
		allowed[n] = true
	}
	var b strings.Builder
	b.WriteString("\n\n# Tools\n\nYou have no tools of your own in this session. Instead you request the " +
		"operations below by writing them in your reply, and the system runs them and shows you the results in " +
		"the next turn inside <tool_result> tags. Your whole reply must be one JSON object and nothing else: " +
		`{"text": what you say to the person (may be empty), "tool_calls": [{"name": an operation name, ` +
		`"arguments": {...}}]}. List every operation you want run now in tool_calls; leave it empty only when ` +
		"you are finished or need the person's answer.\n")
	for _, d := range descs {
		if active != nil && !allowed[d.Name] {
			continue
		}
		schema := string(d.InputSchema)
		if schema == "" {
			schema = "{}"
		}
		fmt.Fprintf(&b, "\n## %s\n%s\nArguments schema: %s\n", d.Name, d.Description, schema)
	}
	return b.String()
}

// transcript renders the conversation as the prompt of one `claude -p` call.
// A lone user message goes as is; a longer history is rendered as tagged turns.
func transcript(msgs []types.Message) string {
	if len(msgs) == 1 && msgs[0].Role == "user" && len(msgs[0].ToolCalls) == 0 {
		return msgs[0].GetContent()
	}
	return "The conversation so far, oldest first. Write the assistant's next turn.\n\n" + transcriptBody(msgs)
}

// transcriptBody renders messages as tagged turns.
func transcriptBody(msgs []types.Message) string {
	var b strings.Builder
	for i := range msgs {
		m := &msgs[i]
		if m.Role == "tool" {
			writeToolResult(&b, m.ToolResult)
			continue
		}
		fmt.Fprintf(&b, "<%s>\n%s\n", m.Role, m.GetContent())
		for _, c := range m.ToolCalls {
			fmt.Fprintf(&b, "<tool_call name=%q id=%q>%s</tool_call>\n", c.Name, c.ID, string(c.Args))
		}
		fmt.Fprintf(&b, "</%s>\n\n", m.Role)
	}
	return b.String()
}

func writeToolResult(b *strings.Builder, r *types.MessageToolResult) {
	if r == nil {
		return
	}
	res := r.GetTextContent()
	if r.Error != "" {
		res = "ERROR: " + r.Error + "\n" + res
	}
	fmt.Fprintf(b, "<tool_result name=%q id=%q>\n%s\n</tool_result>\n\n", r.Name, r.ID, res)
}

// toolReply is the envelope the model writes when tools are offered.
type toolReply struct {
	Text      *string `json:"text"`
	ToolCalls *[]struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"tool_calls"`
}

// jsonNull is how a JSON null reads as raw text.
const jsonNull = "null"

var callSeq atomic.Int64

// parseToolReply reads the tool envelope out of the model's reply. A reply
// that is not the envelope, a JSON object with neither of its keys included,
// is the model talking: it comes back as text with no calls, as the API returns a text turn.
//
// The model sometimes slips into its native tool-call markup instead
// (<invoke name="x"><parameter name="y">...</parameter></invoke>), most often
// after a long tool result. Those calls are recovered, so the turn runs them
// instead of ending as text the person was never meant to see.
func parseToolReply(result string, descs []*providers.ToolDescriptor) (string, []types.MessageToolCall) {
	if text, calls := parseInvokes(result, descs); len(calls) > 0 {
		return text, calls
	}
	var r toolReply
	if !decodeJSONObject(result, &r) || (r.Text == nil && r.ToolCalls == nil) {
		return strings.TrimSpace(result), nil
	}
	var text string
	if r.Text != nil {
		text = *r.Text
	}
	if r.ToolCalls == nil {
		return text, nil
	}
	calls := make([]types.MessageToolCall, 0, len(*r.ToolCalls))
	for _, c := range *r.ToolCalls {
		if c.Name == "" {
			continue
		}
		args := c.Arguments
		if len(args) == 0 || string(args) == jsonNull {
			args = json.RawMessage("{}")
		}
		calls = append(calls, types.MessageToolCall{
			ID: fmt.Sprintf("cli_%d", callSeq.Add(1)), Name: c.Name, Args: args,
		})
	}
	return text, calls
}

// decodeJSONObject decodes the JSON object in s into v. It accepts the object
// alone, inside a ``` fence, or with prose around it, and reports whether one
// decoded.
func decodeJSONObject(s string, v any) bool {
	start, end := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if start < 0 || end < start {
		return false
	}
	return json.Unmarshal([]byte(s[start:end+1]), v) == nil
}

// Output is the part of `claude -p --output-format json` the provider reads.
type Output struct {
	Result     string          `json:"result"`
	Structured json.RawMessage `json:"structured_output"`
	IsError    bool            `json:"is_error"`
	Subtype    string          `json:"subtype"`
	CostUSD    float64         `json:"total_cost_usd"`
	SessionID  string          `json:"session_id"`
	Usage      struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
		CacheRead    int `json:"cache_read_input_tokens"`
		CacheWrite   int `json:"cache_creation_input_tokens"`
	} `json:"usage"`
	// Raw is the CLI's whole JSON result.
	Raw []byte `json:"-"`
}

var reInvokeParam = regexp.MustCompile(`(?s)<parameter name="([^"]+)">(.*?)</parameter>`)

// Text is the reply's content: the structured output when there is one, else
// the result text. The model sometimes writes its structured answer as a
// StructuredOutput call in text instead of making it; those parameters are
// recovered into a JSON object.
func (o *Output) Text() string {
	if len(o.Structured) > 0 && string(o.Structured) != jsonNull {
		return string(o.Structured)
	}
	if !strings.Contains(o.Result, "<invoke") {
		return o.Result
	}
	fields := reInvokeParam.FindAllStringSubmatch(o.Result, -1)
	if len(fields) == 0 {
		return o.Result
	}
	m := make(map[string]any, len(fields))
	for _, f := range fields {
		raw := strings.TrimSpace(f[2])
		var v any
		if json.Unmarshal([]byte(raw), &v) != nil {
			v = raw
		}
		m[f[1]] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		return o.Result
	}
	return string(b)
}

// Cost is the call's usage and the dollar figure Claude Code reports for it.
// That figure is at list price; on a subscription it is notional.
func (o *Output) Cost(model string) types.CostInfo {
	return types.CostInfo{
		InputTokens:  o.Usage.InputTokens + o.Usage.CacheWrite,
		OutputTokens: o.Usage.OutputTokens,
		CachedTokens: o.Usage.CacheRead,
		TotalCost:    o.CostUSD,
		Model:        model,
		ProviderName: ProviderType,
	}
}

var reInvoke = regexp.MustCompile(`(?s)<invoke name="([^"]+)">(.*?)</invoke>`)

// parseInvokes reads tool calls the model wrote in its native markup: either
// <invoke name="x">...</invoke>, or the tool's own name as the element
// (<x><parameter name="y">...</parameter></x>). The text is what came before
// the first call, without the <function_calls> wrapper. A parameter is decoded
// as JSON unless the tool's schema says it is a string, so "500" stays a
// string where one is wanted and a list stays a list.
func parseInvokes(result string, descs []*providers.ToolDescriptor) (string, []types.MessageToolCall) {
	blocks := invokeBlocks(result, descs)
	if len(blocks) == 0 {
		return "", nil
	}
	calls := make([]types.MessageToolCall, 0, len(blocks))
	for _, b := range blocks {
		props := stringProps(descs, b.name)
		args := map[string]any{}
		for _, f := range reInvokeParam.FindAllStringSubmatch(b.body, -1) {
			raw := f[2]
			var v any
			if props[f[1]] || json.Unmarshal([]byte(strings.TrimSpace(raw)), &v) != nil {
				v = raw
			}
			args[f[1]] = v
		}
		encoded, err := json.Marshal(args)
		if err != nil {
			continue
		}
		calls = append(calls, types.MessageToolCall{
			ID: fmt.Sprintf("cli_%d", callSeq.Add(1)), Name: b.name, Args: encoded,
		})
	}
	text := result[:blocks[0].start]
	text = strings.ReplaceAll(text, "<function_calls>", "")
	return strings.TrimSpace(text), calls
}

type invokeBlock struct {
	name, body string
	start      int
}

// invokeBlocks finds the calls in either markup, in the order written. A
// tool-named element counts only when it carries parameters or is empty, so
// prose that merely mentions a tag is left alone.
func invokeBlocks(result string, descs []*providers.ToolDescriptor) []invokeBlock {
	var out []invokeBlock
	for _, m := range reInvoke.FindAllStringSubmatchIndex(result, -1) {
		out = append(out, invokeBlock{name: result[m[2]:m[3]], body: result[m[4]:m[5]], start: m[0]})
	}
	if len(out) > 0 {
		return out
	}
	for _, d := range descs {
		if d == nil || d.Name == "" || !strings.Contains(result, "<"+d.Name+">") {
			continue
		}
		re := regexp.MustCompile(`(?s)<` + regexp.QuoteMeta(d.Name) + `>(.*?)</` + regexp.QuoteMeta(d.Name) + `>`)
		for _, m := range re.FindAllStringSubmatchIndex(result, -1) {
			body := result[m[2]:m[3]]
			if strings.TrimSpace(body) != "" && !strings.Contains(body, "<parameter name=") {
				continue
			}
			out = append(out, invokeBlock{name: d.Name, body: body, start: m[0]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].start < out[j].start })
	return out
}

// stringProps are the tool's arguments its schema types as strings.
func stringProps(descs []*providers.ToolDescriptor, name string) map[string]bool {
	out := map[string]bool{}
	for _, d := range descs {
		if d == nil || d.Name != name {
			continue
		}
		var schema struct {
			Properties map[string]struct {
				Type any `json:"type"`
			} `json:"properties"`
		}
		if json.Unmarshal(d.InputSchema, &schema) != nil {
			return out
		}
		for k, p := range schema.Properties {
			out[k] = p.Type == "string"
		}
	}
	return out
}
