# 10 — Roadmap

Pilot-first, each phase usable on its own. No phase depends on a big-bang
launch.

## Phase 0 — Go core skeleton
- Single static Go binary packaged as a per-project Docker Compose stack
  (mounted SQLite WAL event/state DB + Docker socket for sibling devcontainers).
- Queue, step-checkpointed run state machine (`spec → build → verify → review →
  release/merge`, including `waiting-human` pause/resume and child-issue
  splitting), and `risk_policy` evaluation.
- First harness adapter (Claude Code or Codex CLI on existing OAuth
  subscriptions with `--model` tier escalation) and pragmatic sandbox boundary
  (Git/GitHub/project secrets strictly outside the devcontainer).
- Built-in dogfooded Go plugins in `plugins/` (GitHub source/sink using
  outbound ETag polling + repo-scoped bot PAT, default planner/coder/reviewer/
  release).
- Flexible verify contract wired (`build`, `test`, `lint` + custom checks).
- **Exit test:** label an issue on a throwaway repo → non-risky change passes
  verify + review and auto-merges; risky change opens PR and waits for human
  merge.

## Phase 1 — Pilot on one real web app
- Host: the idle Iran server (normal SSH/VPN access, transparent host-level
  outbound routing) or a local PC for initial smoke tests; container caps +
  CI-activity kill-and-requeue preemption active from day one.
- Stamp one existing production **web app** (with working `build`/`test`/`lint`)
  with the 4-step slim crew and project `risk_policy`.
- Remote Hermes profile for that project switched to front-door mode
  (`factory submit` over VPN creating backing GitHub issues; read-only GitHub
  creds + branch protection + read-only local checkout).
- **Exit test:** two weeks of real issues flowing through; auto-merge rate,
  human-review rate, revert rate, and step latency measured from the SQLite
  event log.

## Phase 2 — Plugin system hardening
- Plugin API v1 frozen (strict `api: ^1`, multi-capability manifests,
  `factory.lock` pinning, `factory plugin test` CLI).
- External Docker-container plugin runner (host-enforced `network`, `secrets`,
  `filesystem` permissions) + dual `tool` exposure (MCP native +
  `factory-tool` sandbox CLI bridge).
- First external container plugins: `open-code-review` (delegation mode) and a
  notification sink.
- **Exit test:** an external plugin in its own repo, installed by config PR,
  running as a scoped container in production runs — core untouched.

## Phase 3 — Retro agent
- Configurable schedule (nightly scan, weekly PR batch) + manual
  `factory retro run` trigger.
- Opens PRs strictly against its own project repo (marked risky by default →
  human merge only, weekly PR cap) and files issues on the core repo for shared
  core bugs.
- **Exit test:** first retro PR that fixes a real recurring project failure is
  reviewed and merged by a human.

## Phase 4 — Control plane dashboard
- Separate web frontend in each project's Compose stack, reachable only over
  private VPN with per-user actor auth (`Alireza` vs. partner).
- Live/historical runs, step timeline, verify/review outputs, risk status,
  read-only active config, plugin health, retro queue, usage stats, queue/run
  controls, manual retro trigger, and runtime-safe knobs.
- **Exit test:** a full week of operating the pilot factory from the dashboard
  without touching the host.

## Phase 5 — Stamp more projects & API model expansion
- Onboard second and third projects across stacks (additional web apps,
  Android with baked SDK/Gradle cache, low-level C/C++ with sanitizers/fuzz
  verify checks).
- Add API-backed harness adapters (OpenCode / Pi / direct cheap-first models)
  and tighten sandbox LLM egress through a factory-side HTTP proxy.
- Core changes driven only by real friction, logged as decisions.

## Later (only when the need is real)
- **Per-agent model benchmarking suite:** evaluate candidate models per role
  (planner, coder, reviewer, retro) against historical runs and PRs from the
  event log with role-specific benchmarks.
- Optional UI "propose config change as PR" convenience flow in the dashboard.
- Read-only agency overview aggregator over private VPN.
- Multi-capability `linear` and `internal-chat` plugins (bigger-team readiness).
- Optional `hermes-delegation` plugin for isolated/long runs on the NATS mesh.
