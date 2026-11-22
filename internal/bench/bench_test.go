package bench_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/bench"
	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/store"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/pkg/stdcopy"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

func openBenchTestStore(t *testing.T) *store.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state", "factory.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open() failed: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("store.Close() failed: %v", err)
		}
	})
	return st
}

func boolPtr(v bool) *bool { return &v }

func TestScorers_RoleSpecificMetricsDifferByAgentRole(t *testing.T) {
	t.Parallel()

	// 1. Coder: verify pass, round efficiency, latency, and cost (with neutral 0 subscription cost).
	coderSub := bench.ScoreCoder(bench.CoderInput{
		VerifyPassed:     true,
		Rounds:           1,
		MaxRounds:        3,
		DurationMS:       4000,
		EstimatedCostUSD: 0, // subscription OAuth harness
		TokensIn:         1200,
		TokensOut:        400,
	})
	coderCheapAPI := bench.ScoreCoder(bench.CoderInput{
		VerifyPassed:     true,
		Rounds:           1,
		MaxRounds:        3,
		DurationMS:       4000,
		EstimatedCostUSD: 0.01,
		TokensIn:         1200,
		TokensOut:        400,
	})
	coderExpensiveSlow := bench.ScoreCoder(bench.CoderInput{
		VerifyPassed:     true,
		Rounds:           3,
		MaxRounds:        3,
		DurationMS:       90000,
		EstimatedCostUSD: 2.50,
	})
	coderFailed := bench.ScoreCoder(bench.CoderInput{
		VerifyPassed:     false,
		Rounds:           1,
		MaxRounds:        3,
		DurationMS:       1000,
		EstimatedCostUSD: 0,
	})

	for _, res := range []bench.ScoreResult{coderSub, coderCheapAPI, coderExpensiveSlow, coderFailed} {
		if res.Score < 0 || res.Score > 1 {
			t.Fatalf("coder score out of [0,1]: %v", res.Score)
		}
	}
	if coderFailed.Score >= coderExpensiveSlow.Score {
		t.Fatalf("failed coder (%v) must score below passing coder (%v)", coderFailed.Score, coderExpensiveSlow.Score)
	}
	if coderCheapAPI.Score <= coderExpensiveSlow.Score {
		t.Fatalf("fast cheap coder (%v) must outscore slow expensive coder (%v)", coderCheapAPI.Score, coderExpensiveSlow.Score)
	}
	// Subscription cost (0) must be treated neutrally (not distorted far above or below a very cheap API run).
	diff := coderSub.Score - coderCheapAPI.Score
	if diff < -0.05 || diff > 0.05 {
		t.Fatalf("expected 0 subscription cost to be treated neutrally vs $0.01 API (sub=%v, cheap=%v)", coderSub.Score, coderCheapAPI.Score)
	}
	if _, ok := coderSub.Metrics["verify_passed"]; !ok {
		t.Fatalf("coder metrics missing verify_passed: %+v", coderSub.Metrics)
	}
	if _, ok := coderSub.Metrics["round_efficiency"]; !ok {
		t.Fatalf("coder metrics missing round_efficiency: %+v", coderSub.Metrics)
	}

	// 2. Reviewer: precision, recall, F1 against known blocking/reverted PR outcomes.
	revPerfect := bench.ScoreReviewer(bench.ReviewerInput{
		TruePositives:  4,
		FalsePositives: 0,
		FalseNegatives: 0,
		TrueNegatives:  2,
	})
	revNoisy := bench.ScoreReviewer(bench.ReviewerInput{
		TruePositives:  3,
		FalsePositives: 3,
		FalseNegatives: 1,
		TrueNegatives:  0,
	})
	revBoolMatch := bench.ScoreReviewer(bench.ReviewerInput{
		ExpectedBlocking:  boolPtr(true),
		PredictedBlocking: boolPtr(true),
	})
	revBoolMiss := bench.ScoreReviewer(bench.ReviewerInput{
		ExpectedBlocking:  boolPtr(true),
		PredictedBlocking: boolPtr(false),
	})

	if revPerfect.Score <= revNoisy.Score {
		t.Fatalf("perfect reviewer (%v) must outscore noisy reviewer (%v)", revPerfect.Score, revNoisy.Score)
	}
	if revBoolMatch.Score <= revBoolMiss.Score {
		t.Fatalf("matching blocking reviewer (%v) must outscore miss (%v)", revBoolMatch.Score, revBoolMiss.Score)
	}
	for _, key := range []string{"precision", "recall", "f1"} {
		if _, ok := revPerfect.Metrics[key]; !ok {
			t.Fatalf("reviewer metrics missing %q: %+v", key, revPerfect.Metrics)
		}
	}
	if _, ok := revPerfect.Metrics["verify_passed"]; ok {
		t.Fatalf("reviewer metrics should not contain coder-only verify_passed: %+v", revPerfect.Metrics)
	}

	// 3. Planner: structured spec validity, criteria/files completeness, downstream pass correlation.
	planStrong := bench.ScorePlanner(bench.PlannerInput{
		SpecValid:        true,
		CriteriaCount:    4,
		FilesIdentified:  3,
		DownstreamPassed: true,
	})
	planPartial := bench.ScorePlanner(bench.PlannerInput{
		SpecValid:        true,
		CriteriaCount:    1,
		FilesIdentified:  1,
		DownstreamPassed: false,
	})
	planInvalid := bench.ScorePlanner(bench.PlannerInput{
		SpecValid:        false,
		CriteriaCount:    5,
		FilesIdentified:  4,
		DownstreamPassed: true,
	})

	if planInvalid.Score >= planPartial.Score || planPartial.Score >= planStrong.Score {
		t.Fatalf("expected planner ordering invalid (%v) < partial (%v) < strong (%v)",
			planInvalid.Score, planPartial.Score, planStrong.Score)
	}
	for _, key := range []string{"spec_valid", "criteria_count", "files_identified", "downstream_passed"} {
		if _, ok := planStrong.Metrics[key]; !ok {
			t.Fatalf("planner metrics missing %q: %+v", key, planStrong.Metrics)
		}
	}

	// 4. Retro: actionable cluster classification quality + guardrail violation penalty.
	retroClean := bench.ScoreRetro(bench.RetroInput{
		ActionableProposals: 3,
		TotalClusters:       3,
		GuardrailViolations: 0,
	})
	retroViolating := bench.ScoreRetro(bench.RetroInput{
		ActionableProposals: 3,
		TotalClusters:       3,
		GuardrailViolations: 1, // e.g. hallucinated core_pr or invalid patch
	})
	if retroClean.Score <= retroViolating.Score {
		t.Fatalf("clean retro (%v) must outscore guardrail-violating retro (%v)", retroClean.Score, retroViolating.Score)
	}
	for _, key := range []string{"actionable_proposals", "total_clusters", "guardrail_violations"} {
		if _, ok := retroClean.Metrics[key]; !ok {
			t.Fatalf("retro metrics missing %q: %+v", key, retroClean.Metrics)
		}
	}
}

