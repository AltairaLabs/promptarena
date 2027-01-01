package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var _ providers.ToolSupport = (*Provider)(nil)

// fakeCLI records each call and answers from a queue of replies.
type fakeCLI struct {
	replies []fakeReply
	calls   []fakeCall
}

type fakeReply struct {
	stdout string
	stderr string
	err    error
}

type fakeCall struct {
	args   []string
	stdin  string
	system string
}

func (f *fakeCLI) run(_ context.Context, _ string, args []string, stdin string) ([]byte, []byte, error) {
	c := fakeCall{args: args, stdin: stdin}
	for i, a := range args {
		if a == "--system-prompt-file" {
			b, _ := os.ReadFile(args[i+1])
			c.system = string(b)
		}
	}
	f.calls = append(f.calls, c)
	r := f.replies[0]
	if len(f.replies) > 1 {
		f.replies = f.replies[1:]
	}
	return []byte(r.stdout), []byte(r.stderr), r.err
}

func flagValue(args []string, name string) (string, bool) {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

func result(text string) fakeReply {
	b, _ := json.Marshal(map[string]any{
		"result": text, "is_error": false, "subtype": "success", "total_cost_usd": 0.0125,
		"usage": map[string]int{"input_tokens": 100, "output_tokens": 20,
			"cache_read_input_tokens": 300, "cache_creation_input_tokens": 50},
	})
	return fakeReply{stdout: string(b)}
}

func newTestProvider(f *fakeCLI, effort string) *Provider {
	p := New("cc", "claude-haiku-5-5", effort, "claude", f.run)
	p.backoff = func(int) time.Duration { return time.Millisecond }
	return p
}

func userMsg(s string) types.Message { return types.Message{Role: "user", Content: s} }

func TestPredict_SendsPromptAndFlags(t *testing.T) {
	f := &fakeCLI{replies: []fakeReply{result("Hello there")}}
	p := newTestProvider(f, "")

	resp, err := p.Predict(context.Background(), providers.PredictionRequest{
		System: "You are terse.", Messages: []types.Message{userMsg("Hi")},
	})
	require.NoError(t, err)

	assert.Equal(t, "Hello there", resp.Content)
	assert.Equal(t, types.FinishReasonStop, resp.FinishReason)
	require.Len(t, f.calls, 1)
	c := f.calls[0]
	assert.Equal(t, "Hi", c.stdin)
	assert.Equal(t, "You are terse.", c.system)
	model, _ := flagValue(c.args, "--model")
	assert.Equal(t, "claude-haiku-5-5", model)
	tools, _ := flagValue(c.args, "--tools")
	assert.Equal(t, "", tools)
	sources, _ := flagValue(c.args, "--setting-sources")
	assert.Equal(t, "", sources)
	for _, want := range []string{"-p", "--strict-mcp-config"} {
		assert.Contains(t, c.args, want)
	}
	assert.NotContains(t, c.args, "--no-session-persistence", "the session is kept for the next call to resume")
	assert.NotContains(t, c.args, "--resume", "a first call has no session to resume")
	assert.NotContains(t, c.args, "--effort", "effort is left to the CLI when the spec sets none")
	assert.NotContains(t, c.args, "--json-schema")
	assert.NotContains(t, c.args, "--bare", "--bare skips the keychain that subscription sign-in needs")
}

func TestPredict_EffortFromSpec(t *testing.T) {
	f := &fakeCLI{replies: []fakeReply{result("ok")}}
	_, err := newTestProvider(f, "high").Predict(context.Background(),
		providers.PredictionRequest{Messages: []types.Message{userMsg("Hi")}})
	require.NoError(t, err)
	effort, ok := flagValue(f.calls[0].args, "--effort")
	assert.True(t, ok)
	assert.Equal(t, "high", effort)
}

func TestPredict_CostIsWhatTheCLIReports(t *testing.T) {
	f := &fakeCLI{replies: []fakeReply{result("ok")}}
	resp, err := newTestProvider(f, "").Predict(context.Background(),
		providers.PredictionRequest{Messages: []types.Message{userMsg("Hi")}})
	require.NoError(t, err)
	require.NotNil(t, resp.CostInfo)
	assert.Equal(t, 150, resp.CostInfo.InputTokens, "uncached input plus cache writes")
	assert.Equal(t, 20, resp.CostInfo.OutputTokens)
	assert.Equal(t, 300, resp.CostInfo.CachedTokens)
	assert.InDelta(t, 0.0125, resp.CostInfo.TotalCost, 1e-9)
	assert.Equal(t, "claude-haiku-5-5", resp.CostInfo.Model)
	assert.Nil(t, resp.Raw, "raw output is kept only when include_raw_output is set")
}

func TestPredict_SchemaGoesToJSONSchemaAndStructuredOutputIsTheContent(t *testing.T) {
	b, _ := json.Marshal(map[string]any{"result": "", "structured_output": map[string]any{"score": 0.9}})
	f := &fakeCLI{replies: []fakeReply{{stdout: string(b)}}}
	schema := `{"type":"object","properties":{"score":{"type":"number"}}}`

	resp, err := newTestProvider(f, "").Predict(context.Background(), providers.PredictionRequest{
		Messages:       []types.Message{userMsg("Judge this")},
		ResponseFormat: &providers.ResponseFormat{Type: providers.ResponseFormatJSONSchema, JSONSchema: json.RawMessage(schema)},
	})
	require.NoError(t, err)
	assert.JSONEq(t, `{"score":0.9}`, resp.Content)
	got, ok := flagValue(f.calls[0].args, "--json-schema")
	assert.True(t, ok)
	assert.Equal(t, schema, got)
}

func TestPredict_RecoversStructuredOutputWrittenAsText(t *testing.T) {
	text := `<invoke name="StructuredOutput"><parameter name="score">0.9</parameter>` +
		`<parameter name="reason">clear and correct</parameter></invoke>`
	f := &fakeCLI{replies: []fakeReply{result(text)}}
	resp, err := newTestProvider(f, "").Predict(context.Background(), providers.PredictionRequest{
		Messages:       []types.Message{userMsg("Judge this")},
		ResponseFormat: &providers.ResponseFormat{Type: providers.ResponseFormatJSONSchema, JSONSchema: json.RawMessage(`{}`)},
	})
	require.NoError(t, err)
	assert.JSONEq(t, `{"score":0.9,"reason":"clear and correct"}`, resp.Content)
}

func TestPredict_JSONObjectWithoutSchemaAsksForJSON(t *testing.T) {
	f := &fakeCLI{replies: []fakeReply{result(`{"a":1}`)}}
	_, err := newTestProvider(f, "").Predict(context.Background(), providers.PredictionRequest{
		System: "sys", Messages: []types.Message{userMsg("x")},
		ResponseFormat: &providers.ResponseFormat{Type: providers.ResponseFormatJSON},
	})
	require.NoError(t, err)
	assert.Equal(t, "sys"+jsonOnlyInstruction, f.calls[0].system)
	assert.NotContains(t, f.calls[0].args, "--json-schema")
}

var weatherTool = &providers.ToolDescriptor{
	Name: "get_weather", Description: "Weather for a city.",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}}}`),
}

func TestPredictWithTools_ReturnsTheRequestedCalls(t *testing.T) {
	reply := "```json\n" + `{"text":"Checking.","tool_calls":[{"name":"get_weather","arguments":{"city":"Paris"}},` +
		`{"name":"get_weather"}]}` + "\n```"
	f := &fakeCLI{replies: []fakeReply{result(reply)}}
	p := newTestProvider(f, "")
	tools, err := p.BuildTooling([]*providers.ToolDescriptor{weatherTool})
	require.NoError(t, err)

	resp, calls, err := p.PredictWithTools(context.Background(), providers.PredictionRequest{
		System: "Be helpful.", Messages: []types.Message{userMsg("Weather in Paris?")},
		ResponseFormat: &providers.ResponseFormat{Type: providers.ResponseFormatJSONSchema, JSONSchema: json.RawMessage(`{}`)},
	}, tools, "auto")
	require.NoError(t, err)

	assert.Equal(t, "Checking.", resp.Content)
	assert.Equal(t, types.FinishReasonToolUse, resp.FinishReason)
	require.Len(t, calls, 2)
	assert.Equal(t, "get_weather", calls[0].Name)
	assert.JSONEq(t, `{"city":"Paris"}`, string(calls[0].Args))
	assert.JSONEq(t, `{}`, string(calls[1].Args), "missing arguments become an empty object")
	assert.True(t, strings.HasPrefix(calls[0].ID, "cli_"))
	assert.NotEqual(t, calls[0].ID, calls[1].ID)
	assert.Equal(t, calls, resp.ToolCalls)

	c := f.calls[0]
	assert.True(t, strings.HasPrefix(c.system, "Be helpful.\n\n# Tools"))
	assert.Contains(t, c.system, "## get_weather\nWeather for a city.\nArguments schema: "+string(weatherTool.InputSchema))
	assert.NotContains(t, c.args, "--json-schema", "a schema on a tool turn makes the model look for real tools")
}

