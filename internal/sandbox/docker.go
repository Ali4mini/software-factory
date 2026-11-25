package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/gitsign"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

const (
	// OAuthReadOnlyMount is the read-only container mount point for host OAuth credentials.
	OAuthReadOnlyMount = "/run/factory-oauth-ro"
	// OAuthWritableDir is the ephemeral per-container writable copy of OAuth credentials.
	OAuthWritableDir = "/run/factory-oauth"
	// OAuthHomeDir is the ephemeral HOME directory used when OAuth credentials are mounted.
	// Placed under /run rather than /tmp because tools such as Codex CLI refuse helper
	// binaries under /tmp.
	OAuthHomeDir = "/run/factory-home"

	// ContainerToolBinaryPath is the read-only mount path for factory-tool inside devcontainers.
	ContainerToolBinaryPath = "/usr/local/bin/factory-tool"
	// ContainerToolSocketPath is the Unix socket mount path for the host mcpbridge inside devcontainers.
	ContainerToolSocketPath = "/run/factory/tool.sock"
	// ContainerMCPConfigPath is the read-only mount path for the per-run MCP config inside devcontainers.
	ContainerMCPConfigPath = "/run/factory/mcp.json"
	// ContainerSessionDir is the persistent per-run session mount path inside devcontainers.
	ContainerSessionDir = "/run/factory-sessions"

	// SigningReadOnlyMount is the read-only container mount point for staged git signing keys.
	SigningReadOnlyMount = "/run/factory-signing-ro"
	// SigningWritableDir is the ephemeral container tmpfs directory holding 0600 signing key copies.
	SigningWritableDir = "/run/factory-signing"
	// SigningWorkSubdir is the user-owned 0700 subdir inside SigningWritableDir created at container start.
	SigningWorkSubdir = "/run/factory-signing/work"
	// ContainerSSHSigningKeyPath is the ephemeral tmpfs path for the SSH signing key inside devcontainers.
	ContainerSSHSigningKeyPath = "/run/factory-signing/work/signing_key"
	// ContainerGNUPGHomeDir is the ephemeral tmpfs path for the GPG keyring inside devcontainers.
	ContainerGNUPGHomeDir = "/run/factory-signing/work/gnupg"

	containerRemoveTimeout = 15 * time.Second
	containerLogsTimeout   = 5 * time.Second
)

// DockerAPI defines the minimal Docker Engine container lifecycle surface used by Runner.
type DockerAPI interface {
	ContainerCreate(ctx context.Context, cfg *container.Config, hostCfg *container.HostConfig, networkingCfg *network.NetworkingConfig, platform *ocispec.Platform, containerName string) (container.CreateResponse, error)
	ContainerStart(ctx context.Context, containerID string, options container.StartOptions) error
	ContainerWait(ctx context.Context, containerID string, condition container.WaitCondition) (<-chan container.WaitResponse, <-chan error)
	ContainerLogs(ctx context.Context, containerID string, options container.LogsOptions) (io.ReadCloser, error)
	ContainerRemove(ctx context.Context, containerID string, options container.RemoveOptions) error
	ContainerList(ctx context.Context, options container.ListOptions) ([]container.Summary, error)
}

// NewDockerClient creates a real Docker Engine client configured from the environment
// (defaulting to /var/run/docker.sock) with API version negotiation enabled.
func NewDockerClient() (DockerAPI, error) {
	cli, err := client.NewClientWithOpts(
		client.FromEnv,
		client.WithAPIVersionNegotiation(),
	)
	if err != nil {
		return nil, fmt.Errorf("create docker client: %w", err)
	}
	return cli, nil
}

// RunnerConfig configures a sandbox Runner including optional DooD state directory mapping.
type RunnerConfig struct {
	Docker            DockerAPI
	Sandbox           config.SandboxConfig
	GitSigning        config.GitSigningConfig
	LookupEnv         func(string) (string, bool)
	BaseWorkDir       string
	ProjectName       string
	ContainerStateDir string
	HostStateDir      string
}

// Runner coordinates host-side git operations and sibling Docker devcontainer execution.
type Runner struct {
	docker            DockerAPI
	cfgMu             sync.RWMutex
	cfg               config.SandboxConfig
	gitSigning        config.GitSigningConfig
	lookupEnv         func(string) (string, bool)
	baseWorkDir       string
	projectName       string
	ContainerStateDir string
	HostStateDir      string
}

// SetConfig updates the sandbox configuration applied to newly launched containers.
func (r *Runner) SetConfig(cfg config.SandboxConfig) {
	r.cfgMu.Lock()
	r.cfg = cfg
	r.cfgMu.Unlock()
}

func (r *Runner) sandboxConfig() config.SandboxConfig {
	r.cfgMu.RLock()
	cfg := r.cfg
	r.cfgMu.RUnlock()
	return cfg
}

