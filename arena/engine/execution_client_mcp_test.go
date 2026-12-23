package engine

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/internal/fakemcp"
	"github.com/AltairaLabs/promptarena/v2/arena/mcpsource"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"

	"github.com/AltairaLabs/PromptKit/runtime/v2/mcp"
)

// shopFiles makes the kit's two tools ones the fake shop has, and lists the
// shop as a client. With log, each process adds a line to it as it starts.
func shopFiles(variant, log string) map[string]string {
	entry := fmt.Sprintf("{name: shop, command: %q, env: {%s: %s}}", os.Args[0], fakemcp.Env, variant)
	if log != "" {
		entry = fmt.Sprintf("{name: shop, command: sh, args: [-c, %q], env: {%s: %s}}",
			fmt.Sprintf("echo start >> '%s'; '%s'; echo stop >> '%s'", log, os.Args[0], log), fakemcp.Env, variant)
	}
	return map[string]string{
		"+config":                 "  clients:\n    - " + entry + "\n",
		"get_location.tool.yaml":  clientKitTool("open_page", "  output_schema: {type: object, required: [page]}\n  mock_result: {page: mock}\n"),
		"ask_questions.tool.yaml": clientKitTool("buy", "  output_schema: {type: object, required: [paid]}\n"),
		"shop.prompt.yaml": clientKitHead + "PromptConfig\nmetadata: {name: shop}\nspec:\n  task_type: shop\n  version: v1.0.0\n" +
			"  description: d\n  system_template: You run a shop.\n  allowed_tools: [open_page, buy, get_client_state]\n",
	}
}

const (
	useShop    = "  client: {use: shop, state: {page: /home}}\n"
	callOpen   = "        tool_calls: [{name: open_page, arguments: {path: /cart}}]\n"
	callBuy    = "        tool_calls: [{name: buy, arguments: {}}]\n"
	oneMessage = "  turns:\n    - {role: user, content: open my cart}\n"
)

func TestClientMCP_ServesTheProjectsTools(t *testing.T) {
	eng := clientKit(t, useShop+oneMessage+`  conversation_assertions:
    - {type: client_state, params: {path: page, equals: /cart}}
`, "      1:\n"+callOpen+"      2: done\n", shopFiles(fakemcp.Full, ""))
	r := runClientKit(t, eng, 1)[0]
	require.Empty(t, r.Error)
	got := toolResults(r)
	require.Len(t, got, 1)
	assert.JSONEq(t, `{"page":"/cart"}`, got[0])
	require.Len(t, r.ConversationAssertions.Results, 1)
	assert.True(t, r.ConversationAssertions.Results[0].Passed, r.ConversationAssertions.Results[0].Message)
	assert.Equal(t, map[string]any{"page": "/cart"}, r.Client.State)
}

// The agent is offered the project's tools and none of the server's, even one
// the prompt names.
func TestClientMCP_ServerToolsAreNotOffered(t *testing.T) {
	eng := clientKit(t, useShop+`  turns:
    - role: user
      content: open my cart
      assertions:
        - {type: tools_offered, params: {tool_names: [open_page, buy]}}
        - {type: tools_offered, params: {tool_names: [get_client_state], max_score: 0}}
        - {type: tools_offered, params: {tool_names: [screenshot], max_score: 0}}
`, "      1: hello\n", shopFiles(fakemcp.Full, ""))
	r := runClientKit(t, eng, 1)[0]
	require.Empty(t, r.Error)
	checked, _ := r.Messages[len(r.Messages)-1].Meta["assertions"].(map[string]any)
	assert.EqualValues(t, 3, checked["total"])
	assert.Equal(t, true, checked["passed"])
	for _, name := range eng.toolRegistry.List() {
		assert.Contains(t, []string{"open_page", "buy"}, name)
	}
}

func TestClientMCP_PersonaConfirms(t *testing.T) {
	onBothPaths(t, func(t *testing.T, streaming string) {
		ps, files := startPersona(t, func(r *personaRequest) (string, int) {
			if r.asksTool() {
				return `{"confirm": true}`, http.StatusOK
			}
			return "Please buy it.", http.StatusOK
		})
		for name, body := range shopFiles(fakemcp.Full, "") {
			files[name] = body
		}
		eng := clientKit(t, useShop+streaming+buyerTurn, "      1:\n"+callBuy+"      2: Paid.\n", files)
		r := runClientKit(t, eng, 1)[0]
		require.Empty(t, r.Error)
		assert.JSONEq(t, `{"paid":true}`, toolResults(r)[0])
		assert.Equal(t, true, r.Client.State["paid"])
		require.Len(t, ps.requests, 2)
		assert.Contains(t, ps.requests[1].text("user"), "Pay 20 pounds?")
	})
}

