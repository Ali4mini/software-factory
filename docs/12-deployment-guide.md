# Dev-Server Deployment & Per-Project Spin-Up Guide

This guide covers:
1. **Shared infrastructure** you set up **once** on your dev server.
2. **Per-project spin-up** steps you repeat each time you onboard a new repository.

> **Architecture note:** There is **no shared database, message broker, or Kubernetes cluster** to manage. Each project factory is an isolated Docker Compose stack (`core` + `dashboard`) with its own SQLite database (`./state/factory.db`).

---

## Part 1: Shared Dev-Server Infrastructure (One-Time Setup)

### 1.1 Base Server Requirements
- **Linux host** with **Docker Engine** and **Docker Compose v2** (`docker compose version`).
- **Private VPN** (Tailscale or WireGuard) on the server so dashboards and `factory-overview` bind strictly to your VPN IP (e.g., `100.x.y.z`) or `127.0.0.1` — **never** expose them to the public internet.
- **Directory layout** (recommended):
  ```text
  /srv/factory-src/          # git clone of Ali4mini/software-factory
  /srv/factory-auth/         # read-only OAuth credentials (codex / claude / antigravity)
  /srv/factory-overview/     # optional agency-wide read-only overview
  /srv/factories/
    ├── project-a/           # per-project Compose stack + factory.yaml + state/
    └── project-b/
  ```

### 1.2 Build the Shared Docker Images
Clone the factory repo on the dev server and build the two shared images once (rebuild when upgrading):

```bash
git clone https://github.com/Ali4mini/software-factory.git /srv/factory-src
cd /srv/factory-src

# 1. Core image (contains factory, factory-tool, factory-overview, and all 6 built-in plugins)
docker build -t software-factory:latest -f deploy/Dockerfile .

# 2. Dashboard image (React SPA + nginx reverse proxy)
docker build -t software-factory-dashboard:latest -f web/Dockerfile web
```

*(Optional: push these to GHCR if you prefer pulling prebuilt images instead of building on the server. Never `scp` built images from a local workstation to the server; if `docker build` hits network issues on `iran-entry-dev`, use the `docker-ca` alias / `DOCKER_HOST=unix:///run/dev-ca-docker/private/docker.sock`.)*

### 1.3 Shared Agent Auth (Subscription OAuth or API Keys)
You have two options (both can coexist):

- **Option A — Subscription OAuth (Codex / Claude Code / Antigravity):**
  Sign in once on the dev server (over SSH, `agy` prints an auth URL + code flow) or copy your authenticated credentials directory into `/srv/factory-auth/`:
  - Codex: `~/.codex` → `/srv/factory-auth/codex` (or `/srv/factory-auth/.codex`)
  - Claude Code: `~/.claude` → `/srv/factory-auth/claude` (or `/srv/factory-auth/.claude`)
  - Antigravity (`agy`): `~/.gemini/antigravity-cli` (specifically `antigravity-oauth-token`, `settings.json`, `installation_id`) → `/srv/factory-auth/antigravity` (or `/srv/factory-auth/.gemini/antigravity-cli`). File-based auth works directly inside headless sandbox containers without an OS keyring or D-Bus daemon.
  - Every project factory mounts this directory **read-only** (`:ro`) via `sandbox.oauth_mount_path`.
  - Sandbox containers never get write access to the host auth directory; `factory` automatically copies only lightweight auth/config files (skipping bulky SQLite/log/protobuf files and history subdirectories) into an ephemeral per-step tmpfs.
  - Refresh the login on the host whenever your subscription token expires.

- **Option B — API Keys via Built-in LLM Proxy:**
  If you use API-billed models (OpenRouter, Anthropic, OpenAI, DeepSeek), set the provider key env vars on `core` — the built-in `llmproxy` injects a short-lived per-run proxy token into sandboxes so real API keys never enter containers.

- **Option C — Cursor user API key (preferred) or `agent login`:**
  Cursor crew roles (`harness: cursor`) authenticate with `CURSOR_API_KEY` on `core`. The key is forwarded into the sandbox for that run only; enable API access on the paid Cursor account. Browser login (`agent login`) is the fallback: sign in on the host and mount the Cursor auth directory read-only the same way as Codex/Claude (`sandbox.oauth_mount_path`, typically `~/.cursor`). Both paths draw from the same weekly Cursor-models pool as the interactive editor.

### 1.4 Shared GitHub Bot Account & Repo Protection
- Optionally configure a dedicated GitHub bot identity (`FACTORY_GITHUB_BOT_LOGIN`, e.g., `myagency-factory-bot`) and add it to each onboarded repository if needed.
- On each repository's `main` branch, enable **Branch Protection**:
  - Require pull requests before merging.
  - Require your CI status checks to pass.
  - Prevent force pushes.

