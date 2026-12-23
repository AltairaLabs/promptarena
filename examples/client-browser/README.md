# Client Browser Example

An agent works a shop's app on the customer's phone. It sees the app only as
screenshots, and clicks and types to buy a mug. The app is a small fake one,
run as an MCP server, and the tests check the app itself.

## What this demonstrates

- `clients` in the arena config: an MCP server that stands in for the
  customer's phone. Each run starts its own, so runs never share a basket.
- `client.use` in a scenario: the server answers the project's own
  `mode: client` tools (`screenshot`, `click`, `type_text`). The agent is never
  offered the server's tools.
- `answered_by: persona`: the simulated customer approves the order when the
  agent calls `confirm_order`.
- `client_state` in a turn: the customer changes the basket themselves between
  two questions.
- `client_state` assertions: the order counts only if the app says it was
  placed.

## Run it

You need Python 3. No API key is needed: the agent and the customer are mocks,
but the app is real and every click changes it.

```bash
promptarena run
```

| Scenario | What it checks |
|---|---|
| `checkout` | The order is placed, for the mug only, to the right address, and the customer approved it before the last click. |
| `what-is-in-my-basket` | The agent looks at the screen again after the customer changes the basket. |

To see a check fail, delete turn 8 of `checkout` in `mock-responses.yaml`, the
click on PLACE ORDER, and make turn 9 turn 8. The agent still says the order is
confirmed. The app says otherwise, and the run fails.

## Test a real model

Replace `providers/mock.provider.yaml` with a provider whose model can see
images, and `providers/mock-persona.provider.yaml` with any text model.

## Run the app in a container

`server/shop.py --http` serves the same app over HTTP. Build the image:

```bash
docker build -t client-browser-shop server
```

Then change the client in `config.arena.yaml`:

```yaml
clients:
  - name: shop
    source: docker
    source_args: {image: client-browser-shop}
```

PromptArena starts one container per run and removes it when the run ends.

## Files

- `server/shop.py`: the app. `Shop` holds its state and draws its screen;
  `TOOLS` lists what it can do.
- `tools/`: the tools as the agent sees them.
- `scenarios/`, `personas/`, `prompts/`: the tests, the customer and the agent.
