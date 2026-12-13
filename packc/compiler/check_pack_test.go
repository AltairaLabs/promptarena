package compiler

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/packspec"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

func compositionPack(wf *workflow.Spec) *prompt.Pack {
	return &prompt.Pack{Pack: packspec.Pack{
		ID: "p", Name: "p", Version: "1.0.0",
		TemplateEngine: &prompt.TemplateEngineInfo{Version: "v1", Syntax: "{{variable}}"},
		Prompts: map[string]*packspec.Prompt{
			"q": {ID: "q", Name: "q", Version: "1.0.0", SystemTemplate: "q"},
		},
		Workflow: wf,
		Compositions: map[string]*composition.Composition{
			"flow": {Version: 1, Steps: []*composition.Step{{ID: "s", Kind: composition.KindPrompt, PromptTask: "q"}}},
		},
	}}
}

// A composition the workflow references is not reported as unreferenced.
// The pack stage used to validate a copy with no workflow, so every pack
// with compositions got "no workflow references them".
func TestCheckPack_ReferencedCompositionIsNotReportedUnreferenced(t *testing.T) {
	pack := compositionPack(&workflow.Spec{
		Version: 1, Entry: "run",
		States: map[string]*workflow.State{"run": {
			PromptTask:    "q",
			Orchestration: packspec.Ptr(workflow.OrchestrationComposition),
			Composition:   "flow",
		}},
	})
	r := &CheckResult{}
	r.checkPack(pack, t.TempDir(), "config.arena.yaml")

	require.Empty(t, r.Errors, messages(r.Errors))
	warnings := messages(r.Warnings)
	assert.NotContains(t, warnings, "no workflow references")
	assert.NotContains(t, warnings, "not referenced by any workflow state")
}

// A finding is reported once, under the stage that found it, never again
// under the pack stage.
func TestCheckPack_ReportsEachFindingOnce(t *testing.T) {
	pack := compositionPack(nil)
	r := &CheckResult{}
	r.checkPack(pack, t.TempDir(), "config.arena.yaml")

	var unreferenced []string
	for _, p := range r.Warnings {
		if p.Message == "compositions defined but no workflow references them" {
			unreferenced = append(unreferenced, p.Stage)
		}
	}
	assert.Equal(t, []string{StageCompositions}, unreferenced, "reported once, under compositions")

	seen := map[string]string{}
	for _, p := range append(append([]Problem{}, r.Errors...), r.Warnings...) {
		if stage, dup := seen[p.Message]; dup {
			t.Errorf("%q reported under %s and %s", p.Message, stage, p.Stage)
		}
		seen[p.Message] = p.Stage
	}
}
