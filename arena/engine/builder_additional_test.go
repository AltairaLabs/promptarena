package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/mcp"
	"github.com/AltairaLabs/PromptKit/runtime/v2/packspec"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"
	"github.com/AltairaLabs/PromptKit/runtime/v2/skills"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

// TestBuildProviderSpec_RequestTimeout covers how a provider's
// request_timeout becomes a time.Duration on providers.ProviderSpec. An
// explicit zero turns the timeout off (providers.DurationOff); empty, invalid
// or negative input yields zero, so the provider falls back to its built-in
// default.
func TestBuildProviderSpec_RequestTimeout(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  time.Duration
	}{
		{"empty string returns zero", "", 0},
		{"valid seconds", "90s", 90 * time.Second},
		{"valid minutes", "3m", 3 * time.Minute},
		{"valid compound", "1m30s", 90 * time.Second},
		{"valid hours", "2h", 2 * time.Hour},
		{"malformed", "garbage", 0},
		{"missing unit", "90", 0},
		{"zero duration turns the timeout off", "0s", providers.DurationOff},
		{"bare zero turns the timeout off", "0", providers.DurationOff},
		{"negative duration", "-5s", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildProviderSpec(&config.Provider{ID: "test-provider", RequestTimeout: tt.value}, nil, "", nil)
			require.Equal(t, tt.want, got.RequestTimeout)
		})
	}
}

// TestCreateProviderImpl_MockProvider pins that a mock_config that does not
// resolve fails provider construction and names the path it looked for,
// rather than running the provider on generic replies.
func TestCreateProviderImpl_MockProvider(t *testing.T) {
	providerCfg := &config.Provider{
		ID:    "mock-assistant",
		Type:  "mock",
		Model: "mock-model",
		Defaults: config.ProviderDefaults{
			Temperature: 0.1,
			TopP:        1.0,
			MaxTokens:   128,
		},
		AdditionalConfig: map[string]interface{}{
			"mock_config": "providers/responses/mock-assistant.yaml",
		},
	}

	configDir := t.TempDir()
	_, err := createProviderImpl(configDir, providerCfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), filepath.Join(configDir, "providers", "responses", "mock-assistant.yaml"))

	// With the file in place under the config directory, the same provider builds.
	mockFile := filepath.Join(configDir, "providers", "responses", "mock-assistant.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(mockFile), 0o755))
	require.NoError(t, os.WriteFile(mockFile, []byte("defaultResponse: scripted\n"), 0o600))
	providerCfg.AdditionalConfig["mock_config"] = "providers/responses/mock-assistant.yaml"
	provider, err := createProviderImpl(configDir, providerCfg)
	require.NoError(t, err)
	require.Equal(t, "mock-assistant", provider.ID())
}

// TestCreateProviderImpl_ReplayRecordingResolvesAgainstConfigDir pins that a
// replay provider's relative recording path is rooted at the arena config
// directory, as mock_config is, rather than at the working directory. The
// replay provider loads the recording when it is built, so a path resolved
// against the wrong root fails here with "no such file or directory".
func TestCreateProviderImpl_ReplayRecordingResolvesAgainstConfigDir(t *testing.T) {
	recording, err := os.ReadFile(filepath.Join(
		"..", "..", "examples", "session-replay", "recordings", "geography-session.recording.json"))
	require.NoError(t, err)

	configDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(configDir, "recordings"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "recordings", "session.json"), recording, 0o600))

	providerCfg := &config.Provider{
		ID:    "replay",
		Type:  "replay",
		Model: "recorded-session",
		AdditionalConfig: map[string]interface{}{
			"recording": "recordings/session.json",
		},
	}

	provider, err := createProviderImpl(configDir, providerCfg)
	require.NoError(t, err)
	require.NotNil(t, provider)
	assert.Equal(t, filepath.Join(configDir, "recordings", "session.json"),
		providerCfg.AdditionalConfig["recording"])
}

