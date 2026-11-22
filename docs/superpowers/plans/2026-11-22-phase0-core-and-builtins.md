# Phase 0 — Go Core Skeleton & Built-in Plugins Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build the working Phase 0 Go factory core, SQLite WAL store, risk evaluator, Docker devcontainer runner, JSON-RPC `api: ^1` plugin host, Claude Code / Codex CLI harness adapters, built-in dogfooded Go plugins (`github`, `planner`, `coder`, `reviewer`, `release`), HTTP/CLI front end, and per-project Docker Compose template — passing the throwaway-repo exit test (non-risky auto-merges, risky holds for human merge).

**Architecture:** Single static Go binary (`CGO_ENABLED=0`) using pure-Go SQLite (`modernc.org/sqlite`) and Docker Engine SDK over `/var/run/docker.sock`. All built-in behaviors live in `plugins/` as standalone Go binaries speaking newline-delimited JSON-RPC 2.0 over stdio so the core dogfoods the exact public `api: ^1` plugin protocol. Git clone/push/PR/merge happen strictly outside the devcontainer.

**Tech Stack:** Go 1.24+, `modernc.org/sqlite`, `gopkg.in/yaml.v3`, `github.com/bmatcuk/doublestar/v4`, `github.com/docker/docker/client`, Docker Compose.

**Spec:** [docs/11-technical-contracts.md](../../11-technical-contracts.md), [docs/03-architecture.md](../../03-architecture.md), [docs/04-agents-and-models.md](../../04-agents-and-models.md), [docs/05-harness-and-rules.md](../../05-harness-and-rules.md), [docs/06-plugin-system.md](../../06-plugin-system.md)

## Global Constraints

- `go.mod` module path: `github.com/Ali4mini/software-factory`, compiled with `CGO_ENABLED=0`.
- Protected factory paths (`factory.yaml`, `factory.lock`, `.devcontainer/**`, `.factory/**`) are always classified `high` risk even if omitted from `factory.yaml`.
- `1 issue = 1 run = 1 PR`; duplicate triggers for an already-tracked issue number must be idempotent.
- GitHub bot token (`FACTORY_GITHUB_TOKEN`) and host secrets must never be passed into devcontainer env or mounts.
- Strict `api: ^1` check on every plugin manifest at startup; mismatch fails loudly before accepting runs.
- Commit and push automatically after every completed task.

## Review Focus

1. **Duplicate issue poll / double-enqueue race:** GitHub polling returns the same labeled issue across cycles or after restart → `CreateRun` enforces `UNIQUE(issue_number)` and skips active/finished issues cleanly (pinned in Task 2 & Task 6).
2. **OAuth read-only mount write failure inside devcontainer:** Claude Code / Codex CLI attempts to write session/lock files next to mounted RO credentials → sandbox copies mounted OAuth dir into container-local writable tmpfs before running CLI (pinned in Task 4).
3. **Config attempts to whitelist `factory.yaml` or omits protected paths:** `risk.Evaluate` always merges built-in `ProtectedFactoryPaths` so factory config/harness changes can never auto-merge (pinned in Task 3).
4. **Plugin crashes mid-RPC or emits non-JSON noise on stdout / incompatible `api: ^2`:** `pluginhost` rejects `api: ^2` at load time, returns typed error on EOF/timeout, and isolates stderr logs (pinned in Task 5).
5. **Coding loop exhausts tier 0, escalates to tier 1, and still fails (or hits blocking review findings):** State machine enforces exact `max_rounds_per_tier` across verify+review bounces, escalates tier index, and stops in `held_for_human` / `failed` without infinite loops (pinned in Task 8).

---

## File Structure

