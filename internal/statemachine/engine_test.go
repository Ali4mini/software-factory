package statemachine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/store"
)

type recordedPluginCall struct {
	Plugin string
	Method string
	Params map[string]any
}

type recordedHook struct {
	Hook  string
	Event any
}

type fakePluginCaller struct {
	mu      sync.Mutex
	calls   []recordedPluginCall
	hooks   []recordedHook
	handler func(pluginName, method string, params map[string]any) (any, error)
}

func (f *fakePluginCaller) Call(_ context.Context, pluginName, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	var pmap map[string]any
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &pmap); err != nil {
			return err
		}
	}

	f.mu.Lock()
	f.calls = append(f.calls, recordedPluginCall{
		Plugin: pluginName,
		Method: method,
		Params: pmap,
	})
	h := f.handler
	f.mu.Unlock()

	if h == nil {
		return fmt.Errorf("unexpected plugin call %s.%s", pluginName, method)
	}
	res, err := h(pluginName, method, pmap)
	if err != nil {
		return err
	}
	if out != nil && res != nil {
		resBytes, err := json.Marshal(res)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(resBytes, out); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakePluginCaller) EmitHook(_ context.Context, hook string, event any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hooks = append(f.hooks, recordedHook{Hook: hook, Event: event})
	return nil
}

func (f *fakePluginCaller) callsFor(plugin, method string) []recordedPluginCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []recordedPluginCall
	for _, c := range f.calls {
		if (plugin == "" || c.Plugin == plugin) && (method == "" || c.Method == method) {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakePluginCaller) hookNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.hooks))
	for _, h := range f.hooks {
		out = append(out, h.Hook)
	}
	return out
}

type fakeSandboxRunner struct {
	mu           sync.Mutex
	wsBase       string
	prepareCalls int
	runCalls     []sandbox.ExecRequest
	verifyCalls  int
	diffCalls    int
	pushCalls    []string
	cleanupCalls []string

	onRunInSandbox func(ctx context.Context, req sandbox.ExecRequest, callIndex int) (sandbox.ExecResult, error)
	onRunVerify    func(ctx context.Context, runID, workspaceDir string, verify config.VerifyConfig, callIndex int) (sandbox.VerifyReport, error)
	onDiffStats    func(ctx context.Context, workspaceDir, baseBranch string) ([]string, int, string, error)
}

func (f *fakeSandboxRunner) PrepareWorkspace(_ context.Context, runID, _, _, _, _ string) (string, error) {
	f.mu.Lock()
	f.prepareCalls++
	base := f.wsBase
	f.mu.Unlock()

	wsDir := filepath.Join(base, runID)
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		return "", err
	}
	return wsDir, nil
}

func (f *fakeSandboxRunner) RunInSandbox(ctx context.Context, req sandbox.ExecRequest) (sandbox.ExecResult, error) {
	f.mu.Lock()
	f.runCalls = append(f.runCalls, req)
	idx := len(f.runCalls)
	fn := f.onRunInSandbox
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx, req, idx)
	}
	return sandbox.ExecResult{
		ExitCode: 0,
		Stdout:   `{"result":"ok","usage":{"input_tokens":100,"output_tokens":50},"total_cost_usd":0.01}`,
	}, nil
}

func (f *fakeSandboxRunner) RunVerify(ctx context.Context, runID, workspaceDir string, verify config.VerifyConfig) (sandbox.VerifyReport, error) {
	f.mu.Lock()
	f.verifyCalls++
	idx := f.verifyCalls
	fn := f.onRunVerify
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx, runID, workspaceDir, verify, idx)
	}
	return sandbox.VerifyReport{
		Passed: true,
		Checks: []sandbox.CheckResult{
			{Name: "test", Command: verify.Test, Passed: true, ExitCode: 0, Output: "ok"},
			{Name: "lint", Command: verify.Lint, Passed: true, ExitCode: 0, Output: "clean"},
		},
	}, nil
}

func (f *fakeSandboxRunner) DiffStats(ctx context.Context, workspaceDir, baseBranch string) ([]string, int, string, error) {
	f.mu.Lock()
	f.diffCalls++
	fn := f.onDiffStats
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx, workspaceDir, baseBranch)
	}
	return []string{"internal/app/handler.go", "internal/app/handler_test.go"}, 42, "diff --git a/internal/app/handler.go b/internal/app/handler.go\n+func Handle() {}\n", nil
}

func (f *fakeSandboxRunner) PushBranch(_ context.Context, _, branch, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pushCalls = append(f.pushCalls, branch)
	return nil
}

func (f *fakeSandboxRunner) CleanupRun(_ context.Context, runID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleanupCalls = append(f.cleanupCalls, runID)
	return nil
}

func (f *fakeSandboxRunner) cleanupCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.cleanupCalls)
}

func testConfig() *config.Config {
	return &config.Config{
		APIVersion: "v1",
		Project: config.ProjectConfig{
			Name:          "demo",
			Repo:          "acme/demo",
			DefaultBranch: "main",
			BranchPrefix:  "factory/",
			TriggerLabel:  "factory",
			WaitingLabel:  "factory:waiting-human",
			RiskyLabel:    "factory:needs-human",
		},
		Sandbox: config.SandboxConfig{
			DevcontainerDir: ".devcontainer",
			Image:           "golang:1.24",
			CPULimit:        "2.0",
			MemoryLimit:     "4g",
			IOWeight:        100,
			WorkDir:         "/workspace",
			StepTimeout:     5 * time.Minute,
		},
		Verify: config.VerifyConfig{
			Test: "go test ./...",
			Lint: "golangci-lint run",
		},
		Crew: config.CrewConfig{
			MaxRoundsPerTier: 2,
			Planner: config.RoleConfig{
				Plugin:  "builtin/planner",
				Harness: "claude-code",
				Tiers:   []config.ModelTier{{Model: "claude-sonnet-4-6"}},
			},
			Coder: config.RoleConfig{
				Plugin:  "builtin/coder",
				Harness: "claude-code",
				Tiers: []config.ModelTier{
					{Model: "claude-sonnet-4-6"},
					{Model: "claude-opus-4-6"},
				},
			},
			Reviewer: config.RoleConfig{
				Plugin:  "builtin/reviewer",
				Harness: "claude-code",
				Tiers:   []config.ModelTier{{Model: "claude-sonnet-4-6"}},
			},
			Release: config.RoleConfig{
				Plugin:      "builtin/release",
				AutoMerge:   true,
				MergeMethod: "squash",
			},
		},
		RiskPolicy: config.RiskPolicy{
			Paths:              []string{"migrations/**", "src/auth/**"},
			Labels:             []string{"security", "breaking-change"},
			MaxFilesChanged:    25,
			MaxLinesChanged:    800,
			HonorAgentRiskFlag: true,
		},
	}
}

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func seedRun(t *testing.T, st *store.Store, run store.Run) {
	t.Helper()
	if err := st.CreateRun(context.Background(), run); err != nil {
		t.Fatalf("seed run %s: %v", run.ID, err)
	}
}