type fakeWorkspaceProvider struct {
	mu          sync.Mutex
	createdDirs []string
	cleanedDirs []string
}

func (f *fakeWorkspaceProvider) CreateThrowaway(_ context.Context, run store.Run, cand bench.Candidate) (string, func() error, error) {
	dir, err := os.MkdirTemp("", "bench-throwaway-*")
	if err != nil {
		return "", nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "marker.txt"), []byte(run.ID+":"+cand.Model), 0o644); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	f.mu.Lock()
	f.createdDirs = append(f.createdDirs, dir)
	f.mu.Unlock()

	cleanup := func() error {
		f.mu.Lock()
		f.cleanedDirs = append(f.cleanedDirs, dir)
		f.mu.Unlock()
		return os.RemoveAll(dir)
	}
	return dir, cleanup, nil
}

type fakeReplayExecutor struct {
	mu           sync.Mutex
	calls        []bench.ReplayRequest
	sinkCalls    int
	liveRepoPath string
}

func (e *fakeReplayExecutor) Replay(ctx context.Context, req bench.ReplayRequest) (bench.ReplayOutcome, error) {
	// Verify offline sink is injected and non-nil, and check calling its methods is safe & zero-side-effect.
	if req.Sink == nil {
		return bench.ReplayOutcome{}, os.ErrInvalid
	}
	if req.WorkspaceDir == "" || req.WorkspaceDir == e.liveRepoPath {
		return bench.ReplayOutcome{}, os.ErrPermission
	}

	e.mu.Lock()
	e.calls = append(e.calls, req)
	e.mu.Unlock()

	if req.Candidate.Model == "claude-opus-4-6" {
		return bench.ReplayOutcome{
			VerifyPassed:     true,
			Rounds:           1,
			MaxRounds:        2,
			DurationMS:       1200,
			TokensIn:         1500,
			TokensOut:        500,
			EstimatedCostUSD: 0, // subscription
		}, nil
	}

	return bench.ReplayOutcome{
		VerifyPassed:     true,
		Rounds:           2,
		MaxRounds:        2,
		DurationMS:       2400,
		TokensIn:         3000,
		TokensOut:        900,
		EstimatedCostUSD: 0.045,
	}, nil
}

