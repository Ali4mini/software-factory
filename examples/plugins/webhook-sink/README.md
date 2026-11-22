# webhook-sink (Reference External Notification Sink & Hook Plugin)

A reference external Go container plugin for Software Factory implementing the `sink` capability (`sink.notify`) and lifecycle hook subscriptions (`hook.emit` for `on_pr_opened`, `on_human_needed`, `on_run_finished`) over `api: "^1"` JSON-RPC 2.0.

It supports both:
- **HTTP JSON-RPC (`POST /rpc`, `GET /healthz`)**: Default in the container (`--listen :8080` or `FACTORY_PLUGIN_LISTEN=:8080`).
- **Stdio JSON-RPC (`--stdio`)**: Used when `--stdio` is passed or when `--listen` / `FACTORY_PLUGIN_LISTEN` are unset (e.g., `factory plugin test --bin`).

When `WEBHOOK_URL` is set, every `sink.notify` and `hook.emit` invocation sends an HTTP `POST` with a structured JSON payload (including a `text` field compatible with Slack and Telegram). When `WEBHOOK_URL` is unset, it operates cleanly in dry-run mode and acknowledges `{ok: true}`.

## Permissions

Declared in [`plugin.yaml`](./plugin.yaml):

- `network`: `["api.telegram.org", "hooks.slack.com"]` (add your custom webhook host when pinning in `factory.lock`)
- `secrets`: `["WEBHOOK_URL"]` (injected by the host only when granted)
- `filesystem`: `"none"`
- `hooks`: `["on_pr_opened", "on_human_needed", "on_run_finished"]`

## Webhook Setup (Slack / Telegram / Custom)

### Slack Incoming Webhook
1. Create an Incoming Webhook in Slack (`https://hooks.slack.com/services/...`).
2. Set the host secret `WEBHOOK_URL` to that URL and ensure `hooks.slack.com` is in `granted_permissions.network`.
3. Optionally set `WEBHOOK_FORMAT=slack` (payloads always include a top-level `text` string).

### Telegram Bot API
1. Point `WEBHOOK_URL` to `https://api.telegram.org/bot<BOT_TOKEN>/sendMessage`.
2. Set `TELEGRAM_CHAT_ID=<chat-id>` and `WEBHOOK_FORMAT=telegram` (includes `chat_id` and `text` in every JSON POST).
3. Ensure `api.telegram.org` is granted in `factory.lock`.

### Custom Webhook Endpoint
1. Add your webhook domain to `permissions.network` in `plugin.yaml` (and `granted_permissions.network` in `factory.lock`).
2. Set `WEBHOOK_URL=https://hooks.example.com/factory`.
3. Receive JSON payloads with `source`, `method`, `event_type`/`hook`, `run_id`, `summary`, `event`, `text`, and `timestamp`.

## Smoke Testing Locally (`factory plugin test`)

Validate the manifest directory directly:

```bash
factory plugin test examples/plugins/webhook-sink
```

Or compile a temporary binary and run full stdio RPC fixture testing (`plugin.manifest`, `plugin.health`, `hook.emit`):

```bash
CGO_ENABLED=0 go build -o /tmp/webhook-sink ./examples/plugins/webhook-sink
factory plugin test examples/plugins/webhook-sink --bin /tmp/webhook-sink
rm -f /tmp/webhook-sink
```

## Extracting & Installing

```bash
mkdir -p ../factory-plugin-webhook-sink
cp -r examples/plugins/webhook-sink/. ../factory-plugin-webhook-sink/
cd ../factory-plugin-webhook-sink
git init && git add . && git commit -m "feat: initial webhook-sink plugin" && git tag v1.0.0
```

Then install into a project:

```bash
factory plugin install https://github.com/<your-org>/factory-plugin-webhook-sink.git --ref v1.0.0
```
