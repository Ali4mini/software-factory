package ghauth

import (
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