### 1.5 Optional Shared Agency Overview (`factory-overview`)
If you run 2+ project factories, deploy **one** shared `factory-overview` container (read-only aggregator across all projects):

```bash
mkdir -p /srv/factory-overview
cat > /srv/factory-overview/targets.yaml <<'EOF'
factories:
  - name: project-a
    url: http://127.0.0.1:8101
    read_only_token: "<project-a-hermes-or-readonly-token>"
  - name: project-b
    url: http://127.0.0.1:8102
    read_only_token: "<project-b-hermes-or-readonly-token>"
EOF

docker run -d --name factory-overview --restart unless-stopped \
  --network host \
  -v /srv/factory-overview/targets.yaml:/etc/overview.yaml:ro \
  --entrypoint /usr/local/bin/factory-overview \
  software-factory:latest \
  --config /etc/overview.yaml \
  --listen "${VPN_IP:-127.0.0.1}:8090"
```

### 1.6 Optional Shared Infra (Only If Needed)
- **Hermes Gateway (Telegram/Slack):** If your team triggers tasks from chat, deploy a single Hermes gateway pointing to each project's `core` API using its scoped `role: "hermes"` token (can read status and submit tasks, cannot mutate knobs or pause queues).
- **External Plugin Egress Network:** Only needed if you install third-party container plugins in `factory.lock` that declare `permissions.network` hosts (e.g., `webhook-sink` posting to Slack/Telegram). Built-in plugins and `NetworkMode: none` plugins do not need this.
- **CI Preemption Lock File (Optional):** If your dev server also runs a GitHub Actions / GitLab runner, `factory` automatically detects runner processes (`Runner.Worker`, `gitlab-runner`, `actions-runner`) and system load (`max_load_avg_ratio: 0.85`). No extra infra is required.

---

## Part 2: Spinning Up a Factory for a Project (Repeat Per Repo)

Pick a **unique project slug** and **two free ports** on the server:
- Core API port (localhost only): e.g., `8101`, `8102`, `8103`, ...
- Dashboard port (VPN IP): e.g., `8201`, `8202`, `8203`, ...

### Step 1 — Stamp the Project Stack
Available templates: `web` (Node/Go), `android` (JDK/Android SDK), `cpp` (CMake/Ninja/Clang).

```bash
PROJECT="my-app"
REPO="my-org/my-app"
DIR="/srv/factories/${PROJECT}"
mkdir -p "${DIR}/state"

docker run --rm -v "${DIR}:/out" software-factory:latest \
  stamp \
    --template web \
    --project "${PROJECT}" \
    --repo "${REPO}" \
    --default-branch main \
    --oauth-mount /srv/factory-auth/codex \
    --out /out
```

This generates:
- `${DIR}/factory.yaml`
- `${DIR}/docker-compose.yml`
- `${DIR}/.devcontainer/Dockerfile`
- `${DIR}/README.md`

### Step 2 — Prepare the Project's Devcontainer Sandbox Image
The sandbox image must contain your project's build/test toolchain **plus** the agent CLI (`codex`, `claude`, `agy`, or Cursor's `agent`) and `bash`, `git`, `ca-certificates`.

1. Edit `${DIR}/.devcontainer/Dockerfile` (or commit `.devcontainer/Dockerfile` into your project repo) to match your project's exact runtime versions and install the CLI you use:
   ```dockerfile
   # Example addition inside .devcontainer/Dockerfile:
   RUN npm install -g @openai/codex
   # (or for Claude Code: RUN npm install -g @anthropic-ai/claude-code)
   # (or for Antigravity, as user dev: RUN curl -fsSL https://antigravity.google/cli/install.sh | bash)
   # (or for Cursor CLI, as user dev: RUN curl https://cursor.com/install -fsS | bash)
   #   and ensure ENV PATH="/home/dev/.local/bin:${PATH}"
   ```
   > **Codex note:** Installing `@openai/codex` via npm installs `codex`, `codex-code-mode-host`, and `codex-exec-server` together in the same `bin/` directory, which `codex-cli` requires to execute workspace commands.
2. Build the sandbox image on the dev server:
   ```bash
   docker build -t "factory-sandbox-${PROJECT}:latest" -f "${DIR}/.devcontainer/Dockerfile" "${DIR}/.devcontainer"
   ```

### Step 3 — Customize `factory.yaml`
Edit `${DIR}/factory.yaml`:

1. **Sandbox image:** Set `sandbox.image: "factory-sandbox-my-app:latest"` (or keep `devcontainer_dir: ".devcontainer"` if `.devcontainer/` lives inside the repo).
2. **Harness & models:** If using Codex instead of Claude Code, update `crew.{planner,coder,reviewer}.harness: codex` and set your preferred models (e.g., `gpt-5.4` / `o3`).
3. **Deterministic verification (`verify`):** Set your repo's real build, test, and lint commands — these are your primary safety net:
   ```yaml
   verify:
     build: "npm run build"
     test: "npm test"
     lint: "npm run lint"
   ```
