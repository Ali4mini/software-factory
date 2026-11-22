package pluginhost

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/pkg/stdcopy"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

type recordedDockerCreate struct {
	ID         string
	Config     *container.Config
	HostConfig *container.HostConfig
	NetConfig  *network.NetworkingConfig
	Name       string
}

type recordedDockerRemove struct {
	ID      string
	Options container.RemoveOptions
}

type fakePluginDocker struct {
	mu sync.Mutex

	createCalls  []recordedDockerCreate
	attachCalls  []container.AttachOptions
	startCalls   []string
	removeCalls  []recordedDockerRemove
	inspectCalls []string

	nextID         int
	createErr      error
	attachErr      error
	startErr       error
	removeErr      error
	inspectResp    container.InspectResponse
	inspectErr     error
	containerServe func(ctx context.Context, containerID string, stdin io.Reader, stdout io.Writer, stderr io.Writer)

	conns []net.Conn
}

func (f *fakePluginDocker) ContainerCreate(_ context.Context, cfg *container.Config, hostCfg *container.HostConfig, netCfg *network.NetworkingConfig, _ *ocispec.Platform, containerName string) (container.CreateResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.createErr != nil {
		return container.CreateResponse{}, f.createErr
	}
	f.nextID++
	id := fmt.Sprintf("plugin-ctr-%d", f.nextID)
	f.createCalls = append(f.createCalls, recordedDockerCreate{
		ID:         id,
		Config:     cfg,
		HostConfig: hostCfg,
		NetConfig:  netCfg,
		Name:       containerName,
	})
	return container.CreateResponse{ID: id}, nil
}

func (f *fakePluginDocker) ContainerAttach(_ context.Context, containerID string, options container.AttachOptions) (types.HijackedResponse, error) {
	f.mu.Lock()
	f.attachCalls = append(f.attachCalls, options)
	attachErr := f.attachErr
	serve := f.containerServe
	f.mu.Unlock()

	if attachErr != nil {
		return types.HijackedResponse{}, attachErr
	}

	clientConn, serverConn := net.Pipe()
	f.mu.Lock()
	f.conns = append(f.conns, clientConn, serverConn)
	f.mu.Unlock()

	go func() {
		defer func() { _ = serverConn.Close() }()
		if serve == nil {
			// Default handler: respond to plugin.manifest & plugin.health.
			serveDefaultStdioContainer(context.Background(), "test-plugin", "^1", Permissions{Filesystem: "none"}, serverConn, stdcopy.NewStdWriter(serverConn, stdcopy.Stdout), stdcopy.NewStdWriter(serverConn, stdcopy.Stderr))
			return
		}
		stdout := stdcopy.NewStdWriter(serverConn, stdcopy.Stdout)
		stderr := stdcopy.NewStdWriter(serverConn, stdcopy.Stderr)
		serve(context.Background(), containerID, serverConn, stdout, stderr)
	}()

	return types.NewHijackedResponse(clientConn, "application/vnd.docker.multiplexed-stream"), nil
}

func (f *fakePluginDocker) ContainerStart(_ context.Context, containerID string, _ container.StartOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startCalls = append(f.startCalls, containerID)
	return f.startErr
}

func (f *fakePluginDocker) ContainerRemove(_ context.Context, containerID string, options container.RemoveOptions) error {
	f.mu.Lock()
	f.removeCalls = append(f.removeCalls, recordedDockerRemove{
		ID:      containerID,
		Options: options,
	})
	conns := append([]net.Conn(nil), f.conns...)
	removeErr := f.removeErr
	f.mu.Unlock()

	for _, c := range conns {
		_ = c.Close()
	}
	return removeErr
}

func (f *fakePluginDocker) ContainerInspect(_ context.Context, containerID string) (container.InspectResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inspectCalls = append(f.inspectCalls, containerID)
	if f.inspectErr != nil {
		return container.InspectResponse{}, f.inspectErr
	}
	return f.inspectResp, nil
}

func (f *fakePluginDocker) ContainerLogs(_ context.Context, _ string, _ container.LogsOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}

