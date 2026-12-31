package assertions

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
)

func TestAssertionResult(t *testing.T) {
	ar := AssertionResult{
		Passed:  true,
		Details: map[string]interface{}{"key": "value"},
		Message: "test message",
	}
	assert.True(t, ar.Passed)
	assert.Equal(t, "test message", ar.Message)
	assert.Equal(t, map[string]interface{}{"key": "value"}, ar.Details)
}

func TestAssertionConfig_ToEvalDef_Basic(t *testing.T) {
	cfg := AssertionConfig{
		Type:    "content_includes",
		Params:  map[string]interface{}{"patterns": []string{"hello"}},
		Message: "should include hello",
	}

	def := ToEvalDef(cfg, 0)

	assert.Equal(t, "assertion_0_content_includes", def.ID)
	assert.Equal(t, evals.WrapperTypeAssertion, def.Type)
	assert.Equal(t, evals.TriggerEveryTurn, def.Trigger)
	assert.Equal(t, "content_includes", def.Params["eval_type"])
	assert.Equal(t, map[string]any{"patterns": []string{"hello"}}, def.Params["eval_params"])
	assert.Equal(t, "should include hello", def.Message)
	assert.Nil(t, def.When)
}

func TestAssertionConfig_ToEvalDef_WithThresholds(t *testing.T) {
	cfg := AssertionConfig{
		Type: "llm_judge",
		Params: map[string]interface{}{
			"criteria":  "check quality",
			"min_score": 0.8,
		},
		Message: "quality check",
	}

	def := ToEvalDef(cfg, 0)

	// min_score stays at wrapper level, criteria goes into eval_params
	assert.Equal(t, evals.WrapperTypeAssertion, def.Type)
	assert.Equal(t, "llm_judge", def.Params["eval_type"])
	assert.Equal(t, 0.8, def.Params["min_score"])
	evalParams := def.Params["eval_params"].(map[string]any)
	assert.Equal(t, "check quality", evalParams["criteria"])
	_, hasMinScore := evalParams["min_score"]
	assert.False(t, hasMinScore, "min_score should not be in eval_params")
}

func TestAssertionConfig_ToEvalDef_WithWhen(t *testing.T) {
	cfg := AssertionConfig{
		Type:    "tools_called",
		Params:  map[string]interface{}{"tools": []string{"search"}},
		Message: "search should be called",
		When: &AssertionWhen{
			ToolCalled:        "search",
			ToolCalledPattern: "search_.*",
			AnyToolCalled:     true,
			MinToolCalls:      2,
		},
	}

	def := ToEvalDef(cfg, 3)

	assert.Equal(t, "assertion_3_tools_called", def.ID)
	when := evals.DecodeEvalWhen(def.When)
	assert.NotNil(t, when)
	assert.Equal(t, "search", when.ToolCalled)
	assert.Equal(t, "search_.*", when.ToolCalledPattern)
	assert.True(t, when.AnyToolCalled)
	assert.Equal(t, 2, when.MinToolCalls)
}

func TestAssertionConfig_ToEvalDef_IndexInID(t *testing.T) {
	cfg := AssertionConfig{
		Type:   "content_matches",
		Params: map[string]interface{}{},
	}

	def5 := ToEvalDef(cfg, 5)
	def10 := ToEvalDef(cfg, 10)

	assert.Equal(t, "assertion_5_content_matches", def5.ID)
	assert.Equal(t, "assertion_10_content_matches", def10.ID)
}

func TestToEvalDef_CostBudgetPassesOnAnyScoreAboveZero(t *testing.T) {
	budget := map[string]any{"max_cost_usd": 1.0}
	assert.Equal(t, withinBudgetScore,
		ToEvalDef(AssertionConfig{Type: "cost_budget", Params: budget}, 0).Params["min_score"])

	halfLeft := map[string]any{"max_cost_usd": 1.0, "min_score": 0.5}
	assert.Equal(t, 0.5, ToEvalDef(AssertionConfig{Type: "cost_budget", Params: halfLeft}, 0).Params["min_score"])

	overBudget := map[string]any{"max_cost_usd": 1.0, "max_score": 0.0}
	assert.NotContains(t, ToEvalDef(AssertionConfig{Type: "cost_budget", Params: overBudget}, 0).Params, "min_score")

	assert.NotContains(t, ToEvalDef(AssertionConfig{Type: "contains"}, 0).Params, "min_score")
}
