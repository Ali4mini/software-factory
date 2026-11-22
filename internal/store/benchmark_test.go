package store_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/store"
)

func TestStore_SaveAndListBenchmarkRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	// Seed source runs required by benchmark_runs.source_run_id foreign key.
	baseTime := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	for i, id := range []string{"run-bench-1", "run-bench-2"} {
		if err := s.CreateRun(ctx, store.Run{
			ID:          id,
			IssueNumber: 100 + i,
			IssueTitle:  "Benchmark source run " + id,
			IssueURL:    "https://github.com/acme/demo/issues/100",
			Branch:      "factory/issue-100",
			Status:      "merged",
			CurrentStep: "release",
			CreatedAt:   baseTime,
			UpdatedAt:   baseTime,
		}); err != nil {
			t.Fatalf("CreateRun(%s) failed: %v", id, err)
		}
	}

	// Validation checks.
	if err := s.SaveBenchmarkRun(ctx, store.BenchmarkRun{
		Role:             "invalid-role",
		CandidateHarness: "opencode",
		CandidateModel:   "deepseek-reasoner",
		SourceRunID:      "run-bench-1",
		Score:            0.9,
	}); err == nil {
		t.Fatal("expected error for invalid benchmark role, got nil")
	}
	if err := s.SaveBenchmarkRun(ctx, store.BenchmarkRun{
		Role:             "coder",
		CandidateHarness: "",
		CandidateModel:   "deepseek-reasoner",
		SourceRunID:      "run-bench-1",
		Score:            0.9,
	}); err == nil {
		t.Fatal("expected error for empty candidate_harness, got nil")
	}
	if err := s.SaveBenchmarkRun(ctx, store.BenchmarkRun{
		Role:             "coder",
		CandidateHarness: "opencode",
		CandidateModel:   "",
		SourceRunID:      "run-bench-1",
		Score:            0.9,
	}); err == nil {
		t.Fatal("expected error for empty candidate_model, got nil")
	}
	if err := s.SaveBenchmarkRun(ctx, store.BenchmarkRun{
		Role:             "coder",
		CandidateHarness: "opencode",
		CandidateModel:   "deepseek-reasoner",
		SourceRunID:      "",
		Score:            0.9,
	}); err == nil {
		t.Fatal("expected error for empty source_run_id, got nil")
	}

	t1 := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(250 * time.Millisecond) // subsecond RFC3339Nano check ('.' vs 'Z')
	t3 := t1.Add(1 * time.Hour)

	inputs := []store.BenchmarkRun{
		{
			Role:             "coder",
			CandidateHarness: "opencode",
			CandidateModel:   "deepseek-reasoner",
			SourceRunID:      "run-bench-1",
			Score:            0.82,
			MetricsJSON:      `{"verify_passed":true,"rounds":2}`,
			CreatedAt:        t1,
		},
		{
			Role:             "coder",
			CandidateHarness: "claude-code",
			CandidateModel:   "claude-opus-4-6",
			SourceRunID:      "run-bench-2",
			Score:            0.94,
			MetricsJSON:      `{"verify_passed":true,"rounds":1}`,
			CreatedAt:        t2,
		},
		{
			Role:             "reviewer",
			CandidateHarness: "codex",
			CandidateModel:   "gpt-5-codex",
			SourceRunID:      "run-bench-1",
			Score:            0.91,
			MetricsJSON:      `{"f1":0.91}`,
			CreatedAt:        t3,
		},
	}

	for _, br := range inputs {
		if err := s.SaveBenchmarkRun(ctx, br); err != nil {
			t.Fatalf("SaveBenchmarkRun(%s/%s) failed: %v", br.Role, br.CandidateModel, err)
		}
	}

	// List all roles ordered newest first.
	all, err := s.ListBenchmarkRuns(ctx, "")
	if err != nil {
		t.Fatalf("ListBenchmarkRuns('') failed: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 benchmark runs, got %d", len(all))
	}
	if all[0].Role != "reviewer" || all[1].CandidateModel != "claude-opus-4-6" || all[2].CandidateModel != "deepseek-reasoner" {
		t.Fatalf("unexpected newest-first ordering (RFC3339Nano check): %+v", all)
	}
	for _, r := range all {
		if strings.TrimSpace(r.ID) == "" {
			t.Fatalf("expected generated ID on benchmark run, got empty: %+v", r)
		}
		if r.CreatedAt.IsZero() {
			t.Fatalf("expected non-zero CreatedAt: %+v", r)
		}
	}

	// Filter by role.
	coders, err := s.ListBenchmarkRuns(ctx, "coder")
	if err != nil {
		t.Fatalf("ListBenchmarkRuns('coder') failed: %v", err)
	}
	if len(coders) != 2 {
		t.Fatalf("expected 2 coder benchmark runs, got %d", len(coders))
	}
	if coders[0].CandidateModel != "claude-opus-4-6" || coders[1].CandidateModel != "deepseek-reasoner" {
		t.Fatalf("unexpected coder ordering: %+v", coders)
	}

	planners, err := s.ListBenchmarkRuns(ctx, "planner")
	if err != nil {
		t.Fatalf("ListBenchmarkRuns('planner') failed: %v", err)
	}
	if len(planners) != 0 {
		t.Fatalf("expected 0 planner benchmark runs, got %d", len(planners))
	}
}
