package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
)

const hostWaitDelay = 2 * time.Second

// safeHostEnvAllowlist lists non-secret host environment variables inherited by
// HostRunner child processes so local toolchains (go, node, cargo, python, git)
// can resolve binaries and caches without leaking host credentials.
var safeHostEnvAllowlist = []string{
	"PATH",
	"LANG",
	"LC_ALL",
	"TERM",
	"TMPDIR",
	"USER",
	"GOPATH",
	"GOMODCACHE",
	"GOCACHE",
	"GOPROXY",
	"GOSUMDB",
	"CARGO_HOME",
	"RUSTUP_HOME",
	"NPM_CONFIG_CACHE",
}

// HostRunner executes agent and verify commands directly on the host inside each
// run's isolated git worktree directory under baseWorkDir.
//
// Isolation trade-off: unlike Runner (the default Docker backend), HostRunner
// does NOT provide container filesystem, process namespace, network, or cgroup
// CPU/memory isolation. Environment hygiene (stripping FACTORY_*, GITHUB_*,
// GH_TOKEN), workspace containment checks, process-group timeout termination,
// and host preemption remain enforced. Use backend: "host" only for trusted
// repositories on small hosts where Docker overhead or image setup is undesired.
type HostRunner struct {
	git         *Runner
	cfg         config.SandboxConfig
	baseWorkDir string
	projectName string
}

// NewHostRunner constructs a host-worktree SandboxRunner using cfg and baseWorkDir.
func NewHostRunner(cfg config.SandboxConfig, baseWorkDir string) *HostRunner {
	return &HostRunner{
		git:         NewRunner(nil, cfg, baseWorkDir),
		cfg:         cfg,
		baseWorkDir: strings.TrimSpace(baseWorkDir),
	}
}

// WithProject sets the default project name for the runner.
func (h *HostRunner) WithProject(projectName string) *HostRunner {
	h.projectName = strings.TrimSpace(projectName)
	h.git.WithProject(h.projectName)
	return h
}

// SetConfig updates the sandbox configuration used by subsequent host executions.
func (h *HostRunner) SetConfig(cfg config.SandboxConfig) {
	h.cfg = cfg
	h.git.SetConfig(cfg)
}

// PrepareWorkspace clones repoHTTPS on baseBranch into an isolated run directory
// under baseWorkDir and checks out branch.
func (h *HostRunner) PrepareWorkspace(ctx context.Context, runID, repoHTTPS, baseBranch, branch, token string) (string, error) {
	return h.git.PrepareWorkspace(ctx, runID, repoHTTPS, baseBranch, branch, token)
}

// ResetWorkingTree discards uncommitted tracked and untracked changes in workspaceDir.
func (h *HostRunner) ResetWorkingTree(ctx context.Context, workspaceDir string) error {
	return h.git.ResetWorkingTree(ctx, workspaceDir)
}

// DiffStats computes changed files, line counts, and unified diff relative to baseBranch.
func (h *HostRunner) DiffStats(ctx context.Context, workspaceDir, baseBranch string) (files []string, lines int, patch string, err error) {
	return h.git.DiffStats(ctx, workspaceDir, baseBranch)
}

// PushBranch pushes branch from workspaceDir to origin using transient credentials.
func (h *HostRunner) PushBranch(ctx context.Context, workspaceDir, branch, token string) error {
	return h.git.PushBranch(ctx, workspaceDir, branch, token)
}

// CommitWorkspace stages all uncommitted changes in workspaceDir and creates a
// commit with message. When the working tree has no uncommitted changes, it is
// a no-op and returns nil.
func (h *HostRunner) CommitWorkspace(ctx context.Context, workspaceDir, authorName, authorEmail, message string) error {
	return h.git.CommitWorkspace(ctx, workspaceDir, authorName, authorEmail, message)
}

// TagWorkspace creates an annotated git tag in workspaceDir.
func (h *HostRunner) TagWorkspace(ctx context.Context, workspaceDir, tagName, message string) error {
	return h.git.TagWorkspace(ctx, workspaceDir, tagName, message)
}

// CleanupContainers is a no-op for HostRunner because no Docker containers are created.
// Preserving the workspace directory allows checkpointed preemption to resume cleanly.
func (h *HostRunner) CleanupContainers(_ context.Context, runID string) error {
	return validateRunID(runID)
}

