package retro_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/retro"
	"github.com/Ali4mini/software-factory/internal/store"
)

func openRetroTestStore(t *testing.T) *store.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state", "factory.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open() failed: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("st.Close() failed: %v", err)
		}
	})
	return st
}

func seedRun(t *testing.T, st *store.Store, id string, issueNum int, status string, ts time.Time) {
	t.Helper()
	if err := st.CreateRun(context.Background(), store.Run{
		ID:          id,
		IssueNumber: issueNum,
		IssueTitle:  fmt.Sprintf("Issue %d", issueNum),
		IssueURL:    fmt.Sprintf("https://github.com/owner/repo/issues/%d", issueNum),
		Branch:      fmt.Sprintf("factory/issue-%d", issueNum),
		Status:      status,
		CurrentStep: "verify",
		CreatedAt:   ts,
		UpdatedAt:   ts,
	}); err != nil {
		t.Fatalf("CreateRun(%s) failed: %v", id, err)
	}
}

func TestAnalyze_FiltersBelowMinOccurrencesAndDeduplicatesActedPatterns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openRetroTestStore(t)
	now := time.Now().UTC()

	// Pattern A: 2 distinct runs (< minOccurrences=3) -> must be ignored.
	for i := 1; i <= 2; i++ {
		runID := fmt.Sprintf("run-a-%d", i)
		seedRun(t, st, runID, i, "failed", now.Add(-time.Hour))
		if err := st.SaveStep(ctx, store.Step{
			ID:          fmt.Sprintf("step-a-%d", i),
			RunID:       runID,
			StepName:    "build",
			Status:      "failed",
			StartedAt:   now.Add(-time.Hour),
			FinishedAt:  ptrTime(now.Add(-time.Hour)),
			SummaryJSON: `{"failure_reason":"coder error: missing mock interface"}`,
		}); err != nil {
			t.Fatalf("SaveStep(a-%d) failed: %v", i, err)
		}
	}

	// Pattern D: 1 noisy run with 4 retry rounds -> counts as 1 distinct run (< 3), must be ignored.
	seedRun(t, st, "run-noisy", 99, "failed", now.Add(-time.Hour))
	for round := 1; round <= 4; round++ {
		if err := st.SaveStep(ctx, store.Step{
			ID:          fmt.Sprintf("step-noisy-%d", round),
			RunID:       "run-noisy",
			StepName:    "build",
			Round:       round,
			Status:      "failed",
			StartedAt:   now.Add(-time.Hour),
			FinishedAt:  ptrTime(now.Add(-time.Hour)),
			SummaryJSON: `{"failure_reason":"coder error: flaky transient timeout"}`,
		}); err != nil {
			t.Fatalf("SaveStep(noisy-%d) failed: %v", round, err)
		}
	}

	// Pattern B: 3 distinct runs -> MUST be clustered.
	for i := 1; i <= 3; i++ {
		runID := fmt.Sprintf("run-b-%d", i)
		seedRun(t, st, runID, 10+i, "failed", now.Add(-30*time.Minute))
		if err := st.SaveStep(ctx, store.Step{
			ID:          fmt.Sprintf("step-b-%d", i),
			RunID:       runID,
			StepName:    "build",
			Status:      "failed",
			StartedAt:   now.Add(-30 * time.Minute),
			FinishedAt:  ptrTime(now.Add(-30 * time.Minute)),
			SummaryJSON: `{"failure_reason":"coder error: docker image pull rate limited"}`,
		}); err != nil {
			t.Fatalf("SaveStep(b-%d) failed: %v", i, err)
		}
	}

	// Pattern C: 3 distinct runs, later recorded in retro_actions -> MUST be skipped on second Analyze (Review Focus #1).
	for i := 1; i <= 3; i++ {
		runID := fmt.Sprintf("run-c-%d", i)
		seedRun(t, st, runID, 20+i, "failed", now.Add(-20*time.Minute))
		if err := st.SaveStep(ctx, store.Step{
			ID:          fmt.Sprintf("step-c-%d", i),
			RunID:       runID,
			StepName:    "spec",
			Status:      "failed",
			StartedAt:   now.Add(-20 * time.Minute),
			FinishedAt:  ptrTime(now.Add(-20 * time.Minute)),
			SummaryJSON: `{"failure_reason":"planner failed: missing acceptance criteria"}`,
		}); err != nil {
			t.Fatalf("SaveStep(c-%d) failed: %v", i, err)
		}
	}

	clusters, err := retro.Analyze(ctx, st, 7*24*time.Hour, 3)
	if err != nil {
		t.Fatalf("Analyze() failed: %v", err)
	}
	if len(clusters) != 2 {
		t.Fatalf("expected 2 clusters (Pattern B and Pattern C), got %d: %+v", len(clusters), clusters)
	}

	var patternCHash string
	for _, cl := range clusters {
		if cl.Occurrences != 3 || len(cl.RunIDs) != 3 {
			t.Fatalf("expected 3 occurrences/runIDs, got %+v", cl)
		}
		if len(cl.RunIDs) > 0 && cl.RunIDs[0] == "run-c-1" {
			patternCHash = cl.PatternHash
		}
	}
	if patternCHash == "" {
		t.Fatalf("failed to find Pattern C cluster in %+v", clusters)
	}

	// Record retro action for Pattern C; re-running Analyze must skip Pattern C.
	if err := st.RecordRetroAction(ctx, store.RetroAction{
		PatternHash: patternCHash,
		Occurrences: 3,
		ActionType:  store.RetroActionProjectPR,
		TargetURL:   "https://github.com/owner/repo/pull/77",
	}); err != nil {
		t.Fatalf("RecordRetroAction() failed: %v", err)
	}

	after, err := retro.Analyze(ctx, st, 7*24*time.Hour, 3)
	if err != nil {
		t.Fatalf("Analyze() after RecordRetroAction failed: %v", err)
	}
	if len(after) != 1 {
		t.Fatalf("expected 1 remaining cluster after deduplicating Pattern C, got %d: %+v", len(after), after)
	}
	if after[0].PatternHash == patternCHash {
		t.Fatalf("expected acted Pattern C (%s) to be skipped", patternCHash)
	}
	if after[0].RunIDs[0] != "run-b-1" {
		t.Fatalf("expected remaining cluster to be Pattern B, got %+v", after[0])
	}
}

