# 07 — Dashboard & control plane (spec)

One dashboard **per project factory** (R8), built as a separate web frontend
served alongside the Go core inside the project's Docker Compose stack. It is
an operator's console for the factory — deep visibility and runtime control
with no infra-level code and no direct mutation of git config files.

## Access & operator identity

- **Private network only:** Reached over a private VPN (WireGuard / Tailscale /
  Headscale) — never exposed to the public internet.
- **Per-user attribution:** Uses lightweight GitHub OAuth or per-user
  tokens/sessions so every mutating action logs **who** performed it (`Alireza`
  vs. partner) in the SQLite event log from day one.

## Must show

- **Runs:** live list and history — task, backing GitHub issue, current step,
  agent and model on the step, elapsed time, loop count, risk classification
  (auto-merge vs. human-review), and token/usage stats (plus estimated API
  spend once API-backed models are active).
- **Run detail:** the spec, step-by-step event timeline, verify output, review
  findings, risk-policy evaluation, and a direct link to the GitHub PR.
- **Crew & active config (read-only):** which agents/roles are enabled, their
  harnesses/models, risk rules, and recent success/failure/auto-merge rates.
- **Plugins:** installed built-in and external plugins with pinned versions,
  capabilities, declared permissions, and health.
- **Retro:** the retro agent's findings, open project-repo PRs, filed core-repo
  issues, recurring patterns being watched, and weekly PR-cap status.
- **Queue & capacity:** pending runs, active sandbox usage, tenant caps
  (CPU/memory limits), and host/CI preemption status.

## Must let the operator do

- Pause / resume the queue; pause / cancel a single run.
- Answer or approve dashboard human gates (such as planner `waiting-human`
  clarifications); risky PRs link straight to GitHub for diff review & merge.
- Re-run a failed or preempted run (optionally starting at an escalated model
  tier), or trigger a **Clean Re-run** on any terminal run (`failed`, `cancelled`,
  `merged`, `superseded`) to start a fresh run/branch linked via `parent_run_id`.
- **Ask AI (`ChatDrawer`):** Query the factory's SQLite state, events, and logs
  through a read-only AI assistant drawer (streaming SSE, Markdown output with
  clickable `#/runs/<id>` links), with `enabled`, `harness`, `model`, and
  `reasoning_effort` configurable in **Crew & Config → AI Assistant**.
- Trigger a retro run on demand (`factory retro run`).
- Change *runtime* knobs that are explicitly runtime-safe (e.g. concurrency,
  retro PR cap within bounds) — applied immediately and logged as events with
  operator identity.

## Config changes (git first)

In Phase 4, the dashboard displays `factory.yaml` and `factory.lock` **read-only**
— config changes are made in git via normal PRs (P5). A convenience UI flow to
"propose config changes as a GitHub PR" may be added later, but is explicitly
not required for Phase 4.

## Must never do

- No infra-level controls: no shell, no container/host management, no editing
  of deployment code. Operators steer the factory; infrastructure is code
  elsewhere.
- No direct mutation of git-tracked config files.
- No cross-project control. Other factories appear only in the future
  read-only agency overview, never here.

## Data source

Everything the dashboard shows comes from the factory's **SQLite event log**
and state store via the Go core's HTTP API. The dashboard is a pure client; if
it is down, the factory keeps running and the CLI/API still work.

## Agency overview (future, read-only)

A separate, optional aggregator: polls each factory's API over the private VPN,
shows cross-project run/failure/auto-merge/usage summaries. Read-only by
construction — it holds no credentials that can mutate any factory.