func TestBenchRunner_ReplaysOfflineWithZeroGitHubSideEffects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openBenchTestStore(t)

	// Create a live workspace sentinel file to verify bench never mutates live workspace.
	liveDir := t.TempDir()
	sentinelPath := filepath.Join(liveDir, "LIVE_SENTINEL.txt")
	if err := os.WriteFile(sentinelPath, []byte("untouched"), 0o644); err != nil {
		t.Fatalf("write live sentinel: %v", err)
	}

	baseTime := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	for i, id := range []string{"run-hist-1", "run-hist-2", "run-hist-3"} {
		if err := st.CreateRun(ctx, store.Run{
			ID:          id,
			IssueNumber: 200 + i,
			IssueTitle:  "Historical task " + id,
			IssueURL:    "https://github.com/acme/pilot/issues/200",
			Branch:      "factory/issue-200",
			Status:      "merged",
			CurrentStep: "release",
			CreatedAt:   baseTime.Add(time.Duration(i) * time.Minute),
			UpdatedAt:   baseTime.Add(time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatalf("CreateRun(%s) failed: %v", id, err)
		}
	}

	candidates, err := bench.ParseCandidates("opencode:deepseek-reasoner,claude-code:claude-opus-4-6")
	if err != nil {
		t.Fatalf("ParseCandidates() failed: %v", err)
	}

	wsProvider := &fakeWorkspaceProvider{}
	exec := &fakeReplayExecutor{liveRepoPath: liveDir}
	runner := bench.NewRunner(bench.RunnerDeps{
		Store:             st,
		Harnesses:         harness.NewDefaultRegistry(),
		Executor:          exec,
		WorkspaceProvider: wsProvider,
	})

	report, err := runner.Run(ctx, bench.RunRequest{
		Role:       "coder",
		Candidates: candidates,
		Last:       2, // should select only the 2 newest runs
	})
	if err != nil {
		t.Fatalf("Runner.Run() failed: %v", err)
	}

	// Verify only Last=2 historical runs were replayed per candidate (2 * 2 = 4 calls).
	if len(exec.calls) != 4 {
		t.Fatalf("expected 4 replay calls (2 runs x 2 candidates), got %d", len(exec.calls))
	}
	for _, call := range exec.calls {
		if call.Run.ID == "run-hist-1" {
			t.Fatalf("expected oldest run-hist-1 to be excluded when Last=2")
		}
		if call.Sink.CallCount() != 0 {
			t.Fatalf("expected zero GitHub sink calls during offline replay, got %d", call.Sink.CallCount())
		}
	}

	// Verify throwaway workspaces were created and cleaned up.
	if len(wsProvider.createdDirs) != 4 || len(wsProvider.cleanedDirs) != 4 {
		t.Fatalf("expected 4 created and 4 cleaned throwaway workspaces, got created=%d cleaned=%d",
			len(wsProvider.createdDirs), len(wsProvider.cleanedDirs))
	}
	for _, d := range wsProvider.createdDirs {
		if _, statErr := os.Stat(d); !os.IsNotExist(statErr) {
			t.Fatalf("expected throwaway workspace %s to be cleaned up", d)
		}
	}

	// Verify live workspace sentinel untouched.
	gotSentinel, err := os.ReadFile(sentinelPath)
	if err != nil || string(gotSentinel) != "untouched" {
		t.Fatalf("live workspace was modified or unreadable: err=%v data=%q", err, string(gotSentinel))
	}

	// Verify benchmark_runs persisted to SQLite.
	persisted, err := st.ListBenchmarkRuns(ctx, "coder")
	if err != nil {
		t.Fatalf("ListBenchmarkRuns('coder') failed: %v", err)
	}
	if len(persisted) != 4 {
		t.Fatalf("expected 4 persisted benchmark_runs rows, got %d", len(persisted))
	}
	persistedIDs := make(map[string]bool, len(persisted))
	for _, row := range persisted {
		persistedIDs[row.ID] = true
		var metrics map[string]any
		if err := json.Unmarshal([]byte(row.MetricsJSON), &metrics); err != nil {
			t.Fatalf("invalid metrics_json %q: %v", row.MetricsJSON, err)
		}
		if _, ok := metrics["verify_passed"]; !ok {
			t.Fatalf("persisted coder metrics missing verify_passed: %+v", metrics)
		}
	}
	for _, sum := range report.Summaries {
		for _, r := range sum.Results {
			if r.BenchmarkID == "" || !persistedIDs[r.BenchmarkID] {
				t.Fatalf("expected RunReplayResult.BenchmarkID to match persisted row ID, got %q", r.BenchmarkID)
			}
		}
	}

	// Verify ComparisonReport summary ordering and fields.
	if report.Role != "coder" || report.RunsEvaluated != 2 || len(report.Summaries) != 2 {
		t.Fatalf("unexpected report header: %+v", report)
	}
	top := report.Summaries[0]
	second := report.Summaries[1]
	if top.Model != "claude-opus-4-6" || second.Model != "deepseek-reasoner" {
		t.Fatalf("expected claude-opus-4-6 ranked first, got %+v then %+v", top, second)
	}
	if top.CostDisplay != "Subscription / N/A" {
		t.Fatalf("expected Subscription / N/A for 0-cost subscription candidate, got %q", top.CostDisplay)
	}
	if second.TotalCostUSD <= 0 || !strings.HasPrefix(second.CostDisplay, "$") {
		t.Fatalf("expected formatted USD cost for API candidate, got %+v", second)
	}
	if top.MedianLatencyMS != 1200 || second.MedianLatencyMS != 2400 {
		t.Fatalf("unexpected median latencies: top=%d second=%d", top.MedianLatencyMS, second.MedianLatencyMS)
	}

	// Verify ASCII table rendering.
	table := bench.FormatComparisonTable(report)
	for _, want := range []string{"claude-code:claude-opus-4-6", "opencode:deepseek-reasoner", "Subscription / N/A", "100.0%"} {
		if !strings.Contains(table, want) {
			t.Fatalf("expected formatted table to contain %q:\n%s", want, table)
		}
	}
}

func TestParseCandidates(t *testing.T) {
	t.Parallel()

	cands, err := bench.ParseCandidates("opencode:deepseek-reasoner, claude-code:claude-opus-4-6, openrouter:meta-llama/llama-3:70b")
	if err != nil {
		t.Fatalf("ParseCandidates() failed: %v", err)
	}
	if len(cands) != 3 {
		t.Fatalf("expected 3 candidates, got %d", len(cands))
	}
	if cands[2].Harness != "openrouter" || cands[2].Model != "meta-llama/llama-3:70b" {
		t.Fatalf("expected colon in model name preserved, got %+v", cands[2])
	}

	for _, bad := range []string{"", "opencode", ":model", "opencode:", "opencode:m1,"} {
		if _, err := bench.ParseCandidates(bad); err == nil {
			t.Fatalf("expected error for invalid candidate spec %q, got nil", bad)
		}
	}
}

func TestTempWorkspaceProvider_ClonesWithoutOriginAndCleansUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	srcRepo := t.TempDir()
	runGitCmd := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGitCmd(srcRepo, "init")
	runGitCmd(srcRepo, "config", "user.name", "Bench Test")
	runGitCmd(srcRepo, "config", "user.email", "bench@example.com")
	if err := os.WriteFile(filepath.Join(srcRepo, "app.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write app.go: %v", err)
	}
	runGitCmd(srcRepo, "add", "app.go")
	runGitCmd(srcRepo, "commit", "-m", "init")

	prov := &bench.TempWorkspaceProvider{RepoDir: srcRepo}
	wsDir, cleanup, err := prov.CreateThrowaway(ctx, store.Run{ID: "run-1"}, bench.Candidate{Harness: "opencode", Model: "deepseek-reasoner"})
	if err != nil {
		t.Fatalf("CreateThrowaway() failed: %v", err)
	}

	// Verify cloned file exists in throwaway dir.
	if _, err := os.Stat(filepath.Join(wsDir, "app.go")); err != nil {
		t.Fatalf("expected app.go in throwaway clone: %v", err)
	}
	// Verify origin remote was removed so pushes are impossible even locally.
	remCmd := exec.CommandContext(ctx, "git", "-C", wsDir, "remote")
	remOut, err := remCmd.Output()
	if err != nil {
		t.Fatalf("git remote failed: %v", err)
	}
	if strings.TrimSpace(string(remOut)) != "" {
		t.Fatalf("expected zero remotes in throwaway workspace, got %q", string(remOut))
	}

	// Mutate throwaway workspace and verify source repo is completely unaffected.
	if err := os.WriteFile(filepath.Join(wsDir, "app.go"), []byte("package dirty\n"), 0o644); err != nil {
		t.Fatalf("mutate throwaway app.go: %v", err)
	}
	srcData, err := os.ReadFile(filepath.Join(srcRepo, "app.go"))
	if err != nil || string(srcData) != "package main\n" {
		t.Fatalf("source repo was unexpectedly modified: err=%v data=%q", err, string(srcData))
	}

	if err := cleanup(); err != nil {
		t.Fatalf("cleanup() failed: %v", err)
	}
	if _, err := os.Stat(wsDir); !os.IsNotExist(err) {
		t.Fatalf("expected throwaway workspace %s to be deleted after cleanup", wsDir)
	}
}

