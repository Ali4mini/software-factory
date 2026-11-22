package pluginhost

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestHelperProcess runs inside a subprocess when GO_WANT_HELPER_PROCESS=1 to
// simulate a built-in stdio JSON-RPC 2.0 plugin.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}

	mode := os.Getenv("PLUGIN_TEST_MODE")
	apiVersion := os.Getenv("PLUGIN_TEST_API")
	if _, ok := os.LookupEnv("PLUGIN_TEST_API"); !ok {
		apiVersion = "^1"
	}
	pluginName := os.Getenv("PLUGIN_TEST_NAME")
	if pluginName == "" {
		pluginName = "helper"
	}

	var recordedHooks []string
	var mu sync.Mutex

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	writeResp := func(resp RPCResponse) {
		b, err := json.Marshal(resp)
		if err != nil {
			os.Exit(2)
		}
		mu.Lock()
		_, _ = os.Stdout.Write(append(b, '\n'))
		mu.Unlock()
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
		case "plugin.manifest":
			var provides []Capability
			var hooks []string
			switch mode {
			case "multi":
				provides = []Capability{
					{Kind: "source"},
					{Kind: "sink"},
				}
				hooks = []string{"on_run_started", "on_step_finished"}
			case "widget":
				provides = []Capability{
					{Kind: "widget", Role: "metrics"},
				}
				hooks = []string{"on_pr_opened"}
			default:
				provides = []Capability{{Kind: "source"}}
			}
			m := Manifest{
				Name:     pluginName,
				Version:  "1.0.0",
				API:      apiVersion,
				Provides: provides,
				Permissions: Permissions{
					Network:    []string{"api.github.com"},
					Secrets:    []string{"FACTORY_GITHUB_TOKEN"},
					Filesystem: "none",
				},
				Hooks: hooks,
			}
			raw, _ := json.Marshal(m)
			writeResp(RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: raw})

		case "plugin.health":
			raw, _ := json.Marshal(HealthStatus{OK: true, Detail: "ready"})
			writeResp(RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: raw})

		case "source.poll":
			if mode == "noise-before-reply" {
				_, _ = fmt.Fprintln(os.Stdout, "non-json stdout debug noise")
			}
			var params struct {
				PayloadSize int `json:"payload_size"`
			}
			if b, err := json.Marshal(req.Params); err == nil {
				_ = json.Unmarshal(b, &params)
			}
			blob := "ok"
			if params.PayloadSize > 0 {
				blob = strings.Repeat("x", params.PayloadSize)
			}
			raw, _ := json.Marshal(map[string]any{
				"etag":   "W/\"123\"",
				"cursor": "c1",
				"blob":   blob,
			})
			writeResp(RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: raw})

		case "hook.emit":
			var params struct {
				Hook  string `json:"hook"`
				Event any    `json:"event"`
			}
			if b, err := json.Marshal(req.Params); err == nil {
				_ = json.Unmarshal(b, &params)
			}
			mu.Lock()
			recordedHooks = append(recordedHooks, params.Hook)
			mu.Unlock()
			raw, _ := json.Marshal(map[string]any{"ok": true})
			writeResp(RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: raw})

		case "test.recorded_hooks":
			mu.Lock()
			cp := append([]string(nil), recordedHooks...)
			mu.Unlock()
			raw, _ := json.Marshal(map[string]any{"hooks": cp})
			writeResp(RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: raw})

		case "test.crash":
			_, _ = fmt.Fprintln(os.Stderr, "fatal error: simulated panic before reply")
			_, _ = fmt.Fprintln(os.Stderr, "stack trace line 2")
			os.Exit(1)

		case "test.slow":
			go func(id any) {
				time.Sleep(300 * time.Millisecond)
				raw, _ := json.Marshal(map[string]any{"ok": true})
				writeResp(RPCResponse{JSONRPC: "2.0", ID: id, Result: raw})
			}(req.ID)

		case "test.out_of_order":
			var p struct {
				DelayMS int    `json:"delay_ms"`
				Tag     string `json:"tag"`
			}
			if b, err := json.Marshal(req.Params); err == nil {
				_ = json.Unmarshal(b, &p)
			}
			go func(id any, delay int, tag string) {
				if delay > 0 {
					time.Sleep(time.Duration(delay) * time.Millisecond)
				}
				raw, _ := json.Marshal(map[string]any{"tag": tag})
				writeResp(RPCResponse{JSONRPC: "2.0", ID: id, Result: raw})
			}(req.ID, p.DelayMS, p.Tag)

		default:
			writeResp(RPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error: &RPCError{
					Code:    ErrCodeMethodNotFound,
					Message: "method not found: " + req.Method,
				},
			})
		}
	}

	os.Exit(0)
}

