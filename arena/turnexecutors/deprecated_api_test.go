package turnexecutors

import (
	"context"
	"testing"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/hooks"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/storage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/toolset"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

// The v2.9.0 LoadTaskGuardrails signature still compiles the prompt's
// guardrails; with no store to pass, they evaluate with no media storage.
func TestLoadTaskGuardrails_DeprecatedSignatureCompilesWithoutStorage(t *testing.T) {
	probe := &mediaProbe{got: make(chan storage.MediaStorageService, 1)}
	evals.RegisterDefault(probe)

	got, err := LoadTaskGuardrails(
		registryWithValidators([]prompt.ValidatorConfig{{Type: probe.Type()}}), "chat", nil)
	require.NoError(t, err)
	require.Len(t, got, 1)

	got[0].AfterCall(context.Background(), &hooks.ProviderRequest{}, &hooks.ProviderResponse{
		Message: types.Message{Role: "assistant", Content: "a chart"},
	})
	select {
	case seen := <-probe.got:
		assert.Nil(t, seen, "the deprecated signature has no store to give the guardrail")
	default:
		t.Fatal("the guardrail never evaluated")
	}
}

// A request's deprecated ToolRegistry replaces the engine-wide registry, as it
// did in v2.9.0; without one the engine-wide registry is used.
func TestRegistryFor_PrefersTheRequestsRegistry(t *testing.T) {
	engineWide, perRun := tools.NewRegistry(), tools.NewRegistry()
	e := NewPipelineExecutor(engineWide, nil)

	assert.Same(t, perRun, e.registryFor(&TurnRequest{ToolRegistry: perRun}))
	assert.Same(t, engineWide, e.registryFor(&TurnRequest{}))
	assert.Same(t, engineWide, e.registryFor(nil))
}

// SetPreloadedSkillInstructions supplies the instructions for a turn whose
// request has no SkillInstructions accessor; the accessor wins when set.
func TestSkillInstructionsFor_DeprecatedSetterIsTheFallback(t *testing.T) {
	e := NewPipelineExecutor(tools.NewRegistry(), nil)
	assert.Empty(t, e.skillInstructionsFor(&TurnRequest{}))

	e.SetPreloadedSkillInstructions("preloaded")
	assert.Equal(t, "preloaded", e.skillInstructionsFor(&TurnRequest{}))
	assert.Equal(t, "per-state", e.skillInstructionsFor(&TurnRequest{
		SkillInstructions: func() string { return "per-state" },
	}))
}

// A turn that still relies on SkillToolGrants with no Toolset fails to build,
// on both the pipeline and the streaming paths, instead of silently offering
// none of the granted tools.
func TestSkillToolGrantsWithoutToolset_FailsTheTurn(t *testing.T) {
	grants := func() []string { return []string{"refund"} }
	e := NewPipelineExecutor(tools.NewRegistry(), nil)
	req := &TurnRequest{
		Provider:        &mockNonMockProvider{},
		Scenario:        &arenaconfig.Scenario{TaskType: "unused"},
		SkillToolGrants: grants,
	}

	_, err := e.buildStagePipeline(req, map[string]string{})
	require.ErrorIs(t, err, errSkillToolGrantsWithoutToolset)
	chunks := make(chan MessageStreamChunk, 1)
	e.executeStreaming(t.Context(), req, &types.Message{Role: "user"}, chunks)
	require.ErrorIs(t, (<-chunks).Error, errSkillToolGrantsWithoutToolset)

	assert.NoError(t, checkSkillToolGrants(&TurnRequest{
		SkillToolGrants: grants, Toolset: &toolset.SessionToolset{},
	}), "with a Toolset the toolset applies skill grants")
	assert.NoError(t, checkSkillToolGrants(&TurnRequest{}))
}