func TestEngine_NonRiskyRunAutoMergesAfterVerifyAndReview(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := testConfig()
	sb := &fakeSandboxRunner{wsBase: t.TempDir()}

	plugins := &fakePluginCaller{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			switch pluginName {
			case "planner":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "plan prompt"}, nil
				}
				return pluginhost.AgentRunResult{
					Status:       "done",
					Summary:      "spec ready",
					SpecMarkdown: "# Spec\nAdd handler endpoint",
					Usage:        pluginhost.Usage{TokensIn: 100, TokensOut: 50, CostUSD: 0.01},
				}, nil
			case "coder":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "code prompt"}, nil
				}
				return pluginhost.AgentRunResult{
					Status:  "done",
					Summary: "implemented handler",
					Usage:   pluginhost.Usage{TokensIn: 200, TokensOut: 120, CostUSD: 0.03},
				}, nil
			case "reviewer":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "review prompt"}, nil
				}
				return pluginhost.AgentRunResult{
					Status:  "done",
					Summary: "looks clean",
					Usage:   pluginhost.Usage{TokensIn: 150, TokensOut: 60, CostUSD: 0.02},
				}, nil
			case "release":
				return pluginhost.AgentRunResult{
					Status:          "done",
					Summary:         "PR ready",
					PRTitle:         "Add health handler (#10)",
					PRBody:          "Closes #10\n\nAll checks passed.",
					ShouldAutoMerge: true,
				}, nil
			case "github":
				switch method {
				case MethodGitHubOpenPR:
					return OpenPRResult{PRNumber: 101, URL: "https://github.com/acme/demo/pull/101"}, nil
				case MethodGitHubMergePR:
					return MergePRResult{Merged: true, SHA: "abc123"}, nil
				}
			}
			return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
		},
	}

	seedRun(t, st, store.Run{
		ID:          "run-auto-1",
		IssueNumber: 10,
		IssueTitle:  "Add health handler",
		IssueURL:    "https://github.com/acme/demo/issues/10",
		Branch:      "factory/issue-10",
		Status:      "queued",
		CurrentStep: "spec",
	})

	eng := NewEngine(EngineDeps{
		Config:      cfg,
		Store:       st,
		Sandbox:     sb,
		Plugins:     plugins,
		Harnesses:   harness.NewDefaultRegistry(),
		ArtifactDir: t.TempDir(),
	})

	if err := eng.ExecuteRun(ctx, "run-auto-1"); err != nil {
		t.Fatalf("ExecuteRun error = %v", err)
	}

	got, err := st.GetRun(ctx, "run-auto-1")
	if err != nil {
		t.Fatalf("GetRun error = %v", err)
	}
	if got.Status != "merged" {
		t.Fatalf("run.Status = %q, want %q", got.Status, "merged")
	}
	if got.RiskLevel != "low" {
		t.Fatalf("run.RiskLevel = %q, want %q", got.RiskLevel, "low")
	}
	if got.PRNumber != 101 || got.PRURL != "https://github.com/acme/demo/pull/101" {
		t.Fatalf("run PR = (%d, %q), want (101, https://github.com/acme/demo/pull/101)", got.PRNumber, got.PRURL)
	}
	if got.FinishedAt == nil {
		t.Fatal("expected run.FinishedAt to be set")
	}

	// Verify open_pr and merge_pr were called, and add_label was not.
	if len(plugins.callsFor("github", MethodGitHubOpenPR)) != 1 {
		t.Fatalf("open_pr calls = %d, want 1", len(plugins.callsFor("github", MethodGitHubOpenPR)))
	}
	if len(plugins.callsFor("github", MethodGitHubMergePR)) != 1 {
		t.Fatalf("merge_pr calls = %d, want 1", len(plugins.callsFor("github", MethodGitHubMergePR)))
	}
	if len(sb.pushCalls) != 1 || sb.pushCalls[0] != "factory/issue-10" {
		t.Fatalf("pushCalls = %v, want [factory/issue-10]", sb.pushCalls)
	}
	if sb.cleanupCount() < 1 {
		t.Fatal("expected CleanupRun to be called")
	}

	// Verify all 5 lifecycle hooks were emitted.
	hooks := plugins.hookNames()
	for _, wantHook := range []string{HookRunQueued, HookRunStarted, HookStepFinished, HookPROpened, HookRunFinished} {
		if !slices.Contains(hooks, wantHook) {
			t.Errorf("missing lifecycle hook %q in emitted hooks %v", wantHook, hooks)
		}
	}

	// Verify steps and artifacts persisted.
	steps, err := st.ListSteps(ctx, "run-auto-1")
	if err != nil {
		t.Fatalf("ListSteps error = %v", err)
	}
	if len(steps) != 5 {
		t.Fatalf("steps count = %d, want 5 (spec, build, verify, review, release)", len(steps))
	}
	artifacts, err := st.ListArtifacts(ctx, "run-auto-1")
	if err != nil {
		t.Fatalf("ListArtifacts error = %v", err)
	}
	var kinds []string
	for _, a := range artifacts {
		kinds = append(kinds, a.Kind)
	}
	for _, wantKind := range []string{"spec", "verify_log", "diff", "review_report", "risk_report", "pr_body"} {
		if !slices.Contains(kinds, wantKind) {
			t.Errorf("missing artifact kind %q in %v", wantKind, kinds)
		}
	}
}

func TestEngine_RiskyRunHoldsForHumanMerge(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := testConfig()
	sb := &fakeSandboxRunner{
		wsBase: t.TempDir(),
		onDiffStats: func(_ context.Context, _, _ string) ([]string, int, string, error) {
			return []string{"migrations/001.sql", "internal/db/schema.go"}, 35, "diff --git a/migrations/001.sql b/migrations/001.sql\n+ALTER TABLE users ADD COLUMN role TEXT;\n", nil
		},
	}

	plugins := &fakePluginCaller{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			switch pluginName {
			case "planner":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "plan"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "spec", SpecMarkdown: "# Migration Spec"}, nil
			case "coder":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "code"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "added migration"}, nil
			case "reviewer":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "review"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "clean SQL"}, nil
			case "release":
				return pluginhost.AgentRunResult{
					Status:          "done",
					Summary:         "held for human",
					PRTitle:         "Add users role migration (#20)",
					PRBody:          "Closes #20\nHigh risk migration.",
					ShouldAutoMerge: false,
				}, nil
			case "github":
				switch method {
				case MethodGitHubOpenPR:
					return OpenPRResult{PRNumber: 202, URL: "https://github.com/acme/demo/pull/202"}, nil
				case MethodGitHubAddLabel:
					return AddLabelResult{OK: true}, nil
				case pluginhost.MethodSinkPostComment:
					return PostCommentResult{CommentID: 55}, nil
				case MethodGitHubMergePR:
					return nil, fmt.Errorf("merge_pr must NOT be called for high-risk run")
				}
			}
			return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
		},
	}

	seedRun(t, st, store.Run{
		ID:          "run-risky-1",
		IssueNumber: 20,
		IssueTitle:  "Add users role migration",
		IssueURL:    "https://github.com/acme/demo/issues/20",
		Branch:      "factory/issue-20",
		Status:      "queued",
		CurrentStep: "spec",
	})

	eng := NewEngine(EngineDeps{
		Config:      cfg,
		Store:       st,
		Sandbox:     sb,
		Plugins:     plugins,
		Harnesses:   harness.NewDefaultRegistry(),
		ArtifactDir: t.TempDir(),
	})

	if err := eng.ExecuteRun(ctx, "run-risky-1"); err != nil {
		t.Fatalf("ExecuteRun error = %v", err)
	}

	got, err := st.GetRun(ctx, "run-risky-1")
	if err != nil {
		t.Fatalf("GetRun error = %v", err)
	}
	if got.Status != "held_for_human" {
		t.Fatalf("run.Status = %q, want %q", got.Status, "held_for_human")
	}
	if got.RiskLevel != "high" {
		t.Fatalf("run.RiskLevel = %q, want %q", got.RiskLevel, "high")
	}
	if len(got.RiskReasons) == 0 || !strings.Contains(strings.Join(got.RiskReasons, " "), "migrations/001.sql") {
		t.Fatalf("run.RiskReasons = %v, expected reason mentioning migrations/001.sql", got.RiskReasons)
	}
	if len(plugins.callsFor("github", MethodGitHubMergePR)) != 0 {
		t.Fatal("github.merge_pr must NOT be called for high-risk run")
	}
	labelCalls := plugins.callsFor("github", MethodGitHubAddLabel)
	if len(labelCalls) != 1 {
		t.Fatalf("add_label calls = %d, want 1", len(labelCalls))
	}
	rawLabels, _ := json.Marshal(labelCalls[0].Params["labels"])
	if !strings.Contains(string(rawLabels), cfg.Project.RiskyLabel) {
		t.Fatalf("add_label labels = %s, want %q", string(rawLabels), cfg.Project.RiskyLabel)
	}
	if len(plugins.callsFor("github", pluginhost.MethodSinkPostComment)) < 1 {
		t.Fatal("expected risk reasons comment via sink.post_comment")
	}
	if sb.cleanupCount() < 1 {
		t.Fatal("expected CleanupRun to be called")
	}
}

