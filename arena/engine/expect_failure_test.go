package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/statestore"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// One mock model call of the kit costs far more than this, so its first model
// step passes the limit.
const tinyBudget = "tool_policy: {max_cost_usd: 0.000001}\n"

func failingTurn(want string) string {
	return "  - {role: user, content: '{\"change\": \"c1\"}', expect_failure: \"" + want + "\"}\n"
}

func TestExpectFailure(t *testing.T) {
	for name, streaming := range map[string]string{"blocking": "", "streaming": "streaming: true\n"} {
		t.Run(name, func(t *testing.T) {
			t.Run("as expected", func(t *testing.T) {
				runs, spent := runWaiting(t, streaming+tinyBudget+"turns:\n"+failingTurn("cost budget exceeded")+
					"conversation_assertions:\n"+
					"  - {type: composition_step_error, params: {step: review, kind: budget_exhausted}}\n")
				assert.Empty(t, runs[0].Error)
				assert.Empty(t, runs[0].StopReason)
				require.Len(t, runs[0].ConversationAssertions.Results, 1)
				assert.True(t, runs[0].ConversationAssertions.Passed, "%+v", runs[0].ConversationAssertions.Results)
				assert.Positive(t, spent)
				assert.InDelta(t, spent, runs[0].Cost.TotalCost, 1e-9, "a failed turn has a cost too")
			})
			t.Run("another failure", func(t *testing.T) {
				runs, _ := runWaiting(t, streaming+tinyBudget+"turns:\n"+failingTurn("no such text"))
				assert.Contains(t, runs[0].Error, `expected a failure with "no such text"`)
				assert.Contains(t, runs[0].Error, "cost budget exceeded")
			})
			t.Run("no failure", func(t *testing.T) {
				runs, _ := runWaiting(t, streaming+"turns:\n"+failingTurn("anything"))
				assert.Contains(t, runs[0].Error, `expected a failure with "anything", but the turn did not fail`)
				assert.Equal(t, StopReasonExpectedFailure, runs[0].StopReason)
				assert.False(t, runs[0].Inconclusive)
			})
		})
	}
}

// readOnlyStore is a store that cannot replace a conversation. Its Load fails
// with loadErr.
type readOnlyStore struct {
	statestore.Store
	loadErr error
}

func (s *readOnlyStore) Load(context.Context, string) (*statestore.ConversationState, error) {
	return nil, s.loadErr
}

// brokenStore can save, but not load.
type brokenStore struct{ readOnlyStore }

func (*brokenStore) Save(context.Context, *statestore.ConversationState) error { return nil }

func costRequest(store any) *ConversationRequest {
	return &ConversationRequest{
		ConversationID:   "c1",
		StateStoreConfig: &StateStoreConfig{Store: store, UserID: "sam"},
	}
}

func TestSaveFailedTurn(t *testing.T) {
	cost := &types.CostInfo{InputTokens: 10, TotalCost: 0.25}
	calls := []types.NestedToolCall{{ID: "1", Name: "merge", Args: []byte(`{"pr":7}`), Ran: true}}

	t.Run("adds up, starting before the conversation is stored", func(t *testing.T) {
		store := statestore.NewMemoryStore()
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // a run that timed out has a cost too
		for range 2 {
			require.NoError(t, saveFailedTurn(ctx, costRequest(store), cost, calls))
		}
		state, err := store.Load(context.Background(), "c1")
		require.NoError(t, err)
		assert.Equal(t, "sam", state.UserID)
		saved, ok := state.Metadata[failedTurnCostMetaKey].(map[string]interface{})
		require.True(t, ok, "%+v", state.Metadata)
		total := costFromMeta(saved)
		assert.InDelta(t, 0.5, total.TotalCost, 1e-9)
		assert.Equal(t, 20, total.InputTokens)
		assert.Equal(t, append(calls, calls...), failedTurnCalls(state.Metadata).NestedToolCalls())
	})

	t.Run("says why it cannot save", func(t *testing.T) {
		broken := errors.New("disk full")
		require.ErrorContains(t, saveFailedTurn(context.Background(), &ConversationRequest{}, cost, nil),
			"StateStore is required")
		require.ErrorContains(t, saveFailedTurn(context.Background(), costRequest(&readOnlyStore{}), cost, nil),
			"the state store cannot update a conversation")
		require.ErrorIs(t, saveFailedTurn(context.Background(),
			costRequest(&brokenStore{readOnlyStore{loadErr: broken}}), cost, nil), broken)
	})
}

func TestUnexpectedOutcomeErrorKeepsItsCause(t *testing.T) {
	cause := errors.New("cost budget exceeded")
	assert.ErrorIs(t, &unexpectedOutcomeError{cause}, cause)
}

func TestFailedCompositionShowsItsCalls(t *testing.T) {
	const eventAndRefusal = "approvals: {tools: [merge]}\nturns:\n" + releaseTurn +
		"  - role: external\n    event: {name: release_approved, payload: {approver: sam}}\n" +
		"  - role: external\n    reject: {tool: merge, reason: too risky, expect_failure: too risky}\n"
	cases := map[string]struct {
		body   string
		checks string
		want   []bool
	}{
		// open_pr runs, then the budget stops the review, so merge never does.
		"a user turn": {
			tinyBudget + "turns:\n" + failingTurn("cost budget exceeded"),
			"  - {type: tools_called, params: {tool_names: [open_pr]}}\n" +
				"  - {type: tools_not_called, params: {tool_names: [open_pr]}}\n" +
				"  - {type: tools_not_called, params: {tool_names: [merge]}}\n" +
				"  - {type: tool_call_count, params: {tool: open_pr, min: 1, max: 1}}\n",
			[]bool{true, false, true, true},
		},
		// merge is asked for once, and does not succeed.
		"a refused call": {
			eventAndRefusal,
			"  - {type: tools_not_called, params: {tool_names: [merge]}}\n" +
				"  - {type: tools_called, params: {tool_names: [merge]}}\n" +
				"  - {type: tool_call_count, params: {tool: merge, min: 1, max: 1}}\n" +
				"  - {type: tool_call_count, params: {tool: open_pr, min: 1, max: 1}}\n" +
				"  - {type: no_tool_errors, params: {tools: [merge]}}\n",
			[]bool{false, false, true, true, false},
		},
	}
	for name, tc := range cases {
		for mode, streaming := range map[string]string{"blocking": "", "streaming": "streaming: true\n"} {
			t.Run(name+", "+mode, func(t *testing.T) {
				runs, _ := runWaiting(t, streaming+tc.body+"conversation_assertions:\n"+tc.checks)
				require.Empty(t, runs[0].Error)
				results := runs[0].ConversationAssertions.Results
				require.Len(t, results, len(tc.want))
				for i, want := range tc.want {
					assert.Equal(t, want, results[i].Passed, "%+v", results[i])
				}
			})
		}
	}
}
