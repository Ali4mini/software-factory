package plugins_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
)

func TestExamplePlugins_ManifestValidAndPassesFixtureTest(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd() error = %v", err)
	}

	ocrDir := filepath.Join(wd, "open-code-review")
	webhookDir := filepath.Join(wd, "webhook-sink")

	t.Run("manifests parse cleanly and declare valid api v1 capabilities and permissions", func(t *testing.T) {
		ocrRaw, err := os.ReadFile(filepath.Join(ocrDir, "plugin.yaml"))
		if err != nil {
			t.Fatalf("read open-code-review/plugin.yaml: %v", err)
		}
		ocrManifest, err := pluginhost.ParseManifestYAML(ocrRaw)
		if err != nil {
			t.Fatalf("ParseManifestYAML(open-code-review) error = %v", err)
		}
		if ocrManifest.Name != "open-code-review" {
			t.Fatalf("open-code-review name = %q, want %q", ocrManifest.Name, "open-code-review")
		}
		if err := pluginhost.CheckAPIv1(ocrManifest.API); err != nil {
			t.Fatalf("open-code-review CheckAPIv1(%q) error = %v", ocrManifest.API, err)
		}
		if len(ocrManifest.Provides) != 1 || ocrManifest.Provides[0].Kind != "agent" || ocrManifest.Provides[0].Role != "reviewer" {
			t.Fatalf("open-code-review provides = %+v, want [{Kind:agent Role:reviewer}]", ocrManifest.Provides)
		}
		if len(ocrManifest.Hooks) != 0 {
			t.Fatalf("open-code-review hooks = %v, want empty", ocrManifest.Hooks)
		}
		if len(ocrManifest.Permissions.Network) == 0 || len(ocrManifest.Permissions.Secrets) == 0 || ocrManifest.Permissions.Filesystem != "run-workspace-ro" {
			t.Fatalf("open-code-review permissions incomplete: %+v", ocrManifest.Permissions)
		}
		if err := pluginhost.CheckPermissions(ocrManifest.Permissions, config.GrantedPermissions{
			Network:    ocrManifest.Permissions.Network,
			Secrets:    ocrManifest.Permissions.Secrets,
			Filesystem: ocrManifest.Permissions.Filesystem,
		}); err != nil {
			t.Fatalf("open-code-review CheckPermissions() error = %v", err)
		}

		whRaw, err := os.ReadFile(filepath.Join(webhookDir, "plugin.yaml"))
		if err != nil {
			t.Fatalf("read webhook-sink/plugin.yaml: %v", err)
		}
		whManifest, err := pluginhost.ParseManifestYAML(whRaw)
		if err != nil {
			t.Fatalf("ParseManifestYAML(webhook-sink) error = %v", err)
		}
		if whManifest.Name != "webhook-sink" {
			t.Fatalf("webhook-sink name = %q, want %q", whManifest.Name, "webhook-sink")
		}
		if err := pluginhost.CheckAPIv1(whManifest.API); err != nil {
			t.Fatalf("webhook-sink CheckAPIv1(%q) error = %v", whManifest.API, err)
		}
		if len(whManifest.Provides) != 1 || whManifest.Provides[0].Kind != "sink" {
			t.Fatalf("webhook-sink provides = %+v, want [{Kind:sink}]", whManifest.Provides)
		}
		wantHooks := []string{"on_pr_opened", "on_human_needed", "on_run_finished"}
		if !slices.Equal(whManifest.Hooks, wantHooks) {
			t.Fatalf("webhook-sink hooks = %v, want %v", whManifest.Hooks, wantHooks)
		}
		if len(whManifest.Permissions.Network) == 0 || !slices.Contains(whManifest.Permissions.Secrets, "WEBHOOK_URL") {
			t.Fatalf("webhook-sink permissions incomplete: %+v", whManifest.Permissions)
		}
		if err := pluginhost.CheckPermissions(whManifest.Permissions, config.GrantedPermissions{
			Network:    whManifest.Permissions.Network,
			Secrets:    whManifest.Permissions.Secrets,
			Filesystem: whManifest.Permissions.Filesystem,
		}); err != nil {
			t.Fatalf("webhook-sink CheckPermissions() error = %v", err)
		}
	})

	t.Run("webhook-sink stdio RPC delivers sink.notify and hook.emit to WEBHOOK_URL", func(t *testing.T) {
		binPath := buildWebhookSinkBinary(t, webhookDir)

		var (
			mu       sync.Mutex
			received []map[string]any
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			received = append(received, payload)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		host := pluginhost.NewHost()
		defer func() { _ = host.Close() }()

		tr := pluginhost.NewStdioTransport(
			"webhook-sink",
			binPath,
			[]string{"--stdio"},
			[]string{"WEBHOOK_URL=" + srv.URL},
			nil,
		)
		if err := host.RegisterTransport("webhook-sink", tr); err != nil {
			t.Fatalf("RegisterTransport() error = %v", err)
		}
		if err := host.Start(ctx); err != nil {
			t.Fatalf("host.Start() error = %v", err)
		}

		m, ok := host.Manifest("webhook-sink")
		if !ok || m.Name != "webhook-sink" {
			t.Fatalf("host.Manifest(webhook-sink) = (%+v, %v)", m, ok)
		}

		health := host.Health(ctx)
		if hs := health["webhook-sink"]; !hs.OK {
			t.Fatalf("plugin.health = %+v, want OK=true", hs)
		}

		var notifyRes struct {
			OK bool `json:"ok"`
		}
		if err := host.Call(ctx, "webhook-sink", pluginhost.MethodSinkNotify, map[string]any{
			"event_type": "run_started",
			"run_id":     "run-123",
			"summary":    "Run started for issue #42",
			"url":        "https://github.com/org/repo/issues/42",
		}, &notifyRes); err != nil {
			t.Fatalf("sink.notify error = %v", err)
		}
		if !notifyRes.OK {
			t.Fatalf("sink.notify OK = false, want true")
		}

		if err := host.EmitHook(ctx, "on_pr_opened", map[string]any{
			"run_id":    "run-123",
			"pr_number": 7,
			"pr_url":    "https://github.com/org/repo/pull/7",
		}); err != nil {
			t.Fatalf("hook.emit(on_pr_opened) error = %v", err)
		}

		mu.Lock()
		gotCount := len(received)
		gotCopy := slices.Clone(received)
		mu.Unlock()
		if gotCount != 2 {
			t.Fatalf("webhook server received %d POSTs, want 2: %+v", gotCount, gotCopy)
		}
		if gotCopy[0]["run_id"] != "run-123" || gotCopy[0]["event_type"] != "run_started" {
			t.Fatalf("first webhook payload = %+v", gotCopy[0])
		}
		if gotCopy[1]["hook"] != "on_pr_opened" {
			t.Fatalf("second webhook payload = %+v, want hook=on_pr_opened", gotCopy[1])
		}
	})

	t.Run("webhook-sink stdio dry-run mode acknowledges cleanly when WEBHOOK_URL is unset", func(t *testing.T) {
		binPath := buildWebhookSinkBinary(t, webhookDir)

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		host := pluginhost.NewHost()
		defer func() { _ = host.Close() }()

		tr := pluginhost.NewStdioTransport(
			"webhook-sink",
			binPath,
			[]string{"--stdio"},
			[]string{"WEBHOOK_URL="},
			nil,
		)
		if err := host.RegisterTransport("webhook-sink", tr); err != nil {
			t.Fatalf("RegisterTransport() error = %v", err)
		}
		if err := host.Start(ctx); err != nil {
			t.Fatalf("host.Start() error = %v", err)
		}

		var notifyRes struct {
			OK bool `json:"ok"`
		}
		if err := host.Call(ctx, "webhook-sink", pluginhost.MethodSinkNotify, map[string]any{
			"event_type": "human_needed",
			"run_id":     "run-dry",
			"summary":    "Dry-run check",
		}, &notifyRes); err != nil {
			t.Fatalf("dry-run sink.notify error = %v", err)
		}
		if !notifyRes.OK {
			t.Fatalf("dry-run sink.notify OK = false, want true")
		}
		if err := host.EmitHook(ctx, "on_run_finished", map[string]any{"run_id": "run-dry", "status": "merged"}); err != nil {
			t.Fatalf("dry-run hook.emit error = %v", err)
		}
	})

	t.Run("webhook-sink HTTP JSON-RPC mode responds to plugin.manifest and plugin.health", func(t *testing.T) {
		binPath := buildWebhookSinkBinary(t, webhookDir)

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("net.Listen() error = %v", err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		cmd := exec.CommandContext(ctx, binPath, "--listen", addr)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			t.Fatalf("start webhook-sink HTTP server: %v", err)
		}
		defer func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}()

		endpoint := fmt.Sprintf("http://%s/rpc", addr)
		waitForHTTPPlugin(t, ctx, endpoint, &stderr)

		manifestResp := callHTTPRPC(t, ctx, endpoint, pluginhost.RPCRequest{
			JSONRPC: pluginhost.JSONRPCVersion,
			ID:      1,
			Method:  pluginhost.MethodPluginManifest,
			Params:  map[string]any{},
		})
		if manifestResp.Error != nil {
			t.Fatalf("HTTP plugin.manifest error: %v", manifestResp.Error)
		}
		var m pluginhost.Manifest
		if err := json.Unmarshal(manifestResp.Result, &m); err != nil {
			t.Fatalf("unmarshal HTTP manifest result: %v", err)
		}
		if m.Name != "webhook-sink" || pluginhost.CheckAPIv1(m.API) != nil {
			t.Fatalf("unexpected HTTP manifest: %+v", m)
		}

		healthResp := callHTTPRPC(t, ctx, endpoint, pluginhost.RPCRequest{
			JSONRPC: pluginhost.JSONRPCVersion,
			ID:      2,
			Method:  pluginhost.MethodPluginHealth,
			Params:  map[string]any{},
		})
		if healthResp.Error != nil {
			t.Fatalf("HTTP plugin.health error: %v", healthResp.Error)
		}
		var hs pluginhost.HealthStatus
		if err := json.Unmarshal(healthResp.Result, &hs); err != nil {
			t.Fatalf("unmarshal HTTP health result: %v", err)
		}
		if !hs.OK {
			t.Fatalf("HTTP plugin.health OK = false: %+v", hs)
		}
	})

	t.Run("open-code-review entrypoint.sh is executable and handles manifest health and agent.run", func(t *testing.T) {
		entrypoint := filepath.Join(ocrDir, "entrypoint.sh")
		info, err := os.Stat(entrypoint)
		if err != nil {
			t.Fatalf("stat %s: %v", entrypoint, err)
		}
		if info.Mode()&0o111 == 0 {
			t.Fatalf("%s is not executable (mode=%v)", entrypoint, info.Mode())
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		host := pluginhost.NewHost()
		defer func() { _ = host.Close() }()

		tr := pluginhost.NewStdioTransport("open-code-review", entrypoint, nil, nil, nil)
		if err := host.RegisterTransport("open-code-review", tr); err != nil {
			t.Fatalf("RegisterTransport() error = %v", err)
		}
		if err := host.Start(ctx); err != nil {
			t.Fatalf("host.Start() error = %v", err)
		}

		m, ok := host.Manifest("open-code-review")
		if !ok || m.Name != "open-code-review" {
			t.Fatalf("host.Manifest(open-code-review) = (%+v, %v)", m, ok)
		}

		health := host.Health(ctx)
		if hs := health["open-code-review"]; !hs.OK {
			t.Fatalf("open-code-review plugin.health = %+v, want OK=true", hs)
		}

		var prepRes pluginhost.AgentRunResult
		if err := host.Call(ctx, "open-code-review", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			RunID:       "smoke-test-run",
			Step:        "review",
			IssueNumber: 9,
			IssueTitle:  "Fix auth middleware",
			DiffPatch:   "diff --git a/auth.go b/auth.go\n+func check() {}\n",
			Harness:     "claude-code",
			Model:       "claude-sonnet-4-6",
			Round:       1,
		}, &prepRes); err != nil {
			t.Fatalf("agent.run(prepare) error = %v", err)
		}
		if prepRes.Status != "done" || !strings.Contains(prepRes.Prompt, pluginhost.FactoryJSONStartMarker) {
			t.Fatalf("unexpected agent.run(prepare) result: %+v", prepRes)
		}

		var parseRes pluginhost.AgentRunResult
		if err := host.Call(ctx, "open-code-review", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			Mode: "parse",
			RawAgentOutput: pluginhost.FactoryJSONStartMarker + "\n" +
				`{"status":"failed","summary":"1 blocking defect","blocking_findings":["auth.go:10: missing nil check"],"warnings":[],"findings":[{"severity":"warning","file":"auth.go","line":"unknown","message":"consider refactor"}],"risk_flag":false,"risk_reason":""}` +
				"\n" + pluginhost.FactoryJSONEndMarker,
		}, &parseRes); err != nil {
			t.Fatalf("agent.run(parse) error = %v", err)
		}
		if parseRes.Status != "failed" || len(parseRes.BlockingFindings) != 1 || len(parseRes.Warnings) != 1 {
			t.Fatalf("unexpected agent.run(parse) result: %+v", parseRes)
		}
	})

	t.Run("open-code-review entrypoint.sh accepts leading self-command arg from ContainerTransport", func(t *testing.T) {
		entrypoint := filepath.Join(ocrDir, "entrypoint.sh")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		host := pluginhost.NewHost()
		defer func() { _ = host.Close() }()

		tr := pluginhost.NewStdioTransport("open-code-review", entrypoint, []string{"./entrypoint.sh"}, nil, nil)
		if err := host.RegisterTransport("open-code-review", tr); err != nil {
			t.Fatalf("RegisterTransport() error = %v", err)
		}
		if err := host.Start(ctx); err != nil {
			t.Fatalf("host.Start() with leading ./entrypoint.sh error = %v", err)
		}

		health := host.Health(ctx)
		if hs := health["open-code-review"]; !hs.OK {
			t.Fatalf("open-code-review plugin.health = %+v, want OK=true", hs)
		}
	})

	t.Run("open-code-review entrypoint.sh explicit --stdio overrides PORT env var", func(t *testing.T) {
		entrypoint := filepath.Join(ocrDir, "entrypoint.sh")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		host := pluginhost.NewHost()
		defer func() { _ = host.Close() }()

		tr := pluginhost.NewStdioTransport("open-code-review", entrypoint, []string{"./entrypoint.sh", "--stdio"}, []string{"PORT=18080"}, nil)
		if err := host.RegisterTransport("open-code-review", tr); err != nil {
			t.Fatalf("RegisterTransport() error = %v", err)
		}
		if err := host.Start(ctx); err != nil {
			t.Fatalf("host.Start() with ./entrypoint.sh --stdio error = %v", err)
		}

		health := host.Health(ctx)
		if hs := health["open-code-review"]; !hs.OK {
			t.Fatalf("open-code-review plugin.health = %+v, want OK=true", hs)
		}
	})
}