func TestEngine_WaitingHumanPausesFreesSandboxAndResumes(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := testConfig()
	sb := &fakeSandboxRunner{wsBase: t.TempDir()}

	var seenHumanAnswers []string
	plannerAttempts := 0

	plugins := &fakePluginCaller{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			switch pluginName {
			case "planner":
				if params["mode"] == "prepare" {
					if rawAns, ok := params["human_answers"].([]any); ok {
						seenHumanAnswers = nil
						for _, a := range rawAns {
							if s, ok := a.(string); ok {
								seenHumanAnswers = append(seenHumanAnswers, s)
							}
						}
					}
					return pluginhost.AgentRunResult{Status: "done", Prompt: "plan prompt"}, nil
				}
				plannerAttempts++
				if plannerAttempts == 1 {
					return pluginhost.AgentRunResult{
						Status:    "waiting_human",
						Summary:   "need auth method clarification",
						Questions: []string{"Should sessions use JWT or opaque cookies?"},
					}, nil
				}
				return pluginhost.AgentRunResult{
					Status:       "done",
					Summary:      "spec ready with human answer",
					SpecMarkdown: "# Auth Spec\nUse JWT with 15m TTL.",
				}, nil
			case "coder":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "code"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "implemented"}, nil
			case "reviewer":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "review"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "approved"}, nil
			case "release":
				return pluginhost.AgentRunResult{
					Status:          "done",
					PRTitle:         "Implement sessions (#30)",
					PRBody:          "Closes #30",
					ShouldAutoMerge: true,
				}, nil
			case "github":
				switch method {
				case pluginhost.MethodSinkPostComment:
					return PostCommentResult{CommentID: 77}, nil
				case MethodGitHubAddLabel:
					return AddLabelResult{OK: true}, nil
				case MethodGitHubOpenPR:
					return OpenPRResult{PRNumber: 303, URL: "https://github.com/acme/demo/pull/303"}, nil
				case MethodGitHubMergePR:
					return MergePRResult{Merged: true, SHA: "def456"}, nil
				case pluginhost.MethodSourceCreateIssue:
					return nil, fmt.Errorf("source.create_issue must NOT be called during waiting_human resume")
				}
			}
			return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
		},
	}

	seedRun(t, st, store.Run{
		ID:          "run-wait-1",
		IssueNumber: 30,
		IssueTitle:  "Implement user sessions",
		IssueURL:    "https://github.com/acme/demo/issues/30",
		Branch:      "factory/issue-30",
		Status:      "queued",
		CurrentStep: "spec",
	})

	eng := NewEngine(EngineDeps{
		Config:      cfg,
		Store:       st,
		Sandbox:     sb,
		Plugins:     plugins,
		Harnesses:   harness.NewDefaultRegistry(),
		ArtifactDir: t.TempDir(),
	})

	// First execution should pause in waiting_human and clean up sandbox immediately.
	if err := eng.ExecuteRun(ctx, "run-wait-1"); err != nil {
		t.Fatalf("first ExecuteRun error = %v", err)
	}
	got, err := st.GetRun(ctx, "run-wait-1")
	if err != nil {
		t.Fatalf("GetRun error = %v", err)
	}
	if got.Status != "waiting_human" {
		t.Fatalf("run.Status = %q, want %q", got.Status, "waiting_human")
	}
	if sb.cleanupCount() != 1 {
		t.Fatalf("cleanupCount after pause = %d, want 1", sb.cleanupCount())
	}
	if len(plugins.callsFor("github", pluginhost.MethodSinkPostComment)) != 1 {
		t.Fatalf("post_comment calls = %d, want 1", len(plugins.callsFor("github", pluginhost.MethodSinkPostComment)))
	}
	labelCalls := plugins.callsFor("github", MethodGitHubAddLabel)
	if len(labelCalls) != 1 {
		t.Fatalf("add_label calls = %d, want 1", len(labelCalls))
	}
	rawLabels, _ := json.Marshal(labelCalls[0].Params["labels"])
	if !strings.Contains(string(rawLabels), cfg.Project.WaitingLabel) {
		t.Fatalf("waiting label = %s, want %q", string(rawLabels), cfg.Project.WaitingLabel)
	}

	// Resume with human answer.
	if err := eng.ResumeWaitingHuman(ctx, "run-wait-1", "Use JWT with 15m TTL", "alireza"); err != nil {
		t.Fatalf("ResumeWaitingHuman error = %v", err)
	}
	got, err = st.GetRun(ctx, "run-wait-1")
	if err != nil {
		t.Fatalf("GetRun after resume error = %v", err)
	}
	if got.Status != "queued" {
		t.Fatalf("run.Status after ResumeWaitingHuman = %q, want %q", got.Status, "queued")
	}

	// Second execution continues from spec with the human answer and finishes cleanly.
	if err := eng.ExecuteRun(ctx, "run-wait-1"); err != nil {
		t.Fatalf("second ExecuteRun error = %v", err)
	}
	got, err = st.GetRun(ctx, "run-wait-1")
	if err != nil {
		t.Fatalf("GetRun after completion error = %v", err)
	}
	if got.Status != "merged" {
		t.Fatalf("final run.Status = %q, want %q", got.Status, "merged")
	}
	if !slices.Contains(seenHumanAnswers, "Use JWT with 15m TTL") {
		t.Fatalf("planner did not receive human_answers: got %v", seenHumanAnswers)
	}
	if len(plugins.callsFor("github", pluginhost.MethodSourceCreateIssue)) != 0 {
		t.Fatal("source.create_issue must NOT be called when resuming waiting_human")
	}
}

