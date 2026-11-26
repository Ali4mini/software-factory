package store_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/store"
)

func TestStore_RunLifecycleAndIdempotentIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state", "factory.db")

	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open() failed: %v", err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Errorf("s.Close() failed: %v", err)
		}
	}()

	// Verify WAL mode, foreign_keys, and busy_timeout PRAGMAs are active.
	var journalMode string
	if err := s.DB().QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&journalMode); err != nil {
		t.Fatalf("PRAGMA journal_mode failed: %v", err)
	}
	if journalMode != "wal" {
		t.Fatalf("expected journal_mode=wal, got %q", journalMode)
	}

	var fkEnabled int
	if err := s.DB().QueryRowContext(ctx, "PRAGMA foreign_keys;").Scan(&fkEnabled); err != nil {
		t.Fatalf("PRAGMA foreign_keys failed: %v", err)
	}
	if fkEnabled != 1 {
		t.Fatalf("expected foreign_keys=1, got %d", fkEnabled)
	}

	var busyTimeout int
	if err := s.DB().QueryRowContext(ctx, "PRAGMA busy_timeout;").Scan(&busyTimeout); err != nil {
		t.Fatalf("PRAGMA busy_timeout failed: %v", err)
	}
	if busyTimeout != 5000 {
		t.Fatalf("expected busy_timeout=5000, got %d", busyTimeout)
	}

	// CreateRun succeeds once.
	run1 := store.Run{
		ID:          "run-1",
		IssueNumber: 42,
		IssueTitle:  "Add login rate limiter",
		IssueURL:    "https://github.com/owner/repo/issues/42",
		Branch:      "factory/issue-42",
		Status:      "queued",
		CurrentStep: "spec",
		RiskLevel:   "low",
		RiskReasons: []string{},
	}
	if err := s.CreateRun(ctx, run1); err != nil {
		t.Fatalf("CreateRun() failed: %v", err)
	}

	// Duplicate issue_number must map to ErrDuplicateIssue (Review Focus #1).
	dupRun := store.Run{
		ID:          "run-2",
		IssueNumber: 42,
		IssueTitle:  "Duplicate poll of issue 42",
		IssueURL:    "https://github.com/owner/repo/issues/42",
		Branch:      "factory/issue-42-dup",
		Status:      "queued",
		CurrentStep: "spec",
	}
	err = s.CreateRun(ctx, dupRun)
	if !errors.Is(err, store.ErrDuplicateIssue) {
		t.Fatalf("expected ErrDuplicateIssue, got %v", err)
	}

	// Duplicate run ID (primary key) must NOT be misclassified as ErrDuplicateIssue.
	dupIDRun := store.Run{
		ID:          "run-1",
		IssueNumber: 999,
		IssueTitle:  "Different issue same ID",
		IssueURL:    "https://github.com/owner/repo/issues/999",
		Branch:      "factory/issue-999",
		Status:      "queued",
		CurrentStep: "spec",
	}
	err = s.CreateRun(ctx, dupIDRun)
	if err == nil || errors.Is(err, store.ErrDuplicateIssue) {
		t.Fatalf("expected non-ErrDuplicateIssue error for duplicate run ID, got %v", err)
	}

	// GetRun & GetRunByIssue return persisted state.
	got, err := s.GetRun(ctx, "run-1")
	if err != nil {
		t.Fatalf("GetRun() failed: %v", err)
	}
	if got.IssueNumber != 42 || got.IssueTitle != "Add login rate limiter" || got.Status != "queued" || got.RiskLevel != "low" {
		t.Fatalf("unexpected GetRun result: %+v", got)
	}
	if got.CreatedAt.IsZero() || got.UpdatedAt.IsZero() {
		t.Fatalf("expected non-zero CreatedAt and UpdatedAt, got %+v", got)
	}

	gotByIssue, err := s.GetRunByIssue(ctx, 42)
	if err != nil {
		t.Fatalf("GetRunByIssue() failed: %v", err)
	}
	if gotByIssue.ID != "run-1" {
		t.Fatalf("expected run-1, got %q", gotByIssue.ID)
	}

	// UpdateRun updates mutable fields and advances updated_at.
	time.Sleep(2 * time.Millisecond)
	finished := time.Now().UTC()
	got.Status = "held_for_human"
	got.CurrentStep = "release"
	got.CurrentTier = 1
	got.AttemptCount = 2
	got.PRNumber = 108
	got.PRURL = "https://github.com/owner/repo/pull/108"
	got.RiskLevel = "high"
	got.RiskReasons = []string{"matches protected path factory.yaml"}
	got.FinishedAt = &finished

	if err := s.UpdateRun(ctx, *got); err != nil {
		t.Fatalf("UpdateRun() failed: %v", err)
	}

	updated, err := s.GetRun(ctx, "run-1")
	if err != nil {
		t.Fatalf("GetRun() after update failed: %v", err)
	}
	if !updated.UpdatedAt.After(got.UpdatedAt) {
		t.Fatalf("expected UpdatedAt to advance (%v -> %v)", got.UpdatedAt, updated.UpdatedAt)
	}
	if updated.Status != "held_for_human" || updated.PRNumber != 108 || updated.RiskLevel != "high" {
		t.Fatalf("unexpected updated run: %+v", updated)
	}
	if len(updated.RiskReasons) != 1 || updated.RiskReasons[0] != "matches protected path factory.yaml" {
		t.Fatalf("unexpected RiskReasons: %#v", updated.RiskReasons)
	}
	if updated.FinishedAt == nil || !updated.FinishedAt.Equal(finished) {
		t.Fatalf("expected FinishedAt=%v, got %v", finished, updated.FinishedAt)
	}

	// Create a second run and verify ListRuns filtering.
	if err := s.CreateRun(ctx, store.Run{
		ID:          "run-3",
		IssueNumber: 43,
		IssueTitle:  "Fix typo",
		IssueURL:    "https://github.com/owner/repo/issues/43",
		Branch:      "factory/issue-43",
		Status:      "merged",
		CurrentStep: "release",
		RiskLevel:   "low",
	}); err != nil {
		t.Fatalf("CreateRun(run-3) failed: %v", err)
	}

	highRiskRuns, err := s.ListRuns(ctx, store.RunFilter{RiskLevel: "high"})
	if err != nil {
		t.Fatalf("ListRuns(high) failed: %v", err)
	}
	if len(highRiskRuns) != 1 || highRiskRuns[0].ID != "run-1" {
		t.Fatalf("expected [run-1], got %+v", highRiskRuns)
	}

	mergedRuns, err := s.ListRuns(ctx, store.RunFilter{Status: "merged", Limit: 10})
	if err != nil {
		t.Fatalf("ListRuns(merged) failed: %v", err)
	}
	if len(mergedRuns) != 1 || mergedRuns[0].ID != "run-3" {
		t.Fatalf("expected [run-3], got %+v", mergedRuns)
	}

	offsetRuns, err := s.ListRuns(ctx, store.RunFilter{Offset: 1})
	if err != nil {
		t.Fatalf("ListRuns(offset=1) failed: %v", err)
	}
	if len(offsetRuns) != 1 {
		t.Fatalf("expected 1 run with offset=1, got %d", len(offsetRuns))
	}

	// Not found checks.
	if _, err := s.GetRun(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing run, got %v", err)
	}
	if err := s.UpdateRun(ctx, store.Run{ID: "missing", Status: "failed", CurrentStep: "spec"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on UpdateRun for missing run, got %v", err)
	}

	// Reopening the same DB path applies migrations idempotently and preserves data.
	if err := s.Close(); err != nil {
		t.Fatalf("Close() before reopen failed: %v", err)
	}
	s2, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen store.Open() failed: %v", err)
	}
	defer s2.Close()

	reopened, err := s2.GetRunByIssue(ctx, 42)
	if err != nil || reopened.ID != "run-1" {
		t.Fatalf("expected persisted run-1 after reopen, got %+v, err=%v", reopened, err)
	}
}

