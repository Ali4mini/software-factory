# 11 — Technical contracts

Concrete, unambiguous contracts shared across all phases of the Go core,
built-in plugins, external Docker plugins, CLI, remote Hermes front door, and
control-plane dashboard. All implementation plans reference this document.

## 1. Go module, toolchain & repository layout

- **Go module:** `github.com/Ali4mini/software-factory`
- **Go version:** `>= 1.24` (static binary compiled with `CGO_ENABLED=0`)
- **Core Go dependencies (keep minimal):**
  - `modernc.org/sqlite` — pure-Go SQLite (WAL mode, zero CGO)
  - `gopkg.in/yaml.v3` — YAML config, lockfile, and plugin manifest parsing
  - `github.com/bmatcuk/doublestar/v4` — `**` glob matching for `risk_policy`
  - `github.com/docker/docker/client` — Docker Engine API over `/var/run/docker.sock`
  - Standard library `net/http`, `log/slog`, `encoding/json`, `context`
- **Dashboard frontend (Phase 4):** TypeScript + React + Vite + Tailwind CSS in `web/`, built into its own container in the per-project Compose stack.

```text
software-factory/
├── cmd/
│   └── factory/                 # CLI entrypoint: serve, submit, watch, status, retro, plugin, stamp, doctor, bench
├── internal/
│   ├── config/                  # factory.yaml + factory.lock schema, defaults, validation
│   ├── store/                   # SQLite WAL store, migrations, queries (runs, steps, events, artifacts, knobs)
│   ├── risk/                    # risk_policy evaluator (globs, labels, diff limits, protected factory paths)
│   ├── sandbox/                 # Git host-side clone/push + Docker sibling devcontainer lifecycle + verify runner
│   ├── pluginhost/              # JSON-RPC 2.0 client/server, api:^1 check, builtin stdio + external Docker runner
│   ├── harness/                 # HarnessAdapter interface + claude-code, codex, opencode, pi, antigravity, cursor
│   ├── statemachine/            # Step-checkpointed runner (spec -> build -> verify -> review -> release), waiting-human
│   ├── queue/                   # Priority queue, concurrency control, step checkpoint resumption
│   ├── preemption/              # Host load / free-RAM / CI-activity monitor + clean kill-and-requeue
│   ├── llmproxy/                # Phase 5 factory-side HTTP LLM secret/egress proxy
│   ├── mcpbridge/               # Phase 2 MCP server proxy + factory-tool sandbox CLI bridge generator
│   ├── bench/                   # Phase 5+ empirical per-agent model benchmarking harness
│   └── api/                     # HTTP + SSE API (/api/v1/*), operator auth (VPN + GitHub OAuth / bearer tokens)
├── plugins/
│   ├── github/                  # Built-in Go plugin (provides: source, sink) — outbound ETag polling, PR/merge, comments
│   ├── planner/                 # Built-in Go plugin (provides: agent/planner) — spec, waiting-human, child-issue split
│   ├── coder/                   # Built-in Go plugin (provides: agent/coder) — sandbox coding + bounded verify loop
│   ├── reviewer/                # Built-in Go plugin (provides: agent/reviewer) — independent diff review
│   ├── release/                 # Built-in Go plugin (provides: agent/release) — PR creation, risk eval, auto-merge
│   └── retro/                   # Built-in Go plugin (provides: agent/retro) — pattern clustering, project PRs, core issues
├── deploy/
│   ├── Dockerfile               # Multi-stage static Go binary + built-in plugins
│   ├── docker-compose.tmpl.yml  # Per-project Docker Compose template
│   └── stamps/                  # Project onboarding templates (web, android, cpp)
├── web/                         # Phase 4 separate React/Vite/TS dashboard frontend
└── docs/                        # Specs (01-11) and implementation plans
```

---

## 2. `factory.yaml` (v1 schema)

