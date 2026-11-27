package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"

	"github.com/Ali4mini/software-factory/internal/pluginhost"
)

const (
	methodGitHubOpenPR   = "github.open_pr"
	methodGitHubMergePR  = "github.merge_pr"
	methodGitHubAddLabel = "github.add_label"
)

type rawRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	client := NewGitHubClientFromEnv()
	if err := serveStdio(context.Background(), client, os.Stdin, os.Stdout, logger); err != nil {
		logger.Error("github plugin stdio server failed", "error", err)
		os.Exit(1)
	}
}

func serveStdio(ctx context.Context, client *GitHubClient, in io.Reader, out io.Writer, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}

	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), pluginhost.MaxRPCLineBytes)

	var (
		writeMu sync.Mutex
		wg      sync.WaitGroup
	)

	writeResp := func(id any, result any, rpcErr *pluginhost.RPCError) {
		resp := pluginhost.RPCResponse{
			JSONRPC: pluginhost.JSONRPCVersion,
			ID:      id,
			Error:   rpcErr,
		}
		if rpcErr == nil {
			raw, err := json.Marshal(result)
			if err != nil {
				resp.Error = &pluginhost.RPCError{
					Code:    pluginhost.ErrCodeInternalError,
					Message: "marshal result: " + err.Error(),
				}
			} else {
				resp.Result = raw
			}
		}

		payload, err := json.Marshal(resp)
		if err != nil {
			logger.Error("marshal json-rpc response failed", "error", err)
			return
		}
		payload = append(payload, '\n')

		writeMu.Lock()
		_, wErr := out.Write(payload)
		writeMu.Unlock()
		if wErr != nil {
			logger.Error("write json-rpc response failed", "error", wErr)
		}
	}

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}

		var req rawRPCRequest
		if err := json.Unmarshal(line, &req); err != nil {
			writeResp(nil, nil, &pluginhost.RPCError{
				Code:    pluginhost.ErrCodeParseError,
				Message: "invalid JSON: " + err.Error(),
			})
			continue
		}

		if req.JSONRPC != pluginhost.JSONRPCVersion || req.Method == "" {
			writeResp(decodeID(req.ID), nil, &pluginhost.RPCError{
				Code:    pluginhost.ErrCodeInvalidRequest,
				Message: "invalid JSON-RPC 2.0 request",
			})
			continue
		}

		// Requests without an ID are JSON-RPC notifications; execute without replying.
		isNotification := len(bytes.TrimSpace(req.ID)) == 0 || bytes.Equal(bytes.TrimSpace(req.ID), []byte("null"))
		reqCopy := req

		wg.Add(1)
		go func() {
			defer wg.Done()
			res, rpcErr := dispatchRPC(ctx, client, reqCopy.Method, reqCopy.Params)
			if !isNotification {
				writeResp(decodeID(reqCopy.ID), res, rpcErr)
			}
		}()
	}

	wg.Wait()
	if err := scanner.Err(); err != nil {
		return err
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

func decodeParams(raw json.RawMessage, dst any) *pluginhost.RPCError {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return &pluginhost.RPCError{
			Code:    pluginhost.ErrCodeInvalidParams,
			Message: "invalid params: " + err.Error(),
		}
	}
	return nil
}

