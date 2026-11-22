package pluginhost

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

const (
	defaultPluginCPULimit          = "1.0"
	defaultPluginMemoryLimit       = "512m"
	defaultPluginHTTPPort          = "8080"
	defaultPluginRemoveTimeout     = 10 * time.Second
	defaultPluginHTTPTimeout       = 30 * time.Second
	defaultPluginHTTPReadyTimeout  = 10 * time.Second
	defaultPluginHTTPReadyInterval = 25 * time.Millisecond

	containerWorkspaceMount = "/workspace"
)

// PluginDockerAPI defines the minimal Docker Engine surface needed to launch,
// attach to, inspect, and clean up external plugin containers.
type PluginDockerAPI interface {
	ContainerCreate(ctx context.Context, cfg *container.Config, hostCfg *container.HostConfig, networkingCfg *network.NetworkingConfig, platform *ocispec.Platform, containerName string) (container.CreateResponse, error)
	ContainerAttach(ctx context.Context, containerID string, options container.AttachOptions) (types.HijackedResponse, error)
	ContainerStart(ctx context.Context, containerID string, options container.StartOptions) error
	ContainerRemove(ctx context.Context, containerID string, options container.RemoveOptions) error
	ContainerInspect(ctx context.Context, containerID string) (container.InspectResponse, error)
	ContainerLogs(ctx context.Context, containerID string, options container.LogsOptions) (io.ReadCloser, error)
}

// DockerClientAdapter wraps a *client.Client to satisfy PluginDockerAPI.
type DockerClientAdapter struct {
	Client *client.Client
}

var (
	_ PluginDockerAPI = (*DockerClientAdapter)(nil)
	_ PluginDockerAPI = (*client.Client)(nil)
	_ Transport       = (*ContainerTransport)(nil)
)

// NewPluginDockerClient creates a PluginDockerAPI backed by the local Docker Engine.
func NewPluginDockerClient() (PluginDockerAPI, error) {
	cli, err := client.NewClientWithOpts(
		client.FromEnv,
		client.WithAPIVersionNegotiation(),
	)
	if err != nil {
		return nil, fmt.Errorf("create plugin docker client: %w", err)
	}
	return &DockerClientAdapter{Client: cli}, nil
}

// ContainerCreate delegates to the underlying Docker *client.Client.
func (a *DockerClientAdapter) ContainerCreate(ctx context.Context, cfg *container.Config, hostCfg *container.HostConfig, networkingCfg *network.NetworkingConfig, platform *ocispec.Platform, containerName string) (container.CreateResponse, error) {
	return a.Client.ContainerCreate(ctx, cfg, hostCfg, networkingCfg, platform, containerName)
}

// ContainerAttach delegates to the underlying Docker *client.Client.
func (a *DockerClientAdapter) ContainerAttach(ctx context.Context, containerID string, options container.AttachOptions) (types.HijackedResponse, error) {
	return a.Client.ContainerAttach(ctx, containerID, options)
}

// ContainerStart delegates to the underlying Docker *client.Client.
func (a *DockerClientAdapter) ContainerStart(ctx context.Context, containerID string, options container.StartOptions) error {
	return a.Client.ContainerStart(ctx, containerID, options)
}

// ContainerRemove delegates to the underlying Docker *client.Client.
func (a *DockerClientAdapter) ContainerRemove(ctx context.Context, containerID string, options container.RemoveOptions) error {
	return a.Client.ContainerRemove(ctx, containerID, options)
}

// ContainerInspect delegates to the underlying Docker *client.Client.
func (a *DockerClientAdapter) ContainerInspect(ctx context.Context, containerID string) (container.InspectResponse, error) {
	return a.Client.ContainerInspect(ctx, containerID)
}

// ContainerLogs delegates to the underlying Docker *client.Client.
func (a *DockerClientAdapter) ContainerLogs(ctx context.Context, containerID string, options container.LogsOptions) (io.ReadCloser, error) {
	return a.Client.ContainerLogs(ctx, containerID, options)
}

