# 10 — Roadmap

Pilot-first, each phase usable on its own. No phase depends on a big-bang
launch.

## Phase 0 — Core skeleton
- Queue, sandbox runner (devcontainer per run), run state machine with the
  default step sequence, event log.
- One harness adapter (the one we use most) and the GitHub source as the
  first dogfood plugin.
- The verify contract wired: a run is green only when build/test/lint pass.
- **Exit test:** label an issue on a throwaway repo → draft PR appears.

## Phase 1 — Pilot on one real project
- Host: the idle Iran server (ephemeral access via Hermes grant) or a local
  PC for smoke tests; tenant caps on from day one.
- One production project stamped with the slim crew; Hermes profile for that
  project switched to front-door mode with OS/repo enforcement
  ([03](03-architecture.md#hermes-profile-integration)).
- **Exit test:** two weeks of real issues flowing through; merge/reject rate
  and latency measured from the event log.

## Phase 2 — Plugin system hardening
- Manifest + lifecycle hooks frozen as API v1; plugin test command;
  lockfile tooling.
- First external plugins: reviewer (open-code-review, delegation mode) as an
  agent plugin; one sink (notifications).
- **Exit test:** a plugin written in its own repo, installed by config PR,
  running in production runs — core untouched.

## Phase 3 — Retro agent
- Nightly scan of the event log; weekly improvement PRs (capped) and issues.
- **Exit test:** first retro PR that fixes a real recurring failure is merged
  by a human.

## Phase 4 — Control plane
- Dashboard per spec [07](07-dashboard-control-plane.md): runs, crew,
  plugins, retro queue, costs; propose-config-as-PR flow.
- **Exit test:** a full week of operating the pilot factory from the
  dashboard without touching the host.

## Phase 5 — Stamp more projects
- Second and third projects onboarded (each onboarding = devcontainer +
  verify commands + config + rules). Core changes driven only by real
  friction, logged as decisions.

## Later (only when the need is real)
- Read-only agency overview aggregator.
- Linear source plugin; internal chat sink plugin (bigger-team readiness).
- Mesh delegation plugin for isolated/long tasks.
