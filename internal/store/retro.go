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
	// RetroActionProjectPR records a retro PR opened against the project's own repository.
	RetroActionProjectPR = "project_pr"
	// RetroActionProjectIssue records a retro issue filed on the project's own repository.
	RetroActionProjectIssue = "project_issue"
	// RetroActionCoreIssue records a retro issue filed on the shared core repository.
	RetroActionCoreIssue = "core_issue"
)

// RetroAction represents a persisted retrospective action in retro_actions.
type RetroAction struct {
	ID          string    `json:"id"`
	PatternHash string    `json:"pattern_hash"`
	Occurrences int       `json:"occurrences"`
	ActionType  string    `json:"action_type"` // project_pr | project_issue | core_issue
	TargetURL   string    `json:"target_url"`
	CreatedAt   time.Time `json:"created_at"`
}

// RetroSignal represents a single failure, retry, review finding, or human rejection
// signal extracted from runs, steps, events, and linked artifacts for retrospective analysis.
type RetroSignal struct {
	Source       string    `json:"source"` // step | event | run
	RunID        string    `json:"run_id"`
	StepID       string    `json:"step_id,omitempty"`
	StepName     string    `json:"step_name,omitempty"`
	Status       string    `json:"status,omitempty"`
	EventType    string    `json:"event_type,omitempty"`
	ActorType    string    `json:"actor_type,omitempty"`
	ActorID      string    `json:"actor_id,omitempty"`
	TierIndex    int       `json:"tier_index,omitempty"`
	Round        int       `json:"round,omitempty"`
	PayloadJSON  string    `json:"payload_json,omitempty"`
	ArtifactKind string    `json:"artifact_kind,omitempty"`
	ArtifactPath string    `json:"artifact_path,omitempty"`
	ArtifactMeta string    `json:"artifact_meta,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

// RecordRetroAction inserts a retrospective action record into retro_actions.
// It validates ActionType against project_pr | project_issue | core_issue and
// generates ID and CreatedAt when omitted.
func (s *Store) RecordRetroAction(ctx context.Context, action RetroAction) error {
	if s == nil || s.db == nil {
		return errors.New("store: database is not initialized")
	}
	action.PatternHash = strings.TrimSpace(action.PatternHash)
	if action.PatternHash == "" {
		return errors.New("store: retro action pattern_hash is required")
	}
	action.ActionType = strings.TrimSpace(action.ActionType)
	if !isValidRetroActionType(action.ActionType) {
		return fmt.Errorf("store: invalid retro action_type %q", action.ActionType)
	}
	if action.Occurrences < 0 {
		return errors.New("store: retro action occurrences must be non-negative")
	}
	action.ID = strings.TrimSpace(action.ID)
	if action.ID == "" {
		action.ID = newRetroID("retro")
	}
	if action.CreatedAt.IsZero() {
		action.CreatedAt = time.Now().UTC()
	} else {
		action.CreatedAt = action.CreatedAt.UTC()
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO retro_actions (
			id, pattern_hash, occurrences, action_type, target_url, created_at
		) VALUES (?, ?, ?, ?, ?, ?)`,
		action.ID,
		action.PatternHash,
		action.Occurrences,
		action.ActionType,
		strings.TrimSpace(action.TargetURL),
		formatTime(action.CreatedAt),
	)
	if err != nil {
		return fmt.Errorf("store: record retro action: %w", err)
	}
	return nil
}

// HasRetroAction reports whether patternHash already has a recorded action in retro_actions.
func (s *Store) HasRetroAction(ctx context.Context, patternHash string) (bool, error) {
	if s == nil || s.db == nil {
		return false, errors.New("store: database is not initialized")
	}
	patternHash = strings.TrimSpace(patternHash)
	if patternHash == "" {
		return false, nil
	}
	var marker int
	err := s.db.QueryRowContext(ctx, `
		SELECT 1 FROM retro_actions WHERE pattern_hash = ? LIMIT 1`,
		patternHash,
	).Scan(&marker)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("store: check retro action: %w", err)
	}
	return true, nil
}

