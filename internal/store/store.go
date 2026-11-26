package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

const sqliteConstraintUnique = 2067

const (
	// ArtifactKindRawOutput is the artifact kind for persisted raw agent/harness outputs.
	ArtifactKindRawOutput = "raw_output"
	// MaxInlineRawOutputBytes caps the inline preview stored in step summary_json.
	MaxInlineRawOutputBytes = 4096
	// MaxStoredRawOutputBytes caps stdout and stderr persisted in a raw_output
	// artifact so one step cannot fill the artifact directory.
	MaxStoredRawOutputBytes = 1 << 20
	// RetroRawOutputRetention is how long retro raw_output artifacts (whose run
	// ids are not rows in runs) are kept before a sweep deletes them.
	RetroRawOutputRetention = 14 * 24 * time.Hour
)

// RawAgentOutput is the structured payload persisted in raw_output artifacts for every
// harness or agent step (including succeeded, failed, and parse-error runs).
type RawAgentOutput struct {
	StepName   string `json:"step_name"`
	Harness    string `json:"harness,omitempty"`
	Model      string `json:"model,omitempty"`
	ExitCode   int    `json:"exit_code"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ParsedText string `json:"parsed_text,omitempty"`
	Error      string `json:"error,omitempty"`
}

// CapRawAgentOutput truncates stdout and stderr to MaxStoredRawOutputBytes.
// The bool is true when either stream was cut. Callers record that on the
// artifact as truncated, separate from the shorter inline preview.
func CapRawAgentOutput(payload RawAgentOutput) (RawAgentOutput, bool) {
	stdout, stdoutCut := TruncateInlinePreview(payload.Stdout, MaxStoredRawOutputBytes)
	stderr, stderrCut := TruncateInlinePreview(payload.Stderr, MaxStoredRawOutputBytes)
	payload.Stdout = stdout
	payload.Stderr = stderr
	return payload, stdoutCut || stderrCut
}

// TruncateInlinePreview caps s to at most maxBytes on a valid UTF-8 rune boundary
// and reports whether truncation occurred.
func TruncateInlinePreview(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		return "", len(s) > 0
	}
	if len(s) <= maxBytes {
		return s, false
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

var (
	// ErrDuplicateIssue is returned when creating a run for an issue_number that already exists.
	ErrDuplicateIssue = errors.New("store: duplicate issue number")
	// ErrNotFound is returned when a requested record does not exist.
	ErrNotFound = errors.New("store: not found")
)

// Store wraps the SQLite WAL state database for runs, steps, events, artifacts, poll state, and knobs.
type Store struct {
	db *sql.DB
}

// Run represents a single tracked issue execution lifecycle.
type Run struct {
	ID               string     `json:"id"`
	IssueNumber      int        `json:"issue_number"`
	IssueTitle       string     `json:"issue_title"`
	IssueURL         string     `json:"issue_url"`
	Branch           string     `json:"branch"`
	PRNumber         int        `json:"pr_number,omitempty"`
	PRURL            string     `json:"pr_url,omitempty"`
	Status           string     `json:"status"`
	CurrentStep      string     `json:"current_step"`
	CurrentTier      int        `json:"current_tier"`
	AttemptCount     int        `json:"attempt_count"`
	RiskLevel           string     `json:"risk_level"`
	RiskReasons         []string   `json:"risk_reasons"`
	ParentRunID         string     `json:"parent_run_id,omitempty"`
	SandboxMode         string     `json:"sandbox_mode,omitempty"`
	TokensIn            int        `json:"tokens_in,omitempty"`
	TokensOut           int        `json:"tokens_out,omitempty"`
	CacheReadTokens     int        `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens int        `json:"cache_creation_tokens,omitempty"`
	CacheHits           int        `json:"cache_hits,omitempty"`
	EstimatedCostUSD    float64    `json:"estimated_cost_usd,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
	FinishedAt          *time.Time `json:"finished_at,omitempty"`
}

// RunFilter filters runs returned by ListRuns.
type RunFilter struct {
	Status    string
	RiskLevel string
	Limit     int
	Offset    int
}

// Step represents a checkpointed state-machine step within a run.
type Step struct {
	ID               string     `json:"id"`
	RunID            string     `json:"run_id"`
	StepName         string     `json:"step_name"`
	TierIndex        int        `json:"tier_index"`
	Round            int        `json:"round"`
	Status           string     `json:"status"`
	Harness             string     `json:"harness"`
	Model               string     `json:"model"`
	TokensIn            int        `json:"tokens_in"`
	TokensOut           int        `json:"tokens_out"`
	CacheReadTokens     int        `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens int        `json:"cache_creation_tokens,omitempty"`
	CacheHits           int        `json:"cache_hits,omitempty"`
	EstimatedCostUSD    float64    `json:"estimated_cost_usd"`
	StartedAt        time.Time  `json:"started_at"`
	FinishedAt       *time.Time `json:"finished_at,omitempty"`
	SummaryJSON      string     `json:"summary_json"`
}

