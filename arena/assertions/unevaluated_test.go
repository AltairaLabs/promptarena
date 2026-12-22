package assertions

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
)

func TestUnevaluated_MarksOnlyAChecksOwnError(t *testing.T) {
	no := false
	got := ConvertEvalResults([]evals.EvalResult{
		{Type: "llm_judge", Passed: &no, Error: "judge timed out"},
		{Type: "contains", Passed: &no},
		// A handler reporting a tool's error did make its check.
		{Type: "tool_calls_with_args", Passed: &no, Details: map[string]any{"error": "tool failed"}},
	})
	assert.True(t, Unevaluated(got[0].Details))
	assert.False(t, Unevaluated(got[1].Details))
	assert.False(t, Unevaluated(got[2].Details))
	assert.False(t, Unevaluated(nil))
}
