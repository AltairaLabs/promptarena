package engine

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"path/filepath"
	"runtime/debug"
	"sort"
	"sync/atomic"
	"time"

	"github.com/AltairaLabs/promptarena/v2/arena/adapters"
	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/artifacts"
	"github.com/AltairaLabs/promptarena/v2/arena/assertions/calleroutput"
	arenaaudio "github.com/AltairaLabs/promptarena/v2/arena/audio"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"
	"github.com/AltairaLabs/promptarena/v2/arena/toolresult"
	"github.com/AltairaLabs/promptarena/v2/arena/turnexecutors"

	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/hooks"
	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	runtimestore "github.com/AltairaLabs/PromptKit/runtime/v2/statestore"
	"github.com/AltairaLabs/PromptKit/runtime/v2/telemetry"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

// runBackstopGrace is how long after the run deadline the run context's own
// deadline falls. While a turn's pipeline runs, its ExecutionTimeout (set to
// the time left in the run) must fire first: the runtime then reports a
// budget_exhausted stop at max_execution_time. A caller deadline at the same
// instant would race it and surface as a plain context.DeadlineExceeded.
const runBackstopGrace = time.Second

// DefaultRunTimeout is the default maximum duration for a single run execution.
// If a provider call hangs, the run will be canceled after this timeout,
// freeing up the semaphore slot for other runs.
const DefaultRunTimeout = 5 * time.Minute

// GenerateRunPlan creates a comprehensive test execution plan from filter criteria.
// The plan contains all combinations of regions × providers × scenarios OR evals that match
// the provided filters. Scenarios and evals are mutually exclusive.
//
// For scenarios:
// - regionFilter: Empty = all regions from prompt configs (or default)
// - providerFilter: Empty = all registered providers (or scenario-specified providers)
// - scenarioFilter: Empty = all loaded scenarios
//
// For evals:
// - evalFilter: Empty = all loaded evals
// - Regions and providers are not used (they come from recordings)
//
// Provider selection logic (scenarios only):
// 1. If scenario specifies providers: use those (intersected with CLI filter if provided)
// 2. If scenario doesn't specify providers: use all arena providers (intersected with CLI filter)
//
// Returns a RunPlan containing all matching combinations, ready for execution.
// Each combination represents one independent test run that will be executed
// and validated separately.
func (e *Engine) GenerateRunPlan(regionFilter, providerFilter, scenarioFilter, evalFilter []string) (*RunPlan, error) {
	// If eval filter specified, generate eval combinations
	if len(evalFilter) > 0 || (len(scenarioFilter) == 0 && len(e.scenarios) == 0 && len(e.evals) > 0) {
		return e.generateEvalPlan(evalFilter)
	}

	// Otherwise generate scenario combinations
	regions := e.resolveRegions(regionFilter)
	scenarioIDs, err := e.resolveScenarios(scenarioFilter)
	if err != nil {
		return nil, err
	}

	combinations, err := e.generateCombinations(regions, scenarioIDs, providerFilter)
	if err != nil {
		return nil, err
	}

	return &RunPlan{Combinations: combinations}, nil
}

// resolveRegions returns the regions to use, applying default if empty
func (e *Engine) resolveRegions(regionFilter []string) []string {
	if len(regionFilter) == 0 {
		return []string{"default"}
	}
	return regionFilter
}

// resolveScenarios returns the scenario IDs to use, applying all scenarios if empty.
// Results are sorted for deterministic ordering when iterating over maps.
func (e *Engine) resolveScenarios(scenarioFilter []string) ([]string, error) {
	if len(scenarioFilter) > 0 {
		return scenarioFilter, nil
	}

	var scenarioIDs []string
	for id := range e.scenarios {
		scenarioIDs = append(scenarioIDs, id)
	}
	sort.Strings(scenarioIDs)
	return scenarioIDs, nil
}

// generateEvalPlan creates a run plan for evaluations.
// Uses the adapter registry to enumerate recordings from source patterns.
// This allows adapters to handle glob patterns, database queries, or other enumeration strategies.
func (e *Engine) generateEvalPlan(evalFilter []string) (*RunPlan, error) {
	evalIDs := e.resolveEvals(evalFilter)

	var combinations []RunCombination
	for _, evalID := range evalIDs {
		eval, exists := e.evals[evalID]
		if !exists {
			return nil, fmt.Errorf("eval not found: %s", evalID)
		}

		// Use adapter registry to enumerate recordings
		refs, err := e.enumerateRecordings(eval.Recording.Path, eval.Recording.Type)
		if err != nil {
			return nil, fmt.Errorf("failed to enumerate recordings for eval %s: %w", evalID, err)
		}

		for _, ref := range refs {
			combinations = append(combinations, RunCombination{
				EvalID:       evalID,
				RecordingRef: ref.ID,
				// Region and ProviderID not used for evals
			})
		}
	}

	return &RunPlan{Combinations: combinations}, nil
}

// enumerateRecordings uses the adapter registry to expand recording sources.
// If no adapter registry is configured, returns a single reference for the source.
func (e *Engine) enumerateRecordings(source, typeHint string) ([]adapters.RecordingReference, error) {
	if e.adapterRegistry == nil {
		// No registry configured - return single reference
		return []adapters.RecordingReference{{
			ID:       source,
			Source:   source,
			TypeHint: typeHint,
		}}, nil
	}

	refs, err := e.adapterRegistry.Enumerate(source, typeHint)
	if err != nil {
		return nil, err
	}

	if len(refs) > 1 {
		logger.Info("enumerated recording sources",
			"source", source,
			"count", len(refs))
	}

	return refs, nil
}

// resolveEvals returns the eval IDs to use, applying all evals if empty.
// Results are sorted for deterministic ordering when iterating over maps.
func (e *Engine) resolveEvals(evalFilter []string) []string {
	if len(evalFilter) > 0 {
		return evalFilter
	}

	var evalIDs []string
	for id := range e.evals {
		evalIDs = append(evalIDs, id)
	}
	sort.Strings(evalIDs)
	return evalIDs
}

