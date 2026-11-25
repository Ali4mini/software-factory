package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	// ChatRoleUser identifies an operator-authored chat message.
	ChatRoleUser = "user"
	// ChatRoleAssistant identifies an assistant-authored chat message.
	ChatRoleAssistant = "assistant"
)

// ChatSession represents a persisted operator chatbot conversation.
type ChatSession struct {
	ID               string    `json:"id"`
	Title            string    `json:"title"`
	ActorID          string    `json:"actor_id"`
	HarnessSessionID string    `json:"harness_session_id,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// ChatCitation identifies a factory entity referenced in an assistant reply.
type ChatCitation struct {
	Kind  string `json:"kind"` // run | step | event | artifact | knob | issue | pr
	ID    string `json:"id"`
	RunID string `json:"run_id,omitempty"`
	Label string `json:"label,omitempty"`
}

// ChatMessage represents a persisted message within a ChatSession.
type ChatMessage struct {
	ID        int64          `json:"id"`
	SessionID string         `json:"session_id"`
	Role      string         `json:"role"` // user | assistant
	Content   string         `json:"content"`
	Citations []ChatCitation `json:"citations"`
	Model     string         `json:"model,omitempty"`
	TokensIn  int            `json:"tokens_in"`
	TokensOut int            `json:"tokens_out"`
	CreatedAt time.Time      `json:"created_at"`
}

// LLMUsageBreakdown summarizes proxied LLM requests grouped by provider/model or step.
type LLMUsageBreakdown struct {
	Provider            string  `json:"provider,omitempty"`
	Model               string  `json:"model,omitempty"`
	StepName            string  `json:"step_name,omitempty"`
	Requests            int     `json:"requests"`
	ErrorRequests       int     `json:"error_requests"`
	TokensIn            int64   `json:"tokens_in"`
	TokensOut           int64   `json:"tokens_out"`
	CacheReadTokens     int64   `json:"cache_read_tokens"`
	CacheCreationTokens int64   `json:"cache_creation_tokens"`
	CacheHits           int     `json:"cache_hits"`
	EstimatedCostUSD    float64 `json:"estimated_cost_usd"`
}

// LLMUsageSummary aggregates LLM usage telemetry over a time window.
type LLMUsageSummary struct {
	Since               time.Time           `json:"since"`
	TotalRequests       int                 `json:"total_requests"`
	ErrorRequests       int                 `json:"error_requests"`
	TokensIn            int64               `json:"tokens_in"`
	TokensOut           int64               `json:"tokens_out"`
	CacheReadTokens     int64               `json:"cache_read_tokens"`
	CacheCreationTokens int64               `json:"cache_creation_tokens"`
	CacheHits           int                 `json:"cache_hits"`
	EstimatedCostUSD    float64             `json:"estimated_cost_usd"`
	ByProviderModel     []LLMUsageBreakdown `json:"by_provider_model"`
	ByStep              []LLMUsageBreakdown `json:"by_step"`
}

// CreateChatSession inserts a new chat session, generating ID, default Title, and timestamps when omitted.
func (s *Store) CreateChatSession(ctx context.Context, sess ChatSession) (*ChatSession, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}

	sess.ID = strings.TrimSpace(sess.ID)
	if sess.ID == "" {
		sess.ID = newChatID("chat")
	}
	sess.Title = strings.TrimSpace(sess.Title)
	if sess.Title == "" {
		sess.Title = "New chat"
	}
	sess.ActorID = strings.TrimSpace(sess.ActorID)
	sess.HarnessSessionID = strings.TrimSpace(sess.HarnessSessionID)

	now := time.Now().UTC()
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = now
	} else {
		sess.CreatedAt = sess.CreatedAt.UTC()
	}
	if sess.UpdatedAt.IsZero() {
		sess.UpdatedAt = sess.CreatedAt
	} else {
		sess.UpdatedAt = sess.UpdatedAt.UTC()
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO chat_sessions (
			id, title, actor_id, harness_session_id, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?)`,
		sess.ID,
		sess.Title,
		sess.ActorID,
		sess.HarnessSessionID,
		formatTime(sess.CreatedAt),
		formatTime(sess.UpdatedAt),
	)
	if err != nil {
		return nil, fmt.Errorf("store: create chat session: %w", err)
	}
	return &sess, nil
}

