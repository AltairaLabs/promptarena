package statestore

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/AltairaLabs/promptarena/v2/arena/clientsim"

	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// extractValidations extracts all validations from messages with turn indices
func (s *ArenaStateStore) extractValidations(state *ArenaConversationState) []ValidationResult {
	var validations []ValidationResult

	userTurns := 0
	for i := range state.Messages {
		if state.Messages[i].Role == "user" {
			userTurns++
		}
		msg := &state.Messages[i]
		if len(msg.Validations) > 0 {
			// Turn index is based on the number of user messages seen so far,
			// which is robust against tool-call or system messages mid-conversation.
			turnIndex := userTurns

			for _, v := range msg.Validations {
				validations = append(validations, ValidationResult{
					TurnIndex:     turnIndex,
					Timestamp:     v.Timestamp,
					ValidatorType: v.ValidatorType,
					Passed:        v.Passed,
					Details:       v.Details,
				})
			}
		}
	}

	return validations
}

// rewoundCostMetaKey is the conversation metadata key holding what the
// exchanges a self-play rewind removed cost. Mirrors the engine's key.
const rewoundCostMetaKey = "rewound_cost"

// searchCostMetaKey is the conversation metadata key holding what the
// branches an objective's tree search did not keep cost. Mirrors the
// engine's key.
const searchCostMetaKey = "search_cost"

// failedTurnCostMetaKey is the conversation metadata key holding what the turn
// that failed cost. Mirrors the engine's key.
const failedTurnCostMetaKey = "failed_turn_cost"

// cueCostMetaKey is the conversation metadata key holding what rendering a
// voice run's spoken cues cost. Mirrors the engine's key.
const cueCostMetaKey = "cue_cost"

// Conversation metadata keys for the run's simulated client: what the
// persona's answers to its tools cost, and what happened on it.
const (
	clientCostMetaKey   = "client_cost"
	clientReportMetaKey = "client_report"
)

// SaveClientReport records what happened on a run's simulated client. cost is
// what the persona's answers cost, as a cost map, or nil.
func (s *ArenaStateStore) SaveClientReport(
	ctx context.Context, runID string, report *clientsim.Report, cost any,
) error {
	state, err := s.Load(ctx, runID)
	if err != nil {
		return err
	}
	data, err := json.Marshal(report)
	if err != nil {
		return err
	}
	if state.Metadata == nil {
		state.Metadata = map[string]any{}
	}
	// As text: the store copies metadata by value, and only plain values.
	state.Metadata[clientReportMetaKey] = string(data)
	if cost != nil {
		state.Metadata[clientCostMetaKey] = cost
	}
	return s.Save(ctx, state)
}

// clientReport returns the report SaveClientReport recorded, nil when there is
// none.
func clientReport(state *ArenaConversationState) *clientsim.Report {
	data, ok := state.Metadata[clientReportMetaKey].(string)
	if !ok {
		return nil
	}
	var r clientsim.Report
	dec := json.NewDecoder(strings.NewReader(data))
	dec.UseNumber() // large IDs keep their digits
	if dec.Decode(&r) != nil {
		return nil
	}
	return &r
}

// ancillaryMetaCostKeys is the list of Message.Meta keys that carry an
// ancillary cost contribution (TTS, STT, embedding, image_gen, persona-side
// LLM via self-play). Mirrors the engine-side list in
// tools/arena/engine/cost_aggregation.go — kept in sync there.
var ancillaryMetaCostKeys = []string{
	"self_play_cost",
	"tts_cost",
	"stt_cost",
	"embedding_cost",
	"image_gen_cost",
}

