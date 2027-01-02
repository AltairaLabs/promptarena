// Package engine orchestrates test execution across scenarios, providers, and configurations.
//
// The engine package is the core execution layer of the Arena testing tool. It manages:
//   - Conversation lifecycle and message flow
//   - Provider and model configuration
//   - Telemetry and metrics collection
//   - Result aggregation and validation
//   - Concurrent test execution across multiple scenarios
//
// Key types:
//   - Engine: Main orchestration struct that executes test runs
//   - RunResult: Contains execution results, metrics, and conversation history
//   - RunFilters: Filters for selective test execution
//
// Example usage:
//
//	eng, _ := engine.NewEngine(cfg, providerRegistry, promptRegistry)
//	results, _ := eng.Execute(ctx, filters)
//	for _, result := range results {
//	    fmt.Printf("Scenario %s: %s\n", result.ScenarioID, result.Status)
//	}
package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"go.opentelemetry.io/otel/trace"

	"github.com/AltairaLabs/promptarena/v2/arena/adapters"
	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/artifacts"
	arenaaudio "github.com/AltairaLabs/promptarena/v2/arena/audio"
	"github.com/AltairaLabs/promptarena/v2/arena/mcpsource"
	"github.com/AltairaLabs/promptarena/v2/arena/selfplay"
	arenastore "github.com/AltairaLabs/promptarena/v2/arena/statestore"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/hooks"
	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/mcp"
	"github.com/AltairaLabs/PromptKit/runtime/v2/memory"
	"github.com/AltairaLabs/PromptKit/runtime/v2/metrics"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"
	"github.com/AltairaLabs/PromptKit/runtime/v2/statestore"
	"github.com/AltairaLabs/PromptKit/runtime/v2/storage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/storage/local"
	"github.com/AltairaLabs/PromptKit/runtime/v2/telemetry"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/toolset"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

// Default directory names for output.
const (
	defaultRecordingsDir = "recordings"
)

// Engine manages the execution of prompt testing scenarios across multiple
// providers, regions, and configurations. It coordinates conversation execution,
// tool calling, validation, and result collection.
//
// The engine supports both scripted conversations and self-play mode where
// an LLM simulates user behavior. It handles provider initialization, concurrent
// execution, and comprehensive result tracking including costs and tool usage.
type Engine struct {
	config               *arenaconfig.Config
	providerRegistry     *providers.Registry // Registry for looking up providers by ID
	promptRegistry       *prompt.Registry
	mcpRegistry          *mcp.RegistryImpl           // Registry for MCP servers
	stateStore           statestore.Store            // State store for conversation persistence (always enabled)
	mediaStorage         storage.MediaStorageService // Media storage for externalization (always enabled)
	scenarios            map[string]*arenaconfig.Scenario
	evals                map[string]*arenaconfig.Eval
	providers            map[string]*config.Provider
	personas             map[string]*arenaconfig.UserPersonaPack
	conversationExecutor ConversationExecutor
	toolRegistry         *tools.Registry              // Tool descriptors and executors (workflow driver)
	adapterRegistry      *adapters.Registry           // Registry for recording adapters (used for eval enumeration)
	eventBus             events.Bus                   // Optional event bus for runtime/TUI events
	eventStore           events.EventStore            // Optional event store for session recording
	otelListener         *telemetry.OTelEventListener // Optional OTel listener for distributed tracing
	recordingDir         string                       // Directory where session recordings are stored
	a2aCleanup           func()                       // Cleanup function for mock A2A servers
	evalOrchestrator     *EvalOrchestrator            // Orchestrates eval and assertion execution during runs
	workflowSpec         *workflow.Spec               // Optional workflow spec (set if config.WorkflowSpec != nil)
	workflowTransExec    *workflowTransitionExecutor  // Optional transition executor (set if config.WorkflowSpec != nil)
	// promptCallProviders maps a prompt task to the provider its named key
	// binds to (RFC 0017), resolved once by initPromptProviders. A task
	// absent here runs on the run's provider.
	promptCallProviders map[string]providers.Provider
	skillsFactory       *SkillsFactory              // Optional — set when skills are configured
	memoryStore         *memory.InMemoryStore       // Optional memory store (set if config.Memory != nil)
	recordingConfig     *stage.RecordingStageConfig // Optional — enables RecordingStage in pipelines
	audioMonitorOpts    *arenaaudio.Options         // Optional — enables audio monitoring on duplex runs
	audioMonitorHooks   []AudioMonitorHook          // Subscribers fired when a per-run AudioRouter is built
	audioMonitorMu      sync.RWMutex                // Guards audioMonitorHooks
	runCompletedHooks   []RunCompletedHook          // Subscribers fired when each run finishes
	trialsSkippedHooks  []TrialsSkippedHook         // Subscribers fired when a trial budget skips trials
	quietOnce           sync.Once                   // Builds quietOrch on first RunCheck
	quietOrch           *EvalOrchestrator           // evalOrchestrator without eval events, for RunCheck
	runCompletedMu      sync.RWMutex                // Guards runCompletedHooks and trialsSkippedHooks
	sessionHooks        *hooks.Registry             // Optional — fires SessionHook lifecycle per run
	runGuards           RunGuards                   // Limits ExecuteRuns stops at (SetRunGuards)
	runStop             *RunStop                    // Why the last ExecuteRuns stopped early, if it did
	outputDir           string                      // Resolved report output dir; exposes per-run artifacts base
	artifactStore       artifacts.Store             // Persists per-run report artifacts (default: local backend)
	// mockProviderMode records that EnableMockProviderMode replaced every
	// provider with a mock. Mocks claim every capability, so capability
	// questions (see VoiceProviderIDs) must not take their word for it.
	mockProviderMode bool
	// realVoiceProviderIDs is the voice-capable set as reported by the REAL
	// providers, captured before mocks replaced them. Meaningful only when
	// mockProviderMode is set.
	realVoiceProviderIDs []string
	// mcpSourceScope manages source-backed MCP entries at run/scenario/session scopes.
	mcpSourceScope  *mcpSourceScope
	mcpConfig       []config.MCPServerConfig   // Source-backed MCP entries, re-read at each scope boundary
	mcpSkillSources []prompt.SkillSourceConfig // Skill sources to mount into source-backed MCP servers
	// catalog is the tool catalog a run's toolset computes from, built by
	// toolCatalog on first use. A catalog never changes; one of the MCP servers
	// changing its tools puts a new one here for later runs (mcpToolsChanged).
	// catalogMu guards it and the two fields below.
	catalogMu sync.Mutex
	catalog   *toolset.Catalog
	// mcpChanged holds, by server, the tools of each MCP server that changed
	// its list, in place of those the tool registry has for it.
	mcpChanged map[string][]*tools.ToolDescriptor
	// mcpWatchers are the runs in progress, told of such changes.
	mcpWatchers map[*runTools]*events.Emitter
}