// TestResolveProviderFilePath covers the cases that must leave the path alone:
// an absolute path, no config directory, a type with no file key, and a
// missing additional_config.
func TestResolveProviderFilePath(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "rec.json")
	tests := []struct {
		name      string
		configDir string
		provider  *config.Provider
		key       string
		want      any
	}{
		{"mock relative", "/cfg", &config.Provider{Type: "mock",
			AdditionalConfig: map[string]any{"mock_config": "m.yaml"}}, "mock_config", filepath.Join("/cfg", "m.yaml")},
		{"replay absolute", "/cfg", &config.Provider{Type: "replay",
			AdditionalConfig: map[string]any{"recording": abs}}, "recording", abs},
		{"no config dir", "", &config.Provider{Type: "replay",
			AdditionalConfig: map[string]any{"recording": "r.json"}}, "recording", "r.json"},
		{"type without a file key", "/cfg", &config.Provider{Type: "openai",
			AdditionalConfig: map[string]any{"recording": "r.json"}}, "recording", "r.json"},
		{"no additional_config", "/cfg", &config.Provider{Type: "replay"}, "recording", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolveProviderFilePath(tt.configDir, tt.provider)
			assert.Equal(t, tt.want, tt.provider.AdditionalConfig[tt.key])
		})
	}
}

func TestBuildEngineComponents_MinimalConfig(t *testing.T) {
	cfg := &arenaconfig.Config{
		LoadedProviders: map[string]*config.Provider{
			"mock-assistant": {
				ID:    "mock-assistant",
				Type:  "mock",
				Model: "mock-model",
				Defaults: config.ProviderDefaults{
					Temperature: 0.1,
					MaxTokens:   128,
					TopP:        1.0,
				},
			},
		},
	}

	providerReg, promptReg, mcpReg, convExec, adapterReg, a2aCleanup, toolReg, _, err := BuildEngineComponents(cfg, nil)
	require.NoError(t, err)
	require.Nil(t, promptReg)
	require.Nil(t, mcpReg)
	require.Nil(t, a2aCleanup)
	require.NotNil(t, adapterReg)

	// The one configured provider is initialized and registered under its ID.
	assert.Equal(t, []string{"mock-assistant"}, providerReg.List())
	p, ok := providerReg.Get("mock-assistant")
	require.True(t, ok)
	assert.Equal(t, "mock-assistant", p.ID())

	// The executor routes to a default (text) executor.
	composite, ok := convExec.(*CompositeConversationExecutor)
	require.True(t, ok, "got %T", convExec)
	assert.NotNil(t, composite.GetDefaultExecutor())

	// No tools, MCP servers or skills are configured, so none are offered.
	assert.Empty(t, toolReg.List())
}

func TestDiscoverAndRegisterMCPTools_EmptyRegistry(t *testing.T) {
	mcpRegistry := mcp.NewRegistry() // No servers registered
	toolRegistry := tools.NewRegistry()

	err := discoverAndRegisterMCPTools(mcpRegistry, toolRegistry)
	require.NoError(t, err)
	assert.Empty(t, toolRegistry.List(), "no servers means no tools")
}

func TestBuildMCPRegistry_WithServer(t *testing.T) {
	cfg := &arenaconfig.Config{
		MCPServers: []config.MCPServerConfig{
			{
				Name:    "demo-server",
				Command: "echo",
				Args:    []string{"demo"},
			},
		},
	}

	registry, err := buildMCPRegistry(cfg, nil)
	require.NoError(t, err)

	got, ok := registry.GetServerConfig("demo-server")
	require.True(t, ok, "the configured stdio server must be registered")
	assert.Equal(t, "echo", got.Command)
	assert.Equal(t, []string{"demo"}, got.Args)
	assert.Empty(t, got.URL)
}

func TestBuildMCPRegistry_PropagatesSSEFields(t *testing.T) {
	cfg := &arenaconfig.Config{
		MCPServers: []config.MCPServerConfig{
			{
				Name:    "sandbox",
				URL:     "https://sandbox.local:8080",
				Headers: map[string]string{"Authorization": "Bearer abc"},
			},
		},
	}

	registry, err := buildMCPRegistry(cfg, nil)
	require.NoError(t, err)
	require.NotNil(t, registry)

	got, ok := registry.GetServerConfig("sandbox")
	require.True(t, ok)
	require.Equal(t, "https://sandbox.local:8080", got.URL)
	require.Equal(t, "Bearer abc", got.Headers["Authorization"])
	require.Empty(t, got.Command)
}

