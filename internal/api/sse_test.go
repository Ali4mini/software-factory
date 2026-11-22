package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/preemption"
	"github.com/Ali4mini/software-factory/internal/store"
)

type sseFrame struct {
	ID    string
	Event string
	Data  string
}

func readSSEFrames(t *testing.T, body io.Reader, count int, timeout time.Duration) []sseFrame {
	t.Helper()

	type result struct {
		frames []sseFrame
		err    error
	}
	ch := make(chan result, 1)
	go func() {
		scanner := bufio.NewScanner(body)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

		var frames []sseFrame
		var cur sseFrame
		var dataLines []string

		flushFrame := func() {
			if cur.ID == "" && cur.Event == "" && len(dataLines) == 0 {
				return
			}
			cur.Data = strings.Join(dataLines, "\n")
			frames = append(frames, cur)
			cur = sseFrame{}
			dataLines = nil
		}

		for scanner.Scan() {
			line := scanner.Text()
			if line == "" {
				flushFrame()
				if len(frames) >= count {
					ch <- result{frames: frames}
					return
				}
				continue
			}
			if strings.HasPrefix(line, ":") {
				continue
			}
			field, val, hasColon := strings.Cut(line, ":")
			if hasColon {
				val = strings.TrimPrefix(val, " ")
			}
			switch field {
			case "id":
				cur.ID = val
			case "event":
				cur.Event = val
			case "data":
				dataLines = append(dataLines, val)
			}
		}
		ch <- result{frames: frames, err: scanner.Err()}
	}()

	select {
	case res := <-ch:
		if res.err != nil {
			t.Fatalf("read SSE stream: %v", res.err)
		}
		if len(res.frames) < count {
			t.Fatalf("expected %d SSE frames, got %d (%+v)", count, len(res.frames), res.frames)
		}
		return res.frames
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for %d SSE frames", count)
		return nil
	}
}