func writeHelperPluginWrapper(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-plugin.sh")
	script := fmt.Sprintf("#!/bin/sh\nexec %q -test.run=^TestHelperProcess$ \"$@\"\n", os.Args[0])
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write helper wrapper: %v", err)
	}
	return bin
}

func helperEnv(name, mode, api string) []string {
	return []string{
		"GO_WANT_HELPER_PROCESS=1",
		"PLUGIN_TEST_NAME=" + name,
		"PLUGIN_TEST_MODE=" + mode,
		"PLUGIN_TEST_API=" + api,
	}
}

func TestCheckAPIv1(t *testing.T) {
	valid := []string{"^1", "1", "1.x", "^1.x", "1.0", "^1.0.0", "1.2.3"}
	for _, v := range valid {
		if err := CheckAPIv1(v); err != nil {
			t.Errorf("CheckAPIv1(%q) unexpected error: %v", v, err)
		}
	}

	invalid := []string{"", " ", "^2", "2", "2.x", "^10", "10", "0", "^0", "1.", "v1", "~1", "1.foo"}
	for _, v := range invalid {
		if err := CheckAPIv1(v); err == nil {
			t.Errorf("CheckAPIv1(%q) expected error, got nil", v)
		}
	}
}

func TestHost_HandshakeAndMultiCapabilityDispatch(t *testing.T) {
	wrapper := writeHelperPluginWrapper(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	host := NewHost()
	t.Cleanup(func() { _ = host.Close() })

	host.RegisterBuiltin("github", wrapper, helperEnv("github", "multi", "^1"))
	host.RegisterBuiltin("metrics", wrapper, helperEnv("metrics", "widget", "1.x"))

	if err := host.Start(ctx); err != nil {
		t.Fatalf("Start() error = %v", err)
	}

	// Verify multi-capability indexing.
	if got := host.PluginsWithCapability("source"); !reflect.DeepEqual(got, []string{"github"}) {
		t.Fatalf("PluginsWithCapability(source) = %v, want [github]", got)
	}
	if got := host.PluginsWithCapability("sink"); !reflect.DeepEqual(got, []string{"github"}) {
		t.Fatalf("PluginsWithCapability(sink) = %v, want [github]", got)
	}
	if got := host.PluginsWithCapability("widget"); !reflect.DeepEqual(got, []string{"metrics"}) {
		t.Fatalf("PluginsWithCapability(widget) = %v, want [metrics]", got)
	}
	if got := host.PluginsWithCapability("gate"); len(got) != 0 {
		t.Fatalf("PluginsWithCapability(gate) = %v, want empty", got)
	}

	// Verify typed RPC call and large payload (> 64 KiB default scanner limit, within 4 MiB buffer).
	var pollOut struct {
		ETag   string `json:"etag"`
		Cursor string `json:"cursor"`
		Blob   string `json:"blob"`
	}
	const bigSize = 256 * 1024
	if err := host.Call(ctx, "github", "source.poll", map[string]any{"payload_size": bigSize}, &pollOut); err != nil {
		t.Fatalf("Call(source.poll) error = %v", err)
	}
	if pollOut.ETag != `W/"123"` || pollOut.Cursor != "c1" || len(pollOut.Blob) != bigSize {
		t.Fatalf("unexpected pollOut: etag=%q cursor=%q blobLen=%d", pollOut.ETag, pollOut.Cursor, len(pollOut.Blob))
	}

	// Verify manifest permissions & capability role retained.
	m, ok := host.Manifest("metrics")
	if !ok || len(m.Provides) != 1 || m.Provides[0].Role != "metrics" {
		t.Fatalf("unexpected metrics manifest: ok=%v manifest=%+v", ok, m)
	}
	if ghManifest, ok := host.Manifest("github"); !ok || ghManifest.Permissions.Filesystem != "none" || len(ghManifest.Permissions.Secrets) != 1 {
		t.Fatalf("unexpected github manifest permissions: ok=%v manifest=%+v", ok, ghManifest)
	}

	// Verify EmitHook routes only to plugins declaring that hook.
	if err := host.EmitHook(ctx, "on_run_started", map[string]any{"run_id": "run-1"}); err != nil {
		t.Fatalf("EmitHook(on_run_started) error = %v", err)
	}

	var ghHooks, metricsHooks struct {
		Hooks []string `json:"hooks"`
	}
	if err := host.Call(ctx, "github", "test.recorded_hooks", nil, &ghHooks); err != nil {
		t.Fatalf("github test.recorded_hooks error = %v", err)
	}
	if err := host.Call(ctx, "metrics", "test.recorded_hooks", nil, &metricsHooks); err != nil {
		t.Fatalf("metrics test.recorded_hooks error = %v", err)
	}
	if !reflect.DeepEqual(ghHooks.Hooks, []string{"on_run_started"}) {
		t.Fatalf("github hooks = %v, want [on_run_started]", ghHooks.Hooks)
	}
	if len(metricsHooks.Hooks) != 0 {
		t.Fatalf("metrics hooks = %v, want empty (did not subscribe to on_run_started)", metricsHooks.Hooks)
	}

	// Verify Health reports both healthy.
	health := host.Health(ctx)
	if !health["github"].OK || !health["metrics"].OK {
		t.Fatalf("unexpected health map: %+v", health)
	}

	if err := host.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

func TestHost_RejectsIncompatibleAPIMajor(t *testing.T) {
	wrapper := writeHelperPluginWrapper(t)

	for _, badAPI := range []string{"^2", "2", ""} {
		t.Run("api="+badAPI, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			host := NewHost()
			t.Cleanup(func() { _ = host.Close() })

			host.RegisterBuiltin("good", wrapper, helperEnv("good", "multi", "^1"))
			host.RegisterBuiltin("bad", wrapper, helperEnv("bad", "multi", badAPI))

			err := host.Start(ctx)
			if err == nil {
				t.Fatalf("Start() succeeded for incompatible api=%q, want error", badAPI)
			}
			if !strings.Contains(err.Error(), "bad") {
				t.Fatalf("Start() error %q does not identify offending plugin 'bad'", err.Error())
			}
		})
	}
}

func TestHost_HandlesPluginCrashAndStderrIsolation(t *testing.T) {
	wrapper := writeHelperPluginWrapper(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var logBuf bytes.Buffer
	var logMu sync.Mutex
	logger := slog.New(slog.NewTextHandler(&syncWriter{w: &logBuf, mu: &logMu}, &slog.HandlerOptions{Level: slog.LevelDebug}))

	host := NewHost().WithLogger(logger)
	t.Cleanup(func() { _ = host.Close() })

	host.RegisterBuiltin("crasher", wrapper, helperEnv("crasher", "multi", "^1"))
	if err := host.Start(ctx); err != nil {
		t.Fatalf("Start() error = %v", err)
	}

	callCtx, callCancel := context.WithTimeout(ctx, 2*time.Second)
	defer callCancel()

	var out map[string]any
	err := host.Call(callCtx, "crasher", "test.crash", map[string]any{}, &out)
	if err == nil {
		t.Fatal("Call(test.crash) expected error, got nil")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Call(test.crash) hung until deadline instead of returning promptly on EOF: %v", err)
	}

	// Health should report unhealthy without deadlocking.
	health := host.Health(callCtx)
	if health["crasher"].OK {
		t.Fatalf("expected crasher health OK=false after crash, got %+v", health["crasher"])
	}

	// Close to ensure stderr goroutine drains completely before reading logBuf.
	_ = host.Close()

	logMu.Lock()
	logs := logBuf.String()
	logMu.Unlock()
	if !strings.Contains(logs, "simulated panic before reply") || !strings.Contains(logs, "crasher") {
		t.Fatalf("expected stderr log captured via slog with plugin name, got:\n%s", logs)
	}
}

func TestHost_NoiseTimeoutAndConcurrentCorrelation(t *testing.T) {
	wrapper := writeHelperPluginWrapper(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var logBuf bytes.Buffer
	var logMu sync.Mutex
	logger := slog.New(slog.NewTextHandler(&syncWriter{w: &logBuf, mu: &logMu}, nil))

	host := NewHost().WithLogger(logger)
	t.Cleanup(func() { _ = host.Close() })

	host.RegisterBuiltin("noisy", wrapper, helperEnv("noisy", "noise-before-reply", "^1.x"))
	if err := host.Start(ctx); err != nil {
		t.Fatalf("Start() error = %v", err)
	}

	// Non-JSON stdout noise before valid response should not break the call.
	var pollOut map[string]any
	if err := host.Call(ctx, "noisy", "source.poll", nil, &pollOut); err != nil {
		t.Fatalf("Call(source.poll) with stdout noise error = %v", err)
	}
	if pollOut["cursor"] != "c1" {
		t.Fatalf("unexpected pollOut: %+v", pollOut)
	}

	// JSON-RPC error code preserved in *RPCError.
	err := host.Call(ctx, "noisy", "no.such.method", nil, nil)
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != ErrCodeMethodNotFound {
		t.Fatalf("expected *RPCError with code %d, got %v", ErrCodeMethodNotFound, err)
	}

	// Context deadline respected on slow RPC.
	slowCtx, slowCancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer slowCancel()
	if err := host.Call(slowCtx, "noisy", "test.slow", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded on slow RPC, got %v", err)
	}

	// Concurrent calls returning out-of-order match by request ID cleanly.
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		var out struct {
			Tag string `json:"tag"`
		}
		if err := host.Call(ctx, "noisy", "test.out_of_order", map[string]any{"delay_ms": 80, "tag": "slow"}, &out); err != nil {
			errs <- err
			return
		}
		if out.Tag != "slow" {
			errs <- fmt.Errorf("got tag %q, want slow", out.Tag)
		}
	}()
	go func() {
		defer wg.Done()
		var out struct {
			Tag string `json:"tag"`
		}
		if err := host.Call(ctx, "noisy", "test.out_of_order", map[string]any{"delay_ms": 0, "tag": "fast"}, &out); err != nil {
			errs <- err
			return
		}
		if out.Tag != "fast" {
			errs <- fmt.Errorf("got tag %q, want fast", out.Tag)
		}
	}()
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
}

type syncWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

type fakeTransport struct {
	started bool
	closed  bool
	handler func(req RPCRequest) (RPCResponse, error)
}

func (f *fakeTransport) Start(ctx context.Context) error {
	f.started = true
	return nil
}

func (f *fakeTransport) Call(ctx context.Context, req RPCRequest) (RPCResponse, error) {
	return f.handler(req)
}

func (f *fakeTransport) Close() error {
	f.closed = true
	return nil
}

func TestHost_RegisterTransportAndValidationErrors(t *testing.T) {
	ctx := context.Background()
	host := NewHost()

	// Pre-start call fails cleanly.
	if err := host.Call(ctx, "container-plugin", "plugin.health", nil, nil); err == nil {
		t.Fatal("expected error calling unknown plugin before Start")
	}

	ft := &fakeTransport{
		handler: func(req RPCRequest) (RPCResponse, error) {
			switch req.Method {
			case MethodPluginManifest:
				raw, _ := json.Marshal(Manifest{
					Name:     "container-plugin",
					Version:  "0.2.0",
					API:      "^1",
					Provides: []Capability{{Kind: "gate"}, {Kind: "gate"}}, // duplicate kind deduplicated
					Hooks:    []string{"on_step_finished", "on_step_finished"},
				})
				return RPCResponse{JSONRPC: JSONRPCVersion, ID: req.ID, Result: raw}, nil
			case MethodPluginHealth:
				raw, _ := json.Marshal(HealthStatus{OK: true, Detail: "container healthy"})
				return RPCResponse{JSONRPC: JSONRPCVersion, ID: req.ID, Result: raw}, nil
			case MethodHookEmit:
				raw, _ := json.Marshal(HookEmitResult{OK: true})
				return RPCResponse{JSONRPC: JSONRPCVersion, ID: req.ID, Result: raw}, nil
			default:
				return RPCResponse{}, fmt.Errorf("unexpected method %s", req.Method)
			}
		},
	}

	if err := host.RegisterTransport("container-plugin", ft); err != nil {
		t.Fatalf("RegisterTransport error = %v", err)
	}
	if err := host.RegisterTransport("container-plugin", ft); err == nil {
		t.Fatal("expected duplicate RegisterTransport error")
	}
	if err := host.Start(ctx); err != nil {
		t.Fatalf("Start error = %v", err)
	}
	if !ft.started {
		t.Fatal("expected custom Transport.Start to be called")
	}
	if got := host.PluginsWithCapability("gate"); !reflect.DeepEqual(got, []string{"container-plugin"}) {
		t.Fatalf("PluginsWithCapability(gate) = %v, want [container-plugin]", got)
	}
	listed := host.ListPlugins()
	if len(listed) != 1 || listed[0].Name != "container-plugin" || !listed[0].Builtin || !listed[0].Started || listed[0].Manifest.Version != "0.2.0" {
		t.Fatalf("ListPlugins() = %+v", listed)
	}
	if err := host.EmitHook(ctx, "on_step_finished", map[string]any{"step": "verify"}); err != nil {
		t.Fatalf("EmitHook error = %v", err)
	}
	if err := host.Close(); err != nil {
		t.Fatalf("Close error = %v", err)
	}
	if !ft.closed {
		t.Fatal("expected custom Transport.Close to be called")
	}

	// Duplicate RegisterBuiltin fails Start cleanly.
	dupHost := NewHost()
	dupHost.RegisterBuiltin("dup", "/bin/true", nil)
	dupHost.RegisterBuiltin("dup", "/bin/true", nil)
	if err := dupHost.Start(ctx); err == nil {
		t.Fatal("expected duplicate RegisterBuiltin to fail Start")
	}
}
