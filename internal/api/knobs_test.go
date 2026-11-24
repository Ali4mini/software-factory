package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/retro"
	"github.com/Ali4mini/software-factory/internal/statemachine"
	"github.com/Ali4mini/software-factory/internal/store"
)

type fakeConcurrencyScheduler struct {
	fakeScheduler
	mu          sync.Mutex
	concurrency int
	updates     []int
}

func (f *fakeConcurrencyScheduler) SetConcurrency(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.concurrency = n
	f.updates = append(f.updates, n)
}

func (f *fakeConcurrencyScheduler) recordedUpdates() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]int, len(f.updates))
	copy(out, f.updates)
	return out
}

func TestKnobs_EnforcesAllowlistBoundsAndLogsActorEvent(t *testing.T) {
	st := openTestStore(t)
	sched := &fakeConcurrencyScheduler{concurrency: 2}
	cfg := testRetroConfig() // Retro.MaxPRsPerWeek = 3

	var (
		hookMu      sync.Mutex
		hookUpdates []struct {
			key   string
			value int
		}
	)

	verifyGate := statemachine.NewVerifyGate(2)

	srv := NewServer(ServerDeps{
		Config:             cfg,
		Store:              st,
		Scheduler:          sched,
		VerifyGate:         verifyGate,
		DefaultConcurrency: 2,
		OperatorsJSON: `{
			"tok-alireza": {"actor_id": "alireza", "role": "operator"},
			"tok-hermes": {"actor_id": "hermes:demo", "role": "hermes"}
		}`,
		OnKnobUpdated: func(key string, value int) {
			hookMu.Lock()
			defer hookMu.Unlock()
			hookUpdates = append(hookUpdates, struct {
				key   string
				value int
			}{key: key, value: value})
		},
	})

	// 1. GET /api/v1/knobs returns allowlisted knobs with defaults and bounds (readable by operator & hermes).
	for _, tok := range []string{"tok-alireza", "tok-hermes"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/knobs", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/knobs (%s): expected 200, got %d: %s", tok, rec.Code, rec.Body.String())
		}
		var list ListKnobsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
			t.Fatalf("decode knobs list: %v", err)
		}
		if len(list.Knobs) != 3 {
			t.Fatalf("expected 3 allowlisted knobs, got %d: %+v", len(list.Knobs), list.Knobs)
		}
		byKey := map[string]KnobState{}
		for _, k := range list.Knobs {
			byKey[k.Key] = k
		}
		conc, ok := byKey[KnobConcurrency]
		if !ok || conc.Value != 2 || conc.Default != 2 || conc.Min != 1 || conc.Max != 32 {
			t.Fatalf("unexpected concurrency knob state: %+v", conc)
		}
		verifyConc, ok := byKey[KnobVerifyConcurrency]
		if !ok || verifyConc.Value != 2 || verifyConc.Default != 2 || verifyConc.Min != 1 || verifyConc.Max != 32 {
			t.Fatalf("unexpected verify_concurrency knob state: %+v", verifyConc)
		}
		retroCap, ok := byKey[KnobRetroMaxPRsPerWeek]
		if !ok || retroCap.Value != 3 || retroCap.Default != 3 || retroCap.Min != 0 || retroCap.Max != retro.MaxKnobWeeklyPRCap {
			t.Fatalf("unexpected retro_max_prs_per_week knob state: %+v", retroCap)
		}
	}

	// 2. Out-of-bounds, unknown keys, and non-integer payloads return 400 Bad Request (Review Focus #1).
	invalidCases := []struct {
		name string
		key  string
		body string
	}{
		{"concurrency too high", "concurrency", `{"value":999}`},
		{"concurrency above ceiling", "concurrency", `{"value":33}`},
		{"concurrency too low", "concurrency", `{"value":0}`},
		{"concurrency negative", "concurrency", `{"value":-1}`},
		{"verify_concurrency too high", "verify_concurrency", `{"value":33}`},
		{"verify_concurrency too low", "verify_concurrency", `{"value":0}`},
		{"retro cap just above max", "retro_max_prs_per_week", `{"value":21}`},
		{"retro cap too high", "retro_max_prs_per_week", `{"value":100}`},
		{"retro cap negative", "retro_max_prs_per_week", `{"value":-1}`},
		{"unknown knob key", "unknown_knob", `{"value":1}`},
		{"non-integer string", "concurrency", `{"value":"fast"}`},
		{"quoted integer string", "concurrency", `{"value":"2"}`},
		{"float value", "concurrency", `{"value":2.5}`},
		{"boolean value", "concurrency", `{"value":true}`},
		{"missing value", "concurrency", `{}`},
		{"malformed json", "concurrency", `{bad`},
		{"empty body", "concurrency", ``},
	}

	// Nil body directly invokes handlePatchKnob safely and returns 400.
	{
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/knobs/concurrency", nil)
		req.Body = nil
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("nil body: expected 400 Bad Request, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPatch, "/api/v1/knobs/"+tc.key, bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer tok-alireza")
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: expected 400 Bad Request, got %d: %s", tc.name, rec.Code, rec.Body.String())
			}
		})
	}

	// Ensure zero invalid knobs were persisted or emitted as events.
	persisted, err := st.ListKnobs(context.Background())
	if err != nil {
		t.Fatalf("list persisted knobs: %v", err)
	}
	if len(persisted) != 0 {
		t.Fatalf("expected 0 persisted knobs after invalid attempts, got %+v", persisted)
	}
	eventsBefore, err := st.ListEvents(context.Background(), "", 0)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(eventsBefore) != 0 {
		t.Fatalf("expected 0 events after invalid attempts, got %+v", eventsBefore)
	}

	// 3. Hermes role is rejected with 403 Forbidden even on valid knob update.
	{
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/knobs/concurrency", bytes.NewBufferString(`{"value":3}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer tok-hermes")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("hermes PATCH knob: expected 403 Forbidden, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	// 4. Valid operator update persists to SQLite, emits knob_updated event with actor_id, and invokes live hooks.
	{
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/knobs/concurrency", bytes.NewBufferString(`{"value":4}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("valid PATCH concurrency: expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
		}
		var ks KnobState
		if err := json.Unmarshal(rec.Body.Bytes(), &ks); err != nil {
			t.Fatalf("decode updated knob: %v", err)
		}
		if ks.Key != "concurrency" || ks.Value != 4 || ks.UpdatedBy != "alireza" || ks.UpdatedAt == nil {
			t.Fatalf("unexpected updated knob response: %+v", ks)
		}
	}

	// Verify SQLite runtime_knobs persistence.
	dbKnob, err := st.GetKnob(context.Background(), "concurrency")
	if err != nil {
		t.Fatalf("get persisted concurrency knob: %v", err)
	}
	if dbKnob.Value != "4" || dbKnob.UpdatedBy != "alireza" {
		t.Fatalf("unexpected persisted knob row: %+v", dbKnob)
	}

	// Verify live scheduler hook and OnKnobUpdated callback invoked.
	if updates := sched.recordedUpdates(); len(updates) != 1 || updates[0] != 4 {
		t.Fatalf("expected scheduler SetConcurrency(4), got %v", updates)
	}
	hookMu.Lock()
	if len(hookUpdates) != 1 || hookUpdates[0].key != "concurrency" || hookUpdates[0].value != 4 {
		t.Fatalf("expected OnKnobUpdated(concurrency, 4), got %+v", hookUpdates)
	}
	hookMu.Unlock()

	// Verify knob_updated audit event recorded with human actor_id.
	events, err := st.ListEvents(context.Background(), "", 0)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	var foundEvent *store.Event
	for i := range events {
		if events[i].EventType == "knob_updated" {
			foundEvent = &events[i]
		}
	}
	if foundEvent == nil {
		t.Fatalf("expected knob_updated event, got %+v", events)
	}
	if foundEvent.ActorType != ActorTypeHuman || foundEvent.ActorID != "alireza" {
		t.Fatalf("expected human/alireza on knob_updated event, got %s/%s", foundEvent.ActorType, foundEvent.ActorID)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(foundEvent.PayloadJSON), &payload); err != nil {
		t.Fatalf("unmarshal event payload: %v", err)
	}
	if payload["key"] != "concurrency" || payload["value"] != float64(4) {
		t.Fatalf("unexpected knob_updated payload: %+v", payload)
	}

	// 5. Boundary values for retro_max_prs_per_week (0 and 20) succeed and reflect in GET /api/v1/knobs & /api/v1/retro.
	for _, val := range []int{0, 20} {
		body, _ := json.Marshal(map[string]int{"value": val})
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/knobs/retro_max_prs_per_week", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH retro_max_prs_per_week=%d: expected 200, got %d: %s", val, rec.Code, rec.Body.String())
		}
	}

	// GET /api/v1/retro observes the updated cap (20).
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/retro", nil)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/retro: expected 200, got %d", rec.Code)
		}
		var rs RetroStatusResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &rs); err != nil {
			t.Fatalf("decode retro status: %v", err)
		}
		if rs.MaxPRsPerWeek != 20 {
			t.Fatalf("expected retro max_prs_per_week=20 after knob update, got %d", rs.MaxPRsPerWeek)
		}
	}

	// GET /api/v1/knobs reflects updated values & updated_by.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/knobs", nil)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/knobs after update: expected 200, got %d", rec.Code)
		}
		var list ListKnobsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
			t.Fatalf("decode knobs list: %v", err)
		}
		for _, k := range list.Knobs {
			if k.Key == "concurrency" && (k.Value != 4 || k.UpdatedBy != "alireza") {
				t.Fatalf("unexpected concurrency after update: %+v", k)
			}
			if k.Key == "retro_max_prs_per_week" && (k.Value != 20 || k.UpdatedBy != "alireza") {
				t.Fatalf("unexpected retro_max_prs_per_week after update: %+v", k)
			}
		}
	}

	// 6. Raised ceiling: concurrency=12 and verify_concurrency=4 succeed and update VerifyGate live.
	{
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/knobs/concurrency", bytes.NewBufferString(`{"value":12}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH concurrency=12: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	}
	{
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/knobs/verify_concurrency", bytes.NewBufferString(`{"value":4}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH verify_concurrency=4: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if got := verifyGate.Limit(); got != 4 {
			t.Fatalf("expected verifyGate.Limit() == 4 after knob update, got %d", got)
		}
	}
}

