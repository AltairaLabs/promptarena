package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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

const waitingKitHead = "apiVersion: promptkit.altairalabs.ai/v1alpha1\nkind: "

func waitingKitTool(name, result string) string {
	return waitingKitHead + "Tool\nmetadata: {name: " + name + "}\nspec:\n  name: " + name +
		"\n  description: " + name + "\n  mode: mock\n  input_schema: {type: object}\n" +
		"  output_schema: {type: object}\n  mock_result: " + result + "\n"
}

// waitingKit opens a pull request, has a model review it, waits three days for
// a release approval, and then merges and has a model announce it. Without an
// approval it tells the team instead.
var waitingKit = map[string]string{
	"config.arena.yaml": waitingKitHead + `Arena
metadata: {name: waiting}
spec:
  prompt_configs:
    - {id: writer, file: writer.prompt.yaml}
  providers: [{file: mock.provider.yaml}]
  tools: [{file: open_pr.tool.yaml}, {file: merge.tool.yaml}, {file: notify.tool.yaml}, {file: report.tool.yaml}]
  scenarios: [{file: s.scenario.yaml}]
  workflow:
    version: 1
    entry: releasing
    states:
      releasing: {orchestration: composition, composition: release, terminal: true}
  compositions:
    release:
      version: 1
      output: report
      steps:
        - {id: open, kind: tool, tool: open_pr, args: {change: "${input.change}"}}
        - {id: review, kind: prompt, prompt_task: writer, input: "review", depends_on: [open]}
        - id: approval
          kind: await_event
          event: release_approved
          payload_schema: approval.json
          depends_on: [review]
          modifiers: {timeout: {seconds: 259200, on_timeout: escalate}}
        - {id: announce, kind: prompt, prompt_task: writer, input: "announce", depends_on: [approval]}
        - {id: merge, kind: tool, tool: merge, args: {by: "${approval.output.approver}"}, depends_on: [announce]}
        - {id: escalate, kind: tool, tool: notify, args: {}}
        - {id: report, kind: tool, tool: report, args: {}, depends_on: [merge, escalate]}
  defaults: {temperature: 0, max_tokens: 64}
`,
	"writer.prompt.yaml": waitingKitHead + `PromptConfig
metadata: {name: writer}
spec: {task_type: writer, version: v1.0.0, description: d, system_template: "Today is {{current_date}}."}
`,
	"mock.provider.yaml": waitingKitHead + `Provider
metadata: {name: mock}
spec:
  id: mock
  type: mock
  model: m
  pricing: {input_cost_per_1k: 1, output_cost_per_1k: 2}
`,
	"approval.json":     `{"type":"object","properties":{"approver":{"type":"string"}},"required":["approver"]}`,
	"open_pr.tool.yaml": waitingKitTool("open_pr", "{pr: 7}"),
	"merge.tool.yaml":   waitingKitTool("merge", "{merged: sam}"),
	"notify.tool.yaml":  waitingKitTool("notify", "{notified: true}"),
	"report.tool.yaml":  waitingKitTool("report", "{reported: true}"),
}

const (
	releaseTurn  = "  - {role: user, content: '{\"change\": \"c1\"}'}\n"
	approvedTurn = "  - role: external\n    after: 48h\n" +
		"    event: {name: release_approved, payload: {approver: sam}}\n"
)

// loadWaitingKit loads the kit with a scenario whose spec ends with body.
func loadWaitingKit(t *testing.T, body string) *arenaconfig.Config {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{"s.scenario.yaml": waitingKitHead +
		"Scenario\nmetadata: {name: s}\nspec:\n  id: s\n  description: d\n  " +
		strings.ReplaceAll(strings.TrimRight(body, "\n"), "\n", "\n  ") + "\n"}
	for name, content := range waitingKit {
		files[name] = content
	}
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	cfg, err := arenaconfig.LoadConfig(filepath.Join(dir, "config.arena.yaml"))
	require.NoError(t, err)
	return cfg
}