Placed at the root of each project repository. All durations use Go duration
syntax (`10s`, `30m`). Unknown top-level fields fail validation loudly.

```yaml
api_version: v1

project:
  name: my-web-app
  repo: owner/my-web-app
  default_branch: main
  branch_prefix: factory/
  trigger_label: factory
  waiting_label: factory:waiting-human
  risky_label: factory:needs-human

sandbox:
  devcontainer_dir: .devcontainer
  image: ""                      # optional prebuilt image override
  cpu_limit: "2.0"               # Docker NanoCPUs
  memory_limit: "4g"             # Docker Memory bytes
  io_weight: 100                 # Docker BlkioWeight (10-1000, low priority)
  work_dir: /workspace
  step_timeout: 30m
  oauth_mount_path: ""           # Phase 0/1 host path to RO OAuth cred dir (e.g. ~/.claude)

verify:
  build: "npm run build"         # optional; omit or "" for non-compiled stacks
  test: "npm test"               # required
  lint: "npm run lint"           # required
  custom:                        # optional extra deterministic checks
    - name: typecheck
      command: "npx tsc --noEmit"

crew:
  max_rounds_per_tier: 2         # configurable; default 2 failed verify/review rounds per tier
  planner:
    plugin: builtin/planner
    harness: claude-code         # claude-code | codex | opencode | pi | antigravity | cursor
    # harness_args are for this harness only. A tier that sets its own harness does not inherit them.
    # reasoning_effort is lowercase low|medium|high and is accepted only by codex and claude-code.
    tiers:
      - { model: claude-sonnet-4-6 }
      - { model: claude-opus-4-6 }
  coder:
    plugin: builtin/coder
    harness: claude-code
    tiers:
      - { model: claude-sonnet-4-6 }
      - { model: claude-opus-4-6 }
  reviewer:
    plugin: builtin/reviewer
    harness: claude-code
    tiers:
      - { model: claude-sonnet-4-6 }
  release:
    plugin: builtin/release
    auto_merge: true
    merge_method: squash         # squash | merge | rebase

risk_policy:
  # Always merged with built-in protected_factory_paths (cannot be disabled by config):
  # factory.yaml, factory.lock, .devcontainer/**, .factory/**
  paths:
    - "migrations/**"
    - "src/auth/**"
  labels:
    - "security"
    - "breaking-change"
    - "risky"
  max_files_changed: 25          # 0 = disabled
  max_lines_changed: 800         # 0 = disabled
  honor_agent_risk_flag: true    # planner or reviewer can escalate risk=high

retro:
  enabled: true
  plugin: builtin/retro
  harness: claude-code
  model: claude-sonnet-4-6
  scan_cron: "0 2 * * *"
  pr_cron: "0 3 * * 1"
  max_prs_per_week: 3
  min_occurrences: 3
  core_repo: Ali4mini/software-factory

preemption:
  enabled: true
  poll_interval: 10s
  max_load_avg_ratio: 0.85       # 1-min load average / logical CPUs
  min_free_mem_mb: 1024
  ci_process_patterns: ["Runner.Worker", "gitlab-runner", "actions-runner"]
  ci_lock_files: ["/var/run/ci-active.lock"]

chat:
  enabled: true                  # default true; toggles Ask AI drawer
  harness: codex                 # claude-code | codex | opencode | pi | antigravity | cursor
  model: gpt-5.4
  reasoning_effort: medium       # low | medium | high
  max_turns: 20                  # latest messages injected from SQLite chat_messages

plugins:
  - name: github
    source: builtin://github
    config:
      poll_interval: 20s
```

### Mandatory `risk_policy` invariants
1. Built-in protected paths (`factory.yaml`, `factory.lock`, `.devcontainer/**`,
   `.factory/**`) are **always** prepended by `internal/risk` regardless of
   what `factory.yaml` omits. Any PR touching them is classified `high` risk.
