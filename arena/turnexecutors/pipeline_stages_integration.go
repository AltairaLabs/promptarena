package turnexecutors

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/AltairaLabs/PromptKit/runtime/v2/inference"

	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	arenaaudio "github.com/AltairaLabs/promptarena/v2/arena/audio"
	"github.com/AltairaLabs/promptarena/v2/arena/chaos"
	"github.com/AltairaLabs/promptarena/v2/arena/consent"
	arenastages "github.com/AltairaLabs/promptarena/v2/arena/stages"
	"github.com/AltairaLabs/promptarena/v2/arena/toolresult"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	_ "github.com/AltairaLabs/PromptKit/runtime/v2/evals/handlers" // register default eval handlers
	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/hooks"
	"github.com/AltairaLabs/PromptKit/runtime/v2/hooks/guardrails"
	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/media"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/gemini"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/openai"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/voyageai"
	runtimestatestore "github.com/AltairaLabs/PromptKit/runtime/v2/statestore"
	"github.com/AltairaLabs/PromptKit/runtime/v2/storage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// PipelineExecutor executes conversations through the pipeline architecture.
// It handles both non-streaming and streaming execution, including multi-round tool calls.
type PipelineExecutor struct {
	toolRegistry *tools.Registry
	mediaStorage storage.MediaStorageService // Media storage service for externalization
	// providerBinding answers the LOGICAL provider names a pack's checks
	// declare — the judge a `pii_leakage` guardrail grades with, say. It is
	// attached to every pipeline's execution context, where handlers read it
	// back with evals.BindingFromContext. Nil is fine: a check that names no
	// provider never asks, and one that does gets told no binding is wired
	// rather than silently scoring nothing.
	providerBinding evals.ProviderBinding
	// inferenceRegistry holds the role: inference providers. Attached to every
	// pipeline's execution context so a classifier-backed guardrail (a
	// topic_policy with no provider param, say) resolves the default
	// classifier. Nil is fine.
	inferenceRegistry *inference.Registry
	// preloadedSkillInstructions is the fixed instructions block set by the
	// deprecated SetPreloadedSkillInstructions, used for a turn whose request
	// carries no SkillInstructions accessor.
	preloadedSkillInstructions string
}

// registryFor returns the registry this turn uses: the request's deprecated
// ToolRegistry when a caller still sets one, else the engine-wide registry.
func (e *PipelineExecutor) registryFor(req *TurnRequest) *tools.Registry {
	if req != nil && req.ToolRegistry != nil {
		return req.ToolRegistry
	}
	return e.toolRegistry
}

// errSkillToolGrantsWithoutToolset is returned for a turn that sets the
// deprecated SkillToolGrants without a Toolset.
var errSkillToolGrantsWithoutToolset = errors.New(
	"TurnRequest.SkillToolGrants is no longer supported without a Toolset: " +
		"skills grant tools through TurnRequest.Toolset")

// checkSkillToolGrants refuses a turn that relies on the deprecated
// SkillToolGrants. With a Toolset the toolset already applies skill grants;
// without one nothing would, and the granted tools would silently go missing.
func checkSkillToolGrants(req *TurnRequest) error {
	if req.SkillToolGrants != nil && req.Toolset == nil {
		return errSkillToolGrantsWithoutToolset
	}
	return nil
}

// SetPreloadedSkillInstructions sets a fixed preloaded-skill instructions block
// appended to the system prompt of every turn whose request has no
// SkillInstructions accessor. An empty string disables it.
//
// Deprecated: set TurnRequest.SkillInstructions, which follows the run's
// workflow state.
func (e *PipelineExecutor) SetPreloadedSkillInstructions(instructions string) {
	e.preloadedSkillInstructions = instructions
}

// skillInstructionsFor returns the preloaded-skill instructions for this turn.
func (e *PipelineExecutor) skillInstructionsFor(req *TurnRequest) string {
	if req.SkillInstructions != nil {
		return req.SkillInstructions()
	}
	return e.preloadedSkillInstructions
}

// NewPipelineExecutor creates a new pipeline executor with the specified tool registry and media storage.
// The mediaStorage parameter enables automatic externalization of large media content to file storage.
func NewPipelineExecutor(toolRegistry *tools.Registry, mediaStorage storage.MediaStorageService) *PipelineExecutor {
	return &PipelineExecutor{
		toolRegistry: toolRegistry,
		mediaStorage: mediaStorage,
	}
}

// SetProviderBinding sets the binding used to resolve the logical provider
// names a pack's checks declare. Engine-wide, like the tool registry: what
// sits behind a name is a property of the config, not of a run.
func (e *PipelineExecutor) SetProviderBinding(b evals.ProviderBinding) {
	e.providerBinding = b
}

// SetInferenceRegistry sets the inference providers attached to every
// pipeline's context. Engine-wide, like the binding.
func (e *PipelineExecutor) SetInferenceRegistry(r *inference.Registry) {
	e.inferenceRegistry = r
}

// streamIdleTimeouter is satisfied by every provider built on
// providers.BaseProvider: it reports the provider's stream_idle_timeout.
type streamIdleTimeouter interface {
	StreamIdleTimeout() time.Duration
}

// pipelineConfig returns the pipeline configuration for a turn: the defaults,
// plus the provider binding when one is wired, with the idle timeout raised to
// the provider's stream_idle_timeout when that is longer.
//
// The pipeline must not give up on a stream the provider still allows. With
// the 30s default, a reasoning model that thinks quietly for longer was
// canceled with "pipeline idle timeout" although its provider declared a
// longer stream_idle_timeout (gemini-3.1-pro and gemini-4-argon in the
// capability matrix).
func (e *PipelineExecutor) pipelineConfig(provider providers.Provider) *stage.PipelineConfig {
	cfg := stage.DefaultPipelineConfig()
	cfg.ProviderBinding = e.providerBinding
	cfg.InferenceRegistry = e.inferenceRegistry
	if p, ok := provider.(streamIdleTimeouter); ok && p.StreamIdleTimeout() > cfg.IdleTimeout {
		cfg.IdleTimeout = p.StreamIdleTimeout()
	}
	return cfg
}

