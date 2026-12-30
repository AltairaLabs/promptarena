package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	gosdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
)

func addMCPTool(s *gosdk.Server, name string) {
	gosdk.AddTool(s, &gosdk.Tool{Name: name},
		func(context.Context, *gosdk.CallToolRequest, struct{}) (*gosdk.CallToolResult, any, error) {
			return &gosdk.CallToolResult{Content: []gosdk.Content{&gosdk.TextContent{Text: name + " ran"}}}, nil, nil
		})
}

// changingMCPEngine is an engine on one live MCP server, "repo", that lists
// first and hides secret, with a prompt that takes all of its tools.
func changingMCPEngine(t *testing.T) (*Engine, *gosdk.Server) {
	t.Helper()
	server := gosdk.NewServer(&gosdk.Implementation{Name: "repo", Version: "1"}, nil)
	addMCPTool(server, "first")
	srv := httptest.NewServer(gosdk.NewStreamableHTTPHandler(func(*http.Request) *gosdk.Server { return server }, nil))
	t.Cleanup(srv.Close)

	cfg := &arenaconfig.Config{
		MCPServers: []config.MCPServerConfig{{
			Name: "repo", URL: srv.URL, Transport: "streamable-http",
			ToolFilter: &config.MCPToolFilter{Blocklist: []string{"secret"}},
		}},
		LoadedProviders: map[string]*config.Provider{"mock": {ID: "mock", Type: "mock", Model: "m"}},
		LoadedPromptConfigs: map[string]*arenaconfig.PromptConfigData{"dev": {
			TaskType: "dev",
			Config: &prompt.Config{Spec: prompt.Spec{
				TaskType: "dev", Version: "1.0.0", SystemTemplate: "Work.", AllowedTools: []string{"mcp__repo__*"},
			}},
		}},
	}
	e, err := NewEngineFromConfig(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = e.Close() })
	return e, server
}

// changes collects a run's mcp.tools.changed events.
func changes(t *testing.T) (*events.Emitter, chan *events.MCPToolsChangedData) {
	t.Helper()
	bus := events.NewEventBus()
	t.Cleanup(bus.Close)
	got := make(chan *events.MCPToolsChangedData, 8)
	bus.Subscribe(events.EventMCPToolsChanged, func(ev *events.Event) {
		got <- ev.Data.(*events.MCPToolsChangedData)
	})
	return events.NewEmitter(bus, "run", "run", "conv"), got
}

func nextChange(t *testing.T, got chan *events.MCPToolsChangedData) *events.MCPToolsChangedData {
	t.Helper()
	select {
	case d := <-got:
		return d
	case <-time.After(5 * time.Second):
		t.Fatal("no mcp.tools.changed published")
		return nil
	}
}

func startRun(e *Engine, emitter *events.Emitter) (rt *runTools, done func()) {
	rt = e.buildRunTools("sc", "run")
	done = e.watchMCPTools(rt, emitter)
	rt.startToolset("dev", nil, nil)
	return rt, done
}

func offered(rt *runTools, name string) bool { return rt.toolset().Allows(name) }

// A server that changes its tools while a run is going does not change that
// run's tools. The run says so, and a run that starts afterwards gets the new
// list (#584).
func TestMCPToolsChanged_HeldForTheRunAndGivenToTheNext(t *testing.T) {
	e, server := changingMCPEngine(t)
	emitter, got := changes(t)
	rt, done := startRun(e, emitter)
	defer done()
	require.True(t, offered(rt, "mcp__repo__first"))

	addMCPTool(server, "second")
	d := nextChange(t, got)
	assert.Equal(t, "repo", d.Server)
	assert.Equal(t, []string{"mcp__repo__second"}, d.Added)
	assert.Equal(t, []string{"mcp__repo__second"}, d.GlobAdmitted)
	assert.Empty(t, d.Removed)

	server.RemoveTools("first")
	d = nextChange(t, got)
	assert.Equal(t, []string{"mcp__repo__first"}, d.Removed)

	rt.recompute() // as an activated skill does
	assert.True(t, offered(rt, "mcp__repo__first"), "the run keeps the tools it started with")
	assert.False(t, offered(rt, "mcp__repo__second"))

	later, laterDone := startRun(e, emitter)
	defer laterDone()
	assert.False(t, offered(later, "mcp__repo__first"))
	assert.True(t, offered(later, "mcp__repo__second"))
}

// A tool the server removed stays offered to the run, but a call to it fails
// instead of running.
func TestMCPToolsChanged_CallToARemovedToolFails(t *testing.T) {
	e, server := changingMCPEngine(t)
	emitter, got := changes(t)
	rt, done := startRun(e, emitter)
	defer done()
	entry, ok := rt.toolset().Lookup("mcp__repo__first")
	require.True(t, ok)
	exec, ok := rt.toolset().Catalog().Executor(entry.Descriptor.Mode)
	require.True(t, ok)

	out, err := exec.Execute(t.Context(), entry.Descriptor, []byte(`{}`))
	require.NoError(t, err)
	assert.Contains(t, string(out), "first ran")

	server.RemoveTools("first")
	nextChange(t, got)
	_, err = exec.Execute(t.Context(), entry.Descriptor, []byte(`{}`))
	assert.ErrorContains(t, err, "first")
}

// A tool the server's tool_filter hides is not a change, and a finished run
// hears of none.
func TestMCPToolsChanged_FilteredToolsAndFinishedRunsAreSilent(t *testing.T) {
	e, server := changingMCPEngine(t)
	emitter, got := changes(t)
	finishedEmitter, finished := changes(t)
	_, done := startRun(e, emitter)
	defer done()
	_, finish := startRun(e, finishedEmitter)
	finish()

	addMCPTool(server, "secret")
	addMCPTool(server, "second") // the next event is this one's
	d := nextChange(t, got)
	assert.Equal(t, []string{"mcp__repo__second"}, d.Added)
	assert.Empty(t, finished)
}