// CleanupRun deletes the run's isolated workspace directory under baseWorkDir.
func (h *HostRunner) CleanupRun(ctx context.Context, runID string) error {
	return h.git.CleanupRun(ctx, runID)
}

// SweepOrphans is a no-op for HostRunner because no Docker containers are created.
func (h *HostRunner) SweepOrphans(_ context.Context, _ string) ([]string, error) {
	return nil, nil
}

// RunVerify executes deterministic verification checks in order inside the host worktree.
func (h *HostRunner) RunVerify(ctx context.Context, runID, workspaceDir string, verify config.VerifyConfig) (VerifyReport, error) {
	return runVerifyWithExecutor(ctx, runID, h.projectName, workspaceDir, verify, h.RunInSandbox)
}

// RunInSandbox executes req.Command directly on the host inside the validated
// workspace directory, enforcing workspace containment, secret-free environment
// hygiene, step_timeout, and full process-group teardown on cancellation/timeout.
func (h *HostRunner) RunInSandbox(ctx context.Context, req ExecRequest) (res ExecResult, err error) {
	if err := validateRunID(req.RunID); err != nil {
		return res, fmt.Errorf("ExecRequest.RunID: %w", err)
	}
	if strings.TrimSpace(req.WorkspaceDir) == "" {
		return res, errors.New("ExecRequest.WorkspaceDir is required")
	}
	if len(req.Command) == 0 {
		return res, errors.New("ExecRequest.Command is required")
	}

	workDir, err := h.resolveContainedWorkDir(req.WorkspaceDir, req.WorkDir)
	if err != nil {
		return res, err
	}

	llmProxyURL := strings.TrimSpace(req.LLMProxyURL)
	llmProxyToken := strings.TrimSpace(req.LLMProxyToken)
	proxyEnabled := llmProxyURL != "" && llmProxyToken != ""

	oauthPath := strings.TrimSpace(h.cfg.OAuthMountPath)
	if oauthPath != "" && !dirExists(oauthPath) && dirExists(OAuthReadOnlyMount) {
		oauthPath = OAuthReadOnlyMount
	}
	oauthEnabled := oauthPath != "" && !req.DisableOAuth && !proxyEnabled

	baseEnv := collectSafeHostEnv()
	// Merge base host env with request env, stripping all forbidden secret keys.
	combinedReqEnv := make([]string, 0, len(baseEnv)+len(req.Env))
	combinedReqEnv = append(combinedReqEnv, baseEnv...)
	combinedReqEnv = append(combinedReqEnv, req.Env...)

	env := sanitizeEnv(combinedReqEnv, req.ExtraEnv, false, proxyEnabled)

	// Always isolate HOME and XDG_* into a fresh per-step ephemeral directory so
	// host credentials/configs are never read or mutated by verify or agent steps.
	tmpHome, tmpErr := os.MkdirTemp("", "factory-host-home-*")
	if tmpErr != nil {
		return res, fmt.Errorf("create ephemeral host home: %w", tmpErr)
	}
	defer func() { _ = os.RemoveAll(tmpHome) }()

	xdgConfig := filepath.Join(tmpHome, ".config")
	xdgCache := filepath.Join(tmpHome, ".cache")
	for _, dir := range []string{xdgConfig, xdgCache} {
		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			return res, fmt.Errorf("create ephemeral xdg dir %s: %w", dir, mkErr)
		}
	}
	env = setOrReplaceEnv(env, "HOME", tmpHome)
	env = setOrReplaceEnv(env, "XDG_CONFIG_HOME", xdgConfig)
	env = setOrReplaceEnv(env, "XDG_CACHE_HOME", xdgCache)

	if oauthEnabled {
		if popErr := populateEphemeralHostOAuthHome(tmpHome, oauthPath); popErr != nil {
			return res, fmt.Errorf("prepare ephemeral host oauth home: %w", popErr)
		}
		env = setOrReplaceEnv(env, "CODEX_HOME", filepath.Join(tmpHome, ".codex"))
		env = setOrReplaceEnv(env, "CLAUDE_CONFIG_DIR", filepath.Join(tmpHome, ".claude"))
	}

	if sock := strings.TrimSpace(req.ToolBridgeSocket); sock != "" {
		env = setOrReplaceEnv(env, "FACTORY_TOOL_SOCKET", sock)
	}
	if mcpCfg := strings.TrimSpace(req.MCPConfigPath); mcpCfg != "" {
		env = setOrReplaceEnv(env, "FACTORY_MCP_CONFIG", mcpCfg)
	}
	if proxyEnabled {
		trimmed := strings.TrimRight(llmProxyURL, "/")
		env = append(env,
			"FACTORY_LLM_TOKEN="+llmProxyToken,
			"FACTORY_LLM_PROXY_URL="+trimmed,
			"ANTHROPIC_BASE_URL="+trimmed+"/v1/anthropic",
			"ANTHROPIC_API_KEY="+llmProxyToken,
			"OPENAI_BASE_URL="+trimmed+"/v1/openai",
			"OPENAI_API_KEY="+llmProxyToken,
			"OPENROUTER_BASE_URL="+trimmed+"/v1/openrouter",
			"OPENROUTER_API_KEY="+llmProxyToken,
			"DEEPSEEK_BASE_URL="+trimmed+"/v1/deepseek",
			"DEEPSEEK_API_KEY="+llmProxyToken,
		)
	}

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = h.cfg.StepTimeout
	}
	stepCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		stepCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	start := time.Now()
	defer func() {
		res.Duration = time.Since(start)
	}()

	cmd := exec.CommandContext(stepCtx, req.Command[0], req.Command[1:]...)
	cmd.Dir = workDir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = hostWaitDelay
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		// Kill the entire process group so background test/build children do not linger.
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	if req.OnOutput != nil {
		cmd.Stdout = io.MultiWriter(&stdoutBuf, streamCallbackWriter{stream: "stdout", fn: req.OnOutput})
		cmd.Stderr = io.MultiWriter(&stderrBuf, streamCallbackWriter{stream: "stderr", fn: req.OnOutput})
	} else {
		cmd.Stdout = &stdoutBuf
		cmd.Stderr = &stderrBuf
	}

	runErr := cmd.Run()
	res.Stdout = stdoutBuf.String()
	res.Stderr = stderrBuf.String()

	if stepCtx.Err() != nil {
		if errors.Is(stepCtx.Err(), context.DeadlineExceeded) {
			res.TimedOut = true
		}
		return res, fmt.Errorf("host sandbox command stopped: %w", stepCtx.Err())
	}

	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		return res, fmt.Errorf("host sandbox exec: %w", runErr)
	}

	res.ExitCode = 0
	return res, nil
}

