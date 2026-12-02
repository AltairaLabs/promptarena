package engine

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
)

// A turn error on the streaming channel marks the result failed, and one that
// is a stop at a limit says which.
func TestStreamErrorChunks_ClassifyTheStop(t *testing.T) {
	ce := &DefaultConversationExecutor{}
	limitErr := fmt.Errorf("pipeline execution failed: %w", &stage.MaxRoundsError{Rounds: 2})

	for name, send := range map[string]func(chan<- ConversationStreamChunk, *ConversationResult, error){
		"turn error": func(c chan<- ConversationStreamChunk, r *ConversationResult, err error) {
			ce.sendTurnErrorChunk(c, 1, r, err)
		},
		"setup error": ce.sendErrorChunk,
	} {
		t.Run(name, func(t *testing.T) {
			out := make(chan ConversationStreamChunk, 2)
			res := &ConversationResult{}
			send(out, res, limitErr)
			chunk := <-out
			require.Same(t, res, chunk.Result)
			assert.True(t, chunk.Result.Failed)
			assert.Equal(t, StopReasonBudgetExhausted, chunk.Result.StopReason)
			assert.Equal(t, limits.LimitMaxRounds, chunk.Result.StopLimit)

			plain := &ConversationResult{}
			send(out, plain, errors.New("boom"))
			<-out
			assert.True(t, plain.Failed)
			assert.Empty(t, plain.StopReason)
			assert.Empty(t, plain.StopLimit)
		})
	}
}
