package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/turnexecutors"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/statestore"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// AgentInfo describes one selectable agent in an Arena config. An "agent" is a
// prompt config, keyed by its task_type, carrying the system prompt and tools.
type AgentInfo struct {
	TaskType    string
	Description string
}

// Agents lists the prompt configs (agents) declared in the loaded config,
// sorted by task_type for stable ordering in pickers.
func (e *Engine) Agents() []AgentInfo {
	taskTypes := make([]string, 0, len(e.config.LoadedPromptConfigs))
	for _, pd := range e.config.LoadedPromptConfigs {
		if pd.TaskType != "" {
			taskTypes = append(taskTypes, pd.TaskType)
		}
	}
	sort.Strings(taskTypes)
	out := make([]AgentInfo, len(taskTypes))
	for i, tt := range taskTypes {
		out[i] = AgentInfo{TaskType: tt}
	}
	return out
}

// ProviderIDs lists the inference provider IDs declared in the loaded config,
// sorted for stable ordering.
func (e *Engine) ProviderIDs() []string {
	out := make([]string, 0, len(e.config.LoadedProviders))
	for id := range e.config.LoadedProviders {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// MissingRequiredVars returns the names of template variables the prompt for
// taskType declares as required but that are absent (or blank) in provided.
// The console uses this to prompt the user before chatting.
func (e *Engine) MissingRequiredVars(taskType string, provided map[string]string) ([]string, error) {
	pc, err := e.promptConfigForTaskType(taskType)
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, v := range pc.Spec.Variables {
		if !v.Required {
			continue
		}
		if val, ok := provided[v.Name]; !ok || val == "" {
			missing = append(missing, v.Name)
		}
	}
	return missing, nil
}

// promptConfigForTaskType finds the loaded prompt config whose task_type matches
// taskType. Returns an error if no match is found.
func (e *Engine) promptConfigForTaskType(taskType string) (*prompt.Config, error) {
	for _, pd := range e.config.LoadedPromptConfigs {
		if pd.TaskType != taskType {
			continue
		}
		if pd.Config == nil {
			return nil, fmt.Errorf("prompt config for task type %q has nil config", taskType)
		}
		cfg, ok := pd.Config.(*prompt.Config)
		if !ok {
			return nil, fmt.Errorf("prompt config for task type %q has invalid type", taskType)
		}
		return cfg, nil
	}
	return nil, fmt.Errorf("no prompt config found for task type %q", taskType)
}

// scriptedExecutorFrom reaches the scripted TurnExecutor through whatever
// ConversationExecutor shape BuildEngineComponents produced. Mirrors
// evalOrchestratorFrom. Returns nil if none can be reached.
func scriptedExecutorFrom(executor ConversationExecutor) turnexecutors.TurnExecutor {
	switch ce := executor.(type) {
	case *DefaultConversationExecutor:
		return ce.scriptedExecutor
	case *CompositeConversationExecutor:
		if ce.defaultExecutor != nil {
			return ce.defaultExecutor.scriptedExecutor
		}
	}
	return nil
}

// InteractiveSessionOptions configures a live chat session.
type InteractiveSessionOptions struct {
	ProviderID string            // provider to chat against
	TaskType   string            // agent (prompt config) task_type
	Variables  map[string]string // user-supplied template variables
	RunEvals   bool              // when true, run config evals per turn for scores
}

// InteractiveSession drives one user turn at a time against a chosen agent and
// provider, persisting history under a fresh conversation ID. Guardrails fire
// automatically via the provider pipeline; assertions are never populated.
type InteractiveSession struct {
	engine         *Engine
	scripted       turnexecutors.TurnExecutor
	provider       providers.Provider
	scenario       *arenaconfig.Scenario
	taskType       string
	promptVars     map[string]string
	conversationID string
	runEvals       bool
}

// NewInteractiveSession builds a session. Errors if the provider or scripted
// executor cannot be resolved. Variables are merged over the config's
// prompt-config vars (user wins).
func (e *Engine) NewInteractiveSession(opts InteractiveSessionOptions) (*InteractiveSession, error) {
	provider, ok := e.providerRegistry.Get(opts.ProviderID)
	if !ok {
		return nil, fmt.Errorf("provider not found: %s", opts.ProviderID)
	}
	scripted := scriptedExecutorFrom(e.conversationExecutor)
	if scripted == nil {
		return nil, fmt.Errorf("scripted executor unavailable")
	}

	// Merge prompt-config vars (matched by task_type, not by map key which is the
	// ref ID for file-based configs) under the user's vars. This mirrors the
	// canonical pattern in conversation_executor.go:355-363.
	promptVars := map[string]string{}
	for _, pc := range e.config.LoadedPromptConfigs {
		if pc != nil && pc.TaskType == opts.TaskType {
			for k, v := range pc.Vars {
				promptVars[k] = v
			}
			break
		}
	}
	for k, v := range opts.Variables {
		promptVars[k] = v
	}

	scenario := &arenaconfig.Scenario{
		ID:        "interactive",
		TaskType:  opts.TaskType,
		Streaming: true,
	}

	return &InteractiveSession{
		engine:         e,
		scripted:       scripted,
		provider:       provider,
		scenario:       scenario,
		taskType:       opts.TaskType,
		promptVars:     promptVars,
		conversationID: fmt.Sprintf("interactive-%d", time.Now().UnixNano()),
		runEvals:       opts.RunEvals,
	}, nil
}

// SystemPrompt returns this session's rendered system prompt, or "" if it
// cannot be resolved.
//
// This exists so the console can show the system turn when the session opens
// rather than when the first turn completes — everything in a turn is persisted
// and broadcast together at the end, measured at ~5s after send.
//
// It deliberately goes through the same registry call the pipeline uses
// (LoadTemplate + render, via LoadWithVars) with the same task type, the same
// merged promptVars and the same empty model, rather than re-rendering the
// template separately. A second render path could drift, and showing a system
// prompt that differs from the one the model received would be worse than
// showing it late.
func (s *InteractiveSession) SystemPrompt() string {
	if s == nil || s.engine == nil || s.engine.promptRegistry == nil {
		return ""
	}
	assembled := s.engine.promptRegistry.LoadWithVars(s.taskType, s.turnVars(), "")
	if assembled == nil {
		return ""
	}
	return assembled.SystemPrompt
}

// turnVars returns the session's variables over the clock variables
// (current_date and the rest), read now: the clock spec.defaults.now pins, else
// the wall clock.
func (s *InteractiveSession) turnVars() map[string]string {
	return withClockVariables(s.engine.config, s.scenario, s.promptVars)
}

// ConversationID returns this session's persistence key.
func (s *InteractiveSession) ConversationID() string { return s.conversationID }

// Provider returns the resolved provider for this session. Used by the voice
// chat path to obtain the provider handle without a separate registry lookup.
func (s *InteractiveSession) Provider() providers.Provider { return s.provider }

// TaskType returns the agent (prompt config) task_type this session was
// created with. Voice callers (TUI and web) need it to build the
// arenaconfig.Scenario for a duplex run: both the ASM and composed-VAD duplex
// pipelines resolve the system prompt from req.Scenario.TaskType, so it must
// be carried over from the text session that resolved the provider.
func (s *InteractiveSession) TaskType() string { return s.taskType }

// RunEvalsEnabled reports whether eval scoring is on for this session.
func (s *InteractiveSession) RunEvalsEnabled() bool { return s.runEvals }

// SendUserMessage drives one live user turn and returns the assistant stream.
// Assertions are intentionally left nil so the assertion stage never runs;
// guardrails still fire inside the provider pipeline.
func (s *InteractiveSession) SendUserMessage(
	ctx context.Context,
	text string,
) (<-chan turnexecutors.MessageStreamChunk, error) {
	req := turnexecutors.TurnRequest{
		Provider:       s.provider,
		Scenario:       s.scenario,
		Temperature:    float64(s.engine.config.Defaults.Temperature),
		MaxTokens:      s.engine.config.Defaults.MaxTokens,
		Seed:           seedOrNil(s.engine.config.Defaults.Seed),
		PromptRegistry: s.engine.promptRegistry,
		TaskType:       s.taskType,
		PromptVars:     s.turnVars(),
		BaseDir:        s.engine.config.ConfigDir,
		ConversationID: s.conversationID,
		RunID:          s.conversationID,
		StateStoreConfig: &turnexecutors.StateStoreConfig{
			Store: s.engine.GetStateStore(),
		},
		ScriptedContent: text,
		EventBus:        s.engine.eventBus,
	}
	return s.scripted.ExecuteTurnStream(ctx, req)
}

// Messages loads the full transcript from the state store.
func (s *InteractiveSession) Messages(ctx context.Context) ([]types.Message, error) {
	state, err := s.loadState(ctx)
	if err != nil || state == nil {
		return nil, err
	}
	return state.Messages, nil
}

// loadState returns the conversation's stored state, nil when there is none.
func (s *InteractiveSession) loadState(ctx context.Context) (*statestore.ConversationState, error) {
	state, err := s.engine.GetStateStore().Load(ctx, s.conversationID)
	if errors.Is(err, statestore.ErrNotFound) {
		return nil, nil
	}
	return state, err
}

// RunEvals runs the config's evals against the current transcript and returns
// their raw scores. Returns nil when eval scoring is disabled for the session
// or the config declares no evals. Evals are pure primitives (no pass/fail).
func (s *InteractiveSession) RunEvals(ctx context.Context) ([]evals.EvalResult, error) {
	if !s.runEvals {
		return nil, nil
	}
	orch := s.engine.evalOrchestrator
	if orch == nil || !orch.HasEvals() {
		return nil, nil
	}
	msgs, err := s.Messages(ctx)
	if err != nil {
		return nil, err
	}
	return orch.RunSessionEvals(ctx, msgs, s.conversationID), nil
}

// HasConfigEvals reports whether the config declares any evals the console can
// run for scores.
func (e *Engine) HasConfigEvals() bool {
	return e.evalOrchestrator != nil && e.evalOrchestrator.HasEvals()
}

// SupportsVoice reports whether the loaded config can drive a duplex voice
// session: any scenario declaring a Duplex block, or any provider that supports
// realtime audio input (see VoiceProviderIDs).
func (e *Engine) SupportsVoice() bool {
	if e.hasDuplexScenario() {
		return true
	}
	return len(e.VoiceProviderIDs()) > 0
}

// hasDuplexScenario reports whether the config declares a realtime audio
// conversation at all.
func (e *Engine) hasDuplexScenario() bool {
	for _, sc := range e.config.LoadedScenarios {
		if sc != nil && sc.Duplex != nil {
			return true
		}
	}
	return false
}

// VoiceProviderIDs lists the loaded provider IDs whose constructed provider
// supports realtime duplex audio input, so the web console offers the voice
// control only for models that can actually do it. It asks each provider its own
// capability (providers.StreamInputSupport.SupportsStreamInput) rather than
// pattern-matching config keys — so it tracks whatever the OpenAI / Gemini / mock
// providers report (OpenAI gates on realtime models, Gemini Live always
// supports it, the mock always does) and correctly excludes plain-text models.
// Sorted for stable ordering.
func (e *Engine) VoiceProviderIDs() []string {
	// --mock-provider replaces every provider with a mock, and the mock claims
	// realtime audio unconditionally — so asking the providers here would report
	// any config as voice-capable and the console would offer a voice call on a
	// plain text demo. Answer from the capability the REAL providers reported
	// before they were swapped out (captured by EnableMockProviderMode), which
	// keeps genuinely voice-capable configs working under --mock-provider.
	if e.mockProviderMode {
		// Copy into a non-nil slice so this marshals as [] rather than null,
		// matching the live path below.
		return append(make([]string, 0, len(e.realVoiceProviderIDs)), e.realVoiceProviderIDs...)
	}
	out := make([]string, 0)
	if e.providerRegistry == nil {
		return out
	}
	for _, id := range e.ProviderIDs() {
		if prov, ok := e.providerRegistry.Get(id); ok && providerSupportsRealtimeAudio(prov) {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// providerSupportsRealtimeAudio reports whether a constructed provider accepts
// streaming audio input — the same capability the duplex executor relies on to
// run a realtime session. This is the authoritative signal; the provider owns
// the logic (OpenAI gates on the model name, Gemini always supports it), so this
// stays correct as providers evolve without re-encoding their rules here.
func providerSupportsRealtimeAudio(p providers.Provider) bool {
	si, ok := p.(providers.StreamInputSupport)
	if !ok {
		return false
	}
	for _, ct := range si.SupportsStreamInput() {
		if ct == types.ContentTypeAudio {
			return true
		}
	}
	return false
}

// Cost sums per-message cost across the transcript, and what voicing its
// spoken cues cost.
func (s *InteractiveSession) Cost(ctx context.Context) (types.CostInfo, error) {
	state, err := s.loadState(ctx)
	if err != nil || state == nil {
		return types.CostInfo{}, err
	}
	msgs := state.Messages
	var total types.CostInfo
	addCostFromMetaKey(&total, state.Metadata, cueCostMetaKey)
	for i := range msgs {
		if msgs[i].CostInfo == nil {
			continue
		}
		addCost(&total, msgs[i].CostInfo)
	}
	return total, nil
}
