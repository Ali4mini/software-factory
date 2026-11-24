package onboard

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/ports"
)

type mockGitHubState struct {
	mu                     sync.Mutex
	defaultBranch          string
	rootFiles              []ContentEntry
	permissions            RepoPermissions
	labels                 map[string]bool
	branchProtected        bool
	forbidContentsRead     bool
	forbidContentsWrite    bool
	forbidIssuesRead       bool
	forbidIssuesWrite      bool
	forbidPullsRead        bool
	forbidPullsWrite       bool
	failGetRepoStatus      int
	failPullsWriteStatus   int
	forceLabel422OnCreate  bool
	labelCreateCalls       int
	branchProtectPutCalls  int
	branchProtectPutBranch string
}

func newMockGitHubServer(t *testing.T, state *mockGitHubState) *httptest.Server {
	t.Helper()
	if state.labels == nil {
		state.labels = make(map[string]bool)
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state.mu.Lock()
		defer state.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		p := r.URL.Path

		switch {
		case r.Method == http.MethodGet && p == "/repos/acme/app":
			if state.failGetRepoStatus != 0 {
				w.WriteHeader(state.failGetRepoStatus)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name":      "acme/app",
				"default_branch": state.defaultBranch,
				"permissions": map[string]bool{
					"pull":     state.permissions.Pull,
					"triage":   state.permissions.Triage,
					"push":     state.permissions.Push,
					"maintain": state.permissions.Maintain,
					"admin":    state.permissions.Admin,
				},
			})

		case r.Method == http.MethodGet && p == "/repos/acme/app/contents":
			if state.forbidContentsRead {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "Resource not accessible by personal access token"})
				return
			}
			_ = json.NewEncoder(w).Encode(state.rootFiles)

		case r.Method == http.MethodGet && p == "/repos/acme/app/labels":
			if state.forbidIssuesRead {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "Resource not accessible by personal access token"})
				return
			}
			var out []map[string]string
			for name := range state.labels {
				out = append(out, map[string]string{"name": name})
			}
			_ = json.NewEncoder(w).Encode(out)

		case r.Method == http.MethodPost && p == "/repos/acme/app/labels":
			if state.forbidIssuesWrite {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "Resource not accessible by personal access token"})
				return
			}
			var body struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if strings.TrimSpace(body.Name) == "" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "Validation Failed"})
				return
			}
			if state.forceLabel422OnCreate || state.labels[strings.ToLower(body.Name)] {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"message": "Validation Failed",
					"errors":  []map[string]string{{"code": "already_exists"}},
				})
				return
			}
			state.labelCreateCalls++
			state.labels[strings.ToLower(body.Name)] = true
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"name": body.Name})

		case r.Method == http.MethodPost && p == "/repos/acme/app/git/blobs":
			if state.forbidContentsWrite {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "Resource not accessible by personal access token"})
				return
			}
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Validation Failed"})

		case r.Method == http.MethodGet && p == "/repos/acme/app/issues":
			if state.forbidIssuesRead {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "Resource not accessible by personal access token"})
				return
			}
			_ = json.NewEncoder(w).Encode([]any{})

		case r.Method == http.MethodGet && p == "/repos/acme/app/pulls":
			if state.forbidPullsRead {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "Resource not accessible by personal access token"})
				return
			}
			_ = json.NewEncoder(w).Encode([]any{})

		case r.Method == http.MethodPost && p == "/repos/acme/app/pulls":
			if state.forbidPullsWrite {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "Resource not accessible by personal access token"})
				return
			}
			if state.failPullsWriteStatus != 0 {
				w.WriteHeader(state.failPullsWriteStatus)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "Internal Server Error"})
				return
			}
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Validation Failed"})

		case strings.HasPrefix(p, "/repos/acme/app/branches/") && strings.HasSuffix(p, "/protection"):
			branch := strings.TrimSuffix(strings.TrimPrefix(p, "/repos/acme/app/branches/"), "/protection")
			if r.Method == http.MethodGet {
				if !state.branchProtected {
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]string{"message": "Branch not protected"})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"enabled": true})
				return
			}
			if r.Method == http.MethodPut {
				state.branchProtectPutCalls++
				state.branchProtectPutBranch = branch
				state.branchProtected = true
				_ = json.NewEncoder(w).Encode(map[string]any{"enabled": true})
				return
			}
			w.WriteHeader(http.StatusMethodNotAllowed)

		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "not found: " + p})
		}
	}))
}

