package engine

import (
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/a2a/agenttools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/capability"
	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/mediagen"
	"github.com/AltairaLabs/PromptKit/runtime/v2/memory"
	"github.com/AltairaLabs/PromptKit/runtime/v2/skills"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/toolset"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

// Arena decides no tool offer itself. Every run's tools come from PromptKit's
// runtime: one catalog for the engine, built here, and one
// toolset.SessionToolset per run (run_tools.go), which the provider stage
// offers and runs tools from. The runtime capabilities (workflow, skills,
// memory, media, a2a) decide per state which of their tools a run is offered;
// the prompt's allowed_tools select the rest.
//
// The engine's tools.Registry holds what the config declares: its tools, the
// tools its MCP servers and A2A agents list, and the executors that run them.
// Capability tools are never registered there.

// toolCatalog returns the engine's tool catalog, building it on first use:
// after NewEngineFromConfig has initialized the workflow and memory and the
// run-scoped MCP sources have registered their tools.
func (e *Engine) toolCatalog() *toolset.Catalog {
	e.catalogMu.Lock()
	defer e.catalogMu.Unlock()
	if e.catalog == nil {
		e.catalog = e.buildToolCatalogLocked()
	}
	return e.catalog
}

// registryToolsLocked returns the registry's tools by where they came from. An
// MCP server that changed its list has its new tools in hostMCP. The caller
// holds e.catalogMu.
func (e *Engine) registryToolsLocked() (pack, hostMCP, bridges []*tools.ToolDescriptor) {
	if e.toolRegistry == nil {
		return nil, nil, nil
	}
	for _, d := range sortedRegistryTools(e.toolRegistry) {
		switch d.Mode {
		case mcpToolMode:
			if server, _, ok := strings.Cut(strings.TrimPrefix(d.Name, mcpToolPrefix), tools.NamespaceSep); ok {
				if _, changed := e.mcpChanged[server]; changed {
					continue
				}
			}
			hostMCP = append(hostMCP, d)
		case agenttools.ToolMode:
			bridges = append(bridges, d)
		default:
			pack = append(pack, d)
		}
	}
	for _, server := range slices.Sorted(maps.Keys(e.mcpChanged)) {
		hostMCP = append(hostMCP, e.mcpChanged[server]...)
	}
	return pack, hostMCP, bridges
}

// buildToolCatalogLocked builds the catalog from the registry's tools and the
// runtime capabilities the config enables. The caller holds e.catalogMu.
func (e *Engine) buildToolCatalogLocked() *toolset.Catalog {
	pack, hostMCP, bridges := e.registryToolsLocked()
	var executors []tools.Executor
	if e.toolRegistry != nil {
		executors = e.toolRegistry.Executors()
	}
	cat, err := toolset.NewCatalog(toolset.Sources{
		PackTools:    pack,
		Capabilities: e.toolCapabilities(bridges),
		HostMCPTools: hostMCP,
		Executors:    executors,
	})
	if err != nil {
		// Only a capability whose Tools fails, or an override without a patch,
		// fails here; Arena passes neither.
		logger.Warn("tool catalog could not be built; runs are offered no tools", "error", err)
		cat, _ = toolset.NewCatalog(toolset.Sources{})
	}
	return cat
}

// mcpToolMode is the Mode of every tool an MCP server lists.
const mcpToolMode = "mcp"

// toolCapabilities returns the runtime capabilities the config enables.
// bridges are the tools the config's A2A agents listed.
func (e *Engine) toolCapabilities(bridges []*tools.ToolDescriptor) []capability.Capability {
	var caps []capability.Capability
	if e.workflowSpec != nil {
		caps = append(caps, workflow.NewCapability(e.workflowSpec))
	}
	if e.skillsFactory != nil {
		caps = append(caps, skills.NewCapability(e.skillsFactory.executor))
	}
	if e.memoryStore != nil {
		// A run's scope always carries its run ID, so every run has a subject.
		caps = append(caps, memory.NewCapability(memory.CapabilityConfig{
			Store: e.memoryStore, SubjectKey: memoryScopeRun,
		}))
	}
	if e.providerRegistry != nil {
		caps = append(caps, mediagen.NewCapability(e.providerRegistry.Base()))
	}
	if len(bridges) > 0 {
		// The registry holds the a2a executor (startAndRegisterA2AAgents); the
		// catalog supplies it, so the capability binds none of its own.
		caps = append(caps, agenttools.NewCapability(agenttools.Config{Bridges: bridges}))
	}
	return caps
}

// sortedRegistryTools returns every tool the registry holds, sorted by name.
func sortedRegistryTools(r *tools.Registry) []*tools.ToolDescriptor {
	all := r.GetTools()
	out := make([]*tools.ToolDescriptor, 0, len(all))
	for _, d := range all {
		if d != nil {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
