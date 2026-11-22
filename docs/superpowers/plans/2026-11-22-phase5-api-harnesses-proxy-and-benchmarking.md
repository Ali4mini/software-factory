# Phase 5+ — API Harnesses, LLM Secret Proxy, Multi-Stack Stamps & Per-Agent Benchmarking Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Expand the factory beyond the Phase 1 web-app pilot by adding API-backed harness adapters (OpenCode, Pi, direct OpenAI/Anthropic-compatible APIs), a factory-side HTTP LLM secret/egress proxy (removing even LLM credentials from inside devcontainers), Android and C/C++ project stamp templates, an empirical **per-agent model benchmarking** suite (`factory bench`), and optional later modules (read-only agency overview + `linear`/`internal-chat`/`hermes-delegation` plugin scaffolds).

**Architecture:** `internal/llmproxy` runs inside the Go core container on a per-run scoped token, forwarding only allowlisted LLM provider endpoints while injecting real API keys on the host side, enforcing per-run token/spend budgets, and recording exact token/USD usage into SQLite. `internal/harness` adds `opencode`, `pi`, and direct `api` adapters routed through `llmproxy`. `internal/bench` replays historical runs from SQLite + git commits in disposable sandboxes to benchmark candidate `(harness, model)` pairs with role-specific scoring (coder: verify pass rate + rounds + latency + cost; reviewer: precision/recall against known regressions & reverts; planner: spec completeness & downstream pass rate; retro: actionable cluster quality).

**Tech Stack:** Go 1.24+, `net/http/httputil.ReverseProxy`, SQLite WAL, Docker Compose, Android SDK & C/C++ sanitizer devcontainer templates.

