package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/mcpbridge"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
)

type cliTestTransport struct{}

func (t *cliTestTransport) Start(context.Context) error { return nil }
func (t *cliTestTransport) Close() error                { return nil }

func (t *cliTestTransport) Call(_ context.Context, req pluginhost.RPCRequest) (pluginhost.RPCResponse, error) {
	resp := pluginhost.RPCResponse{
		JSONRPC: pluginhost.JSONRPCVersion,
		ID:      req.ID,
	}
	var out any
	switch req.Method {
	case pluginhost.MethodPluginManifest:
		out = pluginhost.Manifest{
			Name:     "docs",
			Version:  "1.0.0",
			API:      "^1",
			Provides: []pluginhost.Capability{{Kind: "tool"}},
		}
	case pluginhost.MethodPluginHealth:
		out = pluginhost.HealthStatus{OK: true, Detail: "ok"}
	case mcpbridge.MethodToolList:
		out = map[string]any{
			"tools": []mcpbridge.ToolDefinition{
				{
					Name:        "fetch",
					Description: "Fetch docs",
					InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`),
				},
			},
		}
	case mcpbridge.MethodToolCall:
		raw, _ := json.Marshal(req.Params)
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		_ = json.Unmarshal(raw, &p)
		q, _ := p.Arguments["q"].(string)
		out = map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": "docs:" + p.Name + ":" + q},
			},
			"isError": false,
		}
	default:
		resp.Error = &pluginhost.RPCError{Code: pluginhost.ErrCodeMethodNotFound, Message: "unknown method"}
		return resp, nil
	}
	b, _ := json.Marshal(out)
	resp.Result = b
	return resp, nil
}

func startTestBridge(t *testing.T) mcpbridge.RunBridgeHandle {
	t.Helper()
	ctx := context.Background()
	host := pluginhost.NewHost()
	if err := host.RegisterTransport("docs", &cliTestTransport{}); err != nil {
		t.Fatal(err)
	}
	if err := host.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close() })

	bridge := mcpbridge.NewBridge(host)
	handle, err := bridge.StartForRun(ctx, "run-cli-test", []string{"docs"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = handle.Close() })
	return handle
}

func buildFactoryToolBinary(t *testing.T) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "factory-tool")
	cmd := exec.Command("go", "build", "-o", binPath, ".")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build factory-tool failed: %v\n%s", err, string(out))
	}
	return binPath
}

func TestFactoryToolCLI_InvokesSameToolOverBridgeSocket(t *testing.T) {
	handle := startTestBridge(t)
	binPath := buildFactoryToolBinary(t)

	// Execute compiled CLI binary: `factory-tool call docs fetch --json '{"q":"x"}' --socket <sock>`
	cmd := exec.Command(binPath, "call", "docs", "fetch", "--json", `{"q":"x"}`, "--socket", handle.SocketPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("factory-tool call failed: %v\nstderr: %s", err, stderr.String())
	}

	// Call the exact same tool via MCP JSON-RPC POST /mcp?plugin=docs.
	httpClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", handle.SocketPath)
			},
		},
	}
	mcpReq := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"fetch","arguments":{"q":"x"}}}`
	resp, err := httpClient.Post("http://unix/mcp?plugin=docs", "application/json", strings.NewReader(mcpReq))
	if err != nil {
		t.Fatalf("POST /mcp: %v", err)
	}
	defer resp.Body.Close()
	var mcpOut struct {
		Result json.RawMessage      `json:"result"`
		Error  *pluginhost.RPCError `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&mcpOut); err != nil {
		t.Fatalf("decode MCP response: %v", err)
	}
	if mcpOut.Error != nil {
		t.Fatalf("MCP error: %+v", mcpOut.Error)
	}

	var cliJSON, mcpJSON any
	if err := json.Unmarshal(stdout.Bytes(), &cliJSON); err != nil {
		t.Fatalf("factory-tool stdout is not valid JSON (%q): %v", stdout.String(), err)
	}
	if err := json.Unmarshal(mcpOut.Result, &mcpJSON); err != nil {
		t.Fatalf("unmarshal mcp result: %v", err)
	}

	cliCanon, _ := json.Marshal(cliJSON)
	mcpCanon, _ := json.Marshal(mcpJSON)
	if !bytes.Equal(cliCanon, mcpCanon) {
		t.Fatalf("CLI output %s != MCP tool JSON %s", cliCanon, mcpCanon)
	}
	if !strings.Contains(string(cliCanon), "docs:fetch:x") {
		t.Fatalf("expected docs:fetch:x in output, got %s", cliCanon)
	}
}

func TestFactoryToolCLI_ListAndEnvFallback(t *testing.T) {
	handle := startTestBridge(t)
	binPath := buildFactoryToolBinary(t)

	cmd := exec.Command(binPath, "list")
	cmd.Env = append(os.Environ(), "FACTORY_TOOL_SOCKET="+handle.SocketPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("factory-tool list failed: %v\nstderr: %s", err, stderr.String())
	}

	var listed mcpbridge.ListToolsResponse
	if err := json.Unmarshal(stdout.Bytes(), &listed); err != nil {
		t.Fatalf("unmarshal list output (%q): %v", stdout.String(), err)
	}
	if len(listed.Tools) != 1 || listed.Tools[0].Plugin != "docs" || listed.Tools[0].Name != "fetch" {
		t.Fatalf("unexpected tools list: %+v", listed.Tools)
	}
}

func TestFactoryToolCLI_MCPStdioProxy(t *testing.T) {
	handle := startTestBridge(t)
	binPath := buildFactoryToolBinary(t)

	cmd := exec.Command(binPath, "mcp", "--socket", handle.SocketPath, "--plugin", "docs")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		t.Fatalf("start factory-tool mcp: %v", err)
	}

	requests := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fetch","arguments":{"q":"stdio"}}}`,
	}
	go func() {
		for _, line := range requests {
			_, _ = stdin.Write([]byte(line + "\n"))
		}
		_ = stdin.Close()
	}()

	var lines []string
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		txt := strings.TrimSpace(scanner.Text())
		if txt != "" {
			lines = append(lines, txt)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan stdout: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("factory-tool mcp exited with error: %v\nstderr: %s", err, stderr.String())
	}

	// Notification produces no output line, so exactly 3 responses.
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSON-RPC responses from mcp stdio proxy, got %d: %v", len(lines), lines)
	}

	var callResp struct {
		ID     int `json:"id"`
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *pluginhost.RPCError `json:"error"`
	}
	if err := json.Unmarshal([]byte(lines[2]), &callResp); err != nil {
		t.Fatalf("unmarshal tools/call response: %v", err)
	}
	if callResp.Error != nil || callResp.ID != 3 {
		t.Fatalf("unexpected tools/call response: %+v", callResp)
	}
	if len(callResp.Result.Content) != 1 || callResp.Result.Content[0].Text != "docs:fetch:stdio" {
		t.Fatalf("unexpected tools/call content: %+v", callResp.Result.Content)
	}
}

func TestFactoryToolCLI_ErrorCases(t *testing.T) {
	handle := startTestBridge(t)

	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"unknown-cmd"}, strings.NewReader(""), &stdout, &stderr); code == 0 {
		t.Fatal("expected non-zero exit for unknown subcommand")
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(context.Background(), []string{"call", "docs", "fetch", "--json", "{bad", "--socket", handle.SocketPath}, strings.NewReader(""), &stdout, &stderr); code == 0 {
		t.Fatal("expected non-zero exit for invalid --json payload")
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(context.Background(), []string{"call", "forbidden", "op", "--json", "{}", "--socket", handle.SocketPath}, strings.NewReader(""), &stdout, &stderr); code == 0 {
		t.Fatal("expected non-zero exit for unauthorized plugin call")
	}
}