// AudioMonitorHook is invoked when the engine constructs a per-run AudioRouter.
// Hooks can use the router to attach additional consumers (web SSE relay, TUI
// level meter). The router lifecycle is the run; hooks must not retain the
// pointer after the corresponding run completes and must not call Close (the
// engine owns lifecycle).
//
// runID is the unique identifier for this run; rate is the canonical sample
// rate of the router.
type AudioMonitorHook func(runID string, router *arenaaudio.AudioRouter, rate int)

// RegisterAudioMonitorHook registers a callback fired whenever the engine
// constructs an AudioRouter for a run. Multiple hooks can be registered;
// each fires in registration order. Nil hooks are ignored.
//
// Hooks should treat the router as borrowed — Subscribe / SubscribeRMS as
// needed for the run's duration, but never call Close. Hook panics propagate
// to the goroutine running the run; treat hook bodies as application code
// and recover internally if needed.
func (e *Engine) RegisterAudioMonitorHook(hook AudioMonitorHook) {
	if hook == nil {
		return
	}
	e.audioMonitorMu.Lock()
	e.audioMonitorHooks = append(e.audioMonitorHooks, hook)
	e.audioMonitorMu.Unlock()
}

// fireAudioMonitorHooks invokes all registered hooks in registration order.
// The slice is snapshotted under the lock so a hook that registers another
// hook does not race or deadlock with iteration.
func (e *Engine) fireAudioMonitorHooks(runID string, router *arenaaudio.AudioRouter, rate int) {
	e.audioMonitorMu.RLock()
	audioHooks := make([]AudioMonitorHook, len(e.audioMonitorHooks))
	copy(audioHooks, e.audioMonitorHooks)
	e.audioMonitorMu.RUnlock()
	for _, h := range audioHooks {
		h(runID, router, rate)
	}
}

// RunCompletedHook fires after each individual run finishes (success or
// failure). Used by the web server to persist completed runs to disk as
// soon as they're done, so killing the server mid-batch doesn't strand
// completed runs in the in-memory state store with no on-disk record.
//
// runID is the identifier of the run that just completed. err is the
// run's error, or nil on success. Hooks should not retain runID across
// calls — the next run uses a fresh ID.
type RunCompletedHook func(runID string, err error)

// RegisterRunCompletedHook registers a callback fired after each run
// in ExecuteRuns completes. Multiple hooks are supported and fire in
// registration order. Nil hooks are ignored. Hook panics propagate to
// the worker goroutine; treat hook bodies as application code.
func (e *Engine) RegisterRunCompletedHook(hook RunCompletedHook) {
	if hook == nil {
		return
	}
	e.runCompletedMu.Lock()
	e.runCompletedHooks = append(e.runCompletedHooks, hook)
	e.runCompletedMu.Unlock()
}

func (e *Engine) fireRunCompletedHooks(runID string, err error) {
	e.runCompletedMu.RLock()
	runHooks := make([]RunCompletedHook, len(e.runCompletedHooks))
	copy(runHooks, e.runCompletedHooks)
	e.runCompletedMu.RUnlock()
	for _, h := range runHooks {
		h(runID, err)
	}
}

// WithSessionHooks configures session lifecycle hooks on the Engine.
// When set, the engine fires OnSessionStart before the first turn,
// OnSessionUpdate after each turn, and OnSessionEnd after the conversation
// completes. A nil registry is a no-op — no hooks are fired.
func (e *Engine) WithSessionHooks(reg *hooks.Registry) {
	e.sessionHooks = reg
}

// outputDirPerm is the permission for engine-created output directories.
const outputDirPerm = 0o750

// WithOutputDir sets the resolved report output directory so the engine can
// expose each run's artifacts base (<outputDir>/artifacts/<runID>) to hooks
// via SessionEvent metadata. A nil/empty dir disables artifacts-base exposure.
func (e *Engine) WithOutputDir(dir string) {
	e.outputDir = dir
}

// WithArtifactStore sets the backend that persists per-run report artifacts.
// Defaults to the local backend (bytes left in place) when unset.
func (e *Engine) WithArtifactStore(s artifacts.Store) {
	e.artifactStore = s
}

