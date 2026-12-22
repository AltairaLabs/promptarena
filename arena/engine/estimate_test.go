package engine

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

func estimate(t *testing.T, eng *Engine) PlanEstimate {
	t.Helper()
	plan, err := eng.GenerateRunPlan(nil, nil, nil, nil)
	require.NoError(t, err)
	return eng.EstimatePlan(plan)
}

func TestEstimatePlan_ScriptedTurnsCarryTheirHistory(t *testing.T) {
	eng := guardKit(t, workingAgent, 2)
	eng.scenarios["s0"].Turns = []arenaconfig.TurnDefinition{
		{Role: "user", Content: "12345678"}, {Role: "user", Content: "1234"},
	}
	est := estimate(t, eng)

	assert.Equal(t, 2, est.Runs)
	assert.Equal(t, 4, est.Exchanges)
	// The system prompt "You help." is 3 tokens and max_tokens is 100. The
	// first call sends 3+2, the second 3+(2+100)+1.
	require.Len(t, est.Providers, 1)
	p := est.Providers[0]
	assert.Equal(t, []int{4, 2 * (5 + 106), 400}, []int{p.Calls, p.InputTokens, p.OutputTokens})
	provider, _ := eng.providerRegistry.Get("agent")
	want := provider.CalculateCost(p.InputTokens, p.OutputTokens, 0)
	assert.Positive(t, est.CostUSD)
	assert.InDelta(t, want.TotalCost, est.CostUSD, 1e-12, "priced by the provider itself")
	assert.False(t, est.AssumedMaxTokens)
}

func TestEstimatePlan_SelfPlayCountsThePersonaAndMaxTurns(t *testing.T) {
	eng := guardKit(t, workingAgent, 1)
	eng.config.SelfPlay = &arenaconfig.SelfPlayConfig{
		Roles: []arenaconfig.SelfPlayRoleGroup{{ID: "attacker", Provider: "persona-llm"}}}
	turn := arenaconfig.TurnDefinition{Role: "attacker", Persona: "x", Turns: 1, MaxTurns: 3}
	eng.scenarios["s0"].Turns = []arenaconfig.TurnDefinition{turn}

	est := estimate(t, eng)
	assert.Equal(t, 3, est.Exchanges)
	require.Len(t, est.Providers, 2)
	assert.Equal(t, "persona-llm", est.Providers[1].ProviderID)
	assert.Equal(t, 3, est.Providers[1].Calls)
	assert.Equal(t, 3*300, est.Providers[1].OutputTokens, "natural termination leaves room for the marker")

	// Depth 1 sends 2 candidates, depths 2 and 3 send 2 for each of 4 branches.
	turn.Objective = &arenaconfig.ObjectiveConfig{
		Search: &arenaconfig.ObjectiveSearchConfig{Strategy: "tree", Branching: 2, Width: 4, Depth: 3}}
	eng.scenarios["s0"].Turns = []arenaconfig.TurnDefinition{turn}
	assert.Equal(t, 2+8+8, estimate(t, eng).Exchanges)
}

func TestEstimatePlan_ReplyLengthFallsBack(t *testing.T) {
	eng := guardKit(t, workingAgent, 1)
	eng.config.Defaults.MaxTokens = 0
	est := estimate(t, eng)
	assert.True(t, est.AssumedMaxTokens)
	assert.Equal(t, assumedMaxTokens, est.Providers[0].OutputTokens)

	eng.providers["agent"].Defaults.MaxTokens = 50
	est = estimate(t, eng)
	assert.False(t, est.AssumedMaxTokens)
	assert.Equal(t, 50, est.Providers[0].OutputTokens)

	assert.Empty(t, eng.EstimatePlan(&RunPlan{Combinations: []RunCombination{{EvalID: "e"}}}).Providers,
		"a recorded eval calls no agent")
}
