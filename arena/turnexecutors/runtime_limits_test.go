package turnexecutors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/capability"
	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
	"github.com/AltairaLabs/PromptKit/runtime/v2/packspec"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/toolset"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

// roundsProvider asks for the echo tool on its first toolRounds rounds and then
// answers. toolRounds < 0 asks for it on every round, so only a limit ends the
// loop.
type roundsProvider struct {
	*mock.ToolProvider
	toolRounds int
	rounds     atomic.Int64
}

func newRoundsProvider(toolRounds int) *roundsProvider {
	return &roundsProvider{ToolProvider: mock.NewToolProvider("rounds", "m", false, nil), toolRounds: toolRounds}
}

func (p *roundsProvider) SupportsStreaming() bool { return false }

func (p *roundsProvider) PredictWithTools(
	_ context.Context, _ providers.PredictionRequest, offered providers.ProviderTools, _ string,
) (providers.PredictionResponse, []types.MessageToolCall, error) {
	if offered == nil {
		return providers.PredictionResponse{Content: "done"}, nil, nil
	}
	n := p.rounds.Add(1)
	if p.toolRounds >= 0 && int(n) > p.toolRounds {
		return providers.PredictionResponse{Content: "done"}, nil, nil
	}
	calls := []types.MessageToolCall{{
		ID: fmt.Sprintf("c%d", n), Name: "echo", Args: json.RawMessage(fmt.Sprintf(`{"n":%d}`, n)),
	}}
	return providers.PredictionResponse{ToolCalls: calls}, calls, nil
}

// limitsFixture is a prompt "a" that allows the echo tool, with a pack
// tool_policy.max_rounds of packMaxRounds, and the tool plumbing around it.
type limitsFixture struct {
	reg      *prompt.Registry
	executor *PipelineExecutor
	catalog  *toolset.Catalog
}

func newLimitsFixture(t *testing.T, packMaxRounds int) *limitsFixture {
	t.Helper()
	reg := prompt.NewRegistryWithRepository(&stubPromptRepository{})
	spec := prompt.Spec{TaskType: "a", SystemTemplate: "You are a helpful assistant.", AllowedTools: []string{"echo"}}
	if packMaxRounds > 0 {
		spec.ToolPolicy = &prompt.ToolPolicyPack{MaxRounds: packspec.Ptr(packMaxRounds)}
	}
	require.NoError(t, reg.RegisterConfig("a", &prompt.Config{Spec: spec}))

	toolReg := tools.NewRegistry()
	require.NoError(t, toolReg.Register(&tools.ToolDescriptor{
		Name: "echo", Description: "echoes args", Mode: "echo", InputSchema: []byte(`{"type":"object"}`),
	}))
	toolReg.RegisterExecutor(&echoExecutor{})

	cat, err := toolset.NewCatalog(toolset.Sources{
		PackTools: []*tools.ToolDescriptor{{
			Name: "echo", Description: "echoes args", Mode: "echo", InputSchema: []byte(`{"type":"object"}`),
		}},
		Executors: []tools.Executor{&echoExecutor{}},
	})
	require.NoError(t, err)
	return &limitsFixture{reg: reg, executor: NewPipelineExecutor(toolReg, nil), catalog: cat}
}

// runTurn runs one turn of prompt "a" on prov under sc and returns the error.
func (f *limitsFixture) runTurn(t *testing.T, prov providers.Provider, sc *arenaconfig.Scenario) error {
	t.Helper()
	ts := toolset.NewSessionToolset(f.catalog, toolset.Inputs{View: capability.SessionView{PromptTools: []string{"echo"}}})
	req := &TurnRequest{
		Provider: prov, Scenario: sc, TaskType: "a", PromptRegistry: f.reg, Toolset: ts, BaseDir: t.TempDir(),
	}
	pl, err := f.executor.buildStagePipeline(req, map[string]string{})
	require.NoError(t, err)
	_, err = pl.ExecuteSync(context.Background(), stage.NewMessageElement(&types.Message{Role: "user", Content: "go"}))
	return err
}