func TestEngine_PlannerSplitsOversizedIssueIntoChildIssues(t *testing.T) {
	for _, autoLabel := range []bool{false, true} {
		name := "default_no_auto_label"
		if autoLabel {
			name = "auto_label_children_enabled"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			st := openTestStore(t)
			cfg := testConfig()
			cfg.Project.AutoLabelChildren = autoLabel
			sb := &fakeSandboxRunner{wsBase: t.TempDir()}

			nextIssueNum := 401
			var seenOpenIssues []any
			plugins := &fakePluginCaller{
				handler: func(pluginName, method string, params map[string]any) (any, error) {
					switch pluginName {
					case "planner":
						if params["mode"] == "prepare" {
							if raw, ok := params["existing_open_issues"].([]any); ok {
								seenOpenIssues = raw
							}
							return pluginhost.AgentRunResult{Status: "done", Prompt: "plan"}, nil
						}
						return pluginhost.AgentRunResult{
							Status:  "done",
							Summary: "issue too big; split into 2 atomic child issues",
							ChildIssues: []pluginhost.ChildIssue{
								{Title: "Part 1: Backend API", Body: "Implement API", Labels: []string{"backend", cfg.Project.TriggerLabel}},
								{Title: "Part 2: Frontend UI", Body: "Implement UI"},
							},
						}, nil
					case "github":
						switch method {
						case pluginhost.MethodSourceListIssues:
							return ListIssuesResult{
								Issues: []pluginhost.OpenIssueSummary{
									{Number: 40, Title: "Rewrite entire billing system", Labels: []string{"factory"}},
									{Number: 12, Title: "Existing payment webhook", Labels: []string{"backend"}},
								},
							}, nil
						case pluginhost.MethodSourceCreateIssue:
							num := nextIssueNum
							nextIssueNum++
							return CreateIssueResult{
								IssueNumber: num,
								URL:         fmt.Sprintf("https://github.com/acme/demo/issues/%d", num),
							}, nil
						case pluginhost.MethodSinkPostComment:
							return PostCommentResult{CommentID: 88}, nil
						}
					}
					return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
				},
			}

			seedRun(t, st, store.Run{
				ID:          "run-split-1",
				IssueNumber: 40,
				IssueTitle:  "Rewrite entire billing system",
				IssueURL:    "https://github.com/acme/demo/issues/40",
				Branch:      "factory/issue-40",
				Status:      "queued",
				CurrentStep: "spec",
			})

			eng := NewEngine(EngineDeps{
				Config:      cfg,
				Store:       st,
				Sandbox:     sb,
				Plugins:     plugins,
				Harnesses:   harness.NewDefaultRegistry(),
				ArtifactDir: t.TempDir(),
			})

			if err := eng.ExecuteRun(ctx, "run-split-1"); err != nil {
				t.Fatalf("ExecuteRun error = %v", err)
			}

			got, err := st.GetRun(ctx, "run-split-1")
			if err != nil {
				t.Fatalf("GetRun error = %v", err)
			}
			if got.Status != "done" {
				t.Fatalf("parent run.Status = %q, want %q", got.Status, "done")
			}
			if got.FinishedAt == nil {
				t.Fatal("expected FinishedAt to be set for split parent run")
			}
			if len(seenOpenIssues) != 1 {
				t.Fatalf("planner existing_open_issues count = %d, want 1 (excluding current issue #40), got %+v", len(seenOpenIssues), seenOpenIssues)
			}

			createCalls := plugins.callsFor("github", pluginhost.MethodSourceCreateIssue)
			if len(createCalls) != 2 {
				t.Fatalf("source.create_issue calls = %d, want 2", len(createCalls))
			}
			for i, c := range createCalls {
				if int(c.Params["parent_issue"].(float64)) != 40 {
					t.Errorf("create_issue[%d] parent_issue = %v, want 40", i, c.Params["parent_issue"])
				}
				rawLabels, _ := json.Marshal(c.Params["labels"])
				hasTrigger := strings.Contains(string(rawLabels), cfg.Project.TriggerLabel)
				if autoLabel && !hasTrigger {
					t.Errorf("create_issue[%d] labels = %s, want trigger_label %q when auto_label_children=true", i, string(rawLabels), cfg.Project.TriggerLabel)
				}
				if !autoLabel && hasTrigger {
					t.Errorf("create_issue[%d] labels = %s, must NOT include trigger_label %q when auto_label_children=false", i, string(rawLabels), cfg.Project.TriggerLabel)
				}
			}
			if len(plugins.callsFor("github", pluginhost.MethodSinkPostComment)) != 1 {
				t.Fatalf("expected summary comment on parent issue")
			}
			if len(plugins.callsFor("coder", "")) != 0 {
				t.Fatal("coder must NOT be invoked when planner splits issue")
			}
			if sb.cleanupCount() < 1 {
				t.Fatal("expected CleanupRun to be called")
			}
		})
	}
}

func TestEngine_BoundedLoopEscalatesTierAndStops(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := testConfig()
	cfg.Crew.MaxRoundsPerTier = 2

	var coderModels []string
	var coderPriorFailures []string

	sb := &fakeSandboxRunner{
		wsBase: t.TempDir(),
		onRunVerify: func(_ context.Context, _, _ string, verify config.VerifyConfig, callIndex int) (sandbox.VerifyReport, error) {
			// Round 1 (tier 0): verify fails.
			// Round 2 (tier 0): verify passes -> reviewer bounces with blocking finding.
			// Round 3 (tier 1, round 1): verify fails.
			// Round 4 (tier 1, round 2): verify passes -> reviewer bounces with blocking finding.
			if callIndex%2 == 1 {
				return sandbox.VerifyReport{
					Passed:      false,
					FailedCheck: "test",
					Checks: []sandbox.CheckResult{
						{Name: "test", Command: verify.Test, Passed: false, ExitCode: 1, Output: fmt.Sprintf("FAIL: assertion failed on verify #%d", callIndex)},
					},
				}, nil
			}
			return sandbox.VerifyReport{
				Passed: true,
				Checks: []sandbox.CheckResult{
					{Name: "test", Command: verify.Test, Passed: true, ExitCode: 0, Output: "PASS"},
				},
			}, nil
		},
	}

	plugins := &fakePluginCaller{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			switch pluginName {
			case "planner":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "plan"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "spec", SpecMarkdown: "# Complex Spec"}, nil
			case "coder":
				if params["mode"] == "prepare" {
					if m, ok := params["model"].(string); ok {
						coderModels = append(coderModels, m)
					}
					pf, _ := params["prior_failure"].(string)
					coderPriorFailures = append(coderPriorFailures, pf)
					return pluginhost.AgentRunResult{Status: "done", Prompt: "code"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "attempted fix"}, nil
			case "reviewer":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "review"}, nil
				}
				return pluginhost.AgentRunResult{
					Status:           "failed",
					Summary:          "blocking bug found",
					BlockingFindings: []string{"internal/app/handler.go:12: nil pointer dereference"},
				}, nil
			case "github":
				if method == pluginhost.MethodSinkPostComment {
					return PostCommentResult{CommentID: 99}, nil
				}
			}
			return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
		},
	}

	seedRun(t, st, store.Run{
		ID:          "run-escalate-1",
		IssueNumber: 50,
		IssueTitle:  "Fix tricky race condition",
		IssueURL:    "https://github.com/acme/demo/issues/50",
		Branch:      "factory/issue-50",
		Status:      "queued",
		CurrentStep: "spec",
	})

	eng := NewEngine(EngineDeps{
		Config:      cfg,
		Store:       st,
		Sandbox:     sb,
		Plugins:     plugins,
		Harnesses:   harness.NewDefaultRegistry(),
		ArtifactDir: t.TempDir(),
	})

	if err := eng.ExecuteRun(ctx, "run-escalate-1"); err != nil {
		t.Fatalf("ExecuteRun error = %v", err)
	}

	got, err := st.GetRun(ctx, "run-escalate-1")
	if err != nil {
		t.Fatalf("GetRun error = %v", err)
	}
	if got.Status != "failed" {
		t.Fatalf("run.Status = %q, want %q", got.Status, "failed")
	}
	if got.CurrentTier != 1 {
		t.Fatalf("run.CurrentTier = %d, want 1 (escalated)", got.CurrentTier)
	}
	if got.FinishedAt == nil {
		t.Fatal("expected FinishedAt to be set on terminal failure")
	}

	wantModels := []string{
		"claude-sonnet-4-6",
		"claude-sonnet-4-6",
		"claude-opus-4-6",
		"claude-opus-4-6",
	}
	if !slices.Equal(coderModels, wantModels) {
		t.Fatalf("coderModels = %v, want %v", coderModels, wantModels)
	}
	// Round 2 should see verify failure; Round 3 (tier 1 round 1) should see reviewer blocking finding.
	if !strings.Contains(coderPriorFailures[1], "assertion failed") {
		t.Errorf("round 2 prior_failure = %q, expected verify failure output", coderPriorFailures[1])
	}
	if !strings.Contains(coderPriorFailures[2], "nil pointer dereference") {
		t.Errorf("tier 1 round 1 prior_failure = %q, expected reviewer blocking finding", coderPriorFailures[2])
	}

	if len(plugins.callsFor("github", MethodGitHubOpenPR)) != 0 {
		t.Fatal("open_pr must NOT be called when fix loop exhausts budget")
	}
	if len(plugins.callsFor("github", pluginhost.MethodSinkPostComment)) < 1 {
		t.Fatal("expected failure comment via sink.post_comment")
	}
	if sb.cleanupCount() < 1 {
		t.Fatal("expected CleanupRun to be called")
	}
	if !slices.Contains(plugins.hookNames(), HookRunFinished) {
		t.Fatal("expected on_run_finished hook on terminal failure")
	}
}