// CountRetroPRsSince counts only action_type = 'project_pr' records created at or after since.
// Issues (project_issue, core_issue) do not consume the weekly PR cap.
func (s *Store) CountRetroPRsSince(ctx context.Context, since time.Time) (int, error) {
	if s == nil || s.db == nil {
		return 0, errors.New("store: database is not initialized")
	}
	sinceUTC := since.UTC()

	rows, err := s.db.QueryContext(ctx, `
		SELECT created_at FROM retro_actions WHERE action_type = ?`,
		RetroActionProjectPR,
	)
	if err != nil {
		return 0, fmt.Errorf("store: count retro PRs since: %w", err)
	}
	defer rows.Close()

	count := 0
	for rows.Next() {
		var createdAtStr string
		if err := rows.Scan(&createdAtStr); err != nil {
			return 0, fmt.Errorf("store: scan retro PR created_at: %w", err)
		}
		createdAt, err := parseTime(createdAtStr)
		if err != nil {
			return 0, fmt.Errorf("store: parse retro PR created_at: %w", err)
		}
		if !createdAt.Before(sinceUTC) {
			count++
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("store: iterate retro PRs: %w", err)
	}
	return count, nil
}

// ListRetroActions returns recorded retro actions ordered newest first.
// When limit > 0, at most limit records are returned.
func (s *Store) ListRetroActions(ctx context.Context, limit int) ([]RetroAction, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, pattern_hash, occurrences, action_type, target_url, created_at
		FROM retro_actions`)
	if err != nil {
		return nil, fmt.Errorf("store: list retro actions: %w", err)
	}
	defer rows.Close()

	actions := []RetroAction{}
	for rows.Next() {
		var (
			a            RetroAction
			createdAtStr string
		)
		if err := rows.Scan(
			&a.ID,
			&a.PatternHash,
			&a.Occurrences,
			&a.ActionType,
			&a.TargetURL,
			&createdAtStr,
		); err != nil {
			return nil, fmt.Errorf("store: scan retro action: %w", err)
		}
		a.CreatedAt, err = parseTime(createdAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse retro action created_at: %w", err)
		}
		actions = append(actions, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate retro actions: %w", err)
	}

	sort.Slice(actions, func(i, j int) bool {
		if !actions[i].CreatedAt.Equal(actions[j].CreatedAt) {
			return actions[i].CreatedAt.After(actions[j].CreatedAt)
		}
		return actions[i].ID < actions[j].ID
	})

	if limit > 0 && len(actions) > limit {
		actions = actions[:limit]
	}
	return actions, nil
}

// QueryRetroSignals extracts failed/retried steps, relevant failure/review/rejection
// events, and linked artifact metadata within the [since, now] window.
func (s *Store) QueryRetroSignals(ctx context.Context, since time.Time) ([]RetroSignal, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}
	sinceUTC := since.UTC()

	stepArtifacts, err := s.loadStepArtifactIndex(ctx)
	if err != nil {
		return nil, err
	}

	signals := []RetroSignal{}

	// 1. Failed or retried/escalated steps within window.
	stepRows, err := s.db.QueryContext(ctx, `
		SELECT id, run_id, step_name, tier_index, round, status, started_at, finished_at, summary_json
		FROM steps
		WHERE status = 'failed' OR round > 1 OR tier_index > 0`)
	if err != nil {
		return nil, fmt.Errorf("store: query retro steps: %w", err)
	}
	defer stepRows.Close()

	for stepRows.Next() {
		var (
			sig           RetroSignal
			startedAtStr  string
			finishedAtStr sql.NullString
		)
		sig.Source = "step"
		if err := stepRows.Scan(
			&sig.StepID,
			&sig.RunID,
			&sig.StepName,
			&sig.TierIndex,
			&sig.Round,
			&sig.Status,
			&startedAtStr,
			&finishedAtStr,
			&sig.PayloadJSON,
		); err != nil {
			return nil, fmt.Errorf("store: scan retro step: %w", err)
		}
		startedAt, err := parseTime(startedAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse retro step started_at: %w", err)
		}
		ts := startedAt
		if finishedAt, err := parseNullTime(finishedAtStr); err != nil {
			return nil, fmt.Errorf("store: parse retro step finished_at: %w", err)
		} else if finishedAt != nil {
			ts = *finishedAt
		}
		if ts.Before(sinceUTC) {
			continue
		}
		sig.CreatedAt = ts
		if art, ok := stepArtifacts[sig.StepID]; ok {
			sig.ArtifactKind = art.Kind
			sig.ArtifactPath = art.ContentPath
			sig.ArtifactMeta = art.MetadataJSON
		}
		signals = append(signals, sig)
	}
	if err := stepRows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate retro steps: %w", err)
	}

	// 2. Relevant events (verify failures, review rejections/findings, human rejections/reverts, run failures).
	evRows, err := s.db.QueryContext(ctx, `
		SELECT run_id, step_id, event_type, actor_type, actor_id, payload_json, created_at
		FROM events
		ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: query retro events: %w", err)
	}
	defer evRows.Close()

	runEventsSeen := make(map[string]bool)
	for evRows.Next() {
		var (
			sig          RetroSignal
			runIDNull    sql.NullString
			stepIDNull   sql.NullString
			createdAtStr string
		)
		sig.Source = "event"
		if err := evRows.Scan(
			&runIDNull,
			&stepIDNull,
			&sig.EventType,
			&sig.ActorType,
			&sig.ActorID,
			&sig.PayloadJSON,
			&createdAtStr,
		); err != nil {
			return nil, fmt.Errorf("store: scan retro event: %w", err)
		}
		ts, err := parseTime(createdAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse retro event created_at: %w", err)
		}
		if ts.Before(sinceUTC) {
			continue
		}
		sig.RunID = runIDNull.String
		sig.StepID = stepIDNull.String
		sig.CreatedAt = ts

		if !isRetroRelevantEvent(sig.EventType, sig.PayloadJSON) {
			continue
		}
		if sig.StepID != "" {
			if art, ok := stepArtifacts[sig.StepID]; ok {
				sig.ArtifactKind = art.Kind
				sig.ArtifactPath = art.ContentPath
				sig.ArtifactMeta = art.MetadataJSON
			}
		}
		if sig.RunID != "" {
			runEventsSeen[sig.RunID] = true
		}
		signals = append(signals, sig)
	}
	if err := evRows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate retro events: %w", err)
	}

	// 3. Runs directly marked rejected/reverted without an explicit event.
	runRows, err := s.db.QueryContext(ctx, `
		SELECT id, status, current_step, updated_at
		FROM runs
		WHERE status IN ('rejected', 'reverted')`)
	if err != nil {
		return nil, fmt.Errorf("store: query retro runs: %w", err)
	}
	defer runRows.Close()

	for runRows.Next() {
		var (
			runID, status, currentStep, updatedAtStr string
		)
		if err := runRows.Scan(&runID, &status, &currentStep, &updatedAtStr); err != nil {
			return nil, fmt.Errorf("store: scan retro run: %w", err)
		}
		if runEventsSeen[runID] {
			continue
		}
		ts, err := parseTime(updatedAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse retro run updated_at: %w", err)
		}
		if ts.Before(sinceUTC) {
			continue
		}
		signals = append(signals, RetroSignal{
			Source:    "run",
			RunID:     runID,
			StepName:  currentStep,
			Status:    status,
			CreatedAt: ts,
		})
	}
	if err := runRows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate retro runs: %w", err)
	}

	sort.Slice(signals, func(i, j int) bool {
		if !signals[i].CreatedAt.Equal(signals[j].CreatedAt) {
			return signals[i].CreatedAt.Before(signals[j].CreatedAt)
		}
		if signals[i].RunID != signals[j].RunID {
			return signals[i].RunID < signals[j].RunID
		}
		if signals[i].Source != signals[j].Source {
			return signals[i].Source < signals[j].Source
		}
		if signals[i].StepID != signals[j].StepID {
			return signals[i].StepID < signals[j].StepID
		}
		return signals[i].EventType < signals[j].EventType
	})

	return signals, nil
}