// turnPipelineConfig is pipelineConfig for one turn: when the run has a time
// budget (req.RunDeadline), the pipeline's ExecutionTimeout is what is left of
// it. The runtime then reports the cut-off as budget_exhausted with
// max_execution_time; Arena only configures the limit. A budget already spent
// still gets a minimal timeout, so the turn ends at once as exhausted.
func (e *PipelineExecutor) turnPipelineConfig(req *TurnRequest) *stage.PipelineConfig {
	cfg := e.pipelineConfig(req.Provider)
	if !req.RunDeadline.IsZero() {
		cfg.ExecutionTimeout = max(time.Until(req.RunDeadline), minExecutionTimeout)
	}
	return cfg
}

// minExecutionTimeout is the ExecutionTimeout given to a turn that starts
// after its run's deadline; the pipeline needs a positive value to apply one.
const minExecutionTimeout = time.Millisecond

// buildBaseVariables creates base variables map from request
func buildBaseVariables(region string) map[string]string {
	baseVariables := map[string]string{}
	if region != "" {
		baseVariables["region"] = region
	}
	return baseVariables
}

// buildContextPolicy constructs context policy from scenario config
func buildContextPolicy(scenario *arenaconfig.Scenario) *stage.ContextBuilderPolicy {
	if scenario == nil || scenario.ContextPolicy == nil {
		return nil
	}

	policy := &stage.ContextBuilderPolicy{
		TokenBudget:      scenario.ContextPolicy.TokenBudget,
		ReserveForOutput: scenario.ContextPolicy.ReserveForOutput,
		Strategy:         convertTruncationStrategy(scenario.ContextPolicy.Strategy),
		CacheBreakpoints: scenario.ContextPolicy.CacheBreakpoints,
	}

	// Build relevance config if strategy is relevance and config is provided
	if policy.Strategy == stage.TruncateLeastRelevant && scenario.ContextPolicy.Relevance != nil {
		relevanceConfig := buildRelevanceConfig(scenario.ContextPolicy.Relevance)
		if relevanceConfig != nil {
			policy.RelevanceConfig = relevanceConfig
		}
	}

	return policy
}

// buildRelevanceConfig constructs the runtime RelevanceConfig from YAML config.
func buildRelevanceConfig(cfg *arenaconfig.RelevanceConfig) *stage.RelevanceConfig {
	if cfg == nil {
		return nil
	}

	// Create embedding provider based on config
	embeddingProvider, err := newEmbeddingProvider(cfg.Provider, cfg.Model)
	if err != nil {
		logger.Warn("failed to create embedding provider, relevance truncation will fall back to oldest",
			"provider", cfg.Provider, "error", err)
		return nil
	}

	relevance := &stage.RelevanceConfig{
		EmbeddingProvider:    embeddingProvider,
		MinRecentMessages:    cfg.MinRecentMessages,
		SimilarityThreshold:  cfg.SimilarityThreshold,
		QuerySource:          convertQuerySource(cfg.QuerySource),
		LastNCount:           cfg.LastNCount,
		CustomQuery:          cfg.CustomQuery,
		CacheEmbeddings:      cfg.CacheEmbeddings,
		AlwaysKeepSystemRole: true, // Default to true
	}

	// Override AlwaysKeepSystemRole if explicitly set
	if cfg.AlwaysKeepSystemRole != nil {
		relevance.AlwaysKeepSystemRole = *cfg.AlwaysKeepSystemRole
	}

	return relevance
}

// newEmbeddingProvider builds the embedding provider a relevance policy names.
// A variable so tests can substitute one that counts its calls.
var newEmbeddingProvider = createEmbeddingProvider

// createEmbeddingProvider creates an embedding provider based on the provider name.
func createEmbeddingProvider(providerName, model string) (providers.EmbeddingProvider, error) {
	switch providerName {
	case "openai":
		opts := []openai.EmbeddingOption{}
		if model != "" {
			opts = append(opts, openai.WithEmbeddingModel(model))
		}
		return openai.NewEmbeddingProvider(opts...)

	case "gemini":
		opts := []gemini.EmbeddingOption{}
		if model != "" {
			opts = append(opts, gemini.WithGeminiEmbeddingModel(model))
		}
		return gemini.NewEmbeddingProvider(opts...)

	case "voyageai", "voyage":
		opts := []voyageai.EmbeddingOption{}
		if model != "" {
			opts = append(opts, voyageai.WithModel(model))
		}
		return voyageai.NewEmbeddingProvider(opts...)

	default:
		return nil, fmt.Errorf("unknown embedding provider: %s (supported: openai, gemini, voyageai)", providerName)
	}
}

// convertQuerySource converts string query source to stage.QuerySourceType.
func convertQuerySource(source string) stage.QuerySourceType {
	switch source {
	case "last_user":
		return stage.QuerySourceLastUser
	case "last_n":
		return stage.QuerySourceLastN
	case "custom":
		return stage.QuerySourceCustom
	default:
		return stage.QuerySourceLastUser
	}
}

// buildStateStoreConfig creates state store config from request
func buildStateStoreConfig(req *TurnRequest) *pipeline.StateStoreConfig {
	if req.StateStoreConfig == nil {
		return nil
	}

	return &pipeline.StateStoreConfig{
		Store:          req.StateStoreConfig.Store,
		ConversationID: req.ConversationID,
		UserID:         req.StateStoreConfig.UserID,
		Metadata:       req.StateStoreConfig.Metadata,
	}
}

// buildProviderConfig creates provider config from request.
// When the state store implements runtimestatestore.MessageLog, it is wired for
// per-round write-through so tool-loop messages survive a mid-loop error.
func buildProviderConfig(req *TurnRequest) *stage.ProviderConfig {
	cfg := &stage.ProviderConfig{
		MaxTokens:   req.MaxTokens,
		Temperature: float32(req.Temperature),
		Seed:        req.Seed,
	}
	if req.StateStoreConfig != nil && req.StateStoreConfig.Store != nil && req.ConversationID != "" {
		if ml, ok := req.StateStoreConfig.Store.(runtimestatestore.MessageLog); ok {
			cfg.MessageLog = ml
			cfg.MessageLogConvID = req.ConversationID
		}
	}
	// The run's tools: the stage offers and runs tools from its toolset alone.
	cfg.Toolset = req.Toolset
	cfg.CallOrigin = CallOriginFor(req.RunID, req.ConversationID)
	cfg.RequestMessages = withoutStoredSystemPrompt
	return cfg
}

// withoutStoredSystemPrompt leaves out the system message at the head of the
// history. Arena's save stage stores each turn's rendered system prompt there
// so the run's transcript shows it, and the next turn loads it back as
// history. Sent as it is, the request folds it into the turn's own, freshly
// rendered prompt (PredictionRequest.NormalizeMessages), so from the second
// turn on every call carried the prompt twice. Only the request is
// rewritten: the stored transcript keeps the message.
func withoutStoredSystemPrompt(msgs []types.Message) []types.Message {
	if len(msgs) == 0 || msgs[0].Role != "system" {
		return msgs
	}
	return msgs[1:]
}

