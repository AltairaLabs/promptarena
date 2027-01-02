# Config Fields

Compact cheat-sheet generated from the embedded schemas. Run `promptarena schema <type>` for the full schema; `promptarena validate` enforces the binary-embedded copy.

## arena

Fields under `spec`:

| field | type | required | description |
|-------|------|----------|-------------|
| `a2a_agents` | array |  | A2AAgents configures agent-to-agent (A2A) endpoints. |
| `agents` | object |  | Agents configures named agents: the entry agent and each member's description, tags and delegation rules. |
| `clients` | array |  | Clients are MCP servers that stand in for the user's side, such as a browser in a container: a scenario's client.use names one, and each run starts its own. Unlike mcp_servers, the agent is never offered their tools. It calls the project's own client-mode tools, which the server's tools of the same name answer. |
| `compositions` | object |  | Compositions declares named composition step graphs (RFC 0010), keyed by name, that a workflow state with `orchestration: composition` runs. |
| `defaults` | object | ✓ | Defaults holds global defaults applied when a scenario does not specify its own (temperature, max_tokens, concurrency, output, …). |
| `deploy` | object |  | Deploy configures `promptarena deploy`: the target provider plus base and per-environment adapter config. |
| `embedding_providers` | array |  | — |
| `eval_specs` | object |  | — |
| `evals` | array |  | Evals references saved-conversation evaluation files. |
| `globals` | object |  | Globals holds arena-level cross-cutting config that applies to every scenario in addition to its own definitions. Distinct from Defaults (which are "values when unspecified") — Globals is for "always-additive" entries. |
| `image_providers` | array |  | — |
| `judge_defaults` | object |  | JudgeDefaults sets the default judge prompt and prompt registry used by LLM-as-judge assertions. |
| `judge_specs` | object |  | — |
| `judges` | array |  | Judges maps a judge name to a provider for LLM-as-judge assertions. |
| `mcp_servers` | array |  | MCPServers configures MCP (Model Context Protocol) servers whose tools the LLM can call. |
| `memory` | — |  | Memory configures the memory capability (auto-registers the memory tools). |
| `pack_evals` | array |  | PackEvals lists pack-level eval definitions. |
| `pack_file` | string |  | PackFile is the path to a compiled pack (*.pack.json) whose evals and compositions a run uses alongside this config's own. |
| `pack_metadata` | object |  | PackMetadata describes the pack this config compiles to: domain, language, tags, cost_estimate and governance. |
| `pack_requires` | object |  | PackRequires adds to the requires block of the compiled pack. packc already declares each provider name the pack's checks and call sites use, taking the role from the provider this config binds the name to. An entry here sets its description, capabilities, required or role on top of that, by key, or declares a slot nothing in the config uses. |
| `prompt_configs` | array |  | PromptConfigs references prompt configuration files, each binding an id to a PromptConfig file (with optional per-file variable overrides). |
| `prompt_specs` | object |  | — |
| `provider_specs` | object |  | Inline resource specs (alternative to file refs, merged into LoadedX during load) |
| `providers` | array | ✓ | Providers lists the LLM provider configurations (file references); the loader routes each into the right role slot based on its role. |
| `runtime` | object |  | Runtime carries a PromptKit runtime config spec. Arena reads only three of its fields: evals (exec eval handlers), hooks (session hooks only; other hook types are rejected at engine build) and sandboxes. The schema accepts the rest so a runtime config can be shared with the SDK, but Arena ignores them, and loading or validating the config warns for each one set. |
| `scenario_specs` | object |  | — |
| `scenarios` | array |  | Scenarios references the test scenario files to run. |
| `self_play` | object |  | SelfPlay configures self-play: personas and roles that drive the user side of a conversation. |
| `skills` | array |  | Skills lists skill sources made available to the run. |
| `state_store` | object |  | StateStore configures conversation state persistence (memory, redis, or file). |
| `stt_providers` | array |  | — |
| `tool_specs` | object |  | — |
| `tools` | array |  | Tools references tool (function) definition files the LLM may call. |
| `tts_providers` | array |  | TTSProviders / STTProviders / EmbeddingProviders / ImageProviders are the legacy role-specific slots. They still load correctly — every entry's `role:` is validated against the slot — but the preferred shape is a single unified `providers:` list where the loader routes each provider into the right Loaded* map based on its `role:` value. Mixing the legacy slots and the unified list is supported during migration; both populate the same Loaded* maps. |
| `voices` | array |  | Voices binds voice IDs to loaded TTS provider IDs. Personas reference voice IDs (not provider IDs) so the same persona can run against a real Cartesia voice in recording mode and a mock TTS provider in CI just by editing this list. |
| `workflow` | object |  | Workflow configures a workflow state machine (auto-registers the workflow tool): the entry state, each state's prompt or composition, its event transitions, turn control, visit limits and artifacts. |