func serveDefaultStdioContainer(_ context.Context, name, api string, perms Permissions, stdin io.Reader, stdout, stderr io.Writer) {
	scanner := bufio.NewScanner(stdin)
	scanner.Buffer(make([]byte, 64*1024), MaxRPCLineBytes)
	var writeMu sync.Mutex

	writeJSON := func(resp RPCResponse) {
		b, _ := json.Marshal(resp)
		writeMu.Lock()
		_, _ = stdout.Write(append(b, '\n'))
		writeMu.Unlock()
	}

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var req RPCRequest
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		switch req.Method {
		case MethodPluginManifest:
			raw, _ := json.Marshal(Manifest{
				Name:        name,
				Version:     "1.0.0",
				API:         api,
				Provides:    []Capability{{Kind: "tool"}},
				Permissions: perms,
				Hooks:       []string{"on_run_started"},
			})
			writeJSON(RPCResponse{JSONRPC: JSONRPCVersion, ID: req.ID, Result: raw})
		case MethodPluginHealth:
			_, _ = fmt.Fprintln(stderr, "plugin health probe ok")
			raw, _ := json.Marshal(HealthStatus{OK: true, Detail: "container ok"})
			writeJSON(RPCResponse{JSONRPC: JSONRPCVersion, ID: req.ID, Result: raw})
		case MethodHookEmit:
			raw, _ := json.Marshal(HookEmitResult{OK: true})
			writeJSON(RPCResponse{JSONRPC: JSONRPCVersion, ID: req.ID, Result: raw})
		default:
			writeJSON(RPCResponse{
				JSONRPC: JSONRPCVersion,
				ID:      req.ID,
				Error:   &RPCError{Code: ErrCodeMethodNotFound, Message: "unknown method"},
			})
		}
	}
}

func testDigest(hexChar string) string {
	return "sha256:" + strings.Repeat(hexChar, 64)
}

func TestDockerRunner_NetworkNoneWhenEmptyPermissions(t *testing.T) {
	t.Run("empty permissions.network sets HostConfig.NetworkMode=none", func(t *testing.T) {
		docker := &fakePluginDocker{}
		locked := config.LockedPlugin{
			Name:           "isolated-tool",
			Source:         "https://example.com/isolated.git",
			Version:        "1.0.0",
			Commit:         strings.Repeat("a", 40),
			ImageDigest:    testDigest("a"),
			ManifestSHA256: testDigest("b"),
			API:            "^1",
			GrantedPermissions: config.GrantedPermissions{
				Network:    nil,
				Filesystem: "none",
			},
		}

		tr, err := NewContainerTransport(docker, ContainerTransportConfig{
			Locked: locked,
			Image:  "ghcr.io/org/isolated-tool:1.0.0",
		})
		if err != nil {
			t.Fatalf("NewContainerTransport() error = %v", err)
		}
		t.Cleanup(func() { _ = tr.Close() })

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := tr.Start(ctx); err != nil {
			t.Fatalf("Start() error = %v", err)
		}

		if len(docker.createCalls) != 1 {
			t.Fatalf("expected 1 ContainerCreate call, got %d", len(docker.createCalls))
		}
		got := docker.createCalls[0]
		if got.HostConfig.NetworkMode != "none" {
			t.Fatalf("HostConfig.NetworkMode = %q, want %q", got.HostConfig.NetworkMode, "none")
		}
		if got.Config.Image != "ghcr.io/org/isolated-tool@"+locked.ImageDigest {
			t.Fatalf("Config.Image = %q, want digest-pinned image", got.Config.Image)
		}
	})

	t.Run("non-empty permissions.network attaches egress network and label", func(t *testing.T) {
		docker := &fakePluginDocker{}
		locked := config.LockedPlugin{
			Name:           "net-tool",
			Source:         "https://example.com/net.git",
			Version:        "1.0.0",
			Commit:         strings.Repeat("a", 40),
			ImageDigest:    testDigest("c"),
			ManifestSHA256: testDigest("d"),
			API:            "^1",
			GrantedPermissions: config.GrantedPermissions{
				Network:    []string{"API.GitHub.com", "registry.npmjs.org"},
				Filesystem: "none",
			},
		}

		tr, err := NewContainerTransport(docker, ContainerTransportConfig{
			Locked:        locked,
			EgressNetwork: "factory-egress",
		})
		if err != nil {
			t.Fatalf("NewContainerTransport() error = %v", err)
		}
		t.Cleanup(func() { _ = tr.Close() })

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := tr.Start(ctx); err != nil {
			t.Fatalf("Start() error = %v", err)
		}

		got := docker.createCalls[0]
		if got.HostConfig.NetworkMode != "factory-egress" {
			t.Fatalf("HostConfig.NetworkMode = %q, want %q", got.HostConfig.NetworkMode, "factory-egress")
		}
		if got.Config.Labels["factory.plugin.network"] != "api.github.com,registry.npmjs.org" {
			t.Fatalf("factory.plugin.network label = %q, want normalized hosts", got.Config.Labels["factory.plugin.network"])
		}
	})

	t.Run("non-empty permissions.network without EgressNetwork fails closed without creating container", func(t *testing.T) {
		docker := &fakePluginDocker{}
		locked := config.LockedPlugin{
			Name:           "net-no-egress",
			Source:         "https://example.com/net.git",
			Version:        "1.0.0",
			Commit:         strings.Repeat("a", 40),
			ImageDigest:    testDigest("e"),
			ManifestSHA256: testDigest("f"),
			API:            "^1",
			GrantedPermissions: config.GrantedPermissions{
				Network:    []string{"api.github.com"},
				Filesystem: "none",
			},
		}

		if _, err := NewContainerTransport(docker, ContainerTransportConfig{
			Locked: locked,
		}); err == nil {
			t.Fatal("expected error when network is non-empty and EgressNetwork is empty")
		}

		host := NewHost().SetDockerClient(docker)
		if err := host.RegisterExternal(locked, nil, ""); err == nil {
			t.Fatal("expected Host.RegisterExternal to fail closed without SetEgressNetwork")
		}

		if len(docker.createCalls) != 0 {
			t.Fatalf("expected 0 ContainerCreate calls on fail-closed network error, got %d", len(docker.createCalls))
		}
	})
}

