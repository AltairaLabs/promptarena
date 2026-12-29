package turnexecutors

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/consent"
	"github.com/AltairaLabs/promptarena/v2/arena/selfplay"

	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

func forwarded(elems ...stage.StreamElement) (chunks []MessageStreamChunk, unread int) {
	in := make(chan stage.StreamElement, len(elems))
	for _, e := range elems {
		in <- e
	}
	close(in)
	out := make(chan MessageStreamChunk, len(elems)+1)
	forwardStageElements(&TurnRequest{}, in, []types.Message{{Role: "user", Content: "hi"}}, out)
	close(out)
	for c := range out {
		chunks = append(chunks, c)
	}
	return chunks, len(in)
}

func TestForwardStageElements(t *testing.T) {
	text, empty, stop := "Hel", "", "stop"
	reply := func(content string) stage.StreamElement {
		return stage.StreamElement{Message: &types.Message{Role: "assistant", Content: content},
			Meta: stage.ElementMetadata{FinishReason: &stop}}
	}
	chunks, _ := forwarded(
		stage.StreamElement{Message: &types.Message{Role: "user", Content: "hi"}},
		stage.StreamElement{Text: &text, Meta: stage.ElementMetadata{TokenCount: 3}},
		stage.StreamElement{Text: &empty},
		reply("calling a tool"), reply("Hello"),
	)
	require.Len(t, chunks, 3)
	assert.Equal(t, "Hel", chunks[0].Delta)
	assert.Equal(t, 3, chunks[0].TokenCount)
	assert.Equal(t, "calling a tool", chunks[1].Messages[1].Content, "a chunk keeps the message it was sent with")
	require.Len(t, chunks[2].Messages, 2)
	assert.Equal(t, "Hello", chunks[2].Messages[1].Content)
	assert.Equal(t, &stop, chunks[2].FinishReason)
}

// The turn is stored by the stages after the one that failed, so its error
// waits until everything has been read.
func TestForwardStageElements_ErrorComesLast(t *testing.T) {
	first := errors.New("first")
	late := "late"
	chunks, unread := forwarded(
		stage.StreamElement{Error: first}, stage.StreamElement{Text: &late}, stage.StreamElement{Error: errors.New("second")})
	require.Len(t, chunks, 1)
	assert.Equal(t, first, chunks[0].Error)
	assert.Zero(t, unread)
}

func TestTurnContext(t *testing.T) {
	e := NewPipelineExecutor(tools.NewRegistry(), nil)
	assert.Equal(t, context.Background(), e.turnContext(context.Background(), &TurnRequest{}))
	ctx := e.turnContext(context.Background(), &TurnRequest{
		ConsentOverrides: map[string]string{"loc": "deny"}, ChaosConfig: &arenaconfig.ChaosConfig{}})
	assert.Equal(t, map[string]string{"loc": "deny"}, consent.OverridesFromContext(ctx))
	assert.NotNil(t, consent.ToolRegistryFromContext(ctx))
}

func TestSelfPlayExecutor_EndsWithoutAMessage(t *testing.T) {
	gen := new(MockContentGen)
	for range 2 {
		gen.On("NextUserTurn", mock.Anything, mock.Anything, "s", mock.Anything).Once().Return(&pipeline.ExecutionResult{
			Response: &pipeline.Response{Role: "assistant", Content: selfplay.CompletionMarker}}, nil)
	}
	provider := new(MockSelfPlayContentProvider)
	provider.On("GetContentGenerator", "buyer", "p").Return(gen, nil)
	// No pipeline: sending anything would panic.
	e := &SelfPlayExecutor{contentProvider: provider}
	req := TurnRequest{SelfPlayRole: "buyer", SelfPlayPersona: "p", Scenario: &arenaconfig.Scenario{ID: "s"}}

	err := e.ExecuteTurn(context.Background(), req)
	require.ErrorIs(t, err, selfplay.ErrEndedWithoutMessage)
	assert.ErrorIs(t, err, selfplay.ErrConversationComplete)

	stream, err := e.ExecuteTurnStream(context.Background(), req)
	require.NoError(t, err)
	var chunks []MessageStreamChunk
	for c := range stream {
		chunks = append(chunks, c)
	}
	require.Len(t, chunks, 1)
	assert.ErrorIs(t, chunks[0].Error, selfplay.ErrEndedWithoutMessage)
}