func TestAnalyze_SurfacesRepeatedProseRuleAndVerifyFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openRetroTestStore(t)
	now := time.Now().UTC()
	artDir := t.TempDir()

	// 3 runs failing the same verify check with noisy timestamps, line/col numbers, hex addrs, run IDs, and /tmp paths.
	verifyNoisyOutputs := []string{
		"verify(lint) failed:\ncheck=lint exit=1\n2026-11-20T09:15:22Z run-v-1 /tmp/ws-111/internal/handler.go:42:10: ptr 0x7fff1234 unused var err",
		"verify(lint) failed:\ncheck=lint exit=1\n2026-11-21T14:02:09Z run-v-2 /tmp/ws-222/internal/handler.go:108:3: ptr 0xdeadbeef unused var err",
		"verify(lint) failed:\ncheck=lint exit=1\n2026-11-22T03:45:01Z run-v-3 /tmp/ws-333/internal/handler.go:19:7: ptr 0xcafebabe unused var err",
	}
	for i, out := range verifyNoisyOutputs {
		runID := fmt.Sprintf("run-v-%d", i+1)
		stepID := fmt.Sprintf("step-v-%d", i+1)
		seedRun(t, st, runID, 100+i, "failed", now.Add(-time.Hour))
		sumJSON, _ := json.Marshal(map[string]any{
			"failure_reason": out,
			"verify_summary": "- lint (`golangci-lint run`): FAIL (exit 1)",
		})
		if err := st.SaveStep(ctx, store.Step{
			ID:          stepID,
			RunID:       runID,
			StepName:    "verify",
			Status:      "failed",
			StartedAt:   now.Add(-time.Hour),
			FinishedAt:  ptrTime(now.Add(-time.Hour)),
			SummaryJSON: string(sumJSON),
		}); err != nil {
			t.Fatalf("SaveStep(v-%d) failed: %v", i+1, err)
		}
		if _, err := st.AppendEvent(ctx, store.Event{
			RunID:       runID,
			StepID:      stepID,
			EventType:   "step_finished",
			ActorType:   "system",
			ActorID:     "verify",
			PayloadJSON: `{"step":"verify","status":"failed","failed_check":"lint","tier":0,"round":1}`,
			CreatedAt:   now.Add(-time.Hour),
		}); err != nil {
			t.Fatalf("AppendEvent(v-%d) failed: %v", i+1, err)
		}
	}

	// 3 runs violating the same prose rule across review_report artifact + review_rejected + review_completed payloads (Review Focus #5).
	// Run 1: review_report artifact + failed review step
	seedRun(t, st, "run-r-1", 201, "failed", now.Add(-45*time.Minute))
	repPath := filepath.Join(artDir, "review-1.json")
	repPayload := `{"status":"failed","summary":"rule violation","blocking_findings":["api/users.go:14: always use slog instead of fmt.Println"],"findings":[{"severity":"blocking","file":"api/users.go","line":14,"rule":"no-fmt-println","message":"always use slog instead of fmt.Println"}]}`
	if err := os.WriteFile(repPath, []byte(repPayload), 0o644); err != nil {
		t.Fatalf("WriteFile(review-1.json) failed: %v", err)
	}
	if err := st.SaveStep(ctx, store.Step{
		ID:          "step-r-1",
		RunID:       "run-r-1",
		StepName:    "review",
		Status:      "failed",
		StartedAt:   now.Add(-45 * time.Minute),
		FinishedAt:  ptrTime(now.Add(-45 * time.Minute)),
		SummaryJSON: `{"failure_reason":"review blocking findings:\n- api/users.go:14: always use slog instead of fmt.Println","blocking_findings":["api/users.go:14: always use slog instead of fmt.Println"]}`,
	}); err != nil {
		t.Fatalf("SaveStep(r-1) failed: %v", err)
	}
	if err := st.SaveArtifact(ctx, store.Artifact{
		ID:           "art-r-1",
		RunID:        "run-r-1",
		StepID:       "step-r-1",
		Kind:         "review_report",
		ContentPath:  repPath,
		SHA256:       "deadbeef",
		MetadataJSON: `{"status":"failed","blocking_findings":1}`,
		CreatedAt:    now.Add(-45 * time.Minute),
	}); err != nil {
		t.Fatalf("SaveArtifact(r-1) failed: %v", err)
	}

	// Run 2: review_rejected event
	seedRun(t, st, "run-r-2", 202, "failed", now.Add(-40*time.Minute))
	if _, err := st.AppendEvent(ctx, store.Event{
		RunID:       "run-r-2",
		EventType:   "review_rejected",
		ActorType:   "agent",
		ActorID:     "reviewer",
		PayloadJSON: `{"findings":[{"severity":"blocking","file":"queue/worker.go","line":88,"rule":"no-fmt-println","message":"do not call fmt.Println in worker"}]}`,
		CreatedAt:   now.Add(-40 * time.Minute),
	}); err != nil {
		t.Fatalf("AppendEvent(r-2) failed: %v", err)
	}

	// Run 3: review_completed event with warning/finding on the same prose rule
	seedRun(t, st, "run-r-3", 203, "merged", now.Add(-35*time.Minute))
	if _, err := st.AppendEvent(ctx, store.Event{
		RunID:       "run-r-3",
		EventType:   "review_completed",
		ActorType:   "agent",
		ActorID:     "reviewer",
		PayloadJSON: `{"status":"done","findings":[{"severity":"warning","file":"cmd/main.go","line":210,"rule":"no-fmt-println","message":"prefer slog over fmt.Println"}]}`,
		CreatedAt:   now.Add(-35 * time.Minute),
	}); err != nil {
		t.Fatalf("AppendEvent(r-3) failed: %v", err)
	}

	clusters, err := retro.Analyze(ctx, st, 7*24*time.Hour, 3)
	if err != nil {
		t.Fatalf("Analyze() failed: %v", err)
	}
	if len(clusters) != 2 {
		t.Fatalf("expected 2 clusters (verify_failure + review_rule_violation), got %d: %+v", len(clusters), clusters)
	}

	var verifyCluster, ruleCluster *retro.Cluster
	for i := range clusters {
		switch clusters[i].Category {
		case retro.CategoryVerifyFailure:
			verifyCluster = &clusters[i]
		case retro.CategoryReviewRuleViolation:
			ruleCluster = &clusters[i]
		}
	}

	if verifyCluster == nil {
		t.Fatalf("expected a verify_failure cluster, got %+v", clusters)
	}
	if verifyCluster.Occurrences != 3 || !verifyCluster.PreferDeterministicCheck || len(verifyCluster.PatternHash) != 64 {
		t.Fatalf("unexpected verifyCluster: %+v", verifyCluster)
	}

	if ruleCluster == nil {
		t.Fatalf("expected a review_rule_violation cluster, got %+v", clusters)
	}
	if ruleCluster.Occurrences != 3 || !ruleCluster.PreferDeterministicCheck || len(ruleCluster.PatternHash) != 64 {
		t.Fatalf("unexpected ruleCluster: %+v", ruleCluster)
	}

	// Running Analyze again must produce identical PatternHashes.
	clusters2, err := retro.Analyze(ctx, st, 7*24*time.Hour, 3)
	if err != nil {
		t.Fatalf("second Analyze() failed: %v", err)
	}
	if len(clusters2) != len(clusters) {
		t.Fatalf("expected identical cluster count on repeat Analyze, got %d vs %d", len(clusters2), len(clusters))
	}
	for i := range clusters {
		if clusters[i].PatternHash != clusters2[i].PatternHash || clusters[i].Signature != clusters2[i].Signature {
			t.Fatalf("non-deterministic cluster[%d]: %+v vs %+v", i, clusters[i], clusters2[i])
		}
	}
}