func dispatchRPC(ctx context.Context, client *GitHubClient, method string, rawParams json.RawMessage) (any, *pluginhost.RPCError) {
	switch method {
	case pluginhost.MethodPluginManifest:
		return pluginhost.Manifest{
			Name:    "github",
			Version: "0.1.0",
			API:     "^1",
			Provides: []pluginhost.Capability{
				{Kind: "source"},
				{Kind: "sink"},
			},
			Permissions: pluginhost.Permissions{
				Network:    []string{"api.github.com"},
				Filesystem: "none",
			},
		}, nil

	case pluginhost.MethodPluginHealth:
		return pluginhost.HealthStatus{
			OK:     true,
			Detail: "ready",
		}, nil

	case pluginhost.MethodSourcePoll:
		var params SourcePollParams
		if rpcErr := decodeParams(rawParams, &params); rpcErr != nil {
			return nil, rpcErr
		}
		res, err := client.Poll(ctx, params)
		if err != nil {
			return nil, mapClientError(err)
		}
		return res, nil

	case pluginhost.MethodSourceCreateIssue:
		var params CreateIssueParams
		if rpcErr := decodeParams(rawParams, &params); rpcErr != nil {
			return nil, rpcErr
		}
		res, err := client.CreateIssue(ctx, params)
		if err != nil {
			return nil, mapClientError(err)
		}
		return res, nil

	case pluginhost.MethodSourceListIssues:
		var params ListIssuesParams
		if rpcErr := decodeParams(rawParams, &params); rpcErr != nil {
			return nil, rpcErr
		}
		res, err := client.ListOpenIssues(ctx, params)
		if err != nil {
			return nil, mapClientError(err)
		}
		return res, nil

	case pluginhost.MethodSinkPostComment:
		var params PostCommentParams
		if rpcErr := decodeParams(rawParams, &params); rpcErr != nil {
			return nil, rpcErr
		}
		res, err := client.PostComment(ctx, params)
		if err != nil {
			return nil, mapClientError(err)
		}
		return res, nil

	case pluginhost.MethodSinkNotify:
		var params NotifyParams
		if rpcErr := decodeParams(rawParams, &params); rpcErr != nil {
			return nil, rpcErr
		}
		res, err := client.Notify(ctx, params)
		if err != nil {
			return nil, mapClientError(err)
		}
		return res, nil

	case methodGitHubOpenPR:
		var params OpenPRParams
		if rpcErr := decodeParams(rawParams, &params); rpcErr != nil {
			return nil, rpcErr
		}
		res, err := client.OpenPR(ctx, params)
		if err != nil {
			return nil, mapClientError(err)
		}
		return res, nil

	case methodGitHubMergePR:
		var params MergePRParams
		if rpcErr := decodeParams(rawParams, &params); rpcErr != nil {
			return nil, rpcErr
		}
		res, err := client.MergePR(ctx, params)
		if err != nil {
			return nil, mapClientError(err)
		}
		return res, nil

	case methodGitHubAddLabel:
		var params AddLabelParams
		if rpcErr := decodeParams(rawParams, &params); rpcErr != nil {
			return nil, rpcErr
		}
		res, err := client.AddLabel(ctx, params)
		if err != nil {
			return nil, mapClientError(err)
		}
		return res, nil

	default:
		return nil, &pluginhost.RPCError{
			Code:    pluginhost.ErrCodeMethodNotFound,
			Message: "method not found: " + method,
		}
	}
}

func mapClientError(err error) *pluginhost.RPCError {
	var valErr *ValidationError
	if errors.As(err, &valErr) {
		return &pluginhost.RPCError{
			Code:    pluginhost.ErrCodeInvalidParams,
			Message: valErr.Error(),
		}
	}

	var apiErr *GitHubAPIError
	if errors.As(err, &apiErr) {
		code := pluginhost.ErrCodeInternalError
		switch {
		case apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden:
			code = pluginhost.ErrCodePermissionDenied
		case apiErr.StatusCode == http.StatusTooManyRequests || apiErr.StatusCode >= 500:
			code = pluginhost.ErrCodeUpstreamTransient
		}
		return &pluginhost.RPCError{
			Code:    code,
			Message: apiErr.Error(),
		}
	}

	var netErr net.Error
	if errors.As(err, &netErr) || errors.Is(err, context.DeadlineExceeded) {
		return &pluginhost.RPCError{
			Code:    pluginhost.ErrCodeUpstreamTransient,
			Message: err.Error(),
		}
	}

	return &pluginhost.RPCError{
		Code:    pluginhost.ErrCodeInternalError,
		Message: err.Error(),
	}
}
