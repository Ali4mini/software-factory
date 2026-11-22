# Software Factory

Our own software factory stack — a small, reusable system that turns GitHub
issues into reviewed pull requests through a crew of coding agents, built for a
two-person agency and designed to grow into bigger teams later.

This repository holds the **core and the specs**. Each project gets its *own*
factory instance (its own config, plugins, and dashboard) stamped from this
core — there is deliberately no single giant factory for all projects.

## Why our own stack

We evaluated ready-made options (OpenHands, Warp Factories, the public
"software factory" setups at StrongDM / Stripe / Spotify). None of them fit a
small team that does Android, web, and low-level work across many small
projects. So we are building a thin core ourselves and adopting proven tools as
plugins instead of rebuilding their plumbing. Full reasoning in
[docs/08-decisions.md](docs/08-decisions.md) and
[docs/09-research-notes.md](docs/09-research-notes.md).

## Non-negotiables (short version)

- **Model-agnostic and harness-agnostic.** The factory never contains its own
  agent loop. Agent harnesses (Claude Code, Codex, OpenCode, Pi, …) plug in
  behind one runner interface; models are assigned per role in config.
- **Everything configurable by code.** Agents, order, models, gates, plugins —
  declared in a per-project config in git, changed by pull request.
- **Plugins first.** Agents and tools are plugins, each in its own repo,
  installed per project. Even built-in features are plugins (dogfooding).
- **Self-improving.** A dedicated retro agent watches past runs, finds
  recurring failures, and opens fix PRs against the factory itself — through
  the same gates as everyone else.
- **Human merge gate.** The factory opens PRs; a human merges. No auto-merge.
- **Per-project factories.** One shared core, many small instances. A read-only
  agency overview may aggregate them later; it never controls them.
- **The NATS/Hermes mesh is a side tool, not a pillar.** The factory stands on
  its own. The mesh is only a delegation channel for tasks that need a
  dedicated, isolated environment.

## Documents

| Doc | What it covers |
| --- | --- |
| [01 — Context & principles](docs/01-context-and-principles.md) | Who we are, why a factory, the principles every design choice must satisfy |
| [02 — Requirements](docs/02-requirements.md) | The requirements list, in the owner's words, with the reasoning behind each |
| [03 — Architecture](docs/03-architecture.md) | Core components, per-project instantiation, deployment, Hermes profile integration |
| [04 — Agents & models](docs/04-agents-and-models.md) | The agent crew (slim default + plug-ins), handoffs, the retro agent, model policy |
| [05 — Harness & rules](docs/05-harness-and-rules.md) | The two meanings of "harness", the verify-command contract, gates, bounded loops |
| [06 — Plugin system](docs/06-plugin-system.md) | Plugin kinds, manifest, hooks, lifecycle, versioning, sandboxing |
| [07 — Dashboard & control plane](docs/07-dashboard-control-plane.md) | What the control plane must do — and what it must never do |
| [08 — Decisions](docs/08-decisions.md) | Decision log with dates and reasons |
| [09 — Research notes](docs/09-research-notes.md) | What the public factories and tools actually are, with caveats |
| [10 — Roadmap](docs/10-roadmap.md) | Phased build plan, pilot first |

## Status

Specs phase. Pilot planned on one project, hosted on an idle Iran server as a
capped, low-priority tenant (see roadmap). Nothing here is production yet.
