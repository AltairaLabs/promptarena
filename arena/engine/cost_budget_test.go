package engine

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

func TestCostBudget_SeesWhatTheRunCost(t *testing.T) {
	for name, tc := range map[string]struct {
		body   string
		limit  string
		passed bool
	}{
		"over":              {"turns:\n" + releaseTurn + approvedTurn, "0.0000001", false},
		"under":             {"turns:\n" + releaseTurn + approvedTurn, "1", true},
		"over, turn failed": {tinyBudget + "turns:\n" + failingTurn("cost budget exceeded"), "0", false},
		"nothing spent": {"approvals: {tools: [open_pr]}\nturns:\n" + releaseTurn +
			"  - role: external\n    reject: {tool: open_pr, reason: no, expect_failure: \"no\"}\n", "0", true},
	} {
		t.Run(name, func(t *testing.T) {
			runs, spent := runWaiting(t, tc.body+
				"conversation_assertions: [{type: cost_budget, params: {max_cost_usd: "+tc.limit+"}}]\n")
			require.Len(t, runs[0].ConversationAssertions.Results, 1)
			got := runs[0].ConversationAssertions.Results[0]
			if name != "nothing spent" {
				assert.Positive(t, spent)
			}
			assert.Equal(t, tc.passed, got.Passed, got.Message)
			value, ok := got.Details["value"].(map[string]any)
			require.True(t, ok)
			assert.InDelta(t, spent, value["total_cost_usd"], 1e-9)
		})
	}
}

func TestCostBudget_OnATurn(t *testing.T) {
	for limit, passed := range map[string]bool{"0.0000001": false, "1": true} {
		t.Run(limit, func(t *testing.T) {
			runs, _ := runWaiting(t, "ends_waiting: true\nturns:\n"+
				"  - role: user\n    content: '{\"change\": \"c1\"}'\n"+
				"    assertions: [{type: cost_budget, params: {max_cost_usd: "+limit+"}}]\n")
			assert.Equal(t, map[string]bool{"cost_budget": passed}, turnChecks(t, runs[0]))
		})
	}
}

func TestWithRunTotals_CountsWhatTheMessagesLeaveOut(t *testing.T) {
	hook := &EvalOrchestrator{metadata: map[string]any{"kept": "yes"}}
	msgs := []types.Message{{Role: roleAssistant, CostInfo: &types.CostInfo{TotalCost: 1, InputTokens: 10, OutputTokens: 5}}}

	whole := hook.withRunTotals(&types.CostInfo{TotalCost: 3, InputTokens: 30, OutputTokens: 15}, nil).
		buildEvalContext(msgs, 0, "s").Metadata
	assert.Equal(t, []any{3.0, 30, 15, "yes"},
		[]any{whole["total_cost"], whole["input_tokens"], whole["output_tokens"], whole["kept"]})

	own := hook.buildEvalContext(msgs, 0, "s").Metadata
	assert.Equal(t, []any{1.0, 10, 5}, []any{own["total_cost"], own["input_tokens"], own["output_tokens"]})
	assert.Equal(t, map[string]any{"kept": "yes"}, hook.metadata)
}