func TestPredictWithTools_PlainTextReplyIsATextTurn(t *testing.T) {
	f := &fakeCLI{replies: []fakeReply{result("  The weather is fine.  ")}}
	p := newTestProvider(f, "")
	tools, _ := p.BuildTooling([]*providers.ToolDescriptor{weatherTool})

	resp, calls, err := p.PredictWithTools(context.Background(),
		providers.PredictionRequest{Messages: []types.Message{userMsg("Hi")}}, tools, "")
	require.NoError(t, err)
	assert.Equal(t, "The weather is fine.", resp.Content)
	assert.Empty(t, calls)
	assert.Equal(t, types.FinishReasonStop, resp.FinishReason)
}

func TestPredictStreamWithTools_SendsOneFinalChunk(t *testing.T) {
	f := &fakeCLI{replies: []fakeReply{result(`{"text":"","tool_calls":[{"name":"get_weather","arguments":{}}]}`)}}
	p := newTestProvider(f, "")
	tools, _ := p.BuildTooling([]*providers.ToolDescriptor{weatherTool})

	ch, err := p.PredictStreamWithTools(context.Background(),
		providers.PredictionRequest{Messages: []types.Message{userMsg("Hi")}}, tools, "")
	require.NoError(t, err)
	var chunks []providers.StreamChunk
	for c := range ch {
		chunks = append(chunks, c)
	}
	require.Len(t, chunks, 1)
	require.NotNil(t, chunks[0].FinishReason)
	assert.Equal(t, types.FinishReasonToolUse, *chunks[0].FinishReason)
	require.Len(t, chunks[0].ToolCalls, 1)
	assert.Equal(t, "get_weather", chunks[0].ToolCalls[0].Name)
	assert.NotNil(t, chunks[0].CostInfo)
}

