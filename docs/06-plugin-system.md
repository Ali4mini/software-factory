# 06 — Plugin system (spec)

The plugin system is the factory's main extension mechanism and its most
important design surface. Goal: a two-person team can adopt a new tool on a
Friday by installing a plugin, without touching the core.

## Rules of the system

1. **Plugins live in their own repos.** One plugin = one repo = one versioned
   package. The core repo contains no plugins beyond reference examples.
2. **Projects install plugins by config.** The project config lists plugins;
   `factory.lock` pins exact versions. Installing, upgrading, or removing a
   plugin is a config PR.
3. **The core dogfoods the API.** Built-in behaviours (GitHub source, the
   default agents, the retro agent) are implemented as plugins against the
   same public API. If the API is painful, we find out first.
4. **The API is small and versioned.** A manifest plus a handful of hooks.
   Breaking changes bump the plugin-API major version; the host supports the
   current and previous major so plugins are not forced to move in lockstep.
5. **Plugins are sandboxed.** A plugin runs with declared permissions only
   (see manifest), inside the run's sandbox or as a scoped service — never
   with ambient access to host secrets.

## Plugin kinds

| Kind | Provides | Examples |
| --- | --- | --- |
| `agent` | A crew role (planner, coder, reviewer, retro, custom) | open-code-review as reviewer; a research agent |
| `tool` | A capability an agent can call during a step | a screenshot tester; a docs fetcher |
| `gate` | A pass/fail check in the pipeline | a licence scanner; a coverage threshold |
| `source` | Run triggers | GitHub issues (labels); **Linear** (future) |
| `sink` | Notifications / outputs | PR comments; **internal chat** (future); Telegram |
| `widget` | A dashboard panel in the control plane | cost per run; retro findings |

A plugin declares one kind. Composition (a source + a sink together) is done
by installing two plugins, not by multi-kind plugins.

## Manifest (draft schema)

```yaml
# plugin.yaml — at the root of every plugin repo
name: open-code-review
version: 1.4.0
kind: agent
api: ^1            # plugin API major this plugin targets
provides:
  role: reviewer   # for kind: agent
entrypoint: ./dist/index.js   # or a container image reference
permissions:
  network: [api.github.com]   # hosts it may reach, [] = none
  secrets: [REVIEW_API_KEY]   # named secrets, injected scoped — never ambient
  filesystem: run-workspace   # none | run-workspace | project-read
config:                       # keys the project config may set for this plugin
  mode: { type: string, enum: [delegation, api], default: delegation }
  max_comments: { type: int, default: 20 }
hooks: [on_run_started, on_step_finished, on_pr_opened]
```

Field notes:
- `permissions` are enforced by the host, not trusted. A plugin that asks for
  more than the project granted fails to load, loudly.
- `config` is a schema; the project config supplies values, the host
  validates before the run starts.
- `hooks` is a subset of the lifecycle hooks below — a plugin only receives
  the hooks it declares.

## Lifecycle hooks (v1 set — keep it this small)

| Hook | When | Typical use |
| --- | --- | --- |
| `on_run_queued` | A trigger created a run | sources enriching the task |
| `on_run_started` | Sandbox is up, run begins | setup, context loading |
| `on_step_finished` | A pipeline step completed | tools/gates reacting to artifacts |
| `on_pr_opened` | The draft PR exists | sinks notifying; widgets recording |
| `on_run_finished` | Run ended (any outcome) | metrics, cleanup, retro input |

Agents are not hooks: an `agent` plugin is *invoked* by the state machine for
its step and returns artifacts + a status. Hooks are for observers and
reactors. This distinction is what keeps the API small.

## Plugin contract for agents

Input: run context (spec, workspace path, prior artifacts, model assignment,
budget). Output: artifacts written to the workspace, a status
(`done | needs-human | failed`), and a short structured summary. The host —
not the plugin — enforces time/token budgets and the fix-loop limits.

## Versioning & compatibility

- Plugins use semver. The lockfile pins exact versions; upgrades are PRs.
- The host rejects a plugin whose `api` range it cannot satisfy, at load
  time, with a clear error — never mid-run.
- The core publishes a compatibility table (core version × API majors
  supported) with each release.

## Writing a plugin (minimum viable)

1. Repo with `plugin.yaml`, an entrypoint that speaks the host protocol
   (JSON over stdio for in-sandbox plugins; HTTP for service plugins).
2. A README stating kind, permissions, and config keys.
3. A smoke test the host can run (`factory plugin test <repo>`) that loads
   the plugin against a fixture run.

## Planned plugins (backlog, not built)

- `source: linear` — Linear issues as triggers (bigger-team readiness, R6).
- `sink: internal-chat` — run notifications and approvals in a team chat (R6).
- `agent: open-code-review` — Alibaba's reviewer, delegation mode first
  (rides existing agent subscriptions), API mode if volume earns it.
- `source: hermes-delegation` — optional hand-off of isolated/long tasks to
  the NATS mesh (P1: optional, never required).
