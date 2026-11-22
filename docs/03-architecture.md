# 03 — Architecture

## Shape in one paragraph

A shared **core** (this repo) is stamped into each project as that project's
own factory instance: a config file, a plugin lockfile, a state store, and a
dashboard. The core is deliberately tiny. Everything interesting — agents,
tools, sources, integrations — arrives as a plugin ([06](06-plugin-system.md)).

## The core (and nothing more)

| Component | Job |
| --- | --- |
| **Queue** | Holds runs waiting for a worker. One run = one task = one sandbox. |
| **Sandbox runner** | Starts one disposable devcontainer per run, with the project's toolchain baked in; destroys it after the run. No direct secret access from inside. |
| **Run state machine** | The defined steps a task passes through (spec → build → verify → review → PR). Steps are config, not code paths hardwired per project. |
| **Event log** | Every run emits events (started, step finished, gate result, PR opened, …) with an actor (human / agent / plugin). This log is the retro agent's input and the dashboard's data source. |
| **Plugin host** | Loads plugins from the project's lockfile, enforces the plugin API version, runs each plugin with scoped permissions. |
| **Harness adapters** | One adapter per agent harness (Claude Code, Codex, OpenCode, Pi). The core speaks to adapters, never to a vendor directly. |

If a proposed feature does not fit one of these six boxes, it is probably a
plugin, not core.

## A run, end to end

1. A **source** plugin sees a trigger (e.g. a GitHub issue gets the factory
   label).
2. The run is queued; the sandbox runner starts the project's devcontainer.
3. The planner step produces or refines the spec for the task.
4. The coding agent (via a harness adapter) works inside the sandbox, in a
   bounded fix loop against the project's verify command
   ([05](05-harness-and-rules.md)).
5. Gate plugins run (tests, lint, security checks, optional review plugin).
6. The release step opens a **draft PR** linked to the issue and posts the
   evidence (verify output, review output) as comments.
7. A human reviews and merges. Merging closes the issue. The event log keeps
   the whole trail for the retro agent.

## Per-project instantiation

Each project repo carries:

- `factory.yaml` (name TBD) — agents, order, models, gates, limits.
- `factory.lock` — exact plugin versions (plugins live in their own repos).
- `.devcontainer/` — the project's sandbox image/toolchain.
- Project rules (markdown) and its verify script.

Upgrading a project = bumping the core/plugin versions in its lockfile by PR.
Projects may lag behind each other on purpose; the core never force-upgrades
a project.

## Deployment

The factory is a **tenant, not an owner**:

- It runs with CPU/memory caps and low scheduling priority, preemptible at any
  time, filling capacity that is otherwise idle.
- It always yields to CI duty and interactive work. CI servers stay on call
  24/7 for CI; the factory borrows their idle hours, it does not move in.
- It is **not** placed on the dev server (resource limits make it unusable
  there in practice).
- Pilot options, in order of preference: the idle, well-resourced Iran server
  (access via a one-time ephemeral grant brokered by Hermes); a local PC
  (queue of one, memory capped) for the very first smoke tests.
- The same tenant packaging is reused for every project instance; only the
  stamp (config + lockfile) differs.

## Hermes profile integration

Each project already has a dedicated Hermes profile. The integration makes
the profile a **front door** to the factory:

- A session opened from a project profile submits work to that project's
  factory (factory CLI/API) and reports status back. The profile does not
  edit code itself.
- **Enforcement is mechanical (OS / repo level), never prompt-based:**
  - The profile's GitHub credentials are read-only (no push).
  - Branch protection: only the factory's bot identity can push factory
    branches and open factory PRs.
  - On the host, the profile runs as an OS user without write access to the
    project checkout (read-only mount); its only write path is the factory's
    submit command.
  - The factory service account owns the working copies the sandboxes use.
- This keeps "the profile follows the factory steps" true even if a session
  is jailbroken or simply confused — it *cannot* do the work directly.

## The mesh as a side tool

The NATS/Hermes mesh is **not** part of this architecture's core. The factory
may expose an optional delegation plugin: when a task needs a dedicated,
isolated environment (e.g. a long bulk run), the harness can hand it to the
mesh and collect the result. The factory must run correctly with that plugin
absent or the mesh down. (Decision D2.)

## Agency overview (later, optional)

A read-only aggregator that polls each project factory's event API and shows
agency-level status (runs, failures, retro PRs). It has no control path into
any factory. Build only after several project factories exist.
