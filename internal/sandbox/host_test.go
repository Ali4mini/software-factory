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
