package engine

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

func TestAddSelfPlayCostFromMeta_FloatJSONShape(t *testing.T) {
	// JSON-decoded shape: numeric fields land as float64.
	total := types.CostInfo{}
	meta := map[string]interface{}{
		"self_play_cost": map[string]interface{}{
			"input_tokens":    float64(180),
			"output_tokens":   float64(152),
			"cached_tokens":   float64(0),
			"input_cost_usd":  float64(0.000054),
			"output_cost_usd": float64(0.0000912),
			"total_cost_usd":  float64(0.0001452),
		},
	}
	addSelfPlayCostFromMeta(&total, meta)

	if total.InputTokens != 180 {
		t.Errorf("InputTokens = %d, want 180", total.InputTokens)
	}
	if total.OutputTokens != 152 {
		t.Errorf("OutputTokens = %d, want 152", total.OutputTokens)
	}
	if total.TotalCost <= 0 {
		t.Errorf("TotalCost = %v, want > 0", total.TotalCost)
	}
}

func TestAddSelfPlayCostFromMeta_AddsToExistingTotal(t *testing.T) {
	// Confirm we ADD rather than overwrite — total may already hold the
	// assistant turn cost when the self-play turn is rolled in.
	total := types.CostInfo{
		InputTokens:  100,
		OutputTokens: 50,
		TotalCost:    0.01,
	}
	meta := map[string]interface{}{
		"self_play_cost": map[string]interface{}{
			"input_tokens":   float64(180),
			"output_tokens":  float64(152),
			"total_cost_usd": float64(0.0001),
		},
	}
	addSelfPlayCostFromMeta(&total, meta)

	if total.InputTokens != 280 {
		t.Errorf("InputTokens = %d, want 280", total.InputTokens)
	}
	if total.OutputTokens != 202 {
		t.Errorf("OutputTokens = %d, want 202", total.OutputTokens)
	}
	want := 0.01 + 0.0001
	if total.TotalCost < want-1e-9 || total.TotalCost > want+1e-9 {
		t.Errorf("TotalCost = %v, want ~%v", total.TotalCost, want)
	}
}

func TestAddSelfPlayCostFromMeta_NoMeta(t *testing.T) {
	// No meta, nil meta, missing key, wrong shape — all silent no-ops.
	total := types.CostInfo{}
	addSelfPlayCostFromMeta(&total, nil)
	addSelfPlayCostFromMeta(&total, map[string]interface{}{})
	addSelfPlayCostFromMeta(&total, map[string]interface{}{"self_play_cost": "not a map"})
	addSelfPlayCostFromMeta(nil, map[string]interface{}{"self_play_cost": map[string]interface{}{"total_cost_usd": 0.5}})

	if total.TotalCost != 0 || total.InputTokens != 0 {
		t.Errorf("expected total to remain zero, got %+v", total)
	}
}

func TestAddSelfPlayCostFromMeta_IntShape(t *testing.T) {
	// In-memory shape (before persistence): ints stay ints.
	total := types.CostInfo{}
	meta := map[string]interface{}{
		"self_play_cost": map[string]interface{}{
			"input_tokens":   100,
			"output_tokens":  int64(50),
			"total_cost_usd": float32(0.0002),
		},
	}
	addSelfPlayCostFromMeta(&total, meta)

	if total.InputTokens != 100 || total.OutputTokens != 50 {
		t.Errorf("token rollup wrong: %+v", total)
	}
	if total.TotalCost < 0.0001 || total.TotalCost > 0.0003 {
		t.Errorf("TotalCost = %v, want ~0.0002", total.TotalCost)
	}
}

// A conversation's total keeps the input its calls wrote to a prompt cache,
// including calls whose cost reached it through a Meta cost map (self-play,
// rewound exchanges): the map carries the quantities across the JSON round trip.
func TestAddCost_KeepsCacheWrites(t *testing.T) {
	call := &types.CostInfo{InputTokens: 4, Quantities: map[string]float64{"cache_write_token": 547}}
	persona := &types.CostInfo{InputTokens: 3, Quantities: map[string]float64{"cache_write_token": 100}}

	var total types.CostInfo
	msgCost(&total, &types.Message{
		CostInfo: call,
		Meta:     map[string]interface{}{selfPlayCostMetaKey: addCostToMeta(nil, persona, "")},
	})
	assert.Equal(t, 647, total.CacheWriteTokens())
	assert.Equal(t, 7, total.InputTokens)

	stored := addCostToMeta(nil, persona, "")
	_, labeled := stored["capability"]
	assert.False(t, labeled, "no capability given, none recorded")
	assert.Equal(t, "rewound", addCostToMeta(nil, persona, rewoundCapability)["capability"])

	// After a JSON round trip the quantities are map[string]any.
	roundTripped := costFromMeta(map[string]interface{}{
		"input_tokens": float64(3), "quantities": map[string]interface{}{"cache_write_token": float64(100)},
	})
	assert.Equal(t, 100, roundTripped.CacheWriteTokens())
}
