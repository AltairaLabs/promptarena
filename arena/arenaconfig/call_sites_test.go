package arenaconfig

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/packspec"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
)

// An unbound provider inside a foreach has to be found before the run starts,
// as one anywhere else is.
func TestCompositionCallSites_InsideForeach(t *testing.T) {
	comps := map[string]*composition.Composition{
		"triage": {Steps: []*composition.Step{{
			ID: "investigate", Kind: composition.KindForeach,
			Step: &packspec.ForeachInnerStep{Kind: composition.KindAgent, PromptTask: "investigate", Provider: "careful"},
		}}},
	}

	assert.Equal(t, []prompt.CallSite{{
		Site: `composition "triage" step "investigate.step"`, Key: "careful", NeedsTools: true,
	}}, CompositionCallSites(comps, nil))
}