func TestEngine_ResumesFromLastCompletedStepCheckpoint(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := testConfig()
	sb := &fakeSandboxRunner{wsBase: t.TempDir()}
	artDir := t.TempDir()

	// Pre-seed a preempted run with a completed spec step and saved spec artifact.
	seedRun(t, st, store.Run{
		ID:          "run-resume-1",
		IssueNumber: 60,
		IssueTitle:  "Resume after preemption",
		IssueURL:    "https://github.com/acme/demo/issues/60",
		Branch:      "factory/issue-60",
		Status:      "preempted",
		CurrentStep: "build",
	})

	finishedAt := time.Now().UTC().Add(-2 * time.Minute)
	if err := st.SaveStep(ctx, store.Step{
		ID:          "step-spec-1",
		RunID:       "run-resume-1",
		StepName:    "spec",
		TierIndex:   0,
		Round:       1,
		Status:      "completed",
		Harness:     "claude-code",
		Model:       "claude-sonnet-4-6",
		StartedAt:   finishedAt.Add(-30 * time.Second),
		FinishedAt:  &finishedAt,
		SummaryJSON: `{"summary":"cached spec","risk_flag":false}`,
	}); err != nil {
		t.Fatalf("SaveStep error = %v", err)
	}

	specPath := filepath.Join(artDir, "spec.md")
	const cachedSpec = "# Cached Spec\nImplement checkpoint resume."
	if err := os.WriteFile(specPath, []byte(cachedSpec), 0o644); err != nil {
		t.Fatalf("write spec artifact: %v", err)
	}
	if err := st.SaveArtifact(ctx, store.Artifact{
		ID:          "art-spec-1",
		RunID:       "run-resume-1",
		StepID:      "step-spec-1",
		Kind:        "spec",
		ContentPath: specPath,
		SHA256:      "deadbeef",
	}); err != nil {
		t.Fatalf("SaveArtifact error = %v", err)
	}

	var coderSawSpec string
	plugins := &fakePluginCaller{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			switch pluginName {
			case "planner":
				return nil, fmt.Errorf("planner MUST NOT be called when spec step is already completed")
			case "coder":
				if params["mode"] == "prepare" {
					coderSawSpec, _ = params["spec_markdown"].(string)
					return pluginhost.AgentRunResult{Status: "done", Prompt: "code"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "coded from cached spec"}, nil
			case "reviewer":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "review"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "approved"}, nil
			case "release":
				return pluginhost.AgentRunResult{
					Status:          "done",
					PRTitle:         "Resume after preemption (#60)",
					PRBody:          "Closes #60",
					ShouldAutoMerge: true,
				}, nil
			case "github":
				switch method {
				case MethodGitHubOpenPR:
					return OpenPRResult{PRNumber: 606, URL: "https://github.com/acme/demo/pull/606"}, nil
				case MethodGitHubMergePR:
					return MergePRResult{Merged: true, SHA: "resume123"}, nil
				}
			}
			return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
		},
	}

	eng := NewEngine(EngineDeps{
		Config:      cfg,
		Store:       st,
		Sandbox:     sb,
		Plugins:     plugins,
		Harnesses:   harness.NewDefaultRegistry(),
		ArtifactDir: artDir,
	})

	if err := eng.ExecuteRun(ctx, "run-resume-1"); err != nil {
		t.Fatalf("ExecuteRun error = %v", err)
	}

	got, err := st.GetRun(ctx, "run-resume-1")
	if err != nil {
		t.Fatalf("GetRun error = %v", err)
	}
	if got.Status != "merged" {
		t.Fatalf("run.Status = %q, want %q", got.Status, "merged")
	}
	if len(plugins.callsFor("planner", "")) != 0 {
		t.Fatal("planner was called despite completed spec checkpoint")
	}
	if coderSawSpec != cachedSpec {
		t.Fatalf("coder spec_markdown = %q, want %q", coderSawSpec, cachedSpec)
	}
}

func TestEngine_PreemptedMidBuildCleansUpAndMarksPreempted(t *testing.T) {
	st := openTestStore(t)
	cfg := testConfig()

	runCtx, cancelCause := context.WithCancelCause(context.Background())

	sandboxCallCount := 0
	sb := &fakeSandboxRunner{
		wsBase: t.TempDir(),
		onRunInSandbox: func(ctx context.Context, _ sandbox.ExecRequest, _ int) (sandbox.ExecResult, error) {
			sandboxCallCount++
			if sandboxCallCount == 2 {
				// Preempt during build step (2nd RunInSandbox call, after spec).
				cancelCause(fmt.Errorf("%w: CI runner active", ErrPreempted))
				return sandbox.ExecResult{}, ctx.Err()
			}
			return sandbox.ExecResult{
				ExitCode: 0,
				Stdout:   `{"result":"ok","usage":{"input_tokens":50,"output_tokens":20}}`,
			}, nil
		},
	}

	plugins := &fakePluginCaller{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			switch pluginName {
			case "planner":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "plan"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "spec ready", SpecMarkdown: "# Spec"}, nil
			case "coder":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "code"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "coded"}, nil
			}
			return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
		},
	}

	seedRun(t, st, store.Run{
		ID:          "run-preempt-1",
		IssueNumber: 70,
		IssueTitle:  "Preempted mid-build",
		IssueURL:    "https://github.com/acme/demo/issues/70",
		Branch:      "factory/issue-70",
		Status:      "queued",
		CurrentStep: "spec",
	})

	eng := NewEngine(EngineDeps{
		Config:      cfg,
		Store:       st,
		Sandbox:     sb,
		Plugins:     plugins,
		Harnesses:   harness.NewDefaultRegistry(),
		ArtifactDir: t.TempDir(),
	})

	err := eng.ExecuteRun(runCtx, "run-preempt-1")
	if err == nil || !strings.Contains(err.Error(), ErrPreempted.Error()) {
		t.Fatalf("ExecuteRun error = %v, want ErrPreempted", err)
	}

	got, err := st.GetRun(context.Background(), "run-preempt-1")
	if err != nil {
		t.Fatalf("GetRun error = %v", err)
	}
	if got.Status != "preempted" {
		t.Fatalf("run.Status = %q, want preempted", got.Status)
	}
	if got.FinishedAt != nil {
		t.Fatal("preempted run must have nil FinishedAt so it can resume")
	}
	if sb.cleanupCount() != 1 {
		t.Fatalf("cleanupCount = %d, want 1", sb.cleanupCount())
	}
}

