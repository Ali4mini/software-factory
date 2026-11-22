# 07 — Dashboard & control plane (spec)

One dashboard **per project factory** (R8). It is an operator's console for
the factory — deep control over runs and configuration *intent*, with no
infra-level code and no direct mutation of config files.

## Must show

- **Runs:** live list and history — task, source issue, current step, agent
  and model on the step, elapsed time, loop count, cost so far.
- **Run detail:** the spec, step-by-step event timeline, verify output, gate
  results, review findings, the linked PR.
- **Crew:** which agents/roles are enabled, their models, their recent
  success/failure rates.
- **Plugins:** installed plugins with versions, their declared permissions,
  and health. (Installing/upgrading happens by config PR; the dashboard
  shows state and *proposes* the PR — see below.)
- **Retro:** the retro agent's findings, its open PRs and issues, patterns it
  is watching, PR-cap status.
- **Costs:** per run, per project, per model — tokens and estimated spend.
- **Queue & capacity:** pending runs, sandbox usage, tenant caps (CPU/memory
  limits the instance is running under).

## Must let the operator do

- Pause / resume the queue; pause / cancel a single run.
- Approve or reject at human gates that are configured as dashboard gates
  (the PR merge itself still happens on GitHub).
- Re-run a failed run (optionally with an escalated model tier).
- Change *runtime* knobs that are explicitly runtime-safe (e.g. concurrency,
  retro PR cap within bounds) — applied immediately and logged as events.
- **Propose config changes as PRs:** editing an agent's model or enabling a
  plugin in the UI generates a pull request against the project config. The
  human merges it like any other change. The dashboard never writes config
  directly (P5).

## Must never do

- No infra-level controls: no shell, no container/host management, no
  editing of deployment code. Operators steer the factory; infrastructure is
  code elsewhere.
- No direct config writes (see above).
- No merge button for factory PRs — merging is a GitHub action, on purpose.
- No cross-project control. Other factories appear only in the future
  read-only agency overview, never here.

## Data source

Everything the dashboard shows comes from the factory's **event log** and
state store via the factory API. The dashboard is a client; if it is down,
the factory keeps running and the CLI/API still work.

## Agency overview (future, read-only)

A separate, optional aggregator: polls each factory's API, shows cross-project
run/failure/cost summaries. Read-only by construction — it holds no
credentials that can mutate any factory.