// computeTotalCost aggregates cost info from all messages
func (s *ArenaStateStore) computeTotalCost(state *ArenaConversationState) types.CostInfo {
	var totalCost types.CostInfo

	if state.RunMetadata != nil && state.RunMetadata.SavedCost != nil {
		addCostInfo(&totalCost, state.RunMetadata.SavedCost)
		return totalCost
	}
	for i := range state.Messages {
		msg := &state.Messages[i]
		if msg.CostInfo != nil {
			addCostInfo(&totalCost, msg.CostInfo)
		}
		foldAncillaryMetaCosts(&totalCost, msg.Meta)
	}
	// Exchanges a self-play rewind removed are no longer in Messages, but
	// what they cost is kept in the conversation metadata.
	if rewound, ok := state.Metadata[rewoundCostMetaKey].(map[string]any); ok {
		foldMetaCost(&totalCost, rewound)
	}
	// Likewise the branches an objective's tree search explored and did not
	// keep.
	if search, ok := state.Metadata[searchCostMetaKey].(map[string]any); ok {
		foldMetaCost(&totalCost, search)
	}
	// And the model calls of a turn that failed, whose replies were not saved.
	if failed, ok := state.Metadata[failedTurnCostMetaKey].(map[string]any); ok {
		foldMetaCost(&totalCost, failed)
	}
	// And the persona's answers to client tools, which are tool results
	// rather than messages of their own.
	if client, ok := state.Metadata[clientCostMetaKey].(map[string]any); ok {
		foldMetaCost(&totalCost, client)
	}
	// And the clips a voice run's guardrail messages were spoken from.
	if cue, ok := state.Metadata[cueCostMetaKey].(map[string]any); ok {
		foldMetaCost(&totalCost, cue)
	}

	return totalCost
}

// foldAncillaryMetaCosts adds any ancillary cost stored in the message's
// Meta (TTS, STT, embedding, etc.) to the running total and emits a
// corresponding Breakdown line item. Mirrors the addAncillaryCostFromMeta
// path used by the engine-side aggregator.
func foldAncillaryMetaCosts(total *types.CostInfo, meta map[string]any) {
	if total == nil || meta == nil {
		return
	}
	for _, key := range ancillaryMetaCostKeys {
		raw, ok := meta[key]
		if !ok {
			continue
		}
		if entry, ok := raw.(map[string]any); ok {
			foldMetaCost(total, entry)
		}
	}
}

// foldMetaCost adds a cost map stored in metadata to the running total and
// emits its Breakdown line items.
func foldMetaCost(total *types.CostInfo, entry map[string]any) {
	c := costInfoFromMeta(entry)
	addCostInfo(total, &c)
}

// addCostInfo adds c to total: its headline counts and costs, its billable
// quantities by unit, and its breakdown line items. The quantities carry what
// the headlines leave out, cache writes above all (CostInfo.CacheWriteTokens),
// so a run's total still knows how much of its prompt it wrote to a cache.
func addCostInfo(total, c *types.CostInfo) {
	total.InputTokens += c.InputTokens
	total.OutputTokens += c.OutputTokens
	total.CachedTokens += c.CachedTokens
	total.InputCostUSD += c.InputCostUSD
	total.OutputCostUSD += c.OutputCostUSD
	total.CachedCostUSD += c.CachedCostUSD
	total.TotalCost += c.TotalCost
	for unit, qty := range c.Quantities {
		if total.Quantities == nil {
			total.Quantities = make(map[string]float64, len(c.Quantities))
		}
		total.Quantities[unit] += qty
	}
	total.Breakdown = append(total.Breakdown, breakdownItemsForMessage(c)...)
}