// RFC 0020: a prompt's tool_policy.max_rounds is a deprecated pack cap. With no
// scenario limits it limits nothing, so a turn that needs 3 tool rounds runs
// them all.
func TestPackMaxRoundsIsIgnored(t *testing.T) {
	f := newLimitsFixture(t, 1)
	prov := newRoundsProvider(3)
	err := f.runTurn(t, prov, &arenaconfig.Scenario{ID: "s", TaskType: "a"})
	require.NoError(t, err)
	assert.EqualValues(t, 4, prov.rounds.Load(), "3 tool rounds, then the answer")
}

// With limits.use_pack_limits the pack's cap narrows the host's limit: here 1
// round, below the host's max_rounds of 5.
func TestPackMaxRoundsHonouredWithUsePackLimits(t *testing.T) {
	f := newLimitsFixture(t, 1)
	prov := newRoundsProvider(3)
	sc := &arenaconfig.Scenario{ID: "s", TaskType: "a", Limits: &arenaconfig.RunLimits{MaxRounds: 5, UsePackLimits: true}}
	err := f.runTurn(t, prov, sc)
	require.Error(t, err)
	assert.True(t, errors.Is(err, limits.ErrBudgetExhausted), "got %v", err)
	assert.EqualValues(t, 1, prov.rounds.Load())
}

// The scenario's own max_rounds bounds the tool loop.
func TestScenarioMaxRoundsBoundsToolLoop(t *testing.T) {
	f := newLimitsFixture(t, 0)
	prov := newRoundsProvider(-1)
	sc := &arenaconfig.Scenario{ID: "s", TaskType: "a", Limits: &arenaconfig.RunLimits{MaxRounds: 4}}
	err := f.runTurn(t, prov, sc)
	require.Error(t, err)
	assert.True(t, errors.Is(err, limits.ErrBudgetExhausted), "got %v", err)
	assert.EqualValues(t, 4, prov.rounds.Load())
}

// An agent step's limit is its own: agent_step_max_rounds above max_rounds lets
// a composition agent step run more rounds than the tool loop's limit. That
// holds only if Arena hands the composition executor the host policy as it is,
// not already capped at max_rounds.
func TestAgentStepMaxRoundsMayExceedMaxRounds(t *testing.T) {
	f := newLimitsFixture(t, 0)
	prov := newRoundsProvider(7)
	comp := &composition.Composition{Version: 1, Steps: []*composition.Step{{
		ID: "s", Kind: composition.KindAgent, PromptTask: "a", Tools: []string{"echo"},
	}}}
	sc := &arenaconfig.Scenario{ID: "s", TaskType: "a",
		Limits: &arenaconfig.RunLimits{MaxRounds: 2, AgentStepMaxRounds: 9}}
	req := &TurnRequest{
		Provider: prov, Scenario: sc, TaskType: "a", PromptRegistry: f.reg, ActiveComposition: comp,
		ToolCatalog: f.catalog, BaseDir: t.TempDir(),
	}
	pl, err := f.executor.buildStagePipeline(req, map[string]string{})
	require.NoError(t, err)
	_, err = pl.ExecuteSync(context.Background(), stage.NewMessageElement(&types.Message{Role: "user", Content: `"go"`}))
	require.NoError(t, err)
	assert.EqualValues(t, 8, prov.rounds.Load(), "7 tool rounds (more than max_rounds 2), then the answer")
}

func TestBuildToolPolicy_AppliesScenarioLimits(t *testing.T) {
	got := buildToolPolicy(&arenaconfig.Scenario{Limits: &arenaconfig.RunLimits{MaxRounds: 7, UsePackLimits: true}})
	assert.Equal(t, 7, got.MaxRounds)
	assert.True(t, got.UsePackLimits)

	got = buildToolPolicy(&arenaconfig.Scenario{
		ToolPolicy: &arenaconfig.ToolPolicy{MaxRounds: 3},
		Limits:     &arenaconfig.RunLimits{MaxRounds: 7},
	})
	assert.Equal(t, 3, got.MaxRounds, "the lower round limit wins")
	assert.False(t, got.UsePackLimits, "pack limits are off unless the scenario opts in")

	got = buildToolPolicy(nil)
	assert.Equal(t, limits.DefaultMaxRounds, got.MaxRounds)
}

