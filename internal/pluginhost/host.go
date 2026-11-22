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
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
)

const (
	// MaxRPCLineBytes bounds a single newline-delimited JSON-RPC frame (4 MiB).
	MaxRPCLineBytes = 4 * 1024 * 1024

	defaultShutdownTimeout = 2 * time.Second
)

// Transport abstracts the underlying RPC channel to a plugin.
// Built-in Go stdio binaries use StdioTransport; Phase 2's Docker container
// runner can implement this same interface to plug into Host cleanly.
type Transport interface {
	Start(ctx context.Context) error
	Call(ctx context.Context, req RPCRequest) (RPCResponse, error)
	Close() error
}

// StdioTransport runs a local executable speaking newline-delimited JSON-RPC 2.0
// over stdin/stdout, forwarding stderr lines to slog.
type StdioTransport struct {
	name    string
	binPath string
	args    []string
	env     []string
	logger  *slog.Logger

	nextID atomic.Int64

	mu         sync.Mutex
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	started    bool
	closed     bool
	readErr    error
	waitErr    error
	readClosed chan struct{}
	exited     chan struct{}

	writeMu sync.Mutex

	pendingMu sync.Mutex
	pending   map[string]chan RPCResponse
}

// NewStdioTransport constructs a Transport backed by a local stdio subprocess.
func NewStdioTransport(name, binPath string, args, env []string, logger *slog.Logger) *StdioTransport {
	if logger == nil {
		logger = slog.Default()
	}
	return &StdioTransport{
		name:       name,
		binPath:    binPath,
		args:       slices.Clone(args),
		env:        slices.Clone(env),
		logger:     logger,
		pending:    make(map[string]chan RPCResponse),
		readClosed: make(chan struct{}),
		exited:     make(chan struct{}),
	}
}

// Start spawns the plugin subprocess and starts stdout/stderr reader loops.
// ctx only bounds startup; the subprocess remains alive until Close is called.
func (t *StdioTransport) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	if t.closed {
		return fmt.Errorf("plugin %s transport already closed", t.name)
	}
	if t.started {
		return fmt.Errorf("plugin %s transport already started", t.name)
	}

	cmd := exec.Command(t.binPath, t.args...)
	if len(t.env) > 0 {
		cmd.Env = mergeEnv(os.Environ(), t.env)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("plugin %s stdin pipe: %w", t.name, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("plugin %s stdout pipe: %w", t.name, err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("plugin %s stderr pipe: %w", t.name, err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start plugin %s (%s): %w", t.name, t.binPath, err)
	}

	t.cmd = cmd
	t.stdin = stdin
	t.started = true

	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		t.readStdout(stdout)
	}()

	go func() {
		defer wg.Done()
		t.readStderr(stderr)
	}()

	go func() {
		wg.Wait()
		err := cmd.Wait()
		t.mu.Lock()
		t.waitErr = err
		t.mu.Unlock()
		close(t.exited)
	}()

	return nil
}

func (t *StdioTransport) readStdout(r io.Reader) {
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
			t.logger.Warn("ignoring non-json stdout line from plugin", "plugin", t.name, "error", err)
			continue
		}
		if resp.JSONRPC != JSONRPCVersion || resp.ID == nil {
			t.logger.Warn("ignoring invalid json-rpc stdout frame from plugin", "plugin", t.name)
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
		t.logger.Error("plugin stdout reader error", "plugin", t.name, "error", err)
	}
}

func (t *StdioTransport) readStderr(r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 16*1024), MaxRPCLineBytes)

	for scanner.Scan() {
		line := scanner.Text()
		t.logger.Info("plugin stderr", "plugin", t.name, "line", line)
	}
	if err := scanner.Err(); err != nil {
		t.logger.Warn("plugin stderr reader error", "plugin", t.name, "error", err)
	}
}