// NewRunner constructs a sandbox Runner using docker, cfg, and baseWorkDir.
func NewRunner(docker DockerAPI, cfg config.SandboxConfig, baseWorkDir string) *Runner {
	return &Runner{
		docker:      docker,
		cfg:         cfg,
		baseWorkDir: baseWorkDir,
	}
}

// NewRunnerWithConfig constructs a sandbox Runner from cfg.
func NewRunnerWithConfig(cfg RunnerConfig) *Runner {
	return &Runner{
		docker:            cfg.Docker,
		cfg:               cfg.Sandbox,
		gitSigning:        cfg.GitSigning,
		lookupEnv:         cfg.LookupEnv,
		baseWorkDir:       cfg.BaseWorkDir,
		projectName:       strings.TrimSpace(cfg.ProjectName),
		ContainerStateDir: strings.TrimSpace(cfg.ContainerStateDir),
		HostStateDir:      strings.TrimSpace(cfg.HostStateDir),
	}
}

// WithProject sets the default project name applied to container `factory.project` labels.
func (r *Runner) WithProject(projectName string) *Runner {
	r.projectName = strings.TrimSpace(projectName)
	return r
}

// WithStateDirs configures Docker-outside-of-Docker path translation from containerDir
// inside factory core to hostDir on the Docker host.
func (r *Runner) WithStateDirs(containerDir, hostDir string) *Runner {
	r.ContainerStateDir = strings.TrimSpace(containerDir)
	r.HostStateDir = strings.TrimSpace(hostDir)
	return r
}

// WithGitSigning configures commit/tag signing for host git operations and sandboxed coder runs.
func (r *Runner) WithGitSigning(cfg config.GitSigningConfig) *Runner {
	r.gitSigning = cfg
	return r
}

// WithLookupEnv overrides environment lookup (used in tests for git signing key resolution).
func (r *Runner) WithLookupEnv(fn func(string) (string, bool)) *Runner {
	r.lookupEnv = fn
	return r
}

func (r *Runner) translateBindSource(path string) string {
	trimmed := strings.TrimSpace(path)
	cDir := strings.TrimSpace(r.ContainerStateDir)
	hDir := strings.TrimSpace(r.HostStateDir)
	if trimmed == "" || cDir == "" || hDir == "" {
		return trimmed
	}
	cleanContainer := filepath.Clean(cDir)
	cleanHost := filepath.Clean(hDir)
	cleanTarget := filepath.Clean(trimmed)
	rel, err := filepath.Rel(cleanContainer, cleanTarget)
	if err != nil {
		return trimmed
	}
	if rel == "." {
		return cleanHost
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return trimmed
	}
	return filepath.Join(cleanHost, rel)
}

// ExecRequest describes a single command execution inside a sibling devcontainer.
type ExecRequest struct {
	RunID            string
	Project          string
	WorkspaceDir     string
	Image            string
	Command          []string
	WorkDir          string
	Env              []string
	ExtraEnv         []string
	ExtraBinds       []string
	Timeout          time.Duration
	Labels           map[string]string
	DisableOAuth     bool
	DisableSigning   bool
	ToolBridgeSocket string
	ToolBinaryPath   string
	MCPConfigPath    string
	LLMProxyURL      string
	LLMProxyToken    string
	SessionDir       string
	OnOutput         func(stream string, chunk []byte)
}

// ExecResult captures the outcome and streams of a sandboxed container step.
type ExecResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
	Duration time.Duration
	TimedOut bool
}

