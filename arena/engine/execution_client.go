package engine

import (
	"context"
	"errors"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/clientsim"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"

	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

// StopReasonClient is the stop reason of a run whose simulated client was
// asked for something the test does not provide, such as a scripted turn
// reaching a tool a persona answers. The run failed; it is not inconclusive.
const StopReasonClient = "client_error"

// clientCostMetaKey is the conversation metadata key holding what the
// persona's answers to client tools cost. They are tool results, so no message
// carries their cost. Stored in the same map shape as self_play_cost.
const clientCostMetaKey = "client_cost"

// clientCapability labels that cost in the report's cost breakdown.
const clientCapability = "client"

// openClient gives the run its own simulated client, when the scenario has
// one. The returned function closes it.
func (e *Engine) openClient(rt *runTools, scenario *arenaconfig.Scenario) func() {
	if scenario.Client == nil {
		return func() {}
	}
	var mocks []tools.Executor
	if e.toolRegistry != nil {
		mocks = e.toolRegistry.Executors()
	}
	rt.client = clientsim.NewSession(clientsim.NewLocal(scenario.Client), scenario.Client, mocks)
	return func() {
		if err := rt.client.Client().Close(); err != nil {
			logger.Warn("client close failed", "error", err)
		}
	}
}

// clientErr returns what kept the run's client from doing its part, if
// anything did.
func (rt *runTools) clientErr() error {
	if rt.client == nil {
		return nil
	}
	return rt.client.Err()
}

// clientStopReason tells a failure the test caused, which is a verdict, from
// one it did not, such as the persona's model being down.
func clientStopReason(err error) string {
	if errors.Is(err, clientsim.ErrMisuse) {
		return StopReasonClient
	}
	return ""
}

// applyClientState makes the changes the turn's client_state asks for, before
// the turn's message is sent.
func applyClientState(ctx context.Context, req *ConversationRequest, turn *arenaconfig.TurnDefinition) error {
	if req.Client == nil {
		return nil
	}
	return req.Client.Apply(ctx, turn.ClientState)
}

// addClientCosts adds what the persona's answers to client tools cost to the
// run's stored total and to result.
func (e *Engine) addClientCosts(
	ctx context.Context, store *statestore.ArenaStateStore, runID string,
	client *clientsim.Session, result *ConversationResult,
) {
	if client == nil {
		return
	}
	costs := client.Costs()
	if len(costs) == 0 {
		return
	}
	var meta any
	for i := range costs {
		meta = addCostToMeta(meta, &costs[i], clientCapability)
	}
	if result != nil {
		addCostFromMetaKey(&result.Cost, map[string]any{clientCostMetaKey: meta}, clientCostMetaKey)
	}
	// The run's context may have timed out; its cost is still owed.
	ctx = context.WithoutCancel(ctx)
	state, err := store.Load(ctx, runID)
	if err == nil {
		if state.Metadata == nil {
			state.Metadata = map[string]any{}
		}
		state.Metadata[clientCostMetaKey] = meta
		err = store.Save(ctx, state)
	}
	if err != nil {
		logger.Warn("the cost of the persona's client tool answers was not recorded", "run_id", runID, "error", err)
	}
}
