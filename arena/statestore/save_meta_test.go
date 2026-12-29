package statestore

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	runtimestore "github.com/AltairaLabs/PromptKit/runtime/v2/statestore"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// A message's metadata can change under a key it already has, such as the
// results of a second turn that left the conversation as it was.
func TestSave_KeepsAChangeToExistingMetadata(t *testing.T) {
	ctx := context.Background()
	store := NewArenaStateStore()
	require.NoError(t, store.Save(ctx, &runtimestore.ConversationState{ID: "c", Messages: []types.Message{
		{Role: "assistant", Content: "x", Meta: map[string]interface{}{"turns": []interface{}{"first"}}},
	}}))

	state, err := store.Load(ctx, "c")
	require.NoError(t, err)
	state.Messages[0].Meta["turns"] = []interface{}{"first", "second"}
	require.NoError(t, store.Save(ctx, state))

	state, err = store.Load(ctx, "c")
	require.NoError(t, err)
	assert.Equal(t, []interface{}{"first", "second"}, state.Messages[0].Meta["turns"])
}
