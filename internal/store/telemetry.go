package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// MaxToolCallArgumentsBytes caps persisted tool call arguments JSON.
	MaxToolCallArgumentsBytes = 4096
	// MaxToolCallResultPreviewBytes caps persisted tool call result preview text.
	MaxToolCallResultPreviewBytes = 2048
)

// ToolCall represents a single MCP/tool invocation recorded in tool_calls.
type ToolCall struct {
	ID            int64     `json:"id"`
	RunID         string    `json:"run_id"`
	StepID        string    `json:"step_id,omitempty"`
	Plugin        string    `json:"plugin"`
	Tool          string    `json:"tool"`
	Status        string    `json:"status"` // ok | error
	Error         string    `json:"error,omitempty"`
	ArgumentsJSON string    `json:"arguments_json,omitempty"`
	ResultPreview string    `json:"result_preview,omitempty"`
	DurationMS    int64     `json:"duration_ms"`
	CreatedAt     time.Time `json:"created_at"`
}

// LLMRequest represents a single proxied LLM API request recorded in llm_requests.
type LLMRequest struct {
	ID                  int64     `json:"id"`
	RunID               string    `json:"run_id"`
	StepID              string    `json:"step_id,omitempty"`
	Provider            string    `json:"provider"`
	Model               string    `json:"model,omitempty"`
	Path                string    `json:"path,omitempty"`
	StatusCode          int       `json:"status_code"`
	TokensIn            int64     `json:"tokens_in"`
	TokensOut           int64     `json:"tokens_out"`
	CacheReadTokens     int64     `json:"cache_read_tokens"`
	CacheCreationTokens int64     `json:"cache_creation_tokens"`
	CacheHit            bool      `json:"cache_hit"`
	EstimatedCostUSD    float64   `json:"estimated_cost_usd"`
	DurationMS          int64     `json:"duration_ms"`
	Error               string    `json:"error,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
}

// RecordToolCall inserts a tool call record into tool_calls and returns its ID.
func (s *Store) RecordToolCall(ctx context.Context, tc ToolCall) (int64, error) {
	if s == nil || s.db == nil {
		return 0, errors.New("store: database is not initialized")
	}
	tc.RunID = strings.TrimSpace(tc.RunID)
	if tc.RunID == "" {
		return 0, errors.New("store: tool call run_id is required")
	}
	tc.Plugin = strings.TrimSpace(tc.Plugin)
	tc.Tool = strings.TrimSpace(tc.Tool)
	if tc.Status == "" {
		if tc.Error != "" {
			tc.Status = "error"
		} else {
			tc.Status = "ok"
		}
	}
	argsJSON := strings.TrimSpace(tc.ArgumentsJSON)
	if argsJSON == "" {
		argsJSON = "{}"
	} else {
		argsJSON, _ = TruncateInlinePreview(argsJSON, MaxToolCallArgumentsBytes)
	}
	preview, _ := TruncateInlinePreview(tc.ResultPreview, MaxToolCallResultPreviewBytes)
	if tc.CreatedAt.IsZero() {
		tc.CreatedAt = time.Now().UTC()
	} else {
		tc.CreatedAt = tc.CreatedAt.UTC()
	}

	res, err := s.db.ExecContext(ctx, `
		INSERT INTO tool_calls (
			run_id, step_id, plugin, tool, status, error, arguments_json, result_preview, duration_ms, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		tc.RunID,
		nullString(tc.StepID),
		tc.Plugin,
		tc.Tool,
		tc.Status,
		tc.Error,
		argsJSON,
		preview,
		tc.DurationMS,
		formatTime(tc.CreatedAt),
	)
	if err != nil {
		return 0, fmt.Errorf("store: record tool call: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: tool call last insert id: %w", err)
	}
	return id, nil
}

// ListToolCalls returns tool calls for runID (or all runs when runID is empty),
// ordered chronologically by id ASC. When limit > 0, at most limit rows are returned.
func (s *Store) ListToolCalls(ctx context.Context, runID string, limit int) ([]ToolCall, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}
	var (
		query string
		args  []any
	)
	if strings.TrimSpace(runID) != "" {
		query = `
			SELECT id, run_id, step_id, plugin, tool, status, error, arguments_json, result_preview, duration_ms, created_at
			FROM tool_calls
			WHERE run_id = ?
			ORDER BY id ASC`
		args = append(args, strings.TrimSpace(runID))
	} else {
		query = `
			SELECT id, run_id, step_id, plugin, tool, status, error, arguments_json, result_preview, duration_ms, created_at
			FROM tool_calls
			ORDER BY id ASC`
	}
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list tool calls: %w", err)
	}
	defer rows.Close()

	calls := []ToolCall{}
	for rows.Next() {
		var (
			tc           ToolCall
			stepIDNull   sql.NullString
			createdAtStr string
		)
		if err := rows.Scan(
			&tc.ID,
			&tc.RunID,
			&stepIDNull,
			&tc.Plugin,
			&tc.Tool,
			&tc.Status,
			&tc.Error,
			&tc.ArgumentsJSON,
			&tc.ResultPreview,
			&tc.DurationMS,
			&createdAtStr,
		); err != nil {
			return nil, fmt.Errorf("store: scan tool call: %w", err)
		}
		tc.StepID = stepIDNull.String
		tc.CreatedAt, err = parseTime(createdAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse tool call created_at: %w", err)
		}
		calls = append(calls, tc)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate tool calls: %w", err)
	}
	return calls, nil
}

