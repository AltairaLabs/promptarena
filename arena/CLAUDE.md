# Arena (PromptArena) Module — Claude Code Instructions

## Role

Arena is PromptKit's testing and evaluation framework. It runs scenarios against LLM providers, executes assertions, and produces reports. Arena uses runtime components directly — it does NOT go through the SDK.

## Key Invariant

**Arena imports runtime but never imports SDK.** Arena builds its own pipelines, manages its own tool registry, and handles workflow state machines independently. It uses the same `tools.Registry`, `tools.Executor`, and pipeline stages as the SDK, but wires them differently.

## Architecture Overview

```
tools/arena/
├── engine/                         # Core execution engine
│   ├── engine.go                   # Engine struct, composition root
│   ├── conversation_executor.go    # Turn-by-turn conversation execution
│   ├── workflow_tool_executor.go   # Immediate workflow transitions
│   ├── execution_workflow_integration.go # Workflow init + per-run setup
│   ├── eval_orchestrator.go        # Assertion/eval dispatch
│   └── builder_integration.go      # Tool, provider, prompt registry setup
├── cmd/promptarena/                # CLI entry point
├── assertions/                     # Built-in assertion handlers
├── turnexecutors/                  # Pipeline-based turn execution
├── reader/                         # Config file loading
├── render/                         # Report generation
├── results/                        # JSON, JUnit, Markdown output
├── tui/                            # Terminal UI
└── ...
```

## Critical Design Patterns

### 1. Deferred Workflow Transitions

