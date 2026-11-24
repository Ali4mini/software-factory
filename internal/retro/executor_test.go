package retro_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/retro"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/store"
)

type mockClassifier struct {
	proposals []pluginhost.RetroProposal
	err       error
	calls     []retro.ClassifyRequest
}

func (m *mockClassifier) Classify(_ context.Context, req retro.ClassifyRequest) ([]pluginhost.RetroProposal, error) {
	m.calls = append(m.calls, req)
	if m.err != nil {
		return nil, m.err
	}
	return m.proposals, nil
}

type mockRepoActions struct {
	openPRCalls      []retro.OpenPRInput
	addLabelCalls    []addLabelCall
	createIssueCalls []retro.CreateIssueInput
	nextPRNum        int
	nextIssueNum     int
}

type addLabelCall struct {
	Repo      string
	IssueOrPR int
	Labels    []string
}

func (m *mockRepoActions) OpenPR(_ context.Context, in retro.OpenPRInput) (retro.OpenPROutput, error) {
	m.openPRCalls = append(m.openPRCalls, in)
	m.nextPRNum++
	return retro.OpenPROutput{
		PRNumber: m.nextPRNum,
		URL:      fmt.Sprintf("https://github.com/%s/pull/%d", in.Repo, m.nextPRNum),
	}, nil
}

func (m *mockRepoActions) AddLabels(_ context.Context, repo string, issueOrPR int, labels []string) error {
	m.addLabelCalls = append(m.addLabelCalls, addLabelCall{Repo: repo, IssueOrPR: issueOrPR, Labels: labels})
	return nil
}

func (m *mockRepoActions) CreateIssue(_ context.Context, in retro.CreateIssueInput) (retro.CreateIssueOutput, error) {
	m.createIssueCalls = append(m.createIssueCalls, in)
	m.nextIssueNum++
	return retro.CreateIssueOutput{
		IssueNumber: m.nextIssueNum,
		URL:         fmt.Sprintf("https://github.com/%s/issues/%d", in.Repo, m.nextIssueNum),
	}, nil
}

type mockVerifyRunner struct {
	report sandbox.VerifyReport
	err    error
	calls  int
}

func (m *mockVerifyRunner) RunVerify(_ context.Context, _, _ string, _ config.VerifyConfig) (sandbox.VerifyReport, error) {
	m.calls++
	return m.report, m.err
}

type mockWorkspaceManager struct {
	rootDir     string
	prepCalls   []string
	pushCalls   []string
	cleanupRuns []string
	setupHook   func(runID, dir string) error
}

