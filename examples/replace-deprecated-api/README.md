# Replace a Deprecated API

Two engineers replace a deprecated function in a small codebase. Nobody leads:
each finds work, does it, and puts what it turns up on a shared board. The
example shows how to build and test a team that organizes itself.

## Why a team

A search for the old function finds two files. Changing one of them, `cart.py`,
changes how `cart_total` is called, and that breaks two files the search did not
show. So nobody can list all the work at the start.

When you can list the work up front, a `foreach` step is simpler.

## The composition

One step, in `config.arena.yaml`:

```yaml
- id: change
  kind: team
  goal: "${input.request}"
  roles: [engineer]
  start: [engineer, engineer]
  organize: self
  output_schema: schemas/change.json
  gate:
    tool: mcp__codebase__check_change
    args:
      edits: "${candidate.edits}"
    pass:
      path: "${gate.output.failed}"
      op: equals
      value: 0
```

- With `organize: self`, every member can give out tasks, add members and propose
  the change. Without it, only the first member can.
- A member that has nothing to do is told of an open task.
- Whoever creates a task closes it, and never does it. So each engineer works on
  tasks that the other one found.
- The output is the edits, not changed files. The gate checks them.

`codebase/server.py` is a small MCP server that searches and reads the code in
`codebase/shop`, and checks a change to it. The check parses the code with the
edits applied. It fails when the old function is still used, or a call lacks an
argument. It never runs the code or writes a file.

## Run it

You need Python 3.9 or later as `python3`, and no API key:

```bash
cd examples/replace-deprecated-api
promptarena run --ci --formats json,markdown
```

The example has only a mock provider. The replies of the model are scripted in
`mock-responses.yaml`; the board, the tools and the check are real.

## Scenarios

| Scenario | What happens |
|---|---|
| `work-grows` | Changing `cart.py` turns up two more files. The engineers add a task for each. |
| `missed-caller` | The first change forgets a file. The check names it, and an engineer adds another one to do it. |
| `budget-spent` | The members share one budget. When it is spent, the team stops. |

## How the scenarios work

### Check that the work is done

The team's tasks are posts on its board, with a status:

```yaml
- type: composition_team_posts
  params: { step: change, type: task, status: done, min: 4 }
- type: composition_team_posts
  params: { step: change, type: task, status: open, max: 0 }
```

### Check that the team grew

```yaml
- type: composition_team_members
  params: { step: change, added_by: engineer-1 }
```

### Limit what the team spends

`tool_policy.max_cost_usd` covers all members together:

```yaml
tool_policy:
  max_cost_usd: 0.01
turns:
  - role: user
    content: '{ "request": "..." }'
    expect_failure: cost budget exceeded
```

## Check that the tests can fail

In `codebase/server.py`, return `"failed": 0` from `check_change`.
`missed-caller` fails.