// runWaiting runs the kit's scenario and returns its runs, and what the
// provider calls cost.
func runWaiting(t *testing.T, body string) ([]*arenastore.RunResult, float64) {
	t.Helper()
	eng, err := NewEngineFromConfig(loadWaitingKit(t, body))
	require.NoError(t, err)
	t.Cleanup(func() { _ = eng.Close() })

	bus := events.NewEventBus()
	var mu sync.Mutex
	var spent float64
	bus.Subscribe(events.EventProviderCallCompleted, func(e *events.Event) {
		mu.Lock()
		defer mu.Unlock()
		spent += e.Data.(*events.ProviderCallCompletedData).Cost
	})
	eng.SetEventBus(bus)

	plan, err := eng.GenerateRunPlan(nil, nil, nil, nil)
	require.NoError(t, err)
	ids, err := eng.ExecuteRuns(context.Background(), plan, 4)
	require.NoError(t, err)
	bus.Close()

	store := eng.GetStateStore().(*arenastore.ArenaStateStore)
	var runs []*arenastore.RunResult
	for _, id := range ids {
		r, err := store.GetResult(context.Background(), id)
		require.NoError(t, err)
		runs = append(runs, r)
	}
	mu.Lock()
	defer mu.Unlock()
	return runs, spent
}

func lastReply(t *testing.T, r *arenastore.RunResult) *types.Message {
	t.Helper()
	for i := len(r.Messages) - 1; i >= 0; i-- {
		if r.Messages[i].Role == roleAssistant {
			return &r.Messages[i]
		}
	}
	t.Fatal("the run has no reply")
	return nil
}

// turnChecks returns the type of each assertion on the run's last reply, and
// whether it passed.
func turnChecks(t *testing.T, r *arenastore.RunResult) map[string]bool {
	t.Helper()
	summary, _ := lastReply(t, r).Meta["assertions"].(map[string]interface{})
	results, _ := summary["results"].([]interface{})
	out := map[string]bool{}
	for _, res := range results {
		m := res.(map[string]interface{})
		out[m["type"].(string)] = m["passed"].(bool)
	}
	return out
}

var waitingScenarios = map[string]struct {
	setup, user, external, stillWaits string
}{
	"approved": {
		user: releaseTurn,
		external: approvedTurn +
			"    assertions: [{type: composition_step_output, params: {step: merge, contains: sam}}]\n",
		stillWaits: `composition still waits for event "release_approved" (step approval)`,
	},
	"nobody answers": {
		user: releaseTurn,
		external: "  - role: external\n    after: 73h\n    assertions:\n" +
			"      - {type: composition_step_error, params: {step: approval, kind: timed_out}}\n" +
			"      - {type: composition_step_output, params: {step: escalate, contains: notified}}\n",
		stillWaits: `composition still waits for event "release_approved" (step approval)`,
	},
	"approved call": {
		setup: "approvals: {tools: [open_pr]}\n",
		user:  releaseTurn,
		external: "  - role: external\n    approve: {tool: open_pr}\n" +
			"    assertions: [{type: composition_waiting, params: {event: release_approved}}]\n" + approvedTurn,
		stillWaits: `composition still waits for approval of "open_pr"`,
	},
}

func TestWaiting_Scenarios(t *testing.T) {
	for name, tc := range waitingScenarios {
		for _, streaming := range []string{"false", "true"} {
			t.Run(name+" streaming "+streaming, func(t *testing.T) {
				runs, _ := runWaiting(t, "streaming: "+streaming+"\n"+tc.setup+"turns:\n"+tc.user+tc.external)
				require.Len(t, runs, 1)
				assert.Empty(t, runs[0].Error)
				for check, passed := range turnChecks(t, runs[0]) {
					assert.True(t, passed, check)
				}
			})
		}
	}
}

func TestWaiting_WithoutTheExternalTurn(t *testing.T) {
	for name, tc := range waitingScenarios {
		t.Run(name, func(t *testing.T) {
			runs, _ := runWaiting(t, tc.setup+"turns:\n"+tc.user)
			require.Len(t, runs, 1)
			assert.Contains(t, runs[0].Error, tc.stillWaits)
			assert.False(t, runs[0].Inconclusive, "it is a failure, not a run that could not be judged")
		})
	}
}

func TestWaiting_UnmetExpectationIsAFailure(t *testing.T) {
	runs, _ := runWaiting(t, "turns:\n"+releaseTurn+
		"  - role: external\n    event: {name: release_approved, payload: {who: sam}}\n")
	require.Len(t, runs, 1)
	assert.Contains(t, runs[0].Error, `event "release_approved" was rejected`)
	assert.False(t, runs[0].Inconclusive)
	assert.Equal(t, StopReasonExternalTurn, runs[0].StopReason)
}