// TestBuildMCPRegistry_SkipsSourceBackedEntries verifies that MCP servers
// with a Source field are NOT registered statically — they are opened
// dynamically by mcpSourceScope at scope boundaries (run/scenario/session).
func TestBuildMCPRegistry_SkipsSourceBackedEntries(t *testing.T) {
	cfg := &arenaconfig.Config{
		MCPServers: []config.MCPServerConfig{
			{Name: "stdio-x", Command: "./foo"},
			{Name: "source-y", Source: "docker", Scope: "session"},
		},
	}
	registry, err := buildMCPRegistry(cfg, nil)
	require.NoError(t, err)
	require.NotNil(t, registry)

	servers := registry.ListServers()
	assert.Contains(t, servers, "stdio-x")
	assert.NotContains(t, servers, "source-y")
}

func TestBuildSelfPlayComponents_Success(t *testing.T) {
	cfg := &arenaconfig.Config{
		LoadedProviders: map[string]*config.Provider{
			"mock-assistant": {
				ID:    "mock-assistant",
				Type:  "mock",
				Model: "mock-model",
				Defaults: config.ProviderDefaults{
					Temperature: 0.1,
					MaxTokens:   128,
				},
			},
		},
		SelfPlay: &arenaconfig.SelfPlayConfig{
			Roles: []arenaconfig.SelfPlayRoleGroup{
				{
					ID:       "user-role",
					Provider: "mock-assistant",
				},
			},
		},
	}

	// Create provider registry with the mock provider
	providerRegistry := providers.NewRegistry()
	mockProvider := mock.NewProvider("mock-assistant", "mock-model", false)
	providerRegistry.Register(mockProvider)

	registry, executor, err := buildSelfPlayComponents(cfg, nil, providerRegistry)
	require.NoError(t, err)
	require.NotNil(t, executor)
	assert.Equal(t, []string{"user-role"}, registry.GetAvailableRoles())
	assert.True(t, registry.IsValidRole("user-role"))
	assert.Equal(t, []string{"mock-assistant"}, registry.GetAvailableProviders(),
		"the role's provider is reused from the main registry")
}

func TestBuildSelfPlayComponents_UnknownProvider(t *testing.T) {
	cfg := &arenaconfig.Config{
		LoadedProviders: map[string]*config.Provider{},
		SelfPlay: &arenaconfig.SelfPlayConfig{
			Roles: []arenaconfig.SelfPlayRoleGroup{
				{
					ID:       "user-role",
					Provider: "nonexistent-provider",
				},
			},
		},
	}

	// Empty provider registry
	providerRegistry := providers.NewRegistry()

	registry, executor, err := buildSelfPlayComponents(cfg, nil, providerRegistry)
	require.Error(t, err)
	require.Contains(t, err.Error(), "references unknown provider")
	require.Nil(t, registry)
	require.Nil(t, executor)
}

func TestBuildSelfPlayComponents_ProviderNotInRegistry(t *testing.T) {
	// Provider exists in config but not registered in the provider registry
	cfg := &arenaconfig.Config{
		LoadedProviders: map[string]*config.Provider{
			"missing-provider": {
				ID:   "missing-provider",
				Type: "mock",
			},
		},
		SelfPlay: &arenaconfig.SelfPlayConfig{
			Roles: []arenaconfig.SelfPlayRoleGroup{
				{
					ID:       "user-role",
					Provider: "missing-provider",
				},
			},
		},
	}

	// Empty provider registry - provider exists in config but not registered
	providerRegistry := providers.NewRegistry()

	registry, executor, err := buildSelfPlayComponents(cfg, nil, providerRegistry)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not found in main registry")
	require.Nil(t, registry)
	require.Nil(t, executor)
}

func TestBuildSelfPlayComponents_MultipleRoles(t *testing.T) {
	cfg := &arenaconfig.Config{
		LoadedProviders: map[string]*config.Provider{
			"mock-assistant": {
				ID:    "mock-assistant",
				Type:  "mock",
				Model: "mock-model",
			},
			"mock-user": {
				ID:    "mock-user",
				Type:  "mock",
				Model: "mock-model-2",
			},
		},
		SelfPlay: &arenaconfig.SelfPlayConfig{
			Roles: []arenaconfig.SelfPlayRoleGroup{
				{
					ID:       "assistant-role",
					Provider: "mock-assistant",
				},
				{
					ID:       "user-role",
					Provider: "mock-user",
				},
			},
		},
		LoadedPersonas: map[string]*arenaconfig.UserPersonaPack{
			"test-persona": {
				ID:          "test-persona",
				Description: "A test persona",
			},
		},
	}

	// Create provider registry with both mock providers
	providerRegistry := providers.NewRegistry()
	providerRegistry.Register(mock.NewProvider("mock-assistant", "mock-model", false))
	providerRegistry.Register(mock.NewProvider("mock-user", "mock-model-2", false))

	registry, executor, err := buildSelfPlayComponents(cfg, nil, providerRegistry)
	require.NoError(t, err)
	require.NotNil(t, executor)
	assert.ElementsMatch(t, []string{"assistant-role", "user-role"}, registry.GetAvailableRoles())
	assert.ElementsMatch(t, []string{"mock-assistant", "mock-user"}, registry.GetAvailableProviders())
	assert.Equal(t, "A test persona", registry.GetPersona("test-persona").Description)

	// Each role resolves to a generator for the configured persona.
	for _, role := range []string{"assistant-role", "user-role"} {
		gen, genErr := registry.GetContentGenerator(role, "test-persona")
		require.NoError(t, genErr, role)
		assert.NotNil(t, gen, role)
	}
	_, err = registry.GetContentGenerator("no-such-role", "test-persona")
	assert.Error(t, err, "a role that was not configured must not resolve")
}

