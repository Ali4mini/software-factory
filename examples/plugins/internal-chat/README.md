# internal-chat (Scaffold — Bidirectional Team Chat Source & Sink Plugin)

A spec-aligned `api: "^1"` external plugin scaffold for bidirectional team chat integration (`source` + `sink`) and lifecycle hook notifications.

> **Status:** Planned scaffold (`plugin.yaml` validated against `pluginhost.ParseManifestYAML` / `ValidateManifest`). Replace `chat.internal.example` in `permissions.network` and `factory.lock` with your private chat server hostname when deploying.

## Capabilities

- `source`: Implements `source.poll` so mentions/commands in a team channel (for example `@factory ...`) can trigger runs or relay human clarification answers.
- `sink`: Implements `sink.notify`, `sink.post_comment`, and `hook.emit` to deliver thread updates on PR opening, human-needed gates, and run completion.

## Permissions

Declared in [`plugin.yaml`](./plugin.yaml):

- `network`: `["chat.internal.example"]`
- `secrets`: `["INTERNAL_CHAT_TOKEN"]`
- `filesystem`: `"none"`
- `hooks`: `["on_pr_opened", "on_human_needed", "on_run_finished"]`

## Validate Manifest Locally

```bash
factory plugin test examples/plugins/internal-chat
```

## Example `factory.yaml` Snippet

```yaml
plugins:
  - name: internal-chat
    source: https://github.com/<your-org>/factory-plugin-internal-chat.git
    config:
      channel_id: engineering
      bot_mention: "@factory"
      reply_in_thread: true
```