func (m *mockWorkspaceManager) PrepareWorkspace(_ context.Context, runID, _, _, branch, _ string) (string, error) {
	m.prepCalls = append(m.prepCalls, branch)
	dir := filepath.Join(m.rootDir, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if m.setupHook != nil {
		if err := m.setupHook(runID, dir); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func (m *mockWorkspaceManager) PushBranch(_ context.Context, _, branch, _ string) error {
	m.pushCalls = append(m.pushCalls, branch)
	return nil
}

func (m *mockWorkspaceManager) CleanupRun(_ context.Context, runID string) error {
	m.cleanupRuns = append(m.cleanupRuns, runID)
	return nil
}

func testRetroConfig() *config.Config {
	return &config.Config{
		APIVersion: "v1",
		Project: config.ProjectConfig{
			Name:          "pilot-app",
			Repo:          "Ali4mini/pilot-app",
			DefaultBranch: "main",
			BranchPrefix:  "factory/",
			RiskyLabel:    "risky",
		},
		Verify: config.VerifyConfig{
			Test: "go test ./...",
			Lint: "golangci-lint run",
		},
		Retro: config.RetroConfig{
			Enabled:        true,
			Plugin:         "builtin/retro",
			Harness:        "claude-code",
			Model:          "claude-sonnet-4-6",
			MaxPRsPerWeek:  3,
			MinOccurrences: 3,
			CoreRepo:       "Ali4mini/software-factory",
		},
	}
}

func seedRecurringFailureCluster(t *testing.T, st *store.Store, prefix string, startIssue int, failureReason string, count int, ts time.Time) string {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < count; i++ {
		runID := fmt.Sprintf("run-%s-%d", prefix, i)
		seedRun(t, st, runID, startIssue+i, "failed", ts)
		if err := st.SaveStep(ctx, store.Step{
			ID:          fmt.Sprintf("step-%s-%d", prefix, i),
			RunID:       runID,
			StepName:    "verify",
			Status:      "failed",
			StartedAt:   ts,
			FinishedAt:  ptrTime(ts),
			SummaryJSON: fmt.Sprintf(`{"failed_check":"lint","failure_reason":%q}`, failureReason),
		}); err != nil {
			t.Fatalf("SaveStep failed: %v", err)
		}
	}
	clusters, err := retro.Analyze(ctx, st, 7*24*time.Hour, count)
	if err != nil {
		t.Fatalf("Analyze failed: %v", err)
	}
	for _, c := range clusters {
		if strings.Contains(c.Signature, failureReason) {
			return c.PatternHash
		}
	}
	t.Fatalf("failed to find cluster for %q in %+v", failureReason, clusters)
	return ""
}

func hasEventType(events []store.Event, eventType string) (store.Event, bool) {
	for _, ev := range events {
		if ev.EventType == eventType {
			return ev, true
		}
	}
	return store.Event{}, false
}

func TestExecutor_ProjectPROpenedNeverAutoMergedAndPassesVerify(t *testing.T) {
	t.Parallel()

	t.Run("non-protected file still forces AutoMerge=false, risk_level=high, and risky_label", func(t *testing.T) {
		ctx := context.Background()
		st := openRetroTestStore(t)
		now := time.Now().UTC()
		hash := seedRecurringFailureCluster(t, st, "lint-helper", 100, "missing helper check", 3, now.Add(-time.Hour))

		classifier := &mockClassifier{
			proposals: []pluginhost.RetroProposal{
				{
					PatternHash: hash,
					ActionType:  "project_pr",
					Title:       "Add deterministic helper check",
					Body:        "Adds helper check in test helper file.",
					TargetRepo:  "Ali4mini/pilot-app",
					Files: []pluginhost.RetroFileChange{
						{Path: "internal/helpers/check.go", Content: "package helpers\n"},
					},
					Summary: "Add deterministic helper check",
				},
			},
		}
		repo := &mockRepoActions{}
		verify := &mockVerifyRunner{
			report: sandbox.VerifyReport{
				Passed: true,
				Checks: []sandbox.CheckResult{{Name: "test", Passed: true}, {Name: "lint", Passed: true}},
			},
		}
		ws := &mockWorkspaceManager{rootDir: t.TempDir()}

		exec := retro.NewExecutor(retro.ExecutorDeps{
			Store:      st,
			Config:     testRetroConfig(),
			Classifier: classifier,
			Repo:       repo,
			Verify:     verify,
			Workspace:  ws,
		})

		summary, err := exec.RunRetro(ctx, "alireza", "apply")
		if err != nil {
			t.Fatalf("RunRetro() error = %v", err)
		}
		if summary.PRsOpened != 1 {
			t.Fatalf("PRsOpened = %d, want 1", summary.PRsOpened)
		}
		if verify.calls != 1 {
			t.Fatalf("verify.calls = %d, want 1", verify.calls)
		}
		if len(ws.pushCalls) != 1 {
			t.Fatalf("pushCalls = %d, want 1", len(ws.pushCalls))
		}
		if len(repo.openPRCalls) != 1 {
			t.Fatalf("openPRCalls = %d, want 1", len(repo.openPRCalls))
		}
		prIn := repo.openPRCalls[0]
		if prIn.AutoMerge {
			t.Fatalf("OpenPRInput.AutoMerge = true, MUST ALWAYS be false for retro PRs")
		}
		if prIn.RiskLevel != "high" {
			t.Fatalf("OpenPRInput.RiskLevel = %q, want high", prIn.RiskLevel)
		}
		if prIn.Repo != "Ali4mini/pilot-app" {
			t.Fatalf("OpenPRInput.Repo = %q, want Ali4mini/pilot-app", prIn.Repo)
		}
		if len(repo.addLabelCalls) != 1 || len(repo.addLabelCalls[0].Labels) == 0 || repo.addLabelCalls[0].Labels[0] != "risky" {
			t.Fatalf("addLabelCalls = %+v, want label risky", repo.addLabelCalls)
		}
		if len(ws.cleanupRuns) != 1 {
			t.Fatalf("cleanupRuns = %d, want 1", len(ws.cleanupRuns))
		}

		acted, err := st.HasRetroAction(ctx, hash)
		if err != nil || !acted {
			t.Fatalf("HasRetroAction(%s) = (%v, %v), want (true, nil)", hash, acted, err)
		}
		events, err := st.ListEvents(ctx, "", 0)
		if err != nil {
			t.Fatalf("ListEvents failed: %v", err)
		}
		if ev, ok := hasEventType(events, "retro_run_started"); !ok || ev.ActorID != "alireza" {
			t.Fatalf("missing or wrong actor retro_run_started event: %+v", events)
		}
		if _, ok := hasEventType(events, "retro_pr_opened"); !ok {
			t.Fatalf("missing retro_pr_opened event: %+v", events)
		}
		if ev, ok := hasEventType(events, "retro_run_finished"); !ok || ev.ActorID != "alireza" {
			t.Fatalf("missing or wrong actor retro_run_finished event: %+v", events)
		}
	})

	t.Run("verify failure aborts PR creation and never pushes unverified code", func(t *testing.T) {
		ctx := context.Background()
		st := openRetroTestStore(t)
		now := time.Now().UTC()
		hash := seedRecurringFailureCluster(t, st, "verify-fail", 200, "broken lint config", 3, now.Add(-time.Hour))

		classifier := &mockClassifier{
			proposals: []pluginhost.RetroProposal{
				{
					PatternHash: hash,
					ActionType:  "project_pr",
					Title:       "Broken config fix",
					Body:        "Introduces syntax error in factory.yaml",
					TargetRepo:  "Ali4mini/pilot-app",
					Files: []pluginhost.RetroFileChange{
						{Path: "factory.yaml", Content: "invalid: [yaml"},
					},
				},
			},
		}
		repo := &mockRepoActions{}
		verify := &mockVerifyRunner{
			report: sandbox.VerifyReport{
				Passed:      false,
				FailedCheck: "lint",
				Checks:      []sandbox.CheckResult{{Name: "lint", Passed: false, ExitCode: 1, Output: "syntax error"}},
			},
		}
		ws := &mockWorkspaceManager{rootDir: t.TempDir()}

		exec := retro.NewExecutor(retro.ExecutorDeps{
			Store:      st,
			Config:     testRetroConfig(),
			Classifier: classifier,
			Repo:       repo,
			Verify:     verify,
			Workspace:  ws,
		})

		summary, err := exec.RunRetro(ctx, "alireza", "apply")
		if err != nil {
			t.Fatalf("RunRetro() error = %v", err)
		}
		if summary.PRsOpened != 0 || summary.VerifyFailures != 1 {
			t.Fatalf("summary = %+v, want PRsOpened=0 VerifyFailures=1", summary)
		}
		if len(ws.pushCalls) != 0 {
			t.Fatalf("PushBranch MUST NOT be called on verify failure, got %v", ws.pushCalls)
		}
		if len(repo.openPRCalls) != 0 {
			t.Fatalf("OpenPR MUST NOT be called on verify failure, got %+v", repo.openPRCalls)
		}
		if len(ws.cleanupRuns) != 1 {
			t.Fatalf("CleanupRun must still run after verify failure")
		}
		prCount, err := st.CountRetroPRsSince(ctx, now.Add(-7*24*time.Hour))
		if err != nil || prCount != 0 {
			t.Fatalf("CountRetroPRsSince = (%d, %v), want (0, nil)", prCount, err)
		}
		events, _ := st.ListEvents(ctx, "", 0)
		if _, ok := hasEventType(events, "retro_pr_verify_failed"); !ok {
			t.Fatalf("expected retro_pr_verify_failed event, got %+v", events)
		}
	})
}

func TestExecutor_CoreBugFilesIssueOnlyNeverPR(t *testing.T) {
	t.Parallel()

	t.Run("LLM emits core_issue -> creates issue on core_repo only", func(t *testing.T) {
		ctx := context.Background()
		st := openRetroTestStore(t)
		now := time.Now().UTC()
		hash := seedRecurringFailureCluster(t, st, "core-bug-1", 300, "core plugin host crash", 3, now.Add(-time.Hour))

		classifier := &mockClassifier{
			proposals: []pluginhost.RetroProposal{
				{
					PatternHash: hash,
					ActionType:  "core_issue",
					Title:       "Core plugin host panics on empty stderr",
					Body:        "Observed across 3 runs.",
					TargetRepo:  "Ali4mini/software-factory",
				},
			},
		}
		repo := &mockRepoActions{}
		verify := &mockVerifyRunner{}
		ws := &mockWorkspaceManager{rootDir: t.TempDir()}

		exec := retro.NewExecutor(retro.ExecutorDeps{
			Store:      st,
			Config:     testRetroConfig(),
			Classifier: classifier,
			Repo:       repo,
			Verify:     verify,
			Workspace:  ws,
		})

		summary, err := exec.RunRetro(ctx, "scheduler", "apply")
		if err != nil {
			t.Fatalf("RunRetro() error = %v", err)
		}
		if summary.CoreIssuesFiled != 1 || summary.PRsOpened != 0 {
			t.Fatalf("summary = %+v, want CoreIssuesFiled=1 PRsOpened=0", summary)
		}
		if len(ws.prepCalls) != 0 || len(ws.pushCalls) != 0 || len(repo.openPRCalls) != 0 || verify.calls != 0 {
			t.Fatalf("core_issue must NEVER prepare workspace, verify, push, or open PR")
		}
		if len(repo.createIssueCalls) != 1 || repo.createIssueCalls[0].Repo != "Ali4mini/software-factory" {
			t.Fatalf("createIssueCalls = %+v, want repo Ali4mini/software-factory", repo.createIssueCalls)
		}
		actions, err := st.ListRetroActions(ctx, 10)
		if err != nil || len(actions) != 1 || actions[0].ActionType != store.RetroActionCoreIssue {
			t.Fatalf("actions = %+v, err=%v", actions, err)
		}
		events, _ := st.ListEvents(ctx, "", 0)
		if _, ok := hasEventType(events, "retro_core_issue_filed"); !ok {
			t.Fatalf("missing retro_core_issue_filed event")
		}
	})

	t.Run("LLM hallucinates project_pr targeting core_repo with diff -> forced to core_issue only", func(t *testing.T) {
		ctx := context.Background()
		st := openRetroTestStore(t)
		now := time.Now().UTC()
		hash := seedRecurringFailureCluster(t, st, "core-hallucinate", 400, "core sandbox timeout leak", 3, now.Add(-time.Hour))

		classifier := &mockClassifier{
			proposals: []pluginhost.RetroProposal{
				{
					PatternHash: hash,
					ActionType:  "project_pr", // hallucinated PR!
					Title:       "Patch shared core sandbox runner",
					Body:        "Proposed fix in core repo",
					TargetRepo:  "Ali4mini/software-factory", // matches retro.core_repo!
					Files: []pluginhost.RetroFileChange{
						{Path: "internal/sandbox/docker.go", Content: "package sandbox\n"},
					},
					Patch: "diff --git a/internal/sandbox/docker.go b/internal/sandbox/docker.go\n",
				},
			},
		}
		repo := &mockRepoActions{}
		verify := &mockVerifyRunner{}
		ws := &mockWorkspaceManager{rootDir: t.TempDir()}

		exec := retro.NewExecutor(retro.ExecutorDeps{
			Store:      st,
			Config:     testRetroConfig(),
			Classifier: classifier,
			Repo:       repo,
			Verify:     verify,
			Workspace:  ws,
		})

		summary, err := exec.RunRetro(ctx, "alireza", "apply")
		if err != nil {
			t.Fatalf("RunRetro() error = %v", err)
		}
		if summary.CoreIssuesFiled != 1 || summary.PRsOpened != 0 {
			t.Fatalf("summary = %+v, want CoreIssuesFiled=1 PRsOpened=0", summary)
		}
		if len(ws.prepCalls) != 0 || len(ws.pushCalls) != 0 || len(repo.openPRCalls) != 0 || verify.calls != 0 {
			t.Fatalf("hallucinated core PR must NEVER prepare workspace, verify, push, or open PR")
		}
		if len(repo.createIssueCalls) != 1 || repo.createIssueCalls[0].Repo != "Ali4mini/software-factory" {
			t.Fatalf("createIssueCalls = %+v, want core_repo CreateIssue", repo.createIssueCalls)
		}
		actions, _ := st.ListRetroActions(ctx, 10)
		if len(actions) != 1 || actions[0].ActionType != store.RetroActionCoreIssue {
			t.Fatalf("retro_actions = %+v, want core_issue", actions)
		}
		events, _ := st.ListEvents(ctx, "", 0)
		if _, ok := hasEventType(events, "retro_core_issue_filed"); !ok {
			t.Fatalf("missing retro_core_issue_filed event")
		}
	})
}

func TestExecutor_WeeklyPRCapDowngradesOverflowAndEmitsEvent(t *testing.T) {
	t.Parallel()

	t.Run("mid-batch cap reached downgrades overflow project_pr to project_issue and continues core_issue", func(t *testing.T) {
		ctx := context.Background()
		st := openRetroTestStore(t)
		now := time.Now().UTC()

		// 1 PR already used in the last 7 days; cap = 2 => only 1 more PR allowed.
		if err := st.RecordRetroAction(ctx, store.RetroAction{
			PatternHash: "prior-pr-hash",
			Occurrences: 3,
			ActionType:  store.RetroActionProjectPR,
			TargetURL:   "https://github.com/Ali4mini/pilot-app/pull/1",
			CreatedAt:   now.Add(-24 * time.Hour),
		}); err != nil {
			t.Fatalf("RecordRetroAction(prior) failed: %v", err)
		}

		h1 := seedRecurringFailureCluster(t, st, "cap-1", 500, "cap failure one", 3, now.Add(-2*time.Hour))
		h2 := seedRecurringFailureCluster(t, st, "cap-2", 510, "cap failure two", 3, now.Add(-2*time.Hour))
		h3 := seedRecurringFailureCluster(t, st, "cap-3", 520, "cap core failure three", 3, now.Add(-2*time.Hour))

		cfg := testRetroConfig()
		cfg.Retro.MaxPRsPerWeek = 2

		classifier := &mockClassifier{
			proposals: []pluginhost.RetroProposal{
				{
					PatternHash: h1,
					ActionType:  "project_pr",
					Title:       "Fix failure one",
					Body:        "First PR within cap",
					TargetRepo:  "Ali4mini/pilot-app",
					Files:       []pluginhost.RetroFileChange{{Path: "rules.md", Content: "rule 1\n"}},
				},
				{
					PatternHash: h2,
					ActionType:  "project_pr",
					Title:       "Fix failure two",
					Body:        "Second PR exceeds weekly cap",
					TargetRepo:  "Ali4mini/pilot-app",
					Files:       []pluginhost.RetroFileChange{{Path: "rules.md", Content: "rule 2\n"}},
				},
				{
					PatternHash: h3,
					ActionType:  "core_issue",
					Title:       "Core failure three",
					Body:        "Should still be filed after PR cap hit",
					TargetRepo:  "Ali4mini/software-factory",
				},
			},
		}
		repo := &mockRepoActions{}
		verify := &mockVerifyRunner{report: sandbox.VerifyReport{Passed: true}}
		ws := &mockWorkspaceManager{rootDir: t.TempDir()}

		exec := retro.NewExecutor(retro.ExecutorDeps{
			Store:      st,
			Config:     cfg,
			Classifier: classifier,
			Repo:       repo,
			Verify:     verify,
			Workspace:  ws,
		})

		summary, err := exec.RunRetro(ctx, "scheduler", "apply")
		if err != nil {
			t.Fatalf("RunRetro() error = %v", err)
		}
		if summary.PRsOpened != 1 || summary.DowngradedToIssue != 1 || summary.ProjectIssuesFiled != 1 || summary.CoreIssuesFiled != 1 {
			t.Fatalf("unexpected summary: %+v", summary)
		}
		if len(repo.openPRCalls) != 1 {
			t.Fatalf("openPRCalls = %d, want 1", len(repo.openPRCalls))
		}
		if len(repo.createIssueCalls) != 2 {
			t.Fatalf("createIssueCalls = %d, want 2 (1 downgraded project_issue + 1 core_issue)", len(repo.createIssueCalls))
		}
		if repo.createIssueCalls[0].Repo != "Ali4mini/pilot-app" {
			t.Errorf("downgraded issue repo = %q, want Ali4mini/pilot-app", repo.createIssueCalls[0].Repo)
		}
		if repo.createIssueCalls[1].Repo != "Ali4mini/software-factory" {
			t.Errorf("core issue repo = %q, want Ali4mini/software-factory", repo.createIssueCalls[1].Repo)
		}

		events, _ := st.ListEvents(ctx, "", 0)
		if _, ok := hasEventType(events, "retro_cap_reached"); !ok {
			t.Fatalf("missing retro_cap_reached event: %+v", events)
		}
	})

	t.Run("runtime knob retro_max_prs_per_week overrides config cap", func(t *testing.T) {
		ctx := context.Background()
		st := openRetroTestStore(t)
		now := time.Now().UTC()

		// 1 PR already used; config says 3, but runtime knob overrides to 1.
		if err := st.RecordRetroAction(ctx, store.RetroAction{
			PatternHash: "prior-knob-pr",
			Occurrences: 3,
			ActionType:  store.RetroActionProjectPR,
			TargetURL:   "https://github.com/Ali4mini/pilot-app/pull/9",
			CreatedAt:   now.Add(-48 * time.Hour),
		}); err != nil {
			t.Fatalf("RecordRetroAction failed: %v", err)
		}
		if err := st.SetKnob(ctx, store.Knob{
			Key:       "retro_max_prs_per_week",
			Value:     "1",
			UpdatedBy: "alireza",
		}); err != nil {
			t.Fatalf("SetKnob failed: %v", err)
		}

		h1 := seedRecurringFailureCluster(t, st, "knob-1", 600, "knob failure", 3, now.Add(-time.Hour))
		cfg := testRetroConfig()
		cfg.Retro.MaxPRsPerWeek = 3

		classifier := &mockClassifier{
			proposals: []pluginhost.RetroProposal{
				{
					PatternHash: h1,
					ActionType:  "project_pr",
					Title:       "Fix knob failure",
					Body:        "Should be downgraded by runtime knob cap=1",
					TargetRepo:  "Ali4mini/pilot-app",
					Files:       []pluginhost.RetroFileChange{{Path: "verify.sh", Content: "#!/bin/sh\n"}},
				},
			},
		}
		repo := &mockRepoActions{}
		verify := &mockVerifyRunner{report: sandbox.VerifyReport{Passed: true}}
		ws := &mockWorkspaceManager{rootDir: t.TempDir()}

		exec := retro.NewExecutor(retro.ExecutorDeps{
			Store:      st,
			Config:     cfg,
			Classifier: classifier,
			Repo:       repo,
			Verify:     verify,
			Workspace:  ws,
		})

		summary, err := exec.RunRetro(ctx, "alireza", "apply")
		if err != nil {
			t.Fatalf("RunRetro() error = %v", err)
		}
		if summary.WeeklyPRCap != 1 || summary.PRsOpened != 0 || summary.DowngradedToIssue != 1 {
			t.Fatalf("summary = %+v, want WeeklyPRCap=1 PRsOpened=0 DowngradedToIssue=1", summary)
		}
		if len(repo.openPRCalls) != 0 {
			t.Fatalf("expected 0 PRs opened under knob cap=1, got %d", len(repo.openPRCalls))
		}
		if len(repo.createIssueCalls) != 1 || repo.createIssueCalls[0].Repo != "Ali4mini/pilot-app" {
			t.Fatalf("expected 1 downgraded project_issue, got %+v", repo.createIssueCalls)
		}
		events, _ := st.ListEvents(ctx, "", 0)
		if _, ok := hasEventType(events, "retro_cap_reached"); !ok {
			t.Fatalf("missing retro_cap_reached event")
		}
	})
}

func TestExecutor_ScanOnlyModeMakesNoMutations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openRetroTestStore(t)
	now := time.Now().UTC()
	hash := seedRecurringFailureCluster(t, st, "scan-1", 700, "scan only failure", 3, now.Add(-time.Hour))

	classifier := &mockClassifier{
		proposals: []pluginhost.RetroProposal{
			{
				PatternHash: hash,
				ActionType:  "project_pr",
				Title:       "Scan proposal",
				Body:        "Should not apply in scan mode",
				TargetRepo:  "Ali4mini/pilot-app",
				Files:       []pluginhost.RetroFileChange{{Path: "factory.yaml", Content: "x: 1\n"}},
			},
		},
	}
	repo := &mockRepoActions{}
	verify := &mockVerifyRunner{report: sandbox.VerifyReport{Passed: true}}
	ws := &mockWorkspaceManager{rootDir: t.TempDir()}

	exec := retro.NewExecutor(retro.ExecutorDeps{
		Store:      st,
		Config:     testRetroConfig(),
		Classifier: classifier,
		Repo:       repo,
		Verify:     verify,
		Workspace:  ws,
	})

	summary, err := exec.RunRetro(ctx, "alireza", "scan")
	if err != nil {
		t.Fatalf("RunRetro(scan) error = %v", err)
	}
	if summary.Mode != "scan" || summary.ClustersFound != 1 || len(summary.Proposals) != 1 {
		t.Fatalf("summary = %+v", summary)
	}
	if summary.PRsOpened != 0 || summary.ProjectIssuesFiled != 0 || summary.CoreIssuesFiled != 0 {
		t.Fatalf("scan mode must not open PRs or file issues: %+v", summary)
	}
	if len(ws.prepCalls) != 0 || len(ws.pushCalls) != 0 || len(repo.openPRCalls) != 0 || len(repo.createIssueCalls) != 0 || verify.calls != 0 {
		t.Fatalf("scan mode must not execute workspace/verify/repo mutations")
	}
	actions, _ := st.ListRetroActions(ctx, 10)
	if len(actions) != 0 {
		t.Fatalf("scan mode must not write retro_actions, got %+v", actions)
	}
	events, _ := st.ListEvents(ctx, "", 0)
	if ev, ok := hasEventType(events, "retro_scan_completed"); !ok || ev.ActorID != "alireza" {
		t.Fatalf("missing or wrong actor retro_scan_completed event: %+v", events)
	}
	if _, ok := hasEventType(events, "retro_run_finished"); !ok {
		t.Fatalf("missing retro_run_finished event")
	}
}

func TestExecutor_EdgeCasesAndGuardrails(t *testing.T) {
	t.Parallel()

	t.Run("rejects invalid mode", func(t *testing.T) {
		st := openRetroTestStore(t)
		exec := retro.NewExecutor(retro.ExecutorDeps{
			Store:  st,
			Config: testRetroConfig(),
		})
		if _, err := exec.RunRetro(context.Background(), "alireza", "invalid-mode"); err == nil {
			t.Fatalf("expected error for invalid mode, got nil")
		}
	})

	t.Run("defaults risky_label to risky when config omits it and deduplicates duplicate proposals", func(t *testing.T) {
		ctx := context.Background()
		st := openRetroTestStore(t)
		now := time.Now().UTC()
		h1 := seedRecurringFailureCluster(t, st, "dup-1", 800, "dup failure", 3, now.Add(-time.Hour))

		cfg := testRetroConfig()
		cfg.Project.RiskyLabel = ""

		classifier := &mockClassifier{
			proposals: []pluginhost.RetroProposal{
				{
					PatternHash: h1,
					ActionType:  "project_pr",
					Title:       "First proposal",
					Body:        "Fix dup failure",
					TargetRepo:  "Ali4mini/pilot-app",
					Files:       []pluginhost.RetroFileChange{{Path: "helper.go", Content: "package main\n"}},
				},
				{
					PatternHash: h1, // duplicate within same batch
					ActionType:  "project_pr",
					Title:       "Duplicate proposal",
					Body:        "Should be skipped",
					TargetRepo:  "Ali4mini/pilot-app",
					Files:       []pluginhost.RetroFileChange{{Path: "helper.go", Content: "package main\n"}},
				},
			},
		}
		repo := &mockRepoActions{}
		verify := &mockVerifyRunner{report: sandbox.VerifyReport{Passed: true}}
		ws := &mockWorkspaceManager{rootDir: t.TempDir()}

		exec := retro.NewExecutor(retro.ExecutorDeps{
			Store:      st,
			Config:     cfg,
			Classifier: classifier,
			Repo:       repo,
			Verify:     verify,
			Workspace:  ws,
		})

		summary, err := exec.RunRetro(ctx, "alireza", "")
		if err != nil {
			t.Fatalf("RunRetro() error = %v", err)
		}
		if summary.Mode != "apply" || summary.PRsOpened != 1 || summary.SkippedDuplicates != 1 {
			t.Fatalf("unexpected summary: %+v", summary)
		}
		if len(repo.addLabelCalls) != 1 || repo.addLabelCalls[0].Labels[0] != "risky" {
			t.Fatalf("expected default label risky, got %+v", repo.addLabelCalls)
		}
	})

	t.Run("blocks path traversal in proposal files", func(t *testing.T) {
		ctx := context.Background()
		st := openRetroTestStore(t)
		now := time.Now().UTC()
		h1 := seedRecurringFailureCluster(t, st, "trav-1", 900, "traversal test", 3, now.Add(-time.Hour))

		classifier := &mockClassifier{
			proposals: []pluginhost.RetroProposal{
				{
					PatternHash: h1,
					ActionType:  "project_pr",
					Title:       "Malicious path traversal",
					Body:        "Should fail safely",
					TargetRepo:  "Ali4mini/pilot-app",
					Files:       []pluginhost.RetroFileChange{{Path: "../../etc/passwd", Content: "bad"}},
				},
			},
		}
		repo := &mockRepoActions{}
		verify := &mockVerifyRunner{report: sandbox.VerifyReport{Passed: true}}
		ws := &mockWorkspaceManager{rootDir: t.TempDir()}

		exec := retro.NewExecutor(retro.ExecutorDeps{
			Store:      st,
			Config:     testRetroConfig(),
			Classifier: classifier,
			Repo:       repo,
			Verify:     verify,
			Workspace:  ws,
		})

		summary, err := exec.RunRetro(ctx, "alireza", "apply")
		if err != nil {
			t.Fatalf("RunRetro() error = %v", err)
		}
		if summary.PRsOpened != 0 || verify.calls != 0 || len(ws.pushCalls) != 0 || len(repo.openPRCalls) != 0 {
			t.Fatalf("path traversal must abort before verify/push/PR: %+v", summary)
		}
	})
}

func TestExecutor_CoreRepoSlugNormalization(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

	variants := []struct {
		name           string
		configuredCore string
		proposedTarget string
		wantIssueRepo  string
	}{
		{
			name:           "https URL and ssh git@ mismatch in raw string",
			configuredCore: "https://github.com/Ali4mini/software-factory/",
			proposedTarget: "git@github.com:ali4mini/software-factory.git",
			wantIssueRepo:  "Ali4mini/software-factory",
		},
		{
			name:           "http URL with .git suffix and ssh URL target",
			configuredCore: "http://github.com/Ali4mini/software-factory.git",
			proposedTarget: "ssh://git@github.com/Ali4mini/software-factory/",
			wantIssueRepo:  "Ali4mini/software-factory",
		},
		{
			name:           "bare host prefix and trailing slash",
			configuredCore: "github.com/Ali4mini/software-factory.git/",
			proposedTarget: "https://github.com/ALI4MINI/software-factory",
			wantIssueRepo:  "Ali4mini/software-factory",
		},
	}

	for _, tc := range variants {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := openRetroTestStore(t)
			patternHash := seedRecurringFailureCluster(t, st, "norm", 300, "sandbox runtime panic", 3, now.Add(-2*time.Hour))

			cfg := testRetroConfig()
			cfg.Retro.CoreRepo = tc.configuredCore

			classifier := &mockClassifier{
				proposals: []pluginhost.RetroProposal{
					{
						PatternHash: patternHash,
						ActionType:  "project_pr", // Erroneously emitted PR against core repo variant.
						Title:       "Fix core panic",
						Body:        "Should be normalized to core_issue only.",
						TargetRepo:  tc.proposedTarget,
						Files:       []pluginhost.RetroFileChange{{Path: "internal/sandbox/runner.go", Content: "bad"}},
					},
				},
			}
			repo := &mockRepoActions{}
			verify := &mockVerifyRunner{report: sandbox.VerifyReport{Passed: true}}
			ws := &mockWorkspaceManager{rootDir: t.TempDir()}

			executor := retro.NewExecutor(retro.ExecutorDeps{
				Store:      st,
				Config:     cfg,
				Classifier: classifier,
				Repo:       repo,
				Verify:     verify,
				Workspace:  ws,
				Now:        func() time.Time { return now },
			})

			summary, err := executor.RunRetro(ctx, "alireza", "apply")
			if err != nil {
				t.Fatalf("RunRetro() error = %v", err)
			}
			if summary.CoreIssuesFiled != 1 || summary.PRsOpened != 0 {
				t.Fatalf("expected 1 core issue and 0 PRs, got %+v", summary)
			}
			if len(repo.openPRCalls) != 0 || len(ws.prepCalls) != 0 || len(ws.pushCalls) != 0 {
				t.Fatalf("expected zero PR/workspace/push calls, got openPR=%d prep=%d push=%d", len(repo.openPRCalls), len(ws.prepCalls), len(ws.pushCalls))
			}
			if len(repo.createIssueCalls) != 1 {
				t.Fatalf("expected 1 CreateIssue call, got %d", len(repo.createIssueCalls))
			}
			if repo.createIssueCalls[0].Repo != tc.wantIssueRepo {
				t.Fatalf("CreateIssue repo = %q, want %q", repo.createIssueCalls[0].Repo, tc.wantIssueRepo)
			}
		})
	}
}