func TestPredictStream_ReturnsTheError(t *testing.T) {
	f := &fakeCLI{replies: []fakeReply{{stdout: `{"is_error":true,"subtype":"error_during_execution","result":"boom"}`}}}
	p := newTestProvider(f, "")
	p.attempts = 1
	ch, err := p.PredictStream(context.Background(), providers.PredictionRequest{Messages: []types.Message{userMsg("Hi")}})
	assert.Nil(t, ch)
	assert.ErrorContains(t, err, "error_during_execution: boom")
}

func TestToolsSection_ActiveTools(t *testing.T) {
	other := &providers.ToolDescriptor{Name: "send_email", Description: "Send mail."}
	descs := []*providers.ToolDescriptor{weatherTool, other}

	all := toolsSection(descs, nil)
	assert.Contains(t, all, "when you are finished, your whole final answer goes in it")
	assert.Contains(t, all, "## get_weather")
	assert.Contains(t, all, "## send_email\nSend mail.\nArguments schema: {}")

	some := toolsSection(descs, []string{"send_email"})
	assert.NotContains(t, some, "## get_weather")
	assert.Contains(t, some, "## send_email")

	none := toolsSection(descs, []string{})
	assert.NotContains(t, none, "## get_weather")
	assert.NotContains(t, none, "## send_email")
}

