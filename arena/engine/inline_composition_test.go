package engine

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

// minimalEngineForWorkflow builds an Engine directly (bypassing NewEngine's
// side-effecting buildMediaStorage/buildStateStore) with just the fields that
// initWorkflow reads.
func minimalEngineForWorkflow(cfg *arenaconfig.Config) *Engine {
	return &Engine{
		config:       cfg,
		toolRegistry: tools.NewRegistry(),
		// promptRegistry is not used by initWorkflow; nil is safe here.
		promptRegistry: (*prompt.Registry)(nil),
	}
}

// compositionWorkflow is a one-state workflow whose state runs composition name.
func compositionWorkflow(name string) *workflow.Spec {
	orchestration := workflow.OrchestrationComposition
	return &workflow.Spec{
		Version: 1,
		Entry:   "start",
		States: map[string]*workflow.State{
			"start": {PromptTask: "start-task", Orchestration: &orchestration, Composition: name},
		},
	}
}

func toolComposition(stepID string) *composition.Composition {
	return &composition.Composition{
		Version: 1,
		Steps:   []*composition.Step{{ID: stepID, Kind: composition.KindTool, Tool: "echo"}},
	}
}

// activeComposition runs initWorkflow, registers a run at the entry and
// returns the composition its state resolves to.
func activeComposition(t *testing.T, cfg *arenaconfig.Config) *composition.Composition {
	t.Helper()
	eng := minimalEngineForWorkflow(cfg)
	require.NoError(t, eng.initWorkflow())
	eng.workflowTransExec.RegisterRunAtState("run", &arenaconfig.Scenario{ID: "sc"}, nil, "start")
	return eng.buildCompositionResolver("run")()
}

// A workflow state finds the config's own compositions, with no pack loaded
// and none made up: the engine reads the config, never a pack.
func TestCompositionResolver_FindsConfigCompositionsWithoutAPack(t *testing.T) {
	cfg := &arenaconfig.Config{
		WorkflowSpec:     compositionWorkflow("flow"),
		CompositionSpecs: map[string]*composition.Composition{"flow": toolComposition("step1")},
	}

	comp := activeComposition(t, cfg)
	require.NotNil(t, comp)
	assert.Equal(t, "step1", comp.Steps[0].ID)
	assert.Nil(t, cfg.LoadedPack, "running a config must not build a pack")
}

// LoadedCompositions (what a pack_file supplies, or a Go caller sets) are
// found too, and the config's own composition wins on a shared name.
func TestCompositionResolver_ConfigCompositionsWinOverLoaded(t *testing.T) {
	cfg := &arenaconfig.Config{
		WorkflowSpec:       compositionWorkflow("flow"),
		CompositionSpecs:   map[string]*composition.Composition{"flow": toolComposition("from-config")},
		LoadedCompositions: map[string]*composition.Composition{"flow": toolComposition("from-pack")},
	}
	assert.Equal(t, "from-config", activeComposition(t, cfg).Steps[0].ID)

	cfg = &arenaconfig.Config{
		WorkflowSpec:       compositionWorkflow("flow"),
		LoadedCompositions: map[string]*composition.Composition{"flow": toolComposition("from-pack")},
	}
	assert.Equal(t, "from-pack", activeComposition(t, cfg).Steps[0].ID)
}

// A state naming a composition the config does not have resolves to none,
// while the same config's state naming one it has resolves to that one.
func TestCompositionResolver_UnknownComposition(t *testing.T) {
	comps := map[string]*composition.Composition{"flow": toolComposition("step1")}

	known := activeComposition(t, &arenaconfig.Config{WorkflowSpec: compositionWorkflow("flow"), CompositionSpecs: comps})
	require.NotNil(t, known)
	assert.Equal(t, "step1", known.Steps[0].ID)

	assert.Nil(t, activeComposition(t, &arenaconfig.Config{WorkflowSpec: compositionWorkflow("missing"), CompositionSpecs: comps}),
		"a state naming a composition the config lacks resolves to none")

	assert.Nil(t, activeComposition(t, &arenaconfig.Config{WorkflowSpec: compositionWorkflow("flow")}),
		"no compositions at all")
}