// sessionEventMetadata returns the per-event metadata map injected into every
// SessionEvent fired by the engine. It includes the run's tool registry so that
// SessionHook implementations (e.g. tool_exec eval) can access registered tools.
func (e *Engine) sessionEventMetadata(runCtx context.Context, runID string) map[string]any {
	registry := e.toolRegistry
	if own := evalToolsFromContext(runCtx); own != nil {
		registry = own
	}
	meta := map[string]any{
		toolRegistryMetadataKey: registry,
	}
	// Surface this run's open sandbox container IDs (keyed by server name) so
	// session hooks can reach the sandbox — e.g. a workspace-capture hook running
	// `docker cp`. The IDs come from the per-run MCP scope via the run context.
	if cids := sandboxContainerIDsFromContext(runCtx); len(cids) > 0 {
		meta["sandbox_containers"] = cids
	}
	// Extra published sandbox ports (server → container port → host URL), so
	// hooks can reach services the agent started inside the sandbox.
	if ports := sandboxPortsFromContext(runCtx); len(ports) > 0 {
		meta["sandbox_ports"] = ports
	}
	// Expose this run's artifacts directory — the base path, owned by Arena from
	// config (<outDir>/artifacts/<runID>). Hooks write their outputs here and
	// record only relative filenames; the report links <base>/<filename>. Arena
	// creates the dir so hooks don't have to know the output layout.
	if dir := e.runArtifactsDir(runID); dir != "" {
		meta["artifacts_dir"] = dir
	}
	return meta
}

// runArtifactsDir returns this run's artifacts directory
// (<outDir>/artifacts/<runID>), creating it. Empty when there is no output
// directory or it cannot be created.
func (e *Engine) runArtifactsDir(runID string) string {
	if e.outputDir == "" || runID == "" {
		return ""
	}
	dir := filepath.Join(e.outputDir, "artifacts", runID)
	if err := os.MkdirAll(dir, outputDirPerm); err != nil {
		return ""
	}
	return dir
}

// NewEngineFromConfigFile creates a new simulation engine from a configuration file.
// It loads the configuration, validates it, initializes all registries,
// and sets up the execution pipeline for conversation testing.
//
// The configuration file is loaded along with all referenced resources
// (scenarios, providers, tools, personas), making the Config object
// fully self-contained.
//
// This constructor performs all necessary initialization steps in the correct order:
// 1. Load and validate configuration from file (including all referenced resources)
// 2. Build registries from loaded resources
// 3. Initialize executors (turn, conversation, self-play if enabled)
// 4. Create Engine with all components
//
// Note: Logger verbosity should be configured at application startup, not here.
// This function does not modify global logger settings.
//
// Parameters:
//   - configPath: Path to the arena.yaml configuration file
//
// Returns an initialized Engine ready for test execution, or an error if:
//   - Configuration file cannot be read or parsed
//   - Configuration validation fails
//   - Any resource file cannot be loaded
//   - Provider type is unsupported
func NewEngineFromConfigFile(configPath string) (*Engine, error) {
	// Load configuration from file (including all referenced resources)
	cfg, err := arenaconfig.LoadConfig(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load configuration: %w", err)
	}

	return NewEngineFromConfig(cfg)
}

// NewEngineFromConfig creates a new Engine from a pre-loaded configuration.
// This allows CLI or programmatic callers to modify the config before engine creation.
// providerFilter limits which providers have credentials resolved; nil or empty
// means all providers are initialized.
func NewEngineFromConfig(cfg *arenaconfig.Config, providerFilter ...string) (*Engine, error) {
	if err := cfg.ValidateClients(); err != nil {
		return nil, err
	}
	if err := cfg.ValidateSeedPosts(); err != nil {
		return nil, err
	}

	// Build registries and executors from the config
	mcpChanges := &mcpToolsListener{}
	providerRegistry, promptRegistry, mcpRegistry, convExecutor,
		adapterRegistry, a2aCleanup, toolRegistry, skillFactory, err := buildEngineComponents(cfg, providerFilter, mcpChanges)
	if err != nil {
		return nil, err
	}

	// Create engine with all components
	eng, err := NewEngine(cfg, providerRegistry, promptRegistry, mcpRegistry, convExecutor, adapterRegistry, toolRegistry)
	if err != nil {
		if a2aCleanup != nil {
			a2aCleanup()
		}
		return nil, err
	}
	eng.a2aCleanup = a2aCleanup
	eng.skillsFactory = skillFactory
	mcpChanges.attach(eng.mcpToolsChanged)

	// Initialize workflow state machine and register transition tool if configured
	if err := eng.initWorkflow(); err != nil {
		if a2aCleanup != nil {
			a2aCleanup()
		}
		return nil, fmt.Errorf("failed to initialize workflow: %w", err)
	}

	// Bind each prompt that names a provider key to the provider it runs on.
	if err := eng.initPromptProviders(); err != nil {
		if a2aCleanup != nil {
			a2aCleanup()
		}
		return nil, err
	}

	// Initialize memory subsystem if configured
	if err := eng.initMemory(); err != nil {
		if a2aCleanup != nil {
			a2aCleanup()
		}
		return nil, fmt.Errorf("failed to initialize memory: %w", err)
	}

	// Wire pass-through runtime config (cfg.Runtime): build hooks from
	// cfg.Runtime.Hooks using the same runtime builder the SDK uses.
	if err := eng.applyRuntimeHooks(); err != nil {
		if a2aCleanup != nil {
			a2aCleanup()
		}
		return nil, fmt.Errorf("failed to apply runtime hooks: %w", err)
	}

	return eng, nil
}

