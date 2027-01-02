package clientsim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"

	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

func mocks() []tools.Executor {
	return []tools.Executor{tools.NewMockStaticExecutor(), tools.NewMockScriptedExecutor()}
}

func shopSession() *Session {
	cfg := shopConfig()
	return NewSession(NewLocal(cfg), cfg, mocks())
}

func clientTool(name string) *tools.ToolDescriptor {
	return &tools.ToolDescriptor{Name: name, Description: "does " + name, Mode: "client"}
}

func run(t *testing.T, s *Session, d *tools.ToolDescriptor, args string) (*tools.ToolExecutionResult, error) {
	t.Helper()
	ex, ok := s.Executor().(tools.AsyncCallExecutor)
	require.True(t, ok)
	return ex.ExecuteCallAsync(context.Background(), d, tools.ToolCall{Name: d.Name, Args: json.RawMessage(args)})
}

func answering(answer string, cost float64, err error) AnswerFunc {
	return func(context.Context, Question) (json.RawMessage, types.CostInfo, error) {
		return json.RawMessage(answer), types.CostInfo{InputTokens: 10, TotalCost: cost}, err
	}
}

func TestSession_ExecutorName(t *testing.T) {
	assert.Equal(t, "client", shopSession().Executor().Name())
}

func TestSession_RoutesListedThenServedThenMock(t *testing.T) {
	s := shopSession()
	s.BeginTurn(context.Background(), answering(`{"hours":"9 to 5"}`, 0.5, nil))

	res, err := run(t, s, clientTool("ask_questions"), `{"q":"hours?"}`)
	require.NoError(t, err)
	assert.Equal(t, tools.ToolStatusComplete, res.Status)
	assert.JSONEq(t, `{"hours":"9 to 5"}`, string(res.Content))

	res, err = run(t, s, clientTool("open_page"), `{"url":"/cart"}`)
	require.NoError(t, err)
	assert.JSONEq(t, `"/cart"`, string(res.Content))

	unlisted := clientTool("vibrate")
	unlisted.MockResult = json.RawMessage(`{"buzz":true}`)
	res, err = run(t, s, unlisted, `{}`)
	require.NoError(t, err)
	assert.JSONEq(t, `{"buzz":true}`, string(res.Content))

	assert.Equal(t, []Event{
		{Tool: "ask_questions", AnsweredBy: AnsweredByPersona, Args: json.RawMessage(`{"q":"hours?"}`),
			Result: json.RawMessage(`{"hours":"9 to 5"}`)},
		{Tool: "open_page", AnsweredBy: AnsweredByClient, Args: json.RawMessage(`{"url":"/cart"}`),
			Result: json.RawMessage(`"/cart"`), Changed: map[string]any{"page": "/cart"}},
		{Tool: "vibrate", AnsweredBy: AnsweredByMock, Args: json.RawMessage(`{}`),
			Result: json.RawMessage(`{"buzz":true}`)},
	}, s.Events())
	assert.Equal(t, []Answered{{Tool: "ask_questions", Args: json.RawMessage(`{"q":"hours?"}`),
		Answer: json.RawMessage(`{"hours":"9 to 5"}`)}}, s.Earlier())
	assert.Equal(t, []types.CostInfo{{InputTokens: 10, TotalCost: 0.5}}, s.Costs())
	assert.NoError(t, s.Err())
}

func tempFile(t *testing.T, body string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "r.json")
	require.NoError(t, os.WriteFile(file, []byte(body), 0o600))
	return file
}

func TestSession_UnlistedKeepsMock(t *testing.T) {
	file := tempFile(t, `{"from":"file"}`)
	static, scripted := tools.NewMockStaticExecutor(), tools.NewMockScriptedExecutor()
	outputs := []tools.MockOutput{{ID: "ref-1", Filename: "a.png", MIMEType: "image/png"}}
	for name, tc := range map[string]struct {
		d       tools.ToolDescriptor
		want    tools.AsyncCallExecutor
		content string
	}{
		"result and outputs": {tools.ToolDescriptor{MockResult: json.RawMessage(`{"a":1}`), MockOutputs: outputs}, static, `{"a":1}`},
		"file":               {tools.ToolDescriptor{MockResultFile: file}, static, `{"from":"file"}`},
		"nothing":            {tools.ToolDescriptor{}, static, `{"result": "mock response"}`},
		"template": {tools.ToolDescriptor{MockTemplate: `{"at":"{{.city}}"}`, MockOutputs: outputs},
			scripted, `{"at":"Leeds"}`},
	} {
		t.Run(name, func(t *testing.T) {
			d := tc.d
			d.Name, d.Mode = "x", "client"
			args := `{"city":"Leeds"}`
			want, err := tc.want.ExecuteCallAsync(context.Background(), &d, tools.ToolCall{Name: "x", Args: json.RawMessage(args)})
			require.NoError(t, err)
			got, err := run(t, shopSession(), &d, args)
			require.NoError(t, err)
			assert.Equal(t, want, got)
			assert.Equal(t, tc.content, string(got.Content))
			assert.Len(t, got.Outputs, len(d.MockOutputs))
		})
	}
}