func TestStore_StepCheckpointsEventsAndArtifacts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatalf("store.Open() failed: %v", err)
	}
	defer s.Close()

	if err := s.CreateRun(ctx, store.Run{
		ID:          "run-10",
		IssueNumber: 10,
		IssueTitle:  "Implement cache",
		IssueURL:    "https://github.com/owner/repo/issues/10",
		Branch:      "factory/issue-10",
		Status:      "running",
		CurrentStep: "spec",
	}); err != nil {
		t.Fatalf("CreateRun() failed: %v", err)
	}

	// Foreign key constraint should reject step for unknown run_id.
	if err := s.SaveStep(ctx, store.Step{
		ID:       "step-bad",
		RunID:    "nonexistent",
		StepName: "spec",
		Status:   "running",
	}); err == nil {
		t.Fatalf("expected foreign key error for nonexistent run_id")
	}

	t0 := time.Now().UTC().Add(-3 * time.Second)
	t1 := t0.Add(time.Second)
	t2 := t1.Add(time.Second)

	if err := s.SaveStep(ctx, store.Step{
		ID:        "step-1",
		RunID:     "run-10",
		StepName:  "spec",
		TierIndex: 0,
		Round:     1,
		Status:    "running",
		Harness:   "claude-code",
		Model:     "claude-sonnet-4-6",
		StartedAt: t0,
	}); err != nil {
		t.Fatalf("SaveStep(step-1) failed: %v", err)
	}

	// Upsert step-1 to completed with usage metrics.
	fin := t0.Add(500 * time.Millisecond)
	if err := s.SaveStep(ctx, store.Step{
		ID:               "step-1",
		RunID:            "run-10",
		StepName:         "spec",
		TierIndex:        0,
		Round:            1,
		Status:           "completed",
		Harness:          "claude-code",
		Model:            "claude-sonnet-4-6",
		TokensIn:         1200,
		TokensOut:        450,
		EstimatedCostUSD: 0.014,
		StartedAt:        t0,
		FinishedAt:       &fin,
		SummaryJSON:      `{"spec_ready":true}`,
	}); err != nil {
		t.Fatalf("SaveStep(step-1 update) failed: %v", err)
	}

	if err := s.SaveStep(ctx, store.Step{
		ID:        "step-2",
		RunID:     "run-10",
		StepName:  "build",
		TierIndex: 0,
		Round:     1,
		Status:    "completed",
		Harness:   "claude-code",
		Model:     "claude-sonnet-4-6",
		StartedAt: t1,
	}); err != nil {
		t.Fatalf("SaveStep(step-2) failed: %v", err)
	}
	if err := s.SaveStep(ctx, store.Step{
		ID:        "step-3",
		RunID:     "run-10",
		StepName:  "verify",
		TierIndex: 0,
		Round:     1,
		Status:    "failed",
		StartedAt: t2,
	}); err != nil {
		t.Fatalf("SaveStep(step-3) failed: %v", err)
	}

	steps, err := s.ListSteps(ctx, "run-10")
	if err != nil {
		t.Fatalf("ListSteps() failed: %v", err)
	}
	if len(steps) != 3 {
		t.Fatalf("expected 3 steps, got %d", len(steps))
	}
	if steps[0].ID != "step-1" || steps[1].ID != "step-2" || steps[2].ID != "step-3" {
		t.Fatalf("unexpected step order: %+v", steps)
	}
	if steps[0].Status != "completed" || steps[0].TokensIn != 1200 || steps[0].SummaryJSON != `{"spec_ready":true}` {
		t.Fatalf("unexpected upserted step-1: %+v", steps[0])
	}

	// AppendEvent and cursor-based ListEvents with actor_type + actor_id.
	ev1ID, err := s.AppendEvent(ctx, store.Event{
		RunID:       "run-10",
		StepID:      "step-1",
		EventType:   "step_started",
		ActorType:   "agent",
		ActorID:     "planner",
		PayloadJSON: `{"tier":0}`,
	})
	if err != nil || ev1ID <= 0 {
		t.Fatalf("AppendEvent(1) failed: id=%d err=%v", ev1ID, err)
	}
	ev2ID, err := s.AppendEvent(ctx, store.Event{
		RunID:       "run-10",
		EventType:   "human_answered",
		ActorType:   "human",
		ActorID:     "alireza",
		PayloadJSON: `{"answer":"proceed"}`,
	})
	if err != nil || ev2ID <= ev1ID {
		t.Fatalf("AppendEvent(2) failed: id=%d err=%v", ev2ID, err)
	}
	// System event without run_id.
	if _, err := s.AppendEvent(ctx, store.Event{
		EventType: "queue_paused",
		ActorType: "human",
		ActorID:   "partner",
	}); err != nil {
		t.Fatalf("AppendEvent(system) failed: %v", err)
	}

	runEvents, err := s.ListEvents(ctx, "run-10", 0)
	if err != nil {
		t.Fatalf("ListEvents(all for run) failed: %v", err)
	}
	if len(runEvents) != 2 {
		t.Fatalf("expected 2 events for run-10, got %d", len(runEvents))
	}
	if runEvents[1].ActorType != "human" || runEvents[1].ActorID != "alireza" {
		t.Fatalf("unexpected actor fields on event 2: %+v", runEvents[1])
	}

	afterEvents, err := s.ListEvents(ctx, "run-10", ev1ID)
	if err != nil {
		t.Fatalf("ListEvents(afterID) failed: %v", err)
	}
	if len(afterEvents) != 1 || afterEvents[0].ID != ev2ID {
		t.Fatalf("expected only event %d after cursor %d, got %+v", ev2ID, ev1ID, afterEvents)
	}

	allEvents, err := s.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatalf("ListEvents(all) failed: %v", err)
	}
	if len(allEvents) != 3 {
		t.Fatalf("expected 3 total events, got %d", len(allEvents))
	}

	// SaveArtifact & ListArtifacts (including nullable step_id).
	if err := s.SaveArtifact(ctx, store.Artifact{
		ID:           "art-1",
		RunID:        "run-10",
		StepID:       "step-1",
		Kind:         "spec",
		ContentPath:  "/data/artifacts/run-10/spec.md",
		SHA256:       "sha256:aaaa",
		MetadataJSON: `{"bytes":512}`,
	}); err != nil {
		t.Fatalf("SaveArtifact(art-1) failed: %v", err)
	}
	if err := s.SaveArtifact(ctx, store.Artifact{
		ID:          "art-2",
		RunID:       "run-10",
		Kind:        "risk_report",
		ContentPath: "/data/artifacts/run-10/risk.json",
		SHA256:      "sha256:bbbb",
	}); err != nil {
		t.Fatalf("SaveArtifact(art-2) failed: %v", err)
	}

	arts, err := s.ListArtifacts(ctx, "run-10")
	if err != nil {
		t.Fatalf("ListArtifacts() failed: %v", err)
	}
	if len(arts) != 2 || arts[0].ID != "art-1" || arts[1].ID != "art-2" {
		t.Fatalf("unexpected artifacts: %+v", arts)
	}
	if arts[1].StepID != "" || arts[1].MetadataJSON != "{}" {
		t.Fatalf("unexpected defaults on art-2: %+v", arts[1])
	}
}

