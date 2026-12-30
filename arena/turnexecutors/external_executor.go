package turnexecutors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition/inbox"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/statestore"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/assertions/compositionwait"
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
	turn := req.External
	var answers []types.Message
	var err error
	switch {
	case turn.Event != nil:
		err = deliver(ctx, &req, turn.Event)
	case turn.Approve != nil:
		answers, err = e.pipelineExecutor.approve(ctx, &req, turn.Approve.Tool, turn.Approve.Args)
	case turn.Reject != nil:
		answers, err = reject(ctx, &req, turn.Reject.Tool, turn.Reject.Reason, turn.Reject.Args)
	}
	if err != nil {
		return err
	}
	waiting, err := isWaiting(ctx, &req)
	switch {
	case err != nil:
		return err
	case waiting:
		if req.CompositionRecorder != nil {
			req.CompositionRecorder.Reset()
		}
		err = e.pipelineExecutor.resume(ctx, &req, answers)
	case turn.Event == nil:
		return unmet("the composition is not waiting, so there is nothing for the time to end")
	default:
		// A late or repeated event changes nothing in a composition that has
		// finished. The turn's assertions are judged on how it finished.
		err = e.pipelineExecutor.executeElements(ctx, &req, stage.StreamElement{})
	}
	if turn.Reject != nil && turn.Reject.ExpectFailure != "" {
		return expectedFailure(err, turn.Reject.ExpectFailure)
	}
	return err
}

// isWaiting reports whether the conversation's composition is paused.
func isWaiting(ctx context.Context, req *TurnRequest) (bool, error) {
	if !hasStateStore(req) {
		return true, nil // resuming says what is missing
	}
	store, ok := req.StateStoreConfig.Store.(statestore.Store)
	if !ok {
		return true, nil
	}
	history, err := conversationMessages(ctx, store, req.ConversationID)
	return len(compositionwait.Waits(history)) > 0, err
}

// UnmetExpectationError reports that an external turn did not have the outcome
// its scenario expects. It is a verdict on what was tested, unlike an error
// that kept the turn from running.
type UnmetExpectationError struct{ err error }

// Error returns what happened instead.
func (e *UnmetExpectationError) Error() string { return e.err.Error() }

// Unwrap returns the cause.
func (e *UnmetExpectationError) Unwrap() error { return e.err }

func unmet(format string, args ...any) error {
	return &UnmetExpectationError{err: fmt.Errorf(format, args...)}
}

// expectedFailure turns the failure a turn expects into success, and anything
// else into an error.
func expectedFailure(err error, want string) error {
	switch {
	case err == nil:
		return unmet("expected the composition to fail with %q, but it did not fail", want)
	case !strings.Contains(err.Error(), want):
		return unmet("expected the composition to fail with %q, but it failed with: %w", want, err)
	}
	return nil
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
		return unmet("event %q was rejected: %w", event.Name, err)
	case !rejected && event.Expect == arenaconfig.EventExpectRejected:
		return unmet("event %q was accepted, but the turn expects it to be rejected", event.Name)
	}
	return nil
}