func TestWaiting_EndsWaiting(t *testing.T) {
	runs, _ := runWaiting(t, "ends_waiting: true\nturns:\n"+releaseTurn)
	assert.Empty(t, runs[0].Error)

	runs, _ = runWaiting(t, "ends_waiting: true\nturns:\n"+releaseTurn+approvedTurn)
	assert.Contains(t, runs[0].Error, "ends_waiting is set, but the composition is not waiting")
	assert.False(t, runs[0].Inconclusive)
}

func TestWaiting_ExpectFailureEndsTheRun(t *testing.T) {
	runs, _ := runWaiting(t, "approvals: {tools: [open_pr]}\nturns:\n"+releaseTurn+
		"  - role: external\n    reject: {tool: open_pr, reason: too risky, expect_failure: too risky}\n")
	assert.Empty(t, runs[0].Error)
}

func TestWaiting_StillWaitingKeepsBothTurnsResults(t *testing.T) {
	runs, _ := runWaiting(t, "ends_waiting: true\nturns:\n"+
		"  - role: user\n    content: '{\"change\": \"c1\"}'\n"+
		"    assertions: [{type: composition_waiting, params: {step: approval}}]\n"+
		"  - role: external\n    after: 1h\n"+
		"    assertions: [{type: composition_step_output, params: {step: open, contains: \"7\"}}]\n"+
		"  - role: external\n    after: 1h\n"+
		"    assertions: [{type: max_length, params: {max: 9999}}]\n")
	require.Empty(t, runs[0].Error)
	assert.Equal(t, map[string]bool{
		"composition_waiting": true, "composition_step_output": true, "max_length": true},
		turnChecks(t, runs[0]))
}

func TestWaiting_ParallelTrials(t *testing.T) {
	runs, _ := runWaiting(t, "trials: 4\nturns:\n"+releaseTurn+approvedTurn)
	require.NotEmpty(t, runs)
	for _, r := range runs {
		assert.Empty(t, r.Error)
		assert.Contains(t, lastReply(t, r).Content, "reported")
	}
}

func TestWaiting_CostIsCountedOnce(t *testing.T) {
	runs, spent := runWaiting(t, "turns:\n"+releaseTurn+approvedTurn)
	require.Empty(t, runs[0].Error)
	assert.Positive(t, spent)
	assert.InDelta(t, spent, runs[0].Cost.TotalCost, 1e-9)
}

func TestWaiting_RecordsExternalTurns(t *testing.T) {
	runs, _ := runWaiting(t, "ends_waiting: true\nturns:\n"+releaseTurn+
		"  - {role: external, after: 1h}\n"+
		"  - role: external\n    event: {name: release_approved, payload: {who: sam}, expect: rejected}\n")
	require.Empty(t, runs[0].Error)
	assert.Equal(t, []interface{}{
		map[string]interface{}{"turn": 1, "after": "1h", "outcome": "resumed"},
		map[string]interface{}{"turn": 2, "event": "release_approved", "outcome": "rejected"},
	}, lastReply(t, runs[0]).Meta[externalTurnsMetaKey])

	runs, _ = runWaiting(t, "turns:\n"+releaseTurn+approvedTurn)
	assert.Equal(t, []interface{}{
		map[string]interface{}{"turn": 1, "after": "48h", "event": "release_approved", "outcome": "accepted"},
	}, lastReply(t, runs[0]).Meta[externalTurnsMetaKey])
}

// keyedMocks answers as the static mock does, and keeps the calls' origins.
type keyedMocks struct {
	tools.MockStaticExecutor
	mu      sync.Mutex
	origins map[string]tools.CallOrigin // by tool
}

func (k *keyedMocks) ExecuteCallAsync(
	ctx context.Context, d *tools.ToolDescriptor, call tools.ToolCall,
) (*tools.ToolExecutionResult, error) {
	k.mu.Lock()
	k.origins[d.Name] = call.Origin
	k.mu.Unlock()
	return k.MockStaticExecutor.ExecuteCallAsync(ctx, d, call)
}

