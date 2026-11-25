package mcpbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Ali4mini/software-factory/internal/pluginhost"
)

const (
	// MethodToolList is the plugin RPC method used to discover tools exposed by a tool plugin.
	MethodToolList = "tool.list"
	// MethodToolCall is the plugin RPC method used to invoke a tool exposed by a tool plugin.
	MethodToolCall = "tool.call"

	// EventToolCalled is the event type emitted on every tool invocation attempt.
	EventToolCalled = "tool_called"

	// DefaultContainerSocketPath is the Unix socket path inside devcontainers.
	DefaultContainerSocketPath = "/run/factory/tool.sock"
	// DefaultContainerToolBinaryPath is the read-only factory-tool CLI path inside devcontainers.
	DefaultContainerToolBinaryPath = "/usr/local/bin/factory-tool"
	// DefaultContainerMCPConfigPath is the read-only per-run MCP config path inside devcontainers.
	DefaultContainerMCPConfigPath = "/run/factory/mcp.json"

	// DefaultMCPProtocolVersion is the MCP protocol version returned on initialize.
	DefaultMCPProtocolVersion = "2024-11-05"

	maxBridgeBodyBytes = 4 * 1024 * 1024
)

// ToolDefinition describes a single MCP tool exported by a tool plugin.
type ToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
}

