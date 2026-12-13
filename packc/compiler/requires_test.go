package compiler

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/packspec"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
)

const judgedPromptYAML = `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: PromptConfig
metadata:
  name: support
spec:
  task_type: "support"
  version: "v1.0.0"
  description: "Support agent"
  system_template: "You are a support agent."
  evals:
    - id: tone
      type: llm_judge
      trigger: every_turn
      params:
        criteria: "Is the reply polite?"
        provider: judge
`

const judgedArenaYAML = `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Arena
metadata:
  name: test
spec:
  prompt_configs:
    - id: support
      file: prompts/support.yaml
  providers:
    - file: providers/agent.yaml
    - file: providers/grader.yaml
      group: judge
    - file: providers/screener.yaml
  judges:
    - name: judge
      provider: grader
  pack_evals:
    - id: on-topic
      type: assertion
      trigger: every_turn
      params:
        eval_type: topic_policy
        eval_params:
          provider: screener
  defaults:
    temperature: 0.7
    max_tokens: 100
  pack_requires:
    providers:
      - key: judge
        description: Grades replies for tone.
      - key: embeddings
        role: embedding
        required: false
      - drafter
`

func providerYAML(id, role string) string {
	y := `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Provider
metadata:
  name: ` + id + `
spec:
  id: ` + id + `
  type: mock
  model: m
`
	if role != "" {
		y += "  role: " + role + "\n"
	}
	return y
}

// TestCompile_RequiresFromKitWiring compiles a kit whose prompt eval names a
// judges: entry and whose pack eval wraps a check naming an inference
// provider, and checks the pack declares both slots with the role the kit
// binds them to, plus what pack_requires adds.
func TestCompile_RequiresFromKitWiring(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "prompts/support.yaml", judgedPromptYAML)
	writeFixture(t, dir, "providers/agent.yaml", providerYAML("agent", ""))
	writeFixture(t, dir, "providers/grader.yaml", providerYAML("grader", ""))
	writeFixture(t, dir, "providers/screener.yaml", providerYAML("screener", "inference"))
	configFile := writeFixture(t, dir, "config.arena.yaml", judgedArenaYAML)

	result, err := Compile(configFile, WithPackID("p"), WithSkipSchemaValidation())
	require.NoError(t, err)

	var parsed struct {
		Requires struct {
			Providers []map[string]any `json:"providers"`
		} `json:"requires"`
	}
	require.NoError(t, json.Unmarshal(result.JSON, &parsed))
	assert.Equal(t, []map[string]any{
		{"key": "drafter", "role": "llm"},
		{"key": "embeddings", "role": "embedding", "required": false},
		{"key": "judge", "role": "llm", "description": "Grades replies for tone."},
		{"key": "screener", "role": "inference"},
	}, parsed.Requires.Providers)
	// The provider behind a slot never reaches the pack.
	assert.NotContains(t, string(result.JSON), "grader")
}

// TestCompile_NoSlotsNoRequires checks a pack that names no provider has no
// requires block, so its bytes (and digest) are unchanged.
func TestCompile_NoSlotsNoRequires(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "prompts/greeting.yaml", minimalPromptYAML)
	configFile := writeFixture(t, dir, "config.arena.yaml", minimalArenaConfig("prompts/greeting.yaml"))

	result, err := Compile(configFile, WithPackID("p"), WithSkipSchemaValidation())
	require.NoError(t, err)
	assert.Nil(t, result.Pack.Requires)
	assert.NotContains(t, string(result.JSON), `"requires"`)
}

func packWithPromptEval(provider string) *prompt.Pack {
	p := &prompt.Pack{}
	p.Prompts = map[string]*packspec.Prompt{
		"support": {Evals: []*packspec.Eval{{ID: "tone", Type: "llm_judge", Params: map[string]any{"provider": provider}}}},
	}
	return p
}

func TestResolvePackRequires_UnboundNameIsAnError(t *testing.T) {
	cfg := &arenaconfig.Config{}
	pack := packWithPromptEval("judge")
	pack.Prompts["support"].Validators = []*packspec.Validator{
		{Type: "pii_leakage", Params: map[string]any{"provider": "judge"}},
	}

	err := resolvePackRequires(cfg, pack)
	require.Error(t, err)
	assert.Contains(t, err.Error(),
		`prompt "support" validator 0 (pii_leakage), prompt "support" eval "tone" name provider "judge", `+
			"which this config binds nothing to")
	assert.Nil(t, pack.Requires)
}

func TestResolvePackRequires_DeclaredRoleStandsInForWiring(t *testing.T) {
	cfg := &arenaconfig.Config{PackRequires: &prompt.Requires{Providers: []*prompt.ProviderRequirement{
		{Key: "judge", Role: "llm", Description: "host supplies it"},
	}}}
	pack := packWithPromptEval("judge")

	require.NoError(t, resolvePackRequires(cfg, pack))
	require.NotNil(t, pack.Requires)
	assert.Equal(t, []*prompt.ProviderRequirement{
		{Key: "judge", Role: "llm", Description: "host supplies it"},
	}, pack.Requires.Providers)
}