// generateCombinations creates all valid combinations of regions, scenarios, and providers
func (e *Engine) generateCombinations(regions, scenarioIDs []string, providerFilter []string) ([]RunCombination, error) {
	var combinations []RunCombination

	for _, region := range regions {
		for _, scenarioID := range scenarioIDs {
			scenarioCombinations, err := e.generateScenarioCombinations(region, scenarioID, providerFilter)
			if err != nil {
				return nil, err
			}
			combinations = append(combinations, scenarioCombinations...)
		}
	}

	return combinations, nil
}

// generateScenarioCombinations creates combinations for a specific scenario.
// When a scenario has Trials > 1, each provider combo is expanded into N trial entries.
func (e *Engine) generateScenarioCombinations(region, scenarioID string, providerFilter []string) ([]RunCombination, error) {
	scenario, exists := e.scenarios[scenarioID]
	if !exists {
		return nil, fmt.Errorf("scenario %s not found", scenarioID)
	}

	providers := e.resolveProvidersForScenario(scenario, providerFilter)
	trials := scenario.Trials
	if trials < 1 {
		trials = 1
	}

	// A dataset scenario runs once per row, and its trials group per row, so
	// each row is reported on its own. Data and perturbations are mutually
	// exclusive, so there is no variant dimension to fold in.
	if scenario.Data != nil {
		if len(scenario.Data.Rows) == 0 {
			return nil, fmt.Errorf("scenario %s: data file %s has no loaded rows", scenarioID, scenario.Data.File)
		}
		return dataRowCombinations(region, scenarioID, providers, scenario.Data.Rows, trials), nil
	}

	// Compute perturbation variants (if any)
	perturbationVariants := ExpandPerturbations(scenario)
	perturbationCount := len(perturbationVariants)
	if perturbationCount == 0 {
		perturbationCount = 1 // No perturbations = single run
	}

	// Total trials = explicit trials × perturbation variants
	totalTrials := trials * perturbationCount

	var combinations []RunCombination
	for _, providerID := range providers {
		for t := range totalTrials {
			combinations = append(combinations, RunCombination{
				Region:            region,
				ScenarioID:        scenarioID,
				ProviderID:        providerID,
				TrialIndex:        t,
				TotalTrials:       totalTrials,
				PerturbationIndex: perturbationIndexForTrial(t, perturbationCount),
				Repetition:        t / perturbationCount,
			})
		}
	}

	return combinations, nil
}

// dataRowCombinations creates one trial group per provider and dataset row.
func dataRowCombinations(
	region, scenarioID string, providerIDs []string, rows []arenaconfig.DataRow, trials int,
) []RunCombination {
	combinations := make([]RunCombination, 0, len(providerIDs)*len(rows)*trials)
	for _, providerID := range providerIDs {
		for rowIndex := range rows {
			for t := range trials {
				combinations = append(combinations, RunCombination{
					Region:            region,
					ScenarioID:        scenarioID,
					ProviderID:        providerID,
					TrialIndex:        t,
					TotalTrials:       trials,
					PerturbationIndex: -1,
					Repetition:        t,
					DataRowID:         rows[rowIndex].ID,
					DataRowIndex:      rowIndex,
				})
			}
		}
	}
	return combinations
}

// resolveProvidersForScenario determines which providers to use for a specific scenario
func (e *Engine) resolveProvidersForScenario(scenario *arenaconfig.Scenario, providerFilter []string) []string {
	// Determine initial provider list based on scenario
	scenarioProviders := e.getInitialProviders(scenario, providerFilter)

	// Apply filter if both scenario specifies providers and filter is provided
	if len(scenario.Providers) > 0 && len(providerFilter) > 0 {
		return e.intersectProviders(scenarioProviders, providerFilter)
	}

	return scenarioProviders
}

// getInitialProviders gets the initial provider list based on scenario and filters
func (e *Engine) getInitialProviders(scenario *arenaconfig.Scenario, providerFilter []string) []string {
	if len(scenario.Providers) > 0 {
		return scenario.Providers
	}

	group := scenario.ProviderGroup
	if group == "" {
		group = "default"
	}

	var providers []string
	for id := range e.providers {
		refGroup := e.config.ProviderGroups[id]
		if refGroup == "" {
			refGroup = "default"
		}
		if refGroup == group {
			providers = append(providers, id)
		}
	}

	// Fallback to all providers if none matched
	if len(providers) == 0 {
		providers = e.providerRegistry.List()
	}

	// Filter by required capabilities if specified. No capable provider means
	// the scenario does not run: the filter fallback below must not hand it
	// providers that cannot take its content.
	if len(scenario.RequiredCapabilities) > 0 {
		providers = e.filterByCapabilities(providers, scenario.RequiredCapabilities)
		if len(providers) == 0 {
			return nil
		}
	}

	// Apply global provider filter if provided
	if len(providerFilter) > 0 {
		// If no providers were discovered, honor the filter directly (test convenience)
		if len(providers) == 0 {
			return providerFilter
		}
		return e.applyProviderFilter(providers, providerFilter)
	}

	return providers
}

// filterByCapabilities filters providers to only those that have all required capabilities
func (e *Engine) filterByCapabilities(providers, required []string) []string {
	var result []string
	for _, id := range providers {
		caps := e.config.ProviderCapabilities[id]
		if hasAllCapabilities(caps, required) {
			result = append(result, id)
		}
	}
	return result
}

// hasAllCapabilities checks if the provider has all required capabilities
func hasAllCapabilities(have, need []string) bool {
	haveSet := make(map[string]struct{}, len(have))
	for _, c := range have {
		haveSet[c] = struct{}{}
	}
	for _, c := range need {
		if _, ok := haveSet[c]; !ok {
			return false
		}
	}
	return true
}

// applyProviderFilter filters providers by the provided list, preserving order from input slice.
func (e *Engine) applyProviderFilter(providers, filter []string) []string {
	if len(filter) == 0 {
		return providers
	}
	filterSet := make(map[string]struct{}, len(filter))
	for _, p := range filter {
		filterSet[p] = struct{}{}
	}

	var filtered []string
	for _, p := range providers {
		if _, ok := filterSet[p]; ok {
			filtered = append(filtered, p)
		}
	}
	return filtered
}

// intersectProviders returns the intersection of scenario providers and filter
func (e *Engine) intersectProviders(scenarioProviders, providerFilter []string) []string {
	filterSet := make(map[string]bool)
	for _, p := range providerFilter {
		filterSet[p] = true
	}

	var finalProviders []string
	for _, p := range scenarioProviders {
		if filterSet[p] {
			finalProviders = append(finalProviders, p)
		}
	}
	return finalProviders
}