// ListedTool describes a tool exposed by an enabled plugin on GET /tools.
type ListedTool struct {
	Plugin      string          `json:"plugin"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
}

// ListToolsResponse is the JSON payload returned by GET /tools.
type ListToolsResponse struct {
	Tools []ListedTool `json:"tools"`
}

// CallToolRequest is the JSON payload accepted by POST /call.
type CallToolRequest struct {
	Plugin    string          `json:"plugin"`
	Tool      string          `json:"tool"`
	Name      string          `json:"name,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// ToolCalledEvent is emitted via Bridge's event logger for every tool call attempt.
type ToolCalledEvent struct {
	RunID         string `json:"run_id"`
	Plugin        string `json:"plugin"`
	Tool          string `json:"tool"`
	Status        string `json:"status"`
	Error         string `json:"error,omitempty"`
	ArgumentsJSON string `json:"arguments_json,omitempty"`
	ResultPreview string `json:"result_preview,omitempty"`
	DurationMS    int64  `json:"duration_ms"`
}

// EventLogger receives bridge events such as "tool_called".
type EventLogger func(eventType string, payload any)

// Bridge exposes host-managed `tool` plugins to sandboxed devcontainers over a
// per-run Unix domain socket serving both MCP JSON-RPC 2.0 and simple CLI endpoints.
type Bridge struct {
	host                    *pluginhost.Host
	eventLogger             EventLogger
	baseDir                 string
	containerSocketPath     string
	containerToolBinaryPath string
	hostMode                bool
}

// NewBridge creates a Bridge backed by host.
func NewBridge(host *pluginhost.Host) *Bridge {
	return &Bridge{
		host:                    host,
		containerSocketPath:     DefaultContainerSocketPath,
		containerToolBinaryPath: DefaultContainerToolBinaryPath,
	}
}

// WithEventLogger configures a callback invoked when bridge events (e.g. tool_called) occur.
func (b *Bridge) WithEventLogger(fn func(eventType string, payload any)) *Bridge {
	b.eventLogger = fn
	return b
}

// WithBaseDir overrides the parent directory under which per-run socket and MCP
// config directories (fmb-*) are created (e.g. <state_dir>/bridges for DooD).
func (b *Bridge) WithBaseDir(dir string) *Bridge {
	b.baseDir = strings.TrimSpace(dir)
	return b
}

// WithContainerSocketPath overrides the container-side socket path written into generated MCP configs.
func (b *Bridge) WithContainerSocketPath(path string) *Bridge {
	if trimmed := strings.TrimSpace(path); trimmed != "" {
		b.containerSocketPath = trimmed
	}
	return b
}

// WithContainerToolBinaryPath overrides the container-side factory-tool path written into generated MCP configs.
func (b *Bridge) WithContainerToolBinaryPath(path string) *Bridge {
	if trimmed := strings.TrimSpace(path); trimmed != "" {
		b.containerToolBinaryPath = trimmed
	}
	return b
}

// WithHostMode configures the bridge for sandbox.backend="host": generated MCP
// configs reference the actual host toolBinaryPath and the actual per-run Unix
// socket path rather than container mount paths (/usr/local/bin/factory-tool,
// /run/factory/tool.sock).
func (b *Bridge) WithHostMode(toolBinaryPath string) *Bridge {
	b.hostMode = true
	if trimmed := strings.TrimSpace(toolBinaryPath); trimmed != "" {
		b.containerToolBinaryPath = trimmed
	}
	return b
}

// SetHostMode dynamically toggles host-mode MCP path generation.
func (b *Bridge) SetHostMode(enabled bool, toolBinaryPath string) {
	b.hostMode = enabled
	if enabled {
		if trimmed := strings.TrimSpace(toolBinaryPath); trimmed != "" {
			b.containerToolBinaryPath = trimmed
		}
	} else {
		b.containerToolBinaryPath = "/usr/local/bin/factory-tool"
	}
}

// RunBridgeHandle represents an active per-run Unix socket bridge and generated MCP config file.
type RunBridgeHandle struct {
	RunID         string
	MCPConfigPath string
	SocketPath    string
	server        *runServer
}

// Close shuts down the per-run Unix socket server and removes its temporary socket and MCP config directory.
// Close is safe to call multiple times.
func (h RunBridgeHandle) Close() error {
	if h.server == nil {
		return nil
	}
	return h.server.Close()
}

type runServer struct {
	runID       string
	host        *pluginhost.Host
	eventLogger EventLogger
	plugins     []string
	allowed     map[string]struct{}

	runDir     string
	socketPath string
	listener   net.Listener
	httpServer *http.Server

	closeOnce sync.Once
	closeErr  error
}

type mcpServerEntry struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

type mcpConfigFile struct {
	MCPServers map[string]mcpServerEntry `json:"mcpServers"`
}

// StartForRun validates runID and toolPlugins, starts a per-run Unix domain socket
// server routing only to permitted toolPlugins, and writes a per-run MCP config JSON file.
func (b *Bridge) StartForRun(ctx context.Context, runID string, toolPlugins []string) (RunBridgeHandle, error) {
	if b == nil || b.host == nil {
		return RunBridgeHandle{}, errors.New("mcpbridge: plugin host is nil")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return RunBridgeHandle{}, err
		}
	}
	if err := validateRunID(runID); err != nil {
		return RunBridgeHandle{}, err
	}

	normalizedPlugins, allowedSet, err := b.validateToolPlugins(toolPlugins)
	if err != nil {
		return RunBridgeHandle{}, err
	}

	var runDir string
	if b.baseDir != "" {
		if err := os.MkdirAll(b.baseDir, 0o755); err != nil {
			return RunBridgeHandle{}, fmt.Errorf("mcpbridge: create bridge base dir %s: %w", b.baseDir, err)
		}
		runDir, err = os.MkdirTemp(b.baseDir, "fmb-")
	} else {
		runDir, err = os.MkdirTemp("", "fmb-")
	}
	if err != nil {
		return RunBridgeHandle{}, fmt.Errorf("mcpbridge: create temp run dir: %w", err)
	}
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			_ = os.RemoveAll(runDir)
		}
	}()

	if err := os.Chmod(runDir, 0o700); err != nil {
		return RunBridgeHandle{}, fmt.Errorf("mcpbridge: chmod run dir: %w", err)
	}

	socketPath := filepath.Join(runDir, "tool.sock")
	mcpSocketPath := b.containerSocketPath
	if b.hostMode {
		mcpSocketPath = socketPath
	}

	mcpConfigPath := filepath.Join(runDir, "mcp.json")
	if err := writeMCPConfig(mcpConfigPath, b.containerToolBinaryPath, mcpSocketPath, normalizedPlugins); err != nil {
		return RunBridgeHandle{}, err
	}

	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		return RunBridgeHandle{}, fmt.Errorf("mcpbridge: listen unix %s: %w", socketPath, err)
	}
	if err := os.Chmod(socketPath, 0o666); err != nil {
		_ = listener.Close()
		return RunBridgeHandle{}, fmt.Errorf("mcpbridge: chmod unix socket %s: %w", socketPath, err)
	}

	srv := &runServer{
		runID:       runID,
		host:        b.host,
		eventLogger: b.eventLogger,
		plugins:     normalizedPlugins,
		allowed:     allowedSet,
		runDir:      runDir,
		socketPath:  socketPath,
		listener:    listener,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/tools", srv.handleListTools)
	mux.HandleFunc("/call", srv.handleCallTool)
	mux.HandleFunc("/mcp", srv.handleMCP)

	srv.httpServer = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		_ = srv.httpServer.Serve(listener)
	}()

	cleanupOnErr = false
	return RunBridgeHandle{
		RunID:         runID,
		MCPConfigPath: mcpConfigPath,
		SocketPath:    socketPath,
		server:        srv,
	}, nil
}