func TestSession_ParallelCallsKeepEveryChange(t *testing.T) {
	const n = 50
	cfg := &arenaconfig.ClientConfig{Tools: map[string]arenaconfig.ClientToolConfig{}}
	for i := range n {
		cfg.Tools[fmt.Sprintf("set%d", i)] = arenaconfig.ClientToolConfig{Sets: map[string]any{fmt.Sprintf("k%d", i): i}}
	}
	s := NewSession(NewLocal(cfg), cfg, mocks())
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			_, err := run(t, s, clientTool(fmt.Sprintf("set%d", i)), `{}`)
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	assert.Len(t, stateOf(t, s.Client()), n)
	assert.Len(t, s.Events(), n)
}

func TestSession_PersonaToolInScriptedTurn(t *testing.T) {
	s := shopSession()
	s.BeginTurn(context.Background(), nil)
	_, err := run(t, s, clientTool("ask_questions"), `{}`)
	const want = "ask_questions: answered_by persona, but the turn is scripted, so there is no persona to answer"
	assert.EqualError(t, err, want)
	require.ErrorIs(t, s.Err(), ErrMisuse)
	assert.ErrorContains(t, s.Err(), want)
	assert.Equal(t, want, s.Events()[0].Error)
}

func TestSession_PersonaSeesStateAndEarlierAnswers(t *testing.T) {
	s := shopSession()
	var got []Question
	s.BeginTurn(context.Background(), func(_ context.Context, q Question) (json.RawMessage, types.CostInfo, error) {
		got = append(got, q)
		return json.RawMessage(`"yes"`), types.CostInfo{}, nil
	})
	d := clientTool("ask_questions")
	d.OutputSchema = json.RawMessage(`{"type":"string"}`)
	for _, args := range []string{`{"n":1}`, `{"n":2}`} {
		_, err := run(t, s, d, args)
		require.NoError(t, err)
	}
	require.Len(t, got, 2)
	assert.Empty(t, got[0].Earlier)
	assert.Equal(t, "does ask_questions", got[1].Description)
	assert.JSONEq(t, `{"type":"string"}`, string(got[1].Schema))
	assert.JSONEq(t, `{"n":2}`, string(got[1].Args))
	assert.Equal(t, "/home", got[1].State["page"])
	assert.Equal(t, []Answered{{Tool: "ask_questions", Args: json.RawMessage(`{"n":1}`), Answer: json.RawMessage(`"yes"`)}},
		got[1].Earlier)
}

// A client tool's timeout is for software; the persona answers on the turn's.
func TestSession_PersonaOutlivesTheToolTimeout(t *testing.T) {
	s := shopSession()
	s.BeginTurn(context.Background(), func(ctx context.Context, _ Question) (json.RawMessage, types.CostInfo, error) {
		return json.RawMessage(`"late"`), types.CostInfo{}, ctx.Err()
	})
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	res, err := s.Executor().(tools.AsyncCallExecutor).ExecuteCallAsync(ctx, clientTool("ask_questions"), tools.ToolCall{Name: "ask_questions"})
	require.NoError(t, err)
	assert.JSONEq(t, `"late"`, string(res.Content))
}

func TestSession_PersonaFailureIsNotMisuse(t *testing.T) {
	s := shopSession()
	down := errors.New("provider 503")
	s.BeginTurn(context.Background(), answering("", 0.25, down))
	_, err := run(t, s, clientTool("ask_questions"), `{}`)
	require.ErrorIs(t, err, down)
	require.ErrorIs(t, s.Err(), down)
	assert.NotErrorIs(t, s.Err(), ErrMisuse)
	assert.Equal(t, []types.CostInfo{{InputTokens: 10, TotalCost: 0.25}}, s.Costs(), "a failed answer still cost something")
	assert.Empty(t, s.Earlier())
}

func TestSession_MissingPathIsMisuse(t *testing.T) {
	s := shopSession()
	_, err := run(t, s, clientTool("open_page"), `{}`)
	require.EqualError(t, err, "open_page: args.url: not found")
	assert.ErrorIs(t, s.Err(), ErrMisuse)
}

func TestSession_ResultMustMatchOutputSchema(t *testing.T) {
	s := shopSession()
	d := clientTool("open_page")
	d.OutputSchema = json.RawMessage(`{"type":"object"}`)
	_, err := run(t, s, d, `{"url":"/cart"}`)
	require.ErrorContains(t, err, "open_page: the result does not match the tool's output_schema")
	assert.ErrorIs(t, s.Err(), ErrMisuse)
}

// failingClient serves one tool that always returns err.
type failingClient struct {
	*Local
	err error
}

func (f failingClient) Serves(string) bool { return true }
func (f failingClient) Call(context.Context, string, json.RawMessage) (Result, error) {
	return Result{}, f.err
}