// Call sends a single JSON-RPC 2.0 request and waits for the matching response,
// context cancellation, or stream EOF/process exit.
func (t *StdioTransport) Call(ctx context.Context, req RPCRequest) (RPCResponse, error) {
	if err := ctx.Err(); err != nil {
		return RPCResponse{}, err
	}

	t.mu.Lock()
	started := t.started
	closed := t.closed
	stdin := t.stdin
	t.mu.Unlock()

	if !started {
		return RPCResponse{}, fmt.Errorf("plugin %s transport not started", t.name)
	}
	if closed {
		return RPCResponse{}, fmt.Errorf("plugin %s transport closed", t.name)
	}

	select {
	case <-t.readClosed:
		return RPCResponse{}, t.closedError()
	default:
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
	if isClosed {
		t.writeMu.Unlock()
		return RPCResponse{}, fmt.Errorf("plugin %s transport closed", t.name)
	}
	_, writeErr := stdin.Write(payload)
	t.writeMu.Unlock()

	if writeErr != nil {
		// If the process crashed just as we wrote, prefer reporting exit/EOF context if available.
		select {
		case <-t.readClosed:
			return RPCResponse{}, t.closedError()
		default:
			return RPCResponse{}, fmt.Errorf("plugin %s write %s: %w", t.name, req.Method, writeErr)
		}
	}

	select {
	case resp := <-respCh:
		return resp, nil
	case <-t.readClosed:
		return RPCResponse{}, t.closedError()
	case <-ctx.Done():
		return RPCResponse{}, ctx.Err()
	}
}

func (t *StdioTransport) closedError() error {
	// Wait briefly for cmd.Wait() to record exit status so crash errors include exit code.
	select {
	case <-t.exited:
	case <-time.After(50 * time.Millisecond):
	}

	t.mu.Lock()
	readErr := t.readErr
	waitErr := t.waitErr
	t.mu.Unlock()

	if readErr != nil {
		return fmt.Errorf("plugin %s stdout read error: %w", t.name, readErr)
	}
	if waitErr != nil {
		return fmt.Errorf("plugin %s exited unexpectedly: %w", t.name, waitErr)
	}
	return fmt.Errorf("plugin %s connection closed: %w", t.name, io.EOF)
}

// Close closes stdin to signal clean shutdown, waits briefly for process exit,
// and force-kills the process if it does not exit within the grace period.
func (t *StdioTransport) Close() error {
	t.mu.Lock()
	if t.closed {
		started := t.started
		t.mu.Unlock()
		if started {
			<-t.exited
		}
		return nil
	}
	t.closed = true
	started := t.started
	stdin := t.stdin
	cmd := t.cmd
	t.mu.Unlock()

	if !started {
		return nil
	}

	t.writeMu.Lock()
	if stdin != nil {
		_ = stdin.Close()
	}
	t.writeMu.Unlock()

	select {
	case <-t.exited:
		return nil
	case <-time.After(defaultShutdownTimeout):
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-t.exited
		return nil
	}
}

type pluginEntry struct {
	name      string
	transport Transport
	locked    *config.LockedPlugin
	regErr    error
	started   bool
	manifest  Manifest
}

// ExternalPluginOptions configures registration of a locked external container plugin.
type ExternalPluginOptions struct {
	ResolvedSecrets map[string]string
	WorkspaceDir    string
	Manifest        *Manifest
	RawManifest     []byte
	Image           string
	Protocol        string
	Command         []string
	EgressNetwork   string
	CPULimit        string
	MemoryLimit     string
	HTTPPort          string
	HTTPEndpoint      string
	HTTPClient        *http.Client
	HTTPReadyTimeout  time.Duration
	HTTPReadyInterval time.Duration
	RemoveTimeout     time.Duration
	RPCTimeout        time.Duration
	Docker            PluginDockerAPI
}

// Host manages registered plugins, enforces strict api: ^1 compatibility at
// startup, indexes capabilities and hooks, and dispatches JSON-RPC 2.0 calls.
type Host struct {
	logger        *slog.Logger
	docker        PluginDockerAPI
	egressNetwork string
	nextID        atomic.Int64

	mu        sync.RWMutex
	order     []string
	plugins   map[string]*pluginEntry
	capIndex  map[string][]string
	hookIndex map[string][]string
	started   bool
}

// NewHost creates a new plugin Host configured with slog.Default().
func NewHost() *Host {
	return &Host{
		logger:    slog.Default(),
		plugins:   make(map[string]*pluginEntry),
		capIndex:  make(map[string][]string),
		hookIndex: make(map[string][]string),
	}
}

// WithLogger overrides the logger used for plugin stderr and transport logs.
func (h *Host) WithLogger(logger *slog.Logger) *Host {
	if logger != nil {
		h.logger = logger
	}
	return h
}

// SetDockerClient configures the Docker Engine client used for external container plugins.
func (h *Host) SetDockerClient(docker PluginDockerAPI) *Host {
	h.mu.Lock()
	h.docker = docker
	h.mu.Unlock()
	return h
}

// SetEgressNetwork configures the dedicated Docker egress-allowlist network
// attached to external container plugins that declare non-empty network permissions.
func (h *Host) SetEgressNetwork(name string) *Host {
	h.mu.Lock()
	h.egressNetwork = strings.TrimSpace(name)
	h.mu.Unlock()
	return h
}

// RegisterBuiltin registers a built-in stdio plugin binary under name.
func (h *Host) RegisterBuiltin(name, binPath string, env []string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	var regErr error
	if strings.TrimSpace(name) == "" {
		regErr = errors.New("plugin name must not be empty")
	} else if strings.TrimSpace(binPath) == "" {
		regErr = fmt.Errorf("plugin %q binPath must not be empty", name)
	} else if _, exists := h.plugins[name]; exists {
		regErr = fmt.Errorf("plugin %q already registered", name)
	}

	if regErr != nil {
		// Preserve registration error on a unique key if name was empty/duplicate so Start fails loudly.
		key := name
		if _, exists := h.plugins[key]; exists || key == "" {
			key = fmt.Sprintf("__invalid_%d", len(h.plugins))
			h.order = append(h.order, key)
		} else {
			h.order = append(h.order, key)
		}
		h.plugins[key] = &pluginEntry{name: name, regErr: regErr}
		return
	}

	h.order = append(h.order, name)
	h.plugins[name] = &pluginEntry{
		name:      name,
		transport: NewStdioTransport(name, binPath, nil, env, h.logger),
	}
}

// RegisterTransport registers a custom Transport implementation (such as Phase 2's
// ContainerTransport) under name.
func (h *Host) RegisterTransport(name string, t Transport) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("plugin name must not be empty")
	}
	if t == nil {
		return fmt.Errorf("plugin %q transport must not be nil", name)
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	if _, exists := h.plugins[name]; exists {
		return fmt.Errorf("plugin %q already registered", name)
	}
	h.order = append(h.order, name)
	h.plugins[name] = &pluginEntry{
		name:      name,
		transport: t,
	}
	return nil
}

