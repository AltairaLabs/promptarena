package arenaconfig

import (
	"fmt"
	"strings"
)

// mcpToolPrefix starts the name of every tool an MCP server provides. A pack
// doesn't declare MCP servers, so such a name can't be checked until the
// servers connect; the runtime warns then.
const mcpToolPrefix = "mcp__"

// SkillAllowedToolIssues returns one message per entry of a skill's
// allowed-tools that the skill could never be granted:
//
//   - a pattern (`*`, `?` or `[`): skills name exact tools, unlike a prompt's
//     allowed_tools;
//   - a name that isn't an MCP tool and isn't in defined, unless skipBare is
//     set and the name has no namespace (a source-backed MCP server's tools have
//     bare names that aren't known until it runs).
//
// packc and `promptarena validate` both report these as errors, so the two
// never disagree.
func SkillAllowedToolIssues(skill string, allowed []string, defined map[string]bool, skipBare bool) []string {
	var issues []string
	for _, tool := range allowed {
		switch {
		case strings.ContainsAny(tool, "*?["):
			issues = append(issues, fmt.Sprintf(
				"skill %q: allowed-tools entry %q is a pattern; list each tool by its exact name", skill, tool))
		case strings.HasPrefix(tool, mcpToolPrefix), defined[tool]:
		case skipBare && !strings.Contains(tool, "__"):
		default:
			issues = append(issues, fmt.Sprintf(
				"skill %q: allowed-tools entry %q is not a tool this pack defines", skill, tool))
		}
	}
	return issues
}
