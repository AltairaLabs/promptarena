package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	arenastore "github.com/AltairaLabs/promptarena/v2/arena/statestore"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

const roleSystem = "system"

// resolveWorkflowStartState maps a scenario's task_type to the workflow state it
// should start in. An empty task_type defaults to the workflow entry. A task_type
// matching the entry state's prompt_task resolves to the entry (which also
// disambiguates when several states share a prompt_task). A task_type matching
// exactly one non-entry state pins that state — enabling single-stage unit tests.
// No match, or an ambiguous non-entry match, is a hard error so the previously
// silent override surfaces as a clear config failure.
func resolveWorkflowStartState(spec *workflow.Spec, taskType string) (string, error) {
	if taskType == "" {
		return spec.Entry, nil
	}
	if entry := spec.States[spec.Entry]; entry != nil && entry.PromptTask == taskType {
		return spec.Entry, nil
	}

	var matches []string
	for name, st := range spec.States {
		if st != nil && st.PromptTask == taskType {
			matches = append(matches, name)
		}
	}
	sort.Strings(matches)

	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return "", fmt.Errorf(
			"scenario task_type %q matches no workflow state's prompt_task (valid: %s)",
			taskType, strings.Join(workflowPromptTasks(spec), ", "))
	default:
		return "", fmt.Errorf(
			"scenario task_type %q is ambiguous: matches workflow states %s (give them distinct prompt_task values)",
			taskType, strings.Join(matches, ", "))
	}
}

// workflowPromptTasks returns the sorted, de-duplicated prompt_task values
// declared across a workflow spec's states, for error diagnostics.
func workflowPromptTasks(spec *workflow.Spec) []string {
	seen := make(map[string]struct{}, len(spec.States))
	tasks := make([]string, 0, len(spec.States))
	for _, st := range spec.States {
		if st == nil {
			continue
		}
		if _, ok := seen[st.PromptTask]; ok {
			continue
		}
		seen[st.PromptTask] = struct{}{}
		tasks = append(tasks, st.PromptTask)
	}
	sort.Strings(tasks)
	return tasks
}

// initWorkflow sets up the engine's workflow when config.WorkflowSpec is
// present. Which workflow tools a run is offered, and when, is the runtime's
// workflow capability's decision (tool_catalog.go); each run's own
// TransitionExecutor runs them.
//
// A commit updates scenario.TaskType so that the next pipeline turn uses the
// destination state's prompt from the PromptRegistry.
func (e *Engine) initWorkflow() error {
	if err := e.checkCompositionSupport(); err != nil {
		return err
	}
	if e.config.WorkflowSpec == nil {
		return nil
	}

	spec := e.config.WorkflowSpec

	// The prompt registry is what lets a run hand a turn over to a destination
	// state mid-flight rather than waiting for the next scripted turn; without
	// one, ResolverForRun returns nil and the pre-resolver behavior stands.
	transExec := newWorkflowTransitionExecutor(spec)
	transExec.setPromptRegistry(e.promptRegistry)

	e.workflowSpec = spec
	e.workflowTransExec = transExec

	return e.checkCallSiteProviders()
}

