# 03 — Architecture

## Shape in one paragraph

A shared **Go core** (this repo) compiles into a single static binary with a
tiny memory footprint, paired with a separate web frontend for the dashboard.
Each project stamps its own factory instance as a **Docker Compose stack**:
its own config file, plugin lockfile, mounted SQLite state/event store, and
dashboard. The core is deliberately tiny. Everything interesting — agents,
tools, sources, sinks, integrations — arrives as a plugin
([06](06-plugin-system.md)).

## The core (and nothing more)

| Component | Job |
| --- | --- |
| **Queue & admission monitor** | Holds runs waiting for a worker (`1 issue = 1 run = 1 sandbox`). Checks host load / CI activity before admitting work, and preempts active runs cleanly when CI needs the machine. |
| **Sandbox runner** | Spawns one disposable sibling devcontainer per run via Docker with the project's toolchain baked in; destroys it after the run. Keeps Git/GitHub/project secrets strictly outside the sandbox. |
| **Run state machine** | Drives configurable, step-checkpointed stages (`spec → build → verify → review → release/merge`), including `waiting-human` pause/resume and risk evaluation. |
| **Event log & state store** | Local SQLite DB (WAL mode) per project instance. Every run emits events (started, step finished, verify result, review finding, risk classification, merged/rejected) with an actor (`human` / `agent` / `plugin`). Feeds the dashboard, retro agent, and future per-agent benchmarking. |
| **Plugin host** | Loads built-in Go plugins (JSON-RPC stdio) and external Docker container plugins pinned in `factory.lock`, enforces `api: ^1`, and scopes container permissions (`network`, `secrets`, `filesystem`). |
| **Harness adapters** | One adapter per agent harness (Claude Code, Codex, OpenCode, Pi). Wires `tool` plugins (MCP + `factory-tool` CLI) and invokes harnesses uniformly; the core never hardwires vendor logic. |

If a proposed feature does not fit one of these six boxes, it is probably a
plugin, not core.

## Sandbox & secret boundary

- **Git, GitHub PATs, and project secrets never enter the devcontainer.** The
  core clones the repo and checks out the working branch into a per-run
  workspace volume before launching the devcontainer, and pushes branches /
  opens or merges PRs from outside the sandbox after steps complete.
- **Phase 0/1 LLM auth (pragmatic):** Starts with Claude Code / Codex CLI on
  existing flat-rate OAuth subscriptions running inside the devcontainer with a
  mounted read-only OAuth credential file (copied into a container-local
  `tmpfs` on startup if the CLI needs writable session/lock state).
- **Later hardening:** Tighten LLM traffic through a factory-side HTTP proxy
  when API-backed models and stricter egress controls are added.
- **External plugins never run inside the project's devcontainer.** They run in
  their own scoped Docker containers with only the permissions declared in
  their manifest ([06](06-plugin-system.md)).

## A run, end to end

1. **Trigger (canonical inbox = GitHub issue):** Either the built-in GitHub
   plugin detects a labeled issue via **outbound GitHub API polling using
   conditional ETags** (zero inbound ports needed; webhooks optional later), or
   a Hermes profile calls `factory submit` — which creates a backing labeled
   GitHub issue so `1 issue = 1 run = 1 PR` always holds.
2. **Queue & admission:** The run waits until the host/CI monitor confirms
   capacity is idle, then starts the project's devcontainer on a prepared
   workspace volume.
3. **Triage + planner (`spec`):** Reads the issue and writes the spec artifact.
   - If the issue is ambiguous, the run pauses in `waiting-human`, posts
     clarifying questions as a GitHub issue comment (and dashboard gate), and
     destroys/releases the sandbox until a human replies.
   - If the issue is oversized, the planner splits work by creating linked
     child GitHub issues (each becomes its own `1 issue = 1 run = 1 PR` run).
4. **Coding + verify loop (`build` / `verify`):** The coding agent (via a
   harness adapter) implements the spec inside the sandbox in a bounded fix
   loop against the project's verify checks ([05](05-harness-and-rules.md)).
