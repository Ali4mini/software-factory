# 02 — Requirements

Stated by Alireza on 2026-11-22, building on the discussions of 2026-11-21/22.
Wording is his; the notes explain intent so future readers (and agents) do not
have to guess.

## R1. Model-agnostic and harness-agnostic
The factory must not be tied to one model vendor or one agent harness.
Harnesses (Claude Code, Codex, OpenCode, Pi, …) are interchangeable adapters;
models are assigned per agent role in configuration. Rationale: models improve
and change price fast; the factory (our rules, gates, templates) is the asset
that should last.

## R2. Configurable by code
The agents and every other piece of the factory are configured by code —
declarative config files in the project's repo, versioned, changed by PR.
No click-ops state that exists only in a dashboard.

## R3. A dedicated retro agent (self-improvement)
A dedicated agent runs on the factory, watches **past runs**, and finds issues
the different agents had — modeled on the `/retro` skill from Matt Pocock's
skills. It also finds issues in the factory itself and **opens PRs to fix
them**. Guardrails (from [04](04-agents-and-models.md#the-retro-agent)): its
PRs pass the same gates as any other, a human merges, volume is capped, and
when it is unsure it files an issue instead of a PR.

## R4. Plugin system for agents and tools
We will keep adopting new tools (e.g. the open-code-review project). The
factory must accept **agents and tools as plugins**, with a very good plugin
system: plugins live in **their own separate repos** and are added to a
factory by configuration. See the full spec in [06](06-plugin-system.md).

## R5. Dashboard and control plane
Each factory has a dashboard and control plane — a really good one that gives
a lot of control over the factory (runs, agents, gates, plugins, retro queue),
**without infra-level code**: operators steer the factory, they do not write
infrastructure in it. Spec in [07](07-dashboard-control-plane.md).

## R6. Base for bigger teams (as future plugins)
Today the team is two people, but the base must be ready for bigger teams.
Examples named: **Linear support**, an **internal chat** — all to be added
later **as plugins**, not built into the core now.

## R7. Hermes profiles route through the factory
There is a dedicated Hermes profile per project. Those profiles must **sync
with the factory**: a session opened from a Hermes profile goes through the
exact factory steps defined for that project and does **not** do the work
itself. This must be **restricted at OS or repo level** — permissions, not
prompts. Mechanisms in [03](03-architecture.md#hermes-profile-integration).

## R8. One factory per project
Each project implements its own factory. **Not** one giant factory handling
all projects in one place with one dashboard. A read-only agency overview
dashboard may be added later.

## Earlier requirements (2026-11-21/22 discussions, still in force)

- **R9. Slim default crew.** Eight specialised agents is too many for our
  projects and too slow. Default: a merged triage+planner, a coding agent
  (test loop built in), and a release agent. Reviewer / security / research
  agents exist as optional plug-ins per project. (See [04](04-agents-and-models.md).)
- **R10. Reviewer and heavy security gates are low priority** for most of our
  projects (small, low attack surface). Security *checks* stay as fast
  automatic gates, not as a heavyweight agent. The setup must target subtle
  coding bugs: strong verify commands and tests are the main defence.
- **R11. Wired to GitHub issues and PRs, automatically.** Labelling an issue
  starts a run; the factory opens a linked draft PR, posts results as
  comments, and merging closes the issue. No auto-merge.
- **R12. One verify contract per project.** Every project, whatever its stack,
  answers to the same three commands — build, test, lint — inside a
  devcontainer, so the factory can drive Android, web, and low-level projects
  identically. (See [05](05-harness-and-rules.md).)
- **R13. Tenant deployment.** The factory runs as a capped, low-priority,
  preemptible tenant that fills idle capacity and always yields to CI and
  interactive work — it is not the owner of any box. Pilot may start on a
  local PC or the idle Iran server. (See [03](03-architecture.md#deployment).)
