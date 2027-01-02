---
title: Simulate the App Behind Client Tools
description: Give a scenario a client with its own state, so client-mode tools return real answers, a persona fills in question cards, and assertions check what the agent did.
verified:
  commit: 734c5c7b
  sources:
    - arena/arenaconfig/client.go
    - arena/assertions/clientstate/clientstate.go
    - arena/clientsim/local.go
    - arena/clientsim/mcp.go
    - arena/clientsim/session.go
    - arena/engine/execution_client.go
    - arena/selfplay/tool_answer.go
    - arena/turnexecutors/selfplay_client.go
---

A tool with `mode: client` runs in the app, browser or device your agent talks to. Add a `client` block to a scenario to simulate that side: what it holds, how each tool answers, and what the person using it enters.

`examples/client-tools/` has a runnable version of each step.

## Prerequisites

- A tool with `mode: client`. See [Tutorial 8](/arena/tutorials/08-client-tools/).
- For step 3, a persona and a self-play role. See [Write Test Scenarios](/arena/how-to/scenarios/write-scenarios/).

## Steps

1. Describe the client's state, and how each tool uses it:

   ```yaml
   client:
     state:
       location: {city: London, lat: 51.5, lng: -0.1}
       page: /home
     tools:
       get_location: {returns: state.location}
       open_page:
         sets: {page: args.path}
         returns: {page: state.page}
   ```

   `returns` is the tool's result. `sets` changes the state first. A string that starts with `state.` or `args.` is a path to a value in the client's state or the call's arguments; anything else is returned as written.

2. Change the state between turns with `client_state`, for something the person does without the agent asking:

   ```yaml
   turns:
     - role: user
       content: "Which of your shops is nearest to me?"
     - role: user
       content: "I've just got off a train. Which one is nearest now?"
       client_state:
         location: {city: Leeds, lat: 53.8, lng: -1.5}
   ```

   The change replaces the whole top-level key.

3. Have the self-play persona answer a tool that needs a person, such as a question card:

   ```yaml
   client:
     state: {page: /orders}
     tools:
       ask_questions: {answered_by: persona}
   turns:
     - role: customer
       persona: busy-customer
       turns: 2
   ```

   When the agent calls `ask_questions`, the persona sees the call, the conversation and the client's state, and its answer becomes the tool's result. The agent then carries on with the same turn. The answer matches the tool's `output_schema`; a reply that doesn't is retried once.

4. Check what the agent did, rather than what it says it did:

   ```yaml
   conversation_assertions:
     - type: client_state
       params: {path: page, equals: /returns}
   ```

   An agent that says "I've opened the returns page" without calling the tool fails this. See [Client state](/arena/reference/assertions/#client-state).

5. Run the scenario:

   ```bash
   promptarena run --scenario moving-customer
   ```

## How it behaves

- **One client per run.** Trials and concurrent runs never share state.
- **Tools you leave out** return their `mock_result`, as they do without a `client` block.
- **Scripted turns have no persona.** If the agent calls an `answered_by: persona` tool during one, the run fails. In a scenario with only scripted turns, the config does not load.
- **The persona stays consistent.** It sees its earlier answers when it writes its next message or fills in another card. Its answers count towards the run's cost.
- **Failures are told apart.** If the persona's model is unavailable, the run is inconclusive. If the `client` block can't answer a call, for example because the call has no argument that `args.path` names, the run fails.
- **Placeholders** from a [dataset](/arena/reference/config-schema/#data) or [`perturbations`](/arena/reference/config-schema/#perturbations) are filled in inside `client` and `client_state`, in every value but not in names. A filled-in value in `returns` or `sets` that starts with `state.` or `args.` is read as a path.
- **What happened is recorded.** The [web UI](/arena/how-to/interfaces/use-the-web-ui/) shows the client's tool calls, state changes and final state on the run's **Client** tab. The JSON result holds the same under `Client`.
- **Objectives** with `search` or `rewind` can't be used with a `client` block.

## Use it in a voice scenario

The `client` block means the same in a scenario with [`duplex`](/arena/reference/duplex-config/):

```yaml
duplex: {timeout: 1m}
client:
  state: {page: /orders}
  tools:
    ask_questions: {answered_by: persona}
turns:
  - role: customer
    persona: busy-customer
    turns: 2
```

- **The persona speaks its lines and writes its answers.** An answer to a tool is entered on the card, as on a phone during a call. It is never spoken.
- **Recorded turns are scripted turns.** No persona is there to answer a tool.
- **Latency.** The time the persona takes to answer is its model's, not a person's. A latency check on that turn can include it.
- **Retries.** When the session drops and the scenario retries, the built-in client starts again from `client.state`. What the persona's answers cost in the first attempt still counts. An MCP client can't be reset, so once the run has used it, the run fails with the dropped session instead of retrying.

`voice-question-card` in `examples/client-tools/` is a complete scenario.

## Use a real app as the client

When the client needs behaviour of its own, such as a browser, a drawing surface or a desktop, run it as an MCP server. List the server under `clients` in the arena config:

```yaml
spec:
  clients:
    - name: shop
      source: docker
      source_args: {image: client-browser-shop}
```

An entry takes the same fields as [`mcp_servers`](/arena/how-to/agents/provision-mcp-sandbox/): a `command`, a `url`, or a `source` such as `docker`. A `command` or a `source` starts a new server for each run. A `url` is one server that every run shares, so its state is shared too.

Then use it in a scenario:

```yaml
client:
  use: shop
  state: {page: /basket, basket: ["teapot"]}
  tools:
    confirm_order: {answered_by: persona}
```

- **The agent sees only your tools.** Define each one with `mode: client`, as your app does. A call goes to the server's tool of the same name. The server's own list is never offered.
- **Images and audio** the server returns reach the agent.
- **State** goes through two tools the server can have. `get_client_state` takes no arguments and returns an object, which `client_state` assertions and the persona see. `set_client_state` takes `{"state": {...}}` and replaces those top-level keys. `client.state` and a turn's `client_state` need it, and the run fails without it.
- **Questions for the user.** When the server asks the user something while a tool runs (MCP elicitation), the self-play persona answers, or refuses. The tool's `timeout_ms` waits for the answer. In a scripted turn the question is declined and the run fails. A mock persona refuses with the word `DECLINE`.
- **Results sent as text.** Many servers send JSON as text. It is read as JSON when that is what your tool's `output_schema` asks for.
- **Errors.** A tool error goes to the agent as a failed call. If the server stops, the run fails; it is not restarted, because its state would be lost. If it can't start, the run is inconclusive. If it has no tools, the run fails.
- **`returns` and `sets`** are for the built-in client, and can't be used with `use`.

`examples/client-browser/` is a complete example: an agent buys a mug in a fake shop app that it sees only as screenshots.

## Script the persona's answers

With a mock persona, a tool's answers have their own entry, `<scenario>/<tool>`, numbered from the persona's first answer to that tool:

```yaml
scenarios:
  question-card:
    turns:
      2: "Can you book my sofa delivery?"
  question-card/ask_questions:
    turns:
      1: '{"address": "12 Mill Lane, Leeds", "time": "the morning"}'
```

## Verify

Open the run's JSON file in the output directory. `Client.events` lists each client tool call and state change, with `answered_by` set to `client`, `persona`, `mock` or `turn`. `Client.state` is what the client held at the end.
