package engine

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/mcp"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

// An MCP server can change its tool list while the engine is up. A run keeps
// the tools it started with, so that its result does not depend on when the
// change came; it is told of the change as mcp.tools.changed. Runs that start
// afterwards get the new list, through a new catalog.
//
// This covers the servers mcp_servers declares by command or url. The registry
// reports a change by server name only, and concurrent runs each open their
// own instance of a source-backed server under one name.

// mcpToolsListener passes the MCP registry's list changes to the engine. The
// registry takes its callback when it is created, before there is an engine.
type mcpToolsListener struct {
	mu sync.Mutex
	fn func(server string, listed []mcp.Tool)
}

func (l *mcpToolsListener) attach(fn func(server string, listed []mcp.Tool)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fn = fn
}

// changed is the registry's OnToolsChanged.
func (l *mcpToolsListener) changed(server string, listed []mcp.Tool) {
	l.mu.Lock()
	fn := l.fn
	l.mu.Unlock()
	if fn != nil {
		fn(server, listed)
	}
}

// watchMCPTools has emitter publish the list changes rt does not take, until
// the returned function is called. Call it before startToolset: a change that
// comes in between is then either in the run's tools or published.
func (e *Engine) watchMCPTools(rt *runTools, emitter *events.Emitter) (stop func()) {
	e.catalogMu.Lock()
	defer e.catalogMu.Unlock()
	if e.mcpWatchers == nil {
		e.mcpWatchers = map[*runTools]*events.Emitter{}
	}
	e.mcpWatchers[rt] = emitter
	return func() {
		e.catalogMu.Lock()
		defer e.catalogMu.Unlock()
		delete(e.mcpWatchers, rt)
	}
}

// mcpToolsChanged takes a server's new tool list: later runs' catalog has it,
// and each run in progress is told.
func (e *Engine) mcpToolsChanged(server string, listed []mcp.Tool) {
	i := slices.IndexFunc(e.config.MCPServers, func(s config.MCPServerConfig) bool { return s.Name == server })
	if i < 0 || e.config.MCPServers[i].Source != "" {
		return
	}
	serverCfg, _ := e.mcpRegistry.GetServerConfig(server)
	ds := mcpServerDescriptors(&serverCfg, listed)

	e.catalogMu.Lock()
	if e.mcpChanged == nil {
		e.mcpChanged = map[string][]*tools.ToolDescriptor{}
	}
	e.mcpChanged[server] = ds
	if e.catalog != nil {
		_, hostMCP, _ := e.registryToolsLocked()
		e.catalog = e.catalog.WithHostTools(nil, hostMCP)
	}
	watchers := make(map[*runTools]*events.Emitter, len(e.mcpWatchers))
	for rt, emitter := range e.mcpWatchers {
		watchers[rt] = emitter
	}
	e.catalogMu.Unlock()

	for rt, emitter := range watchers {
		if data := rt.heldMCPChange(server, ds); data != nil {
			logger.Info("MCP server's tool list changed; the run keeps the tools it started with",
				"server", server, "added", data.Added, "removed", data.Removed)
			if emitter != nil {
				emitter.MCPToolsChangedCtx(context.Background(), data)
			}
		}
	}
}

// heldMCPChange returns how server's tools now differ from those the run
// started with, or nil when they don't.
func (rt *runTools) heldMCPChange(server string, now []*tools.ToolDescriptor) *events.MCPToolsChangedData {
	ts := rt.toolset()
	if ts == nil {
		return nil // its toolset is still to be built, on the new catalog
	}
	prefix := mcpToolPrefix + server + tools.NamespaceSep
	held := map[string]bool{}
	for _, name := range ts.Catalog().Names() {
		if strings.HasPrefix(name, prefix) {
			held[name] = true
		}
	}
	data := &events.MCPToolsChangedData{Server: server}
	promptTools := rt.promptTools()
	for _, d := range now {
		if held[d.Name] {
			delete(held, d.Name)
			continue
		}
		data.Added = append(data.Added, d.Name)
		if slices.ContainsFunc(promptTools, func(entry string) bool {
			return strings.HasSuffix(entry, "*") && tools.MatchToolPattern(entry, d.Name)
		}) {
			data.GlobAdmitted = append(data.GlobAdmitted, d.Name)
		}
	}
	for name := range held {
		data.Removed = append(data.Removed, name)
	}
	if len(data.Added) == 0 && len(data.Removed) == 0 {
		return nil
	}
	slices.Sort(data.Added)
	slices.Sort(data.GlobAdmitted)
	slices.Sort(data.Removed)
	return data
}

// promptTools returns the allowed_tools of the prompt the run is on now.
func (rt *runTools) promptTools() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	task := rt.taskType
	if state := rt.stateLocked(); state != nil {
		task = state.PromptTask
	}
	return rt.engine.promptTools(task)
}

// mcpServerDescriptors returns the descriptors of the tools a declared server
// listed, named mcp__<server>__<tool>, without those its tool filter hides.
func mcpServerDescriptors(server *mcp.ServerConfig, listed []mcp.Tool) []*tools.ToolDescriptor {
	out := make([]*tools.ToolDescriptor, 0, len(listed))
	for i := range listed {
		if server.ToolFilter != nil && !server.ToolFilter.Includes(listed[i].Name) {
			continue
		}
		out = append(out, mcpToolDescriptor(mcpToolPrefix+server.Name+tools.NamespaceSep+listed[i].Name, &listed[i]))
	}
	return out
}
