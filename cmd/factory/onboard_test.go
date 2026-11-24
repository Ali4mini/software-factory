package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/onboard"
	"github.com/Ali4mini/software-factory/internal/ports"
)

func TestCLIOnboardEndToEndAndJSON(t *testing.T) {
	origProber := onboardPortProber
	origPrompt := onboardPromptToken
	t.Cleanup(func() {
		onboardPortProber = origProber
		onboardPromptToken = origPrompt
	})

	onboardPortProber = func() *ports.Prober {
		return &ports.Prober{
			ListenCheck: func(host string, port int) error { return nil },
		}
	}

	secretToken := "github_pat_cli_secret_98765"
	onboardPromptToken = func(w io.Writer, repo string) (string, error) {
		onboard.PrintTokenInstructions(w, repo)
		return secretToken, nil
	}

	labels := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/demo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name":      "acme/demo",
				"default_branch": "master",
				"permissions":    map[string]bool{"pull": true, "push": true},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/demo/contents":
			_ = json.NewEncoder(w).Encode([]map[string]string{{"name": "package.json", "type": "file"}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/demo/labels":
			var out []map[string]string
			for k := range labels {
				out = append(out, map[string]string{"name": k})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/demo/labels":
			var body struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if strings.TrimSpace(body.Name) == "" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "Validation Failed"})
				return
			}
			labels[body.Name] = true
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"name": body.Name})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/demo/git/blobs":
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Validation Failed"})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/demo/issues":
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/demo/pulls":
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/demo/pulls":
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Validation Failed"})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/demo/branches/master/protection":
			_ = json.NewEncoder(w).Encode(map[string]any{"enabled": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Ensure env vars don't bypass the hidden prompt path.
	t.Setenv("FACTORY_GITHUB_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("FACTORY_HOST_BIND_ADDR", "")

	outDir := filepath.Join(t.TempDir(), "demo")
	loginsDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(loginsDir, ".codex"), 0o755)
	_ = os.WriteFile(filepath.Join(loginsDir, ".codex", "auth.json"), []byte(`{"ok":true}`), 0o600)
	_ = os.MkdirAll(filepath.Join(loginsDir, ".claude"), 0o755)

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"onboard",
		"--repo", "acme/demo",
		"--project", "demo",
		"--out", outDir,
		"--oauth-mount", loginsDir,
		"--github-api-url", srv.URL,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runCLI exited with %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}

	// Verify PAT instructions went to stderr and token never leaked to stdout or stderr.
	if !strings.Contains(stderr.String(), onboard.GitHubFineGrainedPATURL) {
		t.Fatalf("expected PAT URL in stderr prompt instructions, got:\n%s", stderr.String())
	}
	if strings.Contains(stdout.String(), secretToken) || strings.Contains(stderr.String(), secretToken) {
		t.Fatalf("secret token leaked to stdout or stderr!")
	}
	if !strings.Contains(stdout.String(), "Result: READY") {
		t.Fatalf("expected Result: READY in stdout:\n%s", stdout.String())
	}

	// Re-run with --json to verify JSON report and idempotency.
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"onboard",
		"--repo", "acme/demo",
		"--project", "demo",
		"--out", outDir,
		"--oauth-mount", loginsDir,
		"--github-api-url", srv.URL,
		"--json",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("second runCLI (--json) exited with %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	var rep onboard.Report
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode JSON report: %v\nraw:\n%s", err, stdout.String())
	}
	if !rep.OK || rep.DefaultBranch != "master" || rep.Template != "web" {
		t.Fatalf("unexpected JSON report: %+v", rep)
	}
}
