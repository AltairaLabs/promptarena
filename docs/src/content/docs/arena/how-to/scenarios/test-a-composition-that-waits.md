---
title: Test a Composition That Waits
description: Deliver events, approve tool calls and let deadlines pass in a scenario, so a composition that waits for days is tested in seconds.
---

A composition can stop partway and wait: for an event (`await_event`), for a person to approve a tool call, or until a step's `timeout` runs out. Add `external` turns to a scenario to say what happens while it waits.

## Prerequisites

- An arena config whose workflow has a state with `orchestration: composition`.
- A scenario that runs it. See [Write Test Scenarios](/arena/how-to/scenarios/write-scenarios/).

The steps below use this composition. It waits up to three days for a release to be approved, then merges. Without an approval it tells the team.

```yaml
compositions:
  release:
    version: 1
    output: report
    steps:
      - id: review
        kind: prompt
        prompt_task: review_change
        input: "${input}"
      - id: approval
        kind: await_event
        event: release_approved
        payload_schema: schemas/approval.json
        depends_on: [review]
        modifiers:
          timeout: {seconds: 259200, on_timeout: escalate}
      - id: merge
        kind: tool
        tool: merge
        args: {approver: "${approval.output.approver}"}
        depends_on: [approval]
      - id: escalate
        kind: tool
        tool: notify
        args: {}
      - id: report
        kind: tool
        tool: report
        args: {}
        depends_on: [merge, escalate]
```

## Steps

1. Set `task_type: ""` in the scenario, which starts it at the workflow's entry state, and deliver the event. `after` moves the scenario's clock first, so this approval comes two days later:

   ```yaml
   turns:
     - role: user
       content: '{"change": "c1"}'
       assertions:
         - type: composition_waiting
           params: {step: approval, event: release_approved}
     - role: external
       after: 48h
       event:
         name: release_approved
         payload: {approver: sam}
       assertions:
         - type: composition_step_output
           params: {step: merge, contains: sam}
   ```

2. Let the deadline pass. A turn with only `after` means that time goes by and nothing else happens:

   ```yaml
   turns:
     - role: user
       content: '{"change": "c1"}'
     - role: external
       after: 73h
       assertions:
         - type: composition_step_error
           params: {step: approval, kind: timed_out}
         - type: composition_step_output
           params: {step: escalate, contains: notified}
   ```

3. Send an event that must be refused, such as one with a bad payload, and expect the refusal:

   ```yaml
     - role: external
       event:
         name: release_approved
         payload: {who: sam}
         expect: rejected
   ```

   The composition keeps waiting, so add another `external` turn or set `ends_waiting: true` on the scenario.

4. Hold a tool call until a person approves it. `approvals.tools` names the tools:

   ```yaml
   approvals: {tools: [merge]}
   turns:
     - role: user
       content: '{"change": "c1"}'
     - role: external
       event: {name: release_approved, payload: {approver: sam}}
       assertions:
         - type: composition_waiting
           params: {tool: merge}
     - role: external
       approve: {tool: merge}
   ```

   Approving runs the call against the same mock or live tool that the step would use. If the composition holds several calls of the tool, the turn answers all of them. Add `args` to answer only the calls that have those argument values.

5. Refuse the call instead. Refusing a `tool` step's call fails the composition, so say which failure you expect:

   ```yaml
     - role: external
       reject:
         tool: merge
         reason: freeze in place
         expect_failure: freeze in place
   ```

   The model of an `agent` step is told the reason and carries on, so leave `expect_failure` out there. The exception is the step's exit gate: refusing its call fails the composition too.

6. Run the scenario:

   ```bash
   promptarena run --scenario release-approved
   ```

## How it behaves

- A run that ends with its composition still waiting fails and says what it waits for. Set `ends_waiting: true` for a scenario that is meant to stop there.
- The clock starts at the scenario's `now` when it is set, and at the real time otherwise. `{{current_date}}` and the other clock variables follow it.
- After the composition has finished, another event is refused. One with an `id` that it has already had is accepted and changes nothing. A turn with only `after` fails, because nothing waits.
- `tools_called` and `tools_not_called` count the calls that the composition asked for, including held and refused ones. Use `composition_waiting` with `tool` to check that a call is held.
- `after` does not speed up work in progress. A tool call that hangs is cut off after the real length of its step's timeout.
- A `user` turn sent while the composition waits abandons the paused run and starts another.
- Placeholders from a dataset or `perturbations` are filled in inside event payloads and approval `args`.

## Limits

- An event arrives between turns, never while another step is running.
- Only a composition can hold a call. If a tool in `approvals.tools` is called in an ordinary turn, the run fails.
- Runs are kept in memory, so `promptarena run` refuses a composition with `durable: true`. `promptarena validate` and `packc` accept it, so you can still author and compile one for a runtime that keeps runs across a restart.
- `external` turns are for text scenarios. A `duplex` scenario cannot have them.

## Verify

Open the run's JSON file in the output directory. Each `external` turn is listed in `external_turns` on the conversation's last assistant message at that point, with its `outcome`: `accepted`, `rejected`, `approved`, `resumed` or `failed`.

## Related pages

- [Scenario format: external turns](/arena/reference/scenario-format/#external-turns)
- [Assertions: composition waits](/arena/reference/assertions/#composition-waits)