// Event represents an append-only audit log entry.
type Event struct {
	ID          int64     `json:"id"`
	RunID       string    `json:"run_id,omitempty"`
	StepID      string    `json:"step_id,omitempty"`
	EventType   string    `json:"event_type"`
	ActorType   string    `json:"actor_type"`
	ActorID     string    `json:"actor_id"`
	PayloadJSON string    `json:"payload_json"`
	CreatedAt   time.Time `json:"created_at"`
}

// Artifact represents a recorded run artifact metadata entry.
type Artifact struct {
	ID           string    `json:"id"`
	RunID        string    `json:"run_id"`
	StepID       string    `json:"step_id,omitempty"`
	Kind         string    `json:"kind"`
	ContentPath  string    `json:"content_path"`
	SHA256       string    `json:"sha256"`
	MetadataJSON string    `json:"metadata_json"`
	CreatedAt    time.Time `json:"created_at"`
}

// PollState stores conditional polling state (ETag and cursor) per source plugin.
type PollState struct {
	SourceName string    `json:"source_name"`
	ETag       string    `json:"etag"`
	LastCursor string    `json:"last_cursor"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Knob represents a runtime-mutable operational knob.
type Knob struct {
	Key       string    `json:"key"`
	Value     string    `json:"value"`
	UpdatedBy string    `json:"updated_by"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Open opens (or creates) the SQLite database at dbPath, configures WAL mode,
// foreign keys, busy timeout, and single-writer pooling, and applies embedded migrations.
func Open(dbPath string) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("store: dbPath is required")
	}
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("store: create db directory: %w", err)
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: ping sqlite: %w", err)
	}

	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON; PRAGMA busy_timeout=5000;`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: configure pragmas: %w", err)
	}

	if err := applyMigrations(db); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &Store{db: db}, nil
}

// Close closes the underlying database connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// DB returns the underlying *sql.DB handle.
func (s *Store) DB() *sql.DB {
	return s.db
}

func applyMigrations(db *sql.DB) error {
	// Temporarily disable foreign key enforcement outside migration transactions
	// so table-rebuilding migrations (e.g. dropping UNIQUE constraints) do not
	// trigger ON DELETE CASCADE or fail on referencing tables.
	if _, err := db.Exec(`PRAGMA foreign_keys = OFF;`); err != nil {
		return fmt.Errorf("store: disable foreign_keys for migrations: %w", err)
	}
	defer func() {
		_, _ = db.Exec(`PRAGMA foreign_keys = ON;`)
	}()

	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    TEXT PRIMARY KEY,
			applied_at TEXT NOT NULL
		);
	`); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}

	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("store: read migrations dir: %w", err)
	}

	var files []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			files = append(files, entry.Name())
		}
	}
	sort.Strings(files)

	for _, name := range files {
		var existing string
		err := db.QueryRow(`SELECT version FROM schema_migrations WHERE version = ?`, name).Scan(&existing)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: check migration %s: %w", name, err)
		}

		content, err := fs.ReadFile(migrationsFS, "migrations/"+name)
		if err != nil {
			return fmt.Errorf("store: read migration %s: %w", name, err)
		}

		tx, err := db.Begin()
		if err != nil {
			return fmt.Errorf("store: begin migration %s: %w", name, err)
		}
		if _, err := tx.Exec(string(content)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("store: exec migration %s: %w", name, err)
		}
		if _, err := tx.Exec(
			`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
			name,
			formatTime(time.Now()),
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("store: record migration %s: %w", name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: commit migration %s: %w", name, err)
		}
	}

	return nil
}

// CreateRun inserts a new run record. Duplicate issue_number returns ErrDuplicateIssue.
func (s *Store) CreateRun(ctx context.Context, run Run) error {
	if run.ID == "" {
		return errors.New("store: run id is required")
	}
	if run.RiskLevel == "" {
		run.RiskLevel = "low"
	}
	now := time.Now().UTC()
	if run.CreatedAt.IsZero() {
		run.CreatedAt = now
	}
	if run.UpdatedAt.IsZero() {
		run.UpdatedAt = run.CreatedAt
	}
	reasonsJSON, err := marshalStringSlice(run.RiskReasons)
	if err != nil {
		return fmt.Errorf("store: marshal risk reasons: %w", err)
	}

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO runs (
			id, issue_number, issue_title, issue_url, branch,
			pr_number, pr_url, status, current_step, current_tier,
			attempt_count, risk_level, risk_reasons_json, parent_run_id, sandbox_mode,
			created_at, updated_at, finished_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.ID,
		run.IssueNumber,
		run.IssueTitle,
		run.IssueURL,
		run.Branch,
		nullInt(run.PRNumber),
		nullString(run.PRURL),
		run.Status,
		run.CurrentStep,
		run.CurrentTier,
		run.AttemptCount,
		run.RiskLevel,
		reasonsJSON,
		nullString(run.ParentRunID),
		run.SandboxMode,
		formatTime(run.CreatedAt),
		formatTime(run.UpdatedAt),
		formatNullTime(run.FinishedAt),
	)
	if err != nil {
		if isDuplicateIssueError(err) {
			return fmt.Errorf("%w: issue %d", ErrDuplicateIssue, run.IssueNumber)
		}
		return fmt.Errorf("store: create run: %w", err)
	}
	return nil
}

const runSelectWithTotalsQuery = `
	SELECT runs.id, runs.issue_number, runs.issue_title, runs.issue_url, runs.branch,
		runs.pr_number, runs.pr_url, runs.status, runs.current_step, runs.current_tier,
		runs.attempt_count, runs.risk_level, runs.risk_reasons_json, runs.parent_run_id, runs.sandbox_mode,
		COALESCE(step_totals.tokens_in, 0), COALESCE(step_totals.tokens_out, 0),
		COALESCE(step_totals.cache_read_tokens, 0), COALESCE(step_totals.cache_creation_tokens, 0),
		COALESCE(step_totals.cache_hits, 0), COALESCE(step_totals.estimated_cost_usd, 0.0),
		runs.created_at, runs.updated_at, runs.finished_at
	FROM runs
	LEFT JOIN (
		SELECT run_id,
			COALESCE(SUM(tokens_in), 0) AS tokens_in,
			COALESCE(SUM(tokens_out), 0) AS tokens_out,
			COALESCE(SUM(cache_read_tokens), 0) AS cache_read_tokens,
			COALESCE(SUM(cache_creation_tokens), 0) AS cache_creation_tokens,
			COALESCE(SUM(cache_hits), 0) AS cache_hits,
			COALESCE(SUM(estimated_cost_usd), 0.0) AS estimated_cost_usd
		FROM steps
		GROUP BY run_id
	) step_totals ON step_totals.run_id = runs.id`

// GetRun retrieves a run by ID.
func (s *Store) GetRun(ctx context.Context, id string) (*Run, error) {
	row := s.db.QueryRowContext(ctx, runSelectWithTotalsQuery+` WHERE runs.id = ?`, id)
	run, err := scanRun(row)
	if err != nil {
		return nil, err
	}
	return &run, nil
}

// GetRunByIssue retrieves the most recent run by its GitHub issue number.
func (s *Store) GetRunByIssue(ctx context.Context, issueNum int) (*Run, error) {
	row := s.db.QueryRowContext(ctx, runSelectWithTotalsQuery+` WHERE runs.issue_number = ? ORDER BY runs.created_at DESC LIMIT 1`, issueNum)
	run, err := scanRun(row)
	if err != nil {
		return nil, err
	}
	return &run, nil
}

// ListRuns returns runs matching the given filter, ordered newest first.
func (s *Store) ListRuns(ctx context.Context, filter RunFilter) ([]Run, error) {
	var where []string
	var args []any

	if filter.Status != "" {
		where = append(where, "runs.status = ?")
		args = append(args, filter.Status)
	}
	if filter.RiskLevel != "" {
		where = append(where, "runs.risk_level = ?")
		args = append(args, filter.RiskLevel)
	}

	query := runSelectWithTotalsQuery
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY runs.created_at DESC, runs.id ASC"

	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	} else if filter.Offset > 0 {
		query += " LIMIT -1"
	}
	if filter.Offset > 0 {
		query += " OFFSET ?"
		args = append(args, filter.Offset)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list runs: %w", err)
	}
	defer rows.Close()

	runs := []Run{}
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate runs: %w", err)
	}
	return runs, nil
}

// UpdateRun updates mutable fields on an existing run and advances updated_at.
func (s *Store) UpdateRun(ctx context.Context, run Run) error {
	if run.ID == "" {
		return errors.New("store: run id is required")
	}
	if run.RiskLevel == "" {
		run.RiskLevel = "low"
	}
	reasonsJSON, err := marshalStringSlice(run.RiskReasons)
	if err != nil {
		return fmt.Errorf("store: marshal risk reasons: %w", err)
	}

	res, err := s.db.ExecContext(ctx, `
		UPDATE runs SET
			issue_title = ?,
			issue_url = ?,
			branch = ?,
			pr_number = ?,
			pr_url = ?,
			status = ?,
			current_step = ?,
			current_tier = ?,
			attempt_count = ?,
			risk_level = ?,
			risk_reasons_json = ?,
			parent_run_id = ?,
			sandbox_mode = ?,
			updated_at = ?,
			finished_at = ?
		WHERE id = ?`,
		run.IssueTitle,
		run.IssueURL,
		run.Branch,
		nullInt(run.PRNumber),
		nullString(run.PRURL),
		run.Status,
		run.CurrentStep,
		run.CurrentTier,
		run.AttemptCount,
		run.RiskLevel,
		reasonsJSON,
		nullString(run.ParentRunID),
		run.SandboxMode,
		formatTime(time.Now()),
		formatNullTime(run.FinishedAt),
		run.ID,
	)
	if err != nil {
		return fmt.Errorf("store: update run: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update run rows affected: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("%w: %w", ErrNotFound, sql.ErrNoRows)
	}
	return nil
}

// ResetRunForRerun resets a run to queued with the given startTier, clears finished_at,
// sets current_step back to "spec", and returns the updated Run.
func (s *Store) ResetRunForRerun(ctx context.Context, id string, startTier int) (*Run, error) {
	if strings.TrimSpace(id) == "" {
		return nil, errors.New("store: run id is required")
	}
	if startTier < 0 {
		return nil, errors.New("store: start_tier must be >= 0")
	}

	res, err := s.db.ExecContext(ctx, `
		UPDATE runs SET
			status = 'queued',
			current_step = 'spec',
			current_tier = ?,
			updated_at = ?,
			finished_at = NULL
		WHERE id = ?`,
		startTier,
		formatTime(time.Now()),
		id,
	)
	if err != nil {
		return nil, fmt.Errorf("store: reset run for rerun: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("store: reset run rows affected: %w", err)
	}
	if affected == 0 {
		return nil, fmt.Errorf("%w: %w", ErrNotFound, sql.ErrNoRows)
	}
	return s.GetRun(ctx, id)
}

// SaveStep inserts or updates a step checkpoint for a run.
func (s *Store) SaveStep(ctx context.Context, step Step) error {
	if step.ID == "" {
		return errors.New("store: step id is required")
	}
	if step.RunID == "" {
		return errors.New("store: step run_id is required")
	}
	if step.Round == 0 {
		step.Round = 1
	}
	if step.StartedAt.IsZero() {
		step.StartedAt = time.Now().UTC()
	}
	if step.SummaryJSON == "" {
		step.SummaryJSON = "{}"
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO steps (
			id, run_id, step_name, tier_index, round, status,
			harness, model, tokens_in, tokens_out, cache_read_tokens, cache_creation_tokens, cache_hits,
			estimated_cost_usd, started_at, finished_at, summary_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			run_id = excluded.run_id,
			step_name = excluded.step_name,
			tier_index = excluded.tier_index,
			round = excluded.round,
			status = excluded.status,
			harness = excluded.harness,
			model = excluded.model,
			tokens_in = excluded.tokens_in,
			tokens_out = excluded.tokens_out,
			cache_read_tokens = excluded.cache_read_tokens,
			cache_creation_tokens = excluded.cache_creation_tokens,
			cache_hits = excluded.cache_hits,
			estimated_cost_usd = excluded.estimated_cost_usd,
			started_at = excluded.started_at,
			finished_at = excluded.finished_at,
			summary_json = excluded.summary_json`,
		step.ID,
		step.RunID,
		step.StepName,
		step.TierIndex,
		step.Round,
		step.Status,
		step.Harness,
		step.Model,
		step.TokensIn,
		step.TokensOut,
		step.CacheReadTokens,
		step.CacheCreationTokens,
		step.CacheHits,
		step.EstimatedCostUSD,
		formatTime(step.StartedAt),
		formatNullTime(step.FinishedAt),
		step.SummaryJSON,
	)
	if err != nil {
		return fmt.Errorf("store: save step: %w", err)
	}
	return nil
}