func TestAnalyze_HumanRejectionsAndSorting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openRetroTestStore(t)
	now := time.Now().UTC()

	// 4 runs with human_rejection / pr_reverted
	for i := 1; i <= 4; i++ {
		runID := fmt.Sprintf("run-h-%d", i)
		seedRun(t, st, runID, 300+i, "held_for_human", now.Add(-time.Hour))
		if _, err := st.AppendEvent(ctx, store.Event{
			RunID:       runID,
			EventType:   "pr_reverted",
			ActorType:   "human",
			ActorID:     "alireza",
			PayloadJSON: fmt.Sprintf(`{"reason":"PR #%d broke migration backward compatibility on line %d"}`, i, 10*i),
			CreatedAt:   now.Add(-time.Hour),
		}); err != nil {
			t.Fatalf("AppendEvent(h-%d) failed: %v", i, err)
		}
	}

	// 3 runs with step_failure
	for i := 1; i <= 3; i++ {
		runID := fmt.Sprintf("run-s-%d", i)
		seedRun(t, st, runID, 400+i, "failed", now.Add(-time.Hour))
		if _, err := st.AppendEvent(ctx, store.Event{
			RunID:       runID,
			EventType:   "run_failed",
			ActorType:   "system",
			ActorID:     "engine",
			PayloadJSON: `{"reason":"prepare workspace failed: git clone 503"}`,
			CreatedAt:   now.Add(-time.Hour),
		}); err != nil {
			t.Fatalf("AppendEvent(s-%d) failed: %v", i, err)
		}
	}

	clusters, err := retro.Analyze(ctx, st, 7*24*time.Hour, 3)
	if err != nil {
		t.Fatalf("Analyze() failed: %v", err)
	}
	if len(clusters) != 2 {
		t.Fatalf("expected 2 clusters, got %d: %+v", len(clusters), clusters)
	}
	if clusters[0].Category != retro.CategoryHumanRejection || clusters[0].Occurrences != 4 || clusters[0].PreferDeterministicCheck {
		t.Fatalf("expected human_rejection with 4 occurrences first, got %+v", clusters[0])
	}
	if clusters[1].Category != retro.CategoryStepFailure || clusters[1].Occurrences != 3 || clusters[1].PreferDeterministicCheck {
		t.Fatalf("expected step_failure with 3 occurrences second, got %+v", clusters[1])
	}
}

