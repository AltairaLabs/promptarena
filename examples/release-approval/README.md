# Release Approval

Test a release process that spends most of its time waiting for people. Service
owners sign off, operations book a change window, a release manager decides, and
a person approves the deploy itself. In real life that takes days. Here every
path runs in seconds.

## The composition

```
assess     agent         reads each change and picks the metric to watch
services   tool          lists the services in the release
owners     foreach       waits for one sign-off per service, in any order
prepare    parallel
  staging    agent       deploys to staging and checks the metric
  window     await_event waits for operations to book a change window
decision   await_event   waits for the release manager, for three days at most
rollout    agent         deploys to production
outcome    branch        publish if it was deployed, otherwise stand_down
publish    tool          puts the release notes on the public status page
stand_down tool          tells the team why it was not released
escalate   tool          pages the duty manager when nobody decides in time
close      tool          closes the release, however it ended
```

`await_event` stops until an event arrives. Its payload becomes the step's
output, which later steps read:

```yaml
- id: decision
  kind: await_event
  event: release_signed_off
  payload_schema: schemas/decision.json
  depends_on: [owners, prepare]
  modifiers:
    timeout:
      seconds: 259200          # three days
      on_timeout: escalate     # runs only if nobody answers
```

A waiting step holds up only the steps that depend on it. The staging agent does
its work while the owners and operations are still to answer.

## Run it

With the mock provider, which needs no API key:

```bash
cd examples/release-approval
promptarena run --ci --provider mock --formats json,markdown
```

With a real model:

```bash
export ANTHROPIC_API_KEY=...
promptarena run --ci --provider claude --formats json,markdown
```

Both run the same scenarios and assertions.

## Scenarios

| Scenario | What happens |
|---|---|
| `release-approved` | Everyone answers, the owners in the opposite order to the list. Both held calls are approved. |
| `refused-events` | Events that come too early, have the wrong name, name no step or carry a bad payload are refused. A repeat counts once. |
| `production-refused` | A person refuses the agent's deploy. The agent reports why, and the release stands down. |
| `notes-refused` | A person refuses the `publish` step's call. The run fails with the reason. |
| `nobody-decides` | Three days pass, and the duty manager is paged. An answer after that is refused. |

## How the scenarios work

### Say what happens while the composition waits

A turn with `role: external` is something that happens outside the conversation.
`after` moves the scenario's clock, so nobody waits for real:

```yaml
- role: external
  after: 2h
  event:
    name: owner_signed_off
    step: "owners[payments]"
    payload: { owner: bob }
```

Both owners wait for the same event, so `step` says who this one is for. The name
in brackets comes from the `foreach` step's `key`.

### Let a deadline pass

A turn with only `after` means that time goes by and nothing else happens.
`nobody-decides` checks both sides of the deadline: at 71 hours the release still
waits, and at 73 hours it has timed out.

### Hold a tool call for a person

Which calls need a person is up to whoever runs the pack, so it is not part of
the composition. In a test, the scenario decides:

```yaml
approvals:
  tools: [deploy_production, publish_notes]
```

The two calls show what a refusal does:

- `deploy_production` is called by an agent. Its model is told the reason and
  carries on.
- `publish_notes` is called by a `tool` step. There is no model to tell, so the
  composition fails. `expect_failure` makes that the expected result.

### Send events that must be refused

`expect: rejected` turns a refusal into a pass, and an accepted event into a
failure. The composition keeps waiting, so `refused-events` ends with a valid
sign-off that has to get through.

## What a real model adds

The mock replies prove the wiring. Claude tests the prompts as well:

- The risky change is called "Tidy up payment client settings". Only its diff
  shows that a timeout drops from 30 seconds to 2.
- A model may ask for the same deploy again, after a refusal or even after a
  success. The second call is held too, so nothing is deployed, but the run no
  longer ends. The rollout prompt says to call `deploy_production` only once, and
  what to do instead.

## Check that the tests can fail

- Delete the last turn of `production-refused`. The run fails and says that it
  still waits for approval of `deploy_production`.
- In `nobody-decides`, change `after: 2h` to `after: 30m`. The deadline has not
  passed, so the scenario fails.

## Limits

- An event arrives between turns, never while a step is running.
- `promptarena run` keeps runs in memory, so it refuses a composition with
  `durable: true`, which has to survive a restart. `promptarena validate` and
  `packc` accept one. To run one, see PromptKit's
  [step executor example](https://github.com/AltairaLabs/PromptKit/tree/main/sdk/examples/step-executor).

## Use your own tools

All the tools are mocks. To run real ones, set `mode: live` and give each an
`http:` binding: the change list to your code host, the deploys to your delivery
system. Keep the names and the fields the composition reads, and the rest of the
pack stays the same.
