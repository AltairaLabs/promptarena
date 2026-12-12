package engine

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AltairaLabs/PromptKit/runtime/v2/tools/mockmedia"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/a2a"
	a2amock "github.com/AltairaLabs/PromptKit/runtime/v2/a2a/mock"
	"github.com/AltairaLabs/PromptKit/runtime/v2/credentials"
	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/evals/handlers" // also registers default eval handlers via init()
	"github.com/AltairaLabs/PromptKit/runtime/v2/inference"
	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/mcp"
	"github.com/AltairaLabs/PromptKit/runtime/v2/persistence/memory"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/skills"

	"github.com/redis/go-redis/v9"

	"github.com/AltairaLabs/promptarena/v2/arena/adapters"
	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/binding"
	_ "github.com/AltairaLabs/promptarena/v2/arena/claudecode" // registers the claude-code provider factory
	arenamcp "github.com/AltairaLabs/promptarena/v2/arena/mcp"
	_ "github.com/AltairaLabs/promptarena/v2/arena/mcpsource/docker/register" // register docker MCPSource
	"github.com/AltairaLabs/promptarena/v2/arena/promptrepo"
	"github.com/AltairaLabs/promptarena/v2/arena/selfplay"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"
	"github.com/AltairaLabs/promptarena/v2/arena/turnexecutors"

	_ "github.com/AltairaLabs/PromptKit/runtime/v2/providers/claude" // registers the claude provider factory
	_ "github.com/AltairaLabs/PromptKit/runtime/v2/providers/gemini" // registers the gemini provider factory
	_ "github.com/AltairaLabs/PromptKit/runtime/v2/providers/imagen" // registers the imagen provider factory
	_ "github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"   // registers the mock provider factory
	_ "github.com/AltairaLabs/PromptKit/runtime/v2/providers/ollama" // registers the ollama provider factory
	_ "github.com/AltairaLabs/PromptKit/runtime/v2/providers/openai" // registers the openai provider factory
	_ "github.com/AltairaLabs/PromptKit/runtime/v2/providers/replay" // registers the replay provider factory
	_ "github.com/AltairaLabs/PromptKit/runtime/v2/providers/vllm"   // registers the vllm provider factory
	runtimestore "github.com/AltairaLabs/PromptKit/runtime/v2/statestore"
	"github.com/AltairaLabs/PromptKit/runtime/v2/storage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

// BuildEngineComponents builds all engine components from a loaded Config object.
// This function creates and initializes:
// - MCP registry and tools (if configured)
// - Provider registry (for main assistant)
// - Prompt registry (if configured)
// - Tool registry (static + MCP tools)
// - Turn executor
// - Self-play provider registry (if enabled)
// - Self-play registry (if enabled)
// - Conversation executor
//
// This function is exported to enable programmatic creation of Arena engines
// without requiring file-based configuration. Users can construct a *arenaconfig.Config
// programmatically and pass it to this function to get all required registries
// for use with NewEngine.
//
// Returns all components needed to construct an Engine, or an error if any component fails to build.
//
// The components belong to the one Engine built from them: Engine.Close
// closes the provider registry, the MCP registry and the self-play registry
// and runs a2aCleanup. Do not pass the same components to a second engine;
// closing either engine tears down what the other is using. Call
// BuildEngineComponents again for each engine.
//
//nolint:gocritic // 8 returns are the public API contract
func BuildEngineComponents(cfg *arenaconfig.Config, providerFilter []string) (
	providerRegistry *providers.Registry,
	promptRegistry *prompt.Registry,
	mcpRegistry *mcp.RegistryImpl,
	convExecutor ConversationExecutor,
	adapterReg *adapters.Registry,
	a2aCleanup func(),
	toolReg *tools.Registry,
	skillFactory *SkillsFactory,
	err error,
) {
	// Initialize core registries
	providerRegistry = providers.NewRegistry()

	// Create MCP registry from config
	mcpRegistry, err = buildMCPRegistry(cfg)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, nil, nil, fmt.Errorf("failed to create MCP registry: %w", err)
	}

	// Build prompt registry - validate and extract task type mappings
	promptRegistry, err = buildPromptRegistry(cfg)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, nil, nil, fmt.Errorf("failed to build prompt registry: %w", err)
	}

	// Build tool registry with memory repository
	toolRegistry, toolErr := buildToolRegistry(cfg)
	if toolErr != nil {
		return nil, nil, nil, nil, nil, nil, nil, nil, fmt.Errorf("failed to build tool registry: %w", toolErr)
	}

	// Build provider registry — only initialize providers that match the filter.
	if provErr := buildProviderRegistry(providerRegistry, cfg, providerFilter); provErr != nil {
		return nil, nil, nil, nil, nil, nil, nil, nil, provErr
	}

	// Register HTTP executor for live HTTP tool calls (mode: "live")
	toolRegistry.RegisterExecutor(tools.NewHTTPExecutor())

	// Discover and register MCP tools (if any MCP servers configured)
	if mcpErr := discoverAndRegisterMCPTools(mcpRegistry, toolRegistry); mcpErr != nil {
		return nil, nil, nil, nil, nil, nil, nil, nil, fmt.Errorf("failed to discover MCP tools: %w", mcpErr)
	}

	// Build the eval orchestrator. Pack-level evals are sourced from
	// (a) a loaded compiled pack and/or (b) cfg.PackEvals on the arena
	// config — the latter lets arena fire evals during testing without
	// requiring a packc compile step. When no eval defs exist, we still
	// build an empty orchestrator so the assertion-as-eval path works.
	evalOrchestrator, err := buildEvalOrchestrator(cfg, cfg.SkipPackEvals, cfg.EvalTypeFilter)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, nil, nil, fmt.Errorf("failed to build pack eval hook: %w", err)
	}
	if evalOrchestrator == nil {
		evalOrchestrator = buildEvalOnlyOrchestrator()
	}

	// Build media storage service
	mediaStorage, storageErr := buildMediaStorage(cfg)
	if storageErr != nil {
		return nil, nil, nil, nil, nil, nil, nil, nil, storageErr
	}
	// A mock tool's mock_outputs files are stored here when it runs, and the
	// output's ID is this store's reference, which reports and the web UI
	// resolve to show the file.
	mockmedia.Install(toolRegistry, mediaStorage)
	// Checks that read stored media (audio_emotion, image_moderation) resolve
	// a part's storage reference through the same store.
	evalOrchestrator.SetMediaStorage(mediaStorage)
	setReplayMediaStorage(providerRegistry, cfg, mediaStorage)

	// Discover and register A2A agent tools (if any A2A agents configured)
	a2aCleanupFn, a2aErr := startAndRegisterA2AAgents(cfg, toolRegistry)
	if a2aErr != nil {
		return nil, nil, nil, nil, nil, nil, nil, nil, fmt.Errorf("failed to start A2A agents: %w", a2aErr)
	}

	// Discover skills (if the config has skills). The runtime's skills
	// capability offers their tools (tool_catalog.go).
	skillFactory, skillErr := discoverSkills(cfg, toolRegistry)
	if skillErr != nil {
		if a2aCleanupFn != nil {
			a2aCleanupFn()
		}
		return nil, nil, nil, nil, nil, nil, nil, nil, fmt.Errorf("failed to register skill tools: %w", skillErr)
	}

	// Inject judge metadata + inference registry so eval handlers can resolve
	// judge providers, tools, and classifiers from config.
	inferenceRegistry := configureOrchestratorMetadata(evalOrchestrator, cfg, promptRegistry, toolRegistry)

	// Resolve the logical provider names a pack's checks declare against what
	// this config actually wired. Shared by the eval path and the pipeline,
	// so a name means the same thing to an assertion and to a guardrail.
	providerBinding := buildProviderBinding(cfg, providerRegistry, inferenceRegistry)
	evalOrchestrator.SetProviderBinding(providerBinding)

	// Build conversation executor (engine-specific, stays here)
	conversationExecutor, adapterRegistry, err := newConversationExecutor(
		cfg, toolRegistry, promptRegistry, mediaStorage, providerRegistry, evalOrchestrator,
		providerBinding)
	if err != nil {
		if a2aCleanupFn != nil {
			a2aCleanupFn()
		}
		return nil, nil, nil, nil, nil, nil, nil, nil, err
	}

	return providerRegistry, promptRegistry, mcpRegistry, conversationExecutor,
		adapterRegistry, a2aCleanupFn, toolRegistry, skillFactory, nil
}