// RegisterExternal registers a lockfile-pinned external container plugin with
// host-resolved secrets and workspace directory.
func (h *Host) RegisterExternal(locked config.LockedPlugin, resolvedSecrets map[string]string, workspaceDir string) error {
	return h.RegisterExternalWithOptions(locked, ExternalPluginOptions{
		ResolvedSecrets: resolvedSecrets,
		WorkspaceDir:    workspaceDir,
	})
}

// RegisterExternalWithOptions registers a lockfile-pinned external container
// plugin with optional manifest verification, image/protocol overrides, and Docker client.
func (h *Host) RegisterExternalWithOptions(locked config.LockedPlugin, opts ExternalPluginOptions) error {
	name := strings.TrimSpace(locked.Name)
	if name == "" {
		return errors.New("locked plugin name must not be empty")
	}

	h.mu.RLock()
	defaultDocker := h.docker
	defaultEgressNetwork := h.egressNetwork
	logger := h.logger
	h.mu.RUnlock()

	docker := opts.Docker
	if docker == nil {
		docker = defaultDocker
	}
	egressNetwork := strings.TrimSpace(opts.EgressNetwork)
	if egressNetwork == "" {
		egressNetwork = defaultEgressNetwork
	}

	tr, err := NewContainerTransport(docker, ContainerTransportConfig{
		Locked:            locked,
		Manifest:          opts.Manifest,
		RawManifest:       opts.RawManifest,
		ResolvedSecrets:   opts.ResolvedSecrets,
		WorkspaceDir:      opts.WorkspaceDir,
		Image:             opts.Image,
		Protocol:          opts.Protocol,
		Command:           opts.Command,
		EgressNetwork:     egressNetwork,
		CPULimit:          opts.CPULimit,
		MemoryLimit:       opts.MemoryLimit,
		HTTPPort:          opts.HTTPPort,
		HTTPEndpoint:      opts.HTTPEndpoint,
		HTTPClient:        opts.HTTPClient,
		HTTPReadyTimeout:  opts.HTTPReadyTimeout,
		HTTPReadyInterval: opts.HTTPReadyInterval,
		RemoveTimeout:     opts.RemoveTimeout,
		RPCTimeout:        opts.RPCTimeout,
		Logger:            logger,
	})
	if err != nil {
		return err
	}

	lockedCopy := locked
	lockedCopy.GrantedPermissions.Network = slices.Clone(locked.GrantedPermissions.Network)
	lockedCopy.GrantedPermissions.Secrets = slices.Clone(locked.GrantedPermissions.Secrets)

	h.mu.Lock()
	defer h.mu.Unlock()

	if h.started {
		return fmt.Errorf("cannot register external plugin %q after host started", name)
	}
	if _, exists := h.plugins[name]; exists {
		return fmt.Errorf("plugin %q already registered", name)
	}

	h.order = append(h.order, name)
	h.plugins[name] = &pluginEntry{
		name:      name,
		transport: tr,
		locked:    &lockedCopy,
	}
	return nil
}

