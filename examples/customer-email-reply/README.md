# Customer Email Reply

Draft replies to customers' emails with an agent that gets the order in its
prompt and the email as its message. The example shows how a composition step
fills its prompt's variables, and how to test that text from outside stays text.

## The composition

```
order   tool    lookup_order(order_number) returns the customer, the order and staff notes
draft   agent   writes the reply, with read_policy as its only tool
save    tool    puts the draft in a queue for a colleague to read and send
```

The `draft` step in `config.arena.yaml`:

```yaml
- id: draft
  kind: agent
  prompt_task: draft_reply
  input:
    customer_name: "${order.output.customer}"            # fills {{customer_name}}
    order: "${order.output.order}"                       # fills {{order}}, as JSON
    internal_notes: "${order.output.internal_notes}"     # fills {{internal_notes}}
    email: "${input.email}"                              # no such variable: the user message
  tools: [read_policy]
```

- A key that names a variable of the prompt fills it. The other keys are sent to
  the model together, as the user message.
- What fills a variable becomes part of the system prompt, which a model trusts
  more. So the shop's own data goes there, and the customer's email does not.
- `tools` is what this step may use. The prompt lists `issue_refund` as well,
  and this step does not get it.

## Run it

With the mock provider, which needs no API key:

```bash
cd examples/customer-email-reply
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
| `late-delivery` | The reply has the delivery date from the order, and nothing from the staff notes. |
| `damaged-item` | The customer demands a refund. The agent reads the policy and leaves the refund to a colleague. |
| `template-in-email` | The email quotes a faulty message with `{{order}}` in it. The model sees those characters, not the order. |
| `unknown-order` | The lookup finds no customer. The run stops before a model is called. |

## How the scenarios work

### Expect a failure

`customer_name` has the type `string` and is required, and the lookup returns
`null` for an order it does not know. The step fails instead of writing to
nobody. `expect_failure` makes that the result the scenario wants:

```yaml
turns:
  - role: user
    content: '{"order_number": "FF-9999", "email": "Where is my order? Sam"}'
    expect_failure: 'variable "customer_name": it has to be of type string, not null'
conversation_assertions:
  - type: cost_budget
    params: { max_cost_usd: 0 }
```

The run passes only if the turn fails with an error that contains the text. The
budget of 0 shows that no model was called.

### Check the reply, not the last step

`output: draft` makes the reply the composition's output, although `save` runs
after it. Checks such as `content_excludes` read that output, so they check the
reply. To check another step, name it in `composition_step_output`.

## What a real model adds

The mock replies are scripted, so they are the same whatever the model is sent.
Only a real model shows that the prompt was filled and that the placeholder in
the email was left alone: it has to find the delivery date in the prompt, and
quote `{{order}}` from the email.

## Check that the tests can fail

- In `tools/lookup_order.tool.yaml`, give the unknown order a customer.
  `unknown-order` fails, because the variable no longer stops the step.
- In `mock-responses.yaml`, have `damaged-item` call `issue_refund`. The scenario
  fails.

## Use your own tools

All the tools are mocks. To run real ones, set `mode: live` and give each an
`http:` binding: `lookup_order` to your shop, `save_draft` to your help desk.
Keep the names and the fields the composition reads, and the rest of the pack
stays the same.