func (h *HostRunner) resolveContainedWorkDir(workspaceDir, reqWorkDir string) (string, error) {
	wsAbs, err := filepath.Abs(strings.TrimSpace(workspaceDir))
	if err != nil {
		return "", fmt.Errorf("resolve workspace dir: %w", err)
	}
	wsReal, err := filepath.EvalSymlinks(wsAbs)
	if err != nil {
		return "", fmt.Errorf("workspace dir %q not accessible: %w", workspaceDir, err)
	}
	info, err := os.Stat(wsReal)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("workspace dir %q is not a directory", workspaceDir)
	}

	if h.baseWorkDir != "" {
		baseAbs, bErr := filepath.Abs(h.baseWorkDir)
		if bErr != nil {
			return "", fmt.Errorf("resolve baseWorkDir: %w", bErr)
		}
		baseReal, bErr := filepath.EvalSymlinks(baseAbs)
		if bErr != nil {
			return "", fmt.Errorf("baseWorkDir %q not accessible: %w", h.baseWorkDir, bErr)
		}
		rel, rErr := filepath.Rel(baseReal, wsReal)
		if rErr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("workspace dir %q escapes baseWorkDir %q", workspaceDir, h.baseWorkDir)
		}
	}

	trimmedReqDir := strings.TrimSpace(reqWorkDir)
	cfgWorkDir := strings.TrimSpace(h.cfg.WorkDir)
	if trimmedReqDir == "" || trimmedReqDir == "/workspace" || (cfgWorkDir != "" && trimmedReqDir == cfgWorkDir) {
		return wsReal, nil
	}

	candidate := trimmedReqDir
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(wsReal, candidate)
	}
	candAbs, err := filepath.Abs(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve workdir %q: %w", reqWorkDir, err)
	}
	candReal, err := filepath.EvalSymlinks(candAbs)
	if err != nil {
		return "", fmt.Errorf("workdir %q not accessible: %w", reqWorkDir, err)
	}
	rel, err := filepath.Rel(wsReal, candReal)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("workdir %q escapes workspace %q", reqWorkDir, workspaceDir)
	}
	return candReal, nil
}