// ListSteps returns all steps for a run ordered chronologically by started_at.
func (s *Store) ListSteps(ctx context.Context, runID string) ([]Step, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, run_id, step_name, tier_index, round, status,
			harness, model, tokens_in, tokens_out, cache_read_tokens, cache_creation_tokens, cache_hits,
			estimated_cost_usd, started_at, finished_at, summary_json
		FROM steps
		WHERE run_id = ?
		ORDER BY started_at ASC, id ASC`, runID)
	if err != nil {
		return nil, fmt.Errorf("store: list steps: %w", err)
	}
	defer rows.Close()

	steps := []Step{}
	for rows.Next() {
		var st Step
		var startedAtStr string
		var finishedAtStr sql.NullString
		if err := rows.Scan(
			&st.ID,
			&st.RunID,
			&st.StepName,
			&st.TierIndex,
			&st.Round,
			&st.Status,
			&st.Harness,
			&st.Model,
			&st.TokensIn,
			&st.TokensOut,
			&st.CacheReadTokens,
			&st.CacheCreationTokens,
			&st.CacheHits,
			&st.EstimatedCostUSD,
			&startedAtStr,
			&finishedAtStr,
			&st.SummaryJSON,
		); err != nil {
			return nil, fmt.Errorf("store: scan step: %w", err)
		}
		st.StartedAt, err = parseTime(startedAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse step started_at: %w", err)
		}
		st.FinishedAt, err = parseNullTime(finishedAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse step finished_at: %w", err)
		}
		steps = append(steps, st)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate steps: %w", err)
	}
	return steps, nil
}

// AppendEvent inserts an immutable audit event and returns its autoincrement ID.
func (s *Store) AppendEvent(ctx context.Context, ev Event) (int64, error) {
	if ev.PayloadJSON == "" {
		ev.PayloadJSON = "{}"
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}

	res, err := s.db.ExecContext(ctx, `
		INSERT INTO events (
			run_id, step_id, event_type, actor_type, actor_id, payload_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		nullString(ev.RunID),
		nullString(ev.StepID),
		ev.EventType,
		ev.ActorType,
		ev.ActorID,
		ev.PayloadJSON,
		formatTime(ev.CreatedAt),
	)
	if err != nil {
		return 0, fmt.Errorf("store: append event: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: event last insert id: %w", err)
	}
	return id, nil
}

