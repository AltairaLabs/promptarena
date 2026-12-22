package tui

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/statestore"
)

func TestSummaryFromStore_CountsInconclusiveApart(t *testing.T) {
	ctx := context.Background()
	store := statestore.NewArenaStateStore()
	for id, m := range map[string]*statestore.RunMetadata{
		"ok":   {RunID: "ok"},
		"bad":  {RunID: "bad", Error: "validation failed"},
		"none": {RunID: "none", Error: "provider 503", Inconclusive: true},
		"skip": {RunID: "skip", Skipped: true, SkipReason: "not run"},
	} {
		require.NoError(t, store.SaveMetadata(ctx, id, m))
	}

	s := SummaryFromStore(ctx, store, []string{"ok", "bad", "none"}, "out")
	assert.Equal(t, []int{1, 1, 1}, []int{s.SuccessCount, s.FailedCount, s.Inconclusive})
	assert.Len(t, s.Errors, 2, "an inconclusive run's error is still listed")
	assert.Contains(t, RenderSummaryCIMode(s), "Failed:           1 (33.3%)\nInconclusive:     1 (33.3%)\n")
	assert.Contains(t, RenderSummary(s, 80), "Inconclusive")

	// A skipped run used to be counted as passed.
	s = SummaryFromStore(ctx, store, []string{"ok", "skip"}, "out")
	assert.Equal(t, []int{1, 0, 1}, []int{s.SuccessCount, s.FailedCount, s.Skipped})
	assert.Contains(t, RenderSummaryCIMode(s), "Failed:           0 (0.0%)\nSkipped:          1 (50.0%)\n")
	assert.Contains(t, RenderSummary(s, 80), "Skipped")

	s = SummaryFromStore(ctx, store, []string{"ok"}, "out")
	assert.NotContains(t, RenderSummaryCIMode(s), "Inconclusive")
}
