package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
)

func TestHostRunner_RunInSandbox_ExecutesInWorktreeAndStripsSecrets(t *testing.T) {
	baseDir := t.TempDir()
	wsDir := filepath.Join(baseDir, "run-host-1")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}

	// Ensure host secrets are never leaked into the child process.
	t.Setenv("FACTORY_GITHUB_TOKEN", "ghp_super_secret_should_not_leak")
	t.Setenv("GITHUB_TOKEN", "ghs_secret_should_not_leak")
	t.Setenv("GH_TOKEN", "gho_secret_should_not_leak")

	runner := NewHostRunner(config.SandboxConfig{
		Backend:     "host",
		WorkDir:     "/workspace",
		StepTimeout: 10 * time.Second,
	}, baseDir).WithProject("demo")

	res, err := runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:        "run-host-1",
		WorkspaceDir: wsDir,
		Command:      []string{"sh", "-c", `pwd; echo "F=$FACTORY_GITHUB_TOKEN G=$GITHUB_TOKEN GH=$GH_TOKEN SAFE=$SAFE_VAR"`},
		Env:          []string{"SAFE_VAR=hello", "FACTORY_INTERNAL=nope"},
	})
	if err != nil {
		t.Fatalf("RunInSandbox unexpected error: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0 (stderr=%s)", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stdout, wsDir) {
		t.Fatalf("expected stdout to contain workspace dir %q, got %q", wsDir, res.Stdout)
	}
	if !strings.Contains(res.Stdout, "F= G= GH= SAFE=hello") {
		t.Fatalf("secret env vars leaked or SAFE_VAR missing: %q", res.Stdout)
	}
}

func TestHostRunner_RejectsWorkspaceEscape(t *testing.T) {
	baseDir := t.TempDir()
	outsideDir := t.TempDir()
	insideDir := filepath.Join(baseDir, "run-inside")
	if err := os.MkdirAll(insideDir, 0o755); err != nil {
		t.Fatalf("mkdir insideDir: %v", err)
	}

	runner := NewHostRunner(config.SandboxConfig{
		Backend:     "host",
		WorkDir:     "/workspace",
		StepTimeout: 5 * time.Second,
	}, baseDir)

	// Workspace outside baseWorkDir must be rejected.
	if _, err := runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:        "run-outside",
		WorkspaceDir: outsideDir,
		Command:      []string{"true"},
	}); err == nil {
		t.Fatalf("expected error for WorkspaceDir outside baseWorkDir")
	}

	// Relative WorkDir escaping WorkspaceDir must be rejected.
	if _, err := runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:        "run-inside",
		WorkspaceDir: insideDir,
		WorkDir:      "..",
		Command:      []string{"true"},
	}); err == nil {
		t.Fatalf("expected error for WorkDir escaping workspace")
	}
}

func TestHostRunner_EnforcesTimeout(t *testing.T) {
	baseDir := t.TempDir()
	wsDir := filepath.Join(baseDir, "run-timeout")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}

	runner := NewHostRunner(config.SandboxConfig{
		Backend:     "host",
		StepTimeout: 5 * time.Second,
	}, baseDir)

	res, err := runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:        "run-timeout",
		WorkspaceDir: wsDir,
		Command:      []string{"sh", "-c", "sleep 30"},
		Timeout:      150 * time.Millisecond,
	})
	if err == nil {
		t.Fatalf("expected timeout error, got nil")
	}
	if !res.TimedOut {
		t.Fatalf("expected res.TimedOut == true, got false (err=%v)", err)
	}
}

func TestHostRunner_RunVerify_OrderAndShortCircuit(t *testing.T) {
	baseDir := t.TempDir()
	wsDir := filepath.Join(baseDir, "run-verify")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}

	runner := NewHostRunner(config.SandboxConfig{
		Backend:     "host",
		StepTimeout: 10 * time.Second,
	}, baseDir).WithProject("demo")

	// Passing verify pipeline.
	report, err := runner.RunVerify(context.Background(), "run-verify", wsDir, config.VerifyConfig{
		Build: "echo build-ok",
		Test:  "echo test-ok",
		Lint:  "echo lint-ok",
	})
	if err != nil {
		t.Fatalf("RunVerify passing unexpected error: %v", err)
	}
	if !report.Passed || len(report.Checks) != 3 {
		t.Fatalf("expected 3 passing checks, got %+v", report)
	}

	// Failing test short-circuits before lint.
	failReport, err := runner.RunVerify(context.Background(), "run-verify", wsDir, config.VerifyConfig{
		Build: "echo build-ok",
		Test:  "echo test-boom >&2; exit 2",
		Lint:  "echo lint-should-not-run",
	})
	if err != nil {
		t.Fatalf("RunVerify non-zero exit should return nil err, got: %v", err)
	}
	if failReport.Passed || failReport.FailedCheck != "test" || len(failReport.Checks) != 2 {
		t.Fatalf("expected short-circuit failure at test, got %+v", failReport)
	}
	if failReport.Checks[1].ExitCode != 2 || !strings.Contains(failReport.Checks[1].Output, "test-boom") {
		t.Fatalf("unexpected failed check details: %+v", failReport.Checks[1])
	}
}

