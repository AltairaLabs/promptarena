package engine

import (
	"context"
	"sync"

	"github.com/AltairaLabs/promptarena/v2/arena/assertions/memorystate"
	"github.com/AltairaLabs/promptarena/v2/arena/clientsim"

	"github.com/AltairaLabs/PromptKit/runtime/v2/capability"
	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/memory"
	"github.com/AltairaLabs/PromptKit/runtime/v2/skills"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/toolset"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

// Memory scope keys. A run's memories are addressed by scenario and run, so
// one scenario's recall cannot reach another's.
const (
	memoryScopeScenario = "scenario"
	memoryScopeRun      = "run"
)

// runTools is the tool state a single run owns.
//
// Arena executes a matrix: many runs as goroutines over one engine. The
// engine's catalog and registry are shared and read-only once built. What a
// run owns is its session toolset, which the provider stage offers and runs
// tools from, and the inputs it is computed from: the run's workflow state,
// its skill ActiveSet, its memory scope, its session MCP tools and its own
// HTTP executor (tools.HTTPExecutor caps response size per instance, so a run
// gets its own and earlier runs' traffic cannot exhaust its budget).
type runTools struct {
	engine *Engine

	// activeSet is this run's skill activation state, nil when the config
	// declares no skills.
	activeSet *skills.ActiveSet

	// memoryScope is the scope this run's memories are written under, nil when
	// memory is not configured. Kept so seed memories land in the same place
	// the run's tool calls will.
	memoryScope map[string]string

	// memoryStore is the engine's memory store, nil when memory is not
	// configured. Bound to the run context with the scope, so memory_contains
	// reads this run's memories and no other's.
	memoryStore memory.Store

	// http runs this run's live HTTP tools.
	http tools.Executor

	// client is the run's simulated client, which serves its client-mode
	// tools; nil when the scenario has none.
	client *clientsim.Session

	mu sync.Mutex
	// taskType is the run's prompt task outside a workflow.
	taskType string
	// transExec is the run's workflow TransitionExecutor, nil outside a
	// workflow. The workflow capability binds the run's workflow tools to it.
	transExec *workflow.TransitionExecutor
	// sessionMCP are the tools the run's scenario- and session-scoped MCP
	// sources listed.
	sessionMCP []*tools.ToolDescriptor

	ts *toolset.SessionToolset
}

// buildRunTools creates the per-run tool state. Its toolset is built by
// startToolset, once the run's workflow and MCP sources are open.
func (e *Engine) buildRunTools(scenarioID, runID string) *runTools {
	rt := &runTools{engine: e, http: tools.NewHTTPExecutor()}

	if e.memoryStore != nil {
		rt.memoryScope = map[string]string{
			memoryScopeScenario: scenarioID,
			memoryScopeRun:      runID,
		}
		rt.memoryStore = e.memoryStore
	}

	if e.skillsFactory != nil {
		rt.activeSet = skills.NewActiveSet()
	}

	return rt
}

// bindContext attaches this run's memory state to the run context, where the
// memory executor and the memory_contains assertion read it.
func (rt *runTools) bindContext(ctx context.Context) context.Context {
	if rt == nil {
		return ctx
	}
	if rt.memoryScope != nil {
		ctx = memory.WithScope(ctx, rt.memoryScope)
		ctx = memorystate.WithStore(ctx, rt.memoryStore)
	}
	return ctx
}

// startToolset builds the run's toolset for its first state: the workflow
// state the run starts in (transExec, nil outside a workflow) or, outside a
// workflow, taskType's prompt. sessionMCP are the tools the run's own MCP
// sources listed.
func (rt *runTools) startToolset(
	taskType string, transExec *workflow.TransitionExecutor, sessionMCP []*tools.ToolDescriptor,
) {
	rt.mu.Lock()
	rt.taskType, rt.transExec, rt.sessionMCP = taskType, transExec, sessionMCP
	rt.enterStateLocked()
	rt.ts = toolset.NewSessionToolset(rt.engine.toolCatalog(), rt.inputsLocked())
	rt.mu.Unlock()
}

// toolset returns the run's toolset, nil before startToolset.
func (rt *runTools) toolset() *toolset.SessionToolset {
	if rt == nil {
		return nil
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.ts
}

// stateChanged recomputes the run's tools for the workflow state it has just
// committed to, after applying that state's skills filter.
func (rt *runTools) stateChanged() {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.enterStateLocked()
	rt.recomputeLocked()
}

// recompute recomputes the run's tools for its inputs as they are now. The
// skills executor calls it after an activation or deactivation.
func (rt *runTools) recompute() {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.recomputeLocked()
}

func (rt *runTools) recomputeLocked() {
	if rt.ts != nil {
		rt.ts.Recompute(rt.inputsLocked())
	}
}

// enterStateLocked puts the run's skills in its current state: the state's
// skills filter applied, the preloaded skills it admits active.
func (rt *runTools) enterStateLocked() {
	if rt.activeSet == nil || rt.engine.skillsFactory == nil {
		return
	}
	filter := ""
	if state := rt.stateLocked(); state != nil {
		filter = state.Skills
	}
	if dropped := rt.engine.skillsFactory.executor.EnterState(rt.activeSet, filter); len(dropped) > 0 {
		logger.Info("skills: deactivated by workflow state filter", "filter", filter, "skills", dropped)
	}
}

// stateLocked returns the run's current workflow state, nil outside a
// workflow.
func (rt *runTools) stateLocked() *workflow.State {
	if rt.transExec == nil || rt.engine.workflowSpec == nil {
		return nil
	}
	return rt.engine.workflowSpec.States[rt.transExec.StateMachine().CurrentState()]
}

// inputsLocked returns the run's toolset inputs as they are now.
func (rt *runTools) inputsLocked() toolset.Inputs {
	view := capability.SessionView{Scope: rt.memoryScope}
	task := rt.taskType
	if state := rt.stateLocked(); state != nil {
		view.State = state
		task = state.PromptTask
		capability.SetValue(&view, workflow.SessionKey, rt.transExec)
	}
	view.PromptTools = rt.engine.promptTools(task)

	var skillGrants []toolset.SkillActivation
	if rt.activeSet != nil && rt.engine.skillsFactory != nil {
		capability.SetValue(&view, skills.SessionKey, rt.activeSet)
		capability.SetValue(&view, skills.ChangeKey, rt.recompute)
		for _, g := range rt.engine.skillsFactory.executor.GrantsIn(rt.activeSet) {
			skillGrants = append(skillGrants, toolset.SkillActivation{Name: g.Name, Tools: g.Tools, Revoked: g.Revoked})
		}
	}
	executors := []tools.Executor{rt.http}
	if rt.client != nil {
		executors = append(executors, rt.client.Executor())
	}
	return toolset.Inputs{
		View:            view,
		Skills:          skillGrants,
		SessionMCPTools: rt.sessionMCP,
		Executors:       executors,
	}
}

// skillInstructions returns the preloaded skills' instructions for the run's
// system prompt, as the runtime renders them for its current state; empty
// when it has none.
func (rt *runTools) skillInstructions() string {
	if rt == nil || rt.activeSet == nil || rt.engine.skillsFactory == nil {
		return ""
	}
	return rt.engine.skillsFactory.executor.PreloadedInstructions(rt.activeSet)
}

// promptTools returns the allowed_tools of task's prompt; nil when no prompt
// has that task.
func (e *Engine) promptTools(task string) []string {
	if task == "" || e.promptRegistry == nil {
		return nil
	}
	cfg, err := e.promptRegistry.LoadConfig(task)
	if err != nil || cfg == nil {
		return nil
	}
	return cfg.GetAllowedTools()
}
