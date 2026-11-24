package sandbox

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/pkg/stdcopy"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

type fakeContainerCall struct {
	Config     *container.Config
	HostConfig *container.HostConfig
	Name       string
	ID         string
}

type fakeDockerAPI struct {
	mu sync.Mutex

	createCalls []fakeContainerCall
	startCalls  []string
	removeCalls []struct {
		ID      string
		Options container.RemoveOptions
	}
	listCalls []container.ListOptions

	nextID             int
	startErr           error
	waitDelay          time.Duration
	closeErrChFirst    bool
	closeStatusChEmpty bool
	exitCodes          []int64
	stdoutByCall       []string
	stderrByCall       []string
	listContainers     []container.Summary
	removeErrByID      map[string]error
}

func (f *fakeDockerAPI) ContainerCreate(_ context.Context, cfg *container.Config, hostCfg *container.HostConfig, _ *network.NetworkingConfig, _ *ocispec.Platform, containerName string) (container.CreateResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.nextID++
	id := "ctr-" + string(rune('0'+f.nextID))
	f.createCalls = append(f.createCalls, fakeContainerCall{
		Config:     cfg,
		HostConfig: hostCfg,
		Name:       containerName,
		ID:         id,
	})
	return container.CreateResponse{ID: id}, nil
}

func (f *fakeDockerAPI) ContainerStart(_ context.Context, containerID string, _ container.StartOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.startCalls = append(f.startCalls, containerID)
	if f.startErr != nil {
		return f.startErr
	}
	return nil
}

func (f *fakeDockerAPI) ContainerWait(ctx context.Context, _ string, _ container.WaitCondition) (<-chan container.WaitResponse, <-chan error) {
	statusCh := make(chan container.WaitResponse, 1)
	errCh := make(chan error, 1)

	f.mu.Lock()
	idx := len(f.startCalls) - 1
	delay := f.waitDelay
	closeErrFirst := f.closeErrChFirst
	closeStatusEmpty := f.closeStatusChEmpty
	var code int64
	if idx >= 0 && idx < len(f.exitCodes) {
		code = f.exitCodes[idx]
	}
	f.mu.Unlock()

	if closeErrFirst {
		close(errCh)
	}

	go func() {
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				if !closeErrFirst {
					errCh <- ctx.Err()
				}
				return
			}
		}
		if closeStatusEmpty {
			close(statusCh)
			return
		}
		statusCh <- container.WaitResponse{StatusCode: code}
	}()
	return statusCh, errCh
}

func (f *fakeDockerAPI) ContainerLogs(_ context.Context, _ string, _ container.LogsOptions) (io.ReadCloser, error) {
	f.mu.Lock()
	idx := len(f.startCalls) - 1
	var outStr, errStr string
	if idx >= 0 && idx < len(f.stdoutByCall) {
		outStr = f.stdoutByCall[idx]
	}
	if idx >= 0 && idx < len(f.stderrByCall) {
		errStr = f.stderrByCall[idx]
	}
	f.mu.Unlock()

	var buf bytes.Buffer
	if outStr != "" {
		w := stdcopy.NewStdWriter(&buf, stdcopy.Stdout)
		_, _ = io.WriteString(w, outStr)
	}
	if errStr != "" {
		w := stdcopy.NewStdWriter(&buf, stdcopy.Stderr)
		_, _ = io.WriteString(w, errStr)
	}
	return io.NopCloser(&buf), nil
}

func (f *fakeDockerAPI) ContainerRemove(_ context.Context, containerID string, options container.RemoveOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.removeCalls = append(f.removeCalls, struct {
		ID      string
		Options container.RemoveOptions
	}{ID: containerID, Options: options})
	if f.removeErrByID != nil {
		if err, ok := f.removeErrByID[containerID]; ok {
			return err
		}
	}
	return nil
}

func (f *fakeDockerAPI) ContainerList(_ context.Context, options container.ListOptions) ([]container.Summary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.listCalls = append(f.listCalls, options)
	return append([]container.Summary(nil), f.listContainers...), nil
}

func runGitTestCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test User",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test User",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func setupBareRepo(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	bareDir := filepath.Join(tmp, "remote.git")
	seedDir := filepath.Join(tmp, "seed")

	runGitTestCmd(t, tmp, "init", "--bare", "--initial-branch=main", bareDir)
	runGitTestCmd(t, tmp, "clone", bareDir, seedDir)
	if err := os.WriteFile(filepath.Join(seedDir, "README.md"), []byte("# Demo\ninitial line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, seedDir, "add", "README.md")
	runGitTestCmd(t, seedDir, "commit", "-m", "initial commit")
	runGitTestCmd(t, seedDir, "push", "-u", "origin", "main")
	return bareDir
}

func TestGit_PrepareDiffAndPush_NoTokenInRemoteURL(t *testing.T) {
	bareRepo := setupBareRepo(t)
	baseWorkDir := t.TempDir()
	secretPAT := "ghp_superSecretPAT_9876543210"
	encodedPAT := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + secretPAT))

	runner := NewRunner(nil, config.SandboxConfig{}, baseWorkDir)
	ctx := context.Background()

	wsDir, err := runner.PrepareWorkspace(ctx, "run-101", bareRepo, "main", "factory/issue-101", secretPAT)
	if err != nil {
		t.Fatalf("PrepareWorkspace failed: %v", err)
	}

	// Verify active branch is factory/issue-101.
	branch := runGitTestCmd(t, wsDir, "rev-parse", "--abbrev-ref", "HEAD")
	if branch != "factory/issue-101" {
		t.Fatalf("expected branch factory/issue-101, got %q", branch)
	}

	// Verify .git/config does not contain the PAT, its base64 encoding, or extraheader.
	gitConfigBytes, err := os.ReadFile(filepath.Join(wsDir, ".git", "config"))
	if err != nil {
		t.Fatalf("read .git/config: %v", err)
	}
	gitConfig := string(gitConfigBytes)
	if strings.Contains(gitConfig, secretPAT) || strings.Contains(gitConfig, encodedPAT) || strings.Contains(strings.ToLower(gitConfig), "extraheader") {
		t.Fatalf("credentials leaked into .git/config:\n%s", gitConfig)
	}

	// Make changes: update README.md (+2 lines) and create hello.go (+3 lines), then commit.
	if err := os.WriteFile(filepath.Join(wsDir, "README.md"), []byte("# Demo\ninitial line\nline two\nline three\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "hello.go"), []byte("package main\n\nfunc hello() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, wsDir, "add", "README.md", "hello.go")
	runGitTestCmd(t, wsDir, "commit", "-m", "feat: add hello")

	files, lines, patch, err := runner.DiffStats(ctx, wsDir, "main")
	if err != nil {
		t.Fatalf("DiffStats failed: %v", err)
	}
	if len(files) != 2 || files[0] != "README.md" || files[1] != "hello.go" {
		t.Fatalf("unexpected changed files: %v", files)
	}
	if lines != 5 {
		t.Fatalf("expected 5 changed lines, got %d", lines)
	}
	if !strings.Contains(patch, "func hello()") || !strings.Contains(patch, "+line two") {
		t.Fatalf("patch missing expected hunks:\n%s", patch)
	}

	// Push branch using transient token and verify remote ref exists and .git/config remains clean.
	if err := runner.PushBranch(ctx, wsDir, "factory/issue-101", secretPAT); err != nil {
		t.Fatalf("PushBranch failed: %v", err)
	}
	remoteHead := runGitTestCmd(t, bareRepo, "rev-parse", "refs/heads/factory/issue-101")
	localHead := runGitTestCmd(t, wsDir, "rev-parse", "HEAD")
	if remoteHead != localHead {
		t.Fatalf("remote branch head %q != local head %q", remoteHead, localHead)
	}

	gitConfigAfterPush, err := os.ReadFile(filepath.Join(wsDir, ".git", "config"))
	if err != nil {
		t.Fatalf("read .git/config after push: %v", err)
	}
	if strings.Contains(string(gitConfigAfterPush), secretPAT) || strings.Contains(string(gitConfigAfterPush), encodedPAT) {
		t.Fatalf("credentials leaked into .git/config after push:\n%s", string(gitConfigAfterPush))
	}

	// Verify secret token is never leaked in git errors.
	_, err = runner.PrepareWorkspace(ctx, "run-bad", filepath.Join(baseWorkDir, "does-not-exist.git"), "main", "factory/bad", secretPAT)
	if err == nil {
		t.Fatal("expected error cloning nonexistent repo")
	}
	if strings.Contains(err.Error(), secretPAT) || strings.Contains(err.Error(), encodedPAT) {
		t.Fatalf("error leaked secret PAT: %v", err)
	}

	// Verify path traversal runID is rejected.
	if _, err := runner.PrepareWorkspace(ctx, "../escape", bareRepo, "main", "factory/escape", ""); err == nil {
		t.Fatal("expected error for path traversal runID")
	}
}

func TestDocker_RunInSandbox_EnforcesCapsNoSecretsAndOAuthTmpfsCopy(t *testing.T) {
	fake := &fakeDockerAPI{
		exitCodes:    []int64{0},
		stdoutByCall: []string{"hello stdout\n"},
		stderrByCall: []string{"warn stderr\n"},
	}

	cfg := config.SandboxConfig{
		DevcontainerDir: ".devcontainer",
		Image:           "ghcr.io/example/dev:latest",
		CPULimit:        "2.0",
		MemoryLimit:     "4g",
		IOWeight:        100,
		WorkDir:         "/workspace",
		StepTimeout:     5 * time.Second,
		OAuthMountPath:  "/host/oauth/claude",
	}

	baseWorkDir := t.TempDir()
	wsDir := filepath.Join(baseWorkDir, "run-42")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runner := NewRunner(fake, cfg, baseWorkDir)

	res, err := runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:        "run-42",
		Project:      "my-web-app",
		WorkspaceDir: wsDir,
		Command:      []string{"claude", "--print", "hello"},
		Env: []string{
			"FACTORY_GITHUB_TOKEN=ghp_secret",
			"FACTORY_OPERATORS_JSON={}",
			"GITHUB_TOKEN=ghp_secret2",
			"GITHUB_REPOSITORY=owner/repo",
			"APP_ENV=test",
			"HOME=/root",
		},
		ExtraEnv: []string{
			"FACTORY_GITHUB_TOKEN=evil",
			"GITHUB_TOKEN=evil2",
			"LLM_PROXY_URL=http://llmproxy:8081",
		},
		ExtraBinds: []string{
			"/host/mcp-bridge:/run/mcp-bridge:ro",
		},
	})
	if err != nil {
		t.Fatalf("RunInSandbox failed: %v", err)
	}

	if res.ExitCode != 0 {
		t.Fatalf("expected exit code 0, got %d", res.ExitCode)
	}
	if res.Stdout != "hello stdout\n" {
		t.Fatalf("unexpected stdout: %q", res.Stdout)
	}
	if res.Stderr != "warn stderr\n" {
		t.Fatalf("unexpected stderr: %q", res.Stderr)
	}

	if len(fake.createCalls) != 1 {
		t.Fatalf("expected 1 ContainerCreate call, got %d", len(fake.createCalls))
	}
	call := fake.createCalls[0]

	// Resource caps.
	if call.HostConfig.NanoCPUs != 2_000_000_000 {
		t.Fatalf("expected NanoCPUs 2000000000, got %d", call.HostConfig.NanoCPUs)
	}
	wantMem := int64(4) * 1024 * 1024 * 1024
	if call.HostConfig.Memory != wantMem {
		t.Fatalf("expected Memory %d, got %d", wantMem, call.HostConfig.Memory)
	}
	if call.HostConfig.BlkioWeight != 100 {
		t.Fatalf("expected BlkioWeight 100, got %d", call.HostConfig.BlkioWeight)
	}

	// Labels.
	if call.Config.Labels["factory.project"] != "my-web-app" {
		t.Fatalf("expected label factory.project=my-web-app, got %q", call.Config.Labels["factory.project"])
	}
	if call.Config.Labels["factory.run"] != "run-42" {
		t.Fatalf("expected label factory.run=run-42, got %q", call.Config.Labels["factory.run"])
	}

	// Env sanitization & HOME override.
	envMap := make(map[string]string)
	for _, kv := range call.Config.Env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("malformed env entry %q", kv)
		}
		upper := strings.ToUpper(k)
		if strings.HasPrefix(upper, "FACTORY_") || strings.HasPrefix(upper, "GITHUB_") {
			t.Fatalf("forbidden secret env leaked into container: %q", kv)
		}
		envMap[k] = v
	}
	if envMap["APP_ENV"] != "test" {
		t.Fatalf("expected APP_ENV=test, got %q", envMap["APP_ENV"])
	}
	if envMap["LLM_PROXY_URL"] != "http://llmproxy:8081" {
		t.Fatalf("expected LLM_PROXY_URL in container env, got %q", envMap["LLM_PROXY_URL"])
	}
	if envMap["HOME"] != OAuthHomeDir {
		t.Fatalf("expected HOME=%s, got %q", OAuthHomeDir, envMap["HOME"])
	}

	// Binds: workspace, RO OAuth mount, and ExtraBinds.
	wantBinds := []string{
		wsDir + ":/workspace",
		"/host/oauth/claude:/run/factory-oauth-ro:ro",
		"/host/mcp-bridge:/run/mcp-bridge:ro",
	}
	for _, wb := range wantBinds {
		found := false
		for _, b := range call.HostConfig.Binds {
			if b == wb {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected bind %q in %v", wb, call.HostConfig.Binds)
		}
	}

	// OAuth writable copy and HOME must be backed by container-local tmpfs.
	if call.HostConfig.Tmpfs[OAuthWritableDir] != "rw,noexec,nosuid,nodev,size=64m" {
		t.Fatalf("expected tmpfs mount for %s with rw,noexec,nosuid,nodev,size=64m, got %v", OAuthWritableDir, call.HostConfig.Tmpfs)
	}
	if call.HostConfig.Tmpfs[OAuthHomeDir] != "rw,nosuid,nodev,size=128m" {
		t.Fatalf("expected tmpfs mount for %s with rw,nosuid,nodev,size=128m, got %v", OAuthHomeDir, call.HostConfig.Tmpfs)
	}

	// OAuth wrapper copies RO mount to writable /tmp/factory-oauth and runs original command.
	cmdSlice := []string(call.Config.Cmd)
	if len(cmdSlice) < 4 || cmdSlice[0] != "sh" || cmdSlice[1] != "-c" {
		t.Fatalf("expected sh -c wrapper for OAuth copy, got %v", cmdSlice)
	}
	wrapper := cmdSlice[2]
	if !strings.Contains(wrapper, OAuthReadOnlyMount) || !strings.Contains(wrapper, OAuthWritableDir) || !strings.Contains(wrapper, "HOME_DIR="+OAuthHomeDir) || !strings.Contains(wrapper, `export HOME="$HOME_DIR"`) {
		t.Fatalf("OAuth wrapper missing expected copy/HOME setup: %q", wrapper)
	}
	if cmdSlice[len(cmdSlice)-3] != "claude" || cmdSlice[len(cmdSlice)-2] != "--print" || cmdSlice[len(cmdSlice)-1] != "hello" {
		t.Fatalf("original command args not preserved in wrapper: %v", cmdSlice)
	}

	// Container unconditionally removed with Force: true.
	if len(fake.removeCalls) != 1 {
		t.Fatalf("expected 1 ContainerRemove call, got %d", len(fake.removeCalls))
	}
	if fake.removeCalls[0].ID != call.ID || !fake.removeCalls[0].Options.Force {
		t.Fatalf("expected forceful removal of %q, got %+v", call.ID, fake.removeCalls[0])
	}

	// Subtest: container removed even on start failure and timeout.
	t.Run("removes container on start error", func(t *testing.T) {
		fStartErr := &fakeDockerAPI{startErr: errors.New("boom")}
		r := NewRunner(fStartErr, cfg, baseWorkDir)
		_, err := r.RunInSandbox(context.Background(), ExecRequest{
			RunID:        "run-err",
			Project:      "my-web-app",
			WorkspaceDir: wsDir,
			Command:      []string{"echo", "hi"},
		})
		if err == nil {
			t.Fatal("expected start error")
		}
		if len(fStartErr.removeCalls) != 1 || !fStartErr.removeCalls[0].Options.Force {
			t.Fatalf("expected container force-removed on start error, got %+v", fStartErr.removeCalls)
		}
	})

	t.Run("enforces step_timeout, captures logs, and removes container", func(t *testing.T) {
		fTimeout := &fakeDockerAPI{
			waitDelay:    500 * time.Millisecond,
			stdoutByCall: []string{"partial stdout before timeout\n"},
			stderrByCall: []string{"partial stderr before timeout\n"},
		}
		shortCfg := cfg
		shortCfg.StepTimeout = 30 * time.Millisecond
		r := NewRunner(fTimeout, shortCfg, baseWorkDir)

		res, err := r.RunInSandbox(context.Background(), ExecRequest{
			RunID:        "run-timeout",
			Project:      "my-web-app",
			WorkspaceDir: wsDir,
			Command:      []string{"sleep", "10"},
		})
		if err == nil {
			t.Fatal("expected timeout error")
		}
		if !res.TimedOut {
			t.Fatal("expected res.TimedOut == true")
		}
		if res.Stdout != "partial stdout before timeout\n" {
			t.Fatalf("expected timeout stdout captured, got %q", res.Stdout)
		}
		if res.Stderr != "partial stderr before timeout\n" {
			t.Fatalf("expected timeout stderr captured, got %q", res.Stderr)
		}
		if len(fTimeout.removeCalls) != 1 || !fTimeout.removeCalls[0].Options.Force {
			t.Fatalf("expected container force-removed on timeout, got %+v", fTimeout.removeCalls)
		}
	})

	t.Run("handles closed errCh without silently succeeding", func(t *testing.T) {
		fClosedErr := &fakeDockerAPI{
			closeErrChFirst: true,
			waitDelay:       15 * time.Millisecond,
			exitCodes:       []int64{7},
			stdoutByCall:    []string{"still waited for status\n"},
		}
		r := NewRunner(fClosedErr, cfg, baseWorkDir)
		res, err := r.RunInSandbox(context.Background(), ExecRequest{
			RunID:        "run-closed-errch",
			Project:      "my-web-app",
			WorkspaceDir: wsDir,
			Command:      []string{"false"},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.ExitCode != 7 {
			t.Fatalf("expected exit code 7 after errCh close, got %d", res.ExitCode)
		}
		if res.Stdout != "still waited for status\n" {
			t.Fatalf("unexpected stdout: %q", res.Stdout)
		}
	})

	t.Run("errors if statusCh closes without exit status", func(t *testing.T) {
		fClosedStatus := &fakeDockerAPI{
			closeErrChFirst:    true,
			closeStatusChEmpty: true,
		}
		r := NewRunner(fClosedStatus, cfg, baseWorkDir)
		if _, err := r.RunInSandbox(context.Background(), ExecRequest{
			RunID:        "run-closed-status",
			Project:      "my-web-app",
			WorkspaceDir: wsDir,
			Command:      []string{"true"},
		}); err == nil {
			t.Fatal("expected error when statusCh closes without status")
		}
	})

	t.Run("CleanupRun removes labeled containers and workspace", func(t *testing.T) {
		fCleanup := &fakeDockerAPI{
			listContainers: []container.Summary{
				{ID: "orphan-1"},
				{ID: "orphan-2"},
			},
		}
		r := NewRunner(fCleanup, cfg, baseWorkDir)
		if err := r.CleanupRun(context.Background(), "run-42"); err != nil {
			t.Fatalf("CleanupRun failed: %v", err)
		}
		if len(fCleanup.listCalls) != 1 {
			t.Fatalf("expected 1 ContainerList call, got %d", len(fCleanup.listCalls))
		}
		labelVals := fCleanup.listCalls[0].Filters.Get("label")
		if len(labelVals) != 1 || labelVals[0] != "factory.run=run-42" {
			t.Fatalf("expected label filter factory.run=run-42, got %v", labelVals)
		}
		if len(fCleanup.removeCalls) != 2 {
			t.Fatalf("expected 2 ContainerRemove calls, got %d", len(fCleanup.removeCalls))
		}
		if _, err := os.Stat(wsDir); !os.IsNotExist(err) {
			t.Fatalf("expected workspace %s to be removed, stat err=%v", wsDir, err)
		}
	})
}

func TestVerify_BuildOptionalAndCustomChecksRunInOrder(t *testing.T) {
	baseWorkDir := t.TempDir()
	wsDir := filepath.Join(baseWorkDir, "run-verify")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.SandboxConfig{
		Image:       "golang:1.24",
		CPULimit:    "1.0",
		MemoryLimit: "1g",
		IOWeight:    100,
		WorkDir:     "/workspace",
		StepTimeout: 10 * time.Second,
	}

	t.Run("empty build skipped and checks run in order", func(t *testing.T) {
		fake := &fakeDockerAPI{
			exitCodes:    []int64{0, 0, 0},
			stdoutByCall: []string{"tests ok", "lint ok", "typecheck ok"},
		}
		runner := NewRunner(fake, cfg, baseWorkDir)

		report, err := runner.RunVerify(context.Background(), "run-v1", wsDir, config.VerifyConfig{
			Build: "",
			Test:  "go test ./...",
			Lint:  "golangci-lint run",
			Custom: []config.VerifyCustomCheck{
				{Name: "typecheck", Command: "npx tsc --noEmit"},
			},
		})
		if err != nil {
			t.Fatalf("RunVerify failed: %v", err)
		}
		if !report.Passed {
			t.Fatalf("expected Passed=true, got %+v", report)
		}
		if len(report.Checks) != 3 {
			t.Fatalf("expected 3 checks (build skipped), got %d: %+v", len(report.Checks), report.Checks)
		}
		wantOrder := []struct{ name, cmd string }{
			{"test", "go test ./..."},
			{"lint", "golangci-lint run"},
			{"typecheck", "npx tsc --noEmit"},
		}
		for i, want := range wantOrder {
			if report.Checks[i].Name != want.name || !report.Checks[i].Passed {
				t.Fatalf("check[%d] mismatch: got %+v, want %s", i, report.Checks[i], want.name)
			}
			gotCmd := strings.Join(fake.createCalls[i].Config.Cmd, " ")
			if !strings.Contains(gotCmd, want.cmd) {
				t.Fatalf("container[%d] command %q did not contain %q", i, gotCmd, want.cmd)
			}
		}
	})

	t.Run("short-circuits on failing check and reports name and output", func(t *testing.T) {
		fake := &fakeDockerAPI{
			exitCodes:    []int64{0, 0, 1, 0},
			stdoutByCall: []string{"build ok", "test ok", "lint failed on line 12", "should not run"},
			stderrByCall: []string{"", "", "unused variable x", ""},
		}
		runner := NewRunner(fake, cfg, baseWorkDir)

		report, err := runner.RunVerify(context.Background(), "run-v2", wsDir, config.VerifyConfig{
			Build: "npm run build",
			Test:  "npm test",
			Lint:  "npm run lint",
			Custom: []config.VerifyCustomCheck{
				{Name: "e2e", Command: "npm run e2e"},
			},
		})
		if err != nil {
			t.Fatalf("RunVerify returned unexpected err: %v", err)
		}
		if report.Passed {
			t.Fatal("expected Passed=false")
		}
		if report.FailedCheck != "lint" {
			t.Fatalf("expected FailedCheck=lint, got %q", report.FailedCheck)
		}
		if len(report.Checks) != 3 {
			t.Fatalf("expected short-circuit after 3rd check, got %d checks", len(report.Checks))
		}
		if len(fake.createCalls) != 3 {
			t.Fatalf("expected only 3 container executions (e2e skipped), got %d", len(fake.createCalls))
		}
		failed := report.Checks[2]
		if failed.Name != "lint" || failed.Passed || failed.ExitCode != 1 {
			t.Fatalf("unexpected failed check result: %+v", failed)
		}
		if !strings.Contains(failed.Output, "lint failed on line 12") || !strings.Contains(failed.Output, "unused variable x") {
			t.Fatalf("failed check output missing stdout/stderr: %q", failed.Output)
		}
	})

	t.Run("does not expose OAuth mount or override HOME when OAuthMountPath configured", func(t *testing.T) {
		oauthCfg := cfg
		oauthCfg.OAuthMountPath = "/host/oauth/claude"
		fake := &fakeDockerAPI{
			exitCodes:    []int64{0, 0},
			stdoutByCall: []string{"test ok", "lint ok"},
		}
		runner := NewRunner(fake, oauthCfg, baseWorkDir).WithProject("my-app")

		report, err := runner.RunVerify(context.Background(), "run-v3", wsDir, config.VerifyConfig{
			Test: "go test ./...",
			Lint: "golangci-lint run",
		})
		if err != nil {
			t.Fatalf("RunVerify failed: %v", err)
		}
		if !report.Passed {
			t.Fatalf("expected Passed=true, got %+v", report)
		}
		if len(fake.createCalls) != 2 {
			t.Fatalf("expected 2 container calls, got %d", len(fake.createCalls))
		}
		for i, call := range fake.createCalls {
			for _, b := range call.HostConfig.Binds {
				if strings.Contains(b, OAuthReadOnlyMount) || strings.Contains(b, "/host/oauth/claude") {
					t.Fatalf("verify call[%d] unexpectedly mounted OAuth dir: %q", i, b)
				}
			}
			if len(call.HostConfig.Tmpfs) != 0 {
				t.Fatalf("verify call[%d] unexpectedly set Tmpfs: %v", i, call.HostConfig.Tmpfs)
			}
			for _, kv := range call.Config.Env {
				if strings.HasPrefix(kv, "HOME=") {
					t.Fatalf("verify call[%d] unexpectedly overrode HOME: %q", i, kv)
				}
			}
			if len(call.Config.Cmd) != 3 || call.Config.Cmd[0] != "sh" || call.Config.Cmd[1] != "-c" || strings.Contains(call.Config.Cmd[2], OAuthReadOnlyMount) {
				t.Fatalf("verify call[%d] unexpectedly wrapped cmd with OAuth copy: %v", i, call.Config.Cmd)
			}
		}
	})
}

func TestGit_RejectsLeadingDashArguments(t *testing.T) {
	bareRepo := setupBareRepo(t)
	baseWorkDir := t.TempDir()
	runner := NewRunner(nil, config.SandboxConfig{}, baseWorkDir)
	ctx := context.Background()

	assertLeadingDashErr := func(t *testing.T, err error, field string) {
		t.Helper()
		if err == nil {
			t.Fatalf("expected leading-dash rejection for %s", field)
		}
		if !strings.Contains(err.Error(), "must not start with '-'") {
			t.Fatalf("expected validation error for %s, got: %v", field, err)
		}
	}

	_, err := runner.PrepareWorkspace(ctx, "run-dash-repo", "--upload-pack=evil", "main", "factory/ok", "")
	assertLeadingDashErr(t, err, "repoHTTPS")

	_, err = runner.PrepareWorkspace(ctx, "run-dash-base", bareRepo, "-main", "factory/ok", "")
	assertLeadingDashErr(t, err, "baseBranch")

	_, err = runner.PrepareWorkspace(ctx, "run-dash-branch", bareRepo, "main", "--orphan", "")
	assertLeadingDashErr(t, err, "branch")

	wsDir, err := runner.PrepareWorkspace(ctx, "run-dash-valid", bareRepo, "main", "factory/valid", "")
	if err != nil {
		t.Fatalf("PrepareWorkspace valid failed: %v", err)
	}
	_, _, _, err = runner.DiffStats(ctx, wsDir, "--output=/tmp/pwn")
	assertLeadingDashErr(t, err, "DiffStats baseBranch")

	err = runner.PushBranch(ctx, wsDir, "--delete", "")
	assertLeadingDashErr(t, err, "PushBranch branch")
}

func TestGit_TransientHTTPAuthHeaderAndEmbeddedCredRejection(t *testing.T) {
	baseWorkDir := t.TempDir()
	runner := NewRunner(nil, config.SandboxConfig{}, baseWorkDir)
	secretPAT := "ghp_transientAuthHeaderToken_42"
	wantHeader := "basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+secretPAT))

	var mu sync.Mutex
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		mu.Unlock()
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	_, err := runner.PrepareWorkspace(context.Background(), "run-http-auth", srv.URL+"/org/repo.git", "main", "factory/http", secretPAT)
	if err == nil {
		t.Fatal("expected clone error against 404 server")
	}
	if strings.Contains(err.Error(), secretPAT) || strings.Contains(err.Error(), wantHeader) {
		t.Fatalf("error leaked secret auth header: %v", err)
	}

	mu.Lock()
	authHeader := gotAuth
	mu.Unlock()
	if authHeader != wantHeader {
		t.Fatalf("expected transient Authorization header %q, got %q", wantHeader, authHeader)
	}

	// Reject URLs with embedded credentials.
	if _, err := runner.PrepareWorkspace(context.Background(), "run-cred", "https://user:secret@github.com/org/repo.git", "main", "factory/cred", ""); err == nil {
		t.Fatal("expected error when repoHTTPS embeds credentials")
	}
}

func TestDocker_DevcontainerImageFallbackAndResourceParsing(t *testing.T) {
	baseWorkDir := t.TempDir()
	wsDir := filepath.Join(baseWorkDir, "run-dc")
	dcDir := filepath.Join(wsDir, ".devcontainer")
	if err := os.MkdirAll(dcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dcJSON := `// devcontainer config
{
  "name": "demo",
  "image": "mcr.microsoft.com/devcontainers/go:1.24"
}
`
	if err := os.WriteFile(filepath.Join(dcDir, "devcontainer.json"), []byte(dcJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	fake := &fakeDockerAPI{exitCodes: []int64{0}}
	runner := NewRunner(fake, config.SandboxConfig{
		DevcontainerDir: ".devcontainer",
		CPULimit:        "1.5",
		MemoryLimit:     "512m",
		IOWeight:        250,
		WorkDir:         "/workspace",
		StepTimeout:     5 * time.Second,
	}, baseWorkDir).WithProject("demo-proj")

	_, err := runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:        "run-dc",
		WorkspaceDir: wsDir,
		Command:      []string{"go", "version"},
		Env:          []string{"gh_token=nope", "factory_foo=nope", "SAFE=1"},
	})
	if err != nil {
		t.Fatalf("RunInSandbox failed: %v", err)
	}

	call := fake.createCalls[0]
	if call.Config.Image != "mcr.microsoft.com/devcontainers/go:1.24" {
		t.Fatalf("expected devcontainer.json image fallback, got %q", call.Config.Image)
	}
	if call.Config.Labels["factory.project"] != "demo-proj" {
		t.Fatalf("expected default runner project label demo-proj, got %q", call.Config.Labels["factory.project"])
	}
	if call.HostConfig.NanoCPUs != 1_500_000_000 {
		t.Fatalf("expected NanoCPUs 1500000000, got %d", call.HostConfig.NanoCPUs)
	}
	if call.HostConfig.Memory != 512*1024*1024 {
		t.Fatalf("expected Memory 512MiB, got %d", call.HostConfig.Memory)
	}
	if call.HostConfig.BlkioWeight != 250 {
		t.Fatalf("expected BlkioWeight 250, got %d", call.HostConfig.BlkioWeight)
	}
	// Without OAuthMountPath, command is passed directly without shell wrapper.
	if len(call.Config.Cmd) != 2 || call.Config.Cmd[0] != "go" || call.Config.Cmd[1] != "version" {
		t.Fatalf("expected direct cmd [go version], got %v", call.Config.Cmd)
	}
	if len(call.Config.Env) != 1 || call.Config.Env[0] != "SAFE=1" {
		t.Fatalf("expected only SAFE=1 in env, got %v", call.Config.Env)
	}
}

func TestDocker_SweepOrphans_RemovesProjectContainersAndHandlesFallback(t *testing.T) {
	t.Run("sweeps explicit project run containers with force and remove volumes", func(t *testing.T) {
		fake := &fakeDockerAPI{
			listContainers: []container.Summary{
				{ID: "orphan-a", Labels: map[string]string{"factory.project": "my-web-app", "factory.run": "run-a"}},
				{ID: "orphan-b", Labels: map[string]string{"factory.project": "my-web-app", "factory.run": "run-b"}},
			},
		}
		r := NewRunner(fake, config.SandboxConfig{}, t.TempDir())

		removed, err := r.SweepOrphans(context.Background(), "my-web-app")
		if err != nil {
			t.Fatalf("SweepOrphans error = %v", err)
		}
		if len(removed) != 2 || removed[0] != "orphan-a" || removed[1] != "orphan-b" {
			t.Fatalf("removed = %v, want [orphan-a orphan-b]", removed)
		}
		if len(fake.listCalls) != 1 {
			t.Fatalf("listCalls = %d, want 1", len(fake.listCalls))
		}
		if !fake.listCalls[0].All {
			t.Fatal("expected ContainerList All=true")
		}
		labels := fake.listCalls[0].Filters.Get("label")
		if len(labels) != 1 || labels[0] != "factory.project=my-web-app" {
			t.Fatalf("label filter = %v, want [factory.project=my-web-app]", labels)
		}
		if len(fake.removeCalls) != 2 {
			t.Fatalf("removeCalls = %d, want 2", len(fake.removeCalls))
		}
		for i, rm := range fake.removeCalls {
			if !rm.Options.Force || !rm.Options.RemoveVolumes {
				t.Fatalf("removeCalls[%d] options = %+v, want Force=true RemoveVolumes=true", i, rm.Options)
			}
		}
	})

	t.Run("removes only containers with non-empty factory.run and leaves infra or non-run containers untouched", func(t *testing.T) {
		fake := &fakeDockerAPI{
			listContainers: []container.Summary{
				{ID: "infra-core", Labels: map[string]string{"factory.project": "my-web-app", "factory.role": "core"}},
				{ID: "infra-dashboard", Labels: map[string]string{"factory.project": "my-web-app", "factory.role": "dashboard"}},
				{ID: "infra-metrics", Labels: map[string]string{"factory.project": "my-web-app", "factory.role": "metrics"}},
				{ID: "other-project-ctr", Labels: map[string]string{"factory.project": "my-web-app"}},
				{ID: "nil-labels-ctr"},
				{ID: "empty-run-label", Labels: map[string]string{"factory.project": "my-web-app", "factory.run": ""}},
				{ID: "whitespace-run-label", Labels: map[string]string{"factory.project": "my-web-app", "factory.run": "   "}},
				{ID: "orphan-run", Labels: map[string]string{"factory.project": "my-web-app", "factory.run": "run-123"}},
			},
		}
		r := NewRunner(fake, config.SandboxConfig{}, t.TempDir())

		removed, err := r.SweepOrphans(context.Background(), "my-web-app")
		if err != nil {
			t.Fatalf("SweepOrphans error = %v", err)
		}
		if len(removed) != 1 || removed[0] != "orphan-run" {
			t.Fatalf("removed = %v, want [orphan-run]", removed)
		}
		if len(fake.removeCalls) != 1 || fake.removeCalls[0].ID != "orphan-run" {
			t.Fatalf("removeCalls = %+v, want only orphan-run", fake.removeCalls)
		}
	})

	t.Run("falls back to runner projectName when project argument is empty", func(t *testing.T) {
		fake := &fakeDockerAPI{
			listContainers: []container.Summary{
				{ID: "orphan-default", Labels: map[string]string{"factory.project": "default-proj", "factory.run": "run-default"}},
			},
		}
		r := NewRunner(fake, config.SandboxConfig{}, t.TempDir()).WithProject("default-proj")

		removed, err := r.SweepOrphans(context.Background(), "")
		if err != nil {
			t.Fatalf("SweepOrphans error = %v", err)
		}
		if len(removed) != 1 || removed[0] != "orphan-default" {
			t.Fatalf("removed = %v, want [orphan-default]", removed)
		}
		labels := fake.listCalls[0].Filters.Get("label")
		if len(labels) != 1 || labels[0] != "factory.project=default-proj" {
			t.Fatalf("label filter = %v, want [factory.project=default-proj]", labels)
		}
	})

	t.Run("rejects empty project when runner has no default project", func(t *testing.T) {
		fake := &fakeDockerAPI{}
		r := NewRunner(fake, config.SandboxConfig{}, t.TempDir())
		if _, err := r.SweepOrphans(context.Background(), ""); err == nil {
			t.Fatal("expected error when both project argument and runner projectName are empty")
		}
	})

	t.Run("continues removing remaining containers on partial error", func(t *testing.T) {
		fake := &fakeDockerAPI{
			listContainers: []container.Summary{
				{ID: "ctr-fail", Labels: map[string]string{"factory.project": "proj", "factory.run": "run-fail"}},
				{ID: "ctr-ok", Labels: map[string]string{"factory.project": "proj", "factory.run": "run-ok"}},
			},
			removeErrByID: map[string]error{
				"ctr-fail": errors.New("permission denied"),
			},
		}
		r := NewRunner(fake, config.SandboxConfig{}, t.TempDir()).WithProject("proj")
		removed, err := r.SweepOrphans(context.Background(), "")
		if err == nil {
			t.Fatal("expected partial removal error")
		}
		if len(removed) != 1 || removed[0] != "ctr-ok" {
			t.Fatalf("removed = %v, want [ctr-ok]", removed)
		}
	})
}

func TestGit_PrepareWorkspaceReuseAndResetWorkingTree(t *testing.T) {
	bareRepo := setupBareRepo(t)
	baseWorkDir := t.TempDir()
	runner := NewRunner(nil, config.SandboxConfig{}, baseWorkDir)
	ctx := context.Background()

	wsDir, err := runner.PrepareWorkspace(ctx, "run-reuse", bareRepo, "main", "factory/issue-201", "")
	if err != nil {
		t.Fatalf("initial PrepareWorkspace error = %v", err)
	}

	// Simulate edits from a completed or partial build.
	readmePath := filepath.Join(wsDir, "README.md")
	untrackedPath := filepath.Join(wsDir, "partial.tmp")
	if err := os.WriteFile(readmePath, []byte("# Demo\ninitial line\nWIP edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(untrackedPath, []byte("untracked partial artifact\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Re-calling PrepareWorkspace on the same branch preserves the existing workspace
	// (critical when resuming mid-loop at verify/review after build completed).
	wsDir2, err := runner.PrepareWorkspace(ctx, "run-reuse", bareRepo, "main", "factory/issue-201", "")
	if err != nil {
		t.Fatalf("resumed PrepareWorkspace error = %v", err)
	}
	if wsDir2 != wsDir {
		t.Fatalf("resumed wsDir = %q, want %q", wsDir2, wsDir)
	}
	gotReadme, err := os.ReadFile(readmePath)
	if err != nil {
		t.Fatalf("read README.md after reuse: %v", err)
	}
	if !strings.Contains(string(gotReadme), "WIP edit") {
		t.Fatalf("PrepareWorkspace unexpectedly wiped existing workspace edits: %q", string(gotReadme))
	}
	if _, err := os.Stat(untrackedPath); err != nil {
		t.Fatalf("expected untracked file to remain until explicit ResetWorkingTree: %v", err)
	}

	// Explicit ResetWorkingTree resets dirty tracked edits and removes untracked files.
	if err := runner.ResetWorkingTree(ctx, wsDir); err != nil {
		t.Fatalf("ResetWorkingTree error = %v", err)
	}
	resetReadme, err := os.ReadFile(readmePath)
	if err != nil {
		t.Fatalf("read README.md after reset: %v", err)
	}
	if strings.Contains(string(resetReadme), "WIP edit") {
		t.Fatalf("ResetWorkingTree did not reset tracked file: %q", string(resetReadme))
	}
	if _, err := os.Stat(untrackedPath); !os.IsNotExist(err) {
		t.Fatalf("ResetWorkingTree did not remove untracked file; stat err=%v", err)
	}

	// Preparing with a different branch cleanly re-clones onto the requested branch.
	wsDir3, err := runner.PrepareWorkspace(ctx, "run-reuse", bareRepo, "main", "factory/issue-202", "")
	if err != nil {
		t.Fatalf("PrepareWorkspace different branch error = %v", err)
	}
	branch := runGitTestCmd(t, wsDir3, "rev-parse", "--abbrev-ref", "HEAD")
	if branch != "factory/issue-202" {
		t.Fatalf("branch = %q, want factory/issue-202", branch)
	}
}
func TestGit_CommitWorkspaceAndTagWorkspace_Signing(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen not available")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir := t.TempDir()
	keyPath := filepath.Join(tmpDir, "factory_ed25519")
	if out, err := exec.Command("ssh-keygen", "-t", "ed25519", "-N", "", "-f", keyPath, "-C", "factory-bot@users.noreply.github.com").CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen failed: %v: %s", err, out)
	}
	pubBytes, err := os.ReadFile(keyPath + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	allowedSigners := filepath.Join(tmpDir, "allowed_signers")
	if err := os.WriteFile(allowedSigners, []byte("factory-bot@users.noreply.github.com "+strings.TrimSpace(string(pubBytes))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	bareRepo := setupBareRepo(t)
	baseWorkDir := filepath.Join(tmpDir, "workspaces")
	ctx := context.Background()

	runner := NewRunner(nil, config.SandboxConfig{}, baseWorkDir).
		WithGitSigning(config.GitSigningConfig{
			Enabled:  true,
			Method:   "ssh",
			KeyPath:  keyPath,
			SignTags: true,
		})

	wsDir, err := runner.PrepareWorkspace(ctx, "run-commit-sign", bareRepo, "main", "factory/issue-900", "")
	if err != nil {
		t.Fatalf("PrepareWorkspace failed: %v", err)
	}

	// Verify PrepareWorkspace ensures fallback git author identity is configured.
	if name := runGitTestCmd(t, wsDir, "config", "--get", "user.name"); name == "" {
		t.Fatalf("expected fallback user.name configured in workspace")
	}
	if email := runGitTestCmd(t, wsDir, "config", "--get", "user.email"); email == "" {
		t.Fatalf("expected fallback user.email configured in workspace")
	}

	// Clean working tree is a no-op for CommitWorkspace.
	headBefore := runGitTestCmd(t, wsDir, "rev-parse", "HEAD")
	if err := runner.CommitWorkspace(ctx, wsDir, "Software Factory", "factory-bot@users.noreply.github.com", "noop"); err != nil {
		t.Fatalf("CommitWorkspace on clean tree error = %v", err)
	}
	if headAfter := runGitTestCmd(t, wsDir, "rev-parse", "HEAD"); headAfter != headBefore {
		t.Fatalf("CommitWorkspace on clean tree unexpectedly created a commit")
	}

	// Uncommitted change is committed and cryptographically signed.
	if err := os.WriteFile(filepath.Join(wsDir, "signed.txt"), []byte("hello signed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runner.CommitWorkspace(ctx, wsDir, "Software Factory", "factory-bot@users.noreply.github.com", "feat: signed host commit"); err != nil {
		t.Fatalf("CommitWorkspace failed: %v", err)
	}
	runGitTestCmd(t, wsDir, "-c", "gpg.ssh.allowedSignersFile="+allowedSigners, "verify-commit", "HEAD")

	// TagWorkspace signs tag when sign_tags=true.
	if err := runner.TagWorkspace(ctx, wsDir, "v1.0.0-signed", "release v1.0.0"); err != nil {
		t.Fatalf("TagWorkspace(sign_tags=true) failed: %v", err)
	}
	runGitTestCmd(t, wsDir, "-c", "gpg.ssh.allowedSignersFile="+allowedSigners, "verify-tag", "v1.0.0-signed")

	// TagWorkspace creates unsigned tag when sign_tags=false.
	runnerNoTagSign := NewRunner(nil, config.SandboxConfig{}, baseWorkDir).
		WithGitSigning(config.GitSigningConfig{
			Enabled:  true,
			Method:   "ssh",
			KeyPath:  keyPath,
			SignTags: false,
		})
	if err := runnerNoTagSign.TagWorkspace(ctx, wsDir, "v1.0.0-unsigned", "unsigned tag"); err != nil {
		t.Fatalf("TagWorkspace(sign_tags=false) failed: %v", err)
	}
	verifyCmd := exec.Command("git", "-C", wsDir, "-c", "gpg.ssh.allowedSignersFile="+allowedSigners, "verify-tag", "v1.0.0-unsigned")
	if err := verifyCmd.Run(); err == nil {
		t.Fatalf("expected verify-tag to fail on unsigned tag when sign_tags=false")
	}

	// Missing key fails loudly on CommitWorkspace and TagWorkspace.
	runnerMissing := NewRunner(nil, config.SandboxConfig{}, baseWorkDir).
		WithGitSigning(config.GitSigningConfig{
			Enabled: true,
			Method:  "ssh",
		}).
		WithLookupEnv(func(string) (string, bool) { return "", false })
	if err := os.WriteFile(filepath.Join(wsDir, "fail.txt"), []byte("should fail\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runnerMissing.CommitWorkspace(ctx, wsDir, "Software Factory", "factory-bot@users.noreply.github.com", "should fail"); err == nil {
		t.Fatalf("expected CommitWorkspace to fail loudly when signing key missing")
	}
	if err := runnerMissing.TagWorkspace(ctx, wsDir, "v1.0.0-fail", "should fail"); err == nil {
		t.Fatalf("expected TagWorkspace to fail loudly when signing key missing")
	}
}
