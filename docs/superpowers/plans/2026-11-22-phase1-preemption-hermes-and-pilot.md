# Phase 1 — Tenant Preemption, Remote Hermes Front Door & Pilot Onboarding Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add host/CI-aware tenant preemption with step-checkpointed kill-and-requeue, complete the remote Hermes front-door CLI/enforcement tooling (`factory submit`, `factory watch`, `factory doctor`, `factory stamp`), and create the web-app pilot stamp kit ready for two weeks of real production traffic on the Iran server.

**Architecture:** `internal/preemption` polls Linux host load (`/proc/loadavg`), free RAM (`/proc/meminfo`), CI lockfiles, and running CI processes (`/proc/*/cmdline`) via an injectable `SystemProbe`. When pressure or CI is detected, `queue.Scheduler` pauses admission, cancels the active run's context (which destroys the devcontainer immediately via `sandbox.CleanupRun`), marks the run `preempted`, and requeues it from the last completed step checkpoint. Remote Hermes profiles talk to `/api/v1/submit` and `/api/v1/events/stream` over the private VPN using a dedicated `hermes:<project>` bearer token.

**Tech Stack:** Go 1.24+, Linux `/proc` probes, SSE streaming (`net/http`), Docker Compose.

**Spec:** [docs/03-architecture.md](../../03-architecture.md), [docs/10-roadmap.md](../../10-roadmap.md), [docs/11-technical-contracts.md](../../11-technical-contracts.md)

## Global Constraints

- Zero runtime dependency on Hermes or NATS (P1): if Hermes is offline, the factory continues polling GitHub and processing runs normally.
- Preemption must free **both CPU and RAM** immediately by destroying the active devcontainer, while preserving the workspace volume and completed step checkpoints.
- Hermes enforcement is mechanical (read-only GitHub credentials, GitHub branch protection, read-only local checkout); `factory doctor` verifies these mechanically rather than trusting prompts.
- Iran server routes outbound traffic transparently at host level — zero proxy-injection hacks in Compose/sandboxes.
- Commit and push automatically after every completed task.

## Review Focus

1. **Preemption flaps every 10s under noisy load:** Monitor must support hysteresis/cooldown (e.g. require N consecutive idle checks before resuming admission) so runs don't thrash (pinned in Task 1).
2. **Preempted run loses uncommitted edits or corrupts git branch state:** On resume from `build` checkpoint, sandbox cleans/resets dirty partial work safely while preserving completed `spec` artifact (pinned in Task 2).
3. **Orphaned devcontainers after hard `SIGKILL` / host reboot:** On `factory serve` startup, core sweeps lingering Docker containers matching `factory.project=<name>` and marks orphaned `running` DB rows as `preempted` so they cleanly resume (pinned in Task 2).
4. **Hermes profile accidentally given a write-capable GitHub token:** `factory doctor --hermes-token <tok>` probes GitHub repo permissions API and FAILS loudly if `permissions.push == true` (pinned in Task 3).
5. **Remote `factory watch` disconnects over flaky VPN:** CLI auto-reconnects SSE stream using `Last-Event-ID` without dropping events (pinned in Task 3).

---

## File Structure

- `internal/preemption/probe.go`, `internal/preemption/monitor.go`, `internal/preemption/monitor_test.go` — Linux `/proc` + lockfile probe, load/RAM/CI evaluator with cooldown hysteresis, watch loop.
- `internal/queue/preemption.go`, `internal/queue/preemption_test.go` — Preemption wiring into `queue.Scheduler`, startup orphan container sweep, requeue from last checkpoint.
- `internal/api/sse.go`, `internal/api/sse_test.go` — `/api/v1/events/stream` SSE broker with `Last-Event-ID` replay from SQLite.
- `internal/hermes/doctor.go`, `internal/hermes/doctor_test.go` — Mechanical verification (`factory doctor`) checking GitHub bot PAT scope, branch protection, Hermes RO GitHub token, and local checkout RO permissions.
- `cmd/factory/watch.go`, `cmd/factory/stamp.go`, `cmd/factory/doctor.go`, `cmd/factory/phase1_test.go` — Remote CLI commands for Hermes profiles and project stamping.
- `deploy/stamps/web/factory.yaml`, `deploy/stamps/web/docker-compose.yml`, `deploy/stamps/web/README.md` — Pilot web-app stamp template.

