# hermes-delegation (Scaffold — Optional NATS/Hermes Delegation Tool & Reviewer Agent)

A spec-aligned `api: "^1"` external plugin scaffold for optional task delegation to remote Hermes workers over an internal NATS mesh (`tool` + `agent` with `role: reviewer`).

> **Status:** Planned scaffold (`plugin.yaml` validated against `pluginhost.ParseManifestYAML` / `ValidateManifest`). Per Principle P1, this plugin is strictly optional and never required for core factory operation.

## Capabilities

- `tool`: Exposed via MCP (and `factory-tool hermes-delegation ...` fallback) so agents can delegate isolated long-running analysis or verification subtasks.
- `agent` (`role: reviewer`): Implements `agent.run` to dispatch read-only diff/code reviews to a remote Hermes reviewer profile and return structured `<<<FACTORY_JSON>>>` findings.

## Permissions

Declared in [`plugin.yaml`](./plugin.yaml):

- `network`: `["nats.internal.example"]`
- `secrets`: `["HERMES_NATS_TOKEN"]`
- `filesystem`: `"run-workspace-ro"` (strictly read-only workspace mount)
- `hooks`: `[]`

## Validate Manifest Locally

```bash
factory plugin test examples/plugins/hermes-delegation
```

## Example `factory.yaml` Snippet

```yaml
plugins:
  - name: hermes-delegation
    source: https://github.com/<your-org>/factory-plugin-hermes-delegation.git
    config:
      nats_subject: hermes.tasks.delegate
      timeout: 10m
```