// evalOrchestratorFrom extracts the EvalOrchestrator out of whatever
// ConversationExecutor shape BuildEngineComponents returned.
//
// BuildEngineComponents wraps the DefaultConversationExecutor in a
// CompositeConversationExecutor for routing between default / duplex /
// eval modes, so the type assertion must reach through the composite.
// Without this, eng.evalOrchestrator stays nil for every run; workflow
// scenarios in particular silently lose their per-run metadata provider
// because prepareWorkflowScenario short-circuits on nil evalOrchestrator
// and returns nil. That manifests as `state_is` / `transitioned_to`
// assertions reporting "no workflow state in context" even when the
// state machine is running correctly (#1169).
//
// Returns nil if no orchestrator can be reached — callers must guard.
func evalOrchestratorFrom(executor ConversationExecutor) *EvalOrchestrator {
	switch ce := executor.(type) {
	case *DefaultConversationExecutor:
		return ce.evalOrchestrator
	case *CompositeConversationExecutor:
		if ce.defaultExecutor != nil {
			return ce.defaultExecutor.evalOrchestrator
		}
	}
	return nil
}

// NewEngine creates a new simulation engine from pre-built components.
// This is the primary constructor for the Engine and is preferred for testing
// where components can be created and configured independently.
//
// This constructor uses dependency injection, accepting all required registries
// and executors as parameters. This makes testing easier and follows better
// architectural practices.
//
// Parameters:
//   - cfg: Fully loaded and validated Config object
//   - providerRegistry: Registry for looking up providers by ID
//   - promptRegistry: Registry for system prompts and task types
//   - convExecutor: Executor for full conversations
//   - adapterRegistry: Registry for recording adapters (used for eval enumeration)
//
// Returns an initialized Engine ready for test execution.
func NewEngine(
	cfg *arenaconfig.Config,
	providerRegistry *providers.Registry,
	promptRegistry *prompt.Registry,
	mcpRegistry *mcp.RegistryImpl,
	convExecutor ConversationExecutor,
	adapterRegistry *adapters.Registry,
	toolRegistry *tools.Registry,
) (*Engine, error) {
	if err := cfg.ResolveDeprecatedFields(); err != nil {
		return nil, err
	}

	// Build state store from config if configured
	stateStore, err := buildStateStore(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to build state store: %w", err)
	}

	// Build media storage service for externalization
	mediaStorage, err := buildMediaStorage(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to build media storage: %w", err)
	}

	eng := &Engine{
		config:               cfg,
		providerRegistry:     providerRegistry,
		promptRegistry:       promptRegistry,
		mcpRegistry:          mcpRegistry,
		stateStore:           stateStore,
		mediaStorage:         mediaStorage,
		conversationExecutor: convExecutor,
		adapterRegistry:      adapterRegistry,
		toolRegistry:         toolRegistry,
		scenarios:            cfg.LoadedScenarios,
		evals:                cfg.LoadedEvals,
		providers:            cfg.LoadedProviders,
		personas:             cfg.LoadedPersonas,
		mcpConfig:            cfg.MCPServers,
		mcpSkillSources:      cfg.LoadedSkillSources,
		// Adopt the eval orchestrator already injected into the conversation
		// executor — it carries judge metadata, prompt_registry and the
		// classify registry from BuildEngineComponents. Wiring it here, not
		// only in NewEngineFromConfig, means a DI-built engine also forwards
		// its event bus to the evals so eval.completed reaches the bus (#190).
		evalOrchestrator: evalOrchestratorFrom(convExecutor),
	}

	// Wire the source-backed MCP scope manager when a registry is available.
	// Run-scoped sources open at engine construction; they're typically fast.
	// If slow sources become common, thread ctx through NewEngine.
	if mcpRegistry != nil {
		eng.mcpSourceScope = newMCPSourceScopeWithTools(mcpRegistry, toolRegistry)
		eng.mcpSourceScope.baseDir = eng.configBaseDir()
		if err := eng.mcpSourceScope.OpenAll(
			context.Background(), mcpsource.ScopeRun, "run", nil,
			eng.mcpSkillSources, eng.mcpConfig,
		); err != nil {
			return nil, fmt.Errorf("open run-scoped MCP sources: %w", err)
		}
	}

	return eng, nil
}

// Close shuts down the engine and cleans up resources.
// This includes closing all MCP server connections, provider HTTP clients,
// and the event store if session recording is enabled. It closes the
// registries the engine was built with, including ones passed to NewEngine
// from BuildEngineComponents, so those cannot be shared with another engine.
func (e *Engine) Close() error {
	if e.a2aCleanup != nil {
		e.a2aCleanup()
	}

	// Close run-scoped MCP sources before tearing down the underlying registry.
	if e.mcpSourceScope != nil {
		for _, cerr := range e.mcpSourceScope.CloseAll(mcpsource.ScopeRun, "run") {
			logger.Warn("mcp source close failed (run scope)", "error", cerr)
		}
	}

	if err := e.closeMCPRegistry(); err != nil {
		return err
	}

	if err := e.closeProviderRegistry(); err != nil {
		return err
	}

	if err := e.closeSelfPlayRegistry(); err != nil {
		return err
	}

	if e.otelListener != nil {
		e.otelListener.Close()
	}

	return e.closeEventStore()
}

// EventBusOption configures optional behavior when setting the event bus.
type EventBusOption func(*eventBusConfig)

type eventBusConfig struct {
	emitMessages bool
}

// WithMessageEvents makes SetEventBus call EnableMessageEvents, which sets a
// default recording-stage config. On its own that publishes nothing: the
// RecordingStage writes message.created events to the run's EventStore (not
// to the event bus) and is left out of the pipeline when there is no store.
// Use EnableSessionRecording to supply one.
func WithMessageEvents() EventBusOption {
	return func(c *eventBusConfig) { c.emitMessages = true }
}