func TestResolvePackRequires_DeclaredRoleOverridesKit(t *testing.T) {
	cfg := &arenaconfig.Config{
		LoadedProviders: map[string]*config.Provider{"judge": {ID: "judge"}},
		PackRequires: &prompt.Requires{Providers: []*prompt.ProviderRequirement{
			{Key: "judge", Role: "x-grader", Capabilities: &packspec.ProviderCapabilities{Modalities: []string{"text"}}},
		}},
	}
	pack := packWithPromptEval("judge")

	require.NoError(t, resolvePackRequires(cfg, pack))
	require.Len(t, pack.Requires.Providers, 1)
	got := pack.Requires.Providers[0]
	assert.Equal(t, "x-grader", got.Role)
	assert.Equal(t, []string{"text"}, got.Capabilities.Modalities)
}

func TestResolvePackRequires_ShorthandDeclaresAnLLMSlot(t *testing.T) {
	cfg := &arenaconfig.Config{PackRequires: &prompt.Requires{Providers: []*prompt.ProviderRequirement{
		{Shorthand: "drafter"},
	}}}
	pack := &prompt.Pack{}

	require.NoError(t, resolvePackRequires(cfg, pack))
	assert.Equal(t, []*prompt.ProviderRequirement{{Key: "drafter", Role: "llm"}}, pack.Requires.Providers)
}

func TestResolvePackRequires_DeclaredUnusedSlotTakesKitRole(t *testing.T) {
	cfg := &arenaconfig.Config{
		LoadedEmbeddingProviders: map[string]*config.Provider{"vectors": {ID: "vectors"}},
		PackRequires:             &prompt.Requires{Providers: []*prompt.ProviderRequirement{{Key: "vectors"}}},
	}
	pack := &prompt.Pack{}

	require.NoError(t, resolvePackRequires(cfg, pack))
	assert.Equal(t, []*prompt.ProviderRequirement{{Key: "vectors", Role: "embedding"}}, pack.Requires.Providers)
}

func TestResolvePackRequires_DeclaredEntryErrors(t *testing.T) {
	cases := []struct {
		name    string
		entries []*prompt.ProviderRequirement
		want    string
	}{
		{"no role and unbound", []*prompt.ProviderRequirement{{Key: "ghost"}},
			`pack_requires.providers "ghost" has no role, and this config binds nothing to it`},
		{"duplicate key", []*prompt.ProviderRequirement{{Key: "a", Role: "llm"}, {Shorthand: "a"}},
			`pack_requires.providers: key "a" is declared twice`},
		{"missing key", []*prompt.ProviderRequirement{{Role: "llm"}},
			"pack_requires.providers[0]: key is required"},
		{"null entry", []*prompt.ProviderRequirement{nil},
			"pack_requires.providers[0]: empty entry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &arenaconfig.Config{PackRequires: &prompt.Requires{Providers: tc.entries}}
			err := resolvePackRequires(cfg, &prompt.Pack{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestResolvePackRequires_CallSitesAndPackEvals(t *testing.T) {
	cfg := &arenaconfig.Config{
		LoadedProviders:          map[string]*config.Provider{"drafter": {ID: "drafter"}},
		LoadedInferenceProviders: map[string]*config.Provider{"screener": {ID: "screener", Role: "inference"}},
	}
	pack := &prompt.Pack{}
	pack.Prompts = map[string]*packspec.Prompt{"writer": {Provider: "drafter"}}
	pack.Evals = []*packspec.Eval{{ID: "guard", Type: "guardrail", Params: map[string]any{
		"eval_params": map[string]any{"provider": "screener"},
	}}}

	require.NoError(t, resolvePackRequires(cfg, pack))
	assert.Equal(t, []*prompt.ProviderRequirement{
		{Key: "drafter", Role: "llm"},
		{Key: "screener", Role: "inference"},
	}, pack.Requires.Providers)
}

// A prompt config's own provider (RFC 0017) reaches the compiled prompt, and
// its key is declared in requires with the role the kit binds it to.
func TestCompile_PromptConfigProvider(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "prompts/greeting.yaml",
		strings.Replace(minimalPromptYAML, "spec:\n", "spec:\n  provider: drafter\n", 1))
	writeFixture(t, dir, "providers/agent.yaml", providerYAML("agent", ""))
	writeFixture(t, dir, "providers/drafter.yaml", providerYAML("drafter", ""))
	arena := strings.Replace(minimalArenaConfig("prompts/greeting.yaml"), "  providers: []\n",
		"  providers:\n    - file: providers/agent.yaml\n    - file: providers/drafter.yaml\n      group: aux\n", 1)
	configFile := writeFixture(t, dir, "config.arena.yaml", arena)

	result, err := Compile(configFile, WithPackID("p"), WithSkipSchemaValidation())
	require.NoError(t, err)

	require.Contains(t, result.Pack.Prompts, "greeting")
	assert.Equal(t, "drafter", result.Pack.Prompts["greeting"].Provider)
	require.NotNil(t, result.Pack.Requires)
	var keys []string
	for _, p := range result.Pack.Requires.Providers {
		keys = append(keys, p.Key)
	}
	assert.Equal(t, []string{"drafter"}, keys)
}
