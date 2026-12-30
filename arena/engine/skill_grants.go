package engine

import (
	"context"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/skills"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

// mcpToolPrefix starts the name of a tool a statically declared MCP server
// provides: mcp__<server>__<tool>.
const mcpToolPrefix = "mcp__"

// reportUnknownSkillGrants warns about each skill grant naming an MCP tool
// that no server lists, the kit's or the run's own (sessionMCP), and publishes
// it as skill.grant.unknown. Validation cannot check these names, because only
// a connected server knows its tools. The tool is not offered. Call it once
// per run, when the run's MCP sources are open.
func (e *Engine) reportUnknownSkillGrants(
	ctx context.Context, emitter *events.Emitter, sessionMCP []*tools.ToolDescriptor,
) {
	if e.skillsFactory == nil {
		return
	}
	provided := map[string]bool{}
	for _, name := range e.toolCatalog().Names() {
		provided[name] = true
	}
	for _, d := range sessionMCP {
		provided[d.Name] = true
	}
	for _, g := range e.skillsFactory.executor.RegisteredGrants() {
		for _, tool := range g.Tools {
			if !strings.HasPrefix(tool, mcpToolPrefix) || provided[tool] {
				continue
			}
			logger.Warn("skill grants an MCP tool no MCP server lists; it is not offered",
				"skill", g.Name, "tool", tool)
			if emitter != nil {
				emitter.SkillGrantUnknownCtx(ctx, g.Name, tool)
			}
		}
	}
}

// forgetsDeactivatedSkills reports whether the model stops being sent the
// instructions of a skill it deactivated (runtime.skills.deactivate:
// revoke_and_forget).
func (rt *runTools) forgetsDeactivatedSkills() bool {
	return rt.activeSet != nil && rt.engine.skillsFactory != nil &&
		rt.engine.skillsFactory.executor.DeactivateMode() == skills.DeactivateRevokeAndForget
}