func TestStore_PollStateAndKnobs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatalf("store.Open() failed: %v", err)
	}
	defer s.Close()

	// PollState: missing returns ErrNotFound, SavePollState upserts ETag and cursor.
	if _, err := s.GetPollState(ctx, "github"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for initial poll state, got %v", err)
	}

	if err := s.SavePollState(ctx, store.PollState{
		SourceName: "github",
		ETag:       `W/"etag-1"`,
		LastCursor: "2026-11-22T01:00:00Z",
	}); err != nil {
		t.Fatalf("SavePollState(1) failed: %v", err)
	}

	ps, err := s.GetPollState(ctx, "github")
	if err != nil {
		t.Fatalf("GetPollState() failed: %v", err)
	}
	if ps.ETag != `W/"etag-1"` || ps.LastCursor != "2026-11-22T01:00:00Z" || ps.UpdatedAt.IsZero() {
		t.Fatalf("unexpected poll state: %+v", ps)
	}

	if err := s.SavePollState(ctx, store.PollState{
		SourceName: "github",
		ETag:       `W/"etag-2"`,
		LastCursor: "2026-11-22T02:00:00Z",
	}); err != nil {
		t.Fatalf("SavePollState(2) failed: %v", err)
	}
	ps2, err := s.GetPollState(ctx, "github")
	if err != nil || ps2.ETag != `W/"etag-2"` || ps2.LastCursor != "2026-11-22T02:00:00Z" {
		t.Fatalf("unexpected updated poll state: %+v, err=%v", ps2, err)
	}

	// Runtime knobs: missing returns ErrNotFound, SetKnob upserts, ListKnobs returns sorted keys.
	if _, err := s.GetKnob(ctx, "concurrency"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing knob, got %v", err)
	}

	if err := s.SetKnob(ctx, store.Knob{
		Key:       "concurrency",
		Value:     "2",
		UpdatedBy: "alireza",
	}); err != nil {
		t.Fatalf("SetKnob(concurrency v1) failed: %v", err)
	}
	k1, err := s.GetKnob(ctx, "concurrency")
	if err != nil {
		t.Fatalf("GetKnob() failed: %v", err)
	}

	time.Sleep(2 * time.Millisecond)
	if err := s.SetKnob(ctx, store.Knob{
		Key:       "concurrency",
		Value:     "4",
		UpdatedBy: "partner",
	}); err != nil {
		t.Fatalf("SetKnob(concurrency v2) failed: %v", err)
	}
	k2, err := s.GetKnob(ctx, "concurrency")
	if err != nil {
		t.Fatalf("GetKnob() after upsert failed: %v", err)
	}
	if k2.Value != "4" || k2.UpdatedBy != "partner" || !k2.UpdatedAt.After(k1.UpdatedAt) {
		t.Fatalf("unexpected upserted knob: %+v (prev %+v)", k2, k1)
	}

	if err := s.SetKnob(ctx, store.Knob{
		Key:       "retro_max_prs_per_week",
		Value:     "3",
		UpdatedBy: "alireza",
	}); err != nil {
		t.Fatalf("SetKnob(retro_max_prs_per_week) failed: %v", err)
	}

	knobs, err := s.ListKnobs(ctx)
	if err != nil {
		t.Fatalf("ListKnobs() failed: %v", err)
	}
	if len(knobs) != 2 || knobs[0].Key != "concurrency" || knobs[1].Key != "retro_max_prs_per_week" {
		t.Fatalf("unexpected knobs list: %+v", knobs)
	}
}