func ptrTime(t time.Time) *time.Time {
	return &t
}

func TestAnalyzeToolAndLLMErrorSignals(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	for i, runID := range []string{"run-tl-1", "run-tl-2"} {
		if err := st.CreateRun(ctx, store.Run{
			ID:          runID,
			IssueNumber: 900 + i,
			IssueTitle:  "Tool and LLM error test",
			IssueURL:    "https://github.com/acme/repo/issues/900",
			Branch:      "factory/900",
			Status:      "failed",
			CurrentStep: "build",
			CreatedAt:   now,
			UpdatedAt:   now,
		}); err != nil {
			t.Fatalf("CreateRun(%s): %v", runID, err)
		}

		// Successful tool call should NOT cluster.
		if _, err := st.AppendEvent(ctx, store.Event{
			RunID:       runID,
			EventType:   "tool_called",
			ActorType:   "plugin",
			ActorID:     "linear",
			PayloadJSON: `{"plugin":"linear","tool":"get_issue","status":"ok","duration_ms":10}`,
			CreatedAt:   now,
		}); err != nil {
			t.Fatalf("AppendEvent ok tool_called: %v", err)
		}

		// Recurring tool error SHOULD cluster into tool_error.
		if _, err := st.AppendEvent(ctx, store.Event{
			RunID:       runID,
			EventType:   "tool_called",
			ActorType:   "plugin",
			ActorID:     "github",
			PayloadJSON: `{"plugin":"github","tool":"create_pr","status":"error","error":"422 Unprocessable Entity on run ` + runID + `"}`,
			CreatedAt:   now,
		}); err != nil {
			t.Fatalf("AppendEvent error tool_called: %v", err)
		}

		// Recurring LLM rate limit SHOULD cluster into llm_error.
		if _, err := st.AppendEvent(ctx, store.Event{
			RunID:       runID,
			EventType:   "llm_rate_limited",
			ActorType:   "system",
			ActorID:     "llmproxy",
			PayloadJSON: `{"provider":"anthropic","model":"claude-sonnet-4-6","status_code":429,"error":"rate limit exceeded"}`,
			CreatedAt:   now,
		}); err != nil {
			t.Fatalf("AppendEvent llm_rate_limited: %v", err)
		}
	}

	clusters, err := retro.Analyze(ctx, st, 7*24*time.Hour, 2)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if len(clusters) != 2 {
		t.Fatalf("len(clusters) = %d, want 2: %+v", len(clusters), clusters)
	}
	cats := map[string]bool{}
	for _, c := range clusters {
		cats[c.Category] = true
		if c.Occurrences != 2 {
			t.Errorf("cluster %s occurrences = %d, want 2", c.Category, c.Occurrences)
		}
	}
	if !cats[retro.CategoryToolError] || !cats[retro.CategoryLLMError] {
		t.Fatalf("expected both tool_error and llm_error clusters, got %+v", clusters)
	}
}
