package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/queue"
	"github.com/Ali4mini/software-factory/internal/statemachine"
	"github.com/Ali4mini/software-factory/internal/store"
)

type fakeControlPlaneScheduler struct {
	mu         sync.Mutex
	enqueued   []string
	paused     bool
	cancelled  []struct{ runID, actorID string }
	enqueueErr error
	cancelErr  error
}

func (f *fakeControlPlaneScheduler) Enqueue(_ context.Context, runID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.enqueueErr != nil {
		return f.enqueueErr
	}
	f.enqueued = append(f.enqueued, runID)
	return nil
}

func (f *fakeControlPlaneScheduler) Pause(_ string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paused = true
}

func (f *fakeControlPlaneScheduler) Resume(_ string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paused = false
}

func (f *fakeControlPlaneScheduler) IsPaused() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.paused
}

func (f *fakeControlPlaneScheduler) ActiveRunIDs() []string {
	return nil
}

func (f *fakeControlPlaneScheduler) CancelRun(_ context.Context, runID, actorID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cancelErr != nil {
		return f.cancelErr
	}
	f.cancelled = append(f.cancelled, struct{ runID, actorID string }{runID: runID, actorID: actorID})
	return nil
}

func (f *fakeControlPlaneScheduler) enqueuedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.enqueued))
	copy(out, f.enqueued)
	return out
}

func (f *fakeControlPlaneScheduler) cancelledCalls() []struct{ runID, actorID string } {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]struct{ runID, actorID string }, len(f.cancelled))
	copy(out, f.cancelled)
	return out
}

type fakePluginTransport struct {
	manifest pluginhost.Manifest
	health   pluginhost.HealthStatus
	handler  func(ctx context.Context, method string, params json.RawMessage) (any, *pluginhost.RPCError)
	calls    []string
	mu       sync.Mutex
}

func (t *fakePluginTransport) Start(context.Context) error { return nil }
func (t *fakePluginTransport) Close() error                { return nil }

func (t *fakePluginTransport) Call(ctx context.Context, req pluginhost.RPCRequest) (pluginhost.RPCResponse, error) {
	t.mu.Lock()
	t.calls = append(t.calls, req.Method)
	t.mu.Unlock()

	resp := pluginhost.RPCResponse{
		JSONRPC: pluginhost.JSONRPCVersion,
		ID:      req.ID,
	}

	switch req.Method {
	case pluginhost.MethodPluginManifest:
		raw, err := json.Marshal(t.manifest)
		if err != nil {
			return resp, err
		}
		resp.Result = raw
		return resp, nil
	case pluginhost.MethodPluginHealth:
		raw, err := json.Marshal(t.health)
		if err != nil {
			return resp, err
		}
		resp.Result = raw
		return resp, nil
	default:
		if t.handler == nil {
			resp.Error = &pluginhost.RPCError{
				Code:    pluginhost.ErrCodeMethodNotFound,
				Message: "method not found: " + req.Method,
			}
			return resp, nil
		}
		rawParams, _ := json.Marshal(req.Params)
		res, rpcErr := t.handler(ctx, req.Method, rawParams)
		if rpcErr != nil {
			resp.Error = rpcErr
			return resp, nil
		}
		raw, err := json.Marshal(res)
		if err != nil {
			return resp, err
		}
		resp.Result = raw
		return resp, nil
	}
}

func (t *fakePluginTransport) recordedMethods() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]string, len(t.calls))
	copy(out, t.calls)
	return out
}

func testControlPlaneConfig() *config.Config {
	cfg := testRetroConfig()
	cfg.Concurrency = config.ConcurrencyConfig{
		AgentSlots:  1,
		VerifySlots: 2,
		MaxSlots:    32,
	}
	cfg.Crew.Coder = config.RoleConfig{
		Plugin:  "builtin/coder",
		Harness: "claude-code",
		Tiers: []config.ModelTier{
			{Model: "claude-sonnet-4-6"},
			{Model: "claude-opus-4-6"},
		},
	}
	cfg.Plugins = []config.PluginDecl{
		{
			Name:   "github",
			Source: "builtin://github",
			Config: map[string]any{
				"poll_interval": "20s",
				"token":         "ghp_superSecretTokenValue123",
				"token_ref":     "${FACTORY_GITHUB_TOKEN}",
			},
		},
		{
			Name:   "metrics-widget",
			Source: "https://user:topsecretpass@github.com/acme/metrics-widget.git",
			Config: map[string]any{
				"api_key": "sk-literal-secret-999",
				"nested": map[string]any{
					"client_secret": "do-not-leak-me",
					"env_name":      "$WIDGET_API_KEY",
				},
			},
		},
	}
	return cfg
}

