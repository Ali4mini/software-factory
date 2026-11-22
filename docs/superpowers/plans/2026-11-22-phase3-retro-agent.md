# Phase 3 — Retro Agent (Self-Improvement Loop) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build the dedicated `retro` agent (`plugins/retro`) that analyzes past runs in the SQLite event log, clusters recurring failures/retries/rejections, opens human-reviewed fix PRs strictly against its own project repo (`factory.yaml`, rules, verify scripts, templates), files issues on the shared core repo for shared core bugs, and runs both on a configurable schedule and on demand (`factory retro run`).

**Architecture:** `internal/retro/analyzer.go` extracts deterministic failure/retry/revert clusters from SQLite (`events`, `steps`, `runs`, `artifacts`) and filters out one-offs below `retro.min_occurrences` and patterns already acted upon in `retro_actions`. `plugins/retro` invokes the configured harness/model to classify each recurring cluster as `project_pr` (local config/rules/verify fix), `project_issue` (ambiguous local issue), or `core_issue` (bug in shared core repo). `internal/retro/executor.go` enforces the weekly PR cap (`retro.max_prs_per_week`), guarantees every retro PR passes verify checks and is marked `risk_level="high"` (never auto-merged), and routes `core_issue` filings cleanly without giving the project factory push access to the core repo.

**Tech Stack:** Go 1.24+, SQLite WAL queries, lightweight cron expression evaluator, JSON-RPC 2.0 built-in Go plugin.