// CallOriginFor is the run a turn's tool calls belong to. A tool that stores a
// file it presents (a mock_outputs file) files it under this run, beside the
// media the externalizer stores, which uses the conversation ID as its run ID
// too when the run has none of its own.
func CallOriginFor(runID, conversationID string) tools.CallOrigin {
	if runID == "" {
		runID = conversationID
	}
	return tools.CallOrigin{RunID: runID, SessionID: runID, ConversationID: conversationID}
}

// defaultArenaMaxCostUSD is the cost cap applied to every Arena turn when no
// explicit max_cost_usd is configured. 0/unset in the scenario always maps to
// this value — Arena never allows unlimited cost runs.
const defaultArenaMaxCostUSD = 2.00

// ToolPolicyFor returns the tool policy a scenario's turns run under, with the
// scenario's limits applied (see buildToolPolicy). The duplex path hands it to
// the realtime stage that runs the session's tool calls.
func ToolPolicyFor(scenario *arenaconfig.Scenario) *pipeline.ToolPolicy {
	return buildToolPolicy(scenario)
}

// buildToolPolicy constructs the tool policy a turn's provider stage runs under:
// the scenario's host policy with the scenario's limits applied
// (pipeline.ApplyLimits). Resource limits are the operator's, so they come from
// the scenario alone. The tool_policy.max_rounds and max_tool_calls_per_turn a
// pack ships on its prompt are deprecated and limit nothing unless the scenario
// sets limits.use_pack_limits, and then they can only narrow these limits.
// UsePackLimits is set from the scenario alone, never from pack content.
//
// It always returns a non-nil *pipeline.ToolPolicy with finite safety caps:
//   - MaxRounds: the lower of the scenario's tool_policy.max_rounds (when >0)
//     and limits.max_rounds, else the runtime default (50)
//   - MaxCostUSD: scenario value if >0, else defaultArenaMaxCostUSD ($2.00)
//   - MaxIdenticalToolCalls: scenario value if >0, else 3
//
// MaxCostUSD and MaxIdenticalToolCalls are runtime-only safety caps with no
// pack equivalent, so Arena's defaults for them stand.
func buildToolPolicy(scenario *arenaconfig.Scenario) *pipeline.ToolPolicy {
	return pipeline.ApplyLimits(rawToolPolicy(scenario), scenarioLimits(scenario))
}

// scenarioLimits returns the scenario's limits as the runtime's, nil-safe.
func scenarioLimits(scenario *arenaconfig.Scenario) limits.Limits {
	if scenario == nil {
		return limits.Limits{}
	}
	return scenario.Limits.RuntimeLimits()
}

// rawToolPolicy is the scenario's host tool policy before its limits are
// applied. Composition agent steps take this one, with the limits alongside:
// the executor works out each step's rounds itself, and a policy already capped
// at the tool loop's limit would cap agent_step_max_rounds at it too.
func rawToolPolicy(scenario *arenaconfig.Scenario) *pipeline.ToolPolicy {
	const defaultIdentical = 3

	policy := &pipeline.ToolPolicy{
		MaxCostUSD:            defaultArenaMaxCostUSD,
		MaxIdenticalToolCalls: defaultIdentical,
	}

	if scenario == nil || scenario.ToolPolicy == nil {
		return policy
	}

	sp := scenario.ToolPolicy
	policy.ToolChoice = sp.ToolChoice
	policy.MaxToolCallsPerTurn = sp.MaxToolCallsPerTurn
	policy.Blocklist = sp.Blocklist

	if sp.MaxRounds > 0 {
		policy.MaxRounds = sp.MaxRounds
	}
	if sp.MaxCostUSD > 0 {
		policy.MaxCostUSD = sp.MaxCostUSD
	}
	if sp.MaxIdenticalToolCalls > 0 {
		policy.MaxIdenticalToolCalls = sp.MaxIdenticalToolCalls
	}

	return policy
}

// buildMediaConfig creates media externalizer config
func buildMediaConfig(conversationID string, mediaStorage storage.MediaStorageService) *stage.MediaExternalizerConfig {
	if mediaStorage == nil {
		return nil
	}

	return &stage.MediaExternalizerConfig{
		Enabled:         true,
		StorageService:  mediaStorage,
		SizeThresholdKB: mediaExternalizerThresholdKB,
		DefaultPolicy:   "retain",
		RunID:           conversationID,
		ConversationID:  conversationID,
	}
}

// buildMediaConvertConfig creates media conversion config from provider capabilities.
// Returns nil if the provider doesn't support multimodal or has no format restrictions.
func buildMediaConvertConfig(provider providers.Provider) *stage.MediaConvertConfig {
	// Check if provider supports multimodal
	mp := providers.GetMultimodalProvider(provider)
	if mp == nil {
		return nil
	}

	caps := mp.GetMultimodalCapabilities()

	// Only create config if provider has format restrictions
	hasFormats := len(caps.AudioFormats) > 0 || len(caps.ImageFormats) > 0 || len(caps.VideoFormats) > 0
	if !hasFormats {
		return nil
	}

	cfg := stage.DefaultMediaConvertConfig()
	cfg.TargetAudioFormats = caps.AudioFormats
	cfg.TargetImageFormats = caps.ImageFormats
	cfg.TargetVideoFormats = caps.VideoFormats
	cfg.AudioConverterConfig = media.DefaultAudioConverterConfig()
	cfg.PassthroughOnError = true // Don't fail if conversion fails, let provider handle it

	logger.Debug("Media conversion configured",
		"audio_formats", caps.AudioFormats,
		"image_formats", caps.ImageFormats,
		"video_formats", caps.VideoFormats,
	)

	return &cfg
}

// isMockProvider checks if provider is a mock type
func isMockProvider(provider providers.Provider) bool {
	_, isMock := provider.(*mock.Provider)
	_, isMockTool := provider.(*mock.ToolProvider)
	return isMock || isMockTool
}

// convertTruncationStrategy converts string strategy to stage.TruncationStrategy
func convertTruncationStrategy(strategy string) stage.TruncationStrategy {
	switch strategy {
	case "oldest":
		return stage.TruncateOldest
	case "fail":
		return stage.TruncateFail
	case "summarize":
		return stage.TruncateSummarize
	case "relevance":
		return stage.TruncateLeastRelevant
	default:
		return stage.TruncateOldest
	}
}

