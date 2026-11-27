package ghauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveToken_FromGHConfigDirHostsYAML(t *testing.T) {
	dir := t.TempDir()
	hosts := "github.com:\n    user: Ali4mini\n    oauth_token: gho_test_token_123\n    git_protocol: ssh\n"
	if err := os.WriteFile(filepath.Join(dir, "hosts.yml"), []byte(hosts), 0o600); err != nil {
		t.Fatalf("write hosts.yml: %v", err)
	}

	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_CONFIG_DIR", dir)

	if got := ResolveToken(); got != "gho_test_token_123" {
		t.Fatalf("ResolveToken() = %q, want gho_test_token_123", got)
	}
}

func TestResolveToken_EnvPrecedence(t *testing.T) {
	t.Setenv("GH_TOKEN", "gho_env_token")
	if got := ResolveToken(); got != "gho_env_token" {
		t.Fatalf("ResolveToken() = %q, want gho_env_token", got)
	}
}

func TestCheckRepoAccess(t *testing.T) {
	ctx := context.Background()

	if res := CheckRepoAccess(ctx, "", "owner/repo", ""); res.OK || res.Status != "missing" {
		t.Fatalf("empty token: got %+v, want missing", res)
	}

	cases := []struct {
		name       string
		statusCode int
		body       string
		wantOK     bool
		wantStatus string
	}{
		{"invalid_401", http.StatusUnauthorized, `{}`, false, "invalid"},
		{"forbidden_403", http.StatusForbidden, `{}`, false, "no_access"},
		{"not_found_404", http.StatusNotFound, `{}`, false, "no_access"},
		{"read_only", http.StatusOK, `{"permissions":{"push":false}}`, false, "read_only"},
		{"ok_write", http.StatusOK, `{"permissions":{"push":true}}`, true, "ok"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/owner/repo" {
					t.Fatalf("unexpected path: %s", r.URL.Path)
				}
				w.WriteHeader(tc.statusCode)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			res := CheckRepoAccess(ctx, "ghp_test", "owner/repo", srv.URL)
			if res.OK != tc.wantOK || res.Status != tc.wantStatus {
				t.Fatalf("got %+v, want ok=%v status=%q", res, tc.wantOK, tc.wantStatus)
			}
		})
	}
}