func TestSSE_StreamsLiveEventsAndReplaysFromLastEventID(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	// Seed two runs so we can verify ?run_id= filtering too.
	for _, r := range []store.Run{
		{
			ID:          "run-sse-1",
			IssueNumber: 101,
			IssueTitle:  "First SSE run",
			IssueURL:    "https://github.com/acme/demo-app/issues/101",
			Branch:      "factory/issue-101",
			Status:      "running",
			CurrentStep: "build",
			RiskLevel:   "low",
			RiskReasons: []string{},
		},
		{
			ID:          "run-sse-other",
			IssueNumber: 102,
			IssueTitle:  "Other run",
			IssueURL:    "https://github.com/acme/demo-app/issues/102",
			Branch:      "factory/issue-102",
			Status:      "running",
			CurrentStep: "spec",
			RiskLevel:   "low",
			RiskReasons: []string{},
		},
	} {
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatalf("seed run %s: %v", r.ID, err)
		}
	}

	ev1ID, err := st.AppendEvent(ctx, store.Event{
		RunID:       "run-sse-1",
		EventType:   "run_submitted",
		ActorType:   "human",
		ActorID:     "alireza",
		PayloadJSON: `{"step":"init"}`,
	})
	if err != nil {
		t.Fatalf("append ev1: %v", err)
	}
	if _, err := st.AppendEvent(ctx, store.Event{
		RunID:       "run-sse-other",
		EventType:   "run_submitted",
		ActorType:   "human",
		ActorID:     "partner",
		PayloadJSON: `{"other":true}`,
	}); err != nil {
		t.Fatalf("append other event: %v", err)
	}
	ev2ID, err := st.AppendEvent(ctx, store.Event{
		RunID:       "run-sse-1",
		EventType:   "step_finished",
		ActorType:   "agent",
		ActorID:     "planner",
		PayloadJSON: `{"step":"spec"}`,
	})
	if err != nil {
		t.Fatalf("append ev2: %v", err)
	}

	srv := NewServer(ServerDeps{
		Config:               testConfig(),
		Store:                st,
		Scheduler:            &fakeScheduler{},
		OperatorsJSON:        `{"sse-tok": "alireza"}`,
		SSEPollInterval:      15 * time.Millisecond,
		SSEHeartbeatInterval: 200 * time.Millisecond,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Initial connection receives historical events for run-sse-1, then live event.
	reqCtx, cancelReq := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, ts.URL+"/api/v1/events/stream?run_id=run-sse-1", nil)
	if err != nil {
		t.Fatalf("new sse request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer sse-tok")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("connect sse: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream Content-Type, got %q", ct)
	}

	initialFrames := readSSEFrames(t, resp.Body, 2, 2*time.Second)
	if initialFrames[0].ID != fmt.Sprintf("%d", ev1ID) || initialFrames[0].Event != "run_submitted" {
		t.Fatalf("unexpected frame 0: %+v", initialFrames[0])
	}
	if initialFrames[1].ID != fmt.Sprintf("%d", ev2ID) || initialFrames[1].Event != "step_finished" {
		t.Fatalf("unexpected frame 1: %+v", initialFrames[1])
	}

	// Emit a live event while connected.
	ev3ID, err := st.AppendEvent(ctx, store.Event{
		RunID:       "run-sse-1",
		EventType:   "verify_passed",
		ActorType:   "system",
		ActorID:     "verify",
		PayloadJSON: `{"ok":true}`,
	})
	if err != nil {
		t.Fatalf("append ev3: %v", err)
	}
	liveFrames := readSSEFrames(t, resp.Body, 1, 2*time.Second)
	if liveFrames[0].ID != fmt.Sprintf("%d", ev3ID) || liveFrames[0].Event != "verify_passed" {
		t.Fatalf("unexpected live frame: %+v", liveFrames[0])
	}
	var decodedEv store.Event
	if err := json.Unmarshal([]byte(liveFrames[0].Data), &decodedEv); err != nil {
		t.Fatalf("decode SSE event JSON: %v", err)
	}
	if decodedEv.ID != ev3ID || decodedEv.RunID != "run-sse-1" {
		t.Fatalf("unexpected decoded live event: %+v", decodedEv)
	}

	cancelReq()
	_ = resp.Body.Close()

	// 2. Append missed event while disconnected, then reconnect with Last-Event-ID = ev2ID.
	ev4ID, err := st.AppendEvent(ctx, store.Event{
		RunID:       "run-sse-1",
		EventType:   "run_finished",
		ActorType:   "system",
		ActorID:     "engine",
		PayloadJSON: `{"status":"merged"}`,
	})
	if err != nil {
		t.Fatalf("append ev4: %v", err)
	}

	reconnCtx, cancelReconn := context.WithCancel(context.Background())
	defer cancelReconn()
	reconnReq, err := http.NewRequestWithContext(reconnCtx, http.MethodGet, ts.URL+"/api/v1/events/stream?run_id=run-sse-1&after_id=0", nil)
	if err != nil {
		t.Fatalf("new reconnect request: %v", err)
	}
	reconnReq.Header.Set("Authorization", "Bearer sse-tok")
	reconnReq.Header.Set("Last-Event-ID", fmt.Sprintf("%d", ev2ID))

	reconnResp, err := ts.Client().Do(reconnReq)
	if err != nil {
		t.Fatalf("reconnect sse: %v", err)
	}
	defer reconnResp.Body.Close()

	replayed := readSSEFrames(t, reconnResp.Body, 2, 2*time.Second)
	gotIDs := []string{replayed[0].ID, replayed[1].ID}
	wantIDs := []string{fmt.Sprintf("%d", ev3ID), fmt.Sprintf("%d", ev4ID)}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("expected replayed IDs %v without duplicates, got %v", wantIDs, gotIDs)
	}
}

type fakeCapacityScheduler struct {
	fakeScheduler
	active []string
	paused bool
}

func (f *fakeCapacityScheduler) ActiveRunIDs() []string { return slices.Clone(f.active) }
func (f *fakeCapacityScheduler) IsPaused() bool         { return f.paused }

type fakePreemptionProbe struct{}

func (fakePreemptionProbe) LoadAvgRatio() (float64, error)            { return 0.42, nil }
func (fakePreemptionProbe) FreeMemMB() (int64, error)                 { return 4096, nil }
func (fakePreemptionProbe) ActiveCIProcess([]string) (string, bool)   { return "", false }
func (fakePreemptionProbe) AnyLockFileExists([]string) (string, bool) { return "", false }

