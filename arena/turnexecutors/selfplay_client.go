package turnexecutors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/AltairaLabs/promptarena/v2/arena/clientsim"
	"github.com/AltairaLabs/promptarena/v2/arena/selfplay"

	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// generatorOptions builds the persona's generation options from the turn.
func generatorOptions(req *TurnRequest) *selfplay.GeneratorOptions {
	return &selfplay.GeneratorOptions{
		Emitter:     emitterFromRequest(req),
		Temperature: req.SelfPlayUserTemp,
		Seed:        req.SelfPlaySeed,
		Variables:   &req.SelfPlayVars,
	}
}

// messageOptions are the options for the persona's next message, which
// also tell it what the run's client shows and what it has entered there.
func messageOptions(ctx context.Context, req *TurnRequest) (*selfplay.GeneratorOptions, error) {
	opts := generatorOptions(req)
	if nt, ok := req.Metadata["natural_termination_enabled"].(bool); ok && nt {
		opts.NaturalTerminationEnabled = true
	}
	if req.Client != nil {
		state, err := req.Client.State(ctx)
		if err != nil {
			return nil, err
		}
		opts.ClientContext = selfplay.ClientContext(state, req.Client.Earlier())
		req.Client.ShowPersona(opts.ClientContext)
	}
	return opts, nil
}

// beginClientTurn has the turn's persona answer the client tools the agent
// calls while it replies to userMessage. history is the conversation before
// that message.
func (e *SelfPlayExecutor) beginClientTurn(
	ctx context.Context, req *TurnRequest, history []types.Message, userMessage *types.Message,
) {
	if req.Client == nil {
		return
	}
	seen := append(slices.Clone(filterOutToolMessages(history)), *userMessage)
	req.Client.BeginTurn(ctx, func(
		ctx context.Context, q clientsim.Question,
	) (json.RawMessage, types.CostInfo, error) {
		gen, err := e.contentProvider.GetContentGenerator(req.SelfPlayRole, req.SelfPlayPersona)
		if err != nil {
			return nil, types.CostInfo{}, fmt.Errorf("failed to get content generator: %w", err)
		}
		persona, ok := gen.(selfplay.ToolAnswerer)
		if !ok {
			return nil, types.CostInfo{}, clientsim.Misuse(
				fmt.Errorf("persona %s can't answer tools: its generator has no AnswerTool", req.SelfPlayPersona))
		}
		reply, cost, err := persona.AnswerTool(ctx, seen, req.Scenario.ID, q, generatorOptions(req))
		if errors.Is(err, selfplay.ErrAnswerShape) {
			err = clientsim.Misuse(err)
		}
		return reply, cost, err
	})
}
