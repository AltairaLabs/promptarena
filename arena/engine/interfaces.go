package engine

import (
	"context"
	"time"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/assertions"
	arenaaudio "github.com/AltairaLabs/promptarena/v2/arena/audio"
	"github.com/AltairaLabs/promptarena/v2/arena/clientsim"
	"github.com/AltairaLabs/promptarena/v2/arena/turnexecutors"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	audioseam "github.com/AltairaLabs/PromptKit/runtime/v2/audio"
	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/composition/team"
	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/toolset"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// ConversationExecutor orchestrates full conversation flows
type ConversationExecutor interface {
	// ExecuteConversation runs a complete conversation based on scenario
	ExecuteConversation(ctx context.Context, req ConversationRequest) *ConversationResult

	// ExecuteConversationStream runs a conversation with streaming
	ExecuteConversationStream(ctx context.Context, req ConversationRequest) (<-chan ConversationStreamChunk, error)
}

// ConversationStreamChunk represents a streaming chunk during conversation execution
type ConversationStreamChunk struct {
	// Current turn number (0-indexed)
	TurnIndex int

	// Delta content from this specific chunk
	Delta string

	// Token count (accumulated for current turn)
	TokenCount int

	// Finish reason for current turn (only in last chunk of turn)
	FinishReason *string

	// Complete conversation result (accumulated, updated with each chunk)
	Result *ConversationResult

	// Error if streaming failed
	Error error

	// Metadata
	Metadata map[string]interface{}
}

// ConversationRequest contains all data needed for conversation execution.
// Using a request object makes the API extensible without breaking changes.
type ConversationRequest struct {
	// Required fields
	Provider providers.Provider
	Scenario *arenaconfig.Scenario
	Eval     *arenaconfig.Eval // Eval configuration (mutually exclusive with Scenario)
	Config   *arenaconfig.Config
	Region   string

	// Optional overrides (for future use)
	Temperature *float64 // Override scenario temperature
	MaxTokens   *int     // Override scenario max tokens
	Timeout     *int     // Timeout in seconds

	// For distributed execution and tracing (v0.2.0+)
	RunID string // Unique identifier for this run
	// RunDeadline is when the run's run_timeout budget ends; zero for none.
	// Each turn's pipeline gets the time left as its ExecutionTimeout.
	RunDeadline time.Time
	// TrialIndex is the 0-based trial this run is, when the scenario has trials.
	TrialIndex int
	// Repetition is RunCombination.Repetition: the trial counted once per
	// cycle of perturbation variants. It picks the voice from the scenario's
	// voices.
	Repetition int
	// DataRowIndex and Perturbation are the run's dataset row and
	// perturbation variant (-1 for none); with the trial they seed best_of_n.
	DataRowIndex int
	Perturbation int
	Metadata     map[string]string // Additional metadata for debugging/tracing

	// Event bus for runtime/TUI events
	EventBus events.Bus

	// WorkflowStateResolver lets the provider tool loop hand a turn over to a
	// workflow state mid-flight: it commits the pending transition and swaps in
	// the destination state's prompt and tools between rounds. Nil for
	// non-workflow runs, which the runtime treats as "no workflow" and skips.
	WorkflowStateResolver stage.WorkflowStateResolver

	// workflowPromptVars layers a workflow run's variables over a turn's
	// prompt variables: the artifacts and the brief the handoff renders the
	// state with, so the turn's own render of that state matches it. Nil for
	// non-workflow runs.
	workflowPromptVars func(vars map[string]string) map[string]string

	// State management
	StateStoreConfig *StateStoreConfig // Optional state store configuration
	ConversationID   string            // Conversation identifier for state persistence

	// Per-run eval orchestrator override (for workflow scenarios that need
	// isolated workflow metadata). If nil, the executor's shared orchestrator is used.
	EvalOrchestrator *EvalOrchestrator

	// objectives collects the outcome of each self-play turn objective in
	// this conversation. ExecuteConversation sets it; a pointer, so copies of
	// the request share one recorder.
	objectives *objectiveRecorder

	// fidelity collects each self-play turn's persona fidelity result, for
	// personas that declare facts. ExecuteConversation sets it.
	fidelity *fidelityRecorder

	// personaState holds each persona's declared state across the
	// conversation and collects each self-play turn's state result.
	// ExecuteConversation sets it.
	personaState *personaStateRecorder

	// duplexTurnAssertions collects each duplex turn's assertion outcome until
	// the session has finished saving its transcript. executeDuplexPipeline
	// sets it, fresh for each attempt.
	duplexTurnAssertions *duplexTurnAssertionRecorder

	// cueCosts adds up what rendering the conversation's spoken cues cost. The
	// duplex pipeline sets it when it is nil.
	cueCosts *cueCostRecorder

	// contextBuilder is the conversation's context-builder stage, shared by
	// all its turns so relevance embeddings are cached across them.
	// ExecuteConversation sets it.
	contextBuilder *turnexecutors.ConversationContextBuilder

	// clock is the conversation's clock, which external turns move. Set when
	// the conversation starts.
	clock *runClock

	// heldCalls are the calls the conversation's composition holds for approval.
	// One per conversation.
	heldCalls *turnexecutors.HeldCalls

	// teamBoard has the posts the scenario seeds on the boards of its teams, and is
	// nil without any. One per conversation.
	teamBoard team.Board

	// VoiceSTT is the STT provider for the VAD voice path (Task 7). Nil in ASM mode.
	// Set from --voice-stt by the chat command; consumed by runInteractiveVADVoice.
	VoiceSTT *config.Provider

	// VoiceOutputVoice is the TTS voice ID for the VAD voice path (Task 7).
	// Set from --voice-output-voice by the chat command; consumed by runInteractiveVADVoice.
	VoiceOutputVoice string

	// VoiceBargeIn enables barge-in (interrupting the agent mid-reply). On the
	// composed-VAD path it shares an InterruptionHandler across AudioTurn + TTS;
	// on the ASM/realtime path it watches the session's out-of-band BargeIn()
	// channel and flushes playback. Opt-in (--barge-in); off by default the
	// console does clean turn-taking.
	VoiceBargeIn bool

	// OnDuplexSession, when set, is forwarded to the DuplexProviderStage as its
	// session observer (SetSessionObserver) — invoked once with the streaming
	// session right after it is created. The interactive ASM path uses it to wire
	// barge-in (session.BargeIn → playback flush). Nil for non-interactive runs.
	OnDuplexSession func(providers.StreamInputSession)

	// RecordingConfig enables RecordingStage in the pipeline for message.created events.
	// If nil, no recording stages are added.
	RecordingConfig *stage.RecordingStageConfig

	// EventStore is the destination for RecordingStage writes. Required when
	// RecordingConfig is non-nil; without it, recording stages will not be added
	// to the pipeline.
	EventStore events.EventStore

	// PostTurnHook is called after each turn completes. Used by the workflow
	// engine to commit deferred transitions after the pipeline finishes.
	PostTurnHook func() error

	// Toolset is this run's session toolset: the tools the provider stage
	// offers and runs, which the runtime recomputes as the run's workflow
	// state and skills change. Threaded onto every TurnRequest.
	Toolset *toolset.SessionToolset

	// Client is the run's simulated client, nil when the scenario has none.
	// Its executor is in Toolset; turns change its state and say who answers.
	Client *clientsim.Session

	// ToolCatalog is the engine's tool catalog, which a composition step's
	// tools are computed from. Threaded onto every TurnRequest.
	ToolCatalog *toolset.Catalog

	// ToolScope is the run's identity scope (its memory scope). Threaded onto
	// every TurnRequest.
	ToolScope map[string]string

	// SkillInstructions returns the preloaded skills' instructions for the
	// system prompt, for the run's current state. Nil when the run has no
	// skills. Threaded onto every TurnRequest.
	SkillInstructions func() string

	// ForgetDeactivatedSkills stops sending the model the instructions of a
	// skill it deactivated. Threaded onto every TurnRequest.
	ForgetDeactivatedSkills bool

	// ToolRegistry is threaded onto every TurnRequest.ToolRegistry.
	//
	// Deprecated: set Toolset.
	ToolRegistry *tools.Registry

	// SkillToolGrants is threaded onto every TurnRequest.SkillToolGrants.
	//
	// Deprecated: set Toolset.
	SkillToolGrants func() []string

	// ContextEnricher is called before each turn to enrich the pipeline context.
	// Used to inject per-run state (e.g., skill filters) into context for tool execution.
	ContextEnricher func(ctx context.Context) context.Context

	// ActiveCompositionResolver, when non-nil, is called per-turn to determine
	// the active composition for the current workflow state (RFC 0010). It returns
	// nil for states that are not composition-orchestrated.
	ActiveCompositionResolver func() *composition.Composition

	// PromptProviders maps a prompt task to the provider key composition steps
	// running it use (RFC 0017); see turnexecutors.TurnRequest.PromptProviders.
	PromptProviders map[string]string

	// PromptCallProviders maps a prompt task to the provider every call to that
	// prompt runs on, when the prompt names a provider key (RFC 0017). A task
	// absent here runs on Provider, the run's own.
	PromptCallProviders map[string]providers.Provider

	// Deprecated: CallPack is ignored. Set PromptProviders and
	// PromptCallProviders instead; it is kept only so code written against
	// v2.10 still compiles.
	CallPack *deprecatedPack

	// CompositionRecorder is the per-run recorder for RFC 0010 testability. When
	// non-nil it is stamped onto every TurnRequest so buildStagePipeline can pass
	// it to NewCompositionStageWithRecorder. Reset() is called per turn so stale
	// data from a prior turn does not leak into the next turn's assertions.
	CompositionRecorder *stage.CompositionRecorder

	// AudioRouter, when non-nil, is the per-run AudioRouter for audio
	// monitoring. MonitorTap stages added to the pipeline publish to this
	// router. Lifetime is the run; the engine owns Close().
	AudioRouter *arenaaudio.AudioRouter

	// CurrentWorkflowState returns the live workflow-state metadata for the turn
	// about to run (captured at turn start, before the pipeline builds its
	// prompt). Nil when there is no workflow. Used to stamp current_workflow_state
	// onto each assistant result so composition-orchestrated terminal states —
	// which leave no transition tool-result message — are still visible per turn.
	CurrentWorkflowState func() map[string]interface{}

	// StampWorkflowState attaches meta (captured at turn start) to the assistant
	// message produced by the just-completed turn. No-op when meta is nil. This is
	// side-effect-only and must never alter turn output, error, or flow.
	StampWorkflowState func(meta map[string]interface{})

	// vadOverride, when non-nil, replaces the VAD analyzer the composed-VAD
	// pipeline would otherwise construct. Test-only seam: the real VAD's
	// speech/silence detection on synthetic audio is non-deterministic, so the
	// continuous-conversation integration test injects a scripted VAD here to
	// drive exact turn boundaries. Unexported — never set on a production path.
	vadOverride audioseam.VADAnalyzer
}

// StateStoreConfig wraps the pipeline StateStore configuration for Arena
type StateStoreConfig struct {
	Store    interface{}            // State store implementation (statestore.Store)
	UserID   string                 // User identifier (optional)
	Metadata map[string]interface{} // Additional metadata to store (optional)
}

// ConversationResult contains the outcome of conversation execution
type ConversationResult struct {
	Messages     []types.Message         // Flat list of all messages in the conversation
	Cost         types.CostInfo          // Total cost across all messages
	ToolStats    *types.ToolStats        // Tool usage statistics
	Violations   []types.ValidationError // Validation errors
	MediaOutputs []MediaOutput           // Media outputs generated by LLMs

	// Conversation-level assertions (test-only gates: passed/failed)
	ConversationAssertionResults []assertions.ConversationValidationResult `json:"conv_assertions_results,omitempty"`

	// EvalResults are the runtime's pack-level eval observations —
	// non-gating measurements that fire during a session (the same
	// thing that would surface in production). Distinct from
	// ConversationAssertionResults because evals don't pass/fail;
	// they emit structured Value/Details for reporting and aggregation.
	EvalResults []evals.EvalResult `json:"eval_results,omitempty"`

	// Self-play metadata
	SelfPlay  bool   `json:"self_play,omitempty"`
	PersonaID string `json:"persona_id,omitempty"`

	// Error handling
	Error  string `json:"error,omitempty"`  // Error message if execution failed
	Failed bool   `json:"failed,omitempty"` // Whether execution failed (but partial results may be available)

	// Err is the underlying typed error behind Error, preserved (not
	// serialized) so retry logic can classify by type/status instead of
	// matching on the stringified message. nil unless Failed.
	Err error `json:"-"`

	Skipped    bool   `json:"skipped,omitempty"`     // Whether the run was skipped, producing no result
	SkipReason string `json:"skip_reason,omitempty"` // Reason for skipping

	// StopReason classifies why a failed run stopped when it hit a runtime
	// limit (StopReasonBudgetExhausted); empty otherwise.
	StopReason string `json:"stop_reason,omitempty"`
	// StopLimit names the limit behind StopReason (e.g. "max_rounds").
	StopLimit string `json:"stop_limit,omitempty"`
}
