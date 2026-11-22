package mcpbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Ali4mini/software-factory/internal/pluginhost"
)

type fakeToolTransport struct {
	mu       sync.Mutex
	manifest pluginhost.Manifest
	tools    []ToolDefinition
	calls    []pluginhost.RPCRequest
	callFn   func(ctx context.Context, req pluginhost.RPCRequest) (any, *pluginhost.RPCError)
}

func (f *fakeToolTransport) Start(context.Context) error { return nil }

func (f *fakeToolTransport) Close() error { return nil }

func (f *fakeToolTransport) Call(ctx context.Context, req pluginhost.RPCRequest) (pluginhost.RPCResponse, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req)
	f.mu.Unlock()

	resp := pluginhost.RPCResponse{
		JSONRPC: pluginhost.JSONRPCVersion,
		ID:      req.ID,
	}

	var result any
	switch req.Method {
	case pluginhost.MethodPluginManifest:
		result = f.manifest
	case pluginhost.MethodPluginHealth:
		result = pluginhost.HealthStatus{OK: true, Detail: "ready"}
	case MethodToolList:
		result = map[string]any{"tools": f.tools}
	case MethodToolCall:
		if f.callFn != nil {
			res, rpcErr := f.callFn(ctx, req)
			if rpcErr != nil {
				resp.Error = rpcErr
				return resp, nil
			}
			result = res
		} else {
			result = map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": "ok"},
				},
				"isError": false,
			}
		}
	default:
		resp.Error = &pluginhost.RPCError{
			Code:    pluginhost.ErrCodeMethodNotFound,
			Message: "method not found: " + req.Method,
		}
		return resp, nil
	}

	raw, err := json.Marshal(result)
	if err != nil {
		return pluginhost.RPCResponse{}, err
	}
	resp.Result = raw
	return resp, nil
}

func (f *fakeToolTransport) callCount(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, c := range f.calls {
		if c.Method == method {
			count++
		}
	}
	return count
}