// configureOrchestratorMetadata injects judge metadata so eval handlers
// (llm_judge, llm_judge_session) can resolve judge providers from config
// targets, exposes the prompt and tool registries under known keys, and wires
// the inference.Registry classifier-backed checks (topic_policy, audio_emotion,
// the text classifiers, ...) resolve. Nil orchestrator is a no-op. Build errors
// are non-fatal — an unusable inference entry would otherwise block every run,
// even ones that never call a classifier — so they are logged and the providers
// that did build stay available.
func configureOrchestratorMetadata(
	evalOrchestrator *EvalOrchestrator,
	cfg *arenaconfig.Config,
	promptRegistry *prompt.Registry,
	toolRegistry *tools.Registry,
) *inference.Registry {
	inferenceReg, inferenceErr := buildInferenceRegistry(cfg)
	if inferenceErr != nil {
		logger.Warn("some inference providers could not be built; checks that name them will report them unbound",
			"error", inferenceErr)
	}
	if evalOrchestrator == nil {
		return inferenceReg
	}
	metadata := make(map[string]any)
	attachJudgeMetadata(metadata, cfg)
	if promptRegistry != nil {
		metadata["prompt_registry"] = promptRegistry
	}
	if toolRegistry != nil {
		metadata["tool_registry"] = toolRegistry
	}
	evalOrchestrator.SetMetadata(metadata)
	evalOrchestrator.SetInferenceRegistry(inferenceReg)
	return inferenceReg
}

// buildProviderBinding assembles the answer to "what is behind this logical
// provider name" for the whole run: the initialized providers, the inference
// providers, and the `judges:` block as a set of aliases onto provider ids so a
// check may name either the judge or the provider under it.
func buildProviderBinding(
	cfg *arenaconfig.Config,
	providerRegistry *providers.Registry,
	inferenceRegistry *inference.Registry,
) evals.ProviderBinding {
	var aliases map[string]string
	if cfg != nil && len(cfg.LoadedJudges) > 0 {
		aliases = make(map[string]string, len(cfg.LoadedJudges))
		for name, jt := range cfg.LoadedJudges {
			if jt == nil || jt.Provider == nil {
				continue
			}
			aliases[name] = jt.Provider.ID
		}
	}
	return binding.NewWithInference(providerRegistry, inferenceRegistry, aliases)
}

// createProviderImpl converts config.Provider to providers.Provider.
// configDir is used to resolve relative paths in additional_config (e.g. mock_config).
// buildProviderRegistry initializes providers and registers them. When
// providerFilter is non-empty, only providers whose ID is in the filter are
// initialized — this avoids resolving credentials for providers that won't be
// used (e.g., when --provider mock is passed, missing Azure API keys won't
// cause a failure).
func buildProviderRegistry(
	registry *providers.Registry, cfg *arenaconfig.Config, providerFilter []string,
) error {
	filterSet := buildProviderFilterSet(cfg, providerFilter)
	for _, provider := range cfg.LoadedProviders {
		if len(filterSet) > 0 && !filterSet[provider.ID] {
			continue
		}
		providerImpl, err := createProviderImpl(cfg.ConfigDir, provider)
		if err != nil {
			return err
		}
		registry.Register(providerImpl)
	}
	return nil
}

// buildProviderFilterSet builds the set of provider IDs that should be
// initialized. It seeds the set from the CLI --provider filter, then always
// adds selfplay-role providers: those are auxiliary (they drive simulated user
// turns) rather than test targets, so a run-matrix filter must not strand them.
// A nil/empty result means "load all providers".
func buildProviderFilterSet(cfg *arenaconfig.Config, providerFilter []string) map[string]bool {
	filterSet := make(map[string]bool, len(providerFilter))
	for _, id := range providerFilter {
		filterSet[id] = true
	}
	// Only extend the set when a filter is active; an empty set means "load all"
	// and must stay empty so selfplay providers aren't the only ones loaded.
	if len(filterSet) == 0 {
		return filterSet
	}
	// A judge's provider is auxiliary too: a check that names the judge
	// resolves it through the provider binding, which holds only what is
	// loaded here.
	for _, jt := range cfg.LoadedJudges {
		if jt != nil && jt.Provider != nil && jt.Provider.ID != "" {
			filterSet[jt.Provider.ID] = true
		}
	}
	if cfg.SelfPlay == nil {
		return filterSet
	}
	for _, role := range cfg.SelfPlay.Roles {
		if role.Provider != "" {
			filterSet[role.Provider] = true
		}
	}
	return filterSet
}

// providerFileKeys names, per provider type, the additional_config key that
// holds a file path. Like every other path in an arena config, it is written
// relative to the config directory, not to wherever promptarena was started.
// The replay provider's recording used to be left as-is, so it resolved against
// the working directory: examples/session-replay only ran from the repo root
// and examples/eval-test only from its own directory.
// providerTypeMock is the provider type of the built-in mock provider.
const providerTypeMock = "mock"

var providerFileKeys = map[string]string{
	providerTypeMock: "mock_config",
	"replay":         "recording",
}

