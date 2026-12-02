package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	arenastore "github.com/AltairaLabs/promptarena/v2/arena/statestore"

	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

// externalStateKit is the reproduction from issue #579: an agent submits a
// draft into an externally orchestrated state, then, on the next turn, its
// mock tries to fire that state's event itself.
var externalStateKit = map[string]string{
	"config.arena.yaml": `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Arena
metadata:
  name: external-state-repro
spec:
  prompt_configs:
    - id: agent
      file: agent.prompt.yaml
  providers:
    - file: mock.provider.yaml
  scenarios:
    - file: repro.scenario.yaml
  workflow:
    version: 1
    entry: drafting
    states:
      drafting:
        prompt_task: agent
        on_event: { submitted: approval }
      approval:
        prompt_task: agent
        orchestration: external
        on_event: { approved: done }
      done:
        prompt_task: agent
        terminal: true
  defaults:
    temperature: 0
    max_tokens: 256
`,
	"agent.prompt.yaml": `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: PromptConfig
metadata:
  name: agent
spec:
  task_type: agent
  version: v1.0.0
  description: An agent that drafts a document.
  system_template: You draft a document and submit it for approval.
`,
	"mock.provider.yaml": `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Provider
metadata:
  name: mock
spec:
  id: mock
  type: mock
  model: mock-model
  additional_config: { mock_config: mock-responses.yaml }
`,
	"mock-responses.yaml": `defaultResponse: "{}"
scenarios:
  repro:
    turns:
      1: { response: "Submitted.", tool_calls: [{ name: workflow__transition, arguments: { event: submitted, context: "draft done" } }] }
      3: { response: "Approving it myself.", tool_calls: [{ name: workflow__transition, arguments: { event: approved, context: "self-approved" } }] }
`,
	"repro.scenario.yaml": `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Scenario
metadata:
  name: repro
spec:
  id: repro
  task_type: agent
  description: The agent submits, then tries to fire the external state's event itself.
  turns:
    - role: user
      content: "Draft and submit it."
    - role: user
      content: "Any news?"
`,
}

// Issue #579: at an externally orchestrated state only the host may fire the
// state's events. The run's toolset (the runtime's workflow capability)
// offers no workflow__transition there, so the agent's attempt on turn 2 is
// refused without running and the run stays in approval.
func TestExternalState_AgentCannotLeaveIt(t *testing.T) {
	dir := t.TempDir()
	for name, body := range externalStateKit {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600))
	}
	cfg, err := arenaconfig.LoadConfig(filepath.Join(dir, "config.arena.yaml"))
	require.NoError(t, err)
	eng, err := NewEngineFromConfig(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = eng.Close() })

	bus := events.NewEventBus()
	t.Cleanup(func() { bus.Close() })
	var mu sync.Mutex
	var moves []string
	bus.Subscribe(events.EventWorkflowTransitioned, func(e *events.Event) {
		d := e.Data.(*events.WorkflowTransitionedData)
		mu.Lock()
		moves = append(moves, d.FromState+"->"+d.ToState)
		mu.Unlock()
	})
	eng.SetEventBus(bus)

	plan := &RunPlan{Combinations: []RunCombination{
		{Region: "default", ScenarioID: "repro", ProviderID: "mock"},
	}}
	runIDs, err := eng.ExecuteRuns(context.Background(), plan, 1)
	require.NoError(t, err)
	require.Len(t, runIDs, 1)

	result, err := eng.GetStateStore().(*arenastore.ArenaStateStore).GetResult(context.Background(), runIDs[0])
	require.NoError(t, err)
	require.Empty(t, result.Error)

	mu.Lock()
	assert.Equal(t, []string{"drafting->approval"}, moves,
		"only the agent's own submit may move the run; approval is the host's to release")
	mu.Unlock()

	// Each assistant message is stamped with the workflow state its turn
	// started in. In drafting the turn offered the transition; in approval it
	// did not, and the agent's calls came back refused without running.
	var inApproval, refused int
	for i := range result.Messages {
		m := &result.Messages[i]
		if m.Role == "tool" && strings.Contains(m.Content, "was not run") {
			refused++
		}
		if m.Role != "assistant" {
			continue
		}
		state, _ := m.Meta["current_workflow_state"].(map[string]any)
		switch state[currentStateMetaKey] {
		case "drafting":
			assert.Contains(t, offeredNames(m), workflow.TransitionToolName, "drafting offers workflow__transition")
		case "approval":
			inApproval++
			assert.NotContains(t, offeredNames(m), workflow.TransitionToolName,
				"an external state offers no workflow__transition")
		}
	}
	assert.Positive(t, inApproval, "turn 2 runs in approval")
	assert.Positive(t, refused, "the agent's own approved call is refused without running")
}

// offeredNames returns the tool names a message's turn offered, nil when the
// message carries none.
func offeredNames(m *types.Message) []string {
	raw, ok := m.Meta[types.MetaToolsOffered]
	if !ok {
		return nil
	}
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