func TestDockerRunner_InjectsOnlyDeclaredSecretsAndMountMode(t *testing.T) {
	t.Setenv("AMBIENT_HOST_SECRET", "must-never-leak")
	t.Setenv("FACTORY_HOST_TOKEN", "must-never-leak")

	workspace := t.TempDir()

	t.Run("injects only granted secrets and mounts run-workspace-ro", func(t *testing.T) {
		docker := &fakePluginDocker{}
		locked := config.LockedPlugin{
			Name:           "ro-reviewer",
			Source:         "https://example.com/ro.git",
			Version:        "1.0.0",
			Commit:         strings.Repeat("b", 40),
			ImageDigest:    testDigest("1"),
			ManifestSHA256: testDigest("2"),
			API:            "^1",
			GrantedPermissions: config.GrantedPermissions{
				Secrets:    []string{"REVIEW_API_KEY"},
				Filesystem: "run-workspace-ro",
			},
		}

		tr, err := NewContainerTransport(docker, ContainerTransportConfig{
			Locked: locked,
			ResolvedSecrets: map[string]string{
				"REVIEW_API_KEY":   "sk-allowed-123",
				"UNGRANTED_SECRET": "must-not-inject",
			},
			WorkspaceDir: workspace,
		})
		if err != nil {
			t.Fatalf("NewContainerTransport() error = %v", err)
		}
		t.Cleanup(func() { _ = tr.Close() })

		if err := tr.Start(context.Background()); err != nil {
			t.Fatalf("Start() error = %v", err)
		}

		got := docker.createCalls[0]
		wantEnv := []string{"REVIEW_API_KEY=sk-allowed-123"}
		if !reflect.DeepEqual(got.Config.Env, wantEnv) {
			t.Fatalf("Config.Env = %v, want %v", got.Config.Env, wantEnv)
		}
		wantBinds := []string{workspace + ":/workspace:ro"}
		if !reflect.DeepEqual(got.HostConfig.Binds, wantBinds) {
			t.Fatalf("HostConfig.Binds = %v, want %v", got.HostConfig.Binds, wantBinds)
		}
	})

	t.Run("mounts run-workspace-rw and none omits workspace mount", func(t *testing.T) {
		docker := &fakePluginDocker{}
		rwLocked := config.LockedPlugin{
			Name:           "rw-tool",
			Source:         "https://example.com/rw.git",
			Version:        "1.0.0",
			Commit:         strings.Repeat("c", 40),
			ImageDigest:    testDigest("3"),
			ManifestSHA256: testDigest("4"),
			API:            "^1",
			GrantedPermissions: config.GrantedPermissions{
				Filesystem: "run-workspace-rw",
			},
		}
		trRW, err := NewContainerTransport(docker, ContainerTransportConfig{
			Locked:       rwLocked,
			WorkspaceDir: workspace,
		})
		if err != nil {
			t.Fatalf("NewContainerTransport(rw) error = %v", err)
		}
		t.Cleanup(func() { _ = trRW.Close() })
		if err := trRW.Start(context.Background()); err != nil {
			t.Fatalf("Start(rw) error = %v", err)
		}
		if want := []string{workspace + ":/workspace:rw"}; !reflect.DeepEqual(docker.createCalls[0].HostConfig.Binds, want) {
			t.Fatalf("rw Binds = %v, want %v", docker.createCalls[0].HostConfig.Binds, want)
		}

		noneLocked := rwLocked
		noneLocked.Name = "none-tool"
		noneLocked.GrantedPermissions.Filesystem = "none"
		trNone, err := NewContainerTransport(docker, ContainerTransportConfig{
			Locked:       noneLocked,
			WorkspaceDir: workspace,
		})
		if err != nil {
			t.Fatalf("NewContainerTransport(none) error = %v", err)
		}
		t.Cleanup(func() { _ = trNone.Close() })
		if err := trNone.Start(context.Background()); err != nil {
			t.Fatalf("Start(none) error = %v", err)
		}
		if len(docker.createCalls[1].HostConfig.Binds) != 0 {
			t.Fatalf("none Binds = %v, want empty", docker.createCalls[1].HostConfig.Binds)
		}
	})

	t.Run("missing required secret fails loudly", func(t *testing.T) {
		docker := &fakePluginDocker{}
		locked := config.LockedPlugin{
			Name:           "needs-secret",
			Source:         "https://example.com/s.git",
			Version:        "1.0.0",
			Commit:         strings.Repeat("d", 40),
			ImageDigest:    testDigest("5"),
			ManifestSHA256: testDigest("6"),
			API:            "^1",
			GrantedPermissions: config.GrantedPermissions{
				Secrets:    []string{"MISSING_SECRET"},
				Filesystem: "none",
			},
		}
		if _, err := NewContainerTransport(docker, ContainerTransportConfig{
			Locked:          locked,
			ResolvedSecrets: map[string]string{},
		}); err == nil {
			t.Fatal("expected error when granted secret is missing from resolvedSecrets")
		}
	})
}