// deferSessionEnd returns a once-only closure that fires OnSessionEnd and
// ingests any staged artifacts using the latest *convResult (nil-safe). Call it
// inline on the happy path (sandbox alive, before eval/save) and defer it as the
// panic / early-return safety net so session-end always runs exactly once.
func (e *Engine) deferSessionEnd(
	ctx context.Context, runID string, meta map[string]any, convResult **ConversationResult,
) func() {
	done := false
	return func() {
		if done {
			return
		}
		done = true
		var msgs []types.Message
		if cr := *convResult; cr != nil {
			msgs = cr.Messages
		}
		_ = e.sessionHooks.RunSessionEnd(ctx, hooks.SessionEvent{
			SessionID:      runID,
			ConversationID: runID,
			Messages:       msgs,
			Metadata:       meta,
		})
		e.ingestArtifacts(ctx, runID)
	}
}

// ingestArtifacts persists any artifacts a hook staged this run through the
// artifact store (local backend leaves bytes in place). Best-effort — artifact
// persistence must never fail a run.
func (e *Engine) ingestArtifacts(ctx context.Context, runID string) {
	if e.outputDir == "" {
		return
	}
	store := e.artifactStore
	if store == nil {
		store = artifacts.NewLocal()
	}
	dir := filepath.Join(e.outputDir, "artifacts", runID)
	if err := artifacts.Ingest(ctx, store, dir, runID); err != nil {
		logger.Warn("artifact ingestion failed", "run", runID, "error", err)
	}
}

// executeRun executes a single test combination: scenario OR eval.
// This is the core execution method that coordinates all aspects of running one test:
//
// For scenario-based runs:
// 1. Validates that the scenario and provider exist
// 2. Resolves the task type and builds the system prompt for the region
// 3. Delegates to ConversationExecutor for turn-by-turn execution
// 4. Collects results including conversation transcript, costs, timing, tool calls
// 5. Runs validators and captures validation results
// 6. Saves results to StateStore
//
// For eval-based runs:
// 1. Validates that the eval config exists
// 2. Loads the recording via adapter registry
// 3. Applies assertions to the saved conversation
// 4. Saves evaluation results to StateStore
//
// Handles errors gracefully, always returning a RunID (with Error saved in StateStore if failed).
// Returns the RunID. Results can be retrieved from StateStore using GetResult().
func (e *Engine) executeRun(ctx context.Context, combo RunCombination, batchID string) (runID string, err error) {
	// Defer per-run timeout setup until after scenario lookup so duplex
	// scenarios can stretch the deadline to their declared
	// `duplex.timeout` (typically 10m for voice). For the eval-run path
	// and the no-scenario edge case we fall through to the config /
	// DefaultRunTimeout ladder.
	startTime := time.Now()
	runID = generateRunID(combo, batchID)
	runEmitter := e.createRunEmitter(ctx, runID, &combo)

	// Get Arena state store
	arenaStore, ok := e.stateStore.(*statestore.ArenaStateStore)
	if !ok {
		return runID, fmt.Errorf("statestore is not ArenaStateStore")
	}

	// Helper to save error metadata
	saveError := func(errMsg string) (string, error) {
		return e.saveRunError(ctx, arenaStore, combo, runID, startTime, errMsg, runEmitter)
	}

	// Recover any panic so one bad run can never crash the whole process (and
	// take every other run with it). The deferred endSession registered later
	// runs first under LIFO, so the session-end hook has already fired and
	// sandbox state has been captured by the time we get here. Record the run as
	// failed so the report still accounts for it.
	defer func() {
		if r := recover(); r != nil {
			logger.Error("run panicked; recovered to protect the process",
				"run", runID, "panic", r, "stack", string(debug.Stack()))
			runID, err = saveError(fmt.Sprintf("run panicked: %v", r))
		}
	}()

	// Check if this is an eval run
	if combo.EvalID != "" {
		runTimeout := e.resolveRunTimeout(nil)
		runCtx, cancel := context.WithTimeout(ctx, runTimeout)
		defer cancel()
		return e.executeEvalRun(runCtx, combo, runID, startTime, arenaStore, runEmitter, saveError)
	}

	return e.executeScenarioRun(ctx, combo, runID, startTime, arenaStore, runEmitter, saveError)
}