func (b *Bridge) validateToolPlugins(toolPlugins []string) ([]string, map[string]struct{}, error) {
	if len(toolPlugins) == 0 {
		return nil, nil, errors.New("mcpbridge: at least one tool plugin is required")
	}

	seen := make(map[string]struct{}, len(toolPlugins))
	ordered := make([]string, 0, len(toolPlugins))
	for _, raw := range toolPlugins {
		name := strings.TrimSpace(raw)
		if name == "" {
			return nil, nil, errors.New("mcpbridge: tool plugin name must not be empty")
		}
		if _, dup := seen[name]; dup {
			continue
		}

		manifest, ok := b.host.Manifest(name)
		if !ok {
			return nil, nil, fmt.Errorf("mcpbridge: unknown or unstarted tool plugin %q", name)
		}
		if !hasToolCapability(manifest) {
			return nil, nil, fmt.Errorf("mcpbridge: plugin %q does not provide tool capability", name)
		}

		seen[name] = struct{}{}
		ordered = append(ordered, name)
	}
	return ordered, seen, nil
}

func hasToolCapability(m pluginhost.Manifest) bool {
	for _, capDecl := range m.Provides {
		if strings.TrimSpace(capDecl.Kind) == "tool" {
			return true
		}
	}
	return false
}

func validateRunID(runID string) error {
	trimmed := strings.TrimSpace(runID)
	if trimmed == "" {
		return errors.New("mcpbridge: runID is required")
	}
	if trimmed != runID {
		return fmt.Errorf("mcpbridge: runID %q must not have leading or trailing whitespace", runID)
	}
	if trimmed == "." || trimmed == ".." || strings.Contains(trimmed, "..") || strings.ContainsAny(trimmed, "/\\\x00") {
		return fmt.Errorf("mcpbridge: invalid runID %q", runID)
	}
	return nil
}

func writeMCPConfig(path, toolBinaryPath, containerSocketPath string, plugins []string) error {
	if strings.TrimSpace(toolBinaryPath) == "" {
		toolBinaryPath = DefaultContainerToolBinaryPath
	}
	if strings.TrimSpace(containerSocketPath) == "" {
		containerSocketPath = DefaultContainerSocketPath
	}

	cfg := mcpConfigFile{
		MCPServers: make(map[string]mcpServerEntry, len(plugins)),
	}
	for _, plugin := range plugins {
		cfg.MCPServers[plugin] = mcpServerEntry{
			Command: toolBinaryPath,
			Args:    []string{"mcp", "--socket", containerSocketPath, "--plugin", plugin},
		}
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("mcpbridge: marshal mcp config: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("mcpbridge: write mcp config %s: %w", path, err)
	}
	return nil
}

func (s *runServer) Close() error {
	s.closeOnce.Do(func() {
		var errs []error
		if s.httpServer != nil {
			shutCtx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			err := s.httpServer.Shutdown(shutCtx)
			cancel()
			if errors.Is(err, context.DeadlineExceeded) {
				err = s.httpServer.Close()
			}
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs = append(errs, err)
			}
		}
		if s.listener != nil {
			if err := s.listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				errs = append(errs, err)
			}
		}
		if s.runDir != "" {
			if err := os.RemoveAll(s.runDir); err != nil {
				errs = append(errs, err)
			}
		}
		s.closeErr = errors.Join(errs...)
	})
	return s.closeErr
}

