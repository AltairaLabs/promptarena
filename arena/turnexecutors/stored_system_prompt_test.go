package turnexecutors

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// The request a turn sends leaves out the system prompt an earlier turn stored
// at the head of the history, and keeps everything else as it was.
func TestBuildProviderConfig_RequestLeavesOutTheStoredSystemPrompt(t *testing.T) {
	cfg := buildProviderConfig(&TurnRequest{})
	require.NotNil(t, cfg.RequestMessages)

	history := []types.Message{
		{Role: "system", Content: "You are the support agent."},
		{Role: "user", Content: "Hi"},
		{Role: "assistant", Content: "Hello"},
		{Role: "system", Content: "a later system note"},
		{Role: "user", Content: "When was it delivered?"},
	}
	got := cfg.RequestMessages(history)
	assert.Equal(t, history[1:], got)
	assert.Equal(t, "system", history[0].Role, "the history itself is not rewritten")
}

func TestWithoutStoredSystemPrompt_NoHeadSystemMessage(t *testing.T) {
	assert.Empty(t, withoutStoredSystemPrompt(nil))

	firstTurn := []types.Message{{Role: "user", Content: "Hi"}}
	assert.Equal(t, firstTurn, withoutStoredSystemPrompt(firstTurn))
}
