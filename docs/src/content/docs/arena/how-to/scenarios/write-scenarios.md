---
title: Write Test Scenarios
description: Create a scenario file, add turns and assertions, and choose which providers it runs against.
verified:
  commit: 02ec7c860b978fcce24022d9ccb868d94208c751
  sources:
    - arena/arenaconfig/types.go
    - arena/assertions/types.go
    - arena/assertions/validate_params.go
    - arena/cmd/promptarena/init.go
    - arena/cmd/promptarena/run.go
    - arena/cmd/promptarena/validate_json.go
    - arena/engine/execution.go
    - arena/turnexecutors/pipeline_stages_integration.go
---

Write a scenario: the scripted conversation Arena sends to a provider, with the assertions each response must pass.

## Prerequisites

- The `promptarena` CLI.
- An arena config with a prompt and a provider, or a new project from `promptarena init`.

## Steps

1. Start from a generated project:

   ```bash
   promptarena init my-test --quick --provider mock
   ```

   This writes a working scenario to `my-test/scenarios/basic-test.scenario.yaml`, listed under `spec.scenarios` in `my-test/config.arena.yaml`. Edit it, or add your own file next to it.

2. Write the scenario file. `spec.task_type` selects the prompt config with the same `task_type`:

   ```yaml
   apiVersion: promptkit.altairalabs.ai/v1alpha1
   kind: Scenario
   metadata:
     name: basic-customer-inquiry
     labels:
       category: customer-service
       priority: basic

   spec:
     task_type: support
     description: "Tests customer support responses"

     turns:
       - role: user
         content: "What are your business hours?"
         assertions:
           - type: content_includes
             params:
               patterns: ["Monday"]
             message: "Should mention business days"

       - role: user
         content: "Do you offer weekend support?"
         assertions:
           - type: content_includes
             params:
               patterns: ["Saturday"]
             message: "Should mention weekend availability"
   ```

   Each turn is one user message: `role` is `user`, or the ID of a self-play role from `spec.self_play.roles`. The assistant's reply is never scripted. The turns run in order in one conversation, so later turns test context retention. `message` sits beside `params`, not inside it.

3. Add the scenario to the arena config:

   ```yaml
   spec:
     scenarios:
       - file: scenarios/basic-customer-inquiry.yaml
   ```

4. Assert on tool use where the turn should call a tool:

   ```yaml
   turns:
     - role: user
       content: "What's the weather in San Francisco?"
       assertions:
         - type: tools_called
           params:
             tools: ["get_weather"]
           message: "Should call weather tool"
         - type: content_includes
           params:
             patterns: ["temperature"]
           message: "Should mention temperature"
   ```

   To run an assertion only when a condition holds, add `when`. The assertion is skipped, not failed, when the condition is not met:

   ```yaml
         - type: content_includes
           params:
             patterns: ["shipped"]
           when:
             tool_called: lookup_order
   ```

   `when` takes `tool_called`, `tool_called_pattern`, `any_tool_called` and `min_tool_calls`.

5. Prefer loose assertions to exact ones. An exact sentence breaks on any rewording; a phrase plus a format check does not:

   ```yaml
   assertions:
     - type: content_includes
       params:
         patterns: ["account balance"]
       message: "Should mention balance"
     - type: content_matches
       params:
         pattern: '\$\d+\.\d{2}'
       message: "Should include dollar amount"
   ```

6. If the scenario needs a feature only some providers have, list it in `required_capabilities`. The scenario then runs only against providers whose `capabilities` list contains every entry. If no provider qualifies, the scenario does not run, and the `--provider` filter does not bring one back:

   ```yaml
   spec:
     task_type: capability-test
     description: "Test vision with streaming"
     required_capabilities:
       - vision
       - streaming
     streaming: true

     turns:
       - role: user
         parts:
           - type: text
             text: "Describe this image"
           - type: image
             media:
               url: "https://example.com/image.png"
               mime_type: "image/png"
   ```

   Capability names: `text`, `streaming`, `vision`, `tools`, `json`, `audio`, `video`, `documents`.

