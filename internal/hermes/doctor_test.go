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
			if auth != "Bearer bot-tok" {
				http.Error(w, `{"message":"Forbidden"}`, http.StatusForbidden)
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
		BotToken:      "bot-tok",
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
		BotToken:          "bot-tok",
		HermesToken:       "hermes-ro-tok",
		LocalCheckoutPath: roDir,
		GitHubAPIURL:      ghMock.URL,
	})

	if !report.OK {
		t.Fatalf("expected doctor report to PASS, got %+v", report)
	}
	if len(report.Checks) != 4 {
		t.Fatalf("expected 4 checks, got %d: %+v", len(report.Checks), report.Checks)
	}

	// Verify writable checkout directory fails loudly (and leaves no probe file behind).
	rwDir := filepath.Join(t.TempDir(), "rw-checkout")
	if err := os.MkdirAll(rwDir, 0o755); err != nil {
		t.Fatalf("mkdir rwDir: %v", err)
	}
	rwReport := RunDoctor(context.Background(), DoctorInput{
		Repo:              "acme/web-app",
		DefaultBranch:     "main",
		BotToken:          "bot-tok",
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
			BotToken:      "bot-ro",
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
}
