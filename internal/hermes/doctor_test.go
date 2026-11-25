package hermes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
)

func TestDoctor_FailsIfHermesTokenHasPushPermission(t *testing.T) {
	ghMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/acme/web-app":
			switch auth {
			case "Bearer bot-tok":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"full_name": "acme/web-app",
					"permissions": map[string]bool{
						"pull": true,
						"push": true,
					},
				})
			case "Bearer hermes-writable-tok":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"full_name": "acme/web-app",
					"permissions": map[string]bool{
						"pull": true,
						"push": true,
					},
				})
			default:
				http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			}
		case "/repos/acme/web-app/branches/main/protection":
			if auth != "" {
				http.Error(w, `{"message":"Unexpected authorization"}`, http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"required_pull_request_reviews": map[string]any{},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghMock.Close()

	report := RunDoctor(context.Background(), DoctorInput{
		Repo:          "acme/web-app",
		DefaultBranch: "main",
		HermesToken:   "hermes-writable-tok",
		GitHubAPIURL:  ghMock.URL,
	})

	if report.OK {
		t.Fatalf("expected doctor report to FAIL when Hermes token has push permission: %+v", report)
	}

	var foundHermesFail bool
	for _, chk := range report.Checks {
		if chk.Name == "hermes_token_read_only" && !chk.Passed && strings.Contains(strings.ToLower(chk.Detail), "push") {
			foundHermesFail = true
		}
	}
	if !foundHermesFail {
		t.Fatalf("expected hermes_token_read_only check to fail citing push permission, got %+v", report.Checks)
	}
}

func TestDoctor_PassesWhenHermesROAndBranchProtected(t *testing.T) {
	ghMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/acme/web-app":
			switch auth {
			case "Bearer bot-tok":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"full_name": "acme/web-app",
					"permissions": map[string]bool{
						"pull": true,
						"push": true,
					},
				})
			case "Bearer hermes-ro-tok":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"full_name": "acme/web-app",
					"permissions": map[string]bool{
						"pull":  true,
						"push":  false,
						"admin": false,
					},
				})
			default:
				http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			}
		case "/repos/acme/web-app/branches/main/protection":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"enforce_admins": map[string]any{"enabled": true},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghMock.Close()

	// Create a read-only checkout directory (0555) to verify mechanical write check passes.
	roDir := filepath.Join(t.TempDir(), "ro-checkout")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatalf("mkdir roDir: %v", err)
	}
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatalf("chmod roDir: %v", err)
	}
	defer func() { _ = os.Chmod(roDir, 0o755) }()

	report := RunDoctor(context.Background(), DoctorInput{
		Repo:              "acme/web-app",
		DefaultBranch:     "main",
		HermesToken:       "hermes-ro-tok",
		LocalCheckoutPath: roDir,
		GitHubAPIURL:      ghMock.URL,
	})

	if !report.OK {
		t.Fatalf("expected doctor report to PASS, got %+v", report)
	}
	if len(report.Checks) != 3 {
		t.Fatalf("expected 3 checks, got %d: %+v", len(report.Checks), report.Checks)
	}

	// Verify writable checkout directory fails loudly (and leaves no probe file behind).
	rwDir := filepath.Join(t.TempDir(), "rw-checkout")
	if err := os.MkdirAll(rwDir, 0o755); err != nil {
		t.Fatalf("mkdir rwDir: %v", err)
	}
	rwReport := RunDoctor(context.Background(), DoctorInput{
		Repo:              "acme/web-app",
		DefaultBranch:     "main",
		HermesToken:       "hermes-ro-tok",
		LocalCheckoutPath: rwDir,
		GitHubAPIURL:      ghMock.URL,
	})
	if rwReport.OK {
		t.Fatalf("expected doctor report to FAIL for writable local checkout, got %+v", rwReport)
	}
	entries, err := os.ReadDir(rwDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("expected probe file cleaned up in rwDir, got entries=%v err=%v", entries, err)
	}
}

