# 01 — Context & principles

## Who we are

A software agency run by two people (Alireza + partner). We actively do:

- Android development
- Web app development
- Low-level development (C/C++)

Several projects are already in production; more are coming. Most projects are
small, with a low attack surface, not cutting-edge, and with few chronically
failing parts. Our real quality problem is **subtle bugs produced by coding
agents**, not security incidents and not large-scale breakage.

## Why a factory at all

We already work with coding agents daily. The step we want is repeatability:
the same defined steps for every task, on every project, with checks that do
not depend on whoever is prompting that day. A "software factory" is that
assembly line: spec in, verified and agent-reviewed pull request out —
auto-merged when safe, held for human review when risky.

## Constraints that shape everything

1. **Two people must be able to run it.** No platform team, no corporate-scale
   machinery. Anything that needs constant babysitting is a design failure.
2. **End-to-end latency matters.** A pipeline of many agents, each waiting on
   the previous one, makes tasks take too long. The default crew is slim on
   purpose (see [04](04-agents-and-models.md)).
3. **Resources are fragmented.** We have a dev server (often saturated), CI
   servers (must stay on call 24/7 for CI duty, yet idle much of the time),
   local PCs, and an idle, well-resourced Iran server. The factory must fit
   into this reality instead of demanding a dedicated box (see
   [03 — Deployment](03-architecture.md#deployment)).
4. **CI capacity is already a pain point** across projects (GitHub Actions
   minute limits, dev-server contention). The factory must not make it worse.

## Principles

### P1. The factory stands on its own
The core — queue, sandbox runner, state machine, event log, plugin host —
works with no external agent network. The NATS/Hermes mesh is a **side tool**:
a delegation channel the harness may call when a task needs a dedicated,
isolated environment. If the mesh is down, the line keeps running. (Decision
D2, [08](08-decisions.md).)

### P2. Deterministic checks over prose rules
Following Lauren Tan's thesis (see [09](09-research-notes.md)): invest first
in the codebase and in checks a machine can run; prose rules in markdown are
the last layer, not the first. Every repeated correction should become a
deterministic check, not another paragraph in a rules file.

### P3. Buy plumbing, build the thin layer
Rebuilding proven tooling (code review engines, agent loops, sandbox runtimes)
is how a two-person team loses months. We adopt tools as plugins and keep our
own code to what is actually ours: the spec format, the verify contract, the
gates, the risk policy, the orchestration rules, the templates.

### P4. Risk-based auto-merge, human gate for risky changes
Non-risky PRs auto-merge automatically once deterministic verify/CI checks and
an independent agentic review pass. Changes classified as **risky** in the
project's `factory.yaml` (sensitive file globs, risky task/feature labels, diff
thresholds, and factory config/harness files by default) always require a human
to review and merge on GitHub. (Decision D11, [08](08-decisions.md).)

### P5. Everything is code
Configuration, agent definitions, plugin selections, gates, risk rules — all
declared in files in git, all changed by pull request. The dashboard never
mutates config directly (see [07](07-dashboard-control-plane.md)).

### P6. Small now, seams for later
We build for a two-person team, but the seams for a bigger team are designed
in from the start: actors (human / agent / plugin) on every event, plugin
points for sources like Linear and sinks like internal chat, per-project
isolation so teams can differ, and rich run artifacts to support empirical
per-agent model benchmarking later. We do **not** build those future features
now.

### P7. Per-project factories
Projects have different sales contexts, customers, stacks, and risk. Each
project implements its own factory from the shared core. There is no central
factory and no central control dashboard. A read-only agency overview is
allowed later — aggregation for viewing, never a control path.