// ListChatSessions returns chat sessions ordered by most recently updated first.
// When actorID is non-empty, only sessions for that actor are returned.
// When limit > 0, at most limit sessions are returned.
func (s *Store) ListChatSessions(ctx context.Context, actorID string, limit int) ([]ChatSession, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}

	query := `
		SELECT id, title, actor_id, harness_session_id, created_at, updated_at
		FROM chat_sessions`
	var args []any
	if trimmedActor := strings.TrimSpace(actorID); trimmedActor != "" {
		query += " WHERE actor_id = ?"
		args = append(args, trimmedActor)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list chat sessions: %w", err)
	}
	defer rows.Close()

	sessions := []ChatSession{}
	for rows.Next() {
		sess, err := scanChatSession(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, sess)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate chat sessions: %w", err)
	}

	sort.Slice(sessions, func(i, j int) bool {
		if !sessions[i].UpdatedAt.Equal(sessions[j].UpdatedAt) {
			return sessions[i].UpdatedAt.After(sessions[j].UpdatedAt)
		}
		if !sessions[i].CreatedAt.Equal(sessions[j].CreatedAt) {
			return sessions[i].CreatedAt.After(sessions[j].CreatedAt)
		}
		return sessions[i].ID < sessions[j].ID
	})

	if limit > 0 && len(sessions) > limit {
		sessions = sessions[:limit]
	}
	return sessions, nil
}

// GetChatSession retrieves a chat session by ID.
func (s *Store) GetChatSession(ctx context.Context, id string) (*ChatSession, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, fmt.Errorf("%w: chat session id is empty", ErrNotFound)
	}

	row := s.db.QueryRowContext(ctx, `
		SELECT id, title, actor_id, harness_session_id, created_at, updated_at
		FROM chat_sessions
		WHERE id = ?`, id)
	sess, err := scanChatSession(row)
	if err != nil {
		return nil, err
	}
	return &sess, nil
}