func (s *Store) loadStepArtifactIndex(ctx context.Context) (map[string]Artifact, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, run_id, step_id, kind, content_path, sha256, metadata_json, created_at
		FROM artifacts
		WHERE step_id IS NOT NULL AND step_id != ''
		ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: query retro step artifacts: %w", err)
	}
	defer rows.Close()

	index := make(map[string]Artifact)
	for rows.Next() {
		var (
			art          Artifact
			stepIDNull   sql.NullString
			createdAtStr string
		)
		if err := rows.Scan(
			&art.ID,
			&art.RunID,
			&stepIDNull,
			&art.Kind,
			&art.ContentPath,
			&art.SHA256,
			&art.MetadataJSON,
			&createdAtStr,
		); err != nil {
			return nil, fmt.Errorf("store: scan retro artifact: %w", err)
		}
		art.StepID = stepIDNull.String
		if art.StepID == "" {
			continue
		}
		if existing, exists := index[art.StepID]; exists {
			if artifactPriority(art.Kind) < artifactPriority(existing.Kind) {
				continue
			}
		}
		index[art.StepID] = art
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate retro artifacts: %w", err)
	}
	return index, nil
}

func artifactPriority(kind string) int {
	switch kind {
	case "verify_log", "review_report":
		return 2
	case "risk_report", "diff":
		return 1
	default:
		return 0
	}
}

