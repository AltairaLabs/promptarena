package turnexecutors

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/skills"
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

// Under revoke_and_forget, the request leaves out the instructions of a skill
// the model deactivated; by default it keeps them.
func TestBuildProviderConfig_ForgetsADeactivatedSkillsInstructions(t *testing.T) {
	call := func(id, name string) types.Message {
		return types.Message{Role: "assistant", ToolCalls: []types.MessageToolCall{
			{ID: id, Name: name, Args: []byte(`{"name":"billing"}`)},
		}}
	}
	result := func(id, name, text string) types.Message {
		r := types.NewTextToolResult(id, name, text)
		return types.Message{Role: "tool", Content: text, ToolResult: &r}
	}
	history := []types.Message{
		{Role: "system", Content: "You are the support agent."},
		call("1", skills.SkillActivateTool), result("1", skills.SkillActivateTool, "Refund within 30 days."),
		call("2", skills.SkillDeactivateTool), result("2", skills.SkillDeactivateTool, "ok"),
	}

	kept := buildProviderConfig(&TurnRequest{}).RequestMessages(history)
	require.Len(t, kept, 4)
	assert.Equal(t, "Refund within 30 days.", kept[1].Content)

	sent := buildProviderConfig(&TurnRequest{ForgetDeactivatedSkills: true}).RequestMessages(history)
	require.Len(t, sent, 4, "the stored system prompt is still left out")
	assert.Equal(t, `Skill "billing" was deactivated; its instructions were removed.`, sent[1].Content)
	assert.Equal(t, "Refund within 30 days.", history[2].Content, "the history itself is not rewritten")
}