func TestClientMCP_Failures(t *testing.T) {
	for name, tc := range map[string]struct {
		variant, spec, agent, want string
		inconclusive               bool
	}{
		"question in a scripted turn": {fakemcp.Full, useShop + oneMessage, "      1:\n" + callBuy + "      2: ok\n",
			"buy: client shop asked the user something, but the turn is scripted", false},
		"no way to set the state": {fakemcp.NoState, useShop + oneMessage, "      1: ok\n",
			"client shop has no set_client_state tool", false},
		"client_state without it": {fakemcp.NoState, "  client: {use: shop}\n  turns:\n" +
			"    - {role: user, content: hi, client_state: {page: /}}\n", "      1: ok\n",
			"client shop has no set_client_state tool", false},
		"server that will not start": {"", useShop + oneMessage, "      1: ok\n", "open client shop", true},
	} {
		t.Run(name, func(t *testing.T) {
			files := shopFiles(tc.variant, "")
			if tc.variant == "" {
				files["+config"] = "  clients:\n    - {name: shop, command: /no/such/program}\n"
			}
			r := runClientKit(t, clientKit(t, tc.spec, tc.agent, files), 1)[0]
			assert.Contains(t, r.Error, tc.want)
			assert.Equal(t, tc.inconclusive, r.Inconclusive)
		})
	}
}

// A check on state the server does not give can't be made, so it is not a fail.
func TestClientMCP_StateCheckWithoutStateTool(t *testing.T) {
	eng := clientKit(t, "  client: {use: shop}\n"+oneMessage+
		"  conversation_assertions: [{type: client_state, params: {path: page, equals: /cart}}]\n",
		"      1: ok\n", shopFiles(fakemcp.NoState, ""))
	r := runClientKit(t, eng, 1)[0]
	assert.True(t, r.Inconclusive)
	assert.Contains(t, fmt.Sprint(r.ConversationAssertions.Results), "client shop has no get_client_state tool")
}

// Each run has a server of its own, ended however the run ends.
func TestClientMCP_OneServerPerRun(t *testing.T) {
	log := t.TempDir() + "/log"
	eng := clientKit(t, useShop+"  turns:\n    - {role: user, content: hi}\n"+
		"    - {role: user, content: go, client_state: {page: /offers}, assertions: "+
		"[{type: client_state, params: {path: page, equals: /elsewhere}}]}\n",
		"      1:\n"+callOpen+"      2: ok\n      3: ok\n", shopFiles(fakemcp.Full, log))
	plan := &RunPlan{}
	const n = 3
	for i := range n {
		plan.Combinations = append(plan.Combinations,
			RunCombination{Region: "default", ScenarioID: "s", ProviderID: "agent", TrialIndex: i})
	}
	ids, err := eng.ExecuteRuns(context.Background(), plan, n)
	require.NoError(t, err)
	for _, id := range ids {
		r, err := eng.GetStateStore().(*statestore.ArenaStateStore).GetResult(context.Background(), id)
		require.NoError(t, err)
		assert.Contains(t, r.Error, "client_state", "every run fails its check")
		require.NotNil(t, r.Client)
		assert.Equal(t, map[string]any{"page": "/offers"}, r.Client.State)
	}
	lines := func(word string) int {
		data, err := os.ReadFile(log)
		require.NoError(t, err)
		return strings.Count(string(data), word)
	}
	assert.Equal(t, n, lines("start"))
	assert.Eventually(t, func() bool { return lines("stop") == n }, 5*time.Second, 20*time.Millisecond)
}

// openedShop is a source, as docker is, that serves the given server.
type openedShop struct {
	url    string
	args   map[string]any
	closed *atomic.Int32
}

func (s *openedShop) Open(_ context.Context, args map[string]any) (mcpsource.MCPConn, io.Closer, error) {
	s.args = args
	return mcpsource.MCPConn{URL: s.url}, closerFunc(func() error { s.closed.Add(1); return nil }), nil
}

func TestClientMCP_Source(t *testing.T) {
	srv := newFakeSSEMCPServer(t, mcp.Tool{Name: "open_page"},
		mcp.ToolCallResponse{Content: []mcp.Content{{Type: "text", Text: `{"page":"/from-source"}`}}})
	src := &openedShop{url: srv.URL, closed: &atomic.Int32{}}
	mcpsource.RegisterMCPSource("client-test-source", src)
	files := shopFiles(fakemcp.Full, "")
	files["+config"] = "  clients:\n    - {name: shop, source: client-test-source, source_args: {image: \"shop:{{scenario.tag}}\"}}\n"
	eng := clientKit(t, "  client: {use: shop}\n  variables: {tag: v2}\n"+oneMessage, "      1:\n"+callOpen+"      2: ok\n", files)
	r := runClientKit(t, eng, 1)[0]
	require.Empty(t, r.Error)
	assert.JSONEq(t, `{"page":"/from-source"}`, toolResults(r)[0])
	assert.Equal(t, "shop:v2", src.args["image"], "scenario variables are filled in, as for mcp_servers")
	assert.EqualValues(t, 1, src.closed.Load())
}

// The question arrives before any run can answer it. It used to crash.
func TestClientMCP_ServerThatAsksWhileStarting(t *testing.T) {
	eng := clientKit(t, useShop+oneMessage, "      1:\n"+callOpen+"      2: ok\n", shopFiles(fakemcp.AsksEarly, ""))
	r := runClientKit(t, eng, 1)[0]
	require.Empty(t, r.Error)
	assert.JSONEq(t, `{"page":"/cart"}`, toolResults(r)[0])
}

func TestClientMCP_ServerWithoutTools(t *testing.T) {
	eng := clientKit(t, "  client: {use: shop}\n"+oneMessage, "      1:\n"+callOpen+"      2: ok\n", shopFiles(fakemcp.NoTools, ""))
	r := runClientKit(t, eng, 1)[0]
	assert.Contains(t, r.Error, "client shop has no tools")
}
