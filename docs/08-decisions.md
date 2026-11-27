# 08 — Decision log

Newest first. Each entry: what was decided, when, and why. Superseded or
amended entries stay for history and are marked.

## D19 — Ask AI assistant, clean re-runs & overview auto-discovery (2026-11-27)
**Decision:**
- **Ask AI (`chat`):** Enabled by default (`chat.enabled: true`). Runs
  `factory-plugin-chat` via `SandboxRunner` (with direct `exec` fallback when
  `Sandbox == nil`) using stateless one-shot CLI invocations (`codex exec`),
  injecting the latest 20 messages from SQLite (`chat_messages`) as
  conversation history rather than relying on native CLI session resume or
  cross-session long-term memory. Responses stream over SSE (`nginx.conf`
  buffering disabled) and render as Markdown with `#/runs/<id>` links.
- **Clean Re-run:** Terminal runs (`failed`, `cancelled`, `merged`,
  `superseded`) can be cleanly re-run via `POST /api/v1/runs/{id}/clean-rerun`.
  `007_allow_clean_rerun.sql` replaces the table-wide `UNIQUE` constraint on
  `runs(issue_number)` with partial unique index `idx_runs_active_issue` so
  historical runs remain preserved while preventing duplicate active runs.
- **Agency overview (`factory-overview`):** Exposed over Tailscale Serve, with
  optional host-side auto-discovery (`sync-targets.py`) that discovers
  `factory.role=dashboard` containers and extracts `read_only_token` from
  `factory.role=core` `FACTORY_OPERATORS_JSON` so newly spun-up factories
  appear without manual config or `401` errors.

## D18 — Sandbox boundary, remote Hermes profiles & VPN dashboard (2026-11-22)
**Decision:**
- **Pragmatic Phase 0 sandbox:** Git, GitHub credentials, and project secrets stay
  strictly outside the devcontainer (core clones workspace beforehand and
  pushes/opens/merges PRs afterward). Claude Code / Codex CLI run inside the
  devcontainer with a mounted read-only OAuth credential file (copied to tmpfs
  if needed), tightening to an LLM proxy later.
- **Remote Hermes profiles:** Hermes profiles run on a separate host (local PCs
  or a dedicated Hermes box), calling `factory submit` remotely over the
  private VPN. `factory submit` always creates a backing labeled GitHub issue
  (`1 issue = 1 run = 1 PR`). Mechanical enforcement uses read-only GitHub
  creds, branch protection, and read-only local checkouts.
- **Dashboard access:** Reached only over private VPN (WireGuard / Tailscale /
  Headscale) with lightweight GitHub OAuth or per-user tokens/sessions for
  human actor attribution. Config is read-only in Phase 4 (edited via git PRs;
  UI config-PR generation deferred).