func TestEngine_AgentRiskFlagHoldsForHuman(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := testConfig()
	sb := &fakeSandboxRunner{wsBase: t.TempDir()}

	plugins := &fakePluginCaller{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			switch pluginName {
			case "planner":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "plan"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "spec", SpecMarkdown: "# Spec"}, nil
			case "coder":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "code"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "coded"}, nil
			case "reviewer":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "review"}, nil
				}
				return pluginhost.AgentRunResult{
					Status:     "done",
					Summary:    "technically clean, but alters billing math",
					RiskFlag:   true,
					RiskReason: "touches payment rounding invariants",
				}, nil
			case "release":
				return pluginhost.AgentRunResult{
					Status:          "done",
					PRTitle:         "Update billing math (#80)",
					PRBody:          "Closes #80",
					ShouldAutoMerge: false,
				}, nil
			case "github":
				switch method {
				case MethodGitHubOpenPR:
					return OpenPRResult{PRNumber: 808, URL: "https://github.com/acme/demo/pull/808"}, nil
				case MethodGitHubAddLabel:
					return AddLabelResult{OK: true}, nil
				case pluginhost.MethodSinkPostComment:
					return PostCommentResult{CommentID: 12}, nil
				case MethodGitHubMergePR:
					return nil, fmt.Errorf("merge_pr must NOT be called when reviewer sets risk_flag=true")
				}
			}
			return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
		},
	}

	seedRun(t, st, store.Run{
		ID:          "run-agent-risk-1",
		IssueNumber: 80,
		IssueTitle:  "Update billing math",
		IssueURL:    "https://github.com/acme/demo/issues/80",
		Branch:      "factory/issue-80",
		Status:      "queued",
		CurrentStep: "spec",
	})

	eng := NewEngine(EngineDeps{
		Config:      cfg,
		Store:       st,
		Sandbox:     sb,
		Plugins:     plugins,
		Harnesses:   harness.NewDefaultRegistry(),
		ArtifactDir: t.TempDir(),
	})

	if err := eng.ExecuteRun(ctx, "run-agent-risk-1"); err != nil {
		t.Fatalf("ExecuteRun error = %v", err)
	}
	got, err := st.GetRun(ctx, "run-agent-risk-1")
	if err != nil {
		t.Fatalf("GetRun error = %v", err)
	}
	if got.Status != "held_for_human" || got.RiskLevel != "high" {
		t.Fatalf("run = (status=%q, risk=%q), want (held_for_human, high)", got.Status, got.RiskLevel)
	}
	if len(plugins.callsFor("github", MethodGitHubMergePR)) != 0 {
		t.Fatal("merge_pr must NOT be called when reviewer flags risk")
	}
}

func TestEngine_PreemptionDuringVerifyResumesAtVerifySkippingBuild(t *testing.T) {
	st := openTestStore(t)
	cfg := testConfig()
	artDir := t.TempDir()

	runCtx1, cancel1 := context.WithCancelCause(context.Background())
	verifyAttempt := 0

	sb := &fakeSandboxRunner{
		wsBase: t.TempDir(),
		onRunVerify: func(ctx context.Context, _, _ string, verify config.VerifyConfig, _ int) (sandbox.VerifyReport, error) {
			verifyAttempt++
			if verifyAttempt == 1 {
				cancel1(fmt.Errorf("%w: host load spike during verify", ErrPreempted))
				return sandbox.VerifyReport{}, ctx.Err()
			}
			return sandbox.VerifyReport{
				Passed: true,
				Checks: []sandbox.CheckResult{{Name: "test", Command: verify.Test, Passed: true}},
			}, nil
		},
	}

	plannerCalls := 0
	coderCalls := 0
	plugins := &fakePluginCaller{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			switch pluginName {
			case "planner":
				if params["mode"] == "prepare" {
					plannerCalls++
					return pluginhost.AgentRunResult{Status: "done", Prompt: "plan"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "spec ready", SpecMarkdown: "# Spec"}, nil
			case "coder":
				if params["mode"] == "prepare" {
					coderCalls++
					return pluginhost.AgentRunResult{Status: "done", Prompt: "code"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "coded"}, nil
			case "reviewer":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "review"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "approved"}, nil
			case "release":
				return pluginhost.AgentRunResult{
					Status:          "done",
					PRTitle:         "Resume at verify (#81)",
					PRBody:          "Closes #81",
					ShouldAutoMerge: true,
				}, nil
			case "github":
				switch method {
				case MethodGitHubOpenPR:
					return OpenPRResult{PRNumber: 811, URL: "https://github.com/acme/demo/pull/811"}, nil
				case MethodGitHubMergePR:
					return MergePRResult{Merged: true, SHA: "v123"}, nil
				}
			}
			return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
		},
	}

	seedRun(t, st, store.Run{
		ID:          "run-preempt-verify",
		IssueNumber: 81,
		IssueTitle:  "Resume at verify",
		IssueURL:    "https://github.com/acme/demo/issues/81",
		Branch:      "factory/issue-81",
		Status:      "queued",
		CurrentStep: "spec",
	})

	eng := NewEngine(EngineDeps{
		Config:      cfg,
		Store:       st,
		Sandbox:     sb,
		Plugins:     plugins,
		Harnesses:   harness.NewDefaultRegistry(),
		ArtifactDir: artDir,
	})

	// First execution: spec completes, build completes, verify is preempted.
	err := eng.ExecuteRun(runCtx1, "run-preempt-verify")
	if err == nil || !strings.Contains(err.Error(), ErrPreempted.Error()) {
		t.Fatalf("first ExecuteRun error = %v, want ErrPreempted", err)
	}
	if plannerCalls != 1 || coderCalls != 1 {
		t.Fatalf("after first run: plannerCalls=%d coderCalls=%d, want 1, 1", plannerCalls, coderCalls)
	}

	// Second execution: must skip BOTH completed spec AND completed build, resuming directly at verify.
	if err := eng.ExecuteRun(context.Background(), "run-preempt-verify"); err != nil {
		t.Fatalf("resumed ExecuteRun error = %v", err)
	}
	if plannerCalls != 1 {
		t.Fatalf("plannerCalls after resume = %d, want 1 (spec must be skipped)", plannerCalls)
	}
	if coderCalls != 1 {
		t.Fatalf("coderCalls after resume = %d, want 1 (completed build must be skipped despite preempted verify)", coderCalls)
	}
	got, err := st.GetRun(context.Background(), "run-preempt-verify")
	if err != nil {
		t.Fatalf("GetRun error = %v", err)
	}
	if got.Status != "merged" {
		t.Fatalf("final status = %q, want merged", got.Status)
	}
}

