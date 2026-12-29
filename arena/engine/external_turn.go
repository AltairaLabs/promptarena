package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/assertions/compositionwait"
	arenastore "github.com/AltairaLabs/promptarena/v2/arena/statestore"
	"github.com/AltairaLabs/promptarena/v2/arena/turnexecutors"
)

// Stop reasons of a run whose composition did not do what its scenario says.
// Both are verdicts, so the run failed and is not inconclusive.
const (
	// StopReasonExternalTurn marks a run stopped by an external turn whose
	// event or answer did not have the outcome the turn expects.
	StopReasonExternalTurn = "external_turn"
	// StopReasonWaiting marks a run that ended with its composition waiting
	// when it should not have, or not waiting when it should have.
	StopReasonWaiting = "composition_waiting"
)

// externalTurnsMetaKey is the message metadata that lists the external turns
// since the message, or that led to it.
const externalTurnsMetaKey = "external_turns"

// WithExternalExecutor sets what runs external turns, and returns ce. Without
// it a scenario that has one fails.
func (ce *DefaultConversationExecutor) WithExternalExecutor(
	e turnexecutors.TurnExecutor,
) *DefaultConversationExecutor {
	ce.externalExecutor = e
	return ce
}

// executeExternalTurn moves the clock, does what the turn says and resumes the
// composition. It never streams: a composition's steps do not.
func (ce *DefaultConversationExecutor) executeExternalTurn(
	ctx context.Context, req *ConversationRequest, turnIdx int, turn *arenaconfig.TurnDefinition,
) error {
	if ce.externalExecutor == nil {
		return errors.New("this conversation executor has no external turn executor")
	}
	after, err := turn.AfterDuration()
	if err != nil {
		return err
	}
	req.clock.Advance(after) // before the request, whose variables show the date
	turnReq := ce.buildTurnRequest(*req, *turn)
	turnReq.External = turn
	err = ce.externalExecutor.ExecuteTurn(ctx, turnReq)
	recordExternalTurn(ctx, req, externalTurnRecord(turnIdx, turn, err))
	return err
}

// externalTurnRecord is what a run's result says about an external turn.
func externalTurnRecord(turnIdx int, turn *arenaconfig.TurnDefinition, err error) map[string]interface{} {
	record := map[string]interface{}{"turn": turnIdx, "outcome": "resumed"}
	if turn.After != "" {
		record["after"] = turn.After
	}
	switch {
	case turn.Event != nil:
		record["event"], record["outcome"] = turn.Event.Name, arenaconfig.EventExpectAccepted
		if turn.Event.Expect != "" {
			record["outcome"] = turn.Event.Expect
		}
		if turn.Event.Step != "" {
			record["step"] = turn.Event.Step
		}
	case turn.Approve != nil:
		record["tool"], record["outcome"] = turn.Approve.Tool, "approved"
	case turn.Reject != nil:
		record["tool"], record["outcome"] = turn.Reject.Tool, "rejected"
	}
	if err != nil {
		record["outcome"], record["error"] = "failed", err.Error()
	}
	return record
}

// recordExternalTurn adds record to the conversation's last reply.
func recordExternalTurn(ctx context.Context, req *ConversationRequest, record map[string]interface{}) {
	if req.StateStoreConfig == nil {
		return
	}
	store, ok := req.StateStoreConfig.Store.(*arenastore.ArenaStateStore)
	if !ok {
		return
	}
	ctx = context.WithoutCancel(ctx) // a run that timed out is still reported
	state, err := store.Load(ctx, req.ConversationID)
	if err != nil {
		logger.Warn("Failed to load the conversation to record an external turn", "error", err)
		return
	}
	for i := len(state.Messages) - 1; i >= 0; i-- {
		if state.Messages[i].Role != roleAssistant {
			continue
		}
		earlier, _ := state.Messages[i].Meta[externalTurnsMetaKey].([]interface{})
		setMeta(&state.Messages[i], externalTurnsMetaKey, append(slices.Clone(earlier), record))
		if err := store.Save(ctx, state); err != nil {
			logger.Warn("Failed to record an external turn", "error", err)
		}
		return
	}
}

// finish is the result of a conversation whose turns all ran. It fails when
// the composition is still waiting, unless the scenario means it to be.
func (ce *DefaultConversationExecutor) finish(ctx context.Context, req *ConversationRequest) *ConversationResult {
	result := ce.buildResultFromStateStore(ctx, req)
	if result.Failed {
		return result
	}
	if n := len(req.Scenario.Turns); n > 0 {
		if r := req.Scenario.Turns[n-1].Reject; r != nil && r.ExpectFailure != "" {
			return result // the composition has failed, as the scenario expects
		}
	}
	waits := compositionwait.Waits(result.Messages)
	switch {
	case len(waits) > 0 && !req.Scenario.EndsWaiting:
		result.Error = "composition still waits for " + compositionwait.Describe(waits)
	case len(waits) == 0 && req.Scenario.EndsWaiting:
		result.Error = "ends_waiting is set, but the composition is not waiting"
	default:
		return result
	}
	result.Failed, result.StopReason = true, StopReasonWaiting
	return result
}

// checkCompositionSupport fails the run before it starts when a composition
// needs what Arena cannot do. A run is kept in memory, so none is durable.
func (e *Engine) checkCompositionSupport() error {
	comps := e.config.RunCompositions()
	names := make([]string, 0, len(comps))
	for name, c := range comps {
		if c != nil && c.Durable != nil && *c.Durable {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	// The words `promptarena validate` and packc refuse it with.
	return fmt.Errorf("compositions[%q]: durable: true is not supported by this runtime (RFC 0019)", names[0])
}