// buildStagePipeline constructs a stage-based pipeline for execution.
// This replaces the middleware chain with streaming stages for better performance.
func (e *PipelineExecutor) buildStagePipeline(
	req *TurnRequest, baseVariables map[string]string,
) (*stage.StreamPipeline, error) {
	if err := checkSkillToolGrants(req); err != nil {
		return nil, err
	}
	logger.Debug("Building stage pipeline", "provider_type", fmt.Sprintf("%T", req.Provider))
	builder := stage.NewPipelineBuilderWithConfig(e.turnPipelineConfig(req))
	turnState := stage.NewTurnState()

	// Merge prompt vars into base variables
	mergedVars := mergeStringMaps(baseVariables, req.PromptVars)

	var stages []stage.Stage

	// 0. State store load + turn index
	if storeConfig := buildStateStoreConfig(req); storeConfig != nil {
		stages = append(stages,
			stage.NewStateStoreLoadStageWithTurnState(storeConfig, turnState),
			arenastages.NewTurnIndexStageWithTurnState(turnState),
		)
	}

	// 1-5a. Variable/prompt/context/template plus skill, mock, context-builder
	// and media-convert stages (all skipped for composition turns).
	stages = e.appendPromptContextStages(stages, req, mergedVars, turnState)

	// 5b. Input recording stage (opt-in via RecordingConfig), for composition
	// turns only. The provider stage forwards the turn's user message with
	// its timestamp, so the output recording stage already records it; an
	// input stage too recorded every user message twice, the first copy
	// with a zero timestamp.
	if req.ActiveComposition != nil {
		stages = appendRecordingStage(stages, req, stage.RecordingPositionInput)
	}
	// 5c. Input audio monitor tap (opt-in via AudioRouter); after recording so
	// the recording stage always sees every chunk before observers do.
	stages = appendMonitorTap(stages, req, stage.RecordingPositionInput)

	// 6. Provider (normal turns) or composition (RFC 0010) stage.
	stages, err := e.appendProviderOrCompositionStage(stages, req, mergedVars, turnState)
	if err != nil {
		return nil, err
	}

	// 7-10. Output recording/monitor, media externalization, assertions, and
	// arena state store save.
	stages = e.appendPostProviderStages(stages, req, turnState)

	// Chain all stages together
	// The emitter makes the pipeline publish stage.* and pipeline.* lifecycle
	// events on the event bus, for its subscribers (the TUI log, the web
	// server's /api/events stream). Session recordings do not hold them: the
	// recording's event store subscribes to stream.interrupted only.
	return builder.WithEventEmitter(emitterFromRequest(req)).Chain(stages...).Build()
}

// appendPromptContextStages adds the variable/prompt/context/template stages
// plus skill, mock-context, context-builder and media-convert stages. All are
// skipped for composition turns (RFC 0010), where CompositionStage builds its
// own per-step sub-pipelines and there is no top-level prompt_task to assemble.
func (e *PipelineExecutor) appendPromptContextStages(
	stages []stage.Stage, req *TurnRequest, mergedVars map[string]string, turnState *stage.TurnState,
) []stage.Stage {
	if req.ActiveComposition != nil {
		return stages
	}

	// 1-4. Variable provider, prompt assembly, context extraction, template.
	stages = append(stages,
		stage.NewVariableProviderStageWithVarsAndTurnState(mergedVars, nil, turnState),
		stage.NewPromptAssemblyStageWithTurnState(req.PromptRegistry, req.TaskType, mergedVars, turnState),
		arenastages.NewScenarioContextExtractionStageWithTurnState(req.Scenario, turnState),
		stage.NewTemplateStageWithTurnState(emitterFromRequest(req), turnState),
	)

	// 4b. Append preloaded skill instructions to system_prompt so skills marked
	// preload: true are active from the start of each state that admits them,
	// without requiring the model to call skill__activate.
	if instructions := e.skillInstructionsFor(req); instructions != "" {
		stages = append(stages,
			arenastages.NewSkillInstructionStageWithTurnState(instructions, turnState),
		)
	}

	// 4a. Mock scenario context (for mock providers only)
	if isMockProvider(req.Provider) {
		logger.Debug("Adding MockScenarioContext stage", "scenario_id", req.Scenario.ID)
		stages = append(stages, arenastages.NewMockScenarioContextStageWithTurnState(req.Scenario, turnState))
	} else {
		logger.Debug("Skipping MockScenarioContext stage - not a mock provider",
			"provider_type", fmt.Sprintf("%T", req.Provider))
	}

	// 5. Context builder (if policy exists)
	if cb := contextBuilderStageFor(req, turnState); cb != nil {
		stages = append(stages, cb)
	}

	// 5a. Media conversion stage - converts media to provider-supported formats
	if mediaConvertConfig := buildMediaConvertConfig(req.Provider); mediaConvertConfig != nil {
		stages = append(stages, stage.NewMediaConvertStage(mediaConvertConfig))
	}

	return stages
}

// stepProviderResolver picks the provider each composition prompt/agent step
// runs on (RFC 0017), by the same rule as the SDK: the key
// arenaconfig.StepProviderKey names, bound through the run's provider binding.
// The default key runs on the scenario's provider, as every step did before.
func (e *PipelineExecutor) stepProviderResolver(req *TurnRequest) func(*composition.Step) (providers.Provider, error) {
	return func(step *composition.Step) (providers.Provider, error) {
		key := arenaconfig.StepProviderKey(req.PromptProviders, step)
		if !prompt.IsNamedProviderKey(key) {
			return req.runProvider(), nil
		}
		if e.providerBinding == nil {
			return nil, fmt.Errorf("provider %q: %w", key, evals.ErrNoBinding)
		}
		prov, err := e.providerBinding.LLM(key)
		if err != nil {
			return nil, fmt.Errorf("provider %q: %w", key, err)
		}
		return prov, nil
	}
}

