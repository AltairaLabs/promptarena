# Workflow + Skills Example

Demonstrates how to combine **workflow states** with **directory-based skill filtering** and the **three-level tool scoping** model.

## What This Shows

| Feature | How it's demonstrated |
|---------|----------------------|
| **Directory-based skills** | Skills organized under `skills/billing/`, `skills/orders/`, `skills/escalation/` |
| **Workflow skill filtering** | Billing state only sees `skills/billing/`, orders state only sees `skills/orders/` |
| **Three-level tool scoping** | Pack declares all tools → prompts select baseline → skills extend on activation |
| **Preloaded skills** | `brand-voice` is always available (no activation needed) |
| **Skill assertions** | Arena scenarios assert `skill_activated` and `skill_not_activated` |

## Directory Structure

```
workflow-skills/
├── config.arena.yaml               # Arena test configuration (declares skills)
├── mock-responses.yaml             # Deterministic mock responses
├── providers/
│   └── mock-provider.yaml
├── scenarios/
│   ├── billing-flow.scenario.yaml  # Billing path with PCI skill activation
│   └── orders-flow.scenario.yaml   # Orders path with troubleshooting skill
└── skills/
    ├── brand-voice/                # Top-level — always available
    │   └── SKILL.md
    ├── billing/                    # Scoped to billing workflow state
    │   ├── pci-compliance/
    │   │   └── SKILL.md
    │   └── refund-processing/
    │       └── SKILL.md
    ├── orders/                     # Scoped to orders workflow state
    │   └── order-troubleshooting/
    │       └── SKILL.md
    └── escalation/                 # Available in intake (all skills)
        └── escalation-policy/
            └── SKILL.md
```

## Workflow

```
intake ──RouteBilling──→ billing ──Resolve──→ closed
   │                                            ↑
   └────RouteOrders────→ orders ───Resolve──────┘
```

- **intake**: All skills available (no `skills` filter)
- **billing**: Only `skills/billing/*` skills (pci-compliance, refund-processing)
- **orders**: Only `skills/orders/*` skills (order-troubleshooting)
- **closed**: No skills (`skills: none`)

## Three-Level Tool Scoping

```
Ceiling (declared tools):  refund, search_orders, escalate_ticket
                              │
Prompt baseline:           skill__activate, skill__deactivate,
                           skill__read_resource, workflow__transition
                              │
Skill extension:           + refund, search_orders, …  ← each reachable only
                                       once a skill naming it in
                                       allowed-tools is active
```

Two rules, and the example is built so that both are visible:

1. **A skill can only grant a tool the config declares.** Each skill's
   `allowed-tools` names a tool declared under `tools:`: `refund`,
   `search_orders` or `escalate_ticket`. A skill that names an undeclared tool,
   or uses a pattern, fails `promptarena validate` and `packc compile`; MCP
   tools (`mcp__<server>__<tool>`) are the exception, because they can't be
   checked until the server connects.
2. **The grant has to matter.** The granted tools are deliberately left out of
   the prompt baselines, so the only route to `refund` is activating
   `refund-processing` or `pci-compliance`. A baseline that already contained `refund` would make the
   grant a no-op and the example would prove nothing.

Verified against a live model: with the grants in place the model activates a
skill and then calls `refund`; with `refund` removed from both skills'
`allowed-tools` and nothing else changed, it activates the same skills and never
calls `refund`, because it was never offered.

A mock provider emits whatever tool calls its response file names, regardless
of the tools array it was handed, so `tools_called` cannot show gating against
it. The scenarios check the tools array itself with `tools_offered`:

- `billing-flow` asserts that `refund` is not offered before any skill is
  active, and is offered from the turn that activates `pci-compliance`. It
  stops being offered once the conversation reaches `closed`, where
  `skills: none` leaves no skill active.
- `orders-flow` asserts that `search_orders` is offered once
  `order-troubleshooting`, which grants it, is active.

Remove `refund` from `pci-compliance`'s `allowed-tools`, or add it to a prompt
baseline, and `billing-flow` fails.

## Running

```bash
cd examples/workflow-skills
promptarena run --ci --format markdown
```