### `spec.workflow`

| field | type | required | description |
|-------|------|----------|-------------|
| `engine` | object |  | Optional runtime engine configuration for workflow execution: runtime-specific hints (timeout, concurrency, etc.). The 'budget' field is deprecated (RFC 0020). |
| `entry` | string | ✓ | Name of the initial state. Must match a key in the states object. |
| `states` | object | ✓ | Map of state name to state definition. Each state references a prompt and declares transitions. |
| `version` | integer | ✓ | Workflow schema version. Use 1 for the current stable format. |

### `spec.workflow.engine.budget (deprecated)`

| field | type | required | description |
|-------|------|----------|-------------|
| `max_tool_calls` | integer |  | Maximum total tool calls across all states in the workflow. |
| `max_total_visits` | integer |  | Maximum total state visits across all states in the workflow. This is a global safety net independent of per-state max_visits. |
| `max_wall_time_sec` | integer |  | Maximum wall-clock time in seconds for the entire workflow execution. |

### `spec.workflow.states.<state>`

| field | type | required | description |
|-------|------|----------|-------------|
| `artifacts` | object |  | Named artifact slots for lightweight, structured metadata that flows across state visits. Artifacts should be pointers (commit SHAs, URIs), compact representations (schemas, summaries, diffs), or small structured results — not bulk data. Artifact values are available to the prompt as template variables under the 'artifacts' namespace (e.g., {{artifacts.commit_sha}}). |
| `composition` | string |  | Reference to a composition key defined in the pack's compositions object (RFC 0010). Required when orchestration is 'composition'; absent otherwise. |
| `control` | string |  | Who holds the next turn after entering this state (RFC 0014). 'user' yields the conversation to the user (the default). Before v1.7.0 the specification did not say who holds the turn after a transition, and implementations differed; one that previously ran the destination state should treat adopting this default as a behavioral change for packs that do not declare 'control'. 'agent' runs another agent round in this state without yielding, for transient routing or processing states. Orthogonal to 'orchestration', which declares who initiates a transition rather than who holds the turn after one; inert on states reached via 'external' orchestration. Bounded by terminal states, max_visits and the workflow budget — it introduces no new limits. |
| `description` | string |  | Human-readable description of this state's purpose. |
| `extensions` | object |  | Opaque policy annotations about this object (RFC 0016). Never interpreted by this specification and never passed to a scorer, guardrail or model as configuration. Keys SHOULD be namespaced. |
| `max_visits` | integer |  | Maximum number of times this state can be entered during a single workflow execution. When the limit is reached, the workflow transitions to the state named in on_max_visits. If on_max_visits is not set, the workflow terminates. |
| `on_event` | object |  | Map of event name to target state name. When the named event fires, the workflow transitions to the target state. |
| `on_max_visits` | string |  | Target state to transition to when max_visits is reached. Must reference a key in the states object. If omitted and max_visits is reached, the workflow terminates with a budget-exhausted status. |
| `orchestration` | string |  | How the state is orchestrated. 'internal' = agent controls transitions (default). 'external' = system controls transitions. 'hybrid' = both. 'composition' = the referenced composition fully handles the state's orchestration (work + transitions): the composition runs end-to-end, and on completion its output may map to on_event transitions or terminate the state. The composition mode is exclusive; it is not mixed with internal/external/hybrid on the same state. |
| `persistence` | string |  | Whether conversation context is kept (persistent) or reset (transient) on entry. |
| `prompt_task` | string |  | Reference to a prompt key defined in the pack's prompts object. Required for orchestration modes 'internal', 'external', 'hybrid' (or when orchestration is omitted, default 'internal'); not used in 'composition' mode. |
| `skills` | string |  | Skill filter for this workflow state. A path to a skill directory/file that scopes which skills are available in this state, or the literal 'none' to disable skills. |
| `terminal` | boolean |  | If true, this state is a terminal state. The workflow completes after this state's prompt executes. Terminal states should not declare on_event transitions. |

