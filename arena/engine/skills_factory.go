package engine

import (
	"sort"

	"github.com/AltairaLabs/PromptKit/runtime/v2/a2a/agenttools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/skills"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

// SkillsFactory owns the engine-wide skills executor.
//
// The executor is catalog and policy only: what skills exist, what the pack
// lets them grant, what activating one would grant. It holds no conversation
// state, so one serves every run. A run's state is its own skills.ActiveSet
// (runTools), which the runtime's skills capability binds the run's skill
// tools to.
type SkillsFactory struct {
	executor *skills.Executor
	// catalog is the discovered skill registry, kept so callers can enumerate
	// what exists without reaching inside the executor.
	catalog *skills.Registry
}

// packToolNames returns the tools a skill's allowed-tools may grant besides
// MCP tools: the config's own `tools:` entries, which the loader parses into
// the tool registry. A grant is a ceiling on what the run can execute, so it
// comes from the registry and nowhere else. The tools the config's MCP servers
// and A2A agents list are not pack tools; a skill grants an MCP tool by its
// mcp__ name, which the runtime accepts separately.
func packToolNames(toolRegistry *tools.Registry) []string {
	names := map[string]bool{}
	if toolRegistry != nil {
		for name, d := range toolRegistry.GetTools() {
			if d != nil && d.Mode != mcpToolMode && d.Mode != agenttools.ToolMode {
				names[name] = true
			}
		}
	}

	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
