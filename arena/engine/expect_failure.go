package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/statestore"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

// StopReasonExpectedFailure marks a run whose last turn did not fail as its
// expect_failure says. It is a verdict, so the run is not inconclusive.
const StopReasonExpectedFailure = "expected_failure"

// failedTurnCostMetaKey is the conversation metadata key holding what the model
// calls of a failed turn cost, which no message carries. Stored in the same map
// shape as self_play_cost.
const failedTurnCostMetaKey = "failed_turn_cost"

// failedTurnCapability labels a failed turn's cost in the report's cost breakdown.
const failedTurnCapability = "failed_turn"

// unexpectedOutcomeError reports a turn that did not fail as its expect_failure
// says.
type unexpectedOutcomeError struct{ err error }

func (e *unexpectedOutcomeError) Error() string { return e.err.Error() }

func (e *unexpectedOutcomeError) Unwrap() error { return e.err }

// settleTurn is what a turn that ended with err means for the run: nil when
// the turn failed as it is expected to. It keeps what a failed turn cost, which
// no message carries.
func settleTurn(
	ctx context.Context, req *ConversationRequest, turn *arenaconfig.TurnDefinition, err error,
) error {
	if cost := stage.FailedTurnCost(err); cost != nil {
		if saveErr := saveFailedTurnCost(ctx, req, cost); saveErr != nil {
			logger.Warn("The run's cost leaves out its failed turn", "error", saveErr)
		}
	}
	want := turn.ExpectFailure
	switch {
	case want == "":
		return err
	case err == nil:
		return &unexpectedOutcomeError{fmt.Errorf("expected a failure with %q, but the turn did not fail", want)}
	case !strings.Contains(err.Error(), want):
		return &unexpectedOutcomeError{fmt.Errorf("expected a failure with %q, but the turn failed with: %w", want, err)}
	}
	return nil
}

// saveFailedTurnCost adds cost to the conversation's metadata, so that the run's
// total has it.
func saveFailedTurnCost(ctx context.Context, req *ConversationRequest, cost *types.CostInfo) error {
	store, err := stateStoreFor(req)
	if err != nil {
		return err
	}
	writer, ok := store.(statestore.BulkWriter)
	if !ok {
		return errors.New("the state store cannot update a conversation")
	}
	ctx = context.WithoutCancel(ctx) // a run that timed out has a cost too
	state, err := store.Load(ctx, req.ConversationID)
	switch {
	case errors.Is(err, statestore.ErrNotFound):
		state = &statestore.ConversationState{ID: req.ConversationID}
		if req.StateStoreConfig != nil {
			state.UserID = req.StateStoreConfig.UserID
		}
	case err != nil:
		return err
	}
	if state.Metadata == nil {
		state.Metadata = map[string]interface{}{}
	}
	total := addCostToMeta(state.Metadata[failedTurnCostMetaKey], cost, failedTurnCapability)
	state.Metadata[failedTurnCostMetaKey] = total
	return writer.Save(ctx, state)
}