func seedTestRun(t *testing.T, st *store.Store, id string, issueNum int, status string, tier int) {
	t.Helper()
	now := time.Now().UTC()
	var finishedAt *time.Time
	if status == "merged" || status == "cancelled" || status == "failed" || status == "done" {
		ts := now
		finishedAt = &ts
	}
	err := st.CreateRun(context.Background(), store.Run{
		ID:          id,
		IssueNumber: issueNum,
		IssueTitle:  "Issue " + id,
		IssueURL:    "https://github.com/acme/demo-app/issues/1",
		Branch:      "factory/issue-1",
		Status:      status,
		CurrentStep: "spec",
		CurrentTier: tier,
		RiskLevel:   "low",
		RiskReasons: []string{},
		CreatedAt:   now,
		UpdatedAt:   now,
		FinishedAt:  finishedAt,
	})
	if err != nil {
		t.Fatalf("seed run %s: %v", id, err)
	}
}

func TestControlPlane_AnswerResumesWaitingHumanAndLogsOperator(t *testing.T) {
	st := openTestStore(t)
	seedTestRun(t, st, "run-wait-1", 42, "waiting_human", 0)
	seedTestRun(t, st, "run-queued-2", 43, "queued", 0)

	sched := &fakeControlPlaneScheduler{}
	plugins := &fakePlugins{}
	srv := NewServer(ServerDeps{
		Config:    testControlPlaneConfig(),
		Store:     st,
		Scheduler: sched,
		Plugins:   plugins,
		OperatorsJSON: `{
			"tok-alireza": {"actor_id": "alireza", "role": "operator"},
			"tok-hermes": {"actor_id": "hermes:demo", "role": "hermes"}
		}`,
	})

	// 1. Unauthenticated -> 401; hermes -> 403.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/run-wait-1/answer", bytes.NewBufferString(`{"answer":"Use Postgres"}`))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 without auth, got %d", rec.Code)
		}
	}
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/run-wait-1/answer", bytes.NewBufferString(`{"answer":"Use Postgres"}`))
		req.Header.Set("Authorization", "Bearer tok-hermes")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for hermes, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	// 2. Non-existent run -> 404; non-waiting_human run -> 409; empty answer -> 400.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/run-missing/answer", bytes.NewBufferString(`{"answer":"Use Postgres"}`))
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for unknown run, got %d", rec.Code)
		}
	}
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/run-queued-2/answer", bytes.NewBufferString(`{"answer":"Use Postgres"}`))
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("expected 409 for non-waiting_human run, got %d: %s", rec.Code, rec.Body.String())
		}
	}
	for _, badBody := range []string{`{}`, `{"answer":"   "}`, `not-json`, ``} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/run-wait-1/answer", bytes.NewBufferString(badBody))
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %q: expected 400, got %d: %s", badBody, rec.Code, rec.Body.String())
		}
	}

	// 3. Valid operator answer posts GitHub comment, resumes run to queued, logs human_answered event, and enqueues.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/run-wait-1/answer", bytes.NewBufferString(`{"answer":"Use PostgreSQL 16 with pgvector"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer tok-alireza")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	var updated store.Run
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated run: %v", err)
	}
	if updated.Status != "queued" {
		t.Fatalf("expected status queued, got %q", updated.Status)
	}

	persisted, err := st.GetRun(context.Background(), "run-wait-1")
	if err != nil {
		t.Fatalf("get persisted run: %v", err)
	}
	if persisted.Status != "queued" {
		t.Fatalf("expected persisted status queued, got %q", persisted.Status)
	}

	calls := plugins.recordedCalls()
	if len(calls) != 1 || calls[0].Plugin != "github" || calls[0].Method != pluginhost.MethodSinkPostComment {
		t.Fatalf("expected 1 sink.post_comment call to github, got %+v", calls)
	}
	commentParams, ok := calls[0].Params.(statemachine.PostCommentParams)
	if !ok {
		t.Fatalf("expected PostCommentParams, got %T", calls[0].Params)
	}
	if commentParams.IssueOrPR != 42 || !strings.Contains(commentParams.Body, "Use PostgreSQL 16 with pgvector") {
		t.Fatalf("unexpected comment params: %+v", commentParams)
	}

	if got := sched.enqueuedIDs(); len(got) != 1 || got[0] != "run-wait-1" {
		t.Fatalf("expected run-wait-1 enqueued, got %v", got)
	}

	events, err := st.ListEvents(context.Background(), "run-wait-1", 0)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	foundEvent := false
	for _, ev := range events {
		if ev.EventType == "human_answered" {
			foundEvent = true
			if ev.ActorType != ActorTypeHuman || ev.ActorID != "alireza" {
				t.Fatalf("expected human/alireza on human_answered, got %s/%s", ev.ActorType, ev.ActorID)
			}
			var payload map[string]any
			if err := json.Unmarshal([]byte(ev.PayloadJSON), &payload); err != nil {
				t.Fatalf("decode event payload: %v", err)
			}
			if payload["answer"] != "Use PostgreSQL 16 with pgvector" {
				t.Fatalf("expected answer in payload, got %+v", payload)
			}
		}
	}
	if !foundEvent {
		t.Fatalf("expected human_answered event, got %+v", events)
	}
}