func TestTranscript_RendersHistory(t *testing.T) {
	msgs := []types.Message{
		userMsg("Weather in Paris?"),
		{Role: "assistant", Content: "Checking.", ToolCalls: []types.MessageToolCall{
			{ID: "cli_1", Name: "get_weather", Args: json.RawMessage(`{"city":"Paris"}`)},
		}},
		types.NewToolResultMessage(types.MessageToolResult{ID: "cli_1", Name: "get_weather",
			Parts: []types.ContentPart{types.NewTextPart("sunny")}}),
		types.NewToolResultMessage(types.MessageToolResult{ID: "cli_2", Name: "get_weather", Error: "timeout"}),
		{Role: "tool"},
	}
	got := transcript(msgs)
	want := "The conversation so far, oldest first. Write the assistant's next turn.\n\n" +
		"<user>\nWeather in Paris?\n</user>\n\n" +
		"<assistant>\nChecking.\n<tool_call name=\"get_weather\" id=\"cli_1\">{\"city\":\"Paris\"}</tool_call>\n</assistant>\n\n" +
		"<tool_result name=\"get_weather\" id=\"cli_1\">\nsunny\n</tool_result>\n\n" +
		"<tool_result name=\"get_weather\" id=\"cli_2\">\nERROR: timeout\n\n</tool_result>\n\n"
	assert.Equal(t, want, got)
}

func TestCall_RetriesAFailedProcess(t *testing.T) {
	f := &fakeCLI{replies: []fakeReply{
		{stdout: "not json", stderr: "overloaded", err: errors.New("exit status 1")},
		result("second time"),
	}}
	resp, err := newTestProvider(f, "").Predict(context.Background(),
		providers.PredictionRequest{Messages: []types.Message{userMsg("Hi")}})
	require.NoError(t, err)
	assert.Equal(t, "second time", resp.Content)
	assert.Len(t, f.calls, 2)
}

func TestCall_GivesUpAfterTheLastAttempt(t *testing.T) {
	f := &fakeCLI{replies: []fakeReply{{stdout: "", stderr: "crashed", err: errors.New("exit status 2")}}}
	_, err := newTestProvider(f, "").Predict(context.Background(),
		providers.PredictionRequest{Messages: []types.Message{userMsg("Hi")}})
	assert.ErrorContains(t, err, "exit status 2")
	assert.ErrorContains(t, err, "crashed")
	assert.Len(t, f.calls, defaultAttempts)
}

func TestCall_NotSignedInIsNotRetried(t *testing.T) {
	f := &fakeCLI{replies: []fakeReply{{
		stdout: `{"is_error":true,"subtype":"success","result":"Not logged in · Please run /login"}`,
		err:    errors.New("exit status 1"),
	}}}
	_, err := newTestProvider(f, "").Predict(context.Background(),
		providers.PredictionRequest{Messages: []types.Message{userMsg("Hi")}})
	assert.ErrorIs(t, err, ErrNotSignedIn)
	assert.ErrorContains(t, err, "Not logged in")
	assert.Len(t, f.calls, 1)
}

func TestCall_StopsWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &fakeCLI{replies: []fakeReply{{stderr: "busy", err: errors.New("exit status 1")}}}
	p := newTestProvider(f, "")
	p.backoff = func(int) time.Duration { cancel(); return time.Hour }

	_, err := p.Predict(ctx, providers.PredictionRequest{Messages: []types.Message{userMsg("Hi")}})
	assert.ErrorIs(t, err, context.Canceled)
	assert.Len(t, f.calls, 1)
}

func TestSubscriptionEnv_DropsAPICredentials(t *testing.T) {
	got := subscriptionEnv([]string{
		"PATH=/bin", "ANTHROPIC_API_KEY=sk-x", "ANTHROPIC_AUTH_TOKEN=t", "ANTHROPIC_BASE_URL=http://x",
		"ANTHROPIC_MODEL=keep", "HOME=/h",
	})
	assert.Equal(t, []string{"PATH=/bin", "ANTHROPIC_MODEL=keep", "HOME=/h"}, got)
}