2. Any run where `risk_level == "high"` **must never auto-merge** — `release`
   opens/updates the PR, applies `project.risky_label`, posts the exact risk
   reasons, and transitions the run to `held_for_human`.

---

## 3. `factory.lock` (v1 schema)

Pins exact external plugin revisions and host-granted permissions. Built-in
plugins (`builtin://*`) are pinned implicitly by `core_version`.

```yaml
api_version: v1
core_version: "0.1.0"
plugins:
  - name: open-code-review
    source: https://github.com/agency/factory-plugin-open-code-review.git
    version: "1.4.0"
    commit: "9f3c2a1b4d8e7f6a5b4c3d2e1f0a9b8c7d6e5f4a"
    image_digest: "sha256:0000000000000000000000000000000000000000000000000000000000000000"
    manifest_sha256: "sha256:1111111111111111111111111111111111111111111111111111111111111111"
    api: "^1"
    granted_permissions:
      network: ["api.github.com"]
      secrets: ["REVIEW_API_KEY"]
      filesystem: "run-workspace-ro"
```

---

## 4. SQLite (WAL) Schema

Stored in `<state_dir>/factory.db` with `PRAGMA journal_mode=WAL; PRAGMA
foreign_keys=ON; PRAGMA busy_timeout=5000;`.

```sql
CREATE TABLE runs (
  id                TEXT PRIMARY KEY,
  issue_number      INTEGER NOT NULL UNIQUE,
  issue_title       TEXT NOT NULL,
  issue_url         TEXT NOT NULL,
  branch            TEXT NOT NULL,
  pr_number         INTEGER,
  pr_url            TEXT,
  status            TEXT NOT NULL, -- queued|running|waiting_human|preempted|merged|held_for_human|failed|cancelled
  current_step      TEXT NOT NULL, -- spec|build|verify|review|release
  current_tier      INTEGER NOT NULL DEFAULT 0,
  attempt_count     INTEGER NOT NULL DEFAULT 0,
  risk_level        TEXT NOT NULL DEFAULT 'low', -- low|high
  risk_reasons_json TEXT NOT NULL DEFAULT '[]',
  parent_run_id     TEXT,
  created_at        TEXT NOT NULL,
  updated_at        TEXT NOT NULL,
  finished_at       TEXT
);

CREATE TABLE steps (
  id                 TEXT PRIMARY KEY,
  run_id             TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  step_name          TEXT NOT NULL, -- spec|build|verify|review|release
  tier_index         INTEGER NOT NULL DEFAULT 0,
  round              INTEGER NOT NULL DEFAULT 1,
  status             TEXT NOT NULL, -- pending|running|completed|failed|preempted|waiting_human
  harness            TEXT NOT NULL DEFAULT '',
  model              TEXT NOT NULL DEFAULT '',
  tokens_in          INTEGER NOT NULL DEFAULT 0,
  tokens_out         INTEGER NOT NULL DEFAULT 0,
  estimated_cost_usd REAL NOT NULL DEFAULT 0,
  started_at         TEXT NOT NULL,
  finished_at        TEXT,
  summary_json       TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE events (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id       TEXT,
  step_id      TEXT,
  event_type   TEXT NOT NULL,
  actor_type   TEXT NOT NULL, -- human|agent|plugin|system
  actor_id     TEXT NOT NULL,
  payload_json TEXT NOT NULL DEFAULT '{}',
  created_at   TEXT NOT NULL
);

CREATE TABLE artifacts (
  id            TEXT PRIMARY KEY,
  run_id        TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  step_id       TEXT REFERENCES steps(id) ON DELETE SET NULL,
  kind          TEXT NOT NULL, -- spec|diff|verify_log|review_report|risk_report|pr_body|retro_report
  content_path  TEXT NOT NULL,
  sha256        TEXT NOT NULL,
  metadata_json TEXT NOT NULL DEFAULT '{}',
  created_at    TEXT NOT NULL
);

CREATE TABLE runtime_knobs (
  key        TEXT PRIMARY KEY,
  value      TEXT NOT NULL,
  updated_by TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE poll_state (
  source_name TEXT PRIMARY KEY,
  etag        TEXT NOT NULL DEFAULT '',
  last_cursor TEXT NOT NULL DEFAULT '',
  updated_at  TEXT NOT NULL
);

CREATE TABLE retro_actions (
  id           TEXT PRIMARY KEY,
  pattern_hash TEXT NOT NULL,
  occurrences  INTEGER NOT NULL,
  action_type  TEXT NOT NULL, -- project_pr|project_issue|core_issue
  target_url   TEXT NOT NULL,
  created_at   TEXT NOT NULL
);

CREATE TABLE benchmark_runs (
  id                TEXT PRIMARY KEY,
  role              TEXT NOT NULL,
  candidate_harness TEXT NOT NULL,
  candidate_model   TEXT NOT NULL,
  source_run_id     TEXT NOT NULL REFERENCES runs(id),
  score             REAL NOT NULL,
  metrics_json      TEXT NOT NULL DEFAULT '{}',
  created_at        TEXT NOT NULL
);

CREATE INDEX idx_runs_status ON runs(status);
CREATE INDEX idx_steps_run_id ON steps(run_id, started_at);
CREATE INDEX idx_events_run_id ON events(run_id, id);
CREATE INDEX idx_events_type_created ON events(event_type, created_at);
CREATE INDEX idx_artifacts_run_id ON artifacts(run_id, kind);
```