func TestHostRunner_IsolatesHomeAndXDGWhenOAuthDisabled(t *testing.T) {
	baseDir := t.TempDir()
	wsDir := filepath.Join(baseDir, "run-isolated-home")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}

	fakeHostHome := t.TempDir()
	t.Setenv("HOME", fakeHostHome)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(fakeHostHome, "real-config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(fakeHostHome, "real-cache"))

	runner := NewHostRunner(config.SandboxConfig{
		Backend:     "host",
		StepTimeout: 10 * time.Second,
	}, baseDir)

	res, err := runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:        "run-isolated-home",
		WorkspaceDir: wsDir,
		DisableOAuth: true,
		Command:      []string{"sh", "-c", `printf "HOME=%s\nXDG_CONFIG=%s\nXDG_CACHE=%s\n" "$HOME" "$XDG_CONFIG_HOME" "$XDG_CACHE_HOME"`},
	})
	if err != nil {
		t.Fatalf("RunInSandbox unexpected error: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0 (stderr=%s)", res.ExitCode, res.Stderr)
	}

	var gotHome, gotConfig, gotCache string
	for _, line := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
		switch {
		case strings.HasPrefix(line, "HOME="):
			gotHome = strings.TrimPrefix(line, "HOME=")
		case strings.HasPrefix(line, "XDG_CONFIG="):
			gotConfig = strings.TrimPrefix(line, "XDG_CONFIG=")
		case strings.HasPrefix(line, "XDG_CACHE="):
			gotCache = strings.TrimPrefix(line, "XDG_CACHE=")
		}
	}
	if gotHome == "" || gotHome == fakeHostHome {
		t.Fatalf("expected isolated ephemeral HOME != %q, got %q", fakeHostHome, gotHome)
	}
	if gotConfig != filepath.Join(gotHome, ".config") {
		t.Fatalf("XDG_CONFIG_HOME = %q, want %q", gotConfig, filepath.Join(gotHome, ".config"))
	}
	if gotCache != filepath.Join(gotHome, ".cache") {
		t.Fatalf("XDG_CACHE_HOME = %q, want %q", gotCache, filepath.Join(gotHome, ".cache"))
	}
	// Ephemeral home must be cleaned up after step completes.
	if _, statErr := os.Stat(gotHome); !os.IsNotExist(statErr) {
		t.Fatalf("expected ephemeral HOME %q to be removed after execution", gotHome)
	}
}

func TestHostRunner_CopiesRootLevelOAuthFiles(t *testing.T) {
	baseDir := t.TempDir()
	wsDir := filepath.Join(baseDir, "run-oauth-root")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}

	oauthDir := t.TempDir()
	for name, content := range map[string]string{
		".credentials.json":       `{"claude":"ok"}`,
		"config.toml":             `model = "sol-6.2"`,
		"auth.json":               `{"codex_token":"tok"}`,
		"antigravity-oauth-token": `agy-tok`,
		"ignore.sqlite":           `should-skip`,
	} {
		if err := os.WriteFile(filepath.Join(oauthDir, name), []byte(content), 0o600); err != nil {
			t.Fatalf("write oauth file %s: %v", name, err)
		}
	}

	runner := NewHostRunner(config.SandboxConfig{
		Backend:        "host",
		OAuthMountPath: oauthDir,
		StepTimeout:    10 * time.Second,
	}, baseDir)

	res, err := runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:        "run-oauth-root",
		WorkspaceDir: wsDir,
		Command: []string{
			"sh", "-c",
			`set -e; cat "$CLAUDE_CONFIG_DIR/.credentials.json"; echo ""; cat "$CODEX_HOME/config.toml"; echo ""; cat "$CODEX_HOME/auth.json"; echo ""; cat "$HOME/.gemini/antigravity-cli/antigravity-oauth-token"; echo ""; test ! -f "$HOME/.codex/ignore.sqlite"`,
		},
	})
	if err != nil {
		t.Fatalf("RunInSandbox unexpected error: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0 (stderr=%s)", res.ExitCode, res.Stderr)
	}
	for _, want := range []string{`{"claude":"ok"}`, `model = "sol-6.2"`, `{"codex_token":"tok"}`, `agy-tok`} {
		if !strings.Contains(res.Stdout, want) {
			t.Fatalf("expected stdout to contain %q, got %q", want, res.Stdout)
		}
	}
}