func TestStore_GetArtifactAndResetRunForRerun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatalf("store.Open() failed: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC()
	if err := s.CreateRun(ctx, store.Run{
		ID:          "run-rerun-1",
		IssueNumber: 91,
		IssueTitle:  "Test rerun",
		IssueURL:    "https://github.com/acme/repo/issues/91",
		Branch:      "factory/issue-91",
		Status:      "failed",
		CurrentStep: "review",
		CurrentTier: 0,
		FinishedAt:  &now,
	}); err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}

	if _, err := s.GetArtifact(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing artifact, got %v", err)
	}
	if err := s.SaveArtifact(ctx, store.Artifact{
		ID:          "art-lookup-1",
		RunID:       "run-rerun-1",
		Kind:        "spec",
		ContentPath: "/tmp/artifacts/run-rerun-1/spec.md",
		SHA256:      "deadbeef",
	}); err != nil {
		t.Fatalf("SaveArtifact failed: %v", err)
	}
	art, err := s.GetArtifact(ctx, "art-lookup-1")
	if err != nil {
		t.Fatalf("GetArtifact failed: %v", err)
	}
	if art.RunID != "run-rerun-1" || art.ContentPath != "/tmp/artifacts/run-rerun-1/spec.md" {
		t.Fatalf("unexpected artifact: %+v", art)
	}

	if _, err := s.ResetRunForRerun(ctx, "missing", 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing run reset, got %v", err)
	}
	updated, err := s.ResetRunForRerun(ctx, "run-rerun-1", 1)
	if err != nil {
		t.Fatalf("ResetRunForRerun failed: %v", err)
	}
	if updated.Status != "queued" || updated.CurrentStep != "spec" || updated.CurrentTier != 1 || updated.FinishedAt != nil {
		t.Fatalf("unexpected reset run: %+v", updated)
	}
}