**Spec:** [docs/04-agents-and-models.md](../../04-agents-and-models.md#model-policy--empirical-benchmarking), [docs/03-architecture.md](../../03-architecture.md#sandbox--secret-boundary), [docs/10-roadmap.md](../../10-roadmap.md), [docs/11-technical-contracts.md](../../11-technical-contracts.md)

## Global Constraints

- LLM proxy injects real API keys **outside** the devcontainer; devcontainers only receive a short-lived ephemeral per-run proxy bearer token that is revoked immediately when the run ends.
- Per-agent benchmarking replays historical tasks in isolated read-only/throwaway sandboxes and NEVER pushes branches, comments on issues, or opens PRs on GitHub.
- Agency overview is strictly **read-only** by construction (holds read-only tokens; zero mutating endpoints or UI actions).
- Commit and push automatically after every completed task.

## Review Focus

1. **Compromised agent inside devcontainer attempts to use proxy to reach arbitrary URLs (SSRF):** `llmproxy` only proxies fixed path-prefixed provider upstream hosts (Anthropic, OpenAI, OpenRouter, DeepSeek) — never arbitrary `Host` headers or open forward-proxying (pinned in Task 1).
2. **Stale/replayed per-run proxy token after run finishes or exceeds dollar/token budget:** Token is invalidated on run completion and proxy returns `429 Budget Exceeded` once `max_cost_usd` or `max_tokens` is crossed (pinned in Task 1).
3. **Benchmark replay accidentally triggers real GitHub API calls or modifies live workspace:** `bench.Runner` uses a null/recording sink and isolated temp worktrees cloned from the historical base commit SHA (pinned in Task 4).
4. **Android / C++ devcontainer builds are slow without build caching:** Stamp templates configure persistent named cache volumes (Gradle cache for Android, ccache for C/C++) mounted cleanly without leaking secrets (pinned in Task 3).
5. **Agency overview has one unreachable project factory:** Aggregator times out per-factory cleanly and marks that factory `offline` without breaking the rest of the overview (pinned in Task 5).

---

## File Structure

- `internal/llmproxy/proxy.go`, `internal/llmproxy/proxy_test.go` — Scoped per-run reverse proxy for LLM providers, key injection, token/USD accounting, budget enforcement, token revocation.
- `internal/harness/opencode.go`, `internal/harness/pi.go`, `internal/harness/harness_phase5_test.go` — OpenCode & Pi CLI harness adapters wired to `llmproxy` base URLs.
- `deploy/stamps/android/` (`factory.yaml`, `.devcontainer/Dockerfile`, `docker-compose.yml`, `README.md`) — Android stamp template (baked SDK + Gradle cache volume + unit test & lint verify).
- `deploy/stamps/cpp/` (`factory.yaml`, `.devcontainer/Dockerfile`, `docker-compose.yml`, `README.md`) — Low-level C/C++ stamp template (clang/gcc, ASan/UBSan sanitizers, ccache volume, custom sanitizer verify check).
- `internal/bench/runner.go`, `internal/bench/scorers.go`, `internal/bench/bench_test.go`, `cmd/factory/bench.go` — Empirical per-agent model benchmarking (`factory bench --role coder|reviewer|planner --models ... --last 20`) + `benchmark_runs` persistence.
- `cmd/factory-overview/main.go`, `internal/overview/aggregator.go`, `internal/overview/aggregator_test.go` — Standalone read-only agency overview aggregator over private VPN.
- `examples/plugins/linear/`, `examples/plugins/internal-chat/`, `examples/plugins/hermes-delegation/` — Spec-aligned scaffolds for future multi-capability / delegation plugins.

---

### Task 1: Factory-Side HTTP LLM Secret & Egress Proxy (`internal/llmproxy`)

**Files:**
- Create: `internal/llmproxy/proxy.go`
- Modify: `internal/sandbox/docker.go` (optional proxy mode injecting ephemeral `FACTORY_LLM_TOKEN` + provider base URLs instead of raw OAuth/API keys)
- Test: `internal/llmproxy/proxy_test.go`

**Interfaces:**
- Consumes: `config.Config`, `store.Store`
- Produces: `llmproxy.Proxy`, `llmproxy.NewProxy(providers map[string]ProviderConfig) *Proxy`, `(*Proxy).IssueRunToken(runID string, budget Budget) (token string, revoke func())`, `(*Proxy).Usage(runID string) UsageStats`, `(*Proxy).Handler() http.Handler`.

- [ ] **Step 1: Write failing LLM proxy security, budget, and accounting tests**

```go
func TestProxy_InjectsRealAPIKeyAndBlocksSSRF(t *testing.T)          // routes /v1/anthropic/* -> real upstream with injected key; rejects unknown provider paths or Host spoofing with 403 (Review Focus #1)
func TestProxy_RevokedTokenAndBudgetCapReturnErrors(t *testing.T)    // revoked token returns 401; crossing max_tokens/max_cost_usd returns 429 (Review Focus #2)
func TestProxy_ParsesResponseUsageIntoRunStats(t *testing.T)         // extracts input/output tokens from upstream JSON response
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/llmproxy/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/llmproxy/proxy.go` and wire optional proxy env into `sandbox/docker.go`**

Implement strict fixed-prefix upstream routing (`/anthropic/`, `/openai/`, `/openrouter/`, `/deepseek/`), constant-time per-run token lookup, real key injection on outbound request headers, streaming-safe usage capture, and immediate revocation on run exit.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/llmproxy/... ./internal/sandbox/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/llmproxy/ internal/sandbox/docker.go
git commit -m "feat(llmproxy): add scoped per-run LLM secret proxy with budget caps and SSRF protection"
git push
```

---

### Task 2: API-Backed Harness Adapters (`opencode`, `pi`) & Cheap-First Escalation

**Files:**
- Create: `internal/harness/opencode.go`
- Create: `internal/harness/pi.go`
- Modify: `internal/harness/adapter.go` (register `opencode` and `pi` in `NewDefaultRegistry()`)
- Test: `internal/harness/harness_phase5_test.go`

**Interfaces:**
- Consumes: `harness.Adapter`, `llmproxy.Proxy`
- Produces: `harness.OpenCodeAdapter`, `harness.PiAdapter` supporting cheap-first API models (e.g. DeepSeek-class) escalating to frontier models (e.g. Opus/Codex) across heterogeneous harnesses per tier in `factory.yaml`.

- [ ] **Step 1: Write failing adapter and cross-harness tier escalation tests**

```go
func TestOpenCodeAndPiAdapters_BuildCommandWithProxyBaseURL(t *testing.T) // verifies model flag, non-interactive mode, proxy base URL wiring, and usage parsing
func TestEngine_EscalatesFromCheapAPITierToFrontierHarnessTier(t *testing.T) // tier 0 uses opencode+deepseek, tier 1 escalates to claude-code+opus
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/harness/... ./internal/statemachine/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `opencode.go`, `pi.go`, and per-tier optional `harness` override in `config.ModelTier`**

Allow each tier in `factory.yaml` to optionally specify its own `harness` (defaulting to role-level `harness`), enabling cheap API tier 0 → subscription/frontier tier 1 seamlessly.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/harness/... ./internal/config/... ./internal/statemachine/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/harness/ internal/config/ internal/statemachine/
git commit -m "feat(harness): add OpenCode and Pi adapters with per-tier harness escalation"
git push
```

---

### Task 3: Multi-Stack Project Stamp Templates (Android & Low-Level C/C++)

**Files:**
- Create: `deploy/stamps/android/factory.yaml`, `deploy/stamps/android/.devcontainer/Dockerfile`, `deploy/stamps/android/docker-compose.yml`, `deploy/stamps/android/README.md`
- Create: `deploy/stamps/cpp/factory.yaml`, `deploy/stamps/cpp/.devcontainer/Dockerfile`, `deploy/stamps/cpp/docker-compose.yml`, `deploy/stamps/cpp/README.md`
- Modify: `cmd/factory/stamp.go` (support `--template web|android|cpp`)
- Test: `cmd/factory/stamp_multistack_test.go`

**Interfaces:**
- Consumes: `config.Load`, `cmd/factory/stamp.go`
- Produces: Validated Android and C/C++ project stamp templates with cache volumes (Gradle cache / ccache) and stack-specific custom verify checks (Android lint, ASan/UBSan sanitizers).

- [ ] **Step 1: Write failing multi-stack stamp validation tests**

```go
func TestStamp_AndroidAndCppTemplatesProduceValidConfigsAndCacheVolumes(t *testing.T) // stamped factory.yaml passes config.Load(); Compose declares gradle/ccache volumes; cpp includes sanitizer custom check (Review Focus #4)
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./cmd/factory/... -v`
Expected: FAIL.

- [ ] **Step 3: Create Android and C/C++ stamp templates and wire into `stamp.go`**

- Android: OpenJDK + Android SDK cmdline-tools + Gradle cache volume; verify = `./gradlew assembleDebug`, `./gradlew testDebugUnitTest`, `./gradlew lintDebug`.
- C/C++: clang/gcc + cmake/ninja + ccache volume; verify = cmake build, ctest, clang-tidy + custom `sanitizers` (ASan/UBSan) check.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./cmd/factory/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add deploy/stamps/android/ deploy/stamps/cpp/ cmd/factory/
git commit -m "feat(stamps): add Android and C/C++ multi-stack onboarding stamp templates"
git push
```

---

### Task 4: Empirical Per-Agent Model Benchmarking Suite (`factory bench`)

**Files:**
- Create: `internal/store/benchmark.go`
- Create: `internal/bench/scorers.go`
- Create: `internal/bench/runner.go`
- Create: `cmd/factory/bench.go`
- Test: `internal/bench/bench_test.go`

**Interfaces:**
- Consumes: `store.Store` (`runs`, `steps`, `artifacts`, `benchmark_runs`), `sandbox.Runner`, `harness.Registry`
- Produces: `(*store.Store).SaveBenchmarkRun(ctx, BenchmarkRun) error`, `(*store.Store).ListBenchmarkRuns(ctx, role string) ([]BenchmarkRun, error)`, role-specific scorers (`ScoreCoder`, `ScoreReviewer`, `ScorePlanner`, `ScoreRetro`), `bench.Runner`, CLI `factory bench --role <role> --candidates <harness:model,...> --last <N>`.

- [ ] **Step 1: Write failing per-agent benchmarking tests**

```go
func TestScorers_RoleSpecificMetricsDifferByAgentRole(t *testing.T)         // coder scores verify pass + rounds + latency + cost; reviewer scores precision/recall against known blocking/reverted PRs; planner scores spec validity
func TestBenchRunner_ReplaysOfflineWithZeroGitHubSideEffects(t *testing.T)  // replays historical run in throwaway sandbox using null sink, persists BenchmarkRun rows, never calls GitHub push/PR/comment (Review Focus #3)
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/bench/... ./internal/store/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/store/benchmark.go`, `internal/bench/scorers.go`, `internal/bench/runner.go`, and `cmd/factory/bench.go`**

Render a clean comparison table per role (pass rate, average rounds, median latency, token/USD cost, composite score) and persist every result to `benchmark_runs` so the dashboard/retro can read historical model evaluations.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/bench/... ./internal/store/... ./cmd/factory/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/store/benchmark.go internal/bench/ cmd/factory/bench.go
git commit -m "feat(bench): add empirical per-agent model benchmarking suite (factory bench)"
git push
```

---

### Task 5: Optional Later Modules — Read-Only Agency Overview & Future Plugin Scaffolds

**Files:**
- Create: `internal/overview/aggregator.go`
- Create: `cmd/factory-overview/main.go`
- Create: `examples/plugins/linear/plugin.yaml`, `examples/plugins/linear/README.md`
- Create: `examples/plugins/internal-chat/plugin.yaml`, `examples/plugins/internal-chat/README.md`
- Create: `examples/plugins/hermes-delegation/plugin.yaml`, `examples/plugins/hermes-delegation/README.md`
- Test: `internal/overview/aggregator_test.go`

**Interfaces:**
- Consumes: Each project factory's read-only `/api/v1/runs`, `/api/v1/capacity`, `/api/v1/retro` endpoints over private VPN
- Produces: Standalone read-only `factory-overview` binary aggregating agency-wide summaries with zero mutating endpoints, plus validated `plugin.yaml` scaffolds for `linear` (`[source, sink]`), `internal-chat` (`[source, sink]`), and `hermes-delegation` (`[tool, agent]`).

- [ ] **Step 1: Write failing overview aggregator and scaffold manifest tests**

```go
func TestOverview_AggregatesMultipleFactoriesAndIsolatesOfflineOnes(t *testing.T) // 1 healthy + 1 timed-out factory returns partial summary with offline badge and zero error crash (Review Focus #5)
func TestOverview_ExposesZeroMutatingRoutes(t *testing.T)                         // POST/PUT/PATCH/DELETE return 405 Method Not Allowed
func TestFuturePluginScaffolds_ManifestsValidAPIv1(t *testing.T)
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/overview/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `aggregator.go`, `cmd/factory-overview/main.go`, and the 3 future plugin scaffolds**

Ensure `factory-overview` holds only read-only viewer tokens and never exposes any control path into individual project factories (P7).

- [ ] **Step 4: Run full project test suite**

Run: `CGO_ENABLED=0 go test ./... -race`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/overview/ cmd/factory-overview/ examples/plugins/
git commit -m "feat(phase5+): add read-only agency overview aggregator and future plugin scaffolds"
git push
```

- [ ] **Step 6: Phase 5+ Exit Test**

Stamp a second and third project (Android + C/C++), run an API-backed cheap→frontier run routed through `llmproxy` (verifying zero real API keys inside the devcontainer), run `factory bench --role coder` across two candidate models on historical pilot runs, and verify `factory-overview` aggregates all active project factories read-only over the private VPN.
