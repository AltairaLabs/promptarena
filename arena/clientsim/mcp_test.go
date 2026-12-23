package clientsim

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/internal/fakemcp"

	"github.com/AltairaLabs/PromptKit/runtime/v2/mcp"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

func TestMain(m *testing.M) {
	fakemcp.RunIfRequested()
	os.Exit(m.Run())
}

// startShop runs the fake shop as a process, as a run would.
func startShop(t *testing.T, variant string, cfg *arenaconfig.ClientConfig) (*MCP, *Session, error) {
	t.Helper()
	var s *Session
	reg := mcp.NewRegistryWithOptions(mcp.RegistryOptions{ConfigureClient: ConfigureMCP(
		func(ctx context.Context, server string, req mcp.ElicitRequest) (mcp.ElicitResult, error) {
			return s.Elicit(ctx, server, req)
		})})
	t.Cleanup(func() { _ = reg.Close() })
	require.NoError(t, reg.RegisterServer(mcp.ServerConfig{
		Name: "shop", Command: os.Args[0], Env: map[string]string{fakemcp.Env: variant},
	}))
	conn, err := reg.GetClient(t.Context(), "shop")
	require.NoError(t, err)
	c, err := NewMCP(t.Context(), "shop", conn, &mcp.ToolFilter{Blocklist: []string{"hidden"}}, reg.Close)
	require.NoError(t, err)
	s = NewSession(c, cfg, mocks())
	return c, s, s.Start(t.Context(), cfg.State)
}

func TestMCP_CallsAndState(t *testing.T) {
	c, s, err := startShop(t, fakemcp.Full, &arenaconfig.ClientConfig{State: map[string]any{"page": "/home"}})
	require.NoError(t, err)
	assert.Equal(t, "/home", stateOf(t, c)["page"])

	d := clientTool("open_page")
	d.OutputSchema = json.RawMessage(`{"type":"object","required":["page"]}`)
	res, err := run(t, s, d, `{"path":"/cart"}`)
	require.NoError(t, err)
	assert.JSONEq(t, `{"page":"/cart"}`, string(res.Content), "JSON sent as text is the result")
	assert.Equal(t, "/cart", stateOf(t, c)["page"])

	require.NoError(t, s.Apply(context.Background(), map[string]any{"page": "/offers"}))
	assert.Equal(t, "/offers", stateOf(t, c)["page"])
	assert.NoError(t, s.Err())
}

func TestMCP_Image(t *testing.T) {
	_, s, err := startShop(t, fakemcp.Full, &arenaconfig.ClientConfig{})
	require.NoError(t, err)
	res, err := run(t, s, clientTool("screenshot"), `{}`)
	require.NoError(t, err)
	require.Len(t, res.Parts, 1)
	require.NotNil(t, res.Parts[0].Media)
	assert.Equal(t, "image/png", res.Parts[0].Media.MIMEType)
	require.NotNil(t, res.Parts[0].Media.Data)
	assert.Equal(t, fakemcp.Pixel, *res.Parts[0].Media.Data)
}

func TestMCP_ToolErrorIsForTheAgent(t *testing.T) {
	_, s, err := startShop(t, fakemcp.Full, &arenaconfig.ClientConfig{})
	require.NoError(t, err)
	res, err := run(t, s, clientTool("broken"), `{}`)
	require.NoError(t, err)
	assert.Equal(t, tools.ToolStatusFailed, res.Status)
	assert.Equal(t, "no such button", res.Error)
	assert.NoError(t, s.Err())
}

func TestMCP_ServerThatDies(t *testing.T) {
	_, s, err := startShop(t, fakemcp.Full, &arenaconfig.ClientConfig{State: map[string]any{"page": "/cart"}})
	require.NoError(t, err)
	_, err = run(t, s, clientTool("crash"), `{}`)
	require.Error(t, err)
	assert.ErrorIs(t, s.Err(), ErrMisuse)
	_, err = s.State(context.Background())
	assert.Error(t, err, "it is not restarted: the new one would have lost the state")
}