// SetEventBus configures the shared event bus used for runtime and TUI observability.
// If session recording is enabled, the event store is subscribed to the bus.
func (e *Engine) SetEventBus(bus events.Bus, opts ...EventBusOption) {
	var cfg eventBusConfig
	for _, o := range opts {
		o(&cfg)
	}

	e.eventBus = bus
	// Subscribe event store to bus if both are configured. The subscription is
	// scoped to low-rate replay-essential events that don't flow through the
	// pipeline as StreamElement; high-frequency events (audio, messages, tools)
	// are picked up by the pipeline tap.
	if e.eventStore != nil && bus != nil {
		bus.Subscribe(events.EventStreamInterrupted, e.eventStore.OnEvent)
		logger.Debug("Subscribed event store for session recording (targeted)")
	}
	// Wire event bus to eval orchestrator for judge provider telemetry
	if e.evalOrchestrator != nil {
		e.evalOrchestrator.SetEventBus(bus)
	}
	// Late-bind the bus on the instrumented media storage so storage
	// lifecycle events can flow through. Built before the bus exists,
	// so the wrapper started with a nil bus.
	if instrumented, ok := e.mediaStorage.(*storage.InstrumentedStorage); ok {
		instrumented.SetBus(bus)
	}
	// Set a recording-stage config; it records only when an EventStore is set.
	if cfg.emitMessages {
		e.EnableMessageEvents()
	}
}

// EventBus returns the engine's configured event bus (set via SetEventBus), or
// nil if none is configured. The web voice path wires this onto the duplex
// ConversationRequest so voice turns publish transcript, message, and tool
// events to the same bus the web SSE adapter is subscribed to — otherwise the
// message window stays empty during a call.
func (e *Engine) EventBus() events.Bus { return e.eventBus }

// SetTracerProvider configures OpenTelemetry distributed tracing for the engine.
// When set, an OTelEventListener is created and subscribed to the event bus,
// converting provider call, tool call, and pipeline events into OTel spans.
// An event bus must be configured via SetEventBus before calling this method.
func (e *Engine) SetTracerProvider(tp trace.TracerProvider) {
	if tp == nil || e.eventBus == nil {
		return
	}
	tracer := telemetry.Tracer(tp)
	listener := telemetry.NewOTelEventListener(tracer)
	e.eventBus.SubscribeAll(listener.OnEvent)
	e.otelListener = listener
	logger.Debug("OTel tracing enabled for Arena engine")
}

// SetMetrics configures Prometheus metrics collection for the engine.
// When set, a MetricContext is created and subscribed to the event bus,
// recording provider call durations, token counts, costs, and tool call metrics.
// An event bus must be configured via SetEventBus before calling this method.
func (e *Engine) SetMetrics(collector *metrics.Collector, instanceLabels map[string]string) {
	if collector == nil || e.eventBus == nil {
		return
	}
	metricCtx := collector.Bind(instanceLabels)
	e.eventBus.SubscribeAll(metricCtx.OnEvent)
	logger.Debug("Metrics collection enabled for Arena engine")
}

// EnableMessageEvents sets a default recording-stage config when none is set.
// The RecordingStage it configures appends message.created events to the
// run's EventStore only; it does not publish them to the event bus, and it is
// left out of the pipeline when the engine has no EventStore (see
// EnableSessionRecording, which sets both).
func (e *Engine) EnableMessageEvents() {
	if e.recordingConfig == nil {
		defaults := stage.DefaultRecordingStageConfig()
		e.recordingConfig = &defaults
	}
}

// EnableSessionRecording enables session recording for all runs.
// Recordings are stored in the specified directory as JSONL files,
// one file per session (using RunID as session ID).
// Returns an error if the directory cannot be created.
func (e *Engine) EnableSessionRecording(recordingDir string) error {
	store, err := events.NewFileEventStore(recordingDir)
	if err != nil {
		return fmt.Errorf("failed to create event store: %w", err)
	}
	e.recordingDir = recordingDir
	if err := e.EnableSessionRecordingWithStore(store); err != nil {
		return err
	}
	logger.Info("Session recording enabled", "directory", recordingDir)
	return nil
}

// EnableSessionRecordingWithStore enables session recording using a caller-provided
// EventStore. Programmatic Arena consumers can inject any implementation: in-memory,
// S3-backed, sampled, ring-buffered, etc. The dir-based EnableSessionRecording is
// a thin wrapper that constructs a FileEventStore.
func (e *Engine) EnableSessionRecordingWithStore(store events.EventStore) error {
	if store == nil {
		return fmt.Errorf("event store is required")
	}
	e.eventStore = store

	// Subscribe store to existing event bus for low-rate replay-essential events
	// that don't flow through the pipeline as StreamElement.
	if e.eventBus != nil {
		e.eventBus.Subscribe(events.EventStreamInterrupted, store.OnEvent)
		logger.Debug("Subscribed event store for session recording (targeted)")
	}

	// Enable RecordingStage in pipelines so audio/messages/tools flow into the store
	// via the pipeline tap (synchronous, never drops under burst).
	if e.recordingConfig == nil {
		defaults := stage.DefaultRecordingStageConfig()
		e.recordingConfig = &defaults
	}

	logger.Debug("Session recording wired with custom store")
	return nil
}

// EnableAudioMonitor enables real-time audio monitoring for duplex scenarios.
//
// The monitor surfaces (LocalSink, SSE relay, TUI level meter) are added to
// per-run pipelines only when at least one consumer is wired and the
// scenario uses duplex streaming. CI / non-interactive runs (auto mode +
// no TTY) do not construct any audio infrastructure.
//
// Options.Rate must be one of audio.Rate16k, Rate24k, Rate48k.
//
// This method only stores configuration; the per-run wiring happens in the
// pipeline construction path (see duplex_executor_pipeline_integration.go).
func (e *Engine) EnableAudioMonitor(opts arenaaudio.Options) error {
	if !arenaaudio.IsValidRate(opts.Rate) {
		return fmt.Errorf("invalid audio rate %d (valid: 16000, 24000, 48000)", opts.Rate)
	}
	if opts.Mode == "" {
		opts.Mode = arenaaudio.ModeAuto
	}
	e.audioMonitorOpts = &opts
	logger.Info("Audio monitor configured",
		"mode", string(opts.Mode),
		"rate", opts.Rate,
		"local_sink", opts.LocalSink,
		"sse_playback", opts.SSEPlayback,
		"level_meter", opts.LevelMeter,
	)
	return nil
}

