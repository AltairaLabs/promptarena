package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// session answers like `claude -p --output-format json`, naming its session.
func session(text, id string) fakeReply { return sessionCosting(text, id, 0) }

// sessionCosting is session with the running total_cost_usd the CLI reports.
func sessionCosting(text, id string, total float64) fakeReply {
	b, _ := json.Marshal(map[string]any{"result": text, "is_error": false, "subtype": "success",
		"session_id": id, "total_cost_usd": total})
	return fakeReply{stdout: string(b)}
}

func toolResult(id, content string) types.Message {
	return types.Message{Role: "tool", ToolResult: &types.MessageToolResult{ID: id, Name: "get_weather",
		Parts: []types.ContentPart{types.NewTextPart(content)}}}
}

// turn runs one tool turn of the conversation msgs and returns the assistant
// message the engine would append.
func turn(t *testing.T, p *Provider, msgs []types.Message) types.Message {
	t.Helper()
	tools, err := p.BuildTooling([]*providers.ToolDescriptor{weatherTool})
	require.NoError(t, err)
	resp, calls, err := p.PredictWithTools(context.Background(),
		providers.PredictionRequest{System: "Be helpful.", Messages: msgs}, tools, "auto")
	require.NoError(t, err)
	return types.Message{Role: "assistant", Content: resp.Content, ToolCalls: calls}
}

const callWeather = `{"text":"Checking.","tool_calls":[{"name":"get_weather","arguments":{"city":"Paris"}}]}`

// The second call of a conversation resumes the first call's session and
// sends only what was added since, so the history is read from the cache.
func TestSessions_TheNextCallResumesWithOnlyTheNewMessages(t *testing.T) {
	f := &fakeCLI{replies: []fakeReply{session(callWeather, "s1"), session(`{"text":"Sunny."}`, "s2")}}
	p := newTestProvider(f, "")
	msgs := []types.Message{userMsg("Weather in Paris?")}
	reply := turn(t, p, msgs)
	msgs = append(msgs, reply, toolResult(reply.ToolCalls[0].ID, "18C, sunny"))
	turn(t, p, msgs)

	require.Len(t, f.calls, 2)
	id, ok := flagValue(f.calls[1].args, "--resume")
	require.True(t, ok)
	assert.Equal(t, "s1", id)
	assert.Contains(t, f.calls[1].stdin, "18C, sunny")
	assert.NotContains(t, f.calls[1].stdin, "Weather in Paris?", "the history is in the session, not the prompt")
}

// A history the engine changed (here a guardrail replaced the reply) is not
// the one the session holds: the call starts afresh with the whole history.
func TestSessions_AChangedReplyStartsAFreshSession(t *testing.T) {
	f := &fakeCLI{replies: []fakeReply{session(callWeather, "s1"), session(`{"text":"Sunny."}`, "s2")}}
	p := newTestProvider(f, "")
	msgs := []types.Message{userMsg("Weather in Paris?")}
	reply := turn(t, p, msgs)
	reply.Content = "Sorry, I can't help with that."
	msgs = append(msgs, reply, toolResult(reply.ToolCalls[0].ID, "18C, sunny"))
	turn(t, p, msgs)

	assert.NotContains(t, f.calls[1].args, "--resume")
	assert.Contains(t, f.calls[1].stdin, "Weather in Paris?")
}

// Two calls that share a history (parallel trials) never resume the same
// session: the first takes it, the second sends the whole history.
func TestSessions_ASessionIsResumedOnce(t *testing.T) {
	f := &fakeCLI{replies: []fakeReply{session(callWeather, "s1"), session(`{"text":"a"}`, "s2"),
		session(`{"text":"b"}`, "s3")}}
	p := newTestProvider(f, "")
	msgs := []types.Message{userMsg("Weather in Paris?")}
	reply := turn(t, p, msgs)
	msgs = append(msgs, reply, toolResult(reply.ToolCalls[0].ID, "18C, sunny"))
	turn(t, p, msgs)
	turn(t, p, msgs)

	_, first := flagValue(f.calls[1].args, "--resume")
	_, second := flagValue(f.calls[2].args, "--resume")
	assert.True(t, first)
	assert.False(t, second)
}

// A resume that fails (the session file is gone) falls back to the whole
// history, so a lost session costs cache, never the turn.
func TestSessions_AFailedResumeSendsTheWholeHistory(t *testing.T) {
	gone := fakeReply{stdout: `{"is_error":true,"subtype":"error_during_execution","result":"No conversation found"}`,
		err: errors.New("exit status 1")}
	f := &fakeCLI{replies: []fakeReply{session(callWeather, "s1"), gone, gone, gone, session(`{"text":"Sunny."}`, "s2")}}
	p := newTestProvider(f, "")
	msgs := []types.Message{userMsg("Weather in Paris?")}
	reply := turn(t, p, msgs)
	msgs = append(msgs, reply, toolResult(reply.ToolCalls[0].ID, "18C, sunny"))
	turn(t, p, msgs)

	last := f.calls[len(f.calls)-1]
	assert.NotContains(t, last.args, "--resume")
	assert.Contains(t, last.stdin, "Weather in Paris?")
}

// Close deletes the session files the provider's calls left, and no others.
func TestSessions_CloseRemovesTheSessionFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".claude", "projects", "-tmp")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	for _, id := range []string{"s1", "other"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte("{}"), 0o600))
	}
	f := &fakeCLI{replies: []fakeReply{session(callWeather, "s1")}}
	p := newTestProvider(f, "")
	turn(t, p, []types.Message{userMsg("Weather in Paris?")})

	require.NoError(t, p.Close())
	assert.NoFileExists(t, filepath.Join(dir, "s1.jsonl"))
	assert.FileExists(t, filepath.Join(dir, "other.jsonl"))
}

// A resumed call reports the session's running cost; the call's own cost is
// that less what the session had already cost, so a run's sum is not the
// sum of running totals.
func TestSessions_AResumedCallCostsOnlyItsOwnShare(t *testing.T) {
	f := &fakeCLI{replies: []fakeReply{sessionCosting(callWeather, "s1", 0.25),
		sessionCosting(`{"text":"Sunny."}`, "s2", 0.40)}}
	p := newTestProvider(f, "")
	tools, err := p.BuildTooling([]*providers.ToolDescriptor{weatherTool})
	require.NoError(t, err)
	msgs := []types.Message{userMsg("Weather in Paris?")}
	first, calls, err := p.PredictWithTools(context.Background(),
		providers.PredictionRequest{System: "Be helpful.", Messages: msgs}, tools, "auto")
	require.NoError(t, err)
	msgs = append(msgs, types.Message{Role: "assistant", Content: first.Content, ToolCalls: calls},
		toolResult(calls[0].ID, "18C, sunny"))
	second, _, err := p.PredictWithTools(context.Background(),
		providers.PredictionRequest{System: "Be helpful.", Messages: msgs}, tools, "auto")
	require.NoError(t, err)

	assert.InDelta(t, 0.25, first.CostInfo.TotalCost, 1e-9)
	assert.InDelta(t, 0.15, second.CostInfo.TotalCost, 1e-9)
}
