package engine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"
)

// Trials stopped at the cost cap are counted apart from those stopped at
// another limit, and the duration is averaged over every trial.
func TestAggregateTrialResults_BudgetStopsAndDuration(t *testing.T) {
	store, ctx := statestore.NewArenaStateStore(), context.Background()
	ids := []string{"r1", "r2", "r3", "r4"}
	for i, m := range []statestore.RunMetadata{
		{Duration: time.Second},
		{Duration: 2 * time.Second, Error: "over", StopReason: StopReasonBudgetExhausted, StopLimit: "max_cost_usd"},
		{Duration: 3 * time.Second, Error: "over", StopReason: StopReasonBudgetExhausted, StopLimit: "max_rounds"},
		{Duration: 6 * time.Second, Error: "outage"},
	} {
		m.RunID, m.ScenarioID = ids[i], "s"
		require.NoError(t, store.SaveMetadata(ctx, ids[i], &m))
	}

	aggregateTrialResults(store, ids, trialCombos(len(ids)), nil, nil)

	rr, err := store.GetResult(ctx, "r1")
	require.NoError(t, err)
	tr, ok := rr.TrialResults.(*TrialResults)
	require.True(t, ok)
	assert.Equal(t, 4, tr.TrialCount)
	assert.Equal(t, 1, tr.BudgetStoppedTrials)
	assert.InDelta(t, 3.0, tr.AverageSeconds, 1e-9)
}

// A run records the cap it ran under, the default one included, whether it
// finished or failed.
func TestRunsRecordTheirCostCap(t *testing.T) {
	e := &Engine{config: &arenaconfig.Config{}, scenarios: map[string]*arenaconfig.Scenario{
		"set":     {ID: "set", ToolPolicy: &arenaconfig.ToolPolicy{MaxCostUSD: 0.5}},
		"default": {ID: "default"},
	}}
	store, ctx := statestore.NewArenaStateStore(), context.Background()

	_, err := e.saveRunError(ctx, store, RunCombination{ScenarioID: "set"}, "failed", time.Now(), "boom", nil)
	require.NoError(t, err)
	require.NoError(t, e.saveRunMetadata(ctx, store, RunCombination{ScenarioID: "default"},
		&ConversationResult{}, "finished", time.Now(), time.Second))
	require.NoError(t, e.saveRunMetadata(ctx, store, RunCombination{EvalID: "recorded"},
		&ConversationResult{}, "eval", time.Now(), time.Second))

	for id, want := range map[string]float64{"failed": 0.5, "finished": 2, "eval": 0} {
		rr, err := store.GetResult(ctx, id)
		require.NoError(t, err)
		assert.InDelta(t, want, rr.CostCapUSD, 1e-9, id)
	}
}