func TestControlPlane_RerunSupportsStartTierOverride(t *testing.T) {
	st := openTestStore(t)
	seedTestRun(t, st, "run-fail-1", 101, "failed", 0)
	seedTestRun(t, st, "run-cancel-2", 102, "cancelled", 1)
	seedTestRun(t, st, "run-active-3", 103, "running", 0)

	sched := &fakeControlPlaneScheduler{}
	srv := NewServer(ServerDeps{
		Config:    testControlPlaneConfig(), // 2 coder tiers (index 0, 1)
		Store:     st,
		Scheduler: sched,
		OperatorsJSON: `{
			"tok-partner": {"actor_id": "partner", "role": "operator"},
			"tok-hermes": {"actor_id": "hermes:demo", "role": "hermes"}
		}`,
	})

	// 1. Hermes -> 403.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/run-fail-1/rerun", bytes.NewBufferString(`{"start_tier":1}`))
		req.Header.Set("Authorization", "Bearer tok-hermes")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for hermes, got %d", rec.Code)
		}
	}

	// 2. Invalid start_tier values -> 400.
	for _, body := range []string{`{"start_tier":-1}`, `{"start_tier":2}`, `{"start_tier":99}`, `{"start_tier":"1"}`, `{bad`} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/run-fail-1/rerun", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer tok-partner")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %q: expected 400, got %d: %s", body, rec.Code, rec.Body.String())
		}
	}

	// 3. Running run -> 409 Conflict; unknown run -> 404.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/run-active-3/rerun", nil)
		req.Header.Set("Authorization", "Bearer tok-partner")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("expected 409 for running run, got %d", rec.Code)
		}
	}
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/run-nope/rerun", nil)
		req.Header.Set("Authorization", "Bearer tok-partner")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for unknown run, got %d", rec.Code)
		}
	}

	// 4. Valid start_tier=1 override updates current_tier, resets status & finished_at, logs event, enqueues.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/run-fail-1/rerun", bytes.NewBufferString(`{"start_tier":1}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer tok-partner")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
		}

		var updated store.Run
		if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
			t.Fatalf("decode rerun response: %v", err)
		}
		if updated.Status != "queued" || updated.CurrentTier != 1 || updated.FinishedAt != nil {
			t.Fatalf("unexpected rerun run state: %+v", updated)
		}

		events, err := st.ListEvents(context.Background(), "run-fail-1", 0)
		if err != nil {
			t.Fatalf("list events: %v", err)
		}
		found := false
		for _, ev := range events {
			if ev.EventType == "run_rerun" {
				found = true
				if ev.ActorType != ActorTypeHuman || ev.ActorID != "partner" {
					t.Fatalf("expected human/partner, got %s/%s", ev.ActorType, ev.ActorID)
				}
				var payload map[string]any
				_ = json.Unmarshal([]byte(ev.PayloadJSON), &payload)
				if payload["start_tier"] != float64(1) {
					t.Fatalf("expected start_tier=1 in payload, got %+v", payload)
				}
			}
		}
		if !found {
			t.Fatalf("expected run_rerun event, got %+v", events)
		}
	}

	// 5. Empty body rerun resets current_tier cleanly to 0.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/run-cancel-2/rerun", nil)
		req.Header.Set("Authorization", "Bearer tok-partner")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("empty body rerun: expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
		}
		var updated store.Run
		if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
			t.Fatalf("decode empty rerun response: %v", err)
		}
		if updated.Status != "queued" || updated.CurrentTier != 0 || updated.FinishedAt != nil {
			t.Fatalf("expected clean reset to queued tier 0, got %+v", updated)
		}
	}

	if got := sched.enqueuedIDs(); len(got) != 2 || got[0] != "run-fail-1" || got[1] != "run-cancel-2" {
		t.Fatalf("expected both rerun IDs enqueued, got %v", got)
	}
}

