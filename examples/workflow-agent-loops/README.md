# Agent Loops

End-to-end demo of [RFC 0009 — Agent Loop Extension](https://promptpack.org/docs/rfcs/agent-loops) running on PromptArena.

Demonstrates, in a single runnable example:

- **Self-transitioning states** — `research` loops back to itself via `on_event: More → research`.
- **`max_visits` with `on_max_visits` redirect** — `research` is capped at 3 visits; the `More` that would make a fourth is transparently redirected to `summarize`.
- **Workflow-level limits** — each scenario's `limits:` block caps total visits, tool calls, and wall time (`workflow_max_visits`, `workflow_max_tool_calls`, `workflow_max_wall_time_sec`).
- **Artifacts** — the `findings` artifact uses `mode: append`, so successive `workflow__set_artifact` calls accumulate notes across iterations. The summariser state reads them back via `{{artifacts.findings}}`.
- **Observability events** — PromptKit emits `workflow.transitioned`, `workflow.max_visits_exceeded`, `workflow.budget_exhausted`, and `workflow.completed` on the event bus, so any listener can observe loop progress and termination.

## Scenarios

| Scenario | What it shows |
|---|---|
| `loop-converges` | LLM gathers three notes and chooses `Done` on its own. Workflow ends via the normal path: `research → summarize → done`. |
| `loop-hits-max-visits` | LLM keeps asking for `More` past the cap. On the `More` that would exceed it, the state machine redirects to `summarize` regardless of what the LLM decided. A `workflow.max_visits_exceeded` event fires. |

## Run

```bash
# Build promptarena if you haven't
make build-arena

# Run the example
cd examples/workflow-agent-loops
../../bin/promptarena run --ci --formats json,markdown

# Open the Markdown report
open out/results.md
```

The example uses a mock provider so no API keys are needed — the canned LLM responses are in `mock-responses.yaml`.

## What to look for in the report

Both scenarios have a **single** user turn. The whole loop — every research
iteration, the handoff to `summarize` and the completion into `done` — runs
inside it, driven by the agent's own transitions rather than by scripted turns.

**`loop-converges`**

- Two `research → research` transitions on `More`, each with `workflow__set_artifact` appending a note (three notes in total, counting the one written alongside `Done`).
- A `research → summarize` transition on `Done`.
- A `summarize → done` transition on `Complete`, followed by `workflow.completed`.

**`loop-hits-max-visits`**

- Two `research → research` transitions on `More`.
- A third `More` that appears as `research → summarize` with `redirected: true` and `original_target: research` — `research` has now been visited three times, which is its cap.
- A `workflow.max_visits_exceeded` event alongside the redirect.
- A `summarize → done` transition on `Complete`, then `workflow.completed`.

## Anatomy

```yaml
# config.arena.yaml excerpt
workflow:
  version: 2
  entry: research
  states:
    research:
      prompt_task: research
      max_visits: 3
      on_max_visits: summarize         # forced exit when cap is hit
      artifacts:
        findings:
          type: text/plain
          mode: append                  # successive set_artifact calls concat
      on_event:
        More: research                  # self-transition
        Done: summarize
    summarize:
      prompt_task: summarize
      on_event: { Complete: done }
    done:
      terminal: true
```

Workflow-wide limits are set per scenario, not in the pack:

```yaml
# scenarios/loop-converges.scenario.yaml excerpt
limits:
  workflow_max_visits: 10          # total state visits across the whole workflow
  workflow_max_tool_calls: 50
  workflow_max_wall_time_sec: 60
```

A run that reaches one of these stops with `StopReason` (CSV `stop_reason`) set to
`budget_exhausted` and a `StopLimit` (CSV `stop_limit`) naming the limit (here
`max_total_visits`, `max_tool_calls` or `max_wall_time_sec`). The tool-call and
wall-time limits are checked before each tool call as well as at each
transition, so they stop a state that loops on tools without ever
transitioning: the call that would go past the limit is refused, and the turn
ends.

The research prompt reads the accumulated findings via the template variable
the runtime injects on each transition:

```
{{artifacts.findings}}
```

## Exposing the loop as an agent (RFC 0011)

The same looping workflow is also exposed as an agent via
[RFC 0011 — Workflow States as Agents](https://promptpack.org/docs/rfcs/workflow-states-as-agents).
The `agents` block backs the `researcher` agent with the `research` workflow
state — invoking it runs the whole research → summarize loop, not a single
prompt. `summarizer` is a plain prompt-backed agent (RFC 0007); the only
difference is the one extra line, `state: research`.

```yaml
# config.arena.yaml excerpt
agents:
  entry: research
  members:
    research:
      state: research     # RFC 0011: this agent runs the workflow loop
      tags: [research]
    summarize:
      tags: [summarize]
```

A state-backed agent is just the workflow pipeline entered at the named state,
so it behaves identically to running the workflow directly. Validation requires
the `state` to reference a real `workflow.states` key and a top-level `workflow`
to be present.

## Why this example exists

The three features exercised here are each individually simple, but their
interaction is the whole point of RFC 0009: let an agent iterate, bound
the iteration cheaply, and accumulate structured state across the loop
without reaching for session memory. If you're implementing an agent
with any iterative behaviour (research, code-gen, planning, extract &
refine), this is the shape.