// ListEvents returns events with id > afterID ordered by id ASC.
// If runID is empty, events across all runs (including system events) are returned.
func (s *Store) ListEvents(ctx context.Context, runID string, afterID int64) ([]Event, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if runID != "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, run_id, step_id, event_type, actor_type, actor_id, payload_json, created_at
			FROM events
			WHERE run_id = ? AND id > ?
			ORDER BY id ASC`, runID, afterID)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, run_id, step_id, event_type, actor_type, actor_id, payload_json, created_at
			FROM events
			WHERE id > ?
			ORDER BY id ASC`, afterID)
	}
	if err != nil {
		return nil, fmt.Errorf("store: list events: %w", err)
	}
	defer rows.Close()

	events := []Event{}
	for rows.Next() {
		var ev Event
		var runIDNull, stepIDNull sql.NullString
		var createdAtStr string
		if err := rows.Scan(
			&ev.ID,
			&runIDNull,
			&stepIDNull,
			&ev.EventType,
			&ev.ActorType,
			&ev.ActorID,
			&ev.PayloadJSON,
			&createdAtStr,
		); err != nil {
			return nil, fmt.Errorf("store: scan event: %w", err)
		}
		ev.RunID = runIDNull.String
		ev.StepID = stepIDNull.String
		ev.CreatedAt, err = parseTime(createdAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse event created_at: %w", err)
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate events: %w", err)
	}
	return events, nil
}

