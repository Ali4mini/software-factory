# 08 — Decision log

Newest first. Each entry: what was decided, when, and why. Superseded entries
stay for history and are marked.

## D10 — Build our own stack (2026-11-22)
**Decision:** Build our own factory stack instead of adopting OpenHands (or
another platform) as the base.
**Why:** The requirements that matter to us — harness/model agnosticism, a
first-class plugin system with plugins in separate repos, per-project
factories, a retro agent, Hermes-profile enforcement — are exactly the parts
a platform would make us fight. Our own core is small (queue, sandbox,
state machine, event log, plugin host, adapters); the expensive parts
(agent loops, review engines) still come from adopted tools via plugins.
**Supersedes:** D8 (OpenHands as base).

## D9 — Per-project factories (2026-11-22)
**Decision:** Each project implements its own factory (own config, plugins,
dashboard) from the shared core. No single giant factory, no central control
dashboard. A read-only agency overview may be added later.
**Why:** Projects differ in stack, customers, and risk; isolation keeps one
project's experiments from breaking another's line.

## D8 — OpenHands as base (2026-11-22) — SUPERSEDED by D10
Was: use OpenHands as the factory engine, customise labels/models/gates, no
fork. Set aside the same night in favour of our own thin stack, mainly for
plugin-system and per-project control reasons.

## D7 — Slim default crew (2026-11-22)
**Decision:** Default crew = merged triage+planner, coding agent (test loop
built in), release agent, plus the retro agent off the hot path. Reviewer,
security, and research are optional plug-ins.
**Why:** Our projects are small and low-risk; the full eight-agent crew's
cost is latency, and our real pain is subtle coding bugs, which strong
verify commands address better than more reviewers.

## D6 — Tenant deployment (2026-11-22)
**Decision:** The factory runs as a capped, low-priority, preemptible tenant
filling idle capacity (CI servers' idle hours, the idle Iran server for the
pilot); never the owner of a box; not on the dev server.
**Why:** CI must stay on call 24/7 and the dev server is saturated; idle
capacity is the resource we actually have.

## D5 — Buy review plumbing (2026-11-20/22)
**Decision:** Adopt a review tool as a plugin (Alibaba open-code-review is
the leading candidate) instead of building review machinery. Start in
delegation mode (rides existing agent subscriptions); API mode only if
volume earns it.
**Why:** File selection, diff-aware comment placement, and the rule engine
are months of plumbing to rebuild for no advantage.

## D4 — GitHub issues are the inbox; humans merge (2026-11-21/22)
**Decision:** Label an issue → run starts → draft PR with evidence → human
merges → issue closes. No auto-merge anywhere, including the retro agent's
PRs.

## D3 — Model escalation policy (2026-11-22)
**Decision:** Cheap model first behind a strong verify command; max 2 failed
fix rounds, then frontier model, then human. Reviewer model never weaker
than the coder's.

## D2 — The mesh is a side tool, not a pillar (2026-11-22)
**Decision:** Hermes + the NATS mesh are NOT the factory's orchestration
core. The factory stands alone; the mesh is an optional delegation channel
for tasks needing a dedicated isolated environment.
**Why:** The factory must be understandable, testable, and operable without
the mesh, and must survive mesh outages unchanged.

## D1 — One verify contract for every project (2026-11-21/22)
**Decision:** build / test / lint inside a devcontainer is the only interface
between the factory and a project's stack.
**Why:** It is what lets one small core drive Android, web, and low-level
projects identically.