- `go.mod`, `go.sum` — Go module and pinned dependencies.
- `internal/config/config.go`, `internal/config/config_test.go` — `factory.yaml` & `factory.lock` structs, defaults, strict unknown-field YAML decoding, validation.
- `internal/store/migrations/001_init.sql`, `internal/store/store.go`, `internal/store/store_test.go` — SQLite WAL connection, embedded SQL migrations, CRUD for runs, steps, events, artifacts, poll state, runtime knobs.
- `internal/risk/risk.go`, `internal/risk/risk_test.go` — Deterministic `risk_policy` evaluator (`ProtectedFactoryPaths`, doublestar globs, labels, diff file/line counts, agent risk flag).
- `internal/sandbox/git.go`, `internal/sandbox/docker.go`, `internal/sandbox/verify.go`, `internal/sandbox/sandbox_test.go` — Host-side git clone/branch/push/diff, Docker Engine sibling devcontainer runner (caps, RO OAuth → tmpfs copy, zero secret env), and `build`/`test`/`lint`/custom verify runner.
- `internal/pluginhost/protocol.go`, `internal/pluginhost/host.go`, `internal/pluginhost/host_test.go` — JSON-RPC 2.0 stdio transport, `api: ^1` semver check, multi-capability registry, lifecycle hook dispatcher.
- `internal/harness/adapter.go`, `internal/harness/claude.go`, `internal/harness/codex.go`, `internal/harness/harness_test.go` — `Adapter` interface, Claude Code CLI & Codex CLI command builders (`--model`, prompt file, JSON output parsing).
- `plugins/github/main.go`, `plugins/github/client.go`, `plugins/github/github_test.go` — Built-in Go plugin (`provides: [source, sink]`) with outbound ETag polling, issue creation, comments, PR open/update, and auto-merge.
- `plugins/planner/main.go`, `plugins/coder/main.go`, `plugins/reviewer/main.go`, `plugins/release/main.go`, `plugins/agents_test.go` — Built-in 4-step crew Go plugins over JSON-RPC stdio.
- `internal/statemachine/engine.go`, `internal/statemachine/engine_test.go` — Checkpointed `spec → build → verify → review → release` engine, `waiting_human` pause/resume, child-issue splitting, tier escalation, and risk-based auto-merge.
- `internal/queue/scheduler.go`, `internal/queue/scheduler_test.go` — Single/bounded-concurrency queue worker, pause/resume, cancel.
- `internal/api/server.go`, `internal/api/server_test.go` — Minimal Phase 0 HTTP API (`/api/v1/health`, `/api/v1/submit`, `/api/v1/runs`, `/api/v1/runs/{id}`) with bearer-token actor auth.
- `cmd/factory/main.go`, `cmd/factory/main_test.go` — CLI (`factory serve`, `factory submit`, `factory status`, `factory version`).
- `deploy/Dockerfile`, `deploy/docker-compose.tmpl.yml` — Multi-stage static Go build (core + built-in plugin binaries) and per-project Compose template.

---

### Task 1: Go Module & `factory.yaml` / `factory.lock` Config Parser

**Files:**
- Create: `go.mod`
- Create: `internal/config/config.go`
- Test: `internal/config/config_test.go`

**Interfaces:**
- Consumes: none
- Produces: `config.Load(path string) (*config.Config, error)`, `config.LoadLock(path string) (*config.Lockfile, error)`, structs `Config`, `ProjectConfig`, `SandboxConfig`, `VerifyConfig`, `CrewConfig`, `RoleConfig`, `ModelTier`, `RiskPolicy`, `RetroConfig`, `PreemptionConfig`, `PluginDecl`, `Lockfile`, `LockedPlugin`.

- [ ] **Step 1: Initialize `go.mod` and write failing config tests**

Initialize `go.mod` for `github.com/Ali4mini/software-factory` (Go 1.24+) with `gopkg.in/yaml.v3`. Write `internal/config/config_test.go`:
```go
func TestLoadConfig_DefaultsAndValidation(t *testing.T) // verifies api_version=v1, default max_rounds_per_tier=2, optional verify.build allowed, missing verify.test/lint fails, unknown YAML field fails
func TestLoadConfig_InvalidMergeMethod(t *testing.T)   // verifies merge_method not in squash|merge|rebase returns error
func TestLoadLock_ValidatesPinnedDigests(t *testing.T) // verifies api=^1, commit, image_digest, manifest_sha256 parsed and missing digest fails
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/config/... -v`
Expected: FAIL (undefined `config.Load` / `config.LoadLock`).