// resolveProviderFilePath rewrites a provider's relative file path (see
// providerFileKeys) to an absolute one rooted at configDir. The result is
// absolute even when configDir is relative (a relative --config), so a second
// call is a no-op: joining a relative result with configDir again doubled it.
func resolveProviderFilePath(configDir string, provider *config.Provider) {
	key, ok := providerFileKeys[provider.Type]
	if !ok || provider.AdditionalConfig == nil || configDir == "" {
		return
	}
	if p, ok := provider.AdditionalConfig[key].(string); ok && p != "" && !filepath.IsAbs(p) {
		resolved := filepath.Join(configDir, p)
		if abs, err := filepath.Abs(resolved); err == nil {
			resolved = abs
		}
		provider.AdditionalConfig[key] = resolved
	}
}

func createProviderImpl(configDir string, provider *config.Provider) (providers.Provider, error) {
	resolveProviderFilePath(configDir, provider)

	// Resolve credential using the credential chain
	ctx := context.Background()
	resolverCfg := credentials.ResolverConfig{
		ProviderType:     provider.Type,
		CredentialConfig: provider.Credential,
		// A relative credential_file is relative to the config, not to
		// wherever promptarena was started.
		ConfigDir: configDir,
	}

	// Handle platform configuration
	var platformConfig *providers.PlatformConfig
	var platform string
	if provider.Platform != nil {
		platform = provider.Platform.Type
		platformConfig = &providers.PlatformConfig{
			Type:             provider.Platform.Type,
			Region:           provider.Platform.Region,
			Project:          provider.Platform.Project,
			Endpoint:         provider.Platform.Endpoint,
			AdditionalConfig: provider.Platform.AdditionalConfig,
		}
		resolverCfg.PlatformConfig = provider.Platform
	}

	cred, err := resolveLLMCredential(ctx, resolverCfg, provider)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve credentials for provider %s: %w", provider.ID, err)
	}

	spec := buildProviderSpec(provider, cred, platform, platformConfig)
	spec.BaseDir = configDir
	providerImpl, err := providers.CreateProviderFromSpec(spec)
	if err != nil {
		return nil, err
	}
	// A config-loaded mock provider (e.g. `--provider mock-duplex`) builds its
	// repository inside the runtime factory, so EnableMockProviderMode's audio
	// decorator never sees it. Re-wire it here so agent turns without their own
	// audio default to the built-in "mock assistant turn" clip — keyless mock
	// runs are then audible on both sides with no per-turn config.
	if provider.Type == providerTypeMock {
		applyDefaultMockAgentAudio(providerImpl, provider.AdditionalConfig)
	}
	return providerImpl, nil
}

// llmVendorKeyHosts lists, for each LLM provider type whose default key env
// vars belong to one vendor, the hosts that key may be sent to.
var llmVendorKeyHosts = map[string][]string{
	providerTypeOpenAI: {openAIKeyHost},
	"claude":           {"api.anthropic.com"},
	"gemini":           {googleKeyHost},
	"imagen":           {googleKeyHost},
}

const (
	providerTypeOpenAI = "openai"
	openAIKeyHost      = "api.openai.com"
	googleKeyHost      = "googleapis.com"
)

// resolveLLMCredential resolves an LLM provider's credential, except that a
// vendor's default key env var (OPENAI_API_KEY, ANTHROPIC_API_KEY, ...) is never
// sent to a base_url on another host. A provider pointed at a gateway, a proxy or
// a self-hosted server with no credential block gets no key: that host is not
// the vendor, and the key would hand it the vendor account. Naming the variable
// with credential.credential_env (even OPENAI_API_KEY itself) sends it.
func resolveLLMCredential(
	ctx context.Context, cfg credentials.ResolverConfig, provider *config.Provider,
) (credentials.Credential, error) {
	if provider.Credential == nil && cfg.PlatformConfig == nil &&
		!keyHostAllowed(llmVendorKeyHosts, provider.Type, provider.BaseURL) {
		for _, envVar := range credentials.DefaultEnvVars[provider.Type] {
			if os.Getenv(envVar) != "" {
				logger.Warn("not sending the vendor API key to a non-vendor base_url; "+
					"set credential.credential_env to send a key to this host",
					"provider", provider.ID, "env_var", envVar, "base_url", provider.BaseURL)
				break
			}
		}
		return withheldKeyCredential{}, nil
	}
	return credentials.Resolve(ctx, cfg)
}

// withheldKeyCredential authenticates nothing. It is not the "none" credential
// on purpose: given "none", the provider factories read the vendor's env var
// themselves, which is the key this credential exists to withhold.
type withheldKeyCredential struct{}

// Apply adds nothing to the request.
func (withheldKeyCredential) Apply(context.Context, *http.Request) error { return nil }

// HeaderNames returns no headers: Apply sets none.
func (withheldKeyCredential) HeaderNames() []string { return nil }

// Type names the credential; anything but "none" keeps the factory off the env.
func (withheldKeyCredential) Type() string { return "withheld" }

// buildProviderSpec translates a provider config and its resolved credential
// into the spec the runtime factory consumes.
func buildProviderSpec(
	provider *config.Provider,
	cred providers.Credential,
	platform string,
	platformConfig *providers.PlatformConfig,
) providers.ProviderSpec {
	spec := providers.ProviderSpec{
		ID:                provider.ID,
		Type:              provider.Type,
		Model:             provider.Model,
		BaseURL:           provider.BaseURL,
		Headers:           provider.Headers,
		IncludeRawOutput:  provider.IncludeRawOutput,
		AdditionalConfig:  provider.AdditionalConfig,
		Credential:        cred,
		Platform:          platform,
		PlatformConfig:    platformConfig,
		UnsupportedParams: provider.UnsupportedParams,
		Capabilities:      provider.Capabilities,
		Defaults: providers.ProviderDefaults{
			Temperature: provider.Defaults.Temperature,
			TopP:        provider.Defaults.TopP,
			MaxTokens:   provider.Defaults.MaxTokens,
			Pricing: providers.Pricing{
				InputCostPer1K:  provider.Pricing.InputCostPer1K,
				OutputCostPer1K: provider.Pricing.OutputCostPer1K,
			},
		},
	}
	// Request timeouts, stream retry, HTTP transport and prompt caching come
	// from the same conversion the SDK uses, so a provider file means the same
	// thing in both.
	config.ApplyProviderTuning(&spec, provider)
	return spec
}