func TestSession_ToolErrorIsTheAgentsToHandle(t *testing.T) {
	cfg := &arenaconfig.ClientConfig{}
	s := NewSession(failingClient{NewLocal(cfg), &ToolError{Message: "no such button"}}, cfg, mocks())
	res, err := run(t, s, clientTool("click"), `{}`)
	require.NoError(t, err)
	assert.Equal(t, tools.ToolStatusFailed, res.Status)
	assert.Equal(t, "no such button", res.Error)
	assert.Equal(t, "no such button", s.Events()[0].Error)
	assert.NoError(t, s.Err())
	_, err = s.Executor().Execute(context.Background(), clientTool("click"), nil)
	assert.EqualError(t, err, "no such button")
	assert.EqualError(t, &ToolError{Message: "gone"}, "gone")
}

func TestSession_Apply(t *testing.T) {
	s := shopSession()
	require.NoError(t, s.Apply(context.Background(), nil))
	assert.Empty(t, s.Events(), "a turn that changes nothing is not an event")
	require.NoError(t, s.Apply(context.Background(), map[string]any{"page": "/offers"}))
	assert.Equal(t, "/offers", stateOf(t, s.Client())["page"])
	assert.Equal(t, []Event{{AnsweredBy: AnsweredByTurn, Changed: map[string]any{"page": "/offers"}}}, s.Events())
}

func TestSession_Report(t *testing.T) {
	s := shopSession()
	plain := clientTool("note")
	plain.MockResult = json.RawMessage("not json")
	_, err := run(t, s, plain, `{}`)
	require.NoError(t, err)
	_, err = run(t, s, clientTool("open_page"), `{"url":"/cart"}`)
	require.NoError(t, err)
	r := s.Report(context.Background())
	assert.Equal(t, "/cart", r.State["page"])
	data, err := json.Marshal(r.Events)
	require.NoError(t, err, "a result that isn't JSON does not spoil the report")
	assert.JSONEq(t, `[{"tool":"note","answered_by":"mock","args":{},"result":"not json"},
		{"tool":"open_page","answered_by":"client","args":{"url":"/cart"},"result":"/cart","changed":{"page":"/cart"}}]`, string(data))
}

func TestSession_SyncExecute(t *testing.T) {
	out, err := shopSession().Executor().Execute(context.Background(), clientTool("get_location"), json.RawMessage(`{}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{"lat":51.5,"lng":-0.1}`, string(out))
}

func TestSession_RestartForgetsAllButCosts(t *testing.T) {
	s := restartable(t, NewLocal(&arenaconfig.ClientConfig{State: map[string]any{"page": "/home"}}))
	s.BeginTurn(context.Background(), answering(`{"hours":"9 to 5"}`, 0.5, nil))
	_, err := s.Executor().Execute(context.Background(), &tools.ToolDescriptor{Name: "ask"}, nil)
	require.NoError(t, err)
	require.NoError(t, s.Apply(context.Background(), map[string]any{"page": "/cart", "extra": 1}))
	s.ShowPersona("the cart")
	_ = s.fail(Misuse(assert.AnError))

	require.True(t, s.CanRestart())
	s.Restart()
	state, err := s.State(context.Background())
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"page": "/home"}, state)
	assert.Empty(t, s.Events())
	assert.Empty(t, s.Earlier())
	assert.Empty(t, s.ShownPersona())
	require.NoError(t, s.Err())
	require.Len(t, s.Costs(), 1)
	assert.InDelta(t, 0.5, s.Costs()[0].TotalCost, 1e-9)

	_, err = s.Executor().Execute(context.Background(), &tools.ToolDescriptor{Name: "ask"}, nil)
	assert.ErrorContains(t, err, "no persona to answer", "the persona of the turn that was stopped is gone")
}

// A client that can't go back can only start again untouched.
func TestSession_CanRestart(t *testing.T) {
	fixed := struct{ Client }{NewLocal(&arenaconfig.ClientConfig{State: map[string]any{"page": "/home"}})}
	s := restartable(t, fixed)
	assert.True(t, s.CanRestart())
	require.NoError(t, s.Apply(context.Background(), map[string]any{"page": "/cart"}))
	assert.False(t, s.CanRestart())

	var none *Session
	assert.True(t, none.CanRestart())
	assert.NotPanics(t, none.Restart)
}

func TestSession_RestartWaitsForARunningCall(t *testing.T) {
	s := restartable(t, NewLocal(&arenaconfig.ClientConfig{}))
	asked := make(chan struct{})
	ctx, stop := context.WithCancel(context.Background())
	s.BeginTurn(ctx, func(ctx context.Context, _ Question) (json.RawMessage, types.CostInfo, error) {
		close(asked)
		<-ctx.Done()
		return nil, types.CostInfo{TotalCost: 0.1}, ctx.Err()
	})
	go func() {
		_, _ = s.Executor().Execute(context.Background(), &tools.ToolDescriptor{Name: "ask"}, nil)
	}()
	<-asked
	stop()
	s.Restart()
	assert.Empty(t, s.Events(), "the stopped call is not recorded after the restart")
	require.NoError(t, s.Err())
	assert.Len(t, s.Costs(), 1)
}

func restartable(t *testing.T, c Client) *Session {
	t.Helper()
	return NewSession(c, &arenaconfig.ClientConfig{Tools: map[string]arenaconfig.ClientToolConfig{
		"ask": {AnsweredBy: arenaconfig.ClientAnsweredByPersona},
	}}, nil)
}
