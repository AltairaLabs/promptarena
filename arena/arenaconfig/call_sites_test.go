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

// Every role of a team is a call site of its own, and needs tools: each member
// gets the team's, whatever its prompt lists.
func TestCompositionCallSites_RolesOfATeam(t *testing.T) {
	comps := map[string]*composition.Composition{
		"investigate": {Steps: []*composition.Step{{
			ID: "find_cause", Kind: composition.KindTeam, Roles: []string{"lead", "worker", "helper"},
		}}},
	}

	assert.Equal(t, []prompt.CallSite{
		{Site: `composition "investigate" step "find_cause" role "lead"`, Key: "careful", NeedsTools: true},
		{Site: `composition "investigate" step "find_cause" role "worker"`, Key: "fast", NeedsTools: true},
	}, CompositionCallSites(comps, map[string]string{"lead": "careful", "worker": "fast"}))
}
