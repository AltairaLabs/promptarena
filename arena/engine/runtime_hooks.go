package engine

import (
	"errors"
	"fmt"

	"github.com/AltairaLabs/PromptKit/runtime/v2/hooks"
)

// applyRuntimeHooks wires the pass-through runtime config (config.Runtime) into
// the engine. Arena wraps the runtime, so hooks declared under `runtime:` are
// turned into runtime hooks with the SAME builder the SDK uses
// (hooks.BuildExecHooks) — the two never drift.
//
// Currently only session-type hooks are threaded into the engine (they fire the
// SessionHook lifecycle around each run). Provider, tool and eval hooks declared
// in config are rejected with a clear error, because Arena does not consume
// them — failing loudly beats silently dropping them.
func (e *Engine) applyRuntimeHooks() error {
	if e.config == nil || e.config.Runtime == nil || len(e.config.Runtime.Hooks) == 0 {
		return nil
	}
	rc := e.config.Runtime
	if err := errors.Join(e.config.UnsupportedRuntimeHooks()...); err != nil {
		return err
	}

	sandboxes, err := hooks.ResolveSandboxes(rc.Sandboxes)
	if err != nil {
		return fmt.Errorf("resolving sandboxes: %w", err)
	}
	// Only session hooks are left: UnsupportedRuntimeHooks refused the others.
	_, _, session, err := hooks.BuildExecHooks(rc.Hooks, sandboxes)
	if err != nil {
		return err
	}
	if len(session) == 0 {
		return nil
	}

	opts := make([]hooks.Option, 0, len(session))
	for _, h := range session {
		opts = append(opts, hooks.WithSessionHook(h))
	}
	e.WithSessionHooks(hooks.NewRegistry(opts...))
	return nil
}