// failingProvider fails every call and counts them, so the number of attempts
// a composition step made is the number of calls.
type failingProvider struct {
	*mock.ToolProvider
	calls atomic.Int64
}

func newFailingProvider() *failingProvider {
	return &failingProvider{ToolProvider: mock.NewToolProvider("failing", "m", false, nil)}
}

func (p *failingProvider) SupportsStreaming() bool { return false }

func (p *failingProvider) Predict(
	_ context.Context, _ providers.PredictionRequest,
) (providers.PredictionResponse, error) {
	p.calls.Add(1)
	return providers.PredictionResponse{}, errors.New("boom")
}

func (p *failingProvider) PredictWithTools(
	_ context.Context, _ providers.PredictionRequest, _ providers.ProviderTools, _ string,
) (providers.PredictionResponse, []types.MessageToolCall, error) {
	p.calls.Add(1)
	return providers.PredictionResponse{}, nil, errors.New("boom")
}

// runRetryStep runs a one-step composition whose agent step always fails and
// carries a retry modifier (packMax is its deprecated max_attempts, 0 = unset).
// It returns the failing provider's call count and the run's error.
func runRetryStep(t *testing.T, sc *arenaconfig.Scenario, packMax int) (int64, error) {
	t.Helper()
	f := newLimitsFixture(t, 0)
	prov := newFailingProvider()
	retry := &composition.RetryModifier{}
	if packMax > 0 {
		retry.MaxAttempts = packspec.Ptr(packMax)
	}
	comp := &composition.Composition{Version: 1, Steps: []*composition.Step{{
		ID: "s", Kind: composition.KindAgent, PromptTask: "a",
		Modifiers: &composition.StepModifiers{Retry: retry},
	}}}
	req := &TurnRequest{
		Provider: prov, Scenario: sc, TaskType: "a", PromptRegistry: f.reg, ActiveComposition: comp,
		ToolCatalog: f.catalog, BaseDir: t.TempDir(),
	}
	pl, err := f.executor.buildStagePipeline(req, map[string]string{})
	require.NoError(t, err)
	_, err = pl.ExecuteSync(context.Background(), stage.NewMessageElement(&types.Message{Role: "user", Content: `"go"`}))
	return prov.calls.Load(), err
}

// RFC 0020: limits.retry_attempts is the total attempts a step with a retry
// modifier gets; unset, the runtime default of 3 applies.
func TestScenarioRetryAttempts(t *testing.T) {
	calls, err := runRetryStep(t, &arenaconfig.Scenario{ID: "s", TaskType: "a",
		Limits: &arenaconfig.RunLimits{RetryAttempts: 2}}, 0)
	require.Error(t, err)
	assert.EqualValues(t, 2, calls)

	calls, err = runRetryStep(t, &arenaconfig.Scenario{ID: "s", TaskType: "a"}, 0)
	require.Error(t, err)
	assert.EqualValues(t, limits.DefaultRetryAttempts, calls)
	assert.EqualValues(t, 3, calls)
}

// A step's own retry.max_attempts is a deprecated pack cap: ignored by default,
// and under use_pack_limits it can only narrow.
func TestPackRetryMaxAttempts(t *testing.T) {
	calls, err := runRetryStep(t, &arenaconfig.Scenario{ID: "s", TaskType: "a"}, 5)
	require.Error(t, err)
	assert.EqualValues(t, 3, calls, "pack max_attempts 5 ignored without use_pack_limits")

	sc := &arenaconfig.Scenario{ID: "s", TaskType: "a", Limits: &arenaconfig.RunLimits{UsePackLimits: true}}
	calls, err = runRetryStep(t, sc, 1)
	require.Error(t, err)
	assert.EqualValues(t, 1, calls, "use_pack_limits lets max_attempts 1 narrow the default 3")

	calls, err = runRetryStep(t, sc, 5)
	require.Error(t, err)
	assert.EqualValues(t, 3, calls, "use_pack_limits never widens")
}

