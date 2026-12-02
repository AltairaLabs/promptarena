package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"

	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
	runtimestore "github.com/AltairaLabs/PromptKit/runtime/v2/statestore"
)

// cycleKitArena is a two-state workflow whose states hand off to each other on
// the same event, so one mock response drives the cycle from either state. The
// workflow block is filled in per test.
const cycleKitArena = `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Arena
metadata:
  name: cycle
spec:
  prompt_configs:
    - id: ping
      file: prompts/ping.yaml
    - id: pong
      file: prompts/pong.yaml
  providers:
    - file: providers/mock.provider.yaml
  scenarios:
    - file: scenarios/cycle.scenario.yaml
  workflow:
    version: 1
    entry: ping
%s    states:
      ping:
        prompt_task: ping
        on_event:
          Next: pong
      pong:
        prompt_task: pong
        on_event:
          Next: ping
`

const cyclePromptYAML = `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: PromptConfig
metadata:
  name: %[1]s
spec:
  task_type: %[1]s
  version: v1.0.0
  system_template: "You are %[1]s."
`

const cycleProviderYAML = `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Provider
metadata:
  name: mock-cycle
spec:
  id: mock-cycle
  type: mock
  model: mock-model
  additional_config:
    mock_config: mock-responses.yaml
`

const cycleScenarioYAML = `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Scenario
metadata:
  name: cycle
spec:
  id: cycle
  task_type: ping
%s  turns:
    - role: user
      content: "Go round."
`

// cycleMockYAML scripts n responses that each ask for the Next event.
func cycleMockYAML(n int) string {
	var b strings.Builder
	b.WriteString("scenarios:\n  cycle:\n    turns:\n")
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "      %d:\n        response: \"round %d\"\n        tool_calls:\n"+
			"          - name: workflow__transition\n            arguments:\n"+
			"              event: Next\n              context: \"round %d\"\n", i, i, i)
	}
	b.WriteString("      " + fmt.Sprint(n+1) + ": \"done\"\n")
	return b.String()
}

// runCycleKit runs the two-state cycle kit with the given scenario limits block
// (YAML under spec, may be empty) and workflow engine block (YAML under
// workflow, may be empty) and returns the stored result.
func runCycleKit(t *testing.T, scenarioExtra, workflowEngine string) *statestore.RunResult {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"config.arena.yaml":             fmt.Sprintf(cycleKitArena, workflowEngine),
		"prompts/ping.yaml":             fmt.Sprintf(cyclePromptYAML, "ping"),
		"prompts/pong.yaml":             fmt.Sprintf(cyclePromptYAML, "pong"),
		"providers/mock.provider.yaml":  cycleProviderYAML,
		"mock-responses.yaml":           cycleMockYAML(150),
		"scenarios/cycle.scenario.yaml": fmt.Sprintf(cycleScenarioYAML, scenarioExtra),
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
		{Region: "default", ScenarioID: "cycle", ProviderID: "mock-cycle"},
	}}
	runIDs, err := eng.ExecuteRuns(context.Background(), plan, 1)
	require.NoError(t, err)
	require.Len(t, runIDs, 1)

	store, ok := eng.GetStateStore().(*statestore.ArenaStateStore)
	require.True(t, ok)
	result, err := store.GetResult(context.Background(), runIDs[0])
	require.NoError(t, err)
	return result
}

// A scenario's workflow_max_visits bounds the cycle: the run stops at the
// fourth visit and says which limit it hit.
func TestScenarioWorkflowMaxVisits(t *testing.T) {
	result := runCycleKit(t, "  limits:\n    workflow_max_visits: 4\n", "")

	assert.Equal(t, StopReasonBudgetExhausted, result.StopReason)
	assert.Equal(t, limits.LimitMaxTotalVisits, result.StopLimit)
	assert.Contains(t, result.Error, "max_total_visits 4 reached limit 4")
}

// With no scenario limits the runtime's default of 100 visits still ends the
// cycle. max_rounds is raised so the tool loop does not stop it first.
func TestDefaultWorkflowVisitsBoundCycle(t *testing.T) {
	result := runCycleKit(t, "  limits:\n    max_rounds: 500\n", "")

	assert.Equal(t, StopReasonBudgetExhausted, result.StopReason)
	assert.Equal(t, limits.LimitMaxTotalVisits, result.StopLimit)
	assert.Contains(t, result.Error, "max_total_visits 100 reached limit 100")
}

// A pack's engine.budget is ignored unless the scenario sets use_pack_limits,
// and narrows the run when it does.
func TestPackEngineBudgetNeedsUsePackLimits(t *testing.T) {
	const budget = "    engine:\n      budget:\n        max_total_visits: 3\n"

	ignored := runCycleKit(t, "  limits:\n    workflow_max_visits: 6\n", budget)
	assert.Equal(t, limits.LimitMaxTotalVisits, ignored.StopLimit)
	assert.Contains(t, ignored.Error, "max_total_visits 6 reached limit 6")

	narrowed := runCycleKit(t, "  limits:\n    workflow_max_visits: 6\n    use_pack_limits: true\n", budget)
	assert.Equal(t, limits.LimitMaxTotalVisits, narrowed.StopLimit)
	assert.Contains(t, narrowed.Error, "max_total_visits 3 reached limit 3")
}

