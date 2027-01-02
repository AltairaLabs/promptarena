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
	if err := ShowClient(ctx, req.Client, opts); err != nil {
		return nil, err
	}
	return opts, nil
}

// ShowClient adds to opts, the options for the persona's next message, what
// the run's client shows and what the persona has entered there. It does
// nothing in a run without a client.
func ShowClient(ctx context.Context, client *clientsim.Session, opts *selfplay.GeneratorOptions) error {
	if client == nil {
		return nil
	}
	state, err := client.State(ctx)
	if err != nil {
		return err
	}
	opts.ClientContext = selfplay.ClientContext(state, client.Earlier())
	client.ShowPersona(opts.ClientContext)
	return nil
}

// PersonaTurn is a turn whose user a persona plays.
type PersonaTurn struct {
	Persona    string
	ScenarioID string
	// Generator returns the persona's generator. It is called for each answer.
	Generator func() (selfplay.Generator, error)
	// Seen is the conversation as the persona sees it, up to and including the
	// message the agent is replying to.
	Seen []types.Message
	// Options are the options its answers are generated with.
	Options *selfplay.GeneratorOptions
}

// BeginPersonaTurn has the turn's persona answer the client tools the agent
// calls from here on. It does nothing in a run without a client.
func BeginPersonaTurn(ctx context.Context, client *clientsim.Session, turn *PersonaTurn) {
	client.BeginTurn(ctx, func(
		ctx context.Context, q clientsim.Question,
	) (json.RawMessage, types.CostInfo, error) {
		gen, err := turn.Generator()
		if err != nil {
			return nil, types.CostInfo{}, fmt.Errorf("failed to get content generator: %w", err)
		}
		persona, ok := gen.(selfplay.ToolAnswerer)
		if !ok {
			return nil, types.CostInfo{}, clientsim.Misuse(
				fmt.Errorf("persona %s can't answer tools: its generator has no AnswerTool", turn.Persona))
		}
		reply, cost, err := persona.AnswerTool(ctx, turn.Seen, turn.ScenarioID, q, turn.Options)
		if errors.Is(err, selfplay.ErrAnswerShape) {
			err = clientsim.Misuse(err)
		}
		return reply, cost, err
	})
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
	BeginPersonaTurn(ctx, req.Client, &PersonaTurn{
		Persona:    req.SelfPlayPersona,
		ScenarioID: req.Scenario.ID,
		Generator: func() (selfplay.Generator, error) {
			return e.contentProvider.GetContentGenerator(req.SelfPlayRole, req.SelfPlayPersona)
		},
		Seen:    append(slices.Clone(filterOutToolMessages(history)), *userMessage),
		Options: generatorOptions(req),
	})
}