---

## 5. JSON-RPC 2.0 Plugin Protocol (`api: ^1`)

- **Framing:** Newline-delimited JSON-RPC 2.0 over `stdin`/`stdout`
  (`jsonrpc-stdio`), or HTTP `POST /rpc` (`http`) for service plugins.
  `stderr` is captured by the host as structured plugin logs.
- **Strict API check:** Every plugin responds to `plugin.manifest`; host
  verifies `api` starts with `^1` (or equals `1` / `1.x`). Mismatches fail at
  startup before any run executes.

### Standard RPC methods

| Method | Capability | Request `params` | Response `result` |
| --- | --- | --- | --- |
| `plugin.manifest` | all | `{}` | `Manifest` JSON (`name`, `version`, `api`, `provides`, `permissions`, `hooks`) |
| `plugin.health` | all | `{}` | `{ok: bool, detail: string}` |
| `source.poll` | `source` | `{etag, cursor, config}` | `{etag, cursor, events: []SourceEvent}` |
| `source.create_issue` | `source` | `{title, body, labels, parent_issue}` | `{issue_number, url}` |
| `sink.post_comment` | `sink` | `{issue_or_pr, body}` | `{comment_id}` |
| `sink.notify` | `sink` | `{event_type, run_id, summary, url}` | `{ok: bool}` |
| `agent.run` | `agent` | `{run_id, step, workspace_dir, spec_path, prior_artifacts, harness, model, round, budget}` | `{status, summary, risk_flag, risk_reason, questions, child_issues, usage}` |
| `gate.evaluate` | `gate` | `{run_id, workspace_dir, diff_path, verify_results}` | `{passed, blocking_findings, warnings}` |
| `hook.emit` | hook | `{hook, event}` | `{ok: bool}` |
| `widget.query` | `widget` | `{range}` | `{title, kind, data}` |

- **`agent.run` statuses:** `done` | `waiting_human` | `needs_human` | `failed`.
- **Standard error codes:** `-32601` method not found, `-32001` permission
  denied, `-32002` budget/timeout exceeded, `-32003` upstream transient error.

---

## 6. Core HTTP & SSE API (`/api/v1`)

Bound to a private interface/port inside the Docker Compose stack (exposed only
over private VPN). Mutating endpoints require an authenticated operator token
or GitHub OAuth session (`Authorization: Bearer <token>` or session cookie),
resolving to an `actor_id` (e.g. `alireza`, `partner`, `hermes:<project>`).