// checkCallSiteProviders fails the run before it starts when a composition
// step names a provider key (RFC 0017) that this config binds nothing to, or
// binds to something that cannot run the call. Without it the step would fail
// at the turn that reaches it.
//
// It checks the config's own wiring and nothing else. A loaded pack's
// requires.providers is the pack's business, and the pack_file loader checked
// the pack against it.
func (e *Engine) checkCallSiteProviders() error {
	sites := arenaconfig.CompositionCallSites(e.config.RunCompositions(), e.config.LoadedPromptProviders)
	if len(sites) == 0 {
		return nil
	}
	var binding evals.ProviderBinding
	if e.evalOrchestrator != nil {
		binding = e.evalOrchestrator.providerBinding
	}
	var problems []string
	for _, site := range sites {
		if msg := checkCallSite(site, binding); msg != "" {
			problems = append(problems, msg)
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("composition steps cannot resolve their providers:\n  - %s",
			strings.Join(problems, "\n  - "))
	}
	return nil
}

// checkCallSite returns what is wrong with one call site's key, or "".
func checkCallSite(site prompt.CallSite, binding evals.ProviderBinding) string {
	if binding == nil {
		return fmt.Sprintf("%s names provider %q and this config wires no providers to bind it to",
			site.Site, site.Key)
	}
	prov, err := binding.LLM(site.Key)
	switch {
	case errors.Is(err, evals.ErrWrongKind):
		return fmt.Sprintf("%s names provider %q, which this config binds to an inference provider; "+
			"a prompt or step needs an LLM provider", site.Site, site.Key)
	case err != nil:
		return fmt.Sprintf("%s names provider %q, which this config binds nothing to; "+
			"add a providers: entry with that id, or a judges: entry by that name", site.Site, site.Key)
	}
	if _, tools := prov.(providers.ToolSupport); site.NeedsTools && !tools {
		return fmt.Sprintf("%s uses tools and names provider %q, which is bound to %T, "+
			"a provider without tool support", site.Site, site.Key, prov)
	}
	return ""
}

// prepareWorkflowScenario sets up a workflow scenario for execution through
// the standard ConversationExecutor. It sets the TaskType to the current
// workflow state's prompt_task and converts Steps to Turns if needed.
//
// Called from executeRun before ConversationExecutor.ExecuteConversation().
// prepareWorkflowScenario returns a per-run EvalOrchestrator clone with the
// workflow metadata provider set. The caller should set it on the ConversationRequest.
func (e *Engine) prepareWorkflowScenario(scenario *arenaconfig.Scenario, runID string) (*EvalOrchestrator, error) {
	if e.workflowSpec == nil {
		return nil, nil
	}

	// Resolve which workflow state this scenario starts in. An explicit
	// task_type pins a stage (enabling single-stage unit tests); empty defaults
	// to the entry. A task_type that names no state is a hard error rather than
	// a silent reroute through the entry.
	startState, err := resolveWorkflowStartState(e.workflowSpec, scenario.TaskType)
	if err != nil {
		return nil, fmt.Errorf("scenario %q: %w", scenario.ID, err)
	}
	if st := e.workflowSpec.States[startState]; st != nil {
		scenario.TaskType = st.PromptTask
	}

	// Build the per-run emitter once and reuse it for both the
	// workflowTransitionExecutor (which fires events on commit) and the
	// workflow metadata provider (which may commit a pending transition
	// during a metadata read).
	var emitter *events.Emitter
	if e.eventBus != nil {
		emitter = events.NewEmitter(e.eventBus, runID, runID, runID)
	}

	// Register a per-run state machine for concurrent scenario execution,
	// started at the resolved stage.
	if e.workflowTransExec != nil {
		e.workflowTransExec.RegisterRunAtState(runID, scenario, emitter, startState)
	}

	// Clone the eval orchestrator for this run with per-run workflow metadata.
	// This avoids data races when concurrent runs set different providers on a
	// shared orchestrator.
	var orch *EvalOrchestrator
	if e.workflowTransExec != nil {
		provider := &workflowRunMetadataProvider{
			exec:       e.workflowTransExec,
			scenarioID: runID,
			emitter:    emitter,
		}
		if e.evalOrchestrator != nil {
			orch = e.evalOrchestrator.Clone()
			orch.SetWorkflowMetadataProvider(provider)
		}

		// RFC 0010 Task 5: create a per-run composition recorder and wire it
		// so composition_* assertions can read step outputs, branch targets, and
		// parallel statuses. The same recorder is stashed on the run state (for
		// retrieval in buildTurnRequest) and set as the EvalOrchestrator's
		// CompositionMetadataProvider (so assertions see it in buildEvalContext).
		rec := stage.NewCompositionRecorder()
		e.workflowTransExec.SetCompositionRecorder(runID, rec)
		if orch != nil {
			orch.SetCompositionMetadataProvider(&declaredSteps{
				CompositionRecorder: rec, ids: arenaconfig.CompositionStepIDs(e.config.RunCompositions()),
			})
		}
	}

	return orch, nil
}

// enrichMessagesWithWorkflowState adds _workflow_state metadata to assistant messages
// that contain workflow__transition tool calls. This makes workflow state visible in
// the HTML report's devtools panel.
func (e *Engine) enrichMessagesWithWorkflowState(
	ctx context.Context,
	store *arenastore.ArenaStateStore,
	conversationID string,
) {
	if e.workflowSpec == nil {
		return
	}

	convState, err := store.Load(ctx, conversationID)
	if err != nil {
		logger.Warn("Failed to load conversation for workflow enrichment",
			"conversation_id", conversationID, "error", err)
		return
	}
	if len(convState.Messages) == 0 {
		return
	}

	if e.enrichWorkflowMessages(convState.Messages) {
		if saveErr := store.Save(ctx, convState); saveErr != nil {
			logger.Warn("Failed to save workflow state metadata",
				"conversation_id", convState.ID, "error", saveErr)
		}
	}
}

// enrichWorkflowMessages walks messages and adds _workflow_state metadata.
func (e *Engine) enrichWorkflowMessages(messages []types.Message) bool {
	currentState := e.workflowSpec.Entry
	enriched := false
	for i := range messages {
		msg := &messages[i]
		if msg.Role == roleTool && msg.ToolResult != nil && msg.ToolResult.Name == workflow.TransitionToolName {
			if newState, ws := e.buildTransitionMeta(msg, currentState); ws != nil {
				currentState = newState
				setMeta(msg, "_workflow_state", ws)
				enriched = true
			}
		}
		if msg.Role == roleSystem && i == 0 {
			setMeta(msg, "_workflow_state", e.buildEntryStateMeta(currentState))
			enriched = true
		}
	}
	return enriched
}

// buildTransitionMeta extracts transition info from a tool result and returns
// the new state name and metadata map. Returns ("", nil) if not a transition.
//
//nolint:gocritic // unnamedResult: intentional for clarity
func (e *Engine) buildTransitionMeta(
	msg *types.Message, previousState string,
) (string, map[string]interface{}) {
	var result struct {
		NewState string `json:"new_state"`
		Event    string `json:"event"`
	}
	content := msg.ToolResult.GetTextContent()
	if json.Unmarshal([]byte(content), &result) != nil || result.NewState == "" {
		return "", nil
	}
	ws := map[string]interface{}{
		currentStateMetaKey: result.NewState,
		"previous_state":    previousState,
		"transition":        result.Event,
	}
	if state := e.workflowSpec.States[result.NewState]; state != nil {
		if state.Description != "" {
			ws["description"] = state.Description
		}
		ws["terminal"] = len(state.OnEvent) == 0
	}
	return result.NewState, ws
}

// buildEntryStateMeta builds workflow metadata for the entry state system prompt.
func (e *Engine) buildEntryStateMeta(stateName string) map[string]interface{} {
	ws := map[string]interface{}{currentStateMetaKey: stateName}
	if state := e.workflowSpec.States[stateName]; state != nil {
		if state.Description != "" {
			ws["description"] = state.Description
		}
		if len(state.OnEvent) > 0 {
			ws["available_events"] = state.OnEvent
		}
	}
	return ws
}

// wireWorkflowHooks sets up per-turn hooks for workflow scenarios:
// PostTurnHook commits deferred transitions,
// ActiveCompositionResolver resolves the active composition for the
// current workflow state (RFC 0010), and CompositionRecorder threads the
// per-run recorder so buildStagePipeline can wire it into CompositionStage.
func (e *Engine) wireWorkflowHooks(req *ConversationRequest, runID string) {
	req.PostTurnHook = func() error {
		var emitter *events.Emitter
		if req.EventBus != nil {
			emitter = events.NewEmitter(req.EventBus, req.RunID, req.RunID, req.ConversationID)
		}
		return e.workflowTransExec.CommitPendingTransition(runID, emitter)
	}
	// Bind a resolver to this run so the tool loop can advance the turn into a
	// destination state rather than waiting for the next scripted turn. Bound
	// here rather than looked up per call because the interface's
	// CurrentStateMeta takes no context, so the run cannot be recovered later.
	resolver := e.workflowTransExec.ResolverForRun(runID)
	req.WorkflowStateResolver = resolver
	if r, ok := resolver.(*workflowStateResolver); ok {
		cfg := req.Config
		r.taskPromptConfigVars = func(task string) map[string]string { return promptConfigVars(cfg, task) }
		req.workflowPromptVars = r.turnPromptVars
	}
	req.ActiveCompositionResolver = e.buildCompositionResolver(runID)
	req.PromptProviders = e.config.LoadedPromptProviders
	// RFC 0010 Task 5: thread the per-run composition recorder so that
	// buildTurnRequest can stamp it onto every TurnRequest, enabling
	// NewCompositionStageWithRecorder to record step outputs per turn.
	req.CompositionRecorder = e.workflowTransExec.CompositionRecorder(runID)

	// Issue #1374: capture the live workflow state at turn start (the state whose
	// prompt drives the turn) and stamp it onto the turn's assistant result. This
	// makes composition-orchestrated terminal states visible per turn — they
	// transition no tool, so the legacy enrichMessagesWithWorkflowState replay
	// can't see them. Reading at turn start (not end) is correct because the
	// prompt was built from the turn-start state.
	// ConversationID is set to runID by executeRun (after this hook wiring), so
	// use runID directly as the conversation key for the stamp.
	conversationID := runID
	req.CurrentWorkflowState = func() map[string]interface{} {
		sm := e.workflowTransExec.StateMachine(runID)
		if sm == nil {
			return nil
		}
		return e.buildEntryStateMeta(sm.CurrentState())
	}
	req.StampWorkflowState = func(meta map[string]interface{}) {
		e.stampCurrentWorkflowState(conversationID, meta)
	}
}

// stampCurrentWorkflowState attaches current_workflow_state metadata to the last
// assistant message of the conversation. It mirrors enrichMessagesWithWorkflowState's
// load/mutate/save against the engine's ArenaStateStore but stamps a distinct,
// explicit per-turn key (current_workflow_state) and leaves the legacy
// _workflow_state path untouched. No-op when meta is nil or no assistant message
// exists yet (e.g. plain user turns).
func (e *Engine) stampCurrentWorkflowState(conversationID string, meta map[string]interface{}) {
	if meta == nil {
		return
	}
	store, ok := e.stateStore.(*arenastore.ArenaStateStore)
	if !ok {
		return
	}
	ctx := context.Background()
	convState, err := store.Load(ctx, conversationID)
	if err != nil {
		logger.Warn("Failed to load conversation for current workflow state stamp",
			"conversation_id", conversationID, "error", err)
		return
	}
	if convState == nil || len(convState.Messages) == 0 {
		return
	}
	for i := len(convState.Messages) - 1; i >= 0; i-- {
		if convState.Messages[i].Role == roleAssistant {
			// A message written after a handoff already names the state it was
			// written in, which is not the one the turn started in.
			if _, stamped := convState.Messages[i].Meta["current_workflow_state"]; stamped {
				return
			}
			setMeta(&convState.Messages[i], "current_workflow_state", meta)
			if saveErr := store.Save(ctx, convState); saveErr != nil {
				logger.Warn("Failed to save current workflow state metadata",
					"conversation_id", convState.ID, "error", saveErr)
			}
			return
		}
	}
}

// buildCompositionResolver returns a function that resolves the active
// *composition.Composition for the current workflow state of the given run.
// Returns nil when the current state does not have orchestration: composition,
// or when the config has no compositions.
func (e *Engine) buildCompositionResolver(runID string) func() *composition.Composition {
	comps := e.config.RunCompositions()
	return func() *composition.Composition {
		if len(comps) == 0 {
			logger.Debug("buildCompositionResolver: no compositions")
			return nil
		}
		sm := e.workflowTransExec.StateMachine(runID)
		if sm == nil {
			logger.Debug("buildCompositionResolver: no state machine")
			return nil
		}
		stateName := sm.CurrentState()
		state, ok := e.workflowSpec.States[stateName]
		if !ok || state == nil || workflow.OrchestrationOf(state) != workflow.OrchestrationComposition {
			return nil
		}
		compName := state.Composition
		comp, ok := comps[compName]
		if !ok || comp == nil {
			logger.Warn("composition state references unknown composition",
				"state", stateName, "composition", compName)
			return nil
		}
		return comp
	}
}

// setMeta sets a key on a message's Meta map, initializing if needed.
func setMeta(msg *types.Message, key string, value interface{}) {
	if msg.Meta == nil {
		msg.Meta = map[string]interface{}{}
	}
	msg.Meta[key] = value
}