func TestDoctor_FailureModes(t *testing.T) {
	t.Run("fails when branch protection disabled and hermes has admin", func(t *testing.T) {
		ghMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			auth := r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/repos/acme/web-app":
				if auth == "Bearer bot-ro" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"full_name":   "acme/web-app",
						"permissions": map[string]bool{"pull": true, "push": false},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"full_name":   "acme/web-app",
					"permissions": map[string]bool{"pull": true, "push": false, "admin": true},
				})
			case "/repos/acme/web-app/branches/main/protection":
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Branch not protected"}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer ghMock.Close()

		report := RunDoctor(context.Background(), DoctorInput{
			Repo:          "acme/web-app",
			DefaultBranch: "main",
			HermesToken:   "hermes-admin",
			GitHubAPIURL:  ghMock.URL,
		})
		if report.OK {
			t.Fatalf("expected report failure, got %+v", report)
		}
		for _, chk := range report.Checks {
			if chk.Passed {
				t.Fatalf("expected all checks to fail, but %s passed: %+v", chk.Name, chk)
			}
		}
	})

	t.Run("skips branch protection gracefully when unauthenticated (401/403)", func(t *testing.T) {
		var gotAuth string
		var called bool
		ghMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			called = true
			gotAuth = r.Header.Get("Authorization")
			http.Error(w, `{"message":"Requires authentication"}`, http.StatusUnauthorized)
		}))
		defer ghMock.Close()

		report := RunDoctor(context.Background(), DoctorInput{
			Repo:          "acme/web-app",
			DefaultBranch: "main",
			GitHubAPIURL:  ghMock.URL,
		})
		if !called {
			t.Fatal("expected mock GitHub server to be called")
		}
		if gotAuth != "" {
			t.Fatalf("expected empty Authorization header, got %q", gotAuth)
		}
		if !report.OK {
			t.Fatalf("expected report OK when branch protection returns 401 unauthenticated, got %+v", report)
		}
		if len(report.Checks) != 1 || report.Checks[0].Name != "branch_protection" || !strings.Contains(report.Checks[0].Detail, "skipped") {
			t.Fatalf("expected skipped branch_protection check, got %+v", report.Checks)
		}
	})
}

