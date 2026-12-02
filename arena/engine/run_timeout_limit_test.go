package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/statestore"

	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

const runTimeoutKitArena = `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Arena
metadata:
  name: slow
spec:
  prompt_configs:
    - id: slow
      file: prompts/slow.yaml
  providers:
    - file: providers/slow.provider.yaml
  scenarios:
    - file: scenarios/slow.scenario.yaml
  defaults:
    run_timeout: %s
`

const runTimeoutProviderYAML = `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Provider
metadata:
  name: slow-http
spec:
  id: slow-http
  type: openai
  model: gpt-4o-mini
  base_url: %s
`

const runTimeoutScenarioYAML = `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Scenario
metadata:
  name: slow
spec:
  id: slow
  task_type: slow
%s  turns:
    - role: user
      content: "Hello"
`

// runSlowProviderKit runs a one-turn scenario against an HTTP provider that
// never answers, with the given run_timeout, and returns the stored result and
// how long the run took.
func runSlowProviderKit(t *testing.T, runTimeout string, streaming bool) (*statestore.RunResult, time.Duration) {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", "sk-test")
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // runs before srv.Close

	dir := t.TempDir()
	files := map[string]string{
		"config.arena.yaml":            fmt.Sprintf(runTimeoutKitArena, runTimeout),
		"prompts/slow.yaml":            fmt.Sprintf(cyclePromptYAML, "slow"),
		"providers/slow.provider.yaml": fmt.Sprintf(runTimeoutProviderYAML, srv.URL),
		"scenarios/slow.scenario.yaml": fmt.Sprintf(runTimeoutScenarioYAML, streamingLine(streaming)),
	}
	for name, body := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}

	eng, err := NewEngineFromConfigFile(filepath.Join(dir, "config.arena.yaml"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = eng.Close() })

	plan := &RunPlan{Combinations: []RunCombination{
		{Region: "default", ScenarioID: "slow", ProviderID: "slow-http"},
	}}
	start := time.Now()
	runIDs, err := eng.ExecuteRuns(context.Background(), plan, 1)
	elapsed := time.Since(start)
	require.NoError(t, err)
	require.Len(t, runIDs, 1)

	store, ok := eng.GetStateStore().(*statestore.ArenaStateStore)
	require.True(t, ok)
	result, err := store.GetResult(context.Background(), runIDs[0])
	require.NoError(t, err)
	return result, elapsed
}

func streamingLine(streaming bool) string {
	if streaming {
		return "  streaming: true\n"
	}
	return ""
}

// run_timeout is handed to the pipeline as its ExecutionTimeout, so a run that
// a slow provider holds past it is reported by the runtime as stopped at
// max_execution_time, not as a plain deadline. A streaming run must not be
// skipped as a transient provider error either.
func TestRunTimeoutReportsMaxExecutionTime(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		t.Run(fmt.Sprintf("streaming=%v", streaming), func(t *testing.T) {
			result, elapsed := runSlowProviderKit(t, "1s", streaming)

			assert.False(t, result.Skipped, "a run timeout is a result, not a skip")
			assert.Equal(t, StopReasonBudgetExhausted, result.StopReason)
			assert.Equal(t, limits.LimitMaxExecutionTime, result.StopLimit)
			assert.Contains(t, result.Error, "run timed out after 1s")
			assert.GreaterOrEqual(t, elapsed, time.Second, "the run must last its whole run_timeout")
			assert.Less(t, elapsed, 5*time.Second)
		})
	}
}

func TestHandleTurnExecutionError_BudgetErrorWrappedAsTransientIsNotSkipped(t *testing.T) {
	ce := &DefaultConversationExecutor{}
	req := ConversationRequest{Scenario: &arenaconfig.Scenario{}}
	err := &providers.ProviderTransportError{Provider: "openai", Cause: stage.ErrExecutionTimeout}
	// Older PromptKit releases classed this transport error as transient; a
	// budget stop must never be skipped whichever way IsTransient answers.

	result := ce.handleTurnExecutionError(context.Background(), &req, err, 0, arenaconfig.TurnDefinition{Role: "user"})

	assert.False(t, result.Skipped)
	assert.True(t, result.Failed)
	assert.Equal(t, StopReasonBudgetExhausted, result.StopReason)
	assert.Equal(t, limits.LimitMaxExecutionTime, result.StopLimit)
}

func TestStampTimeoutError_RuntimeStopWithLiveContext(t *testing.T) {
	e := &Engine{}
	conv := &ConversationResult{
		Messages: []types.Message{{Role: "user", Content: "hi"}}, Failed: true, Error: "pipeline execution timeout",
		StopReason: StopReasonBudgetExhausted, StopLimit: limits.LimitMaxExecutionTime,
	}
	bail, _ := e.stampTimeoutError(context.Background(), conv, 3*time.Second)
	assert.False(t, bail)
	assert.Equal(t, "run timed out after 3s: pipeline execution timeout", conv.Error)

	plain := &ConversationResult{Messages: []types.Message{{Role: "user"}}, Error: "boom"}
	bail, _ = e.stampTimeoutError(context.Background(), plain, 3*time.Second)
	assert.False(t, bail)
	assert.Equal(t, "boom", plain.Error, "a live context without a runtime stop is left alone")

	noMsgs := &ConversationResult{Error: "pipeline execution timeout", StopLimit: limits.LimitMaxExecutionTime}
	bail, msg := e.stampTimeoutError(context.Background(), noMsgs, 3*time.Second)
	assert.True(t, bail)
	assert.Equal(t, "run timed out after 3s: pipeline execution timeout", msg)
}
