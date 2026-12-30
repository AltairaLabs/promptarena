package engine

import (
	"context"

	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

// toolRegistryMetadataKey is the metadata key under which tool_exec evals and
// session hooks find the tools they can call.
const toolRegistryMetadataKey = "tool_registry"

type evalToolsKey struct{}

// evalToolsFromContext returns the run's own registry for evals and session
// hooks, nil when the run uses the engine's.
func evalToolsFromContext(ctx context.Context) *tools.Registry {
	reg, _ := ctx.Value(evalToolsKey{}).(*tools.Registry)
	return reg
}

// withRunEvalTools returns a context carrying the registry that the run's
// evals and session hooks call tools from: the tools the run's own MCP sources
// listed, ahead of a tool of the same name in the engine's registry. It holds
// every tool, not only the ones the prompt offers, because a check often runs
// one that the agent must not see. The engine's registry, which every run
// shares, is not changed. A no-op when the run's sources listed no tools.
func (e *Engine) withRunEvalTools(ctx context.Context) context.Context {
	own := sessionMCPToolsFromContext(ctx)
	if e.toolRegistry == nil || len(own) == 0 {
		return ctx
	}
	reg := e.toolRegistry.Detached()
	reg.AdoptExecutors(e.toolRegistry)

	all := e.toolRegistry.GetTools()
	for _, d := range own {
		all[d.Name] = d
	}
	for name, d := range all {
		// A copy: registering writes to the descriptor, and concurrent runs
		// share these.
		descriptor := *d
		if err := reg.Register(&descriptor); err != nil {
			logger.Warn("tool is not available to this run's evals", "tool", name, "error", err)
		}
	}
	return context.WithValue(ctx, evalToolsKey{}, reg)
}