func collectSafeHostEnv() []string {
	out := make([]string, 0, len(safeHostEnvAllowlist))
	for _, key := range safeHostEnvAllowlist {
		if val, ok := os.LookupEnv(key); ok {
			out = append(out, key+"="+val)
		}
	}
	return out
}

func setOrReplaceEnv(env []string, key, value string) []string {
	prefix := key + "="
	for i, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

func populateEphemeralHostOAuthHome(tmpHome, oauthPath string) error {
	for _, sub := range []string{".codex", ".claude", ".cursor", filepath.Join(".gemini", "antigravity-cli")} {
		if err := os.MkdirAll(filepath.Join(tmpHome, sub), 0o700); err != nil {
			return err
		}
	}

	copyIfDir := func(srcSub, dstSub string) {
		srcDir := filepath.Join(oauthPath, srcSub)
		entries, err := os.ReadDir(srcDir)
		if err != nil {
			return
		}
		dstDir := filepath.Join(tmpHome, dstSub)
		for _, entry := range entries {
			if entry.IsDir() || shouldSkipOAuthFile(entry.Name()) {
				continue
			}
			_ = copySmallFile(filepath.Join(srcDir, entry.Name()), filepath.Join(dstDir, entry.Name()))
		}
	}

	copyIfDir(".codex", ".codex")
	copyIfDir(".claude", ".claude")
	copyIfDir(".cursor", ".cursor")
	copyIfDir(filepath.Join(".gemini", "antigravity-cli"), filepath.Join(".gemini", "antigravity-cli"))
	copyIfDir("antigravity-cli", filepath.Join(".gemini", "antigravity-cli"))
	copyIfDir(filepath.Join(".config", "cursor"), ".cursor")

	// Also route known root-level credential files matching Docker's wrapCommandWithOAuthCopy.
	rootEntries, err := os.ReadDir(oauthPath)
	if err == nil {
		hasCodexConfig := fileExists(filepath.Join(oauthPath, "config.toml"))
		hasCursorMarker := fileExists(filepath.Join(oauthPath, "cli-config.json")) ||
			fileExists(filepath.Join(oauthPath, "argv.json")) ||
			dirExists(filepath.Join(oauthPath, ".config", "cursor"))

		for _, entry := range rootEntries {
			if entry.IsDir() || shouldSkipOAuthFile(entry.Name()) {
				continue
			}
			name := entry.Name()
			src := filepath.Join(oauthPath, name)
			switch name {
			case "antigravity-oauth-token", "jetski_state.pbtxt":
				_ = copySmallFile(src, filepath.Join(tmpHome, ".gemini", "antigravity-cli", name))
			case ".credentials.json", ".claude.json", "settings.json":
				_ = copySmallFile(src, filepath.Join(tmpHome, ".claude", name))
			case "config.toml":
				_ = copySmallFile(src, filepath.Join(tmpHome, ".codex", name))
			case "cli-config.json", "argv.json", "ide_state.json":
				_ = copySmallFile(src, filepath.Join(tmpHome, ".cursor", name))
			case "auth.json":
				switch {
				case hasCodexConfig:
					_ = copySmallFile(src, filepath.Join(tmpHome, ".codex", name))
				case hasCursorMarker:
					_ = copySmallFile(src, filepath.Join(tmpHome, ".cursor", name))
				default:
					_ = copySmallFile(src, filepath.Join(tmpHome, ".codex", name))
					_ = copySmallFile(src, filepath.Join(tmpHome, ".cursor", name))
				}
			}
		}
	}

	return nil
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func shouldSkipOAuthFile(name string) bool {
	for _, suffix := range []string{".sqlite", ".db", ".jsonl", ".log", ".lock", ".pb"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return strings.Contains(name, ".sqlite-") || strings.Contains(name, ".db-") || strings.Contains(name, ".bak")
}

func copySmallFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