func TestNewConversationExecutor_WithSelfPlay(t *testing.T) {
	cfg := &arenaconfig.Config{
		LoadedProviders: map[string]*config.Provider{
			"mock-assistant": {
				ID:    "mock-assistant",
				Type:  "mock",
				Model: "mock-model",
			},
		},
		SelfPlay: &arenaconfig.SelfPlayConfig{
			Roles: []arenaconfig.SelfPlayRoleGroup{
				{
					ID:       "user-role",
					Provider: "mock-assistant",
				},
			},
		},
	}

	// Create provider registry with the mock provider
	providerRegistry := providers.NewRegistry()
	providerRegistry.Register(mock.NewProvider("mock-assistant", "mock-model", false))

	executor, adapterReg, err := newConversationExecutor(cfg, nil, nil, nil, providerRegistry, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, executor)
	require.NotNil(t, adapterReg)

	// Should be a CompositeConversationExecutor
	composite, ok := executor.(*CompositeConversationExecutor)
	require.True(t, ok)
	require.NotNil(t, composite.GetDefaultExecutor())
	require.NotNil(t, composite.GetDuplexExecutor())
}

func TestBuildEvalOrchestrator_UnknownEvalType(t *testing.T) {
	cfg := &arenaconfig.Config{
		LoadedPackID: "test-pack",
		LoadedEvalDefs: []evals.EvalDef{
			{ID: "good", Type: "contains", Trigger: evals.TriggerEveryTurn},
			{ID: "bad", Type: "contians", Trigger: evals.TriggerEveryTurn},
		},
	}

	hook, err := buildEvalOrchestrator(cfg, false, nil)
	require.Error(t, err)
	require.Nil(t, hook)
	require.Contains(t, err.Error(), "unknown eval types")
	require.Contains(t, err.Error(), `"contians"`)
}

// The arena config's pack_evals get the runtime's structural checks, which
// had no production caller: a bad trigger or out-of-range sample_percentage
// used to load and then never fire.
func TestBuildEvalOrchestrator_InvalidPackEvals(t *testing.T) {
	pct := 150.0
	cfg := &arenaconfig.Config{PackEvals: []evals.EvalDef{
		{ID: "dup", Type: "contains", Trigger: "every_turn"},
		{ID: "dup", Type: "contains", Trigger: "sometimes"},
		{ID: "pct", Type: "contains", Trigger: "sample_turns", SamplePercentage: &pct},
	}}

	hook, err := buildEvalOrchestrator(cfg, false, nil)
	require.Error(t, err)
	require.Nil(t, hook)
	require.Contains(t, err.Error(), "invalid pack_evals")
	require.Contains(t, err.Error(), `duplicate eval id "dup"`)
	require.Contains(t, err.Error(), `invalid trigger "sometimes"`)
	require.Contains(t, err.Error(), "sample_percentage must be between 0 and 100")
}

func TestBuildEvalOrchestrator_AllKnownTypes(t *testing.T) {
	cfg := &arenaconfig.Config{
		LoadedPackID: "test-pack",
		LoadedEvalDefs: []evals.EvalDef{
			{ID: "check", Type: "contains", Trigger: evals.TriggerEveryTurn},
		},
	}

	hook, err := buildEvalOrchestrator(cfg, false, nil)
	require.NoError(t, err)
	require.NotNil(t, hook)
	assert.True(t, hook.HasEvals())
	require.Len(t, hook.defs, 1)
	assert.Equal(t, "check", hook.defs[0].ID)
	assert.Equal(t, "contains", hook.defs[0].Type)
}