// ContainerTransportConfig configures a scoped Docker container plugin Transport.
type ContainerTransportConfig struct {
	Locked            config.LockedPlugin
	Manifest          *Manifest
	RawManifest       []byte
	ResolvedSecrets   map[string]string
	WorkspaceDir      string
	Image             string
	Protocol          string
	Command           []string
	EgressNetwork     string
	CPULimit          string
	MemoryLimit       string
	HTTPPort          string
	HTTPEndpoint      string
	HTTPClient        *http.Client
	HTTPReadyTimeout  time.Duration
	HTTPReadyInterval time.Duration
	RemoveTimeout     time.Duration
	RPCTimeout        time.Duration
	Logger            *slog.Logger
}

// ContainerTransport runs an external plugin inside a digest-pinned Docker
// container, enforcing granted network, secret, and filesystem permissions.
type ContainerTransport struct {
	docker PluginDockerAPI
	name   string
	locked config.LockedPlugin
	logger *slog.Logger

	protocol          string
	imageRef          string
	command           []string
	env               []string
	binds             []string
	workingDir        string
	networkMode       string
	labels            map[string]string
	nanoCPUs          int64
	memoryBytes       int64
	httpPort          string
	httpEndpoint      string
	httpClient        *http.Client
	httpReadyTimeout  time.Duration
	httpReadyInterval time.Duration
	removeTimeout     time.Duration
	rpcTimeout        time.Duration

	nextID atomic.Int64

	mu          sync.Mutex
	containerID string
	hijacked    *types.HijackedResponse
	started     bool
	closed      bool
	readErr     error
	copyErr     error
	readClosed  chan struct{}
	exited      chan struct{}

	writeMu sync.Mutex

	pendingMu sync.Mutex
	pending   map[string]chan RPCResponse

	removeOnce sync.Once
	removeErr  error
}

