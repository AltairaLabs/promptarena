package arenaconfig

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
)

func hooksConfig(kinds map[string]string) *Config {
	hooks := map[string]*config.ExecHook{}
	for name, kind := range kinds {
		hooks[name] = &config.ExecHook{Hook: kind, ExecBinding: config.ExecBinding{Command: "/bin/true"}}
	}
	return &Config{Runtime: &config.RuntimeConfigSpec{Hooks: hooks}}
}

// Validate reports every runtime hook a run refuses, sorted by name. Before, a
// config with one passed validation and then failed to run (#473).
func TestValidate_RuntimeHooksARunRefuses(t *testing.T) {
	cfg := hooksConfig(map[string]string{
		"score": "eval", "audit": "provider", "gate": "tool", "typo": "sesion", "capture": "session",
	})
	v := NewConfigValidatorWithPath(cfg, "")
	require.Error(t, v.Validate())

	var got []string
	for _, e := range v.GetErrors() {
		if strings.HasPrefix(e, "runtime.") {
			got = append(got, e)
		}
	}
	assert.Equal(t, []string{
		`runtime.hooks["audit"]: Arena does not run provider hooks, only session hooks`,
		`runtime.hooks["gate"]: Arena does not run tool hooks, only session hooks`,
		`runtime.hooks["score"]: Arena does not run eval hooks, only session hooks; ` +
			`use runtime.evals to bind an eval type to a program`,
		`runtime.hooks["typo"]: unknown hook type "sesion"`,
	}, got)
}

// A session hook, an empty entry and no runtime at all are fine.
func TestUnsupportedRuntimeHooks_None(t *testing.T) {
	assert.Empty(t, (&Config{}).UnsupportedRuntimeHooks())
	cfg := hooksConfig(map[string]string{"capture": "session"})
	cfg.Runtime.Hooks["empty"] = nil
	assert.Empty(t, cfg.UnsupportedRuntimeHooks())
}