func TestStore_RunAggregatesStepTokensAndCost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatalf("store.Open() failed: %v", err)
	}
	defer s.Close()

	base := time.Now().UTC().Add(-1 * time.Minute)
	if err := s.CreateRun(ctx, store.Run{
		ID:          "run-agg-1",
		IssueNumber: 101,
		IssueTitle:  "With steps",
		IssueURL:    "https://github.com/acme/repo/issues/101",
		Branch:      "factory/issue-101",
		Status:      "running",
		CurrentStep: "build",
		CreatedAt:   base,
		UpdatedAt:   base,
	}); err != nil {
		t.Fatalf("CreateRun(run-agg-1) failed: %v", err)
	}
	if err := s.CreateRun(ctx, store.Run{
		ID:          "run-agg-empty",
		IssueNumber: 102,
		IssueTitle:  "Without steps",
		IssueURL:    "https://github.com/acme/repo/issues/102",
		Branch:      "factory/issue-102",
		Status:      "queued",
		CurrentStep: "spec",
		CreatedAt:   base.Add(time.Second),
		UpdatedAt:   base.Add(time.Second),
	}); err != nil {
		t.Fatalf("CreateRun(run-agg-empty) failed: %v", err)
	}

	if err := s.SaveStep(ctx, store.Step{
		ID:               "st-1",
		RunID:            "run-agg-1",
		StepName:         "spec",
		Status:           "completed",
		TokensIn:         1200,
		TokensOut:        300,
		EstimatedCostUSD: 0.015,
		StartedAt:        base,
	}); err != nil {
		t.Fatalf("SaveStep(st-1) failed: %v", err)
	}
	if err := s.SaveStep(ctx, store.Step{
		ID:               "st-2",
		RunID:            "run-agg-1",
		StepName:         "build",
		Status:           "completed",
		TokensIn:         800,
		TokensOut:        450,
		EstimatedCostUSD: 0.025,
		StartedAt:        base.Add(time.Second),
	}); err != nil {
		t.Fatalf("SaveStep(st-2) failed: %v", err)
	}

	got, err := s.GetRun(ctx, "run-agg-1")
	if err != nil {
		t.Fatalf("GetRun(run-agg-1) failed: %v", err)
	}
	if got.TokensIn != 2000 || got.TokensOut != 750 || got.EstimatedCostUSD < 0.0399 || got.EstimatedCostUSD > 0.0401 {
		t.Fatalf("GetRun totals = (in=%d out=%d cost=%v), want (2000, 750, 0.04)", got.TokensIn, got.TokensOut, got.EstimatedCostUSD)
	}

	byIssue, err := s.GetRunByIssue(ctx, 101)
	if err != nil {
		t.Fatalf("GetRunByIssue(101) failed: %v", err)
	}
	if byIssue.TokensIn != 2000 || byIssue.TokensOut != 750 || byIssue.EstimatedCostUSD < 0.0399 || byIssue.EstimatedCostUSD > 0.0401 {
		t.Fatalf("GetRunByIssue totals = (in=%d out=%d cost=%v), want (2000, 750, 0.04)", byIssue.TokensIn, byIssue.TokensOut, byIssue.EstimatedCostUSD)
	}

	list, err := s.ListRuns(ctx, store.RunFilter{})
	if err != nil {
		t.Fatalf("ListRuns failed: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("len(list) = %d, want 2", len(list))
	}
	if list[0].ID != "run-agg-empty" || list[0].TokensIn != 0 || list[0].TokensOut != 0 || list[0].EstimatedCostUSD != 0 {
		t.Fatalf("expected empty run totals to be zero, got %+v", list[0])
	}
	if list[1].ID != "run-agg-1" || list[1].TokensIn != 2000 || list[1].TokensOut != 750 || list[1].EstimatedCostUSD < 0.0399 || list[1].EstimatedCostUSD > 0.0401 {
		t.Fatalf("ListRuns totals for run-agg-1 = (in=%d out=%d cost=%v), want (2000, 750, 0.04)", list[1].TokensIn, list[1].TokensOut, list[1].EstimatedCostUSD)
	}
}