// Start launches all registered plugins, performs the plugin.manifest handshake,
// enforces api: ^1 compatibility, and builds capability and hook indices.
// If any plugin fails to start or declares an incompatible API, all started
// plugins are closed before returning the error.
func (h *Host) Start(ctx context.Context) error {
	h.mu.Lock()
	if h.started {
		h.mu.Unlock()
		return errors.New("plugin host already started")
	}
	entries := make([]*pluginEntry, 0, len(h.order))
	for _, name := range h.order {
		entries = append(entries, h.plugins[name])
	}
	h.mu.Unlock()

	capIndex := make(map[string][]string)
	hookIndex := make(map[string][]string)

	for _, entry := range entries {
		if entry.regErr != nil {
			_ = h.Close()
			return entry.regErr
		}
		if err := entry.transport.Start(ctx); err != nil {
			_ = h.Close()
			return fmt.Errorf("start plugin %q: %w", entry.name, err)
		}

		h.mu.Lock()
		entry.started = true
		h.mu.Unlock()

		var manifest Manifest
		if err := h.callEntry(ctx, entry, MethodPluginManifest, struct{}{}, &manifest); err != nil {
			_ = h.Close()
			return fmt.Errorf("plugin %q manifest handshake: %w", entry.name, err)
		}
		if err := checkAPIv1(manifest.API); err != nil {
			_ = h.Close()
			return fmt.Errorf("plugin %q incompatible api %q: %w", entry.name, manifest.API, err)
		}
		if entry.locked != nil {
			if err := ValidateManifest(manifest); err != nil {
				_ = h.Close()
				return fmt.Errorf("plugin %q invalid live manifest: %w", entry.name, err)
			}
			if strings.TrimSpace(manifest.Name) != strings.TrimSpace(entry.locked.Name) {
				_ = h.Close()
				return fmt.Errorf("plugin %q live manifest name mismatch: got %q, want %q", entry.name, manifest.Name, entry.locked.Name)
			}
			if lockVer := strings.TrimSpace(entry.locked.Version); lockVer != "" && strings.TrimSpace(manifest.Version) != lockVer {
				_ = h.Close()
				return fmt.Errorf("plugin %q live manifest version mismatch: got %q, want %q", entry.name, manifest.Version, lockVer)
			}
			if err := CheckPermissions(manifest.Permissions, entry.locked.GrantedPermissions); err != nil {
				_ = h.Close()
				return fmt.Errorf("plugin %q live manifest permission check failed: %w", entry.name, err)
			}
		}

		h.mu.Lock()
		entry.manifest = manifest
		h.mu.Unlock()

		seenCaps := make(map[string]struct{})
		for _, capDecl := range manifest.Provides {
			kind := strings.TrimSpace(capDecl.Kind)
			if kind == "" {
				continue
			}
			if _, ok := seenCaps[kind]; ok {
				continue
			}
			seenCaps[kind] = struct{}{}
			capIndex[kind] = append(capIndex[kind], entry.name)
		}

		seenHooks := make(map[string]struct{})
		for _, hook := range manifest.Hooks {
			hook = strings.TrimSpace(hook)
			if hook == "" {
				continue
			}
			if _, ok := seenHooks[hook]; ok {
				continue
			}
			seenHooks[hook] = struct{}{}
			hookIndex[hook] = append(hookIndex[hook], entry.name)
		}
	}

	h.mu.Lock()
	h.capIndex = capIndex
	h.hookIndex = hookIndex
	h.started = true
	h.mu.Unlock()

	return nil
}