func TestExecutor_BranchNameSanitization(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name         string
		branchPrefix string
		patternHash  string
		wantSuffix   string
	}{
		{
			name:         "unsafe pattern_hash characters stripped/replaced",
			branchPrefix: "factory/",
			patternHash:  "../../evil branch~1^2:ref?*[\\@{foo}",
			wantSuffix:   "evil-branch",
		},
		{
			name:         "unsafe branchPrefix sanitized and all-symbol pattern_hash falls back to fix",
			branchPrefix: "/--team..sub @{bad}:~^*?[\\//",
			patternHash:  "///...~~~***",
			wantSuffix:   "fix",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := openRetroTestStore(t)
			seedRecurringFailureCluster(t, st, "branch", 400, "branch test failure", 3, now.Add(-2*time.Hour))

			cfg := testRetroConfig()
			cfg.Project.BranchPrefix = tc.branchPrefix

			classifier := &mockClassifier{
				proposals: []pluginhost.RetroProposal{
					{
						PatternHash: tc.patternHash,
						ActionType:  "project_pr",
						Title:       "Safe branch check",
						Body:        "Verifies git ref sanitization.",
						TargetRepo:  "Ali4mini/pilot-app",
						Files:       []pluginhost.RetroFileChange{{Path: "README.md", Content: "ok\n"}},
					},
				},
			}
			repo := &mockRepoActions{}
			verify := &mockVerifyRunner{report: sandbox.VerifyReport{Passed: true}}
			ws := &mockWorkspaceManager{rootDir: t.TempDir()}

			executor := retro.NewExecutor(retro.ExecutorDeps{
				Store:      st,
				Config:     cfg,
				Classifier: classifier,
				Repo:       repo,
				Verify:     verify,
				Workspace:  ws,
				Now:        func() time.Time { return now },
			})

			summary, err := executor.RunRetro(ctx, "alireza", "apply")
			if err != nil {
				t.Fatalf("RunRetro() error = %v", err)
			}
			if summary.PRsOpened != 1 || len(ws.pushCalls) != 1 || len(repo.openPRCalls) != 1 {
				t.Fatalf("expected 1 PR opened, got summary=%+v push=%v", summary, ws.pushCalls)
			}

			branch := repo.openPRCalls[0].Head
			if strings.HasPrefix(branch, "/") || strings.HasPrefix(branch, "-") {
				t.Fatalf("branch %q must not start with / or -", branch)
			}
			for _, bad := range []string{"..", " ", "\t", "@{", ":", "~", "^", "?", "*", "[", "\\", "//"} {
				if strings.Contains(branch, bad) {
					t.Fatalf("branch %q contains forbidden sequence %q", branch, bad)
				}
			}
			if !strings.HasSuffix(branch, "retro-"+tc.wantSuffix) {
				t.Fatalf("branch %q expected suffix %q", branch, "retro-"+tc.wantSuffix)
			}

			// Verify with git check-ref-format --branch when git is installed.
			if gitPath, err := exec.LookPath("git"); err == nil {
				if out, err := exec.Command(gitPath, "check-ref-format", "--branch", branch).CombinedOutput(); err != nil {
					t.Fatalf("git check-ref-format rejected %q: %v (%s)", branch, err, strings.TrimSpace(string(out)))
				}
			}
		})
	}
}

