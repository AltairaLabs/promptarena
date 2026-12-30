package engine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/skills"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

const mcpGrantSkillDoc = `---
name: repo
description: Work with the repository
allowed-tools: [mcp__git__clone, mcp__git__push, mcp__git__blame, issue_refund]
---
Use the repository tools.
`

// Each skill grant naming an MCP tool that neither the kit's servers nor the
// run's own list is reported once per run (#584). Other grants are not.
func TestReportUnknownSkillGrants(t *testing.T) {
	e := newSkillsEngine(t, mcpGrantSkillDoc, []string{"issue_refund", "mcp__git__clone"})
	bus := events.NewEventBus()
	got := make(chan *events.SkillGrantUnknownData, 8)
	bus.Subscribe(events.EventSkillGrantUnknown, func(ev *events.Event) {
		got <- ev.Data.(*events.SkillGrantUnknownData)
	})

	e.reportUnknownSkillGrants(context.Background(), events.NewEmitter(bus, "run", "run", "conv"),
		[]*tools.ToolDescriptor{{Name: "mcp__git__push"}})
	bus.Close()
	close(got)

	var reported []events.SkillGrantUnknownData
	for d := range got {
		reported = append(reported, *d)
	}
	assert.Equal(t, []events.SkillGrantUnknownData{{Skill: "repo", Tool: "mcp__git__blame"}}, reported)
}

// The kit's runtime.skills.deactivate sets what skill__deactivate does, and
// only revoke_and_forget strips instructions from what the model is sent
// (#583). Before, Arena always revoked.
func TestDiscoverSkills_DeactivateMode(t *testing.T) {
	dir := writeSkill(t, mcpGrantSkillDoc)
	for mode, want := range map[string]struct {
		mode   skills.DeactivateMode
		forget bool
	}{
		"":                  {skills.DeactivateRevoke, false},
		"noop":              {skills.DeactivateNoop, false},
		"revoke_and_forget": {skills.DeactivateRevokeAndForget, true},
	} {
		t.Run("mode="+mode, func(t *testing.T) {
			f, err := discoverSkills(deactivateConfig(dir, mode), tools.NewRegistry())
			require.NoError(t, err)
			assert.Equal(t, want.mode, f.executor.DeactivateMode())
			rt := (&Engine{skillsFactory: f}).buildRunTools("sc", "run")
			assert.Equal(t, want.forget, rt.forgetsDeactivatedSkills())
		})
	}

	_, err := discoverSkills(deactivateConfig(dir, "forget"), tools.NewRegistry())
	assert.ErrorContains(t, err, `unknown mode "forget"`)
}

func deactivateConfig(dir, mode string) *arenaconfig.Config {
	cfg := &arenaconfig.Config{LoadedSkillSources: []prompt.SkillSourceConfig{{Path: dir}}}
	if mode != "" {
		cfg.Runtime = &config.RuntimeConfigSpec{Skills: &config.SkillsConfig{Deactivate: mode}}
	}
	return cfg
}