func TestCapacityAndHealth_ExposeTwoTierAndWaitingBreakdown(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	// Seed runs in different waiting states to verify waiting_slot vs waiting_model.
	seedRun := func(id string, issue int, status string) {
		t.Helper()
		if err := st.CreateRun(ctx, store.Run{
			ID:          id,
			IssueNumber: issue,
			IssueTitle:  "Issue " + id,
			Status:      status,
			CurrentStep: "spec",
			RiskLevel:   "low",
		}); err != nil {
			t.Fatalf("CreateRun(%s): %v", id, err)
		}
	}
	seedRun("run-queued-1", 101, "queued")
	seedRun("run-queued-2", 102, "queued")
	seedRun("run-preempted-1", 103, "preempted")
	seedRun("run-quota-1", 104, "waiting_quota")
	seedRun("run-quota-2", 105, "waiting_quota")
	seedRun("run-human-1", 106, "waiting_human")

	gate := statemachine.NewVerifyGate(2)
	rel1, err := gate.Acquire(ctx, "run-active-1")
	if err != nil {
		t.Fatalf("Acquire 1: %v", err)
	}
	defer rel1()
	rel2, err := gate.Acquire(ctx, "run-active-2")
	if err != nil {
		t.Fatalf("Acquire 2: %v", err)
	}
	defer rel2()

	// Queue a third run on the heavy verify tier.
	queuedCtx, cancelQueued := context.WithCancel(ctx)
	defer cancelQueued()
	queuedDone := make(chan struct{})
	go func() {
		defer close(queuedDone)
		rel, acqErr := gate.Acquire(queuedCtx, "run-active-3")
		if acqErr == nil && rel != nil {
			rel()
		}
	}()
	// Wait until gate reflects 1 queued waiter.
	for gate.Status().Queued != 1 {
		// spin briefly
	}

	cfg := &config.Config{
		Project: config.ProjectConfig{Name: "small-vps"},
		Concurrency: config.ConcurrencyConfig{
			AgentSlots:  10,
			VerifySlots: 2,
			MaxSlots:    32,
		},
		Sandbox: config.SandboxConfig{
			Backend:     "host",
			CPULimit:    "1.0",
			MemoryLimit: "2g",
			IOWeight:    100,
		},
	}

	sched := &fakeTwoTierScheduler{
		activeIDs: []string{"run-active-1", "run-active-2", "run-active-3"},
		limit:     10,
	}

	srv := NewServer(ServerDeps{
		Config:     cfg,
		Store:      st,
		Scheduler:  sched,
		VerifyGate: gate,
		OperatorsJSON: `{
			"tok-op": {"actor_id": "alireza", "role": "operator"}
		}`,
	})

	// 1. Check GET /api/v1/capacity
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/capacity", nil)
		req.Header.Set("Authorization", "Bearer tok-op")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/capacity: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var capResp CapacityResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &capResp); err != nil {
			t.Fatalf("decode capacity: %v", err)
		}
		if capResp.TenantCaps.Backend != "host" {
			t.Fatalf("TenantCaps.Backend = %q, want host", capResp.TenantCaps.Backend)
		}
		if capResp.AgentActive != 3 || capResp.AgentLimit != 10 {
			t.Fatalf("agent tier = %d/%d, want 3/10", capResp.AgentActive, capResp.AgentLimit)
		}
		if capResp.VerifyActive != 2 || capResp.VerifyLimit != 2 || capResp.VerifyQueued != 1 {
			t.Fatalf("verify tier = active:%d limit:%d queued:%d, want 2/2 queued=1", capResp.VerifyActive, capResp.VerifyLimit, capResp.VerifyQueued)
		}
		if capResp.WaitingSlot != 3 {
			t.Fatalf("WaitingSlot = %d, want 3 (2 queued + 1 preempted)", capResp.WaitingSlot)
		}
		if capResp.WaitingModel != 2 {
			t.Fatalf("WaitingModel = %d, want 2", capResp.WaitingModel)
		}
		if capResp.WaitingHuman != 1 {
			t.Fatalf("WaitingHuman = %d, want 1", capResp.WaitingHuman)
		}
	}

	// 2. Check GET /api/v1/health includes compact capacity summary
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/health: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var health HealthResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
			t.Fatalf("decode health: %v", err)
		}
		if health.Capacity == nil {
			t.Fatalf("expected non-nil health.Capacity")
		}
		if health.Capacity.AgentActive != 3 || health.Capacity.AgentLimit != 10 ||
			health.Capacity.VerifyActive != 2 || health.Capacity.VerifyLimit != 2 ||
			health.Capacity.VerifyQueued != 1 || health.Capacity.WaitingSlot != 3 ||
			health.Capacity.WaitingModel != 2 {
			t.Fatalf("unexpected health.Capacity: %+v", health.Capacity)
		}
	}

	cancelQueued()
	<-queuedDone
}

type fakeTwoTierScheduler struct {
	fakeScheduler
	activeIDs []string
	limit     int
}

func (f *fakeTwoTierScheduler) ActiveRunIDs() []string { return f.activeIDs }
func (f *fakeTwoTierScheduler) IsPaused() bool         { return false }
func (f *fakeTwoTierScheduler) Concurrency() int       { return f.limit }
