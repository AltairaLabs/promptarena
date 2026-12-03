// Package costs holds the token arithmetic Arena's reports share.
package costs

import (
	"fmt"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// PromptTokens is every input token a cost covers: the uncached input, the
// input read from the provider's prompt cache and the input written to it.
// CostInfo.InputTokens is only the first of those, so a provider that caches
// the system prompt and tool definitions (Claude does it unasked) would look
// as if it had been sent almost nothing.
func PromptTokens(c *types.CostInfo) int {
	if c == nil {
		return 0
	}
	return c.InputTokens + c.CachedTokens + c.CacheWriteTokens()
}

// CacheTokensNote describes how much of a cost's input went through the
// provider's prompt cache, as "547 cache read, 663 cache write", leaving out
// a zero count. It is empty when nothing did.
func CacheTokensNote(read, write int) string {
	var parts []string
	if read > 0 {
		parts = append(parts, fmt.Sprintf("%d cache read", read))
	}
	if write > 0 {
		parts = append(parts, fmt.Sprintf("%d cache write", write))
	}
	return strings.Join(parts, ", ")
}
