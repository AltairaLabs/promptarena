package arenaconfig

import (
	"fmt"
	"maps"
	"slices"

	"github.com/AltairaLabs/PromptKit/runtime/v2/hooks"
)

// UnsupportedRuntimeHooks returns an error, in order of hook name, for each
// runtime.hooks entry that a run refuses. Arena runs session hooks only:
// provider and tool hooks are not wired into its turns, and its eval runner
// also runs assertions and objective checks, so an eval hook would fire for
// far more than the pack's evals.
func (c *Config) UnsupportedRuntimeHooks() []error {
	if c.Runtime == nil {
		return nil
	}
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(c.Runtime.Hooks)) {
		hook := c.Runtime.Hooks[name]
		if hook == nil {
			continue
		}
		switch hook.Hook {
		case hooks.HookTypeSession:
		case hooks.HookTypeProvider, hooks.HookTypeTool:
			errs = append(errs, fmt.Errorf(
				"runtime.hooks[%q]: Arena does not run %s hooks, only session hooks", name, hook.Hook))
		case hooks.HookTypeEval:
			errs = append(errs, fmt.Errorf(
				"runtime.hooks[%q]: Arena does not run eval hooks, only session hooks; "+
					"use runtime.evals to bind an eval type to a program", name))
		default:
			errs = append(errs, fmt.Errorf("runtime.hooks[%q]: unknown hook type %q", name, hook.Hook))
		}
	}
	return errs
}

// validateRuntimeHooks reports the runtime hooks that a run refuses, so that
// an author hears it before the first run.
func (v *ConfigValidator) validateRuntimeHooks() {
	v.errors = append(v.errors, v.config.UnsupportedRuntimeHooks()...)
}
