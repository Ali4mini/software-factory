package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/retro"
	"github.com/Ali4mini/software-factory/internal/store"
)

type fakeRetroRunner struct {
	mu        sync.Mutex
	calls     []struct{ actor, mode string }
	summary   retro.RetroSummary
	err       error
	enteredCh chan struct{}
	blockCh   chan struct{}
}

func (f *fakeRetroRunner) RunRetro(ctx context.Context, triggerActor string, mode string) (retro.RetroSummary, error) {
	if f.enteredCh != nil {
		select {
		case f.enteredCh <- struct{}{}:
		default:
		}
	}
	if f.blockCh != nil {
		select {
		case <-f.blockCh:
		case <-ctx.Done():
			return retro.RetroSummary{}, ctx.Err()
		}
	}
	f.mu.Lock()
	f.calls = append(f.calls, struct{ actor, mode string }{actor: triggerActor, mode: mode})
	sum := f.summary
	err := f.err
	f.mu.Unlock()

	if sum.RunID == "" {
		sum.RunID = "retro-run-test"
	}
	sum.Mode = mode
	sum.TriggerActor = triggerActor
	return sum, err
}

func (f *fakeRetroRunner) snapshot() []struct{ actor, mode string } {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]struct{ actor, mode string }, len(f.calls))
	copy(out, f.calls)
	return out
}

func testRetroConfig() *config.Config {
	cfg := testConfig()
	cfg.Retro = config.RetroConfig{
		Enabled:        true,
		Plugin:         "builtin/retro",
		Harness:        "claude-code",
		Model:          "claude-sonnet-4-6",
		ScanCron:       "0 2 * * *",
		PRCron:         "0 3 * * 1",
		MaxPRsPerWeek:  3,
		MinOccurrences: 3,
		CoreRepo:       "Ali4mini/software-factory",
	}
	return cfg
}

func TestAPI_RetroStatusAndManualTriggerLogsActor(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	// Seed 2 project_pr actions (1 within 7d, 1 older than 7d) and 1 project_issue within 7d.
	if err := st.RecordRetroAction(ctx, store.RetroAction{
		ID:          "act-recent-pr",
		PatternHash: "hash-1",
		Occurrences: 4,
		ActionType:  store.RetroActionProjectPR,
		TargetURL:   "https://github.com/acme/demo-app/pull/10",
		CreatedAt:   now.Add(-24 * time.Hour),
	}); err != nil {
		t.Fatalf("seed recent pr action: %v", err)
	}
	if err := st.RecordRetroAction(ctx, store.RetroAction{
		ID:          "act-old-pr",
		PatternHash: "hash-2",
		Occurrences: 3,
		ActionType:  store.RetroActionProjectPR,
		TargetURL:   "https://github.com/acme/demo-app/pull/5",
		CreatedAt:   now.Add(-9 * 24 * time.Hour),
	}); err != nil {
		t.Fatalf("seed old pr action: %v", err)
	}
	if err := st.RecordRetroAction(ctx, store.RetroAction{
		ID:          "act-recent-issue",
		PatternHash: "hash-3",
		Occurrences: 5,
		ActionType:  store.RetroActionProjectIssue,
		TargetURL:   "https://github.com/acme/demo-app/issues/22",
		CreatedAt:   now.Add(-12 * time.Hour),
	}); err != nil {
		t.Fatalf("seed recent issue action: %v", err)
	}

	// Override max PRs per week via runtime knob to 5.
	if err := st.SetKnob(ctx, store.Knob{
		Key:       retro.KnobMaxPRsPerWeek,
		Value:     "5",
		UpdatedBy: "alireza",
	}); err != nil {
		t.Fatalf("set retro knob: %v", err)
	}

	runner := &fakeRetroRunner{
		summary: retro.RetroSummary{
			RunID:         "retro-run-42",
			ClustersFound: 2,
			PRsOpened:     1,
		},
	}

	srv := NewServer(ServerDeps{
		Config:        testRetroConfig(),
		Store:         st,
		RetroRunner:   runner,
		OperatorsJSON: `{"tok-op": {"actor_id": "alireza", "role": "operator"}}`,
	})

	// 1. GET /api/v1/retro returns config, effective knob cap, usage, cap_remaining, actions, and running=false.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/retro", nil)
		req.Header.Set("Authorization", "Bearer tok-op")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
		}
		var status RetroStatusResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
			t.Fatalf("decode retro status: %v", err)
		}
		if !status.Enabled || status.ScanCron != "0 2 * * *" || status.PRCron != "0 3 * * 1" {
			t.Fatalf("unexpected retro config fields: %+v", status)
		}
		if status.CoreRepo != "Ali4mini/software-factory" {
			t.Fatalf("unexpected core_repo: %q", status.CoreRepo)
		}
		if status.MaxPRsPerWeek != 5 || status.PRsUsedLast7d != 1 || status.CapRemaining != 4 {
			t.Fatalf("unexpected cap metrics (want 5/1/4): %+v", status)
		}
		if len(status.Actions) != 3 {
			t.Fatalf("expected 3 retro actions, got %d", len(status.Actions))
		}
		if status.Running {
			t.Fatalf("expected running=false")
		}
	}

	// 2. POST /api/v1/retro/run with empty body defaults to apply and passes operator actor_id.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/retro/run", nil)
		req.Header.Set("Authorization", "Bearer tok-op")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
		}
		var sum retro.RetroSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &sum); err != nil {
			t.Fatalf("decode retro summary: %v", err)
		}
		if sum.RunID != "retro-run-42" || sum.Mode != retro.ModeApply || sum.TriggerActor != "alireza" {
			t.Fatalf("unexpected retro summary: %+v", sum)
		}
	}

	// 3. POST /api/v1/retro/run with {"mode":"scan"} passes mode="scan" and actor_id.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/retro/run", bytes.NewBufferString(`{"mode":"scan"}`))
		req.Header.Set("Authorization", "Bearer tok-op")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK for scan, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	calls := runner.snapshot()
	if len(calls) != 2 {
		t.Fatalf("expected 2 RunRetro calls, got %d", len(calls))
	}
	if calls[0].actor != "alireza" || calls[0].mode != retro.ModeApply {
		t.Fatalf("unexpected first call: %+v", calls[0])
	}
	if calls[1].actor != "alireza" || calls[1].mode != retro.ModeScan {
		t.Fatalf("unexpected second call: %+v", calls[1])
	}
}