// NewContainerTransport validates lockfile/manifest constraints and builds a
// scoped ContainerTransport without touching host os.Environ().
func NewContainerTransport(docker PluginDockerAPI, cfg ContainerTransportConfig) (*ContainerTransport, error) {
	if docker == nil {
		return nil, errors.New("docker client is required for container transport")
	}

	name := strings.TrimSpace(cfg.Locked.Name)
	if name == "" {
		return nil, errors.New("locked plugin name is required")
	}
	if err := CheckAPIv1(cfg.Locked.API); err != nil {
		return nil, fmt.Errorf("plugin %q lockfile api: %w", name, err)
	}
	if !IsValidSHA256Digest(cfg.Locked.ImageDigest) {
		return nil, fmt.Errorf("plugin %q lockfile image_digest must be sha256:<64-hex>, got %q", name, cfg.Locked.ImageDigest)
	}

	manifest := cfg.Manifest
	if len(cfg.RawManifest) > 0 {
		parsed, err := ParseManifestYAML(cfg.RawManifest)
		if err != nil {
			return nil, fmt.Errorf("plugin %q manifest: %w", name, err)
		}
		if err := VerifyAgainstLock(parsed, cfg.RawManifest, cfg.Locked); err != nil {
			return nil, err
		}
		manifest = &parsed
	} else if manifest != nil {
		if err := ValidateManifest(*manifest); err != nil {
			return nil, err
		}
		if strings.TrimSpace(manifest.Name) != name {
			return nil, fmt.Errorf("plugin name mismatch: manifest=%q lock=%q", manifest.Name, name)
		}
		if lockVer := strings.TrimSpace(cfg.Locked.Version); lockVer != "" && strings.TrimSpace(manifest.Version) != lockVer {
			return nil, fmt.Errorf("plugin %q version mismatch: manifest=%q lock=%q", name, manifest.Version, cfg.Locked.Version)
		}
		if err := CheckPermissions(manifest.Permissions, cfg.Locked.GrantedPermissions); err != nil {
			return nil, fmt.Errorf("plugin %q permission check failed: %w", name, err)
		}
	}

	protocol := strings.TrimSpace(cfg.Protocol)
	if protocol == "" && manifest != nil && manifest.Runtime != nil {
		protocol = strings.TrimSpace(manifest.Runtime.Protocol)
	}
	if protocol == "" {
		protocol = "jsonrpc-stdio"
	}
	switch protocol {
	case "jsonrpc-stdio", "http":
	default:
		return nil, fmt.Errorf("plugin %q unsupported container transport protocol %q (expected jsonrpc-stdio|http)", name, protocol)
	}

	rawImage := strings.TrimSpace(cfg.Image)
	if rawImage == "" && manifest != nil && manifest.Runtime != nil {
		rawImage = strings.TrimSpace(manifest.Runtime.Image)
	}
	imageRef, err := pinnedImageRef(rawImage, cfg.Locked.ImageDigest)
	if err != nil {
		return nil, fmt.Errorf("plugin %q image ref: %w", name, err)
	}

	var command []string
	if len(cfg.Command) > 0 {
		command = append([]string(nil), cfg.Command...)
	} else if manifest != nil && manifest.Runtime != nil && len(manifest.Runtime.Command) > 0 {
		command = append([]string(nil), manifest.Runtime.Command...)
	}

	// Enforce secrets strictly from granted_permissions.secrets; never inherit os.Environ().
	env, err := buildGrantedSecretEnv(name, cfg.Locked.GrantedPermissions.Secrets, cfg.ResolvedSecrets)
	if err != nil {
		return nil, err
	}

	// Enforce filesystem mount mode strictly from granted_permissions.filesystem.
	binds, workingDir, err := buildFilesystemMount(name, cfg.Locked.GrantedPermissions.Filesystem, cfg.WorkspaceDir)
	if err != nil {
		return nil, err
	}

	// Enforce network isolation: empty network list => NetworkMode "none";
	// non-empty network list fails closed unless an explicit egress-allowlist network is configured.
	networkHosts := normalizeNetworkList(cfg.Locked.GrantedPermissions.Network)
	networkMode := "none"
	labels := map[string]string{
		"factory.plugin":        name,
		"factory.plugin.digest": cfg.Locked.ImageDigest,
	}
	if len(networkHosts) > 0 {
		egress := strings.TrimSpace(cfg.EgressNetwork)
		if egress == "" {
			return nil, fmt.Errorf("plugin %q requires network access (%s) but no egress-allowlist network is configured", name, strings.Join(networkHosts, ","))
		}
		networkMode = egress
		labels["factory.plugin.network"] = strings.Join(networkHosts, ",")
	}

	cpuLimit := strings.TrimSpace(cfg.CPULimit)
	if cpuLimit == "" {
		cpuLimit = defaultPluginCPULimit
	}
	nanoCPUs, err := parsePluginNanoCPUs(cpuLimit)
	if err != nil {
		return nil, fmt.Errorf("plugin %q cpu_limit: %w", name, err)
	}

	memLimit := strings.TrimSpace(cfg.MemoryLimit)
	if memLimit == "" {
		memLimit = defaultPluginMemoryLimit
	}
	memoryBytes, err := parsePluginMemoryBytes(memLimit)
	if err != nil {
		return nil, fmt.Errorf("plugin %q memory_limit: %w", name, err)
	}

	httpPort := strings.TrimSpace(cfg.HTTPPort)
	if httpPort == "" {
		httpPort = defaultPluginHTTPPort
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultPluginHTTPTimeout}
	}

	httpReadyTimeout := cfg.HTTPReadyTimeout
	if httpReadyTimeout <= 0 {
		httpReadyTimeout = defaultPluginHTTPReadyTimeout
	}
	httpReadyInterval := cfg.HTTPReadyInterval
	if httpReadyInterval <= 0 {
		httpReadyInterval = defaultPluginHTTPReadyInterval
	}

	removeTimeout := cfg.RemoveTimeout
	if removeTimeout <= 0 {
		removeTimeout = defaultPluginRemoveTimeout
	}

	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	var endpoint string
	if strings.TrimSpace(cfg.HTTPEndpoint) != "" {
		endpoint, err = normalizeRPCEndpoint(cfg.HTTPEndpoint)
		if err != nil {
			return nil, fmt.Errorf("plugin %q http endpoint: %w", name, err)
		}
	}

	return &ContainerTransport{
		docker:            docker,
		name:              name,
		locked:            cfg.Locked,
		logger:            logger,
		protocol:          protocol,
		imageRef:          imageRef,
		command:           command,
		env:               env,
		binds:             binds,
		workingDir:        workingDir,
		networkMode:       networkMode,
		labels:            labels,
		nanoCPUs:          nanoCPUs,
		memoryBytes:       memoryBytes,
		httpPort:          httpPort,
		httpEndpoint:      endpoint,
		httpClient:        httpClient,
		httpReadyTimeout:  httpReadyTimeout,
		httpReadyInterval: httpReadyInterval,
		removeTimeout:     removeTimeout,
		rpcTimeout:        cfg.RPCTimeout,
		pending:           make(map[string]chan RPCResponse),
		readClosed:        make(chan struct{}),
		exited:            make(chan struct{}),
	}, nil
}