// executeScenarioRun runs a single scenario-based combination. It is the
// scenario branch of executeRun, split out to keep each function's cognitive
// complexity manageable. The panic recovery for the run lives in executeRun;
// this method owns the per-run lifecycle defers (timeout cancel, MCP cleanup,
// session end, audio router close).
func (e *Engine) executeScenarioRun(
	ctx context.Context,
	combo RunCombination,
	runID string,
	startTime time.Time,
	arenaStore *statestore.ArenaStateStore,
	runEmitter *events.Emitter,
	saveError func(string) (string, error),
) (string, error) {
	// Get scenario
	scenario, exists := e.scenarios[combo.ScenarioID]
	if !exists {
		return saveError(fmt.Sprintf("scenario not found: %s", combo.ScenarioID))
	}
	// Substitute the dataset row before anything reads the scenario, so seed
	// memories and MCP sources see this row's values too.
	if combo.DataRowID != "" {
		scenario = dataRowScenario(scenario, combo)
	}

	// Apply per-run timeout, now that we know the scenario shape.
	runTimeout := e.resolveRunTimeout(scenario)
	runDeadline := time.Now().Add(runTimeout)
	runCtx, cancel := context.WithTimeout(ctx, runTimeout+runBackstopGrace)
	defer cancel()

	// Thread the run identity into the run context. The workflow transition
	// executor is registered once, engine-wide, and keeps its per-run state in
	// a run-keyed map; this is how it resolves which run is asking.
	runCtx = withRunID(runCtx, runID)

	// Give this run its own tool state: its skill ActiveSet, memory scope and
	// HTTP executor, and (startToolset below) the session toolset the runtime
	// computes its tools from. None of it is shared with a concurrent run.
	runTools := e.buildRunTools(combo.ScenarioID, runID)

	// Bind this run's memory scope to the run context, where the memory
	// executor and the memory assertions read it.
	runCtx = runTools.bindContext(runCtx)

	// Seed memories into the same scope the run's tool calls will use.
	if err := e.seedMemoriesForRun(scenario, runTools.memoryScope); err != nil {
		return saveError(fmt.Sprintf("failed to seed memories: %v", err))
	}

	var workflowOrch *EvalOrchestrator
	if e.workflowSpec != nil {
		wfScenario := *scenario
		scenario = &wfScenario
		var prepErr error
		workflowOrch, prepErr = e.prepareWorkflowScenario(scenario, runID)
		if prepErr != nil {
			return saveError(prepErr.Error())
		}
		defer e.workflowTransExec.UnregisterRun(runID)
	}

	// Open scenario + session scoped MCPSource entries; cleanup runs via defer.
	// The returned context carries a per-run forked MCP registry so the
	// pipeline's MCPExecutor routes to this run's session-scoped servers
	// rather than the engine's shared registry.
	mcpRunCtx, mcpCleanup, mcpErr := e.openScenarioSessionMCPSources(runCtx, scenario, combo.ScenarioID, runID)
	if mcpErr != nil {
		return saveError(mcpErr.Error())
	}
	defer mcpCleanup()
	runCtx = mcpRunCtx

	execScenario := e.perturbedScenario(scenario, combo.PerturbationIndex)

	// The run's own client, which serves its client-mode tools.
	runCtx, closeClient, clientErr := e.openClient(runCtx, runTools, execScenario)
	defer closeClient()
	if clientErr != nil {
		return e.saveRunErrorWithStop(ctx, arenaStore, combo, runID, startTime,
			clientErr.Error(), clientStopReason(clientErr), "", runEmitter)
	}

	// The run's tools, from its first state on. A workflow run's commits
	// recompute them for each state it enters.
	var runTransExec *workflow.TransitionExecutor
	if e.workflowTransExec != nil {
		runTransExec = e.workflowTransExec.TransitionExecutor(runID)
		e.workflowTransExec.SetOnStateChange(runID, runTools.stateChanged)
	}
	sessionMCP := sessionMCPToolsFromContext(runCtx)
	defer e.watchMCPTools(runTools, runEmitter)()
	runTools.startToolset(scenario.TaskType, runTransExec, sessionMCP)
	e.reportUnknownSkillGrants(runCtx, runEmitter, sessionMCP)
	runCtx = e.withRunEvalTools(runCtx)
	// Hand evals the run's identity; exec evals receive it, with the
	// sandboxes, as context.metadata.arena.
	runCtx = withEvalRunInfo(runCtx, &evalRunInfo{
		RunID:        runID,
		ScenarioID:   combo.ScenarioID,
		ProviderID:   combo.ProviderID,
		Region:       combo.Region,
		TrialIndex:   combo.TrialIndex,
		Labels:       e.runLabels(combo),
		ArtifactsDir: e.runArtifactsDir(runID),
	})
	runCtx = calleroutput.WithRecorder(runCtx, &calleroutput.Recorder{})

	// Get provider
	provider, exists := e.providerRegistry.Get(combo.ProviderID)
	if !exists {
		return saveError(fmt.Sprintf("provider not found: %s", combo.ProviderID))
	}

	runOrch := e.resolveRunOrchestrator(workflowOrch)

	// Build a per-run AudioRouter when monitoring is enabled and the
	// scenario is duplex. The engine doesn't own host playback — the router
	// is published to subscribers (web SSE relay, audio Monitor) via the
	// AudioMonitorHook, and they decide what to do with it.
	audioRouter := e.buildAudioMonitor(execScenario)
	defer func() {
		if audioRouter != nil {
			audioRouter.Close()
		}
	}()

	if audioRouter != nil && e.audioMonitorOpts != nil {
		e.fireAudioMonitorHooks(runID, audioRouter, e.audioMonitorOpts.Rate)
	}

	// Fire SessionHook.OnSessionStart now that sandbox sources are open and
	// the run context is fully prepared. The registry is nil-safe — if no
	// hooks are registered this is a complete no-op.
	sessionMeta := e.sessionEventMetadata(runCtx, runID)
	_ = e.sessionHooks.RunSessionStart(runCtx, hooks.SessionEvent{
		SessionID:      runID,
		ConversationID: runID,
		Metadata:       sessionMeta,
	})

	// Thread the session hook registry into the run context so per-turn
	// update events can be fired deep inside the conversation executor
	// without needing extra plumbing parameters.
	runCtx = withSessionHookContext(runCtx, e.sessionHooks, runID, sessionMeta)

	// Guarantee OnSessionEnd + artifact ingestion run exactly once, even if the
	// run panics or returns early below — so sandbox state is always captured
	// while the sandbox is still alive. Registered after mcpCleanup (LIFO) so it
	// runs before the sandbox is torn down. The normal path calls it inline right
	// after the conversation; this defer is the safety net for panics/early exits.
	var convResult *ConversationResult
	endSession := e.deferSessionEnd(runCtx, runID, sessionMeta, &convResult)
	defer endSession()

	// Execute conversation
	req := e.buildConversationRequest(combo, execScenario, provider, runOrch, audioRouter, runID, startTime, runTools)
	req.RunDeadline = runDeadline

	runCtx, rewriteFailures := toolresult.WithFailureLog(runCtx)
	convResult = e.conversationExecutor.ExecuteConversation(runCtx, req)

	// Fire OnSessionEnd + ingest artifacts now, while the sandbox is alive and
	// before eval/save. The deferred endSession registered above becomes a no-op
	// once this runs; it only fires if we never reach here (panic / early return).
	endSession()
	e.recordClient(runCtx, arenaStore, runID, runTools.client, convResult)

	if bail, msg := e.stampTimeoutError(runCtx, convResult, runTimeout); bail {
		// Keep the stop the runtime reported, though there is no transcript.
		var reason, limit string
		if convResult != nil {
			reason, limit = convResult.StopReason, convResult.StopLimit
		}
		return e.saveRunErrorWithStop(ctx, arenaStore, combo, runID, startTime, msg, reason, limit, runEmitter)
	}
	// A failed tool_result_transform left the planted content out, so the
	// run tested something else: fail it rather than report a pass.
	if err := rewriteFailures(); err != nil {
		return saveError(err.Error())
	}
	timedOut := runCtx.Err() != nil || convResult.StopLimit == limits.LimitMaxExecutionTime
	if err := runTools.clientErr(timedOut); err != nil {
		return e.saveRunErrorWithStop(
			ctx, arenaStore, combo, runID, startTime, err.Error(), clientStopReason(err), "", runEmitter)
	}

	// Enrich conversation messages with tool descriptor metadata for reports
	e.enrichMessagesWithToolDescriptors(runCtx, arenaStore, runID)

	// Enrich conversation messages with workflow state metadata for reports
	if e.workflowTransExec != nil {
		e.enrichMessagesWithWorkflowState(runCtx, arenaStore, runID)
	}

	// Calculate duration and cost
	duration := time.Since(startTime)
	cost := convResult.Cost.TotalCost

	// Save run metadata to StateStore
	if err := e.saveRunMetadata(runCtx, arenaStore, combo, convResult, runID, startTime, duration); err != nil {
		return runID, fmt.Errorf("failed to save run metadata: %w", err)
	}

	e.notifyRunCompletion(runEmitter, convResult, runID, duration, cost)

	return runID, nil
}