// runLoopingAgentStep runs a one-step composition whose agent step calls a tool
// on every round, under sc, and returns the provider's round count and the
// run's error. retry, when non-nil, is the step's retry modifier.
func runLoopingAgentStep(t *testing.T, sc *arenaconfig.Scenario, retry *composition.RetryModifier) (int64, error) {
	t.Helper()
	f := newLimitsFixture(t, 0)
	prov := newRoundsProvider(-1)
	comp := &composition.Composition{Version: 1, Steps: []*composition.Step{{
		ID: "s", Kind: composition.KindAgent, PromptTask: "a", Tools: []string{"echo"},
		Modifiers: &composition.StepModifiers{Retry: retry},
	}}}
	req := &TurnRequest{
		Provider: prov, Scenario: sc, TaskType: "a", PromptRegistry: f.reg, ActiveComposition: comp,
		ToolCatalog: f.catalog, BaseDir: t.TempDir(),
	}
	pl, err := f.executor.buildStagePipeline(req, map[string]string{})
	require.NoError(t, err)
	_, err = pl.ExecuteSync(context.Background(), stage.NewMessageElement(&types.Message{Role: "user", Content: `"go"`}))
	return prov.rounds.Load(), err
}

// An agent step stopped by agent_step_max_rounds comes out of the pipeline as
// an error that classifies as a stop at that limit, which is what the engine's
// stopFor reads (errors.Is ErrBudgetExhausted, then ExhaustedLimit).
func TestAgentStepMaxRoundsStopIsClassifiable(t *testing.T) {
	sc := &arenaconfig.Scenario{ID: "s", TaskType: "a", Limits: &arenaconfig.RunLimits{AgentStepMaxRounds: 2}}
	rounds, err := runLoopingAgentStep(t, sc, nil)
	require.Error(t, err)
	assert.True(t, errors.Is(err, limits.ErrBudgetExhausted), "got %v", err)
	assert.Equal(t, limits.LimitAgentStepMaxRounds, limits.ExhaustedLimit(err))
	assert.EqualValues(t, 2, rounds)
}

// A step that fails by exhausting a limit is not retried, even with a retry
// modifier: rerunning it would only spend the same budget again.
func TestBudgetExhaustedStepIsNotRetried(t *testing.T) {
	sc := &arenaconfig.Scenario{ID: "s", TaskType: "a", Limits: &arenaconfig.RunLimits{AgentStepMaxRounds: 2}}
	rounds, err := runLoopingAgentStep(t, sc, &composition.RetryModifier{})
	require.Error(t, err)
	assert.Equal(t, limits.LimitAgentStepMaxRounds, limits.ExhaustedLimit(err))
	assert.EqualValues(t, 2, rounds, "one attempt of 2 rounds, not %d attempts", limits.DefaultRetryAttempts)
}

// A turn's tool calls carry the run they belong to. With no run ID of its own,
// the conversation's ID stands in, as it does for the media externalizer.
func TestCallOriginFor(t *testing.T) {
	assert.Equal(t, tools.CallOrigin{RunID: "run-1", SessionID: "run-1", ConversationID: "conv-1"},
		CallOriginFor("run-1", "conv-1"))
	assert.Equal(t, tools.CallOrigin{RunID: "conv-1", SessionID: "conv-1", ConversationID: "conv-1"},
		CallOriginFor("", "conv-1"))

	cfg := buildProviderConfig(&TurnRequest{RunID: "run-1", ConversationID: "conv-1"})
	assert.Equal(t, "run-1", cfg.CallOrigin.RunID)
	assert.Equal(t, "conv-1", cfg.CallOrigin.ConversationID)
}
