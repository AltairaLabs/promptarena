package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	arenastore "github.com/AltairaLabs/promptarena/v2/arena/statestore"
)

// statePromptProviderKit is a two-state workflow. intake runs on the run's
// provider and submits on turn 1; reply's prompt is the one a test sends to
// the drafter provider. Each mock answers with its own name, so a message
// says which provider wrote it.
var statePromptProviderKit = map[string]string{
	"config.arena.yaml": `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Arena
metadata:
  name: state-prompt-provider
spec:
  prompt_configs:
    - id: support
      file: support.prompt.yaml
    - id: refund_reply
      file: refund_reply.prompt.yaml
  providers:
    - file: assistant.provider.yaml
    - file: drafter.provider.yaml
      group: aux
  scenarios:
    - file: s.scenario.yaml
  workflow:
    version: 1
    entry: intake
    states:
      intake:
        prompt_task: support
        on_event: { submitted: reply }
      reply:
        prompt_task: refund_reply
  defaults:
    temperature: 0
    max_tokens: 64
`,
	"support.prompt.yaml": `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: PromptConfig
metadata:
  name: support
spec:
  task_type: support
  version: v1.0.0
  description: Takes the request.
  system_template: You take refund requests.
`,
	"refund_reply.prompt.yaml": `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: PromptConfig
metadata:
  name: refund_reply
spec:
  task_type: refund_reply
  version: v1.0.0
  description: Confirms the refund.
  system_template: You confirm refunds.
`,
	"assistant.provider.yaml": `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Provider
metadata:
  name: assistant
spec:
  id: assistant
  type: mock
  model: mock-model
  additional_config: { mock_config: assistant-responses.yaml }
`,
	"drafter.provider.yaml": `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Provider
metadata:
  name: drafter
spec:
  id: drafter
  type: mock
  model: mock-model
  additional_config: { mock_config: drafter-responses.yaml }
`,
	"assistant-responses.yaml": `defaultResponse: "written by assistant"
scenarios:
  s:
    turns:
      1: { response: "Submitting.", tool_calls: [{ name: workflow__transition, arguments: { event: submitted, context: "refund" } }] }
`,
	"drafter-responses.yaml": `defaultResponse: "written by drafter"
`,
	"s.scenario.yaml": `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Scenario
metadata:
  name: s
spec:
  id: s
  task_type: support
  description: Asks for a refund, then thanks.
  turns:
    - role: user
      content: "I want a refund."
    - role: user
      content: "Thanks."
`,
}

// loadStatePromptProviderKit writes the kit, with edit applied to each file,
// and loads it.
func loadStatePromptProviderKit(t *testing.T, edit func(name, body string) string) *arenaconfig.Config {
	t.Helper()
	t.Setenv("PROMPTKIT_SCHEMA_SOURCE", "local")
	dir := t.TempDir()
	for name, body := range statePromptProviderKit {
		if edit != nil {
			body = edit(name, body)
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600))
	}
	cfg, err := arenaconfig.LoadConfig(filepath.Join(dir, "config.arena.yaml"))
	require.NoError(t, err)
	return cfg
}

// authorsByState runs the kit with promptProviders set on the config, from Go
// (nil leaves what the loader read), and returns the text of each assistant message keyed by the workflow state
// it was written in ("" outside a workflow).
func authorsByState(
	t *testing.T, promptProviders map[string]string, edit func(name, body string) string,
) map[string][]string {
	t.Helper()
	cfg := loadStatePromptProviderKit(t, edit)
	if promptProviders != nil {
		cfg.LoadedPromptProviders = promptProviders
	}

	eng, err := NewEngineFromConfig(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = eng.Close() })

	plan := &RunPlan{Combinations: []RunCombination{{Region: "default", ScenarioID: "s", ProviderID: "assistant"}}}
	runIDs, err := eng.ExecuteRuns(context.Background(), plan, 1)
	require.NoError(t, err)
	require.Len(t, runIDs, 1)
	result, err := eng.GetStateStore().(*arenastore.ArenaStateStore).GetResult(context.Background(), runIDs[0])
	require.NoError(t, err)
	require.Empty(t, result.Error)

	out := map[string][]string{}
	for i := range result.Messages {
		m := &result.Messages[i]
		if m.Role != "assistant" || m.Content == "" {
			continue
		}
		state, _ := m.Meta["current_workflow_state"].(map[string]any)
		name, _ := state[currentStateMetaKey].(string)
		out[name] = append(out[name], m.Content)
	}
	return out
}