// appendProviderOrCompositionStage adds the CompositionStage for composition
// turns (RFC 0010) or the normal LLM ProviderStage otherwise. Consent/chaos
// tool hooks and pack-declared guardrail provider hooks run inline in the
// provider/composition hook chain, identically to the SDK; no separate stage.
func (e *PipelineExecutor) appendProviderOrCompositionStage(
	stages []stage.Stage, req *TurnRequest, mergedVars map[string]string, turnState *stage.TurnState,
) ([]stage.Stage, error) {
	guardrailHooks, err := loadGuardrailHooks(req, mergedVars, e.mediaStorage)
	if err != nil {
		return nil, err
	}

	if req.ActiveComposition == nil {
		providerConfig := buildProviderConfig(req)
		return append(stages, e.buildProviderStage(req, providerConfig, turnState, guardrailHooks)), nil
	}

	emitter := emitterFromRequest(req)
	hookReg := buildHookRegistry(req, guardrailHooks)
	// BaseMetadata propagates mock_scenario_id (and future per-turn metadata)
	// into composition sub-pipelines so the mock provider can key per-step
	// responses against the right scenario.
	baseMetadata := map[string]interface{}{}
	if req.Scenario != nil && req.Scenario.ID != "" && isMockProvider(req.Provider) {
		baseMetadata["mock_scenario_id"] = req.Scenario.ID
	}
	deps := stage.CompositionExecutorDeps{
		PromptRegistry:  req.PromptRegistry,
		Provider:        req.Provider,
		ToolRegistry:    e.compositionRegistry(req),
		Emitter:         emitter,
		HookRegistry:    hookReg,
		BaseVariables:   mergedVars,
		SchemaResolver:  stage.NewFileSchemaResolver(req.BaseDir),
		BaseMetadata:    baseMetadata,
		ResolveProvider: e.stepProviderResolver(req),
		// Each step is offered, and may call, only the tools the runtime
		// computes for it from the run's catalog.
		ToolCatalog: req.ToolCatalog,
		ToolScope:   req.ToolScope,
		// The host policy as it is, before the limits: the executor applies
		// Limits to each step itself, and an agent step's rounds are the lower of
		// this policy's MaxRounds and agent_step_max_rounds.
		ToolPolicy: rawToolPolicy(req.Scenario),
		Limits:     scenarioLimits(req.Scenario),
		CallOrigin: CallOriginFor(req.RunID, req.ConversationID),
	}
	// A step's tool calls count toward the workflow's tool-call limit, and the
	// workflow's tool-call and wall-time limits stop a step before the call
	// that would go past them: the resolver is also the composition's
	// ToolCallLimiter and ToolCallReserver.
	if rec, ok := req.WorkflowStateResolver.(stage.ToolCallRecorder); ok {
		deps.ToolCallRecorder = rec
	}
	// RFC 0010 Task 5: when a per-run recorder is wired, build the
	// CompositionStage with it so step outputs, branch targets, and parallel
	// statuses are captured for composition_* assertions.
	if req.CompositionRecorder != nil {
		return append(stages, stage.NewCompositionStageWithRecorder(
			"composition", req.ActiveComposition, deps, req.CompositionRecorder,
		)), nil
	}
	return append(stages, stage.NewCompositionStage("composition", req.ActiveComposition, deps)), nil
}

// compositionRegistry returns the registry composition steps find their
// executors in. Steps don't use the run's toolset, so a run with a client gets
// a registry of its own that adds the client's executor.
func (e *PipelineExecutor) compositionRegistry(req *TurnRequest) *tools.Registry {
	reg := e.registryFor(req)
	if req.Client == nil {
		return reg
	}
	reg = reg.Child()
	reg.RegisterExecutor(req.Client.Executor())
	return reg
}

// appendPostProviderStages adds the output recording/monitor, media
// externalization, assertion, and arena state-store-save stages that run after
// the provider/composition stage.
func (e *PipelineExecutor) appendPostProviderStages(
	stages []stage.Stage, req *TurnRequest, turnState *stage.TurnState,
) []stage.Stage {
	// 7a. Output recording stage (opt-in via RecordingConfig)
	stages = appendRecordingStage(stages, req, stage.RecordingPositionOutput)
	// 7b. Output audio monitor tap (opt-in via AudioRouter); after recording.
	stages = appendMonitorTap(stages, req, stage.RecordingPositionOutput)

	// 7b. Media externalization (if configured)
	if mediaConfig := buildMediaConfig(req.ConversationID, e.mediaStorage); mediaConfig != nil {
		stages = append(stages, stage.NewMediaExternalizerStage(mediaConfig))
	}

	// 8. Assertion stage - must run before state store save
	if len(req.Assertions) > 0 {
		assertionStage := arenastages.NewArenaAssertionStage(req.Assertions)
		if runner, ok := req.TurnEvalRunner.(arenastages.TurnEvalRunner); ok {
			assertionStage.WithTurnEvalRunner(runner, req.ConversationID)
		}
		stages = append(stages, assertionStage)
	}

	// 10. Arena state store save - saves messages with assertion metadata
	if req.StateStoreConfig != nil && req.ConversationID != "" {
		storeConfig := buildStateStoreConfig(req)
		saveStage := arenastages.NewArenaStateStoreSaveStageWithTurnState(storeConfig, turnState)
		if req.EventBus != nil {
			saveStage = saveStage.WithLiveMessages(req.EventBus, req.RunID, req.RunID, req.ConversationID)
		}
		stages = append(stages, saveStage)
	}

	return stages
}

// mergeStringMaps returns a new map containing all of base with override
// applied on top (override wins on key collisions).
func mergeStringMaps(base, override map[string]string) map[string]string {
	merged := make(map[string]string, len(base)+len(override))
	for k, v := range base {
		merged[k] = v
	}
	for k, v := range override {
		merged[k] = v
	}
	return merged
}

// handleExecutionError processes pipeline execution errors
func (e *PipelineExecutor) handleExecutionError(provider providers.Provider, err error) error {
	if valErr, ok := err.(*pipeline.ValidationError); ok {
		logger.LLMError(provider.ID(), "assistant", valErr)
		return fmt.Errorf("validation failed: %w", valErr)
	}

	logger.LLMError(provider.ID(), "assistant", err)
	return fmt.Errorf("pipeline execution failed: %w", err)
}

// appendRecordingStage adds a RecordingStage if recording is configured.
// Recording is gated on a non-nil EventStore — without one, the stage
// has no destination for its writes.
func appendRecordingStage(stages []stage.Stage, req *TurnRequest, position stage.RecordingPosition) []stage.Stage {
	if req.RecordingConfig == nil || req.EventStore == nil {
		return stages
	}
	cfg := *req.RecordingConfig
	cfg.Position = position
	cfg.SessionID = req.RunID
	cfg.ConversationID = req.ConversationID
	return append(stages, stage.NewRecordingStage(req.EventStore, cfg))
}