func newUnixHTTPClient(sockPath string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func TestBridge_GeneratesHarnessMCPConfigAndRoutesToolCalls(t *testing.T) {
	ctx := context.Background()
	host := pluginhost.NewHost()

	docsTransport := &fakeToolTransport{
		manifest: pluginhost.Manifest{
			Name:     "docs",
			Version:  "1.0.0",
			API:      "^1",
			Provides: []pluginhost.Capability{{Kind: "tool"}},
		},
		tools: []ToolDefinition{
			{
				Name:        "fetch",
				Description: "Fetch documentation for a query",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}`),
			},
		},
		callFn: func(_ context.Context, req pluginhost.RPCRequest) (any, *pluginhost.RPCError) {
			raw, _ := json.Marshal(req.Params)
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, &pluginhost.RPCError{Code: pluginhost.ErrCodeInvalidParams, Message: err.Error()}
			}
			q, _ := p.Arguments["q"].(string)
			return map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": "doc:" + p.Name + ":" + q},
				},
				"isError": false,
			}, nil
		},
	}

	unlistedTransport := &fakeToolTransport{
		manifest: pluginhost.Manifest{
			Name:     "unlisted",
			Version:  "1.0.0",
			API:      "^1",
			Provides: []pluginhost.Capability{{Kind: "tool"}},
		},
		tools: []ToolDefinition{{Name: "secret_op"}},
	}

	if err := host.RegisterTransport("docs", docsTransport); err != nil {
		t.Fatal(err)
	}
	if err := host.RegisterTransport("unlisted", unlistedTransport); err != nil {
		t.Fatal(err)
	}
	if err := host.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = host.Close() }()

	var (
		eventsMu sync.Mutex
		events   []struct {
			eventType string
			payload   ToolCalledEvent
		}
	)

	bridge := NewBridge(host).WithEventLogger(func(eventType string, payload any) {
		raw, _ := json.Marshal(payload)
		var ev ToolCalledEvent
		_ = json.Unmarshal(raw, &ev)
		eventsMu.Lock()
		events = append(events, struct {
			eventType string
			payload   ToolCalledEvent
		}{eventType: eventType, payload: ev})
		eventsMu.Unlock()
	})

	handle, err := bridge.StartForRun(ctx, "run-42", []string{"docs"})
	if err != nil {
		t.Fatalf("StartForRun error = %v", err)
	}
	defer func() { _ = handle.Close() }()

	if handle.SocketPath == "" {
		t.Fatal("expected non-empty SocketPath")
	}
	if handle.MCPConfigPath == "" {
		t.Fatal("expected non-empty MCPConfigPath")
	}

	// Verify generated MCP config JSON file.
	cfgBytes, err := os.ReadFile(handle.MCPConfigPath)
	if err != nil {
		t.Fatalf("read MCPConfigPath: %v", err)
	}
	var mcpCfg struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(cfgBytes, &mcpCfg); err != nil {
		t.Fatalf("unmarshal MCPConfigPath JSON: %v", err)
	}
	docsSrv, ok := mcpCfg.MCPServers["docs"]
	if !ok {
		t.Fatalf("expected docs entry in mcpServers, got %+v", mcpCfg.MCPServers)
	}
	if _, hasUnlisted := mcpCfg.MCPServers["unlisted"]; hasUnlisted {
		t.Fatalf("unexpected unlisted plugin in mcpServers: %+v", mcpCfg.MCPServers)
	}
	if docsSrv.Command != DefaultContainerToolBinaryPath {
		t.Fatalf("mcpServers.docs.command = %q, want %q", docsSrv.Command, DefaultContainerToolBinaryPath)
	}
	joinedArgs := strings.Join(docsSrv.Args, " ")
	if !strings.Contains(joinedArgs, "mcp") || !strings.Contains(joinedArgs, DefaultContainerSocketPath) || !strings.Contains(joinedArgs, "docs") {
		t.Fatalf("unexpected mcpServers.docs.args: %v", docsSrv.Args)
	}

	client := newUnixHTTPClient(handle.SocketPath)

	// 1. MCP initialize
	initReq := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`
	resp, err := client.Post("http://unix/mcp?plugin=docs", "application/json", strings.NewReader(initReq))
	if err != nil {
		t.Fatalf("POST /mcp initialize: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initialize status = %d, want 200", resp.StatusCode)
	}
	var initRPC struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Result  struct {
			ProtocolVersion string         `json:"protocolVersion"`
			Capabilities    map[string]any `json:"capabilities"`
		} `json:"result"`
		Error *pluginhost.RPCError `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&initRPC); err != nil {
		t.Fatalf("decode initialize response: %v", err)
	}
	if initRPC.Error != nil {
		t.Fatalf("initialize returned error: %+v", initRPC.Error)
	}
	if initRPC.Result.ProtocolVersion == "" || initRPC.Result.Capabilities["tools"] == nil {
		t.Fatalf("unexpected initialize result: %+v", initRPC.Result)
	}

	// 2. MCP notifications/initialized -> 204 No Content
	notifReq := `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	notifResp, err := client.Post("http://unix/mcp?plugin=docs", "application/json", strings.NewReader(notifReq))
	if err != nil {
		t.Fatalf("POST /mcp notification: %v", err)
	}
	notifResp.Body.Close()
	if notifResp.StatusCode != http.StatusNoContent {
		t.Fatalf("notification status = %d, want 204", notifResp.StatusCode)
	}

	// 3. MCP tools/list
	listReq := `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`
	listResp, err := client.Post("http://unix/mcp?plugin=docs", "application/json", strings.NewReader(listReq))
	if err != nil {
		t.Fatalf("POST /mcp tools/list: %v", err)
	}
	defer listResp.Body.Close()
	var listRPC struct {
		Result struct {
			Tools []ToolDefinition `json:"tools"`
		} `json:"result"`
		Error *pluginhost.RPCError `json:"error"`
	}
	if err := json.NewDecoder(listResp.Body).Decode(&listRPC); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	if listRPC.Error != nil {
		t.Fatalf("tools/list error: %+v", listRPC.Error)
	}
	if len(listRPC.Result.Tools) != 1 || listRPC.Result.Tools[0].Name != "fetch" {
		t.Fatalf("unexpected tools/list tools: %+v", listRPC.Result.Tools)
	}

	// 4. MCP tools/call
	callReq := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fetch","arguments":{"q":"x"}}}`
	callResp, err := client.Post("http://unix/mcp?plugin=docs", "application/json", strings.NewReader(callReq))
	if err != nil {
		t.Fatalf("POST /mcp tools/call: %v", err)
	}
	defer callResp.Body.Close()
	var callRPC struct {
		Result json.RawMessage      `json:"result"`
		Error  *pluginhost.RPCError `json:"error"`
	}
	if err := json.NewDecoder(callResp.Body).Decode(&callRPC); err != nil {
		t.Fatalf("decode tools/call: %v", err)
	}
	if callRPC.Error != nil {
		t.Fatalf("tools/call error: %+v", callRPC.Error)
	}

	// 5. Simple HTTP POST /call returns exact same MCP tool JSON
	httpCallBody := `{"plugin":"docs","tool":"fetch","arguments":{"q":"x"}}`
	httpCallResp, err := client.Post("http://unix/call", "application/json", strings.NewReader(httpCallBody))
	if err != nil {
		t.Fatalf("POST /call: %v", err)
	}
	defer httpCallResp.Body.Close()
	if httpCallResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /call status = %d, want 200", httpCallResp.StatusCode)
	}
	var httpResult bytes.Buffer
	_, _ = httpResult.ReadFrom(httpCallResp.Body)

	var mcpNorm, cliNorm any
	if err := json.Unmarshal(callRPC.Result, &mcpNorm); err != nil {
		t.Fatalf("unmarshal mcp result: %v", err)
	}
	if err := json.Unmarshal(httpResult.Bytes(), &cliNorm); err != nil {
		t.Fatalf("unmarshal /call result: %v", err)
	}
	mcpCanonical, _ := json.Marshal(mcpNorm)
	cliCanonical, _ := json.Marshal(cliNorm)
	if !bytes.Equal(mcpCanonical, cliCanonical) {
		t.Fatalf("MCP result %s != /call result %s", mcpCanonical, cliCanonical)
	}
	if !strings.Contains(string(cliCanonical), "doc:fetch:x") {
		t.Fatalf("expected doc:fetch:x in result, got %s", cliCanonical)
	}

	// 6. Simple HTTP GET /tools
	toolsResp, err := client.Get("http://unix/tools")
	if err != nil {
		t.Fatalf("GET /tools: %v", err)
	}
	defer toolsResp.Body.Close()
	var listHTTP ListToolsResponse
	if err := json.NewDecoder(toolsResp.Body).Decode(&listHTTP); err != nil {
		t.Fatalf("decode GET /tools: %v", err)
	}
	if len(listHTTP.Tools) != 1 || listHTTP.Tools[0].Plugin != "docs" || listHTTP.Tools[0].Name != "fetch" {
		t.Fatalf("unexpected GET /tools: %+v", listHTTP.Tools)
	}

	// Verify tool_called events logged.
	eventsMu.Lock()
	defer eventsMu.Unlock()
	if len(events) != 2 {
		t.Fatalf("expected 2 tool_called events, got %d: %+v", len(events), events)
	}
	for i, ev := range events {
		if ev.eventType != EventToolCalled {
			t.Fatalf("event[%d] type = %q, want %q", i, ev.eventType, EventToolCalled)
		}
		if ev.payload.RunID != "run-42" || ev.payload.Plugin != "docs" || ev.payload.Tool != "fetch" || ev.payload.Status != "ok" {
			t.Fatalf("unexpected event[%d] payload: %+v", i, ev.payload)
		}
	}
}

func TestBridge_RejectsUnauthorizedAndInvalidInputs(t *testing.T) {
	ctx := context.Background()
	host := pluginhost.NewHost()

	docsTransport := &fakeToolTransport{
		manifest: pluginhost.Manifest{
			Name:     "docs",
			Version:  "1.0.0",
			API:      "^1",
			Provides: []pluginhost.Capability{{Kind: "tool"}},
		},
		tools: []ToolDefinition{{Name: "fetch"}},
	}
	unlistedTransport := &fakeToolTransport{
		manifest: pluginhost.Manifest{
			Name:     "unlisted",
			Version:  "1.0.0",
			API:      "^1",
			Provides: []pluginhost.Capability{{Kind: "tool"}},
		},
		tools: []ToolDefinition{{Name: "secret"}},
	}
	githubTransport := &fakeToolTransport{
		manifest: pluginhost.Manifest{
			Name:     "github",
			Version:  "1.0.0",
			API:      "^1",
			Provides: []pluginhost.Capability{{Kind: "source"}},
		},
	}

	_ = host.RegisterTransport("docs", docsTransport)
	_ = host.RegisterTransport("unlisted", unlistedTransport)
	_ = host.RegisterTransport("github", githubTransport)
	if err := host.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = host.Close() }()

	var (
		mu     sync.Mutex
		events []ToolCalledEvent
	)
	bridge := NewBridge(host).WithEventLogger(func(eventType string, payload any) {
		if eventType == EventToolCalled {
			if ev, ok := payload.(ToolCalledEvent); ok {
				mu.Lock()
				events = append(events, ev)
				mu.Unlock()
			}
		}
	})

	// Reject invalid runIDs and toolPlugins.
	for _, badRun := range []string{"", "   ", "../escape", "a/b", "run..1"} {
		if _, err := bridge.StartForRun(ctx, badRun, []string{"docs"}); err == nil {
			t.Fatalf("expected error for invalid runID %q", badRun)
		}
	}
	if _, err := bridge.StartForRun(ctx, "run-1", nil); err == nil {
		t.Fatal("expected error for empty toolPlugins")
	}
	if _, err := bridge.StartForRun(ctx, "run-1", []string{""}); err == nil {
		t.Fatal("expected error for empty plugin name in toolPlugins")
	}
	if _, err := bridge.StartForRun(ctx, "run-1", []string{"does-not-exist"}); err == nil {
		t.Fatal("expected error for unknown plugin")
	}
	if _, err := bridge.StartForRun(ctx, "run-1", []string{"github"}); err == nil {
		t.Fatal("expected error for plugin without tool capability")
	}

	// Start bridge with only "docs" permitted.
	handle, err := bridge.StartForRun(ctx, "run-sec", []string{"docs"})
	if err != nil {
		t.Fatalf("StartForRun error = %v", err)
	}
	defer func() { _ = handle.Close() }()

	client := newUnixHTTPClient(handle.SocketPath)

	// POST /call to unlisted plugin must fail with 403 and never touch unlistedTransport.
	resp, err := client.Post("http://unix/call", "application/json", strings.NewReader(`{"plugin":"unlisted","tool":"secret","arguments":{}}`))
	if err != nil {
		t.Fatalf("POST /call error: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /call to unlisted plugin status = %d, want 403", resp.StatusCode)
	}

	// POST /mcp?plugin=unlisted tools/call must return -32001 permission denied.
	mcpResp, err := client.Post("http://unix/mcp?plugin=unlisted", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"secret","arguments":{}}}`))
	if err != nil {
		t.Fatalf("POST /mcp error: %v", err)
	}
	defer mcpResp.Body.Close()
	var rpcOut struct {
		Error *pluginhost.RPCError `json:"error"`
	}
	if err := json.NewDecoder(mcpResp.Body).Decode(&rpcOut); err != nil {
		t.Fatalf("decode rpc error: %v", err)
	}
	if rpcOut.Error == nil || rpcOut.Error.Code != pluginhost.ErrCodePermissionDenied {
		t.Fatalf("expected JSON-RPC permission denied (-32001), got %+v", rpcOut.Error)
	}

	// POST /mcp unscoped tools/call targeting unlisted__secret must also fail.
	mcpUnscopedResp, err := client.Post("http://unix/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"unlisted__secret","arguments":{}}}`))
	if err != nil {
		t.Fatalf("POST /mcp unscoped error: %v", err)
	}
	defer mcpUnscopedResp.Body.Close()
	var rpcUnscoped pluginhost.RPCResponse
	if err := json.NewDecoder(mcpUnscopedResp.Body).Decode(&rpcUnscoped); err != nil {
		t.Fatalf("decode unscoped rpc: %v", err)
	}
	if rpcUnscoped.Error == nil || rpcUnscoped.Error.Code != pluginhost.ErrCodePermissionDenied {
		t.Fatalf("expected -32001 for unscoped unlisted__secret, got %+v", rpcUnscoped.Error)
	}

	if unlistedTransport.callCount(MethodToolCall) != 0 || unlistedTransport.callCount(MethodToolList) != 0 {
		t.Fatalf("unlisted transport should never have been called for tool.list/tool.call")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) < 2 {
		t.Fatalf("expected error tool_called events to be logged, got %d", len(events))
	}
	for _, ev := range events {
		if ev.Status != "error" || ev.Error == "" {
			t.Fatalf("expected status=error with non-empty error message, got %+v", ev)
		}
	}
}

func TestBridge_CloseRemovesTempDirAndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	host := pluginhost.NewHost()
	docsTransport := &fakeToolTransport{
		manifest: pluginhost.Manifest{
			Name:     "docs",
			Version:  "1.0.0",
			API:      "^1",
			Provides: []pluginhost.Capability{{Kind: "tool"}},
		},
		tools: []ToolDefinition{{Name: "fetch"}},
	}
	_ = host.RegisterTransport("docs", docsTransport)
	if err := host.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = host.Close() }()

	bridge := NewBridge(host)
	handle, err := bridge.StartForRun(ctx, "run-close", []string{"docs"})
	if err != nil {
		t.Fatalf("StartForRun: %v", err)
	}

	runDir := filepath.Dir(handle.SocketPath)
	if _, err := os.Stat(handle.SocketPath); err != nil {
		t.Fatalf("expected socket to exist: %v", err)
	}
	if _, err := os.Stat(handle.MCPConfigPath); err != nil {
		t.Fatalf("expected mcp config to exist: %v", err)
	}

	if err := handle.Close(); err != nil {
		t.Fatalf("first Close error: %v", err)
	}
	if err := handle.Close(); err != nil {
		t.Fatalf("second Close error (must be idempotent): %v", err)
	}

	if _, err := os.Stat(runDir); !os.IsNotExist(err) {
		t.Fatalf("expected runDir %s to be removed on Close, stat err=%v", runDir, err)
	}
}