// Call invokes method on pluginName with params and decodes the result into out.
func (h *Host) Call(ctx context.Context, pluginName, method string, params, out any) error {
	h.mu.RLock()
	entry, ok := h.plugins[pluginName]
	started := ok && entry.started
	h.mu.RUnlock()

	if !ok {
		return fmt.Errorf("unknown plugin %q", pluginName)
	}
	if !started {
		return fmt.Errorf("plugin %q not started", pluginName)
	}

	return h.callEntry(ctx, entry, method, params, out)
}

func (h *Host) callEntry(ctx context.Context, entry *pluginEntry, method string, params, out any) error {
	if params == nil {
		params = struct{}{}
	}
	req := RPCRequest{
		JSONRPC: JSONRPCVersion,
		ID:      h.nextID.Add(1),
		Method:  method,
		Params:  params,
	}

	resp, err := entry.transport.Call(ctx, req)
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return resp.Error
	}
	if out != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("decode %s.%s result: %w", entry.name, method, err)
		}
	}
	return nil
}

// EmitHook dispatches hook and event to every started plugin that declared hook
// in its manifest. Plugins that do not subscribe to hook are not called.
func (h *Host) EmitHook(ctx context.Context, hook string, event any) error {
	h.mu.RLock()
	targets := slices.Clone(h.hookIndex[hook])
	h.mu.RUnlock()

	if len(targets) == 0 {
		return nil
	}

	var errs []error
	params := HookEmitParams{Hook: hook, Event: event}
	for _, pluginName := range targets {
		var res HookEmitResult
		if err := h.Call(ctx, pluginName, MethodHookEmit, params, &res); err != nil {
			errs = append(errs, fmt.Errorf("hook %s -> plugin %s: %w", hook, pluginName, err))
		}
	}
	return errors.Join(errs...)
}

// PluginsWithCapability returns the names of all started plugins providing kind.
func (h *Host) PluginsWithCapability(kind string) []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return slices.Clone(h.capIndex[kind])
}

// Manifest returns the manifest for a started plugin, if present.
func (h *Host) Manifest(pluginName string) (Manifest, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	entry, ok := h.plugins[pluginName]
	if !ok || !entry.started {
		return Manifest{}, false
	}
	return entry.manifest, true
}

// PluginInfo describes a registered plugin's manifest, lock metadata (if external), and runtime state.
type PluginInfo struct {
	Name     string               `json:"name"`
	Builtin  bool                 `json:"builtin"`
	Started  bool                 `json:"started"`
	Manifest Manifest             `json:"manifest"`
	Locked   *config.LockedPlugin `json:"locked,omitempty"`
}