func TestAPI_CapacityEndpointReturnsCapsActiveRunsAndPreemption(t *testing.T) {
	st := openTestStore(t)
	cfg := testConfig()
	cfg.Sandbox = config.SandboxConfig{
		DevcontainerDir: ".devcontainer",
		CPULimit:        "1.5",
		MemoryLimit:     "3g",
		IOWeight:        150,
		WorkDir:         "/workspace",
		StepTimeout:     25 * time.Minute,
	}
	cfg.Preemption = config.PreemptionConfig{
		Enabled:         true,
		PollInterval:    5 * time.Millisecond,
		MaxLoadAvgRatio: 0.85,
		MinFreeMemMB:    1024,
	}

	mon := preemption.NewMonitor(cfg.Preemption, fakePreemptionProbe{})
	watchCtx, cancelWatch := context.WithCancel(context.Background())
	defer cancelWatch()
	go mon.Watch(watchCtx, nil)
	time.Sleep(25 * time.Millisecond)

	sched := &fakeCapacityScheduler{
		active: []string{"run-1", "run-2"},
		paused: true,
	}

	srv := NewServer(ServerDeps{
		Config:        cfg,
		Store:         st,
		Scheduler:     sched,
		Preemption:    mon,
		OperatorsJSON: `{"cap-tok": "alireza"}`,
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/capacity", nil)
	req.Header.Set("Authorization", "Bearer cap-tok")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	var capResp CapacityResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &capResp); err != nil {
		t.Fatalf("decode capacity response: %v", err)
	}
	if capResp.TenantCaps.CPULimit != "1.5" || capResp.TenantCaps.MemoryLimit != "3g" || capResp.TenantCaps.IOWeight != 150 {
		t.Fatalf("unexpected tenant caps: %+v", capResp.TenantCaps)
	}
	if capResp.ActiveRuns != 2 || !slices.Equal(capResp.ActiveRunIDs, []string{"run-1", "run-2"}) {
		t.Fatalf("unexpected active runs: %+v", capResp)
	}
	if !capResp.QueuePaused {
		t.Fatalf("expected queue_paused=true")
	}
	if !capResp.Preemption.Admitting || capResp.Preemption.Preempted || capResp.Preemption.FreeMemMB != 4096 {
		t.Fatalf("unexpected preemption status: %+v", capResp.Preemption)
	}
}

func TestSSE_HeartbeatAndBadLastEventID(t *testing.T) {
	st := openTestStore(t)
	srv := NewServer(ServerDeps{
		Config:               testConfig(),
		Store:                st,
		Scheduler:            &fakeScheduler{},
		OperatorsJSON:        `{"sse-tok": "alireza"}`,
		SSEPollInterval:      10 * time.Millisecond,
		SSEHeartbeatInterval: 20 * time.Millisecond,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Invalid Last-Event-ID and invalid after_id return 400 Bad Request.
	for _, tc := range []struct {
		name   string
		path   string
		header string
	}{
		{name: "non-int header", path: "/api/v1/events/stream", header: "abc"},
		{name: "negative header", path: "/api/v1/events/stream", header: "-5"},
		{name: "invalid after_id", path: "/api/v1/events/stream?after_id=bad"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, ts.URL+tc.path, nil)
			req.Header.Set("Authorization", "Bearer sse-tok")
			if tc.header != "" {
				req.Header.Set("Last-Event-ID", tc.header)
			}
			resp, err := ts.Client().Do(req)
			if err != nil {
				t.Fatalf("do request: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("expected 400 Bad Request, got %d", resp.StatusCode)
			}
		})
	}

	// 2. Heartbeat comment is emitted while stream is idle.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/events/stream", nil)
	req.Header.Set("Authorization", "Bearer sse-tok")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("connect sse: %v", err)
	}
	defer resp.Body.Close()

	lineCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, ":") {
				lineCh <- line
				return
			}
		}
	}()

	select {
	case line := <-lineCh:
		if !strings.HasPrefix(line, ": keepalive") {
			t.Fatalf("expected keepalive comment, got %q", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for SSE heartbeat comment")
	}
}
