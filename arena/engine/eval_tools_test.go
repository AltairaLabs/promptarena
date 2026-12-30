package engine

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/assertions"
	"github.com/AltairaLabs/promptarena/v2/arena/mcpsource"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"
	"github.com/AltairaLabs/promptarena/v2/arena/turnexecutors"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/mcp"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

func mockTool(name, result string) *tools.ToolDescriptor {
	return &tools.ToolDescriptor{
		Name: name, Description: name, Mode: "mock",
		InputSchema: json.RawMessage(`{"type":"object"}`), OutputSchema: json.RawMessage(`{"type":"string"}`),
		MockResult: json.RawMessage(`"` + result + `"`),
	}
}

// A tool_exec check at the end of a run calls the tool of the run's own
// sandbox, not a tool of the same name the kit mocks, and it can still call
// the kit's other tools (#630).
func TestExecuteRun_ToolExecCallsTheRunsSandboxTool(t *testing.T) {
	srv := newFakeSSEMCPServer(t,
		mcp.Tool{Name: "run_tests", Description: "Run the tests", InputSchema: json.RawMessage(`{"type":"object"}`)},
		mcp.ToolCallResponse{Content: []mcp.Content{{Type: "text", Text: "sandbox: 3 passed"}}},
	)
	mcpReg := mcp.NewRegistry()
	t.Cleanup(func() { _ = mcpReg.Close() })

	reg := tools.NewRegistry()
	reg.RegisterExecutor(tools.NewMCPExecutor(mcpReg))
	require.NoError(t, reg.Register(mockTool("run_tests", "mocked")))
	require.NoError(t, reg.Register(mockTool("lint", "lint clean")))

	provReg := providers.NewRegistry()
	provReg.Register(mock.NewProvider("mock", "m", false))

	orch := NewEvalOrchestrator(evals.NewEvalTypeRegistry(), nil, false, nil, "")
	orch.SetMetadata(map[string]any{"tool_registry": reg})
	scripted := turnexecutors.NewScriptedExecutor(turnexecutors.NewPipelineExecutor(reg, nil))
	store := statestore.NewArenaStateStore()

	check := func(tool, pattern string) assertions.AssertionConfig {
		return assertions.AssertionConfig{
			Type: "tool_exec", Params: map[string]any{"tool": tool, "success_pattern": pattern},
		}
	}
	e := &Engine{
		config: &arenaconfig.Config{},
		scenarios: map[string]*arenaconfig.Scenario{"sc": {
			ID: "sc", TaskType: "task",
			Turns: []arenaconfig.TurnDefinition{{Role: "user", Content: "go"}},
			ConversationAssertions: []assertions.AssertionConfig{
				check("run_tests", "sandbox: 3 passed"), check("lint", "lint clean"),
			},
		}},
		providerRegistry:     provReg,
		stateStore:           store,
		conversationExecutor: NewDefaultConversationExecutor(scripted, nil, nil, nil, orch),
		toolRegistry:         reg,
		mcpRegistry:          mcpReg,
		mcpSourceScope:       newMCPSourceScopeWithTools(mcpReg, reg),
		mcpConfig: []config.MCPServerConfig{{
			Name: "sandbox", Source: registerTestSource(t, srv.URL), Scope: string(mcpsource.ScopeSession),
		}},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	runID, err := e.executeRun(ctx, RunCombination{ScenarioID: "sc", ProviderID: "mock"}, "2026-01-01T00-00-00Z-0001")
	require.NoError(t, err)

	result, err := store.GetResult(ctx, runID)
	require.NoError(t, err)
	require.Empty(t, result.Error)
	got := result.ConversationAssertions.Results
	require.Len(t, got, 2)
	assert.True(t, got[0].Passed, "run_tests: %s", got[0].Message)
	assert.True(t, got[1].Passed, "lint: %s", got[1].Message)
	assert.Len(t, srv.recordedCalls(), 1, "the check reached the sandbox once")

	assert.Equal(t, "mock", reg.Get("run_tests").Mode, "the shared registry keeps the kit's tool")
}

// Session hooks and evals get the run's registry when its sources listed
// tools, and the shared one otherwise.
func TestWithRunEvalTools_SharedRegistryUnlessTheRunHasTools(t *testing.T) {
	shared := tools.NewRegistry()
	e := &Engine{toolRegistry: shared}

	plain := e.withRunEvalTools(context.Background())
	assert.Same(t, shared, e.sessionEventMetadata(plain, "")["tool_registry"])

	own := withSessionMCPTools(context.Background(), []*tools.ToolDescriptor{mockTool("run_tests", "own")})
	reg, ok := e.sessionEventMetadata(e.withRunEvalTools(own), "")["tool_registry"].(*tools.Registry)
	require.True(t, ok)
	assert.Equal(t, []string{"run_tests"}, reg.List())
	assert.Empty(t, shared.List())
}
