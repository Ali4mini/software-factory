package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	jsonRPCVersion = "2.0"
	maxRPCLineBytes = 4 * 1024 * 1024

	errCodeParseError        = -32700
	errCodeInvalidRequest    = -32600
	errCodeMethodNotFound    = -32601
	errCodeInvalidParams     = -32602
	errCodeInternalError     = -32603
	errCodeUpstreamTransient = -32003
)

type capability struct {
	Kind string `json:"kind"`
	Role string `json:"role,omitempty"`
}

type runtimeConfig struct {
	Type     string   `json:"type,omitempty"`
	Image    string   `json:"image,omitempty"`
	Protocol string   `json:"protocol,omitempty"`
	Command  []string `json:"command,omitempty"`
}

type permissions struct {
	Network    []string `json:"network,omitempty"`
	Secrets    []string `json:"secrets,omitempty"`
	Filesystem string   `json:"filesystem,omitempty"`
}

type manifest struct {
	Name        string         `json:"name"`
	Version     string         `json:"version"`
	API         string         `json:"api"`
	Provides    []capability   `json:"provides"`
	Runtime     *runtimeConfig `json:"runtime,omitempty"`
	Permissions permissions    `json:"permissions"`
	Hooks       []string       `json:"hooks,omitempty"`
}

var pluginManifest = manifest{
	Name:    "webhook-sink",
	Version: "1.0.0",
	API:     "^1",
	Provides: []capability{
		{Kind: "sink"},
	},
	Runtime: &runtimeConfig{
		Type:     "container",
		Image:    "ghcr.io/agency/factory-plugin-webhook-sink:1.0.0",
		Protocol: "http",
	},
	Permissions: permissions{
		Network:    []string{"api.telegram.org", "hooks.slack.com"},
		Secrets:    []string{"WEBHOOK_URL"},
		Filesystem: "none",
	},
	Hooks: []string{"on_pr_opened", "on_human_needed", "on_run_finished"},
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message)
}

type notifyParams struct {
	Repo      string `json:"repo,omitempty"`
	IssueOrPR int    `json:"issue_or_pr,omitempty"`
	EventType string `json:"event_type"`
	RunID     string `json:"run_id"`
	Summary   string `json:"summary"`
	URL       string `json:"url,omitempty"`
}

type hookEmitParams struct {
	Hook  string `json:"hook"`
	Event any    `json:"event"`
}

type server struct {
	logger     *slog.Logger
	httpClient *http.Client
	webhookURL string
	format     string
	chatID     string
}

func newServer(logger *slog.Logger) *server {
	timeout := 5 * time.Second
	if raw := strings.TrimSpace(os.Getenv("WEBHOOK_TIMEOUT")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			timeout = d
		}
	}
	format := strings.ToLower(strings.TrimSpace(os.Getenv("WEBHOOK_FORMAT")))
	if format == "" {
		format = "generic"
	}
	return &server{
		logger:     logger,
		httpClient: &http.Client{Timeout: timeout},
		webhookURL: strings.TrimSpace(os.Getenv("WEBHOOK_URL")),
		format:     format,
		chatID:     strings.TrimSpace(os.Getenv("TELEGRAM_CHAT_ID")),
	}
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	stdioMode := flag.Bool("stdio", false, "run JSON-RPC 2.0 server over stdin/stdout")
	listenAddr := flag.String("listen", strings.TrimSpace(os.Getenv("FACTORY_PLUGIN_LISTEN")), "HTTP JSON-RPC listen address (e.g. :8080)")
	flag.Parse()

	srv := newServer(logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if !*stdioMode && strings.TrimSpace(*listenAddr) != "" {
		if err := srv.serveHTTP(ctx, strings.TrimSpace(*listenAddr)); err != nil {
			logger.Error("webhook-sink http server failed", "error", err)
			os.Exit(1)
		}
		return
	}

	if err := srv.serveStdio(ctx, os.Stdin, os.Stdout); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("webhook-sink stdio server failed", "error", err)
		os.Exit(1)
	}
}