// appendMonitorTap adds a MonitorTap stage at the given position when an
// AudioRouter is wired into the request. No-op when req.AudioRouter is nil.
//
// Callers should invoke this AFTER appendRecordingStage so that recording
// always observes every audio chunk first; the monitor tap is observational
// and a misbehaving consumer (slow LocalSink, dropped SSE) cannot affect
// recording correctness.
func appendMonitorTap(stages []stage.Stage, req *TurnRequest, position stage.RecordingPosition) []stage.Stage {
	if req == nil || req.AudioRouter == nil {
		return stages
	}
	return append(stages, arenaaudio.NewMonitorTap(req.AudioRouter, arenaaudio.MonitorTapConfig{
		Position: position,
	}))
}

// emitterFromRequest creates an event emitter from a TurnRequest's event bus.
// Returns nil if no event bus is configured, which is safe — ProviderStage
// treats a nil emitter as "no telemetry".
func emitterFromRequest(req *TurnRequest) *events.Emitter {
	if req.EventBus == nil {
		return nil
	}
	return events.NewEmitter(req.EventBus, req.RunID, req.RunID, req.ConversationID)
}

// buildHookRegistry assembles a *hooks.Registry from consent/chaos tool hooks
// and the caller-supplied guardrail provider hooks. Returns nil when there are
// no hooks (ProviderStage and CompositionStage treat nil as "no hooks").
func buildHookRegistry(req *TurnRequest, guardrailHooks []hooks.ProviderHook) *hooks.Registry {
	var toolHooks []hooks.ToolHook
	if len(req.ConsentOverrides) > 0 {
		toolHooks = append(toolHooks, consent.NewSimulationHook())
	}
	if req.ChaosConfig != nil {
		toolHooks = append(toolHooks, chaos.NewHook())
	}
	if h := toolResultHook(req); h != nil {
		toolHooks = append(toolHooks, h)
	}
	if len(toolHooks) == 0 && len(guardrailHooks) == 0 {
		return nil
	}
	opts := make([]hooks.Option, 0, len(toolHooks)+len(guardrailHooks))
	for _, h := range guardrailHooks {
		opts = append(opts, hooks.WithProviderHook(h))
	}
	for _, h := range toolHooks {
		opts = append(opts, hooks.WithToolHook(h))
	}
	return hooks.NewRegistry(opts...)
}

// toolResultHook rewrites the results of the tools the scenario's
// tool_result_transforms name, or is nil when it names none.
func toolResultHook(req *TurnRequest) *toolresult.Hook {
	if req.Scenario == nil {
		return nil
	}
	return toolresult.NewHook(req.Scenario.ToolResultTransforms, toolresult.Run{
		ConfigDir: req.BaseDir, Scenario: req.Scenario.ID, Trial: req.SelfPlayTrial, Seed: req.SelfPlayRunSeed,
	})
}

// buildProviderStage creates a provider stage, attaching hooks for consent
// simulation, chaos injection, and pack-declared guardrails when configured.
// guardrailHooks are produced by loadGuardrailHooks in the caller — passing
// them here keeps template lookup co-located with the rest of the pipeline
// construction, and keeps the unknown-type error on the caller's path where it
// can fail the turn.
func (e *PipelineExecutor) buildProviderStage(
	req *TurnRequest, providerConfig *stage.ProviderConfig, turnState *stage.TurnState,
	guardrailHooks []hooks.ProviderHook,
) stage.Stage {
	toolPolicy := buildToolPolicy(req.Scenario)
	emitter := emitterFromRequest(req)
	hookReg := buildHookRegistry(req, guardrailHooks)
	ps := stage.NewProviderStageWithTurnState(
		req.Provider, e.registryFor(req), toolPolicy, providerConfig, emitter, hookReg, turnState,
	)
	// Workflow runs only. This is what lets a workflow__transition take effect
	// within the turn that called it — the tool loop asks the resolver between
	// rounds, commits the pending transition and continues as the destination
	// state. Without it the machine still advances, but the destination does
	// not speak until some later scripted turn arrives.
	if req.WorkflowStateResolver != nil {
		resolver := resolverForTurn(req.WorkflowStateResolver, turnState)
		ps.SetWorkflowStateResolver(withStateProviders(resolver, req, providerConfig.CallParams()))
	}
	return ps
}

// TurnBindableResolver is a stage.WorkflowStateResolver that renders a state's
// prompt with one turn's variables once bound to that turn's TurnState. The
// resolver outlives the turn (it belongs to the run), while the variables
// VariableProviderStage resolves belong to the turn.
type TurnBindableResolver interface {
	ForTurn(turnState *stage.TurnState) stage.WorkflowStateResolver
}

// resolverForTurn binds resolver to turnState when it can be bound, so a
// handoff renders with the variables the turn's own prompt rendered with.
func resolverForTurn(resolver stage.WorkflowStateResolver, turnState *stage.TurnState) stage.WorkflowStateResolver {
	if b, ok := resolver.(TurnBindableResolver); ok {
		return b.ForTurn(turnState)
	}
	return resolver
}

// loadGuardrailHooks resolves pack-declared validators for this turn and
// wraps them as ProviderHooks via the shared factory. Returns nil (no hooks)
// when there's no prompt registry, no template, or the template has no
// validators — those are normal cases, not errors. A template-load failure
// is logged and treated the same as "no validators": the run continues with
// guardrails disabled rather than failing the entire pipeline construction,
// matching the previous GuardrailEvalStage's silent-no-op behavior.
//
// A validator naming an unregistered eval type IS an error, and it fails the
// turn. This used to call the lenient guardrails.ValidatorsToHooks, which logged
// a warning and dropped the entry, so a typo left the conversation unprotected
// while the run reported healthy — fail-open on a safety control. Guardrails are
// the one thing that must not degrade quietly, and a warning buried in a CI log
// is not a substitute for a failed run. CompileValidators returns no hooks at
// all on a fatal error, so a caller cannot proceed with a partial set.
//
// Unusable *params* remain lenient inside CompileValidators: a pack authored
// against a newer runtime can legitimately carry params this build does not
// understand, and refusing to load would make packs forward-incompatible.
func loadGuardrailHooks(
	req *TurnRequest, vars map[string]string, store storage.MediaStorageService,
) ([]hooks.ProviderHook, error) {
	return LoadTaskGuardrailsWithStorage(req.PromptRegistry, req.TaskType, vars, store)
}

