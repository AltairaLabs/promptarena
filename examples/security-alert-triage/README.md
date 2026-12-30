# Security Alert Triage

Triage a repository's dependency alerts with one agent per alert. A tool returns
the list, a `foreach` step runs an agent for each entry, and a final step writes
one report. The example shows how to build and test a pack whose input decides
how many times a step runs.

A dependency alert says a package has a vulnerable function. It does not say
whether your code can reach it. Finding out takes an agent, because each search
depends on what the last one found.

## The composition

```
alerts       tool      list_alerts(repo) returns the open alerts
investigate  foreach   one agent per alert, with search_code and read_file
report       prompt    what to fix now, what to dismiss and why
```

The `foreach` step in `config.arena.yaml`:

```yaml
- id: investigate
  kind: foreach
  items: "${alerts.output.alerts}"   # the tool's list
  as: alert
  key: "${alert.id}"                 # names each run: investigate[ALERT-1]
  max_items: 20                      # a longer list fails the step
  step:
    kind: agent
    prompt_task: investigate_alert
    input: "${alert}"
    tools: [search_code, read_file]
    output_schema: schemas/verdict.json
  reduce:
    strategy: append                 # verdicts in the order of the list
    into: verdicts
```

- `key` gives every run a name. Tests and mock replies use it to pick out one
  alert.
- `output_schema` makes each agent's reply a JSON object. Without it, the reply
  is a string.
- The report step reads `${investigate.output.verdicts}`. The verdicts are in
  list order, whichever agent finishes first.

## Run it

With the mock provider, which needs no API key:

```bash
cd examples/security-alert-triage
promptarena run --ci --provider mock --formats json,markdown
```

With a real model:

```bash
export ANTHROPIC_API_KEY=...
promptarena run --ci --provider claude --formats json,markdown
```

Both run the same scenarios and assertions.

## Scenarios

`vulnerable-repo` has five alerts:

| Alert | What the agent has to find | Verdict |
|---|---|---|
| ALERT-1 | User input goes straight to the vulnerable function | `must_fix` |
| ALERT-2 | The call sits in a wrapper, and a route passes user input to the wrapper | `must_fix` |
| ALERT-3 | The package is installed but never used | `safe_to_dismiss` |
| ALERT-4 | The package is used, but not the vulnerable function | `safe_to_dismiss` |
| ALERT-5 | Only a test calls the vulnerable function | `safe_to_dismiss` |

`clean-repo` has no alerts. No agent runs, `investigate` returns an empty list,
and the report still runs.

The packages and the code are made up, so a model can't answer from memory.

## How it was built

### 1. Script the agents

`mock-responses.yaml` has an entry for each alert, under the name of its run. A
list holds one reply per model call, so an agent can search, read the result and
search again:

```yaml
steps:
  "investigate[ALERT-2]":
    - tool_calls:
        - name: search_code
          arguments: { name: render }
    - tool_calls:
        - name: search_code
          arguments: { name: buildMessage }
    # ...
    - '{"alert_id":"ALERT-2","decision":"must_fix", ...}'
```

This checks the wiring: the list reaches the `foreach`, each agent gets its own
alert, and the report gets every verdict. It says nothing about whether a model
investigates well.

### 2. Assert on the verdicts

The merged output of `investigate` holds every verdict, so one check per alert
covers them all:

```yaml
- type: composition_step_output
  params:
    step: investigate
    contains: '"alert_id":"ALERT-2","decision":"must_fix"'
```

To check a single run, use its name:

```yaml
- type: composition_step_output
  params:
    step: "investigate[ALERT-2]"
    contains: "src/routes/preview.js"
```

Match the whole field, not just `must_fix`. An agent that dismisses an alert can
still write "reopen this as must_fix if the code changes", and a check for the
bare word passes on the wrong verdict.

### 3. Run a real model

A real model asks questions the script never did, and it treats what the mocked
tools return as evidence. If `search_code` finds nothing for `require` in a
JavaScript repository, a careful agent concludes that the search is broken and
refuses to dismiss anything. So the mocked tools need to be consistent with each
other, and to say when they have no answer. `tools/search_code.tool.yaml` ends
with a reply that does.

### 4. Check that the tests can fail

In `tools/search_code.tool.yaml` and `tools/read_file.tool.yaml`, change
`req.body.layout` to a constant such as `DEFAULT_LAYOUT`, and update the comment
above the route to match. User input no longer reaches ALERT-2's function, so a
real model should dismiss the alert and the scenario should fail. The mock run
still passes, because its verdicts are scripted.

## Use your own tools

The three tools are mocks. To triage a real repository, set `mode: live` and give
each one an `http:` binding: `list_alerts` to your scanner's API, the other two to
your code host. Keep the tool names and the fields the composition reads, and the
rest of the pack stays the same.