func TestBuildEvalOrchestrator_EmptyEvalsReturnsNil(t *testing.T) {
	cfg := &arenaconfig.Config{LoadedPackID: "test-pack"}

	hook, err := buildEvalOrchestrator(cfg, false, nil)
	require.NoError(t, err)
	require.Nil(t, hook)
}

func TestNewEngineFromConfig_UnknownEvalTypeError(t *testing.T) {
	cfg := &arenaconfig.Config{
		LoadedProviders: map[string]*config.Provider{
			"mock-assistant": {
				ID:    "mock-assistant",
				Type:  "mock",
				Model: "mock-model",
				Defaults: config.ProviderDefaults{
					Temperature: 0.1,
					MaxTokens:   128,
					TopP:        1.0,
				},
			},
		},
		LoadedPackID: "test-pack",
		LoadedEvalDefs: []evals.EvalDef{
			{ID: "bad", Type: "nonexistent_type", Trigger: evals.TriggerEveryTurn},
		},
	}

	eng, err := NewEngineFromConfig(cfg)
	require.Error(t, err)
	require.Nil(t, eng)
	require.Contains(t, err.Error(), "failed to build pack eval hook")
	require.Contains(t, err.Error(), "unknown eval types")
}

func TestBuildEngineComponents_UnknownEvalTypeError(t *testing.T) {
	cfg := &arenaconfig.Config{
		LoadedProviders: map[string]*config.Provider{
			"mock-assistant": {
				ID:    "mock-assistant",
				Type:  "mock",
				Model: "mock-model",
				Defaults: config.ProviderDefaults{
					Temperature: 0.1,
					MaxTokens:   128,
					TopP:        1.0,
				},
			},
		},
		LoadedPackID: "test-pack",
		LoadedEvalDefs: []evals.EvalDef{
			{ID: "bad", Type: "nonexistent_type", Trigger: evals.TriggerEveryTurn},
		},
	}

	_, _, _, _, _, _, _, _, err := BuildEngineComponents(cfg, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "failed to build pack eval hook")
	require.Contains(t, err.Error(), "unknown eval types")
}

func TestNewConversationExecutor_WithoutSelfPlay(t *testing.T) {
	cfg := &arenaconfig.Config{
		LoadedProviders: map[string]*config.Provider{},
	}

	// Empty provider registry (no self-play, so not used)
	providerRegistry := providers.NewRegistry()

	executor, adapterReg, err := newConversationExecutor(cfg, nil, nil, nil, providerRegistry, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, executor)
	require.NotNil(t, adapterReg)

	// Should be a CompositeConversationExecutor with nil self-play components
	composite, ok := executor.(*CompositeConversationExecutor)
	require.True(t, ok)
	require.NotNil(t, composite.GetDefaultExecutor())
	require.NotNil(t, composite.GetDuplexExecutor())
}

func TestBuildEngineComponents_ProviderFilterSkipsCredentialResolution(t *testing.T) {
	cfg := &arenaconfig.Config{
		LoadedProviders: map[string]*config.Provider{
			"mock-ok": {
				ID:    "mock-ok",
				Type:  "mock",
				Model: "mock-model",
				Defaults: config.ProviderDefaults{
					Temperature: 0.1,
					MaxTokens:   128,
				},
			},
			"azure-missing-creds": {
				ID:    "azure-missing-creds",
				Type:  "openai",
				Model: "gpt-4o",
				Credential: &config.CredentialConfig{
					CredentialEnv: "TOTALLY_NONEXISTENT_API_KEY_FOR_TEST_938",
				},
			},
		},
	}

	t.Run("without filter fails on missing credential", func(t *testing.T) {
		_, _, _, _, _, _, _, _, err := BuildEngineComponents(cfg, nil)
		require.Error(t, err)
		require.Contains(t, err.Error(), "TOTALLY_NONEXISTENT_API_KEY_FOR_TEST_938")
	})

	t.Run("filter to mock-ok skips azure credential resolution", func(t *testing.T) {
		providerReg, _, _, _, _, _, _, _, err := BuildEngineComponents(cfg, []string{"mock-ok"})
		require.NoError(t, err)
		require.NotNil(t, providerReg)

		// Only mock-ok should be registered
		providers := providerReg.List()
		require.Len(t, providers, 1)
		require.Contains(t, providers, "mock-ok")
	})

	t.Run("empty filter initializes all providers", func(t *testing.T) {
		_, _, _, _, _, _, _, _, err := BuildEngineComponents(cfg, []string{})
		require.Error(t, err, "empty filter should behave like no filter")
	})
}