// LoadTaskGuardrails compiles the validators the prompt for taskType declares
// into provider hooks, with no media storage: a guardrail that reads stored
// media sees only inline media.
//
// Deprecated: use LoadTaskGuardrailsWithStorage with the run's media storage.
func LoadTaskGuardrails(
	registry *prompt.Registry, taskType string, vars map[string]string,
) ([]hooks.ProviderHook, error) {
	return LoadTaskGuardrailsWithStorage(registry, taskType, vars, nil)
}

// LoadTaskGuardrailsWithStorage compiles the validators the prompt for taskType declares
// into provider hooks, by loadGuardrailHooks' rules: no registry, no task, a
// template that fails to load, or no validators all mean no hooks, and only an
// unregistered validator type is an error. The duplex voice path calls it too,
// so both paths enforce the same set.
//
// store is the run's media storage: a guardrail that reads stored media
// (image_moderation, audio_emotion) resolves a part's storage reference
// through it. Nil leaves such a guardrail with only inline media.
func LoadTaskGuardrailsWithStorage(
	registry *prompt.Registry, taskType string, vars map[string]string, store storage.MediaStorageService,
) ([]hooks.ProviderHook, error) {
	if registry == nil {
		return nil, nil
	}
	// A composition/workflow entry state has no prompt_task, so there is no pack
	// prompt to source guardrails from. Skip quietly — loading a template for an
	// empty task would fail with "prompt not found" and log a misleading warning.
	if taskType == "" {
		return nil, nil
	}
	tmpl, err := registry.LoadTemplate(taskType, vars, "")
	if err != nil {
		logger.Warn("Skipping pack guardrails: template load failed",
			"task_type", taskType, "error", err)
		return nil, nil
	}
	if tmpl == nil || len(tmpl.Validators) == 0 {
		return nil, nil
	}
	var opts []guardrails.GuardrailOption
	if store != nil {
		opts = append(opts, guardrails.WithMediaStorage(store))
	}
	compiled, err := guardrails.CompileValidatorsWithOptions(tmpl.Validators, nil, opts...)
	if err != nil {
		return nil, fmt.Errorf("task %q: %w", taskType, err)
	}
	return compiled, nil
}

// Execute runs the conversation through the pipeline and returns the new messages generated.
// This is the new flattened API that works directly with message lists.
//
// Input: history (existing conversation) + userMessage (new user input)
// Output: all new messages generated (assistant messages, tool results, etc.)
func (e *PipelineExecutor) Execute(
	ctx context.Context,
	req *TurnRequest,
	userMessage *types.Message,
) error {
	// Inject consent overrides into context if present
	if len(req.ConsentOverrides) > 0 {
		ctx = consent.WithConsentOverrides(ctx, req.ConsentOverrides)
		ctx = consent.WithToolRegistry(ctx, e.registryFor(req))
	}

	// Inject chaos config into context if present
	if req.ChaosConfig != nil {
		ctx = chaos.WithConfig(ctx, req.ChaosConfig)
	}

	// Build base variables and stage pipeline
	baseVariables := buildBaseVariables(req.Region)
	p, err := e.buildStagePipeline(req, baseVariables)
	if err != nil {
		return fmt.Errorf("failed to build stage pipeline: %w", err)
	}

	// Log the call
	logger.LLMCall(req.Provider.ID(), "assistant", 1, req.Temperature, "max_tokens", req.MaxTokens)

	// Create input element from user message
	inputElem := stage.StreamElement{
		Message: userMessage,
	}

	// Execute pipeline synchronously
	_, err = p.ExecuteSync(ctx, inputElem)
	if err != nil {
		return e.handleExecutionError(req.Provider, err)
	}

	logger.Debug("Stage pipeline execution completed successfully")
	return nil
}

// StreamingStagesConfig controls which optional stages are included in the
// streaming pipeline built by buildCommonStreamingStages.
type StreamingStagesConfig struct {
	// IncludeTurnIndex adds a TurnIndex stage after StateStore load (self-play).
	IncludeTurnIndex bool
	// IncludeScenarioContextExtraction adds ScenarioContextExtraction after PromptAssembly (scripted).
	IncludeScenarioContextExtraction bool
	// IncludeStripToolMessages adds StripToolMessages after Template (self-play).
	IncludeStripToolMessages bool
	// IncludeMediaExternalizer adds media externalization (scripted).
	IncludeMediaExternalizer bool
	// IncludeAssertions adds the assertion stage (scripted).
	IncludeAssertions bool
	// UseArenaStateStoreSave uses ArenaStateStoreSave instead of StateStoreSave.
	UseArenaStateStoreSave bool
	// UseHooksProvider uses buildProviderStage (which wires hooks) instead of plain NewProviderStage.
	UseHooksProvider bool
}

// buildCommonStreamingStages constructs the stage pipeline for streaming execution.
// Both ScriptedExecutor and SelfPlayExecutor share the same core sequence;
// the StreamingStagesConfig toggles executor-specific stages.
func (e *PipelineExecutor) buildCommonStreamingStages(
	req *TurnRequest,
	cfg StreamingStagesConfig,
) (*stage.StreamPipeline, error) {
	if err := checkSkillToolGrants(req); err != nil {
		return nil, err
	}
	mergedVars := mergePromptVars(req)
	builder := stage.NewPipelineBuilderWithConfig(e.turnPipelineConfig(req))
	turnState := stage.NewTurnState()
	var stages []stage.Stage

	// StateStore load, variable/prompt/context/template and mock stages.
	stages = e.appendStreamingPromptStages(stages, req, cfg, mergedVars, turnState)

	// No input recording stage: the provider stage forwards the turn's user
	// message, and the output recording stage below records it once.
	// Input audio monitor tap (opt-in via AudioRouter).
	stages = appendMonitorTap(stages, req, stage.RecordingPositionInput)

	// Provider stage — pack guardrails run inline as ProviderHooks (same as SDK).
	stages, err := e.appendStreamingProviderStage(stages, req, cfg, mergedVars, turnState)
	if err != nil {
		return nil, err
	}

	// Output recording stage (opt-in via RecordingConfig)
	stages = appendRecordingStage(stages, req, stage.RecordingPositionOutput)
	// Output audio monitor tap (opt-in via AudioRouter); after recording.
	stages = appendMonitorTap(stages, req, stage.RecordingPositionOutput)

	// Media externalization, assertions, and state store save.
	stages = e.appendStreamingFinalizeStages(stages, req, cfg, turnState)

	// The emitter makes the pipeline publish stage.* and pipeline.* lifecycle
	// events on the event bus, for its subscribers (the TUI log, the web
	// server's /api/events stream). Session recordings do not hold them: the
	// recording's event store subscribes to stream.interrupted only.
	return builder.WithEventEmitter(emitterFromRequest(req)).Chain(stages...).Build()
}