- **Iran server:** Normal SSH/VPN access with transparent host-level outbound
  routing (no container proxy config needed; dropped earlier "ephemeral grant
  brokered by Hermes" note).

## D17 — Retro agent strict per-project PR scope (2026-11-22)
**Decision:** A project's retro agent may open PRs **only on its own project
repo** (`factory.yaml`, rules, verify scripts, templates) and files **issues**
on the shared core repo when it detects core bugs (where the core repo's own
factory can fix them). Factory config & harness files are classified as risky
by default so retro PRs always require human review & merge. Retro triggers via
both configurable schedule and manual `factory retro run`.
**Why:** Preserves strict per-project credential isolation (D9) and prevents
the factory from silently relaxing its own gates or risk rules.

## D16 — Hybrid plugin system, multi-capability & MCP+CLI tools (2026-11-22)
**Decision:**
- First-party built-in plugins live in `plugins/` inside the core repo as
  bundled Go binaries speaking JSON-RPC stdio; external plugins live in their
  own separate repos as Docker containers pinned in `factory.lock` (never
  running inside the project's devcontainer).
- Multi-capability plugins are allowed (`provides: [source, sink, ...]`) so
  one integration repo shares its client, secrets, and rate limiter.
- Strict `api: ^1` compatibility check at load time (dual-major N / N-1
  support deferred until v2 exists).
- `tool` plugins use dual exposure: **MCP** natively wired into harness
  configs + an auto-generated sandbox CLI bridge (`factory-tool <name>`).
**Why:** Avoids multi-repo churn for built-ins and multi-repo splits for
services like GitHub/Linear/Telegram, while keeping external plugins
language-agnostic and Docker-sandboxed.

## D15 — Go core, Docker Compose per project & checkpointed preemption (2026-11-22)
**Decision:** Build the factory core as a single static **Go** binary with a
separate web frontend, packaged as **one Docker Compose stack per project**
(core container + mounted SQLite WAL state/event volume + Docker socket for
spawning sibling devcontainers + container resource caps). Preemption combines
container caps with a host/CI-activity monitor that stops admitting new runs,
cleanly stops active sandboxes, and requeues runs from their last completed
step checkpoint.
**Why:** Tiny memory footprint for tenant caps, clean per-project portability,
and immediate CPU+RAM release when CI needs the machine without losing
completed steps.

## D14 — Flexible verify contract (2026-11-22)
**Decision:** Keep `build`, `test`, `lint` as standard named verify hooks in
`factory.yaml`, allowing `build` to be omitted/no-op for non-compiled stacks
and allowing projects to declare custom verify checks (e.g. `typecheck`,
`sanitizers`, `e2e`).
**Amends:** D1.

## D13 — Empirical model policy & Phase 0/1 OAuth escalation (2026-11-22)
**Decision:** Start Phase 0/1 with Claude Code / Codex CLI on existing OAuth
subscriptions, escalating across CLI `--model` tiers (e.g. Sonnet → Opus or
mini → full) within a configurable retry budget (default: max 2 failed
verify/review rounds per tier). Add API-backed cheap models later. Drop the
static `reviewer ≥ coder` constraint in favor of future **empirical per-agent
model benchmarking** on historical runs and PRs (role-specific benchmarks).
**Supersedes:** D3.

## D12 — Four-step slim default crew with Reviewer on (2026-11-22)
**Decision:** Default hot-path crew = `triage+planner` → `coder` → `reviewer` →
`release`, plus `retro` off the hot path. Security and research remain optional
plug-ins. Planner pauses in `waiting-human` via GitHub comments when ambiguous
and splits oversized work into linked child GitHub issues.
**Supersedes:** D7.
**Why:** Auto-merging non-risky PRs (D11) requires an independent agentic
review gate alongside deterministic verify checks.

## D11 — Risk-based auto-merge & outbound GitHub polling (2026-11-22)
**Decision:** GitHub issues remain the canonical inbox (`1 issue = 1 run = 1
PR`), driven by a dedicated GitHub bot identity (optional) and **outbound
GitHub API polling with conditional ETags** (webhooks optional later). Non-risky PRs **auto-merge** automatically
once verify/CI checks and independent agentic review pass. Only changes
matching `risk_policy` in `factory.yaml` (sensitive file globs, task/feature
labels, diff thresholds, factory config/harness files) require human review and
merge on GitHub.
**Supersedes:** D4.
**Why:** Eliminates human merge bottleneck on routine verified+reviewed tasks
while keeping human sign-off on high-risk areas.

## D10 — Build our own stack (2026-11-22)
**Decision:** Build our own factory stack instead of adopting OpenHands (or
another platform) as the base.
**Why:** The requirements that matter to us — harness/model agnosticism, a
first-class plugin system, per-project factories, a retro agent, Hermes-profile
enforcement — are exactly the parts a platform would make us fight. Our own
core is small (queue, sandbox, state machine, event log, plugin host,
adapters); the expensive parts (agent loops, review engines) still come from
adopted tools via plugins.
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

## D7 — Slim default crew (2026-11-22) — SUPERSEDED by D12
Was: 3-step default crew (triage+planner, coder, release) with reviewer off by
default. Superseded when risk-based auto-merge (D11) made independent agentic
review a default hot-path gate.

## D6 — Tenant deployment (2026-11-22)
**Decision:** The factory runs as a capped, low-priority, preemptible tenant
filling idle capacity (CI servers' idle hours, the idle Iran server for the
pilot); never the owner of a box; not on the dev server.
**Why:** CI must stay on call 24/7 and the dev server is saturated; idle
capacity is the resource we actually have. (Mechanics specified in D15.)

## D5 — Buy review plumbing (2026-11-20/22)
**Decision:** Adopt a review tool as a plugin (Alibaba open-code-review is
the leading candidate) instead of building review machinery. Start in
delegation mode (rides existing agent subscriptions); API mode only if
volume earns it.
**Why:** File selection, diff-aware comment placement, and the rule engine
are months of plumbing to rebuild for no advantage.

## D4 — GitHub issues are the inbox; humans merge (2026-11-21/22) — SUPERSEDED by D11
Was: Label an issue → run starts → draft PR with evidence → human merges every
PR (no auto-merge anywhere). Superseded by D11 (risk-based auto-merge after
verify checks + agentic review; human merge reserved for risky changes and
retro PRs).

## D3 — Model escalation policy (2026-11-22) — SUPERSEDED by D13
Was: Cheap API model first, max 2 failed fix rounds, then frontier, then human;
reviewer model never weaker than coder's. Superseded by D13 (Phase 0/1 starts
on OAuth CLI `--model` tier escalation; dropped static `reviewer ≥ coder` in
favor of empirical per-agent benchmarking).

## D2 — The mesh is a side tool, not a pillar (2026-11-22)
**Decision:** Hermes + the NATS mesh are NOT the factory's orchestration
core. The factory stands alone; the mesh is an optional delegation channel
for tasks needing a dedicated isolated environment.
**Why:** The factory must be understandable, testable, and operable without
the mesh, and must survive mesh outages unchanged.

## D1 — One verify contract for every project (2026-11-21/22) — AMENDED by D14
**Decision:** `build` / `test` / `lint` inside a devcontainer is the primary
interface between the factory and a project's stack. Amended by D14 to allow
optional/no-op `build` and custom per-project verify checks.
**Why:** It is what lets one small core drive Android, web, and low-level
projects identically.
