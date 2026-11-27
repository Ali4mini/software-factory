package statemachine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
	"github.com/Ali4mini/software-factory/internal/livelog"
	"github.com/Ali4mini/software-factory/internal/llmproxy"
	"github.com/Ali4mini/software-factory/internal/mcpbridge"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/risk"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/store"
)

// Lifecycle hook names emitted via PluginCaller.EmitHook.
const (
	HookRunQueued    = "on_run_queued"
	HookRunStarted   = "on_run_started"
	HookStepFinished = "on_step_finished"
	HookPROpened     = "on_pr_opened"
	HookRunFinished  = "on_run_finished"
)

// GitHub plugin RPC method names beyond pluginhost standard source/sink methods.
const (
	MethodGitHubOpenPR   = "github.open_pr"
	MethodGitHubMergePR  = "github.merge_pr"
	MethodGitHubAddLabel = "github.add_label"
)

var (
	// ErrPreempted indicates run execution was stopped due to host/CI preemption
	// and checkpointed for later resumption.
	ErrPreempted = errors.New("statemachine: run preempted")
	// ErrQuotaWaiting indicates run execution paused because a harness hit a
	// subscription/provider quota or rate-limit window and will resume later.
	ErrQuotaWaiting = errors.New("statemachine: run waiting for harness quota")
	// ErrCancelled indicates run execution was cancelled by an operator or caller context.
	ErrCancelled = errors.New("statemachine: run cancelled")
)

// SandboxRunner abstracts host-side git and sibling devcontainer operations.
type SandboxRunner interface {
	PrepareWorkspace(ctx context.Context, runID, repoHTTPS, baseBranch, branch, token string) (string, error)
	RunInSandbox(ctx context.Context, req sandbox.ExecRequest) (sandbox.ExecResult, error)
	RunVerify(ctx context.Context, runID, workspaceDir string, verify config.VerifyConfig) (sandbox.VerifyReport, error)
	DiffStats(ctx context.Context, workspaceDir, baseBranch string) (files []string, lines int, patch string, err error)
	PushBranch(ctx context.Context, workspaceDir, branch, token string) error
	CleanupRun(ctx context.Context, runID string) error
}

// containerCleaner is optionally implemented by SandboxRunner implementations
// that can tear down containers without deleting the host workspace directory
// during checkpointed preemption.
type containerCleaner interface {
	CleanupContainers(ctx context.Context, runID string) error
}

// workingTreeResetter is optionally implemented by SandboxRunner implementations
// that can reset partial dirty git working-tree edits before resuming an interrupted build.
type workingTreeResetter interface {
	ResetWorkingTree(ctx context.Context, workspaceDir string) error
}

// workspaceCommitter is optionally implemented by SandboxRunner implementations
// that commit any remaining uncommitted workspace changes (honoring git signing)
// before pushing the branch during release.
type workspaceCommitter interface {
	CommitWorkspace(ctx context.Context, workspaceDir, authorName, authorEmail, message string) error
}

// PluginCaller abstracts JSON-RPC 2.0 plugin calls and lifecycle hook dispatch.
type PluginCaller interface {
	Call(ctx context.Context, pluginName, method string, params, out any) error
	EmitHook(ctx context.Context, hook string, event any) error
}

type toolCapabilityLister interface {
	PluginsWithCapability(kind string) []string
}

// Compile-time checks guaranteeing real implementations satisfy Engine interfaces.
var (
	_ SandboxRunner        = (*sandbox.Runner)(nil)
	_ containerCleaner     = (*sandbox.Runner)(nil)
	_ workingTreeResetter  = (*sandbox.Runner)(nil)
	_ workspaceCommitter   = (*sandbox.Runner)(nil)
	_ workspaceCommitter   = (*sandbox.HostRunner)(nil)
	_ workspaceCommitter   = (*sandbox.SwitchableRunner)(nil)
	_ SandboxRunner        = (*sandbox.HostRunner)(nil)
	_ containerCleaner     = (*sandbox.HostRunner)(nil)
	_ workingTreeResetter  = (*sandbox.HostRunner)(nil)
	_ PluginCaller         = (*pluginhost.Host)(nil)
	_ toolCapabilityLister = (*pluginhost.Host)(nil)
)

// CreateIssueParams mirrors plugins/github source.create_issue request parameters.
type CreateIssueParams struct {
	Repo        string   `json:"repo,omitempty"`
	Title       string   `json:"title"`
	Body        string   `json:"body"`
	Labels      []string `json:"labels,omitempty"`
	ParentIssue int      `json:"parent_issue,omitempty"`
}

// CreateIssueResult mirrors plugins/github source.create_issue response payload.
type CreateIssueResult struct {
	IssueNumber int    `json:"issue_number"`
	URL         string `json:"url"`
}