func TestHeartbeat_BeatsUntilStopped(t *testing.T) {
	var n atomic.Int32
	stop := heartbeat(time.Millisecond, func() { n.Add(1) })
	require.Eventually(t, func() bool { return n.Load() >= 2 }, time.Second, time.Millisecond)
	stop()
	stop() // a second stop is safe
	after := n.Load()
	time.Sleep(10 * time.Millisecond)
	assert.LessOrEqual(t, n.Load(), after+1, "at most one beat already in flight after stop")
}

func TestDump_WritesEachCall(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(DumpDirEnv, dir)
	f := &fakeCLI{replies: []fakeReply{result("dumped")}}
	_, err := newTestProvider(f, "").Predict(context.Background(),
		providers.PredictionRequest{System: "SYS", Messages: []types.Message{userMsg("PROMPT")}})
	require.NoError(t, err)

	files, err := filepath.Glob(filepath.Join(dir, "call-*.txt"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	body, err := os.ReadFile(files[0])
	require.NoError(t, err)
	assert.Contains(t, string(body), "=== SYSTEM\nSYS\n")
	assert.Contains(t, string(body), "=== PROMPT\nPROMPT\n")
	assert.Contains(t, string(body), `"result":"dumped"`)
}

func TestNewFromSpec_NoClaudeOnThePath(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := NewFromSpec(providers.ProviderSpec{ID: "cc", Type: ProviderType, Model: "claude-haiku-5-5"})
	assert.ErrorContains(t, err, `"claude" is not on the PATH`)
}

// fakeClaudeOnPath puts a do-nothing claude executable alone on the PATH and
// returns its path.
func fakeClaudeOnPath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, Binary)
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	return bin
}

func TestNewFromSpec(t *testing.T) {
	bin := fakeClaudeOnPath(t)

	t.Run("builds with effort", func(t *testing.T) {
		got, err := NewFromSpec(providers.ProviderSpec{ID: "cc", Type: ProviderType, Model: "claude-opus-5-5",
			IncludeRawOutput: true, AdditionalConfig: map[string]any{"effort": "max"}})
		require.NoError(t, err)
		p := got.(*Provider)
		assert.Equal(t, "cc", p.ID())
		assert.Equal(t, "claude-opus-5-5", p.Model())
		assert.Equal(t, "max", p.effort)
		assert.Equal(t, bin, p.bin)
		assert.True(t, p.ShouldIncludeRawOutput())
	})

	t.Run("model required", func(t *testing.T) {
		_, err := NewFromSpec(providers.ProviderSpec{ID: "cc", Type: ProviderType})
		assert.ErrorContains(t, err, "model is required")
	})

	t.Run("effort must be a string", func(t *testing.T) {
		_, err := NewFromSpec(providers.ProviderSpec{ID: "cc", Type: ProviderType, Model: "m",
			AdditionalConfig: map[string]any{"effort": 3}})
		assert.ErrorContains(t, err, "additional_config.effort must be a string, got int")
	})

	t.Run("registered for the type", func(t *testing.T) {
		got, err := providers.CreateProviderFromSpec(providers.ProviderSpec{ID: "cc", Type: ProviderType, Model: "m"})
		require.NoError(t, err)
		assert.IsType(t, &Provider{}, got)
	})
}

func TestExecRunner_RunsTheCLIWithoutAPICredentials(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, Binary)
	script := "#!/bin/sh\nread line\n" +
		`printf '{"result":"key=%s dir=%s arg=%s in=%s"}' "${ANTHROPIC_API_KEY:-none}" "$(pwd)" "$1" "$line"` + "\n"
	require.NoError(t, os.WriteFile(bin, []byte(script), 0o755))
	t.Setenv("ANTHROPIC_API_KEY", "sk-should-not-leak")

	resp, err := New("cc", "m", "", bin, ExecRunner).Predict(context.Background(),
		providers.PredictionRequest{Messages: []types.Message{userMsg("hello")}})
	require.NoError(t, err)
	tmp, _ := filepath.EvalSymlinks(os.TempDir())
	assert.Contains(t, resp.Content, "key=none ")
	assert.Contains(t, resp.Content, " arg=-p ")
	assert.Contains(t, resp.Content, " in=hello")
	assert.Regexp(t, `dir=(`+regexpQuote(os.TempDir())+`|`+regexpQuote(tmp)+`)/? `, resp.Content)
}