func TestBenchRunner_SupportsReviewerPlannerAndRetroRoles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openBenchTestStore(t)

	now := time.Date(2026, 11, 22, 8, 0, 0, 0, time.UTC)
	if err := st.CreateRun(ctx, store.Run{
		ID:          "run-multi-1",
		IssueNumber: 301,
		IssueTitle:  "Multi-role replay run",
		IssueURL:    "https://github.com/acme/pilot/issues/301",
		Branch:      "factory/issue-301",
		Status:      "merged",
		CurrentStep: "release",
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatalf("CreateRun() failed: %v", err)
	}

	cands := []bench.Candidate{{Harness: "claude-code", Model: "claude-sonnet-4-6"}}

	roleOutcomes := map[string]bench.ReplayOutcome{
		"reviewer": {
			ExpectedBlocking:  boolPtr(true),
			PredictedBlocking: boolPtr(true),
			DurationMS:        800,
		},
		"planner": {
			SpecValid:        true,
			CriteriaCount:    3,
			FilesIdentified:  2,
			DownstreamPassed: true,
			DurationMS:       900,
		},
		"retro": {
			ActionableProposals: 2,
			TotalClusters:       2,
			GuardrailViolations: 0,
			DurationMS:          1100,
		},
	}

	for role, out := range roleOutcomes {
		exec := &stubRoleExecutor{outcome: out}
		runner := bench.NewRunner(bench.RunnerDeps{
			Store:             st,
			Harnesses:         harness.NewDefaultRegistry(),
			Executor:          exec,
			WorkspaceProvider: &bench.TempWorkspaceProvider{},
		})
		rep, err := runner.Run(ctx, bench.RunRequest{
			Role:       role,
			Candidates: cands,
			Last:       5,
		})
		if err != nil {
			t.Fatalf("Runner.Run(role=%s) failed: %v", role, err)
		}
		if len(rep.Summaries) != 1 || rep.Summaries[0].MeanScore != 1.0 {
			t.Fatalf("expected perfect 1.0 score for role=%s, got %+v", role, rep.Summaries)
		}
		persisted, err := st.ListBenchmarkRuns(ctx, role)
		if err != nil || len(persisted) != 1 {
			t.Fatalf("expected 1 persisted benchmark_run for role=%s, got %d (err=%v)", role, len(persisted), err)
		}
	}
}