func TestStore_RawOutputArtifactRetroAndRunDeleteCascade(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatalf("store.Open() failed: %v", err)
	}
	defer s.Close()

	// 1. Retro run IDs are not rows in `runs`, yet raw_output artifacts must persist cleanly.
	if err := s.SaveArtifact(ctx, store.Artifact{
		ID:          "art-retro-raw-1",
		RunID:       "retro-run-abcdef",
		Kind:        store.ArtifactKindRawOutput,
		ContentPath: "/tmp/artifacts/retro-run-abcdef/raw_output-art-retro-raw-1.json",
		SHA256:      "abc123",
	}); err != nil {
		t.Fatalf("SaveArtifact(retro) failed: %v", err)
	}
	retroArts, err := s.ListArtifacts(ctx, "retro-run-abcdef")
	if err != nil || len(retroArts) != 1 || retroArts[0].ID != "art-retro-raw-1" {
		t.Fatalf("ListArtifacts(retro) = %+v, err=%v", retroArts, err)
	}

	// 2. Normal run artifacts are still cascade-deleted when the owning run is deleted.
	if err := s.CreateRun(ctx, store.Run{
		ID:          "run-cascade-1",
		IssueNumber: 501,
		IssueTitle:  "Cascade test",
		IssueURL:    "https://github.com/acme/repo/issues/501",
		Branch:      "factory/issue-501",
		Status:      "failed",
		CurrentStep: "spec",
	}); err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}
	if err := s.SaveArtifact(ctx, store.Artifact{
		ID:          "art-run-raw-1",
		RunID:       "run-cascade-1",
		Kind:        store.ArtifactKindRawOutput,
		ContentPath: "/tmp/artifacts/run-cascade-1/raw_output-art-run-raw-1.json",
		SHA256:      "def456",
	}); err != nil {
		t.Fatalf("SaveArtifact(run) failed: %v", err)
	}
	if _, err := s.DB().ExecContext(ctx, `DELETE FROM runs WHERE id = ?`, "run-cascade-1"); err != nil {
		t.Fatalf("DELETE FROM runs failed: %v", err)
	}
	remaining, err := s.ListArtifacts(ctx, "run-cascade-1")
	if err != nil {
		t.Fatalf("ListArtifacts(after delete) failed: %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("expected run artifacts to cascade-delete with run, got %+v", remaining)
	}
}

