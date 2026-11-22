package store_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state", "factory.db")
	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open() failed: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("s.Close() failed: %v", err)
		}
	})
	return s
}

func TestStore_RecordHasAndListRetroActions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	// Validation checks.
	if err := s.RecordRetroAction(ctx, store.RetroAction{
		ActionType: store.RetroActionProjectPR,
	}); err == nil {
		t.Fatal("expected error for empty pattern_hash, got nil")
	}
	if err := s.RecordRetroAction(ctx, store.RetroAction{
		PatternHash: "hash-invalid-type",
		Occurrences: 3,
		ActionType:  "core_pr", // forbidden by D17
	}); err == nil {
		t.Fatal("expected error for invalid action_type core_pr, got nil")
	}

	has, err := s.HasRetroAction(ctx, "hash-a")
	if err != nil {
		t.Fatalf("HasRetroAction() failed: %v", err)
	}
	if has {
		t.Fatal("expected HasRetroAction(hash-a)=false before recording")
	}

	t1 := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(500 * time.Millisecond) // fractional second in same second as t1
	t3 := t1.Add(2 * time.Hour)

	if err := s.RecordRetroAction(ctx, store.RetroAction{
		PatternHash: "hash-a",
		Occurrences: 3,
		ActionType:  store.RetroActionProjectPR,
		TargetURL:   "https://github.com/owner/app/pull/10",
		CreatedAt:   t1,
	}); err != nil {
		t.Fatalf("RecordRetroAction(1) failed: %v", err)
	}
	if err := s.RecordRetroAction(ctx, store.RetroAction{
		PatternHash: "hash-b",
		Occurrences: 4,
		ActionType:  store.RetroActionProjectIssue,
		TargetURL:   "https://github.com/owner/app/issues/11",
		CreatedAt:   t2,
	}); err != nil {
		t.Fatalf("RecordRetroAction(2) failed: %v", err)
	}
	if err := s.RecordRetroAction(ctx, store.RetroAction{
		PatternHash: "hash-c",
		Occurrences: 5,
		ActionType:  store.RetroActionCoreIssue,
		TargetURL:   "https://github.com/Ali4mini/software-factory/issues/99",
		CreatedAt:   t3,
	}); err != nil {
		t.Fatalf("RecordRetroAction(3) failed: %v", err)
	}

	has, err = s.HasRetroAction(ctx, "hash-a")
	if err != nil {
		t.Fatalf("HasRetroAction(hash-a) failed: %v", err)
	}
	if !has {
		t.Fatal("expected HasRetroAction(hash-a)=true after recording")
	}

	// ListRetroActions returns newest first, including subsecond ordering.
	all, err := s.ListRetroActions(ctx, 0)
	if err != nil {
		t.Fatalf("ListRetroActions(0) failed: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 retro actions, got %d", len(all))
	}
	if all[0].PatternHash != "hash-c" || all[1].PatternHash != "hash-b" || all[2].PatternHash != "hash-a" {
		t.Fatalf("unexpected ordering: %+v", all)
	}
	for _, a := range all {
		if a.ID == "" {
			t.Fatalf("expected auto-generated ID, got empty in %+v", a)
		}
	}

	limited, err := s.ListRetroActions(ctx, 2)
	if err != nil {
		t.Fatalf("ListRetroActions(2) failed: %v", err)
	}
	if len(limited) != 2 || limited[0].PatternHash != "hash-c" || limited[1].PatternHash != "hash-b" {
		t.Fatalf("unexpected limited results: %+v", limited)
	}
}

func TestStore_CountRetroPRsSinceOnlyCountsProjectPRs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	since := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)

	records := []store.RetroAction{
		// Old project_pr before window: must NOT count.
		{
			ID:          "ra-old-pr",
			PatternHash: "h1",
			Occurrences: 3,
			ActionType:  store.RetroActionProjectPR,
			TargetURL:   "https://github.com/owner/app/pull/1",
			CreatedAt:   since.Add(-time.Second),
		},
		// Issues within window: must NOT consume PR cap.
		{
			ID:          "ra-proj-issue",
			PatternHash: "h2",
			Occurrences: 3,
			ActionType:  store.RetroActionProjectIssue,
			TargetURL:   "https://github.com/owner/app/issues/2",
			CreatedAt:   since.Add(time.Hour),
		},
		{
			ID:          "ra-core-issue",
			PatternHash: "h3",
			Occurrences: 4,
			ActionType:  store.RetroActionCoreIssue,
			TargetURL:   "https://github.com/Ali4mini/software-factory/issues/3",
			CreatedAt:   since.Add(2 * time.Hour),
		},
		// project_pr exactly at boundary: MUST count.
		{
			ID:          "ra-pr-at-since",
			PatternHash: "h4",
			Occurrences: 3,
			ActionType:  store.RetroActionProjectPR,
			TargetURL:   "https://github.com/owner/app/pull/4",
			CreatedAt:   since,
		},
		// project_pr within same second with subsecond offset: MUST count (catches RFC3339Nano '.' vs 'Z' bug).
		{
			ID:          "ra-pr-subsec",
			PatternHash: "h5",
			Occurrences: 5,
			ActionType:  store.RetroActionProjectPR,
			TargetURL:   "https://github.com/owner/app/pull/5",
			CreatedAt:   since.Add(250 * time.Millisecond),
		},
	}

	for _, rec := range records {
		if err := s.RecordRetroAction(ctx, rec); err != nil {
			t.Fatalf("RecordRetroAction(%s) failed: %v", rec.ID, err)
		}
	}

	count, err := s.CountRetroPRsSince(ctx, since)
	if err != nil {
		t.Fatalf("CountRetroPRsSince() failed: %v", err)
	}
	if count != 2 {
		t.Fatalf("expected CountRetroPRsSince=2 (only project_pr at/after since), got %d", count)
	}
}

