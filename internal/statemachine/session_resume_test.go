package statemachine

import (
	"context"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/store"
)

func TestLoadRunContext_TracksPlannerSessionID(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	run := store.Run{
		ID:          "run-sess-1",
		IssueNumber: 42,
		IssueTitle:  "Test session",
		Branch:      "factory/issue-42",
		Status:      "waiting_human",
		CurrentStep: "spec",
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	now := time.Now().UTC()
	if err := st.SaveStep(ctx, store.Step{
		ID:          "step-spec-1",
		RunID:       run.ID,
		StepName:    "spec",
		Status:      "waiting_human",
		SummaryJSON: mustJSON(stepSummary{Summary: "need input", Questions: []string{"Q?"}, SessionID: "01a20fa8-cf9d-7f91-8d38-4f017919e861"}),
		StartedAt:   now,
		FinishedAt:  &now,
	}); err != nil {
		t.Fatalf("SaveStep 1: %v", err)
	}

	eng := &Engine{store: st}
	rctx, err := eng.loadRunContext(ctx, run.ID)
	if err != nil {
		t.Fatalf("loadRunContext: %v", err)
	}
	if rctx.plannerSessionID != "01a20fa8-cf9d-7f91-8d38-4f017919e861" {
		t.Fatalf("plannerSessionID = %q, want 01a20fa8-cf9d-7f91-8d38-4f017919e861", rctx.plannerSessionID)
	}

	if err := st.SaveStep(ctx, store.Step{
		ID:          "step-spec-2",
		RunID:       run.ID,
		StepName:    "spec",
		Status:      "completed",
		SummaryJSON: mustJSON(stepSummary{Summary: "done"}),
		StartedAt:   now.Add(time.Second),
		FinishedAt:  &now,
	}); err != nil {
		t.Fatalf("SaveStep 2: %v", err)
	}

	rctx2, err := eng.loadRunContext(ctx, run.ID)
	if err != nil {
		t.Fatalf("loadRunContext 2: %v", err)
	}
	if rctx2.plannerSessionID != "" {
		t.Fatalf("expected plannerSessionID to be cleared after completed spec, got %q", rctx2.plannerSessionID)
	}
}