func TestControlPlane_ConfigAndPluginsAreStrictlyReadOnly(t *testing.T) {
	st := openTestStore(t)
	host := pluginhost.NewHost()

	ghTransport := &fakePluginTransport{
		manifest: pluginhost.Manifest{
			Name:    "github",
			Version: "0.1.0",
			API:     "^1",
			Provides: []pluginhost.Capability{
				{Kind: "source"},
				{Kind: "sink"},
			},
			Permissions: pluginhost.Permissions{
				Network:    []string{"api.github.com"},
				Secrets:    []string{"FACTORY_GITHUB_TOKEN"},
				Filesystem: "none",
			},
			Hooks: []string{"on_run_finished"},
		},
		health: pluginhost.HealthStatus{OK: true, Detail: "ready"},
	}
	if err := host.RegisterTransport("github", ghTransport); err != nil {
		t.Fatalf("register github transport: %v", err)
	}

	lock := &config.Lockfile{
		APIVersion:  "v1",
		CoreVersion: "0.1.0",
		Plugins: []config.LockedPlugin{
			{
				Name:           "metrics-widget",
				Source:         "https://user:topsecretpass@github.com/acme/metrics-widget.git",
				Version:        "1.2.3",
				Commit:         "abcdef1234567890",
				ImageDigest:    "sha256:" + strings.Repeat("a", 64),
				ManifestSHA256: "sha256:" + strings.Repeat("b", 64),
				API:            "^1",
				GrantedPermissions: config.GrantedPermissions{
					Network:    []string{"metrics.internal"},
					Secrets:    []string{"WIDGET_API_KEY"},
					Filesystem: "run-workspace-ro",
				},
			},
		},
	}

	widgetTransport := &fakePluginTransport{
		manifest: pluginhost.Manifest{
			Name:    "metrics-widget",
			Version: "1.2.3",
			API:     "^1",
			Provides: []pluginhost.Capability{
				{Kind: "widget"},
			},
			Permissions: pluginhost.Permissions{
				Network:    []string{"metrics.internal"},
				Secrets:    []string{"WIDGET_API_KEY"},
				Filesystem: "run-workspace-ro",
			},
		},
		health: pluginhost.HealthStatus{OK: true, Detail: "healthy"},
	}
	if err := host.RegisterTransport("metrics-widget", widgetTransport); err != nil {
		t.Fatalf("register widget transport: %v", err)
	}
	if err := host.Start(context.Background()); err != nil {
		t.Fatalf("start host: %v", err)
	}
	t.Cleanup(func() { _ = host.Close() })

	srv := NewServer(ServerDeps{
		Config:   testControlPlaneConfig(),
		Lockfile: lock,
		Store:    st,
		Plugins:  host,
		OperatorsJSON: `{
			"tok-alireza": {"actor_id": "alireza", "role": "operator"},
			"tok-hermes": {"actor_id": "hermes:demo", "role": "hermes"}
		}`,
	})

	// 1. GET /api/v1/config returns active config + lock + read_only: true with secrets redacted.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
		req.Header.Set("Authorization", "Bearer tok-hermes")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/config: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		rawBody := rec.Body.String()
		for _, leaked := range []string{"ghp_superSecretTokenValue123", "sk-literal-secret-999", "do-not-leak-me", "topsecretpass"} {
			if strings.Contains(rawBody, leaked) {
				t.Fatalf("GET /api/v1/config leaked secret %q in response:\n%s", leaked, rawBody)
			}
		}
		for _, expected := range []string{`"read_only":true`, "${FACTORY_GITHUB_TOKEN}", "$WIDGET_API_KEY", "WIDGET_API_KEY"} {
			if !strings.Contains(rawBody, expected) {
				t.Fatalf("GET /api/v1/config missing expected %q in response:\n%s", expected, rawBody)
			}
		}

		var resp ConfigResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode config response: %v", err)
		}
		if !resp.ReadOnly || resp.Config == nil || resp.Lock == nil {
			t.Fatalf("unexpected ConfigResponse: %+v", resp)
		}
		if resp.Config.Project.Name != "demo-app" || len(resp.Lock.Plugins) != 1 {
			t.Fatalf("unexpected config/lock payload: %+v", resp)
		}
	}

	// 2. GET /api/v1/plugins returns built-in + external metadata, permissions (names only), lock digests, and live health.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/plugins", nil)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/plugins: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "topsecretpass") {
			t.Fatalf("GET /api/v1/plugins leaked credential in source URL: %s", rec.Body.String())
		}

		var resp PluginsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode plugins response: %v", err)
		}
		if len(resp.Plugins) != 2 {
			t.Fatalf("expected 2 plugins, got %d: %+v", len(resp.Plugins), resp.Plugins)
		}
		byName := map[string]PluginInfoResponse{}
		for _, p := range resp.Plugins {
			byName[p.Name] = p
		}
		gh := byName["github"]
		if !gh.Builtin || gh.Version != "0.1.0" || gh.API != "^1" || !gh.Health.OK || len(gh.Provides) != 2 || len(gh.Hooks) != 1 {
			t.Fatalf("unexpected github plugin view: %+v", gh)
		}
		mw := byName["metrics-widget"]
		if mw.Builtin || mw.Version != "1.2.3" || mw.ImageDigest == "" || mw.ManifestSHA256 == "" || mw.Commit == "" || !mw.Health.OK {
			t.Fatalf("unexpected external widget plugin view: %+v", mw)
		}
		if len(mw.Permissions.Secrets) != 1 || mw.Permissions.Secrets[0] != "WIDGET_API_KEY" {
			t.Fatalf("expected secret permission name only, got %+v", mw.Permissions)
		}
	}

	// 3. All mutating HTTP methods on /api/v1/plugins MUST return 405 Method Not Allowed.
	for _, method := range []string{http.MethodPut, http.MethodPost, http.MethodPatch, http.MethodDelete} {
		req := httptest.NewRequest(method, "/api/v1/plugins", bytes.NewBufferString(`{}`))
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /api/v1/plugins: expected 405 Method Not Allowed, got %d: %s", method, rec.Code, rec.Body.String())
		}
	}
	// POST/PATCH/DELETE on /api/v1/config MUST return 405 Method Not Allowed.
	for _, method := range []string{http.MethodPost, http.MethodPatch, http.MethodDelete} {
		req := httptest.NewRequest(method, "/api/v1/config", bytes.NewBufferString(`{}`))
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /api/v1/config: expected 405 Method Not Allowed, got %d: %s", method, rec.Code, rec.Body.String())
		}
	}
	// PUT /api/v1/config without ConfigPath configured MUST refuse writes with 503.
	{
		req := httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewBufferString(`{}`))
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("PUT /api/v1/config without ConfigPath: expected 503, got %d: %s", rec.Code, rec.Body.String())
		}
	}
}