func testPortProber() *ports.Prober {
	return &ports.Prober{
		ListenCheck: func(host string, port int) error { return nil },
	}
}

func createLoginsDir(t *testing.T, codex, claude, gemini bool) string {
	t.Helper()
	dir := t.TempDir()
	if codex {
		p := filepath.Join(dir, ".codex", "auth.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(`{"token":"ok"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if claude {
		p := filepath.Join(dir, ".claude", ".credentials.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(`{"claudeAiOauth":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if gemini {
		p := filepath.Join(dir, ".gemini", "antigravity-cli", "antigravity-oauth-token")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("token-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func findCheck(report Report, name string) (CheckItem, bool) {
	for _, c := range report.Checks {
		if c.Name == name {
			return c, true
		}
	}
	return CheckItem{}, false
}

func TestOnboardEndToEndFreshRepo(t *testing.T) {
	cases := []struct {
		name             string
		rootFiles        []ContentEntry
		fallbackTemplate string
		wantTemplate     string
	}{
		{
			name:         "web_from_package_json",
			rootFiles:    []ContentEntry{{Name: "package.json", Type: "file"}},
			wantTemplate: "web",
		},
		{
			name:         "android_from_gradle",
			rootFiles:    []ContentEntry{{Name: "settings.gradle.kts", Type: "file"}},
			wantTemplate: "android",
		},
		{
			name:         "cpp_from_cmake",
			rootFiles:    []ContentEntry{{Name: "CMakeLists.txt", Type: "file"}},
			wantTemplate: "cpp",
		},
		{
			name:             "fallback_template",
			rootFiles:        []ContentEntry{{Name: "README.md", Type: "file"}},
			fallbackTemplate: "cpp",
			wantTemplate:     "cpp",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := &mockGitHubState{
				defaultBranch:   "master",
				rootFiles:       tc.rootFiles,
				permissions:     RepoPermissions{Pull: true, Push: true},
				branchProtected: true,
			}
			srv := newMockGitHubServer(t, state)
			defer srv.Close()

			outDir := filepath.Join(t.TempDir(), "myproj")
			loginsDir := createLoginsDir(t, true, true, true)
			secretToken := "github_pat_super_secret_do_not_echo_12345"
			insideContainer := false

			report, err := Run(context.Background(), Options{
				Repo:                  "acme/app",
				Project:               "myproj",
				OutDir:                outDir,
				Template:              tc.fallbackTemplate,
				OAuthMount:            loginsDir,
				GitHubAPIURL:          srv.URL,
				HTTPClient:            srv.Client(),
				PortProber:            testPortProber(),
				DoctorInsideContainer: &insideContainer,
				LookupEnv: func(key string) (string, bool) {
					if key == "GITHUB_TOKEN" {
						return secretToken, true
					}
					return "", false
				},
			})
			if err != nil {
				t.Fatalf("Run returned error: %v", err)
			}
			if !report.OK {
				var buf bytes.Buffer
				FormatChecklist(&buf, report)
				t.Fatalf("expected report.OK=true, got false:\n%s", buf.String())
			}
			if report.DefaultBranch != "master" {
				t.Fatalf("DefaultBranch = %q, want master", report.DefaultBranch)
			}
			if report.Template != tc.wantTemplate {
				t.Fatalf("Template = %q, want %q", report.Template, tc.wantTemplate)
			}

			// Verify all 3 labels were created.
			if state.labelCreateCalls != 3 {
				t.Fatalf("labelCreateCalls = %d, want 3", state.labelCreateCalls)
			}
			for _, spec := range RequiredLabels() {
				if !state.labels[strings.ToLower(spec.Name)] {
					t.Fatalf("expected label %q to exist", spec.Name)
				}
			}

			// Verify factory.yaml was stamped with detected default_branch and oauth_mount_path.
			cfg, err := config.Load(filepath.Join(outDir, "factory.yaml"))
			if err != nil {
				t.Fatalf("load stamped factory.yaml: %v", err)
			}
			if cfg.Project.DefaultBranch != "master" {
				t.Fatalf("factory.yaml default_branch = %q, want master", cfg.Project.DefaultBranch)
			}
			if cfg.Sandbox.OAuthMountPath != loginsDir {
				t.Fatalf("factory.yaml oauth_mount_path = %q, want %q", cfg.Sandbox.OAuthMountPath, loginsDir)
			}

			// Verify .env permissions are strictly 0600 and contain prefilled values + token.
			envPath := filepath.Join(outDir, ".env")
			info, err := os.Stat(envPath)
			if err != nil {
				t.Fatalf("stat .env: %v", err)
			}
			if perm := info.Mode().Perm(); perm != 0o600 {
				t.Fatalf(".env mode = %04o, want 0600", perm)
			}
			envVals, err := ports.ParseDotEnv(envPath)
			if err != nil {
				t.Fatalf("parse .env: %v", err)
			}
			if envVals["FACTORY_GITHUB_TOKEN"] != secretToken {
				t.Fatalf("FACTORY_GITHUB_TOKEN mismatch")
			}
			if envVals["FACTORY_GITHUB_BOT_LOGIN"] != "factory-bot-myproj" {
				t.Fatalf("FACTORY_GITHUB_BOT_LOGIN = %q, want factory-bot-myproj", envVals["FACTORY_GITHUB_BOT_LOGIN"])
			}

			// Verify formatted checklist never echoes the token.
			var checklist bytes.Buffer
			FormatChecklist(&checklist, report)
			if strings.Contains(checklist.String(), secretToken) {
				t.Fatalf("secret token leaked into checklist output!")
			}
		})
	}
}

func TestOnboardIdempotency(t *testing.T) {
	state := &mockGitHubState{
		defaultBranch:   "main",
		rootFiles:       []ContentEntry{{Name: "package.json", Type: "file"}},
		permissions:     RepoPermissions{Pull: true, Push: true},
		branchProtected: true,
	}
	srv := newMockGitHubServer(t, state)
	defer srv.Close()

	outDir := filepath.Join(t.TempDir(), "idem")
	loginsDir := createLoginsDir(t, true, true, true)
	secretToken := "github_pat_idempotent_token"
	insideContainer := false

	// First run with token in env.
	rep1, err := Run(context.Background(), Options{
		Repo:                  "acme/app",
		Project:               "idem",
		OutDir:                outDir,
		OAuthMount:            loginsDir,
		GitHubAPIURL:          srv.URL,
		HTTPClient:            srv.Client(),
		PortProber:            testPortProber(),
		DoctorInsideContainer: &insideContainer,
		LookupEnv: func(key string) (string, bool) {
			if key == "GITHUB_TOKEN" {
				return secretToken, true
			}
			return "", false
		},
	})
	if err != nil || !rep1.OK {
		t.Fatalf("first Run failed: err=%v ok=%v", err, rep1.OK)
	}

	// Add a custom sentinel comment to factory.yaml and custom var to .env to ensure re-run preserves both.
	factoryYAMLPath := filepath.Join(outDir, "factory.yaml")
	rawYAML, err := os.ReadFile(factoryYAMLPath)
	if err != nil {
		t.Fatal(err)
	}
	customYAML := string(rawYAML) + "\n# user-customization-preserved\n"
	if err := os.WriteFile(factoryYAMLPath, []byte(customYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	envPath := filepath.Join(outDir, ".env")
	rawEnv, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envPath, append(rawEnv, []byte("\nCUSTOM_EXTRA_KEY=keepme\n")...), 0o600); err != nil {
		t.Fatal(err)
	}

	// Second run: no token in env (must reuse from .env), labels already exist.
	promptCalled := false
	rep2, err := Run(context.Background(), Options{
		Repo:                  "acme/app",
		Project:               "idem",
		OutDir:                outDir,
		OAuthMount:            loginsDir,
		GitHubAPIURL:          srv.URL,
		HTTPClient:            srv.Client(),
		PortProber:            testPortProber(),
		DoctorInsideContainer: &insideContainer,
		LookupEnv:             func(string) (string, bool) { return "", false },
		PromptToken: func(io.Writer, string) (string, error) {
			promptCalled = true
			return "", nil
		},
	})
	if err != nil || !rep2.OK {
		var buf bytes.Buffer
		FormatChecklist(&buf, rep2)
		t.Fatalf("second Run failed: err=%v ok=%v\n%s", err, rep2.OK, buf.String())
	}
	if promptCalled {
		t.Fatalf("expected second Run to reuse token from .env without prompting")
	}
	if state.labelCreateCalls != 3 {
		t.Fatalf("expected no additional label creates on re-run, got %d total", state.labelCreateCalls)
	}

	// Verify factory.yaml was preserved without clobbering.
	afterYAML, err := os.ReadFile(factoryYAMLPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(afterYAML), "# user-customization-preserved") {
		t.Fatalf("re-run clobbered existing factory.yaml")
	}

	// Verify .env kept mode 0600, secret token, ports, and custom key.
	info, err := os.Stat(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf(".env mode after re-run = %04o, want 0600", info.Mode().Perm())
	}
	envVals, err := ports.ParseDotEnv(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if envVals["FACTORY_GITHUB_TOKEN"] != secretToken {
		t.Fatalf("token lost on re-run")
	}
	if envVals["CUSTOM_EXTRA_KEY"] != "keepme" {
		t.Fatalf("CUSTOM_EXTRA_KEY = %q, want keepme", envVals["CUSTOM_EXTRA_KEY"])
	}
	if rep2.CoreBindAddr != rep1.CoreBindAddr || rep2.DashboardAddr != rep1.DashboardAddr {
		t.Fatalf("ports drifted on re-run: (%s, %s) -> (%s, %s)", rep1.CoreBindAddr, rep1.DashboardAddr, rep2.CoreBindAddr, rep2.DashboardAddr)
	}
}

func TestOnboardMissingTokenPermissions(t *testing.T) {
	cases := []struct {
		name        string
		mutateState func(*mockGitHubState)
		wantMissing string
	}{
		{
			name: "missing_contents_write",
			mutateState: func(s *mockGitHubState) {
				s.permissions = RepoPermissions{Pull: true, Push: false}
			},
			wantMissing: "contents:write",
		},
		{
			name: "missing_contents_write_blob_probe",
			mutateState: func(s *mockGitHubState) {
				s.permissions = RepoPermissions{Pull: true, Push: true}
				s.forbidContentsWrite = true
			},
			wantMissing: "contents:write",
		},
		{
			name: "unexpected_500_probe_fails",
			mutateState: func(s *mockGitHubState) {
				s.failPullsWriteStatus = http.StatusInternalServerError
			},
			wantMissing: "pull-requests:write (HTTP 500)",
		},
		{
			name: "missing_issues_read",
			mutateState: func(s *mockGitHubState) {
				s.forbidIssuesRead = true
			},
			wantMissing: "issues:read",
		},
		{
			name: "missing_issues_write",
			mutateState: func(s *mockGitHubState) {
				s.forbidIssuesWrite = true
			},
			wantMissing: "issues:write",
		},
		{
			name: "missing_pulls_read",
			mutateState: func(s *mockGitHubState) {
				s.forbidPullsRead = true
			},
			wantMissing: "pull-requests:read",
		},
		{
			name: "missing_pulls_write",
			mutateState: func(s *mockGitHubState) {
				s.forbidPullsWrite = true
			},
			wantMissing: "pull-requests:write",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := &mockGitHubState{
				defaultBranch:   "main",
				rootFiles:       []ContentEntry{{Name: "package.json", Type: "file"}},
				permissions:     RepoPermissions{Pull: true, Push: true},
				branchProtected: true,
			}
			tc.mutateState(state)
			srv := newMockGitHubServer(t, state)
			defer srv.Close()

			insideContainer := false
			report, err := Run(context.Background(), Options{
				Repo:                  "acme/app",
				Project:               "permtest",
				OutDir:                filepath.Join(t.TempDir(), "permtest"),
				OAuthMount:            createLoginsDir(t, true, true, true),
				GitHubAPIURL:          srv.URL,
				HTTPClient:            srv.Client(),
				PortProber:            testPortProber(),
				DoctorInsideContainer: &insideContainer,
				Token:                 "tok-test",
			})
			if err != nil {
				t.Fatalf("Run error: %v", err)
			}
			if report.OK {
				t.Fatalf("expected report.OK=false when %s is missing", tc.wantMissing)
			}
			chk, ok := findCheck(report, "token_permissions")
			if !ok {
				t.Fatalf("missing token_permissions check item")
			}
			if chk.Status != StatusFail {
				t.Fatalf("token_permissions status = %s, want FAIL", chk.Status)
			}
			if !strings.Contains(chk.Detail, tc.wantMissing) {
				t.Fatalf("token_permissions detail %q does not name missing permission %q", chk.Detail, tc.wantMissing)
			}
		})
	}
}

func TestOnboardSharedLoginsWarnings(t *testing.T) {
	state := &mockGitHubState{
		defaultBranch:   "main",
		rootFiles:       []ContentEntry{{Name: "package.json", Type: "file"}},
		permissions:     RepoPermissions{Pull: true, Push: true},
		branchProtected: true,
	}
	srv := newMockGitHubServer(t, state)
	defer srv.Close()

	// Codex + Claude present, Gemini missing -> WARN only, overall OK=true.
	loginsDir := createLoginsDir(t, true, true, false)
	insideContainer := false
	report, err := Run(context.Background(), Options{
		Repo:                  "acme/app",
		Project:               "logintest",
		OutDir:                filepath.Join(t.TempDir(), "logintest"),
		OAuthMount:            loginsDir,
		GitHubAPIURL:          srv.URL,
		HTTPClient:            srv.Client(),
		PortProber:            testPortProber(),
		DoctorInsideContainer: &insideContainer,
		Token:                 "tok-test",
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if !report.OK {
		t.Fatalf("expected report.OK=true when only .gemini is missing")
	}
	if c, ok := findCheck(report, "login_codex"); !ok || c.Status != StatusPass {
		t.Fatalf("login_codex = %+v, want PASS", c)
	}
	if c, ok := findCheck(report, "login_claude"); !ok || c.Status != StatusPass {
		t.Fatalf("login_claude = %+v, want PASS", c)
	}
	if c, ok := findCheck(report, "login_gemini"); !ok || c.Status != StatusWarn {
		t.Fatalf("login_gemini = %+v, want WARN", c)
	}

	// Non-existent logins dir -> all 3 named as WARN (never silent skip, never fatal).
	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	report2, err := Run(context.Background(), Options{
		Repo:                  "acme/app",
		Project:               "logintest2",
		OutDir:                filepath.Join(t.TempDir(), "logintest2"),
		OAuthMount:            missingDir,
		GitHubAPIURL:          srv.URL,
		HTTPClient:            srv.Client(),
		PortProber:            testPortProber(),
		DoctorInsideContainer: &insideContainer,
		Token:                 "tok-test",
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if !report2.OK {
		t.Fatalf("expected report2.OK=true (missing logins warn, not fail)")
	}
	for _, name := range []string{"login_codex", "login_claude", "login_gemini"} {
		if c, ok := findCheck(report2, name); !ok || c.Status != StatusWarn {
			t.Fatalf("%s = %+v, want WARN", name, c)
		}
	}
}

func TestOnboardProtectBranchOptInOnly(t *testing.T) {
	state := &mockGitHubState{
		defaultBranch:   "master",
		rootFiles:       []ContentEntry{{Name: "package.json", Type: "file"}},
		permissions:     RepoPermissions{Pull: true, Push: true},
		branchProtected: false,
	}
	srv := newMockGitHubServer(t, state)
	defer srv.Close()

	outDir := filepath.Join(t.TempDir(), "bp")
	loginsDir := createLoginsDir(t, true, true, true)
	insideContainer := false

	// 1. Default ProtectBranch=false: MUST NOT call PUT protection.
	rep1, err := Run(context.Background(), Options{
		Repo:                  "acme/app",
		Project:               "bp",
		OutDir:                outDir,
		OAuthMount:            loginsDir,
		GitHubAPIURL:          srv.URL,
		HTTPClient:            srv.Client(),
		PortProber:            testPortProber(),
		DoctorInsideContainer: &insideContainer,
		Token:                 "tok-test",
		ProtectBranch:         false,
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if state.branchProtectPutCalls != 0 {
		t.Fatalf("branch protection PUT was called %d times without --protect-branch", state.branchProtectPutCalls)
	}
	if bp, ok := findCheck(rep1, "branch_protection"); !ok || bp.Status != StatusFail || !strings.Contains(bp.Detail, "--protect-branch") {
		t.Fatalf("expected branch_protection FAIL with --protect-branch hint, got %+v", bp)
	}

	// 2. Explicit ProtectBranch=true: MUST call PUT on detected default branch "master".
	rep2, err := Run(context.Background(), Options{
		Repo:                  "acme/app",
		Project:               "bp",
		OutDir:                outDir,
		OAuthMount:            loginsDir,
		GitHubAPIURL:          srv.URL,
		HTTPClient:            srv.Client(),
		PortProber:            testPortProber(),
		DoctorInsideContainer: &insideContainer,
		Token:                 "tok-test",
		ProtectBranch:         true,
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if state.branchProtectPutCalls != 1 || state.branchProtectPutBranch != "master" {
		t.Fatalf("branch protection PUT calls=%d branch=%q, want 1 on master", state.branchProtectPutCalls, state.branchProtectPutBranch)
	}
	if !rep2.OK {
		t.Fatalf("expected rep2.OK=true after --protect-branch")
	}

	// 3. Re-run with ProtectBranch=true: idempotent, does not PUT again.
	rep3, err := Run(context.Background(), Options{
		Repo:                  "acme/app",
		Project:               "bp",
		OutDir:                outDir,
		OAuthMount:            loginsDir,
		GitHubAPIURL:          srv.URL,
		HTTPClient:            srv.Client(),
		PortProber:            testPortProber(),
		DoctorInsideContainer: &insideContainer,
		Token:                 "tok-test",
		ProtectBranch:         true,
	})
	if err != nil || !rep3.OK {
		t.Fatalf("re-run with --protect-branch failed: err=%v ok=%v", err, rep3.OK)
	}
	if state.branchProtectPutCalls != 1 {
		t.Fatalf("expected idempotent no-op on already-protected branch, got %d PUT calls", state.branchProtectPutCalls)
	}
}

func TestOnboardMultiProjectSiblingPorts(t *testing.T) {
	state := &mockGitHubState{
		defaultBranch:   "main",
		rootFiles:       []ContentEntry{{Name: "package.json", Type: "file"}},
		permissions:     RepoPermissions{Pull: true, Push: true},
		branchProtected: true,
	}
	srv := newMockGitHubServer(t, state)
	defer srv.Close()

	factoriesRoot := t.TempDir()
	loginsDir := createLoginsDir(t, true, true, true)
	insideContainer := false

	rep1, err := Run(context.Background(), Options{
		Repo:                  "acme/app",
		Project:               "alpha",
		OutDir:                filepath.Join(factoriesRoot, "alpha"),
		OAuthMount:            loginsDir,
		GitHubAPIURL:          srv.URL,
		HTTPClient:            srv.Client(),
		PortProber:            testPortProber(),
		DoctorInsideContainer: &insideContainer,
		Token:                 "tok-alpha",
	})
	if err != nil || !rep1.OK {
		t.Fatalf("alpha onboard failed: err=%v ok=%v", err, rep1.OK)
	}

	rep2, err := Run(context.Background(), Options{
		Repo:                  "acme/app",
		Project:               "beta",
		OutDir:                filepath.Join(factoriesRoot, "beta"),
		OAuthMount:            loginsDir,
		GitHubAPIURL:          srv.URL,
		HTTPClient:            srv.Client(),
		PortProber:            testPortProber(),
		DoctorInsideContainer: &insideContainer,
		Token:                 "tok-beta",
	})
	if err != nil || !rep2.OK {
		t.Fatalf("beta onboard failed: err=%v ok=%v", err, rep2.OK)
	}

	if rep1.CoreBindAddr == rep2.CoreBindAddr {
		t.Fatalf("sibling projects received colliding core ports: %s", rep1.CoreBindAddr)
	}
	if rep1.DashboardAddr == rep2.DashboardAddr {
		t.Fatalf("sibling projects received colliding dashboard ports: %s", rep1.DashboardAddr)
	}
	if rep1.CoreBindAddr != "127.0.0.1:8080" || rep1.DashboardAddr != "127.0.0.1:8081" {
		t.Fatalf("alpha ports = (%s, %s), want (127.0.0.1:8080, 127.0.0.1:8081)", rep1.CoreBindAddr, rep1.DashboardAddr)
	}
	if rep2.CoreBindAddr != "127.0.0.1:8082" || rep2.DashboardAddr != "127.0.0.1:8083" {
		t.Fatalf("beta ports = (%s, %s), want (127.0.0.1:8082, 127.0.0.1:8083)", rep2.CoreBindAddr, rep2.DashboardAddr)
	}
}

func TestPrintTokenInstructions(t *testing.T) {
	var buf bytes.Buffer
	PrintTokenInstructions(&buf, "acme/app")
	out := buf.String()

	required := []string{
		GitHubFineGrainedPATURL,
		"Contents: Read and write",
		"Issues: Read and write",
		"Pull requests: Read and write",
		"Metadata: Read-only",
		"acme/app",
	}
	for _, want := range required {
		if !strings.Contains(out, want) {
			t.Fatalf("token instructions missing %q:\n%s", want, out)
		}
	}
}

func TestOnboardGetRepoFailureAbortsCleanly(t *testing.T) {
	state := &mockGitHubState{
		failGetRepoStatus: http.StatusUnauthorized,
	}
	srv := newMockGitHubServer(t, state)
	defer srv.Close()

	outDir := filepath.Join(t.TempDir(), "badtok")
	insideContainer := false
	report, err := Run(context.Background(), Options{
		Repo:                  "acme/app",
		Project:               "badtok",
		OutDir:                outDir,
		OAuthMount:            createLoginsDir(t, true, true, true),
		GitHubAPIURL:          srv.URL,
		HTTPClient:            srv.Client(),
		PortProber:            testPortProber(),
		DoctorInsideContainer: &insideContainer,
		Token:                 "bad-token",
	})
	if err != nil {
		t.Fatalf("expected nil fatal error with FAIL checklist, got: %v", err)
	}
	if report.OK {
		t.Fatalf("expected report.OK=false on GetRepo 401")
	}
	if chk, ok := findCheck(report, "repo_detection"); !ok || chk.Status != StatusFail {
		t.Fatalf("expected repo_detection FAIL, got %+v", chk)
	}
	if _, statErr := os.Stat(filepath.Join(outDir, "factory.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("expected factory.yaml NOT to be stamped when GetRepo fails")
	}
	if _, statErr := os.Stat(filepath.Join(outDir, ".env")); !os.IsNotExist(statErr) {
		t.Fatalf("expected .env NOT to be written when GetRepo fails")
	}
}

func TestOnboardPromptNotBoundedByAPITimeout(t *testing.T) {
	state := &mockGitHubState{
		defaultBranch:   "main",
		rootFiles:       []ContentEntry{{Name: "package.json", Type: "file"}},
		permissions:     RepoPermissions{Pull: true, Push: true},
		branchProtected: true,
	}
	srv := newMockGitHubServer(t, state)
	defer srv.Close()

	outDir := filepath.Join(t.TempDir(), "slowprompt")
	insideContainer := false
	report, err := Run(context.Background(), Options{
		Repo:                  "acme/app",
		Project:               "slowprompt",
		OutDir:                outDir,
		OAuthMount:            createLoginsDir(t, true, true, true),
		GitHubAPIURL:          srv.URL,
		HTTPClient:            srv.Client(),
		PortProber:            testPortProber(),
		DoctorInsideContainer: &insideContainer,
		APITimeout:            100 * time.Millisecond,
		LookupEnv:             func(string) (string, bool) { return "", false },
		PromptToken: func(io.Writer, string) (string, error) {
			// Exceeds APITimeout — must NOT cause context deadline exceeded for API calls.
			time.Sleep(150 * time.Millisecond)
			return "tok-after-slow-prompt", nil
		},
	})
	if err != nil || !report.OK {
		t.Fatalf("expected success after slow prompt, got err=%v ok=%v checks=%+v", err, report.OK, report.Checks)
	}
}

func TestOnboardDotEnvAtomicExplicitBindHostAndQuoting(t *testing.T) {
	state := &mockGitHubState{
		defaultBranch:   "main",
		rootFiles:       []ContentEntry{{Name: "package.json", Type: "file"}},
		permissions:     RepoPermissions{Pull: true, Push: true},
		branchProtected: true,
	}
	srv := newMockGitHubServer(t, state)
	defer srv.Close()

	outDir := filepath.Join(t.TempDir(), "bindhost")
	loginsDir := createLoginsDir(t, true, true, true)
	insideContainer := false

	// Operators JSON containing both double quotes and a single quote to verify round-trip without double-escaping.
	opsJSON := `{"tok1":{"actor_id":"o'brien","role":"operator"}}`

	rep1, err := Run(context.Background(), Options{
		Repo:                  "acme/app",
		Project:               "bindhost",
		OutDir:                outDir,
		OAuthMount:            loginsDir,
		OperatorsJSON:         opsJSON,
		GitHubAPIURL:          srv.URL,
		HTTPClient:            srv.Client(),
		PortProber:            testPortProber(),
		DoctorInsideContainer: &insideContainer,
		Token:                 "tok-bind",
	})
	if err != nil || !rep1.OK {
		t.Fatalf("first Run failed: err=%v ok=%v", err, rep1.OK)
	}

	envPath := filepath.Join(outDir, ".env")
	// Loosen permissions to verify atomic update restores 0600.
	if err := os.Chmod(envPath, 0o644); err != nil {
		t.Fatal(err)
	}

	// Re-run with explicit --bind-host 10.10.0.5: must override existing FACTORY_VPN_BIND_ADDR.
	rep2, err := Run(context.Background(), Options{
		Repo:                  "acme/app",
		Project:               "bindhost",
		OutDir:                outDir,
		OAuthMount:            loginsDir,
		BindHost:              "10.10.0.5",
		GitHubAPIURL:          srv.URL,
		HTTPClient:            srv.Client(),
		PortProber:            testPortProber(),
		DoctorInsideContainer: &insideContainer,
		Token:                 "tok-bind",
	})
	if err != nil || !rep2.OK {
		t.Fatalf("second Run with explicit --bind-host failed: err=%v ok=%v", err, rep2.OK)
	}

	info, err := os.Stat(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf(".env mode = %04o, want 0600", info.Mode().Perm())
	}

	// Ensure no leftover .env.tmp.* files exist.
	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".env.tmp.") {
			t.Fatalf("leftover temp file found: %s", e.Name())
		}
	}

	vals, err := ports.ParseDotEnv(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if vals["FACTORY_VPN_BIND_ADDR"] != "10.10.0.5" {
		t.Fatalf("FACTORY_VPN_BIND_ADDR = %q, want 10.10.0.5", vals["FACTORY_VPN_BIND_ADDR"])
	}
	if vals["FACTORY_BIND_ADDR"] != "10.10.0.5:8080" {
		t.Fatalf("FACTORY_BIND_ADDR = %q, want 10.10.0.5:8080", vals["FACTORY_BIND_ADDR"])
	}
	if vals["FACTORY_OPERATORS_JSON"] != opsJSON {
		t.Fatalf("FACTORY_OPERATORS_JSON round-trip = %q, want %q", vals["FACTORY_OPERATORS_JSON"], opsJSON)
	}
}

func TestOnboardStampFailureSkipsDotEnv(t *testing.T) {
	state := &mockGitHubState{
		defaultBranch:   "main",
		rootFiles:       []ContentEntry{{Name: "package.json", Type: "file"}},
		permissions:     RepoPermissions{Pull: true, Push: true},
		branchProtected: true,
	}
	srv := newMockGitHubServer(t, state)
	defer srv.Close()

	// Pre-populate an invalid factory.yaml so StampProjectIdempotent fails validation.
	outDir := filepath.Join(t.TempDir(), "broken")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "factory.yaml"), []byte(":::invalid-yaml"), 0o644); err != nil {
		t.Fatal(err)
	}

	insideContainer := false
	report, err := Run(context.Background(), Options{
		Repo:                  "acme/app",
		Project:               "broken",
		OutDir:                outDir,
		OAuthMount:            createLoginsDir(t, true, true, true),
		GitHubAPIURL:          srv.URL,
		HTTPClient:            srv.Client(),
		PortProber:            testPortProber(),
		DoctorInsideContainer: &insideContainer,
		Token:                 "tok-broken",
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if report.OK {
		t.Fatalf("expected report.OK=false when stamping fails")
	}
	if _, statErr := os.Stat(filepath.Join(outDir, ".env")); !os.IsNotExist(statErr) {
		t.Fatalf("expected .env NOT to be written when stamping fails")
	}
	if chk, ok := findCheck(report, "dotenv_file"); !ok || chk.Status != StatusFail || !strings.Contains(chk.Detail, "skipped") {
		t.Fatalf("expected dotenv_file FAIL skipped, got %+v", chk)
	}
}