func buildWebhookSinkBinary(t *testing.T, webhookDir string) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "webhook-sink")
	cmd := exec.Command("go", "build", "-o", binPath, ".")
	cmd.Dir = webhookDir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build webhook-sink failed: %v\n%s", err, string(out))
	}
	return binPath
}

func waitForHTTPPlugin(t *testing.T, ctx context.Context, endpoint string, stderr *bytes.Buffer) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	payload, _ := json.Marshal(pluginhost.RPCRequest{
		JSONRPC: pluginhost.JSONRPCVersion,
		ID:      0,
		Method:  pluginhost.MethodPluginHealth,
		Params:  map[string]any{},
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			t.Fatalf("NewRequestWithContext(%s): %v", endpoint, err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("HTTP plugin endpoint %s did not become ready in time; stderr=%s", endpoint, stderr.String())
}

func callHTTPRPC(t *testing.T, ctx context.Context, endpoint string, rpcReq pluginhost.RPCRequest) pluginhost.RPCResponse {
	t.Helper()
	payload, err := json.Marshal(rpcReq)
	if err != nil {
		t.Fatalf("marshal RPCRequest: %v", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", endpoint, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST %s status=%d body=%s", endpoint, resp.StatusCode, string(body))
	}
	var rpcResp pluginhost.RPCResponse
	if err := json.NewDecoder(resp.Body).Decode(&rpcResp); err != nil {
		t.Fatalf("decode RPCResponse: %v", err)
	}
	return rpcResp
}