// AudioMonitorEnabled reports whether EnableAudioMonitor was called.
// Callers use this to decide whether to construct an arenaaudio.Monitor.
func (e *Engine) AudioMonitorEnabled() bool {
	return e.audioMonitorOpts != nil
}

// AudioMonitorOptions returns the configured monitor options. Zero value
// when monitoring is disabled — check AudioMonitorEnabled first.
func (e *Engine) AudioMonitorOptions() arenaaudio.Options {
	if e.audioMonitorOpts == nil {
		return arenaaudio.Options{}
	}
	return *e.audioMonitorOpts
}

// GetRecordingDir returns the directory where session recordings are stored.
// Returns empty string if recording is not enabled.
func (e *Engine) GetRecordingDir() string {
	return e.recordingDir
}

// GetRecordingPath returns the path to the recording file for a given run ID.
// Returns empty string if recording is not enabled.
func (e *Engine) GetRecordingPath(runID string) string {
	if e.recordingDir == "" {
		return ""
	}
	return filepath.Join(e.recordingDir, runID+".jsonl")
}

// GetConfig returns the engine's configuration.
func (e *Engine) GetConfig() *arenaconfig.Config {
	return e.config
}

// ConfigureSessionRecordingFromConfig enables session recording if configured.
// It reads the recording configuration from the engine's config and enables
// session recording with the appropriate directory path.
// Returns nil if recording is not enabled in the config.
func (e *Engine) ConfigureSessionRecordingFromConfig() error {
	rec := e.config.Defaults.Output.Recording
	if rec == nil || !rec.Enabled {
		return nil
	}

	// Determine recording directory
	outDir := e.config.OutputDir()
	recDir := rec.Dir
	if recDir == "" {
		recDir = defaultRecordingsDir
	}
	recordingPath := filepath.Join(outDir, recDir)

	return e.EnableSessionRecording(recordingPath)
}

// genericMockResponse is what a mock provider replies when neither the
// --mock-config flag nor the provider's own additional_config.mock_config names
// a response file. It is deliberately bland, which is exactly why it must never
// silently replace a provider's declared responses: it contains no profanity, is
// short, and matches nothing — so every content-dependent assertion inverts.
const genericMockResponse = "Mock response from provider"

// EnableMockProviderMode replaces all providers in the registry with mock providers.
// This enables testing of scenario behavior without making real API calls.
//
// Responses for each provider are resolved in precedence order:
//
//  1. mockConfigPath — the --mock-config flag. An explicit operator override, so
//     it wins for every provider.
//  2. the provider's own additional_config.mock_config.
//  3. the config's shared mock_config: when every mock provider that declares
//     one names the same file, providers declaring none (the stand-ins for real
//     providers) use it too.
//  4. the generic in-memory repository.
//
// Step 2 is the fix for #80. This used to substitute the generic repository for
// every provider whenever the flag was absent, discarding each provider's
// declared mock_config without a warning — so a provider that was *already* a
// mock, with responses on disk, was replaced by one that ignored them. Every
// content-dependent assertion then inverted silently: on
// examples/guardrails-test the guardrail suite reported scenarios as passing
// because the replacement reply had nothing for the guardrails to catch.
//
// Step 3 is the same problem one level out. A kit that compares a mock-duplex
// provider with real ones (examples/voice-refund-demo) scripts its responses
// once, on the mock. The stand-ins for the real providers got the generic
// reply, made no tool calls, and failed every assertion under --mock-provider,
// although `--mock-config <that file>` passed. Two different files are
// ambiguous, so they keep the generic reply.
//
// Returns an error if a mock configuration file cannot be loaded or parsed.
func (e *Engine) EnableMockProviderMode(mockConfigPath string) error {
	// Built once rather than per provider: the flag names a single file, and
	// parsing it N times would be wasted work.
	var flagRepo mock.ResponseRepository
	var flagBaseDir string
	if mockConfigPath != "" {
		// The runtime decodes the file strictly, so an unknown key fails here.
		fileRepo, err := mock.NewFileMockRepository(mockConfigPath)
		if err != nil {
			return fmt.Errorf("failed to load mock configuration from %s: %w", mockConfigPath, err)
		}
		flagRepo = withDefaultMockAudio(fileRepo)
		flagBaseDir = fileRepo.BaseDir()
	}

	sharedCfg := e.sharedMockConfig()

	// Create a new provider registry with mock providers
	mockRegistry := providers.NewRegistry()

	// Replace each provider with a MockToolProvider using the same ID for tool call simulation
	for providerID, provider := range e.providers {
		repository, baseDir := flagRepo, flagBaseDir
		if repository == nil {
			var err error
			if repository, baseDir, err = e.declaredMockRepository(provider, sharedCfg); err != nil {
				return err
			}
		}
		mockProvider := mock.NewToolProviderWithRepository(
			providerID,
			provider.Model,
			provider.IncludeRawOutput,
			repository,
		)
		applyDeclaredDuplexBehavior(mockProvider, provider.AdditionalConfig, repository, baseDir)
		applyMockOutputVoice(mockProvider, provider.AdditionalConfig)
		mockRegistry.Register(mockProvider)
	}

	// Capture what the REAL providers could do before swapping them out. Mocks
	// claim every capability, so once the registry is replaced the engine can
	// no longer tell a realtime-audio config from a plain text one — and the
	// console would offer a voice call on either.
	e.realVoiceProviderIDs = e.VoiceProviderIDs()

	// Replace the engine's provider registry, and the self-play roles'
	// providers with it: the role registry holds its own copies of the
	// provider instances, so without this a self-play turn still called the
	// real API (#446).
	e.providerRegistry = mockRegistry
	if reg := e.selfPlayRegistry(); reg != nil {
		reg.UseProviders(mockRegistry)
	}
	e.mockProviderMode = true

	return nil
}