func TestEngine_PreemptionDuringRound2SkipsFailedRound1AndEnforcesBudget(t *testing.T) {
	st := openTestStore(t)
	cfg := testConfig()
	cfg.Crew.MaxRoundsPerTier = 2
	artDir := t.TempDir()

	runCtx1, cancel1 := context.WithCancelCause(context.Background())

	type coderAttempt struct {
		model        string
		round        int
		priorFailure string
	}
	var attempts []coderAttempt
	preemptedOnce := false

	sb := &fakeSandboxRunner{
		wsBase: t.TempDir(),
		onRunInSandbox: func(ctx context.Context, _ sandbox.ExecRequest, callIndex int) (sandbox.ExecResult, error) {
			// Call 1 = spec, Call 2 = tier0 round1 build, Call 3 = tier0 round2 build (preempt here!).
			if !preemptedOnce && callIndex == 3 {
				preemptedOnce = true
				cancel1(fmt.Errorf("%w: CI job started during round 2", ErrPreempted))
				return sandbox.ExecResult{}, ctx.Err()
			}
			return sandbox.ExecResult{
				ExitCode: 0,
				Stdout:   `{"result":"ok","usage":{"input_tokens":50,"output_tokens":20}}`,
			}, nil
		},
		onRunVerify: func(_ context.Context, _, _ string, verify config.VerifyConfig, callIndex int) (sandbox.VerifyReport, error) {
			return sandbox.VerifyReport{
				Passed:      false,
				FailedCheck: "test",
				Checks: []sandbox.CheckResult{
					{Name: "test", Command: verify.Test, Passed: false, ExitCode: 1, Output: fmt.Sprintf("FAIL: round %d broken", callIndex)},
				},
			}, nil
		},
	}

	plugins := &fakePluginCaller{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			switch pluginName {
			case "planner":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "plan"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "spec", SpecMarkdown: "# Spec"}, nil
			case "coder":
				if params["mode"] == "prepare" {
					model, _ := params["model"].(string)
					roundF, _ := params["round"].(float64)
					pf, _ := params["prior_failure"].(string)
					attempts = append(attempts, coderAttempt{
						model:        model,
						round:        int(roundF),
						priorFailure: pf,
					})
					return pluginhost.AgentRunResult{Status: "done", Prompt: "code"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "attempted fix"}, nil
			case "github":
				if method == pluginhost.MethodSinkPostComment {
					return PostCommentResult{CommentID: 44}, nil
				}
			}
			return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
		},
	}

	seedRun(t, st, store.Run{
		ID:          "run-preempt-r2",
		IssueNumber: 82,
		IssueTitle:  "Round 2 preemption budget check",
		IssueURL:    "https://github.com/acme/demo/issues/82",
		Branch:      "factory/issue-82",
		Status:      "queued",
		CurrentStep: "spec",
	})

	eng := NewEngine(EngineDeps{
		Config:      cfg,
		Store:       st,
		Sandbox:     sb,
		Plugins:     plugins,
		Harnesses:   harness.NewDefaultRegistry(),
		ArtifactDir: artDir,
	})

	// Run 1: tier 0 round 1 fails verify; tier 0 round 2 build gets preempted.
	if err := eng.ExecuteRun(runCtx1, "run-preempt-r2"); err == nil || !strings.Contains(err.Error(), ErrPreempted.Error()) {
		t.Fatalf("first ExecuteRun error = %v, want ErrPreempted", err)
	}
	if len(attempts) != 2 || attempts[0].round != 1 || attempts[1].round != 2 {
		t.Fatalf("attempts before resume = %+v, want rounds [1, 2]", attempts)
	}

	// Run 2 (resume): MUST skip already-failed round 1, resume at round 2 with round 1's priorFailure,
	// fail round 2, then escalate to tier 1 (rounds 1 & 2) and stop cleanly with status="failed".
	if err := eng.ExecuteRun(context.Background(), "run-preempt-r2"); err != nil {
		t.Fatalf("resumed ExecuteRun error = %v", err)
	}

	// Resumed attempts should be: tier0 round 2 (retrying preempted round 2), tier1 round 1, tier1 round 2.
	resumed := attempts[2:]
	if len(resumed) != 3 {
		t.Fatalf("resumed attempts = %+v, want 3 (tier0 r2, tier1 r1, tier1 r2)", resumed)
	}
	if resumed[0].model != "claude-sonnet-4-6" || resumed[0].round != 2 {
		t.Fatalf("first resumed attempt = %+v, want tier0 round 2", resumed[0])
	}
	if !strings.Contains(resumed[0].priorFailure, "FAIL: round 1 broken") {
		t.Fatalf("resumed round 2 priorFailure = %q, want round 1 verify failure restored", resumed[0].priorFailure)
	}
	if resumed[1].model != "claude-opus-4-6" || resumed[1].round != 1 || resumed[2].model != "claude-opus-4-6" || resumed[2].round != 2 {
		t.Fatalf("tier 1 attempts = %+v, want opus rounds 1 and 2", resumed[1:])
	}

	got, err := st.GetRun(context.Background(), "run-preempt-r2")
	if err != nil {
		t.Fatalf("GetRun error = %v", err)
	}
	if got.Status != "failed" || got.CurrentTier != 1 {
		t.Fatalf("final run = (status=%q, tier=%d), want (failed, 1)", got.Status, got.CurrentTier)
	}
}

