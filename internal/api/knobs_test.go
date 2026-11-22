package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/Ali4mini/software-factory/internal/retro"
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

	srv := NewServer(ServerDeps{
		Config:             cfg,
		Store:              st,
		Scheduler:          sched,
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
		if len(list.Knobs) != 2 {
			t.Fatalf("expected 2 allowlisted knobs, got %d: %+v", len(list.Knobs), list.Knobs)
		}
		byKey := map[string]KnobState{}
		for _, k := range list.Knobs {
			byKey[k.Key] = k
		}
		conc, ok := byKey[KnobConcurrency]
		if !ok || conc.Value != 2 || conc.Default != 2 || conc.Min != 1 || conc.Max != 4 {
			t.Fatalf("unexpected concurrency knob state: %+v", conc)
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
		{"concurrency too low", "concurrency", `{"value":0}`},
		{"concurrency negative", "concurrency", `{"value":-1}`},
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
}