// ListEventsByType returns up to limit most recent events of the given eventType,
// ordered newest first (id DESC).
func (s *Store) ListEventsByType(ctx context.Context, eventType string, limit int) ([]Event, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, run_id, step_id, event_type, actor_type, actor_id, payload_json, created_at
		FROM events
		WHERE event_type = ?
		ORDER BY id DESC
		LIMIT ?`, eventType, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list events by type: %w", err)
	}
	defer rows.Close()

	events := []Event{}
	for rows.Next() {
		var ev Event
		var runIDNull, stepIDNull sql.NullString
		var createdAtStr string
		if err := rows.Scan(
			&ev.ID,
			&runIDNull,
			&stepIDNull,
			&ev.EventType,
			&ev.ActorType,
			&ev.ActorID,
			&ev.PayloadJSON,
			&createdAtStr,
		); err != nil {
			return nil, fmt.Errorf("store: scan event by type: %w", err)
		}
		ev.RunID = runIDNull.String
		ev.StepID = stepIDNull.String
		ev.CreatedAt, err = parseTime(createdAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse event created_at: %w", err)
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate events by type: %w", err)
	}
	return events, nil
}

// SaveArtifact inserts or updates an artifact record.
func (s *Store) SaveArtifact(ctx context.Context, art Artifact) error {
	if art.ID == "" {
		return errors.New("store: artifact id is required")
	}
	if art.RunID == "" {
		return errors.New("store: artifact run_id is required")
	}
	if art.MetadataJSON == "" {
		art.MetadataJSON = "{}"
	}
	if art.CreatedAt.IsZero() {
		art.CreatedAt = time.Now().UTC()
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO artifacts (
			id, run_id, step_id, kind, content_path, sha256, metadata_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			run_id = excluded.run_id,
			step_id = excluded.step_id,
			kind = excluded.kind,
			content_path = excluded.content_path,
			sha256 = excluded.sha256,
			metadata_json = excluded.metadata_json,
			created_at = excluded.created_at`,
		art.ID,
		art.RunID,
		nullString(art.StepID),
		art.Kind,
		art.ContentPath,
		art.SHA256,
		art.MetadataJSON,
		formatTime(art.CreatedAt),
	)
	if err != nil {
		return fmt.Errorf("store: save artifact: %w", err)
	}
	return nil
}