// declaredMockRepository builds the response repository a single provider asked
// for via additional_config.mock_config, falling back to sharedCfg and then to
// the generic in-memory one when it declares nothing. It also returns the
// directory relative audio fixtures resolve against, empty for the generic
// repository.
func (e *Engine) declaredMockRepository(
	provider *config.Provider, sharedCfg string,
) (mock.ResponseRepository, string, error) {
	mockCfg := e.resolvedMockConfig(provider)
	if mockCfg == "" {
		mockCfg = sharedCfg
	}
	if mockCfg == "" {
		// Default agent turns that declare no audio to the built-in "mock
		// assistant turn" clip, so mock duplex runs are audible and
		// self-labeling out of the box (the mock TTS handles the user side).
		return withDefaultMockAudio(mock.NewInMemoryMockRepository(genericMockResponse)), "", nil
	}

	fileRepo, err := mock.NewFileMockRepository(mockCfg)
	if err != nil {
		return nil, "", fmt.Errorf(
			"provider %q: failed to load mock configuration from %s: %w", provider.ID, mockCfg, err)
	}
	return withDefaultMockAudio(fileRepo), fileRepo.BaseDir(), nil
}

// sharedMockConfig returns the one mock_config file the config's providers
// declare, or "" when they declare none or more than one.
func (e *Engine) sharedMockConfig() string {
	shared := ""
	for _, provider := range e.providers {
		cfg := e.resolvedMockConfig(provider)
		if cfg == "" {
			continue
		}
		if shared != "" && shared != cfg {
			return ""
		}
		shared = cfg
	}
	return shared
}

// resolvedMockConfig returns the provider's additional_config.mock_config,
// resolved against the config dir, or "" when it declares none.
//
// The path may still be relative. createProviderImpl rewrites it to an absolute
// path against the config dir, but only for providers it actually constructs —
// a provider skipped by a --provider filter never goes through it. Resolving
// here rather than leaving it to the process working directory is what keeps
// those two cases consistent.
func (e *Engine) resolvedMockConfig(provider *config.Provider) string {
	mockCfg, _ := provider.AdditionalConfig["mock_config"].(string)
	if mockCfg == "" {
		return ""
	}

	// createProviderImpl leaves an absolute path, so only a provider it never
	// constructed still holds one relative to the config dir. (With a relative
	// --config, its rewrite used to stay relative and was joined here again.)
	if !filepath.IsAbs(mockCfg) && e.config != nil && e.config.ConfigDir != "" {
		mockCfg = filepath.Join(e.config.ConfigDir, mockCfg)
	}
	return filepath.Clean(mockCfg)
}

// closeMCPRegistry closes the MCP registry if initialized
func (e *Engine) closeMCPRegistry() error {
	if e.mcpRegistry != nil {
		if err := e.mcpRegistry.Close(); err != nil {
			return fmt.Errorf("failed to close MCP registry: %w", err)
		}
	}
	return nil
}

// closeProviderRegistry closes the provider registry
func (e *Engine) closeProviderRegistry() error {
	if e.providerRegistry != nil {
		if err := e.providerRegistry.Close(); err != nil {
			return fmt.Errorf("failed to close provider registry: %w", err)
		}
	}
	return nil
}

// closeSelfPlayRegistry closes the self-play registry if it exists
func (e *Engine) closeSelfPlayRegistry() error {
	reg := e.selfPlayRegistry()
	if reg == nil {
		return nil
	}

	if err := reg.Close(); err != nil {
		return fmt.Errorf("failed to close self-play registry: %w", err)
	}

	return nil
}

// selfPlayRegistry returns the self-play registry the conversation executors
// share, or nil when the config has no self_play section. The engine normally
// holds a CompositeConversationExecutor, whose default and duplex executors
// share the one registry.
func (e *Engine) selfPlayRegistry() *selfplay.Registry {
	switch executor := e.conversationExecutor.(type) {
	case *CompositeConversationExecutor:
		if executor.defaultExecutor != nil {
			return executor.defaultExecutor.selfPlayRegistry
		}
	case *DefaultConversationExecutor:
		return executor.selfPlayRegistry
	}
	return nil
}

// closeEventStore closes the event store if session recording is enabled
func (e *Engine) closeEventStore() error {
	if e.eventStore == nil {
		return nil
	}

	if err := e.eventStore.Close(); err != nil {
		return fmt.Errorf("failed to close event store: %w", err)
	}

	return nil
}