| Endpoint | Method | Purpose |
| --- | --- | --- |
| `/api/v1/health` | `GET` | Liveness + SQLite + plugin health summary |
| `/api/v1/submit` | `POST` | Remote Hermes / CLI submit: creates backing GitHub issue & enqueues run |
| `/api/v1/runs` | `GET` | List runs (filterable by `status`, `risk_level`, `limit`) |
| `/api/v1/runs/{id}` | `GET` | Run detail (steps, artifacts index, risk reasons, PR link) |
| `/api/v1/runs/{id}/events` | `GET` | Chronological event log for a run |
| `/api/v1/runs/{id}/artifacts/{artifactId}` | `GET` | Read artifact contents (spec, diff, verify log, review report) |
| `/api/v1/runs/{id}/cancel` | `POST` | Cancel queued/running/waiting run (logs operator actor) |
| `/api/v1/runs/{id}/rerun` | `POST` | Requeue failed/cancelled run (optional `start_tier` override) |
| `/api/v1/runs/{id}/clean-rerun` | `POST` | Start a fresh run from a terminal run (`failed`/`cancelled`/`merged`/`superseded`), setting `parent_run_id` |
| `/api/v1/runs/{id}/answer` | `POST` | Submit human answer to `waiting_human` run (also posts GitHub comment) |
| `/api/v1/chat/sessions` | `GET`/`POST` | List or create Ask AI chat sessions |
| `/api/v1/chat/sessions/{id}/messages` | `POST` | Send message and stream Ask AI response over SSE |
| `/api/v1/queue/pause` | `POST` | Pause admission of new runs |
| `/api/v1/queue/resume` | `POST` | Resume queue admission |
| `/api/v1/config` | `GET` | Read-only active `factory.yaml` + `factory.lock` |
| `/api/v1/plugins` | `GET` | Installed built-in & external plugins, versions, permissions, health |
| `/api/v1/capacity` | `GET` | Tenant caps, active sandboxes, host load / CI preemption state |
| `/api/v1/knobs` | `GET` | Runtime-safe knobs (`concurrency`, `retro_max_prs_per_week`) |
| `/api/v1/knobs/{key}` | `PATCH` | Update runtime-safe knob within bounds (logged as event) |
| `/api/v1/retro` | `GET` | Retro findings, open project PRs, filed core issues, cap status |
| `/api/v1/retro/run` | `POST` | Trigger an on-demand retro scan/run |
| `/api/v1/events/stream` | `GET` | Server-Sent Events (SSE) live stream for dashboard & `factory watch` |

---

## 7. Per-Project Docker Compose Contract

Every stamped project runs an isolated Compose project (`factory-<project>`):

- **`core` service:** Go binary (`factory serve`), mounts:
  - `./state:/data` (SQLite WAL DB + run artifacts + workspaces)
  - `/var/run/docker.sock:/var/run/docker.sock` (spawns sibling devcontainers and scoped external plugin containers)
  - Optional Phase 0/1 read-only OAuth credential dir (mounted `:ro` into host-managed path, never writable by sandboxes)
  - Env vars: `FACTORY_OPERATORS_JSON` (VPN operator tokens → actor IDs), `FACTORY_BIND_ADDR` (private VPN IP/port), `FACTORY_GITHUB_BOT_LOGIN` (optional bot login).
- **`dashboard` service (Phase 4):** Static web SPA container proxying `/api/v1/*` to `core:8080`, bound only to private VPN interface.
- **Sibling devcontainers:** Created by `core` with `--cpus`, `--memory`, `--blkio-weight`, label `factory.project=<name>`, label `factory.run=<id>`, workspace bind-mounted at `/workspace`, **zero GitHub/project secrets** in environment or mounts. Destroyed unconditionally on step completion, cancellation, or preemption.
