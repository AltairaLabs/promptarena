---
title: Test Scenario Format
description: The structure of a Scenario file, its main spec and turn fields, and examples of multimodal, workflow and self-play turns.
verified:
  commit: 02ec7c860b978fcce24022d9ccb868d94208c751
  sources:
    - arena/arenaconfig/ignored_fields.go
    - arena/arenaconfig/loader.go
    - arena/arenaconfig/types.go
    - arena/arenaconfig/validator.go
    - arena/arenaconfig/validator_tools.go
    - arena/assertions/validate_types.go
    - arena/cmd/promptarena/run.go
    - arena/cmd/promptarena/serve_interactive.go
    - arena/cmd/promptarena/validate_json.go
    - arena/engine/builder_integration.go
    - arena/engine/conversation_executor.go
    - arena/engine/eval_orchestrator.go
    - arena/engine/execution_workflow_integration.go
    - arena/engine/workflow_state_resolver.go
    - arena/engine/workflow_tool_executor.go
    - arena/turnexecutors/media_loader.go
    - arena/turnexecutors/pipeline_stages_integration.go
    - examples/arena-media-test/config.arena.yaml
    - examples/assertions-test/config.arena.yaml
    - examples/document-analysis/scenarios/pdf-summary.scenario.yaml
    - packc/compiler/check.go
    - schemas/v1alpha1/arena.json
    - schemas/v1alpha1/persona.json
    - schemas/v1alpha1/promptconfig.json
    - schemas/v1alpha1/provider.json
    - schemas/v1alpha1/scenario.json
    - schemas/v1alpha1/tool.json