func TestControlPlane_ArtifactEndpointPreventsPathTraversal(t *testing.T) {
	st := openTestStore(t)
	seedTestRun(t, st, "run-art-1", 201, "running", 0)
	seedTestRun(t, st, "run-art-2", 202, "running", 0)

	rootDir := t.TempDir()
	artifactsDir := filepath.Join(rootDir, "artifacts")
	run1Dir := filepath.Join(artifactsDir, "run-art-1")
	if err := os.MkdirAll(run1Dir, 0o755); err != nil {
		t.Fatalf("mkdir artifacts: %v", err)
	}

	validFile := filepath.Join(run1Dir, "spec-1.md")
	if err := os.WriteFile(validFile, []byte("# Approved Spec\nHello\n"), 0o644); err != nil {
		t.Fatalf("write valid artifact: %v", err)
	}
	secretFile := filepath.Join(rootDir, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("TOP_SECRET_CREDENTIAL"), 0o644); err != nil {
		t.Fatalf("write secret file: %v", err)
	}
	symlinkEscape := filepath.Join(run1Dir, "symlink-escape.txt")
	if err := os.Symlink(secretFile, symlinkEscape); err != nil {
		t.Fatalf("create symlink escape: %v", err)
	}

	ctx := context.Background()
	artifacts := []store.Artifact{
		{ID: "art-valid", RunID: "run-art-1", Kind: "spec", ContentPath: validFile, SHA256: "abc"},
		{ID: "art-valid-rel", RunID: "run-art-1", Kind: "spec", ContentPath: filepath.Join("run-art-1", "spec-1.md"), SHA256: "abc"},
		{ID: "art-rel-escape", RunID: "run-art-1", Kind: "spec", ContentPath: "../secret.txt", SHA256: "abc"},
		{ID: "art-abs-escape", RunID: "run-art-1", Kind: "spec", ContentPath: secretFile, SHA256: "abc"},
		{ID: "art-dotdot-abs", RunID: "run-art-1", Kind: "spec", ContentPath: run1Dir + "/../../secret.txt", SHA256: "abc"},
		{ID: "art-symlink-escape", RunID: "run-art-1", Kind: "spec", ContentPath: symlinkEscape, SHA256: "abc"},
	}
	for _, art := range artifacts {
		if err := st.SaveArtifact(ctx, art); err != nil {
			t.Fatalf("save artifact %s: %v", art.ID, err)
		}
	}

	srv := NewServer(ServerDeps{
		Config:       testControlPlaneConfig(),
		Store:        st,
		ArtifactsDir: artifactsDir,
		OperatorsJSON: `{
			"tok-alireza": {"actor_id": "alireza", "role": "operator"}
		}`,
	})

	// 1. Valid artifact (absolute & relative inside artifactsDir) returns 200 with nosniff.
	for _, artID := range []string{"art-valid", "art-valid-rel"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/run-art-1/artifacts/"+artID, nil)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: expected 200 OK, got %d: %s", artID, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("GET %s: expected X-Content-Type-Options=nosniff, got %q", artID, rec.Header().Get("X-Content-Type-Options"))
		}
		if rec.Body.String() != "# Approved Spec\nHello\n" {
			t.Fatalf("GET %s: unexpected body %q", artID, rec.Body.String())
		}
	}

	// 2. Mismatched run_id -> 404 Not Found.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/run-art-2/artifacts/art-valid", nil)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("mismatched run_id: expected 404, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	// 3. Missing artifact -> 404 Not Found.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/run-art-1/artifacts/does-not-exist", nil)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("missing artifact: expected 404, got %d", rec.Code)
		}
	}

	// 4. All path traversal & symlink escapes MUST be rejected (403/400) and never leak secret content.
	for _, artID := range []string{"art-rel-escape", "art-abs-escape", "art-dotdot-abs", "art-symlink-escape"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/run-art-1/artifacts/"+artID, nil)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden && rec.Code != http.StatusBadRequest {
			t.Fatalf("escape %s: expected 403 or 400, got %d: %s", artID, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "TOP_SECRET_CREDENTIAL") {
			t.Fatalf("escape %s leaked secret content!", artID)
		}
	}
}