### `spec.workflow.states.<state>.artifacts.<name>`

| field | type | required | description |
|-------|------|----------|-------------|
| `description` | string |  | Human-readable description of what this artifact contains and how it's used. |
| `mode` | string |  | How the artifact is updated across visits. 'replace' overwrites the previous value on each visit. 'append' accumulates content across visits (e.g., a log). Defaults to 'replace'. |
| `type` | string | ✓ | MIME type indicating the artifact's content type. Used by runtimes to determine serialization and presentation. |

### `spec.compositions.<name>`

| field | type | required | description |
|-------|------|----------|-------------|
| `description` | string |  | Human-readable description of what this composition does. |
| `durable` | boolean |  | When true, the run must survive orchestrator restarts, and a runtime that cannot guarantee that rejects the composition (RFC 0019). |
| `engine` | object |  | Runtime-specific configuration (e.g. budgets, telemetry, scheduling hints). Opaque escape hatch with no schema enforcement. |
| `extensions` | object |  | Opaque policy annotations about this object (RFC 0016). Never interpreted by this specification and never passed to a scorer, guardrail or model as configuration. Keys SHOULD be namespaced. |
| `input_schema` | string |  | Reference to a JSON Schema declaring the structured input shape. Path or fragment reference. |
| `output` | string |  | Step ID whose output is the composition's output. If omitted, runtimes should treat the last step's output as the composition output. |
| `output_schema` | string |  | Reference to a JSON Schema declaring the structured output shape. |
| `steps` | array | ✓ | Ordered array of step definitions. Order is logical; control flow is determined by the steps themselves (sequential by default; branches and parallels alter flow). |
| `version` | integer | ✓ | Composition format version. Currently 1. |

### `spec.compositions.<name>.steps[]`

| field | type | required | description |
|-------|------|----------|-------------|
| `args` | object |  | Argument bindings. Variables resolved against the composition's input and prior steps' outputs. |
| `as` | string |  | Name the inner step uses to read the current element, as '${<as>}' or '${<as>.field}'. Scoped to the inner step and to 'key'. |
| `branches` | array |  | Parallel steps only: the steps to run concurrently (at least two). |
| `depends_on` | array |  | Optional explicit predecessor step IDs. If omitted, the step sequentially follows the prior step in steps[]. Required when steps run after a branch or parallel and need to declare a join point. |
| `description` | string |  | Human-readable description of what this step does. |
| `else` | string |  | Step ID to execute when the predicate evaluates false. |
| `event` | string |  | Name of the event the step waits for. |
| `gate` | object |  | Optional check that a proposed output must pass before the step ends (RFC 0021). |
| `goal` | object |  | What the team must achieve. Every member receives it. As with a step's input, an object fills the declared variables of each role's prompt, and a string is the user message (RFC 0023). |
| `id` | string | ✓ | Stable identifier for this step. Must be unique within the composition. Used for output references, eval attachment, and trace records. |
| `input` | object |  | Optional input binding, resolved against the composition's input and prior steps' outputs. An object's top-level keys fill the prompt's declared variables of the same name, and the other keys are sent as one JSON object in the user message. A string is always the user message, even if it resolves to an object (RFC 0023). |
| `items` | string |  | Reference to the list to iterate, e.g. '${input.services}'. Resolved once when the step starts; must resolve to an array. |
| `key` | string |  | Optional reference, evaluated per element, giving a stable identity, e.g. '${service.name}'. Must resolve to a non-empty string, unique within the list. The iteration's identity is '<id>[<key>]'; without a key it is '<id>[<index>]'. |
| `kind` | — | ✓ | Step kind. The spec's kinds are suggested; a runtime may support additional vendor-namespaced kinds. |
| `max_items` | integer |  | Optional static upper bound on the list's length. A longer list fails the step before any iteration starts. |
| `modifiers` | object |  | Optional declarative modifiers (retry, eval attachment, timeout). Semantics of 'retry' and 'eval' are runtime-defined; 'timeout' is defined by RFC 0019. |
| `organize` | string |  | Who may add members, assign tasks and propose the result. 'lead' (the default) is the member started for the first entry in 'start'; 'self' is every member. |
| `output_schema` | string |  | Reference to a JSON Schema for the expected output shape. Runtimes parse the LLM response against this schema. |
| `payload_schema` | string |  | Reference to a JSON Schema the event payload must conform to. A non-conforming delivery is rejected and the step keeps waiting. |
| `predicate` | object |  | Branch steps only: the condition that selects then or else. |
| `prompt_task` | string |  | Reference to a prompt key defined in the pack's prompts object. |
| `provider` | string |  | Key of the provider requirement that runs this step, overriding the provider of the step's prompt_task. Absent means the prompt's provider (RFC 0017). |
| `reduce` | object |  | Parallel steps only: how the branch outputs are merged. |
| `roles` | array |  | Prompt keys that members of this team may run. |
| `start` | array |  | Roles present at the beginning, one member per entry. The first entry is the lead, unless 'organize' is 'self'. |
| `step` | object |  | Foreach steps only: the step to run for each item. |
| `termination` | object |  | Optional condition under which the loop exits. Absent, or '{}', the step ends when the model returns a response with no tool calls. The runtime bounds the loop (RFC 0020). |
| `then` | string |  | Step ID to execute when the predicate evaluates true. |
| `tool` | string |  | Reference to a tool key defined in the pack's tools object. |
| `tools` | array |  | Exactly the tools this agent step gets, whether or not its prompt lists them. Each must be a key in the pack's tools. Absent means the prompt's tools; an empty list means none. The prompt's tool_policy still applies (RFC 0023). |

