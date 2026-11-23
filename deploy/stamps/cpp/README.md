# Software Factory (C/C++) — {{.ProjectName}}

Stamped C/C++ project factory for **{{.Repo}}** (default branch: `{{if .DefaultBranch}}{{.DefaultBranch}}{{else}}main{{end}}`).

## 1. Build the C/C++ Devcontainer Image

Build the sandbox image locally on the factory host (zero secrets are baked into the image):

```bash
docker build -t factory-{{.ProjectName}}-cpp-sandbox:latest -f .devcontainer/Dockerfile .
```

The image bundles `clang`, `gcc`/`g++`, `cmake`, `ninja`, `clang-tidy`, `ccache`, and ASan/UBSan runtime libraries with `CCACHE_DIR=/cache/ccache` running as non-root user `dev`. If using `harness: antigravity`, add `curl` and uncomment the `agy` install step (`curl -fsSL https://antigravity.google/cli/install.sh | bash`) in `.devcontainer/Dockerfile` before building.

## 2. Configure Secrets & Environment

Create a `.env` file alongside `docker-compose.yml` (never commit secrets):

```bash
# Repo-scoped fine-grained GitHub PAT for the dedicated factory bot account
FACTORY_GITHUB_TOKEN=github_pat_...
FACTORY_GITHUB_BOT_LOGIN=factory-bot-{{.ProjectName}}

# Host address published for the core API. The process inside the container
# always listens on 8080, and the dashboard nginx upstream stays core:8080.
# FACTORY_CORE_PORT is that host port when FACTORY_BIND_ADDR is unset.
# FACTORY_DASHBOARD_PORT is the host port for the dashboard container (port 80
# inside). 8081 is the single-stack default; a second factory on this machine
# must pick a different dashboard host port as well as a different core host port.
FACTORY_BIND_ADDR=10.x.x.x:{{if .CorePort}}{{.CorePort}}{{else}}8080{{end}}
FACTORY_CORE_PORT={{if .CorePort}}{{.CorePort}}{{else}}8080{{end}}
FACTORY_VPN_BIND_ADDR=10.x.x.x
FACTORY_DASHBOARD_PORT=8081

# Operator & remote Hermes Bearer tokens mapped to audit actor IDs
FACTORY_OPERATORS_JSON='{"<vpn-op-token>":{"actor_id":"alireza","role":"operator"},"<hermes-token>":{"actor_id":"hermes:{{.ProjectName}}","role":"operator"}}'
```

## Cursor CLI (optional)

When `factory.yaml` sets `harness: cursor`, install `agent` in `.devcontainer/Dockerfile` as user `dev` (`curl` must be in the image):

```bash
curl https://cursor.com/install -fsS | bash
```

Set `CURSOR_API_KEY` in `.env`, or mount an `agent login` directory. Example crew: Composer 2.5 (coder, standard) and Grok 4.7 (planner / escalation).

## 3. Verify Mechanical Safety (`factory doctor`)

```bash
factory doctor \
  --repo {{.Repo}} \
  --default-branch {{if .DefaultBranch}}{{.DefaultBranch}}{{else}}main{{end}} \
  --bot-token "$FACTORY_GITHUB_TOKEN" \
  --hermes-token "$HERMES_READONLY_GITHUB_TOKEN" \
  --checkout-path /path/to/ro-checkout
```

## 4. Persistent `ccache` Volume (`ccache_data`)

`docker-compose.yml` provisions a persistent named Docker volume `ccache_data` (`factory-{{.ProjectName}}-ccache`) mounted at `/cache/ccache` (`CCACHE_DIR`):

- **Fast incremental rebuilds:** Compiled object cache entries persist across ephemeral sandbox runs and sanitizer builds.
- **Secret isolation:** The `ccache_data` volume is strictly separate from `./state` (`/data`) and any host OAuth mounts (`/run/factory-oauth-ro`), so GitHub PATs and OAuth/API credentials never enter the shared build cache.
- **Dashboard isolation:** The `dashboard` service is bound only to `${FACTORY_VPN_BIND_ADDR:-127.0.0.1}:${FACTORY_DASHBOARD_PORT:-8081}` and receives no tokens or Docker socket access.

## 5. Deterministic Verification & `sanitizers` Check

`factory.yaml` configures:

- **Build:** `cmake -S . -B build -G Ninja -DCMAKE_EXPORT_COMPILE_COMMANDS=ON && cmake --build build`
- **Test:** `ctest --test-dir build --output-on-failure`
- **Lint:** `clang-tidy -p build`
- **Custom `sanitizers` check:** `cmake -S . -B build-san -G Ninja -DCMAKE_CXX_FLAGS="-fsanitize=address,undefined -fno-omit-frame-pointer" && cmake --build build-san && ctest --test-dir build-san --output-on-failure`
- **High-risk paths:** `CMakeLists.txt`, `**/*.cmake`, `**/security/**`, `**/crypto/**`, plus protected factory paths (`factory.yaml`, `factory.lock`, `.devcontainer/**`, `.factory/**`).

## 6. Start the Per-Project Compose Stack

```bash
mkdir -p ./state
docker compose up -d
curl -fsS "http://${FACTORY_BIND_ADDR}/api/v1/health"
curl -fsS "http://${FACTORY_BIND_ADDR}/api/v1/capacity"
```
