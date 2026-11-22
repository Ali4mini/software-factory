# Phase 2 — External Docker Plugin Runtime, Lockfile Tooling & Dual MCP+CLI Tools Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Harden Plugin API v1 for external separate-repo Docker-container plugins with host-enforced permissions (`network`, `secrets`, `filesystem`), lockfile pinning (`factory plugin install/test`), dual `tool` exposure (MCP native + `factory-tool` sandbox CLI bridge), and reference external plugins (`open-code-review` adapter + notification sink).

**Architecture:** `internal/pluginhost/docker_runner.go` runs external plugins in their **own scoped Docker containers** (never inside the project's devcontainer), translating `plugin.yaml` permissions into Docker flags (`--network=none` or allowlisted egress proxy network, explicit scoped secret env vars, `:ro`/`:rw`/no workspace bind) and talking JSON-RPC 2.0 over attach stdio or container HTTP `/rpc`. `internal/mcpbridge` exposes `tool` plugins as an MCP HTTP/SSE endpoint wired into harness configs AND builds a thin static `factory-tool` binary mounted into the devcontainer.

**Tech Stack:** Go 1.24+, Docker Engine SDK, JSON-RPC 2.0, MCP (Model Context Protocol JSON-RPC), YAML lockfiles.

**Spec:** [docs/06-plugin-system.md](../../06-plugin-system.md), [docs/11-technical-contracts.md](../../11-technical-contracts.md)

## Global Constraints

- Strict `api: ^1` compatibility check at load time (no N-1 dual-major support).
- Multi-capability plugins (`provides: [source, sink, ...]`) are first-class.
- External plugins NEVER execute inside the project's devcontainer and NEVER receive ambient host secrets.
- A plugin requesting any permission (`network`, `secrets`, `filesystem`) not granted in `factory.lock` / `factory.yaml` MUST fail to load loudly before any run starts.
- Commit and push automatically after every completed task.

## Review Focus

1. **Plugin manifest asks for undeclared secret or escalated filesystem (`run-workspace-rw` when lockfile granted `run-workspace-ro`):** `VerifyPermissions` rejects plugin startup with exact mismatch error (pinned in Task 1).
2. **External plugin digest drift / tampered `plugin.yaml`:** Host verifies `manifest_sha256` and OCI `image_digest` against `factory.lock` at load time and refuses mismatched builds (pinned in Task 1).
3. **`network: []` plugin attempts outbound internet call:** Container launched with `NetworkMode: "none"`, guaranteeing zero network egress (pinned in Task 2).
4. **Harness without native MCP support (or shell script) needs a `tool` plugin:** `factory-tool <plugin> <tool> --json '{...}'` inside the devcontainer invokes the exact same MCP tool over the bridge socket (pinned in Task 3).
5. **External plugin hangs indefinitely or leaks containers after run end:** Per-RPC deadline + unconditional container cleanup on host shutdown/run finish (pinned in Task 2).

---

## File Structure

- `internal/pluginhost/permissions.go`, `internal/pluginhost/permissions_test.go` — Manifest vs. lockfile permission & digest/SHA-256 verification.
- `internal/pluginhost/docker_runner.go`, `internal/pluginhost/docker_runner_test.go` — Scoped external Docker container plugin transport (`jsonrpc-stdio` attach + `http`), strict Docker isolation flags, timeouts, cleanup.
- `internal/mcpbridge/bridge.go`, `internal/mcpbridge/bridge_test.go` — MCP server multiplexer for enabled `tool` plugins + per-run harness MCP config generator.
- `cmd/factory-tool/main.go`, `cmd/factory-tool/main_test.go` — Tiny static Go CLI shim mounted read-only into devcontainers (`/usr/local/bin/factory-tool`) calling `mcpbridge`.
- `cmd/factory/plugin.go`, `cmd/factory/plugin_test.go` — `factory plugin install`, `factory plugin update`, `factory plugin test <repo-or-dir>` (fixture run smoke harness).
- `examples/plugins/open-code-review/` (`plugin.yaml`, `Dockerfile`, `README.md`, entrypoint) & `examples/plugins/telegram-sink/` — Reference external plugin repos demonstrating multi-capability container packaging.

---

### Task 1: Manifest Verification, Permission Enforcement & Lockfile Tooling

**Files:**
- Create: `internal/pluginhost/permissions.go`
- Create: `cmd/factory/plugin.go`
- Test: `internal/pluginhost/permissions_test.go`
- Test: `cmd/factory/plugin_test.go`

**Interfaces:**
- Consumes: `config.Lockfile`, `config.LockedPlugin`, `pluginhost.Manifest`
- Produces: `pluginhost.VerifyAgainstLock(manifest Manifest, rawManifest []byte, lock config.LockedPlugin) error`, `pluginhost.CheckPermissions(requested, granted Permissions) error`, CLI `factory plugin install <git-url> [--ref <tag>]`, `factory plugin test <path>`.

- [ ] **Step 1: Write failing permission & lockfile verification tests**

```go
func TestCheckPermissions_RejectsUndeclaredSecretOrNetworkOrFSUpgrade(t *testing.T) // requesting rw when ro granted, extra secret, or extra host returns error (Review Focus #1)
func TestVerifyAgainstLock_RejectsManifestSHAOrDigestMismatch(t *testing.T)         // tampered manifest_sha256 fails loudly (Review Focus #2)
func TestVerifyAgainstLock_RejectsNonV1API(t *testing.T)
func TestPluginTestCLI_RunsFixtureLifecycleSmokeTest(t *testing.T)                  // runs plugin.manifest + plugin.health + sample hook/agent fixture
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/pluginhost/... ./cmd/factory/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `permissions.go` and `cmd/factory/plugin.go`**

Implement strict subset checks for `network`, `secrets`, and `filesystem` (`none < run-workspace-ro < run-workspace-rw`), SHA-256 manifest verification, and `factory plugin install` (clones repo at ref, computes commit + `manifest_sha256`, builds/resolves OCI image digest, updates `factory.lock`) + `factory plugin test`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/pluginhost/... ./cmd/factory/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/pluginhost/permissions.go internal/pluginhost/permissions_test.go cmd/factory/plugin.go cmd/factory/plugin_test.go
git commit -m "feat(pluginhost): add lockfile digest verification, permission checks, and plugin CLI"
git push
```

---

### Task 2: External Docker Container Plugin Runner

**Files:**
- Create: `internal/pluginhost/docker_runner.go`
- Modify: `internal/pluginhost/host.go` (wire external `runtime.type == "container"` plugins alongside built-in Go stdio binaries)
- Test: `internal/pluginhost/docker_runner_test.go`

**Interfaces:**
- Consumes: `sandbox.DockerAPI`, `config.LockedPlugin`, `pluginhost.Manifest`, `pluginhost.VerifyAgainstLock`
- Produces: `pluginhost.ContainerTransport`, `(*Host).RegisterExternal(locked config.LockedPlugin, resolvedSecrets map[string]string, workspaceDir string) error`.

- [ ] **Step 1: Write failing external container plugin runner tests**

```go
func TestDockerRunner_NetworkNoneWhenEmptyPermissions(t *testing.T)      // permissions.network=[] sets HostConfig.NetworkMode="none" (Review Focus #3)
func TestDockerRunner_InjectsOnlyDeclaredSecretsAndMountMode(t *testing.T) // verifies ambient host env stripped; only granted secrets injected; run-workspace-ro mounted :ro
func TestDockerRunner_CleansUpContainerOnTimeoutOrClose(t *testing.T)    // RPC timeout cancels and calls ContainerRemove(Force: true) (Review Focus #5)
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/pluginhost/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/pluginhost/docker_runner.go` and integrate into `host.go`**

Launch external plugin container pinned by `image_digest`, apply CPU/memory caps, enforce `NetworkMode: "none"` when `permissions.network` is empty (or dedicated egress-allowlist network when non-empty), inject only `granted_permissions.secrets`, support both `jsonrpc-stdio` (container attach streams) and `http` (`/rpc`), and always remove containers on `Close()`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/pluginhost/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/pluginhost/
git commit -m "feat(pluginhost): add scoped Docker container runner for external plugins"
git push
```

---

### Task 3: Dual `tool` Exposure (MCP Proxy + `factory-tool` Sandbox CLI Bridge)

**Files:**
- Create: `internal/mcpbridge/bridge.go`
- Create: `cmd/factory-tool/main.go`
- Modify: `internal/sandbox/docker.go` (mount read-only `factory-tool` binary + per-run MCP config file + Unix/bridge socket when `tool` plugins are enabled)
- Test: `internal/mcpbridge/bridge_test.go`
- Test: `cmd/factory-tool/main_test.go`

**Interfaces:**
- Consumes: `pluginhost.Host`, `harness.Invocation`
- Produces: `mcpbridge.Bridge`, `mcpbridge.NewBridge(host *pluginhost.Host) *Bridge`, `(*Bridge).StartForRun(ctx, runID string, toolPlugins []string) (RunBridgeHandle, error)` (`MCPConfigPath`, `SocketPath`, `Close()`), static binary `factory-tool` (`factory-tool list`, `factory-tool call <plugin> <tool> --json <payload>`).

- [ ] **Step 1: Write failing MCP bridge and `factory-tool` tests**

```go
func TestBridge_GeneratesHarnessMCPConfigAndRoutesToolCalls(t *testing.T) // generates valid MCP JSON config, forwards tools/list + tools/call to plugin, logs tool_called event
func TestFactoryToolCLI_InvokesSameToolOverBridgeSocket(t *testing.T)     // shell command `factory-tool call docs fetch --json '{"q":"x"}'` returns exact MCP tool JSON (Review Focus #4)
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/mcpbridge/... ./cmd/factory-tool/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/mcpbridge/bridge.go`, `cmd/factory-tool/main.go`, and sandbox mount wiring**

Expose per-run Unix socket (mounted into devcontainer) serving MCP JSON-RPC + simple REST/RPC endpoint for `factory-tool`, and write the harness's MCP config file referencing enabled `tool` plugins. Compile `factory-tool` into `deploy/Dockerfile`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/mcpbridge/... ./cmd/factory-tool/... ./internal/sandbox/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/mcpbridge/ cmd/factory-tool/ internal/sandbox/docker.go deploy/Dockerfile
git commit -m "feat(mcpbridge): add dual MCP + factory-tool CLI bridge for tool plugins"
git push
```

---

### Task 4: Reference External Plugins (`open-code-review` & Notification Sink)

**Files:**
- Create: `examples/plugins/open-code-review/plugin.yaml`, `examples/plugins/open-code-review/Dockerfile`, `examples/plugins/open-code-review/README.md`, `examples/plugins/open-code-review/entrypoint.sh`
- Create: `examples/plugins/webhook-sink/plugin.yaml`, `examples/plugins/webhook-sink/Dockerfile`, `examples/plugins/webhook-sink/README.md`, `examples/plugins/webhook-sink/main.go`
- Test: `examples/plugins/plugins_smoke_test.go`

**Interfaces:**
- Consumes: `factory plugin test` fixture contract, `plugin.yaml` v1 schema
- Produces: Two working reference external container plugins ready to be extracted to standalone repos (`open-code-review` reviewer in delegation mode; multi-hook `webhook-sink` for Telegram/Slack/custom webhooks).

- [ ] **Step 1: Write failing plugin smoke tests**

```go
func TestExamplePlugins_ManifestValidAndPassesFixtureTest(t *testing.T) // validates both plugin.yaml files parse cleanly, api=^1, permissions well-formed, and webhook-sink responds to plugin.manifest + hook.emit(on_pr_opened)
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./examples/plugins/... -v`
Expected: FAIL.

- [ ] **Step 3: Create the two reference external plugins**

Keep both minimal, well-documented, and runnable via `factory plugin test`.

- [ ] **Step 4: Run full test suite**

Run: `CGO_ENABLED=0 go test ./... -race`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add examples/plugins/
git commit -m "feat(phase2): add reference external container plugins (open-code-review, webhook-sink)"
git push
```

- [ ] **Step 6: Phase 2 Exit Test**

Push one external plugin to its own separate git repo, install it into the pilot project via `factory plugin install` (config PR updating `factory.yaml` + `factory.lock`), and verify it executes inside its own scoped Docker container during a real run without modifying the core.
