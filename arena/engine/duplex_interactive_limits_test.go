package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/capability"
	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/toolset"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

type loopEcho struct{}

func (loopEcho) Name() string { return "echo" }
func (loopEcho) Execute(_ context.Context, _ *tools.ToolDescriptor, args json.RawMessage) (json.RawMessage, error) {
	return args, nil
}

// loopProvider asks for the echo tool on every round, so only a limit ends it.
type loopProvider struct {
	*mock.ToolProvider
	rounds atomic.Int64
}

func (p *loopProvider) SupportsStreaming() bool { return false }

func (p *loopProvider) PredictWithTools(
	_ context.Context, _ providers.PredictionRequest, offered providers.ProviderTools, _ string,
) (providers.PredictionResponse, []types.MessageToolCall, error) {
	if offered == nil {
		return providers.PredictionResponse{Content: "done"}, nil, nil
	}
	n := p.rounds.Add(1)
	calls := []types.MessageToolCall{{ID: fmt.Sprintf("c%d", n), Name: "echo", Args: json.RawMessage(`{}`)}}
	return providers.PredictionResponse{ToolCalls: calls}, calls, nil
}

// The interactive voice pipeline's provider stage runs under the scenario's
// limits: limits.max_rounds bounds its tool loop.
func TestInteractiveProviderStage_HonoursScenarioMaxRounds(t *testing.T) {
	desc := &tools.ToolDescriptor{Name: "echo", Description: "e", Mode: "echo", InputSchema: []byte(`{"type":"object"}`)}
	toolReg := tools.NewRegistry()
	require.NoError(t, toolReg.Register(desc))
	toolReg.RegisterExecutor(loopEcho{})
	cat, err := toolset.NewCatalog(toolset.Sources{PackTools: []*tools.ToolDescriptor{desc}, Executors: []tools.Executor{loopEcho{}}})
	require.NoError(t, err)

	prov := &loopProvider{ToolProvider: mock.NewToolProvider("loop", "m", false, nil)}
	de := &DuplexConversationExecutor{toolRegistry: toolReg}
	req := &ConversationRequest{
		Provider: prov,
		Scenario: &arenaconfig.Scenario{ID: "s", Limits: &arenaconfig.RunLimits{MaxRounds: 2}},
		Toolset:  toolset.NewSessionToolset(cat, toolset.Inputs{View: capability.SessionView{PromptTools: []string{"echo"}}}),
	}
	turnState := stage.NewTurnState()
	turnState.SystemPrompt = "voice"
	turnState.AllowedTools = []string{"echo"}

	pl, err := stage.NewPipelineBuilderWithConfig(stage.DefaultPipelineConfig()).
		Chain(de.interactiveProviderStage(req, nil, turnState)).Build()
	require.NoError(t, err)
	_, err = pl.ExecuteSync(context.Background(), stage.NewMessageElement(&types.Message{Role: "user", Content: "hi"}))
	require.Error(t, err)
	assert.True(t, errors.Is(err, limits.ErrBudgetExhausted), "got %v", err)
	assert.EqualValues(t, 2, prov.rounds.Load())
}
