package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/risk"
	"github.com/Ali4mini/software-factory/internal/store"
	"gopkg.in/yaml.v3"
)

func TestStamp_GeneratesValidWebFactoryConfigAndCompose(t *testing.T) {
	outDir := filepath.Join(t.TempDir(), "stamped-web")

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"stamp",
		"--template", "web",
		"--project", "pilot-web",
		"--repo", "acme/pilot-web",
		"--out", outDir,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("stamp exited %d, stderr=%s", code, stderr.String())
	}

	factoryYAMLPath := filepath.Join(outDir, "factory.yaml")
	cfg, err := config.Load(factoryYAMLPath)
	if err != nil {
		raw, _ := os.ReadFile(factoryYAMLPath)
		t.Fatalf("stamped factory.yaml failed config.Load(): %v\n---\n%s", err, string(raw))
	}
	if cfg.Project.Name != "pilot-web" {
		t.Fatalf("expected project.name=pilot-web, got %q", cfg.Project.Name)
	}
	if cfg.Project.Repo != "acme/pilot-web" {
		t.Fatalf("expected project.repo=acme/pilot-web, got %q", cfg.Project.Repo)
	}

	composePath := filepath.Join(outDir, "docker-compose.yml")
	composeBytes, err := os.ReadFile(composePath)
	if err != nil {
		t.Fatalf("read stamped docker-compose.yml: %v", err)
	}
	var composeParsed map[string]any
	if err := yaml.Unmarshal(composeBytes, &composeParsed); err != nil {
		t.Fatalf("stamped docker-compose.yml invalid YAML: %v\n---\n%s", err, string(composeBytes))
	}
	if composeParsed["name"] != "factory-pilot-web" {
		t.Fatalf("expected compose name factory-pilot-web, got %v", composeParsed["name"])
	}

	var composeStruct struct {
		Services map[string]struct {
			Ports       []string          `yaml:"ports"`
			Volumes     []string          `yaml:"volumes"`
			Environment map[string]string `yaml:"environment"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(composeBytes, &composeStruct); err != nil {
		t.Fatalf("unmarshal compose struct: %v", err)
	}
	coreSvc, ok := composeStruct.Services["core"]
	if !ok {
		t.Fatalf("expected core service in stamped web docker-compose.yml")
	}
	if _, hasHostState := coreSvc.Environment["FACTORY_HOST_STATE_DIR"]; !hasHostState {
		t.Fatalf("expected FACTORY_HOST_STATE_DIR in web core environment, got %+v", coreSvc.Environment)
	}
	dashSvc, ok := composeStruct.Services["dashboard"]
	if !ok {
		t.Fatalf("expected dashboard service in stamped web docker-compose.yml")
	}
	if len(dashSvc.Ports) == 0 {
		t.Fatalf("expected dashboard service to expose a VPN-bound port")
	}
	for _, p := range dashSvc.Ports {
		if !strings.Contains(p, "FACTORY_VPN_BIND_ADDR") && !strings.Contains(p, "127.0.0.1") {
			t.Fatalf("expected web dashboard port %q to bind to VPN/localhost", p)
		}
	}

	for _, riskyFile := range []string{
		"factory.yaml",
		"factory.lock",
		".devcontainer/Dockerfile",
		".factory/prompt.md",
	} {
		res := risk.Evaluate(cfg.RiskPolicy, risk.EvalInput{ChangedFiles: []string{riskyFile}})
		if res.Level != "high" {
			t.Fatalf("expected %q to trigger high risk under web risk_policy, got %+v", riskyFile, res)
		}
	}

	dockerfilePath := filepath.Join(outDir, ".devcontainer", "Dockerfile")
	dfBytes, err := os.ReadFile(dockerfilePath)
	if err != nil {
		t.Fatalf("read web .devcontainer/Dockerfile: %v", err)
	}
	dfText := string(dfBytes)
	for _, want := range []string{"22", "git", "go", "USER dev"} {
		if !strings.Contains(dfText, want) {
			t.Fatalf("web Dockerfile missing %q:\n%s", want, dfText)
		}
	}
	assertNoBakedSecrets(t, dockerfilePath, dfText)

	readmePath := filepath.Join(outDir, "README.md")
	readmeBytes, err := os.ReadFile(readmePath)
	if err != nil {
		t.Fatalf("read stamped README.md: %v", err)
	}
	if !strings.Contains(string(readmeBytes), "pilot-web") || !strings.Contains(string(readmeBytes), "acme/pilot-web") {
		t.Fatalf("expected README.md to mention project and repo, got:\n%s", string(readmeBytes))
	}
}

func TestCLI_WatchReconnectsWithLastEventIDAndExitsOnTerminalEvent(t *testing.T) {
	var (
		mu              sync.Mutex
		attempt         int
		seenLastEventID []string
		seenAuth        []string
	)

	ev1, _ := json.Marshal(store.Event{
		ID:          1,
		RunID:       "run-watch-1",
		EventType:   "run_submitted",
		ActorType:   "human",
		ActorID:     "hermes:pilot",
		PayloadJSON: `{"issue_number":42}`,
	})
	ev2, _ := json.Marshal(store.Event{
		ID:          2,
		RunID:       "run-watch-1",
		EventType:   "step_finished",
		ActorType:   "agent",
		ActorID:     "planner",
		PayloadJSON: `{"step":"spec"}`,
	})
	ev3, _ := json.Marshal(store.Event{
		ID:          3,
		RunID:       "run-watch-1",
		EventType:   "run_finished",
		ActorType:   "system",
		ActorID:     "engine",
		PayloadJSON: `{"status":"merged"}`,
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/events/stream" || r.URL.Query().Get("run_id") != "run-watch-1" {
			http.NotFound(w, r)
			return
		}

		mu.Lock()
		attempt++
		curAttempt := attempt
		seenLastEventID = append(seenLastEventID, r.Header.Get("Last-Event-ID"))
		seenAuth = append(seenAuth, r.Header.Get("Authorization"))
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		if curAttempt == 1 {
			_, _ = fmt.Fprintf(w, "id: 1\nevent: run_submitted\ndata: %s\n\n", ev1)
			if flusher != nil {
				flusher.Flush()
			}
			// Drop connection cleanly to force watch reconnect.
			return
		}

		// Reconnect: verify Last-Event-ID was sent and stream remaining events ending in terminal event.
		_, _ = fmt.Fprintf(w, ": keepalive\n\n")
		_, _ = fmt.Fprintf(w, "id: 2\nevent: step_finished\ndata: %s\n\n", ev2)
		_, _ = fmt.Fprintf(w, "id: 3\nevent: run_finished\ndata: %s\n\n", ev3)
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"watch", "--api", srv.URL, "--token", "watch-tok", "run-watch-1"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("watch exited %d, stderr=%s", code, stderr.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if attempt != 2 {
		t.Fatalf("expected 2 SSE connections (1 drop + 1 reconnect), got %d", attempt)
	}
	if seenLastEventID[0] != "" || seenLastEventID[1] != "1" {
		t.Fatalf("expected Last-Event-ID [\"\", \"1\"], got %v", seenLastEventID)
	}
	if seenAuth[0] != "Bearer watch-tok" || seenAuth[1] != "Bearer watch-tok" {
		t.Fatalf("expected Bearer watch-tok on both requests, got %v", seenAuth)
	}

	out := stdout.String()
	if strings.Count(out, "run_submitted") != 1 {
		t.Fatalf("expected run_submitted printed exactly once, got:\n%s", out)
	}
	if !strings.Contains(out, "step_finished") || !strings.Contains(out, "run_finished") {
		t.Fatalf("expected step_finished and run_finished in output, got:\n%s", out)
	}
}

func TestCLI_DoctorExitsNonZeroOnFailedCheck(t *testing.T) {
	ghMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/acme/pilot":
			switch auth {
			case "Bearer hermes-bad":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"full_name":   "acme/pilot",
					"permissions": map[string]bool{"pull": true, "push": true},
				})
			case "Bearer hermes-ro":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"full_name":   "acme/pilot",
					"permissions": map[string]bool{"pull": true, "push": false, "admin": false},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"full_name":   "acme/pilot",
					"permissions": map[string]bool{"pull": true, "push": true},
				})
			}
		case "/repos/acme/pilot/branches/main/protection":
			_ = json.NewEncoder(w).Encode(map[string]any{"enforce_admins": map[string]any{"enabled": true}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghMock.Close()

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"doctor",
		"--repo", "acme/pilot",
		"--default-branch", "main",
		"--bot-token", "bot-good",
		"--hermes-token", "hermes-bad",
		"--github-api-url", ghMock.URL,
		"--check-ports=false",
	}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit code 1 when hermes token has push permission, got %d; stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "hermes_token_read_only") {
		t.Fatalf("expected hermes_token_read_only in doctor output, got:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	passCode := runCLI([]string{
		"doctor",
		"--repo", "acme/pilot",
		"--default-branch", "main",
		"--bot-token", "bot-good",
		"--hermes-token", "hermes-ro",
		"--github-api-url", ghMock.URL,
		"--check-ports=false",
	}, &stdout, &stderr)
	if passCode != 0 {
		t.Fatalf("expected exit code 0 when hermes token is read-only, got %d; stdout=%s stderr=%s", passCode, stdout.String(), stderr.String())
	}
}

func TestCLI_DoctorChecksAntigravityAuthFromConfig(t *testing.T) {
	ghMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/acme/agy":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name":   "acme/agy",
				"permissions": map[string]bool{"pull": true, "push": true},
			})
		case "/repos/acme/agy/branches/main/protection":
			_ = json.NewEncoder(w).Encode(map[string]any{"enforce_admins": map[string]any{"enabled": true}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghMock.Close()

	authDir := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "factory.yaml")
	cfgYAML := fmt.Sprintf(`api_version: v1
project:
  name: agy-proj
  repo: acme/agy
sandbox:
  oauth_mount_path: %s
verify:
  test: "go test ./..."
  lint: "golangci-lint run"
crew:
  planner:
    harness: antigravity
    tiers: [{ model: gemini-3.8-flash }]
  coder:
    harness: antigravity
    tiers: [{ model: gemini-4-neon }]
  reviewer:
    harness: antigravity
    tiers: [{ model: gemini-4-neon }]
`, authDir)
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatalf("write factory.yaml: %v", err)
	}

	// Missing antigravity-oauth-token must fail doctor with clear antigravity_auth failure.
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"doctor",
		"--config", cfgPath,
		"--bot-token", "bot-good",
		"--github-api-url", ghMock.URL,
	}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit code 1 when antigravity auth is missing, got %d; stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "[FAIL] antigravity_auth:") {
		t.Fatalf("expected [FAIL] antigravity_auth in output, got:\n%s", stdout.String())
	}

	// Adding antigravity-oauth-token makes doctor pass.
	if err := os.WriteFile(filepath.Join(authDir, "antigravity-oauth-token"), []byte("token-bytes"), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	passCode := runCLI([]string{
		"doctor",
		"--config", cfgPath,
		"--bot-token", "bot-good",
		"--github-api-url", ghMock.URL,
	}, &stdout, &stderr)
	if passCode != 0 {
		t.Fatalf("expected exit code 0 once antigravity token exists, got %d; stdout=%s stderr=%s", passCode, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "[PASS] antigravity_auth:") {
		t.Fatalf("expected [PASS] antigravity_auth in output, got:\n%s", stdout.String())
	}
}

func TestCLI_WatchPositionalFirstAndDeduplicatesReplayedIDs(t *testing.T) {
	ev1, _ := json.Marshal(store.Event{
		ID:        10,
		RunID:     "run-pos-1",
		EventType: "run_submitted",
		ActorType: "human",
		ActorID:   "alireza",
	})
	ev2, _ := json.Marshal(store.Event{
		ID:        11,
		RunID:     "run-pos-1",
		EventType: "merged",
		ActorType: "system",
		ActorID:   "engine",
	})

	var attempt int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt++
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		if attempt == 1 {
			_, _ = fmt.Fprintf(w, "id: 10\nevent: run_submitted\ndata: %s\n\n", ev1)
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
		// Simulate server mistakenly replaying ID 10 before ID 11.
		_, _ = fmt.Fprintf(w, "id: 10\nevent: run_submitted\ndata: %s\n\n", ev1)
		_, _ = fmt.Fprintf(w, "id: 11\nevent: merged\ndata: %s\n\n", ev2)
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"watch", "run-pos-1", "--api", srv.URL}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("watch exited %d, stderr=%s", code, stderr.String())
	}
	if strings.Count(stdout.String(), "run_submitted") != 1 {
		t.Fatalf("expected run_submitted printed once despite replay, got:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "merged") {
		t.Fatalf("expected terminal merged event in output, got:\n%s", stdout.String())
	}
}

func TestCLI_StampRefusesOverwriteWithoutForce(t *testing.T) {
	outDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"stamp", "--template", "web", "--project", "p1", "--repo", "acme/p1", "--out", outDir}, &stdout, &stderr); code != 0 {
		t.Fatalf("initial stamp failed: %s", stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"stamp", "--template", "web", "--project", "p1", "--repo", "acme/p1", "--out", outDir}, &stdout, &stderr); code == 0 {
		t.Fatalf("expected stamp to fail without --force on existing files")
	}
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"stamp", "--template", "web", "--project", "p1", "--repo", "acme/p1", "--out", outDir, "--oauth-mount", "/home/op/.claude", "--force"}, &stdout, &stderr); code != 0 {
		t.Fatalf("stamp --force failed: %s", stderr.String())
	}
	cfg, err := config.Load(filepath.Join(outDir, "factory.yaml"))
	if err != nil {
		t.Fatalf("config.Load after stamp --force: %v", err)
	}
	if cfg.Sandbox.OAuthMountPath != "/home/op/.claude" {
		t.Fatalf("expected oauth_mount_path=/home/op/.claude, got %q", cfg.Sandbox.OAuthMountPath)
	}
}