// DeleteRetroRawOutputsOlderThan removes raw_output artifacts whose run id is
// not a row in runs (retro transcripts) and whose created_at is before olderThan.
// Artifacts that belong to a real run are left for the run-delete trigger.
// The returned records are the deleted rows so the caller can remove the files.
func (s *Store) DeleteRetroRawOutputsOlderThan(ctx context.Context, olderThan time.Time) ([]Artifact, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.run_id, a.step_id, a.kind, a.content_path, a.sha256, a.metadata_json, a.created_at
		FROM artifacts a
		LEFT JOIN runs r ON r.id = a.run_id
		WHERE a.kind = ? AND r.id IS NULL`, ArtifactKindRawOutput)
	if err != nil {
		return nil, fmt.Errorf("store: list retro raw outputs: %w", err)
	}
	defer rows.Close()

	var doomed []Artifact
	for rows.Next() {
		var art Artifact
		var stepIDNull sql.NullString
		var createdAtStr string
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
			return nil, fmt.Errorf("store: scan retro raw output: %w", err)
		}
		art.StepID = stepIDNull.String
		art.CreatedAt, err = parseTime(createdAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse retro raw output created_at: %w", err)
		}
		if art.CreatedAt.Before(olderThan) {
			doomed = append(doomed, art)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate retro raw outputs: %w", err)
	}
	for _, art := range doomed {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM artifacts WHERE id = ?`, art.ID); err != nil {
			return nil, fmt.Errorf("store: delete retro raw output %s: %w", art.ID, err)
		}
	}
	return doomed, nil
}