Arena uses the same deferred transition pattern as the SDK, via the runtime's `TransitionExecutor`. Each run has its own; the run's `workflow__transition` (offered by the runtime's workflow capability) runs on it, defers `ProcessEvent` during tool execution, and the commit happens after the turn completes:

```go
// In CommitPendingTransition() — called via PostTurnHook after each turn,
// and from the resolver for a mid-turn handoff:
tr, err := run.transExec.CommitPending()
// OnCommit: applyPostCommit records the transition and updates
// run.scenario.TaskType, then the run's state-change hook recomputes its
// toolset for the new state (runTools.stateChanged).
```

### 2. Per-Run State Machine Isolation

Each scenario execution gets its own `StateMachine` via `RegisterRun(runID, scenario)`:

```go
type workflowRunState struct {
    transExec     *workflow.TransitionExecutor // independent per run
    scenario      *config.Scenario             // mutable TaskType
    transitions   []map[string]any             // transition history
    onStateChange func()                       // the run's toolset recompute
}
```

This enables concurrent scenario execution without shared state.

### 3. Tools Come From the Runtime

Arena decides no tool offer. The engine builds one `toolset.Catalog` (`tool_catalog.go`) from the registry's tools and the runtime capabilities (workflow, skills, memory, media, a2a); each run gets a `toolset.SessionToolset` (`run_tools.go`) that the provider stage, the duplex stage and composition steps offer and run tools from. The run recomputes it on a commit, a skill activation or deactivation. The registry holds only what the config declares (its tools, MCP and A2A tools) and their executors; capability tools are never registered there.

### 4. Pipeline Per Turn (not Per Conversation)

Arena builds a fresh pipeline for each turn, not per conversation:

```
Turn 1: Build pipeline → execute → save results → assertions
Turn 2: Build pipeline → execute → save results → assertions
...
```

This allows per-turn assertion evaluation and state persistence between turns.

### 5. Eval Orchestrator Cloning

Each concurrent run gets a cloned `EvalOrchestrator` to prevent data races:

```go
runOrch := e.evalOrchestrator.Clone()  // independent metadata per run
```

The runner (immutable eval defs) is shared; metadata (workflow state, emitter) is per-run.

### 6. Mock Provider with Tool Calls

Mock providers (`type: mock`) support canned responses with real tool execution:

- The mock provider simulates the **LLM** only — it decides what to say and which tools to call
- Tools themselves execute for **real** via `tools.Executor` (InMemoryStore, workflow state machine, etc.)
- Mock responses with `tool_calls` trigger real tool execution through the ProviderStage tool loop

**Mock response file format** (`mock-responses.yaml`):
```yaml
scenarios:
  my-scenario-name:        # MUST match scenario metadata.name, NOT spec.id
    turns:
      1:                    # Turn numbers account for multi-round tool loops
        response: "I'll look that up"
        tool_calls:         # Auto-sets type to "tool_calls"
          - name: memory__recall
            arguments:
              query: "user preferences"
      2: "Based on what I found..."  # Text response after tool result
```

**Critical**: Scenario keys in mock-responses.yaml must match the scenario's `metadata.name`, not `spec.id`. The mock repository looks up by metadata name.

**Provider config** references the mock file:
```yaml
spec:
  type: mock
  additional_config:
    mock_config: mock-responses.yaml   # Relative to arena config directory
```

### 7. Runtime Capabilities in Arena

Capabilities like workflow and memory are declared in the arena config and auto-registered — no tool YAML files needed:

```yaml
spec:
  workflow:     # Auto-registers workflow__transition tool + executor
    version: 2
    entry: intake
    states: { ... }

  memory:       # Auto-registers memory__recall/remember/list/forget + executor
    enabled: true
```

The tools execute for real. Only the LLM's decision-making is mocked.

## Adding New Functionality

- **New tool executor**: Implement `tools.Executor`, register in `BuildEngineComponents()`; one that carries per-run state goes in the run's toolset inputs (`runTools.inputsLocked`)
- **New assertion type**: Add handler in `assertions/`, register in handler registry
- **New output format**: Implement in `results/`, wire in render pipeline
- **New workflow tool**: Belongs to the runtime's workflow capability (`runtime/workflow/capability.go` in PromptKit), not Arena.

## Common Mistakes to Avoid

- **Don't import SDK** — Arena and SDK are peers, both consuming runtime
- **Don't share state machines across runs** — always use `RegisterRun` for per-run isolation
- **Never decide a tool offer in Arena.** What a run is offered is its toolset's, computed by the runtime's capabilities and the prompt's `allowed_tools`. Arena supplies inputs (the run's state, skills, scope, session MCP tools, own executors) and nothing else.
- **Never mutate the tool registry or the catalog during a run** — both are shared by every concurrent scenario. `TestToolRegistryIsImmutableAcrossRuns` enforces this.
- **This covers executors, not just descriptors.** `RegisterExecutor` keys by `Name()`, so registering a per-run executor replaces the one every other in-flight run is using. Memory did exactly this and wrote one run's memories into another's scope. Per-run tool state lives in the run's toolset inputs, set up in `run_tools.go`: the skills `ActiveSet`, the memory scope and the run's own HTTP executor (its response budget is per instance). `TestExecutorRegistrationIsConfinedToInit`, `TestDescriptorRegistrationIsConfinedToInit`, `TestRunToolsRegistersNothing` and `TestPerRunFunctionsDoNotRegisterExecutors` enforce this.
- **`runIDFromContext` is the single answer to "which run is asking".** Don't add a second context key carrying the same identity; the workflow scenario-ID key was one and has been collapsed into it. It remains for the workflow bookkeeping, which keeps its per-run state in a run-keyed map.
- **Don't mutate shared EvalOrchestrator** — always Clone() for concurrent runs
- **Never read a pack outside the `pack_file` loader, and never build one.** Everything a run uses must be settable on `arenaconfig.Config` from Go; a pack is one way to fill those fields. The engine once built a stand-in pack from a kit's config to reuse a pack check, and a kit failed on a provider it wired because the stand-in had no `requires` block. See "Packs are input, not configuration" in the repo's AGENTS.md; `TestOnlyThePackLoaderReadsPacks` enforces it.

## Testing

```bash
go test ./tools/arena/... -count=1    # All Arena tests

# Run examples with mock providers
cd examples/guardrails-test
PROMPTKIT_SCHEMA_SOURCE=local ../../bin/promptarena run --mock-provider --ci --formats json,markdown
```
