package engine

import (
	"testing"

	"github.com/AltairaLabs/PromptKit/runtime/v2/classify"
	"github.com/stretchr/testify/require"
)

// SetClassifyRegistry is the v2.8 setter, kept so the module stays compatible.
// PromptKit no longer reads a classify registry, so it must leave the inference
// registry the run wired untouched, and be safe on a nil orchestrator.
func TestSetClassifyRegistryLeavesInferenceRegistryAlone(t *testing.T) {
	h := &EvalOrchestrator{}
	h.SetClassifyRegistry(classify.NewRegistry())
	require.Nil(t, h.inferenceRegistry)

	var nilOrch *EvalOrchestrator
	require.NotPanics(t, func() { nilOrch.SetClassifyRegistry(classify.NewRegistry()) })
}