// ListArtifacts returns all artifacts for a run ordered chronologically.
// The last row is the newest. handleGetStepRawOutput relies on that order when
// several raw_output rows exist for one step: it returns the latest attempt,
// not an earlier resume.
func (s *Store) ListArtifacts(ctx context.Context, runID string) ([]Artifact, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, run_id, step_id, kind, content_path, sha256, metadata_json, created_at
		FROM artifacts
		WHERE run_id = ?
		ORDER BY created_at ASC, id ASC`, runID)
	if err != nil {
		return nil, fmt.Errorf("store: list artifacts: %w", err)
	}
	defer rows.Close()

	artifacts := []Artifact{}
	for rows.Next() {
		var art Artifact
		var stepIDNull sql.NullString
		var createdAtStr string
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
			return nil, fmt.Errorf("store: scan artifact: %w", err)
		}
		art.StepID = stepIDNull.String
		art.CreatedAt, err = parseTime(createdAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse artifact created_at: %w", err)
		}
		artifacts = append(artifacts, art)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate artifacts: %w", err)
	}
	return artifacts, nil
}

// GetArtifact retrieves a single artifact by its unique ID.
func (s *Store) GetArtifact(ctx context.Context, id string) (*Artifact, error) {
	if strings.TrimSpace(id) == "" {
		return nil, fmt.Errorf("%w: artifact id is empty", ErrNotFound)
	}
	var art Artifact
	var stepIDNull sql.NullString
	var createdAtStr string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, run_id, step_id, kind, content_path, sha256, metadata_json, created_at
		FROM artifacts
		WHERE id = ?`, id).Scan(
		&art.ID,
		&art.RunID,
		&stepIDNull,
		&art.Kind,
		&art.ContentPath,
		&art.SHA256,
		&art.MetadataJSON,
		&createdAtStr,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %w", ErrNotFound, sql.ErrNoRows)
		}
		return nil, fmt.Errorf("store: get artifact: %w", err)
	}
	art.StepID = stepIDNull.String
	art.CreatedAt, err = parseTime(createdAtStr)
	if err != nil {
		return nil, fmt.Errorf("store: parse artifact created_at: %w", err)
	}
	return &art, nil
}

// GetPollState retrieves persisted polling state for a source plugin.
func (s *Store) GetPollState(ctx context.Context, source string) (*PollState, error) {
	var ps PollState
	var updatedAtStr string
	err := s.db.QueryRowContext(ctx, `
		SELECT source_name, etag, last_cursor, updated_at
		FROM poll_state
		WHERE source_name = ?`, source).Scan(
		&ps.SourceName,
		&ps.ETag,
		&ps.LastCursor,
		&updatedAtStr,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %w", ErrNotFound, sql.ErrNoRows)
		}
		return nil, fmt.Errorf("store: get poll state: %w", err)
	}
	ps.UpdatedAt, err = parseTime(updatedAtStr)
	if err != nil {
		return nil, fmt.Errorf("store: parse poll state updated_at: %w", err)
	}
	return &ps, nil
}

// SavePollState inserts or updates polling state for a source plugin.
func (s *Store) SavePollState(ctx context.Context, state PollState) error {
	if state.SourceName == "" {
		return errors.New("store: source_name is required")
	}
	updatedAt := state.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO poll_state (source_name, etag, last_cursor, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(source_name) DO UPDATE SET
			etag = excluded.etag,
			last_cursor = excluded.last_cursor,
			updated_at = excluded.updated_at`,
		state.SourceName,
		state.ETag,
		state.LastCursor,
		formatTime(updatedAt),
	)
	if err != nil {
		return fmt.Errorf("store: save poll state: %w", err)
	}
	return nil
}

// GetKnob retrieves a runtime knob by key.
func (s *Store) GetKnob(ctx context.Context, key string) (*Knob, error) {
	var k Knob
	var updatedAtStr string
	err := s.db.QueryRowContext(ctx, `
		SELECT key, value, updated_by, updated_at
		FROM runtime_knobs
		WHERE key = ?`, key).Scan(
		&k.Key,
		&k.Value,
		&k.UpdatedBy,
		&updatedAtStr,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %w", ErrNotFound, sql.ErrNoRows)
		}
		return nil, fmt.Errorf("store: get knob: %w", err)
	}
	k.UpdatedAt, err = parseTime(updatedAtStr)
	if err != nil {
		return nil, fmt.Errorf("store: parse knob updated_at: %w", err)
	}
	return &k, nil
}

// SetKnob inserts or updates a runtime knob and refreshes updated_at.
func (s *Store) SetKnob(ctx context.Context, knob Knob) error {
	if knob.Key == "" {
		return errors.New("store: knob key is required")
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO runtime_knobs (key, value, updated_by, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET
			value = excluded.value,
			updated_by = excluded.updated_by,
			updated_at = excluded.updated_at`,
		knob.Key,
		knob.Value,
		knob.UpdatedBy,
		formatTime(time.Now()),
	)
	if err != nil {
		return fmt.Errorf("store: set knob: %w", err)
	}
	return nil
}

