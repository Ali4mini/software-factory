package retro

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
)

func TestCommitWorkspaceIfGitRepo_GitSigning(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen not available")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir := t.TempDir()
	keyPath := filepath.Join(tmpDir, "retro_ed25519")
	if out, err := exec.Command("ssh-keygen", "-t", "ed25519", "-N", "", "-f", keyPath, "-C", "factory-retro@users.noreply.github.com").CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen failed: %v: %s", err, out)
	}
	pubBytes, err := os.ReadFile(keyPath + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	allowedSigners := filepath.Join(tmpDir, "allowed_signers")
	if err := os.WriteFile(allowedSigners, []byte("factory-retro@users.noreply.github.com "+strings.TrimSpace(string(pubBytes))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	wsDir := filepath.Join(tmpDir, "repo")
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit("init", wsDir)
	if err := os.WriteFile(filepath.Join(wsDir, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("-C", wsDir, "add", "README.md")
	runGit("-C", wsDir, "-c", "user.name=Init", "-c", "user.email=init@example.com", "commit", "-m", "init")

	// 1. Signed commit succeeds and passes cryptographic verification.
	if err := os.WriteFile(filepath.Join(wsDir, "retro-fix.txt"), []byte("retro improvement\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = commitWorkspaceIfGitRepo(context.Background(), wsDir, "retro: signed improvement", config.GitSigningConfig{
		Enabled:  true,
		Method:   "ssh",
		KeyPath:  keyPath,
		SignTags: true,
	})
	if err != nil {
		t.Fatalf("commitWorkspaceIfGitRepo(signed) error = %v", err)
	}
	runGit("-C", wsDir, "-c", "gpg.ssh.allowedSignersFile="+allowedSigners, "verify-commit", "HEAD")

	// 2. Missing key fails loudly instead of producing an unsigned commit.
	t.Setenv("RETRO_MISSING_SIGNING_KEY", "")
	if err := os.WriteFile(filepath.Join(wsDir, "retro-fail.txt"), []byte("should fail\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = commitWorkspaceIfGitRepo(context.Background(), wsDir, "retro: should fail", config.GitSigningConfig{
		Enabled: true,
		Method:  "ssh",
		KeyEnv:  "RETRO_MISSING_SIGNING_KEY",
	})
	if err == nil {
		t.Fatalf("expected commitWorkspaceIfGitRepo to fail loudly when signing key is missing")
	}
}