func (s *server) serveStdio(ctx context.Context, r io.Reader, w io.Writer) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), maxRPCLineBytes)

	var (
		writeMu sync.Mutex
		wg      sync.WaitGroup
	)

	writeResp := func(resp rpcResponse) {
		payload, err := json.Marshal(resp)
		if err != nil {
			s.logger.Error("marshal json-rpc response failed", "error", err)
			return
		}
		payload = append(payload, '\n')
		writeMu.Lock()
		_, wErr := w.Write(payload)
		writeMu.Unlock()
		if wErr != nil {
			s.logger.Error("write json-rpc response failed", "error", wErr)
		}
	}

	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			wg.Wait()
			return err
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}

		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			writeResp(rpcResponse{
				JSONRPC: jsonRPCVersion,
				ID:      nil,
				Error: &rpcError{
					Code:    errCodeParseError,
					Message: "invalid JSON: " + err.Error(),
				},
			})
			continue
		}

		idBytes := bytes.TrimSpace(req.ID)
		isNotification := len(idBytes) == 0 || bytes.Equal(idBytes, []byte("null"))

		if req.JSONRPC != jsonRPCVersion || strings.TrimSpace(req.Method) == "" {
			if !isNotification {
				writeResp(rpcResponse{
					JSONRPC: jsonRPCVersion,
					ID:      decodeID(req.ID),
					Error: &rpcError{
						Code:    errCodeInvalidRequest,
						Message: "invalid JSON-RPC 2.0 request",
					},
				})
			}
			continue
		}

		reqCopy := req
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp := s.handleRequest(ctx, reqCopy)
			if !isNotification {
				writeResp(resp)
			}
		}()
	}

	wg.Wait()
	if err := scanner.Err(); err != nil {
		return err
	}
	return ctx.Err()
}

func (s *server) serveHTTP(ctx context.Context, addr string) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeJSONHTTP(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/rpc", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxRPCLineBytes))
		if err != nil {
			writeJSONHTTP(w, http.StatusBadRequest, rpcResponse{
				JSONRPC: jsonRPCVersion,
				ID:      nil,
				Error:   &rpcError{Code: errCodeParseError, Message: "read body: " + err.Error()},
			})
			return
		}
		var req rpcRequest
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSONHTTP(w, http.StatusOK, rpcResponse{
				JSONRPC: jsonRPCVersion,
				ID:      nil,
				Error:   &rpcError{Code: errCodeParseError, Message: "invalid JSON: " + err.Error()},
			})
			return
		}

		idBytes := bytes.TrimSpace(req.ID)
		isNotification := len(idBytes) == 0 || bytes.Equal(idBytes, []byte("null"))

		if req.JSONRPC != jsonRPCVersion || strings.TrimSpace(req.Method) == "" {
			if isNotification {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			writeJSONHTTP(w, http.StatusOK, rpcResponse{
				JSONRPC: jsonRPCVersion,
				ID:      decodeID(req.ID),
				Error:   &rpcError{Code: errCodeInvalidRequest, Message: "invalid JSON-RPC 2.0 request"},
			})
			return
		}

		resp := s.handleRequest(r.Context(), req)
		if isNotification {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSONHTTP(w, http.StatusOK, resp)
	})

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		s.logger.Info("webhook-sink listening", "addr", addr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutdownCtx)
	}
}

func (s *server) handleRequest(ctx context.Context, req rpcRequest) rpcResponse {
	id := decodeID(req.ID)
	result, rpcErr := s.dispatch(ctx, strings.TrimSpace(req.Method), req.Params)
	if rpcErr != nil {
		return rpcResponse{
			JSONRPC: jsonRPCVersion,
			ID:      id,
			Error:   rpcErr,
		}
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return rpcResponse{
			JSONRPC: jsonRPCVersion,
			ID:      id,
			Error: &rpcError{
				Code:    errCodeInternalError,
				Message: "marshal result: " + err.Error(),
			},
		}
	}
	return rpcResponse{
		JSONRPC: jsonRPCVersion,
		ID:      id,
		Result:  raw,
	}
}