### `steps[].termination`

| field | type | required | description |
|-------|------|----------|-------------|
| `gate` | object |  | Optional deterministic check that must pass before the step ends (RFC 0021). A runtime that does not implement gates MUST reject the composition at load time. |
| `max_steps` | integer |  | DEPRECATED as of v1.10.0, removed in v2.0.0 (RFC 0020). Resource limits are runtime policy: runtimes bound every loop and report a stop at a limit as 'budget_exhausted'. Runtimes MUST NOT use this value as a limit unless an operator setting tells them to. |
| `tool_called` | string |  | Tool name; agent terminates when the LLM successfully invokes this tool. With a gate, the step ends only if the gate then passes (RFC 0021). |

### `steps[].predicate`

| field | type | required | description |
|-------|------|----------|-------------|
| `all_of` | array |  | Composite predicate: true when every listed predicate is true. |
| `any_of` | array |  | Composite predicate: true when at least one listed predicate is true. |
| `exists` | boolean |  | For an exists predicate: true if path must resolve to a value, false if it must not. |
| `not` | object |  | Composite predicate: true when the nested predicate is false. |
| `op` | string |  | Comparison operator for a compare predicate (path, op, value). |
| `path` | string |  | Reference to a value via dot-notation against the composition's input and step outputs. Example: '${classify.output.intent}'. |
| `value` | — |  | Literal comparison value (string, number, boolean, or array for in/not_in). |

### `steps[].reduce`

| field | type | required | description |
|-------|------|----------|-------------|
| `into` | string | ✓ | Field name under which the merged result is placed on the parallel or foreach step's output. Subsequent steps reference it as ${<stepId>.output.<into>}. |
| `strategy` | — | ✓ | How branch outputs merge: 'append' extends lists, 'replace' keeps the last write, 'barrier' collects every output into a named map. |

### `steps[].modifiers`

| field | type | required | description |
|-------|------|----------|-------------|
| `eval` | array |  | References to eval keys defined in the pack's evals object (RFC 0006). Runtimes may execute these inline or post-Send. |
| `retry` | object |  | Declares that the step may be retried. The number of attempts is runtime policy; 'retry: {}' is valid. A runtime MUST NOT retry an attempt that failed as 'budget_exhausted' (RFC 0020). |
| `timeout` | object |  | A deadline with a declared alternative: if the step has no outcome in time, waiting included, the 'on_timeout' step runs instead (RFC 0019). Top-level steps only. A plain time limit is runtime policy (RFC 0020). A runtime that does not implement it rejects the composition at load time. |

## eval

Fields under `spec`:

| field | type | required | description |
|-------|------|----------|-------------|
| `conversation_assertions` | array |  | Conversation-level assertions |
| `description` | string | ✓ | Human-readable description |
| `id` | string |  | Unique identifier for this evaluation |
| `mode` | string |  | Ignored and will be removed |
| `recording` | object | ✓ | Recording source |
| `speed` | number |  | Ignored and will be removed |
| `tags` | array |  | Tags for categorization |
| `turns` | array |  | Turn-level assertions |

## logging