func (s *runServer) isAllowed(plugin string) bool {
	_, ok := s.allowed[plugin]
	return ok
}

func (s *runServer) emitToolCalled(plugin, tool, status, errMsg, argsJSON, resultPreview string, duration time.Duration) {
	if s.eventLogger == nil {
		return
	}
	s.eventLogger(EventToolCalled, ToolCalledEvent{
		RunID:         s.runID,
		Plugin:        plugin,
		Tool:          tool,
		Status:        status,
		Error:         errMsg,
		ArgumentsJSON: truncateUTF8(argsJSON, 4096),
		ResultPreview: truncateUTF8(resultPreview, 2048),
		DurationMS:    duration.Milliseconds(),
	})
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && (s[cut]&0xc0) == 0x80 {
		cut--
	}
	return s[:cut]
}

func extractMCPResultPreview(normalized json.RawMessage) string {
	trimmed := bytes.TrimSpace(normalized)
	if len(trimmed) == 0 {
		return ""
	}
	var obj struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(trimmed, &obj) == nil && len(obj.Content) > 0 {
		var parts []string
		for _, c := range obj.Content {
			if t := strings.TrimSpace(c.Text); t != "" {
				parts = append(parts, t)
			}
		}
		if len(parts) > 0 {
			return truncateUTF8(strings.Join(parts, "\n"), 2048)
		}
	}
	return truncateUTF8(string(trimmed), 2048)
}

func (s *runServer) handleListTools(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	targetPlugin := strings.TrimSpace(r.URL.Query().Get("plugin"))
	if targetPlugin == "" {
		targetPlugin = strings.TrimSpace(r.Header.Get("X-Factory-Plugin"))
	}

	plugins := s.plugins
	if targetPlugin != "" {
		if !s.isAllowed(targetPlugin) {
			writeJSONError(w, http.StatusForbidden, fmt.Sprintf("plugin %q is not enabled for run %s", targetPlugin, s.runID))
			return
		}
		plugins = []string{targetPlugin}
	}

	listed := make([]ListedTool, 0)
	for _, p := range plugins {
		defs, err := s.listPluginTools(r.Context(), p)
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		for _, def := range defs {
			listed = append(listed, ListedTool{
				Plugin:      p,
				Name:        def.Name,
				Description: def.Description,
				InputSchema: def.InputSchema,
			})
		}
	}

	writeJSON(w, http.StatusOK, ListToolsResponse{Tools: listed})
}

func (s *runServer) handleCallTool(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	body, err := readBoundedBody(r.Body)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	var req CallToolRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}

	plugin := strings.TrimSpace(req.Plugin)
	toolName := strings.TrimSpace(req.Tool)
	if toolName == "" {
		toolName = strings.TrimSpace(req.Name)
	}
	if plugin == "" {
		writeJSONError(w, http.StatusBadRequest, "plugin is required")
		return
	}
	if toolName == "" {
		writeJSONError(w, http.StatusBadRequest, "tool is required")
		return
	}

	rawResult, rpcErr := s.invokeTool(r.Context(), plugin, toolName, req.Arguments)
	if rpcErr != nil {
		status := http.StatusBadGateway
		switch rpcErr.Code {
		case pluginhost.ErrCodePermissionDenied:
			status = http.StatusForbidden
		case pluginhost.ErrCodeInvalidParams:
			status = http.StatusBadRequest
		case pluginhost.ErrCodeMethodNotFound:
			status = http.StatusNotFound
		}
		writeJSONError(w, status, rpcErr.Message)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(rawResult)
}

type rawMCPRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func (s *runServer) handleMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	body, err := readBoundedBody(r.Body)
	if err != nil {
		writeRPCResponse(w, http.StatusBadRequest, nil, nil, &pluginhost.RPCError{
			Code:    pluginhost.ErrCodeInvalidRequest,
			Message: err.Error(),
		})
		return
	}

	var req rawMCPRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeRPCResponse(w, http.StatusOK, nil, nil, &pluginhost.RPCError{
			Code:    pluginhost.ErrCodeParseError,
			Message: "invalid JSON: " + err.Error(),
		})
		return
	}

	idBytes := bytes.TrimSpace(req.ID)
	isNotification := len(idBytes) == 0 || bytes.Equal(idBytes, []byte("null"))
	id := decodeID(req.ID)

	if req.JSONRPC != pluginhost.JSONRPCVersion || strings.TrimSpace(req.Method) == "" {
		if isNotification {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeRPCResponse(w, http.StatusOK, id, nil, &pluginhost.RPCError{
			Code:    pluginhost.ErrCodeInvalidRequest,
			Message: "invalid JSON-RPC 2.0 request",
		})
		return
	}

	if strings.HasPrefix(req.Method, "notifications/") || isNotification {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	scopedPlugin := strings.TrimSpace(r.URL.Query().Get("plugin"))
	if scopedPlugin == "" {
		scopedPlugin = strings.TrimSpace(r.Header.Get("X-Factory-Plugin"))
	}

	result, rpcErr := s.dispatchMCP(r.Context(), scopedPlugin, req.Method, req.Params)
	writeRPCResponse(w, http.StatusOK, id, result, rpcErr)
}

func (s *runServer) dispatchMCP(ctx context.Context, scopedPlugin, method string, rawParams json.RawMessage) (any, *pluginhost.RPCError) {
	switch method {
	case "initialize":
		return map[string]any{
			"protocolVersion": DefaultMCPProtocolVersion,
			"capabilities": map[string]any{
				"tools": map[string]any{},
			},
			"serverInfo": map[string]any{
				"name":    "factory-mcpbridge",
				"version": "1.0.0",
			},
		}, nil

	case "ping":
		return map[string]any{}, nil

	case "tools/list":
		if scopedPlugin != "" {
			if !s.isAllowed(scopedPlugin) {
				return nil, &pluginhost.RPCError{
					Code:    pluginhost.ErrCodePermissionDenied,
					Message: fmt.Sprintf("plugin %q is not enabled for run %s", scopedPlugin, s.runID),
				}
			}
			defs, err := s.listPluginTools(ctx, scopedPlugin)
			if err != nil {
				return nil, &pluginhost.RPCError{
					Code:    pluginhost.ErrCodeInternalError,
					Message: err.Error(),
				}
			}
			return map[string]any{"tools": defs}, nil
		}

		allTools := make([]ToolDefinition, 0)
		for _, p := range s.plugins {
			defs, err := s.listPluginTools(ctx, p)
			if err != nil {
				return nil, &pluginhost.RPCError{
					Code:    pluginhost.ErrCodeInternalError,
					Message: err.Error(),
				}
			}
			for _, def := range defs {
				def.Name = p + "__" + def.Name
				allTools = append(allTools, def)
			}
		}
		return map[string]any{"tools": allTools}, nil

	case "tools/call":
		var p struct {
			Plugin    string          `json:"plugin,omitempty"`
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments,omitempty"`
		}
		if len(bytes.TrimSpace(rawParams)) > 0 && !bytes.Equal(bytes.TrimSpace(rawParams), []byte("null")) {
			if err := json.Unmarshal(rawParams, &p); err != nil {
				return nil, &pluginhost.RPCError{
					Code:    pluginhost.ErrCodeInvalidParams,
					Message: "invalid tools/call params: " + err.Error(),
				}
			}
		}

		name := strings.TrimSpace(p.Name)
		if name == "" {
			return nil, &pluginhost.RPCError{
				Code:    pluginhost.ErrCodeInvalidParams,
				Message: "tools/call requires non-empty name",
			}
		}

		plugin, toolName, resolveErr := s.resolveToolTarget(ctx, scopedPlugin, strings.TrimSpace(p.Plugin), name)
		if resolveErr != nil {
			s.emitToolCalled(plugin, toolName, "error", resolveErr.Message, string(p.Arguments), "", 0)
			return nil, resolveErr
		}

		rawResult, rpcErr := s.invokeTool(ctx, plugin, toolName, p.Arguments)
		if rpcErr != nil {
			return nil, rpcErr
		}
		return rawResult, nil

	default:
		return nil, &pluginhost.RPCError{
			Code:    pluginhost.ErrCodeMethodNotFound,
			Message: "method not found: " + method,
		}
	}
}

func (s *runServer) resolveToolTarget(ctx context.Context, scopedPlugin, paramPlugin, rawName string) (string, string, *pluginhost.RPCError) {
	if scopedPlugin != "" {
		if !s.isAllowed(scopedPlugin) {
			return scopedPlugin, rawName, &pluginhost.RPCError{
				Code:    pluginhost.ErrCodePermissionDenied,
				Message: fmt.Sprintf("plugin %q is not enabled for run %s", scopedPlugin, s.runID),
			}
		}
		return scopedPlugin, rawName, nil
	}

	if paramPlugin != "" {
		if !s.isAllowed(paramPlugin) {
			return paramPlugin, rawName, &pluginhost.RPCError{
				Code:    pluginhost.ErrCodePermissionDenied,
				Message: fmt.Sprintf("plugin %q is not enabled for run %s", paramPlugin, s.runID),
			}
		}
		return paramPlugin, rawName, nil
	}

	for _, sep := range []string{"__", ".", "/"} {
		if plugin, tool, ok := strings.Cut(rawName, sep); ok && plugin != "" && tool != "" {
			if !s.isAllowed(plugin) {
				return plugin, tool, &pluginhost.RPCError{
					Code:    pluginhost.ErrCodePermissionDenied,
					Message: fmt.Sprintf("plugin %q is not enabled for run %s", plugin, s.runID),
				}
			}
			return plugin, tool, nil
		}
	}

	// Unqualified tool name in unscoped mode: look up unambiguously across enabled plugins.
	var matches []string
	for _, p := range s.plugins {
		defs, err := s.listPluginTools(ctx, p)
		if err != nil {
			continue
		}
		for _, d := range defs {
			if d.Name == rawName {
				matches = append(matches, p)
				break
			}
		}
	}
	if len(matches) == 1 {
		return matches[0], rawName, nil
	}
	if len(matches) > 1 {
		return "", rawName, &pluginhost.RPCError{
			Code:    pluginhost.ErrCodeInvalidParams,
			Message: fmt.Sprintf("ambiguous tool %q provided by multiple plugins (%s); qualify as <plugin>__%s", rawName, strings.Join(matches, ", "), rawName),
		}
	}
	return "", rawName, &pluginhost.RPCError{
		Code:    pluginhost.ErrCodeMethodNotFound,
		Message: fmt.Sprintf("unknown tool %q", rawName),
	}
}

func (s *runServer) listPluginTools(ctx context.Context, plugin string) ([]ToolDefinition, error) {
	if !s.isAllowed(plugin) {
		return nil, fmt.Errorf("plugin %q is not enabled for run %s", plugin, s.runID)
	}

	var raw struct {
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description,omitempty"`
			InputSchema json.RawMessage `json:"inputSchema,omitempty"`
			SnakeSchema json.RawMessage `json:"input_schema,omitempty"`
		} `json:"tools"`
	}
	if err := s.host.Call(ctx, plugin, MethodToolList, struct{}{}, &raw); err != nil {
		return nil, fmt.Errorf("tool.list on plugin %q: %w", plugin, err)
	}

	defs := make([]ToolDefinition, 0, len(raw.Tools))
	for _, item := range raw.Tools {
		name := strings.TrimSpace(item.Name)
		if name == "" {
			continue
		}
		schema := bytes.TrimSpace(item.InputSchema)
		if len(schema) == 0 {
			schema = bytes.TrimSpace(item.SnakeSchema)
		}
		if len(schema) == 0 || bytes.Equal(schema, []byte("null")) {
			schema = json.RawMessage(`{"type":"object"}`)
		}
		defs = append(defs, ToolDefinition{
			Name:        name,
			Description: item.Description,
			InputSchema: slices.Clone(schema),
		})
	}
	return defs, nil
}

