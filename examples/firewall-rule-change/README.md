# Firewall Rule Change

An agent writes firewall rules, and a script checks them before the agent may
finish. When the check fails, the agent reads what went wrong and changes the
rules. The example shows how to build and test an agent step with an exit gate.

## The composition

```
rules    agent    writes the rules, and is done when check_rules finds no problem
ticket   prompt   describes the change for the people who approve it
```

The gate is part of the `rules` step in `config.arena.yaml`:

```yaml
- id: rules
  kind: agent
  prompt_task: write_rules
  tools: [find_address]
  output_schema: schemas/ruleset.json
  termination:
    gate:
      tool: mcp__firewall__check_rules
      args:
        change: "${input.change}"
        rules: "${candidate.rules}"        # what the agent wants to end with
      pass:
        path: "${gate.output.failed}"
        op: equals
        value: 0
```

- The gate runs each time the agent would end. If it passes, the step ends. If
  not, the agent is sent the tool's output and goes on.
- The agent cannot call the check itself, because it is not in `tools`.
- The next step can rely on the rules having passed.

## The check is a real script

`firewall/check_rules.py` is a small MCP server. It replays traffic against the
rules: some has to get through, and some must not. It runs with the mock provider
too, so only the model's replies are scripted.

A gate reads fields of the tool's output, so the server returns its result as
`structuredContent`. Text alone would reach the composition as a string.

## Run it

You need Python 3.9 or later as `python3`. With the mock provider, which needs no
API key:

```bash
cd examples/firewall-rule-change
promptarena run --ci --provider mock --formats json,markdown
```

With a real model:

```bash
export ANTHROPIC_API_KEY=...
promptarena run --ci --provider claude --formats json,markdown
```

Both run the same scenarios and assertions, except that `shared-budget` runs only
with the mock provider.

## Scenarios

| Scenario | What happens |
|---|---|
| `fixed-after-check` | The office VPN's network contains the guest Wi-Fi, which nobody mentions. The check finds out, and the agent adds a rule. |
| `never-passes` | The request breaks a rule of the company, so no rules can pass. The agent stops at its round limit. |
| `check-approved` | A person approves the check before it runs. |
| `check-refused` | A person refuses it. Unchecked rules go no further, so the run fails. |
| `shared-budget` | Neither step costs more than the budget, but both together do. |

## How the scenarios work

### Expect the limit

A gate that never passes is held by the step's round limit. The scenario sets a
low one and expects the failure:

```yaml
limits:
  agent_step_max_rounds: 5
turns:
  - role: user
    content: '{"change": "NET-13", "request": "..."}'
    expect_failure: "10.8.200.15 to 10.20.0.5 port 5432 was"
conversation_assertions:
  - type: composition_step_error
    params: { step: rules, kind: budget_exhausted }
```

The error includes the check's last output, so the text shows that the rules
failed for the right reason.

### Share a budget

`tool_policy.max_cost_usd` is one budget for the whole composition. In
`shared-budget`, `rules` costs $0.0034 and `ticket` $0.0021 with the mock
provider, and the budget is $0.004. The first step finishes, and the second goes
past the budget.

### Hold the check for a person

`approvals.tools` holds the gate's call like any other. The agent waits, and goes
on from there once a person has answered.

## What a real model adds

The obvious rule allows the whole VPN network. Without the gate, Claude Haiku
hands over that rule and says it is done. With it, the model reads that a guest
got through and puts a `deny` rule first.

## Check that the tests can fail

- Remove `termination` from the `rules` step. `fixed-after-check` and
  `never-passes` fail, with the mock provider as well.
- In `firewall/check_rules.py`, return `"failed": 0`. `fixed-after-check` fails.

## Use your own check

Any tool can be a gate: a test runner, a linter, a dry run. Give it an output
with a field that says whether it passed, and compare that field in `pass`. It
may run many times, so it should change nothing that lasts.