// TestBuildEngineComponents_FilterIncludesSelfPlayRoleProviders is a
// regression test for a real-world breakage: PR #944 added a provider
// filter to skip credential resolution for unselected providers, but
// selfplay roles look up their providers in the post-filter registry.
// Filtering out a selfplay role's provider made engine init fail with
// "self-play role X: provider Y not found in main registry" — even
// when no scenario in the run actually used selfplay.
//
// Selfplay-role providers are auxiliary, not test targets; the
// run-matrix filter must not strand them.
func TestBuildEngineComponents_FilterIncludesSelfPlayRoleProviders(t *testing.T) {
	cfg := &arenaconfig.Config{
		LoadedProviders: map[string]*config.Provider{
			"gemini": {
				ID:    "gemini",
				Type:  "mock",
				Model: "gemini-2-flash",
				Defaults: config.ProviderDefaults{
					Temperature: 0.1,
					MaxTokens:   128,
				},
			},
			"selfplay-mock": {
				ID:    "selfplay-mock",
				Type:  "mock",
				Model: "mock",
				Defaults: config.ProviderDefaults{
					Temperature: 0.1,
					MaxTokens:   128,
				},
			},
		},
		SelfPlay: &arenaconfig.SelfPlayConfig{
			Roles: []arenaconfig.SelfPlayRoleGroup{
				{ID: "selfplay-user", Provider: "selfplay-mock"},
			},
		},
	}

	// Filter the run matrix to gemini only. selfplay-mock is referenced
	// by a role and must still be loaded so role wiring succeeds, even
	// though no scenario in this filtered run uses selfplay.
	providerReg, _, _, _, _, _, _, _, err := BuildEngineComponents(cfg, []string{"gemini"})
	require.NoError(t, err)
	require.NotNil(t, providerReg)

	listed := providerReg.List()
	// Both providers loaded: gemini (run matrix) + selfplay-mock (role).
	require.Contains(t, listed, "gemini")
	require.Contains(t, listed, "selfplay-mock",
		"selfplay-role provider must be loaded regardless of run-matrix filter")
}

func TestDiscoverSkills_FromConfig(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "skills", "test-skill")
	require.NoError(t, os.MkdirAll(skillDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(skillDir, "SKILL.md"),
		[]byte("---\nname: test-skill\ndescription: A test skill\n---\nTest instructions.\n"),
		0o600,
	))

	cfg := &arenaconfig.Config{
		LoadedSkillSources: []prompt.SkillSourceConfig{
			{Path: filepath.Join(dir, "skills")},
		},
	}

	registry := tools.NewRegistry()
	factory, err := discoverSkills(cfg, registry)
	require.NoError(t, err)
	require.NotNil(t, factory)

	// The skill tools are the runtime skills capability's, never the shared
	// registry's.
	assert.Empty(t, registry.GetTools())

	// The catalog's skill__activate embeds the available-skills index so the
	// LLM can discover which skills exist (issue #954).
	eng := &Engine{toolRegistry: registry, skillsFactory: factory}
	activateDesc := eng.toolCatalog().Get(skills.SkillActivateTool)
	require.NotNil(t, activateDesc)
	assert.Contains(t, activateDesc.Description, "Available skills:",
		"skill__activate description should embed the skills index")
	assert.Contains(t, activateDesc.Description, "test-skill: A test skill")
	assert.NotNil(t, eng.toolCatalog().Get(skills.SkillDeactivateTool))
}

func TestDiscoverSkills_PreloadedInstructions(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "skills", "memory-protocol")
	require.NoError(t, os.MkdirAll(skillDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(skillDir, "SKILL.md"),
		[]byte("---\nname: memory-protocol\ndescription: Memory rules\n---\nMUST call memory__recall first.\n"),
		0o600,
	))

	cfg := &arenaconfig.Config{
		LoadedSkillSources: []prompt.SkillSourceConfig{
			{Path: filepath.Join(dir, "skills", "memory-protocol"), Preload: packspec.Ptr(true)},
		},
	}

	factory, err := discoverSkills(cfg, tools.NewRegistry())
	require.NoError(t, err)

	// A run starts with its preloaded skills active, and their instructions
	// are what its system prompt carries (issue #953).
	eng := &Engine{toolRegistry: tools.NewRegistry(), skillsFactory: factory}
	rt := eng.buildRunTools("scenario-x", "run-x")
	rt.startToolset("", nil, nil)
	assert.Equal(t, []string{"memory-protocol"}, rt.activeSet.Names())
	instructions := rt.skillInstructions()
	assert.Contains(t, instructions, "memory-protocol")
	assert.Contains(t, instructions, "MUST call memory__recall first.")
}

