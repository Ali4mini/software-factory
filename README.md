# Software Factory

Our own software factory stack — a small, reusable system that turns GitHub
issues into verified, reviewed pull requests through a crew of coding agents,
built for a two-person agency and designed to grow into bigger teams later.

This repository holds the **core, built-in plugins, and specs**. Each project
gets its *own* factory instance (its own Docker Compose stack, config, plugins,
state DB, and dashboard) stamped from this core — there is deliberately no
single giant factory for all projects.

## Why our own stack

We evaluated ready-made options (OpenHands, Warp Factories, the public
"software factory" setups at StrongDM / Stripe / Spotify). None of them fit a
small team that does Android, web, and low-level work across many small
projects. So we are building a thin Go core ourselves and adopting proven tools
as plugins instead of rebuilding their plumbing. Full reasoning in
[docs/08-decisions.md](docs/08-decisions.md) and
[docs/09-research-notes.md](docs/09-research-notes.md).

## Non-negotiables (short version)

- **Model-agnostic and harness-agnostic.** The factory never contains its own
  agent loop. Agent harnesses (Claude Code, Codex, OpenCode, Pi, …) plug in
  behind one runner interface; models are assigned per role in config and
  evaluated empirically over time.
- **Everything configurable by code.** Agents, order, models, gates, risk
  rules, plugins — declared in a per-project config in git, changed by pull
  request.
- **Plugins first.** First-party built-ins live in `plugins/` inside this repo
  and dogfood the public JSON-RPC plugin API; external agents and tools live in
  their own separate repos as sandboxed Docker containers, installed per
  project.
- **Self-improving.** A dedicated retro agent watches past runs, finds
  recurring failures, opens fix PRs against its own project repo (human-merged
  by default), and files issues on the core repo for shared bugs.
- **Risk-based auto-merge.** Non-risky PRs auto-merge after passing verify/CI
  checks and independent agentic review. Changes matching the project's risk
  policy in config (sensitive files, task/feature tags, factory config) always
  require human review and merge.
- **Per-project factories.** One shared Go core, many small Docker Compose
  instances. A read-only agency overview may aggregate them later; it never
  controls them.
- **The NATS/Hermes mesh is a side tool, not a pillar.** The factory stands on
  its own. The mesh is only an optional delegation channel for tasks that need
  a dedicated, isolated environment.

## Documents

| Doc | What it covers |
| --- | --- |
| [01 — Context & principles](docs/01-context-and-principles.md) | Who we are, why a factory, the principles every design choice must satisfy |
| [02 — Requirements](docs/02-requirements.md) | The requirements list, in the owner's words, with the reasoning behind each |
| [03 — Architecture](docs/03-architecture.md) | Go core, Docker Compose instantiation, deployment, Hermes profile integration |
| [04 — Agents & models](docs/04-agents-and-models.md) | The 4-step slim crew + plug-ins, handoffs, retro agent, model & benchmarking policy |
| [05 — Harness & rules](docs/05-harness-and-rules.md) | The two meanings of "harness", the verify contract, gates, risk policy, bounded loops |
| [06 — Plugin system](docs/06-plugin-system.md) | Hybrid plugin model, multi-capability manifests, hooks, MCP+CLI tools, sandboxing |
| [07 — Dashboard & control plane](docs/07-dashboard-control-plane.md) | What the control plane must do — and what it must never do |
| [08 — Decisions](docs/08-decisions.md) | Decision log with dates and reasons |
| [09 — Research notes](docs/09-research-notes.md) | What the public factories and tools actually are, with caveats |
| [10 — Roadmap](docs/10-roadmap.md) | Phased build plan, pilot first |
| [11 — Technical contracts](docs/11-technical-contracts.md) | Go layout, `factory.yaml`/`factory.lock`, SQLite schema, JSON-RPC `api: ^1`, HTTP API, Compose contract |

## Status

Specs aligned and locked down. Pilot planned on an existing web app, hosted on
an idle Iran server as a capped, low-priority tenant (see roadmap). Nothing
here is production yet.