// workflow_max_tool_calls stops the run at the call that reaches it.
func TestScenarioWorkflowMaxToolCalls(t *testing.T) {
	result := runCycleKit(t, "  limits:\n    workflow_max_tool_calls: 3\n", "")

	assert.Equal(t, StopReasonBudgetExhausted, result.StopReason)
	assert.Equal(t, limits.LimitMaxToolCalls, result.StopLimit)
	assert.Contains(t, result.Error, "max_tool_calls 3 reached limit 3")
}

// A streaming turn without guardrails counts its workflow tool calls too, so
// workflow_max_tool_calls stops it as it stops a non-streaming turn.
func TestScenarioWorkflowMaxToolCalls_Streaming(t *testing.T) {
	result := runCycleKit(t, "  streaming: true\n  limits:\n    workflow_max_tool_calls: 3\n", "")

	assert.Equal(t, StopReasonBudgetExhausted, result.StopReason)
	assert.Equal(t, limits.LimitMaxToolCalls, result.StopLimit)
	assert.Contains(t, result.Error, "max_tool_calls 3 reached limit 3")
}

// A streaming turn that keeps calling tools stops at limits.max_rounds and the
// stored result says so.
func TestScenarioMaxRounds_Streaming(t *testing.T) {
	result := runCycleKit(t, "  streaming: true\n  limits:\n    max_rounds: 3\n", "")

	assert.Equal(t, StopReasonBudgetExhausted, result.StopReason)
	assert.Equal(t, limits.LimitMaxRounds, result.StopLimit)
	assert.Contains(t, result.Error, "max rounds (3) exceeded")
}

// pendingBudgetRun registers a run whose first transition exhausts its visit
// budget, queues that transition, and reads the workflow metadata the way the
// assertion stage does, which commits it and logs the failure.
func pendingBudgetRun(t *testing.T, runID string) *workflowTransitionExecutor {
	t.Helper()
	exec := newWorkflowTransitionExecutor(testWorkflowSpec())
	exec.RegisterRun(runID, &arenaconfig.Scenario{
		ID: runID, TaskType: "intake", Limits: &arenaconfig.RunLimits{WorkflowMaxVisits: 1},
	})
	args, err := json.Marshal(map[string]string{"event": "Escalate"})
	require.NoError(t, err)
	_, err = exec.Execute(withRunID(context.Background(), runID), nil, args)
	require.NoError(t, err)
	provider := &workflowRunMetadataProvider{exec: exec, scenarioID: runID}
	assert.Equal(t, "intake", provider.WorkflowMetadata()["workflow_current_state"])
	return exec
}

// A budget error from the metadata read must survive to the post-turn commit,
// which would otherwise find nothing pending.
func TestCommitPendingTransition_RemembersBudgetErrorFromMetadataRead(t *testing.T) {
	exec := pendingBudgetRun(t, "r1")

	err := exec.CommitPendingTransition("r1", nil)
	require.Error(t, err)
	assert.True(t, errors.Is(err, limits.ErrBudgetExhausted))
	assert.Equal(t, limits.LimitMaxTotalVisits, limits.ExhaustedLimit(err))
}

// A turn whose pending transition exhausts the budget in the post-turn commit
// ends the run, streaming or not, and reports the limit.
func TestPostTurnBudgetExhaustionEndsRun(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		t.Run(fmt.Sprintf("streaming=%v", streaming), func(t *testing.T) {
			ctx := context.Background()
			exec := pendingBudgetRun(t, "conv")
			store := statestore.NewArenaStateStore()
			require.NoError(t, store.Save(ctx, &runtimestore.ConversationState{ID: "conv"}))
			req := ConversationRequest{
				Provider: &MockProvider{id: "mock"},
				Scenario: &arenaconfig.Scenario{
					ID:        "sc",
					Streaming: streaming,
					Turns: []arenaconfig.TurnDefinition{
						{Role: "user", Content: "one"},
						{Role: "user", Content: "two"},
					},
				},
				Config:           &arenaconfig.Config{},
				ConversationID:   "conv",
				RunID:            "conv",
				StateStoreConfig: &StateStoreConfig{Store: store},
				PostTurnHook:     func() error { return exec.CommitPendingTransition("conv", nil) },
			}
			ce := &DefaultConversationExecutor{scriptedExecutor: &stampingTurnExecutor{}}

			res := ce.ExecuteConversation(ctx, req)

			assert.True(t, res.Failed)
			assert.Equal(t, StopReasonBudgetExhausted, res.StopReason)
			assert.Equal(t, limits.LimitMaxTotalVisits, res.StopLimit)
			assert.Len(t, res.Messages, 2, "the run ends after the first turn")
		})
	}
}