func TestDiscoverSkills_EmptyConfig(t *testing.T) {
	registry := tools.NewRegistry()
	factory, err := discoverSkills(&arenaconfig.Config{}, registry)
	require.NoError(t, err)
	assert.Nil(t, factory)
	assert.Empty(t, registry.GetTools())
}

// A workflow state's skills glob is matched against each skill's path relative
// to ConfigDir. The loader resolves skill sources to absolute paths, so a
// relative ConfigDir — "." for the usual `promptarena run` from an example
// directory — makes filepath.Rel fail, leaves the absolute path in place, and
// no glob can ever match. Every state-scoped skill then reports "not available
// in the current state", which is how examples/workflow-skills was failing.
func TestDiscoverSkills_StateGlobMatchesWithRelativeConfigDir(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "skills", "billing", "pci-compliance")
	require.NoError(t, os.MkdirAll(skillDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(skillDir, "SKILL.md"),
		[]byte("---\nname: pci-compliance\ndescription: Card data handling\n---\nRules.\n"),
		0o600,
	))

	// ConfigDir as ResolveConfigDir yields it for `promptarena run` with the
	// default config path: relative, while the skill source below is absolute.
	cfg := &arenaconfig.Config{
		ConfigDir: ".",
		LoadedSkillSources: []prompt.SkillSourceConfig{
			{Path: filepath.Join(dir, "skills")},
		},
	}

	// Run from the config directory, which is what makes "." mean dir.
	t.Chdir(dir)

	registry := tools.NewRegistry()
	factory, err := discoverSkills(cfg, registry)
	require.NoError(t, err)
	require.NotNil(t, factory)

	// The state's glob must reach the skill. Activation is refused when it does
	// not, which is the failure this guards. Driven through the live path: the
	// run's toolset entry for skill__activate, in a state whose glob is
	// skills/billing/*.
	eng := &Engine{toolRegistry: registry, skillsFactory: factory}
	rt := eng.buildRunTools("scenario-x", "run-x")
	rt.startToolset("", nil, nil)
	factory.executor.EnterState(rt.activeSet, "skills/billing/*")
	rt.recompute()

	entry, ok := rt.toolset().Lookup(skills.SkillActivateTool)
	require.True(t, ok, "skill__activate must be offered")
	_, execErr := entry.Executor.Execute(t.Context(), entry.Descriptor, json.RawMessage(`{"name":"pci-compliance"}`))
	require.NoError(t, execErr, "a skills glob must match under a relative ConfigDir")
	assert.Equal(t, []string{"pci-compliance"}, rt.activeSet.Names())
}

// TestBuildProviderSpec_ExplicitZeroSampling pins that a provider file's
// explicit temperature: 0 and top_p: 0 reach the spec as set, so the runtime
// sends 0 rather than dropping it as "no default". Unset keys stay unset.
func TestBuildProviderSpec_ExplicitZeroSampling(t *testing.T) {
	load := func(t *testing.T, defaults string) providers.ProviderDefaults {
		t.Helper()
		var p config.Provider
		require.NoError(t, yaml.Unmarshal([]byte("id: p\ntype: openai\nmodel: m\n"+defaults), &p))
		return buildProviderSpec(&p, nil, "", nil).Defaults
	}

	zeros := load(t, "defaults:\n  temperature: 0\n  top_p: 0\n  max_tokens: 64\n")
	assert.True(t, zeros.TemperatureSet, "temperature: 0 must be sent as 0")
	assert.True(t, zeros.TopPSet, "top_p: 0 must be sent as 0")
	assert.Zero(t, zeros.Temperature)
	assert.Equal(t, 64, zeros.MaxTokens)

	unset := load(t, "defaults:\n  max_tokens: 64\n")
	assert.False(t, unset.TemperatureSet)
	assert.False(t, unset.TopPSet)
}