func isRetroRelevantEvent(eventType, payloadJSON string) bool {
	et := strings.ToLower(strings.TrimSpace(eventType))
	switch et {
	case "run_failed",
		"tier_escalated",
		"verify_failed",
		"verify_failure",
		"review_rejected",
		"review_failed",
		"human_rejection",
		"human_rejected",
		"human_revert",
		"pr_rejected",
		"pr_reverted",
		"run_reverted",
		"run_rejected",
		"auto_merge_incomplete",
		"llm_request_error",
		"llm_rate_limited",
		"llm_budget_exceeded":
		return true
	}

	var payload struct {
		Status           string   `json:"status"`
		Passed           *bool    `json:"passed"`
		FailedCheck      string   `json:"failed_check"`
		Rule             string   `json:"rule"`
		Violation        string   `json:"violation"`
		BlockingFindings []any    `json:"blocking_findings"`
		Findings         []any    `json:"findings"`
		Reason           string   `json:"reason"`
		Error            string   `json:"error"`
	}
	_ = json.Unmarshal([]byte(payloadJSON), &payload)

	status := strings.ToLower(strings.TrimSpace(payload.Status))
	if et == "tool_called" {
		return status == "error" || status == "failed" || strings.TrimSpace(payload.Error) != ""
	}
	hasFailurePayload := status == "failed" ||
		status == "rejected" ||
		(payload.Passed != nil && !*payload.Passed) ||
		strings.TrimSpace(payload.FailedCheck) != "" ||
		strings.TrimSpace(payload.Rule) != "" ||
		strings.TrimSpace(payload.Violation) != "" ||
		len(payload.BlockingFindings) > 0 ||
		len(payload.Findings) > 0

	switch et {
	case "step_finished", "verify_completed", "review_completed":
		return hasFailurePayload
	}

	return strings.Contains(et, "fail") ||
		strings.Contains(et, "reject") ||
		strings.Contains(et, "revert")
}

func isValidRetroActionType(t string) bool {
	switch t {
	case RetroActionProjectPR, RetroActionProjectIssue, RetroActionCoreIssue:
		return true
	default:
		return false
	}
}

func newRetroID(prefix string) string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UTC().UnixNano())
	}
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(buf[:]))
}
