package turnexecutors

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AltairaLabs/PromptKit/runtime/v2/toolset"
)

// The provider stage offers and runs tools from the run's toolset alone, and
// re-reads it after each tool round, so a skill activated or a state entered
// mid-turn reaches the next round. Arena must hand the stage the run's own
// toolset, not a copy: the run recomputes that one.
func TestBuildProviderConfig_PassesTheRunsToolset(t *testing.T) {
	ts := toolset.NewSessionToolset(nil, toolset.Inputs{})
	cfg := buildProviderConfig(&TurnRequest{Toolset: ts})
	assert.Same(t, ts, cfg.Toolset)
	// The deprecated grants accessor stays unset: a skill's grants are its
	// activation in the toolset's inputs.
	assert.Nil(t, cfg.ToolGrants)
}
