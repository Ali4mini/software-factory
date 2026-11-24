package bench

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/store"
)

const defaultLastRuns = 20

// Candidate identifies a (harness, model) pair to benchmark.
type Candidate struct {
	Harness         string `json:"harness"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// String returns the canonical "harness:model" representation.
func (c Candidate) String() string {
	return c.Harness + ":" + c.Model
}

// ParseCandidates parses a comma-separated list of "harness:model" candidate specs.
func ParseCandidates(spec string) ([]Candidate, error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return nil, errors.New("bench: candidates spec is required")
	}

	parts := strings.Split(trimmed, ",")
	candidates := make([]Candidate, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))

	for _, part := range parts {
		item := strings.TrimSpace(part)
		if item == "" {
			return nil, fmt.Errorf("bench: empty candidate entry in %q", spec)
		}
		h, m, ok := strings.Cut(item, ":")
		h = strings.TrimSpace(h)
		m = strings.TrimSpace(m)
		if !ok || h == "" || m == "" {
			return nil, fmt.Errorf("bench: invalid candidate %q (expected <harness>:<model>)", item)
		}
		key := h + ":" + m
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		candidates = append(candidates, Candidate{Harness: h, Model: m})
	}
	return candidates, nil
}

// OfflineSink isolates benchmark replays from any live GitHub push, PR, issue, or comment side effects.
type OfflineSink interface {
	PushBranch(ctx context.Context, branch string) error
	OpenPR(ctx context.Context, title, body, head, base string) error
	PostComment(ctx context.Context, issueOrPR int, body string) error
	CreateIssue(ctx context.Context, title, body string) error
	MergePR(ctx context.Context, prNumber int) error
	CallCount() int
}

// RecordingSink is a no-op OfflineSink that records attempted outbound calls without performing any I/O.
type RecordingSink struct {
	mu    sync.Mutex
	calls []string
}

// NewRecordingSink returns an OfflineSink guaranteed to have zero GitHub side effects.
func NewRecordingSink() *RecordingSink {
	return &RecordingSink{}
}

func (s *RecordingSink) record(op string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, op)
}

func (s *RecordingSink) PushBranch(_ context.Context, branch string) error {
	s.record("push:" + branch)
	return nil
}

func (s *RecordingSink) OpenPR(_ context.Context, title, _, _, _ string) error {
	s.record("open_pr:" + title)
	return nil
}

func (s *RecordingSink) PostComment(_ context.Context, issueOrPR int, _ string) error {
	s.record(fmt.Sprintf("comment:%d", issueOrPR))
	return nil
}

func (s *RecordingSink) CreateIssue(_ context.Context, title, _ string) error {
	s.record("create_issue:" + title)
	return nil
}

func (s *RecordingSink) MergePR(_ context.Context, prNumber int) error {
	s.record(fmt.Sprintf("merge_pr:%d", prNumber))
	return nil
}

// CallCount returns the total number of sink calls recorded.
func (s *RecordingSink) CallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

// WorkspaceProvider provisions an isolated throwaway workspace for a single benchmark replay
// and returns a cleanup function that removes it after replay completion.
type WorkspaceProvider interface {
	CreateThrowaway(ctx context.Context, run store.Run, candidate Candidate) (workspaceDir string, cleanup func() error, err error)
}

// TempWorkspaceProvider creates isolated temporary directories (optionally cloned locally from
// RepoDir with all remotes stripped) so live repositories are never modified.
type TempWorkspaceProvider struct {
	RepoDir string
}

// CreateThrowaway creates a temporary workspace copy and returns its path and cleanup callback.
func (p *TempWorkspaceProvider) CreateThrowaway(ctx context.Context, _ store.Run, _ Candidate) (string, func() error, error) {
	tmpDir, err := os.MkdirTemp("", "factory-bench-*")
	if err != nil {
		return "", nil, fmt.Errorf("bench: create throwaway dir: %w", err)
	}
	cleanup := func() error {
		return os.RemoveAll(tmpDir)
	}

	repoDir := strings.TrimSpace(p.RepoDir)
	if repoDir != "" && isGitWorkingTree(ctx, repoDir) {
		wsDir := filepath.Join(tmpDir, "repo")
		cloneCmd := exec.CommandContext(ctx, "git", "clone", "--local", "--no-hardlinks", "--", repoDir, wsDir)
		cloneCmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		var stderr bytes.Buffer
		cloneCmd.Stderr = &stderr
		if err := cloneCmd.Run(); err != nil {
			_ = cleanup()
			return "", nil, fmt.Errorf("bench: local git clone %s: %w: %s", repoDir, err, strings.TrimSpace(stderr.String()))
		}
		// Remove origin remote so a replayed agent cannot push even to a local bare remote.
		rmRemote := exec.CommandContext(ctx, "git", "-C", wsDir, "remote", "remove", "origin")
		_ = rmRemote.Run()
		return wsDir, cleanup, nil
	}

	return tmpDir, cleanup, nil
}

func isGitWorkingTree(ctx context.Context, dir string) bool {
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--is-inside-work-tree")
	out, err := cmd.Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// ReplayRequest passes historical run context and an isolated workspace + OfflineSink to a ReplayExecutor.
type ReplayRequest struct {
	Role         string
	Run          store.Run
	Steps        []store.Step
	Artifacts    []store.Artifact
	Events       []store.Event
	Candidate    Candidate
	WorkspaceDir string
	Sink         OfflineSink
}

// ReplayOutcome captures raw execution telemetry returned by a ReplayExecutor.
type ReplayOutcome struct {
	VerifyPassed        bool
	Rounds              int
	MaxRounds           int
	DurationMS          int64
	TokensIn            int
	TokensOut           int
	EstimatedCostUSD    float64
	TruePositives       int
	FalsePositives      int
	FalseNegatives      int
	TrueNegatives       int
	ExpectedBlocking    *bool
	PredictedBlocking   *bool
	ExpectedFindings    []string
	PredictedFindings   []string
	SpecValid           bool
	CriteriaCount       int
	FilesIdentified     int
	DownstreamPassed    bool
	ActionableProposals int
	TotalClusters       int
	GuardrailViolations int
	Summary             string
	Error               string
}

// ReplayExecutor executes a single offline replay of a historical run for one candidate.
type ReplayExecutor interface {
	Replay(ctx context.Context, req ReplayRequest) (ReplayOutcome, error)
}

// SandboxReplayExecutor implements ReplayExecutor using a sandbox.Runner and harness.Registry
// in an isolated throwaway workspace with zero GitHub credentials or push/PR side effects.
type SandboxReplayExecutor struct {
	Sandbox   *sandbox.Runner
	Harnesses *harness.Registry
	Config    *config.Config
}

// Replay executes the candidate harness inside an isolated devcontainer and evaluates role output.
func (e *SandboxReplayExecutor) Replay(ctx context.Context, req ReplayRequest) (ReplayOutcome, error) {
	if e.Harnesses == nil {
		return ReplayOutcome{}, errors.New("bench: harness registry is nil")
	}
	if e.Sandbox == nil {
		return ReplayOutcome{}, errors.New("bench: sandbox runner is nil")
	}
	adapter, err := e.Harnesses.Get(req.Candidate.Harness)
	if err != nil {
		return ReplayOutcome{}, fmt.Errorf("bench: resolve harness %q: %w", req.Candidate.Harness, err)
	}

	promptText := buildReplayPrompt(req)
	promptRel := ".factory-bench-prompt.md"
	promptHostPath := filepath.Join(req.WorkspaceDir, promptRel)
	if err := os.WriteFile(promptHostPath, []byte(promptText), 0o600); err != nil {
		return ReplayOutcome{}, fmt.Errorf("bench: write replay prompt: %w", err)
	}
	defer func() { _ = os.Remove(promptHostPath) }()

	workDir := "/workspace"
	if e.Config != nil && strings.TrimSpace(e.Config.Sandbox.WorkDir) != "" {
		workDir = strings.TrimSpace(e.Config.Sandbox.WorkDir)
	}
	harnessArgs := resolveBenchHarnessArgs(e.Config, req.Role, req.Candidate.Harness)
	inv := harness.Invocation{
		PromptFile:      filepath.ToSlash(filepath.Join(workDir, promptRel)),
		Prompt:          promptText,
		Model:           req.Candidate.Model,
		ReasoningEffort: req.Candidate.ReasoningEffort,
		HarnessArgs:     harnessArgs,
		WorkDir:         workDir,
		MaxTurns:        10,
		Env:             harness.WithProcessCursorAPIKey(nil),
	}

	var cmd []string
	var extraEnv []string
	if specAdapter, ok := adapter.(harness.CommandSpecAdapter); ok {
		spec, err := specAdapter.BuildCommandSpec(inv)
		if err != nil {
			return ReplayOutcome{}, fmt.Errorf("bench: build command spec: %w", err)
		}
		cmd = spec.Command
		extraEnv = harness.EnvMapToSortedSlice(spec.Env)
	} else {
		cmd, err = adapter.BuildCommand(inv)
		if err != nil {
			return ReplayOutcome{}, fmt.Errorf("bench: build command: %w", err)
		}
	}

	benchRunID := fmt.Sprintf("bench-%s-%s", req.Role, req.Run.ID)
	start := time.Now()
	execRes, execErr := e.Sandbox.RunInSandbox(ctx, sandbox.ExecRequest{
		RunID:        benchRunID,
		WorkspaceDir: req.WorkspaceDir,
		Command:      cmd,
		WorkDir:      workDir,
		ExtraEnv:     extraEnv,
		DisableOAuth: false,
	})
	elapsedMS := time.Since(start).Milliseconds()

	parsed, _ := adapter.ParseOutput([]byte(execRes.Stdout), []byte(execRes.Stderr))

	outcome := ReplayOutcome{
		DurationMS:       elapsedMS,
		TokensIn:         parsed.TokensIn,
		TokensOut:        parsed.TokensOut,
		EstimatedCostUSD: parsed.CostUSD,
		Rounds:           1,
		MaxRounds:        2,
		Summary:          parsed.Output,
	}
	if execErr != nil {
		if !execRes.TimedOut {
			return ReplayOutcome{}, fmt.Errorf("bench: sandbox exec: %w", execErr)
		}
		outcome.Error = execErr.Error()
		return outcome, nil
	}

	switch req.Role {
	case store.BenchmarkRoleCoder:
		if execRes.ExitCode == 0 {
			var verifyCfg config.VerifyConfig
			if e.Config != nil {
				verifyCfg = e.Config.Verify
			}
			vReport, vErr := e.Sandbox.RunVerify(ctx, benchRunID, req.WorkspaceDir, verifyCfg)
			outcome.VerifyPassed = vErr == nil && vReport.Passed
		}
	case store.BenchmarkRoleReviewer:
		expectedBlocking := runHistoricallyBlockedOrReverted(req.Run, req.Events)
		predBlocking := parseReviewerBlockingPrediction(parsed.Output)
		outcome.ExpectedBlocking = &expectedBlocking
		outcome.PredictedBlocking = &predBlocking
	case store.BenchmarkRolePlanner:
		criteria, files := parsePlannerSpecCompleteness(parsed.Output)
		outcome.SpecValid = execRes.ExitCode == 0 && strings.TrimSpace(parsed.Output) != "" && (criteria > 0 || files > 0)
		outcome.CriteriaCount = criteria
		outcome.FilesIdentified = files
		outcome.DownstreamPassed = req.Run.Status == "merged"
	case store.BenchmarkRoleRetro:
		actionable, total, violations := parseRetroOutput(parsed.Output, req.Run)
		outcome.ActionableProposals = actionable
		outcome.TotalClusters = total
		outcome.GuardrailViolations = violations
	}

	return outcome, nil
}

// RunnerDeps configures dependencies for the offline benchmark Runner.
// Note: Runner intentionally has no GitHub client or token fields (Review Focus #3).
type RunnerDeps struct {
	Store             *store.Store
	Harnesses         *harness.Registry
	Executor          ReplayExecutor
	WorkspaceProvider WorkspaceProvider
	Config            *config.Config
	Logger            *slog.Logger
}

// Runner orchestrates offline historical run replays and persists role-specific scores.
type Runner struct {
	store      *store.Store
	harnesses  *harness.Registry
	executor   ReplayExecutor
	workspaces WorkspaceProvider
	cfg        *config.Config
	logger     *slog.Logger
}

// NewRunner constructs an offline benchmarking Runner.
func NewRunner(deps RunnerDeps) *Runner {
	harnesses := deps.Harnesses
	if harnesses == nil {
		harnesses = harness.NewDefaultRegistry()
	}
	ws := deps.WorkspaceProvider
	if ws == nil {
		ws = &TempWorkspaceProvider{}
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Runner{
		store:      deps.Store,
		harnesses:  harnesses,
		executor:   deps.Executor,
		workspaces: ws,
		cfg:        deps.Config,
		logger:     logger,
	}
}

// RunRequest specifies the target agent role, candidate (harness, model) pairs, and history window.
type RunRequest struct {
	Role       string
	Candidates []Candidate
	Last       int
}

// RunReplayResult records a single (candidate, historical run) replay evaluation.
type RunReplayResult struct {
	SourceRunID string         `json:"source_run_id"`
	Score       float64        `json:"score"`
	Passed      bool           `json:"passed"`
	Rounds      int            `json:"rounds"`
	DurationMS  int64          `json:"duration_ms"`
	TokensIn    int            `json:"tokens_in"`
	TokensOut   int            `json:"tokens_out"`
	CostUSD     float64        `json:"cost_usd"`
	Metrics     map[string]any `json:"metrics"`
	BenchmarkID string         `json:"benchmark_id,omitempty"`
}

// CandidateSummary aggregates replay performance across historical runs for one (harness, model).
type CandidateSummary struct {
	Harness         string            `json:"harness"`
	Model           string            `json:"model"`
	RunsEvaluated   int               `json:"runs_evaluated"`
	PassCount       int               `json:"pass_count"`
	PassRate        float64           `json:"pass_rate"`
	AvgRounds       float64           `json:"avg_rounds"`
	MedianLatencyMS int64             `json:"median_latency_ms"`
	TotalTokensIn   int               `json:"total_tokens_in"`
	TotalTokensOut  int               `json:"total_tokens_out"`
	TotalTokens     int               `json:"total_tokens"`
	TotalCostUSD    float64           `json:"total_cost_usd"`
	CostDisplay     string            `json:"cost_display"`
	MeanScore       float64           `json:"mean_score"`
	Results         []RunReplayResult `json:"results,omitempty"`
}

// ComparisonReport summarizes empirical model evaluations for a single role.
type ComparisonReport struct {
	Role          string             `json:"role"`
	RunsEvaluated int                `json:"runs_evaluated"`
	Summaries     []CandidateSummary `json:"summaries"`
	GeneratedAt   time.Time          `json:"generated_at"`
}

// Run replays the last N historical runs against each candidate in isolated throwaway
// workspaces using a zero-side-effect OfflineSink, persists each evaluation to benchmark_runs,
// and returns a sorted ComparisonReport.
func (r *Runner) Run(ctx context.Context, req RunRequest) (ComparisonReport, error) {
	if r == nil || r.store == nil {
		return ComparisonReport{}, errors.New("bench: store is required")
	}
	if r.executor == nil {
		return ComparisonReport{}, errors.New("bench: replay executor is required")
	}

	role := strings.TrimSpace(req.Role)
	if !store.IsValidBenchmarkRole(role) {
		return ComparisonReport{}, fmt.Errorf("bench: invalid role %q (expected coder|reviewer|planner|retro)", req.Role)
	}
	if len(req.Candidates) == 0 {
		return ComparisonReport{}, errors.New("bench: at least one candidate is required")
	}

	last := req.Last
	if last <= 0 {
		last = defaultLastRuns
	}

	runs, err := r.store.ListRuns(ctx, store.RunFilter{Limit: last})
	if err != nil {
		return ComparisonReport{}, fmt.Errorf("bench: list historical runs: %w", err)
	}
	if len(runs) == 0 {
		return ComparisonReport{}, errors.New("bench: no historical runs found in store")
	}

	summaries := make([]CandidateSummary, 0, len(req.Candidates))

	for _, cand := range req.Candidates {
		if err := ctx.Err(); err != nil {
			return ComparisonReport{}, err
		}

		sum := CandidateSummary{
			Harness:       cand.Harness,
			Model:         cand.Model,
			RunsEvaluated: len(runs),
			Results:       make([]RunReplayResult, 0, len(runs)),
		}
		latencies := make([]int64, 0, len(runs))
		var totalRounds int
		var totalScore float64

		for _, run := range runs {
			if err := ctx.Err(); err != nil {
				return ComparisonReport{}, err
			}

			res, err := r.replaySingle(ctx, role, cand, run)
			if err != nil {
				return ComparisonReport{}, err
			}

			if res.Passed {
				sum.PassCount++
			}
			totalRounds += res.Rounds
			latencies = append(latencies, res.DurationMS)
			sum.TotalTokensIn += res.TokensIn
			sum.TotalTokensOut += res.TokensOut
			sum.TotalTokens += res.TokensIn + res.TokensOut
			sum.TotalCostUSD += res.CostUSD
			totalScore += res.Score
			sum.Results = append(sum.Results, res)
		}

		n := float64(len(runs))
		sum.PassRate = round4(float64(sum.PassCount) / n)
		sum.AvgRounds = round4(float64(totalRounds) / n)
		sum.MedianLatencyMS = medianInt64(latencies)
		sum.MeanScore = round4(totalScore / n)
		if sum.TotalCostUSD <= 0 {
			sum.CostDisplay = "Subscription / N/A"
		} else {
			sum.CostDisplay = fmt.Sprintf("$%.4f", sum.TotalCostUSD)
		}

		summaries = append(summaries, sum)
	}

	sort.Slice(summaries, func(i, j int) bool {
		if summaries[i].MeanScore != summaries[j].MeanScore {
			return summaries[i].MeanScore > summaries[j].MeanScore
		}
		if summaries[i].PassRate != summaries[j].PassRate {
			return summaries[i].PassRate > summaries[j].PassRate
		}
		if summaries[i].MedianLatencyMS != summaries[j].MedianLatencyMS {
			return summaries[i].MedianLatencyMS < summaries[j].MedianLatencyMS
		}
		if summaries[i].Harness != summaries[j].Harness {
			return summaries[i].Harness < summaries[j].Harness
		}
		return summaries[i].Model < summaries[j].Model
	})

	return ComparisonReport{
		Role:          role,
		RunsEvaluated: len(runs),
		Summaries:     summaries,
		GeneratedAt:   time.Now().UTC(),
	}, nil
}

func (r *Runner) replaySingle(ctx context.Context, role string, cand Candidate, run store.Run) (RunReplayResult, error) {
	wsDir, cleanup, err := r.workspaces.CreateThrowaway(ctx, run, cand)
	if err != nil {
		return RunReplayResult{}, fmt.Errorf("bench: create throwaway workspace for %s (%s): %w", run.ID, cand.String(), err)
	}
	defer func() {
		if cleanup != nil {
			if rmErr := cleanup(); rmErr != nil && r.logger != nil {
				r.logger.Warn("failed to clean up bench throwaway workspace", "dir", wsDir, "error", rmErr)
			}
		}
	}()

	steps, err := r.store.ListSteps(ctx, run.ID)
	if err != nil {
		return RunReplayResult{}, fmt.Errorf("bench: list steps for run %s: %w", run.ID, err)
	}
	artifacts, err := r.store.ListArtifacts(ctx, run.ID)
	if err != nil {
		return RunReplayResult{}, fmt.Errorf("bench: list artifacts for run %s: %w", run.ID, err)
	}
	events, err := r.store.ListEvents(ctx, run.ID, 0)
	if err != nil {
		return RunReplayResult{}, fmt.Errorf("bench: list events for run %s: %w", run.ID, err)
	}

	sink := NewRecordingSink()
	outcome, err := r.executor.Replay(ctx, ReplayRequest{
		Role:         role,
		Run:          run,
		Steps:        steps,
		Artifacts:    artifacts,
		Events:       events,
		Candidate:    cand,
		WorkspaceDir: wsDir,
		Sink:         sink,
	})
	if err != nil {
		return RunReplayResult{}, fmt.Errorf("bench: replay %s with %s: %w", run.ID, cand.String(), err)
	}

	if outcome.EstimatedCostUSD < 0 || math.IsNaN(outcome.EstimatedCostUSD) || math.IsInf(outcome.EstimatedCostUSD, 0) {
		outcome.EstimatedCostUSD = 0
	}

	scoreRes, passed := evaluateOutcome(role, outcome)
	if strings.TrimSpace(outcome.Error) != "" {
		if scoreRes.Metrics == nil {
			scoreRes.Metrics = make(map[string]any)
		}
		scoreRes.Metrics["error"] = outcome.Error
	}
	metricsBytes, err := json.Marshal(scoreRes.Metrics)
	if err != nil {
		return RunReplayResult{}, fmt.Errorf("bench: marshal metrics: %w", err)
	}

	benchID := newBenchRunID()
	benchRow := store.BenchmarkRun{
		ID:               benchID,
		Role:             role,
		CandidateHarness: cand.Harness,
		CandidateModel:   cand.Model,
		SourceRunID:      run.ID,
		Score:            scoreRes.Score,
		MetricsJSON:      string(metricsBytes),
		CreatedAt:        time.Now().UTC(),
	}
	if err := r.store.SaveBenchmarkRun(ctx, benchRow); err != nil {
		return RunReplayResult{}, fmt.Errorf("bench: persist benchmark run: %w", err)
	}

	return RunReplayResult{
		SourceRunID: run.ID,
		Score:       scoreRes.Score,
		Passed:      passed,
		Rounds:      max(0, outcome.Rounds),
		DurationMS:  max(0, outcome.DurationMS),
		TokensIn:    max(0, outcome.TokensIn),
		TokensOut:   max(0, outcome.TokensOut),
		CostUSD:     outcome.EstimatedCostUSD,
		Metrics:     scoreRes.Metrics,
		BenchmarkID: benchID,
	}, nil
}

func evaluateOutcome(role string, out ReplayOutcome) (ScoreResult, bool) {
	switch role {
	case store.BenchmarkRoleCoder:
		res := ScoreCoder(CoderInput{
			VerifyPassed:     out.VerifyPassed,
			Rounds:           out.Rounds,
			MaxRounds:        out.MaxRounds,
			DurationMS:       out.DurationMS,
			EstimatedCostUSD: out.EstimatedCostUSD,
			TokensIn:         out.TokensIn,
			TokensOut:        out.TokensOut,
		})
		return res, out.VerifyPassed
	case store.BenchmarkRoleReviewer:
		res := ScoreReviewer(ReviewerInput{
			TruePositives:     out.TruePositives,
			FalsePositives:    out.FalsePositives,
			FalseNegatives:    out.FalseNegatives,
			TrueNegatives:     out.TrueNegatives,
			ExpectedBlocking:  out.ExpectedBlocking,
			PredictedBlocking: out.PredictedBlocking,
			ExpectedFindings:  out.ExpectedFindings,
			PredictedFindings: out.PredictedFindings,
		})
		passed := res.Score >= 0.5 && out.FalseNegatives == 0
		return res, passed
	case store.BenchmarkRolePlanner:
		res := ScorePlanner(PlannerInput{
			SpecValid:        out.SpecValid,
			CriteriaCount:    out.CriteriaCount,
			FilesIdentified:  out.FilesIdentified,
			DownstreamPassed: out.DownstreamPassed,
		})
		return res, out.SpecValid
	case store.BenchmarkRoleRetro:
		res := ScoreRetro(RetroInput{
			ActionableProposals: out.ActionableProposals,
			TotalClusters:       out.TotalClusters,
			GuardrailViolations: out.GuardrailViolations,
		})
		passed := out.GuardrailViolations == 0 && out.ActionableProposals > 0
		return res, passed
	default:
		return ScoreResult{}, false
	}
}

// FormatComparisonTable renders a clean aligned ASCII comparison table for CLI output.
func FormatComparisonTable(report ComparisonReport) string {
	var buf bytes.Buffer
	_, _ = fmt.Fprintf(&buf, "Benchmark Role: %s (Runs Evaluated: %d)\n\n", report.Role, report.RunsEvaluated)

	tw := tabwriter.NewWriter(&buf, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "CANDIDATE\tRUNS\tPASS RATE\tAVG ROUNDS\tMEDIAN LATENCY\tTOKENS\tCOST\tSCORE")
	for _, s := range report.Summaries {
		_, _ = fmt.Fprintf(
			tw,
			"%s:%s\t%d\t%.1f%%\t%.2f\t%dms\t%d\t%s\t%.3f\n",
			s.Harness,
			s.Model,
			s.RunsEvaluated,
			s.PassRate*100.0,
			s.AvgRounds,
			s.MedianLatencyMS,
			s.TotalTokens,
			s.CostDisplay,
			s.MeanScore,
		)
	}
	_ = tw.Flush()
	return buf.String()
}

func medianInt64(vals []int64) int64 {
	if len(vals) == 0 {
		return 0
	}
	sorted := append([]int64(nil), vals...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}

func buildReplayPrompt(req ReplayRequest) string {
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "Offline benchmark replay (role=%s, run=%s).\n", req.Role, req.Run.ID)
	_, _ = fmt.Fprintf(&b, "Issue #%d: %s\n", req.Run.IssueNumber, req.Run.IssueTitle)
	for _, ev := range req.Events {
		if ev.EventType == "issue_triggered" && strings.TrimSpace(ev.PayloadJSON) != "" {
			var payload struct {
				IssueBody string `json:"issue_body"`
			}
			if err := json.Unmarshal([]byte(ev.PayloadJSON), &payload); err == nil && strings.TrimSpace(payload.IssueBody) != "" {
				_, _ = fmt.Fprintf(&b, "\nIssue Description:\n%s\n", payload.IssueBody)
				break
			}
		}
	}
	for _, art := range req.Artifacts {
		if art.Kind == "spec" && strings.TrimSpace(art.ContentPath) != "" {
			if data, err := os.ReadFile(art.ContentPath); err == nil && len(data) > 0 {
				_, _ = fmt.Fprintf(&b, "\nSpec:\n%s\n", string(data))
				break
			}
		}
	}
	return b.String()
}

func runHistoricallyBlockedOrReverted(run store.Run, events []store.Event) bool {
	switch strings.ToLower(strings.TrimSpace(run.Status)) {
	case "rejected", "reverted", "failed", "held_for_human":
		return true
	}
	for _, ev := range events {
		et := strings.ToLower(strings.TrimSpace(ev.EventType))
		if strings.Contains(et, "reject") || strings.Contains(et, "revert") || et == "review_failed" {
			return true
		}
	}
	return false
}

func parseReviewerBlockingPrediction(output string) bool {
	var parsed struct {
		Approved         *bool    `json:"approved"`
		BlockingFindings []string `json:"blocking_findings"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(output)), &parsed); err == nil {
		if len(parsed.BlockingFindings) > 0 {
			return true
		}
		if parsed.Approved != nil {
			return !*parsed.Approved
		}
	}
	lower := strings.ToLower(output)
	return strings.Contains(lower, "blocking") || strings.Contains(lower, "reject")
}