// ContainerID returns the created Docker container ID once Start has created it.
func (t *ContainerTransport) ContainerID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.containerID
}

// Start creates, attaches (for jsonrpc-stdio), and starts the pinned plugin container.
func (t *ContainerTransport) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return fmt.Errorf("plugin %s container transport already closed", t.name)
	}
	if t.started {
		t.mu.Unlock()
		return fmt.Errorf("plugin %s container transport already started", t.name)
	}
	t.mu.Unlock()

	ctrCfg := &container.Config{
		Image:      t.imageRef,
		Cmd:        append([]string(nil), t.command...),
		Env:        append([]string(nil), t.env...),
		WorkingDir: t.workingDir,
		Labels:     cloneStringMap(t.labels),
		Tty:        false,
	}
	if t.protocol == "jsonrpc-stdio" {
		ctrCfg.OpenStdin = true
		ctrCfg.AttachStdin = true
		ctrCfg.AttachStdout = true
		ctrCfg.AttachStderr = true
	}

	hostCfg := &container.HostConfig{
		Binds:       append([]string(nil), t.binds...),
		NetworkMode: container.NetworkMode(t.networkMode),
		Resources: container.Resources{
			NanoCPUs: t.nanoCPUs,
			Memory:   t.memoryBytes,
		},
	}

	created, err := t.docker.ContainerCreate(ctx, ctrCfg, hostCfg, nil, nil, "")
	if err != nil {
		return fmt.Errorf("create plugin %s container: %w", t.name, err)
	}

	t.mu.Lock()
	t.containerID = created.ID
	t.mu.Unlock()

	var hijacked *types.HijackedResponse
	if t.protocol == "jsonrpc-stdio" {
		resp, err := t.docker.ContainerAttach(ctx, created.ID, container.AttachOptions{
			Stream: true,
			Stdin:  true,
			Stdout: true,
			Stderr: true,
		})
		if err != nil {
			_ = t.removeContainer()
			return fmt.Errorf("attach plugin %s container %s: %w", t.name, created.ID, err)
		}
		hijacked = &resp
		t.mu.Lock()
		t.hijacked = hijacked
		t.mu.Unlock()
	}

	if err := t.docker.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		if hijacked != nil {
			hijacked.Close()
		}
		_ = t.removeContainer()
		return fmt.Errorf("start plugin %s container %s: %w", t.name, created.ID, err)
	}

	if t.protocol == "http" {
		endpoint := t.httpEndpoint
		if endpoint == "" {
			inspect, err := t.docker.ContainerInspect(ctx, created.ID)
			if err != nil {
				_ = t.removeContainer()
				return fmt.Errorf("inspect plugin %s container %s: %w", t.name, created.ID, err)
			}
			ip := extractContainerIP(inspect)
			if ip == "" {
				_ = t.removeContainer()
				return fmt.Errorf("plugin %s container %s has no reachable IP for http protocol", t.name, created.ID)
			}
			endpoint = fmt.Sprintf("http://%s:%s/rpc", ip, t.httpPort)
		}
		if err := t.waitHTTPReady(ctx, endpoint); err != nil {
			_ = t.removeContainer()
			return err
		}
		t.mu.Lock()
		t.httpEndpoint = endpoint
		t.started = true
		t.mu.Unlock()
		close(t.readClosed)
		close(t.exited)
		return nil
	}

	// Start multiplexed Docker stdout/stderr demux and line readers.
	stdoutR, stdoutW := io.Pipe()
	stderrR, stderrW := io.Pipe()

	var readersWG sync.WaitGroup
	readersWG.Add(3)

	go func() {
		defer readersWG.Done()
		_, copyErr := stdcopy.StdCopy(stdoutW, stderrW, hijacked.Reader)
		t.mu.Lock()
		if copyErr != nil && !errors.Is(copyErr, io.EOF) {
			t.copyErr = copyErr
		}
		t.mu.Unlock()
		_ = stdoutW.Close()
		_ = stderrW.Close()
	}()

	go func() {
		defer readersWG.Done()
		t.readStdout(stdoutR)
		_ = stdoutR.Close()
	}()

	go func() {
		defer readersWG.Done()
		t.readStderr(stderrR)
		_ = stderrR.Close()
	}()

	go func() {
		readersWG.Wait()
		close(t.exited)
	}()

	t.mu.Lock()
	t.started = true
	t.mu.Unlock()
	return nil
}

