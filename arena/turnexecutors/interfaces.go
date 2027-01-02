// Package turnexecutors provides execution strategies for different conversation patterns.
//
// This package implements various turn execution modes:
//   - Scripted: Pre-defined user messages from scenario configuration
//   - Self-play: AI-generated user messages for autonomous testing
//   - Pipeline: Direct LLM pipeline execution for single-turn scenarios
//
// Each executor handles the specifics of message generation, provider interaction,
// validation, and result collection for its execution mode.
//
// Key interfaces:
//   - Executor: Base interface for all turn execution strategies
//   - TurnConfig: Configuration for individual turn execution
//
// Implementations:
//   - ScriptedExecutor: Executes pre-defined conversation scripts
//   - SelfPlayExecutor: Generates dynamic user messages via persona LLM
//   - PipelineExecutor: Direct pipeline execution for simple scenarios
package turnexecutors

import (
	"context"
	"time"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/assertions"
	arenaaudio "github.com/AltairaLabs/promptarena/v2/arena/audio"
	"github.com/AltairaLabs/promptarena/v2/arena/clientsim"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/composition/team"
	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/toolset"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// TurnExecutor executes one complete conversation turn (user message + AI response + tools)
// Messages are persisted to StateStore, not returned
type TurnExecutor interface {
	ExecuteTurn(ctx context.Context, req TurnRequest) error
	ExecuteTurnStream(ctx context.Context, req TurnRequest) (<-chan MessageStreamChunk, error)
}

// MessageStreamChunk represents a streaming chunk during turn execution
type MessageStreamChunk struct {
	// All messages accumulated so far (user + assistant + tool results)
	Messages []types.Message

	// Content delta from this specific chunk
	Delta string

	// Which message is being updated (index in Messages array)
	MessageIndex int

	// Token count (accumulated)
	TokenCount int

	// Finish reason (only in final chunk)
	FinishReason *string

	// Error if streaming failed
	Error error

	// Metadata
	Metadata map[string]interface{}
}

// TurnRequest contains all information needed to execute a turn
type TurnRequest struct {
	// Provider and configuration. Provider is what the turn starts on: the
	// provider its prompt's key binds to (RFC 0017), else the run's.
	Provider providers.Provider
	// RunProvider is the run's own provider, which a call on the default
	// provider key runs on: a composition step, or a handoff into a state
	// whose prompt names no provider. Nil means Provider.
	RunProvider providers.Provider
	// PromptCallProviders maps a prompt task to the provider every call to it
	// runs on, for prompts that name a provider key. A handoff into a state
	// whose prompt is listed switches the turn to that provider.
	PromptCallProviders map[string]providers.Provider
	// Deprecated: CallPack is ignored. Set PromptProviders and
	// PromptCallProviders instead; it is kept only so code written against
	// v2.10 still compiles.
	CallPack    *deprecatedPack
	Scenario    *arenaconfig.Scenario
	Temperature float64
	MaxTokens   int
	Seed        *int
	Metadata    map[string]interface{} // Optional execution metadata (e.g., judge targets/defaults)

	// Prompt assembly (moved to pipeline)
	PromptRegistry *prompt.Registry
	TaskType       string
	Region         string
	PromptVars     map[string]string // Variable overrides from arena.yaml prompt_configs[].vars

	// RunDeadline is when the run's time budget (run_timeout) ends. Zero means
	// the turn is not bounded by one. The turn's pipeline is given the time
	// left as its ExecutionTimeout, so the runtime reports a run cut off at it
	// as a budget_exhausted stop (max_execution_time). Duplex pipelines ignore
	// it: the runtime disables their execution timeout.
	RunDeadline time.Time

	// Now reads the conversation's clock, which the timeouts of a
	// composition's steps run out by. Nil means time.Now.
	Now func() time.Time

	// WorkflowStateResolver keeps the turn aligned with the workflow's current
	// state between provider rounds. Nil for non-workflow turns.
	WorkflowStateResolver stage.WorkflowStateResolver

	// Base directory for resolving relative file paths in media content
	BaseDir string

	// State management (StateStore handles all history)
	StateStoreConfig *StateStoreConfig // State store configuration
	ConversationID   string            // Conversation identifier for state persistence

	// Executor-specific fields (only one should be set depending on executor type)
	ScriptedContent string                        // ScriptedExecutor: text-only user message (legacy)
	ScriptedParts   []arenaconfig.TurnContentPart // ScriptedExecutor: multimodal parts (precedence)
	SelfPlayRole    string                        // SelfPlayExecutor: the self-play role
	SelfPlayPersona string                        // SelfPlayExecutor: the persona to use
	// SelfPlayUserTemp overrides the persona's temperature (the turn's
	// user_temp). Nil keeps the persona default.
	SelfPlayUserTemp *float32
	// SelfPlaySeed is the seed sent with the persona's generation call (the
	// turn's seed). Nil sends none.
	SelfPlaySeed *int
	// SelfPlayVars are extra template variables for the persona's prompt on
	// this exchange (exchange number, objective feedback).
	SelfPlayVars map[string]string
	// SelfPlayTransforms rewrite the user message before the agent receives
	// it (the turn's transforms): the persona's, or a scripted turn's content. BaseDir resolves a relative exec
	// transform command.
	SelfPlayTransforms []arenaconfig.MessageTransform
	// SelfPlayTrial is the 0-based trial the run is; it seeds the random
	// converters.
	SelfPlayTrial int
	// SelfPlayRunSeed is the run's defaults.seed, 0 when unset; with the
	// trial it seeds the random converters.
	SelfPlayRunSeed int
	// SelfPlayMessage, when set, is the persona's message for the exchange,
	// already generated (by SelfPlayExecutor.GenerateUserMessage): it is sent
	// as it is instead of generating one.
	SelfPlayMessage *types.Message

	// External is what an external turn says happens, for ExternalExecutor.
	External *arenaconfig.TurnDefinition

	// ConsentOverrides controls consent simulation for client-side tools.
	// Keys are tool names, values are "grant", "deny", or "timeout".
	ConsentOverrides map[string]string

	// ChaosConfig configures fault injection for resilience testing.
	ChaosConfig *arenaconfig.ChaosConfig

	// Assertions to validate after turn execution
	Assertions     []assertions.AssertionConfig
	TurnEvalRunner interface{} // Optional stages.TurnEvalRunner for dual-write (Phase 2)

	// Observability
	EventBus        events.Bus
	RunID           string
	RecordingConfig *stage.RecordingStageConfig // Optional — enables RecordingStage in pipeline
	// EventStore is the destination for RecordingStage writes; required when RecordingConfig is set.
	EventStore events.EventStore

	// AudioRouter, when non-nil, is the per-run AudioRouter for audio
	// monitoring. MonitorTap stages added to the pipeline publish to this
	// router. The engine owns lifecycle (Close).
	AudioRouter *arenaaudio.AudioRouter

	// ActiveComposition, when non-nil, makes this turn run a CompositionStage that
	// executes the composition instead of an LLM ProviderStage (RFC 0010).
	ActiveComposition *composition.Composition

	// CompositionRecorder, when non-nil, is the per-run recorder that captures
	// step outputs, branch targets, and parallel statuses for composition_*
	// assertion handlers. Reset() is called per turn before pipeline execution.
	// Only set on workflow composition turns; nil on non-composition turns.
	CompositionRecorder *stage.CompositionRecorder

	// HeldCalls, when non-nil, remembers the keys of the calls the
	// conversation's composition holds for approval, so that an approved call
	// runs with the key it was held with. One per conversation, never shared.
	HeldCalls *HeldCalls

	// TeamBoard, when non-nil, has the boards of the conversation's team steps. One
	// per conversation, never shared. Nil gives each team a board of its own.
	TeamBoard team.Board

	// ContextBuilder, when non-nil, is the conversation's context-builder
	// stage, reused on every turn so its relevance embedding cache carries
	// over. One per conversation, never shared. Nil builds a new stage per
	// turn.
	ContextBuilder *ConversationContextBuilder

	// PromptProviders maps a prompt task to the provider key that runs it
	// (RFC 0017). A composition step's own `provider`, else its prompt task's
	// entry here, names the key that runs the step; a step with neither runs
	// on Provider. See arenaconfig.StepProviderKey.
	PromptProviders map[string]string

	// Toolset, when non-nil, is the run's session toolset: the provider stage
	// offers and runs tools from it alone (stage.ProviderConfig.Toolset), and
	// re-reads it after each tool round, so a skill activated or a workflow
	// state entered mid-turn takes effect on the next round.
	Toolset *toolset.SessionToolset

	// Client is the run's simulated client, nil when the scenario has none.
	// The executor tells it who plays the user in the turn.
	Client *clientsim.Session

	// ToolCatalog, when non-nil, is the catalog a composition step's tools are
	// computed from (stage.CompositionExecutorDeps.ToolCatalog).
	ToolCatalog *toolset.Catalog

	// ToolScope is the run's identity scope (its memory scope), which the
	// runtime capabilities read to decide a composition step's offer.
	ToolScope map[string]string

	// SkillInstructions, when non-nil, returns the preloaded skills'
	// instructions to append to the system prompt for the run's current
	// state (skills.Executor.PreloadedInstructions).
	SkillInstructions func() string

	// ForgetDeactivatedSkills leaves the instructions of a skill the model
	// deactivated out of what later calls send it
	// (skills.DeactivateRevokeAndForget). The stored transcript keeps them.
	ForgetDeactivatedSkills bool

	// ToolRegistry, when non-nil, replaces the engine-wide registry for this
	// turn's tool execution and consent lookups.
	//
	// Deprecated: set Toolset, which carries the run's tools.
	ToolRegistry *tools.Registry

	// SkillToolGrants was the run's skill tool-grant accessor. Skills now grant
	// tools through Toolset, so a turn that sets SkillToolGrants without a
	// Toolset fails rather than silently offering no granted tools.
	//
	// Deprecated: set Toolset.
	SkillToolGrants func() []string
}

// now reads the conversation's clock.
func (req *TurnRequest) now() time.Time {
	if req.Now == nil {
		return time.Now()
	}
	return req.Now()
}

// StateStoreConfig wraps the state store configuration for turn executors
type StateStoreConfig struct {
	Store    interface{}            // State store implementation (statestore.Store)
	UserID   string                 // User identifier (optional)
	Metadata map[string]interface{} // Additional metadata to store (optional)
}