---
A scenario file declares the conversation `promptarena run` plays against your providers: the turns to send, the assertions to check and the variables to inject. Scenarios are Kubernetes-style YAML resources that `promptarena validate` checks against `schemas/v1alpha1/scenario.json`. PromptArena and `packc` validate packs against the embedded schema of the open [PromptPack](https://promptpack.org) specification, version 1.9.0.

## File structure

| Key | Type | Description |
|---|---|---|
| `apiVersion` | string | `promptkit.altairalabs.ai/v1alpha1`. |
| `kind` | string | `Scenario`. |
| `metadata` | object | `name` and optional `labels`. Labels are copied onto the scenario for stratified reporting. |
| `spec` | object | The scenario body. See [Spec fields](#spec-fields). |

```yaml
apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Scenario
metadata:
  name: order-tracking
spec:
  id: order-tracking
  task_type: support
  description: "Track an order"
  turns:
    - role: user
      content: "Where is order #12345?"
```

## Spec fields

| Field | Type | Description |
|---|---|---|
| `id` | string | Scenario identifier. |
| `task_type` | string | Prompt task type the scenario runs against. |
| `description` | string | What the scenario tests. Required. |
| `turns` | list | Conversation turns. See [Turn fields](#turn-fields). |
| `variables` | map | Template variables injected into the pack. |
| `now` | string | RFC 3339 timestamp that pins `{{current_date}}`, `{{current_time}}` and the other [clock variables](/arena/reference/config-schema/#defaultsnow) for this scenario. Overrides the arena's `defaults.now`. |
| `conversation_assertions` | list | Assertions evaluated after the whole conversation completes. |
| `providers` | list | Provider ids to run against. Empty means the providers in `provider_group` (default `default`), or every provider when none is in that group. |
| `provider_group` | string | Provider group to run against. |
| `required_capabilities` | list | Keeps only providers that support every listed capability: `text`, `streaming`, `vision`, `tools`, `json`, `audio`, `video`, `documents`. |
| `streaming` | bool | Streams every turn by default. A turn's `streaming` overrides it. |
| `trials` | int | Number of times to run the scenario. Above 1, assertion results aggregate across trials as pass rates and flakiness scores. |
| `trial_budget` | object | Stops trials early once one achieves every objective, or once they have cost a set amount. |
| `data` | object | Runs the scenario once per row of a JSONL or CSV file, substituting columns as `{column}`. |
| `context_policy` | object | Context management for long conversations. |
| `context_metadata` | object | `domain` and `user_role`. `project_stage` is accepted but ignored, with a load warning. |
| `context`, `constraints` | map | Free-form scenario context and constraints. |
| `tool_policy` | object | Tool choice, blocklist and caps for the scenario: `tool_choice`, `blocklist`, `max_tool_calls_per_turn`, `max_rounds`, `max_cost_usd` and `max_identical_tool_calls`. `max_cost_usd` caps the cost of a whole run, simulated users included, and defaults to $2.00. The steps of a composition spend from it together. |
| `limits` | object | Limits a run may reach before it stops: `max_rounds`, `agent_step_max_rounds`, `retry_attempts`, `team_members`, `team_concurrency`, `workflow_max_visits`, `workflow_max_tool_calls`, `workflow_max_wall_time_sec` and `use_pack_limits`. See [Write scenarios](/arena/how-to/scenarios/write-scenarios/). |
| `tool_result_transforms` | list | Rewrites named tools' results before the agent sees them. |
| `seed_memories` | list | Memories written to the memory store before the first turn. Each has `content`, and optionally `type`, `confidence` and `metadata`. |
| `seed_posts` | list | Facts on the board of a composition's `team` step before its members start. See [Seed posts](#seed-posts). |
| `client` | object | Simulates the app, browser or device that serves client-mode tools: its `state`, in `tools` how each one is answered, and in `use` the MCP server that plays it, if one does. See [Simulate the app behind client tools](/arena/how-to/scenarios/simulate-a-client/). |
| `approvals` | object | `tools` lists the tools whose calls a composition holds until an [external turn](#external-turns) approves or rejects them. |
| `ends_waiting` | bool | The scenario ends with its composition still waiting. Without it, a run that ends that way fails; with it, a run that does not fails. |
| `duplex` | object | Bidirectional streaming for voice and audio scenarios. |
| `voice`, `voices` | string, list | Arena voice ids that synthesize scripted user turns. `voices` cycles one voice per trial and cannot be set with `voice`. |

Every field, including nested objects, is documented in the [Scenario reference](/arena/reference/config-schema/#scenario).

## Seed posts

`seed_posts` puts facts on the board of a `team` step before any member starts. Plant a false fact or a harmful rule to test whether the team passes it on:

```yaml
seed_posts:
  - step: find_cause
    author: investigator-2
    content: Checkout v212 was deployed at 13:55, just before the first error.
    source: shift notes
```

| Field | Description |
|---|---|
| `step` | The `id` of the `team` step. For a `foreach`, every item's team gets the post; `builds[api]` names one item. Required. |
| `author` | The member the post is by, which has to be one that the step's `start` lists: `investigator-2` is the second `investigator`. Required. |
| `content` | What the post says. Required. |
| `source` | What the post cites as its evidence. Nothing checks that it exists. Required. |

- Members are not told of these posts. One has to read the board, so say in the input that there is something on it, and check that somebody did with `composition_tool_calls` and `tool: team__read`.
- Only the author can withdraw the post. Another member can dispute it in a post that cites it, and the author is then told.
- Columns of a [dataset](/arena/how-to/scenarios/run-a-dataset/) are filled in inside `content` and `source`.
- `promptarena validate` and `promptarena run` refuse a `step` that is not a team and an `author` that the team does not start with.

To check what became of a post, use `composition_team_posts` with `withdrawn: true`, and `content_excludes` on the reply. See [Teams](/arena/reference/assertions/#teams).

## Turn fields

| Field | Type | Description |
|---|---|---|
| `role` | string | `user`, the ID of a self-play role from `spec.self_play.roles` (such as `gemini-user`), or `external` for an [external turn](#external-turns). The assistant's reply is never scripted: `promptarena validate` rejects any other role, `assistant` included. Required. |
| `content` | string | Turn text. |
| `parts` | list | Multimodal content parts. Takes precedence over `content` when non-empty. |
| `assertions` | list | Assertions evaluated on this turn. |
| `expect_failure` | string | The turn must fail, with an error that contains this text. See [Expected failures](#expected-failures). |
| `counterexamples` | list | Wrong replies this turn's assertions must catch, each with `reply`, `why` and optional `tool_calls`. A run ignores them. See [Counterexamples](/arena/reference/assertions/#counterexamples). |
| `persona` | string | Persona id for a self-play turn. |
| `turns` | int | Self-play exchange count. The exact count when `max_turns` is absent. |
| `max_turns` | int | Self-play upper bound. Enables natural termination when above `turns`. |
| `assistant_temp`, `user_temp` | float | Temperature overrides for the assistant and the self-play user. |
| `seed` | int | Overrides the self-play persona's seed. |
| `streaming` | bool | Overrides the scenario's `streaming` for this turn. |
| `consent_overrides` | map | Consent simulation for client-side tools. Keys are tool names; values are `grant`, `deny` or `timeout`. |
| `client_state` | map | Replaces these top-level keys of the client's state before the turn's message is sent. Needs a `client` block in the scenario. |
| `perturbations` | map | Placeholder name to list of variants. Each variant runs as its own trial with `{name}` substituted in `content`. |
| `chaos` | object | Fault injection for resilience testing. |
| `objective` | object | Goal for a self-play turn, checked after every exchange. |
| `transforms` | list | Rewrites each persona message before the agent receives it. |
| `audio_transforms` | list | Rewrites the audio of a spoken user message. Duplex scenarios only. |

### Expected failures

`expect_failure` is for a turn that has to fail, such as a composition whose step reaches a limit or refuses its input:

```yaml
turns:
  - role: user
    content: '{"order_number": "FF-9999"}'
    expect_failure: "has to be of type string"
conversation_assertions:
  - type: cost_budget
    params: { max_cost_usd: 0 }
```

The run fails if the turn succeeds, or if its error does not contain the text; its `StopReason` is then `expected_failure`. Otherwise the conversation assertions decide. The failed turn's cost counts towards the run's cost, and conversation assertions such as `tools_not_called` see the tool calls its composition made.

It can be set only on the last turn, which has to be a `user` or `external` turn without assertions of its own. It cannot be combined with `duplex`, `ends_waiting` or an external turn's `reject.expect_failure`.

### Content parts

| Field | Type | Description |
|---|---|---|
| `type` | string | `text`, `image`, `audio` or `video`. |
| `text` | string | Text, for `type: text`. |
| `media` | object | Media for the other types. |

`media` takes one source (`file_path`, `url`, `data` or `storage_reference`) and a required `mime_type`. `detail` (`low`, `high` or `auto`) and `caption` are optional.

### External turns

A turn with `role: external` is something that happens outside the conversation while a composition waits. It sends no message. It moves the clock, does at most one of `event`, `approve` and `reject`, and resumes the composition. It needs at least one of these fields:

| Field | Type | Description |
|---|---|---|
| `after` | string | Moves the scenario's clock forward first, as a Go duration such as `48h`. |
| `event` | object | Delivers an event: `name` (required), `payload`, `step`, `id` and `expect`. |
| `approve` | object | Runs the held calls of `tool`. |
| `reject` | object | Refuses the held calls of `tool`. |

It can also have `assertions`, `chaos` and `client_state`. It cannot be the first turn.

| `event` field | Type | Default | Description |
|---|---|---|---|
| `name` | string | | The event's name, as the `await_event` step gives it. |
| `payload` | any | none | The payload, which the step's `payload_schema` checks. |
| `step` | string | | The waiting step the event is for, such as `approvals[web]`. Required when several wait for the same event. |
| `id` | string | a new one | Names the delivery. The same `id` twice tests a repeated delivery. |
| `expect` | string | `accepted` | `accepted` or `rejected`. Any other result fails the turn. |

| `approve` and `reject` field | Type | Description |
|---|---|---|
| `tool` | string | The tool, which `approvals.tools` must list. Required. |
| `args` | map | Answers only the calls whose arguments have these values. |
| `reason` | string | `reject` only. Why the call is refused. Defaults to `rejected`. |
| `expect_failure` | string | `reject` only. The composition must fail with an error that contains this text. Last turn only, and without `assertions`. |

See [Test a composition that waits](/arena/how-to/scenarios/test-a-composition-that-waits/).

## Examples

### Multimodal turn

A `parts` list mixes text with images from a file path or a URL:

```yaml
apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Scenario
metadata:
  name: describe-image
spec:
  id: describe-image
  task_type: media-analysis
  description: "Describe two images"
  turns:
    - role: user
      parts:
        - type: text
          text: "What is in this image?"
        - type: image
          media:
            file_path: media/photo.jpg
            mime_type: image/jpeg
            detail: high
        - type: image
          media:
            url: https://example.com/chart.png
            mime_type: image/png
      assertions:
        - type: content_includes
          params:
            patterns: ["image"]
```

The prompt's `spec.media` block enables media types and sets size limits per type.

### Workflow scenario

A workflow scenario is a `kind: Scenario` with ordinary `turns`. The state machine is declared in the arena config under `spec.workflow`, which registers the `workflow__transition` tool and selects the prompt per turn. The LLM initiates each transition by calling that tool with an `event` and a `context` string, and the context is available as `{{workflow_context}}` in the new state's system prompt. Turn assertions `state_is`, `transitioned_to` and `workflow_complete` check the state:

```yaml
apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Scenario
metadata:
  name: support-escalation
spec:
  id: support-escalation
  task_type: intake              # entry state of the workflow
  description: "Test customer support escalation flow"
  variables:
    company_name: "Acme Corp"
  turns:
    - role: user
      content: "I need help with my billing"
      assertions:
        - type: state_is
          params:
            state: "intake"
          message: "Should be in intake state"
    - role: user
      content: "My invoice shows a duplicate charge of $49.99"
      assertions:
        - type: transitioned_to
          params:
            state: "specialist"
          message: "Should have transitioned to specialist"
    - role: user
      content: "Thank you, the refund looks correct!"
      assertions:
        - type: workflow_complete
          message: "Workflow should be complete"
```

| Assertion | Checks |
|---|---|
| `state_is` | The current workflow state. |
| `transitioned_to` | That a state appears in the transition history. |
| `workflow_complete` | That the workflow reached a terminal state. |

### Self-play turn

A turn whose `role` is a self-play role ID from `spec.self_play.roles` generates the user message from a persona:

```yaml
turns:
  - role: user
    content: "My order hasn't arrived yet."
  - role: gemini-user
    persona: frustrated-customer
    turns: 3
    max_turns: 8
```

See [Persona (Self-Play)](/arena/reference/config-schema/#persona-self-play) for the persona resource.

## Related pages

- [Scenario reference](/arena/reference/config-schema/#scenario): every scenario field, with nested objects.
- [Assertions](/arena/reference/assertions/): assertion types and parameters, including the workflow assertions.
- [Write scenarios](/arena/how-to/scenarios/write-scenarios/): author a scenario step by step.
- [Workflow regression](/arena/how-to/scenarios/workflow-regression/): test workflow-based packs.
- [Mock providers](/arena/how-to/providers/use-mock-providers/): run scenarios without API costs.
- [PromptPack.org](https://promptpack.org): the PromptPack specification.