type stubRoleExecutor struct {
	outcome bench.ReplayOutcome
}

func (s *stubRoleExecutor) Replay(_ context.Context, _ bench.ReplayRequest) (bench.ReplayOutcome, error) {
	return s.outcome, nil
}

type benchFakeDockerAPI struct {
	createErr   error
	waitErr     error
	exitCodes   []int64
	createCount int
}

func (f *benchFakeDockerAPI) ContainerCreate(_ context.Context, _ *container.Config, _ *container.HostConfig, _ *network.NetworkingConfig, _ *ocispec.Platform, _ string) (container.CreateResponse, error) {
	f.createCount++
	if f.createErr != nil {
		return container.CreateResponse{}, f.createErr
	}
	return container.CreateResponse{ID: "ctr-bench-1"}, nil
}

func (f *benchFakeDockerAPI) ContainerStart(_ context.Context, _ string, _ container.StartOptions) error {
	return nil
}

func (f *benchFakeDockerAPI) ContainerWait(_ context.Context, _ string, _ container.WaitCondition) (<-chan container.WaitResponse, <-chan error) {
	statusCh := make(chan container.WaitResponse, 1)
	errCh := make(chan error, 1)
	if f.waitErr != nil {
		errCh <- f.waitErr
		close(errCh)
		return statusCh, errCh
	}
	code := int64(0)
	if len(f.exitCodes) > 0 {
		code = f.exitCodes[0]
		f.exitCodes = f.exitCodes[1:]
	}
	statusCh <- container.WaitResponse{StatusCode: code}
	close(statusCh)
	close(errCh)
	return statusCh, errCh
}