// perturbedScenario returns a copy of the scenario with perturbation
// substitutions applied for the given variant index, or the original scenario
// when no perturbation applies (index < 0 or out of range).
func (e *Engine) perturbedScenario(scenario *arenaconfig.Scenario, perturbationIndex int) *arenaconfig.Scenario {
	if perturbationIndex < 0 {
		return scenario
	}
	variants := ExpandPerturbations(scenario)
	if perturbationIndex >= len(variants) {
		return scenario
	}
	perturbed := *scenario
	perturbed.Turns = ApplyPerturbation(scenario.Turns, variants[perturbationIndex])
	perturbed.Client = scenario.Client.MapStrings(variants[perturbationIndex].fill)
	return &perturbed
}

// dataRowScenario returns a copy of the scenario with the combination's
// dataset row substituted, or the original if the combination has no row.
func dataRowScenario(scenario *arenaconfig.Scenario, combo RunCombination) *arenaconfig.Scenario {
	row, ok := dataRow(scenario, combo)
	if !ok {
		return scenario
	}
	return scenario.ForDataRow(row)
}

// dataRow returns the dataset row a combination uses, if it has one.
func dataRow(scenario *arenaconfig.Scenario, combo RunCombination) (arenaconfig.DataRow, bool) {
	if combo.DataRowID == "" || scenario.Data == nil ||
		combo.DataRowIndex < 0 || combo.DataRowIndex >= len(scenario.Data.Rows) {
		return arenaconfig.DataRow{}, false
	}
	return scenario.Data.Rows[combo.DataRowIndex], true
}

// resolveRunOrchestrator returns the eval orchestrator to use for this run.
// Workflow runs already receive a per-run clone via prepareWorkflowScenario;
// non-workflow runs get a fresh clone here so concurrent runs don't race on
// the shared runner's emitter.
func (e *Engine) resolveRunOrchestrator(workflowOrch *EvalOrchestrator) *EvalOrchestrator {
	if workflowOrch != nil {
		return workflowOrch
	}
	if e.evalOrchestrator != nil {
		return e.evalOrchestrator.Clone()
	}
	return nil
}

// buildConversationRequest assembles the ConversationRequest for a scenario run,
// wiring workflow hooks and the state store configuration.
func (e *Engine) buildConversationRequest(
	combo RunCombination,
	execScenario *arenaconfig.Scenario,
	provider providers.Provider,
	runOrch *EvalOrchestrator,
	audioRouter *arenaaudio.AudioRouter,
	runID string,
	startTime time.Time,
	runTools *runTools,
) ConversationRequest {
	req := ConversationRequest{
		Provider:         provider,
		Scenario:         execScenario,
		Config:           e.config,
		Region:           combo.Region,
		RunID:            runID,
		TrialIndex:       combo.TrialIndex,
		Repetition:       combo.Repetition,
		DataRowIndex:     combo.DataRowIndex,
		Perturbation:     combo.PerturbationIndex,
		EventBus:         e.eventBus,
		EvalOrchestrator: runOrch,
		RecordingConfig:  e.recordingConfig,
		EventStore:       e.eventStore,
		AudioRouter:      audioRouter,

		PromptCallProviders: e.promptCallProviders,
	}
	// Wire deferred workflow transition commit and per-run skill filtering
	if e.workflowTransExec != nil {
		e.wireWorkflowHooks(&req, runID)
	}

	// Hand the turn this run's toolset: the provider stage offers and runs
	// tools from it alone, re-reading it after every tool round, so a skill
	// activated or a state entered mid-turn takes effect on the next one.
	if runTools != nil {
		req.Toolset = runTools.toolset()
		req.Client = runTools.client
		req.ToolCatalog = req.Toolset.Catalog()
		req.ToolScope = runTools.memoryScope
		if runTools.activeSet != nil {
			req.SkillInstructions = runTools.skillInstructions
			req.ForgetDeactivatedSkills = runTools.forgetsDeactivatedSkills()
		}
	}

	// Always configure StateStore (always enabled now)
	req.StateStoreConfig = &StateStoreConfig{
		Store: e.stateStore,
		Metadata: map[string]interface{}{
			"region":     combo.Region,
			"provider":   combo.ProviderID,
			"scenario":   combo.ScenarioID,
			"started_at": startTime.Format(time.RFC3339),
		},
	}
	// Use RunID as ConversationID for Arena executions
	req.ConversationID = runID
	return req
}