---

### Task 1: Host/CI Preemption Monitor with Hysteresis

**Files:**
- Create: `internal/preemption/probe.go`
- Create: `internal/preemption/monitor.go`
- Test: `internal/preemption/monitor_test.go`

**Interfaces:**
- Consumes: `config.PreemptionConfig`
- Produces: `preemption.SystemProbe` interface (`LoadAvgRatio() (float64, error)`, `FreeMemMB() (int64, error)`, `ActiveCIProcess(patterns []string) (string, bool)`, `AnyLockFileExists(paths []string) (string, bool)`), `preemption.LinuxProbe`, `preemption.Monitor`, `preemption.NewMonitor(cfg config.PreemptionConfig, probe SystemProbe) *Monitor`, `(*Monitor).Status() CapacityStatus`, `(*Monitor).ShouldAdmit() (bool, string)`, `(*Monitor).Watch(ctx, onPreempt func(reason string))`.

- [ ] **Step 1: Write failing preemption monitor tests**

Write `internal/preemption/monitor_test.go`:
```go
func TestMonitor_TriggersOnCIProcessLockFileLoadOrLowRAM(t *testing.T) // verifies each of the 4 preemption signals blocks ShouldAdmit and invokes onPreempt with clear reason
func TestMonitor_CooldownHysteresisPreventsFlapping(t *testing.T)      // after preemption, requires 3 consecutive healthy polls before ShouldAdmit returns true (Review Focus #1)
func TestLinuxProbe_ParsesProcLoadAndMeminfo(t *testing.T)             // unit tests /proc parser against fixture files
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/preemption/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `probe.go` and `monitor.go`**

Implement `LinuxProbe` reading `/proc/loadavg`, `/proc/meminfo` (`MemAvailable`), `os.Stat` for `ci_lock_files`, and `/proc/*/cmdline` matching `ci_process_patterns`. Implement `Monitor` with atomic `CapacityStatus` and 3-cycle healthy cooldown before re-enabling admission.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/preemption/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/preemption/
git commit -m "feat(preemption): add host load, RAM, and CI-activity monitor with cooldown"
git push
```

---

### Task 2: Checkpointed Kill-and-Requeue & Startup Orphan Sweep

**Files:**
- Create: `internal/queue/preemption.go`
- Modify: `internal/queue/scheduler.go`
- Modify: `internal/sandbox/docker.go` (add `SweepOrphans(ctx, project string) ([]string, error)`)
- Test: `internal/queue/preemption_test.go`

**Interfaces:**
- Consumes: `preemption.Monitor`, `sandbox.Runner`, `store.Store`, `statemachine.Engine`
- Produces: `(*sandbox.Runner).SweepOrphans(ctx, project string) ([]string, error)`, `(*queue.Scheduler).AttachPreemptionMonitor(m *preemption.Monitor)`, `(*queue.Scheduler).RecoverOnStartup(ctx) error`.

- [ ] **Step 1: Write failing preemption and crash-recovery tests**

Write `internal/queue/preemption_test.go`:
```go
func TestScheduler_PreemptStopsSandboxRequeuesAndResumesFromCheckpoint(t *testing.T) // active run preempted during build -> devcontainer destroyed -> run marked preempted -> resumed later skipping completed spec step (Review Focus #2)
func TestScheduler_RecoverOnStartupSweepsOrphansAndRequeuesRunning(t *testing.T)     // lingering factory containers removed + DB status="running" rows reset to "preempted" (Review Focus #3)
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/queue/... ./internal/sandbox/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `SweepOrphans`, `AttachPreemptionMonitor`, and `RecoverOnStartup`**

Wire `monitor.Watch` into `queue.Scheduler.Start` so preemption cancels only the active step context (distinguished from user cancellation via `errPreempted`), tears down the devcontainer immediately, persists `status="preempted"`, logs `run_preempted` event with reason, and re-admits once `ShouldAdmit()` returns true. Reset partial dirty git state on workspace reuse when resuming `build`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/queue/... ./internal/sandbox/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/sandbox/docker.go internal/queue/
git commit -m "feat(queue): add checkpointed kill-and-requeue preemption and startup orphan sweep"
git push
```

---

### Task 3: SSE Event Stream, Remote Hermes CLI (`watch` / `doctor`) & Project Stamping (`stamp`)

**Files:**
- Create: `internal/api/sse.go`
- Modify: `internal/api/server.go` (register `GET /api/v1/events/stream` and `GET /api/v1/capacity`)
- Create: `internal/hermes/doctor.go`
- Create: `cmd/factory/watch.go`
- Create: `cmd/factory/doctor.go`
- Create: `cmd/factory/stamp.go`
- Create: `deploy/stamps/web/factory.yaml`
- Create: `deploy/stamps/web/docker-compose.yml`
- Create: `deploy/stamps/web/README.md`
- Test: `internal/api/sse_test.go`, `internal/hermes/doctor_test.go`, `cmd/factory/phase1_test.go`

**Interfaces:**
- Consumes: `store.Store`, `preemption.Monitor`, `config.Config`
- Produces: `GET /api/v1/events/stream` (SSE with `Last-Event-ID` replay), `GET /api/v1/capacity`, `hermes.RunDoctor(ctx, DoctorInput) DoctorReport`, CLI commands `factory watch <run-id>`, `factory doctor`, `factory stamp --template web --project <name> --repo <owner/repo> --out <dir>`.

- [ ] **Step 1: Write failing SSE, doctor, and stamp tests**

```go
func TestSSE_StreamsLiveEventsAndReplaysFromLastEventID(t *testing.T)       // reconnect with Last-Event-ID replays missed events without duplicates (Review Focus #5)
func TestDoctor_FailsIfHermesTokenHasPushPermission(t *testing.T)           // mock GitHub API returning permissions.push=true fails mechanical check (Review Focus #4)
func TestDoctor_PassesWhenHermesROAndBranchProtected(t *testing.T)
func TestStamp_GeneratesValidWebFactoryConfigAndCompose(t *testing.T)       // output factory.yaml passes config.Load() cleanly
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/api/... ./internal/hermes/... ./cmd/factory/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement SSE broker, `hermes.RunDoctor`, CLI commands, and web stamp template**

Implement `factory watch` with automatic backoff reconnect passing `Last-Event-ID`, `factory doctor` checking GitHub bot token permissions + branch protection + optional Hermes token read-only verification + local checkout write test, and `factory stamp` rendering `deploy/stamps/web/*` via `text/template`.

- [ ] **Step 4: Run full test suite**

Run: `CGO_ENABLED=0 go test ./... -race`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/api/ internal/hermes/ cmd/factory/ deploy/stamps/web/
git commit -m "feat(phase1): add SSE stream, remote Hermes watch/doctor CLI, and web pilot stamp"
git push
```

- [ ] **Step 6: Phase 1 Exit Test (Pilot Deployment on Iran Server)**

Stamp the chosen production web app using `factory stamp --template web`, deploy its Docker Compose stack on the idle Iran server over normal SSH/VPN, configure its remote Hermes profile to call `factory submit` + `factory watch` over VPN, verify `factory doctor` passes, and run real issues for two weeks tracking auto-merge rate, human-review rate, preemption recoveries, and latency in SQLite.