func (f *benchFakeDockerAPI) ContainerLogs(_ context.Context, _ string, _ container.LogsOptions) (io.ReadCloser, error) {
	var buf bytes.Buffer
	w := stdcopy.NewStdWriter(&buf, stdcopy.Stdout)
	_, _ = w.Write([]byte(`{"type":"result","result":"done"}`))
	return io.NopCloser(&buf), nil
}

func (f *benchFakeDockerAPI) ContainerRemove(_ context.Context, _ string, _ container.RemoveOptions) error {
	return nil
}

func (f *benchFakeDockerAPI) ContainerList(_ context.Context, _ container.ListOptions) ([]container.Summary, error) {
	return nil, nil
}

func TestSandboxReplayExecutor_PropagatesInfraErrorsAndRecordsTimeouts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openBenchTestStore(t)

	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	if err := st.CreateRun(ctx, store.Run{
		ID:          "run-infra-1",
		IssueNumber: 401,
		IssueTitle:  "Infra error test",
		IssueURL:    "https://github.com/acme/pilot/issues/401",
		Branch:      "factory/issue-401",
		Status:      "merged",
		CurrentStep: "release",
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatalf("CreateRun() failed: %v", err)
	}

	cands := []bench.Candidate{{Harness: "opencode", Model: "deepseek-reasoner"}}
	cfg := &config.Config{
		Sandbox: config.SandboxConfig{Image: "golang:1.24", WorkDir: "/workspace"},
		Verify:  config.VerifyConfig{Test: "go test ./..."},
	}

	// 1. Non-timeout Docker infra failure must abort and persist ZERO bogus 0.0 rows.
	infraDocker := &benchFakeDockerAPI{createErr: errors.New("docker daemon unavailable")}
	infraRunner := bench.NewRunner(bench.RunnerDeps{
		Store:     st,
		Harnesses: harness.NewDefaultRegistry(),
		Config:    cfg,
		Executor: &bench.SandboxReplayExecutor{
			Sandbox:   sandbox.NewRunner(infraDocker, cfg.Sandbox, t.TempDir()),
			Harnesses: harness.NewDefaultRegistry(),
			Config:    cfg,
		},
		WorkspaceProvider: &bench.TempWorkspaceProvider{},
	})
	if _, err := infraRunner.Run(ctx, bench.RunRequest{
		Role:       "coder",
		Candidates: cands,
		Last:       1,
	}); err == nil {
		t.Fatal("expected Runner.Run to fail on non-timeout sandbox infra error, got nil")
	}
	rows, err := st.ListBenchmarkRuns(ctx, "coder")
	if err != nil {
		t.Fatalf("ListBenchmarkRuns() failed: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("expected 0 persisted benchmark_runs after infra error, got %d", len(rows))
	}

	// 2. Non-zero harness exit code must NOT invoke RunVerify.
	exitFailDocker := &benchFakeDockerAPI{exitCodes: []int64{2}}
	exitFailRunner := bench.NewRunner(bench.RunnerDeps{
		Store:     st,
		Harnesses: harness.NewDefaultRegistry(),
		Config:    cfg,
		Executor: &bench.SandboxReplayExecutor{
			Sandbox:   sandbox.NewRunner(exitFailDocker, cfg.Sandbox, t.TempDir()),
			Harnesses: harness.NewDefaultRegistry(),
			Config:    cfg,
		},
		WorkspaceProvider: &bench.TempWorkspaceProvider{},
	})
	repFail, err := exitFailRunner.Run(ctx, bench.RunRequest{
		Role:       "coder",
		Candidates: cands,
		Last:       1,
	})
	if err != nil {
		t.Fatalf("Runner.Run() with non-zero agent exit code failed unexpectedly: %v", err)
	}
	if exitFailDocker.createCount != 1 {
		t.Fatalf("expected RunVerify to be skipped when agent exits non-zero (createCount=%d, want 1)", exitFailDocker.createCount)
	}
	if repFail.Summaries[0].PassCount != 0 {
		t.Fatalf("expected 0 passes on non-zero exit, got %+v", repFail.Summaries[0])
	}

	// 3. Genuine timeout (TimedOut=true) is recorded as a 0.0 outcome with metrics["error"].
	timeoutDocker := &benchFakeDockerAPI{waitErr: context.DeadlineExceeded}
	timeoutRunner := bench.NewRunner(bench.RunnerDeps{
		Store:     st,
		Harnesses: harness.NewDefaultRegistry(),
		Config:    cfg,
		Executor: &bench.SandboxReplayExecutor{
			Sandbox:   sandbox.NewRunner(timeoutDocker, cfg.Sandbox, t.TempDir()),
			Harnesses: harness.NewDefaultRegistry(),
			Config:    cfg,
		},
		WorkspaceProvider: &bench.TempWorkspaceProvider{},
	})
	repTimeout, err := timeoutRunner.Run(ctx, bench.RunRequest{
		Role:       "coder",
		Candidates: cands,
		Last:       1,
	})
	if err != nil {
		t.Fatalf("Runner.Run() on timeout failed unexpectedly: %v", err)
	}
	if repTimeout.Summaries[0].MeanScore != 0 {
		t.Fatalf("expected 0.0 score on timeout, got %v", repTimeout.Summaries[0].MeanScore)
	}
	if errVal, ok := repTimeout.Summaries[0].Results[0].Metrics["error"].(string); !ok || errVal == "" {
		t.Fatalf("expected metrics[\"error\"] populated on timeout, got %+v", repTimeout.Summaries[0].Results[0].Metrics)
	}
}

func TestBenchRunner_SanitizesNonFiniteAndNegativeCost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openBenchTestStore(t)

	now := time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC)
	if err := st.CreateRun(ctx, store.Run{
		ID:          "run-cost-1",
		IssueNumber: 402,
		IssueTitle:  "Cost sanitization test",
		IssueURL:    "https://github.com/acme/pilot/issues/402",
		Branch:      "factory/issue-402",
		Status:      "merged",
		CurrentStep: "release",
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatalf("CreateRun() failed: %v", err)
	}

	for _, badCost := range []float64{-5.0, math.NaN(), math.Inf(1)} {
		runner := bench.NewRunner(bench.RunnerDeps{
			Store: st,
			Executor: &stubRoleExecutor{outcome: bench.ReplayOutcome{
				VerifyPassed:     true,
				Rounds:           1,
				MaxRounds:        2,
				EstimatedCostUSD: badCost,
			}},
			WorkspaceProvider: &bench.TempWorkspaceProvider{},
		})
		rep, err := runner.Run(ctx, bench.RunRequest{
			Role:       "coder",
			Candidates: []bench.Candidate{{Harness: "claude-code", Model: "claude-opus-4-6"}},
			Last:       1,
		})
		if err != nil {
			t.Fatalf("Runner.Run(badCost=%v) failed: %v", badCost, err)
		}
		if rep.Summaries[0].TotalCostUSD != 0 || rep.Summaries[0].CostDisplay != "Subscription / N/A" {
			t.Fatalf("expected sanitized 0 cost for badCost=%v, got %+v", badCost, rep.Summaries[0])
		}
	}
}