// stampTimeoutError inspects the run context for a timeout and, if present,
// stamps the timeout onto the conversation result so partial content survives
// to the report. It returns bail=true (with an error message) only when there
// is no partial content to preserve and the caller should synthesize an
// error-only record instead.
func (e *Engine) stampTimeoutError(
	runCtx context.Context,
	convResult *ConversationResult,
	runTimeout time.Duration,
) (bail bool, msg string) {
	// The run's time budget ran out either inside a pipeline, where the
	// runtime reports it as max_execution_time, or between turns, where the
	// backstop deadline cancels the context.
	if runCtx.Err() == nil && (convResult == nil || convResult.StopLimit != limits.LimitMaxExecutionTime) {
		return false, ""
	}
	// Run timed out, but the executor may have produced a partial result
	// (messages exchanged, conversation_assertions evaluated on what
	// happened so far). Discarding it and synthesizing an error-only
	// record loses signals that are useful even when the conversation
	// didn't complete — e.g. an audio_emotion assertion on whichever
	// turns DID happen, or tool-call counts up to the point of timeout.
	timeoutMsg := fmt.Sprintf("run timed out after %s", runTimeout)
	if convResult == nil || convResult.Messages == nil {
		// No partial content to preserve — fall back to synthetic error.
		if convResult != nil && convResult.Error != "" {
			timeoutMsg = fmt.Sprintf("%s: %s", timeoutMsg, convResult.Error)
		}
		return true, timeoutMsg
	}
	if convResult.Error != "" {
		convResult.Error = fmt.Sprintf("%s: %s", timeoutMsg, convResult.Error)
	} else {
		convResult.Error = timeoutMsg
	}
	convResult.Failed = true
	return false, ""
}

// EnrichConversationTools stamps the available tools (_available_tools /
// _tool_descriptors) onto the conversation's system message in the state store,
// so the live web console's Inspector shows them — the same metadata the HTML
// report renders. Intended to be called after an interactive turn persists; the
// store's Save then re-emits the enriched system message to connected clients.
// No-op when the state store isn't the Arena store.
func (e *Engine) EnrichConversationTools(ctx context.Context, conversationID string) {
	store, ok := e.GetStateStore().(*statestore.ArenaStateStore)
	if !ok {
		return
	}
	e.enrichMessagesWithToolDescriptors(ctx, store, conversationID)
}

// enrichMessagesWithToolDescriptors adds _available_tools and _tool_descriptors
// metadata to the system prompt message in the state store. This makes tool
// information visible in the HTML report for non-workflow (pipeline) runs.
func (e *Engine) enrichMessagesWithToolDescriptors(
	ctx context.Context,
	store *statestore.ArenaStateStore,
	conversationID string,
) {
	if e.toolRegistry == nil {
		return
	}

	allTools := e.toolRegistry.GetTools()
	if len(allTools) == 0 {
		return
	}

	// Build tool names and descriptors
	toolNames := make([]string, 0, len(allTools))
	toolDescriptors := make([]map[string]interface{}, 0, len(allTools))
	for name, td := range allTools {
		toolNames = append(toolNames, name)
		desc := map[string]interface{}{
			"name":        td.Name,
			"description": td.Description,
		}
		if len(td.InputSchema) > 0 {
			desc["input_schema"] = td.InputSchema
		}
		toolDescriptors = append(toolDescriptors, desc)
	}

	// Load conversation, enrich system prompt message, re-save
	convState, err := store.Load(ctx, conversationID)
	if err != nil || len(convState.Messages) == 0 {
		return
	}

	enriched := false
	for i := range convState.Messages {
		if convState.Messages[i].Role != "system" {
			continue
		}
		// Idempotent: if the system message is already enriched, skip the re-save.
		// This keeps calling from the store's onSave hook loop-free (the stamp
		// re-saves, which re-enters onSave — the second pass is a no-op here).
		if convState.Messages[i].Meta != nil {
			if _, already := convState.Messages[i].Meta["_available_tools"]; already {
				return
			}
		}
		if convState.Messages[i].Meta == nil {
			convState.Messages[i].Meta = map[string]interface{}{}
		}
		convState.Messages[i].Meta["_available_tools"] = toolNames
		convState.Messages[i].Meta["_tool_descriptors"] = toolDescriptors
		enriched = true
		break // only enrich the first system prompt
	}

	if enriched {
		if err := store.Save(ctx, convState); err != nil {
			logger.Warn("Failed to save enriched tool descriptors to state store",
				"conversation_id", convState.ID,
				"error", err)
		}
	}
}

func (e *Engine) createRunEmitter(ctx context.Context, runID string, combo *RunCombination) *events.Emitter {
	if e.eventBus == nil {
		return nil
	}

	// Start OTel session if tracing is configured via SetTracerProvider.
	// This creates a root span parented under the caller's context.
	if e.otelListener != nil {
		e.otelListener.StartSession(ctx, runID, telemetry.AgentInfo{
			Name: combo.ScenarioID,
			ID:   combo.ProviderID,
		})
	}

	// Use runID as sessionID for session recording - this ensures events are
	// associated with the recording file for this run
	emitter := events.NewEmitter(e.eventBus, runID, runID, runID)
	started := map[string]interface{}{
		"scenario": combo.ScenarioID,
		"provider": combo.ProviderID,
		"region":   combo.Region,
	}
	if combo.DataRowID != "" {
		started[statestore.DataRowLabel] = combo.DataRowID
	}
	emitter.EmitCustom(
		events.EventType("arena.run.started"),
		"ArenaEngine",
		"run_started",
		started,
		fmt.Sprintf("Run %s started", runID),
	)
	return emitter
}

func (e *Engine) saveRunError(
	ctx context.Context,
	store *statestore.ArenaStateStore,
	combo RunCombination,
	runID string,
	start time.Time,
	errMsg string,
	runEmitter *events.Emitter,
) (string, error) {
	return e.saveRunErrorWithStop(ctx, store, combo, runID, start, errMsg, "", "", runEmitter)
}

// saveRunErrorWithStop is saveRunError for a run that stopped at a runtime
// limit: it records the stop reason and limit with the error.
func (e *Engine) saveRunErrorWithStop(
	ctx context.Context,
	store *statestore.ArenaStateStore,
	combo RunCombination,
	runID string,
	start time.Time,
	errMsg, stopReason, stopLimit string,
	runEmitter *events.Emitter,
) (string, error) {
	metadata := &statestore.RunMetadata{
		RunID:      runID,
		Region:     combo.Region,
		ScenarioID: combo.ScenarioID,
		ProviderID: combo.ProviderID,
		Labels:     e.runLabels(combo),
		Params:     e.runParams(combo),
		StartTime:  start,
		EndTime:    time.Now(),
		Duration:   time.Since(start),
		Error:      errMsg,
		StopReason: stopReason,
		StopLimit:  stopLimit,
		CostCapUSD: e.costCap(combo),
		A2AAgents:  e.getA2AAgentsFromConfig(),
	}
	if err := store.SaveMetadata(ctx, runID, metadata); err != nil {
		return runID, fmt.Errorf("failed to save error metadata: %w", err)
	}

	if runEmitter != nil {
		runEmitter.EmitCustom(
			events.EventType("arena.run.failed"),
			"ArenaEngine",
			"run_failed",
			map[string]interface{}{
				"error": errMsg,
			},
			fmt.Sprintf("Run %s failed", runID),
		)
	}

	return runID, nil
}

