package engine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/capability"
	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/toolset"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"
)

// A duplex scenario whose model calls a tool on every turn stops at
// limits.max_rounds, and the result reports it as a stop at a limit.
func TestDuplexConversation_MaxRoundsReportsBudgetExhausted(t *testing.T) {
	desc := &tools.ToolDescriptor{Name: "echo", Description: "e", Mode: "echo", InputSchema: []byte(`{"type":"object"}`)}
	toolReg := tools.NewRegistry()
	require.NoError(t, toolReg.Register(desc))
	toolReg.RegisterExecutor(loopEcho{})
	cat, err := toolset.NewCatalog(toolset.Sources{PackTools: []*tools.ToolDescriptor{desc}, Executors: []tools.Executor{loopEcho{}}})
	require.NoError(t, err)

	finish := "tool_calls"
	provider := mock.NewStreamingProvider("mock-duplex", "mock-model", false)
	provider.WithResponseChunks(providers.StreamChunk{
		ToolCalls:    []types.MessageToolCall{{ID: "c1", Name: "echo", Args: []byte(`{}`)}},
		FinishReason: &finish,
	})

	executor := NewDuplexConversationExecutor(nil, guardedPromptRegistry(nil), toolReg, nil, nil)
	req := ConversationRequest{
		Provider: provider,
		Scenario: &arenaconfig.Scenario{
			ID:       "loops",
			TaskType: "voice",
			Duplex:   &arenaconfig.DuplexConfig{Timeout: "10s"},
			Limits:   &arenaconfig.RunLimits{MaxRounds: 2},
			Turns: []arenaconfig.TurnDefinition{{
				Role: "user",
				Parts: []arenaconfig.TurnContentPart{{
					Type:  "audio",
					Media: &arenaconfig.TurnMediaContent{FilePath: "testdata/test.pcm", MIMEType: "audio/L16"},
				}},
			}},
		},
		Config:           &arenaconfig.Config{LoadedProviders: map[string]*config.Provider{}},
		Toolset:          toolset.NewSessionToolset(cat, toolset.Inputs{View: capability.SessionView{PromptTools: []string{"echo"}}}),
		RunID:            "run",
		ConversationID:   "duplex-limits-" + time.Now().Format("150405.000000"),
		StateStoreConfig: &StateStoreConfig{Store: statestore.NewArenaStateStore()},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result := executor.ExecuteConversation(ctx, req)
	require.True(t, result.Failed, "run must fail at the limit: %+v", result)
	assert.Equal(t, StopReasonBudgetExhausted, result.StopReason, "error: %s", result.Error)
	assert.Equal(t, limits.LimitMaxRounds, result.StopLimit)
}