func TestAPI_RetroAuthValidationAndConcurrency(t *testing.T) {
	st := openTestStore(t)
	runner := &fakeRetroRunner{
		enteredCh: make(chan struct{}, 1),
		blockCh:   make(chan struct{}),
	}

	srv := NewServer(ServerDeps{
		Config:        testRetroConfig(),
		Store:         st,
		RetroRunner:   runner,
		OperatorsJSON: `{"valid-tok": "partner"}`,
	})

	// 1. Unauthenticated requests rejected with 401.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/retro"},
		{http.MethodPost, "/api/v1/retro/run"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s without auth: expected 401, got %d", tc.method, tc.path, rec.Code)
		}
	}

	// 2. Invalid mode and malformed JSON return 400.
	for _, body := range []string{`{"mode":"delete_all"}`, `{invalid-json`} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/retro/run", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer valid-tok")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %q: expected 400, got %d: %s", body, rec.Code, rec.Body.String())
		}
	}

	// 3. Concurrent run returns 409 Conflict and GET /api/v1/retro shows running=true.
	firstDone := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/retro/run", bytes.NewBufferString(`{"mode":"apply"}`))
		req.Header.Set("Authorization", "Bearer valid-tok")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		firstDone <- rec.Code
	}()

	<-runner.enteredCh

	// GET /api/v1/retro should report running: true while in progress.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/retro", nil)
		req.Header.Set("Authorization", "Bearer valid-tok")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/retro while running: expected 200, got %d", rec.Code)
		}
		var status RetroStatusResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if !status.Running {
			t.Fatalf("expected running=true while retro run is active")
		}
	}

	// Second concurrent POST /api/v1/retro/run returns 409 Conflict.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/retro/run", nil)
		req.Header.Set("Authorization", "Bearer valid-tok")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("concurrent POST /api/v1/retro/run: expected 409 Conflict, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	close(runner.blockCh)
	if code := <-firstDone; code != http.StatusOK {
		t.Fatalf("expected first POST /api/v1/retro/run to finish with 200, got %d", code)
	}

	// 4. Server without RetroRunner returns 503 Service Unavailable on POST /api/v1/retro/run.
	noRetroSrv := NewServer(ServerDeps{
		Config:        testRetroConfig(),
		Store:         st,
		OperatorsJSON: `{"valid-tok": "partner"}`,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/retro/run", nil)
	req.Header.Set("Authorization", "Bearer valid-tok")
	rec := httptest.NewRecorder()
	noRetroSrv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when retro runner unconfigured, got %d", rec.Code)
	}
}