// discoverAndRegisterMCPTools discovers tools from MCP servers and registers them in the tool registry.
// This function must stay in engine package to avoid circular imports with tools package.
func discoverAndRegisterMCPTools(mcpRegistry *mcp.RegistryImpl, toolRegistry *tools.Registry) error {
	// Early return if no servers configured
	if mcpRegistry == nil {
		return nil
	}

	// Register MCP executor for routing tool calls
	mcpExecutor := tools.NewMCPExecutor(mcpRegistry)
	toolRegistry.RegisterExecutor(mcpExecutor)

	// Discover and register tools from all MCP servers
	initCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	serverTools, err := mcpRegistry.ListAllTools(initCtx)
	if err != nil {
		return fmt.Errorf("failed to list MCP tools: %w", err)
	}

	// Early return if no tools discovered
	if len(serverTools) == 0 {
		return nil
	}

	// Register each discovered tool in the tool registry
	totalTools := 0
	for serverName, mcpTools := range serverTools {
		// Look up the server config to check for a tool filter
		serverCfg, _ := mcpRegistry.GetServerConfig(serverName)
		for _, mcpTool := range mcpTools {
			// Apply tool filter if configured
			if serverCfg.ToolFilter != nil && !serverCfg.ToolFilter.Includes(mcpTool.Name) {
				continue
			}

			qualifiedName := fmt.Sprintf("mcp__%s__%s", serverName, mcpTool.Name)
			if err := toolRegistry.Register(mcpToolDescriptor(qualifiedName, &mcpTool)); err != nil {
				return fmt.Errorf("failed to register MCP tool %s from server %s: %w", qualifiedName, serverName, err)
			}
			totalTools++
		}
	}

	logger.Info("Discovered MCP tools", "tools", totalTools)
	return nil
}

// buildPromptRegistry creates a prompt registry from config.
// It uses a memory repository with pre-loaded prompt configs from the config layer.
// Returns nil if no prompt configs are loaded.
func buildPromptRegistry(cfg *arenaconfig.Config) (*prompt.Registry, error) {
	if len(cfg.LoadedPromptConfigs) == 0 {
		return nil, nil
	}

	// The prompt configs are held in memory; their fragments are read from
	// files relative to each config's directory.
	memRepo := promptrepo.New()

	// Track task types for duplicate detection
	taskTypeToID := make(map[string]string)
	taskTypeToFile := make(map[string]string)

	// Register each pre-loaded prompt config
	for refID, promptData := range cfg.LoadedPromptConfigs {
		if promptData.Config == nil {
			continue
		}

		// Type assert the config (it was loaded as interface{} to avoid circular import)
		promptConfig, ok := promptData.Config.(*prompt.Config)
		if !ok {
			return nil, fmt.Errorf("prompt config %s (ID: %s) has invalid type", promptData.FilePath, refID)
		}

		// Validate task type is present
		if promptConfig.Spec.TaskType == "" {
			return nil, fmt.Errorf(
				"prompt config %s (ID: %s) is missing required spec.task_type field",
				promptData.FilePath, refID)
		}

		// Check for duplicate task types
		if existingFile, exists := taskTypeToFile[promptConfig.Spec.TaskType]; exists {
			existingID := taskTypeToID[promptConfig.Spec.TaskType]
			return nil, fmt.Errorf(
				"duplicate task_type '%s' found in multiple prompt configs:\n"+
					"  - %s (ID: %s)\n  - %s (ID: %s)\n"+
					"Each task_type must be unique across all prompt configs",
				promptConfig.Spec.TaskType,
				existingFile,
				existingID,
				promptData.FilePath,
				refID,
			)
		}

		// Save prompt to memory repository
		if err := memRepo.Add(promptConfig, promptData.Dir); err != nil {
			return nil, fmt.Errorf("failed to register prompt %s (ID: %s): %w", promptData.FilePath, refID, err)
		}

		taskTypeToFile[promptConfig.Spec.TaskType] = promptData.FilePath
		taskTypeToID[promptConfig.Spec.TaskType] = refID
	}

	registry := prompt.NewRegistryWithRepository(memRepo)

	// Load the static fragments now, as packc compile does: a missing required
	// fragment fails here rather than in every scenario that uses the prompt,
	// and concurrent runs then only read the registry's fragment cache.
	warnings, err := memRepo.LoadFragments(registry)
	if err != nil {
		return nil, fmt.Errorf("loading prompt fragments: %w", err)
	}
	for _, w := range warnings {
		logger.Warn("Prompt fragment not loaded", "detail", w)
	}

	logger.Info("Initialized prompt registry", "configs", len(taskTypeToFile))
	return registry, nil
}

// buildToolRegistry creates a tool registry from config.
// It parses tool files and uses a memory repository with pre-loaded tool descriptors.
// Returns nil if no tools are loaded.
func buildToolRegistry(cfg *arenaconfig.Config) (*tools.Registry, error) {
	// Create memory repository
	memRepo := memory.NewToolRepository()

	// Parse and register each tool from the loaded data
	for _, toolData := range cfg.LoadedTools {
		// Create a temporary registry to parse the tool
		if err := arenaconfig.CheckToolFileModeRunnable(toolData.Data); err != nil {
			return nil, fmt.Errorf("%s: %w", toolData.FilePath, err)
		}
		tempRegistry := tools.NewRegistry()
		if err := tempRegistry.LoadToolFromBytes(toolData.FilePath, toolData.Data); err != nil {
			return nil, fmt.Errorf("failed to parse tool %s: %w", toolData.FilePath, err)
		}

		// Get the parsed tool descriptor(s) from temp registry
		loadedTools := tempRegistry.GetTools()
		for _, tool := range loadedTools {
			// Stop at startup, as for mode: exec, rather than when the model
			// calls a tool no arena executor can run.
			if err := arenaconfig.CheckToolModeRunnable(tool); err != nil {
				return nil, fmt.Errorf("%s: %w", toolData.FilePath, err)
			}
			// Resolve relative file_path references in mock_parts, and the
			// mock_result_file / mock_template_file paths, against the config
			// directory, as every other path in an arena config is.
			resolveMockPartsPaths(tool, cfg.ConfigDir)
			resolveMockFilePaths(tool, cfg.ConfigDir)
			if err := memRepo.SaveTool(tool); err != nil {
				return nil, fmt.Errorf("failed to save tool %s to repository: %w", tool.Name, err)
			}
		}
	}

	// Create registry with memory repository
	toolRegistry := tools.NewRegistryWithRepository(memRepo)

	if len(cfg.LoadedTools) > 0 {
		logger.Info("Initialized tool registry with memory repository", "tools", len(cfg.LoadedTools))
	}

	return toolRegistry, nil
}

// resolveMockPartsPaths resolves relative file_path references in mock_parts
// against the config directory so that tool execution can find the files.
func resolveMockPartsPaths(tool *tools.ToolDescriptor, configDir string) {
	if configDir == "" || len(tool.MockParts) == 0 {
		return
	}
	for i := range tool.MockParts {
		if tool.MockParts[i].Media != nil && tool.MockParts[i].Media.FilePath != nil {
			fp := *tool.MockParts[i].Media.FilePath
			if fp != "" && !filepath.IsAbs(fp) {
				resolved := filepath.Join(configDir, fp)
				tool.MockParts[i].Media.FilePath = &resolved
			}
		}
	}
}