func TestControlPlane_CancelAndQueuePauseResumeAndHermesForbidden(t *testing.T) {
	st := openTestStore(t)
	seedTestRun(t, st, "run-q-1", 301, "queued", 0)
	seedTestRun(t, st, "run-r-2", 302, "running", 0)
	seedTestRun(t, st, "run-merged-3", 303, "merged", 0)
	seedTestRun(t, st, "run-failed-4", 304, "failed", 0)
	seedTestRun(t, st, "run-cancelled-5", 305, "cancelled", 0)

	// Use a real *queue.Scheduler to verify direct integration of Pause, Resume, and CancelRun.
	realSched := queue.NewScheduler(st, nil, queue.Config{Concurrency: 1})

	srv := NewServer(ServerDeps{
		Config:    testControlPlaneConfig(),
		Store:     st,
		Scheduler: realSched,
		OperatorsJSON: `{
			"tok-alireza": {"actor_id": "alireza", "role": "operator"},
			"tok-partner": {"actor_id": "partner", "role": "operator"},
			"tok-hermes": {"actor_id": "hermes:demo", "role": "hermes"}
		}`,
	})

	// 1. Hermes rejected with 403 on cancel, queue/pause, queue/resume.
	for _, tc := range []string{
		"/api/v1/runs/run-q-1/cancel",
		"/api/v1/queue/pause",
		"/api/v1/queue/resume",
	} {
		req := httptest.NewRequest(http.MethodPost, tc, nil)
		req.Header.Set("Authorization", "Bearer tok-hermes")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("hermes POST %s: expected 403, got %d: %s", tc, rec.Code, rec.Body.String())
		}
	}

	// 2. Cancel unknown run -> 404; terminal runs -> 409 Conflict.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/run-unknown/cancel", nil)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", rec.Code)
		}
	}
	for _, termID := range []string{"run-merged-3", "run-failed-4", "run-cancelled-5"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/"+termID+"/cancel", nil)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("cancel terminal %s: expected 409 Conflict, got %d: %s", termID, rec.Code, rec.Body.String())
		}
	}

	// 3. Cancel active/queued run succeeds, updates status + finished_at, logs run_cancelled with human actor_id.
	for _, targetID := range []string{"run-q-1", "run-r-2"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/"+targetID+"/cancel", nil)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("cancel %s: expected 200 OK, got %d: %s", targetID, rec.Code, rec.Body.String())
		}
		var updated store.Run
		if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
			t.Fatalf("decode cancelled run: %v", err)
		}
		if updated.Status != "cancelled" || updated.FinishedAt == nil {
			t.Fatalf("expected status=cancelled with finished_at, got %+v", updated)
		}
		events, err := st.ListEvents(context.Background(), targetID, 0)
		if err != nil {
			t.Fatalf("list cancel events: %v", err)
		}
		if len(events) != 1 || events[0].EventType != "run_cancelled" || events[0].ActorType != ActorTypeHuman || events[0].ActorID != "alireza" {
			t.Fatalf("expected single human/alireza run_cancelled event, got %+v", events)
		}
	}

	// 4. Queue pause & resume update scheduler and log human audit events.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/queue/pause", nil)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("pause: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp map[string]bool
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp["paused"] {
			t.Fatalf("expected {paused:true}, got %s", rec.Body.String())
		}
		if !realSched.IsPaused() {
			t.Fatalf("expected scheduler to be paused")
		}
	}
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/queue/resume", nil)
		req.Header.Set("Authorization", "Bearer tok-partner")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("resume: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp map[string]bool
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp["paused"] {
			t.Fatalf("expected {paused:false}, got %s", rec.Body.String())
		}
		if realSched.IsPaused() {
			t.Fatalf("expected scheduler to be resumed")
		}
	}

	allEvents, err := st.ListEvents(context.Background(), "", 0)
	if err != nil {
		t.Fatalf("list all events: %v", err)
	}
	var sawPaused, sawResumed bool
	for _, ev := range allEvents {
		if ev.EventType == "queue_paused" && ev.ActorType == ActorTypeHuman && ev.ActorID == "alireza" {
			sawPaused = true
		}
		if ev.EventType == "queue_resumed" && ev.ActorType == ActorTypeHuman && ev.ActorID == "partner" {
			sawResumed = true
		}
	}
	if !sawPaused || !sawResumed {
		t.Fatalf("expected queue_paused (alireza) and queue_resumed (partner), got %+v", allEvents)
	}
}