func TestMCP_StateTools(t *testing.T) {
	c, s, err := startShop(t, fakemcp.NoState, &arenaconfig.ClientConfig{})
	require.NoError(t, err)
	assert.Empty(t, stateOf(t, c), "a client without get_client_state has nothing to show")
	assert.False(t, c.HasState())
	err = s.Apply(context.Background(), map[string]any{"page": "/"})
	assert.ErrorContains(t, err, "client shop has no set_client_state tool")

	_, _, err = startShop(t, fakemcp.NoState, &arenaconfig.ClientConfig{State: map[string]any{"page": "/"}})
	assert.ErrorContains(t, err, "client shop has no set_client_state tool")
	assert.ErrorIs(t, err, ErrMisuse)
}

func TestMCP_Serves(t *testing.T) {
	c, _, err := startShop(t, fakemcp.Full, &arenaconfig.ClientConfig{})
	require.NoError(t, err)
	assert.True(t, c.Serves("open_page"))
	assert.False(t, c.Serves("get_client_state"), "the state tools are for the test, not the agent")
	assert.False(t, c.Serves("set_client_state"))
	assert.False(t, c.Serves("other"))
	assert.False(t, c.Serves("hidden"), "the filter leaves it out")
	assert.True(t, c.HasState())
}

func TestMCP_AsksThePersona(t *testing.T) {
	c, s, err := startShop(t, fakemcp.Full, &arenaconfig.ClientConfig{})
	require.NoError(t, err)
	var asked Question
	s.BeginTurn(context.Background(), func(_ context.Context, q Question) (json.RawMessage, types.CostInfo, error) {
		asked = q
		return json.RawMessage(`{"confirm":true}`), types.CostInfo{TotalCost: 0.5}, nil
	})
	done := make(chan string, 1)
	go func() {
		res, err := run(t, s, clientTool("buy"), `{}`)
		if assert.NoError(t, err) {
			done <- string(res.Content)
		}
	}()
	select {
	case got := <-done:
		assert.JSONEq(t, `{"paid":true}`, got)
	case <-time.After(5 * time.Second):
		t.Fatal("the call and the question it asked are waiting for each other")
	}
	assert.Equal(t, "buy", asked.Tool)
	assert.Equal(t, "Pay 20 pounds?", asked.Message)
	assert.Contains(t, string(asked.Schema), "confirm")
	assert.Equal(t, true, stateOf(t, c)["paid"])
	assert.Equal(t, []types.CostInfo{{TotalCost: 0.5}}, s.Costs())
	require.Len(t, s.Events(), 2)
	assert.Equal(t, AnsweredByPersona, s.Events()[0].AnsweredBy)
	assert.Equal(t, AnsweredByClient, s.Events()[1].AnsweredBy)
}

func TestMCP_QuestionInAScriptedTurn(t *testing.T) {
	c, s, err := startShop(t, fakemcp.Full, &arenaconfig.ClientConfig{})
	require.NoError(t, err)
	s.BeginTurn(context.Background(), nil)
	res, err := run(t, s, clientTool("buy"), `{}`)
	require.NoError(t, err)
	assert.JSONEq(t, `{"paid":false}`, string(res.Content), "nobody agreed to pay")
	assert.Equal(t, false, stateOf(t, c)["paid"])
	require.ErrorIs(t, s.Err(), ErrMisuse)
	assert.ErrorContains(t, s.Err(), "buy: client shop asked the user something, but the turn is scripted")
}

// The run stopping is not the client's fault.
func TestMCP_CanceledCallIsNotMisuse(t *testing.T) {
	_, s, err := startShop(t, fakemcp.Full, &arenaconfig.ClientConfig{})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = s.Executor().Execute(ctx, clientTool("open_page"), json.RawMessage(`{}`))
	require.Error(t, err)
	assert.NotErrorIs(t, s.Err(), ErrMisuse)
}
