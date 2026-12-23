package turnexecutors

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/clientsim"
	"github.com/AltairaLabs/promptarena/v2/arena/selfplay"

	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

func askingSession() *clientsim.Session {
	cfg := &arenaconfig.ClientConfig{Tools: map[string]arenaconfig.ClientToolConfig{
		"ask": {AnsweredBy: arenaconfig.ClientAnsweredByPersona},
	}}
	return clientsim.NewSession(clientsim.NewLocal(cfg), cfg, nil)
}

// answeringGen is a generator whose persona can answer tools.
type answeringGen struct {
	MockContentGen
	history []types.Message
	reply   json.RawMessage
	err     error
}

func (g *answeringGen) AnswerTool(
	_ context.Context, history []types.Message, _ string, _ clientsim.Question, _ *selfplay.GeneratorOptions,
) (json.RawMessage, types.CostInfo, error) {
	g.history = history
	return g.reply, types.CostInfo{TotalCost: 0.5}, g.err
}

func TestBeginClientTurn_PersonaAnswers(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		misuse bool
	}{
		"answered":    {nil, false},
		"wrong shape": {selfplay.ErrAnswerShape, true},
		"model down":  {assert.AnError, false},
	} {
		t.Run(name, func(t *testing.T) {
			gen := &answeringGen{reply: json.RawMessage(`"yes"`), err: tc.err}
			provider := new(MockSelfPlayContentProvider)
			provider.On("GetContentGenerator", "buyer", "p").Return(gen, nil)
			s := askingSession()
			req := &TurnRequest{Client: s, SelfPlayRole: "buyer", SelfPlayPersona: "p", Scenario: &arenaconfig.Scenario{ID: "s"}}
			history := []types.Message{{Role: "user", Content: "hi"}, {Role: "tool", Content: "secret"}, {Role: "assistant", Content: "hello"}}
			(&SelfPlayExecutor{contentProvider: provider}).beginClientTurn(
				context.Background(), req, history, &types.Message{Role: "user", Content: "open a shop"})

			out, err := s.Executor().Execute(context.Background(), &tools.ToolDescriptor{Name: "ask", Mode: "client"}, json.RawMessage(`{}`))
			assert.ErrorIs(t, err, tc.err)
			if tc.err == nil {
				assert.Equal(t, `"yes"`, string(out))
			}
			assert.Equal(t, tc.misuse, errors.Is(s.Err(), clientsim.ErrMisuse))
			assert.Equal(t, []types.CostInfo{{TotalCost: 0.5}}, s.Costs())
			var seen []string
			for i := range gen.history {
				seen = append(seen, gen.history[i].Content)
			}
			assert.Equal(t, []string{"hi", "hello", "open a shop"}, seen)
			assert.Len(t, history, 3, "the conversation is not changed")
		})
	}
}

func TestMessageOptions(t *testing.T) {
	plain, err := messageOptions(context.Background(), &TurnRequest{})
	require.NoError(t, err)
	assert.Empty(t, plain.ClientContext)
	assert.False(t, plain.NaturalTerminationEnabled)

	s := askingSession()
	require.NoError(t, s.Apply(context.Background(), map[string]any{"page": "/cart"}))
	opts, err := messageOptions(context.Background(), &TurnRequest{
		Client: s, Metadata: map[string]interface{}{"natural_termination_enabled": true}})
	require.NoError(t, err)
	assert.Contains(t, opts.ClientContext, `{"page":"/cart"}`)
	assert.True(t, opts.NaturalTerminationEnabled)
}

// A host's own Generator need not be able to answer tools: that is a mistake
// in the setup, so the run fails rather than being inconclusive.
func TestBeginClientTurn_GeneratorThatCannotAnswer(t *testing.T) {
	provider := new(MockSelfPlayContentProvider)
	provider.On("GetContentGenerator", "buyer", "p").Return(new(MockContentGen), nil)
	s := askingSession()
	req := &TurnRequest{Client: s, SelfPlayRole: "buyer", SelfPlayPersona: "p", Scenario: &arenaconfig.Scenario{ID: "s"}}
	(&SelfPlayExecutor{contentProvider: provider}).beginClientTurn(context.Background(), req, nil, &types.Message{Role: "user"})

	_, err := s.Executor().Execute(context.Background(), &tools.ToolDescriptor{Name: "ask", Mode: "client"}, json.RawMessage(`{}`))
	require.ErrorContains(t, err, "persona p can't answer tools")
	assert.ErrorIs(t, s.Err(), clientsim.ErrMisuse)
}

func TestBeginClientTurn_UnknownPersona(t *testing.T) {
	provider := new(MockSelfPlayContentProvider)
	provider.On("GetContentGenerator", "buyer", "p").Return(nil, assert.AnError)
	s := askingSession()
	req := &TurnRequest{Client: s, SelfPlayRole: "buyer", SelfPlayPersona: "p", Scenario: &arenaconfig.Scenario{ID: "s"}}
	(&SelfPlayExecutor{contentProvider: provider}).beginClientTurn(context.Background(), req, nil, &types.Message{Role: "user"})

	_, err := s.Executor().Execute(context.Background(), &tools.ToolDescriptor{Name: "ask", Mode: "client"}, json.RawMessage(`{}`))
	assert.ErrorIs(t, err, assert.AnError)
}