// costInfoFromMeta reconstructs a CostInfo from the map[string]any shape
// used to round-trip through Meta storage.
func costInfoFromMeta(m map[string]any) types.CostInfo {
	c := types.CostInfo{
		InputTokens:   metaInt(m["input_tokens"]),
		OutputTokens:  metaInt(m["output_tokens"]),
		CachedTokens:  metaInt(m["cached_tokens"]),
		InputCostUSD:  metaFloat(m["input_cost_usd"]),
		OutputCostUSD: metaFloat(m["output_cost_usd"]),
		CachedCostUSD: metaFloat(m["cached_cost_usd"]),
		TotalCost:     metaFloat(m["total_cost_usd"]),
	}
	if s, ok := m["provider_name"].(string); ok {
		c.ProviderName = s
	}
	if s, ok := m["capability"].(string); ok {
		c.Capability = s
	}
	if q, ok := m["quantities"].(map[string]any); ok {
		c.Quantities = make(map[string]float64, len(q))
		for k, v := range q {
			c.Quantities[k] = metaFloat(v)
		}
	}
	if d, ok := m["dimension_match"].(map[string]any); ok {
		c.DimensionMatch = make(map[string]string, len(d))
		for k, v := range d {
			if s, ok := v.(string); ok {
				c.DimensionMatch[k] = s
			}
		}
	}
	return c
}

func metaInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return 0
}

func metaFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	return 0
}

// breakdownItemsForMessage converts a single message's CostInfo into the line
// items it represents. A priced provider call carries its own Breakdown, each
// unit at its own price, and that is used as it is. Otherwise Quantities are
// used when populated, and failing that the legacy token fields.
func breakdownItemsForMessage(c *types.CostInfo) []types.CostLineItem {
	if c == nil {
		return nil
	}
	if len(c.Breakdown) > 0 {
		return slices.Clone(c.Breakdown)
	}
	provider := c.ProviderName
	capability := c.Capability

	if len(c.Quantities) > 0 {
		items := make([]types.CostLineItem, 0, len(c.Quantities))
		var qtySum float64
		for _, q := range c.Quantities {
			qtySum += q
		}
		for unit, qty := range c.Quantities {
			usd := 0.0
			if qtySum > 0 {
				usd = c.TotalCost * (qty / qtySum)
			}
			items = append(items, types.CostLineItem{
				Provider:   provider,
				Capability: capability,
				Unit:       unit,
				Quantity:   qty,
				USD:        usd,
				Dimensions: c.DimensionMatch,
			})
		}
		return items
	}

	var items []types.CostLineItem
	if c.InputTokens > 0 {
		items = append(items, types.CostLineItem{
			Provider:   provider,
			Capability: capability,
			Unit:       "input_token",
			Quantity:   float64(c.InputTokens),
			USD:        c.InputCostUSD,
		})
	}
	if c.OutputTokens > 0 {
		items = append(items, types.CostLineItem{
			Provider:   provider,
			Capability: capability,
			Unit:       "output_token",
			Quantity:   float64(c.OutputTokens),
			USD:        c.OutputCostUSD,
		})
	}
	if c.CachedTokens > 0 {
		items = append(items, types.CostLineItem{
			Provider:   provider,
			Capability: capability,
			Unit:       "cached_token",
			Quantity:   float64(c.CachedTokens),
			USD:        c.CachedCostUSD,
		})
	}
	return items
}

// computeToolStats aggregates tool usage from all messages
func (s *ArenaStateStore) computeToolStats(state *ArenaConversationState) *types.ToolStats {
	byTool := make(map[string]int)
	totalCalls := 0

	for _, msg := range state.Messages {
		for _, toolCall := range msg.ToolCalls {
			byTool[toolCall.Name]++
			totalCalls++
		}
	}

	if totalCalls == 0 {
		return nil
	}

	return &types.ToolStats{
		TotalCalls: totalCalls,
		ByTool:     byTool,
	}
}

// extractViolationsFlat returns violations as a flat list (for RunResult compatibility)
func (s *ArenaStateStore) extractViolationsFlat(state *ArenaConversationState) []types.ValidationError {
	var violations []types.ValidationError

	for _, msg := range state.Messages {
		for _, v := range msg.Validations {
			if !v.Passed {
				violations = append(violations, types.ValidationError{
					Type:   v.ValidatorType,
					Detail: fmt.Sprintf("%v", v.Details),
				})
			}
		}
	}

	return violations
}