func TestWaiting_ApprovedCallKeepsItsKey(t *testing.T) {
	eng, err := NewEngineFromConfig(loadWaitingKit(t, "approvals: {tools: [merge]}\nturns:\n"+
		releaseTurn+approvedTurn+"  - {role: external, approve: {tool: merge}}\n"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = eng.Close() })
	mocks := &keyedMocks{origins: map[string]tools.CallOrigin{}}
	eng.toolRegistry.RegisterExecutor(mocks)
	plan, err := eng.GenerateRunPlan(nil, nil, nil, nil)
	require.NoError(t, err)

	_, err = eng.ExecuteRuns(context.Background(), plan, 1)

	require.NoError(t, err)
	for _, tool := range []string{"open_pr", "merge"} { // merge is approved
		origin := mocks.origins[tool]
		assert.Contains(t, origin.CallKey, origin.StepAttempt+"/call-", tool)
	}
	assert.Contains(t, mocks.origins["merge"].StepAttempt, "/merge#1")
}

func TestRun_RefusesDurable(t *testing.T) {
	cfg := loadWaitingKit(t, "turns:\n"+releaseTurn)
	durable := true
	cfg.RunCompositions()["release"].Durable = &durable

	_, err := NewEngineFromConfig(cfg)

	assert.ErrorContains(t, err,
		`compositions["release"]: durable: true is not supported by promptarena run`)
}

func TestEstimatePlan_ExternalTurnIsNoExchange(t *testing.T) {
	eng, err := NewEngineFromConfig(loadWaitingKit(t, "turns:\n"+releaseTurn+approvedTurn))
	require.NoError(t, err)
	t.Cleanup(func() { _ = eng.Close() })
	assert.Equal(t, 1, estimate(t, eng).Exchanges)
}

func TestExecuteConversationStream_ExternalTurn(t *testing.T) {
	stream := func(body string) (last ConversationStreamChunk) {
		eng, err := NewEngineFromConfig(loadWaitingKit(t, body))
		require.NoError(t, err)
		t.Cleanup(func() { _ = eng.Close() })
		eng.conversationExecutor = &streamedConversations{ConversationExecutor: eng.conversationExecutor, last: &last}
		plan, err := eng.GenerateRunPlan(nil, nil, nil, nil)
		require.NoError(t, err)
		_, err = eng.ExecuteRuns(context.Background(), plan, 1)
		require.NoError(t, err)
		return last
	}

	done := stream("turns:\n" + releaseTurn + approvedTurn)
	require.NoError(t, done.Error)
	require.NotNil(t, done.Result)
	assert.Empty(t, done.Result.Error)
	require.NotEmpty(t, done.Result.Messages)
	assert.Contains(t, done.Result.Messages[len(done.Result.Messages)-1].Content, "reported")

	waits := stream("turns:\n" + releaseTurn)
	assert.True(t, waits.Result.Failed)
	assert.Contains(t, waits.Result.Error, "composition still waits")

	refused := stream("turns:\n" + releaseTurn + "  - role: external\n    event: {name: nope}\n")
	assert.ErrorContains(t, refused.Error, `event "nope"`)
}

// streamedConversations runs each conversation on the streaming path and keeps
// the last chunk.
type streamedConversations struct {
	ConversationExecutor
	last *ConversationStreamChunk
}

func (s *streamedConversations) ExecuteConversation(ctx context.Context, req ConversationRequest) *ConversationResult {
	chunks, err := s.ExecuteConversationStream(ctx, req)
	if err != nil {
		return &ConversationResult{Failed: true, Error: err.Error()}
	}
	for c := range chunks {
		*s.last = c
	}
	return s.last.Result
}

// Sign-off that comes too late, twice, or from a second person is tested on a
// composition that has finished, and the turn's assertions are still judged.
func TestWaiting_EventsAfterTheEnd(t *testing.T) {
	approved := "  - role: external\n    event: {name: release_approved, id: d1, payload: {approver: sam}}\n"
	refused := "  - role: external\n    event: {name: release_approved, payload: {approver: kim}, expect: rejected}\n"
	for name, tc := range map[string]struct{ turns, step string }{
		"too late":        {"  - {role: external, after: 73h}\n" + refused, "escalate"},
		"second approver": {approved + refused, "merge"},
		"repeated":        {approved + approved, "merge"},
	} {
		t.Run(name, func(t *testing.T) {
			runs, _ := runWaiting(t, "turns:\n"+releaseTurn+tc.turns+
				"    assertions: [{type: composition_step_output, params: {step: "+tc.step+", contains: d}}]\n")
			require.Empty(t, runs[0].Error)
			assert.Equal(t, map[string]bool{"composition_step_output": true}, turnChecks(t, runs[0]))
		})
	}
}