// resolveMockFilePaths roots a tool's relative mock_result_file and
// mock_template_file at the config directory. The runtime reads them as given,
// so left relative they resolved against the working directory and a config
// only ran from its own directory.
func resolveMockFilePaths(tool *tools.ToolDescriptor, configDir string) {
	if configDir == "" {
		return
	}
	paths := []*string{&tool.MockResultFile, &tool.MockTemplateFile}
	for i := range tool.MockOutputs {
		paths = append(paths, &tool.MockOutputs[i].File)
	}
	for _, p := range paths {
		if *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(configDir, *p)
		}
	}
}

// buildMCPRegistry creates an MCP registry from config and registers all static
// MCP servers. Source-backed entries are opened dynamically by mcpSourceScope at
// run/scenario/session boundaries, not registered here.
// Returns nil if no MCP servers are configured.
func buildMCPRegistry(cfg *arenaconfig.Config) (*mcp.RegistryImpl, error) {
	if len(cfg.MCPServers) == 0 {
		return nil, nil
	}
	return arenamcp.NewRegistryFromConfig(cfg)
}

// newConversationExecutor creates the conversation executor with self-play support if enabled.
// The mediaStorage parameter is passed through to turn executors to enable media externalization.
// The providerRegistry is used to reuse providers for selfplay instead of creating duplicates.
// This function stays in engine package as it creates engine-specific types.
//
// Returns a CompositeConversationExecutor that routes between:
// - DefaultConversationExecutor for standard turn-based conversations
// - DuplexConversationExecutor for bidirectional streaming scenarios (duplex mode)
// Also returns the adapter registry for use in batch evaluation enumeration.
func newConversationExecutor(
	cfg *arenaconfig.Config,
	toolRegistry *tools.Registry,
	promptRegistry *prompt.Registry,
	mediaStorage storage.MediaStorageService,
	providerRegistry *providers.Registry,
	evalOrchestrator *EvalOrchestrator,
	providerBinding evals.ProviderBinding,
) (ConversationExecutor, *adapters.Registry, error) {
	// Build turn executors (always needed, even without self-play)
	pipelineExecutor := turnexecutors.NewPipelineExecutor(toolRegistry, mediaStorage)
	pipelineExecutor.SetProviderBinding(providerBinding)
	if evalOrchestrator != nil {
		pipelineExecutor.SetInferenceRegistry(evalOrchestrator.inferenceRegistry)
	}
	scriptedExecutor := turnexecutors.NewScriptedExecutor(pipelineExecutor)

	// Build self-play components if enabled
	var selfPlayExecutor *turnexecutors.SelfPlayExecutor
	var selfPlayRegistry *selfplay.Registry

	if cfg.SelfPlay != nil && cfg.SelfPlay.IsEnabled() {
		var err error
		selfPlayRegistry, selfPlayExecutor, err = buildSelfPlayComponents(cfg, pipelineExecutor, providerRegistry)
		if err != nil {
			return nil, nil, err
		}
	}

	// Build default conversation executor
	defaultExecutor := NewDefaultConversationExecutor(
		scriptedExecutor,
		selfPlayExecutor,
		selfPlayRegistry,
		promptRegistry,
		evalOrchestrator,
	)

	// Build duplex conversation executor
	duplexExecutor := NewDuplexConversationExecutor(
		selfPlayRegistry,
		promptRegistry,
		toolRegistry,
		mediaStorage,
		evalOrchestrator,
	)

	// Build eval conversation executor components
	evalExecutor, adapterRegistry := buildEvalExecutor(promptRegistry, providerRegistry, evalOrchestrator)

	// Return composite executor that routes based on scenario configuration
	return NewCompositeConversationExecutor(defaultExecutor, duplexExecutor, evalExecutor), adapterRegistry, nil
}

// buildEvalOrchestrator creates an EvalOrchestrator from the arena
// config plus (optionally) a loaded compiled pack. Eval defs are
// collected from three sources, in this priority order:
//
//  1. The compiled pack's prompt-level evals (override pack-level by ID)
//  2. The compiled pack's pack-level evals
//  3. The arena config's top-level pack_evals: block — this lets evals
//     run during arena testing the same way they would after packc
//     compilation, closing the "can't test pack evals without compiling"
//     gap.
//
// The same handler registry validates all of them.
func buildEvalOrchestrator(
	cfg *arenaconfig.Config, skipEvals bool, evalTypeFilter []string,
) (*EvalOrchestrator, error) {
	allDefs, packID := collectAllEvalDefs(cfg)

	if len(allDefs) == 0 && !skipEvals {
		return nil, nil
	}

	// Create registry with default handlers (registered via init() in handlers package)
	registry := evals.NewEvalTypeRegistry()
	registerExecEvals(registry, cfg)

	// Structural checks on the defs the arena config declares (ids, trigger,
	// sample_percentage, metric name/type/range/labels). A loaded compiled
	// pack's defs are not checked here: the runtime runs them as they are, and
	// rejecting a pack it accepts would be Arena-only strictness.
	if defErrs := evals.ValidateEvals(cfg.PackEvals, "pack_evals"); len(defErrs) > 0 {
		return nil, fmt.Errorf("invalid pack_evals:\n  %s", strings.Join(defErrs, "\n  "))
	}

	// Validate that all eval types have registered handlers
	if typeErrs := evals.ValidateEvalTypes(allDefs, registry); len(typeErrs) > 0 {
		return nil, fmt.Errorf("unknown eval types:\n  %s", strings.Join(typeErrs, "\n  "))
	}

	return NewEvalOrchestrator(registry, allDefs, skipEvals, evalTypeFilter, packID), nil
}

// registerExecEvals registers each runtime.evals binding as an eval type
// backed by a host-side program: the program reads the eval request as JSON
// on stdin and writes {score, detail, data} to stdout. Arena runs it on the
// host, never inside a sandbox, so the agent cannot see the harness.
func registerExecEvals(registry *evals.EvalTypeRegistry, cfg *arenaconfig.Config) {
	if cfg == nil || cfg.Runtime == nil {
		return
	}
	for typeName, binding := range cfg.Runtime.Evals {
		if binding == nil {
			continue
		}
		registry.Register(handlers.NewExecEvalHandler(&handlers.ExecEvalConfig{
			TypeName:  typeName,
			Command:   resolveEvalCommand(cfg.ConfigDir, binding.Command),
			Args:      binding.Args,
			Env:       binding.Env,
			TimeoutMs: binding.TimeoutMs,
		}))
	}
}