func (t *ContainerTransport) readStdout(r io.Reader) {
	defer close(t.readClosed)

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), MaxRPCLineBytes)

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}

		var resp RPCResponse
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.UseNumber()
		if err := dec.Decode(&resp); err != nil {
			t.logger.Warn("ignoring non-json stdout line from container plugin", "plugin", t.name, "error", err)
			continue
		}
		if resp.JSONRPC != JSONRPCVersion || resp.ID == nil {
			t.logger.Warn("ignoring invalid json-rpc stdout frame from container plugin", "plugin", t.name)
			continue
		}

		key, ok := idKey(resp.ID)
		if !ok {
			continue
		}

		t.pendingMu.Lock()
		ch, exists := t.pending[key]
		if exists {
			delete(t.pending, key)
		}
		t.pendingMu.Unlock()

		if exists {
			ch <- resp
		}
	}

	if err := scanner.Err(); err != nil {
		t.mu.Lock()
		t.readErr = err
		t.mu.Unlock()
		t.logger.Error("container plugin stdout reader error", "plugin", t.name, "error", err)
	}
}

func (t *ContainerTransport) readStderr(r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 16*1024), MaxRPCLineBytes)

	for scanner.Scan() {
		t.logger.Info("plugin container stderr", "plugin", t.name, "line", scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		t.logger.Warn("container plugin stderr reader error", "plugin", t.name, "error", err)
	}
}

// Call executes a JSON-RPC 2.0 request against the container over stdio or HTTP.
// Any context deadline/cancellation or unexpected stream termination triggers
// immediate container cleanup (ContainerRemove Force:true, RemoveVolumes:true).
func (t *ContainerTransport) Call(ctx context.Context, req RPCRequest) (RPCResponse, error) {
	if err := ctx.Err(); err != nil {
		_ = t.cleanup()
		return RPCResponse{}, err
	}

	if t.rpcTimeout > 0 {
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, t.rpcTimeout)
			defer cancel()
		}
	}

	t.mu.Lock()
	started := t.started
	closed := t.closed
	hijacked := t.hijacked
	endpoint := t.httpEndpoint
	t.mu.Unlock()

	if !started {
		return RPCResponse{}, fmt.Errorf("plugin %s container transport not started", t.name)
	}
	if closed {
		return RPCResponse{}, fmt.Errorf("plugin %s container transport closed", t.name)
	}

	if req.JSONRPC == "" {
		req.JSONRPC = JSONRPCVersion
	}
	if req.ID == nil {
		req.ID = t.nextID.Add(1)
	}
	if req.Params == nil {
		req.Params = struct{}{}
	}

	if t.protocol == "http" {
		return t.callHTTP(ctx, endpoint, req)
	}
	return t.callStdio(ctx, hijacked, req)
}