// ListPlugins returns metadata for all registered plugins in deterministic registration order.
func (h *Host) ListPlugins() []PluginInfo {
	h.mu.RLock()
	defer h.mu.RUnlock()

	out := make([]PluginInfo, 0, len(h.order))
	for _, key := range h.order {
		entry := h.plugins[key]
		if entry == nil || strings.TrimSpace(entry.name) == "" {
			continue
		}
		manifestCopy := entry.manifest
		manifestCopy.Provides = slices.Clone(entry.manifest.Provides)
		manifestCopy.Hooks = slices.Clone(entry.manifest.Hooks)
		manifestCopy.Permissions.Network = slices.Clone(entry.manifest.Permissions.Network)
		manifestCopy.Permissions.Secrets = slices.Clone(entry.manifest.Permissions.Secrets)

		var lockedCopy *config.LockedPlugin
		if entry.locked != nil {
			cp := *entry.locked
			cp.GrantedPermissions.Network = slices.Clone(entry.locked.GrantedPermissions.Network)
			cp.GrantedPermissions.Secrets = slices.Clone(entry.locked.GrantedPermissions.Secrets)
			lockedCopy = &cp
		}

		out = append(out, PluginInfo{
			Name:     entry.name,
			Builtin:  entry.locked == nil,
			Started:  entry.started,
			Manifest: manifestCopy,
			Locked:   lockedCopy,
		})
	}
	return out
}

// Health queries plugin.health across all registered plugins.
func (h *Host) Health(ctx context.Context) map[string]HealthStatus {
	h.mu.RLock()
	names := slices.Clone(h.order)
	h.mu.RUnlock()

	results := make(map[string]HealthStatus, len(names))
	for _, name := range names {
		var status HealthStatus
		if err := h.Call(ctx, name, MethodPluginHealth, struct{}{}, &status); err != nil {
			results[name] = HealthStatus{
				OK:     false,
				Detail: err.Error(),
				Error:  err.Error(),
			}
			continue
		}
		results[name] = status
	}
	return results
}

// Close shuts down all started plugin transports cleanly.
func (h *Host) Close() error {
	h.mu.Lock()
	entries := make([]*pluginEntry, 0, len(h.order))
	for _, name := range h.order {
		entry := h.plugins[name]
		if entry != nil && entry.started && entry.transport != nil {
			entries = append(entries, entry)
			entry.started = false
		}
	}
	h.started = false
	h.mu.Unlock()

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, entry := range entries {
		wg.Add(1)
		go func(e *pluginEntry) {
			defer wg.Done()
			if err := e.transport.Close(); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("close plugin %s: %w", e.name, err))
				mu.Unlock()
			}
		}(entry)
	}
	wg.Wait()
	return errors.Join(errs...)
}

func idKey(id any) (string, bool) {
	if id == nil {
		return "", false
	}
	switch v := id.(type) {
	case string:
		return "s:" + v, true
	case json.Number:
		return "n:" + v.String(), true
	case int:
		return "n:" + strconv.Itoa(v), true
	case int64:
		return "n:" + strconv.FormatInt(v, 10), true
	case uint64:
		return "n:" + strconv.FormatUint(v, 10), true
	case float64:
		if v == float64(int64(v)) {
			return "n:" + strconv.FormatInt(int64(v), 10), true
		}
		return "n:" + strconv.FormatFloat(v, 'g', -1, 64), true
	default:
		return fmt.Sprintf("v:%v", v), true
	}
}

func mergeEnv(base, overrides []string) []string {
	merged := slices.Clone(base)
	indexByKey := make(map[string]int, len(merged))
	for i, kv := range merged {
		if k, _, ok := strings.Cut(kv, "="); ok {
			indexByKey[k] = i
		}
	}
	for _, kv := range overrides {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if idx, exists := indexByKey[k]; exists {
			merged[idx] = kv
		} else {
			indexByKey[k] = len(merged)
			merged = append(merged, kv)
		}
	}
	return merged
}