// RunInSandbox creates, starts, waits on, collects logs from, and unconditionally
// removes an ephemeral sibling devcontainer enforcing resource caps, labels,
// secret-free environment variables, optional RO->tmpfs OAuth copying, and step_timeout.
func (r *Runner) RunInSandbox(ctx context.Context, req ExecRequest) (res ExecResult, err error) {
	if r.docker == nil {
		return res, errors.New("docker client is nil")
	}
	if strings.TrimSpace(req.RunID) == "" {
		return res, errors.New("ExecRequest.RunID is required")
	}
	if strings.TrimSpace(req.WorkspaceDir) == "" {
		return res, errors.New("ExecRequest.WorkspaceDir is required")
	}
	if len(req.Command) == 0 {
		return res, errors.New("ExecRequest.Command is required")
	}

	sbCfg := r.sandboxConfig()

	image, err := r.resolveImage(req, sbCfg)
	if err != nil {
		return res, err
	}

	nanoCPUs, err := parseNanoCPUs(sbCfg.CPULimit)
	if err != nil {
		return res, fmt.Errorf("parse sandbox.cpu_limit: %w", err)
	}
	memoryBytes, err := parseMemoryBytes(sbCfg.MemoryLimit)
	if err != nil {
		return res, fmt.Errorf("parse sandbox.memory_limit: %w", err)
	}
	blkioWeight, err := parseIOWeight(sbCfg.IOWeight)
	if err != nil {
		return res, fmt.Errorf("parse sandbox.io_weight: %w", err)
	}

	workDir := strings.TrimSpace(req.WorkDir)
	if workDir == "" {
		workDir = strings.TrimSpace(sbCfg.WorkDir)
	}
	if workDir == "" {
		workDir = "/workspace"
	}

	llmProxyURL := strings.TrimSpace(req.LLMProxyURL)
	llmProxyToken := strings.TrimSpace(req.LLMProxyToken)
	proxyEnabled := llmProxyURL != "" && llmProxyToken != ""

	oauthPath := strings.TrimSpace(sbCfg.OAuthMountPath)
	oauthEnabled := oauthPath != "" && !req.DisableOAuth && !proxyEnabled

	var (
		signSess          *gitsign.Session
		signingNeedsTmpfs bool
		signingCopyMode   string // "ssh" or "gpg"
		signingEnv        []string
	)
	if r.gitSigning.Enabled && !req.DisableSigning {
		stageBase := ""
		if strings.TrimSpace(r.ContainerStateDir) != "" {
			stageBase = filepath.Join(r.ContainerStateDir, "signing")
		}
		// SandboxMount keeps the host key 0600 in a 0700 directory owned by the
		// sandbox uid. It is never staged world-readable.
		signSess, err = gitsign.Prepare(r.gitSigning, gitsign.PrepareOptions{
			LookupEnv:    r.lookupEnv,
			TempDir:      stageBase,
			SandboxMount: true,
		})
		if err != nil {
			return res, fmt.Errorf("prepare git signing for sandbox: %w", err)
		}
		defer func() { _ = signSess.Close() }()
	}

	toolBinaryPath := strings.TrimSpace(req.ToolBinaryPath)
	toolBridgeSocket := strings.TrimSpace(req.ToolBridgeSocket)
	mcpConfigPath := strings.TrimSpace(req.MCPConfigPath)

	sessionDir := strings.TrimSpace(req.SessionDir)
	sessionEnabled := sessionDir != ""
	if sessionEnabled {
		if mkErr := os.MkdirAll(sessionDir, 0o755); mkErr != nil {
			return res, fmt.Errorf("create session dir %s: %w", sessionDir, mkErr)
		}
	}

	alignRootlessWorkspaceOwnership(req.WorkspaceDir, sessionDir)

	binds := []string{fmt.Sprintf("%s:%s", r.translateBindSource(req.WorkspaceDir), workDir)}
	if oauthEnabled {
		binds = append(binds, fmt.Sprintf("%s:%s:ro", oauthPath, OAuthReadOnlyMount))
	}
	if sessionEnabled {
		binds = append(binds, fmt.Sprintf("%s:%s", r.translateBindSource(sessionDir), ContainerSessionDir))
	}
	if signSess != nil {
		switch signSess.Method {
		case "ssh":
			if signSess.KeyFilePath != "" {
				binds = append(binds, fmt.Sprintf("%s:%s/signing_key:ro", r.translateBindSource(signSess.KeyFilePath), SigningReadOnlyMount))
				signingNeedsTmpfs = true
				signingCopyMode = "ssh"
				signingEnv = append(signingEnv, signSess.GitConfigEnv(ContainerSSHSigningKeyPath)...)
			}
		case "gpg":
			if signSess.GNUPGHome != "" {
				binds = append(binds, fmt.Sprintf("%s:%s/gnupg:ro", r.translateBindSource(signSess.GNUPGHome), SigningReadOnlyMount))
				signingNeedsTmpfs = true
				signingCopyMode = "gpg"
				signingEnv = append(signingEnv, "GNUPGHOME="+ContainerGNUPGHomeDir)
			}
			signingEnv = append(signingEnv, signSess.GitConfigEnv("")...)
		}
	}
	if toolBinaryPath != "" {
		binds = append(binds, fmt.Sprintf("%s:%s:ro", r.translateBindSource(toolBinaryPath), ContainerToolBinaryPath))
	}
	if toolBridgeSocket != "" {
		binds = append(binds, fmt.Sprintf("%s:%s", r.translateBindSource(toolBridgeSocket), ContainerToolSocketPath))
	}
	if mcpConfigPath != "" {
		binds = append(binds, fmt.Sprintf("%s:%s:ro", r.translateBindSource(mcpConfigPath), ContainerMCPConfigPath))
	}
	for _, b := range req.ExtraBinds {
		if trimmed := strings.TrimSpace(b); trimmed != "" {
			binds = append(binds, trimmed)
		}
	}

	cmd := append([]string(nil), req.Command...)
	if signingCopyMode != "" {
		cmd = wrapCommandWithSigningCopy(cmd, signingCopyMode)
	}
	if oauthEnabled {
		cmd = wrapCommandWithOAuthCopy(cmd, sessionEnabled)
	}

	env := sanitizeEnv(req.Env, req.ExtraEnv, oauthEnabled, proxyEnabled)
	if len(signingEnv) > 0 {
		env = append(env, signingEnv...)
	}
	if toolBridgeSocket != "" {
		env = append(env, "FACTORY_TOOL_SOCKET="+ContainerToolSocketPath)
	}
	if mcpConfigPath != "" {
		env = append(env, "FACTORY_MCP_CONFIG="+ContainerMCPConfigPath)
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

	project := strings.TrimSpace(req.Project)
	if project == "" {
		project = r.projectName
	}

	labels := make(map[string]string, len(req.Labels)+2)
	for k, v := range req.Labels {
		labels[k] = v
	}
	labels["factory.project"] = project
	labels["factory.run"] = req.RunID

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = sbCfg.StepTimeout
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

	ctrCfg := &container.Config{
		Image:      image,
		Cmd:        cmd,
		WorkingDir: workDir,
		Env:        env,
		Labels:     labels,
		Tty:        false,
	}
	hostCfg := &container.HostConfig{
		Binds: binds,
		Resources: container.Resources{
			NanoCPUs:    nanoCPUs,
			Memory:      memoryBytes,
			BlkioWeight: blkioWeight,
		},
	}
	if oauthEnabled || signingNeedsTmpfs {
		hostCfg.Tmpfs = make(map[string]string, 3)
		if oauthEnabled {
			hostCfg.Tmpfs[OAuthWritableDir] = "rw,noexec,nosuid,nodev,size=64m"
			hostCfg.Tmpfs[OAuthHomeDir] = "rw,nosuid,nodev,size=128m"
		}
		if signingNeedsTmpfs {
			hostCfg.Tmpfs[SigningWritableDir] = "rw,noexec,nosuid,nodev,mode=1777,size=16m"
		}
	}

	created, err := r.docker.ContainerCreate(stepCtx, ctrCfg, hostCfg, nil, nil, "")
	if err != nil {
		return res, fmt.Errorf("create sandbox container: %w", err)
	}

	defer func() {
		rmCtx, rmCancel := context.WithTimeout(context.Background(), containerRemoveTimeout)
		defer rmCancel()
		if rmErr := r.docker.ContainerRemove(rmCtx, created.ID, container.RemoveOptions{
			Force:         true,
			RemoveVolumes: true,
		}); rmErr != nil && err == nil {
			err = fmt.Errorf("remove sandbox container %s: %w", created.ID, rmErr)
		}
	}()

	if err := r.docker.ContainerStart(stepCtx, created.ID, container.StartOptions{}); err != nil {
		return res, fmt.Errorf("start sandbox container %s: %w", created.ID, err)
	}

	var (
		stdoutBuf       bytes.Buffer
		stderrBuf       bytes.Buffer
		streamActive    bool
		streamDone      chan error
		streamLogReader io.ReadCloser
	)
	if req.OnOutput != nil {
		logReader, logErr := r.docker.ContainerLogs(stepCtx, created.ID, container.LogsOptions{
			ShowStdout: true,
			ShowStderr: true,
			Follow:     true,
		})
		if logErr == nil && logReader != nil {
			streamActive = true
			streamLogReader = logReader
			streamDone = make(chan error, 1)
			go func() {
				outW := io.MultiWriter(&stdoutBuf, streamCallbackWriter{stream: "stdout", fn: req.OnOutput})
				errW := io.MultiWriter(&stderrBuf, streamCallbackWriter{stream: "stderr", fn: req.OnOutput})
				_, copyErr := stdcopy.StdCopy(outW, errW, logReader)
				_ = logReader.Close()
				streamDone <- copyErr
			}()
		}
	}

	statusCh, errCh := r.docker.ContainerWait(stepCtx, created.ID, container.WaitConditionNotRunning)
	var waitErr error
	for statusCh != nil {
		select {
		case errVal, ok := <-errCh:
			if !ok {
				errCh = nil
				continue
			}
			if errVal != nil {
				if errors.Is(stepCtx.Err(), context.DeadlineExceeded) || errors.Is(errVal, context.DeadlineExceeded) {
					res.TimedOut = true
				}
				waitErr = fmt.Errorf("wait for sandbox container %s: %w", created.ID, errVal)
				statusCh = nil
			}
		case <-stepCtx.Done():
			if errors.Is(stepCtx.Err(), context.DeadlineExceeded) {
				res.TimedOut = true
			}
			waitErr = fmt.Errorf("sandbox container %s stopped: %w", created.ID, stepCtx.Err())
			statusCh = nil
		case status, ok := <-statusCh:
			if !ok {
				waitErr = fmt.Errorf("sandbox container %s wait channel closed without status", created.ID)
			} else if status.Error != nil && status.Error.Message != "" {
				waitErr = fmt.Errorf("sandbox container %s wait error: %s", created.ID, status.Error.Message)
			} else {
				res.ExitCode = int(status.StatusCode)
			}
			statusCh = nil
		}
	}

	if streamActive {
		var copyErr error
		select {
		case copyErr = <-streamDone:
		case <-time.After(containerLogsTimeout):
			_ = streamLogReader.Close()
			copyErr = <-streamDone
		}
		res.Stdout = stdoutBuf.String()
		res.Stderr = stderrBuf.String()
		if copyErr != nil && waitErr == nil {
			return res, fmt.Errorf("demultiplex logs for sandbox container %s: %w", created.ID, copyErr)
		}
	} else {
		// Always attempt bounded log collection (including on timeout) before deferred removal.
		logCtx, logCancel := context.WithTimeout(context.Background(), containerLogsTimeout)
		defer logCancel()
		logReader, logErr := r.docker.ContainerLogs(logCtx, created.ID, container.LogsOptions{
			ShowStdout: true,
			ShowStderr: true,
		})
		if logErr == nil {
			_, copyErr := stdcopy.StdCopy(&stdoutBuf, &stderrBuf, logReader)
			_ = logReader.Close()
			if copyErr == nil {
				res.Stdout = stdoutBuf.String()
				res.Stderr = stderrBuf.String()
				if req.OnOutput != nil {
					if stdoutBuf.Len() > 0 {
						req.OnOutput("stdout", stdoutBuf.Bytes())
					}
					if stderrBuf.Len() > 0 {
						req.OnOutput("stderr", stderrBuf.Bytes())
					}
				}
			} else if waitErr == nil {
				return res, fmt.Errorf("demultiplex logs for sandbox container %s: %w", created.ID, copyErr)
			}
		} else if waitErr == nil {
			return res, fmt.Errorf("read logs for sandbox container %s: %w", created.ID, logErr)
		}
	}

	if waitErr != nil {
		return res, waitErr
	}

	return res, nil
}

// CleanupContainers forcefully removes any containers labeled with `factory.run=<runID>`
// while leaving the run's workspace directory intact (used when checkpoint-preempting
// a run that will resume later).
func (r *Runner) CleanupContainers(ctx context.Context, runID string) error {
	if err := validateRunID(runID); err != nil {
		return err
	}
	if r.docker == nil {
		return nil
	}

	filterArgs := filters.NewArgs(filters.Arg("label", "factory.run="+runID))
	containers, err := r.docker.ContainerList(ctx, container.ListOptions{
		All:     true,
		Filters: filterArgs,
	})
	if err != nil {
		return fmt.Errorf("list containers for run %s: %w", runID, err)
	}

	var errs []error
	for _, ctr := range containers {
		if rmErr := r.docker.ContainerRemove(ctx, ctr.ID, container.RemoveOptions{
			Force:         true,
			RemoveVolumes: true,
		}); rmErr != nil {
			errs = append(errs, fmt.Errorf("remove container %s for run %s: %w", ctr.ID, runID, rmErr))
		}
	}
	return errors.Join(errs...)
}

// CleanupRun forcefully removes any containers labeled with `factory.run=<runID>`
// and deletes the run's workspace directory under baseWorkDir.
func (r *Runner) CleanupRun(ctx context.Context, runID string) error {
	if err := validateRunID(runID); err != nil {
		return err
	}

	var errs []error
	if err := r.CleanupContainers(ctx, runID); err != nil {
		errs = append(errs, err)
	}

	if strings.TrimSpace(r.baseWorkDir) != "" {
		wsDir, err := r.workspacePath(runID)
		if err != nil {
			errs = append(errs, err)
		} else if rmErr := os.RemoveAll(wsDir); rmErr != nil {
			errs = append(errs, fmt.Errorf("remove workspace %s: %w", wsDir, rmErr))
		}
	}

	return errors.Join(errs...)
}

// SweepOrphans lists all Docker containers (running or stopped) labeled with
// `factory.project=<project>` (defaulting to the runner's configured project
// when project is empty), forcefully removes each one that carries a non-empty
// `factory.run` label along with its volumes, and returns the removed container
// IDs. Project-labeled containers without `factory.run` — including the
// factory's own core, dashboard, and any other infrastructure or sidecar
// services from the stamped Compose stack — are left untouched regardless of
// role.
//
// RunInSandbox always sets factory.run, so a current sandbox is always
// eligible for this sweep. A sandbox created by an older build that never
// received factory.run is also left behind. That is intentional: guessing
// from a missing role label is what used to delete core and dashboard.
// Remove those pre-change containers once by hand, for example
// `docker ps -a --filter label=factory.project=<project>` and delete the
// stopped ones that are not part of the Compose stack.
func (r *Runner) SweepOrphans(ctx context.Context, project string) ([]string, error) {
	if r.docker == nil {
		return nil, errors.New("docker client is nil")
	}

	targetProject := strings.TrimSpace(project)
	if targetProject == "" {
		targetProject = r.projectName
	}
	if targetProject == "" {
		return nil, errors.New("project name is required to sweep orphan containers")
	}

	filterArgs := filters.NewArgs(filters.Arg("label", "factory.project="+targetProject))
	containers, err := r.docker.ContainerList(ctx, container.ListOptions{
		All:     true,
		Filters: filterArgs,
	})
	if err != nil {
		return nil, fmt.Errorf("list orphan containers for project %s: %w", targetProject, err)
	}

	removed := make([]string, 0, len(containers))
	var errs []error
	for _, ctr := range containers {
		if strings.TrimSpace(ctr.Labels["factory.run"]) == "" {
			continue
		}
		if rmErr := r.docker.ContainerRemove(ctx, ctr.ID, container.RemoveOptions{
			Force:         true,
			RemoveVolumes: true,
		}); rmErr != nil {
			errs = append(errs, fmt.Errorf("remove orphan container %s: %w", ctr.ID, rmErr))
			continue
		}
		removed = append(removed, ctr.ID)
	}
	return removed, errors.Join(errs...)
}

func wrapCommandWithOAuthCopy(command []string, sessionEnabled bool) []string {
	// Copy only lightweight regular auth/config files (skipping bulky session/log/sqlite/history
	// files) into the ephemeral tmpfs HOME. Each tree lands only in the CLI home that reads it:
	// .codex, .claude, .cursor, and .gemini/antigravity-cli (including a sibling antigravity-cli/
	// directory). Loose files at the mount root are routed by filename to that same home.
	// A bare auth.json is the one name both Codex and Cursor read, so it is copied to both
	// of those homes and not to Claude or Antigravity. Nothing is fanned out into every CLI
	// home. A copy of each kept root file also goes to OAuthWritableDir, which is not a CLI home.
	sessionSetup := ""
	if sessionEnabled {
		sessionSetup = fmt.Sprintf(
			`mkdir -p %[1]s/codex/sessions %[1]s/claude && rm -rf "$HOME_DIR/.codex/sessions" "$HOME_DIR/.claude/projects" && ln -s %[1]s/codex/sessions "$HOME_DIR/.codex/sessions" && ln -s %[1]s/claude "$HOME_DIR/.claude/projects"; `,
			ContainerSessionDir,
		)
	}
	script := fmt.Sprintf(
		`set -e; HOME_DIR=%[1]s; WR=%[2]s; RO=%[3]s; `+
			`mkdir -p "$HOME_DIR" "$HOME_DIR/.codex" "$HOME_DIR/.claude" "$HOME_DIR/.cursor" "$HOME_DIR/.gemini/antigravity-cli" "$WR"; `+
			`copy_kept() { f="$1"; dest="$2"; [ -f "$f" ] || return 0; case "${f##*/}" in *.sqlite|*.sqlite-*|*.db|*.db-*|*.jsonl|*.log|*.lock|*.bak*|*.pb) return 0 ;; esac; cp "$f" "$dest/"; }; `+
			`copy_tree() { src="$1"; dest="$2"; [ -d "$src" ] || return 0; mkdir -p "$dest"; for f in "$src"/* "$src"/.[!.]*; do copy_kept "$f" "$dest"; done; }; `+
			`copy_tree "$RO/.codex" "$HOME_DIR/.codex"; `+
			`copy_tree "$RO/.claude" "$HOME_DIR/.claude"; `+
			`copy_tree "$RO/.cursor" "$HOME_DIR/.cursor"; `+
			`copy_tree "$RO/.gemini/antigravity-cli" "$HOME_DIR/.gemini/antigravity-cli"; `+
			`copy_tree "$RO/antigravity-cli" "$HOME_DIR/.gemini/antigravity-cli"; `+
			`copy_tree "$RO/.config/cursor" "$HOME_DIR/.cursor"; `+
			`for f in "$RO"/* "$RO"/.[!.]*; do [ -f "$f" ] || continue; base="${f##*/}"; `+
			`case "$base" in *.sqlite|*.sqlite-*|*.db|*.db-*|*.jsonl|*.log|*.lock|*.bak*|*.pb) continue ;; esac; `+
			`copy_kept "$f" "$WR"; `+
			`case "$base" in `+
			`antigravity-oauth-token|jetski_state.pbtxt) copy_kept "$f" "$HOME_DIR/.gemini/antigravity-cli" ;; `+
			`.credentials.json|.claude.json|settings.json) copy_kept "$f" "$HOME_DIR/.claude" ;; `+
			`config.toml) copy_kept "$f" "$HOME_DIR/.codex" ;; `+
			`cli-config.json|argv.json|ide_state.json) copy_kept "$f" "$HOME_DIR/.cursor" ;; `+
			`auth.json) `+
			`if [ -f "$RO/config.toml" ]; then copy_kept "$f" "$HOME_DIR/.codex"; `+
			`elif [ -f "$RO/cli-config.json" ] || [ -f "$RO/argv.json" ] || [ -d "$RO/.config/cursor" ]; then copy_kept "$f" "$HOME_DIR/.cursor"; `+
			`else copy_kept "$f" "$HOME_DIR/.codex"; copy_kept "$f" "$HOME_DIR/.cursor"; fi ;; `+
			`esac; done; `+
			sessionSetup+
			`export HOME="$HOME_DIR" CODEX_HOME="$HOME_DIR/.codex" CLAUDE_CONFIG_DIR="$HOME_DIR/.claude"; exec "$@"`,
		OAuthHomeDir,
		OAuthWritableDir,
		OAuthReadOnlyMount,
	)
	wrapped := make([]string, 0, len(command)+4)
	wrapped = append(wrapped, "sh", "-c", script, "--")
	wrapped = append(wrapped, command...)
	return wrapped
}

func wrapCommandWithSigningCopy(command []string, mode string) []string {
	var script string
	switch mode {
	case "ssh":
		script = fmt.Sprintf(
			`set -e; mkdir -p %[1]s; chmod 0700 %[1]s; cp %[2]s/signing_key %[3]s; chmod 0600 %[3]s; exec "$@"`,
			SigningWorkSubdir,
			SigningReadOnlyMount,
			ContainerSSHSigningKeyPath,
		)
	case "gpg":
		script = fmt.Sprintf(
			`set -e; mkdir -p %[1]s %[3]s; chmod 0700 %[1]s %[3]s; `+
				`for f in %[2]s/gnupg/* %[2]s/gnupg/.[!.]*; do `+
				`[ -e "$f" ] || continue; `+
				`case "${f##*/}" in S.gpg-agent*|*.lock) continue ;; esac; `+
				`[ -S "$f" ] && continue; `+
				`cp -R "$f" %[3]s/; `+
				`done; chmod -R go-rwx %[3]s; exec "$@"`,
			SigningWorkSubdir,
			SigningReadOnlyMount,
			ContainerGNUPGHomeDir,
		)
	default:
		return command
	}
	wrapped := make([]string, 0, len(command)+4)
	wrapped = append(wrapped, "sh", "-c", script, "--")
	wrapped = append(wrapped, command...)
	return wrapped
}

func sanitizeEnv(base []string, extra []string, oauthEnabled, proxyEnabled bool) []string {
	type envEntry struct {
		key string
		val string
	}
	order := make([]string, 0, len(base)+len(extra)+1)
	values := make(map[string]envEntry, len(base)+len(extra)+1)

	add := func(kv string) {
		key, val, ok := strings.Cut(kv, "=")
		if !ok {
			return
		}
		key = strings.TrimSpace(key)
		if key == "" {
			return
		}
		upper := strings.ToUpper(key)
		if isForbiddenEnvKey(upper) || (proxyEnabled && isProxyManagedEnvKey(upper)) {
			return
		}
		if _, exists := values[key]; !exists {
			order = append(order, key)
		}
		values[key] = envEntry{key: key, val: val}
	}

	for _, kv := range base {
		add(kv)
	}
	for _, kv := range extra {
		add(kv)
	}
	if oauthEnabled {
		if _, exists := values["HOME"]; !exists {
			order = append(order, "HOME")
		}
		values["HOME"] = envEntry{key: "HOME", val: OAuthHomeDir}
	}

	out := make([]string, 0, len(order))
	for _, k := range order {
		entry := values[k]
		out = append(out, entry.key+"="+entry.val)
	}
	return out
}

func isForbiddenEnvKey(upperKey string) bool {
	return strings.HasPrefix(upperKey, "FACTORY_") ||
		strings.HasPrefix(upperKey, "GITHUB_") ||
		upperKey == "GH_TOKEN"
}

func isProxyManagedEnvKey(upperKey string) bool {
	switch upperKey {
	case "ANTHROPIC_API_KEY",
		"OPENAI_API_KEY",
		"OPENROUTER_API_KEY",
		"DEEPSEEK_API_KEY",
		"ANTHROPIC_BASE_URL",
		"OPENAI_BASE_URL",
		"OPENROUTER_BASE_URL",
		"DEEPSEEK_BASE_URL":
		return true
	default:
		return false
	}
}

func (r *Runner) resolveImage(req ExecRequest, sbCfg config.SandboxConfig) (string, error) {
	if img := strings.TrimSpace(req.Image); img != "" {
		return img, nil
	}
	if img := strings.TrimSpace(sbCfg.Image); img != "" {
		return img, nil
	}

	devDir := strings.TrimSpace(sbCfg.DevcontainerDir)
	if devDir == "" {
		devDir = ".devcontainer"
	}
	dcPath := filepath.Join(req.WorkspaceDir, devDir, "devcontainer.json")
	data, err := os.ReadFile(dcPath)
	if err == nil {
		var parsed struct {
			Image string `json:"image"`
		}
		if jsonErr := json.Unmarshal(stripJSONLineComments(data), &parsed); jsonErr == nil {
			if img := strings.TrimSpace(parsed.Image); img != "" {
				return img, nil
			}
		}
	}

	return "", errors.New("no sandbox image configured (set sandbox.image or devcontainer.json image)")
}

func stripJSONLineComments(data []byte) []byte {
	lines := strings.Split(string(data), "\n")
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") {
			continue
		}
		cleaned = append(cleaned, line)
	}
	return []byte(strings.Join(cleaned, "\n"))
}

