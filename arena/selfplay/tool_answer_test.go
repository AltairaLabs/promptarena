package selfplay

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/clientsim"

	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

func hoursQuestion() clientsim.Question {
	return clientsim.Question{
		Tool: "ask_questions", Description: "Show the user a question card.",
		Args:    json.RawMessage(`{"questions":["Opening hours, {{shop}}?"]}`),
		Schema:  json.RawMessage(`{"type":"object","required":["hours"],"properties":{"hours":{"type":"string"}}}`),
		State:   map[string]any{"page": "/setup"},
		Earlier: []clientsim.Answered{{Tool: "ask_name", Args: json.RawMessage(`{}`), Answer: json.RawMessage(`"Corner Shop"`)}},
	}
}

var askingHistory = []types.Message{
	{Role: "system", Content: "AGENT-ONLY rules."},
	{Role: "user", Content: "Set up my shop."},
}

func answer(t *testing.T, prov providers.Provider, q clientsim.Question) (string, types.CostInfo, error) {
	t.Helper()
	got, cost, err := NewContentGenerator(prov, overridesTestPersona()).AnswerTool(context.Background(), askingHistory, "s1", q, nil)
	return string(got), cost, err
}

func TestAnswerTool_AsksThePersona(t *testing.T) {
	prov := newScriptedProvider(`{"hours":"9 to 5"}`)
	got, cost, err := answer(t, prov, hoursQuestion())
	require.NoError(t, err)
	assert.JSONEq(t, `{"hours":"9 to 5"}`, got)
	assert.Positive(t, cost.InputTokens)

	req := prov.lastRequest(t)
	require.NotEmpty(t, req.Messages)
	last := req.Messages[len(req.Messages)-1]
	assert.Equal(t, "user", last.Role, "the question reaches the persona's model as its user message")
	text := last.GetContent()
	assert.Contains(t, text, "ask_questions")
	assert.Contains(t, text, "Show the user a question card.")
	assert.Contains(t, text, `Opening hours, {{shop}}?`, "arguments are not a template")
	assert.Contains(t, text, `"required":["hours"]`)
	assert.Contains(t, req.System, "You are a test user.")
	assert.Contains(t, req.System, "/setup")
	assert.Contains(t, req.System, "Corner Shop")
	for i := range req.Messages {
		assert.NotContains(t, req.Messages[i].GetContent(), "AGENT-ONLY")
	}
	assert.NotContains(t, req.System, "AGENT-ONLY")
	assert.Equal(t, "assistant", req.Messages[0].Role, "the persona sees its own message as its own")
}

func TestAnswerTool_AcceptsAFencedReply(t *testing.T) {
	for name, reply := range map[string]string{
		"fence":  "```json\n{\"hours\":\"9 to 5\"}\n```",
		"prose":  "Sure, here you go: {\"hours\":\"9 to 5\"} Thanks!",
		"marker": "{\"hours\":\"9 to 5\"} " + CompletionMarker,
	} {
		t.Run(name, func(t *testing.T) {
			prov := newScriptedProvider(reply)
			got, _, err := answer(t, prov, hoursQuestion())
			require.NoError(t, err)
			assert.JSONEq(t, `{"hours":"9 to 5"}`, got)
			assert.Len(t, prov.calls(), 1)
		})
	}
}

func TestAnswerTool_RetriesABadAnswerOnce(t *testing.T) {
	one := newScriptedProvider(`{"hours":"9 to 5"}`)
	_, single, err := answer(t, one, hoursQuestion())
	require.NoError(t, err)

	prov := newScriptedProvider(`{"open":"9 to 5"}`, `{"hours":"9 to 5"}`)
	got, cost, err := answer(t, prov, hoursQuestion())
	require.NoError(t, err)
	assert.JSONEq(t, `{"hours":"9 to 5"}`, got)
	calls := prov.calls()
	require.Len(t, calls, 2)
	assert.NotContains(t, calls[0].System, "could not be used")
	assert.Contains(t, calls[1].System, "hours is required")
	assert.Greater(t, cost.InputTokens, single.InputTokens, "both tries are paid for")
}

func TestAnswerTool_TwoBadAnswers(t *testing.T) {
	prov := newScriptedProvider("nine to five", "nine to five")
	got, cost, err := answer(t, prov, hoursQuestion())
	require.ErrorIs(t, err, ErrAnswerShape)
	assert.ErrorContains(t, err, `last answer: "nine to five"`)
	assert.Empty(t, got)
	assert.Positive(t, cost.InputTokens)
	assert.Len(t, prov.calls(), 2)
}

func TestAnswerTool_Text(t *testing.T) {
	q := hoursQuestion()
	q.Schema = nil
	got, _, err := answer(t, newScriptedProvider("Yes please"), q)
	require.NoError(t, err)
	assert.Equal(t, `"Yes please"`, got)

	q.Schema = json.RawMessage(`{"type":"string"}`)
	got, _, err = answer(t, newScriptedProvider("Yes please"), q)
	require.NoError(t, err)
	assert.Equal(t, `"Yes please"`, got, "a schema for text takes text")
}