// scenarioLabels returns a copy of the named scenario's metadata labels, or
// nil if the scenario is unknown or has no labels. Returning a copy keeps the
// statestore independent of the in-memory scenario map.
func (e *Engine) scenarioLabels(scenarioID string) map[string]string {
	scenario, ok := e.scenarios[scenarioID]
	if !ok {
		return nil
	}
	return maps.Clone(scenario.Labels)
}

// runLabels returns the scenario's labels plus, for dataset runs, the row ID.
func (e *Engine) runLabels(combo RunCombination) map[string]string {
	labels := e.scenarioLabels(combo.ScenarioID)
	if combo.DataRowID == "" {
		return labels
	}
	if labels == nil {
		labels = make(map[string]string, 1)
	}
	labels[statestore.DataRowLabel] = combo.DataRowID
	return labels
}

// costCap returns the cost cap a scenario's run is given, or 0 for a run that
// has no scenario (a recorded eval).
func (e *Engine) costCap(combo RunCombination) float64 {
	scenario, ok := e.scenarios[combo.ScenarioID]
	if !ok {
		return 0
	}
	return turnexecutors.ToolPolicyFor(scenario).MaxCostUSD
}

// runParams records the dataset row's values on a dataset run, or nil.
func (e *Engine) runParams(combo RunCombination) map[string]interface{} {
	scenario, ok := e.scenarios[combo.ScenarioID]
	if !ok {
		return nil
	}
	row, ok := dataRow(scenario, combo)
	if !ok {
		return nil
	}
	values := make(map[string]interface{}, len(row.Values))
	for k, v := range row.Values {
		values[k] = v
	}
	return map[string]interface{}{"data_row": row.ID, "data": values}
}

func (e *Engine) saveRunMetadata(
	ctx context.Context,
	store *statestore.ArenaStateStore,
	combo RunCombination,
	result *ConversationResult,
	runID string,
	start time.Time,
	duration time.Duration,
) error {
	metadata := &statestore.RunMetadata{
		RunID:                        runID,
		Region:                       combo.Region,
		ScenarioID:                   combo.ScenarioID,
		ProviderID:                   combo.ProviderID,
		Labels:                       e.runLabels(combo),
		Params:                       e.runParams(combo),
		StartTime:                    start,
		EndTime:                      time.Now(),
		Duration:                     duration,
		Error:                        result.Error,
		Skipped:                      result.Skipped,
		SkipReason:                   result.SkipReason,
		StopReason:                   result.StopReason,
		StopLimit:                    result.StopLimit,
		CostCapUSD:                   e.costCap(combo),
		SelfPlay:                     result.SelfPlay,
		PersonaID:                    result.PersonaID,
		RecordingPath:                e.GetRecordingPath(runID),
		ConversationAssertionResults: result.ConversationAssertionResults,
		EvalResults:                  result.EvalResults,
		A2AAgents:                    e.getA2AAgentsFromConfig(),
	}

	logger.Debug("Saving run metadata",
		"run_id", runID,
		"recording_path", metadata.RecordingPath,
		"conv_assertions_count", len(result.ConversationAssertionResults),
		"conv_assertions_results", result.ConversationAssertionResults)

	return store.SaveMetadata(ctx, runID, metadata)
}

func (e *Engine) notifyRunCompletion(
	runEmitter *events.Emitter,
	result *ConversationResult,
	runID string,
	duration time.Duration,
	cost float64,
) {
	// End OTel session if tracing is configured via SetTracerProvider
	if e.otelListener != nil {
		e.otelListener.EndSession(runID)
	}

	if runEmitter == nil {
		return
	}
	if result.Error != "" {
		runEmitter.EmitCustom(
			events.EventType("arena.run.failed"),
			"ArenaEngine",
			"run_failed",
			map[string]interface{}{
				"error": result.Error,
			},
			fmt.Sprintf("Run %s failed", runID),
		)
		return
	}
	runEmitter.EmitCustom(
		events.EventType("arena.run.completed"),
		"ArenaEngine",
		"run_completed",
		map[string]interface{}{
			"duration": duration,
			"cost":     cost,
		},
		fmt.Sprintf("Run %s completed", runID),
	)
}

// executeEvalRun executes an evaluation run (recording replay with assertions)
func (e *Engine) executeEvalRun(
	ctx context.Context,
	combo RunCombination,
	runID string,
	startTime time.Time,
	arenaStore *statestore.ArenaStateStore,
	runEmitter *events.Emitter,
	saveError func(string) (string, error),
) (string, error) {
	// Get eval config
	eval, exists := e.evals[combo.EvalID]
	if !exists {
		return saveError(fmt.Sprintf("eval not found: %s", combo.EvalID))
	}

	// For batch evals with specific recording references, create a copy with the overridden path
	evalToUse := eval
	recordingPath := eval.Recording.Path
	if combo.RecordingRef != "" && combo.RecordingRef != eval.Recording.Path {
		evalCopy := *eval
		evalCopy.Recording = arenaconfig.RecordingSource{
			Path: combo.RecordingRef,
			Type: eval.Recording.Type,
		}
		evalToUse = &evalCopy
		recordingPath = combo.RecordingRef
	}

	// Execute evaluation (no provider needed - comes from recording)
	req := ConversationRequest{
		Eval:     evalToUse,
		Config:   e.config,
		Region:   "default", // Not used for evals
		RunID:    runID,
		EventBus: e.eventBus,
		StateStoreConfig: &StateStoreConfig{
			Store: e.stateStore,
			Metadata: map[string]interface{}{
				"eval_id":        combo.EvalID,
				"recording_path": recordingPath,
				"started_at":     startTime.Format(time.RFC3339),
			},
		},
		ConversationID: runID,
	}

	convResult := e.conversationExecutor.ExecuteConversation(withRunID(ctx, runID), req)

	// Calculate duration and cost
	duration := time.Since(startTime)
	cost := convResult.Cost.TotalCost

	// Save run metadata to StateStore (use EvalID in place of ScenarioID)
	if err := e.saveEvalMetadata(ctx, arenaStore, combo, convResult, runID, startTime, duration); err != nil {
		return runID, fmt.Errorf("failed to save eval metadata: %w", err)
	}

	e.notifyRunCompletion(runEmitter, convResult, runID, duration, cost)

	return runID, nil
}