// RFC 0017: a workflow state runs on its prompt's provider. reply's prompt
// names drafter, so everything reply says comes from drafter: the round after
// the mid-turn handoff on turn 1, and all of turn 2, which starts in reply.
// intake's prompt names none, so intake stays on the run's provider.
func TestWorkflowState_RunsOnItsPromptsProvider(t *testing.T) {
	got := authorsByState(t, map[string]string{"refund_reply": "drafter"}, nil)

	require.NotEmpty(t, got["intake"])
	for _, text := range got["intake"] {
		assert.NotEqual(t, "written by drafter", text, "intake's prompt names no provider")
	}
	require.Len(t, got["reply"], 2, "the handoff round on turn 1 and turn 2")
	for _, text := range got["reply"] {
		assert.Equal(t, "written by drafter", text)
	}
}

// Without a prompt provider every state runs on the run's provider. This is
// the control: it shows the test above fails when routing does nothing.
func TestWorkflowState_WithoutPromptProviderRunsOnTheRunsProvider(t *testing.T) {
	got := authorsByState(t, nil, nil)

	require.Len(t, got["reply"], 2)
	for _, text := range got["reply"] {
		assert.Equal(t, "written by assistant", text)
	}
}

// A prompt naming a key this config binds nothing to fails the engine before
// any run starts, as a composition step's does.
func TestPromptProvider_UnboundKeyFailsBeforeTheRun(t *testing.T) {
	cfg := loadStatePromptProviderKit(t, nil)
	cfg.LoadedPromptProviders = map[string]string{"refund_reply": "nobody", "support": "default"}

	_, err := NewEngineFromConfig(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "prompts cannot resolve their providers")
	assert.Contains(t, err.Error(), `prompt "refund_reply" names provider "nobody"`)
	assert.NotContains(t, err.Error(), `prompt "support"`, "the default key needs no binding")
}

// Outside a workflow a scenario's own prompt decides: a scenario on a task
// whose prompt names drafter runs every turn there.
func TestScenarioPrompt_RunsOnItsPromptsProvider(t *testing.T) {
	noWorkflow := func(name, body string) string {
		switch name {
		case "config.arena.yaml":
			return body[:strings.Index(body, "  workflow:")] + body[strings.Index(body, "  defaults:"):]
		case "s.scenario.yaml":
			return strings.Replace(body, "task_type: support", "task_type: refund_reply", 1)
		}
		return body
	}
	got := authorsByState(t, map[string]string{"refund_reply": "drafter"}, noWorkflow)

	require.Len(t, got[""], 2, "two turns, no workflow state")
	for _, text := range got[""] {
		assert.Equal(t, "written by drafter", text)
	}
}

// A kit names a prompt's provider in the prompt config itself (spec.provider),
// with nothing set from Go: reply's prompt runs on drafter, as when the key
// comes from a pack or a Go caller.
func TestKitPromptConfig_ProviderRoutesItsWorkflowState(t *testing.T) {
	withProvider := func(name, body string) string {
		if name == "refund_reply.prompt.yaml" {
			return strings.Replace(body, "  task_type: refund_reply\n", "  task_type: refund_reply\n  provider: drafter\n", 1)
		}
		return body
	}
	cfg := loadStatePromptProviderKit(t, withProvider)
	require.Equal(t, map[string]string{"refund_reply": "drafter"}, cfg.LoadedPromptProviders,
		"the loader reads the prompt config's provider")

	got := authorsByState(t, nil, withProvider)
	require.Len(t, got["reply"], 2)
	for _, text := range got["reply"] {
		assert.Equal(t, "written by drafter", text)
	}
}