func TestDoctor_AntigravityChecks(t *testing.T) {
	t.Run("auth check fails when oauth_mount_path is empty or missing token", func(t *testing.T) {
		if chk := CheckAntigravityAuth(""); chk.Passed {
			t.Fatalf("expected failure for empty oauth_mount_path, got %+v", chk)
		}

		emptyDir := t.TempDir()
		if chk := CheckAntigravityAuth(emptyDir); chk.Passed {
			t.Fatalf("expected failure when antigravity-oauth-token is absent, got %+v", chk)
		}

		// Empty (0-byte) token file must fail.
		zeroFile := filepath.Join(emptyDir, "antigravity-oauth-token")
		if err := os.WriteFile(zeroFile, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if chk := CheckAntigravityAuth(emptyDir); chk.Passed {
			t.Fatalf("expected failure for empty token file, got %+v", chk)
		}
	})

	t.Run("auth check passes for root or nested .gemini/antigravity-cli token", func(t *testing.T) {
		rootDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(rootDir, "antigravity-oauth-token"), []byte("tok"), 0o600); err != nil {
			t.Fatal(err)
		}
		if chk := CheckAntigravityAuth(rootDir); !chk.Passed {
			t.Fatalf("expected PASS for root token, got %+v", chk)
		}

		nestedDir := t.TempDir()
		cliDir := filepath.Join(nestedDir, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(cliDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cliDir, "antigravity-oauth-token"), []byte("tok"), 0o600); err != nil {
			t.Fatal(err)
		}
		if chk := CheckAntigravityAuth(nestedDir); !chk.Passed {
			t.Fatalf("expected PASS for nested token, got %+v", chk)
		}
	})

	t.Run("sandbox CLI check reports missing or present agy clearly", func(t *testing.T) {
		missing := CheckAntigravitySandboxCLI(context.Background(), "sandbox:latest", func(_ context.Context, _ string) (int, string, string, error) {
			return 127, "", "agy: not found", nil
		})
		if missing.Passed {
			t.Fatalf("expected FAIL when agy is missing, got %+v", missing)
		}
		if !strings.Contains(missing.Detail, "install.sh") {
			t.Fatalf("expected install hint in failure detail, got %q", missing.Detail)
		}

		present := CheckAntigravitySandboxCLI(context.Background(), "sandbox:latest", func(_ context.Context, _ string) (int, string, string, error) {
			return 0, "/home/dev/.local/bin/agy\n", "", nil
		})
		if !present.Passed {
			t.Fatalf("expected PASS when agy is present, got %+v", present)
		}
	})
}
func TestDoctor_CursorChecks(t *testing.T) {
	t.Run("auth fails without API key or login", func(t *testing.T) {
		if chk := CheckCursorAuth("", ""); chk.Passed {
			t.Fatalf("expected failure with no key and no mount, got %+v", chk)
		}
		empty := t.TempDir()
		chk := CheckCursorAuth(empty, "")
		if chk.Passed || !strings.Contains(chk.Detail, "CURSOR_API_KEY") {
			t.Fatalf("expected a clear CURSOR_API_KEY failure, got %+v", chk)
		}
	})

	t.Run("auth passes with API key or auth.json login", func(t *testing.T) {
		if chk := CheckCursorAuth("", "key_test"); !chk.Passed || !strings.Contains(chk.Detail, "CURSOR_API_KEY") {
			t.Fatalf("expected API key pass, got %+v", chk)
		}
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, ".cursor"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".cursor", "auth.json"), []byte(`{"accessToken":"x"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if chk := CheckCursorAuth(dir, ""); !chk.Passed {
			t.Fatalf("expected login pass, got %+v", chk)
		}
	})

	t.Run("sandbox CLI reports missing agent and the install command", func(t *testing.T) {
		missing := CheckCursorSandboxCLI(context.Background(), "sandbox:latest", func(_ context.Context, _ string) (int, string, string, error) {
			return 1, "", "agent: not found", nil
		})
		if missing.Passed || !strings.Contains(missing.Detail, "curl https://cursor.com/install -fsS | bash") {
			t.Fatalf("expected install hint, got %+v", missing)
		}
		emptyImage := CheckCursorSandboxCLI(context.Background(), "", nil)
		if emptyImage.Passed || !strings.Contains(emptyImage.Detail, "sandbox.image") {
			t.Fatalf("expected empty image failure, got %+v", emptyImage)
		}
		present := CheckCursorSandboxCLI(context.Background(), "sandbox:latest", func(_ context.Context, _ string) (int, string, string, error) {
			return 0, "/home/dev/.local/bin/agent\n", "", nil
		})
		if !present.Passed {
			t.Fatalf("expected present agent, got %+v", present)
		}
	})
}

func TestDoctor_GitCommitSigningCheck(t *testing.T) {
	ghMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/acme/web-app":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name":   "acme/web-app",
				"permissions": map[string]bool{"pull": true, "push": true},
			})
		case "/repos/acme/web-app/branches/main/protection":
			_ = json.NewEncoder(w).Encode(map[string]any{"enabled": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghMock.Close()

	t.Run("fails loudly when signing enabled and key missing", func(t *testing.T) {
		report := RunDoctor(context.Background(), DoctorInput{
			Repo:          "acme/web-app",
			DefaultBranch: "main",
			GitHubAPIURL:  ghMock.URL,
			GitSigning: config.GitSigningConfig{
				Enabled: true,
				Method:  "ssh",
			},
			LookupEnv: func(string) (string, bool) { return "", false },
		})
		if report.OK {
			t.Fatalf("expected doctor to FAIL when signing enabled and key missing, got %+v", report)
		}
		var found bool
		for _, chk := range report.Checks {
			if chk.Name == "git_commit_signing" {
				found = true
				if chk.Passed {
					t.Fatalf("expected git_commit_signing check to fail, got %+v", chk)
				}
				if !strings.Contains(chk.Detail, config.DefaultGitSigningKeyEnv) {
					t.Fatalf("expected detail to mention %s, got %q", config.DefaultGitSigningKeyEnv, chk.Detail)
				}
			}
		}
		if !found {
			t.Fatalf("expected git_commit_signing check in report: %+v", report.Checks)
		}
	})

	t.Run("passes when signing enabled and key present", func(t *testing.T) {
		keyFile := filepath.Join(t.TempDir(), "signing_key")
		if err := os.WriteFile(keyFile, []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nfake\n-----END OPENSSH PRIVATE KEY-----\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		report := RunDoctor(context.Background(), DoctorInput{
			Repo:          "acme/web-app",
			DefaultBranch: "main",
			GitHubAPIURL:  ghMock.URL,
			GitSigning: config.GitSigningConfig{
				Enabled:  true,
				Method:   "ssh",
				KeyPath:  keyFile,
				SignTags: true,
			},
			LookupEnv: func(string) (string, bool) { return "", false },
		})
		if !report.OK {
			t.Fatalf("expected doctor to PASS when signing key configured, got %+v", report)
		}
	})
}