// resolveEvalCommand resolves a relative eval command path (one containing a
// path separator, like evals/score.py) against the config directory, so a
// kit runs from anywhere. A bare name (python3) is left for PATH lookup.
func resolveEvalCommand(configDir, command string) string {
	if configDir == "" || filepath.IsAbs(command) || !strings.ContainsRune(command, filepath.Separator) {
		return command
	}
	return filepath.Join(configDir, command)
}

// collectAllEvalDefs merges eval definitions from a loaded compiled
// pack (when present) with the arena config's pack_evals block. This
// lets arena fire pack-level evals during testing without going
// through a packc compile step first.
//
// Returns (defs, packID). packID is empty when no compiled pack is
// loaded — orchestrator code that emits pack-id-tagged events can
// fall back to a sensible default.
func collectAllEvalDefs(cfg *arenaconfig.Config) (defs []evals.EvalDef, packID string) {
	if cfg.LoadedPack != nil {
		pack := cfg.LoadedPack
		// The generated pack types hold evals as pointers; ResolveEvals works
		// on values, so flatten both sides through evals.Values.
		defs = evals.Values(pack.Evals)
		// Prompt-level evals override pack-level by ID.
		for _, pp := range pack.Prompts {
			if len(pp.Evals) > 0 {
				defs = evals.ResolveEvals(defs, evals.Values(pp.Evals))
			}
		}
		packID = pack.ID
	}
	// Arena-config pack_evals merge in: they're authored at the same
	// layer the pack would publish them from. ResolveEvals dedups by
	// ID, so authoring an eval in both places (rare) keeps the latter.
	if len(cfg.PackEvals) > 0 {
		defs = evals.ResolveEvals(defs, cfg.PackEvals)
	}
	return defs, packID
}

// buildEvalOnlyOrchestrator creates a EvalOrchestrator with an empty defs list and a fresh registry.
// This is used in eval mode (no pack) so that RunAssertionsAsEvals and
// RunAssertionsAsConversationResults can dispatch ad-hoc assertion configs.
func buildEvalOnlyOrchestrator() *EvalOrchestrator {
	registry := evals.NewEvalTypeRegistry()
	return NewEvalOrchestrator(registry, nil, false, nil, "")
}

// buildEvalExecutor creates the eval conversation executor with required registries.
// Returns both the executor and the adapter registry (for use in batch enumeration).
func buildEvalExecutor(
	promptRegistry *prompt.Registry,
	providerRegistry *providers.Registry,
	evalOrchestrator *EvalOrchestrator,
) (*EvalConversationExecutor, *adapters.Registry) {
	// Import adapters and assertions packages
	// We need to do this here to avoid circular dependencies
	adapterRegistry := adapters.NewRegistry()

	return NewEvalConversationExecutor(
		adapterRegistry,
		promptRegistry,
		providerRegistry,
		evalOrchestrator,
	), adapterRegistry
}

// buildSelfPlayComponents creates the self-play registry and executor.
func buildSelfPlayComponents(
	cfg *arenaconfig.Config,
	pipelineExecutor *turnexecutors.PipelineExecutor,
	mainProviderRegistry *providers.Registry,
) (*selfplay.Registry, *turnexecutors.SelfPlayExecutor, error) {
	// Build self-play provider registry and role mapping
	// Self-play roles now reference providers from the main provider list
	selfPlayProviderRegistry := providers.NewRegistry()
	selfPlayProviderMap := make(map[string]string) // roleID -> providerID

	for _, role := range cfg.SelfPlay.Roles {
		// Look up the provider config to validate it exists
		provider, exists := cfg.LoadedProviders[role.Provider]
		if !exists {
			return nil, nil, fmt.Errorf("self-play role %s references unknown provider %s", role.ID, role.Provider)
		}

		// Reuse provider from main registry instead of creating a duplicate.
		// Selfplay-role providers are always loaded regardless of the
		// --provider run-matrix filter (see buildProviderRegistry); if
		// they're missing here it's a real config error.
		providerImpl, found := mainProviderRegistry.Get(provider.ID)
		if !found {
			return nil, nil, fmt.Errorf("self-play role %s: provider %s not found in main registry", role.ID, role.Provider)
		}
		selfPlayProviderRegistry.Register(providerImpl)

		// Map role ID to provider ID for self-play registry
		selfPlayProviderMap[role.ID] = provider.ID
	}

	// Initialize self-play registry
	selfPlayRegistry := selfplay.NewRegistry(
		selfPlayProviderRegistry,
		selfPlayProviderMap,
		cfg.LoadedPersonas,
		cfg.SelfPlay.Roles,
	)

	logger.Info("Initialized self-play registry", "roles", len(cfg.SelfPlay.Roles), "personas", len(cfg.LoadedPersonas))

	// Build self-play executor - registry implements Provider interface directly
	selfPlayExecutor := turnexecutors.NewSelfPlayExecutor(pipelineExecutor, selfPlayRegistry)

	return selfPlayRegistry, selfPlayExecutor, nil
}

// buildStateStore creates a StateStore from configuration.
// Always returns a StateStore - defaults to ArenaStateStore if not configured.
// ArenaStateStore is used by default for Arena testing to capture telemetry
// (validation results, turn metrics, costs) for analysis.
func buildStateStore(cfg *arenaconfig.Config) (runtimestore.Store, error) {
	if cfg.StateStore == nil || cfg.StateStore.Type == "" || cfg.StateStore.Type == "memory" {
		// Default to ArenaStateStore for telemetry capture
		return statestore.NewArenaStateStore(), nil
	}

	switch cfg.StateStore.Type {
	case "redis":
		if cfg.StateStore.Redis == nil {
			return nil, fmt.Errorf("redis configuration is required when type is 'redis'")
		}

		// Create Redis client
		client := redis.NewClient(&redis.Options{
			Addr:     cfg.StateStore.Redis.Address,
			Password: cfg.StateStore.Redis.Password,
			DB:       cfg.StateStore.Redis.Database,
		})

		// Parse TTL if specified
		var opts []runtimestore.RedisOption
		if cfg.StateStore.Redis.TTL != "" {
			ttl, err := time.ParseDuration(cfg.StateStore.Redis.TTL)
			if err != nil {
				return nil, fmt.Errorf("invalid TTL duration %q: %w", cfg.StateStore.Redis.TTL, err)
			}
			opts = append(opts, runtimestore.WithTTL(ttl))
		}

		// Set prefix if specified
		if cfg.StateStore.Redis.Prefix != "" {
			opts = append(opts, runtimestore.WithPrefix(cfg.StateStore.Redis.Prefix))
		}

		return runtimestore.NewRedisStore(client, opts...), nil

	default:
		return nil, fmt.Errorf("unsupported state store type: %s", cfg.StateStore.Type)
	}
}

