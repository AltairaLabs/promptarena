package claudecode_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/claudecode"

	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// These tests use the package as a wrapper in another module does (#645).

// A wrapper gets the CLI's result object from Call and reads the reply itself.
func TestCall_ReturnsTheCLIsResult(t *testing.T) {
	var gotArgs []string
	var gotStdin string
	run := func(_ context.Context, _ string, args []string, stdin string) ([]byte, []byte, error) {
		gotArgs, gotStdin = args, stdin
		return []byte(`{"result":"plain","structured_output":{"verdict":"pass"},"total_cost_usd":0.5,` +
			`"session_id":"s1","usage":{"input_tokens":3,"output_tokens":2}}`), nil, nil
	}
	p := claudecode.New("cc", "claude-haiku-5-5", "low", "claude", run)

	out, err := p.Call(t.Context(), "Judge it.", "The reply.", `{"type":"object"}`)
	require.NoError(t, err)
	assert.Equal(t, "plain", out.Result)
	assert.JSONEq(t, `{"verdict":"pass"}`, out.Text())
	assert.Equal(t, "s1", out.SessionID)
	assert.Contains(t, string(out.Raw), `"total_cost_usd":0.5`)
	assert.InDelta(t, 0.5, out.Cost("m").TotalCost, 1e-9)
	assert.Equal(t, "The reply.", gotStdin)
	assert.Contains(t, gotArgs, `{"type":"object"}`)
	assert.NotContains(t, gotArgs, "--resume", "each Call is its own session")
}

// Close removes the transcripts of sessions that Call started, too.
func TestCall_ItsSessionIsRemovedOnClose(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".claude", "projects", "tmp")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	file := filepath.Join(dir, "s1.jsonl")
	require.NoError(t, os.WriteFile(file, []byte("{}"), 0o600))

	p := claudecode.New("cc", "m", "", "claude",
		func(context.Context, string, []string, string) ([]byte, []byte, error) {
			return []byte(`{"result":"ok","session_id":"s1"}`), nil, nil
		})
	_, err := p.Call(t.Context(), "s", "p", "")
	require.NoError(t, err)
	require.NoError(t, p.Close())
	assert.NoFileExists(t, file)
}

// WithAttempts sets how often a failed process is run; fewer than one is one.
func TestWithAttempts(t *testing.T) {
	for attempts, want := range map[int]int{1: 1, 0: 1, -2: 1} {
		calls := 0
		p := claudecode.NewWithOptions("cc", "m", "", "claude",
			func(context.Context, string, []string, string) ([]byte, []byte, error) {
				calls++
				return nil, []byte("boom"), errors.New("exit 1")
			}, claudecode.WithAttempts(attempts))
		_, err := p.Call(t.Context(), "s", "p", "")
		require.ErrorContains(t, err, "boom")
		assert.Equal(t, want, calls, "WithAttempts(%d)", attempts)
	}
}

// Without a runner the provider starts bin itself, and nothing looks for the
// CLI until the first call.
func TestNew_DefaultRunnerStartsTheBinary(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "claude")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\necho '{\"result\":\"from the cli\"}'\n"), 0o755))

	out, err := claudecode.New("cc", "m", "", bin, nil).Call(t.Context(), "s", "p", "")
	require.NoError(t, err)
	assert.Equal(t, "from the cli", out.Text())

	missing := claudecode.NewWithOptions("cc", "m", "", filepath.Join(t.TempDir(), "none"), nil, claudecode.WithAttempts(1))
	_, err = missing.Call(t.Context(), "s", "p", "")
	assert.ErrorContains(t, err, "no such file")
}

// On a tool turn, a JSON answer that is not the tool envelope is the model's
// text. Before, it came back empty.
func TestPredictWithTools_JSONAnswerThatIsNotTheEnvelopeIsText(t *testing.T) {
	for reply, want := range map[string]string{
		`{\"total\": 12}`:                        `{"total": 12}`,
		`{\"text\": \"hi\", \"tool_calls\": []}`: "hi",
		`{\"tool_calls\": []}`:                   "",
	} {
		p := claudecode.New("cc", "m", "", "claude",
			func(context.Context, string, []string, string) ([]byte, []byte, error) {
				return []byte(`{"result":"` + reply + `"}`), nil, nil
			})
		tooling, err := p.BuildTooling([]*providers.ToolDescriptor{{Name: "lookup"}})
		require.NoError(t, err)
		resp, calls, err := p.PredictWithTools(t.Context(), providers.PredictionRequest{
			Messages: []types.Message{{Role: "user", Content: "total?"}},
		}, tooling, "")
		require.NoError(t, err)
		assert.Empty(t, calls)
		assert.Equal(t, want, resp.Content)
	}
}
