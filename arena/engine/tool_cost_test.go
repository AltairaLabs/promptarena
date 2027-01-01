package engine

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	arenastore "github.com/AltairaLabs/promptarena/v2/arena/statestore"
)

const callCost = 0.5

// pricedMocks answers as the static mock does, and each call costs callCost.
type pricedMocks struct {
	tools.MockStaticExecutor
	mu    sync.Mutex
	calls int
}

func (k *pricedMocks) ExecuteCallAsync(
	ctx context.Context, d *tools.ToolDescriptor, call tools.ToolCall,
) (*tools.ToolExecutionResult, error) {
	res, err := k.MockStaticExecutor.ExecuteCallAsync(ctx, d, call)
	if res != nil {
		k.mu.Lock()
		k.calls++
		k.mu.Unlock()
		res.Cost = &types.CostInfo{TotalCost: callCost, InputTokens: 7}
	}
	return res, err
}

func runPriced(t *testing.T, cfg *arenaconfig.Config) (r *arenastore.RunResult, model float64, calls int) {
	t.Helper()
	eng, err := NewEngineFromConfig(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = eng.Close() })
	mocks := &pricedMocks{}
	eng.toolRegistry.RegisterExecutor(mocks)
	bus := events.NewEventBus()
	var mu sync.Mutex
	bus.Subscribe(events.EventProviderCallCompleted, func(e *events.Event) {
		mu.Lock()
		defer mu.Unlock()
		model += e.Data.(*events.ProviderCallCompletedData).Cost
	})
	eng.SetEventBus(bus)
	plan, err := eng.GenerateRunPlan(nil, nil, nil, nil)
	require.NoError(t, err)
	ids, err := eng.ExecuteRuns(context.Background(), plan, 1)
	require.NoError(t, err)
	bus.Close()
	r, err = eng.GetStateStore().(*arenastore.ArenaStateStore).GetResult(context.Background(), ids[0])
	require.NoError(t, err)
	mu.Lock()
	defer mu.Unlock()
	return r, model, mocks.calls
}

const budgetCheck = "conversation_assertions: [{type: cost_budget, params: {max_cost_usd: 100}}]\n"

func checkTotal(t *testing.T, r *arenastore.RunResult, model float64, calls, wantCalls int) {
	t.Helper()
	assert.Equal(t, wantCalls, calls)
	assert.Positive(t, model)
	want := model + callCost*float64(calls)
	assert.InDelta(t, want, r.Cost.TotalCost, 1e-9)
	require.Len(t, r.ConversationAssertions.Results, 1)
	value, ok := r.ConversationAssertions.Results[0].Details["value"].(map[string]any)
	require.True(t, ok)
	assert.InDelta(t, want, value["total_cost_usd"], 1e-9, "cost_budget")
}

func chatKit(t *testing.T, body string) *arenaconfig.Config {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"config.arena.yaml": waitingKitHead + `Arena
metadata: {name: chat}
spec:
  prompt_configs: [{id: writer, file: writer.prompt.yaml}]
  providers: [{file: mock.provider.yaml}]
  tools: [{file: open_pr.tool.yaml}]
  scenarios: [{file: s.scenario.yaml}]
  defaults: {temperature: 0, max_tokens: 64}
`,
		"writer.prompt.yaml": waitingKitHead + `PromptConfig
metadata: {name: writer}
spec: {task_type: writer, version: v1.0.0, description: d, system_template: "Be brief.", allowed_tools: [open_pr]}
`,
		"mock.provider.yaml": waitingKit["mock.provider.yaml"] + "  additional_config: {mock_config: m.yaml}\n",
		"m.yaml": `scenarios:
  s:
    turns:
      1:
        response: "asking"
        tool_calls: [{name: open_pr, arguments: {}}]
      2: "done"
      3: "bye"
`,
		"open_pr.tool.yaml": waitingKit["open_pr.tool.yaml"],
		"s.scenario.yaml":   waitingKitHead + "Scenario\nmetadata: {name: s}\nspec:\n  id: s\n  task_type: writer\n  description: d\n" + body,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	cfg, err := arenaconfig.LoadConfig(filepath.Join(dir, "config.arena.yaml"))
	require.NoError(t, err)
	return cfg
}

func TestToolCost_CountedOnce(t *testing.T) {
	for mode, streaming := range map[string]string{"blocking": "", "streaming": "streaming: true\n"} {
		t.Run("composition "+mode, func(t *testing.T) {
			r, model, calls := runPriced(t, loadWaitingKit(t, streaming+"turns:\n"+releaseTurn+approvedTurn+budgetCheck))
			require.Empty(t, r.Error)
			checkTotal(t, r, model, calls, 3)
		})
		t.Run("failed composition "+mode, func(t *testing.T) {
			r, model, calls := runPriced(t, loadWaitingKit(t, streaming+
				"tool_policy: {max_cost_usd: 0.50001}\nturns:\n"+failingTurn("cost budget exceeded")+budgetCheck))
			require.Empty(t, r.Error)
			checkTotal(t, r, model, calls, 1)
		})
		t.Run("chat "+mode, func(t *testing.T) {
			body := "  turns:\n    - {role: user, content: hi}\n    - {role: user, content: thanks}\n  " + budgetCheck
			if streaming != "" {
				body = "  " + streaming + body
			}
			r, model, calls := runPriced(t, chatKit(t, body))
			require.Empty(t, r.Error)
			onTool := 0
			for i := range r.Messages {
				if r.Messages[i].Role == "tool" && r.Messages[i].CostInfo != nil {
					onTool++
				}
			}
			assert.Equal(t, calls, onTool, "tool messages with a cost")
			checkTotal(t, r, model, calls, 1)
		})
	}
}
