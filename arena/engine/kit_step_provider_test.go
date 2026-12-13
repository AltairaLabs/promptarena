package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

// stepProviderKit is a kit, with no pack file, whose composition step names
// a provider the kit itself wires (STEP_PROVIDER is replaced per test).
var stepProviderKit = map[string]string{
	"config.arena.yaml": `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Arena
metadata:
  name: step-provider
spec:
  prompt_configs:
    - id: draft
      file: draft.prompt.yaml
  providers:
    - file: assistant.provider.yaml
    - file: writer.provider.yaml
      group: aux
  scenarios:
    - file: s.scenario.yaml
  workflow:
    version: 1
    entry: run
    states:
      run:
        orchestration: composition
        composition: flow
        terminal: true
  compositions:
    flow:
      version: 1
      steps:
        - id: write
          kind: prompt
          prompt_task: draft
          provider: STEP_PROVIDER
          input: "${input}"
  defaults:
    temperature: 0
    max_tokens: 64
`,
	"draft.prompt.yaml": `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: PromptConfig
metadata:
  name: draft
spec:
  task_type: draft
  version: v1.0.0
  description: Drafts.
  system_template: You draft.
`,
	"assistant.provider.yaml": `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Provider
metadata:
  name: assistant
spec:
  id: assistant
  type: mock
  model: mock-model
`,
	"writer.provider.yaml": `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Provider
metadata:
  name: writer
spec:
  id: writer
  type: mock
  model: mock-model
`,
	"s.scenario.yaml": `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Scenario
metadata:
  name: s
spec:
  id: s
  task_type: draft
  description: Runs the composition.
  turns:
    - role: user
      content: "go"
`,
}

func loadStepProviderKit(t *testing.T, stepProvider string) *arenaconfig.Config {
	t.Helper()
	t.Setenv("PROMPTKIT_SCHEMA_SOURCE", "local")
	dir := t.TempDir()
	for name, body := range stepProviderKit {
		body = strings.ReplaceAll(body, "STEP_PROVIDER", stepProvider)
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600))
	}
	cfg, err := arenaconfig.LoadConfig(filepath.Join(dir, "config.arena.yaml"))
	require.NoError(t, err)
	return cfg
}

// A kit runs a composition step on a provider it wires, with no pack and no
// requires block. The engine used to build a stand-in pack from the kit and
// check the step against that pack's requires.providers, which a kit has no
// way to fill, so this failed with "which the pack does not declare".
func TestKit_CompositionStepRunsOnAProviderTheKitWires(t *testing.T) {
	cfg := loadStepProviderKit(t, "writer")
	require.Nil(t, cfg.LoadedPack, "the kit has no pack file")

	eng, err := NewEngineFromConfig(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = eng.Close() })
	assert.Nil(t, cfg.LoadedPack, "building the engine must not build a pack")

	// The step's key binds to the kit's writer provider, not the scenario's.
	require.NotNil(t, eng.evalOrchestrator)
	prov, err := eng.evalOrchestrator.providerBinding.LLM("writer")
	require.NoError(t, err)
	assert.Equal(t, "writer", prov.ID())
}

// The check that replaced it looks at the kit's wiring: a step naming a
// provider the kit binds nothing to still fails before the run starts.
func TestKit_CompositionStepOnAnUnwiredProviderFails(t *testing.T) {
	cfg := loadStepProviderKit(t, "nobody")

	_, err := NewEngineFromConfig(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `composition "flow" step "write" names provider "nobody"`)
	assert.Contains(t, err.Error(), "binds nothing to")
	assert.NotContains(t, err.Error(), "pack does not declare")
}