func parseNanoCPUs(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0, fmt.Errorf("invalid cpu_limit %q", raw)
	}
	return int64(math.Round(v * 1e9)), nil
}

func parseMemoryBytes(raw string) (int64, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return 0, nil
	}

	suffixes := []struct {
		suffix string
		mult   float64
	}{
		{"tib", 1024 * 1024 * 1024 * 1024},
		{"gib", 1024 * 1024 * 1024},
		{"mib", 1024 * 1024},
		{"kib", 1024},
		{"tb", 1024 * 1024 * 1024 * 1024},
		{"gb", 1024 * 1024 * 1024},
		{"mb", 1024 * 1024},
		{"kb", 1024},
		{"ti", 1024 * 1024 * 1024 * 1024},
		{"gi", 1024 * 1024 * 1024},
		{"mi", 1024 * 1024},
		{"ki", 1024},
		{"t", 1024 * 1024 * 1024 * 1024},
		{"g", 1024 * 1024 * 1024},
		{"m", 1024 * 1024},
		{"k", 1024},
		{"b", 1},
	}

	mult := float64(1)
	numPart := s
	for _, entry := range suffixes {
		if strings.HasSuffix(s, entry.suffix) {
			mult = entry.mult
			numPart = strings.TrimSpace(strings.TrimSuffix(s, entry.suffix))
			break
		}
	}

	val, err := strconv.ParseFloat(numPart, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) || val <= 0 {
		return 0, fmt.Errorf("invalid memory_limit %q", raw)
	}
	return int64(math.Round(val * mult)), nil
}