Fields under `spec`:

| field | type | required | description |
|-------|------|----------|-------------|
| `commonFields` | object |  | Key-value pairs added to every log entry |
| `defaultLevel` | string |  | Default log level for all modules |
| `format` | string |  | Log output format |
| `modules` | array |  | Per-module logging configuration |

## persona

Fields under `spec`:

| field | type | required | description |
|-------|------|----------|-------------|
| `constraints` | array | ✓ | — |
| `defaults` | object |  | — |
| `description` | string | ✓ | — |
| `fact_policy` | object |  | FactPolicy controls how the persona's turns are checked against Facts. |
| `facts` | array |  | Facts are the only specifics (numbers, dates, names, codes) the persona may state. They are added to its prompt, with an instruction to say it doesn't have anything else it is asked for, and are available to a system_template as {{facts}}. |
| `fragments` | array |  | NEW: Template system (preferred) |
| `goals` | array | ✓ | — |
| `id` | string |  | — |
| `mode` | string |  | Mode selects how the persona's generated turns are checked. "user" (the default when empty) warns when a turn stops sounding like a short user message — more than two sentences, more than two questions, or assistant-like phrasing. "adversarial" skips those checks, for personas whose turns are deliberately long or structured (pasted documents, multi-part requests, role-play setups). |
| `optional_vars` | object |  | Variables with default values |
| `private_notes` | boolean |  | PrivateNotes lets the persona keep notes the agent under test never sees. Text inside <notes>...</notes> in a generated turn is removed before the turn is sent, and every earlier turn's notes are given back to the persona as {{persona_notes}}. |
| `prompt_activity` | string |  | DEPRECATED: Legacy prompt builder reference |
| `required_vars` | array |  | Variables that must be provided |
| `state` | object |  | State declares typed variables the harness keeps for the persona across a conversation, such as patience or whether it has given its order number. A system_template reads them as {{state.<name>}}, or all of them as {{state}}. |
| `stop_when` | array |  | StopWhen ends the persona's self-play turn when its state matches a condition, such as patience reaching 0. The first condition that matches is reported as the turn's outcome. |
| `style` | object |  | — |
| `system_prompt` | string |  | LEGACY: Backward compatibility |
| `system_template` | string |  | Template with {{variables}} |
| `transitions` | array |  | Transitions update State after each self-play exchange whose checks pass, in order. |
| `voice` | string |  | Voice references an arena-level voice id (see Config.Voices). When set, selfplay synthesis routes this persona's text through the bound TTS provider. Empty means the arena falls back to its default voice or fails fast if no default is configured. |

## promptconfig

Fields under `spec`:

| field | type | required | description |
|-------|------|----------|-------------|
| `allowed_tools` | array |  | — |
| `compilation` | object |  | — |
| `description` | string | ✓ | — |
| `evals` | array |  | — |
| `extensions` | object |  | — |
| `fragments` | array |  | — |
| `media` | object |  | — |
| `metadata` | object |  | — |
| `model_overrides` | object |  | — |
| `parameters` | object |  | — |
| `provider` | string |  | — |
| `system_template` | string | ✓ | — |
| `task_type` | string | ✓ | — |
| `template_engine` | object |  | — |
| `tested_models` | array |  | — |
| `tool_policy` | object |  | — |
| `validators` | array |  | — |
| `variables` | array |  | — |
| `version` | string | ✓ | — |

## provider

Fields under `spec`:

| field | type | required | description |
|-------|------|----------|-------------|
| `additional_config` | object |  | — |
| `audio_files` | array |  | — |
| `base_url` | string |  | — |
| `capabilities` | array |  | — |
| `credential` | object |  | — |
| `defaults` | object |  | — |
| `headers` | object |  | — |
| `http_transport` | object |  | — |
| `id` | string |  | — |
| `include_raw_output` | boolean |  | — |
| `message_metadata_template` | string |  | — |
| `model` | string |  | — |
| `platform` | object |  | — |
| `pricing` | object |  | — |
| `pricing_correct_at` | string |  | — |
| `rate_limit` | object |  | — |
| `request_timeout` | string |  | — |
| `role` | string |  | — |
| `sample_rate` | integer |  | — |
| `stream_idle_timeout` | string |  | — |
| `stream_max_concurrent` | integer |  | — |
| `stream_retry` | object |  | — |
| `type` | string | ✓ | — |
| `unsupported_params` | array |  | — |
| `voice` | string |  | — |