func (s *runServer) invokeTool(ctx context.Context, plugin, tool string, rawArgs json.RawMessage) (json.RawMessage, *pluginhost.RPCError) {
	start := time.Now()

	args := bytes.TrimSpace(rawArgs)
	if len(args) == 0 || bytes.Equal(args, []byte("null")) {
		args = json.RawMessage(`{}`)
	}
	argsStr := string(args)

	if !s.isAllowed(plugin) {
		msg := fmt.Sprintf("plugin %q is not enabled for run %s", plugin, s.runID)
		s.emitToolCalled(plugin, tool, "error", msg, argsStr, "", time.Since(start))
		return nil, &pluginhost.RPCError{
			Code:    pluginhost.ErrCodePermissionDenied,
			Message: msg,
		}
	}

	params := struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}{
		Name:      tool,
		Arguments: args,
	}

	var rawResult json.RawMessage
	if err := s.host.Call(ctx, plugin, MethodToolCall, params, &rawResult); err != nil {
		s.emitToolCalled(plugin, tool, "error", err.Error(), argsStr, "", time.Since(start))
		var rpcErr *pluginhost.RPCError
		if errors.As(err, &rpcErr) && rpcErr != nil {
			return nil, rpcErr
		}
		return nil, &pluginhost.RPCError{
			Code:    pluginhost.ErrCodeInternalError,
			Message: err.Error(),
		}
	}

	normalized, isToolErr := normalizeMCPToolResult(rawResult)
	preview := extractMCPResultPreview(normalized)
	if isToolErr {
		errMsg := preview
		if errMsg == "" {
			errMsg = "tool returned isError=true"
		}
		s.emitToolCalled(plugin, tool, "error", errMsg, argsStr, preview, time.Since(start))
	} else {
		s.emitToolCalled(plugin, tool, "ok", "", argsStr, preview, time.Since(start))
	}
	return normalized, nil
}

