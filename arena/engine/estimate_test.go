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
	assert.Equal(t, 3*2048, est.Providers[1].OutputTokens, "three messages at the persona's cap")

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

// The persona is expected to answer each tool it answers once per exchange.
func TestEstimatePlan_CountsThePersonasToolAnswers(t *testing.T) {
	eng := guardKit(t, workingAgent, 1)
	eng.config.SelfPlay = &arenaconfig.SelfPlayConfig{
		Roles: []arenaconfig.SelfPlayRoleGroup{{ID: "buyer", Provider: "persona-llm"}}}
	sc := eng.scenarios["s0"]
	sc.Turns = []arenaconfig.TurnDefinition{{Role: "buyer", Persona: "x", Turns: 2}, {Role: "user", Content: "bye"}}
	without := estimate(t, eng)

	sc.Client = &arenaconfig.ClientConfig{Tools: map[string]arenaconfig.ClientToolConfig{
		"ask": {AnsweredBy: arenaconfig.ClientAnsweredByPersona},
		"pay": {AnsweredBy: arenaconfig.ClientAnsweredByPersona},
		"loc": {Returns: "here"},
	}}
	with := estimate(t, eng)

	require.Len(t, with.Providers, 2)
	before, after := without.Providers[1], with.Providers[1]
	require.Equal(t, "persona-llm", after.ProviderID)
	assert.Equal(t, 2, before.Calls)
	assert.Equal(t, 2+2*2, after.Calls, "two tools, answered in each of two exchanges")
	assert.Equal(t, before.OutputTokens+4*2048, after.OutputTokens)
	// An answer reads the conversation up to the persona's message, 300 tokens.
	// The second exchange comes after 300+100 tokens of the first.
	assert.Equal(t, before.InputTokens+2*300+2*(400+300), after.InputTokens)
	assert.Equal(t, without.Providers[0], with.Providers[0], "the agent's share is the same")
	assert.Equal(t, without.Exchanges, with.Exchanges)
}
