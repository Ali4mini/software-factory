package api

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/livelog"
)

func TestHandleRunLiveSnapshotAndStream(t *testing.T) {
	hub := livelog.NewHub()
	hub.StartStep("run-live-1", "step-1", "build", "codex", "gpt-6.2-sol")
	hub.AppendChunk("run-live-1", "stdout", []byte("{\"type\":\"turn.started\"}\n"))

	srv := NewServer(ServerDeps{
		LiveLogs: hub,
		Operators: map[string]Operator{
			"test-token": {ActorID: "tester", Role: RoleOperator},
		},
	})
	handler := srv.Handler()

	// JSON snapshot check
	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/run-live-1/live?format=json", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for snapshot, got %d: %s", rec.Code, rec.Body.String())
	}
	var snap livelog.Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if !snap.Active || snap.StepName != "build" || len(snap.Entries) != 2 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}

	// SSE stream check
	ts := httptest.NewServer(handler)
	defer ts.Close()

	sseReq, err := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/runs/run-live-1/live", nil)
	if err != nil {
		t.Fatalf("build SSE request: %v", err)
	}
	sseReq.Header.Set("Authorization", "Bearer test-token")
	resp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("GET live SSE: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 SSE, got %d", resp.StatusCode)
	}

	scanner := bufio.NewScanner(resp.Body)
	gotSnapshot := false
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event: snapshot") {
			gotSnapshot = true
			break
		}
	}
	if !gotSnapshot {
		t.Fatal("expected initial snapshot SSE event")
	}

	hub.AppendChunk("run-live-1", "stdout", []byte("{\"type\":\"agent_message\",\"text\":\"hello\"}\n"))

	gotLiveLog := false
	deadline := time.After(2 * time.Second)
	doneCh := make(chan bool, 1)
	go func() {
		for scanner.Scan() {
			line := scanner.Text()
			if strings.Contains(line, `"text":"hello"`) || strings.Contains(line, `agent_message`) {
				doneCh <- true
				return
			}
		}
		doneCh <- false
	}()
	select {
	case gotLiveLog = <-doneCh:
	case <-deadline:
		t.Fatal("timed out waiting for live SSE log entry")
	}
	if !gotLiveLog {
		t.Fatal("did not receive live log SSE entry")
	}
}