// appendStreamingPromptStages adds the StateStore load (+turn index), variable
// injection, prompt assembly, optional scenario-context extraction, template,
// optional strip-tool-messages, mock scenario context, and optional context
// builder stages for the streaming pipeline.
func (e *PipelineExecutor) appendStreamingPromptStages(
	stages []stage.Stage, req *TurnRequest, cfg StreamingStagesConfig,
	mergedVars map[string]string, turnState *stage.TurnState,
) []stage.Stage {
	// StateStore Load stage
	if hasStateStore(req) {
		storeConfig := buildStateStoreConfig(req)
		stages = append(stages, stage.NewStateStoreLoadStageWithTurnState(storeConfig, turnState))
		if cfg.IncludeTurnIndex {
			stages = append(stages, arenastages.NewTurnIndexStageWithTurnState(turnState))
		}
	}

	// Variable injection + prompt assembly
	stages = append(stages,
		stage.NewVariableProviderStageWithVarsAndTurnState(mergedVars, nil, turnState),
		stage.NewPromptAssemblyStageWithTurnState(req.PromptRegistry, req.TaskType, mergedVars, turnState),
	)

	// Scenario context extraction (scripted only)
	if cfg.IncludeScenarioContextExtraction {
		stages = append(stages, arenastages.NewScenarioContextExtractionStageWithTurnState(req.Scenario, turnState))
	}

	// Template
	stages = append(stages, stage.NewTemplateStageWithTurnState(emitterFromRequest(req), turnState))

	// Strip tool messages (self-play only)
	if cfg.IncludeStripToolMessages {
		stages = append(stages, arenastages.NewStripToolMessagesStage())
	}

	// Mock scenario context (for mock providers only)
	if isMockProvider(req.Provider) {
		stages = append(stages, arenastages.NewMockScenarioContextStageWithTurnState(req.Scenario, turnState))
	}

	// Context builder (if policy exists) — scripted path
	if cfg.IncludeScenarioContextExtraction {
		if cb := contextBuilderStageFor(req, turnState); cb != nil {
			stages = append(stages, cb)
		}
	}

	return stages
}

// appendStreamingProviderStage adds the provider stage. Guardrail hooks are
// always resolved; buildProviderStage no-ops when there are no tool hooks AND
// no guardrail hooks. When neither hooks are requested a plain ProviderStage is
// used instead.
func (e *PipelineExecutor) appendStreamingProviderStage(
	stages []stage.Stage, req *TurnRequest, cfg StreamingStagesConfig,
	mergedVars map[string]string, turnState *stage.TurnState,
) ([]stage.Stage, error) {
	providerConfig := buildProviderConfig(req)
	guardrailHooks, err := loadGuardrailHooks(req, mergedVars, e.mediaStorage)
	if err != nil {
		return nil, err
	}
	if cfg.UseHooksProvider || len(guardrailHooks) > 0 {
		return append(stages, e.buildProviderStage(req, providerConfig, turnState, guardrailHooks)), nil
	}
	ps := stage.NewProviderStageWithTurnState(
		req.Provider, e.registryFor(req), buildToolPolicy(req.Scenario),
		providerConfig, emitterFromRequest(req), nil, turnState,
	)
	// Workflow runs: the same resolver the hooks path binds, so this turn's
	// tool calls are counted and its transitions take effect in the turn.
	if req.WorkflowStateResolver != nil {
		resolver := resolverForTurn(req.WorkflowStateResolver, turnState)
		ps.SetWorkflowStateResolver(withStateProviders(resolver, req, providerConfig.CallParams()))
	}
	return append(stages, ps), nil
}

// appendStreamingFinalizeStages adds the optional media externalization,
// assertion, and state-store-save stages for the streaming pipeline.
func (e *PipelineExecutor) appendStreamingFinalizeStages(
	stages []stage.Stage, req *TurnRequest, cfg StreamingStagesConfig, turnState *stage.TurnState,
) []stage.Stage {
	// Media externalization (scripted only)
	if cfg.IncludeMediaExternalizer && e.mediaStorage != nil {
		mediaConfig := buildMediaConfig(req.ConversationID, e.mediaStorage)
		stages = append(stages, stage.NewMediaExternalizerStage(mediaConfig))
	}

	// Assertion stage (scripted only)
	if cfg.IncludeAssertions && len(req.Assertions) > 0 {
		assertionStage := arenastages.NewArenaAssertionStage(req.Assertions)
		if runner, ok := req.TurnEvalRunner.(arenastages.TurnEvalRunner); ok {
			assertionStage.WithTurnEvalRunner(runner, req.ConversationID)
		}
		stages = append(stages, assertionStage)
	}

	// State store save
	if hasStateStore(req) {
		storeConfig := buildStateStoreConfig(req)
		if cfg.UseArenaStateStoreSave {
			saveStage := arenastages.NewArenaStateStoreSaveStageWithTurnState(storeConfig, turnState)
			if req.EventBus != nil {
				saveStage = saveStage.WithLiveMessages(req.EventBus, req.RunID, req.RunID, req.ConversationID)
			}
			stages = append(stages, saveStage)
		} else {
			stages = append(stages, stage.NewIncrementalSaveStageWithTurnState(
				// Arena reports surface model reasoning, so persist it (the runtime
				// default strips reasoning before the store). RunResult.Messages is
				// loaded back from the store, so without this the report shows none.
				&stage.IncrementalSaveConfig{StateStoreConfig: storeConfig, PersistReasoning: true},
				turnState,
			))
		}
	}

	return stages
}

// mergePromptVars merges base variables (from region) with request prompt vars.
func mergePromptVars(req *TurnRequest) map[string]string {
	baseVariables := buildBaseVariables(req.Region)
	mergedVars := make(map[string]string, len(baseVariables)+len(req.PromptVars))
	for k, v := range baseVariables {
		mergedVars[k] = v
	}
	for k, v := range req.PromptVars {
		mergedVars[k] = v
	}
	return mergedVars
}

// hasStateStore returns true if the request has a valid state store configuration.
func hasStateStore(req *TurnRequest) bool {
	return req.StateStoreConfig != nil && req.StateStoreConfig.Store != nil && req.ConversationID != ""
}
