# linear (Scaffold — Multi-Capability Source & Sink Plugin)

A spec-aligned `api: "^1"` external plugin scaffold for integrating Linear issues as Software Factory triggers (`source`) and status/comment updates (`sink`).

> **Status:** Planned scaffold (`plugin.yaml` validated against `pluginhost.ParseManifestYAML` / `ValidateManifest`). Implement the container entrypoint against the JSON-RPC 2.0 HTTP contract (`POST /rpc`, `GET /healthz`) when onboarding Linear workflows.

## Capabilities

- `source`: Implements `source.poll` and `source.create_issue` against Linear's GraphQL API (`api.linear.app`) using ETag/cursor pagination.
- `sink`: Implements `sink.post_comment`, `sink.notify`, and `hook.emit` to mirror PR links, human-needed escalations, and completion summaries back onto the originating Linear issue.

## Permissions

Declared in [`plugin.yaml`](./plugin.yaml):

- `network`: `["api.linear.app"]`
- `secrets`: `["LINEAR_API_KEY"]` (injected by host only when granted in `factory.lock`)
- `filesystem`: `"none"` (no workspace access required)
- `hooks`: `["on_pr_opened", "on_human_needed", "on_run_finished"]`

## Validate Manifest Locally

```bash
factory plugin test examples/plugins/linear
```

## Example `factory.yaml` Snippet

```yaml
plugins:
  - name: linear
    source: https://github.com/<your-org>/factory-plugin-linear.git
    config:
      team_key: ENG
      trigger_label: factory
      sync_comments: true
```
