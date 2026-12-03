package engine

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/mcpsource"

	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

// scenarioVariables extracts a string map from the scenario's variables block
// for use in MCP source arg templating ({{scenario.<key>}} expansion).
// Returns nil when the scenario is nil or has no variables.
func scenarioVariables(sc *arenaconfig.Scenario) map[string]string {
	if sc == nil || len(sc.Variables) == 0 {
		return nil
	}
	out := make(map[string]string, len(sc.Variables))
	for k, v := range sc.Variables {
		out[k] = v
	}
	return out
}

// openScenarioSessionMCPSources opens scenario- and session-scoped MCPSource
// entries for this run. The returned cleanup closure must be called (via
// defer) to tear down the opens; it's always safe to call even on the
// success-return path. When no source-backed entries are configured, the
// cleanup is a no-op.
//
// Each executeRun invocation is one session (= one trial). To allow
// concurrent runs of source-backed MCP entries that present at different
// URLs under the same logical name, this function forks the engine's
// MCP registry and runs the scenario+session opens against the fork. The
// returned per-run registry is attached to runCtx so MCPExecutor routes
// to the run's own server set; on cleanup the fork is unregistered and
// dropped.
func (e *Engine) openScenarioSessionMCPSources(
	ctx context.Context,
	scenario *arenaconfig.Scenario,
	scenarioID, runID string,
) (runCtx context.Context, cleanup func(), err error) {
	cleanup = func() {}
	if e.mcpSourceScope == nil || len(e.mcpConfig) == 0 {
		return ctx, cleanup, nil
	}

	// Per-run forked registry isolates this run's session-scoped servers
	// from concurrent runs that may use the same logical names.
	runMCPRegistry := e.mcpRegistry.Fork()
	runScope := newSessionMCPSourceScope(runMCPRegistry)
	// An engine without a tool registry runs no tools, so there is nothing to
	// list the sources' tools for.
	runScope.listTools = e.toolRegistry != nil
	runScope.baseDir = e.configBaseDir()
	runCtx = tools.WithMCPRegistry(ctx, runMCPRegistry)

	scenarioVars := scenarioVariables(scenario)
	if openErr := runScope.OpenAll(
		runCtx, mcpsource.ScopeScenario, scenarioID, scenarioVars,
		e.mcpSkillSources, e.mcpConfig,
	); openErr != nil {
		return ctx, cleanup, fmt.Errorf("open scenario-scoped MCP sources: %v", openErr)
	}
	closeScenario := func() {
		for _, cerr := range runScope.CloseAll(mcpsource.ScopeScenario, scenarioID) {
			logger.Warn("mcp source close failed (scenario scope)", "error", cerr)
		}
	}

	if openErr := runScope.OpenAll(
		runCtx, mcpsource.ScopeSession, runID, scenarioVars,
		e.mcpSkillSources, e.mcpConfig,
	); openErr != nil {
		closeScenario()
		return ctx, cleanup, fmt.Errorf("open session-scoped MCP sources: %v", openErr)
	}
	closeSession := func() {
		for _, cerr := range runScope.CloseAll(mcpsource.ScopeSession, runID) {
			logger.Warn("mcp source close failed (session scope)", "error", cerr)
		}
	}

	// Carry this run's open sandbox container IDs on the context so the session
	// metadata can expose them to hooks (e.g. a workspace-capture hook). They
	// live on the per-run runScope, not the engine's shared scope.
	runCtx = withSandboxContainerIDs(runCtx, runScope.containerIDs())
	runCtx = withSandboxPorts(runCtx, runScope.ports())
	runCtx = withEvalDelivery(runCtx, runScope.deliverEvalFiles)
	// The run's toolset offers what these sources listed; the engine's
	// registry, shared by every run, never holds them.
	runCtx = withSessionMCPTools(runCtx, runScope.listedTools())

	return runCtx, func() {
		closeSession()
		closeScenario()
	}, nil
}

type sessionMCPToolsKey struct{}

// withSessionMCPTools returns a context carrying the tools a run's own MCP
// sources listed. A no-op when there are none.
func withSessionMCPTools(ctx context.Context, ds []*tools.ToolDescriptor) context.Context {
	if len(ds) == 0 {
		return ctx
	}
	return context.WithValue(ctx, sessionMCPToolsKey{}, ds)
}

// sessionMCPToolsFromContext returns the tools a run's own MCP sources
// listed, nil when none were set.
func sessionMCPToolsFromContext(ctx context.Context) []*tools.ToolDescriptor {
	ds, _ := ctx.Value(sessionMCPToolsKey{}).([]*tools.ToolDescriptor)
	return ds
}

type sandboxContainersKey struct{}

// withSandboxContainerIDs returns a context carrying the open sandbox container
// IDs (keyed by server name). A no-op when ids is empty.
func withSandboxContainerIDs(ctx context.Context, ids map[string]string) context.Context {
	if len(ids) == 0 {
		return ctx
	}
	return context.WithValue(ctx, sandboxContainersKey{}, ids)
}

// sandboxContainerIDsFromContext returns the sandbox container IDs carried by
// ctx, or nil when none were set.
func sandboxContainerIDsFromContext(ctx context.Context) map[string]string {
	ids, _ := ctx.Value(sandboxContainersKey{}).(map[string]string)
	return ids
}

type sandboxPortsKey struct{}

// withSandboxPorts returns a context carrying the open sandboxes' extra
// published ports (server name → container port → host URL). A no-op when
// ports is empty.
func withSandboxPorts(ctx context.Context, ports map[string]map[string]string) context.Context {
	if len(ports) == 0 {
		return ctx
	}
	return context.WithValue(ctx, sandboxPortsKey{}, ports)
}

// sandboxPortsFromContext returns the sandbox ports carried by ctx, or nil
// when none were set.
func sandboxPortsFromContext(ctx context.Context) map[string]map[string]string {
	ports, _ := ctx.Value(sandboxPortsKey{}).(map[string]map[string]string)
	return ports
}

type evalDeliveryKey struct{}

// withEvalDelivery returns a context carrying the run's eval-file delivery:
// the step that copies when: eval mounts into its sandboxes.
func withEvalDelivery(ctx context.Context, deliver func(context.Context) error) context.Context {
	return context.WithValue(ctx, evalDeliveryKey{}, deliver)
}

// deliverEvalFiles copies the run's when: eval mounts into its sandboxes. It
// runs after the last turn and before evaluation, so the files are there for
// the evals and were never there for the agent. A no-op without a sandbox.
func deliverEvalFiles(ctx context.Context) error {
	deliver, _ := ctx.Value(evalDeliveryKey{}).(func(context.Context) error)
	if deliver == nil {
		return nil
	}
	if err := deliver(ctx); err != nil {
		return fmt.Errorf("deliver eval files: %w", err)
	}
	return nil
}

// configBaseDir is the absolute config directory, which relative mount
// sources resolve against. Empty when the engine has no config path.
func (e *Engine) configBaseDir() string {
	if e.config == nil || e.config.ConfigDir == "" {
		return ""
	}
	abs, err := filepath.Abs(e.config.ConfigDir)
	if err != nil {
		return e.config.ConfigDir
	}
	return abs
}