func parsePlannerSpecCompleteness(output string) (criteria int, files int) {
	lines := strings.Split(output, "\n")
	inCriteria := false
	inFiles := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "#") {
			inCriteria = strings.Contains(lower, "acceptance") || strings.Contains(lower, "criteria")
			inFiles = strings.Contains(lower, "file") || strings.Contains(lower, "scope")
			continue
		}
		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
			if inCriteria {
				criteria++
			}
			if inFiles {
				files++
			}
		}
	}
	return criteria, files
}

func parseRetroOutput(output string, _ store.Run) (actionable, total, violations int) {
	var parsed struct {
		Proposals []struct {
			ActionType string `json:"action_type"`
			Category   string `json:"category"`
		} `json:"proposals"`
		Clusters []any `json:"clusters"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(output)), &parsed); err == nil {
		total = max(len(parsed.Clusters), len(parsed.Proposals))
		for _, p := range parsed.Proposals {
			switch p.ActionType {
			case store.RetroActionProjectPR, store.RetroActionProjectIssue, store.RetroActionCoreIssue:
				actionable++
			case "core_pr":
				violations++
			}
		}
		return actionable, total, violations
	}
	if strings.TrimSpace(output) != "" {
		return 1, 1, 0
	}
	return 0, 1, 0
}

func resolveBenchHarnessArgs(cfg *config.Config, role, candidateHarness string) []string {
	if cfg == nil {
		return nil
	}
	var roleHarness string
	var args []string
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "planner":
		roleHarness = cfg.Crew.Planner.Harness
		args = cfg.Crew.Planner.HarnessArgs
	case "coder":
		roleHarness = cfg.Crew.Coder.Harness
		args = cfg.Crew.Coder.HarnessArgs
	case "reviewer":
		roleHarness = cfg.Crew.Reviewer.Harness
		args = cfg.Crew.Reviewer.HarnessArgs
	case "retro":
		roleHarness = cfg.Retro.Harness
		args = cfg.Retro.HarnessArgs
	default:
		return nil
	}
	roleHarness = strings.TrimSpace(roleHarness)
	if roleHarness == "" {
		roleHarness = "claude-code"
	}
	if !strings.EqualFold(roleHarness, strings.TrimSpace(candidateHarness)) {
		return nil
	}
	return harness.CompactArgs(args)
}

func newBenchRunID() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("bench-%d", time.Now().UTC().UnixNano())
	}
	return "bench-" + hex.EncodeToString(buf[:])
}