func (t *ContainerTransport) callStdio(ctx context.Context, hijacked *types.HijackedResponse, req RPCRequest) (RPCResponse, error) {
	select {
	case <-t.readClosed:
		_ = t.cleanup()
		return RPCResponse{}, t.closedError()
	default:
	}

	key, ok := idKey(req.ID)
	if !ok {
		return RPCResponse{}, fmt.Errorf("plugin %s invalid request id %v", t.name, req.ID)
	}

	payload, err := json.Marshal(req)
	if err != nil {
		return RPCResponse{}, fmt.Errorf("marshal request %s: %w", req.Method, err)
	}
	payload = append(payload, '\n')

	respCh := make(chan RPCResponse, 1)
	t.pendingMu.Lock()
	t.pending[key] = respCh
	t.pendingMu.Unlock()

	defer func() {
		t.pendingMu.Lock()
		delete(t.pending, key)
		t.pendingMu.Unlock()
	}()

	t.writeMu.Lock()
	t.mu.Lock()
	isClosed := t.closed
	t.mu.Unlock()
	if isClosed || hijacked == nil || hijacked.Conn == nil {
		t.writeMu.Unlock()
		return RPCResponse{}, fmt.Errorf("plugin %s container transport closed", t.name)
	}
	_, writeErr := hijacked.Conn.Write(payload)
	t.writeMu.Unlock()

	if writeErr != nil {
		_ = t.cleanup()
		return RPCResponse{}, fmt.Errorf("plugin %s write %s: %w", t.name, req.Method, writeErr)
	}

	select {
	case resp := <-respCh:
		return resp, nil
	case <-t.readClosed:
		_ = t.cleanup()
		return RPCResponse{}, t.closedError()
	case <-ctx.Done():
		_ = t.cleanup()
		return RPCResponse{}, ctx.Err()
	}
}

func (t *ContainerTransport) waitHTTPReady(ctx context.Context, endpoint string) error {
	readyCtx := ctx
	var cancel context.CancelFunc
	if t.httpReadyTimeout > 0 {
		readyCtx, cancel = context.WithTimeout(ctx, t.httpReadyTimeout)
		defer cancel()
	}

	probePayload, err := json.Marshal(RPCRequest{
		JSONRPC: JSONRPCVersion,
		ID:      0,
		Method:  MethodPluginHealth,
		Params:  struct{}{},
	})
	if err != nil {
		return fmt.Errorf("marshal plugin %s readiness probe: %w", t.name, err)
	}

	interval := t.httpReadyInterval
	if interval <= 0 {
		interval = defaultPluginHTTPReadyInterval
	}
	const maxBackoff = 200 * time.Millisecond

	var lastErr error
	for {
		probeTimeout := time.Second
		if deadline, ok := readyCtx.Deadline(); ok {
			if rem := time.Until(deadline); rem > 0 && rem < probeTimeout {
				probeTimeout = rem
			}
		}
		probeCtx, probeCancel := context.WithTimeout(readyCtx, probeTimeout)
		req, reqErr := http.NewRequestWithContext(probeCtx, http.MethodPost, endpoint, bytes.NewReader(probePayload))
		if reqErr != nil {
			probeCancel()
			return fmt.Errorf("build plugin %s readiness request: %w", t.name, reqErr)
		}
		req.Header.Set("Content-Type", "application/json")

		resp, doErr := t.httpClient.Do(req)
		if doErr == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			probeCancel()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return nil
			}
			lastErr = fmt.Errorf("http status %d", resp.StatusCode)
		} else {
			probeCancel()
			lastErr = doErr
		}

		if readyCtx.Err() != nil {
			if lastErr != nil {
				return fmt.Errorf("plugin %s http endpoint %s not ready (%v): %w", t.name, endpoint, lastErr, readyCtx.Err())
			}
			return fmt.Errorf("plugin %s http endpoint %s not ready: %w", t.name, endpoint, readyCtx.Err())
		}

		timer := time.NewTimer(interval)
		select {
		case <-readyCtx.Done():
			timer.Stop()
			if lastErr != nil {
				return fmt.Errorf("plugin %s http endpoint %s not ready (%v): %w", t.name, endpoint, lastErr, readyCtx.Err())
			}
			return fmt.Errorf("plugin %s http endpoint %s not ready: %w", t.name, endpoint, readyCtx.Err())
		case <-timer.C:
		}
		if interval < maxBackoff {
			interval *= 2
			if interval > maxBackoff {
				interval = maxBackoff
			}
		}
	}
}

