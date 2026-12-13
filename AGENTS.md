# AGENTS.md — rules for AI coding assistants

PromptArena is a single Go module (`github.com/AltairaLabs/promptarena`) with two tools:
`arena/` (testing/eval CLI + engine) and `packc/` (pack compiler). It builds on the
published [PromptKit](https://github.com/AltairaLabs/PromptKit) `runtime` + `pkg` libraries.

## Before you commit
1. `go build ./...` and `go test ./... -count=1` must pass.
2. `golangci-lint run ./...` — **do not churn the inherited lint baseline.** This repo was
   extracted from PromptKit and carries pre-existing findings; CI lints **new** code only
   (`only-new-issues`). Hold your changes to standard; don't mass-fix or mass-suppress the
   baseline.
3. Tests assert behaviour, not just that a call returned no error. A test whose only
   assertions are `NoError`/`Nil`/`NotNil` fails the pre-commit hook and CI's Weak Assertion
   Guard (`make check-weak-assertions`). Assert the values, state, output or error text the
   test's name claims, so the test fails when the code is wrong.
4. Conventional commits (`feat:`, `fix:`, `chore:`, `ci:`, `docs:`, `refactor:`).
5. Sign off every commit (DCO): `git commit -s`.

## Dependencies
- The committed `go.mod` pins **published** PromptKit `runtime`/`pkg`. To work against an
  unreleased PromptKit, use a local `go.work` overlay (never commit it):
  `go work use . ../PromptKit/runtime ../PromptKit/pkg`.
- CGO: voice/portaudio needs ALSA dev headers on Linux (`libasound2-dev`).

## Schemas
`schemas/v1alpha1/` is a **vendored snapshot** for local validation
(`PROMPTKIT_SCHEMA_SOURCE=local`). Canonical schemas are generated in PromptKit and served
from `promptkit.altairalabs.ai/schemas/`; refresh the snapshot, don't hand-edit it.

## Example READMEs are published documentation
Every `examples/<name>/README.md` is copied verbatim into the public docs site as
`arena/examples/<name>` by `scripts/prepare-examples-docs.sh` at docs build time, and
linked from the examples index. There is no review step between writing one and it
being published. Write them for someone outside the project:

- **No internal tracking.** Issue numbers, "Day N of the roadmap", milestone names.
  If a limitation is worth documenting, describe the limitation.
- **No links a reader can't follow.** `docs/local-backlog/` is local-only; citing a
  proposal by section number tells an outside reader nothing.
- **No working notes.** "Spike", "v1/v2", "deferred to", single-trial findings written
  as if settled. If the example is worth shipping, describe what it does.
- **No competitor comparisons.** Say what this does and when it fits. Naming another
  tool to say it's worse ages badly and invites argument; naming one as a vocabulary
  reference ("if you know X's terminology") is fine.
- **Run the commands.** Every flag in a README is a claim about the CLI. Check them
  (`promptarena run --help`); flags get renamed and READMEs don't notice.
- **No issue links, open or closed.** Docs are not a tracker view. An issue cited as
  a pending limitation becomes a lie the moment it closes, and nothing in the docs
  build notices — four voice caveats pointed at issues that had been closed for two
  months, telling readers a shipped feature was missing. Describe the limitation
  itself; a reader needs to know what does not work, not who is working on it.

The same applies to anything under `docs/src/content/docs/`.
`docs/STYLE.md` governs those pages; the `docs-review` plugin's skill
(`/docs-review:docs-review`, enabled in `.claude/settings.json`, with
PromptArena's notes in `docs/REVIEW.md`) applies it, and `make docs-voice` runs
the mechanical subset (the plugin's `docs-kit` tool, via `uvx`).

**The other half of this rule lives on the issue.** If closing an issue would make a
statement in the docs untrue — a documented limitation, a "not supported yet", a
described behaviour — then updating those docs belongs in that issue's acceptance
criteria. That is what keeps them accurate: the docs change ships with the fix,
rather than waiting for someone to notice the drift later.

## Packs are input, not configuration
Everything Arena runs must be configurable from Go, through PromptKit and `arenaconfig.Config`,
with no pack file involved. A PromptPack is one convenient way to write that configuration down,
nothing more. So:

- **Only loaders read packs.** The `pack_file` loader (`arena/arenaconfig/pack_file.go`) copies
  what a run uses (evals, compositions, pack id, prompt provider keys) into the config's own
  fields. The engine, the turn executors and every command read those fields, never
  `Config.LoadedPack`, a `prompt.Pack` or a function that takes one.
- **Never build a pack to get at a behaviour.** If engine code needs something a pack carries,
  add a config field a Go caller can set and have the loader fill it. Assembling a stand-in
  pack from a kit's config to reuse a pack-shaped check is the mistake this rule exists for:
  it made a kit fail on a provider it wired, because the stand-in had no `requires` block.
- **Check what the run has, not what a pack declares.** A pack's declarations are checked
  against the pack, at load. At run time, check the thing itself: the providers the config
  binds, the tools the registry holds.

`TestOnlyThePackLoaderReadsPacks` (`arena/arenaconfig/pack_loader_guard_test.go`) enforces the
first point. If it fails, move the value onto the config; don't add your file to its allowlist.

## Don't
- Don't re-introduce a dependency on `PromptKit/tools/*` — those paths were the source of
  this repo and no longer exist upstream.
- Don't reference monorepo paths (`examples/`, `docs/`, `schema-gen`) that live in PromptKit;
  some layout/drift tests are skipped pending an examples migration.