// ListKnobs returns all runtime knobs ordered by key.
func (s *Store) ListKnobs(ctx context.Context) ([]Knob, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT key, value, updated_by, updated_at
		FROM runtime_knobs
		ORDER BY key ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list knobs: %w", err)
	}
	defer rows.Close()

	knobs := []Knob{}
	for rows.Next() {
		var k Knob
		var updatedAtStr string
		if err := rows.Scan(&k.Key, &k.Value, &k.UpdatedBy, &updatedAtStr); err != nil {
			return nil, fmt.Errorf("store: scan knob: %w", err)
		}
		k.UpdatedAt, err = parseTime(updatedAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse knob updated_at: %w", err)
		}
		knobs = append(knobs, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate knobs: %w", err)
	}
	return knobs, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanRun(row rowScanner) (Run, error) {
	var (
		r             Run
		prNum         sql.NullInt64
		prURL         sql.NullString
		reasonsJSON   string
		parentRunID   sql.NullString
		createdAtStr  string
		updatedAtStr  string
		finishedAtStr sql.NullString
	)
	err := row.Scan(
		&r.ID,
		&r.IssueNumber,
		&r.IssueTitle,
		&r.IssueURL,
		&r.Branch,
		&prNum,
		&prURL,
		&r.Status,
		&r.CurrentStep,
		&r.CurrentTier,
		&r.AttemptCount,
		&r.RiskLevel,
		&reasonsJSON,
		&parentRunID,
		&r.SandboxMode,
		&r.TokensIn,
		&r.TokensOut,
		&r.CacheReadTokens,
		&r.CacheCreationTokens,
		&r.CacheHits,
		&r.EstimatedCostUSD,
		&createdAtStr,
		&updatedAtStr,
		&finishedAtStr,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Run{}, fmt.Errorf("%w: %w", ErrNotFound, sql.ErrNoRows)
		}
		return Run{}, fmt.Errorf("store: scan run: %w", err)
	}

	if prNum.Valid {
		r.PRNumber = int(prNum.Int64)
	}
	r.PRURL = prURL.String
	r.ParentRunID = parentRunID.String

	if reasonsJSON == "" {
		r.RiskReasons = []string{}
	} else if err := json.Unmarshal([]byte(reasonsJSON), &r.RiskReasons); err != nil {
		return Run{}, fmt.Errorf("store: unmarshal risk reasons: %w", err)
	}
	if r.RiskReasons == nil {
		r.RiskReasons = []string{}
	}

	r.CreatedAt, err = parseTime(createdAtStr)
	if err != nil {
		return Run{}, fmt.Errorf("store: parse run created_at: %w", err)
	}
	r.UpdatedAt, err = parseTime(updatedAtStr)
	if err != nil {
		return Run{}, fmt.Errorf("store: parse run updated_at: %w", err)
	}
	r.FinishedAt, err = parseNullTime(finishedAtStr)
	if err != nil {
		return Run{}, fmt.Errorf("store: parse run finished_at: %w", err)
	}

	return r, nil
}

func isDuplicateIssueError(err error) bool {
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code() == sqliteConstraintUnique {
		return strings.Contains(err.Error(), "runs.issue_number") || strings.Contains(err.Error(), "idx_runs_active_issue")
	}
	return strings.Contains(err.Error(), "UNIQUE constraint failed: runs.issue_number") || strings.Contains(err.Error(), "idx_runs_active_issue")
}

func marshalStringSlice(items []string) (string, error) {
	if len(items) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func nullInt(v int) sql.NullInt64 {
	if v <= 0 {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: int64(v), Valid: true}
}

func nullString(v string) sql.NullString {
	if v == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: v, Valid: true}
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func formatNullTime(t *time.Time) sql.NullString {
	if t == nil || t.IsZero() {
		return sql.NullString{}
	}
	return sql.NullString{String: formatTime(*t), Valid: true}
}

func parseTime(s string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, s)
}

func parseNullTime(ns sql.NullString) (*time.Time, error) {
	if !ns.Valid || ns.String == "" {
		return nil, nil
	}
	t, err := parseTime(ns.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}
