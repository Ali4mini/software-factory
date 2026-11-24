# Software Factory — {{.ProjectName}}

Stamped project factory for **{{.Repo}}** (default branch: `{{if .DefaultBranch}}{{.DefaultBranch}}{{else}}main{{end}}`).

> **Agent CLI note:** Install your chosen harness CLI inside `.devcontainer/Dockerfile` before building the sandbox image (e.g. `npm install -g @openai/codex`, `npm install -g @anthropic-ai/claude-code`, or for `harness: antigravity`: `curl -fsSL https://antigravity.google/cli/install.sh | bash` and add `/home/dev/.local/bin` to `PATH`).

## 1. Configure Secrets & Environment

Create a `.env` file alongside `docker-compose.yml` (never commit secrets):

```bash
# Repo-scoped fine-grained GitHub PAT for the dedicated factory bot account
FACTORY_GITHUB_TOKEN=github_pat_...
FACTORY_GITHUB_BOT_LOGIN=factory-bot-{{.ProjectName}}

# Host address published for the core API. The process inside the container
# always listens on 8080, and the dashboard nginx upstream stays core:8080.
# FACTORY_CORE_PORT is that host port when FACTORY_BIND_ADDR is unset.
# A second factory on this machine must use a different host port. 8080/8081
# are only the defaults for a single stack.
FACTORY_BIND_ADDR=10.x.x.x:{{if .CorePort}}{{.CorePort}}{{else}}8080{{end}}
FACTORY_CORE_PORT={{if .CorePort}}{{.CorePort}}{{else}}8080{{end}}

# Operator & remote Hermes Bearer tokens mapped to audit actor IDs
FACTORY_OPERATORS_JSON='{"<vpn-op-token>":{"actor_id":"alireza","role":"operator"},"<hermes-token>":{"actor_id":"hermes:{{.ProjectName}}","role":"operator"}}'
```

## 2. Verify Mechanical Safety (`factory doctor`)

Before starting the stack or connecting a remote Hermes front door, verify:

- Bot PAT has pull/push access on `{{.Repo}}`
- Branch protection is enabled on `{{if .DefaultBranch}}{{.DefaultBranch}}{{else}}main{{end}}`
- Any Hermes GitHub token is strictly read-only
- Any local Hermes repo checkout is mounted read-only

```bash
factory doctor \
  --repo {{.Repo}} \
  --default-branch {{if .DefaultBranch}}{{.DefaultBranch}}{{else}}main{{end}} \
  --bot-token "$FACTORY_GITHUB_TOKEN" \
  --hermes-token "$HERMES_READONLY_GITHUB_TOKEN" \
  --checkout-path /path/to/ro-checkout
```

## 3. Start the Per-Project Compose Stack

```bash
mkdir -p ./state
docker compose up -d
curl -fsS "http://${FACTORY_BIND_ADDR}/api/v1/health"
curl -fsS "http://${FACTORY_BIND_ADDR}/api/v1/capacity"
```

## 4. Remote Hermes Front Door (Over VPN)

Configure your remote Hermes profile to submit tasks and stream progress without direct repo write access:

```bash
export FACTORY_API_URL="http://10.x.x.x:{{if .CorePort}}{{.CorePort}}{{else}}8080{{end}}"
export FACTORY_TOKEN="<hermes-token>"

RUN_ID=$(factory submit --title "Add feature" --body "..." --json | jq -r '.run_id')
factory watch "$RUN_ID"
```
