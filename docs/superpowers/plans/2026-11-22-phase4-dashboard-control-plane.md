# Phase 4 — Control-Plane API, Operator Auth & Web Dashboard Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build the complete per-project control-plane HTTP API, VPN per-user operator authentication (`Alireza` vs. partner), bounded runtime knobs, and separate React/Vite/TypeScript web dashboard container — enabling a full week of operating a project factory from the dashboard without touching the host.

**Architecture:** `internal/api` completes every `/api/v1/*` endpoint defined in [docs/11-technical-contracts.md](../../11-technical-contracts.md#6-core-http--sse-api-apiv1) with pluggable operator authentication (per-user static bearer tokens or GitHub OAuth session cookies over the private VPN, attributing every mutating action to a named human actor). `web/` is a lightweight React + Vite + TypeScript + Tailwind SPA built into a static nginx container in the per-project Docker Compose stack that reverse-proxies `/api/v1/*` to `core:8080`. Active config (`factory.yaml` / `factory.lock`) is strictly read-only; no infra controls and no cross-project controls exist.

**Tech Stack:** Go 1.24+ (`net/http`), TypeScript, React 19, Vite, Tailwind CSS, nginx (Alpine), Vitest.

**Spec:** [docs/07-dashboard-control-plane.md](../../07-dashboard-control-plane.md), [docs/11-technical-contracts.md](../../11-technical-contracts.md)

## Global Constraints

- One dashboard per project factory; zero cross-project controls.
- Accessible only over the private VPN (bound to VPN interface/port in Compose); every mutating action logs exact human `actor_id` (`alireza` / `partner`).
- Active `factory.yaml` and `factory.lock` are **read-only** in Phase 4 (no direct config writes; UI config-PR generator deferred to Later).
- No infra controls (no host shell, no container/host management, no deployment editing).
- Dashboard is a pure API client — if the dashboard container is stopped, the Go core and CLI keep running unchanged.
- Commit and push automatically after every completed task.

## Review Focus

1. **Runtime knob out-of-bounds value (e.g. `concurrency=999` or `retro_max_prs_per_week=100`):** `PATCH /api/v1/knobs/{key}` enforces strict allowlist of runtime-safe keys and min/max bounds, rejecting unknown or out-of-range values with `400 Bad Request` (pinned in Task 1).
2. **Unauthenticated or non-operator token (e.g. `hermes:<project>`) attempts admin action like `PATCH /api/v1/knobs` or `POST /api/v1/queue/pause`:** Role-scoped auth restricts `hermes:*` tokens strictly to `submit` and read endpoints, returning `403 Forbidden` on operator mutations (pinned in Task 1).
3. **Artifact path traversal via `GET /api/v1/runs/{id}/artifacts/{artifactId}`:** Server only resolves artifacts by DB row ID belonging to `run_id` and verifies resolved path stays inside `<state_dir>/artifacts` (pinned in Task 2).
4. **SSE stream drops while operator has dashboard open:** Frontend SSE hook reconnects automatically with backoff and reconciles run list via `GET /api/v1/runs` without stale UI state (pinned in Task 3).
5. **Phase 0/1 OAuth runs have `estimated_cost_usd == 0`:** Usage/Costs panel renders token counts & duration cleanly (displaying `"Subscription / N/A"` for USD when cost is 0 rather than broken `$0.00` charts) (pinned in Task 4).

---

## File Structure

- `internal/api/auth.go`, `internal/api/auth_test.go` — Per-user bearer token + GitHub OAuth session cookie middleware, role separation (`operator` vs. `hermes`), `ActorFromContext(ctx)`.
- `internal/api/knobs.go`, `internal/api/knobs_test.go` — Runtime-safe knob registry (`concurrency`, `retro_max_prs_per_week`), bounds validation, audit event logging.
- `internal/api/controlplane.go`, `internal/api/controlplane_test.go` — Full `/api/v1/*` handlers (`cancel`, `rerun`, `answer`, `queue/pause`, `queue/resume`, `config`, `plugins`, `artifacts/{id}`, `widgets`).
- `web/package.json`, `web/vite.config.ts`, `web/src/api/client.ts`, `web/src/hooks/useEventStream.ts` — Typed API client + auto-reconnecting SSE hook.
- `web/src/pages/RunsPage.tsx`, `web/src/pages/RunDetailPage.tsx`, `web/src/pages/CrewConfigPage.tsx`, `web/src/pages/PluginsPage.tsx`, `web/src/pages/RetroPage.tsx`, `web/src/pages/CapacityPage.tsx` — All 6 spec-required dashboard views.
- `web/src/__tests__/dashboard.test.tsx` — Component & API integration tests (Vitest + Testing Library).
- `web/Dockerfile`, `web/nginx.conf`, `deploy/docker-compose.tmpl.yml` — Static SPA container + Compose `dashboard` service wired to `core:8080`.

---

### Task 1: Per-User Operator Auth (`operator` vs `hermes`) & Bounded Runtime Knobs

**Files:**
- Create: `internal/api/auth.go`
- Create: `internal/api/knobs.go`
- Test: `internal/api/auth_test.go`
- Test: `internal/api/knobs_test.go`

**Interfaces:**
- Consumes: `store.Store`, `config.Config`
- Produces: `api.Principal{ActorType, ActorID, Role string}` (`Role: "operator" | "hermes"`), `api.AuthMiddleware(auth AuthConfig)`, `api.RequireRole(role string)`, `api.KnobSpec` (`concurrency: 1..4`, `retro_max_prs_per_week: 0..10`), `GET /api/v1/knobs`, `PATCH /api/v1/knobs/{key}`.

- [ ] **Step 1: Write failing auth and runtime knobs tests**

```go
func TestAuth_SeparatesOperatorAndHermesRoles(t *testing.T)              // hermes token allowed on POST /submit & GET /runs, rejected with 403 on PATCH /knobs & POST /queue/pause (Review Focus #2)
func TestAuth_GitHubOAuthSessionResolvesAllowlistedActor(t *testing.T)   // verifies allowlisted GitHub username maps to operator actor_id; non-allowlisted user gets 403
func TestKnobs_EnforcesAllowlistBoundsAndLogsActorEvent(t *testing.T)    // concurrency=999 or unknown key returns 400; valid update persists and emits knob_updated event with actor_id (Review Focus #1)
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/api/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/api/auth.go` and `internal/api/knobs.go`**

Support both `FACTORY_OPERATORS_JSON` (per-user static tokens for zero-setup VPN use) and optional GitHub OAuth (`FACTORY_GITHUB_OAUTH_CLIENT_ID`/`SECRET` + allowlisted usernames). Validate runtime knobs strictly before updating SQLite + notifying live scheduler/retro caps.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/api/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/api/auth.go internal/api/auth_test.go internal/api/knobs.go internal/api/knobs_test.go
git commit -m "feat(api): add per-user VPN operator auth and bounded runtime knobs"
git push
```

---

### Task 2: Complete Control-Plane Endpoints (`cancel`, `rerun`, `answer`, `config`, `plugins`, `artifacts`)

**Files:**
- Create: `internal/api/controlplane.go`
- Modify: `internal/api/server.go`
- Test: `internal/api/controlplane_test.go`

**Interfaces:**
- Consumes: `store.Store`, `queue.Scheduler`, `statemachine.Engine`, `pluginhost.Host`, `config.Config`, `config.Lockfile`
- Produces: Complete `/api/v1/*` surface from [docs/11-technical-contracts.md](../../11-technical-contracts.md#6-core-http--sse-api-apiv1) including `POST /runs/{id}/cancel`, `POST /runs/{id}/rerun`, `POST /runs/{id}/answer`, `POST /queue/pause`, `POST /queue/resume`, `GET /config`, `GET /plugins`, `GET /runs/{id}/artifacts/{artifactId}`, `GET /widgets`.

- [ ] **Step 1: Write failing control-plane handler tests**

```go
func TestControlPlane_AnswerResumesWaitingHumanAndLogsOperator(t *testing.T) // POST /runs/{id}/answer posts GitHub comment, resumes run, logs human actor_id
func TestControlPlane_RerunSupportsStartTierOverride(t *testing.T)
func TestControlPlane_ConfigAndPluginsAreStrictlyReadOnly(t *testing.T)      // GET /config returns active factory.yaml + factory.lock; PUT/POST /config returns 405
func TestControlPlane_ArtifactEndpointPreventsPathTraversal(t *testing.T)    // rejects artifact paths outside state artifacts dir or mismatched run_id (Review Focus #3)
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/api/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/api/controlplane.go` and wire routes in `server.go`**

Redacting all secret env values from `/api/v1/config` and `/api/v1/plugins` responses, enforcing `filepath.Rel` containment on artifact reads, and wiring declarative `widget.query` plugin panels to `GET /api/v1/widgets`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/api/... -v`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add internal/api/
git commit -m "feat(api): complete control-plane endpoints for runs, gates, artifacts, config, and plugins"
git push
```

---

### Task 3: Web Frontend Scaffold, Typed API Client & Auto-Reconnecting SSE Hook

**Files:**
- Create: `web/package.json`, `web/tsconfig.json`, `web/vite.config.ts`, `web/index.html`
- Create: `web/src/api/client.ts`
- Create: `web/src/hooks/useEventStream.ts`
- Create: `web/src/App.tsx`
- Test: `web/src/__tests__/client.test.ts`

**Interfaces:**
- Consumes: `/api/v1/*` HTTP + SSE contract
- Produces: Typed TypeScript API client (`fetchRuns`, `fetchRunDetail`, `cancelRun`, `rerunRun`, `answerGate`, `pauseQueue`, `resumeQueue`, `updateKnob`, `triggerRetro`), `useEventStream()` hook with exponential backoff reconnect + snapshot reconciliation.

- [ ] **Step 1: Scaffold `web/` with Vite + React + TypeScript + Vitest and write failing client/SSE tests**

Write `web/src/__tests__/client.test.ts`:
```ts
test("useEventStream reconnects on disconnect and triggers resync callback") // Review Focus #4
test("api client attaches operator token and surfaces structured API errors")
```

- [ ] **Step 2: Run test to verify it fails**

Run: `cd web && npm test -- --run`
Expected: FAIL.

- [ ] **Step 3: Implement `client.ts`, `useEventStream.ts`, and `App.tsx` layout shell**

Clean sidebar navigation (Runs, Crew & Config, Plugins, Retro, Queue & Capacity) with live queue status badge and operator identity indicator.

- [ ] **Step 4: Run test to verify it passes**

Run: `cd web && npm test -- --run`
Expected: PASS.

- [ ] **Step 5: Commit and push**

```bash
git add web/
git commit -m "feat(web): scaffold React+TS control plane dashboard, API client, and SSE hook"
git push
```

---

### Task 4: Control-Plane Views & Docker Compose Dashboard Packaging

**Files:**
- Create: `web/src/pages/RunsPage.tsx`
- Create: `web/src/pages/RunDetailPage.tsx`
- Create: `web/src/pages/CrewConfigPage.tsx`
- Create: `web/src/pages/PluginsPage.tsx`
- Create: `web/src/pages/RetroPage.tsx`
- Create: `web/src/pages/CapacityPage.tsx`
- Create: `web/Dockerfile`, `web/nginx.conf`
- Modify: `deploy/docker-compose.tmpl.yml` (add `dashboard` service bound to VPN address)
- Test: `web/src/__tests__/dashboard.test.tsx`

**Interfaces:**
- Consumes: `web/src/api/client.ts`, `web/src/hooks/useEventStream.ts`
- Produces: All 6 dashboard pages matching [docs/07-dashboard-control-plane.md](../../07-dashboard-control-plane.md), plus production nginx Docker container and Compose integration.

- [ ] **Step 1: Write failing UI tests covering core operator workflows**

Write `web/src/__tests__/dashboard.test.tsx`:
```tsx
test("RunsPage renders risk badges, auto-merge status, and subscription-safe usage stats") // handles cost=0 cleanly as "Subscription / N/A" (Review Focus #5)
test("RunDetailPage displays step timeline, verify/review outputs, GitHub PR link, and waiting-human answer form")
test("CrewConfigPage renders active factory.yaml read-only with zero edit/write buttons")
test("CapacityPage allows pausing queue and updating bounded runtime knobs")
test("RetroPage displays findings, weekly PR cap, and manual trigger button")
```

- [ ] **Step 2: Run test to verify it fails**

Run: `cd web && npm test -- --run`
Expected: FAIL.

- [ ] **Step 3: Implement all 6 pages, `web/Dockerfile`, `web/nginx.conf`, and update `deploy/docker-compose.tmpl.yml`**

Ensure zero infra controls, zero direct config editing, direct GitHub PR links for risky PRs, and declarative rendering for plugin `widget` panels.

- [ ] **Step 4: Run frontend tests, production build, and Go test suite**

Run: `cd web && npm test -- --run && npm run build` and `CGO_ENABLED=0 go test ./... -race`
Expected: PASS and `web/dist` builds cleanly.

- [ ] **Step 5: Commit and push**

```bash
git add web/ deploy/docker-compose.tmpl.yml
git commit -m "feat(phase4): add control plane dashboard views and Docker Compose service"
git push
```

- [ ] **Step 6: Phase 4 Exit Test**

Deploy the updated Compose stack on the Iran server bound to the private VPN, authenticate as both `Alireza` and partner, and operate the pilot factory for a full week exclusively from the dashboard (monitoring runs, answering clarification gates, adjusting concurrency, triggering retro) without SSHing to the host.