// RecordLLMRequest inserts an LLM proxy request record into llm_requests and returns its ID.
func (s *Store) RecordLLMRequest(ctx context.Context, req LLMRequest) (int64, error) {
	if s == nil || s.db == nil {
		return 0, errors.New("store: database is not initialized")
	}
	req.RunID = strings.TrimSpace(req.RunID)
	if req.RunID == "" {
		return 0, errors.New("store: llm request run_id is required")
	}
	if req.CreatedAt.IsZero() {
		req.CreatedAt = time.Now().UTC()
	} else {
		req.CreatedAt = req.CreatedAt.UTC()
	}
	cacheHitInt := 0
	if req.CacheHit || req.CacheReadTokens > 0 {
		cacheHitInt = 1
	}

	res, err := s.db.ExecContext(ctx, `
		INSERT INTO llm_requests (
			run_id, step_id, provider, model, path, status_code,
			tokens_in, tokens_out, cache_read_tokens, cache_creation_tokens,
			cache_hit, estimated_cost_usd, duration_ms, error, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		req.RunID,
		nullString(req.StepID),
		strings.TrimSpace(req.Provider),
		strings.TrimSpace(req.Model),
		strings.TrimSpace(req.Path),
		req.StatusCode,
		req.TokensIn,
		req.TokensOut,
		req.CacheReadTokens,
		req.CacheCreationTokens,
		cacheHitInt,
		req.EstimatedCostUSD,
		req.DurationMS,
		req.Error,
		formatTime(req.CreatedAt),
	)
	if err != nil {
		return 0, fmt.Errorf("store: record llm request: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: llm request last insert id: %w", err)
	}
	return id, nil
}

// ListLLMRequests returns LLM requests for runID (or all runs when runID is empty),
// ordered chronologically by id ASC. When limit > 0, at most limit rows are returned.
func (s *Store) ListLLMRequests(ctx context.Context, runID string, limit int) ([]LLMRequest, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}
	var (
		query string
		args  []any
	)
	if strings.TrimSpace(runID) != "" {
		query = `
			SELECT id, run_id, step_id, provider, model, path, status_code,
				tokens_in, tokens_out, cache_read_tokens, cache_creation_tokens,
				cache_hit, estimated_cost_usd, duration_ms, error, created_at
			FROM llm_requests
			WHERE run_id = ?
			ORDER BY id ASC`
		args = append(args, strings.TrimSpace(runID))
	} else {
		query = `
			SELECT id, run_id, step_id, provider, model, path, status_code,
				tokens_in, tokens_out, cache_read_tokens, cache_creation_tokens,
				cache_hit, estimated_cost_usd, duration_ms, error, created_at
			FROM llm_requests
			ORDER BY id ASC`
	}
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list llm requests: %w", err)
	}
	defer rows.Close()

	reqs := []LLMRequest{}
	for rows.Next() {
		var (
			r            LLMRequest
			stepIDNull   sql.NullString
			cacheHitInt  int
			createdAtStr string
		)
		if err := rows.Scan(
			&r.ID,
			&r.RunID,
			&stepIDNull,
			&r.Provider,
			&r.Model,
			&r.Path,
			&r.StatusCode,
			&r.TokensIn,
			&r.TokensOut,
			&r.CacheReadTokens,
			&r.CacheCreationTokens,
			&cacheHitInt,
			&r.EstimatedCostUSD,
			&r.DurationMS,
			&r.Error,
			&createdAtStr,
		); err != nil {
			return nil, fmt.Errorf("store: scan llm request: %w", err)
		}
		r.StepID = stepIDNull.String
		r.CacheHit = cacheHitInt != 0
		r.CreatedAt, err = parseTime(createdAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse llm request created_at: %w", err)
		}
		reqs = append(reqs, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate llm requests: %w", err)
	}
	return reqs, nil
}