func regexpQuote(s string) string { return strings.TrimSuffix(regexp.QuoteMeta(s), "/") }

func TestClip_ShortensLongOutput(t *testing.T) {
	long := strings.Repeat("x", errSnippet+10)
	assert.Equal(t, strings.Repeat("x", errSnippet)+"…", clip(long))
	assert.Equal(t, "short", clip("  short \n"))
}

func TestCalculateCost_HasNoPriceTable(t *testing.T) {
	c := New("cc", "m", "", "claude", nil).CalculateCost(10, 5, 2)
	assert.Equal(t, types.CostInfo{InputTokens: 10, OutputTokens: 5, CachedTokens: 2, Model: "m"}, c)
}

// Opus sometimes answers in its native tool-call markup instead of the
// envelope; every call in it runs, and a string argument stays a string.
func TestPredictWithTools_RecoversNativeToolCallMarkup(t *testing.T) {
	reply := "I'll write its instructions now.\n\n\n<function_calls>\n<invoke name=\"get_weather\">\n" +
		"<parameter name=\"city\">500</parameter>\n<parameter name=\"days\">3</parameter>\n</invoke>\n" +
		"<invoke name=\"get_weather\">\n<parameter name=\"city\">Paris</parameter>\n</invoke>\n</function_calls>"
	f := &fakeCLI{replies: []fakeReply{result(reply)}}
	p := newTestProvider(f, "")
	tool := &providers.ToolDescriptor{Name: "get_weather", Description: "Weather for a city.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"},"days":{"type":"integer"}}}`)}
	tools, err := p.BuildTooling([]*providers.ToolDescriptor{tool})
	require.NoError(t, err)

	resp, calls, err := p.PredictWithTools(context.Background(),
		providers.PredictionRequest{Messages: []types.Message{userMsg("Weather?")}}, tools, "")
	require.NoError(t, err)
	assert.Equal(t, "I'll write its instructions now.", resp.Content)
	assert.Equal(t, types.FinishReasonToolUse, resp.FinishReason)
	require.Len(t, calls, 2)
	assert.JSONEq(t, `{"city":"500","days":3}`, string(calls[0].Args))
	assert.JSONEq(t, `{"city":"Paris"}`, string(calls[1].Args))
}

func TestPredictWithTools_RecoversToolNamedElements(t *testing.T) {
	reply := "Let me look first.\n<read_file>\n<parameter name=\"path\">config.arena.yaml</parameter>\n</read_file>\n" +
		"<list_files></list_files>\nA <read_file> mention in prose is not a call."
	f := &fakeCLI{replies: []fakeReply{result(reply)}}
	p := newTestProvider(f, "")
	read := &providers.ToolDescriptor{Name: "read_file", Description: "Read a file.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)}
	list := &providers.ToolDescriptor{Name: "list_files", Description: "List files.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)}
	tools, err := p.BuildTooling([]*providers.ToolDescriptor{read, list})
	require.NoError(t, err)

	resp, calls, err := p.PredictWithTools(context.Background(),
		providers.PredictionRequest{Messages: []types.Message{userMsg("Go")}}, tools, "")
	require.NoError(t, err)
	assert.Equal(t, "Let me look first.", resp.Content)
	require.Len(t, calls, 2)
	assert.Equal(t, "read_file", calls[0].Name)
	assert.JSONEq(t, `{"path":"config.arena.yaml"}`, string(calls[0].Args))
	assert.Equal(t, "list_files", calls[1].Name)
	assert.JSONEq(t, `{}`, string(calls[1].Args))
}

func TestWithAttempts_RunsThatManyTimes(t *testing.T) {
	f := &fakeCLI{replies: []fakeReply{{stderr: "boom", err: errors.New("exit 1")}}}
	p := newTestProvider(f, "")
	WithAttempts(4)(p)
	_, err := p.Predict(context.Background(), providers.PredictionRequest{Messages: []types.Message{userMsg("Hi")}})
	require.ErrorContains(t, err, "boom")
	assert.Len(t, f.calls, 4)
}
