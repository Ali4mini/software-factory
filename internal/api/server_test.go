package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/statemachine"
	"github.com/Ali4mini/software-factory/internal/store"
)

type fakePluginCall struct {
	Plugin string
	Method string
	Params any
}

type fakePlugins struct {
	mu           sync.Mutex
	calls        []fakePluginCall
	createResult statemachine.CreateIssueResult
	createErr    error
	health       map[string]pluginhost.HealthStatus
}

func (f *fakePlugins) Call(_ context.Context, pluginName, method string, params, out any) error {
	f.mu.Lock()
	f.calls = append(f.calls, fakePluginCall{
		Plugin: pluginName,
		Method: method,
		Params: params,
	})
	res := f.createResult
	err := f.createErr
	f.mu.Unlock()

	if err != nil {
		return err
	}
	if method == pluginhost.MethodSourceCreateIssue && out != nil {
		b, mErr := json.Marshal(res)
		if mErr != nil {
			return mErr
		}
		return json.Unmarshal(b, out)
	}
	return nil
}

func (f *fakePlugins) Health(_ context.Context) map[string]pluginhost.HealthStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]pluginhost.HealthStatus, len(f.health))
	for k, v := range f.health {
		out[k] = v
	}
	return out
}

func (f *fakePlugins) recordedCalls() []fakePluginCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

type fakeScheduler struct {
	mu       sync.Mutex
	enqueued []string
	err      error
}

func (f *fakeScheduler) Enqueue(_ context.Context, runID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.enqueued = append(f.enqueued, runID)
	return nil
}

func (f *fakeScheduler) Pause(_ string)  {}
func (f *fakeScheduler) Resume(_ string) {}

func (f *fakeScheduler) ids() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.enqueued)
}

func testConfig() *config.Config {
	return &config.Config{
		APIVersion: "v1",
		Project: config.ProjectConfig{
			Name:          "demo-app",
			Repo:          "acme/demo-app",
			DefaultBranch: "main",
			BranchPrefix:  "factory/",
			TriggerLabel:  "factory",
			WaitingLabel:  "factory:waiting-human",
			RiskyLabel:    "factory:needs-human",
		},
	}
}

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestParseOperatorsJSON(t *testing.T) {
	raw := `{
		"tok-simple": "alireza",
		"tok-structured": {"actor_id": "partner", "role": "viewer"},
		"tok-default-role": {"actor_id": "hermes:demo"}
	}`

	ops, err := ParseOperatorsJSON(raw)
	if err != nil {
		t.Fatalf("ParseOperatorsJSON returned error: %v", err)
	}
	if len(ops) != 3 {
		t.Fatalf("expected 3 operators, got %d", len(ops))
	}
	if ops["tok-simple"] != (Operator{ActorID: "alireza", Role: "operator"}) {
		t.Fatalf("unexpected simple operator: %+v", ops["tok-simple"])
	}
	if ops["tok-structured"] != (Operator{ActorID: "partner", Role: "viewer"}) {
		t.Fatalf("unexpected structured operator: %+v", ops["tok-structured"])
	}
	if ops["tok-default-role"] != (Operator{ActorID: "hermes:demo", Role: "operator"}) {
		t.Fatalf("unexpected default-role operator: %+v", ops["tok-default-role"])
	}

	emptyOps, err := ParseOperatorsJSON("")
	if err != nil || len(emptyOps) != 0 {
		t.Fatalf("expected empty map for empty input, got %v, %v", emptyOps, err)
	}

	if _, err := ParseOperatorsJSON(`{"tok": ""}`); err == nil {
		t.Fatalf("expected error for empty actor_id")
	}
	if _, err := ParseOperatorsJSON(`not-json`); err == nil {
		t.Fatalf("expected error for malformed json")
	}
}