**Spec:** [docs/04-agents-and-models.md](../../04-agents-and-models.md#the-retro-agent), [docs/08-decisions.md](../../08-decisions.md) (D17), [docs/11-technical-contracts.md](../../11-technical-contracts.md)

## Global Constraints

- **Strict per-project PR scope (D17):** Retro may open PRs **only on its own project repo**; shared core bugs are filed as **issues** on `retro.core_repo`, never core PRs.
- **No auto-merge for Retro PRs:** Because `factory.yaml`, `factory.lock`, `.devcontainer/**`, and `.factory/**` are protected risky paths (Task 3 of Phase 0), every retro PR is `high` risk and requires human review & merge.
- **Weekly PR cap & recurrence filter:** Never exceed `max_prs_per_week` (overridable within bounds via runtime knob `retro_max_prs_per_week`); ignore patterns with fewer than `min_occurrences` runs.
- **Off the hot path:** Retro runs on a configurable cron schedule AND via manual `factory retro run` / `POST /api/v1/retro/run`; it never blocks a normal task run.
- Commit and push automatically after every completed task.

## Review Focus

1. **Same recurring pattern triggers duplicate PRs every week:** Deduplicate by `pattern_hash` recorded in `retro_actions` (skip if an open PR/issue already exists for that pattern) (pinned in Task 1).
2. **Retro LLM hallucinates a PR targeting `retro.core_repo`:** Executor enforces in Go code that `core_repo` only ever receives `create_issue`, never branch push or PR creation (pinned in Task 2).
3. **Retro PR somehow touches only a non-protected file (e.g. a test helper) and tries to auto-merge:** Executor forces `AutoMerge: false` and `risky_label` unconditionally on all retro-originated PRs (pinned in Task 2).
4. **Weekly PR cap hit mid-batch:** Remaining clusters downgrade cleanly to `project_issue` (or defer to next window) and emit `retro_cap_reached` event instead of failing the whole scan (pinned in Task 2).
5. **Prose rule violated repeatedly (P2):** Analyzer surfaces repeated rule-violation clusters explicitly so the retro prompt prefers proposing a deterministic verify/lint check over adding more prose (pinned in Task 1).

---

## File Structure

- `internal/store/retro.go`, `internal/store/retro_test.go` — SQLite queries for retro input window (recent failures, retry loops, review bounces, human rejections/reverts), `RecordRetroAction`, `HasRecentRetroAction(patternHash)`, `CountRetroPRsSince(since)`.
- `internal/retro/analyzer.go`, `internal/retro/analyzer_test.go` — Deterministic failure/retry clustering, `pattern_hash` computation, `min_occurrences` filtering, prose-rule-violation signal extraction.
- `plugins/retro/main.go`, `plugins/retro/retro_test.go` — Built-in Go plugin (`provides: [agent/retro]`, `api: ^1`) classifying clusters into `project_pr` | `project_issue` | `core_issue` with patch proposals.
- `internal/retro/executor.go`, `internal/retro/scheduler.go`, `internal/retro/executor_test.go` — Weekly PR cap enforcement, verify-gated project PR creation (always `AutoMerge=false`), core-repo issue filing, cron scheduler + manual trigger.
- `cmd/factory/retro.go`, `internal/api/retro.go`, `internal/api/retro_test.go` — `factory retro run`, `factory retro status`, `GET /api/v1/retro`, `POST /api/v1/retro/run`.

---

### Task 1: Event-Log Retro Queries & Deterministic Pattern Clusterer

**Files:**
- Create: `internal/store/retro.go`
- Create: `internal/retro/analyzer.go`
- Test: `internal/store/retro_test.go`
- Test: `internal/retro/analyzer_test.go`

**Interfaces:**
- Consumes: `store.Store` (`runs`, `steps`, `events`, `artifacts`, `retro_actions`)
- Produces: `(*store.Store).RecordRetroAction(ctx, RetroAction) error`, `(*store.Store).HasRetroAction(ctx, patternHash string) (bool, error)`, `(*store.Store).CountRetroPRsSince(ctx, since time.Time) (int, error)`, `(*store.Store).ListRetroActions(ctx, limit int) ([]RetroAction, error)`, `retro.Cluster{PatternHash, Category, Signature string, Occurrences int, RunIDs []string, SampleLogs []string}`, `retro.Analyze(ctx, st *store.Store, window time.Duration, minOccurrences int) ([]retro.Cluster, error)`.

- [ ] **Step 1: Write failing retro store and clusterer tests**

```go
func TestAnalyze_FiltersBelowMinOccurrencesAndDeduplicatesActedPatterns(t *testing.T) // 2 occurrences ignored when min=3; 3 occurrences clustered; already-recorded pattern_hash skipped (Review Focus #1)
func TestAnalyze_SurfacesRepeatedProseRuleAndVerifyFailures(t *testing.T)             // clusters identical verify check failures and repeated review rule findings with deterministic pattern_hash (Review Focus #5)
func TestStore_CountRetroPRsSinceOnlyCountsProjectPRs(t *testing.T)                   // issues do not consume weekly PR cap
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/... ./internal/retro/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/store/retro.go` and `internal/retro/analyzer.go`**

Normalize failing verify/review signatures (stripping line numbers/timestamps/run IDs), compute SHA-256 `pattern_hash`, group runs by signature, filter `< minOccurrences` and existing `retro_actions`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/... ./internal/retro/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/store/retro.go internal/store/retro_test.go internal/retro/analyzer.go internal/retro/analyzer_test.go
git commit -m "feat(retro): add SQLite retro queries and deterministic failure pattern clusterer"
git push
```

---

### Task 2: Built-in `plugins/retro` & Guardrailed Executor (Project PRs / Core Issues / Weekly Cap)

**Files:**
- Create: `plugins/retro/main.go`
- Create: `internal/retro/executor.go`
- Test: `plugins/retro/retro_test.go`
- Test: `internal/retro/executor_test.go`

**Interfaces:**
- Consumes: `internal/pluginhost`, `internal/sandbox`, `internal/retro.Cluster`, `config.RetroConfig`, `store.Store`
- Produces: standalone Go plugin binary `factory-plugin-retro`, `retro.Executor`, `retro.NewExecutor(deps ExecutorDeps) *Executor`, `(*Executor).RunRetro(ctx, triggerActor string, mode string) (RetroSummary, error)` (`mode: "scan" | "apply"`).

- [ ] **Step 1: Write failing retro plugin and executor guardrail tests**

```go
func TestExecutor_ProjectPROpenedNeverAutoMergedAndPassesVerify(t *testing.T) // even on non-protected file, retro PR forces AutoMerge=false + risky_label (Review Focus #3)
func TestExecutor_CoreBugFilesIssueOnlyNeverPR(t *testing.T)                 // core_issue calls core repo create_issue, never push/PR even if LLM proposes a core diff (Review Focus #2)
func TestExecutor_WeeklyPRCapDowngradesOverflowAndEmitsEvent(t *testing.T)   // when CountRetroPRsSince >= max_prs_per_week (or knob override), skips PR creation, files issue / logs retro_cap_reached (Review Focus #4)
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./plugins/retro/... ./internal/retro/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `plugins/retro/main.go` and `internal/retro/executor.go`**

Ensure `plugins/retro` encodes Principle P2 in its prompt (prefer deterministic verify/lint checks first, template fixes second, prose rules last). Enforce weekly PR cap, sandbox verify gate before pushing any retro PR, mandatory `AutoMerge=false`, and issue-only routing to `retro.core_repo`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./plugins/retro/... ./internal/retro/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add plugins/retro/ internal/retro/executor.go internal/retro/executor_test.go deploy/Dockerfile
git commit -m "feat(retro): add built-in retro plugin and guardrailed project-PR / core-issue executor"
git push
```

---

### Task 3: Cron Scheduler, Manual Trigger (`factory retro run`) & Retro API Endpoints

**Files:**
- Create: `internal/retro/scheduler.go`
- Create: `internal/api/retro.go`
- Create: `cmd/factory/retro.go`
- Modify: `internal/api/server.go` (mount `GET /api/v1/retro` and `POST /api/v1/retro/run`)
- Modify: `cmd/factory/main.go` (wire `retro` scheduler into `factory serve` and add `retro` subcommand)
- Test: `internal/retro/scheduler_test.go`, `internal/api/retro_test.go`

**Interfaces:**
- Consumes: `retro.Executor`, `config.RetroConfig`, `store.Store`
- Produces: `retro.Scheduler` (`Start(ctx)` running `scan_cron` and `pr_cron`), `GET /api/v1/retro`, `POST /api/v1/retro/run`, CLI `factory retro run [--scan-only]` and `factory retro status`.

- [ ] **Step 1: Write failing scheduler and API tests**

```go
func TestScheduler_Evaluates5FieldCronAndTriggersExecutor(t *testing.T) // verifies standard 5-field cron matching with injectable clock
func TestAPI_RetroStatusAndManualTriggerLogsActor(t *testing.T)         // POST /api/v1/retro/run requires auth, triggers RunRetro with operator actor_id, GET /api/v1/retro returns actions + cap remaining
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/retro/... ./internal/api/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `scheduler.go`, `internal/api/retro.go`, and `cmd/factory/retro.go`**

Implement clean 5-field cron matcher (no heavy dependency needed), wire into `factory serve` off the hot path (respecting `preemption.ShouldAdmit()` so retro also yields to CI!), and expose CLI + HTTP endpoints.

- [ ] **Step 4: Run full test suite**

Run: `CGO_ENABLED=0 go test ./... -race`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/retro/ internal/api/ cmd/factory/
git commit -m "feat(phase3): add retro cron scheduler, manual trigger CLI, and /api/v1/retro endpoints"
git push
```

- [ ] **Step 6: Phase 3 Exit Test**

Trigger `factory retro run` against the pilot project's accumulated event log, inspect the generated retro PR on the pilot repo (confirming it is labeled risky and not auto-merged), and review & merge the first real improvement PR as a human.