func TestStore_PruneRetroRawOutputsByAge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "factory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	oldPath := filepath.Join(dir, "old.json")
	newPath := filepath.Join(dir, "new.json")
	runPath := filepath.Join(dir, "run.json")
	for _, p := range []string{oldPath, newPath, runPath} {
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldAt := time.Now().UTC().Add(-store.RetroRawOutputRetention - time.Hour)
	if err := s.SaveArtifact(ctx, store.Artifact{
		ID: "art-old", RunID: "retro-old", Kind: store.ArtifactKindRawOutput,
		ContentPath: oldPath, CreatedAt: oldAt,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveArtifact(ctx, store.Artifact{
		ID: "art-new", RunID: "retro-new", Kind: store.ArtifactKindRawOutput,
		ContentPath: newPath, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRun(ctx, store.Run{
		ID: "run-keep", IssueNumber: 9, IssueTitle: "keep", Status: "merged", CurrentStep: "release",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveArtifact(ctx, store.Artifact{
		ID: "art-run", RunID: "run-keep", Kind: store.ArtifactKindRawOutput,
		ContentPath: runPath, CreatedAt: oldAt,
	}); err != nil {
		t.Fatal(err)
	}

	removed, err := s.DeleteRetroRawOutputsOlderThan(ctx, time.Now().UTC().Add(-store.RetroRawOutputRetention))
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0].ID != "art-old" {
		t.Fatalf("removed = %+v, want art-old", removed)
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(removed[0].ContentPath)
	if _, err := s.GetArtifact(ctx, "art-old"); err == nil {
		t.Fatal("old retro artifact row still present")
	}
	if _, err := s.GetArtifact(ctx, "art-new"); err != nil {
		t.Fatalf("recent retro artifact was pruned: %v", err)
	}
	if _, err := s.GetArtifact(ctx, "art-run"); err != nil {
		t.Fatalf("run-linked artifact was pruned: %v", err)
	}
	if _, err := os.Stat(newPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(runPath); err != nil {
		t.Fatal(err)
	}
}

func TestTruncateInlinePreview(t *testing.T) {
	t.Parallel()

	if p, trunc := store.TruncateInlinePreview("hello", 10); trunc || p != "hello" {
		t.Fatalf("short string: got (%q, %v), want (%q, false)", p, trunc, "hello")
	}
	if p, trunc := store.TruncateInlinePreview("hello", 5); trunc || p != "hello" {
		t.Fatalf("exact boundary: got (%q, %v), want (%q, false)", p, trunc, "hello")
	}
	if p, trunc := store.TruncateInlinePreview("hello world", 5); !trunc || p != "hello" {
		t.Fatalf("ascii truncation: got (%q, %v), want (%q, true)", p, trunc, "hello")
	}
	// Multi-byte UTF-8 rune ("é" is 2 bytes: 0xc3 0xa9) must not split mid-rune.
	if p, trunc := store.TruncateInlinePreview("abécd", 3); !trunc || p != "ab" {
		t.Fatalf("utf8 boundary truncation: got (%q, %v), want (%q, true)", p, trunc, "ab")
	}
}

func TestStore_CleanRerunAllowsMultipleRunsPerIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	now := time.Now().UTC()
	first := store.Run{
		ID:          "run-orig",
		IssueNumber: 1499,
		IssueTitle:  "Original run",
		IssueURL:    "https://github.com/owner/repo/issues/1499",
		Branch:      "factory/issue-1499",
		Status:      "failed",
		CurrentStep: "build",
		CreatedAt:   now.Add(-time.Minute),
		UpdatedAt:   now.Add(-time.Minute),
	}
	if err := s.CreateRun(ctx, first); err != nil {
		t.Fatalf("CreateRun(first) failed: %v", err)
	}

	// Creating a new queued run for the same issue after the first failed must succeed.
	rerun := store.Run{
		ID:          "run-clean",
		IssueNumber: 1499,
		IssueTitle:  "Original run",
		IssueURL:    "https://github.com/owner/repo/issues/1499",
		Branch:      "factory/issue-1499",
		Status:      "queued",
		CurrentStep: "spec",
		ParentRunID: "run-orig",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.CreateRun(ctx, rerun); err != nil {
		t.Fatalf("CreateRun(rerun) failed: %v", err)
	}

	// Creating a second active run for the same issue must still fail with ErrDuplicateIssue.
	dupActive := store.Run{
		ID:          "run-dup-active",
		IssueNumber: 1499,
		IssueTitle:  "Duplicate active",
		IssueURL:    "https://github.com/owner/repo/issues/1499",
		Branch:      "factory/issue-1499",
		Status:      "queued",
		CurrentStep: "spec",
		CreatedAt:   now.Add(time.Second),
		UpdatedAt:   now.Add(time.Second),
	}
	if err := s.CreateRun(ctx, dupActive); !errors.Is(err, store.ErrDuplicateIssue) {
		t.Fatalf("expected ErrDuplicateIssue for second active run, got %v", err)
	}

	// GetRunByIssue must return the most recent run.
	latest, err := s.GetRunByIssue(ctx, 1499)
	if err != nil {
		t.Fatalf("GetRunByIssue() failed: %v", err)
	}
	if latest.ID != "run-clean" {
		t.Fatalf("GetRunByIssue() = %s, want run-clean", latest.ID)
	}
}