func (t *ContainerTransport) callHTTP(ctx context.Context, endpoint string, req RPCRequest) (RPCResponse, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return RPCResponse{}, fmt.Errorf("marshal request %s: %w", req.Method, err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return RPCResponse{}, fmt.Errorf("build http rpc request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	httpResp, err := t.httpClient.Do(httpReq)
	if err != nil {
		_ = t.cleanup()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return RPCResponse{}, ctxErr
		}
		return RPCResponse{}, fmt.Errorf("plugin %s http rpc %s: %w", t.name, req.Method, err)
	}
	defer httpResp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(httpResp.Body, MaxRPCLineBytes))
	if err != nil {
		_ = t.cleanup()
		return RPCResponse{}, fmt.Errorf("read plugin %s http rpc response: %w", t.name, err)
	}

	var resp RPCResponse
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if decErr := dec.Decode(&resp); decErr != nil {
		if httpResp.StatusCode >= 400 {
			return RPCResponse{}, fmt.Errorf("plugin %s http rpc status %d: %s", t.name, httpResp.StatusCode, strings.TrimSpace(string(body)))
		}
		return RPCResponse{}, fmt.Errorf("decode plugin %s http rpc response: %w", t.name, decErr)
	}
	if httpResp.StatusCode >= 400 && resp.Error == nil {
		return RPCResponse{}, fmt.Errorf("plugin %s http rpc status %d", t.name, httpResp.StatusCode)
	}
	return resp, nil
}

func (t *ContainerTransport) closedError() error {
	t.mu.Lock()
	readErr := t.readErr
	copyErr := t.copyErr
	t.mu.Unlock()

	if readErr != nil {
		return fmt.Errorf("plugin %s container stdout error: %w", t.name, readErr)
	}
	if copyErr != nil {
		return fmt.Errorf("plugin %s container stream error: %w", t.name, copyErr)
	}
	return fmt.Errorf("plugin %s container stream closed: %w", t.name, io.EOF)
}

func (t *ContainerTransport) cleanup() error {
	t.mu.Lock()
	t.closed = true
	hijacked := t.hijacked
	t.mu.Unlock()

	if hijacked != nil {
		hijacked.Close()
	}
	return t.removeContainer()
}

func (t *ContainerTransport) removeContainer() error {
	t.mu.Lock()
	cid := t.containerID
	t.mu.Unlock()

	if cid == "" {
		return nil
	}

	t.removeOnce.Do(func() {
		rmCtx, cancel := context.WithTimeout(context.Background(), t.removeTimeout)
		defer cancel()
		if err := t.docker.ContainerRemove(rmCtx, cid, container.RemoveOptions{
			Force:         true,
			RemoveVolumes: true,
		}); err != nil {
			t.removeErr = fmt.Errorf("remove plugin %s container %s: %w", t.name, cid, err)
		}
	})
	return t.removeErr
}

// Close closes any attached streams, waits for stream readers to drain, and
// forcefully removes the plugin container and its anonymous volumes.
func (t *ContainerTransport) Close() error {
	t.mu.Lock()
	started := t.started
	t.mu.Unlock()

	err := t.cleanup()
	if started {
		select {
		case <-t.exited:
		case <-time.After(t.removeTimeout):
		}
	}
	return err
}