func normalizeMCPToolResult(raw json.RawMessage) (json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return json.RawMessage(`{"content":[],"isError":false}`), false
	}

	var obj struct {
		Content json.RawMessage `json:"content"`
		IsError bool            `json:"isError"`
	}
	if err := json.Unmarshal(trimmed, &obj); err == nil && len(bytes.TrimSpace(obj.Content)) > 0 && bytes.TrimSpace(obj.Content)[0] == '[' {
		return trimmed, obj.IsError
	}

	wrapped, err := json.Marshal(struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}{
		Content: []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{
			{Type: "text", Text: string(trimmed)},
		},
		IsError: false,
	})
	if err != nil {
		return json.RawMessage(`{"content":[],"isError":false}`), false
	}
	return wrapped, false
}

func readBoundedBody(r io.Reader) ([]byte, error) {
	limited := io.LimitReader(r, maxBridgeBodyBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("read request body: %w", err)
	}
	if len(data) > maxBridgeBodyBytes {
		return nil, fmt.Errorf("request body exceeds %d bytes", maxBridgeBodyBytes)
	}
	return data, nil
}

func decodeID(raw json.RawMessage) any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var id any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&id); err != nil {
		return nil
	}
	return id
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	data, _ := json.Marshal(map[string]string{"error": msg})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func writeRPCResponse(w http.ResponseWriter, status int, id any, result any, rpcErr *pluginhost.RPCError) {
	resp := pluginhost.RPCResponse{
		JSONRPC: pluginhost.JSONRPCVersion,
		ID:      id,
		Error:   rpcErr,
	}
	if rpcErr == nil {
		switch v := result.(type) {
		case json.RawMessage:
			resp.Result = v
		default:
			raw, err := json.Marshal(v)
			if err != nil {
				resp.Error = &pluginhost.RPCError{
					Code:    pluginhost.ErrCodeInternalError,
					Message: "marshal result: " + err.Error(),
				}
			} else {
				resp.Result = raw
			}
		}
	}

	data, err := json.Marshal(resp)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}