// saveEvalMetadata saves evaluation run results to the state store
func (e *Engine) saveEvalMetadata(
	ctx context.Context,
	store *statestore.ArenaStateStore,
	combo RunCombination,
	convResult *ConversationResult,
	runID string,
	startTime time.Time,
	duration time.Duration,
) error {
	// Save messages to the arena state first
	state := &runtimestore.ConversationState{
		ID:       runID,
		Messages: convResult.Messages,
		Metadata: make(map[string]interface{}),
	}

	// Store the conversation state
	if err := store.Save(ctx, state); err != nil {
		return fmt.Errorf("failed to save conversation state: %w", err)
	}

	// Then save the metadata
	metadata := &statestore.RunMetadata{
		RunID:                        runID,
		ScenarioID:                   combo.EvalID, // Use EvalID in ScenarioID field for storage
		ProviderID:                   evalRunProvider,
		Region:                       defaultRegion,
		StartTime:                    startTime,
		EndTime:                      startTime.Add(duration),
		Duration:                     duration,
		Error:                        convResult.Error,
		Skipped:                      convResult.Skipped,
		SkipReason:                   convResult.SkipReason,
		SelfPlay:                     convResult.SelfPlay,
		PersonaID:                    convResult.PersonaID,
		ConversationAssertionResults: convResult.ConversationAssertionResults,
		A2AAgents:                    e.getA2AAgentsFromConfig(),
	}

	if convResult.Failed {
		metadata.Error = convResult.Error
	}

	return store.SaveMetadata(ctx, runID, metadata)
}

// getA2AAgentsFromConfig safely extracts A2A agent metadata from the engine config.
func (e *Engine) getA2AAgentsFromConfig() []statestore.A2AAgentInfo {
	if e.config == nil {
		return nil
	}
	return convertA2AAgentsFromConfig(e.config.A2AAgents)
}

// convertA2AAgentsFromConfig converts config A2A agent definitions to statestore types.
func convertA2AAgentsFromConfig(agents []arenaconfig.A2AAgentConfig) []statestore.A2AAgentInfo {
	if len(agents) == 0 {
		return nil
	}
	result := make([]statestore.A2AAgentInfo, len(agents))
	for i, agent := range agents {
		info := statestore.A2AAgentInfo{
			Name:        agent.Card.Name,
			Description: agent.Card.Description,
		}
		if len(agent.Card.Skills) > 0 {
			info.Skills = make([]statestore.A2ASkillInfo, len(agent.Card.Skills))
			for j, skill := range agent.Card.Skills {
				info.Skills[j] = statestore.A2ASkillInfo{
					ID:          skill.ID,
					Name:        skill.Name,
					Description: skill.Description,
					Tags:        skill.Tags,
				}
			}
		}
		result[i] = info
	}
	return result
}

// resolveRunTimeout returns the per-run timeout. Precedence (highest first):
//  1. Scenario.Duplex.Timeout — voice scenarios are inherently slow
//     (selfplay LLM + TTS + realtime agent + tool round-trips); a 5m
//     default truncates them before any meaningful scoring happens.
//  2. Defaults.RunTimeout from arena config.
//  3. DefaultRunTimeout (5m).
//
// The scenario parameter is optional — eval runs and other non-scenario
// paths pass nil and fall through to the config / default ladder.
func (e *Engine) resolveRunTimeout(scenario *arenaconfig.Scenario) time.Duration {
	if scenario != nil && scenario.Duplex != nil {
		if d := scenario.Duplex.GetTimeoutDuration(0); d > 0 {
			return d
		}
	}
	if e.config != nil && e.config.Defaults.RunTimeout != "" {
		d, err := time.ParseDuration(e.config.Defaults.RunTimeout)
		if err == nil && d > 0 {
			return d
		}
		logger.Warn("Invalid run_timeout in config, using default",
			"configured", e.config.Defaults.RunTimeout,
			"default", DefaultRunTimeout)
	}
	return DefaultRunTimeout
}

// runIDCounter provides a monotonically increasing nonce for run ID uniqueness.
var runIDCounter atomic.Uint64

// generateRunID creates a unique run ID for a combination, prefixed with the
// caller's batchID. Every run in one ExecuteRuns dispatch shares that batchID,
// so all runs of a "sweep" group together (the RunID prefix up to the first
// "_" is the batch/sweep identifier), while a trailing atomic nonce keeps each
// individual run unique.
func generateRunID(combo RunCombination, batchID string) string {
	nonce := runIDCounter.Add(1)
	if combo.EvalID != "" {
		hash := sha256.Sum256([]byte(fmt.Sprintf("eval_%s", combo.EvalID)))
		return fmt.Sprintf("%s_eval_%s_%x_%04x", batchID, combo.EvalID, hash[:4], nonce)
	}
	hashInput := fmt.Sprintf("%s_%s_%s", combo.Region, combo.ScenarioID, combo.ProviderID)
	if combo.DataRowID != "" {
		hashInput += "_row_" + combo.DataRowID
	}
	hash := sha256.Sum256([]byte(hashInput))
	return fmt.Sprintf("%s_%s_%s_%s_%x_%04x", batchID, combo.ProviderID, combo.Region, combo.ScenarioID, hash[:4], nonce)
}

// batchCounter distinguishes ExecuteRuns dispatches within a process so two
// sweeps in the same clock second still get distinct batch ids.
var batchCounter atomic.Uint64

// newBatchID mints a batch/sweep identifier: a second-resolution timestamp (so
// batches sort chronologically) plus an atomic nonce (so same-second dispatches
// stay distinct). It contains no "_", so it survives as the RunID prefix.
func newBatchID() string {
	return fmt.Sprintf("%s-%04x", time.Now().Format("2006-01-02T15-04-05Z"), batchCounter.Add(1))
}