// ListIssuesParams mirrors plugins/github source.list_issues request parameters.
type ListIssuesParams struct {
	Repo  string `json:"repo,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

// ListIssuesResult mirrors plugins/github source.list_issues response payload.
type ListIssuesResult struct {
	Issues []pluginhost.OpenIssueSummary `json:"issues"`
}

// PostCommentParams mirrors plugins/github sink.post_comment request parameters.
type PostCommentParams struct {
	Repo      string `json:"repo,omitempty"`
	IssueOrPR int    `json:"issue_or_pr"`
	Body      string `json:"body"`
}

// PostCommentResult mirrors plugins/github sink.post_comment response payload.
type PostCommentResult struct {
	CommentID int64 `json:"comment_id"`
}

// OpenPRParams mirrors plugins/github github.open_pr request parameters.
type OpenPRParams struct {
	Repo  string `json:"repo,omitempty"`
	Title string `json:"title"`
	Body  string `json:"body"`
	Head  string `json:"head"`
	Base  string `json:"base"`
	Draft bool   `json:"draft"`
}

// OpenPRResult mirrors plugins/github github.open_pr response payload.
type OpenPRResult struct {
	PRNumber int    `json:"pr_number"`
	URL      string `json:"url"`
}

// MergePRParams mirrors plugins/github github.merge_pr request parameters.
type MergePRParams struct {
	Repo        string `json:"repo,omitempty"`
	PRNumber    int    `json:"pr_number"`
	MergeMethod string `json:"merge_method,omitempty"`
	CommitTitle string `json:"commit_title,omitempty"`
}

// MergePRResult mirrors plugins/github github.merge_pr response payload.
type MergePRResult struct {
	Merged bool   `json:"merged"`
	SHA    string `json:"sha"`
}

// AddLabelParams mirrors plugins/github github.add_label request parameters.
type AddLabelParams struct {
	Repo      string   `json:"repo,omitempty"`
	IssueOrPR int      `json:"issue_or_pr"`
	Labels    []string `json:"labels"`
}

// AddLabelResult mirrors plugins/github github.add_label response payload.
type AddLabelResult struct {
	OK bool `json:"ok"`
}

// EngineDeps configures dependencies for the checkpointed run state machine.
type EngineDeps struct {
	Config         *config.Config
	Store          *store.Store
	Sandbox        SandboxRunner
	Plugins        PluginCaller
	Harnesses      *harness.Registry
	ArtifactDir    string
	GitHubToken    string
	RepoHTTPS      string
	GitHubPlugin   string
	MCPBridge      *mcpbridge.Bridge
	ToolBinaryPath string
	LLMProxy       *llmproxy.Proxy
	LLMProxyURL    string
	LLMProxyBudget llmproxy.Budget
	VerifyGate     *VerifyGate
	LiveLogs       *livelog.Hub
	Logger         *slog.Logger
}

// Engine executes runs through the checkpointed state machine:
// spec -> build -> verify -> review -> release.
type Engine struct {
	cfgPtr         atomic.Pointer[config.Config]
	store          *store.Store
	sandbox        SandboxRunner
	plugins        PluginCaller
	harnesses      *harness.Registry
	artifactDir    string
	githubToken    string
	repoHTTPS      string
	githubPlugin   string
	mcpBridge      *mcpbridge.Bridge
	toolBinaryPath string
	llmProxy       *llmproxy.Proxy
	llmProxyURL    string
	llmProxyBudget llmproxy.Budget
	verifyGate     *VerifyGate
	liveLogs       *livelog.Hub
	logger         *slog.Logger
}

// NewEngine constructs a checkpointed run state machine Engine.
func NewEngine(deps EngineDeps) *Engine {
	harnesses := deps.Harnesses
	if harnesses == nil {
		harnesses = harness.NewDefaultRegistry()
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	artifactDir := strings.TrimSpace(deps.ArtifactDir)
	if artifactDir == "" {
		artifactDir = filepath.Join(os.TempDir(), "factory-artifacts")
	}
	ghPlugin := resolvePluginName(deps.GitHubPlugin, "github")
	repoHTTPS := strings.TrimSpace(deps.RepoHTTPS)
	if repoHTTPS == "" && deps.Config != nil && strings.TrimSpace(deps.Config.Project.Repo) != "" {
		repoHTTPS = "https://github.com/" + strings.TrimSpace(deps.Config.Project.Repo) + ".git"
	}
	verifyGate := deps.VerifyGate
	if verifyGate == nil {
		limit := DefaultVerifyConcurrency
		if deps.Config != nil && deps.Config.Concurrency.VerifySlots > 0 {
			limit = deps.Config.Concurrency.VerifySlots
		}
		verifyGate = NewVerifyGate(limit)
	}

	eng := &Engine{
		store:          deps.Store,
		sandbox:        deps.Sandbox,
		plugins:        deps.Plugins,
		harnesses:      harnesses,
		artifactDir:    artifactDir,
		githubToken:    deps.GitHubToken,
		repoHTTPS:      repoHTTPS,
		githubPlugin:   ghPlugin,
		mcpBridge:      deps.MCPBridge,
		toolBinaryPath: strings.TrimSpace(deps.ToolBinaryPath),
		llmProxy:       deps.LLMProxy,
		llmProxyURL:    strings.TrimRight(strings.TrimSpace(deps.LLMProxyURL), "/"),
		llmProxyBudget: deps.LLMProxyBudget,
		verifyGate:     verifyGate,
		liveLogs:       deps.LiveLogs,
		logger:         logger,
	}
	if deps.Config != nil {
		eng.cfgPtr.Store(deps.Config)
	}
	return eng
}

// SetConfig atomically updates the configuration applied to newly started runs.
func (e *Engine) SetConfig(cfg *config.Config) {
	if e == nil || cfg == nil {
		return
	}
	e.cfgPtr.Store(cfg)
}

func (e *Engine) currentConfig() *config.Config {
	if e == nil {
		return nil
	}
	return e.cfgPtr.Load()
}

// VerifyGate returns the heavy-tier verify concurrency gate used by the engine.
func (e *Engine) VerifyGate() *VerifyGate {
	return e.verifyGate
}

type agentRuntimeOptions struct {
	toolBinaryPath   string
	toolBridgeSocket string
	mcpConfigPath    string
	llmProxyURL      string
	llmProxyToken    string
	sessionDir       string
	sessionID        string
	persistSession   bool
}

type stepSummary struct {
	Summary               string   `json:"summary,omitempty"`
	FailureReason         string   `json:"failure_reason,omitempty"`
	QuotaWaiting          bool     `json:"quota_waiting,omitempty"`
	QuotaHarness          string   `json:"quota_harness,omitempty"`
	RiskFlag              bool                        `json:"risk_flag,omitempty"`
	RiskReason            string                      `json:"risk_reason,omitempty"`
	Questions             []string                    `json:"questions,omitempty"`
	QuestionOptions       []pluginhost.QuestionOption `json:"question_options,omitempty"`
	ChildIssues           []int                       `json:"child_issues,omitempty"`
	BlockingFindings      []string `json:"blocking_findings,omitempty"`
	VerifySummary         string   `json:"verify_summary,omitempty"`
	ReviewSummary         string   `json:"review_summary,omitempty"`
	PRNumber              int      `json:"pr_number,omitempty"`
	PRURL                 string   `json:"pr_url,omitempty"`
	SessionID             string   `json:"session_id,omitempty"`
	RawOutputArtifactID   string   `json:"raw_output_artifact_id,omitempty"`
	RawOutputArtifactKind string   `json:"raw_output_artifact_kind,omitempty"`
	RawOutputArtifactPath string   `json:"raw_output_artifact_path,omitempty"`
	RawOutputPreview      string   `json:"raw_output_preview,omitempty"`
	Truncated             bool     `json:"truncated,omitempty"`
	ExitCode              *int     `json:"exit_code,omitempty"`
}

type rawOutputRef struct {
	StepID       string
	ArtifactID   string
	ArtifactKind string
	ArtifactPath string
	Preview      string
	Truncated    bool
	ExitCode     int
	Captured     bool
	SessionID    string
}

func applyRawOutput(sum stepSummary, ref rawOutputRef) stepSummary {
	if ref.SessionID != "" {
		sum.SessionID = ref.SessionID
	}
	if !ref.Captured {
		return sum
	}
	sum.RawOutputArtifactID = ref.ArtifactID
	sum.RawOutputArtifactKind = ref.ArtifactKind
	sum.RawOutputArtifactPath = ref.ArtifactPath
	sum.RawOutputPreview = ref.Preview
	sum.Truncated = ref.Truncated
	code := ref.ExitCode
	sum.ExitCode = &code
	return sum
}

type runContextData struct {
	issueBody          string
	issueLabels        []string
	humanAnswers       []string
	hasQueuedEvent     bool
	specCompleted      bool
	specMarkdown       string
	plannerRiskFlag    bool
	plannerRiskReason  string
	plannerSessionID   string
	reviewCompleted    bool
	verifySummary      string
	reviewSummary      string
	coderRiskFlag      bool
	coderRiskReason    string
	reviewerRiskFlag   bool
	reviewerRiskReason string
	lastRerunAt        time.Time
	steps              []store.Step
}

// ResumeWaitingHuman records a human clarification answer for a waiting_human run
// and transitions the run back to queued so the scheduler can resume planning.
func (e *Engine) ResumeWaitingHuman(ctx context.Context, runID, answer, actorID string) error {
	if e.store == nil {
		return errors.New("statemachine: store is nil")
	}
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return errors.New("statemachine: answer must not be empty")
	}
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		actorID = "human"
	}

	run, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return fmt.Errorf("statemachine: get run %s: %w", runID, err)
	}
	if run.Status != "waiting_human" {
		return fmt.Errorf("statemachine: run %s status is %q, want waiting_human", runID, run.Status)
	}

	e.appendEvent(ctx, run.ID, "", "human_answer", "human", actorID, map[string]any{
		"answer": answer,
	})

	run.Status = "queued"
	if err := e.store.UpdateRun(ctx, *run); err != nil {
		return fmt.Errorf("statemachine: requeue waiting_human run %s: %w", runID, err)
	}

	e.appendEvent(ctx, run.ID, "", "run_queued", "human", actorID, map[string]any{
		"reason": "human_answer",
	})
	e.emitHook(ctx, HookRunQueued, map[string]any{
		"run_id":       run.ID,
		"issue_number": run.IssueNumber,
		"reason":       "human_answer",
		"actor_id":     actorID,
	})
	return nil
}

// ExecuteRun executes a single run from its last completed step checkpoint through
// spec -> build -> verify -> review -> release, guaranteeing sandbox cleanup on
// every terminal, paused, preempted, or cancelled exit path.
func (e *Engine) ExecuteRun(ctx context.Context, runID string) error {
	cfg := e.currentConfig()
	if cfg == nil || e.store == nil || e.sandbox == nil || e.plugins == nil {
		return errors.New("statemachine: engine dependencies (Config, Store, Sandbox, Plugins) are required")
	}

	run, err := e.store.GetRun(ctx, runID)
	if err != nil {
		if ctx.Err() != nil {
			bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if bgRun, bgErr := e.store.GetRun(bgCtx, runID); bgErr == nil && !isTerminalStatus(bgRun.Status) {
				return e.handleInterrupted(ctx, bgRun, nil, func(preserveWorkspace bool) {
					cleanupCtx, cCancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cCancel()
					if preserveWorkspace {
						if cc, ok := e.sandbox.(containerCleaner); ok {
							_ = cc.CleanupContainers(cleanupCtx, bgRun.ID)
							return
						}
					}
					_ = e.sandbox.CleanupRun(cleanupCtx, bgRun.ID)
				})
			}
		}
		return fmt.Errorf("statemachine: get run %s: %w", runID, err)
	}
	if isTerminalStatus(run.Status) {
		return nil
	}

	var activeStep *store.Step
	cleanedUp := false
	cleanup := func(preserveWorkspace bool) {
		if cleanedUp {
			return
		}
		cleanedUp = true
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if preserveWorkspace {
			if cc, ok := e.sandbox.(containerCleaner); ok {
				if rmErr := cc.CleanupContainers(cleanupCtx, run.ID); rmErr != nil {
					e.logger.Warn("sandbox container cleanup failed", "run_id", run.ID, "error", rmErr)
				}
				return
			}
		}
		if rmErr := e.sandbox.CleanupRun(cleanupCtx, run.ID); rmErr != nil {
			e.logger.Warn("sandbox cleanup failed", "run_id", run.ID, "error", rmErr)
		}
		if !preserveWorkspace && run.Status != "waiting_human" && run.Status != "waiting_quota" && run.Status != "preempted" {
			if artDir := strings.TrimSpace(e.artifactDir); artDir != "" {
				_ = os.RemoveAll(filepath.Join(filepath.Dir(filepath.Clean(artDir)), "sessions", run.ID))
			}
		}
	}
	cleanupOnce := func() { cleanup(false) }
	defer cleanupOnce()

	if ctx.Err() != nil {
		return e.handleInterrupted(ctx, run, activeStep, cleanup)
	}

	rctx, err := e.loadRunContext(ctx, run.ID)
	if err != nil {
		if ctx.Err() != nil {
			return e.handleInterrupted(ctx, run, activeStep, cleanup)
		}
		return fmt.Errorf("statemachine: load run context %s: %w", run.ID, err)
	}

	if !rctx.hasQueuedEvent {
		e.appendEvent(ctx, run.ID, "", "run_queued", "system", "engine", map[string]any{
			"issue_number": run.IssueNumber,
		})
		e.emitHook(ctx, HookRunQueued, map[string]any{
			"run_id":       run.ID,
			"issue_number": run.IssueNumber,
			"issue_title":  run.IssueTitle,
		})
	}

	if strings.TrimSpace(run.Branch) == "" {
		run.Branch = fmt.Sprintf("%sissue-%d", cfg.Project.BranchPrefix, run.IssueNumber)
	}
	run.AttemptCount++
	run.Status = "running"
	run.SandboxMode = cfg.Sandbox.EffectiveMode()
	if err := e.persistRun(ctx, run, activeStep, cleanup, fmt.Sprintf("mark run %s running", run.ID)); err != nil {
		return err
	}
	e.appendEvent(ctx, run.ID, "", "run_started", "system", "engine", map[string]any{
		"attempt":      run.AttemptCount,
		"branch":       run.Branch,
		"sandbox_mode": run.SandboxMode,
	})

	workspaceDir, err := e.sandbox.PrepareWorkspace(
		ctx,
		run.ID,
		e.repoHTTPS,
		cfg.Project.DefaultBranch,
		run.Branch,
		e.githubToken,
	)
	if err != nil {
		if ctx.Err() != nil {
			return e.handleInterrupted(ctx, run, activeStep, cleanup)
		}
		return e.failRun(ctx, run, nil, cleanupOnce, fmt.Sprintf("prepare workspace failed: %v", err))
	}

	e.emitHook(ctx, HookRunStarted, map[string]any{
		"run_id":       run.ID,
		"issue_number": run.IssueNumber,
		"branch":       run.Branch,
		"attempt":      run.AttemptCount,
	})

	projectRules := loadProjectRules(workspaceDir)

	var agentRT agentRuntimeOptions
	if e.mcpBridge != nil {
		if lister, ok := e.plugins.(toolCapabilityLister); ok {
			if toolPlugins := lister.PluginsWithCapability("tool"); len(toolPlugins) > 0 {
				handle, bErr := e.mcpBridge.StartForRun(ctx, run.ID, toolPlugins)
				if bErr != nil {
					return e.failRun(ctx, run, nil, cleanupOnce, fmt.Sprintf("start mcp bridge failed: %v", bErr))
				}
				defer func() {
					if cErr := handle.Close(); cErr != nil {
						e.logger.Warn("failed to close mcp bridge", "run_id", run.ID, "error", cErr)
					}
				}()
				agentRT.toolBinaryPath = e.toolBinaryPath
				agentRT.toolBridgeSocket = handle.SocketPath
				agentRT.mcpConfigPath = handle.MCPConfigPath
			}
		}
	}
	if e.llmProxy != nil {
		tok, revoke := e.llmProxy.IssueRunToken(run.ID, e.llmProxyBudget)
		defer revoke()
		agentRT.llmProxyURL = e.llmProxyURL
		agentRT.llmProxyToken = tok
	}

	// --- Step 1: spec (Planner) ---
	specMarkdown := rctx.specMarkdown
	plannerRiskFlag := rctx.plannerRiskFlag
	plannerRiskReason := rctx.plannerRiskReason

	if rctx.specCompleted {
		e.appendEvent(ctx, run.ID, "", "checkpoint_resumed", "system", "engine", map[string]any{
			"skipped_step": "spec",
		})
	} else {
		if ctx.Err() != nil {
			return e.handleInterrupted(ctx, run, activeStep, cleanup)
		}
		run.CurrentStep = "spec"
		if err := e.persistRun(ctx, run, activeStep, cleanup, "update run current_step=spec"); err != nil {
			return err
		}

		plannerPlugin := resolvePluginName(cfg.Crew.Planner.Plugin, "planner")
		plannerHarness, plannerModel, plannerEffort := resolveRoleTier(cfg.Crew.Planner, 0)
		specStep := store.Step{
			ID:        newID("step"),
			RunID:     run.ID,
			StepName:  "spec",
			TierIndex: 0,
			Round:     1,
			Status:    "running",
			Harness:   plannerHarness,
			Model:     plannerModel,
			StartedAt: time.Now().UTC(),
		}
		activeStep = &specStep
		if err := e.persistStep(ctx, run, specStep, activeStep, cleanup, "save running spec step"); err != nil {
			return err
		}

		specRT := agentRT
		if artDir := strings.TrimSpace(e.artifactDir); artDir != "" && plannerHarness == "codex" && !strings.EqualFold(strings.TrimSpace(cfg.Sandbox.Backend), "host") {
			specRT.sessionDir = filepath.Join(filepath.Dir(filepath.Clean(artDir)), "sessions", run.ID, "spec")
			specRT.persistSession = true
			specRT.sessionID = strings.TrimSpace(rctx.plannerSessionID)
		}

		planParams := pluginhost.AgentRunParams{
			RunID:              run.ID,
			Step:               "spec",
			WorkspaceDir:       workspaceDir,
			IssueNumber:        run.IssueNumber,
			IssueTitle:         run.IssueTitle,
			IssueBody:          rctx.issueBody,
			ExistingOpenIssues: e.listOpenIssues(ctx, cfg.Project.Repo, run.IssueNumber),
			HumanAnswers:       rctx.humanAnswers,
			ResumeSession:      specRT.sessionID != "",
			ProjectRules:       projectRules,
			IssueLabels:        rctx.issueLabels,
			Harness:            plannerHarness,
			Model:              plannerModel,
			Round:              1,
		}
		planRes, planRaw, err := e.runAgentStep(ctx, run, &specStep, workspaceDir, plannerPlugin, planParams, plannerEffort, harnessArgsForSelection(cfg.Crew.Planner, plannerHarness), specRT)
		if specRT.sessionID != "" && (err != nil || planRes.Status == "failed") && ctx.Err() == nil {
			var qErr *harness.QuotaError
			if err == nil || !errors.As(err, &qErr) {
				e.logger.Warn("planner session resume failed, falling back to fresh session", "run_id", run.ID, "session_id", specRT.sessionID, "error", err)
				specRT.sessionID = ""
				planParams.ResumeSession = false
				planRes, planRaw, err = e.runAgentStep(ctx, run, &specStep, workspaceDir, plannerPlugin, planParams, plannerEffort, harnessArgsForSelection(cfg.Crew.Planner, plannerHarness), specRT)
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				return e.handleInterrupted(ctx, run, activeStep, cleanup)
			}
			var qErr *harness.QuotaError
			if errors.As(err, &qErr) {
				return e.handleQuotaWaiting(ctx, run, activeStep, cleanup, qErr)
			}
			return e.failRun(ctx, run, activeStep, cleanupOnce, fmt.Sprintf("planner step failed: %v", err), planRaw)
		}

		now := time.Now().UTC()
		specStep.TokensIn = planRes.Usage.TokensIn
		specStep.TokensOut = planRes.Usage.TokensOut
		specStep.CacheReadTokens = planRes.Usage.CacheReadTokens
		specStep.CacheCreationTokens = planRes.Usage.CacheCreationTokens
		specStep.CacheHits = planRes.Usage.CacheHits
		specStep.EstimatedCostUSD = planRes.Usage.CostUSD
		specStep.FinishedAt = &now

		// Case A: waiting_human — post questions, add waiting_label, free sandbox, pause cleanly.
		if planRes.Status == "waiting_human" || len(planRes.Questions) > 0 {
			commentBody := formatQuestionsComment(planRes.Questions, planRes.Summary)
			if err := e.postComment(ctx, run.IssueNumber, commentBody); err != nil {
				e.logger.Warn("failed to post waiting_human questions comment", "run_id", run.ID, "error", err)
			}
			if waitLabel := strings.TrimSpace(cfg.Project.WaitingLabel); waitLabel != "" {
				if err := e.addLabels(ctx, run.IssueNumber, []string{waitLabel}); err != nil {
					e.logger.Warn("failed to add waiting label", "run_id", run.ID, "error", err)
				}
			}

			specStep.Status = "waiting_human"
			specStep.SummaryJSON = mustJSON(applyRawOutput(stepSummary{
				Summary:         planRes.Summary,
				Questions:       planRes.Questions,
				QuestionOptions: planRes.QuestionOptions,
			}, planRaw))
			if err := e.persistStep(ctx, run, specStep, activeStep, cleanup, "save waiting_human spec step"); err != nil {
				return err
			}
			activeStep = nil

			cleanupOnce()

			run.Status = "waiting_human"
			if err := e.persistRun(ctx, run, activeStep, cleanup, "mark run waiting_human"); err != nil {
				return err
			}
			e.appendEvent(ctx, run.ID, specStep.ID, "waiting_human", "agent", plannerPlugin, map[string]any{
				"questions":        planRes.Questions,
				"question_options": planRes.QuestionOptions,
				"summary":          planRes.Summary,
			})
			e.emitHook(ctx, HookStepFinished, map[string]any{
				"run_id":  run.ID,
				"step":    "spec",
				"step_id": specStep.ID,
				"status":  "waiting_human",
			})
			return nil
		}

		// Case B: child_issues — decompose oversized issue into atomic child issues and finish parent run.
		if len(planRes.ChildIssues) > 0 {
			createdNums := make([]int, 0, len(planRes.ChildIssues))
			createdURLs := make([]string, 0, len(planRes.ChildIssues))
			for _, ci := range planRes.ChildIssues {
				var labels []string
				if cfg.Project.AutoLabelChildren {
					labels = ensureLabel(ci.Labels, cfg.Project.TriggerLabel)
				} else {
					labels = removeLabel(ci.Labels, cfg.Project.TriggerLabel)
				}
				var created CreateIssueResult
				if err := e.plugins.Call(ctx, e.githubPlugin, pluginhost.MethodSourceCreateIssue, CreateIssueParams{
					Repo:        cfg.Project.Repo,
					Title:       ci.Title,
					Body:        ci.Body,
					Labels:      labels,
					ParentIssue: run.IssueNumber,
				}, &created); err != nil {
					if ctx.Err() != nil {
						return e.handleInterrupted(ctx, run, activeStep, cleanup)
					}
					return e.failRun(ctx, run, activeStep, cleanupOnce, fmt.Sprintf("create child issue %q failed: %v", ci.Title, err), planRaw)
				}
				createdNums = append(createdNums, created.IssueNumber)
				createdURLs = append(createdURLs, created.URL)
			}

			summaryComment := formatSplitSummaryComment(planRes.ChildIssues, createdNums, createdURLs, cfg.Project.AutoLabelChildren, cfg.Project.TriggerLabel)
			if err := e.postComment(ctx, run.IssueNumber, summaryComment); err != nil {
				e.logger.Warn("failed to post split summary comment", "run_id", run.ID, "error", err)
			}

			specStep.Status = "completed"
			specStep.SummaryJSON = mustJSON(applyRawOutput(stepSummary{
				Summary:     planRes.Summary,
				ChildIssues: createdNums,
			}, planRaw))
			if err := e.persistStep(ctx, run, specStep, activeStep, cleanup, "save split spec step"); err != nil {
				return err
			}
			activeStep = nil

			cleanupOnce()

			doneAt := time.Now().UTC()
			run.Status = "done"
			run.FinishedAt = &doneAt
			if err := e.persistRun(ctx, run, activeStep, cleanup, "mark split parent run done"); err != nil {
				return err
			}
			e.appendEvent(ctx, run.ID, specStep.ID, "issue_split", "agent", plannerPlugin, map[string]any{
				"child_issues": createdNums,
				"urls":         createdURLs,
			})
			e.emitHook(ctx, HookStepFinished, map[string]any{
				"run_id":  run.ID,
				"step":    "spec",
				"step_id": specStep.ID,
				"status":  "completed",
			})
			e.emitHook(ctx, HookRunFinished, map[string]any{
				"run_id":       run.ID,
				"issue_number": run.IssueNumber,
				"status":       run.Status,
				"child_issues": createdNums,
			})
			return nil
		}

		// Case C: planner failed.
		if planRes.Status == "failed" || planRes.Status == "needs_human" {
			specStep.Status = "failed"
			specStep.SummaryJSON = mustJSON(applyRawOutput(stepSummary{Summary: planRes.Summary}, planRaw))
			if err := e.persistStep(ctx, run, specStep, activeStep, cleanup, "save failed spec step"); err != nil {
				return err
			}
			e.emitHook(ctx, HookStepFinished, map[string]any{
				"run_id":  run.ID,
				"step":    "spec",
				"step_id": specStep.ID,
				"status":  "failed",
			})
			activeStep = nil
			return e.failRun(ctx, run, nil, cleanupOnce, fmt.Sprintf("planner returned %s: %s", planRes.Status, planRes.Summary), planRaw)
		}

		// Case D: spec ready — save artifact & checkpoint step.
		specMarkdown = planRes.SpecMarkdown
		plannerRiskFlag = planRes.RiskFlag
		plannerRiskReason = planRes.RiskReason

		if _, err := e.saveArtifact(ctx, run.ID, specStep.ID, "spec", "md", []byte(specMarkdown), map[string]any{
			"summary": planRes.Summary,
		}); err != nil {
			if ctx.Err() != nil {
				return e.handleInterrupted(ctx, run, activeStep, cleanup)
			}
			return fmt.Errorf("statemachine: save spec artifact: %w", err)
		}

		specStep.Status = "completed"
		specStep.SummaryJSON = mustJSON(applyRawOutput(stepSummary{
			Summary:    planRes.Summary,
			RiskFlag:   planRes.RiskFlag,
			RiskReason: planRes.RiskReason,
		}, planRaw))
		if err := e.persistStep(ctx, run, specStep, activeStep, cleanup, "save completed spec step"); err != nil {
			return err
		}
		activeStep = nil
		e.appendEvent(ctx, run.ID, specStep.ID, "step_finished", "agent", plannerPlugin, map[string]any{
			"step":    "spec",
			"status":  "completed",
			"summary": planRes.Summary,
		})
		e.emitHook(ctx, HookStepFinished, map[string]any{
			"run_id":  run.ID,
			"step":    "spec",
			"step_id": specStep.ID,
			"status":  "completed",
		})
	}

	// --- Steps 2-4: Bounded build -> verify -> review loop with tier escalation ---
	var (
		changedFiles       []string
		linesChanged       int
		diffPatch          string
		verifySummary      = rctx.verifySummary
		reviewSummary      = rctx.reviewSummary
		coderRiskFlag      = rctx.coderRiskFlag
		coderRiskReason    = rctx.coderRiskReason
		reviewerRiskFlag   = rctx.reviewerRiskFlag
		reviewerRiskReason = rctx.reviewerRiskReason
		reviewPassed       = rctx.reviewCompleted
	)

	if rctx.reviewCompleted {
		e.appendEvent(ctx, run.ID, "", "checkpoint_resumed", "system", "engine", map[string]any{
			"skipped_step": "review",
		})
	} else {
		tiers := cfg.Crew.Coder.Tiers
		if len(tiers) == 0 {
			return e.failRun(ctx, run, nil, cleanupOnce, "no coder model tiers configured")
		}
		maxRounds := cfg.Crew.MaxRoundsPerTier
		if maxRounds < 1 {
			maxRounds = 1
		}

		coderPlugin := resolvePluginName(cfg.Crew.Coder.Plugin, "coder")
		reviewerPlugin := resolvePluginName(cfg.Crew.Reviewer.Plugin, "reviewer")

		startTier := run.CurrentTier
		if startTier < 0 {
			startTier = 0
		}

		priorFailure := ""
		var lastRawRef rawOutputRef
		for tierIndex := startTier; tierIndex < len(tiers); tierIndex++ {
			coderHarness, coderModel, coderEffort := resolveRoleTier(cfg.Crew.Coder, tierIndex)
			revHarness, revModel, revEffort := resolveRoleTier(cfg.Crew.Reviewer, tierIndex)

			if tierIndex != run.CurrentTier {
				run.CurrentTier = tierIndex
				if err := e.persistRun(ctx, run, activeStep, cleanup, fmt.Sprintf("persist tier escalation %d", tierIndex)); err != nil {
					return err
				}
				escalationPayload := map[string]any{
					"tier_index": tierIndex,
					"harness":    coderHarness,
					"model":      coderModel,
				}
				if coderEffort != "" {
					escalationPayload["reasoning_effort"] = coderEffort
				}
				e.appendEvent(ctx, run.ID, "", "tier_escalated", "system", "engine", escalationPayload)
			}

			startRound := 1
			if tierIndex == startTier {
				var restoredFailure string
				startRound, restoredFailure = resumeRoundState(rctx.steps, tierIndex, maxRounds, rctx.lastRerunAt)
				if priorFailure == "" && restoredFailure != "" {
					priorFailure = restoredFailure
				}
			}

			for round := startRound; round <= maxRounds; round++ {
				if ctx.Err() != nil {
					return e.handleInterrupted(ctx, run, activeStep, cleanup)
				}

				skipBuild := hasUnresolvedCompletedStep(rctx.steps, "build", tierIndex, round, rctx.lastRerunAt, "verify", "review")
				skipVerify := hasUnresolvedCompletedStep(rctx.steps, "verify", tierIndex, round, rctx.lastRerunAt, "review")

				// 2a. build (Coder)
				if !skipBuild && !skipVerify {
					// When resuming an interrupted build step on a reused workspace,
					// reset partial dirty git state before launching the coder again.
					if hasInterruptedStep(rctx.steps, "build", tierIndex, round) {
						if resetter, ok := e.sandbox.(workingTreeResetter); ok {
							if resetErr := resetter.ResetWorkingTree(ctx, workspaceDir); resetErr != nil {
								if ctx.Err() != nil {
									return e.handleInterrupted(ctx, run, activeStep, cleanup)
								}
								return e.failRun(ctx, run, nil, cleanupOnce, fmt.Sprintf("reset dirty workspace before build resume: %v", resetErr))
							}
						}
					}

					run.CurrentStep = "build"
					if err := e.persistRun(ctx, run, activeStep, cleanup, "update run current_step=build"); err != nil {
						return err
					}

					buildStep := store.Step{
						ID:        newID("step"),
						RunID:     run.ID,
						StepName:  "build",
						TierIndex: tierIndex,
						Round:     round,
						Status:    "running",
						Harness:   coderHarness,
						Model:     coderModel,
						StartedAt: time.Now().UTC(),
					}
					activeStep = &buildStep
					if err := e.persistStep(ctx, run, buildStep, activeStep, cleanup, "save running build step"); err != nil {
						return err
					}

					codeRes, buildRaw, err := e.runAgentStep(ctx, run, &buildStep, workspaceDir, coderPlugin, pluginhost.AgentRunParams{
						RunID:        run.ID,
						Step:         "build",
						WorkspaceDir: workspaceDir,
						IssueNumber:  run.IssueNumber,
						IssueTitle:   run.IssueTitle,
						IssueBody:    rctx.issueBody,
						HumanAnswers: rctx.humanAnswers,
						SpecMarkdown: specMarkdown,
						ProjectRules: projectRules,
						PriorFailure: priorFailure,
						Harness:      coderHarness,
						Model:        coderModel,
						Round:        round,
					}, coderEffort, harnessArgsForSelection(cfg.Crew.Coder, coderHarness), agentRT)
					if err != nil {
						if ctx.Err() != nil {
							return e.handleInterrupted(ctx, run, activeStep, cleanup)
						}
						var qErr *harness.QuotaError
						if errors.As(err, &qErr) {
							return e.handleQuotaWaiting(ctx, run, activeStep, cleanup, qErr)
						}
						priorFailure = fmt.Sprintf("coder error (tier %d round %d): %v", tierIndex, round, err)
						lastRawRef = buildRaw
						now := time.Now().UTC()
						buildStep.Status = "failed"
						buildStep.FinishedAt = &now
						buildStep.SummaryJSON = mustJSON(applyRawOutput(stepSummary{
							Summary:       err.Error(),
							FailureReason: priorFailure,
						}, buildRaw))
						if pErr := e.persistStep(ctx, run, buildStep, activeStep, cleanup, "save failed build step"); pErr != nil {
							return pErr
						}
						activeStep = nil
						e.emitHook(ctx, HookStepFinished, map[string]any{
							"run_id":  run.ID,
							"step":    "build",
							"step_id": buildStep.ID,
							"status":  "failed",
							"tier":    tierIndex,
							"round":   round,
						})
						continue
					}

					now := time.Now().UTC()
					buildStep.TokensIn = codeRes.Usage.TokensIn
					buildStep.TokensOut = codeRes.Usage.TokensOut
					buildStep.CacheReadTokens = codeRes.Usage.CacheReadTokens
					buildStep.CacheCreationTokens = codeRes.Usage.CacheCreationTokens
					buildStep.CacheHits = codeRes.Usage.CacheHits
					buildStep.EstimatedCostUSD = codeRes.Usage.CostUSD
					buildStep.FinishedAt = &now

					if codeRes.RiskFlag {
						coderRiskFlag = true
						coderRiskReason = appendReason(coderRiskReason, codeRes.RiskReason)
					}

					if codeRes.Status == "failed" || codeRes.Status == "needs_human" {
						priorFailure = fmt.Sprintf("coder failed: %s", codeRes.Summary)
						lastRawRef = buildRaw
						buildStep.Status = "failed"
						buildStep.SummaryJSON = mustJSON(applyRawOutput(stepSummary{
							Summary:       codeRes.Summary,
							FailureReason: priorFailure,
							RiskFlag:      codeRes.RiskFlag,
							RiskReason:    codeRes.RiskReason,
						}, buildRaw))
						if pErr := e.persistStep(ctx, run, buildStep, activeStep, cleanup, "save failed build step"); pErr != nil {
							return pErr
						}
						activeStep = nil
						e.appendEvent(ctx, run.ID, buildStep.ID, "step_finished", "agent", coderPlugin, map[string]any{
							"step":    "build",
							"status":  "failed",
							"tier":    tierIndex,
							"round":   round,
							"summary": codeRes.Summary,
						})
						e.emitHook(ctx, HookStepFinished, map[string]any{
							"run_id":  run.ID,
							"step":    "build",
							"step_id": buildStep.ID,
							"status":  "failed",
							"tier":    tierIndex,
							"round":   round,
						})
						continue
					}

					buildStep.Status = "completed"
					buildStep.SummaryJSON = mustJSON(applyRawOutput(stepSummary{
						Summary:    codeRes.Summary,
						RiskFlag:   codeRes.RiskFlag,
						RiskReason: codeRes.RiskReason,
					}, buildRaw))
					if err := e.persistStep(ctx, run, buildStep, activeStep, cleanup, "save completed build step"); err != nil {
						return err
					}
					activeStep = nil
					e.appendEvent(ctx, run.ID, buildStep.ID, "step_finished", "agent", coderPlugin, map[string]any{
						"step":    "build",
						"status":  "completed",
						"tier":    tierIndex,
						"round":   round,
						"summary": codeRes.Summary,
					})
					e.emitHook(ctx, HookStepFinished, map[string]any{
						"run_id":  run.ID,
						"step":    "build",
						"step_id": buildStep.ID,
						"status":  "completed",
						"tier":    tierIndex,
						"round":   round,
					})
				}

				// 2b. verify (Deterministic checks)
				if !skipVerify {
					if ctx.Err() != nil {
						return e.handleInterrupted(ctx, run, activeStep, cleanup)
					}
					run.CurrentStep = "verify"
					if err := e.persistRun(ctx, run, activeStep, cleanup, "update run current_step=verify"); err != nil {
						return err
					}

					verifyStep := store.Step{
						ID:        newID("step"),
						RunID:     run.ID,
						StepName:  "verify",
						TierIndex: tierIndex,
						Round:     round,
						Status:    "running",
						StartedAt: time.Now().UTC(),
					}
					activeStep = &verifyStep
					if err := e.persistStep(ctx, run, verifyStep, activeStep, cleanup, "save running verify step"); err != nil {
						return err
					}

					var releaseVerify func()
					if e.verifyGate != nil {
						var acqErr error
						releaseVerify, acqErr = e.verifyGate.Acquire(ctx, run.ID)
						if acqErr != nil {
							if ctx.Err() != nil {
								return e.handleInterrupted(ctx, run, activeStep, cleanup)
							}
							return e.failRun(ctx, run, activeStep, cleanupOnce, fmt.Sprintf("acquire verify slot failed: %v", acqErr), rawOutputRef{})
						}
					}
					verifyReport, verifyErr := e.sandbox.RunVerify(ctx, run.ID, workspaceDir, cfg.Verify)
					if releaseVerify != nil {
						releaseVerify()
					}
					if ctx.Err() != nil {
						return e.handleInterrupted(ctx, run, activeStep, cleanup)
					}

					verifyJSON, _ := json.MarshalIndent(verifyReport, "", "  ")
					_, _ = e.saveArtifact(ctx, run.ID, verifyStep.ID, "verify_log", "json", verifyJSON, map[string]any{
						"passed":       verifyReport.Passed,
						"failed_check": verifyReport.FailedCheck,
						"tier":         tierIndex,
						"round":        round,
					})

					verifySummary = formatVerifySummary(verifyReport, verifyErr)
					now := time.Now().UTC()
					verifyStep.FinishedAt = &now

					if verifyErr != nil || !verifyReport.Passed {
						priorFailure = formatVerifyFailure(verifyReport, verifyErr)
						lastRawRef = rawOutputRef{}
						verifyStep.Status = "failed"
						verifyStep.SummaryJSON = mustJSON(stepSummary{
							Summary:       verifySummary,
							FailureReason: priorFailure,
							VerifySummary: verifySummary,
						})
						if pErr := e.persistStep(ctx, run, verifyStep, activeStep, cleanup, "save failed verify step"); pErr != nil {
							return pErr
						}
						activeStep = nil
						e.appendEvent(ctx, run.ID, verifyStep.ID, "step_finished", "system", "verify", map[string]any{
							"step":         "verify",
							"status":       "failed",
							"failed_check": verifyReport.FailedCheck,
							"tier":         tierIndex,
							"round":        round,
						})
						e.emitHook(ctx, HookStepFinished, map[string]any{
							"run_id":  run.ID,
							"step":    "verify",
							"step_id": verifyStep.ID,
							"status":  "failed",
							"tier":    tierIndex,
							"round":   round,
						})
						continue
					}

					verifyStep.Status = "completed"
					verifyStep.SummaryJSON = mustJSON(stepSummary{
						Summary:       verifySummary,
						VerifySummary: verifySummary,
					})
					if err := e.persistStep(ctx, run, verifyStep, activeStep, cleanup, "save completed verify step"); err != nil {
						return err
					}
					activeStep = nil
					e.appendEvent(ctx, run.ID, verifyStep.ID, "step_finished", "system", "verify", map[string]any{
						"step":   "verify",
						"status": "completed",
						"tier":   tierIndex,
						"round":  round,
					})
					e.emitHook(ctx, HookStepFinished, map[string]any{
						"run_id":  run.ID,
						"step":    "verify",
						"step_id": verifyStep.ID,
						"status":  "completed",
						"tier":    tierIndex,
						"round":   round,
					})
				}

				// 2c. review (Independent reviewer)
				if ctx.Err() != nil {
					return e.handleInterrupted(ctx, run, activeStep, cleanup)
				}
				changedFiles, linesChanged, diffPatch, err = e.sandbox.DiffStats(ctx, workspaceDir, cfg.Project.DefaultBranch)
				if err != nil {
					if ctx.Err() != nil {
						return e.handleInterrupted(ctx, run, activeStep, cleanup)
					}
					return e.failRun(ctx, run, nil, cleanupOnce, fmt.Sprintf("diff stats failed: %v", err))
				}

				run.CurrentStep = "review"
				if err := e.persistRun(ctx, run, activeStep, cleanup, "update run current_step=review"); err != nil {
					return err
				}

				reviewStep := store.Step{
					ID:        newID("step"),
					RunID:     run.ID,
					StepName:  "review",
					TierIndex: tierIndex,
					Round:     round,
					Status:    "running",
					Harness:   revHarness,
					Model:     revModel,
					StartedAt: time.Now().UTC(),
				}
				activeStep = &reviewStep
				if err := e.persistStep(ctx, run, reviewStep, activeStep, cleanup, "save running review step"); err != nil {
					return err
				}

				_, _ = e.saveArtifact(ctx, run.ID, reviewStep.ID, "diff", "patch", []byte(diffPatch), map[string]any{
					"files":         changedFiles,
					"lines_changed": linesChanged,
					"tier":          tierIndex,
					"round":         round,
				})

				revRes, revRaw, err := e.runAgentStep(ctx, run, &reviewStep, workspaceDir, reviewerPlugin, pluginhost.AgentRunParams{
					RunID:         run.ID,
					Step:          "review",
					WorkspaceDir:  workspaceDir,
					IssueNumber:   run.IssueNumber,
					IssueTitle:    run.IssueTitle,
					SpecMarkdown:  specMarkdown,
					ProjectRules:  projectRules,
					DiffPatch:     diffPatch,
					VerifySummary: verifySummary,
					ChangedFiles:  changedFiles,
					LinesChanged:  linesChanged,
					Harness:       revHarness,
					Model:         revModel,
					Round:         round,
				}, revEffort, harnessArgsForSelection(cfg.Crew.Reviewer, revHarness), agentRT)
				if err != nil {
					if ctx.Err() != nil {
						return e.handleInterrupted(ctx, run, activeStep, cleanup)
					}
					var qErr *harness.QuotaError
					if errors.As(err, &qErr) {
						return e.handleQuotaWaiting(ctx, run, activeStep, cleanup, qErr)
					}
					priorFailure = fmt.Sprintf("reviewer error: %v", err)
					lastRawRef = revRaw
					now := time.Now().UTC()
					reviewStep.Status = "failed"
					reviewStep.FinishedAt = &now
					reviewStep.SummaryJSON = mustJSON(applyRawOutput(stepSummary{
						Summary:       err.Error(),
						FailureReason: priorFailure,
					}, revRaw))
					if pErr := e.persistStep(ctx, run, reviewStep, activeStep, cleanup, "save failed review step"); pErr != nil {
						return pErr
					}
					activeStep = nil
					e.emitHook(ctx, HookStepFinished, map[string]any{
						"run_id":  run.ID,
						"step":    "review",
						"step_id": reviewStep.ID,
						"status":  "failed",
						"tier":    tierIndex,
						"round":   round,
					})
					continue
				}

				revJSON, _ := json.MarshalIndent(revRes, "", "  ")
				_, _ = e.saveArtifact(ctx, run.ID, reviewStep.ID, "review_report", "json", revJSON, map[string]any{
					"status":            revRes.Status,
					"blocking_findings": len(revRes.BlockingFindings),
					"tier":              tierIndex,
					"round":             round,
				})

				now := time.Now().UTC()
				reviewStep.TokensIn = revRes.Usage.TokensIn
				reviewStep.TokensOut = revRes.Usage.TokensOut
				reviewStep.CacheReadTokens = revRes.Usage.CacheReadTokens
				reviewStep.CacheCreationTokens = revRes.Usage.CacheCreationTokens
				reviewStep.CacheHits = revRes.Usage.CacheHits
				reviewStep.EstimatedCostUSD = revRes.Usage.CostUSD
				reviewStep.FinishedAt = &now

				if len(revRes.BlockingFindings) > 0 || revRes.Status == "failed" || revRes.Status == "needs_human" {
					priorFailure = formatReviewFailure(revRes)
					lastRawRef = revRaw
					reviewStep.Status = "failed"
					reviewStep.SummaryJSON = mustJSON(applyRawOutput(stepSummary{
						Summary:          revRes.Summary,
						FailureReason:    priorFailure,
						ReviewSummary:    revRes.Summary,
						BlockingFindings: revRes.BlockingFindings,
						RiskFlag:         revRes.RiskFlag,
						RiskReason:       revRes.RiskReason,
					}, revRaw))
					if pErr := e.persistStep(ctx, run, reviewStep, activeStep, cleanup, "save failed review step"); pErr != nil {
						return pErr
					}
					activeStep = nil
					e.appendEvent(ctx, run.ID, reviewStep.ID, "step_finished", "agent", reviewerPlugin, map[string]any{
						"step":              "review",
						"status":            "failed",
						"blocking_findings": revRes.BlockingFindings,
						"tier":              tierIndex,
						"round":             round,
					})
					e.emitHook(ctx, HookStepFinished, map[string]any{
						"run_id":  run.ID,
						"step":    "review",
						"step_id": reviewStep.ID,
						"status":  "failed",
						"tier":    tierIndex,
						"round":   round,
					})
					continue
				}

				reviewerRiskFlag = revRes.RiskFlag
				reviewerRiskReason = revRes.RiskReason
				reviewSummary = revRes.Summary

				reviewStep.Status = "completed"
				reviewStep.SummaryJSON = mustJSON(applyRawOutput(stepSummary{
					Summary:       revRes.Summary,
					ReviewSummary: revRes.Summary,
					RiskFlag:      revRes.RiskFlag,
					RiskReason:    revRes.RiskReason,
				}, revRaw))
				if err := e.persistStep(ctx, run, reviewStep, activeStep, cleanup, "save completed review step"); err != nil {
					return err
				}
				activeStep = nil
				e.appendEvent(ctx, run.ID, reviewStep.ID, "step_finished", "agent", reviewerPlugin, map[string]any{
					"step":    "review",
					"status":  "completed",
					"summary": revRes.Summary,
					"tier":    tierIndex,
					"round":   round,
				})
				e.emitHook(ctx, HookStepFinished, map[string]any{
					"run_id":  run.ID,
					"step":    "review",
					"step_id": reviewStep.ID,
					"status":  "completed",
					"tier":    tierIndex,
					"round":   round,
				})

				reviewPassed = true
				break
			}
			if reviewPassed {
				break
			}
		}

		if !reviewPassed {
			reason := fmt.Sprintf("exhausted %d tier(s) x %d round(s) without passing verification and review", len(tiers), maxRounds)
			if strings.TrimSpace(priorFailure) != "" {
				reason += "\n\nLast failure:\n" + priorFailure
			}
			return e.failRun(ctx, run, nil, cleanupOnce, reason, lastRawRef)
		}
	}

	// --- Step 5: release (Risk evaluation, PR open, Auto-merge vs Hold for human) ---
	if ctx.Err() != nil {
		return e.handleInterrupted(ctx, run, activeStep, cleanup)
	}
	run.CurrentStep = "release"
	if err := e.persistRun(ctx, run, activeStep, cleanup, "update run current_step=release"); err != nil {
		return err
	}

	if len(changedFiles) == 0 && diffPatch == "" {
		changedFiles, linesChanged, diffPatch, err = e.sandbox.DiffStats(ctx, workspaceDir, cfg.Project.DefaultBranch)
		if err != nil {
			if ctx.Err() != nil {
				return e.handleInterrupted(ctx, run, activeStep, cleanup)
			}
			return e.failRun(ctx, run, nil, cleanupOnce, fmt.Sprintf("release diff stats failed: %v", err))
		}
	}

	agentRiskFlag := plannerRiskFlag || coderRiskFlag || reviewerRiskFlag
	agentRiskReason := combineReasons(plannerRiskReason, coderRiskReason, reviewerRiskReason)

	riskResult := risk.Evaluate(cfg.RiskPolicy, risk.EvalInput{
		ChangedFiles:    changedFiles,
		IssueLabels:     rctx.issueLabels,
		LinesChanged:    linesChanged,
		AgentRiskFlag:   agentRiskFlag,
		AgentRiskReason: agentRiskReason,
	})

	releasePlugin := resolvePluginName(cfg.Crew.Release.Plugin, "release")
	releaseStep := store.Step{
		ID:        newID("step"),
		RunID:     run.ID,
		StepName:  "release",
		TierIndex: run.CurrentTier,
		Round:     1,
		Status:    "running",
		StartedAt: time.Now().UTC(),
	}
	activeStep = &releaseStep
	if err := e.persistStep(ctx, run, releaseStep, activeStep, cleanup, "save running release step"); err != nil {
		return err
	}

	var releaseRes pluginhost.AgentRunResult
	if err := e.plugins.Call(ctx, releasePlugin, pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
		RunID:           run.ID,
		Step:            "release",
		WorkspaceDir:    workspaceDir,
		IssueNumber:     run.IssueNumber,
		IssueTitle:      run.IssueTitle,
		SpecMarkdown:    specMarkdown,
		VerifySummary:   verifySummary,
		ReviewSummary:   reviewSummary,
		RiskLevel:       riskResult.Level,
		RiskReasons:     riskResult.Reasons,
		ChangedFiles:    changedFiles,
		IssueLabels:     rctx.issueLabels,
		LinesChanged:    linesChanged,
		AgentRiskFlag:   agentRiskFlag,
		AgentRiskReason: agentRiskReason,
		RiskPolicy:      &cfg.RiskPolicy,
		AutoMerge:       cfg.Crew.Release.AutoMerge,
		MergeMethod:     cfg.Crew.Release.MergeMethod,
	}, &releaseRes); err != nil {
		if ctx.Err() != nil {
			return e.handleInterrupted(ctx, run, activeStep, cleanup)
		}
		relRaw := e.saveRawAgentOutput(ctx, run.ID, &releaseStep, store.RawAgentOutput{
			StepName: "release",
			Harness:  releasePlugin,
			ExitCode: 1,
			Error:    err.Error(),
		})
		return e.failRun(ctx, run, activeStep, cleanupOnce, fmt.Sprintf("release plugin failed: %v", err), relRaw)
	}

	relStatus := strings.ToLower(strings.TrimSpace(releaseRes.Status))
	relExitCode := 0
	relErrMsg := ""
	if relStatus == "failed" || relStatus == "needs_human" {
		relExitCode = 1
		relErrMsg = releaseRes.Summary
	}
	releaseRawJSON, _ := json.MarshalIndent(releaseRes, "", "  ")
	relRaw := e.saveRawAgentOutput(ctx, run.ID, &releaseStep, store.RawAgentOutput{
		StepName: "release",
		Harness:  releasePlugin,
		ExitCode: relExitCode,
		Stdout:   string(releaseRawJSON),
		Error:    relErrMsg,
	})

	// Honor release plugin failure/needs_human status before pushing or opening PR.
	if relStatus == "failed" || relStatus == "needs_human" {
		return e.failRun(ctx, run, activeStep, cleanupOnce, fmt.Sprintf("release plugin returned %s: %s", relStatus, releaseRes.Summary), relRaw)
	}

	// Re-evaluate deterministic risk policy if the release plugin flagged additional risk.
	if releaseRes.RiskFlag {
		agentRiskFlag = true
		agentRiskReason = combineReasons(agentRiskReason, releaseRes.RiskReason)
		riskResult = risk.Evaluate(cfg.RiskPolicy, risk.EvalInput{
			ChangedFiles:    changedFiles,
			IssueLabels:     rctx.issueLabels,
			LinesChanged:    linesChanged,
			AgentRiskFlag:   agentRiskFlag,
			AgentRiskReason: agentRiskReason,
		})
	}

	riskJSON, _ := json.MarshalIndent(riskResult, "", "  ")
	_, _ = e.saveArtifact(ctx, run.ID, releaseStep.ID, "risk_report", "json", riskJSON, map[string]any{
		"level": riskResult.Level,
	})

	run.RiskLevel = riskResult.Level
	run.RiskReasons = riskResult.Reasons
	if err := e.persistRun(ctx, run, activeStep, cleanup, "update run risk fields"); err != nil {
		return err
	}

	prTitle := strings.TrimSpace(releaseRes.PRTitle)
	if prTitle == "" {
		prTitle = fmt.Sprintf("%s (#%d)", run.IssueTitle, run.IssueNumber)
	}
	prBody := strings.TrimSpace(releaseRes.PRBody)
	if prBody == "" {
		prBody = fmt.Sprintf("Closes #%d\n\n%s", run.IssueNumber, releaseRes.Summary)
	}
	_, _ = e.saveArtifact(ctx, run.ID, releaseStep.ID, "pr_body", "md", []byte(prBody), map[string]any{
		"pr_title": prTitle,
	})

	if committer, ok := e.sandbox.(workspaceCommitter); ok {
		if err := committer.CommitWorkspace(ctx, workspaceDir, "Software Factory", "factory-bot@users.noreply.github.com", prTitle); err != nil {
			if ctx.Err() != nil {
				return e.handleInterrupted(ctx, run, activeStep, cleanup)
			}
			return e.failRun(ctx, run, activeStep, cleanupOnce, fmt.Sprintf("commit workspace failed: %v", err))
		}
	}

	if err := e.sandbox.PushBranch(ctx, workspaceDir, run.Branch, e.githubToken); err != nil {
		if ctx.Err() != nil {
			return e.handleInterrupted(ctx, run, activeStep, cleanup)
		}
		return e.failRun(ctx, run, activeStep, cleanupOnce, fmt.Sprintf("push branch %s failed: %v", run.Branch, err), relRaw)
	}

	var prRes OpenPRResult
	if err := e.plugins.Call(ctx, e.githubPlugin, MethodGitHubOpenPR, OpenPRParams{
		Repo:  cfg.Project.Repo,
		Title: prTitle,
		Body:  prBody,
		Head:  run.Branch,
		Base:  cfg.Project.DefaultBranch,
		Draft: false,
	}, &prRes); err != nil {
		if ctx.Err() != nil {
			return e.handleInterrupted(ctx, run, activeStep, cleanup)
		}
		return e.failRun(ctx, run, activeStep, cleanupOnce, fmt.Sprintf("open PR failed: %v", err), relRaw)
	}

	run.PRNumber = prRes.PRNumber
	run.PRURL = prRes.URL
	if err := e.persistRun(ctx, run, activeStep, cleanup, "persist opened PR info"); err != nil {
		return err
	}
	e.appendEvent(ctx, run.ID, releaseStep.ID, "pr_opened", "plugin", e.githubPlugin, map[string]any{
		"pr_number":  prRes.PRNumber,
		"pr_url":     prRes.URL,
		"risk_level": riskResult.Level,
	})
	e.emitHook(ctx, HookPROpened, map[string]any{
		"run_id":       run.ID,
		"issue_number": run.IssueNumber,
		"pr_number":    prRes.PRNumber,
		"pr_url":       prRes.URL,
		"risk_level":   riskResult.Level,
		"risk_reasons": riskResult.Reasons,
	})

	finishedAt := time.Now().UTC()
	if riskResult.Level == "low" && cfg.Crew.Release.AutoMerge {
		var mergeRes MergePRResult
		if err := e.plugins.Call(ctx, e.githubPlugin, MethodGitHubMergePR, MergePRParams{
			Repo:        cfg.Project.Repo,
			PRNumber:    prRes.PRNumber,
			MergeMethod: cfg.Crew.Release.MergeMethod,
			CommitTitle: prTitle,
		}, &mergeRes); err != nil {
			if ctx.Err() != nil {
				return e.handleInterrupted(ctx, run, activeStep, cleanup)
			}
			return e.failRun(ctx, run, activeStep, cleanupOnce, fmt.Sprintf("merge PR #%d failed: %v", prRes.PRNumber, err), relRaw)
		}
		if mergeRes.Merged {
			run.Status = "merged"
			run.FinishedAt = &finishedAt
		} else {
			if riskyLabel := strings.TrimSpace(cfg.Project.RiskyLabel); riskyLabel != "" {
				if err := e.addLabels(ctx, prRes.PRNumber, []string{riskyLabel}); err != nil {
					e.logger.Warn("failed to add risky label after unmerged PR", "run_id", run.ID, "pr_number", prRes.PRNumber, "error", err)
				}
			}
			holdMsg := fmt.Sprintf("Factory attempted to auto-merge PR #%d, but GitHub reported `merged=false`; holding for human review and merge.", prRes.PRNumber)
			if err := e.postComment(ctx, prRes.PRNumber, holdMsg); err != nil {
				e.logger.Warn("failed to post unmerged hold comment", "run_id", run.ID, "pr_number", prRes.PRNumber, "error", err)
			}
			e.appendEvent(ctx, run.ID, releaseStep.ID, "auto_merge_incomplete", "plugin", e.githubPlugin, map[string]any{
				"pr_number": prRes.PRNumber,
				"merged":    false,
			})
			run.Status = "held_for_human"
			run.FinishedAt = &finishedAt
		}
	} else {
		if riskyLabel := strings.TrimSpace(cfg.Project.RiskyLabel); riskyLabel != "" {
			if err := e.addLabels(ctx, prRes.PRNumber, []string{riskyLabel}); err != nil {
				e.logger.Warn("failed to add risky label to PR", "run_id", run.ID, "pr_number", prRes.PRNumber, "error", err)
			}
		}
		commentBody := formatRiskHoldComment(riskResult, cfg.Crew.Release.AutoMerge)
		if err := e.postComment(ctx, prRes.PRNumber, commentBody); err != nil {
			e.logger.Warn("failed to post risk hold comment", "run_id", run.ID, "pr_number", prRes.PRNumber, "error", err)
		}
		run.Status = "held_for_human"
		run.FinishedAt = &finishedAt
	}

	finalizeCtx, finalizeCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer finalizeCancel()

	releaseStep.Status = "completed"
	releaseStep.FinishedAt = &finishedAt
	releaseStep.SummaryJSON = mustJSON(applyRawOutput(stepSummary{
		Summary:  releaseRes.Summary,
		PRNumber: prRes.PRNumber,
		PRURL:    prRes.URL,
	}, relRaw))
	if err := e.store.SaveStep(finalizeCtx, releaseStep); err != nil {
		return fmt.Errorf("statemachine: save completed release step: %w", err)
	}
	activeStep = nil

	if err := e.store.UpdateRun(finalizeCtx, *run); err != nil {
		return fmt.Errorf("statemachine: finalize run %s: %w", run.ID, err)
	}

	cleanupOnce()

	e.appendEvent(finalizeCtx, run.ID, releaseStep.ID, "step_finished", "agent", releasePlugin, map[string]any{
		"step":   "release",
		"status": "completed",
	})
	e.appendEvent(finalizeCtx, run.ID, "", "run_finished", "system", "engine", map[string]any{
		"status":     run.Status,
		"risk_level": run.RiskLevel,
		"pr_number":  run.PRNumber,
		"pr_url":     run.PRURL,
	})
	e.emitHook(finalizeCtx, HookStepFinished, map[string]any{
		"run_id":  run.ID,
		"step":    "release",
		"step_id": releaseStep.ID,
		"status":  "completed",
	})
	e.emitHook(finalizeCtx, HookRunFinished, map[string]any{
		"run_id":       run.ID,
		"issue_number": run.IssueNumber,
		"status":       run.Status,
		"risk_level":   run.RiskLevel,
		"pr_number":    run.PRNumber,
		"pr_url":       run.PRURL,
	})
	return nil
}

func (e *Engine) runAgentStep(
	ctx context.Context,
	run *store.Run,
	step *store.Step,
	workspaceDir string,
	pluginName string,
	params pluginhost.AgentRunParams,
	reasoningEffort string,
	harnessArgs []string,
	rt agentRuntimeOptions,
) (pluginhost.AgentRunResult, rawOutputRef, error) {
	prepParams := params
	prepParams.Mode = "prepare"
	var prepRes pluginhost.AgentRunResult
	if err := e.plugins.Call(ctx, pluginName, pluginhost.MethodAgentRun, prepParams, &prepRes); err != nil {
		return pluginhost.AgentRunResult{}, rawOutputRef{}, fmt.Errorf("%s prepare: %w", pluginName, err)
	}

	adapter, err := e.harnesses.Get(params.Harness)
	if err != nil {
		return pluginhost.AgentRunResult{}, rawOutputRef{}, fmt.Errorf("resolve harness %q: %w", params.Harness, err)
	}

	cfg := e.currentConfig()
	isHostBackend := strings.EqualFold(strings.TrimSpace(cfg.Sandbox.Backend), "host")
	execWorkDir := strings.TrimSpace(cfg.Sandbox.WorkDir)
	if execWorkDir == "" {
		execWorkDir = "/workspace"
	}
	promptName := fmt.Sprintf(".factory-prompt-%s.txt", step.ID)
	execPromptPath := path.Join(execWorkDir, promptName)
	if isHostBackend {
		execWorkDir = workspaceDir
		execPromptPath = filepath.Join(workspaceDir, promptName)
	}

	// Write prompt file into workspace if workspaceDir exists on host, and clean it up
	// immediately after sandbox execution so it never pollutes git diff.
	if info, statErr := os.Stat(workspaceDir); statErr == nil && info.IsDir() {
		hostPromptPath := filepath.Join(workspaceDir, promptName)
		if writeErr := os.WriteFile(hostPromptPath, []byte(prepRes.Prompt), 0o644); writeErr == nil {
			_ = os.Chmod(hostPromptPath, 0o644)
			defer func() { _ = os.Remove(hostPromptPath) }()
		}
	}

	execMCPConfigPath := ""
	if strings.TrimSpace(rt.mcpConfigPath) != "" {
		if isHostBackend {
			execMCPConfigPath = rt.mcpConfigPath
		} else {
			execMCPConfigPath = sandbox.ContainerMCPConfigPath
		}
	}

	inv := harness.Invocation{
		PromptFile:      execPromptPath,
		Model:           params.Model,
		ReasoningEffort: reasoningEffort,
		HarnessArgs:     harnessArgs,
		WorkDir:         execWorkDir,
		MCPConfigPath:   execMCPConfigPath,
		ProxyBaseURL:    rt.llmProxyURL,
		Env:             harness.WithProcessCursorAPIKey(nil),
		SessionID:       rt.sessionID,
		PersistSession:  rt.persistSession,
	}
	var (
		cmd      []string
		extraEnv []string
	)
	if specAdapter, ok := adapter.(harness.CommandSpecAdapter); ok {
		spec, buildErr := specAdapter.BuildCommandSpec(inv)
		if buildErr != nil {
			return pluginhost.AgentRunResult{}, rawOutputRef{}, fmt.Errorf("build harness command (%s): %w", params.Harness, buildErr)
		}
		cmd = spec.Command
		extraEnv = harness.EnvMapToSortedSlice(spec.Env)
	} else {
		var buildErr error
		cmd, buildErr = adapter.BuildCommand(inv)
		if buildErr != nil {
			return pluginhost.AgentRunResult{}, rawOutputRef{}, fmt.Errorf("build harness command (%s): %w", params.Harness, buildErr)
		}
	}

	var preProxyUsage llmproxy.UsageStats
	if e.llmProxy != nil {
		preProxyUsage = e.llmProxy.Usage(run.ID)
	}

	var onOutput func(stream string, chunk []byte)
	if e.liveLogs != nil {
		e.liveLogs.StartStep(run.ID, step.ID, step.StepName, params.Harness, params.Model)
		onOutput = func(stream string, chunk []byte) {
			e.liveLogs.AppendChunk(run.ID, stream, chunk)
		}
	}

	execRes, err := e.sandbox.RunInSandbox(ctx, sandbox.ExecRequest{
		RunID:            run.ID,
		Project:          cfg.Project.Name,
		WorkspaceDir:     workspaceDir,
		Command:          cmd,
		WorkDir:          execWorkDir,
		ExtraEnv:         extraEnv,
		DisableSigning:   params.Step != "build",
		ToolBridgeSocket: rt.toolBridgeSocket,
		ToolBinaryPath:   rt.toolBinaryPath,
		MCPConfigPath:    rt.mcpConfigPath,
		LLMProxyURL:      rt.llmProxyURL,
		LLMProxyToken:    rt.llmProxyToken,
		SessionDir:       rt.sessionDir,
		OnOutput:         onOutput,
	})
	if e.liveLogs != nil {
		e.liveLogs.FinishStep(run.ID, normalizeRawExitCode(execRes.ExitCode, execRes.TimedOut))
	}
	if err != nil {
		rawRef := e.saveRawAgentOutput(ctx, run.ID, step, store.RawAgentOutput{
			StepName:   step.StepName,
			Harness:    params.Harness,
			Model:      params.Model,
			ExitCode:   normalizeRawExitCode(execRes.ExitCode, execRes.TimedOut),
			TimedOut:   execRes.TimedOut,
			DurationMS: execRes.Duration.Milliseconds(),
			Stdout:     execRes.Stdout,
			Stderr:     execRes.Stderr,
			Error:      err.Error(),
		})
		return pluginhost.AgentRunResult{}, rawRef, fmt.Errorf("sandbox exec (%s/%s): %w", pluginName, params.Step, err)
	}

	if qc, ok := adapter.(harness.QuotaClassifier); ok {
		if qErr := qc.ClassifyQuotaError(execRes.ExitCode, []byte(execRes.Stdout), []byte(execRes.Stderr)); qErr != nil {
			return pluginhost.AgentRunResult{}, rawOutputRef{}, qErr
		}
	}

	hRes, parseHarnessErr := adapter.ParseOutput([]byte(execRes.Stdout), []byte(execRes.Stderr))
	if parseHarnessErr != nil {
		rawRef := e.saveRawAgentOutput(ctx, run.ID, step, store.RawAgentOutput{
			StepName:   step.StepName,
			Harness:    params.Harness,
			Model:      params.Model,
			ExitCode:   normalizeRawExitCode(execRes.ExitCode, execRes.TimedOut),
			TimedOut:   execRes.TimedOut,
			DurationMS: execRes.Duration.Milliseconds(),
			Stdout:     execRes.Stdout,
			Stderr:     execRes.Stderr,
			Error:      parseHarnessErr.Error(),
		})
		return pluginhost.AgentRunResult{}, rawRef, fmt.Errorf("parse harness output (%s): %w", params.Harness, parseHarnessErr)
	}

	usage := pluginhost.UsageFromHarness(hRes)
	if e.llmProxy != nil {
		postProxyUsage := e.llmProxy.Usage(run.ID)
		if dIn := int(postProxyUsage.TokensIn - preProxyUsage.TokensIn); dIn > 0 && usage.TokensIn == 0 {
			usage.TokensIn = dIn
		}
		if dOut := int(postProxyUsage.TokensOut - preProxyUsage.TokensOut); dOut > 0 && usage.TokensOut == 0 {
			usage.TokensOut = dOut
		}
		if dCacheRead := int(postProxyUsage.CacheReadTokens - preProxyUsage.CacheReadTokens); dCacheRead > 0 && usage.CacheReadTokens == 0 {
			usage.CacheReadTokens = dCacheRead
		}
		if dCacheCreate := int(postProxyUsage.CacheCreationTokens - preProxyUsage.CacheCreationTokens); dCacheCreate > 0 && usage.CacheCreationTokens == 0 {
			usage.CacheCreationTokens = dCacheCreate
		}
		if dCacheHits := int(postProxyUsage.CacheHitCount - preProxyUsage.CacheHitCount); dCacheHits > 0 && usage.CacheHits == 0 {
			usage.CacheHits = dCacheHits
		}
		if dCost := postProxyUsage.EstimatedCostUSD - preProxyUsage.EstimatedCostUSD; dCost > 0 && usage.CostUSD == 0 {
			usage.CostUSD = dCost
		}
	}
	parseParams := params
	parseParams.Mode = "parse"
	parseParams.RawAgentOutput = hRes.Output
	parseParams.Usage = &usage

	var parseRes pluginhost.AgentRunResult
	parsePluginErr := e.plugins.Call(ctx, pluginName, pluginhost.MethodAgentRun, parseParams, &parseRes)

	rawPayload := store.RawAgentOutput{
		StepName:   step.StepName,
		Harness:    params.Harness,
		Model:      params.Model,
		ExitCode:   normalizeRawExitCode(execRes.ExitCode, execRes.TimedOut),
		TimedOut:   execRes.TimedOut,
		DurationMS: execRes.Duration.Milliseconds(),
		Stdout:     execRes.Stdout,
		Stderr:     execRes.Stderr,
		ParsedText: hRes.Output,
	}
	if parsePluginErr != nil {
		rawPayload.Error = parsePluginErr.Error()
	} else if parseRes.Status == "failed" {
		rawPayload.Error = parseRes.Summary
	}
	rawRef := e.saveRawAgentOutput(ctx, run.ID, step, rawPayload)
	rawRef.SessionID = strings.TrimSpace(hRes.SessionID)

	if parsePluginErr != nil {
		return pluginhost.AgentRunResult{}, rawRef, fmt.Errorf("%s parse: %w", pluginName, parsePluginErr)
	}
	if parseRes.Usage.TokensIn == 0 && parseRes.Usage.TokensOut == 0 && parseRes.Usage.CostUSD == 0 {
		parseRes.Usage = usage
	}
	return parseRes, rawRef, nil
}

func (e *Engine) loadRunContext(ctx context.Context, runID string) (runContextData, error) {
	var data runContextData

	steps, err := e.store.ListSteps(ctx, runID)
	if err != nil {
		return data, err
	}
	data.steps = steps

	events, err := e.store.ListEvents(ctx, runID, 0)
	if err != nil {
		return data, err
	}
	for _, ev := range events {
		if ev.EventType == "run_queued" {
			data.hasQueuedEvent = true
		}
		if ev.EventType == "run_rerun" {
			data.lastRerunAt = ev.CreatedAt
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(ev.PayloadJSON), &payload); err != nil {
			continue
		}
		switch ev.EventType {
		case "run_queued", "issue_triggered":
			if body, ok := payload["issue_body"].(string); ok && strings.TrimSpace(body) != "" {
				data.issueBody = body
			}
			if rawLabels, ok := payload["issue_labels"].([]any); ok {
				for _, item := range rawLabels {
					if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
						data.issueLabels = append(data.issueLabels, s)
					}
				}
			}
		case "human_answer", "human_answered":
			if ans, ok := payload["answer"].(string); ok && strings.TrimSpace(ans) != "" {
				data.humanAnswers = append(data.humanAnswers, strings.TrimSpace(ans))
			}
		}
	}

	artifacts, err := e.store.ListArtifacts(ctx, runID)
	if err != nil {
		return data, err
	}
	latestArtifact := make(map[string]store.Artifact)
	for _, art := range artifacts {
		latestArtifact[art.Kind] = art
	}

	for _, st := range steps {
		var sum stepSummary
		_ = json.Unmarshal([]byte(st.SummaryJSON), &sum)

		switch st.StepName {
		case "spec":
			if st.Status == "completed" {
				data.specCompleted = true
				data.plannerRiskFlag = sum.RiskFlag
				data.plannerRiskReason = sum.RiskReason
				data.plannerSessionID = ""
			} else if st.Status == "waiting_human" && strings.TrimSpace(sum.SessionID) != "" {
				data.plannerSessionID = strings.TrimSpace(sum.SessionID)
			}
		case "build":
			if st.Status == "completed" && sum.RiskFlag {
				data.coderRiskFlag = true
				data.coderRiskReason = appendReason(data.coderRiskReason, sum.RiskReason)
			}
		case "verify":
			if st.Status == "completed" {
				if sum.VerifySummary != "" {
					data.verifySummary = sum.VerifySummary
				} else if sum.Summary != "" {
					data.verifySummary = sum.Summary
				}
			}
		case "review":
			if st.Status == "completed" {
				data.reviewCompleted = true
				data.reviewerRiskFlag = sum.RiskFlag
				data.reviewerRiskReason = sum.RiskReason
				if sum.ReviewSummary != "" {
					data.reviewSummary = sum.ReviewSummary
				} else if sum.Summary != "" {
					data.reviewSummary = sum.Summary
				}
			}
		}
	}

	if data.specCompleted {
		if art, ok := latestArtifact["spec"]; ok && strings.TrimSpace(art.ContentPath) != "" {
			if raw, readErr := os.ReadFile(art.ContentPath); readErr == nil {
				data.specMarkdown = string(raw)
			}
		}
	}

	return data, nil
}

func (e *Engine) handleInterrupted(ctx context.Context, run *store.Run, activeStep *store.Step, cleanup func(preserveWorkspace bool)) error {
	cause := context.Cause(ctx)
	preempted := errors.Is(cause, ErrPreempted)
	cleanup(preempted)

	bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	now := time.Now().UTC()

	if preempted {
		if activeStep != nil {
			activeStep.Status = "preempted"
			activeStep.FinishedAt = &now
			_ = e.store.SaveStep(bgCtx, *activeStep)
		}
		run.Status = "preempted"
		_ = e.store.UpdateRun(bgCtx, *run)
		e.appendEvent(bgCtx, run.ID, stepIDOf(activeStep), "run_preempted", "system", "preemption", map[string]any{
			"reason": cause.Error(),
		})
		return ErrPreempted
	}

	if activeStep != nil {
		activeStep.Status = "failed"
		activeStep.FinishedAt = &now
		_ = e.store.SaveStep(bgCtx, *activeStep)
	}
	run.Status = "cancelled"
	run.FinishedAt = &now
	_ = e.store.UpdateRun(bgCtx, *run)
	e.appendEvent(bgCtx, run.ID, stepIDOf(activeStep), "run_cancelled", "system", "engine", map[string]any{
		"reason": fmt.Sprintf("%v", cause),
	})
	e.emitHook(bgCtx, HookRunFinished, map[string]any{
		"run_id":       run.ID,
		"issue_number": run.IssueNumber,
		"status":       run.Status,
	})
	return ErrCancelled
}

func (e *Engine) handleQuotaWaiting(ctx context.Context, run *store.Run, activeStep *store.Step, cleanup func(preserveWorkspace bool), qErr *harness.QuotaError) error {
	// Preserve host workspace (same checkpoint behavior as preemption) while tearing down containers.
	cleanup(true)

	bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	now := time.Now().UTC()
	label := formatQuotaWaitingSummary(qErr)
	harnessName := ""
	reason := ""
	if qErr != nil {
		harnessName = qErr.Harness
		reason = qErr.Reason
	}

	if activeStep != nil {
		activeStep.Status = "waiting_quota"
		activeStep.FinishedAt = &now
		activeStep.SummaryJSON = mustJSON(stepSummary{
			Summary:       label,
			QuotaWaiting:  true,
			QuotaHarness:  harnessName,
			FailureReason: reason,
		})
		if err := e.store.SaveStep(bgCtx, *activeStep); err != nil {
			return fmt.Errorf("statemachine: persist quota-waiting step %s: %w", activeStep.ID, err)
		}
	}

	run.Status = "waiting_quota"
	run.FinishedAt = nil
	if err := e.store.UpdateRun(bgCtx, *run); err != nil {
		return fmt.Errorf("statemachine: persist quota-waiting run %s: %w", run.ID, err)
	}

	e.appendEvent(bgCtx, run.ID, stepIDOf(activeStep), "run_waiting_quota", "system", "quota", map[string]any{
		"harness": harnessName,
		"summary": label,
		"reason":  reason,
	})
	return fmt.Errorf("%w: %s", ErrQuotaWaiting, label)
}

func formatQuotaWaitingSummary(qErr *harness.QuotaError) string {
	if qErr == nil || strings.TrimSpace(qErr.Harness) == "" {
		return "waiting: quota"
	}
	switch strings.ToLower(strings.TrimSpace(qErr.Harness)) {
	case "antigravity":
		return "waiting: Antigravity quota"
	case "cursor":
		return "waiting: Cursor pool"
	}
	return fmt.Sprintf("waiting: %s quota", strings.TrimSpace(qErr.Harness))
}

func (e *Engine) failRun(ctx context.Context, run *store.Run, activeStep *store.Step, cleanupOnce func(), reason string, rawRefs ...rawOutputRef) error {
	cleanupOnce()

	bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var ref rawOutputRef
	if len(rawRefs) > 0 {
		ref = rawRefs[0]
	}

	now := time.Now().UTC()
	if activeStep != nil {
		activeStep.Status = "failed"
		activeStep.FinishedAt = &now
		activeStep.SummaryJSON = mustJSON(applyRawOutput(stepSummary{Summary: reason}, ref))
		_ = e.store.SaveStep(bgCtx, *activeStep)
	}

	comment := fmt.Sprintf("Factory run `%s` failed and stopped cleanly:\n\n%s", run.ID, reason)
	if err := e.postComment(bgCtx, run.IssueNumber, comment); err != nil {
		e.logger.Warn("failed to post failure comment", "run_id", run.ID, "error", err)
	}

	run.Status = "failed"
	run.FinishedAt = &now
	if err := e.store.UpdateRun(bgCtx, *run); err != nil {
		return fmt.Errorf("statemachine: persist failed run %s: %w", run.ID, err)
	}

	evStepID := stepIDOf(activeStep)
	if evStepID == "" && ref.StepID != "" {
		evStepID = ref.StepID
	}
	failPayload := map[string]any{
		"reason": reason,
	}
	if ref.ArtifactID != "" {
		failPayload["raw_output_artifact_id"] = ref.ArtifactID
		failPayload["raw_output_artifact_kind"] = ref.ArtifactKind
		failPayload["raw_output_artifact_path"] = ref.ArtifactPath
	}
	e.appendEvent(bgCtx, run.ID, evStepID, "run_failed", "system", "engine", failPayload)
	e.emitHook(bgCtx, HookRunFinished, map[string]any{
		"run_id":       run.ID,
		"issue_number": run.IssueNumber,
		"status":       run.Status,
		"reason":       reason,
	})
	return nil
}

func (e *Engine) saveRawAgentOutput(ctx context.Context, runID string, step *store.Step, payload store.RawAgentOutput) rawOutputRef {
	stdoutBytes := len(payload.Stdout)
	stderrBytes := len(payload.Stderr)
	payload, storedTruncated := store.CapRawAgentOutput(payload)
	previewSource := payload.Stdout
	if previewSource == "" {
		previewSource = payload.Stderr
	}
	preview, previewTruncated := store.TruncateInlinePreview(previewSource, store.MaxInlineRawOutputBytes)

	ref := rawOutputRef{
		StepID:    stepIDOf(step),
		Preview:   preview,
		Truncated: previewTruncated,
		ExitCode:  payload.ExitCode,
	}

	rawJSON, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		e.logger.Warn("failed to marshal raw agent output", "run_id", runID, "step_id", ref.StepID, "error", err)
		return ref
	}

	saveCtx := ctx
	var cancel context.CancelFunc
	if saveCtx == nil || saveCtx.Err() != nil {
		saveCtx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}

	meta := map[string]any{
		"step_name":    payload.StepName,
		"harness":      payload.Harness,
		"model":        payload.Model,
		"exit_code":    payload.ExitCode,
		"timed_out":    payload.TimedOut,
		"stdout_bytes": stdoutBytes,
		"stderr_bytes": stderrBytes,
		"truncated":    storedTruncated,
	}
	if payload.Error != "" {
		meta["error"] = payload.Error
	}

	if e.store == nil {
		return ref
	}

	art, err := e.saveArtifact(saveCtx, runID, ref.StepID, store.ArtifactKindRawOutput, "json", rawJSON, meta)
	if err != nil {
		e.logger.Warn("failed to persist raw agent output artifact", "run_id", runID, "step_id", ref.StepID, "error", err)
		return ref
	}
	ref.ArtifactID = art.ID
	ref.ArtifactKind = art.Kind
	ref.ArtifactPath = art.ContentPath
	ref.Captured = true
	return ref
}

func normalizeRawExitCode(exitCode int, timedOut bool) int {
	if timedOut && exitCode == 0 {
		return -1
	}
	return exitCode
}

func (e *Engine) postComment(ctx context.Context, issueOrPR int, body string) error {
	if issueOrPR <= 0 || strings.TrimSpace(body) == "" {
		return nil
	}
	cfg := e.currentConfig()
	var res PostCommentResult
	return e.plugins.Call(ctx, e.githubPlugin, pluginhost.MethodSinkPostComment, PostCommentParams{
		Repo:      cfg.Project.Repo,
		IssueOrPR: issueOrPR,
		Body:      body,
	}, &res)
}

func (e *Engine) addLabels(ctx context.Context, issueOrPR int, labels []string) error {
	if issueOrPR <= 0 || len(labels) == 0 {
		return nil
	}
	cfg := e.currentConfig()
	var res AddLabelResult
	return e.plugins.Call(ctx, e.githubPlugin, MethodGitHubAddLabel, AddLabelParams{
		Repo:      cfg.Project.Repo,
		IssueOrPR: issueOrPR,
		Labels:    labels,
	}, &res)
}

func (e *Engine) saveArtifact(ctx context.Context, runID, stepID, kind, ext string, content []byte, meta map[string]any) (store.Artifact, error) {
	artID := newID("art")
	dir := filepath.Join(e.artifactDir, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return store.Artifact{}, err
	}
	fileName := fmt.Sprintf("%s-%s.%s", kind, artID, ext)
	fullPath := filepath.Join(dir, fileName)
	mode := os.FileMode(0o644)
	if kind == store.ArtifactKindRawOutput {
		mode = 0o600
	}
	if err := os.WriteFile(fullPath, content, mode); err != nil {
		return store.Artifact{}, err
	}
	sum := sha256.Sum256(content)
	art := store.Artifact{
		ID:           artID,
		RunID:        runID,
		StepID:       stepID,
		Kind:         kind,
		ContentPath:  fullPath,
		SHA256:       hex.EncodeToString(sum[:]),
		MetadataJSON: mustJSON(meta),
		CreatedAt:    time.Now().UTC(),
	}
	if err := e.store.SaveArtifact(ctx, art); err != nil {
		return store.Artifact{}, err
	}
	return art, nil
}

func (e *Engine) appendEvent(ctx context.Context, runID, stepID, eventType, actorType, actorID string, payload any) {
	if _, err := e.store.AppendEvent(ctx, store.Event{
		RunID:       runID,
		StepID:      stepID,
		EventType:   eventType,
		ActorType:   actorType,
		ActorID:     actorID,
		PayloadJSON: mustJSON(payload),
		CreatedAt:   time.Now().UTC(),
	}); err != nil {
		e.logger.Warn("failed to append event", "run_id", runID, "event_type", eventType, "error", err)
	}
}

func (e *Engine) emitHook(ctx context.Context, hook string, event any) {
	if e.plugins == nil {
		return
	}
	if err := e.plugins.EmitHook(ctx, hook, event); err != nil {
		e.logger.Warn("hook emission error", "hook", hook, "error", err)
	}
}

func resolvePluginName(configured, fallback string) string {
	name := strings.TrimSpace(configured)
	name = strings.TrimPrefix(name, "builtin://")
	name = strings.TrimPrefix(name, "builtin/")
	if name == "" {
		return fallback
	}
	return name
}

func resolveRoleTier(role config.RoleConfig, tierIndex int) (harnessName, model, reasoningEffort string) {
	harnessName = strings.TrimSpace(role.Harness)
	if len(role.Tiers) > 0 {
		idx := tierIndex
		if idx < 0 {
			idx = 0
		}
		if idx >= len(role.Tiers) {
			idx = len(role.Tiers) - 1
		}
		tier := role.Tiers[idx]
		model = strings.TrimSpace(tier.Model)
		reasoningEffort = strings.TrimSpace(tier.ReasoningEffort)
		if h := strings.TrimSpace(tier.Harness); h != "" {
			harnessName = h
		}
	}
	if harnessName == "" {
		harnessName = "claude-code"
	}
	return harnessName, model, reasoningEffort
}

// harnessArgsForSelection returns the role's harness_args only when the tier
// runs the role harness. A tier harness override must not inherit Codex flags
// (or any other CLI's flags) that would be parsed as the prompt.
func harnessArgsForSelection(role config.RoleConfig, selectedHarness string) []string {
	roleHarness := strings.TrimSpace(role.Harness)
	if roleHarness == "" {
		roleHarness = "claude-code"
	}
	if !strings.EqualFold(roleHarness, strings.TrimSpace(selectedHarness)) {
		return nil
	}
	return harness.CompactArgs(role.HarnessArgs)
}

func (e *Engine) persistRun(ctx context.Context, run *store.Run, activeStep *store.Step, cleanup func(preserveWorkspace bool), op string) error {
	if err := e.store.UpdateRun(ctx, *run); err != nil {
		if ctx.Err() != nil {
			return e.handleInterrupted(ctx, run, activeStep, cleanup)
		}
		return fmt.Errorf("statemachine: %s: %w", op, err)
	}
	return nil
}

func (e *Engine) persistStep(ctx context.Context, run *store.Run, step store.Step, activeStep *store.Step, cleanup func(preserveWorkspace bool), op string) error {
	if err := e.store.SaveStep(ctx, step); err != nil {
		if ctx.Err() != nil {
			return e.handleInterrupted(ctx, run, activeStep, cleanup)
		}
		return fmt.Errorf("statemachine: %s: %w", op, err)
	}
	return nil
}

func hasInterruptedStep(steps []store.Step, stepName string, tierIndex, round int) bool {
	for _, st := range steps {
		if st.StepName == stepName && st.TierIndex == tierIndex && st.Round == round {
			if st.Status == "preempted" || st.Status == "waiting_quota" || st.Status == "running" {
				return true
			}
		}
	}
	return false
}

func hasUnresolvedCompletedStep(steps []store.Step, targetStep string, tierIndex, round int, afterTime time.Time, laterSteps ...string) bool {
	completed := false
	for _, st := range steps {
		if !afterTime.IsZero() && st.StartedAt.Before(afterTime) {
			continue
		}
		if st.TierIndex != tierIndex || st.Round != round {
			continue
		}
		if st.StepName == targetStep && st.Status == "completed" {
			completed = true
		}
		// Only a failed later step invalidates a completed earlier step in the same (tier, round).
		// A preempted later step leaves earlier completed checkpoints intact so resume skips them.
		if st.Status == "failed" {
			for _, later := range laterSteps {
				if st.StepName == later {
					return false
				}
			}
		}
	}
	return completed
}

func resumeRoundState(steps []store.Step, tierIndex, maxRounds int, afterTime time.Time) (startRound int, priorFailure string) {
	failedRounds := make(map[int]bool)
	for _, st := range steps {
		if st.Status != "failed" {
			continue
		}
		if st.StepName != "build" && st.StepName != "verify" && st.StepName != "review" {
			continue
		}
		var sum stepSummary
		_ = json.Unmarshal([]byte(st.SummaryJSON), &sum)
		reason := strings.TrimSpace(sum.FailureReason)
		if reason == "" && len(sum.BlockingFindings) > 0 {
			reason = formatReviewFailure(pluginhost.AgentRunResult{
				Summary:          sum.Summary,
				BlockingFindings: sum.BlockingFindings,
			})
		}
		if reason == "" {
			reason = strings.TrimSpace(sum.Summary)
		}
		if st.TierIndex <= tierIndex && reason != "" {
			priorFailure = reason
		}
		if !afterTime.IsZero() && st.StartedAt.Before(afterTime) {
			continue
		}
		if st.TierIndex == tierIndex && st.Round >= 1 {
			failedRounds[st.Round] = true
		}
	}

	startRound = 1
	for startRound <= maxRounds && failedRounds[startRound] {
		startRound++
	}
	if startRound > maxRounds {
		startRound = 1
	}
	return startRound, priorFailure
}

func isTerminalStatus(status string) bool {
	switch status {
	case "merged", "held_for_human", "failed", "cancelled", "done":
		return true
	default:
		return false
	}
}

func loadProjectRules(workspaceDir string) string {
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		if data, err := os.ReadFile(filepath.Join(workspaceDir, name)); err == nil {
			if trimmed := strings.TrimSpace(string(data)); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func (e *Engine) listOpenIssues(ctx context.Context, repo string, excludeIssue int) []pluginhost.OpenIssueSummary {
	if e.plugins == nil || strings.TrimSpace(e.githubPlugin) == "" {
		return nil
	}
	var res ListIssuesResult
	if err := e.plugins.Call(ctx, e.githubPlugin, pluginhost.MethodSourceListIssues, ListIssuesParams{
		Repo:  repo,
		Limit: 50,
	}, &res); err != nil {
		e.logger.Debug("list open issues for planner skipped", "error", err)
		return nil
	}
	if len(res.Issues) == 0 {
		return nil
	}
	filtered := make([]pluginhost.OpenIssueSummary, 0, len(res.Issues))
	for _, it := range res.Issues {
		if it.Number <= 0 || it.Number == excludeIssue {
			continue
		}
		filtered = append(filtered, it)
	}
	return filtered
}

func ensureLabel(labels []string, required string) []string {
	required = strings.TrimSpace(required)
	out := make([]string, 0, len(labels)+1)
	found := false
	for _, l := range labels {
		trimmed := strings.TrimSpace(l)
		if trimmed == "" {
			continue
		}
		if strings.EqualFold(trimmed, required) {
			found = true
		}
		out = append(out, trimmed)
	}
	if required != "" && !found {
		out = append(out, required)
	}
	return out
}

func removeLabel(labels []string, excluded string) []string {
	excluded = strings.TrimSpace(excluded)
	out := make([]string, 0, len(labels))
	for _, l := range labels {
		trimmed := strings.TrimSpace(l)
		if trimmed == "" {
			continue
		}
		if excluded != "" && strings.EqualFold(trimmed, excluded) {
			continue
		}
		out = append(out, trimmed)
	}
	return out
}

func formatQuestionsComment(questions []string, summary string) string {
	var b strings.Builder
	b.WriteString("Factory needs clarification before continuing:\n")
	if s := strings.TrimSpace(summary); s != "" {
		fmt.Fprintf(&b, "\n%s\n", s)
	}
	if len(questions) > 0 {
		b.WriteString("\n")
		for i, q := range questions {
			fmt.Fprintf(&b, "%d. %s\n", i+1, strings.TrimSpace(q))
		}
	}
	b.WriteString("\nReply to this issue to resume the run.")
	return b.String()
}

func formatSplitSummaryComment(children []pluginhost.ChildIssue, nums []int, urls []string, autoLabeled bool, triggerLabel string) string {
	var b strings.Builder
	b.WriteString("Factory decomposed this issue into smaller atomic child issues:\n\n")
	for i, ci := range children {
		if i < len(nums) && nums[i] > 0 {
			if i < len(urls) && urls[i] != "" {
				fmt.Fprintf(&b, "- #%d: %s (%s)\n", nums[i], ci.Title, urls[i])
			} else {
				fmt.Fprintf(&b, "- #%d: %s\n", nums[i], ci.Title)
			}
		} else {
			fmt.Fprintf(&b, "- %s\n", ci.Title)
		}
	}
	if !autoLabeled && strings.TrimSpace(triggerLabel) != "" {
		fmt.Fprintf(&b, "\nChild issues were created without the `%s` label so you can review them and apply `%s` in dependency order.", strings.TrimSpace(triggerLabel), strings.TrimSpace(triggerLabel))
	}
	return b.String()
}

func formatVerifySummary(rep sandbox.VerifyReport, err error) string {
	var parts []string
	for _, chk := range rep.Checks {
		status := "PASS"
		if !chk.Passed {
			status = fmt.Sprintf("FAIL (exit %d)", chk.ExitCode)
		}
		parts = append(parts, fmt.Sprintf("- %s (`%s`): %s", chk.Name, chk.Command, status))
	}
	if err != nil {
		parts = append(parts, fmt.Sprintf("- error: %v", err))
	}
	if len(parts) == 0 {
		if rep.Passed && err == nil {
			return "all verification checks passed"
		}
		return "verification failed"
	}
	return strings.Join(parts, "\n")
}

func formatVerifyFailure(rep sandbox.VerifyReport, err error) string {
	var b strings.Builder
	if rep.FailedCheck != "" {
		fmt.Fprintf(&b, "verify(%s) failed:\n", rep.FailedCheck)
	} else {
		b.WriteString("verify failed:\n")
	}
	for _, chk := range rep.Checks {
		if !chk.Passed {
			fmt.Fprintf(&b, "check=%s exit=%d\n%s\n", chk.Name, chk.ExitCode, strings.TrimSpace(chk.Output))
		}
	}
	if err != nil {
		fmt.Fprintf(&b, "error: %v\n", err)
	}
	return strings.TrimSpace(b.String())
}

func formatReviewFailure(res pluginhost.AgentRunResult) string {
	var b strings.Builder
	b.WriteString("review blocking findings:\n")
	for _, f := range res.BlockingFindings {
		fmt.Fprintf(&b, "- %s\n", f)
	}
	if len(res.BlockingFindings) == 0 && strings.TrimSpace(res.Summary) != "" {
		b.WriteString(strings.TrimSpace(res.Summary))
	}
	return strings.TrimSpace(b.String())
}

func formatRiskHoldComment(res risk.EvalResult, autoMerge bool) string {
	var b strings.Builder
	if res.Level == "high" {
		b.WriteString("Factory held this PR for human review and merge (`risk_level=high`):\n\n")
		for _, r := range res.Reasons {
			fmt.Fprintf(&b, "- %s\n", r)
		}
	} else if !autoMerge {
		b.WriteString("Factory held this PR for human merge (`crew.release.auto_merge` is disabled).")
	} else {
		b.WriteString("Factory held this PR for human review and merge.")
	}
	return strings.TrimSpace(b.String())
}

func appendReason(existing, addition string) string {
	addition = strings.TrimSpace(addition)
	if addition == "" {
		return existing
	}
	if strings.TrimSpace(existing) == "" {
		return addition
	}
	return existing + "; " + addition
}

func combineReasons(reasons ...string) string {
	var out []string
	for _, r := range reasons {
		if trimmed := strings.TrimSpace(r); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return strings.Join(out, "; ")
}

func stepIDOf(st *store.Step) string {
	if st == nil {
		return ""
	}
	return st.ID
}

func mustJSON(v any) string {
	if v == nil {
		return "{}"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func newID(prefix string) string {
	var buf [8]byte
	_, _ = rand.Read(buf[:])
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(buf[:]))
}
