# Software Factory Master Implementation Plan

> **For agentic workers:** Execute the phase plans strictly in order using `superpowers:subagent-driven-development` (recommended) or `superpowers:executing-plans`. Each phase produces working, testable software and ends with an end-to-end exit test. Commit and push automatically after every completed task.

**Goal:** Build the complete Software Factory stack from the current specs-only repository through Phase 5+ (Go core, built-in plugins, tenant preemption, remote Hermes front door, external Docker plugins + MCP/CLI dual tools, retro agent, private-VPN control-plane dashboard, API harnesses + LLM proxy, and empirical per-agent model benchmarking).

**Shared Technical Contracts:** [docs/11-technical-contracts.md](../../11-technical-contracts.md)  
**Product & Architecture Specs:** [README.md](../../../README.md), [docs/01–10](../../10-roadmap.md)

---

## Phase Plans (Execute in Order)

| Phase | Plan File | Independently Testable Deliverable | Exit Test |
| --- | --- | --- | --- |
| **Phase 0** | [2026-11-22-phase0-core-and-builtins.md](2026-11-22-phase0-core-and-builtins.md) | Go core binary, SQLite WAL store, `risk_policy` evaluator, Docker sandbox runner, JSON-RPC `api: ^1` plugin host, Claude Code / Codex OAuth adapters, built-in Go plugins (`github`, `planner`, `coder`, `reviewer`, `release`), state machine, `factory serve` / `factory submit` CLI, Docker Compose template | Label issue on throwaway repo → non-risky auto-merges after verify + review; risky opens PR and holds for human merge |
| **Phase 1** | [2026-11-22-phase1-preemption-hermes-and-pilot.md](2026-11-22-phase1-preemption-hermes-and-pilot.md) | Host/CI preemption monitor + checkpointed kill-and-requeue, remote Hermes front-door CLI/auth (`factory submit`, `factory watch`, `factory doctor`), project stamping CLI (`factory stamp`), pilot web-app onboarding template | Pilot web app running on Iran server via Compose; CI activity preempts & resumes from checkpoint; Hermes profile submits remotely with mechanical read-only enforcement |
| **Phase 2** | [2026-11-22-phase2-external-plugins-and-mcp.md](2026-11-22-phase2-external-plugins-and-mcp.md) | External Docker-container plugin runner (network/secrets/fs enforcement), `factory.lock` pinning & `factory plugin install/test`, dual `tool` exposure (MCP proxy + `factory-tool` sandbox CLI bridge), reference external plugins (`open-code-review`, notification sink) | Separate-repo external plugin pinned by config PR running in its own scoped Docker container during production runs |
| **Phase 3** | [2026-11-22-phase3-retro-agent.md](2026-11-22-phase3-retro-agent.md) | Built-in `plugins/retro`, event-log failure clusterer, project-repo PR + core-repo issue router, weekly PR cap + recurrence threshold, cron scheduler + manual `factory retro run` | First retro PR fixing a real recurring project issue opened as risky (human-merged); core bug filed as issue on core repo |
| **Phase 4** | [2026-11-22-phase4-dashboard-control-plane.md](2026-11-22-phase4-dashboard-control-plane.md) | Full `/api/v1` + SSE control plane, VPN per-user operator auth (`Alireza` vs partner), runtime knobs store, separate React/Vite/TS web dashboard in per-project Compose stack | Full week operating the pilot factory from the VPN dashboard (runs, step timelines, human gates, runtime knobs, retro queue) without SSHing to host |
| **Phase 5+** | [2026-11-22-phase5-api-harnesses-proxy-and-benchmarking.md](2026-11-22-phase5-api-harnesses-proxy-and-benchmarking.md) | API-backed harness adapters (OpenCode, Pi, direct API), factory-side HTTP LLM secret/egress proxy, Android & C/C++ stamp templates, empirical per-agent model benchmarking (`factory bench`), and read-only agency overview + future plugin scaffolds (`linear`, `internal-chat`, `hermes-delegation`) | Multi-stack projects stamped; API cheap→frontier runs through LLM proxy with zero secrets in sandbox; `factory bench` scores candidate models per role against historical runs |

---

## Cross-Phase Invariants

1. **Zero CGO Go core (`CGO_ENABLED=0`)** — single static binary + bundled built-in plugins inside each project's Docker Compose stack.
2. **GitHub issues are the canonical inbox (`1 issue = 1 run = 1 PR`)** — both GitHub ETag polling and remote Hermes `factory submit` flow through a backing labeled GitHub issue.
3. **Git/GitHub/project secrets never enter the devcontainer** — core clones/pushes/merges outside the sandbox; external plugins run in their own scoped Docker containers.
4. **Protected factory paths are always risky** — `factory.yaml`, `factory.lock`, `.devcontainer/**`, `.factory/**` can never auto-merge regardless of project config.
5. **Commit and push automatically** after every completed task on `main` (or active feature branch).