func TestEngine_ReleasePluginStatusAndRiskFlagHonored(t *testing.T) {
	t.Run("release failed stops before push and PR", func(t *testing.T) {
		ctx := context.Background()
		st := openTestStore(t)
		cfg := testConfig()
		sb := &fakeSandboxRunner{wsBase: t.TempDir()}

		plugins := &fakePluginCaller{
			handler: func(pluginName, method string, params map[string]any) (any, error) {
				switch pluginName {
				case "planner":
					if params["mode"] == "prepare" {
						return pluginhost.AgentRunResult{Status: "done", Prompt: "plan"}, nil
					}
					return pluginhost.AgentRunResult{Status: "done", SpecMarkdown: "# Spec"}, nil
				case "coder":
					if params["mode"] == "prepare" {
						return pluginhost.AgentRunResult{Status: "done", Prompt: "code"}, nil
					}
					return pluginhost.AgentRunResult{Status: "done", Summary: "coded"}, nil
				case "reviewer":
					if params["mode"] == "prepare" {
						return pluginhost.AgentRunResult{Status: "done", Prompt: "review"}, nil
					}
					return pluginhost.AgentRunResult{Status: "done", Summary: "ok"}, nil
				case "release":
					return pluginhost.AgentRunResult{
						Status:  "failed",
						Summary: "missing required changelog entry",
					}, nil
				case "github":
					if method == pluginhost.MethodSinkPostComment {
						return PostCommentResult{CommentID: 1}, nil
					}
				}
				return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
			},
		}

		seedRun(t, st, store.Run{
			ID: "run-rel-fail", IssueNumber: 83, IssueTitle: "Release fail",
			IssueURL: "https://github.com/acme/demo/issues/83", Branch: "factory/issue-83",
			Status: "queued", CurrentStep: "spec",
		})
		eng := NewEngine(EngineDeps{Config: cfg, Store: st, Sandbox: sb, Plugins: plugins, ArtifactDir: t.TempDir()})
		if err := eng.ExecuteRun(ctx, "run-rel-fail"); err != nil {
			t.Fatalf("ExecuteRun error = %v", err)
		}
		got, _ := st.GetRun(ctx, "run-rel-fail")
		if got.Status != "failed" {
			t.Fatalf("status = %q, want failed", got.Status)
		}
		if len(sb.pushCalls) != 0 {
			t.Fatalf("PushBranch must NOT be called on release failure, got %v", sb.pushCalls)
		}
		if len(plugins.callsFor("github", MethodGitHubOpenPR)) != 0 || len(plugins.callsFor("github", MethodGitHubMergePR)) != 0 {
			t.Fatal("open_pr/merge_pr must NOT be called when release fails")
		}
	})

	t.Run("release risk_flag escalates to high and holds for human", func(t *testing.T) {
		ctx := context.Background()
		st := openTestStore(t)
		cfg := testConfig()
		sb := &fakeSandboxRunner{wsBase: t.TempDir()}

		plugins := &fakePluginCaller{
			handler: func(pluginName, method string, params map[string]any) (any, error) {
				switch pluginName {
				case "planner":
					if params["mode"] == "prepare" {
						return pluginhost.AgentRunResult{Status: "done", Prompt: "plan"}, nil
					}
					return pluginhost.AgentRunResult{Status: "done", SpecMarkdown: "# Spec"}, nil
				case "coder":
					if params["mode"] == "prepare" {
						return pluginhost.AgentRunResult{Status: "done", Prompt: "code"}, nil
					}
					return pluginhost.AgentRunResult{Status: "done", Summary: "coded"}, nil
				case "reviewer":
					if params["mode"] == "prepare" {
						return pluginhost.AgentRunResult{Status: "done", Prompt: "review"}, nil
					}
					return pluginhost.AgentRunResult{Status: "done", Summary: "ok"}, nil
				case "release":
					return pluginhost.AgentRunResult{
						Status:     "done",
						PRTitle:    "Flagged by release (#84)",
						PRBody:     "Closes #84",
						RiskFlag:   true,
						RiskReason: "release gate flagged external API contract change",
					}, nil
				case "github":
					switch method {
					case MethodGitHubOpenPR:
						return OpenPRResult{PRNumber: 840, URL: "https://github.com/acme/demo/pull/840"}, nil
					case MethodGitHubAddLabel:
						return AddLabelResult{OK: true}, nil
					case pluginhost.MethodSinkPostComment:
						return PostCommentResult{CommentID: 2}, nil
					case MethodGitHubMergePR:
						return nil, fmt.Errorf("merge_pr must NOT be called when release flags risk")
					}
				}
				return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
			},
		}

		seedRun(t, st, store.Run{
			ID: "run-rel-risk", IssueNumber: 84, IssueTitle: "Release risk flag",
			IssueURL: "https://github.com/acme/demo/issues/84", Branch: "factory/issue-84",
			Status: "queued", CurrentStep: "spec",
		})
		eng := NewEngine(EngineDeps{Config: cfg, Store: st, Sandbox: sb, Plugins: plugins, ArtifactDir: t.TempDir()})
		if err := eng.ExecuteRun(ctx, "run-rel-risk"); err != nil {
			t.Fatalf("ExecuteRun error = %v", err)
		}
		got, _ := st.GetRun(ctx, "run-rel-risk")
		if got.Status != "held_for_human" || got.RiskLevel != "high" {
			t.Fatalf("run = (status=%q, risk=%q), want (held_for_human, high)", got.Status, got.RiskLevel)
		}
		if len(plugins.callsFor("github", MethodGitHubMergePR)) != 0 {
			t.Fatal("merge_pr must NOT be called when release flags risk")
		}
	})
}

func TestEngine_UnmergedPRHoldsForHumanInsteadOfMarkingMerged(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := testConfig()
	sb := &fakeSandboxRunner{wsBase: t.TempDir()}

	plugins := &fakePluginCaller{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			switch pluginName {
			case "planner":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "plan"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", SpecMarkdown: "# Spec"}, nil
			case "coder":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "code"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "coded"}, nil
			case "reviewer":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "review"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "ok"}, nil
			case "release":
				return pluginhost.AgentRunResult{
					Status:          "done",
					PRTitle:         "Unmerged PR (#85)",
					PRBody:          "Closes #85",
					ShouldAutoMerge: true,
				}, nil
			case "github":
				switch method {
				case MethodGitHubOpenPR:
					return OpenPRResult{PRNumber: 850, URL: "https://github.com/acme/demo/pull/850"}, nil
				case MethodGitHubMergePR:
					return MergePRResult{Merged: false, SHA: ""}, nil
				case MethodGitHubAddLabel:
					return AddLabelResult{OK: true}, nil
				case pluginhost.MethodSinkPostComment:
					return PostCommentResult{CommentID: 3}, nil
				}
			}
			return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
		},
	}

	seedRun(t, st, store.Run{
		ID: "run-unmerged", IssueNumber: 85, IssueTitle: "Unmerged PR",
		IssueURL: "https://github.com/acme/demo/issues/85", Branch: "factory/issue-85",
		Status: "queued", CurrentStep: "spec",
	})
	eng := NewEngine(EngineDeps{Config: cfg, Store: st, Sandbox: sb, Plugins: plugins, ArtifactDir: t.TempDir()})
	if err := eng.ExecuteRun(ctx, "run-unmerged"); err != nil {
		t.Fatalf("ExecuteRun error = %v", err)
	}
	got, _ := st.GetRun(ctx, "run-unmerged")
	if got.Status != "held_for_human" {
		t.Fatalf("status = %q, want held_for_human when merge_pr returns merged=false", got.Status)
	}
	if len(plugins.callsFor("github", MethodGitHubAddLabel)) != 1 {
		t.Fatalf("expected risky_label added when auto-merge returns merged=false")
	}
	if len(plugins.callsFor("github", pluginhost.MethodSinkPostComment)) != 1 {
		t.Fatalf("expected hold comment posted when auto-merge returns merged=false")
	}
}

func TestEngine_ContextCancelDuringStepPersistenceTransitionsCleanly(t *testing.T) {
	st := openTestStore(t)
	cfg := testConfig()
	sb := &fakeSandboxRunner{wsBase: t.TempDir()}

	runCtx, cancelCause := context.WithCancelCause(context.Background())

	plugins := &fakePluginCaller{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			switch pluginName {
			case "planner":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "plan"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", SpecMarkdown: "# Spec"}, nil
			case "coder":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "code"}, nil
				}
				// Cancel ctx right before Engine persists the completed build step to SQLite!
				cancelCause(fmt.Errorf("%w: preempted during step save", ErrPreempted))
				return pluginhost.AgentRunResult{Status: "done", Summary: "coded"}, nil
			}
			return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
		},
	}

	seedRun(t, st, store.Run{
		ID: "run-persist-cancel", IssueNumber: 86, IssueTitle: "Cancel during SQLite write",
		IssueURL: "https://github.com/acme/demo/issues/86", Branch: "factory/issue-86",
		Status: "queued", CurrentStep: "spec",
	})
	eng := NewEngine(EngineDeps{Config: cfg, Store: st, Sandbox: sb, Plugins: plugins, ArtifactDir: t.TempDir()})
	err := eng.ExecuteRun(runCtx, "run-persist-cancel")
	if err == nil || !strings.Contains(err.Error(), ErrPreempted.Error()) {
		t.Fatalf("ExecuteRun error = %v, want ErrPreempted (not raw context.Canceled)", err)
	}
	got, err := st.GetRun(context.Background(), "run-persist-cancel")
	if err != nil {
		t.Fatalf("GetRun error = %v", err)
	}
	if got.Status != "preempted" {
		t.Fatalf("run.Status = %q, want preempted (must not strand in running)", got.Status)
	}
	if sb.cleanupCount() != 1 {
		t.Fatalf("cleanupCount = %d, want 1", sb.cleanupCount())
	}
}