7. To run the scenario against named providers only, list their IDs in the scenario's `providers`. Without it, the scenario runs against every provider in its provider group:

   ```yaml
   spec:
     providers: [openai, claude-sonnet, gemini-pro]
   ```

8. To control tool calling, set `tool_policy`:

   ```yaml
   spec:
     tool_policy:
       tool_choice: required
       max_tool_calls_per_turn: 3
   ```

   `tool_choice` is `auto`, `required`, `none` or a tool name. The scenario's `tool_policy` is merged with the prompt's `tool_policy`. `blocklist` lists are combined, and the scenario's `tool_choice` is used when it sets one, otherwise the prompt's, otherwise `auto`.

   `max_tool_calls_per_turn` (no cap when unset), `max_cost_usd` and `max_identical_tool_calls` stay in the scenario's `tool_policy`. Tool-call rounds are also capped by `limits.max_rounds` (next step); when the scenario's `tool_policy.max_rounds` is set as well, the lower of the two applies. A prompt's own `tool_policy.max_rounds` and `max_tool_calls_per_turn` are deprecated and ignored unless the scenario sets `limits.use_pack_limits: true`; they can then only lower the scenario's values.

9. To change how far a run may go before it is stopped, set `limits`:

   ```yaml
   spec:
     limits:
       max_rounds: 20                 # tool-call rounds in one turn
       workflow_max_visits: 10        # total state entries in a workflow
       workflow_max_wall_time_sec: 60
   ```

   Every field is optional, and a field left unset or `0` uses its default.

   | Field | Limits | Default |
   |---|---|---|
   | `max_rounds` | Tool-call rounds in one turn. | 50 |
   | `agent_step_max_rounds` | Tool-call rounds in one composition agent step. A scenario `tool_policy.max_rounds` also caps agent steps, and the lower of the two applies. | The value of `max_rounds` |
   | `retry_attempts` | Attempts for a composition step that declares `retry`. | 3 |
   | `team_members` | Members one composition `team` can have in all, those that left included. | 10 |
   | `team_concurrency` | Members of one team that run at once. When every role runs on a mock provider, members always run one at a time. | 4 |
   | `workflow_max_visits` | Entries into workflow states across the whole run. | 100 |
   | `workflow_max_tool_calls` | Tool calls across the whole workflow run. The call that would go past it is refused and the turn stops. | No limit |
   | `workflow_max_wall_time_sec` | Wall-clock seconds for the whole workflow run, checked before each tool call and at each transition. | No limit |
   | `use_pack_limits` | Lets the pack's deprecated limits narrow the values above. | `false` |

   The `agent_step_max_rounds` and `retry_attempts` fields need a composition in the pack, the `team_*` fields need a `team` step, and the `workflow_*` fields need a workflow; `promptarena validate` reports one set without it. A run that stops at a limit fails with `StopReason` (CSV `stop_reason`) set to `budget_exhausted` and a `StopLimit` (CSV `stop_limit`) that names the limit (see [Output formats](/arena/reference/output-formats/#stop-limits)). `promptarena validate` and `packc` warn about pack fields that set limits, including `workflow.engine.budget`, `termination.max_steps` and `retry.max_attempts`.

## Verify

Check the config first. `promptarena validate config.arena.yaml` reports unknown assertion types and `params` the assertion handler does not read.

```bash
promptarena validate config.arena.yaml
```

Then run the scenario by its `metadata.name`:

```bash
promptarena run --scenario basic-customer-inquiry
```

The run summary lists one result per provider, and `out/results.md` shows each assertion's outcome and `message`. `--scenario` matches scenario names only. Labels in `metadata.labels` appear in the results, and `promptarena run --objectives-group-by label.<key>` groups the objectives report by them.

## Related pages

- [Scenario Format Reference](/arena/reference/scenario-format/)
- [Configuration schema: Scenario](/arena/reference/config-schema/#scenario), for every field
- [Assertions Reference](/arena/reference/assertions/)
- [Validate Outputs](/arena/how-to/scenarios/validate-outputs/)
- [Run a Scenario Over a Dataset](/arena/how-to/scenarios/run-a-dataset/)
- [Configure Providers](/arena/how-to/providers/configure-providers/)
- [Examples](/arena/examples/)