4. **Safe Week-1 rollout for existing / near-finished projects:** Hold **all** PRs for human review & merge initially:
   ```yaml
   risk_policy:
     paths:
       - "**"
   ```
   Once you trust the factory's PRs on this repo, narrow `risk_policy.paths` back to sensitive directories (`migrations/**`, `src/auth/**`, `factory.yaml`, `.devcontainer/**`, etc.) so low-risk PRs can auto-merge.

### Step 4 — Create the Project's `.env` File
Generate strong random tokens:
```bash
OP_TOKEN=$(openssl rand -hex 24)
HERMES_TOKEN=$(openssl rand -hex 24)
echo "Operator token (save for dashboard login): ${OP_TOKEN}"
echo "Hermes/Overview token: ${HERMES_TOKEN}"
```

Create `${DIR}/.env` (`chmod 600 ${DIR}/.env`):
```dotenv
# Network bindings (keep core on localhost; bind dashboard to your Tailscale/WireGuard IP)
FACTORY_BIND_ADDR=127.0.0.1:8101
FACTORY_VPN_BIND_ADDR=100.64.0.10
FACTORY_DASHBOARD_PORT=8201

# REQUIRED for Docker-outside-of-Docker (must be the exact host path to ./state)
FACTORY_HOST_STATE_DIR=/srv/factories/my-app/state

# GitHub bot login (optional)
FACTORY_GITHUB_BOT_LOGIN=myagency-factory-bot

# Operator & Hermes/Overview bearer tokens (single-line JSON)
FACTORY_OPERATORS_JSON={"<OP_TOKEN>":{"actor_id":"alireza","role":"operator"},"<HERMES_TOKEN>":{"actor_id":"hermes","role":"hermes"}}

# Cursor CLI (only when crew harness is cursor). Not written into backups.
CURSOR_API_KEY=
```

> **Important:** `FACTORY_HOST_STATE_DIR` must match the real host path of `${DIR}/state` so sibling devcontainers launched via `/var/run/docker.sock` bind-mount the right workspace and MCP socket directories.

### Step 5 — Start the Stack & Run Preflight (`doctor`)
```bash
cd "${DIR}"
docker compose up -d

# Verify branch protection and container health
docker compose exec core factory doctor --config /etc/factory/factory.yaml
curl -s http://127.0.0.1:8101/api/v1/health
```

Open `http://<VPN_IP>:8201` in your browser and sign in with your operator token (`OP_TOKEN`).

### Step 6 — Trigger Your First Run
- **Via GitHub:** Add the `factory` label (matching `project.trigger_label` in `factory.yaml`) to a small, well-scoped issue.
- **Via CLI:**
  ```bash
  docker compose exec core factory submit \
    --api http://127.0.0.1:8080 \
    --token "${OP_TOKEN}" \
    --title "Fix unit test edge case in billing calculator" \
    --body "Acceptance criteria: ..."
  ```
- Watch progress live in the dashboard or via `factory watch --run <run-id>`.

### Step 7 — Register in `factory-overview` (Optional)
Add the new project entry to `/srv/factory-overview/targets.yaml` using its `FACTORY_BIND_ADDR` (`http://127.0.0.1:8101`) and `HERMES_TOKEN`, then restart `factory-overview`:
```bash
docker restart factory-overview
```
If you run `factory-overview` with Tailscale Serve and an auto-discovery sync loop (e.g., `sync-targets.py` polling `factory.role=dashboard` containers and extracting `read_only_token` from `factory.role=core` `FACTORY_OPERATORS_JSON`), new factories are picked up automatically without manual edits or `401` errors.

---

## Part 3: Upgrading & Operations Quick Reference

| Task | Command |
|---|---|
| **Upgrade factory core/dashboard** | Pull `/srv/factory-src`, rebuild both images (Part 1.2), then run `docker compose up -d` in each `/srv/factories/<project>` |
| **Pause a project's queue** | Click **Pause Queue** in dashboard, or `PATCH /api/v1/knobs/queue_paused` |
| **Adjust concurrency at runtime** | Dashboard **Controls** tab (bounded by `factory.yaml`, audited in SQLite) |
| **Inspect logs** | `docker compose logs -f core` |
| **Run live Docker+Codex smoke test** | `cd /srv/factory-src && go test -tags=live_e2e -v -timeout 5m ./internal/e2e/...` |
| **Back up one factory now** | `factory backup --root /srv/factories/<project> --out /var/tmp/factory-backups --project <project>` |

## Backup and restore

