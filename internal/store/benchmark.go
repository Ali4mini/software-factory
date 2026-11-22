package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

const (
	// BenchmarkRoleCoder identifies coding agent model benchmarks.
	BenchmarkRoleCoder = "coder"
	// BenchmarkRoleReviewer identifies reviewer agent model benchmarks.
	BenchmarkRoleReviewer = "reviewer"
	// BenchmarkRolePlanner identifies planner agent model benchmarks.
	BenchmarkRolePlanner = "planner"
	// BenchmarkRoleRetro identifies retrospective agent model benchmarks.
	BenchmarkRoleRetro = "retro"
)

// BenchmarkRun represents a persisted per-agent model benchmark evaluation row in benchmark_runs.
type BenchmarkRun struct {
	ID               string    `json:"id"`
	Role             string    `json:"role"`
	CandidateHarness string    `json:"candidate_harness"`
	CandidateModel   string    `json:"candidate_model"`
	SourceRunID      string    `json:"source_run_id"`
	Score            float64   `json:"score"`
	MetricsJSON      string    `json:"metrics_json"`
	CreatedAt        time.Time `json:"created_at"`
}

// IsValidBenchmarkRole reports whether role is one of coder|reviewer|planner|retro.
func IsValidBenchmarkRole(role string) bool {
	switch strings.TrimSpace(role) {
	case BenchmarkRoleCoder, BenchmarkRoleReviewer, BenchmarkRolePlanner, BenchmarkRoleRetro:
		return true
	default:
		return false
	}
}

// SaveBenchmarkRun validates and persists a benchmark_runs record, generating ID and CreatedAt when omitted.
func (s *Store) SaveBenchmarkRun(ctx context.Context, run BenchmarkRun) error {
	if s == nil || s.db == nil {
		return errors.New("store: database is not initialized")
	}

	run.Role = strings.TrimSpace(run.Role)
	if !IsValidBenchmarkRole(run.Role) {
		return fmt.Errorf("store: invalid benchmark role %q (expected coder|reviewer|planner|retro)", run.Role)
	}
	run.CandidateHarness = strings.TrimSpace(run.CandidateHarness)
	if run.CandidateHarness == "" {
		return errors.New("store: benchmark candidate_harness is required")
	}
	run.CandidateModel = strings.TrimSpace(run.CandidateModel)
	if run.CandidateModel == "" {
		return errors.New("store: benchmark candidate_model is required")
	}
	run.SourceRunID = strings.TrimSpace(run.SourceRunID)
	if run.SourceRunID == "" {
		return errors.New("store: benchmark source_run_id is required")
	}
	if math.IsNaN(run.Score) || math.IsInf(run.Score, 0) {
		return errors.New("store: benchmark score must be finite")
	}

	run.MetricsJSON = strings.TrimSpace(run.MetricsJSON)
	if run.MetricsJSON == "" {
		run.MetricsJSON = "{}"
	}
	run.ID = strings.TrimSpace(run.ID)
	if run.ID == "" {
		run.ID = newBenchmarkID("bench")
	}
	if run.CreatedAt.IsZero() {
		run.CreatedAt = time.Now().UTC()
	} else {
		run.CreatedAt = run.CreatedAt.UTC()
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO benchmark_runs (
			id, role, candidate_harness, candidate_model, source_run_id, score, metrics_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			role = excluded.role,
			candidate_harness = excluded.candidate_harness,
			candidate_model = excluded.candidate_model,
			source_run_id = excluded.source_run_id,
			score = excluded.score,
			metrics_json = excluded.metrics_json,
			created_at = excluded.created_at`,
		run.ID,
		run.Role,
		run.CandidateHarness,
		run.CandidateModel,
		run.SourceRunID,
		run.Score,
		run.MetricsJSON,
		formatTime(run.CreatedAt),
	)
	if err != nil {
		return fmt.Errorf("store: save benchmark run: %w", err)
	}
	return nil
}

// ListBenchmarkRuns returns persisted benchmark evaluations ordered newest first.
// If role is empty, runs across all roles are returned; otherwise results are filtered by role.
func (s *Store) ListBenchmarkRuns(ctx context.Context, role string) ([]BenchmarkRun, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}

	query := `
		SELECT id, role, candidate_harness, candidate_model, source_run_id, score, metrics_json, created_at
		FROM benchmark_runs`
	var args []any
	if trimmedRole := strings.TrimSpace(role); trimmedRole != "" {
		query += " WHERE role = ?"
		args = append(args, trimmedRole)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list benchmark runs: %w", err)
	}
	defer rows.Close()

	results := []BenchmarkRun{}
	for rows.Next() {
		var (
			br           BenchmarkRun
			createdAtStr string
		)
		if err := rows.Scan(
			&br.ID,
			&br.Role,
			&br.CandidateHarness,
			&br.CandidateModel,
			&br.SourceRunID,
			&br.Score,
			&br.MetricsJSON,
			&createdAtStr,
		); err != nil {
			return nil, fmt.Errorf("store: scan benchmark run: %w", err)
		}
		br.CreatedAt, err = parseTime(createdAtStr)
		if err != nil {
			return nil, fmt.Errorf("store: parse benchmark run created_at: %w", err)
		}
		results = append(results, br)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate benchmark runs: %w", err)
	}

	sort.Slice(results, func(i, j int) bool {
		if !results[i].CreatedAt.Equal(results[j].CreatedAt) {
			return results[i].CreatedAt.After(results[j].CreatedAt)
		}
		return results[i].ID < results[j].ID
	})
	return results, nil
}

func newBenchmarkID(prefix string) string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UTC().UnixNano())
	}
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(buf[:]))
}
