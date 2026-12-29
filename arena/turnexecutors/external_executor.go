package turnexecutors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition/inbox"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

// ExternalExecutor executes external turns: something happens outside the
// conversation while its composition waits, and the composition goes on.
type ExternalExecutor struct {
	pipelineExecutor *PipelineExecutor
}

var _ TurnExecutor = (*ExternalExecutor)(nil)

// NewExternalExecutor creates an executor for external turns.
func NewExternalExecutor(pipelineExecutor *PipelineExecutor) *ExternalExecutor {
	return &ExternalExecutor{pipelineExecutor: pipelineExecutor}
}

// ExecuteTurn does what req.External says and resumes the composition. The
// caller has moved the clock by the turn's `after` already.
func (e *ExternalExecutor) ExecuteTurn(ctx context.Context, req TurnRequest) error {
	if req.External == nil {
		return errors.New("an external turn needs TurnRequest.External")
	}
	if req.ActiveComposition == nil {
		return errors.New("an external turn needs a composition, and the conversation is not in one")
	}
	req.Client.BeginTurn(ctx, nil)
	if req.External.Event != nil {
		if err := deliver(ctx, &req, req.External.Event); err != nil {
			return err
		}
	}
	return e.pipelineExecutor.resume(ctx, &req, nil)
}

// ExecuteTurnStream runs the turn as ExecuteTurn does and reports its end: a
// composition's steps do not stream.
func (e *ExternalExecutor) ExecuteTurnStream(ctx context.Context, req TurnRequest) (<-chan MessageStreamChunk, error) {
	out := make(chan MessageStreamChunk, 1)
	defer close(out)
	if err := e.ExecuteTurn(ctx, req); err != nil {
		out <- MessageStreamChunk{Error: err}
		return out, nil
	}
	finishReason := finishReasonStop
	out <- MessageStreamChunk{Messages: []types.Message{}, FinishReason: &finishReason}
	return out, nil
}

// deliver gives the conversation's composition an event, and checks that it
// was taken, or refused, as the turn expects.
func deliver(ctx context.Context, req *TurnRequest, event *arenaconfig.ExternalEvent) error {
	given, err := newCompositionEvents(req)
	if err != nil {
		return err
	}
	if given == nil {
		return errors.New("delivering an event needs a state store")
	}
	payload, err := json.Marshal(event.Payload)
	if err != nil {
		return fmt.Errorf("event %q: payload: %w", event.Name, err)
	}
	if event.Payload == nil {
		payload = nil
	}
	id := event.ID
	if id == "" {
		id = types.NewMessageID()
	}
	history, err := conversationMessages(ctx, given.log.Store, given.conversation)
	if err != nil {
		return err
	}
	err = given.log.Accept(ctx, given.conversation, history, &inbox.Delivery{
		ID: id, Event: event.Name, Step: event.Step, Payload: payload, At: req.now(),
	})
	rejected := errors.Is(err, inbox.ErrRejected)
	switch {
	case err != nil && !rejected:
		return fmt.Errorf("event %q: %w", event.Name, err)
	case rejected && event.Expect != arenaconfig.EventExpectRejected:
		return fmt.Errorf("event %q was rejected: %w", event.Name, err)
	case !rejected && event.Expect == arenaconfig.EventExpectRejected:
		return fmt.Errorf("event %q was accepted, but the turn expects it to be rejected", event.Name)
	}
	return nil
}