Each factory's memory is the stamped directory on the host. The archive contains `factory.yaml`, `docker-compose.yml`, `README.md`, `.devcontainer`, a consistent copy of `state/factory.db` (run history, queue, and audit log), and `state/artifacts`. It does not contain the rest of `state/` (sandbox workspaces), Docker images, or the project git repos. **Never put `.env` in the archive** — API keys and operator tokens stay in the password manager. The backup container mounts only `factory.yaml`, `state/`, compose, and `.devcontainer`, so it cannot read `.env`.

The snapshot uses SQLite's online backup API, so it is consistent while `core` is running. Daily retention is 14 days.

One-time install on the dev server:

```bash
sudo mkdir -p /etc
sudo tee /etc/factory-backup.env >/dev/null <<'EOF'
FACTORY_ROOTS=/srv/factories
FACTORY_BACKUP_S3=s3://agency-bucket/factory-backups
FACTORY_BACKUP_RETAIN_DAYS=14
AWS_DEFAULT_REGION=us-east-1
EOF
sudo chmod 600 /etc/factory-backup.env
# AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY belong in that file or the host aws profile.
sudo cp /srv/factory-src/deploy/backup/factory-backup.service /etc/systemd/system/
sudo cp /srv/factory-src/deploy/backup/factory-backup.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now factory-backup.timer
```

`deploy/backup/factory-backup.sh` walks `/srv/factories/*`, runs `factory backup` inside `software-factory:latest`, then `aws s3 cp`s the archive to `s3://…/factory-backups/<project>/` and deletes objects older than 14 days. After the timer is enabled there is no manual step.

Restore onto a clean host:

```bash
aws s3 cp s3://agency-bucket/factory-backups/komak/factory-backup-komak-20261123T033000Z.tar.gz /tmp/
mkdir -p /srv/factories/komak
factory restore --archive /tmp/factory-backup-komak-20261123T033000Z.tar.gz --dest /srv/factories/komak
# Recreate .env from the password manager (chmod 600). It is not in the archive.
cd /srv/factories/komak && docker compose up -d
```

The restored `state/factory.db` is the live database: run history, queue, and audit log are intact when the stack boots. Confirm with `docker compose exec core factory status`.

---

## Part 4: Scaling to 10+ Concurrent Runs on a Small Host

### Sizing Rule: Budget per Concurrent Verify, Not per Total Run
Agent phases (`spec`, `build`, `review`, `release`) spend almost all wall-clock time waiting on LLM APIs with near-zero local CPU/RAM usage. The heavy local phase is **`verify`** (build / test / lint).

Because the factory splits concurrency into two tiers, size host CPU and RAM against **`concurrency.verify_slots`**, not `concurrency.agent_slots`:

- **Light tier (`concurrency.agent_slots`, runtime knob `concurrency`, ceiling `concurrency.max_slots` default `32`):** total active runs admitted concurrently. Each run holds one light slot for its full active lifecycle.
- **Heavy tier (`concurrency.verify_slots`, runtime knob `verify_concurrency`, default `2`):** maximum concurrent `verify` executions. Runs queue independently on the verify gate while other runs continue planning, coding, and reviewing around them.
- **Preemption safety net (`preemption.max_load_avg_ratio: 0.85`, `preemption.min_free_mem_mb: 1024`):** remains active as the load-shedding mechanism so bursts checkpoint and yield instead of causing OOM or host thrash.

Recommended baseline for a **4 CPU / 8 GB RAM** host:

```yaml
concurrency:
  agent_slots: 10
  verify_slots: 2
  max_slots: 32

sandbox:
  backend: docker   # default; see trade-off below
  cpu_limit: "1.0"
  memory_limit: "2g"
  io_weight: 100
```

At `verify_slots: 2` × (`1.0` CPU / `2g` RAM), peak verify demand is bounded at ~2 CPU / ~4 GB RAM, leaving ~2 CPU / ~4 GB headroom for the OS, core daemon, light agent processes, and host services.

### Sandbox Backend: `docker` vs `host`
`sandbox.backend` selects how run commands execute:

- **`docker` (default):** runs each step inside an ephemeral sibling devcontainer with cgroup ceilings (`NanoCPUs`, `Memory`, `BlkioWeight`), disposable container filesystem, and isolated process/network namespaces. Recommended for all deployments — Docker cgroup limits are ceilings (not reservations), so 10+ light runs do not reserve 10× memory.
- **`host` (opt-in for trusted repos on small hosts):** runs commands directly on the host inside each run's isolated git worktree directory. Environment hygiene (stripping `FACTORY_*`, `GITHUB_*`, `GH_TOKEN`), workspace path containment, process-group timeout teardown, and host preemption remain enforced, **but there is no container filesystem, process, network, or cgroup CPU/RAM isolation**. Use `backend: host` only for trusted repositories where Docker image management is undesired.