5. **Independent review (`review`):** The reviewer agent inspects the diff and
   verify output. Blocking findings bounce back to coding (counting toward the
   fix-loop budget).
6. **Release & risk-based merge (`release`):** The release step opens a PR
   linked to the issue, posts evidence (spec, verify output, review summary),
   and evaluates `risk_policy` in `factory.yaml`:
   - **Non-risky** and all verify/CI checks + agentic review green → the
     release agent **auto-merges** the PR (closing the issue).
   - **Risky** (sensitive file globs, task/feature tags, diff thresholds, or
     factory config/harness files) → holds the PR and notifies a human to
     review and merge on GitHub.
7. **Event log:** Every step, artifact, and outcome is persisted in SQLite for
   the dashboard, the retro agent, and future per-agent model benchmarking.

## Per-project instantiation

Each project repo carries:

- `factory.yaml` — agents, step order, models, verify checks, risk policy,
  retry budgets, plugin declarations.
- `factory.lock` — exact pinned versions (git commits / container digests) for
  external plugins.
- `.devcontainer/` — the project's sandbox image/toolchain.
- Project rules (markdown) and verify scripts.

Each project runs its own **Docker Compose stack**:

- Go factory core container (access to Docker socket to spawn sibling
  devcontainers, mounted SQLite state volume, per-project env secrets).
- Separate web frontend container (or static bundle served by core) exposed
  only over the private VPN.
- Dedicated **GitHub bot user account** with **one repo-scoped fine-grained
  PAT** per project stack.

Upgrading a project = bumping the core image or plugin versions in its lockfile
by PR. Projects may lag behind each other on purpose; the core never
force-upgrades a project.

## Deployment & tenant preemption

The factory is a **tenant, not an owner**:

- **Hard container caps:** Every factory stack and spawned devcontainer runs
  with explicit Docker CPU, memory, and I/O limits.
- **Active preemption:** A host/CI-activity monitor watches CI runners and host
  load. When CI starts or load crosses threshold, the factory stops admitting
  new runs, cleanly stops active devcontainer sandboxes, and **requeues runs
  from their last completed step checkpoint** — freeing both CPU and RAM
  immediately without losing completed steps (such as a finished spec).
- **Not on the dev server** (resource saturation makes it unusable there).
- **Pilot host:** The idle, well-resourced Iran server (reached over normal
  SSH/VPN; outbound traffic is routed transparently at the host/network level,
  so containers need no proxy configuration), or a local PC (queue of one) for
  initial smoke tests.

## Hermes profile integration

Each project has a dedicated **Hermes AI assistant profile** running on a
separate host (local PCs or a dedicated Hermes machine). The profile acts as a
**front door** to the project's factory:

- When asked to implement or fix something, the Hermes profile calls the
  project factory remotely over the private VPN via CLI/API (`factory submit`)
  and polls/streams status back. `factory submit` always creates a backing
  labeled GitHub issue.
- **Enforcement is mechanical (permissions, never prompts):**
  - The Hermes profile's GitHub credentials are strictly **read-only** (no
    push, no merge).
  - GitHub branch protection ensures only the factory bot identity (and human
    maintainers where allowed) can push factory branches or merge to protected
    branches.
  - Any local repo checkout accessible to the Hermes profile is mounted
    read-only; its only write path to trigger code changes is `factory submit`.
- Even if a Hermes session is confused or jailbroken, it *cannot* edit and push
  code directly.

## The mesh as a side tool

The NATS/Hermes mesh is **not** part of this architecture's core. The factory
may later expose an optional delegation plugin: when a task needs a dedicated,
isolated environment (e.g. a long bulk run), a step can hand it to the mesh and
collect the result. The factory runs unchanged with that plugin absent or the
mesh down. (Decision D2.)

## Agency overview (later, optional)

A read-only aggregator that polls each project factory's API over the private
VPN and shows agency-level status (runs, failures, auto-merge rate, retro PRs).
It has no control path into any factory. Build only after several project
factories exist.