// ExecuteRuns executes all combinations in the plan and returns their run IDs.
// Runs are executed concurrently up to the specified concurrency limit, with run IDs
// collected in order matching the input plan.
//
// Each run executes independently:
// - Loads scenario and provider
// - Executes conversation turns (with self-play if configured)
// - Runs validators on the results
// - Tracks costs, timing, and tool calls
// - Saves results to StateStore
//
// The context can be used to cancel all in-flight executions. Run IDs are returned
// for all combinations, with errors captured in individual RunResult (accessible via StateStore).
//
// Parameters:
//   - ctx: Context for cancellation
//   - plan: RunPlan containing combinations to execute
//   - concurrency: Maximum number of simultaneous executions
//
// Returns a slice of RunIDs in the same order as plan.Combinations, or an error
// if execution setup fails. Individual run errors are stored in StateStore, not returned here.
func (e *Engine) ExecuteRuns(ctx context.Context, plan *RunPlan, concurrency int) ([]string, error) {
	runIDs := make([]string, len(plan.Combinations))
	errs := make([]error, len(plan.Combinations))

	// One batch id per dispatch: every run in this ExecuteRuns call shares it,
	// so the whole sweep groups together and repeated sweeps stay distinct.
	batchID := newBatchID()

	items := e.planWork(plan.Combinations)
	work := make(chan runWorkItem, len(items))
	for i := range items {
		work <- items[i]
	}
	close(work)

	var wg sync.WaitGroup
	var mu sync.Mutex
	budgets := newTrialBudgets()
	guard := &runGuard{cfg: e.runGuards}
	record := func(idx int, runID string, err error) {
		mu.Lock()
		runIDs[idx] = runID
		errs[idx] = err
		mu.Unlock()
		if runID != "" {
			e.fireRunCompletedHooks(runID, err)
		}
	}

	for range concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.runWorker(ctx, work, record, batchID, budgets, guard)
		}()
	}

	wg.Wait()

	executionErrors := collectExecutionErrors(errs)
	notRunIDs := e.reportNotRun(ctx, guard, plan.Combinations, runIDs, batchID, budgets)

	// Aggregate trial results for scenarios with Trials > 1
	if arenaStore, ok := e.stateStore.(*arenastore.ArenaStateStore); ok {
		runIDs = aggregateTrialResults(arenaStore, runIDs, plan.Combinations, e.thresholdsFor, budgets)
	}
	if e.runStop != nil {
		// Drop the empty IDs of the runs that never started.
		runIDs = slices.DeleteFunc(runIDs, func(id string) bool { return id == "" })
		runIDs = append(runIDs, notRunIDs...)
	}

	if len(executionErrors) > 0 {
		return runIDs, fmt.Errorf("some runs failed to save: %v", executionErrors)
	}

	return runIDs, nil
}

// runWorkItem is one unit of work: a combination and its index in the
// results slice, or a budgeted scenario's trial group (budget and trials
// set), whose trials run in order.
type runWorkItem struct {
	idx    int
	combo  RunCombination
	budget *arenaconfig.TrialBudget
	trials []runWorkItem
}

// runWorker drains the work channel, executing each combination and passing
// its run ID and error to record, which fires the run-completed hooks for
// every run that produced a run ID. Combinations dequeued after the context
// is canceled are recorded as canceled without running. A budgeted trial
// group runs its trials in order until its budget is met. Once guard is met,
// the rest of the channel is recorded as not run.
func (e *Engine) runWorker(
	ctx context.Context,
	work <-chan runWorkItem,
	record func(idx int, runID string, err error),
	batchID string,
	budgets *trialBudgets,
	guard *runGuard,
) {
	for item := range work {
		if item.budget != nil {
			e.runBudgetedTrials(ctx, &item, record, batchID, budgets, guard)
			continue
		}
		// Check cancellation before starting work.
		if ctx.Err() != nil {
			record(item.idx, "", ctx.Err())
			continue
		}
		if guard.skip(item.combo) {
			continue
		}
		runID, err := e.executeRun(ctx, item.combo, batchID)
		record(item.idx, runID, err)
		e.recordFinished(ctx, guard, runID)
	}
}

// collectExecutionErrors returns the non-nil errors from a per-run error slice.
func collectExecutionErrors(errs []error) []error {
	var executionErrors []error
	for _, err := range errs {
		if err != nil {
			executionErrors = append(executionErrors, err)
		}
	}
	return executionErrors
}

// GetStateStore returns the engine's state store for accessing run results
func (e *Engine) GetStateStore() statestore.Store {
	return e.stateStore
}

// GetDuplexExecutor returns the DuplexConversationExecutor from the engine's
// composite executor, or nil if the engine was not built with a duplex executor.
// Used by the chat command's voice path to drive RunInteractiveVoice.
func (e *Engine) GetDuplexExecutor() *DuplexConversationExecutor {
	if ce, ok := e.conversationExecutor.(*CompositeConversationExecutor); ok {
		return ce.GetDuplexExecutor()
	}
	if de, ok := e.conversationExecutor.(*DuplexConversationExecutor); ok {
		return de
	}
	return nil
}

// buildMediaStorage creates a media storage service for media externalization.
// It stores media files in the <output_dir>/media/ subdirectory using run-based organization.
// This enables automatic externalization of large media content to reduce memory usage and
// improve performance when processing media-heavy scenarios.
//
// The returned service is wrapped with InstrumentedStorage so every
// store/retrieve/delete emits a runtime event and OTel span. The
// event bus is bound later via Engine.SetEventBus → SetBus on the
// wrapper; until then events are no-ops but spans still emit.
func buildMediaStorage(cfg *arenaconfig.Config) (storage.MediaStorageService, error) {
	// Determine the media storage directory
	mediaDir := filepath.Join(cfg.OutputDir(), "media")

	// Create local file store with run-based organization
	fileStore, err := local.NewFileStore(local.FileStoreConfig{
		BaseDir:             mediaDir,
		Organization:        storage.OrganizationByRun,
		EnableDeduplication: true,
		DefaultPolicy:       mediaPolicyRetain,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create media file store: %w", err)
	}

	return storage.NewInstrumentedStorage(fileStore, nil, "local"), nil
}
