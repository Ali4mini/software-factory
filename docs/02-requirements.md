# 02 — Requirements

Stated by Alireza on 2026-11-22 and refined during spec review the same day.
Notes explain intent so future readers (and agents) do not have to guess.

## R1. Model-agnostic and harness-agnostic
The factory must not be tied to one model vendor or one agent harness.
Harnesses (Claude Code, Codex, OpenCode, Pi, …) are interchangeable adapters;
models are assigned freely per agent role in configuration. Rationale: models
improve and change price fast; the factory (our rules, gates, templates) is the
asset that should last.

## R2. Configurable by code
The agents, risk rules, gates, and every other piece of the factory are
configured by code — declarative config files in the project's repo, versioned,
changed by PR. No click-ops state that exists only in a dashboard.

## R3. A dedicated retro agent (self-improvement)
A dedicated agent runs on the factory, watches **past runs**, and finds issues
the different agents had — modeled on the `/retro` skill from Matt Pocock's
skills. It opens **PRs against its own project repo** (`factory.yaml`, rules,
verify scripts, templates) and files **issues against the core repo** when it
spots bugs in the shared core (preserving per-project credential isolation).
Guardrails (from [04](04-agents-and-models.md#the-retro-agent)): factory
config/harness files are risky by default so retro PRs always require human
review & merge, volume is capped, recurrence thresholds filter out one-offs,
and retro can run both on a configurable schedule and on demand.

## R4. Plugin system for agents and tools
We will keep adopting new tools (e.g. the open-code-review project). The
factory must accept **agents and tools as plugins** via a clean, versioned
plugin API: first-party built-in plugins live in `plugins/` inside the core
repo (dogfooding the same JSON-RPC stdio API as Go binaries), while external
plugins live in **their own separate repos** as sandboxed Docker containers
installed by configuration. Multi-capability plugins (e.g. a single integration
providing both `source` and `sink`) are supported. See the full spec in
[06](06-plugin-system.md).

## R5. Dashboard and control plane
Each factory has a dashboard and control plane giving deep visibility and
runtime control over runs, agents, gates, plugins, and the retro queue,
**without infra-level code**: operators steer the factory, they do not write
infrastructure in it. Config is viewed read-only in Phase 4 (edited via git
PRs; optional UI config-PR generation may be added later). Spec in
[07](07-dashboard-control-plane.md).

## R6. Base for bigger teams (as future plugins)
Today the team is two people, but the base must be ready for bigger teams.
Examples named: **Linear support**, an **internal chat** — all to be added
later **as plugins**, not built into the core now.

## R7. Hermes profiles route through the factory
There is a dedicated Hermes AI assistant profile per project (running on local
PCs or a separate Hermes host). Those profiles must **sync with the factory**:
a session opened from a Hermes profile submits work remotely to that project's
factory via CLI/API (`factory submit`, which creates a backing labeled GitHub
issue) and tracks status back — it does **not** edit code itself. Enforcement
is mechanical (read-only GitHub credentials, branch protection, read-only local
checkout), never prompt-based. Mechanisms in
[03](03-architecture.md#hermes-profile-integration).

## R8. One factory per project
Each project implements its own factory (its own Docker Compose stack, config,
plugins, SQLite state store, and dashboard). **Not** one giant factory handling
all projects in one place with one dashboard. A read-only agency overview
dashboard may be added later.

## R9. Slim default crew (with agentic review)
Eight specialised agents is too many for our projects and too slow. Default
hot-path crew is **four steps**: a merged triage+planner, a coding agent
(verify loop built in), an independent reviewer agent, and a release agent —
plus the retro agent off the hot path. Security and research agents exist as
optional plug-ins per project. (See [04](04-agents-and-models.md).)

## R10. Security stays automatic; verify + review catch subtle bugs
Heavy security agents are low priority for most of our projects (small, low
attack surface); security *checks* stay as fast automatic gates in the verify
pipeline. Independent agentic review stays on by default because it gates
auto-merge alongside deterministic verify checks to catch subtle coding bugs.

## R11. Wired to GitHub issues and PRs, with risk-based auto-merge
GitHub issues are the canonical inbox (`1 issue = 1 run = 1 PR`). Labelling an
issue (or calling `factory submit` from Hermes, which creates a labeled issue)
starts a run; the factory opens a linked PR and posts evidence as comments.
Non-risky PRs **auto-merge** once verify/CI checks and agentic review pass.
Changes matching `factory.yaml` risk rules (sensitive files, task/feature tags,
factory config/harness files) wait for human review and merge on GitHub.
Merging closes the issue.

## R12. Unified verify contract per project
Every project exposes standard named verify hooks (`build`, `test`, `lint`) in
`factory.yaml` runnable inside its devcontainer, with `build` optional/no-op
for non-compiled stacks and support for custom project-specific checks (e.g.
typecheck, sanitizers, e2e). That lets one core drive Android, web, and
low-level C/C++ projects identically. (See [05](05-harness-and-rules.md).)

## R13. Tenant deployment with clean preemption
The factory runs as a capped, low-priority, preemptible tenant that fills idle
capacity and always yields to CI and interactive work — it is not the owner of
any box. Under CI/host load, it stops admitting runs and cleanly stops active
sandboxes, requeuing runs from their last completed step checkpoint to free
both CPU and RAM immediately. Pilot runs on the idle Iran server (normal
SSH/VPN access, transparent host-level outbound routing) or a local PC for
smoke tests. (See [03](03-architecture.md#deployment).)

## R14. Empirical per-agent model benchmarking (planned)
Rather than enforcing rigid static model-hierarchy rules (like `reviewer ≥
coder`), the event log and stored run artifacts must preserve enough structured
signal (specs, diffs, verify outcomes, review findings, merge/revert results)
to support future **per-agent model benchmarking** — evaluating models per role
on real past runs and PRs with role-specific benchmarks.
