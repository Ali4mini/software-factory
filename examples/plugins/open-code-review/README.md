# open-code-review (Reference External Reviewer Plugin)

A reference external container plugin for Software Factory implementing the `agent` (`role: reviewer`) capability over `api: "^1"` JSON-RPC 2.0 (`jsonrpc-stdio` by default, or HTTP `POST /rpc` when `--http` or `PORT` is set).

It runs in **delegation mode**: `agent.run` prepares structured review prompts for the host's configured coding/review harness (`mode: "prepare"`) and parses `<<<FACTORY_JSON>>>` review results into blocking findings, warnings, and risk flags (`mode: "parse"`).

## Permissions

Declared in [`plugin.yaml`](./plugin.yaml):

- `network`: `["api.github.com"]`
- `secrets`: `["REVIEW_API_KEY"]`
- `filesystem`: `"run-workspace-ro"` (read-only workspace mount)
- `hooks`: `[]`

## Smoke Testing Locally (`factory plugin test`)

Validate the manifest and run the JSON-RPC stdio fixture lifecycle without Docker:

```bash
factory plugin test examples/plugins/open-code-review
```

This checks:
1. `plugin.yaml` parses cleanly and passes `api: "^1"` and permission schema validation.
2. `entrypoint.sh` responds to `plugin.manifest`, `plugin.health`, and `agent.run`.

## Extracting to a Standalone Git Repository

To publish `open-code-review` as an independent external plugin repository:

```bash
# Option A: Copy into a fresh repository
mkdir -p ../factory-plugin-open-code-review
cp -r examples/plugins/open-code-review/. ../factory-plugin-open-code-review/
cd ../factory-plugin-open-code-review
git init
git add .
git commit -m "feat: initial open-code-review factory plugin"
git tag v1.0.0
git remote add origin https://github.com/<your-org>/factory-plugin-open-code-review.git
git push -u origin main --tags

# Option B: Or build and push the container image
docker build -t ghcr.io/<your-org>/factory-plugin-open-code-review:1.0.0 .
docker push ghcr.io/<your-org>/factory-plugin-open-code-review:1.0.0
```

## Installing into a Project (`factory plugin install`)

From a project repository that has a `factory.yaml`:

```bash
factory plugin install https://github.com/<your-org>/factory-plugin-open-code-review.git --ref v1.0.0
```

Then configure the reviewer role in `factory.yaml`:

```yaml
crew:
  reviewer:
    plugin: open-code-review
    harness: claude-code
    tiers:
      - { model: claude-sonnet-4-6 }

plugins:
  - name: open-code-review
    source: https://github.com/<your-org>/factory-plugin-open-code-review.git
    config:
      mode: delegation
      max_comments: 20
```

Commit `factory.yaml` and the generated `factory.lock` via a config PR.

## Container HTTP Mode (Optional)

To run the container in HTTP JSON-RPC mode (`POST /rpc` and `GET /healthz`):

```bash
docker build -t open-code-review:local examples/plugins/open-code-review
docker run --rm -p 8080:8080 -e PORT=8080 open-code-review:local
```
