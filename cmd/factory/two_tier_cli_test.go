package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/hermes"
)

func TestResolveInitialConcurrency_BoundsAndPrecedence(t *testing.T) {
	cfg := &config.Config{
		Concurrency: config.ConcurrencyConfig{
			AgentSlots:  10,
			VerifySlots: 2,
			MaxSlots:    16,
		},
	}

	// Default (CLI not explicit) uses factory.yaml concurrency.agent_slots.
	got, err := resolveInitialConcurrency(cfg, 0, false)
	if err != nil || got != 10 {
		t.Fatalf("default: got (%d, %v), want (10, nil)", got, err)
	}

	// Explicit CLI within [1, MaxSlots] overrides factory.yaml.
	got, err = resolveInitialConcurrency(cfg, 12, true)
	if err != nil || got != 12 {
		t.Fatalf("explicit valid: got (%d, %v), want (12, nil)", got, err)
	}

	// Explicit CLI above MaxSlots is rejected.
	if _, err := resolveInitialConcurrency(cfg, 20, true); err == nil {
		t.Fatalf("expected error when CLI --concurrency exceeds cfg.Concurrency.MaxSlots")
	}

	// Explicit CLI < 1 is rejected.
	if _, err := resolveInitialConcurrency(cfg, 0, true); err == nil {
		t.Fatalf("expected error when CLI --concurrency is 0")
	}
}

func TestRunDoctor_HostBackendSkipsDockerProbe(t *testing.T) {
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/acme/demo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name":      "acme/demo",
				"default_branch": "main",
				"permissions":    map[string]bool{"push": true, "pull": true, "admin": false},
			})
		case "/repos/acme/demo/branches/main/protection":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"required_status_checks": map[string]any{"strict": true},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghSrv.Close()

	// Create valid antigravity OAuth file so auth check passes without Docker.
	oauthDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(oauthDir, "antigravity-oauth-token"), []byte("tok"), 0o600); err != nil {
		t.Fatalf("write oauth token: %v", err)
	}

	// Point DOCKER_HOST at an unreachable socket to prove doctor never talks to Docker in host mode.
	t.Setenv("DOCKER_HOST", "unix:///nonexistent-docker-socket-for-test.sock")

	cfgPath := filepath.Join(t.TempDir(), "factory.yaml")
	cfgYAML := `
api_version: v1
project:
  name: host-doctor-test
  repo: acme/demo
  default_branch: main
sandbox:
  backend: host
  image: should-not-be-probed:latest
  oauth_mount_path: "` + oauthDir + `"
verify:
  test: "go test ./..."
  lint: "go vet ./..."
crew:
  planner:
    harness: antigravity
    tiers: [{ model: gemini-3.8-flash }]
  coder:
    harness: antigravity
    tiers: [{ model: gemini-3.8-flash }]
  reviewer:
    harness: antigravity
    tiers: [{ model: gemini-3.8-flash }]
`
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatalf("write factory.yaml: %v", err)
	}

	var stdout, stderr bytes.Buffer
	err := runDoctor([]string{
		"--config", cfgPath,
		"--bot-token", "ghp_test",
		"--github-api-url", ghSrv.URL,
		"--json",
	}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("runDoctor failed in host backend mode: %v (stdout=%s stderr=%s)", err, stdout.String(), stderr.String())
	}

	var report hermes.DoctorReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("decode doctor report: %v", err)
	}
	if !report.OK {
		t.Fatalf("expected report.OK == true, got %+v", report)
	}
	foundHostCheck := false
	for _, chk := range report.Checks {
		if chk.Name == "sandbox_backend" && chk.Passed {
			foundHostCheck = true
		}
	}
	if !foundHostCheck {
		t.Fatalf("expected passing sandbox_backend check in doctor report, got %+v", report.Checks)
	}
}