func parseIOWeight(weight int) (uint16, error) {
	if weight == 0 {
		return 0, nil
	}
	if weight < 10 || weight > 1000 {
		return 0, fmt.Errorf("io_weight must be 0 or between 10 and 1000, got %d", weight)
	}
	return uint16(weight), nil
}

type streamCallbackWriter struct {
	stream string
	fn     func(stream string, chunk []byte)
}

func (w streamCallbackWriter) Write(p []byte) (int, error) {
	if w.fn != nil && len(p) > 0 {
		cp := make([]byte, len(p))
		copy(cp, p)
		w.fn(w.stream, cp)
	}
	return len(p), nil
}

// alignRootlessWorkspaceOwnership ensures bind-mounted workspace and session
// directories match a rootless Docker socket's host UID/GID when core itself
// runs as UID 0 in a rootful container. Without this, rootless sandbox
// containers (where container UID 0 maps to the socket owner's host UID) see
// host-root-owned files as 65534:65534 (nobody:nogroup) and cannot write.
func alignRootlessWorkspaceOwnership(dirs ...string) {
	if os.Geteuid() != 0 {
		return
	}
	sockInfo, err := os.Stat("/var/run/docker.sock")
	if err != nil {
		return
	}
	sockStat, ok := sockInfo.Sys().(*syscall.Stat_t)
	if !ok || sockStat.Uid == 0 {
		return
	}
	targetUID := int(sockStat.Uid)
	targetGID := int(sockStat.Gid)
	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			info, infoErr := d.Info()
			if infoErr != nil {
				return nil
			}
			if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid == sockStat.Uid {
				return nil
			}
			_ = os.Lchown(path, targetUID, targetGID)
			return nil
		})
	}
}
