package turnexecutors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition/eventlog"
	"github.com/AltairaLabs/PromptKit/runtime/v2/composition/inbox"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/statestore"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// compositionEvents gives a composition the events its conversation has
// accepted. Arena delivers between turns only, so there is nothing to tell the
// sender of an event while a run executes: Waits and End do nothing.
type compositionEvents struct {
	log          *eventlog.Log
	conversation string
}

var _ stage.CompositionEvents = (*compositionEvents)(nil)

// Begin implements stage.CompositionEvents.
func (c *compositionEvents) Begin(ctx context.Context, run string) (map[string]json.RawMessage, error) {
	history, err := conversationMessages(ctx, c.log.Store, c.conversation)
	if err != nil {
		return nil, err
	}
	given, _, err := c.log.Begin(ctx, c.conversation, run, history)
	return given, err
}

// Waits implements stage.CompositionEvents.
func (c *compositionEvents) Waits(inbox.Wait) {}

// End implements stage.CompositionEvents.
func (c *compositionEvents) End() {}

// newCompositionEvents returns the events of the turn's conversation, or nil
// when the turn has no state store to keep them in. A composition that awaits
// events then fails, and says so.
func newCompositionEvents(req *TurnRequest) (*compositionEvents, error) {
	if !hasStateStore(req) {
		return nil, nil //nolint:nilnil // no store is a valid setup for a composition that awaits nothing
	}
	store, ok := req.StateStoreConfig.Store.(statestore.Store)
	if !ok {
		return nil, fmt.Errorf("state store %T cannot keep a composition's events", req.StateStoreConfig.Store)
	}
	log := &eventlog.Log{
		Store: store, Composition: req.ActiveComposition, Resolve: stage.NewFileSchemaResolver(req.BaseDir),
	}
	if err := log.Check(); err != nil {
		return nil, err
	}
	return &compositionEvents{log: log, conversation: req.ConversationID}, nil
}

// conversationMessages returns the stored conversation, empty when there is none.
func conversationMessages(ctx context.Context, store statestore.Store, id string) ([]types.Message, error) {
	state, err := store.Load(ctx, id)
	if errors.Is(err, statestore.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("loading the conversation: %w", err)
	}
	return state.Messages, nil
}