func TestControlPlane_WidgetsDiscoveryAndErrorIsolation(t *testing.T) {
	st := openTestStore(t)

	// 1. Empty widgets when no widget plugins are installed.
	{
		srv := NewServer(ServerDeps{
			Config:  testControlPlaneConfig(),
			Store:   st,
			Plugins: &fakePlugins{},
			OperatorsJSON: `{
				"tok-alireza": {"actor_id": "alireza", "role": "operator"}
			}`,
		})
		req := httptest.NewRequest(http.MethodGet, "/api/v1/widgets", nil)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("empty widgets: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"widgets":[]`) {
			t.Fatalf("expected empty widgets array, got %s", rec.Body.String())
		}
	}

	// 2. Host with 1 healthy widget, 1 failing widget, and 1 non-widget plugin.
	host := pluginhost.NewHost()
	nonWidget := &fakePluginTransport{
		manifest: pluginhost.Manifest{
			Name:     "github",
			Version:  "0.1.0",
			API:      "^1",
			Provides: []pluginhost.Capability{{Kind: "source"}},
		},
		health: pluginhost.HealthStatus{OK: true},
	}
	goodWidget := &fakePluginTransport{
		manifest: pluginhost.Manifest{
			Name:     "good-widget",
			Version:  "1.0.0",
			API:      "^1",
			Provides: []pluginhost.Capability{{Kind: "widget"}},
		},
		health: pluginhost.HealthStatus{OK: true},
		handler: func(_ context.Context, method string, _ json.RawMessage) (any, *pluginhost.RPCError) {
			if method != pluginhost.MethodWidgetQuery {
				return nil, &pluginhost.RPCError{Code: pluginhost.ErrCodeMethodNotFound, Message: "unexpected"}
			}
			return map[string]any{
				"title": "DORA Metrics",
				"kind":  "stat-cards",
				"data":  map[string]any{"lead_time_hours": 3.5},
			}, nil
		},
	}
	badWidget := &fakePluginTransport{
		manifest: pluginhost.Manifest{
			Name:     "bad-widget",
			Version:  "1.0.0",
			API:      "^1",
			Provides: []pluginhost.Capability{{Kind: "widget"}},
		},
		health: pluginhost.HealthStatus{OK: true},
		handler: func(_ context.Context, _ string, _ json.RawMessage) (any, *pluginhost.RPCError) {
			return nil, &pluginhost.RPCError{
				Code:    pluginhost.ErrCodeUpstreamTransient,
				Message: errors.New("upstream metrics store timeout").Error(),
			}
		},
	}

	_ = host.RegisterTransport("github", nonWidget)
	_ = host.RegisterTransport("good-widget", goodWidget)
	_ = host.RegisterTransport("bad-widget", badWidget)
	if err := host.Start(context.Background()); err != nil {
		t.Fatalf("start host: %v", err)
	}
	t.Cleanup(func() { _ = host.Close() })

	srv := NewServer(ServerDeps{
		Config:  testControlPlaneConfig(),
		Store:   st,
		Plugins: host,
		OperatorsJSON: `{
			"tok-alireza": {"actor_id": "alireza", "role": "operator"}
		}`,
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/widgets?range=7d", nil)
	req.Header.Set("Authorization", "Bearer tok-alireza")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/widgets: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp WidgetsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode widgets response: %v", err)
	}
	if len(resp.Widgets) != 2 {
		t.Fatalf("expected 2 widget panels, got %d: %+v", len(resp.Widgets), resp.Widgets)
	}
	byPlugin := map[string]WidgetPanel{}
	for _, w := range resp.Widgets {
		byPlugin[w.Plugin] = w
	}
	if gw := byPlugin["good-widget"]; gw.Title != "DORA Metrics" || gw.Kind != "stat-cards" || gw.Error != "" {
		t.Fatalf("unexpected good-widget panel: %+v", gw)
	}
	if bw := byPlugin["bad-widget"]; bw.Error == "" {
		t.Fatalf("expected error on bad-widget panel, got %+v", bw)
	}
	for _, m := range nonWidget.recordedMethods() {
		if m == pluginhost.MethodWidgetQuery {
			t.Fatalf("non-widget plugin should not receive widget.query")
		}
	}
}

func TestControlPlane_ConfigExposesRuntimePorts(t *testing.T) {
	resolved := ResolveRuntimePorts(func(key string) string {
		switch key {
		case "FACTORY_HOST_BIND_ADDR":
			return "127.0.0.1:8082"
		case "FACTORY_CORE_PORT":
			return "8082"
		case "FACTORY_VPN_BIND_ADDR":
			return "10.0.0.5"
		case "FACTORY_DASHBOARD_PORT":
			return "8083"
		default:
			return ""
		}
	}, ":8080")

	if resolved.BindAddr != "127.0.0.1:8082" || resolved.CorePort != 8082 ||
		resolved.DashboardAddr != "10.0.0.5:8083" || resolved.DashboardPort != 8083 {
		t.Fatalf("unexpected ResolveRuntimePorts output: %+v", resolved)
	}

	// FACTORY_CORE_PORT is the published host port. The host IP still comes from
	// FACTORY_HOST_BIND_ADDR, but a later edit of FACTORY_CORE_PORT moves the port.
	corePortWins := ResolveRuntimePorts(func(key string) string {
		switch key {
		case "FACTORY_HOST_BIND_ADDR":
			return "127.0.0.1:8084"
		case "FACTORY_CORE_PORT":
			return "9090"
		default:
			return ""
		}
	}, ":8080")
	if corePortWins.BindAddr != "127.0.0.1:9090" || corePortWins.CorePort != 9090 {
		t.Fatalf("expected FACTORY_CORE_PORT 9090 on the HOST_BIND host, got %+v", corePortWins)
	}
	hostBindOnly := ResolveRuntimePorts(func(key string) string {
		if key == "FACTORY_HOST_BIND_ADDR" {
			return "127.0.0.1:8084"
		}
		return ""
	}, ":8080")
	if hostBindOnly.BindAddr != "127.0.0.1:8084" || hostBindOnly.CorePort != 8084 {
		t.Fatalf("expected FACTORY_HOST_BIND_ADDR alone to supply 8084, got %+v", hostBindOnly)
	}

	// When no bind address is provided, FACTORY_CORE_PORT acts as fallback.
	fallbackCore := ResolveRuntimePorts(func(key string) string {
		if key == "FACTORY_CORE_PORT" {
			return "8090"
		}
		return ""
	}, "")
	if fallbackCore.BindAddr != "127.0.0.1:8090" || fallbackCore.CorePort != 8090 {
		t.Fatalf("expected FACTORY_CORE_PORT fallback 8090, got %+v", fallbackCore)
	}

	srv := NewServer(ServerDeps{
		Config: testControlPlaneConfig(),
		Ports:  resolved,
		OperatorsJSON: `{
			"tok-alireza": {"actor_id": "alireza", "role": "operator"}
		}`,
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	req.Header.Set("Authorization", "Bearer tok-alireza")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/config: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp ConfigResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode ConfigResponse: %v", err)
	}
	if resp.Ports == nil {
		t.Fatalf("expected non-nil Ports in ConfigResponse")
	}
	if resp.Ports.BindAddr != "127.0.0.1:8082" || resp.Ports.CorePort != 8082 ||
		resp.Ports.DashboardAddr != "10.0.0.5:8083" || resp.Ports.DashboardPort != 8083 {
		t.Fatalf("unexpected Ports in ConfigResponse: %+v", resp.Ports)
	}
}

func TestControlPlane_ConfigExposesGitSigningStatusWithoutLeakingSecrets(t *testing.T) {
	st := openTestStore(t)
	cfg := testControlPlaneConfig()
	cfg.Git.Signing = config.GitSigningConfig{
		Enabled:  true,
		Method:   "ssh",
		KeyEnv:   "FACTORY_GIT_SIGNING_KEY",
		SignTags: true,
	}

	const fakePrivateKey = "-----BEGIN OPENSSH PRIVATE KEY-----\nSUPER_SECRET_SIGNING_MATERIAL_DO_NOT_LEAK\n-----END OPENSSH PRIVATE KEY-----\n"

	srv := NewServer(ServerDeps{
		Config: cfg,
		Store:  st,
		OperatorsJSON: `{
			"tok-alireza": {"actor_id": "alireza", "role": "operator"}
		}`,
		LookupEnv: func(k string) (string, bool) {
			if k == "FACTORY_GIT_SIGNING_KEY" {
				return fakePrivateKey, true
			}
			return "", false
		},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	req.Header.Set("Authorization", "Bearer tok-alireza")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/config: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rawBody := rec.Body.String()
	for _, leaked := range []string{"SUPER_SECRET_SIGNING_MATERIAL_DO_NOT_LEAK", "BEGIN OPENSSH"} {
		if strings.Contains(rawBody, leaked) {
			t.Fatalf("GET /api/v1/config leaked signing key material %q:\n%s", leaked, rawBody)
		}
	}

	var resp ConfigResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode config response: %v", err)
	}
	if resp.GitSigning == nil {
		t.Fatalf("expected git_signing metadata in ConfigResponse")
	}
	if !resp.GitSigning.Enabled || resp.GitSigning.Method != "ssh" || !resp.GitSigning.SignTags || !resp.GitSigning.KeyConfigured {
		t.Fatalf("unexpected git_signing metadata: %+v", resp.GitSigning)
	}

	// Missing key reports key_configured=false.
	srvMissing := NewServer(ServerDeps{
		Config: cfg,
		Store:  st,
		OperatorsJSON: `{
			"tok-alireza": {"actor_id": "alireza", "role": "operator"}
		}`,
		LookupEnv: func(string) (string, bool) { return "", false },
	})
	rec2 := httptest.NewRecorder()
	srvMissing.Handler().ServeHTTP(rec2, req)
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/config (missing key): expected 200, got %d", rec2.Code)
	}
	var resp2 ConfigResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode config response 2: %v", err)
	}
	if resp2.GitSigning == nil || resp2.GitSigning.KeyConfigured {
		t.Fatalf("expected key_configured=false when key missing, got %+v", resp2.GitSigning)
	}
}