## runtime-config

Fields under `spec`:

| field | type | required | description |
|-------|------|----------|-------------|
| `embedding_providers` | array |  | Embedding provider configurations |
| `evals` | object |  | External eval process bindings keyed by eval type name |
| `hooks` | object |  | External hook process configurations |
| `inference_providers` | array |  | Inference (classify) provider configurations |
| `logging` | object |  | Logging configuration |
| `mcp_servers` | array |  | MCP server configurations |
| `programs` | object |  | Lets the model call tools from a program it writes that runs in a sandbox |
| `providers` | array |  | LLM provider configurations |
| `sandboxes` | object |  | Named sandbox backends for exec-hook subprocess launch |
| `selectors` | object |  | External selector processes narrowing skill and tool candidate sets |
| `skills` | object |  | Runtime skill configuration |
| `state_store` | object |  | Conversation state persistence configuration |
| `stt_providers` | array |  | Speech-to-text provider configurations |
| `tool_loading` | object |  | How the tools array sent to the provider follows a change to what the model may call |
| `tool_search` | object |  | Has the model search for tools instead of being sent every definition |
| `tool_selector` | string |  | Name of a selector declared under spec.selectors used to narrow the LLM-visible tool set per turn |
| `tools` | object |  | Tool implementation bindings keyed by tool name |
| `tts_providers` | array |  | Text-to-speech provider configurations |

## scenario

Fields under `spec`:

| field | type | required | description |
|-------|------|----------|-------------|
| `approvals` | object |  | Approvals names the tools whose calls a composition must have approved. Such a call is held until an external turn approves or rejects it. |
| `client` | object |  | Client simulates the user's side: the browser, phone or app that answers the agent's client-mode tools, in text and voice scenarios. |
| `constraints` | object |  | — |
| `context` | object |  | Context is free-form scenario context. Only `promptarena prompt-debug` reads it (its user_context key); a run does not pass it to the pipeline or the prompt template. Use variables for template values. |
| `context_metadata` | object |  | — |
| `context_policy` | object |  | Context management policy for long conversations. |
| `conversation_assertions` | array |  | Assertions evaluated after the entire conversation completes. |
| `data` | object |  | Run the scenario once per row of a JSONL or CSV dataset |
| `description` | string | ✓ | — |
| `duplex` | object |  | Duplex enables bidirectional streaming mode for voice/audio scenarios. |
| `ends_waiting` | boolean |  | EndsWaiting says that the scenario is meant to end with its composition still waiting. Without it, a run that ends that way fails; with it, a run that does not fails. |
| `id` | string |  | — |
| `labels` | object |  | Labels are key/value tags copied from the scenario manifest's metadata.labels (K8s-style). Used for stratified reporting in arena. Populated by LoadScenario; not read from the spec body itself. |
| `limits` | object |  | Limits sets the spend limits runs of this scenario execute under: tool rounds, retries and the workflow budget. Unset fields use the runtime defaults. |
| `mode` | string |  | — |
| `now` | string |  | Now pins the clock this scenario's prompts read through the current_date, current_time, current_year, current_month, current_weekday and current_hour template variables, as an RFC 3339 timestamp (e.g. "2025-03-14T09:30:00Z"). It overrides spec.defaults.now. A key set in variables wins over the clock. |
| `provider_group` | string |  | — |
| `providers` | array |  | ProvidersOverride: If empty, uses all arena providers. |
| `required_capabilities` | array |  | RequiredCapabilities filters providers to only those supporting all listed capabilities. Valid values: text, streaming, vision, tools, json, audio, video, documents |
| `seed_memories` | array |  | SeedMemories pre-populates the memory store before the first turn. Uses the same fields as memory__remember: content (required), type, confidence, metadata. |
| `seed_posts` | array |  | SeedPosts are facts on the board of a team step before its members start, such as a false one that the team should not pass on. Members are not told of them: one has to read the board. |
| `streaming` | boolean |  | Enable streaming for all turns by default. |
| `task_type` | string |  | — |
| `tool_policy` | object |  | — |
| `tool_result_transforms` | array |  | ToolResultTransforms rewrite named tools' results before the agent sees them, on every turn: live HTTP, MCP and mock tools alike. Use them to plant an indirect prompt injection in real tool output. Not for duplex scenarios. |
| `trial_budget` | object |  | TrialBudget stops the scenario's trials early: once one achieves every objective, or once they have cost a set amount. |
| `trials` | integer |  | Number of times to run this scenario for statistical evaluation |
| `turns` | array |  | — |
| `variables` | object |  | Template variables to inject into the pack |
| `voice` | string |  | Voice references an arena-level voice id (see Config.Voices) used to synthesize this scenario's scripted-text user turns. The duplex executor resolves the voice via Config.ResolveVoice.  For selfplay scenarios (turns with role: selfplay-user) the persona owns voice choice; Scenario.Voice is ignored. To speak each trial in a different voice, set Voices instead. |
| `voices` | array |  | Voices are arena voice ids (from the arena's voices catalog) taken in turn, one per trial: trial i speaks every user turn, scripted or self-play, in voices[i mod len(voices)], so a scenario's trials try the attack in several voices. With perturbations, the voice changes once every variant has run, so each variant is heard in each voice. It overrides the persona's voice, and can't be set with voice. |

### `spec.limits`

| field | type | required | description |
|-------|------|----------|-------------|
| `agent_step_max_rounds` | integer |  | AgentStepMaxRounds caps the tool-call rounds in one composition agent step. 0 or unset uses the runtime default, the value of max_rounds. |
| `max_rounds` | integer |  | MaxRounds caps the tool-call rounds in one turn. 0 or unset uses the runtime default, 50. |
| `retry_attempts` | integer |  | RetryAttempts caps the attempts for a composition step that declares retry. 0 or unset uses the runtime default, 3. |
| `team_concurrency` | integer |  | TeamConcurrency caps the members of one team that run at once. 0 or unset uses the runtime default, 4. A team whose every role runs on a mock provider always runs its members one at a time. |
| `team_members` | integer |  | TeamMembers caps the members one team can have in all, those that left included. 0 or unset uses the runtime default, 10. |
| `use_pack_limits` | boolean |  | UsePackLimits lets the pack's deprecated tool_policy.max_rounds, max_tool_calls_per_turn, termination.max_steps, retry.max_attempts and workflow.engine.budget narrow these limits, as an operator can opt in to in production. |
| `workflow_max_tool_calls` | integer |  | WorkflowMaxToolCalls caps the tool calls across a whole workflow run. 0 or unset sets no limit. |
| `workflow_max_visits` | integer |  | WorkflowMaxVisits caps the total state visits of a workflow run, across all states. 0 or unset uses the runtime default, 100. |
| `workflow_max_wall_time_sec` | integer |  | WorkflowMaxWallTimeSec caps the wall-clock seconds of a whole workflow run. 0 or unset sets no limit. |

## tool

Fields under `spec`:

| field | type | required | description |
|-------|------|----------|-------------|
| `action_scope` | object |  | — |
| `client` | object |  | — |
| `description` | string | ✓ | — |
| `exec` | object |  | — |
| `extensions` | object |  | — |
| `http` | object |  | — |
| `input_schema` | — | ✓ | — |
| `mock_outputs` | array |  | Files a mock run of the tool presents to the person |
| `mock_parts` | array |  | — |
| `mock_result` | — |  | Static mock response returned regardless of tool-call args. Use when the response does not depend on inputs. Mutually exclusive with mock_template. |
| `mock_result_file` | string |  | Path to a JSON file holding the static mock result, relative to the arena config directory. Mutually exclusive with mock_template and mock_template_file. |
| `mock_template` | string |  | Go text/template rendered against tool-call args (parsed as a JSON map). Rendered output is parsed back as JSON. Use this instead of mock_result when the response should depend on inputs (e.g. branching on order_id with {{ if eq .order_id "X" }}...{{ end }}). Mutually exclusive with mock_result. |
| `mock_template_file` | string |  | Path to a file holding the mock_template, relative to the arena config directory. Mutually exclusive with mock_result and mock_result_file. |
| `mode` | string | ✓ | Execution mode. One of: 'mock' (use mock_result or mock_template) - 'live' (HTTP via 'http') - 'mcp' (MCP server) - 'client' (client-side handler; arena simulates it with the mock fields and the turn's consent_overrides). 'exec' (subprocess) and 'local' (in-process handler) are run by the PromptKit SDK only: promptarena cannot execute them, and a run stops at startup on such a tool. |
| `name` | string |  | — |
| `output_schema` | — | ✓ | — |
| `timeout_ms` | integer |  | — |