// UpdateChatSessionHarnessID updates the harness_session_id and updated_at timestamp of a session.
func (s *Store) UpdateChatSessionHarnessID(ctx context.Context, sessionID, harnessSessionID string) error {
	if s == nil || s.db == nil {
		return errors.New("store: database is not initialized")
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return errors.New("store: chat session id is required")
	}

	res, err := s.db.ExecContext(ctx, `
		UPDATE chat_sessions
		SET harness_session_id = ?, updated_at = ?
		WHERE id = ?`,
		strings.TrimSpace(harnessSessionID),
		formatTime(time.Now().UTC()),
		sessionID,
	)
	if err != nil {
		return fmt.Errorf("store: update chat session harness id: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update chat session harness id rows affected: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("%w: %w", ErrNotFound, sql.ErrNoRows)
	}
	return nil
}

// DeleteChatSession deletes a chat session (and cascades to its messages).
func (s *Store) DeleteChatSession(ctx context.Context, id string) error {
	if s == nil || s.db == nil {
		return errors.New("store: database is not initialized")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("store: chat session id is required")
	}

	res, err := s.db.ExecContext(ctx, `DELETE FROM chat_sessions WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete chat session: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: delete chat session rows affected: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("%w: %w", ErrNotFound, sql.ErrNoRows)
	}
	return nil
}

// AppendChatMessage inserts a user or assistant message into a chat session and
// updates the parent session's updated_at timestamp.
func (s *Store) AppendChatMessage(ctx context.Context, msg ChatMessage) (*ChatMessage, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}
	msg.SessionID = strings.TrimSpace(msg.SessionID)
	if msg.SessionID == "" {
		return nil, errors.New("store: chat message session_id is required")
	}
	msg.Role = strings.TrimSpace(msg.Role)
	if msg.Role != ChatRoleUser && msg.Role != ChatRoleAssistant {
		return nil, fmt.Errorf("store: invalid chat message role %q (expected user|assistant)", msg.Role)
	}
	msg.Model = strings.TrimSpace(msg.Model)
	if msg.Citations == nil {
		msg.Citations = []ChatCitation{}
	}
	citationsJSON, err := marshalChatCitations(msg.Citations)
	if err != nil {
		return nil, fmt.Errorf("store: marshal chat citations: %w", err)
	}
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = time.Now().UTC()
	} else {
		msg.CreatedAt = msg.CreatedAt.UTC()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin append chat message: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	upRes, err := tx.ExecContext(ctx, `
		UPDATE chat_sessions SET updated_at = ? WHERE id = ?`,
		formatTime(msg.CreatedAt),
		msg.SessionID,
	)
	if err != nil {
		return nil, fmt.Errorf("store: touch chat session updated_at: %w", err)
	}
	affected, err := upRes.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("store: touch chat session rows affected: %w", err)
	}
	if affected == 0 {
		return nil, fmt.Errorf("%w: %w", ErrNotFound, sql.ErrNoRows)
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO chat_messages (
			session_id, role, content, citations_json, model, tokens_in, tokens_out, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		msg.SessionID,
		msg.Role,
		msg.Content,
		citationsJSON,
		msg.Model,
		msg.TokensIn,
		msg.TokensOut,
		formatTime(msg.CreatedAt),
	)
	if err != nil {
		return nil, fmt.Errorf("store: append chat message: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("store: chat message last insert id: %w", err)
	}
	msg.ID = id

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: commit append chat message: %w", err)
	}
	return &msg, nil
}

// ListChatMessages returns messages for sessionID ordered chronologically by id ASC.
// When limit > 0, at most limit messages are returned.
func (s *Store) ListChatMessages(ctx context.Context, sessionID string, limit int) ([]ChatMessage, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, errors.New("store: chat session_id is required")
	}

	query := `
		SELECT id, session_id, role, content, citations_json, model, tokens_in, tokens_out, created_at
		FROM chat_messages
		WHERE session_id = ?
		ORDER BY id ASC`
	args := []any{sessionID}
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list chat messages: %w", err)
	}
	defer rows.Close()

	msgs := []ChatMessage{}
	for rows.Next() {
		var (
			m             ChatMessage
			citationsJSON string
			createdAtStr  string
		)
		if err := rows.Scan(
			&m.ID,
			&m.SessionID,
			&m.Role,
			&m.Content,
			&citationsJSON,
			&m.Model,
			&m.TokensIn,
			&m.TokensOut,
			&createdAtStr,
		); err != nil {
			return nil, fmt.Errorf("store: scan chat message: %w", err)
		}
		if citationsJSON == "" {
			m.Citations = []ChatCitation{}
		} else if err := json.Unmarshal([]byte(citationsJSON), &m.Citations); err != nil {
			return nil, fmt.Errorf("store: unmarshal chat citations: %w", err)
		}
		if m.Citations == nil {
			m.Citations = []ChatCitation{}
		}
		m.CreatedAt, err = parseTime(createdAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse chat message created_at: %w", err)
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate chat messages: %w", err)
	}
	return msgs, nil
}

// ListRecentChatMessages returns up to the most recent limit messages for sessionID
// in chronological order (id ASC). When limit <= 0, all messages are returned.
func (s *Store) ListRecentChatMessages(ctx context.Context, sessionID string, limit int) ([]ChatMessage, error) {
	if limit <= 0 {
		return s.ListChatMessages(ctx, sessionID, 0)
	}
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, errors.New("store: chat session_id is required")
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, role, content, citations_json, model, tokens_in, tokens_out, created_at
		FROM chat_messages
		WHERE session_id = ?
		ORDER BY id DESC
		LIMIT ?`, sessionID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list recent chat messages: %w", err)
	}
	defer rows.Close()

	msgs := []ChatMessage{}
	for rows.Next() {
		var (
			m             ChatMessage
			citationsJSON string
			createdAtStr  string
		)
		if err := rows.Scan(
			&m.ID,
			&m.SessionID,
			&m.Role,
			&m.Content,
			&citationsJSON,
			&m.Model,
			&m.TokensIn,
			&m.TokensOut,
			&createdAtStr,
		); err != nil {
			return nil, fmt.Errorf("store: scan recent chat message: %w", err)
		}
		if citationsJSON == "" {
			m.Citations = []ChatCitation{}
		} else if err := json.Unmarshal([]byte(citationsJSON), &m.Citations); err != nil {
			return nil, fmt.Errorf("store: unmarshal recent chat citations: %w", err)
		}
		if m.Citations == nil {
			m.Citations = []ChatCitation{}
		}
		m.CreatedAt, err = parseTime(createdAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse recent chat message created_at: %w", err)
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate recent chat messages: %w", err)
	}

	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	return msgs, nil
}

// SummarizeLLMUsage aggregates llm_requests recorded at or after since (or all requests when since is zero),
// returning overall totals along with breakdowns by (provider, model) and by step_name.
func (s *Store) SummarizeLLMUsage(ctx context.Context, since time.Time) (*LLMUsageSummary, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}

	sinceUTC := since.UTC()
	summary := &LLMUsageSummary{
		Since:           sinceUTC,
		ByProviderModel: []LLMUsageBreakdown{},
		ByStep:          []LLMUsageBreakdown{},
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT
			r.provider,
			r.model,
			COALESCE(st.step_name, ''),
			r.status_code,
			r.tokens_in,
			r.tokens_out,
			r.cache_read_tokens,
			r.cache_creation_tokens,
			r.cache_hit,
			r.estimated_cost_usd,
			r.error,
			r.created_at
		FROM llm_requests r
		LEFT JOIN steps st ON st.id = r.step_id`)
	if err != nil {
		return nil, fmt.Errorf("store: summarize llm usage: %w", err)
	}
	defer rows.Close()

	type pmKey struct {
		provider string
		model    string
	}
	byPM := make(map[pmKey]*LLMUsageBreakdown)
	byStep := make(map[string]*LLMUsageBreakdown)

	for rows.Next() {
		var (
			provider            string
			model               string
			stepName            string
			statusCode          int
			tokensIn            int64
			tokensOut           int64
			cacheReadTokens     int64
			cacheCreationTokens int64
			cacheHitInt         int
			costUSD             float64
			errStr              string
			createdAtStr        string
		)
		if err := rows.Scan(
			&provider,
			&model,
			&stepName,
			&statusCode,
			&tokensIn,
			&tokensOut,
			&cacheReadTokens,
			&cacheCreationTokens,
			&cacheHitInt,
			&costUSD,
			&errStr,
			&createdAtStr,
		); err != nil {
			return nil, fmt.Errorf("store: scan llm usage row: %w", err)
		}

		createdAt, err := parseTime(createdAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse llm request created_at: %w", err)
		}
		if !since.IsZero() && createdAt.Before(sinceUTC) {
			continue
		}

		isErr := strings.TrimSpace(errStr) != "" || statusCode >= 400
		cacheHit := 0
		if cacheHitInt != 0 {
			cacheHit = 1
		}

		summary.TotalRequests++
		if isErr {
			summary.ErrorRequests++
		}
		summary.TokensIn += tokensIn
		summary.TokensOut += tokensOut
		summary.CacheReadTokens += cacheReadTokens
		summary.CacheCreationTokens += cacheCreationTokens
		summary.CacheHits += cacheHit
		summary.EstimatedCostUSD += costUSD

		k := pmKey{provider: provider, model: model}
		pm, ok := byPM[k]
		if !ok {
			pm = &LLMUsageBreakdown{Provider: provider, Model: model}
			byPM[k] = pm
		}
		pm.Requests++
		if isErr {
			pm.ErrorRequests++
		}
		pm.TokensIn += tokensIn
		pm.TokensOut += tokensOut
		pm.CacheReadTokens += cacheReadTokens
		pm.CacheCreationTokens += cacheCreationTokens
		pm.CacheHits += cacheHit
		pm.EstimatedCostUSD += costUSD

		stepKey := stepName
		if stepKey == "" {
			stepKey = "unknown"
		}
		sb, ok := byStep[stepKey]
		if !ok {
			sb = &LLMUsageBreakdown{StepName: stepKey}
			byStep[stepKey] = sb
		}
		sb.Requests++
		if isErr {
			sb.ErrorRequests++
		}
		sb.TokensIn += tokensIn
		sb.TokensOut += tokensOut
		sb.CacheReadTokens += cacheReadTokens
		sb.CacheCreationTokens += cacheCreationTokens
		sb.CacheHits += cacheHit
		sb.EstimatedCostUSD += costUSD
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate llm usage rows: %w", err)
	}

	for _, pm := range byPM {
		summary.ByProviderModel = append(summary.ByProviderModel, *pm)
	}
	sort.Slice(summary.ByProviderModel, func(i, j int) bool {
		a, b := summary.ByProviderModel[i], summary.ByProviderModel[j]
		if a.EstimatedCostUSD != b.EstimatedCostUSD {
			return a.EstimatedCostUSD > b.EstimatedCostUSD
		}
		if a.TokensIn+a.TokensOut != b.TokensIn+b.TokensOut {
			return a.TokensIn+a.TokensOut > b.TokensIn+b.TokensOut
		}
		if a.Provider != b.Provider {
			return a.Provider < b.Provider
		}
		return a.Model < b.Model
	})

	for _, sb := range byStep {
		summary.ByStep = append(summary.ByStep, *sb)
	}
	sort.Slice(summary.ByStep, func(i, j int) bool {
		a, b := summary.ByStep[i], summary.ByStep[j]
		if a.EstimatedCostUSD != b.EstimatedCostUSD {
			return a.EstimatedCostUSD > b.EstimatedCostUSD
		}
		if a.TokensIn+a.TokensOut != b.TokensIn+b.TokensOut {
			return a.TokensIn+a.TokensOut > b.TokensIn+b.TokensOut
		}
		return a.StepName < b.StepName
	})

	return summary, nil
}

// ListRecentEvents returns up to limit most recent audit events across all runs
// (including system events), ordered newest first (id DESC). Defaults to 50 when limit <= 0.
func (s *Store) ListRecentEvents(ctx context.Context, limit int) ([]Event, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}
	if limit <= 0 {
		limit = 50
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, run_id, step_id, event_type, actor_type, actor_id, payload_json, created_at
		FROM events
		ORDER BY id DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list recent events: %w", err)
	}
	defer rows.Close()

	events := []Event{}
	for rows.Next() {
		var (
			ev                Event
			runIDNull, stepID sql.NullString
			createdAtStr      string
		)
		if err := rows.Scan(
			&ev.ID,
			&runIDNull,
			&stepID,
			&ev.EventType,
			&ev.ActorType,
			&ev.ActorID,
			&ev.PayloadJSON,
			&createdAtStr,
		); err != nil {
			return nil, fmt.Errorf("store: scan recent event: %w", err)
		}
		ev.RunID = runIDNull.String
		ev.StepID = stepID.String
		ev.CreatedAt, err = parseTime(createdAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse recent event created_at: %w", err)
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate recent events: %w", err)
	}
	return events, nil
}

// GetLatestRunByStatus returns the most recently updated run matching status, or ErrNotFound if none exist.
func (s *Store) GetLatestRunByStatus(ctx context.Context, status string) (*Run, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}
	status = strings.TrimSpace(status)
	if status == "" {
		return nil, errors.New("store: run status is required")
	}

	rows, err := s.db.QueryContext(ctx, runSelectWithTotalsQuery+` WHERE runs.status = ?`, status)
	if err != nil {
		return nil, fmt.Errorf("store: get latest run by status: %w", err)
	}
	defer rows.Close()

	var (
		latest *Run
	)
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		if latest == nil ||
			r.UpdatedAt.After(latest.UpdatedAt) ||
			(r.UpdatedAt.Equal(latest.UpdatedAt) && r.CreatedAt.After(latest.CreatedAt)) ||
			(r.UpdatedAt.Equal(latest.UpdatedAt) && r.CreatedAt.Equal(latest.CreatedAt) && r.ID < latest.ID) {
			candidate := r
			latest = &candidate
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate runs by status: %w", err)
	}
	if latest == nil {
		return nil, fmt.Errorf("%w: %w", ErrNotFound, sql.ErrNoRows)
	}
	return latest, nil
}

func scanChatSession(row rowScanner) (ChatSession, error) {
	var (
		sess         ChatSession
		createdAtStr string
		updatedAtStr string
	)
	err := row.Scan(
		&sess.ID,
		&sess.Title,
		&sess.ActorID,
		&sess.HarnessSessionID,
		&createdAtStr,
		&updatedAtStr,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ChatSession{}, fmt.Errorf("%w: %w", ErrNotFound, sql.ErrNoRows)
		}
		return ChatSession{}, fmt.Errorf("store: scan chat session: %w", err)
	}
	sess.CreatedAt, err = parseTime(createdAtStr)
	if err != nil {
		return ChatSession{}, fmt.Errorf("store: parse chat session created_at: %w", err)
	}
	sess.UpdatedAt, err = parseTime(updatedAtStr)
	if err != nil {
		return ChatSession{}, fmt.Errorf("store: parse chat session updated_at: %w", err)
	}
	return sess, nil
}

func marshalChatCitations(items []ChatCitation) (string, error) {
	if len(items) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func newChatID(prefix string) string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UTC().UnixNano())
	}
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(buf[:]))
}
