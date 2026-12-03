package costs

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// A Claude call that wrote the system prompt and tools to the cache reports
// 4 uncached input tokens. The prompt it was sent was 551.
func TestPromptTokens_CountsCacheReadsAndWrites(t *testing.T) {
	first := &types.CostInfo{InputTokens: 4, OutputTokens: 90, Quantities: map[string]float64{"cache_write_token": 547}}
	second := &types.CostInfo{InputTokens: 2, CachedTokens: 547, Quantities: map[string]float64{"cache_write_token": 116}}
	uncached := &types.CostInfo{InputTokens: 144, OutputTokens: 34}

	assert.Equal(t, 551, PromptTokens(first))
	assert.Equal(t, 665, PromptTokens(second))
	assert.Equal(t, 144, PromptTokens(uncached))
	assert.Equal(t, 0, PromptTokens(nil))
}

func TestCacheTokensNote(t *testing.T) {
	assert.Equal(t, "547 cache read, 116 cache write", CacheTokensNote(547, 116))
	assert.Equal(t, "547 cache write", CacheTokensNote(0, 547))
	assert.Equal(t, "12 cache read", CacheTokensNote(12, 0))
	assert.Equal(t, "", CacheTokensNote(0, 0))
}