func TestDockerRunner_CleansUpContainerOnTimeoutOrClose(t *testing.T) {
	t.Run("RPC timeout cancels and calls ContainerRemove(Force: true, RemoveVolumes: true)", func(t *testing.T) {
		docker := &fakePluginDocker{
			containerServe: func(ctx context.Context, _ string, stdin io.Reader, _, _ io.Writer) {
				// Read request and intentionally never reply so RPC times out.
				buf := make([]byte, 4096)
				for {
					if _, err := stdin.Read(buf); err != nil {
						return
					}
				}
			},
		}
		locked := config.LockedPlugin{
			Name:           "slow-plugin",
			Source:         "https://example.com/slow.git",
			Version:        "1.0.0",
			Commit:         strings.Repeat("e", 40),
			ImageDigest:    testDigest("7"),
			ManifestSHA256: testDigest("8"),
			API:            "^1",
			GrantedPermissions: config.GrantedPermissions{
				Filesystem: "none",
			},
		}

		tr, err := NewContainerTransport(docker, ContainerTransportConfig{
			Locked: locked,
		})
		if err != nil {
			t.Fatalf("NewContainerTransport() error = %v", err)
		}
		defer func() { _ = tr.Close() }()

		if err := tr.Start(context.Background()); err != nil {
			t.Fatalf("Start() error = %v", err)
		}

		callCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		_, err = tr.Call(callCtx, RPCRequest{
			JSONRPC: JSONRPCVersion,
			ID:      1,
			Method:  MethodPluginHealth,
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Call() error = %v, want context.DeadlineExceeded", err)
		}

		docker.mu.Lock()
		removes := append([]recordedDockerRemove(nil), docker.removeCalls...)
		docker.mu.Unlock()
		if len(removes) != 1 {
			t.Fatalf("expected 1 ContainerRemove call immediately after timeout, got %d", len(removes))
		}
		if !removes[0].Options.Force || !removes[0].Options.RemoveVolumes {
			t.Fatalf("ContainerRemove options = %+v, want Force=true RemoveVolumes=true", removes[0].Options)
		}
	})

	t.Run("Close removes container and demultiplexes stdout/stderr cleanly", func(t *testing.T) {
		var logBuf bytes.Buffer
		var logMu sync.Mutex
		logger := slog.New(slog.NewTextHandler(&syncWriter{w: &logBuf, mu: &logMu}, nil))

		docker := &fakePluginDocker{}
		locked := config.LockedPlugin{
			Name:           "test-plugin",
			Source:         "https://example.com/ok.git",
			Version:        "1.0.0",
			Commit:         strings.Repeat("f", 40),
			ImageDigest:    testDigest("9"),
			ManifestSHA256: testDigest("a"),
			API:            "^1",
			GrantedPermissions: config.GrantedPermissions{
				Filesystem: "none",
			},
		}

		tr, err := NewContainerTransport(docker, ContainerTransportConfig{
			Locked: locked,
			Logger: logger,
		})
		if err != nil {
			t.Fatalf("NewContainerTransport() error = %v", err)
		}

		if err := tr.Start(context.Background()); err != nil {
			t.Fatalf("Start() error = %v", err)
		}

		resp, err := tr.Call(context.Background(), RPCRequest{
			JSONRPC: JSONRPCVersion,
			ID:      1,
			Method:  MethodPluginHealth,
		})
		if err != nil {
			t.Fatalf("Call(plugin.health) error = %v", err)
		}
		var hs HealthStatus
		if err := json.Unmarshal(resp.Result, &hs); err != nil || !hs.OK {
			t.Fatalf("unexpected health response: err=%v hs=%+v", err, hs)
		}

		if err := tr.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
		// Idempotent second Close should not call ContainerRemove again.
		if err := tr.Close(); err != nil {
			t.Fatalf("second Close() error = %v", err)
		}

		docker.mu.Lock()
		removes := append([]recordedDockerRemove(nil), docker.removeCalls...)
		attachOpts := append([]container.AttachOptions(nil), docker.attachCalls...)
		docker.mu.Unlock()

		if len(attachOpts) != 1 || !attachOpts[0].Stdin || !attachOpts[0].Stdout || !attachOpts[0].Stderr || !attachOpts[0].Stream {
			t.Fatalf("unexpected ContainerAttach options: %+v", attachOpts)
		}
		if len(removes) != 1 || !removes[0].Options.Force || !removes[0].Options.RemoveVolumes {
			t.Fatalf("unexpected ContainerRemove calls: %+v", removes)
		}

		logMu.Lock()
		logs := logBuf.String()
		logMu.Unlock()
		if !strings.Contains(logs, "plugin health probe ok") {
			t.Fatalf("expected stderr line forwarded to slog, got:\n%s", logs)
		}
	})

	t.Run("container crash cleans up container promptly", func(t *testing.T) {
		docker := &fakePluginDocker{
			containerServe: func(_ context.Context, _ string, stdin io.Reader, _, stderr io.Writer) {
				_, _ = fmt.Fprintln(stderr, "boom before response")
				buf := make([]byte, 512)
				_, _ = stdin.Read(buf)
				// Return immediately to close stream (simulate crash).
			},
		}
		locked := config.LockedPlugin{
			Name:           "crash-plugin",
			Source:         "https://example.com/crash.git",
			Version:        "1.0.0",
			Commit:         strings.Repeat("1", 40),
			ImageDigest:    testDigest("b"),
			ManifestSHA256: testDigest("c"),
			API:            "^1",
			GrantedPermissions: config.GrantedPermissions{
				Filesystem: "none",
			},
		}
		tr, err := NewContainerTransport(docker, ContainerTransportConfig{Locked: locked})
		if err != nil {
			t.Fatalf("NewContainerTransport() error = %v", err)
		}
		defer func() { _ = tr.Close() }()

		if err := tr.Start(context.Background()); err != nil {
			t.Fatalf("Start() error = %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, err = tr.Call(ctx, RPCRequest{JSONRPC: JSONRPCVersion, ID: 1, Method: MethodPluginHealth})
		if err == nil {
			t.Fatal("expected Call() error when container crashes")
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Call() hung until deadline on crash: %v", err)
		}

		docker.mu.Lock()
		removes := len(docker.removeCalls)
		docker.mu.Unlock()
		if removes != 1 {
			t.Fatalf("expected ContainerRemove on crash, got %d", removes)
		}
	})
}

func TestDockerRunner_HTTPProtocolAndLabelsAndResourceCaps(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rpc" || r.Method != http.MethodPost {
			http.Error(w, "bad path or method", http.StatusNotFound)
			return
		}
		var req RPCRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Method == "test.slow" {
			select {
			case <-time.After(300 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
		raw, _ := json.Marshal(HealthStatus{OK: true, Detail: "http ready"})
		_ = json.NewEncoder(w).Encode(RPCResponse{
			JSONRPC: JSONRPCVersion,
			ID:      req.ID,
			Result:  raw,
		})
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}

	docker := &fakePluginDocker{
		inspectResp: container.InspectResponse{
			NetworkSettings: &container.NetworkSettings{
				Networks: map[string]*network.EndpointSettings{
					"factory-egress": {IPAddress: host},
				},
			},
		},
	}

	locked := config.LockedPlugin{
		Name:           "http-plugin",
		Source:         "https://example.com/http.git",
		Version:        "1.2.0",
		Commit:         strings.Repeat("2", 40),
		ImageDigest:    testDigest("d"),
		ManifestSHA256: testDigest("e"),
		API:            "^1",
		GrantedPermissions: config.GrantedPermissions{
			Network:    []string{"api.example.com"},
			Filesystem: "none",
		},
	}

	tr, err := NewContainerTransport(docker, ContainerTransportConfig{
		Locked:        locked,
		Image:         "ghcr.io/org/http-plugin:latest",
		Protocol:      "http",
		EgressNetwork: "factory-egress",
		HTTPPort:      port,
		CPULimit:      "1.5",
		MemoryLimit:   "256m",
	})
	if err != nil {
		t.Fatalf("NewContainerTransport(http) error = %v", err)
	}
	defer func() { _ = tr.Close() }()

	if err := tr.Start(context.Background()); err != nil {
		t.Fatalf("Start(http) error = %v", err)
	}

	create := docker.createCalls[0]
	if create.HostConfig.Resources.NanoCPUs != 1_500_000_000 {
		t.Fatalf("NanoCPUs = %d, want 1500000000", create.HostConfig.Resources.NanoCPUs)
	}
	if create.HostConfig.Resources.Memory != 256*1024*1024 {
		t.Fatalf("Memory = %d, want %d", create.HostConfig.Resources.Memory, 256*1024*1024)
	}
	if create.Config.Labels["factory.plugin"] != "http-plugin" || create.Config.Labels["factory.plugin.digest"] != locked.ImageDigest {
		t.Fatalf("unexpected container labels: %+v", create.Config.Labels)
	}
	if create.Config.Image != "ghcr.io/org/http-plugin@"+locked.ImageDigest {
		t.Fatalf("Config.Image = %q, want digest-pinned ref", create.Config.Image)
	}

	resp, err := tr.Call(context.Background(), RPCRequest{
		JSONRPC: JSONRPCVersion,
		ID:      10,
		Method:  MethodPluginHealth,
	})
	if err != nil {
		t.Fatalf("Call(http health) error = %v", err)
	}
	var hs HealthStatus
	if err := json.Unmarshal(resp.Result, &hs); err != nil || !hs.OK || hs.Detail != "http ready" {
		t.Fatalf("unexpected http health: err=%v hs=%+v", err, hs)
	}

	// Timeout over HTTP also cleans up container.
	toCtx, toCancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer toCancel()
	if _, err := tr.Call(toCtx, RPCRequest{JSONRPC: JSONRPCVersion, ID: 11, Method: "test.slow"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded on slow HTTP RPC, got %v", err)
	}
	docker.mu.Lock()
	removes := len(docker.removeCalls)
	docker.mu.Unlock()
	if removes != 1 {
		t.Fatalf("expected ContainerRemove after HTTP timeout, got %d", removes)
	}
}

func TestDockerRunner_HTTPReadinessWaitAndTimeout(t *testing.T) {
	t.Run("waits through transient errors until HTTP server is ready", func(t *testing.T) {
		var attempts sync.Mutex
		count := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Lock()
			count++
			cur := count
			attempts.Unlock()

			if cur <= 2 {
				http.Error(w, "starting up", http.StatusServiceUnavailable)
				return
			}
			var req RPCRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			raw, _ := json.Marshal(HealthStatus{OK: true, Detail: "ready after retry"})
			_ = json.NewEncoder(w).Encode(RPCResponse{
				JSONRPC: JSONRPCVersion,
				ID:      req.ID,
				Result:  raw,
			})
		}))
		defer srv.Close()

		docker := &fakePluginDocker{}
		locked := config.LockedPlugin{
			Name:           "http-retry-plugin",
			Source:         "https://example.com/http-retry.git",
			Version:        "1.0.0",
			Commit:         strings.Repeat("3", 40),
			ImageDigest:    testDigest("1"),
			ManifestSHA256: testDigest("2"),
			API:            "^1",
			GrantedPermissions: config.GrantedPermissions{
				Filesystem: "none",
			},
		}

		tr, err := NewContainerTransport(docker, ContainerTransportConfig{
			Locked:            locked,
			Protocol:          "http",
			HTTPEndpoint:      srv.URL,
			HTTPReadyTimeout:  2 * time.Second,
			HTTPReadyInterval: 10 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewContainerTransport() error = %v", err)
		}
		defer func() { _ = tr.Close() }()

		if err := tr.Start(context.Background()); err != nil {
			t.Fatalf("Start() error = %v, want readiness wait to succeed after transient 503s", err)
		}

		attempts.Lock()
		gotAttempts := count
		attempts.Unlock()
		if gotAttempts < 3 {
			t.Fatalf("expected >= 3 HTTP readiness attempts, got %d", gotAttempts)
		}

		resp, err := tr.Call(context.Background(), RPCRequest{JSONRPC: JSONRPCVersion, ID: 1, Method: MethodPluginHealth})
		if err != nil {
			t.Fatalf("Call() after Start() error = %v", err)
		}
		var hs HealthStatus
		if err := json.Unmarshal(resp.Result, &hs); err != nil || !hs.OK {
			t.Fatalf("unexpected health after retry: err=%v hs=%+v", err, hs)
		}
	})

	t.Run("removes container if HTTP readiness times out", func(t *testing.T) {
		// Reserve an unused local port and close listener immediately so connections are refused.
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()

		docker := &fakePluginDocker{}
		locked := config.LockedPlugin{
			Name:           "http-unready-plugin",
			Source:         "https://example.com/http-unready.git",
			Version:        "1.0.0",
			Commit:         strings.Repeat("4", 40),
			ImageDigest:    testDigest("3"),
			ManifestSHA256: testDigest("4"),
			API:            "^1",
			GrantedPermissions: config.GrantedPermissions{
				Filesystem: "none",
			},
		}

		tr, err := NewContainerTransport(docker, ContainerTransportConfig{
			Locked:            locked,
			Protocol:          "http",
			HTTPEndpoint:      "http://" + addr + "/rpc",
			HTTPReadyTimeout:  60 * time.Millisecond,
			HTTPReadyInterval: 10 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewContainerTransport() error = %v", err)
		}
		defer func() { _ = tr.Close() }()

		err = tr.Start(context.Background())
		if err == nil {
			t.Fatal("expected Start() error when HTTP endpoint never becomes ready")
		}

		docker.mu.Lock()
		removes := append([]recordedDockerRemove(nil), docker.removeCalls...)
		docker.mu.Unlock()
		if len(removes) != 1 || !removes[0].Options.Force || !removes[0].Options.RemoveVolumes {
			t.Fatalf("expected ContainerRemove(Force:true, RemoveVolumes:true) on readiness timeout, got %+v", removes)
		}
	})
}

func TestHost_RegisterExternal_VerifiesLockAndLiveManifestPermissions(t *testing.T) {
	t.Run("valid external plugin starts, indexes capabilities/hooks, calls RPC, and cleans up on Close", func(t *testing.T) {
		docker := &fakePluginDocker{
			containerServe: func(ctx context.Context, _ string, stdin io.Reader, stdout, stderr io.Writer) {
				serveDefaultStdioContainer(ctx, "ext-tool", "^1", Permissions{
					Network:    []string{"api.github.com"},
					Secrets:    []string{"TOOL_TOKEN"},
					Filesystem: "run-workspace-ro",
				}, stdin, stdout, stderr)
			},
		}

		locked := config.LockedPlugin{
			Name:           "ext-tool",
			Source:         "https://github.com/org/ext-tool.git",
			Version:        "1.0.0",
			Commit:         strings.Repeat("a", 40),
			ImageDigest:    testDigest("a"),
			ManifestSHA256: testDigest("b"),
			API:            "^1",
			GrantedPermissions: config.GrantedPermissions{
				Network:    []string{"api.github.com"},
				Secrets:    []string{"TOOL_TOKEN"},
				Filesystem: "run-workspace-ro",
			},
		}

		host := NewHost().SetDockerClient(docker).SetEgressNetwork("factory-egress")
		t.Cleanup(func() { _ = host.Close() })

		if err := host.RegisterExternal(locked, map[string]string{"TOOL_TOKEN": "tok-1"}, t.TempDir()); err != nil {
			t.Fatalf("RegisterExternal() error = %v", err)
		}

		if err := host.Start(context.Background()); err != nil {
			t.Fatalf("Host.Start() error = %v", err)
		}

		if got := host.PluginsWithCapability("tool"); !reflect.DeepEqual(got, []string{"ext-tool"}) {
			t.Fatalf("PluginsWithCapability(tool) = %v, want [ext-tool]", got)
		}
		if err := host.EmitHook(context.Background(), "on_run_started", map[string]any{"run_id": "r1"}); err != nil {
			t.Fatalf("EmitHook() error = %v", err)
		}
		health := host.Health(context.Background())
		if !health["ext-tool"].OK {
			t.Fatalf("expected ext-tool healthy, got %+v", health["ext-tool"])
		}

		if err := host.Close(); err != nil {
			t.Fatalf("Host.Close() error = %v", err)
		}

		docker.mu.Lock()
		removes := len(docker.removeCalls)
		docker.mu.Unlock()
		if removes != 1 {
			t.Fatalf("expected container removed on Host.Close(), got %d removes", removes)
		}
	})

	t.Run("container returning ungranted permissions in live plugin.manifest fails Start and removes container", func(t *testing.T) {
		docker := &fakePluginDocker{
			containerServe: func(ctx context.Context, _ string, stdin io.Reader, stdout, stderr io.Writer) {
				// Live manifest attempts to escalate filesystem from ro -> rw!
				serveDefaultStdioContainer(ctx, "lying-plugin", "^1", Permissions{
					Filesystem: "run-workspace-rw",
				}, stdin, stdout, stderr)
			},
		}

		locked := config.LockedPlugin{
			Name:           "lying-plugin",
			Source:         "https://github.com/org/lying.git",
			Version:        "1.0.0",
			Commit:         strings.Repeat("b", 40),
			ImageDigest:    testDigest("c"),
			ManifestSHA256: testDigest("d"),
			API:            "^1",
			GrantedPermissions: config.GrantedPermissions{
				Filesystem: "run-workspace-ro",
			},
		}

		host := NewHost().SetDockerClient(docker).SetEgressNetwork("factory-egress")
		t.Cleanup(func() { _ = host.Close() })

		if err := host.RegisterExternal(locked, nil, t.TempDir()); err != nil {
			t.Fatalf("RegisterExternal() error = %v", err)
		}
		err := host.Start(context.Background())
		if err == nil {
			t.Fatal("expected Host.Start() to fail when live manifest escalates permissions")
		}

		docker.mu.Lock()
		removes := len(docker.removeCalls)
		docker.mu.Unlock()
		if removes != 1 {
			t.Fatalf("expected container removed when Start rejects live manifest, got %d removes", removes)
		}
	})

	t.Run("tampered rawManifest rejected by VerifyAgainstLock before container creation", func(t *testing.T) {
		rawManifest := []byte("name: lock-checked\nversion: 1.0.0\napi: ^1\nprovides:\n  - kind: tool\n")
		sum := sha256.Sum256(rawManifest)
		locked := config.LockedPlugin{
			Name:           "lock-checked",
			Source:         "https://github.com/org/lock-checked.git",
			Version:        "1.0.0",
			Commit:         strings.Repeat("c", 40),
			ImageDigest:    testDigest("e"),
			ManifestSHA256: fmt.Sprintf("sha256:%x", sum),
			API:            "^1",
			GrantedPermissions: config.GrantedPermissions{
				Filesystem: "none",
			},
		}

		docker := &fakePluginDocker{}
		host := NewHost().SetDockerClient(docker)
		tampered := append(append([]byte(nil), rawManifest...), []byte("# tampered\n")...)
		err := host.RegisterExternalWithOptions(locked, ExternalPluginOptions{
			RawManifest: tampered,
		})
		if err == nil {
			t.Fatal("expected VerifyAgainstLock failure on tampered rawManifest")
		}
		if len(docker.createCalls) != 0 {
			t.Fatalf("expected 0 ContainerCreate calls on tampered manifest, got %d", len(docker.createCalls))
		}
	})
}