func (s *server) dispatch(ctx context.Context, method string, rawParams json.RawMessage) (any, *rpcError) {
	switch method {
	case "plugin.manifest":
		return pluginManifest, nil
	case "plugin.health":
		detail := "webhook-sink ready (dry-run mode: WEBHOOK_URL unset)"
		if s.webhookURL != "" {
			detail = "webhook-sink ready (webhook configured)"
		}
		return map[string]any{
			"ok":     true,
			"detail": detail,
		}, nil
	case "sink.notify":
		var p notifyParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		return s.handleSinkNotify(ctx, p)
	case "hook.emit":
		var p hookEmitParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		return s.handleHookEmit(ctx, p)
	default:
		return nil, &rpcError{
			Code:    errCodeMethodNotFound,
			Message: "method not found: " + method,
		}
	}
}

func (s *server) handleSinkNotify(ctx context.Context, p notifyParams) (any, *rpcError) {
	text := formatNotifyText(p)
	payload := map[string]any{
		"source":     "software-factory",
		"method":     "sink.notify",
		"event_type": p.EventType,
		"run_id":     p.RunID,
		"summary":    p.Summary,
		"text":       text,
		"timestamp":  time.Now().UTC().Format(time.RFC3339),
	}
	if p.URL != "" {
		payload["url"] = p.URL
	}
	if p.Repo != "" {
		payload["repo"] = p.Repo
	}
	if p.IssueOrPR > 0 {
		payload["issue_or_pr"] = p.IssueOrPR
	}
	if s.format == "telegram" && s.chatID != "" {
		payload["chat_id"] = s.chatID
	}

	if err := s.deliverWebhook(ctx, payload); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

func (s *server) handleHookEmit(ctx context.Context, p hookEmitParams) (any, *rpcError) {
	hookName := strings.TrimSpace(p.Hook)
	if hookName == "" {
		return nil, &rpcError{
			Code:    errCodeInvalidParams,
			Message: "hook name is required",
		}
	}
	text := fmt.Sprintf("[factory] hook=%s", hookName)
	if p.Event != nil {
		if b, err := json.Marshal(p.Event); err == nil {
			text = fmt.Sprintf("[factory] hook=%s event=%s", hookName, string(b))
		}
	}
	payload := map[string]any{
		"source":    "software-factory",
		"method":    "hook.emit",
		"hook":      hookName,
		"event":     p.Event,
		"text":      text,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	}
	if s.format == "telegram" && s.chatID != "" {
		payload["chat_id"] = s.chatID
	}

	if err := s.deliverWebhook(ctx, payload); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

func (s *server) deliverWebhook(ctx context.Context, payload map[string]any) *rpcError {
	if s.webhookURL == "" {
		s.logger.Info("dry-run webhook notification", "method", payload["method"], "hook", payload["hook"], "event_type", payload["event_type"], "run_id", payload["run_id"])
		return nil
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return &rpcError{
			Code:    errCodeInternalError,
			Message: "marshal webhook payload: " + err.Error(),
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.webhookURL, bytes.NewReader(body))
	if err != nil {
		return &rpcError{
			Code:    errCodeInvalidParams,
			Message: "invalid WEBHOOK_URL: " + err.Error(),
		}
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return &rpcError{
			Code:    errCodeUpstreamTransient,
			Message: "webhook POST failed: " + err.Error(),
		}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.StatusCode >= 400 {
		return &rpcError{
			Code:    errCodeUpstreamTransient,
			Message: fmt.Sprintf("webhook returned HTTP %d", resp.StatusCode),
		}
	}
	return nil
}

func formatNotifyText(p notifyParams) string {
	var parts []string
	if p.EventType != "" {
		parts = append(parts, "["+p.EventType+"]")
	} else {
		parts = append(parts, "[factory]")
	}
	if p.RunID != "" {
		parts = append(parts, "run="+p.RunID)
	}
	if p.Summary != "" {
		parts = append(parts, p.Summary)
	}
	if p.URL != "" {
		parts = append(parts, p.URL)
	}
	return strings.Join(parts, " ")
}

func decodeParams(raw json.RawMessage, dst any) *rpcError {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return &rpcError{
			Code:    errCodeInvalidParams,
			Message: "invalid params: " + err.Error(),
		}
	}
	return nil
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

func writeJSONHTTP(w http.ResponseWriter, status int, payload any) {
	b, err := json.Marshal(payload)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}
