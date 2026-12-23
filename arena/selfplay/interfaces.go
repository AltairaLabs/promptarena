package selfplay

import (
	"context"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// Provider provides access to content generators for self-play scenarios.
// This is the main interface that the engine and turn executors use to
// obtain content generators based on role and persona.
type Provider interface {
	GetContentGenerator(role, personaID string) (Generator, error)
}

// AudioProvider extends Provider with audio generation capabilities for duplex mode.
type AudioProvider interface {
	Provider

	// GetAudioContentGenerator returns an AudioGenerator backed by a loaded TTS
	// provider config (capability=tts).
	GetAudioContentGenerator(role, personaID string, ttsProvider *config.Provider) (AudioGenerator, error)
}

// Generator generates user messages for self-play scenarios.
// Each generator is configured with a specific persona and LLM provider,
// and produces user turns based on conversation history.
// Returns the full pipeline ExecutionResult which includes trace data, costs, and metadata.
// The opts parameter is optional and can be nil.
type Generator interface {
	NextUserTurn(
		ctx context.Context,
		history []types.Message,
		scenarioID string,
		opts *GeneratorOptions,
	) (*pipeline.ExecutionResult, error)
}

// GeneratorOptions provides optional configuration for self-play generation.
type GeneratorOptions struct {
	// SelfplayTurnIndex is the 1-indexed selfplay turn number (first selfplay turn = 1).
	// If set, this overrides the automatic turn counting from history.
	// This is important for scenarios with mixed file-based and selfplay turns.
	SelfplayTurnIndex int

	// NaturalTerminationEnabled signals the generator to append completion instructions
	// to the persona system prompt, allowing the self-play LLM to end the conversation.
	NaturalTerminationEnabled bool

	// Emitter is an optional event emitter for provider call telemetry.
	Emitter *events.Emitter

	// Temperature overrides the persona's default temperature for this turn
	// (the scenario turn's user_temp). Nil keeps the persona default.
	Temperature *float32

	// Seed is sent to the provider for this turn (the scenario turn's seed).
	// Nil sends no seed.
	Seed *int

	// Variables are extra template variables for the persona's
	// system_template, such as the exchange number and objective feedback.
	// They override the generator's defaults for the same keys. It is a
	// pointer so GeneratorOptions stays comparable, as it was in v2.4.0.
	Variables *map[string]string

	// ClientContext is added to the persona's system prompt: what its app or
	// device shows and what it has already entered there (ClientContext).
	ClientContext string

	// minTokens raises the default token cap, for a reply longer than a chat
	// message.
	minTokens int
}
