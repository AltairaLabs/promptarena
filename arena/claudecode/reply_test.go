package claudecode

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// The model copies the form its earlier calls have in the history it was sent.
func TestParseToolReply_HistoryMarkup(t *testing.T) {
	type call struct{ name, args string }
	callSeq.Add(10) // past the ids copied below
	for name, tc := range map[string]struct {
		reply string
		text  string
		calls []call
	}{
		"alone": {
			`<tool_call name="save" id="cli_1">{"a": 1}</tool_call>`, "", []call{{"save", `{"a":1}`}}},
		"no id": {
			`<tool_call name="save">{"a": 1}</tool_call>`, "", []call{{"save", `{"a":1}`}}},
		"after prose, in a turn of its own": {
			"<assistant>\nTrying again.\n<tool_call name=\"save\" id=\"cli_1\">{\"a\": 1}</tool_call>\n</assistant>",
			"Trying again.", []call{{"save", `{"a":1}`}}},
		"two calls": {
			`<tool_call name="save" id="cli_1">{"a": 1}</tool_call>` + "\n" +
				`<tool_call name="load" id="cli_2">{}</tool_call>`, "", []call{{"save", `{"a":1}`}, {"load", `{}`}}},
		"no arguments": {
			`<tool_call name="save" id="cli_1"></tool_call><tool_call name="save" id="cli_2">null</tool_call>`,
			"", []call{{"save", `{}`}, {"save", `{}`}}},
		"markup inside an argument": {
			`<tool_call name="save" id="cli_1">{"a": "</tool_call>"}</tool_call>`,
			"", []call{{"save", `{"a":"</tool_call>"}`}}},
		"after an empty envelope": {
			`{"text": "", "tool_calls": []}` + "\n" + `<tool_call name="save" id="cli_1">{"a": 1}</tool_call>`,
			"", []call{{"save", `{"a":1}`}}},
		"after an envelope with text": {
			`{"text": "Trying again.", "tool_calls": []}` + "\n" + `<tool_call name="save" id="cli_1">{}</tool_call>`,
			"Trying again.", []call{{"save", `{}`}}},
		// What follows a result the model made up rests on that result.
		"a result it made up": {
			`<tool_call name="save" id="cli_1">{"a": 1}</tool_call>` + "\n<tool_result name=\"save\" id=\"cli_1\">\nok\n" +
				"</tool_result>\n" + `<tool_call name="load" id="cli_2">{}</tool_call>`, "", []call{{"save", `{"a":1}`}}},
		"arguments that are not an object": {
			`<tool_call name="save" id="cli_1">...</tool_call>`, `<tool_call name="save" id="cli_1">...</tool_call>`, nil},
		"cut short": {
			`<tool_call name="save" id="cli_1">{"a": 1`, `<tool_call name="save" id="cli_1">{"a": 1`, nil},
		"quoted inside an envelope": {
			`{"text": "I wrote <tool_call name=\"save\" id=\"cli_1\">{}</tool_call>", "tool_calls": []}`,
			`I wrote <tool_call name="save" id="cli_1">{}</tool_call>`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			text, calls := parseToolReply(tc.reply, []*providers.ToolDescriptor{{Name: "save"}, {Name: "load"}})
			assert.Equal(t, tc.text, text)
			require.Len(t, calls, len(tc.calls))
			ids := map[string]bool{"cli_1": true, "cli_2": true}
			for i, want := range tc.calls {
				assert.Equal(t, want.name, calls[i].Name)
				assert.JSONEq(t, want.args, string(calls[i].Args))
				assert.False(t, ids[calls[i].ID], "the copied id %s names an earlier call", calls[i].ID)
				ids[calls[i].ID] = true
			}
		})
	}
}

// A call rendered into the history reads back as the same call.
func TestParseToolReply_ReadsWhatTranscriptWrites(t *testing.T) {
	args := json.RawMessage(`{"q":"a <b> \"c\"","n":[1,2]}`)
	written := transcriptBody([]types.Message{{Role: roleAssistant, Content: "Looking.",
		ToolCalls: []types.MessageToolCall{{ID: "x", Name: "save", Args: args}}}})

	text, calls := parseToolReply(written, nil)

	assert.Equal(t, "Looking.", text)
	require.Len(t, calls, 1)
	assert.Equal(t, "save", calls[0].Name)
	assert.JSONEq(t, string(args), string(calls[0].Args))
}

func TestParseToolReply_AnswerAfterAnEmptyEnvelope(t *testing.T) {
	const empty = `{"text": "", "tool_calls": []}`
	for name, tc := range map[string]struct{ reply, text string }{
		"an object":            {empty + "\n\n" + `{"status": "success"}`, `{"status": "success"}`},
		"prose":                {empty + "\n\nAll done.", "All done."},
		"another envelope":     {empty + "\n" + `{"text": "All done.", "tool_calls": []}`, "All done."},
		"envelope in a fence":  {"```json\n" + empty + "\n```\n\n" + `{"status": "success"}`, `{"status": "success"}`},
		"answer in a fence":    {empty + "\n\n```json\n{\"a\": 1}\n```", "```json\n{\"a\": 1}\n```"},
		"only text, and empty": {`{"text": ""}` + "\n" + `{"status": "success"}`, `{"status": "success"}`},
		"nothing after it":     {empty, ""},
		"nothing, in a fence":  {"```json\n" + empty + "\n```", ""},
		"a plain object":       {`{"status": "success"}`, `{"status": "success"}`},
		"an envelope that says something": {
			`{"text": "Hi", "tool_calls": []}` + "\n" + `{"a": 1}`, `{"text": "Hi", "tool_calls": []}` + "\n" + `{"a": 1}`},
	} {
		t.Run(name, func(t *testing.T) {
			text, calls := parseToolReply(tc.reply, []*providers.ToolDescriptor{{Name: "save"}})
			assert.Equal(t, tc.text, text)
			assert.Empty(t, calls)
		})
	}
	t.Run("an envelope with calls", func(t *testing.T) {
		text, calls := parseToolReply(empty+`{"text": "Saving", "tool_calls": [{"name": "save"}]}`, nil)
		assert.Equal(t, "Saving", text)
		require.Len(t, calls, 1)
		assert.Equal(t, "save", calls[0].Name)
	})
}