// discoverSkills discovers the config's skills and builds the engine's skills
// executor. The runtime's skills capability offers the skill tools and runs
// them on it; nothing is registered on the tool registry.
func discoverSkills(cfg *arenaconfig.Config, toolRegistry *tools.Registry) (*SkillsFactory, error) {
	if len(cfg.LoadedSkillSources) == 0 {
		return nil, nil
	}

	// Discover skills
	reg := skills.NewRegistry()
	if err := reg.Discover(cfg.SkillSources()); err != nil {
		return nil, fmt.Errorf("skills discovery: %w", err)
	}

	// Create executor (no selector, no pack tool ceiling in arena).
	//
	// ConfigDir must be absolute. The executor decides whether a workflow
	// state's skills glob matches by taking filepath.Rel(ConfigDir, skill.Path),
	// and the loader has already resolved every skill source to an absolute
	// path. ResolveConfigDir returns filepath.Dir of the config path, which is
	// "." for the usual `promptarena run` from an example directory — and
	// filepath.Rel cannot relate "." to an absolute path, so it errors, the
	// executor falls back to the raw absolute skill path, and a glob like
	// "skills/billing/*" never matches. Every state-scoped skill then reports
	// "not available in the current state".
	//
	// The loader anchors both sides at filepath.Abs for the same reason when it
	// validates skill source containment; this is the other half of that.
	skillsConfigDir := cfg.ConfigDir
	if abs, err := filepath.Abs(skillsConfigDir); err == nil {
		skillsConfigDir = abs
	}
	packTools := packToolNames(cfg, toolRegistry)

	execCfg := skills.ExecutorConfig{
		Registry:  reg,
		ConfigDir: skillsConfigDir,
		PackTools: packTools,
	}

	// One executor for the whole engine. From v2.3.0 it holds no conversation
	// state — each run owns a skills.ActiveSet and carries it on its context —
	// so sharing it is safe and a skill activated in one run cannot grant its
	// tools in another.
	executor := skills.NewExecutor(execCfg)

	logger.Info("Discovered skills", "count", len(reg.List()), "preloaded", len(reg.PreloadedSkills()))
	return &SkillsFactory{executor: executor, catalog: reg}, nil
}

// a2aInitTimeout is the timeout for discovering and registering A2A agent tools.
const a2aInitTimeout = 30 * time.Second

// a2aRunningServer tracks a started A2A server (mock or remote) and its URL.
type a2aRunningServer struct {
	server *a2amock.A2AServer // nil for remote servers
	url    string
	// clientOpts holds extra client options for remote servers (auth, headers).
	clientOpts []a2a.ClientOption
	// skillFilter controls which skills from this agent are exposed.
	skillFilter *tools.A2ASkillFilter
	// auth, headers, headersFromEnv are stored so they can be threaded into
	// each tool descriptor's A2AConfig (used by the executor at call time).
	auth           *tools.A2AAuthConfig
	headers        map[string]string
	headersFromEnv []string
	timeoutMs      int
	// configIndex is the index into the config.A2AAgents slice so the
	// discovered card can be written back for report rendering.
	configIndex int
	isRemote    bool
}

// startAndRegisterA2AAgents starts mock A2A servers (or connects to remote ones)
// from config, discovers their tools, and registers them in the tool registry.
// Returns a cleanup function that shuts down all mock servers.
func startAndRegisterA2AAgents(cfg *arenaconfig.Config, toolRegistry *tools.Registry) (func(), error) {
	if len(cfg.A2AAgents) == 0 {
		return nil, nil
	}

	servers, cleanup, err := startA2AServers(cfg.A2AAgents)
	if err != nil {
		return nil, err
	}

	toolRegistry.RegisterExecutor(a2a.NewExecutor())

	totalTools, err := discoverAndRegisterA2ATools(servers, toolRegistry, cfg.A2AAgents)
	if err != nil {
		cleanup()
		return nil, err
	}

	if totalTools > 0 {
		logger.Info("Discovered A2A tools", "tools", totalTools, "agents", len(servers))
	}

	return cleanup, nil
}

// startA2AServers starts mock A2A servers for local agents or resolves remote agents.
func startA2AServers(agents []arenaconfig.A2AAgentConfig) ([]a2aRunningServer, func(), error) {
	var servers []a2aRunningServer
	cleanup := func() {
		for _, s := range servers {
			if s.server != nil {
				s.server.Close()
			}
		}
	}

	for i := range agents {
		agentCfg := &agents[i]
		if agentCfg.URL != "" {
			// Remote A2A server
			rs, err := buildRemoteA2AServer(agentCfg)
			if err != nil {
				cleanup()
				return nil, nil, fmt.Errorf("failed to configure remote A2A agent %q: %w", agentCfg.Name, err)
			}
			rs.configIndex = i
			rs.isRemote = true
			servers = append(servers, rs)
		} else {
			// Local mock A2A server
			mockCfg := buildA2AMockConfig(agentCfg)
			opts := a2amock.OptionsFromConfig(mockCfg)
			server := a2amock.NewA2AServer(&mockCfg.Card, opts...)
			url, err := server.Start()
			if err != nil {
				cleanup()
				return nil, nil, fmt.Errorf("failed to start A2A mock server %q: %w", agentCfg.Name, err)
			}
			servers = append(servers, a2aRunningServer{server: server, url: url})
		}
	}

	return servers, cleanup, nil
}

// buildRemoteA2AServer creates an a2aRunningServer for a remote A2A agent.
func buildRemoteA2AServer(agentCfg *arenaconfig.A2AAgentConfig) (a2aRunningServer, error) {
	rs := a2aRunningServer{url: agentCfg.URL}

	if opt := resolveA2AAuth(agentCfg.Auth); opt != nil {
		rs.clientOpts = append(rs.clientOpts, opt)
	}

	headerOpt, err := resolveA2AHeaders(agentCfg.Headers, agentCfg.HeadersFromEnv)
	if err != nil {
		return rs, err
	}
	if headerOpt != nil {
		rs.clientOpts = append(rs.clientOpts, headerOpt)
	}

	if agentCfg.SkillFilter != nil {
		rs.skillFilter = &tools.A2ASkillFilter{
			Allowlist: agentCfg.SkillFilter.Allowlist,
			Blocklist: agentCfg.SkillFilter.Blocklist,
		}
	}

	// Store auth/header config so discoverAndRegisterA2ATools can thread
	// them into each tool descriptor's A2AConfig for the executor.
	if agentCfg.Auth != nil {
		token := agentCfg.Auth.Token
		if token == "" && agentCfg.Auth.TokenEnv != "" {
			token = os.Getenv(agentCfg.Auth.TokenEnv)
		}
		rs.auth = &tools.A2AAuthConfig{
			Scheme:   agentCfg.Auth.Scheme,
			Token:    token,
			TokenEnv: agentCfg.Auth.TokenEnv,
		}
	}
	rs.headers = agentCfg.Headers
	rs.headersFromEnv = agentCfg.HeadersFromEnv
	rs.timeoutMs = agentCfg.TimeoutMs

	return rs, nil
}

