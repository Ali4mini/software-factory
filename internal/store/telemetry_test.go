package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestStoreToolCallsAndLLMRequests(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open(:memory:) error = %v", err)
	}
	defer st.Close()

	run := Run{
		ID:          "run-tel-1",
		IssueNumber: 77,
		IssueTitle:  "Telemetry test",
		IssueURL:    "https://github.com/acme/repo/issues/77",
		Branch:      "factory/77",
		Status:      "running",
		CurrentStep: "build",
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun error = %v", err)
	}

	step := Step{
		ID:                  "step-tel-1",
		RunID:               run.ID,
		StepName:            "build",
		TierIndex:           0,
		Round:               1,
		Status:              "completed",
		Harness:             "claude-code",
		Model:               "claude-sonnet-4-6",
		TokensIn:            1000,
		TokensOut:           250,
		CacheReadTokens:     800,
		CacheCreationTokens: 200,
		CacheHits:           2,
		EstimatedCostUSD:    0.015,
		StartedAt:           time.Now().UTC(),
	}
	if err := st.SaveStep(ctx, step); err != nil {
		t.Fatalf("SaveStep error = %v", err)
	}

	gotRun, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetRun error = %v", err)
	}
	if gotRun.CacheReadTokens != 800 || gotRun.CacheCreationTokens != 200 || gotRun.CacheHits != 2 {
		t.Fatalf("run cache totals = (%d, %d, %d), want (800, 200, 2)",
			gotRun.CacheReadTokens, gotRun.CacheCreationTokens, gotRun.CacheHits)
	}

	// Tool calls (including oversized arguments/preview truncation).
	bigArgs := `{"data":"` + strings.Repeat("a", MaxToolCallArgumentsBytes+500) + `"}`
	if _, err := st.RecordToolCall(ctx, ToolCall{
		RunID:         run.ID,
		StepID:        step.ID,
		Plugin:        "linear",
		Tool:          "get_issue",
		Status:        "ok",
		ArgumentsJSON: bigArgs,
		ResultPreview: "issue found",
		DurationMS:    42,
	}); err != nil {
		t.Fatalf("RecordToolCall ok error = %v", err)
	}
	if _, err := st.RecordToolCall(ctx, ToolCall{
		RunID:         run.ID,
		StepID:        step.ID,
		Plugin:        "github",
		Tool:          "create_pr",
		Status:        "error",
		Error:         "422 validation failed",
		ArgumentsJSON: `{"title":"x"}`,
		ResultPreview: "422 validation failed",
		DurationMS:    120,
	}); err != nil {
		t.Fatalf("RecordToolCall err error = %v", err)
	}

	calls, err := st.ListToolCalls(ctx, run.ID, 0)
	if err != nil {
		t.Fatalf("ListToolCalls error = %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("len(calls) = %d, want 2", len(calls))
	}
	if len(calls[0].ArgumentsJSON) > MaxToolCallArgumentsBytes {
		t.Fatalf("ArgumentsJSON len = %d, want <= %d", len(calls[0].ArgumentsJSON), MaxToolCallArgumentsBytes)
	}
	if calls[1].Status != "error" || calls[1].Error != "422 validation failed" {
		t.Fatalf("calls[1] = %+v, want error status", calls[1])
	}

	// LLM requests (cache hit + error).
	if _, err := st.RecordLLMRequest(ctx, LLMRequest{
		RunID:               run.ID,
		StepID:              step.ID,
		Provider:            "anthropic",
		Model:               "claude-sonnet-4-6",
		Path:                "v1/messages",
		StatusCode:          200,
		TokensIn:            500,
		TokensOut:           120,
		CacheReadTokens:     400,
		CacheCreationTokens: 100,
		CacheHit:            true,
		EstimatedCostUSD:    0.005,
		DurationMS:          850,
	}); err != nil {
		t.Fatalf("RecordLLMRequest hit error = %v", err)
	}
	if _, err := st.RecordLLMRequest(ctx, LLMRequest{
		RunID:      run.ID,
		StepID:     step.ID,
		Provider:   "anthropic",
		Path:       "v1/messages",
		StatusCode: 429,
		Error:      "rate limit exceeded",
		DurationMS: 50,
	}); err != nil {
		t.Fatalf("RecordLLMRequest err error = %v", err)
	}

	reqs, err := st.ListLLMRequests(ctx, run.ID, 0)
	if err != nil {
		t.Fatalf("ListLLMRequests error = %v", err)
	}
	if len(reqs) != 2 {
		t.Fatalf("len(reqs) = %d, want 2", len(reqs))
	}
	if !reqs[0].CacheHit || reqs[0].CacheReadTokens != 400 || reqs[0].CacheCreationTokens != 100 {
		t.Fatalf("reqs[0] = %+v, want cache hit with 400/100 tokens", reqs[0])
	}
	if reqs[1].StatusCode != 429 || reqs[1].Error != "rate limit exceeded" || reqs[1].CacheHit {
		t.Fatalf("reqs[1] = %+v, want 429 error without cache hit", reqs[1])
	}
}