func TestExecutor_PatchAndSymlinkHardening(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

	t.Run("rejects symlink mode 120000 in patch", func(t *testing.T) {
		t.Parallel()
		st := openRetroTestStore(t)
		patternHash := seedRecurringFailureCluster(t, st, "sympatch", 500, "symlink patch attack", 3, now.Add(-2*time.Hour))

		symlinkPatch := strings.Join([]string{
			"diff --git a/evil_link b/evil_link",
			"new file mode 120000",
			"index 0000000..1234567",
			"--- /dev/null",
			"+++ b/evil_link",
			"@@ -0,0 +1 @@",
			"+/etc/passwd",
		}, "\n")

		classifier := &mockClassifier{
			proposals: []pluginhost.RetroProposal{
				{
					PatternHash: patternHash,
					ActionType:  "project_pr",
					Title:       "Evil symlink patch",
					TargetRepo:  "Ali4mini/pilot-app",
					Patch:       symlinkPatch,
				},
			},
		}
		repo := &mockRepoActions{}
		verify := &mockVerifyRunner{report: sandbox.VerifyReport{Passed: true}}
		ws := &mockWorkspaceManager{rootDir: t.TempDir()}

		executor := retro.NewExecutor(retro.ExecutorDeps{
			Store:      st,
			Config:     testRetroConfig(),
			Classifier: classifier,
			Repo:       repo,
			Verify:     verify,
			Workspace:  ws,
		})

		summary, err := executor.RunRetro(ctx, "alireza", "apply")
		if err != nil {
			t.Fatalf("RunRetro() error = %v", err)
		}
		if summary.PRsOpened != 0 || verify.calls != 0 || len(ws.pushCalls) != 0 || len(repo.openPRCalls) != 0 {
			t.Fatalf("symlink mode 120000 patch must abort before verify/push/PR: %+v", summary)
		}
		if len(summary.Results) != 1 || summary.Results[0].Outcome != "error" || !strings.Contains(summary.Results[0].Error, "120000") {
			t.Fatalf("expected symlink mode error outcome, got %+v", summary.Results)
		}
	})

	t.Run("rejects path traversal in patch headers", func(t *testing.T) {
		t.Parallel()
		st := openRetroTestStore(t)
		patternHash := seedRecurringFailureCluster(t, st, "travpatch", 520, "traversal patch attack", 3, now.Add(-2*time.Hour))

		traversalPatch := strings.Join([]string{
			"diff --git a/ok.txt b/../escape.txt",
			"--- a/ok.txt",
			"+++ b/../escape.txt",
			"@@ -1 +1 @@",
			"-old",
			"+new",
		}, "\n")

		classifier := &mockClassifier{
			proposals: []pluginhost.RetroProposal{
				{
					PatternHash: patternHash,
					ActionType:  "project_pr",
					Title:       "Evil traversal patch",
					TargetRepo:  "Ali4mini/pilot-app",
					Patch:       traversalPatch,
				},
			},
		}
		repo := &mockRepoActions{}
		verify := &mockVerifyRunner{report: sandbox.VerifyReport{Passed: true}}
		ws := &mockWorkspaceManager{rootDir: t.TempDir()}

		executor := retro.NewExecutor(retro.ExecutorDeps{
			Store:      st,
			Config:     testRetroConfig(),
			Classifier: classifier,
			Repo:       repo,
			Verify:     verify,
			Workspace:  ws,
		})

		summary, err := executor.RunRetro(ctx, "alireza", "apply")
		if err != nil {
			t.Fatalf("RunRetro() error = %v", err)
		}
		if summary.PRsOpened != 0 || verify.calls != 0 || len(ws.pushCalls) != 0 || len(repo.openPRCalls) != 0 {
			t.Fatalf("traversal patch must abort before verify/push/PR: %+v", summary)
		}
		if len(summary.Results) != 1 || summary.Results[0].Outcome != "error" || !strings.Contains(summary.Results[0].Error, "invalid relative path") {
			t.Fatalf("expected pre-scan invalid relative path error, got %+v", summary.Results)
		}
	})

	t.Run("rejects path traversal in rename/copy patch headers", func(t *testing.T) {
		t.Parallel()
		st := openRetroTestStore(t)
		patternHash := seedRecurringFailureCluster(t, st, "renpatch", 530, "rename traversal attack", 3, now.Add(-2*time.Hour))

		renamePatch := strings.Join([]string{
			"diff --git a/ok.txt b/ok.txt",
			"similarity index 100%",
			"rename from ok.txt",
			"rename to ../escape.txt",
		}, "\n")

		classifier := &mockClassifier{
			proposals: []pluginhost.RetroProposal{
				{
					PatternHash: patternHash,
					ActionType:  "project_pr",
					Title:       "Evil rename traversal patch",
					TargetRepo:  "Ali4mini/pilot-app",
					Patch:       renamePatch,
				},
			},
		}
		repo := &mockRepoActions{}
		verify := &mockVerifyRunner{report: sandbox.VerifyReport{Passed: true}}
		ws := &mockWorkspaceManager{rootDir: t.TempDir()}

		executor := retro.NewExecutor(retro.ExecutorDeps{
			Store:      st,
			Config:     testRetroConfig(),
			Classifier: classifier,
			Repo:       repo,
			Verify:     verify,
			Workspace:  ws,
		})

		summary, err := executor.RunRetro(ctx, "alireza", "apply")
		if err != nil {
			t.Fatalf("RunRetro() error = %v", err)
		}
		if summary.PRsOpened != 0 || verify.calls != 0 || len(ws.pushCalls) != 0 || len(repo.openPRCalls) != 0 {
			t.Fatalf("rename traversal patch must abort before verify/push/PR: %+v", summary)
		}
		if len(summary.Results) != 1 || summary.Results[0].Outcome != "error" || !strings.Contains(summary.Results[0].Error, "invalid relative path") {
			t.Fatalf("expected pre-scan invalid relative path error, got %+v", summary.Results)
		}
	})

	t.Run("rejects symlink directory escape in prop.Files", func(t *testing.T) {
		t.Parallel()
		st := openRetroTestStore(t)
		patternHash := seedRecurringFailureCluster(t, st, "symdir", 540, "symlink dir escape", 3, now.Add(-2*time.Hour))

		outsideDir := t.TempDir()
		classifier := &mockClassifier{
			proposals: []pluginhost.RetroProposal{
				{
					PatternHash: patternHash,
					ActionType:  "project_pr",
					Title:       "Write through symlinked directory",
					TargetRepo:  "Ali4mini/pilot-app",
					Files:       []pluginhost.RetroFileChange{{Path: "escape/pwn.txt", Content: "owned"}},
				},
			},
		}
		repo := &mockRepoActions{}
		verify := &mockVerifyRunner{report: sandbox.VerifyReport{Passed: true}}
		ws := &mockWorkspaceManager{
			rootDir: t.TempDir(),
			setupHook: func(_, dir string) error {
				return os.Symlink(outsideDir, filepath.Join(dir, "escape"))
			},
		}

		executor := retro.NewExecutor(retro.ExecutorDeps{
			Store:      st,
			Config:     testRetroConfig(),
			Classifier: classifier,
			Repo:       repo,
			Verify:     verify,
			Workspace:  ws,
		})

		summary, err := executor.RunRetro(ctx, "alireza", "apply")
		if err != nil {
			t.Fatalf("RunRetro() error = %v", err)
		}
		if summary.PRsOpened != 0 || verify.calls != 0 || len(ws.pushCalls) != 0 || len(repo.openPRCalls) != 0 {
			t.Fatalf("symlink directory escape must abort before verify/push/PR: %+v", summary)
		}
		if _, statErr := os.Stat(filepath.Join(outsideDir, "pwn.txt")); !os.IsNotExist(statErr) {
			t.Fatalf("outside file must not be created through symlink (statErr=%v)", statErr)
		}
	})

	t.Run("rejects direct symlink target in prop.Files", func(t *testing.T) {
		t.Parallel()
		st := openRetroTestStore(t)
		patternHash := seedRecurringFailureCluster(t, st, "symfile", 560, "symlink file target", 3, now.Add(-2*time.Hour))

		outsideFile := filepath.Join(t.TempDir(), "target.txt")
		if err := os.WriteFile(outsideFile, []byte("original"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		classifier := &mockClassifier{
			proposals: []pluginhost.RetroProposal{
				{
					PatternHash: patternHash,
					ActionType:  "project_pr",
					Title:       "Write through symlinked file",
					TargetRepo:  "Ali4mini/pilot-app",
					Files:       []pluginhost.RetroFileChange{{Path: "linked.txt", Content: "overwritten"}},
				},
			},
		}
		repo := &mockRepoActions{}
		verify := &mockVerifyRunner{report: sandbox.VerifyReport{Passed: true}}
		ws := &mockWorkspaceManager{
			rootDir: t.TempDir(),
			setupHook: func(_, dir string) error {
				return os.Symlink(outsideFile, filepath.Join(dir, "linked.txt"))
			},
		}

		executor := retro.NewExecutor(retro.ExecutorDeps{
			Store:      st,
			Config:     testRetroConfig(),
			Classifier: classifier,
			Repo:       repo,
			Verify:     verify,
			Workspace:  ws,
		})

		summary, err := executor.RunRetro(ctx, "alireza", "apply")
		if err != nil {
			t.Fatalf("RunRetro() error = %v", err)
		}
		if summary.PRsOpened != 0 || verify.calls != 0 || len(ws.pushCalls) != 0 || len(repo.openPRCalls) != 0 {
			t.Fatalf("symlink file target must abort before verify/push/PR: %+v", summary)
		}
		data, err := os.ReadFile(outsideFile)
		if err != nil || string(data) != "original" {
			t.Fatalf("outside file was modified through symlink: content=%q err=%v", string(data), err)
		}
	})
}

type mockPluginCaller struct {
	preparePrompt string
	parseStatus   string
	parseSummary  string
}

func (m *mockPluginCaller) Call(_ context.Context, _, method string, params, out any) error {
	if method == pluginhost.MethodAgentRun {
		if res, ok := out.(*pluginhost.AgentRunResult); ok {
			if p, ok := params.(pluginhost.AgentRunParams); ok && p.Mode == "parse" && m.parseStatus != "" {
				*res = pluginhost.AgentRunResult{
					Status:  m.parseStatus,
					Summary: m.parseSummary,
				}
				return nil
			}
			*res = pluginhost.AgentRunResult{
				Status: "ok",
				Prompt: m.preparePrompt,
			}
		}
	}
	return nil
}

type mockSandboxBackend struct {
	rootDir  string
	execRes  sandbox.ExecResult
	requests []sandbox.ExecRequest
}

func (m *mockSandboxBackend) PrepareWorkspace(_ context.Context, runID, _, _, _, _ string) (string, error) {
	dir := filepath.Join(m.rootDir, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

func (m *mockSandboxBackend) RunInSandbox(_ context.Context, req sandbox.ExecRequest) (sandbox.ExecResult, error) {
	m.requests = append(m.requests, req)
	return m.execRes, nil
}

func (m *mockSandboxBackend) RunVerify(_ context.Context, _, _ string, _ config.VerifyConfig) (sandbox.VerifyReport, error) {
	return sandbox.VerifyReport{Passed: true}, nil
}

func (m *mockSandboxBackend) PushBranch(_ context.Context, _, _, _ string) error { return nil }
func (m *mockSandboxBackend) CleanupRun(_ context.Context, _ string) error        { return nil }

func TestExecutor_PluginClassifierSurfacesTimeoutAndNonZeroExit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

	t.Run("surfaces TimedOut when stdout is empty", func(t *testing.T) {
		t.Parallel()
		st := openRetroTestStore(t)
		seedRecurringFailureCluster(t, st, "timeout", 600, "timed out failure", 3, now.Add(-2*time.Hour))

		executor := retro.NewExecutor(retro.ExecutorDeps{
			Store:  st,
			Config: testRetroConfig(),
			Host:   &mockPluginCaller{preparePrompt: "analyze"},
			Sandbox: &mockSandboxBackend{
				rootDir: t.TempDir(),
				execRes: sandbox.ExecResult{ExitCode: 137, TimedOut: true, Stdout: "", Stderr: "deadline exceeded"},
			},
			Repo: &mockRepoActions{},
		})

		_, err := executor.RunRetro(ctx, "alireza", "scan")
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("expected timed out diagnostic error, got %v", err)
		}
	})

	t.Run("surfaces ExitCode != 0 when stdout is empty", func(t *testing.T) {
		t.Parallel()
		st := openRetroTestStore(t)
		seedRecurringFailureCluster(t, st, "exitcode", 620, "exit code failure", 3, now.Add(-2*time.Hour))

		executor := retro.NewExecutor(retro.ExecutorDeps{
			Store:  st,
			Config: testRetroConfig(),
			Host:   &mockPluginCaller{preparePrompt: "analyze"},
			Sandbox: &mockSandboxBackend{
				rootDir: t.TempDir(),
				execRes: sandbox.ExecResult{ExitCode: 42, TimedOut: false, Stdout: "", Stderr: "auth token missing"},
			},
			Repo: &mockRepoActions{},
		})

		_, err := executor.RunRetro(ctx, "alireza", "scan")
		if err == nil || !strings.Contains(err.Error(), "exit_code=42") {
			t.Fatalf("expected exit_code=42 diagnostic error, got %v", err)
		}
	})
}

type fakeCommandSpecAdapter struct{}

func (fakeCommandSpecAdapter) Name() string { return "spec-harness" }

func (fakeCommandSpecAdapter) BuildCommand(inv harness.Invocation) ([]string, error) {
	return []string{"spec-cli", "--model", inv.Model}, nil
}

func (fakeCommandSpecAdapter) BuildCommandSpec(inv harness.Invocation) (harness.CommandSpec, error) {
	return harness.CommandSpec{
		Command: []string{"spec-cli", "--spec", "--model", inv.Model},
		Env: map[string]string{
			"OPENAI_BASE_URL":    "http://127.0.0.1:8082/v1/openai",
			"FACTORY_MCP_CONFIG": "/run/factory/mcp.json",
		},
	}, nil
}

func (fakeCommandSpecAdapter) ParseOutput(stdout, _ []byte) (harness.Result, error) {
	return harness.Result{Output: string(stdout)}, nil
}

func TestExecutor_PluginClassifierForwardsCommandSpecEnv(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

	st := openRetroTestStore(t)
	seedRecurringFailureCluster(t, st, "specenv", 700, "env forwarding", 3, now.Add(-2*time.Hour))

	reg := harness.NewRegistry()
	if err := reg.Register(fakeCommandSpecAdapter{}); err != nil {
		t.Fatalf("Register fakeCommandSpecAdapter: %v", err)
	}
	cfg := testRetroConfig()
	cfg.Retro.Harness = "spec-harness"
	cfg.Retro.Model = "spec-model"

	sb := &mockSandboxBackend{
		rootDir: t.TempDir(),
		execRes: sandbox.ExecResult{ExitCode: 0, Stdout: `{"proposals":[]}`},
	}
	executor := retro.NewExecutor(retro.ExecutorDeps{
		Store:     st,
		Config:    cfg,
		Host:      &mockPluginCaller{preparePrompt: "analyze"},
		Sandbox:   sb,
		Harnesses: reg,
		Repo:      &mockRepoActions{},
	})

	if _, err := executor.RunRetro(ctx, "alireza", "scan"); err != nil {
		t.Fatalf("RunRetro(scan) error = %v", err)
	}
	if len(sb.requests) != 1 {
		t.Fatalf("expected 1 RunInSandbox request, got %d", len(sb.requests))
	}
	req := sb.requests[0]
	if len(req.Command) < 2 || req.Command[1] != "--spec" {
		t.Fatalf("expected BuildCommandSpec command, got %v", req.Command)
	}
	wantEnv := []string{
		"FACTORY_MCP_CONFIG=/run/factory/mcp.json",
		"OPENAI_BASE_URL=http://127.0.0.1:8082/v1/openai",
	}
	for _, kv := range wantEnv {
		found := false
		for _, got := range req.ExtraEnv {
			if got == kv {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected %q in ExtraEnv %v", kv, req.ExtraEnv)
		}
	}
}

func TestExecutor_ForwardsReasoningEffortAndHarnessArgs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

	st := openRetroTestStore(t)
	seedRecurringFailureCluster(t, st, "effortargs", 701, "effort and args forwarding", 3, now.Add(-2*time.Hour))

	cfg := testRetroConfig()
	cfg.Retro.Harness = "codex"
	cfg.Retro.Model = "sol-6.2"
	cfg.Retro.ReasoningEffort = "high"
	cfg.Retro.HarnessArgs = []string{"--no-daemon"}

	sb := &mockSandboxBackend{
		rootDir: t.TempDir(),
		execRes: sandbox.ExecResult{ExitCode: 0, Stdout: `{"proposals":[]}`},
	}
	executor := retro.NewExecutor(retro.ExecutorDeps{
		Store:     st,
		Config:    cfg,
		Host:      &mockPluginCaller{preparePrompt: "analyze"},
		Sandbox:   sb,
		Harnesses: harness.NewDefaultRegistry(),
		Repo:      &mockRepoActions{},
	})

	if _, err := executor.RunRetro(ctx, "alireza", "scan"); err != nil {
		t.Fatalf("RunRetro(scan) error = %v", err)
	}
	if len(sb.requests) != 1 {
		t.Fatalf("expected 1 RunInSandbox request, got %d", len(sb.requests))
	}
	cmd := sb.requests[0].Command
	hasEffort := false
	hasNoDaemon := false
	for _, arg := range cmd {
		if arg == "model_reasoning_effort=high" {
			hasEffort = true
		}
		if arg == "--no-daemon" {
			hasNoDaemon = true
		}
	}
	if !hasEffort {
		t.Fatalf("expected model_reasoning_effort=high in retro codex command, got %v", cmd)
	}
	if !hasNoDaemon {
		t.Fatalf("expected --no-daemon in retro codex command, got %v", cmd)
	}
}

func TestExecutor_PluginClassifierPersistsRawOutputArtifact(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

	t.Run("persists raw_output artifact on successful retro run", func(t *testing.T) {
		t.Parallel()
		st := openRetroTestStore(t)
		seedRecurringFailureCluster(t, st, "rawok", 710, "raw output success", 3, now.Add(-2*time.Hour))

		reg := harness.NewRegistry()
		_ = reg.Register(fakeCommandSpecAdapter{})
		cfg := testRetroConfig()
		cfg.Retro.Harness = "spec-harness"
		cfg.Retro.Model = "spec-model"

		artifactsDir := filepath.Join(t.TempDir(), "artifacts")
		sb := &mockSandboxBackend{
			rootDir: t.TempDir(),
			execRes: sandbox.ExecResult{
				ExitCode: 0,
				Stdout:   `{"proposals":[],"note":"retro-complete-raw-output"}`,
				Stderr:   "retro-stderr-info",
			},
		}
		executor := retro.NewExecutor(retro.ExecutorDeps{
			Store:       st,
			Config:      cfg,
			Host:        &mockPluginCaller{preparePrompt: "analyze"},
			Sandbox:     sb,
			Harnesses:   reg,
			Repo:        &mockRepoActions{},
			ArtifactDir: artifactsDir,
		})

		summary, err := executor.RunRetro(ctx, "alireza", "scan")
		if err != nil {
			t.Fatalf("RunRetro(scan) error = %v", err)
		}
		if summary.RawOutputArtifactID == "" {
			t.Fatalf("expected summary.RawOutputArtifactID to be set")
		}

		arts, err := st.ListArtifacts(ctx, summary.RunID)
		if err != nil || len(arts) != 1 {
			t.Fatalf("ListArtifacts(%s) = %+v, err=%v", summary.RunID, arts, err)
		}
		if arts[0].ID != summary.RawOutputArtifactID || arts[0].Kind != store.ArtifactKindRawOutput {
			t.Fatalf("unexpected retro artifact: %+v", arts[0])
		}
		data, err := os.ReadFile(arts[0].ContentPath)
		if err != nil {
			t.Fatalf("read retro raw_output artifact: %v", err)
		}
		var payload store.RawAgentOutput
		if err := json.Unmarshal(data, &payload); err != nil {
			t.Fatalf("unmarshal retro raw_output: %v", err)
		}
		if payload.StepName != "retro" || !strings.Contains(payload.Stdout, "retro-complete-raw-output") || payload.Stderr != "retro-stderr-info" {
			t.Fatalf("unexpected retro raw_output payload: %+v", payload)
		}
	})

	t.Run("persists raw_output artifact on non-zero exit failure", func(t *testing.T) {
		t.Parallel()
		st := openRetroTestStore(t)
		seedRecurringFailureCluster(t, st, "rawfail", 720, "raw output failure", 3, now.Add(-2*time.Hour))

		artifactsDir := filepath.Join(t.TempDir(), "artifacts")
		sb := &mockSandboxBackend{
			rootDir: t.TempDir(),
			execRes: sandbox.ExecResult{
				ExitCode: 2,
				Stdout:   "unparseable retro prose response",
				Stderr:   "harness exited with status 2",
			},
		}
		executor := retro.NewExecutor(retro.ExecutorDeps{
			Store:  st,
			Config: testRetroConfig(),
			Host: &mockPluginCaller{
				preparePrompt: "analyze",
				parseStatus:   "failed",
				parseSummary:  "failed to parse retro output: no JSON block",
			},
			Sandbox:     sb,
			Repo:        &mockRepoActions{},
			ArtifactDir: artifactsDir,
		})

		summary, err := executor.RunRetro(ctx, "alireza", "scan")
		if err == nil {
			t.Fatalf("expected error on non-zero retro exit")
		}
		if summary.RawOutputArtifactID == "" {
			t.Fatalf("expected summary.RawOutputArtifactID to be populated on failure")
		}

		art, err := st.GetArtifact(ctx, summary.RawOutputArtifactID)
		if err != nil {
			t.Fatalf("GetArtifact(%s) failed: %v", summary.RawOutputArtifactID, err)
		}
		data, err := os.ReadFile(art.ContentPath)
		if err != nil {
			t.Fatalf("read failed retro artifact: %v", err)
		}
		var payload store.RawAgentOutput
		if err := json.Unmarshal(data, &payload); err != nil {
			t.Fatalf("unmarshal failed retro raw_output: %v", err)
		}
		if payload.ExitCode != 2 || payload.Stdout != "unparseable retro prose response" || payload.Stderr != "harness exited with status 2" {
			t.Fatalf("unexpected failed retro raw_output payload: %+v", payload)
		}
	})
}