func TestBridge_WithBaseDirCreatesSocketAndConfigUnderBaseDir(t *testing.T) {
	ctx := context.Background()
	host := pluginhost.NewHost()
	docsTransport := &fakeToolTransport{
		manifest: pluginhost.Manifest{
			Name:     "docs",
			Version:  "1.0.0",
			API:      "^1",
			Provides: []pluginhost.Capability{{Kind: "tool"}},
		},
		tools: []ToolDefinition{{Name: "fetch"}},
	}
	_ = host.RegisterTransport("docs", docsTransport)
	if err := host.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = host.Close() }()

	rootDir, err := os.MkdirTemp("", "mcpb-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rootDir) })

	baseDir := filepath.Join(rootDir, "bridges")
	bridge := NewBridge(host).WithBaseDir(baseDir)
	handle, err := bridge.StartForRun(ctx, "run-basedir", []string{"docs"})
	if err != nil {
		t.Fatalf("StartForRun: %v", err)
	}
	defer func() { _ = handle.Close() }()

	relSock, err := filepath.Rel(baseDir, handle.SocketPath)
	if err != nil || strings.HasPrefix(relSock, "..") {
		t.Fatalf("expected SocketPath %q under baseDir %q (rel=%q, err=%v)", handle.SocketPath, baseDir, relSock, err)
	}
	relMCP, err := filepath.Rel(baseDir, handle.MCPConfigPath)
	if err != nil || strings.HasPrefix(relMCP, "..") {
		t.Fatalf("expected MCPConfigPath %q under baseDir %q (rel=%q, err=%v)", handle.MCPConfigPath, baseDir, relMCP, err)
	}

	runDir := filepath.Dir(handle.SocketPath)
	if err := handle.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(runDir); !os.IsNotExist(err) {
		t.Fatalf("expected runDir %s removed after Close, stat err=%v", runDir, err)
	}
	if _, err := os.Stat(baseDir); err != nil {
		t.Fatalf("expected baseDir %s to remain after Close: %v", baseDir, err)
	}
}