func TestAPI_SubmitCreatesBackingGitHubIssueAndEnqueuesRun(t *testing.T) {
	st := openTestStore(t)
	plugins := &fakePlugins{
		createResult: statemachine.CreateIssueResult{
			IssueNumber: 42,
			URL:         "https://github.com/acme/demo-app/issues/42",
		},
		health: map[string]pluginhost.HealthStatus{
			"github": {OK: true, Detail: "ready"},
		},
	}
	sched := &fakeScheduler{}

	srv := NewServer(ServerDeps{
		Config:        testConfig(),
		Store:         st,
		Scheduler:     sched,
		Plugins:       plugins,
		OperatorsJSON: `{"secret-tok-1": {"actor_id": "alireza", "role": "operator"}}`,
		Version:       "0.1.0-test",
	})

	body := bytes.NewBufferString(`{"title":"Add health endpoint","body":"Implement /healthz","labels":["enhancement"]}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/submit", body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer secret-tok-1")

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp SubmitResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode submit response: %v", err)
	}
	if resp.RunID == "" {
		t.Fatalf("expected non-empty run_id")
	}
	if resp.IssueNumber != 42 {
		t.Fatalf("expected issue_number 42, got %d", resp.IssueNumber)
	}
	if resp.IssueURL != "https://github.com/acme/demo-app/issues/42" {
		t.Fatalf("unexpected issue_url: %q", resp.IssueURL)
	}

	// Verify GitHub plugin call.
	calls := plugins.recordedCalls()
	if len(calls) != 1 {
		t.Fatalf("expected 1 plugin call, got %d", len(calls))
	}
	if calls[0].Plugin != "github" || calls[0].Method != pluginhost.MethodSourceCreateIssue {
		t.Fatalf("unexpected plugin call: %+v", calls[0])
	}
	createParams, ok := calls[0].Params.(statemachine.CreateIssueParams)
	if !ok {
		t.Fatalf("expected CreateIssueParams, got %T", calls[0].Params)
	}
	if createParams.Repo != "acme/demo-app" || createParams.Title != "Add health endpoint" || createParams.Body != "Implement /healthz" {
		t.Fatalf("unexpected create params: %+v", createParams)
	}
	if !slices.Contains(createParams.Labels, "factory") || !slices.Contains(createParams.Labels, "enhancement") {
		t.Fatalf("expected trigger label and user labels, got %v", createParams.Labels)
	}

	// Verify Run persisted in SQLite.
	run, err := st.GetRun(context.Background(), resp.RunID)
	if err != nil {
		t.Fatalf("get persisted run: %v", err)
	}
	if run.Status != "queued" || run.CurrentStep != "spec" || run.IssueNumber != 42 || run.Branch != "factory/issue-42" {
		t.Fatalf("unexpected persisted run: %+v", run)
	}

	// Verify scheduler.Enqueue called.
	if enq := sched.ids(); len(enq) != 1 || enq[0] != resp.RunID {
		t.Fatalf("expected run %s enqueued, got %v", resp.RunID, enq)
	}

	// Verify run_submitted audit event records authenticated actor_id.
	events, err := st.ListEvents(context.Background(), resp.RunID, 0)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	foundSubmitted := false
	for _, ev := range events {
		if ev.EventType == "run_submitted" {
			foundSubmitted = true
			if ev.ActorType != "human" || ev.ActorID != "alireza" {
				t.Fatalf("expected human/alireza actor on run_submitted, got %s/%s", ev.ActorType, ev.ActorID)
			}
		}
	}
	if !foundSubmitted {
		t.Fatalf("expected run_submitted event, got %+v", events)
	}
}

func TestAPI_MutatingEndpointsRejectMissingOrInvalidToken(t *testing.T) {
	st := openTestStore(t)
	plugins := &fakePlugins{
		createResult: statemachine.CreateIssueResult{IssueNumber: 99, URL: "https://github.com/acme/demo-app/issues/99"},
	}
	sched := &fakeScheduler{}

	srv := NewServer(ServerDeps{
		Config:        testConfig(),
		Store:         st,
		Scheduler:     sched,
		Plugins:       plugins,
		OperatorsJSON: `{"valid-token": "alireza"}`,
	})

	cases := []struct {
		name string
		auth string
	}{
		{name: "missing header", auth: ""},
		{name: "wrong scheme", auth: "Basic dXNlcjpwYXNz"},
		{name: "empty bearer", auth: "Bearer "},
		{name: "wrong token", auth: "Bearer wrong-token"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/submit", bytes.NewBufferString(`{"title":"Test"}`))
			req.Header.Set("Content-Type", "application/json")
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}

			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("expected 401 Unauthorized, got %d: %s", rec.Code, rec.Body.String())
			}
		})
	}

	if calls := plugins.recordedCalls(); len(calls) != 0 {
		t.Fatalf("expected 0 plugin calls on unauthorized requests, got %d", len(calls))
	}
	if enq := sched.ids(); len(enq) != 0 {
		t.Fatalf("expected 0 enqueued runs on unauthorized requests, got %d", len(enq))
	}
}

func TestAPI_HealthRunsAndRunDetail(t *testing.T) {
	st := openTestStore(t)
	plugins := &fakePlugins{
		health: map[string]pluginhost.HealthStatus{
			"github":  {OK: true, Detail: "ready"},
			"planner": {OK: true, Detail: "ready"},
		},
	}

	srv := NewServer(ServerDeps{
		Config:        testConfig(),
		Store:         st,
		Scheduler:     &fakeScheduler{},
		Plugins:       plugins,
		OperatorsJSON: `{"test-op-tok": "alireza"}`,
		Version:       "0.1.0",
	})

	// 1. Public GET /api/v1/health succeeds without auth.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK for health, got %d: %s", rec.Code, rec.Body.String())
		}
		var h HealthResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &h); err != nil {
			t.Fatalf("decode health response: %v", err)
		}
		if !h.OK || !h.SQLite.OK || !h.Plugins["github"].OK || h.Version != "0.1.0" {
			t.Fatalf("unexpected health response: %+v", h)
		}
	}

	// 2. Seed runs, steps, artifacts, and events.
	ctx := context.Background()
	now := time.Now().UTC()
	if err := st.CreateRun(ctx, store.Run{
		ID:          "run-1",
		IssueNumber: 1,
		IssueTitle:  "First issue",
		IssueURL:    "https://github.com/acme/demo-app/issues/1",
		Branch:      "factory/issue-1",
		Status:      "merged",
		CurrentStep: "release",
		RiskLevel:   "low",
		RiskReasons: []string{},
		CreatedAt:   now.Add(-2 * time.Minute),
		UpdatedAt:   now.Add(-2 * time.Minute),
	}); err != nil {
		t.Fatalf("seed run-1: %v", err)
	}
	if err := st.CreateRun(ctx, store.Run{
		ID:          "run-2",
		IssueNumber: 2,
		IssueTitle:  "Risky migration",
		IssueURL:    "https://github.com/acme/demo-app/issues/2",
		Branch:      "factory/issue-2",
		Status:      "held_for_human",
		CurrentStep: "release",
		RiskLevel:   "high",
		RiskReasons: []string{"matched path migrations/**"},
		CreatedAt:   now.Add(-1 * time.Minute),
		UpdatedAt:   now.Add(-1 * time.Minute),
	}); err != nil {
		t.Fatalf("seed run-2: %v", err)
	}
	if err := st.SaveStep(ctx, store.Step{
		ID:        "step-1",
		RunID:     "run-2",
		StepName:  "spec",
		Status:    "completed",
		Harness:   "claude-code",
		Model:     "claude-sonnet-4-6",
		StartedAt: now,
	}); err != nil {
		t.Fatalf("seed step: %v", err)
	}
	if err := st.SaveArtifact(ctx, store.Artifact{
		ID:          "art-1",
		RunID:       "run-2",
		StepID:      "step-1",
		Kind:        "spec",
		ContentPath: "/data/artifacts/run-2/spec.md",
		SHA256:      "abc123",
	}); err != nil {
		t.Fatalf("seed artifact: %v", err)
	}
	ev1ID, err := st.AppendEvent(ctx, store.Event{
		RunID:     "run-2",
		EventType: "run_submitted",
		ActorType: "human",
		ActorID:   "alireza",
	})
	if err != nil {
		t.Fatalf("seed event 1: %v", err)
	}
	if _, err := st.AppendEvent(ctx, store.Event{
		RunID:     "run-2",
		EventType: "step_finished",
		ActorType: "agent",
		ActorID:   "planner",
	}); err != nil {
		t.Fatalf("seed event 2: %v", err)
	}

	// 3. GET /api/v1/runs with filters.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/runs?status=held_for_human&risk_level=high&limit=5", nil)
		req.Header.Set("Authorization", "Bearer test-op-tok")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
		}
		var list ListRunsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
			t.Fatalf("decode runs list: %v", err)
		}
		if len(list.Runs) != 1 || list.Runs[0].ID != "run-2" {
			t.Fatalf("expected only run-2, got %+v", list.Runs)
		}
	}

	// 4. GET /api/v1/runs/{id} returns run + steps + artifacts.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/run-2", nil)
		req.Header.Set("Authorization", "Bearer test-op-tok")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
		}
		var detail RunDetailResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
			t.Fatalf("decode run detail: %v", err)
		}
		if detail.Run.ID != "run-2" || len(detail.Steps) != 1 || len(detail.Artifacts) != 1 {
			t.Fatalf("unexpected run detail: %+v", detail)
		}
	}

	// 5. GET /api/v1/runs/{id}/events supports ?after_id=.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/run-2/events?after_id="+jsonNumber(ev1ID), nil)
		req.Header.Set("Authorization", "Bearer test-op-tok")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
		}
		var evResp RunEventsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &evResp); err != nil {
			t.Fatalf("decode run events: %v", err)
		}
		if len(evResp.Events) != 1 || evResp.Events[0].EventType != "step_finished" {
			t.Fatalf("expected only step_finished after %d, got %+v", ev1ID, evResp.Events)
		}
	}

	// 6. GET /api/v1/runs/does-not-exist returns 404.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/does-not-exist", nil)
		req.Header.Set("Authorization", "Bearer test-op-tok")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 Not Found, got %d", rec.Code)
		}
	}

	// 7. Invalid query parameters and empty submit title return 400 Bad Request.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/runs?limit=notanint", nil)
		req.Header.Set("Authorization", "Bearer test-op-tok")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid limit, got %d", rec.Code)
		}
	}
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/run-2/events?after_id=-5", nil)
		req.Header.Set("Authorization", "Bearer test-op-tok")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for negative after_id, got %d", rec.Code)
		}
	}
	{
		authSrv := NewServer(ServerDeps{
			Config:        testConfig(),
			Store:         st,
			Scheduler:     &fakeScheduler{},
			Plugins:       plugins,
			OperatorsJSON: `{"short-tok": "partner"}`,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/submit", bytes.NewBufferString(`{"title":"   "}`))
		req.Header.Set("Authorization", "Bearer short-tok")
		rec := httptest.NewRecorder()
		authSrv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for empty title, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	// 8. Degraded plugin health returns 503 Service Unavailable.
	{
		plugins.mu.Lock()
		plugins.health["github"] = pluginhost.HealthStatus{OK: false, Detail: "process exited"}
		plugins.mu.Unlock()

		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 Service Unavailable when degraded, got %d: %s", rec.Code, rec.Body.String())
		}
	}
}

func jsonNumber(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