func buildGrantedSecretEnv(pluginName string, grantedSecrets []string, resolvedSecrets map[string]string) ([]string, error) {
	if len(grantedSecrets) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(grantedSecrets))
	seen := make(map[string]struct{}, len(grantedSecrets))
	for _, raw := range grantedSecrets {
		k := strings.TrimSpace(raw)
		if k == "" {
			return nil, fmt.Errorf("plugin %q granted_permissions.secrets contains empty key", pluginName)
		}
		if _, exists := seen[k]; exists {
			continue
		}
		seen[k] = struct{}{}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	env := make([]string, 0, len(keys))
	for _, k := range keys {
		val, ok := resolvedSecrets[k]
		if !ok {
			return nil, fmt.Errorf("plugin %q missing required granted secret %q", pluginName, k)
		}
		env = append(env, k+"="+val)
	}
	return env, nil
}

func buildFilesystemMount(pluginName, fsPerm, workspaceDir string) (binds []string, workingDir string, err error) {
	switch strings.TrimSpace(fsPerm) {
	case "", "none":
		return nil, "", nil
	case "run-workspace-ro":
		ws := strings.TrimSpace(workspaceDir)
		if ws == "" {
			return nil, "", fmt.Errorf("plugin %q requires workspaceDir for filesystem permission %q", pluginName, fsPerm)
		}
		return []string{ws + ":" + containerWorkspaceMount + ":ro"}, containerWorkspaceMount, nil
	case "run-workspace-rw":
		ws := strings.TrimSpace(workspaceDir)
		if ws == "" {
			return nil, "", fmt.Errorf("plugin %q requires workspaceDir for filesystem permission %q", pluginName, fsPerm)
		}
		return []string{ws + ":" + containerWorkspaceMount + ":rw"}, containerWorkspaceMount, nil
	default:
		return nil, "", fmt.Errorf("plugin %q invalid granted filesystem permission %q", pluginName, fsPerm)
	}
}

func normalizeNetworkList(hosts []string) []string {
	if len(hosts) == 0 {
		return nil
	}
	out := make([]string, 0, len(hosts))
	seen := make(map[string]struct{}, len(hosts))
	for _, raw := range hosts {
		norm := normalizeNetworkHost(raw)
		if norm == "" {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out
}

func pinnedImageRef(image, digest string) (string, error) {
	if !IsValidSHA256Digest(digest) {
		return "", fmt.Errorf("invalid image digest %q", digest)
	}
	trimmed := strings.TrimSpace(image)
	if trimmed == "" {
		return digest, nil
	}
	if base, existingDigest, hasDigest := strings.Cut(trimmed, "@"); hasDigest {
		if existingDigest != digest {
			return "", fmt.Errorf("image %q digest %q does not match locked digest %q", trimmed, existingDigest, digest)
		}
		if base == "" {
			return digest, nil
		}
		return base + "@" + digest, nil
	}

	// Strip mutable :tag after the last '/' so Docker pulls strictly by digest.
	lastSlash := strings.LastIndex(trimmed, "/")
	lastColon := strings.LastIndex(trimmed, ":")
	if lastColon > lastSlash {
		trimmed = trimmed[:lastColon]
	}
	if trimmed == "" {
		return digest, nil
	}
	return trimmed + "@" + digest, nil
}

func normalizeRPCEndpoint(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("endpoint %q must include scheme and host", raw)
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/rpc"
	}
	return u.String(), nil
}

func extractContainerIP(inspect container.InspectResponse) string {
	if inspect.NetworkSettings == nil {
		return ""
	}
	if ip := strings.TrimSpace(inspect.NetworkSettings.IPAddress); ip != "" {
		return ip
	}
	if len(inspect.NetworkSettings.Networks) == 0 {
		return ""
	}
	names := make([]string, 0, len(inspect.NetworkSettings.Networks))
	for name := range inspect.NetworkSettings.Networks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		ep := inspect.NetworkSettings.Networks[name]
		if ep != nil && strings.TrimSpace(ep.IPAddress) != "" {
			return strings.TrimSpace(ep.IPAddress)
		}
	}
	return ""
}

func cloneStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func parsePluginNanoCPUs(raw string) (int64, error) {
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

func parsePluginMemoryBytes(raw string) (int64, error) {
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
