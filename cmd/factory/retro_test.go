package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/api"
	"github.com/Ali4mini/software-factory/internal/retro"
	"github.com/Ali4mini/software-factory/internal/store"
)

func TestCLI_RetroRunAndStatus(t *testing.T) {
	var (
		mu       sync.Mutex
		gotAuths []string
		gotModes []string
	)

	mockAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuths = append(gotAuths, r.Header.Get("Authorization"))
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/retro/run":
			var body struct {
				Mode string `json:"mode"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			gotModes = append(gotModes, body.Mode)
			mu.Unlock()

			_ = json.NewEncoder(w).Encode(retro.RetroSummary{
				RunID:              "retro-run-cli-1",
				Mode:               body.Mode,
				TriggerActor:       "alireza",
				ClustersFound:      2,
				WeeklyPRCap:        3,
				WeeklyPRsUsed:      1,
				WeeklyPRsRemaining: 2,
				PRsOpened:          1,
			})

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/retro":
			_ = json.NewEncoder(w).Encode(api.RetroStatusResponse{
				Enabled:       true,
				ScanCron:      "0 2 * * *",
				PRCron:        "0 3 * * 1",
				CoreRepo:      "Ali4mini/software-factory",
				MaxPRsPerWeek: 3,
				PRsUsedLast7d: 1,
				CapRemaining:  2,
				Running:       false,
				Actions: []store.RetroAction{
					{
						ID:          "retro-1",
						PatternHash: "abcd1234",
						Occurrences: 4,
						ActionType:  store.RetroActionProjectPR,
						TargetURL:   "https://github.com/acme/pilot/pull/9",
						CreatedAt:   time.Date(2026, 11, 22, 3, 0, 0, 0, time.UTC),
					},
				},
			})

		default:
			http.NotFound(w, r)
		}
	}))
	defer mockAPI.Close()

	// 1. factory retro run (default apply mode, using env defaults FACTORY_API_URL / FACTORY_API_TOKEN)
	{
		t.Setenv("FACTORY_API_URL", mockAPI.URL)
		t.Setenv("FACTORY_API_TOKEN", "retro-env-tok")

		var stdout, stderr bytes.Buffer
		code := runCLI([]string{"retro", "run"}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("retro run exited %d, stderr=%s", code, stderr.String())
		}
		if !strings.Contains(stdout.String(), "retro-run-cli-1") || !strings.Contains(stdout.String(), "apply") {
			t.Fatalf("unexpected retro run output:\n%s", stdout.String())
		}
	}

	// 2. factory retro run --scan-only --json with explicit flags
	{
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"retro", "run",
			"--scan-only",
			"--json",
			"--api", mockAPI.URL,
			"--token", "flag-tok",
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("retro run --scan-only exited %d, stderr=%s", code, stderr.String())
		}
		var sum retro.RetroSummary
		if err := json.Unmarshal(stdout.Bytes(), &sum); err != nil {
			t.Fatalf("decode retro run --json: %v", err)
		}
		if sum.Mode != retro.ModeScan || sum.RunID != "retro-run-cli-1" {
			t.Fatalf("unexpected retro run json summary: %+v", sum)
		}
	}

	// 3. factory retro status (human readable)
	{
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{"retro", "status", "--api", mockAPI.URL, "--token", "flag-tok"}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("retro status exited %d, stderr=%s", code, stderr.String())
		}
		out := stdout.String()
		if !strings.Contains(out, "0 2 * * *") || !strings.Contains(out, "0 3 * * 1") || !strings.Contains(out, "https://github.com/acme/pilot/pull/9") {
			t.Fatalf("unexpected retro status output:\n%s", out)
		}
	}

	// 4. factory retro status --json
	{
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{"retro", "status", "--json", "--api", mockAPI.URL, "--token", "flag-tok"}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("retro status --json exited %d, stderr=%s", code, stderr.String())
		}
		var status api.RetroStatusResponse
		if err := json.Unmarshal(stdout.Bytes(), &status); err != nil {
			t.Fatalf("decode retro status --json: %v", err)
		}
		if !status.Enabled || status.CapRemaining != 2 || len(status.Actions) != 1 {
			t.Fatalf("unexpected retro status json: %+v", status)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotModes) != 2 || gotModes[0] != retro.ModeApply || gotModes[1] != retro.ModeScan {
		t.Fatalf("unexpected modes sent to API: %v", gotModes)
	}
	if gotAuths[0] != "Bearer retro-env-tok" || gotAuths[1] != "Bearer flag-tok" {
		t.Fatalf("unexpected auth headers sent: %v", gotAuths)
	}

	// 5. Missing/unknown retro subcommands exit non-zero cleanly.
	{
		var stdout, stderr bytes.Buffer
		if code := runCLI([]string{"retro"}, &stdout, &stderr); code == 0 {
			t.Fatalf("expected non-zero exit when retro subcommand is missing")
		}
		stdout.Reset()
		stderr.Reset()
		if code := runCLI([]string{"retro", "bogus"}, &stdout, &stderr); code == 0 {
			t.Fatalf("expected non-zero exit for unknown retro subcommand")
		}
	}
}