// resolveA2AAuth builds a WithAuth client option from the auth config.
// Returns nil if no auth is configured or the token is empty.
func resolveA2AAuth(auth *arenaconfig.A2AAuthConfig) a2a.ClientOption {
	if auth == nil {
		return nil
	}
	token := auth.Token
	if auth.TokenEnv != "" {
		token = os.Getenv(auth.TokenEnv)
	}
	if token == "" {
		return nil
	}
	scheme := auth.Scheme
	if scheme == "" {
		scheme = "Bearer"
	}
	return a2a.WithAuth(scheme, token)
}

// resolveA2AHeaders merges static headers and env-derived headers into a
// WithHeaders client option. Returns nil if no headers are configured.
func resolveA2AHeaders(
	static map[string]string,
	fromEnv []string,
) (a2a.ClientOption, error) {
	headers := make(map[string]string, len(static))
	for k, v := range static {
		headers[k] = v
	}
	for _, spec := range fromEnv {
		name, envVar, ok := strings.Cut(spec, "=")
		if !ok {
			return nil, fmt.Errorf("invalid headers_from_env format %q (expected Header-Name=ENV_VAR)", spec)
		}
		if val := os.Getenv(envVar); val != "" {
			headers[name] = val
		}
	}
	if len(headers) == 0 {
		return nil, nil
	}
	return a2a.WithHeaders(headers), nil
}

// buildA2AMockConfig converts an A2AAgentConfig to a mock.AgentConfig.
func buildA2AMockConfig(agentCfg *arenaconfig.A2AAgentConfig) *a2amock.AgentConfig {
	card := a2a.AgentCard{
		Name:               agentCfg.Card.Name,
		Description:        agentCfg.Card.Description,
		DefaultInputModes:  []string{"text/plain"},
		DefaultOutputModes: []string{"text/plain"},
	}
	for _, skill := range agentCfg.Card.Skills {
		card.Skills = append(card.Skills, a2a.AgentSkill{
			ID:          skill.ID,
			Name:        skill.Name,
			Description: skill.Description,
			Tags:        skill.Tags,
		})
	}

	mockCfg := &a2amock.AgentConfig{Name: agentCfg.Name, Card: card}
	for _, rule := range agentCfg.Responses {
		mockRule := a2amock.RuleConfig{Skill: rule.Skill, Error: rule.Error}
		if rule.Match != nil {
			mockRule.Match = &a2amock.MatchConfig{
				Contains: rule.Match.Contains,
				Regex:    rule.Match.Regex,
			}
		}
		if rule.Response != nil {
			mockRule.Response = &a2amock.ResponseConfig{}
			for _, part := range rule.Response.Parts {
				mockRule.Response.Parts = append(mockRule.Response.Parts, a2amock.PartConfig{
					Text: part.Text,
				})
			}
		}
		mockCfg.Responses = append(mockCfg.Responses, mockRule)
	}
	return mockCfg
}

// discoverAndRegisterA2ATools discovers tools from running A2A servers and registers them.
// For remote agents, it also populates the corresponding arenaconfig.A2AAgentConfig.Card fields
// so that the report renderer can display agent card metadata.
func discoverAndRegisterA2ATools(
	servers []a2aRunningServer, toolRegistry *tools.Registry, agents []arenaconfig.A2AAgentConfig,
) (int, error) {
	initCtx, cancel := context.WithTimeout(context.Background(), a2aInitTimeout)
	defer cancel()

	totalTools := 0
	for _, s := range servers {
		client := a2a.NewClient(s.url, s.clientOpts...)

		// For remote agents, discover the card and populate the config so
		// the report renderer can display agent metadata.
		if s.isRemote {
			card, err := client.Discover(initCtx)
			if err != nil {
				return 0, fmt.Errorf("failed to discover A2A agent at %s: %w", s.url, err)
			}
			populateConfigCard(&agents[s.configIndex], card)
		}

		cfg := &tools.A2AConfig{
			AgentURL:       s.url,
			SkillFilter:    s.skillFilter,
			Auth:           s.auth,
			Headers:        s.headers,
			HeadersFromEnv: s.headersFromEnv,
			TimeoutMs:      s.timeoutMs,
		}
		bridge := a2a.NewToolBridgeWithConfig(client, cfg)

		descriptors, err := bridge.RegisterAgent(initCtx)
		if err != nil {
			return 0, fmt.Errorf("failed to register A2A agent tools from %s: %w", s.url, err)
		}
		for _, td := range descriptors {
			if err := toolRegistry.Register(td); err != nil {
				return 0, fmt.Errorf("failed to register A2A tool %s: %w", td.Name, err)
			}
			totalTools++
		}
	}
	return totalTools, nil
}

// populateConfigCard writes discovered agent card data back into the config
// so the report renderer can display agent metadata for remote agents.
func populateConfigCard(agentCfg *arenaconfig.A2AAgentConfig, card *a2a.AgentCard) {
	if agentCfg.Card.Name == "" {
		agentCfg.Card.Name = card.Name
	}
	if agentCfg.Card.Description == "" {
		agentCfg.Card.Description = card.Description
	}
	if len(agentCfg.Card.Skills) == 0 && len(card.Skills) > 0 {
		agentCfg.Card.Skills = make([]arenaconfig.A2ASkillConfig, len(card.Skills))
		for i := range card.Skills {
			skill := &card.Skills[i]
			agentCfg.Card.Skills[i] = arenaconfig.A2ASkillConfig{
				ID:          skill.ID,
				Name:        skill.Name,
				Description: skill.Description,
				Tags:        skill.Tags,
			}
		}
	}
}

// setReplayMediaStorage hands the run's media storage to each replay provider,
// so the storage references in the arena output it replays (stored audio)
// resolve through the same store that wrote them. Other providers are left
// without one: Arena externalizes media for its own results, and a provider
// that resolved those references would send the model a local file location.
func setReplayMediaStorage(
	registry *providers.Registry, cfg *arenaconfig.Config, store storage.MediaStorageService,
) {
	if registry == nil || store == nil {
		return
	}
	for _, id := range registry.List() {
		pc := cfg.LoadedProviders[id]
		if pc == nil || pc.Type != "replay" {
			continue
		}
		p, ok := registry.Get(id)
		if !ok {
			continue
		}
		if c, ok := p.(providers.MediaStorageConfigurable); ok {
			c.SetMediaStorageService(store)
		}
	}
}
