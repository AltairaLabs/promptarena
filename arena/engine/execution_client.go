package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/assertions/clientstate"
	"github.com/AltairaLabs/promptarena/v2/arena/clientsim"
	arenamcp "github.com/AltairaLabs/promptarena/v2/arena/mcp"
	"github.com/AltairaLabs/promptarena/v2/arena/mcpsource"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"

	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/mcp"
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

// finalStateTimeout bounds reading the client's state for the run's result.
const finalStateTimeout = 5 * time.Second

// clientCapability labels that cost in the report's cost breakdown.
const clientCapability = "client"

// openClient gives the run its own simulated client, when the scenario has
// one, and binds its state to the context, where client_state checks read it.
// The returned function closes it, and is safe to call after an error.
func (e *Engine) openClient(
	ctx context.Context, rt *runTools, scenario *arenaconfig.Scenario,
) (runCtx context.Context, closeClient func(), err error) {
	cfg := scenario.Client
	if cfg == nil {
		return ctx, func() {}, nil
	}
	var client clientsim.Client
	var asked atomic.Pointer[clientsim.Session]
	if cfg.Use == "" {
		client = clientsim.NewLocal(cfg)
	} else {
		// The server is told where to send its questions before the session
		// that answers them exists. One it asks while it starts is declined.
		ask := func(ctx context.Context, server string, req mcp.ElicitRequest) (mcp.ElicitResult, error) {
			if s := asked.Load(); s != nil {
				return s.Elicit(ctx, server, req)
			}
			logger.Warn("client asked the user something while it was starting; declined",
				"client", server, "question", req.Message)
			return mcp.ElicitResult{Action: mcp.ElicitActionDecline}, nil
		}
		if client, err = e.openMCPClient(ctx, scenario, ask); err != nil {
			return ctx, func() {}, err
		}
	}
	closeClient = func() {
		if err := client.Close(); err != nil {
			logger.Warn("client close failed", "error", err)
		}
	}
	var mocks []tools.Executor
	if e.toolRegistry != nil {
		mocks = e.toolRegistry.Executors()
	}
	session := clientsim.NewSession(client, cfg, mocks)
	rt.client = session
	asked.Store(session)
	if cfg.Use != "" {
		e.warnUnservedClient(cfg, client)
		if err := session.Start(ctx, cfg.State); err != nil {
			return ctx, closeClient, err
		}
	}
	if stateful, ok := client.(interface{ HasState() bool }); ok && !stateful.HasState() {
		// A client_state check has nothing to read, which it reports.
		return clientstate.WithState(ctx, func(context.Context) (map[string]any, error) {
			return nil, fmt.Errorf("client %s has no %s tool", cfg.Use, clientsim.ToolGetState)
		}), closeClient, nil
	}
	return clientstate.WithState(ctx, session.State), closeClient, nil
}

// warnUnservedClient warns when the client answers none of the project's
// client-mode tools, which is more likely a name that differs than a choice.
func (e *Engine) warnUnservedClient(cfg *arenaconfig.ClientConfig, client clientsim.Client) {
	if e.toolRegistry == nil {
		return
	}
	var missing []string
	for name, d := range e.toolRegistry.GetTools() {
		if d.Mode != "client" {
			continue
		}
		if client.Serves(name) {
			return
		}
		missing = append(missing, name)
	}
	slices.Sort(missing)
	logger.Warn("the client has none of the project's client-mode tools, so they return their mock results; "+
		"its tools must have the same names", "client", cfg.Use, "tools", missing)
}

// openMCPClient starts the run's own copy of the client the scenario uses. Its
// registry is the client's alone: the run's holds the servers whose tools the
// agent is offered.
func (e *Engine) openMCPClient(
	ctx context.Context, scenario *arenaconfig.Scenario, ask mcp.ElicitationHandler,
) (clientsim.Client, error) {
	name := scenario.Client.Use
	found := e.config.FindClient(name)
	if found == nil {
		return nil, clientsim.Misuse(fmt.Errorf("client.use: no client named %q in the config's clients", name))
	}
	registry := mcp.NewRegistryWithOptions(mcp.RegistryOptions{ConfigureClient: clientsim.ConfigureMCP(ask)})
	closeAll := registry.Close
	fail := func(err error) (clientsim.Client, error) {
		return nil, errors.Join(fmt.Errorf("open client %s: %w", name, err), closeAll())
	}

	if found.Source == "" {
		if err := registry.RegisterServer(arenamcp.ServerConfigFromConfig(found)); err != nil {
			return fail(err)
		}
	} else {
		entry := *found
		entry.Scope = string(mcpsource.ScopeSession)
		if err := prepareEntryArgs(&entry, scenarioVariables(scenario), nil, e.configBaseDir()); err != nil {
			return fail(err)
		}
		opened, err := newMCPSourceScope(registry).openOne(ctx, &entry)
		if err != nil {
			return fail(err)
		}
		// The connection goes first, then what it was to.
		closeAll = func() error { return errors.Join(registry.Close(), opened.closer.Close()) }
	}

	conn, err := registry.GetClient(ctx, name)
	if err != nil {
		return fail(err)
	}
	server, _ := registry.GetServerConfig(name)
	client, err := clientsim.NewMCP(ctx, name, conn, server.ToolFilter, closeAll)
	if err != nil {
		return fail(err)
	}
	return client, nil
}

// clientErr returns what kept the run's client from doing its part, if
// anything did. A run's own timeout stops the persona too, and is reported as
// a timeout, so of a run that timed out only the test's mistakes count.
func (rt *runTools) clientErr(timedOut bool) error {
	if rt.client == nil {
		return nil
	}
	err := rt.client.Err()
	if timedOut && !errors.Is(err, clientsim.ErrMisuse) {
		return nil
	}
	return err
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

// recordClient stores what happened on the run's client, for its result, and
// adds what the persona's answers cost to the run's stored total and to result.
func (e *Engine) recordClient(
	ctx context.Context, store *statestore.ArenaStateStore, runID string,
	client *clientsim.Session, result *ConversationResult,
) {
	if client == nil {
		return
	}
	// The run's context may have timed out; what happened is still recorded.
	ctx = context.WithoutCancel(ctx)
	var cost any
	costs := client.Costs()
	for i := range costs {
		cost = addCostToMeta(cost, &costs[i], clientCapability)
	}
	if result != nil {
		addCostFromMetaKey(&result.Cost, map[string]any{clientCostMetaKey: cost}, clientCostMetaKey)
	}
	// A server that hangs must not hold up a run that is over.
	reportCtx, cancel := context.WithTimeout(ctx, finalStateTimeout)
	defer cancel()
	if err := store.SaveClientReport(ctx, runID, client.Report(reportCtx), cost); err != nil {
		logger.Warn("the run's client activity was not recorded", "run_id", runID, "error", err)
	}
}
