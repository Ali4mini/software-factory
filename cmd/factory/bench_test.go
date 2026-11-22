package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/store"
)

func TestCLI_BenchListAndFlagParsing(t *testing.T) {
	stateDir := t.TempDir()
	dbPath := filepath.Join(stateDir, "factory.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open() failed: %v", err)
	}
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	if err := st.CreateRun(ctx, store.Run{
		ID:          "run-cli-bench-1",
		IssueNumber: 77,
		IssueTitle:  "CLI bench seed run",
		IssueURL:    "https://github.com/acme/demo/issues/77",
		Branch:      "factory/issue-77",
		Status:      "merged",
		CurrentStep: "release",
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatalf("CreateRun() failed: %v", err)
	}
	if err := st.SaveBenchmarkRun(ctx, store.BenchmarkRun{
		ID:               "bench-cli-1",
		Role:             "coder",
		CandidateHarness: "opencode",
		CandidateModel:   "deepseek-reasoner",
		SourceRunID:      "run-cli-bench-1",
		Score:            0.891,
		MetricsJSON:      `{"verify_passed":true}`,
		CreatedAt:        now,
	}); err != nil {
		t.Fatalf("SaveBenchmarkRun(coder) failed: %v", err)
	}
	if err := st.SaveBenchmarkRun(ctx, store.BenchmarkRun{
		ID:               "bench-cli-2",
		Role:             "reviewer",
		CandidateHarness: "claude-code",
		CandidateModel:   "claude-opus-4-6",
		SourceRunID:      "run-cli-bench-1",
		Score:            0.95,
		MetricsJSON:      `{"f1":0.95}`,
		CreatedAt:        now.Add(time.Minute),
	}); err != nil {
		t.Fatalf("SaveBenchmarkRun(reviewer) failed: %v", err)
	}
	_ = st.Close()

	// 1. factory bench --list (table output, all roles)
	{
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{"bench", "--list", "--state-dir", stateDir}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("bench --list exited %d, stderr=%s", code, stderr.String())
		}
		out := stdout.String()
		if !strings.Contains(out, "opencode:deepseek-reasoner") || !strings.Contains(out, "claude-code:claude-opus-4-6") {
			t.Fatalf("unexpected bench --list output:\n%s", out)
		}
	}

	// 2. factory bench --list --role coder --json
	{
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{"bench", "--list", "--role", "coder", "--json", "--state-dir", stateDir}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("bench --list --role coder --json exited %d, stderr=%s", code, stderr.String())
		}
		var rows []store.BenchmarkRun
		if err := json.Unmarshal(stdout.Bytes(), &rows); err != nil {
			t.Fatalf("decode bench --list --json: %v", err)
		}
		if len(rows) != 1 || rows[0].ID != "bench-cli-1" {
			t.Fatalf("expected only coder row bench-cli-1, got %+v", rows)
		}
	}

	// 3. Invalid flags / missing required flags for non-list mode.
	cases := [][]string{
		{"bench"},
		{"bench", "--role", "unknown", "--candidates", "opencode:deepseek-reasoner", "--state-dir", stateDir},
		{"bench", "--role", "coder", "--state-dir", stateDir},
		{"bench", "--role", "coder", "--candidates", "bad-no-colon", "--state-dir", stateDir},
		{"bench", "--role", "coder", "--candidates", "opencode:deepseek-reasoner", "--last", "0", "--state-dir", stateDir},
		{"bench", "--list", "--role", "bogus", "--state-dir", stateDir},
	}
	for _, args := range cases {
		var stdout, stderr bytes.Buffer
		if code := runCLI(args, &stdout, &stderr); code == 0 {
			t.Fatalf("expected non-zero exit for args %v, got 0 (stdout=%s)", args, stdout.String())
		}
	}
}
