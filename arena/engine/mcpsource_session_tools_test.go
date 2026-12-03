package engine

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/mcpsource"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/mcp"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// A run's own MCP sources list their tools for that run's toolset and write
// nothing to the engine's registry, which every concurrent run shares. The
// run's prompt selects the tool by its raw name, and the run calls it.
func TestSessionMCPSources_ToolsReachOnlyTheRunsToolset(t *testing.T) {
	srv := newFakeSSEMCPServer(t,
		mcp.Tool{Name: "Read", Description: "Read a file", InputSchema: json.RawMessage(`{"type":"object"}`)},
		mcp.ToolCallResponse{Content: []mcp.Content{{Type: "text", Text: "file body"}}},
	)
	sourceName := registerTestSource(t, srv.URL)
	mcpReg := mcp.NewRegistry()
	t.Cleanup(func() { _ = mcpReg.Close() })

	scope := newSessionMCPSourceScope(mcpReg)
	cfg := []config.MCPServerConfig{{Name: "sandbox", Source: sourceName, Scope: string(mcpsource.ScopeSession)}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, scope.OpenAll(ctx, mcpsource.ScopeSession, "run-1", nil, nil, cfg))
	t.Cleanup(func() { _ = scope.CloseAll(mcpsource.ScopeSession, "run-1") })

	listed := scope.listedTools()
	require.Len(t, listed, 1)
	assert.Equal(t, "Read", listed[0].Name)

	engineTools := tools.NewRegistry()
	engineTools.RegisterExecutor(tools.NewMCPExecutor(mcpReg))
	eng := &Engine{toolRegistry: engineTools, promptRegistry: promptRegistryWithTools(t, "task", []string{"Read"})}
	assert.Empty(t, engineTools.GetTools(), "a run's MCP tools never reach the shared registry")

	runCtx := withSessionMCPTools(ctx, listed)
	rt := eng.buildRunTools("scenario", "run-1")
	rt.startToolset("task", nil, sessionMCPToolsFromContext(runCtx))

	require.True(t, rt.toolset().Allows("Read"), "the prompt selects the run's MCP tool")
	out, err := executeToolsetTool(tools.WithMCPRegistry(ctx, mcpReg), rt.toolset(), "Read", json.RawMessage(`{}`))
	require.NoError(t, err)
	assert.Contains(t, string(out), "file body")

	other := eng.buildRunTools("scenario", "run-2")
	other.startToolset("task", nil, nil)
	assert.False(t, other.toolset().Allows("Read"), "another run never sees this run's MCP tools")
}

// A duplex session's tool calls are run by the duplex stage on the run's
// toolset; the response collector only waits for the reply, so its executor
// runs and returns nothing.
func TestStageRunsTools_RunsNothing(t *testing.T) {
	res, err := stageRunsTools{}.Execute(context.Background(), []types.MessageToolCall{{ID: "c1", Name: "get_weather"}})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Empty(t, res.ProviderResponses)
	assert.Empty(t, res.ResultMessages)
}
