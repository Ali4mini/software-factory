package statemachine

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/store"
)

func TestEngine_AntigravityQuotaExhaustionTransitionsToWaitingAndResumes(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	st, err := store.Open(filepath.Join(tmpDir, "factory.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	run := store.Run{
		ID:          "run-agy-quota-1",
		IssueNumber: 77,
		IssueTitle:  "Add Antigravity support",
		IssueURL:    "https://github.com/acme/app/issues/77",
		Branch:      "factory/77-agy",
		Status:      "queued",
		CurrentStep: "spec",
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	var sandboxCall atomic.Int32
	fakeSB := &fakeSandboxRunner{
		wsBase: filepath.Join(tmpDir, "ws"),
		onRunInSandbox: func(_ context.Context, req sandbox.ExecRequest, callIndex int) (sandbox.ExecResult, error) {
			n := sandboxCall.Add(1)
			switch n {
			case 1:
				// Planner (spec) succeeds on antigravity.
				return sandbox.ExecResult{
					ExitCode: 0,
					Stdout:   `{"event":"result","result":{"status":"COMPLETED","response":"{\"status\":\"done\",\"spec_markdown\":\"# Spec\",\"summary\":\"planned\"}","usage":{"input_tokens":500,"output_tokens":120}}}`,
				}, nil
			case 2:
				// First coder (build) attempt hits Antigravity 429 / quota exhausted!
				return sandbox.ExecResult{
					ExitCode: 1,
					Stdout:   `{"event":"result","result":{"status":"ERROR","error":"Quota exhausted for Gemini pool (HTTP 429); 5-hour refresh window.","finished_reason":"error"}}`,
					Stderr:   "HTTP 429 Too Many Requests: quota exhausted",
				}, nil
			case 3:
				// Resumed coder (build) attempt succeeds after refresh window.
				return sandbox.ExecResult{
					ExitCode: 0,
					Stdout:   `{"event":"result","result":{"status":"COMPLETED","response":"{\"status\":\"done\",\"summary\":\"implemented\"}","usage":{"input_tokens":900,"output_tokens":200}}}`,
				}, nil
			default:
				// Reviewer succeeds.
				return sandbox.ExecResult{
					ExitCode: 0,
					Stdout:   `{"event":"result","result":{"status":"COMPLETED","response":"{\"status\":\"done\",\"summary\":\"LGTM\"}","usage":{"input_tokens":400,"output_tokens":80}}}`,
				}, nil
			}
		},
	}

	var plannerCalls atomic.Int32
	fakePlugins := &fakePluginCaller{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			switch method {
			case pluginhost.MethodAgentRun:
				mode, _ := params["mode"].(string)
				if mode == "prepare" {
					if pluginName == "planner" {
						plannerCalls.Add(1)
					}
					return pluginhost.AgentRunResult{Status: "ok", Prompt: "run " + pluginName}, nil
				}
				switch pluginName {
				case "planner":
					return pluginhost.AgentRunResult{Status: "done", SpecMarkdown: "# Spec", Summary: "planned"}, nil
				case "coder":
					return pluginhost.AgentRunResult{Status: "done", Summary: "implemented"}, nil
				case "reviewer":
					return pluginhost.AgentRunResult{Status: "done", Summary: "LGTM"}, nil
				case "release":
					return pluginhost.AgentRunResult{Status: "done", PRBody: "PR body", Summary: "ready"}, nil
				}
			case MethodGitHubOpenPR:
				return OpenPRResult{PRNumber: 12, URL: "https://github.com/acme/app/pull/12"}, nil
			case MethodGitHubMergePR:
				return MergePRResult{Merged: true, SHA: "abc123"}, nil
			case pluginhost.MethodSinkPostComment:
				return PostCommentResult{CommentID: 1}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	}

	cfg := &config.Config{
		APIVersion: "v1",
		Project: config.ProjectConfig{
			Name:          "acme-app",
			Repo:          "acme/app",
			DefaultBranch: "main",
			BranchPrefix:  "factory/",
		},
		Sandbox: config.SandboxConfig{
			WorkDir:     "/workspace",
			StepTimeout: 5 * time.Minute,
		},
		Verify: config.VerifyConfig{
			Test: "go test ./...",
			Lint: "golangci-lint run",
		},
		Crew: config.CrewConfig{
			MaxRoundsPerTier: 2,
			Planner: config.RoleConfig{
				Plugin:  "builtin/planner",
				Harness: "antigravity",
				Tiers:   []config.ModelTier{{Model: "gemini-3.8-flash"}},
			},
			Coder: config.RoleConfig{
				Plugin:  "builtin/coder",
				Harness: "antigravity",
				Tiers:   []config.ModelTier{{Model: "gemini-4-neon"}},
			},
			Reviewer: config.RoleConfig{
				Plugin:  "builtin/reviewer",
				Harness: "antigravity",
				Tiers:   []config.ModelTier{{Model: "gemini-4-neon"}},
			},
			Release: config.RoleConfig{
				Plugin:      "builtin/release",
				AutoMerge:   true,
				MergeMethod: "squash",
			},
		},
	}

	eng := NewEngine(EngineDeps{
		Config:      cfg,
		Store:       st,
		Sandbox:     fakeSB,
		Plugins:     fakePlugins,
		Harnesses:   harness.NewDefaultRegistry(),
		ArtifactDir: filepath.Join(tmpDir, "artifacts"),
	})

	// First execution: planner completes, coder hits Antigravity quota -> waiting_quota (NOT failed).
	execErr := eng.ExecuteRun(ctx, run.ID)
	if !errors.Is(execErr, ErrQuotaWaiting) {
		t.Fatalf("first ExecuteRun() err = %v, want ErrQuotaWaiting", execErr)
	}

	gotRun, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if gotRun.Status != "waiting_quota" {
		t.Fatalf("run status = %q, want waiting_quota", gotRun.Status)
	}
	if gotRun.FinishedAt != nil {
		t.Fatal("waiting_quota run must have nil FinishedAt so queue can resume it")
	}

	steps, err := st.ListSteps(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListSteps: %v", err)
	}
	foundQuotaStep := false
	for _, stp := range steps {
		if stp.StepName == "build" && stp.Status == "waiting_quota" {
			foundQuotaStep = true
			var sum stepSummary
			if err := json.Unmarshal([]byte(stp.SummaryJSON), &sum); err != nil {
				t.Fatalf("unmarshal build step summary_json: %v", err)
			}
			if sum.Summary != "waiting: Antigravity quota" {
				t.Errorf("step summary = %q, want %q", sum.Summary, "waiting: Antigravity quota")
			}
			if !sum.QuotaWaiting || sum.QuotaHarness != "antigravity" {
				t.Errorf("unexpected quota summary metadata: %+v", sum)
			}
		}
	}
	if !foundQuotaStep {
		t.Fatalf("expected build step in waiting_quota status, got steps: %+v", steps)
	}

	events, err := st.ListEvents(ctx, run.ID, 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	foundQuotaEvent := false
	for _, ev := range events {
		if ev.EventType == "run_waiting_quota" && strings.Contains(ev.PayloadJSON, "waiting: Antigravity quota") {
			foundQuotaEvent = true
			break
		}
	}
	if !foundQuotaEvent {
		t.Fatalf("expected run_waiting_quota event with dashboard summary; got %+v", events)
	}

	// Second execution (after quota refresh): resumes from spec checkpoint without re-running planner!
	if err := eng.ExecuteRun(ctx, run.ID); err != nil {
		t.Fatalf("resumed ExecuteRun() error = %v", err)
	}
	if plannerCalls.Load() != 1 {
		t.Fatalf("planner called %d times, want 1 (spec checkpoint preserved across waiting_quota)", plannerCalls.Load())
	}

	finalRun, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetRun final: %v", err)
	}
	if finalRun.Status != "merged" {
		t.Fatalf("final run status = %q, want merged", finalRun.Status)
	}
}

func TestHandleQuotaWaiting_SurfacesStoreErrors(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	eng := &Engine{store: st, logger: slog.New(slog.DiscardHandler)}
	run := &store.Run{ID: "run-quota-save-fail", Status: "running"}
	step := &store.Step{ID: "step-quota-save-fail", RunID: run.ID, Status: "running"}
	err = eng.handleQuotaWaiting(context.Background(), run, step, func(bool) {}, &harness.QuotaError{
		Harness: "antigravity",
		Reason:  "quota exhausted",
	})
	if err == nil {
		t.Fatal("expected store error")
	}
	if errors.Is(err, ErrQuotaWaiting) {
		t.Fatalf("store failure returned ErrQuotaWaiting: %v", err)
	}
}

func TestFormatQuotaWaitingSummary_CursorPool(t *testing.T) {
	got := formatQuotaWaitingSummary(&harness.QuotaError{Harness: "cursor", Reason: "weekly pool exhausted"})
	if got != "waiting: Cursor pool" {
		t.Fatalf("summary = %q, want %q", got, "waiting: Cursor pool")
	}
}
