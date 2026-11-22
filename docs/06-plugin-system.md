# 06 — Plugin system (spec)

The plugin system is the factory's main extension mechanism and its most
important design surface. Goal: a two-person team can adopt a new tool on a
Friday by installing a plugin, without touching the core.

## Rules of the system

1. **Hybrid packaging & repo layout.**
   - **First-party built-in plugins** (GitHub source/sink, default planner,
     coder, reviewer, release, retro) live in `plugins/` inside this core repo
     and compile as bundled **Go binaries** speaking the exact same public
     JSON-RPC stdio API. This gives true API dogfooding without multi-repo
     release churn in Phase 0.
   - **External / third-party plugins** live in **their own separate repos**
     (one repo per plugin) and execute as **Docker containers** (built from the
     plugin repo's `Dockerfile` or pulled from an OCI registry), letting
     plugins use any language (TypeScript, Python, Go, Rust, …) with zero
     runtime bloat in the Go core container.
2. **Projects install plugins by config.** `factory.yaml` lists plugins and
   their config; `factory.lock` pins exact versions (git commit SHA / OCI image
   digest). Installing, upgrading, or removing a plugin is a config PR.
3. **The core dogfoods the API.** Built-in behaviours speak the same public
   plugin protocol as external plugins. If the API is painful, we feel it
   first.
4. **Simple, strict API versioning (`api: ^1`).** The host enforces `api: ^1`
   at load time and rejects incompatible plugins loudly before a run starts.
   Dual-major compatibility (supporting N and N-1 simultaneously) is
   deliberately deferred until an API v2 ever exists.
5. **Sandboxed execution (never inside the project devcontainer).** External
   plugins run in **their own scoped Docker containers** — never inside the
   project's untrusted devcontainer and never with ambient access to host
   secrets. Docker enforces declared `filesystem`, `secrets`, and `network`
   permissions.

## Plugin capabilities (multi-capability allowed)

A single plugin may declare **one or more** capabilities in `provides`, so one
integration repo (e.g. GitHub, Linear, Telegram) can share a single API client,
credential, and rate-limiter instead of splitting into multiple repos.

| Capability | Provides | Examples |
| --- | --- | --- |
| `agent` | A crew role (planner, coder, reviewer, retro, custom) | `open-code-review` as reviewer; research agent |
| `tool` | A capability an agent can call during a step | screenshot tester; docs fetcher; mesh delegation helper |
| `gate` | A pass/fail check in the pipeline | licence scanner; coverage threshold |
| `source` | Run triggers | GitHub issues (outbound ETag polling); **Linear** (future) |
| `sink` | Notifications / outputs | PR comments; **internal chat** (future); Telegram |
| `widget` | A declarative dashboard panel in the control plane | run metrics; retro findings |

## Manifest (draft schema)

```yaml
# plugin.yaml — at the root of every plugin repo (or built-in plugin dir)
name: open-code-review
version: 1.4.0
api: ^1                      # strict plugin API major check at load time
provides:
  - kind: agent
    role: reviewer
  - kind: sink               # multi-capability example (optional)
runtime:
  type: container            # builtin-stdio | container
  image: ghcr.io/agency/plugin-open-code-review:1.4.0  # or Dockerfile build ref
  protocol: jsonrpc-stdio    # jsonrpc-stdio | http | mcp
permissions:
  network: [api.github.com]  # hosts it may reach, [] = --network=none
  secrets: [REVIEW_API_KEY]  # named secrets injected scoped — never ambient
  filesystem: run-workspace  # none | run-workspace-ro | run-workspace-rw
config:                      # schema validated before a run starts
  mode: { type: string, enum: [delegation, api], default: delegation }
  max_comments: { type: int, default: 20 }
hooks: [on_run_started, on_step_finished, on_pr_opened]
```

Field notes:
- `permissions` are enforced by the host via Docker container flags, not
  trusted. A plugin requesting permissions not granted by `factory.yaml` fails
  to load, loudly.
- `config` is validated against the project's `factory.yaml` before the run
  starts.
- `hooks` is a subset of the lifecycle hooks below — a plugin only receives
  hooks it declares.

## Lifecycle hooks (v1 set — keep it small)

| Hook | When | Typical use |
| --- | --- | --- |
| `on_run_queued` | A trigger created a run | sources enriching the task |
| `on_run_started` | Sandbox is up, run begins | setup, context loading |
| `on_step_finished` | A pipeline step completed | gates/sinks reacting to artifacts |
| `on_pr_opened` | The PR exists | sinks notifying; widgets recording |
| `on_run_finished` | Run ended (merged, held for human, failed) | metrics, cleanup, retro input |

Agents are not hooks: an `agent` capability is *invoked* by the state machine
for its step and returns artifacts + status. Hooks are for observers and
reactors.

## Plugin contract for agents

Input: run context (spec, workspace path, prior artifacts, model/harness
assignment, budget). Output: artifacts written to the workspace, a status
(`done | waiting-human | needs-human | failed`), and a structured summary
(including optional risk flags). The host — not the plugin — enforces
time/retry budgets, step checkpoints, and fix-loop limits.

## Plugin contract for `tool` capabilities (dual exposure)

Because agent harnesses (Claude Code, Codex, OpenCode, Pi) vary in how they
invoke tools, `tool` plugins use **dual exposure**:

1. **MCP (Model Context Protocol) — primary contract:** The plugin host exposes
   enabled `tool` plugins as MCP servers and each harness adapter automatically
   wires them into the harness's MCP config for that run.
2. **Sandbox CLI bridge — universal fallback:** The host also mounts a thin
   auto-generated CLI shim (`factory-tool <name> ...`) inside the devcontainer
   that proxies calls to the tool plugin container, so shell-only workflows and
   scripts can invoke any tool plugin identically.

## Writing an external plugin (minimum viable)

1. Separate git repo with `plugin.yaml`, a `Dockerfile`, and an entrypoint
   speaking the declared host protocol (`jsonrpc-stdio`, `http`, or `mcp`).
2. A README stating capabilities, permissions, and config keys.
3. A smoke test runnable via `factory plugin test <repo>` against a fixture
   run.

## Planned plugins (backlog, not built)

- `linear` (`provides: [source, sink]`) — Linear issues as triggers and status
  updates (bigger-team readiness, R6).
- `internal-chat` (`provides: [source, sink]`) — run notifications and human
  gate approvals in team chat / Telegram (R6).
- `open-code-review` (`provides: [agent]`) — Alibaba's reviewer, delegation
  mode first (riding existing agent subscriptions), API mode if volume earns
  it.
- `hermes-delegation` (`provides: [tool, agent]`) — optional delegation of
  isolated/long tasks to the NATS/Hermes mesh (P1: optional, never required).