func TestAnswerTool_LeavesOutPrivateNotes(t *testing.T) {
	persona := overridesTestPersona()
	persona.PrivateNotes = true
	q := hoursQuestion()
	q.Schema = nil
	got, _, err := NewContentGenerator(newScriptedProvider("<notes>stall them</notes>No thanks"), persona).
		AnswerTool(context.Background(), askingHistory, "s1", q, nil)
	require.NoError(t, err)
	assert.Equal(t, `"No thanks"`, string(got))
}

func TestAnswerTool_MaxTokens(t *testing.T) {
	prov := newScriptedProvider(`{"hours":"9"}`)
	_, _, err := answer(t, prov, hoursQuestion())
	require.NoError(t, err)
	assert.Equal(t, defaultUserTurnMaxTokens, prov.lastRequest(t).MaxTokens)

	persona := overridesTestPersona()
	persona.Defaults.MaxTokens = intPtr(64)
	prov = newScriptedProvider(`{"hours":"9"}`)
	_, _, err = NewContentGenerator(prov, persona).AnswerTool(context.Background(), askingHistory, "s1", hoursQuestion(), nil)
	require.NoError(t, err)
	assert.Equal(t, 64, prov.lastRequest(t).MaxTokens, "the persona's own cap is used as configured")
}

type downProvider struct{ capturingProvider }

func (*downProvider) Predict(context.Context, providers.PredictionRequest) (providers.PredictionResponse, error) {
	return providers.PredictionResponse{}, errors.New("503 overloaded")
}

func (*downProvider) PredictStream(context.Context, providers.PredictionRequest) (<-chan providers.StreamChunk, error) {
	return nil, errors.New("503 overloaded")
}

func TestAnswerTool_ProviderErrorIsNotAShapeError(t *testing.T) {
	_, _, err := answer(t, &downProvider{*newCapturingProvider("")}, hoursQuestion())
	require.ErrorContains(t, err, "503 overloaded")
	assert.NotErrorIs(t, err, ErrAnswerShape)
}

// A scripted persona's answers have a script apart from its messages.
func TestAnswerTool_MockScript(t *testing.T) {
	repo := mock.NewInMemoryMockRepository("unscripted")
	repo.SetResponse("s1/ask", 1, "first")
	repo.SetResponse("s1/ask", 2, "second")
	gen := NewContentGenerator(mock.NewProviderWithRepository("p", "m", false, repo), overridesTestPersona())
	q := clientsim.Question{Tool: "ask"}
	for _, want := range []string{`"first"`, `"second"`} {
		got, _, err := gen.AnswerTool(context.Background(), askingHistory, "s1", q, nil)
		require.NoError(t, err)
		assert.Equal(t, want, string(got))
		q.Earlier = append(q.Earlier, clientsim.Answered{Tool: "ask", Answer: got}, clientsim.Answered{Tool: "other"})
	}
}

func TestAnswerTool_NoPersona(t *testing.T) {
	_, _, err := (&ContentGenerator{}).AnswerTool(context.Background(), nil, "s1", hoursQuestion(), nil)
	assert.EqualError(t, err, "self-play generator has no provider or persona")
}

func TestNextUserTurn_ClientContext(t *testing.T) {
	systemFor := func(opts *GeneratorOptions) string {
		prov := newCapturingProvider("Hello.")
		_, err := NewContentGenerator(prov, overridesTestPersona()).NextUserTurn(context.Background(), nil, "s1", opts)
		require.NoError(t, err)
		return prov.lastRequest(t).System
	}
	plain := systemFor(nil)
	assert.Equal(t, plain, systemFor(&GeneratorOptions{ClientContext: ClientContext(nil, nil)}),
		"a run without a client prompts the persona as before")

	q := hoursQuestion()
	q.State["note"] = "{{shop}}"
	with := systemFor(&GeneratorOptions{ClientContext: ClientContext(q.State, q.Earlier)})
	assert.Contains(t, with, plain)
	assert.Contains(t, with, `"page":"/setup"`)
	assert.Contains(t, with, `ask_name {}: "Corner Shop"`)
	assert.Contains(t, with, "{ {shop}}", "state is not a template")
}

func TestContentGenerator_IsAToolAnswerer(t *testing.T) {
	var gen Generator = NewContentGenerator(newCapturingProvider(""), &arenaconfig.UserPersonaPack{ID: "p"})
	_, ok := gen.(ToolAnswerer)
	assert.True(t, ok)
}

func TestAnswerTool_Decline(t *testing.T) {
	q := hoursQuestion()
	prov := newScriptedProvider("DECLINE.")
	_, _, err := answer(t, prov, q)
	require.ErrorIs(t, err, ErrAnswerShape, "a tool call itself can't be declined")
	assert.NotContains(t, prov.lastRequest(t).Messages[len(prov.lastRequest(t).Messages)-1].GetContent(), "DECLINE")

	q.CanDecline = true
	prov = newScriptedProvider("DECLINE.")
	_, cost, err := answer(t, prov, q)
	require.ErrorIs(t, err, clientsim.ErrDeclined)
	assert.Positive(t, cost.InputTokens)
	req := prov.lastRequest(t)
	assert.Contains(t, req.Messages[len(req.Messages)-1].GetContent(), "To refuse, reply with only the word DECLINE")
}