func TestStore_QueryRetroSignals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	now := time.Now().UTC()
	oldTime := now.Add(-10 * 24 * time.Hour)
	recentTime := now.Add(-2 * time.Hour)

	if err := s.CreateRun(ctx, store.Run{
		ID:          "run-old",
		IssueNumber: 1,
		IssueTitle:  "Old run",
		IssueURL:    "https://github.com/o/r/issues/1",
		Branch:      "factory/issue-1",
		Status:      "failed",
		CurrentStep: "verify",
		CreatedAt:   oldTime,
		UpdatedAt:   oldTime,
	}); err != nil {
		t.Fatalf("CreateRun(old) failed: %v", err)
	}
	if err := s.SaveStep(ctx, store.Step{
		ID:          "step-old",
		RunID:       "run-old",
		StepName:    "verify",
		Status:      "failed",
		StartedAt:   oldTime,
		FinishedAt:  &oldTime,
		SummaryJSON: `{"failure_reason":"old failure"}`,
	}); err != nil {
		t.Fatalf("SaveStep(old) failed: %v", err)
	}

	if err := s.CreateRun(ctx, store.Run{
		ID:          "run-new",
		IssueNumber: 2,
		IssueTitle:  "Recent run",
		IssueURL:    "https://github.com/o/r/issues/2",
		Branch:      "factory/issue-2",
		Status:      "failed",
		CurrentStep: "verify",
		CreatedAt:   recentTime,
		UpdatedAt:   recentTime,
	}); err != nil {
		t.Fatalf("CreateRun(new) failed: %v", err)
	}
	if err := s.SaveStep(ctx, store.Step{
		ID:          "step-new-verify",
		RunID:       "run-new",
		StepName:    "verify",
		Round:       1,
		Status:      "failed",
		StartedAt:   recentTime,
		FinishedAt:  &recentTime,
		SummaryJSON: `{"failure_reason":"verify(lint) failed"}`,
	}); err != nil {
		t.Fatalf("SaveStep(new) failed: %v", err)
	}
	if err := s.SaveArtifact(ctx, store.Artifact{
		ID:           "art-verify-1",
		RunID:        "run-new",
		StepID:       "step-new-verify",
		Kind:         "verify_log",
		ContentPath:  "/tmp/verify.json",
		SHA256:       "abc123",
		MetadataJSON: `{"failed_check":"lint","passed":false}`,
		CreatedAt:    recentTime,
	}); err != nil {
		t.Fatalf("SaveArtifact() failed: %v", err)
	}
	if _, err := s.AppendEvent(ctx, store.Event{
		RunID:       "run-new",
		StepID:      "step-new-verify",
		EventType:   "review_rejected",
		ActorType:   "agent",
		ActorID:     "reviewer",
		PayloadJSON: `{"rule":"no-fmt-println","message":"use slog instead"}`,
		CreatedAt:   recentTime,
	}); err != nil {
		t.Fatalf("AppendEvent() failed: %v", err)
	}

	signals, err := s.QueryRetroSignals(ctx, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("QueryRetroSignals() failed: %v", err)
	}
	if len(signals) != 2 {
		t.Fatalf("expected 2 recent signals (1 step + 1 event), got %d: %+v", len(signals), signals)
	}

	var sawStep, sawEvent bool
	for _, sig := range signals {
		if sig.RunID == "run-old" {
			t.Fatalf("unexpected old signal returned: %+v", sig)
		}
		if sig.Source == "step" && sig.StepID == "step-new-verify" {
			sawStep = true
			if sig.ArtifactKind != "verify_log" || sig.ArtifactPath != "/tmp/verify.json" {
				t.Fatalf("expected linked artifact metadata on step signal, got %+v", sig)
			}
		}
		if sig.Source == "event" && sig.EventType == "review_rejected" {
			sawEvent = true
		}
	}
	if !sawStep || !sawEvent {
		t.Fatalf("expected both step and event signals (sawStep=%v sawEvent=%v)", sawStep, sawEvent)
	}
}
