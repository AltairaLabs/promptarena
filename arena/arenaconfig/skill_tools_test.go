package arenaconfig

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSkillAllowedToolIssues(t *testing.T) {
	defined := map[string]bool{"refund": true}

	tests := []struct {
		name     string
		allowed  []string
		skipBare bool
		want     []string
	}{
		{
			name:    "defined tool is accepted",
			allowed: []string{"refund"},
		},
		{
			name:    "MCP tool is accepted without a definition",
			allowed: []string{"mcp__github__create_issue"},
		},
		{
			name:    "unknown tool is an issue naming skill and tool",
			allowed: []string{"refund", "escalate"},
			want:    []string{`skill "billing": allowed-tools entry "escalate" is not a tool this pack defines`},
		},
		{
			name:    "glob is an issue",
			allowed: []string{"mcp__github__*"},
			want: []string{
				`skill "billing": allowed-tools entry "mcp__github__*" is a pattern; list each tool by its exact name`,
			},
		},
		{
			name:    "capability tool is not grantable",
			allowed: []string{"memory__recall"},
			want:    []string{`skill "billing": allowed-tools entry "memory__recall" is not a tool this pack defines`},
		},
		{
			name:     "skipBare accepts an unknown bare name",
			allowed:  []string{"lookup"},
			skipBare: true,
		},
		{
			name:     "skipBare still checks namespaced names",
			allowed:  []string{"memory__recall"},
			skipBare: true,
			want:     []string{`skill "billing": allowed-tools entry "memory__recall" is not a tool this pack defines`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SkillAllowedToolIssues("billing", tt.allowed, defined, tt.skipBare)
			assert.Equal(t, tt.want, got)
		})
	}
}