- [ ] **Step 3: Implement `internal/config/config.go`**

Implement `Load(path string) (*Config, error)` using `yaml.NewDecoder` with `KnownFields(true)`, apply defaults from [docs/11-technical-contracts.md](../../11-technical-contracts.md#L56-L135), validate required fields (`project.name`, `project.repo`, `verify.test`, `verify.lint`, non-empty `tiers` for enabled roles, valid durations, `merge_method` in `squash|merge|rebase`), and implement `LoadLock(path string) (*Lockfile, error)`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/config/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add go.mod go.sum internal/config/
git commit -m "feat(config): add factory.yaml and factory.lock v1 parser and validator"
git push
```

---

### Task 2: SQLite WAL Event Log & State Store

**Files:**
- Create: `internal/store/migrations/001_init.sql`
- Create: `internal/store/store.go`
- Test: `internal/store/store_test.go`

**Interfaces:**
- Consumes: none
- Produces: `store.Open(dbPath string) (*store.Store, error)`, `(*Store).Close() error`, `CreateRun(ctx, Run) error`, `GetRun(ctx, id string) (*Run, error)`, `GetRunByIssue(ctx, issueNum int) (*Run, error)`, `ListRuns(ctx, RunFilter) ([]Run, error)`, `UpdateRun(ctx, Run) error`, `SaveStep(ctx, Step) error`, `ListSteps(ctx, runID string) ([]Step, error)`, `AppendEvent(ctx, Event) (int64, error)`, `ListEvents(ctx, runID string, afterID int64) ([]Event, error)`, `SaveArtifact(ctx, Artifact) error`, `ListArtifacts(ctx, runID string) ([]Artifact, error)`, `GetPollState(ctx, source string) (*PollState, error)`, `SavePollState(ctx, PollState) error`, `GetKnob(ctx, key string) (*Knob, error)`, `SetKnob(ctx, Knob) error`, `ListKnobs(ctx) ([]Knob, error)`, sentinel error `ErrDuplicateIssue`.

- [ ] **Step 1: Write failing store tests**

Add `modernc.org/sqlite` to `go.mod`. Write `internal/store/store_test.go`:
```go
func TestStore_RunLifecycleAndIdempotentIssue(t *testing.T) // verifies WAL mode active, CreateRun succeeds once, duplicate issue_number returns ErrDuplicateIssue (Review Focus #1)
func TestStore_StepCheckpointsEventsAndArtifacts(t *testing.T) // verifies SaveStep/ListSteps order, AppendEvent/ListEvents with actor_type+actor_id and afterID cursor, SaveArtifact/ListArtifacts
func TestStore_PollStateAndKnobs(t *testing.T) // verifies ETag round-trip and runtime_knobs upsert
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/... -v`
Expected: FAIL (undefined `store.Open`).

- [ ] **Step 3: Implement embedded SQL migration and `internal/store/store.go`**

Place exact SQL schema from [docs/11-technical-contracts.md](../../11-technical-contracts.md#L166-L263) into `internal/store/migrations/001_init.sql` using `//go:embed migrations/*.sql`. Open SQLite with `PRAGMA journal_mode=WAL`, `PRAGMA foreign_keys=ON`, `PRAGMA busy_timeout=5000`, `SetMaxOpenConns(1)` for serialized writes, apply idempotent schema migrations, and implement all CRUD methods mapping unique constraint violation on `runs.issue_number` to `ErrDuplicateIssue`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add go.mod go.sum internal/store/
git commit -m "feat(store): add SQLite WAL state store, migrations, and event log"
git push
```

---

### Task 3: Risk Policy Evaluator

**Files:**
- Create: `internal/risk/risk.go`
- Test: `internal/risk/risk_test.go`

**Interfaces:**
- Consumes: `config.RiskPolicy`
- Produces: `risk.ProtectedFactoryPaths` (`[]string{"factory.yaml", "factory.lock", ".devcontainer/**", ".factory/**"}`), `risk.Evaluate(policy config.RiskPolicy, in risk.EvalInput) risk.EvalResult` (`EvalInput{ChangedFiles []string, IssueLabels []string, LinesChanged int, AgentRiskFlag bool, AgentRiskReason string}`, `EvalResult{Level string, Reasons []string}`).

- [ ] **Step 1: Write failing risk evaluation tests**

Add `github.com/bmatcuk/doublestar/v4` to `go.mod`. Write `internal/risk/risk_test.go`:
```go
func TestEvaluate_NonRiskyReturnsLow(t *testing.T) // ordinary src/app.ts change, no risky labels, under thresholds -> Level="low", Reasons empty
func TestEvaluate_ProtectedFactoryPathsAlwaysHigh(t *testing.T) // even with empty policy.Paths, touching factory.yaml, factory.lock, .devcontainer/Dockerfile, or .factory/rules.md -> Level="high" (Review Focus #3)
func TestEvaluate_GlobsLabelsThresholdsAndAgentFlag(t *testing.T) // verifies migrations/001.sql glob, "security" label, max_files_changed=25, max_lines_changed=800, honor_agent_risk_flag=true
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/risk/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/risk/risk.go`**

Implement `Evaluate(policy config.RiskPolicy, in EvalInput) EvalResult` normalizing paths to forward slashes, always checking `ProtectedFactoryPaths` first, then `policy.Paths` via `doublestar.Match`, case-insensitive `policy.Labels`, `MaxFilesChanged`/`MaxLinesChanged` when > 0, and `HonorAgentRiskFlag`. Return `Level: "high"` whenever `len(Reasons) > 0`, else `"low"`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/risk/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add go.mod go.sum internal/risk/
git commit -m "feat(risk): add deterministic risk_policy evaluator with protected factory paths"
git push
```

---

### Task 4: Sandbox Runner (Host Git + Sibling Devcontainer + Verify Contract)

**Files:**
- Create: `internal/sandbox/git.go`
- Create: `internal/sandbox/docker.go`
- Create: `internal/sandbox/verify.go`
- Test: `internal/sandbox/sandbox_test.go`

**Interfaces:**
- Consumes: `config.SandboxConfig`, `config.VerifyConfig`
- Produces: `sandbox.DockerAPI` (minimal interface wrapping Docker container create/start/wait/logs/remove/list), `sandbox.Runner`, `sandbox.NewRunner(docker DockerAPI, cfg config.SandboxConfig, baseWorkDir string) *Runner`, `(*Runner).PrepareWorkspace(ctx, runID, repoHTTPS, baseBranch, branch, token string) (string, error)`, `(*Runner).DiffStats(ctx, workspaceDir, baseBranch string) (files []string, lines int, patch string, err error)`, `(*Runner).PushBranch(ctx, workspaceDir, branch, token string) error`, `(*Runner).RunInSandbox(ctx, req ExecRequest) (ExecResult, error)`, `(*Runner).RunVerify(ctx, runID, workspaceDir string, verify config.VerifyConfig) (VerifyReport, error)`, `(*Runner).CleanupRun(ctx, runID string) error`.

- [ ] **Step 1: Write failing sandbox tests with fake `DockerAPI` and local bare git repo**

Add `github.com/docker/docker/client` (and `api/types/container`) to `go.mod`. Write `internal/sandbox/sandbox_test.go`:
```go
func TestGit_PrepareDiffAndPush_NoTokenInRemoteURL(t *testing.T) // uses temp bare git repo; verifies branch created, DiffStats returns changed files+lines+patch, and .git/config never stores the PAT on disk
func TestDocker_RunInSandbox_EnforcesCapsNoSecretsAndOAuthTmpfsCopy(t *testing.T) // fake DockerAPI asserts NanoCPUs, Memory, BlkioWeight, labels factory.project/factory.run, zero FACTORY_GITHUB_TOKEN in Env, RO OAuth mount copied to writable /tmp/oauth-copy (Review Focus #2), and container removed on exit
func TestVerify_BuildOptionalAndCustomChecksRunInOrder(t *testing.T) // empty verify.build skipped cleanly; test, lint, and custom checks execute in order and short-circuit/report failing check name + output
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/sandbox/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `git.go`, `docker.go`, and `verify.go`**

- `git.go`: Pass GitHub PAT via transient `GIT_ASKPASS` helper script (deleted immediately after command) or `-c http.extraheader=...` on command invocation so `.git/config` inside the workspace never contains credentials.
- `docker.go`: Create sibling container with `HostConfig{NanoCPUs, Memory, BlkioWeight, Binds}`, strip all `FACTORY_*` / `GITHUB_*` env vars, mount RO OAuth dir to `/run/factory-oauth-ro:ro` when configured and prepend shell wrapper copying it to writable `/tmp/factory-oauth` (`HOME=/tmp/factory-home`), enforce `step_timeout`, capture stdout/stderr, and unconditionally `ContainerRemove(Force: true)` in `defer`.
- `verify.go`: Execute `build` (skip when empty), `test`, `lint`, and `custom[]` via `RunInSandbox`, returning structured `VerifyReport{Passed bool, Checks []CheckResult}`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/sandbox/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add go.mod go.sum internal/sandbox/
git commit -m "feat(sandbox): add host-side git, Docker devcontainer runner, and verify contract"
git push
```

---

### Task 5: JSON-RPC 2.0 `api: ^1` Plugin Host (Built-in Stdio Runtime)

**Files:**
- Create: `internal/pluginhost/protocol.go`
- Create: `internal/pluginhost/host.go`
- Test: `internal/pluginhost/host_test.go`

**Interfaces:**
- Consumes: none
- Produces: `pluginhost.Manifest`, `pluginhost.Capability`, `pluginhost.RPCRequest`, `pluginhost.RPCResponse`, `pluginhost.Host`, `pluginhost.NewHost() *Host`, `(*Host).RegisterBuiltin(name, binPath string, env []string)`, `(*Host).Start(ctx) error`, `(*Host).Call(ctx, pluginName, method string, params, out any) error`, `(*Host).EmitHook(ctx, hook string, event any) error`, `(*Host).PluginsWithCapability(kind string) []string`, `(*Host).Health(ctx) map[string]HealthStatus`, `(*Host).Close() error`.

- [ ] **Step 1: Write failing plugin host tests**

Write `internal/pluginhost/host_test.go` using a Go test-helper subprocess (`TestHelperProcess`) pretending to be a plugin:
```go
func TestHost_HandshakeAndMultiCapabilityDispatch(t *testing.T) // verifies plugin.manifest accepted for api="^1", multi-capability [source, sink] indexed, RPC call returns typed result, EmitHook routes only to plugins declaring that hook
func TestHost_RejectsIncompatibleAPIMajor(t *testing.T)         // plugin returning api="^2" causes Start() to fail loudly (Review Focus #4)
func TestHost_HandlesPluginCrashAndStderrIsolation(t *testing.T) // plugin writing logs to stderr and exiting mid-call returns clean error without deadlocking (Review Focus #4)
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/pluginhost/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `protocol.go` and `host.go`**

Implement newline-delimited JSON-RPC 2.0 request/response framing with per-plugin mutex/correlation IDs, `checkAPIv1(api string) error`, stderr pipe to `slog`, context cancellation/timeout, and graceful shutdown in `Close()`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/pluginhost/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/pluginhost/
git commit -m "feat(pluginhost): add JSON-RPC 2.0 stdio plugin host with strict api:^1 validation"
git push
```

---

### Task 6: Harness Adapters (Claude Code & Codex CLI OAuth)

**Files:**
- Create: `internal/harness/adapter.go`
- Create: `internal/harness/claude.go`
- Create: `internal/harness/codex.go`
- Test: `internal/harness/harness_test.go`

**Interfaces:**
- Consumes: none
- Produces: `harness.Invocation{PromptFile, Model, WorkDir, MCPConfigPath string, MaxTurns int}`, `harness.Result{Output string, TokensIn, TokensOut int, CostUSD float64}`, `harness.Adapter` interface (`Name() string`, `BuildCommand(inv Invocation) ([]string, error)`, `ParseOutput(stdout, stderr []byte) (Result, error)`), `harness.Registry` (`NewDefaultRegistry()`, `Get(name string) (Adapter, error)`).

- [ ] **Step 1: Write failing harness adapter tests**

Write `internal/harness/harness_test.go`:
```go
func TestClaudeAdapter_BuildCommandAndParseJSON(t *testing.T) // asserts --print, --output-format json, --model <model>, --mcp-config when set, and parses usage tokens + result text
func TestCodexAdapter_BuildCommandAndParseOutput(t *testing.T) // asserts codex exec --model <model> --json and parses output + usage
func TestRegistry_UnknownHarnessReturnsError(t *testing.T)
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/harness/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `adapter.go`, `claude.go`, and `codex.go`**

Implement `Adapter`, `Registry`, `ClaudeCodeAdapter`, and `CodexAdapter` with pure command generation and defensive JSON/JSONL output parsing (gracefully falling back to raw text if CLI output is non-JSON).

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/harness/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/harness/
git commit -m "feat(harness): add Adapter interface with Claude Code and Codex CLI adapters"
git push
```

---

### Task 7: Built-in GitHub Plugin (`plugins/github`)

**Files:**
- Create: `plugins/github/client.go`
- Create: `plugins/github/main.go`
- Test: `plugins/github/github_test.go`

**Interfaces:**
- Consumes: `internal/pluginhost` JSON-RPC 2.0 protocol types
- Produces: standalone Go binary `factory-plugin-github` (`provides: [source, sink]`, `api: ^1`) implementing `plugin.manifest`, `plugin.health`, `source.poll` (outbound ETag polling for labeled issues + human reply comments on `waiting_human` issues), `source.create_issue`, `sink.post_comment`, `github.open_pr`, `github.merge_pr`, `github.add_label`.

- [ ] **Step 1: Write failing GitHub plugin tests against `httptest.NewServer`**

Write `plugins/github/github_test.go`:
```go
func TestClient_PollUsesETagAndHandles304(t *testing.T)       // first call stores ETag and returns labeled issues; second call sends If-None-Match, gets 304, returns empty events without error
func TestClient_CreateIssueCommentOpenAndAutoMergePR(t *testing.T) // verifies exact GitHub REST payloads, Bearer bot PAT header, squash merge method, and label assignment
func TestPluginRPC_ManifestAndPollOverStdio(t *testing.T)      // exercises real JSON-RPC stdio loop with pluginhost
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./plugins/github/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `plugins/github/client.go` and `plugins/github/main.go`**

Implement `GitHubClient` (injectable `BaseURL` for tests, `FACTORY_GITHUB_TOKEN` auth, `If-None-Match` ETag handling, 304 Not Modified fast-path, issue/comment/PR/merge/label calls) and JSON-RPC 2.0 stdio server in `main.go`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./plugins/github/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add plugins/github/
git commit -m "feat(plugins/github): add built-in Go GitHub source+sink plugin with ETag polling"
git push
```

---

### Task 8: Built-in Crew Agent Plugins (`planner`, `coder`, `reviewer`, `release`)

**Files:**
- Create: `internal/pluginhost/sdk.go` (shared Go stdio RPC server helper for built-in plugins)
- Create: `plugins/planner/main.go`
- Create: `plugins/coder/main.go`
- Create: `plugins/reviewer/main.go`
- Create: `plugins/release/main.go`
- Test: `plugins/agents_test.go`

**Interfaces:**
- Consumes: `internal/pluginhost`, `internal/harness`, `internal/risk`
- Produces: 4 standalone Go plugin binaries (`factory-plugin-planner`, `factory-plugin-coder`, `factory-plugin-reviewer`, `factory-plugin-release`), all speaking `api: ^1` JSON-RPC stdio (`plugin.manifest`, `plugin.health`, `agent.run`), returning structured `AgentRunResult` (`status`, `summary`, `spec_markdown`, `risk_flag`, `risk_reason`, `questions`, `child_issues`, `blocking_findings`, `usage`).

- [ ] **Step 1: Write failing tests for all 4 agent plugins**

Write `plugins/agents_test.go`:
```go
func TestPlanner_ParsesSpecWaitingHumanAndChildIssues(t *testing.T) // tests 3 planner outcomes: clean spec -> done; questions -> waiting_human; oversized -> child_issues[]
func TestCoder_BuildsPromptWithSpecRulesAndPriorFailure(t *testing.T) // verifies verify/review error feedback injected on round > 1
func TestReviewer_ParsesBlockingVsNonBlockingFindings(t *testing.T) // blocking finding -> status="failed" + blocking_findings; clean -> status="done"; risk escalation -> risk_flag=true
func TestRelease_FormatsPRBodyWithEvidenceAndRiskSummary(t *testing.T)
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./plugins/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/pluginhost/sdk.go` and the 4 built-in agent plugins**

Keep prompts structured with strict JSON output blocks (`<<<FACTORY_JSON>>> ... <<<END_FACTORY_JSON>>>`) so agent responses parse deterministically across any harness (Claude Code, Codex, OpenCode, Pi).

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/pluginhost/... ./plugins/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/pluginhost/sdk.go plugins/
git commit -m "feat(plugins): add built-in planner, coder, reviewer, and release Go plugins"
git push
```

---

### Task 9: Checkpointed Run State Machine & Queue Scheduler

**Files:**
- Create: `internal/statemachine/engine.go`
- Create: `internal/queue/scheduler.go`
- Test: `internal/statemachine/engine_test.go`
- Test: `internal/queue/scheduler_test.go`

**Interfaces:**
- Consumes: `internal/config`, `internal/store`, `internal/risk`, `internal/sandbox`, `internal/pluginhost`, `internal/harness`
- Produces: `statemachine.Engine`, `statemachine.NewEngine(deps EngineDeps) *Engine`, `(*Engine).ExecuteRun(ctx, runID string) error`, `(*Engine).ResumeWaitingHuman(ctx, runID, answer, actorID string) error`, `queue.Scheduler`, `queue.NewScheduler(...) *Scheduler`, `(*Scheduler).Start(ctx) error`, `(*Scheduler).Pause(actorID string)`, `(*Scheduler).Resume(actorID string)`, `(*Scheduler).CancelRun(ctx, runID, actorID string) error`.

- [ ] **Step 1: Write failing state machine and queue tests**

Write `internal/statemachine/engine_test.go` and `internal/queue/scheduler_test.go`:
```go
func TestEngine_NonRiskyRunAutoMergesAfterVerifyAndReview(t *testing.T)     // spec -> build -> verify(pass) -> review(pass) -> risk(low) -> release auto-merges -> status="merged"
func TestEngine_RiskyRunHoldsForHumanMerge(t *testing.T)                   // diff touches migrations/001.sql -> risk(high) -> PR opened with risky_label -> status="held_for_human", merge NOT called
func TestEngine_WaitingHumanPausesFreesSandboxAndResumes(t *testing.T)     // planner returns questions -> CleanupRun called -> status="waiting_human" -> ResumeWaitingHuman continues from spec without re-creating issue
func TestEngine_PlannerSplitsOversizedIssueIntoChildIssues(t *testing.T)   // planner returns 2 child_issues -> source.create_issue called twice -> parent run marked done
func TestEngine_BoundedLoopEscalatesTierAndStops(t *testing.T)             // tier 0 fails 2 rounds (verify + review bounce), escalates to tier 1, fails 2 rounds -> stops cleanly with status="failed" (Review Focus #5)
func TestEngine_ResumesFromLastCompletedStepCheckpoint(t *testing.T)       // pre-seeded completed spec step is skipped on resume after preemption
func TestScheduler_PauseResumeAndCancel(t *testing.T)
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/statemachine/... ./internal/queue/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/statemachine/engine.go` and `internal/queue/scheduler.go`**

Implement step-checkpointed transitions persisting every `Step`, `Event`, and `Artifact` to SQLite, calling `pluginhost.EmitHook` at all 5 lifecycle hooks, and guaranteeing `sandbox.CleanupRun` on every terminal/paused/cancelled exit path.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/statemachine/... ./internal/queue/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/statemachine/ internal/queue/
git commit -m "feat(statemachine,queue): add checkpointed run engine, tier escalation, and scheduler"
git push
```

---

### Task 10: Core HTTP API, CLI (`serve`/`submit`/`status`) & Docker Compose Packaging

**Files:**
- Create: `internal/api/server.go`
- Create: `cmd/factory/main.go`
- Create: `deploy/Dockerfile`
- Create: `deploy/docker-compose.tmpl.yml`
- Test: `internal/api/server_test.go`
- Test: `cmd/factory/main_test.go`

**Interfaces:**
- Consumes: `internal/config`, `internal/store`, `internal/queue`, `internal/pluginhost`
- Produces: `api.NewServer(deps ServerDeps) *api.Server`, CLI subcommands `factory serve --config <path>`, `factory submit --title ... --body ...`, `factory status [run-id]`, `factory version`, plus `deploy/Dockerfile` and `deploy/docker-compose.tmpl.yml`.

- [ ] **Step 1: Write failing API and CLI tests**

Write `internal/api/server_test.go` and `cmd/factory/main_test.go`:
```go
func TestAPI_SubmitCreatesBackingGitHubIssueAndEnqueuesRun(t *testing.T) // POST /api/v1/submit with valid Bearer token calls github source.create_issue, inserts run, logs actor_id
func TestAPI_MutatingEndpointsRejectMissingOrInvalidToken(t *testing.T)  // returns 401 Unauthorized
func TestAPI_HealthRunsAndRunDetail(t *testing.T)
func TestCLI_VersionAndSubmitFlags(t *testing.T)
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/api/... ./cmd/factory/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/api/server.go`, `cmd/factory/main.go`, `deploy/Dockerfile`, and `deploy/docker-compose.tmpl.yml`**

Build multi-stage `deploy/Dockerfile` compiling `CGO_ENABLED=0` static binaries (`factory` + `factory-plugin-{github,planner,coder,reviewer,release}`) into minimal `alpine:3.21` (with `git` + `ca-certificates` for host-side git operations). Create `deploy/docker-compose.tmpl.yml` per [docs/11-technical-contracts.md](../../11-technical-contracts.md#L334-L351).

- [ ] **Step 4: Run full Phase 0 test suite & static binary build verification**

Run: `CGO_ENABLED=0 go test ./... -race` and `CGO_ENABLED=0 go build ./cmd/factory ./plugins/...`
Expected: All tests PASS and all 6 static binaries build cleanly.

- [ ] **Step 5: Commit and push**

```bash
git add internal/api/ cmd/factory/ deploy/
git commit -m "feat(phase0): add HTTP API, factory CLI, and Docker Compose packaging"
git push
```

- [ ] **Step 6: Phase 0 Exit Test Verification (Manual/Throwaway Repo Smoke Test)**

Stamp `deploy/docker-compose.tmpl.yml` against a throwaway GitHub test repo with a repo-scoped bot PAT:
1. Label a trivial non-risky issue (`factory`) → verify draft/PR opens, verify + agent review pass, PR **auto-merges**, issue closes.
2. Label a risky issue (touching `factory.yaml` or a configured risky path) → verify PR opens with `factory:needs-human` label and **does not auto-merge**.
