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
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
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

// PluginCaller abstracts JSON-RPC 2.0 plugin calls and lifecycle hook dispatch.
type PluginCaller interface {
	Call(ctx context.Context, pluginName, method string, params, out any) error
	EmitHook(ctx context.Context, hook string, event any) error
}

// Compile-time checks guaranteeing real implementations satisfy Engine interfaces.
var (
	_ SandboxRunner = (*sandbox.Runner)(nil)
	_ PluginCaller  = (*pluginhost.Host)(nil)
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
	Config       *config.Config
	Store        *store.Store
	Sandbox      SandboxRunner
	Plugins      PluginCaller
	Harnesses    *harness.Registry
	ArtifactDir  string
	GitHubToken  string
	RepoHTTPS    string
	GitHubPlugin string
	Logger       *slog.Logger
}

// Engine executes runs through the checkpointed state machine:
// spec -> build -> verify -> review -> release.
type Engine struct {
	cfg          *config.Config
	store        *store.Store
	sandbox      SandboxRunner
	plugins      PluginCaller
	harnesses    *harness.Registry
	artifactDir  string
	githubToken  string
	repoHTTPS    string
	githubPlugin string
	logger       *slog.Logger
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

	return &Engine{
		cfg:          deps.Config,
		store:        deps.Store,
		sandbox:      deps.Sandbox,
		plugins:      deps.Plugins,
		harnesses:    harnesses,
		artifactDir:  artifactDir,
		githubToken:  deps.GitHubToken,
		repoHTTPS:    repoHTTPS,
		githubPlugin: ghPlugin,
		logger:       logger,
	}
}

type stepSummary struct {
	Summary          string   `json:"summary,omitempty"`
	RiskFlag         bool     `json:"risk_flag,omitempty"`
	RiskReason       string   `json:"risk_reason,omitempty"`
	Questions        []string `json:"questions,omitempty"`
	ChildIssues      []int    `json:"child_issues,omitempty"`
	BlockingFindings []string `json:"blocking_findings,omitempty"`
	VerifySummary    string   `json:"verify_summary,omitempty"`
	ReviewSummary    string   `json:"review_summary,omitempty"`
	PRNumber         int      `json:"pr_number,omitempty"`
	PRURL            string   `json:"pr_url,omitempty"`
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
	reviewCompleted    bool
	verifySummary      string
	reviewSummary      string
	coderRiskFlag      bool
	coderRiskReason    string
	reviewerRiskFlag   bool
	reviewerRiskReason string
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
	if e.cfg == nil || e.store == nil || e.sandbox == nil || e.plugins == nil {
		return errors.New("statemachine: engine dependencies (Config, Store, Sandbox, Plugins) are required")
	}

	run, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return fmt.Errorf("statemachine: get run %s: %w", runID, err)
	}
	if isTerminalStatus(run.Status) {
		return nil
	}

	var activeStep *store.Step
	cleanedUp := false
	cleanupOnce := func() {
		if cleanedUp {
			return
		}
		cleanedUp = true
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if rmErr := e.sandbox.CleanupRun(cleanupCtx, run.ID); rmErr != nil {
			e.logger.Warn("sandbox cleanup failed", "run_id", run.ID, "error", rmErr)
		}
	}
	defer cleanupOnce()

	if ctx.Err() != nil {
		return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
	}

	rctx, err := e.loadRunContext(ctx, run.ID)
	if err != nil {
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
		run.Branch = fmt.Sprintf("%sissue-%d", e.cfg.Project.BranchPrefix, run.IssueNumber)
	}
	run.AttemptCount++
	run.Status = "running"
	if err := e.store.UpdateRun(ctx, *run); err != nil {
		return fmt.Errorf("statemachine: mark run %s running: %w", run.ID, err)
	}
	e.appendEvent(ctx, run.ID, "", "run_started", "system", "engine", map[string]any{
		"attempt": run.AttemptCount,
		"branch":  run.Branch,
	})

	workspaceDir, err := e.sandbox.PrepareWorkspace(
		ctx,
		run.ID,
		e.repoHTTPS,
		e.cfg.Project.DefaultBranch,
		run.Branch,
		e.githubToken,
	)
	if err != nil {
		if ctx.Err() != nil {
			return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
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
			return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
		}
		run.CurrentStep = "spec"
		if err := e.store.UpdateRun(ctx, *run); err != nil {
			return fmt.Errorf("statemachine: update run current_step=spec: %w", err)
		}

		plannerPlugin := resolvePluginName(e.cfg.Crew.Planner.Plugin, "planner")
		plannerHarness, plannerModel := resolveRoleTier(e.cfg.Crew.Planner, 0)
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
		if err := e.store.SaveStep(ctx, specStep); err != nil {
			return fmt.Errorf("statemachine: save running spec step: %w", err)
		}

		planRes, err := e.runAgentStep(ctx, run, &specStep, workspaceDir, plannerPlugin, pluginhost.AgentRunParams{
			RunID:        run.ID,
			Step:         "spec",
			WorkspaceDir: workspaceDir,
			IssueNumber:  run.IssueNumber,
			IssueTitle:   run.IssueTitle,
			IssueBody:    rctx.issueBody,
			HumanAnswers: rctx.humanAnswers,
			ProjectRules: projectRules,
			IssueLabels:  rctx.issueLabels,
			Harness:      plannerHarness,
			Model:        plannerModel,
			Round:        1,
		})
		if err != nil {
			if ctx.Err() != nil {
				return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
			}
			return e.failRun(ctx, run, activeStep, cleanupOnce, fmt.Sprintf("planner step failed: %v", err))
		}

		now := time.Now().UTC()
		specStep.TokensIn = planRes.Usage.TokensIn
		specStep.TokensOut = planRes.Usage.TokensOut
		specStep.EstimatedCostUSD = planRes.Usage.CostUSD
		specStep.FinishedAt = &now

		// Case A: waiting_human — post questions, add waiting_label, free sandbox, pause cleanly.
		if planRes.Status == "waiting_human" || len(planRes.Questions) > 0 {
			commentBody := formatQuestionsComment(planRes.Questions, planRes.Summary)
			if err := e.postComment(ctx, run.IssueNumber, commentBody); err != nil {
				e.logger.Warn("failed to post waiting_human questions comment", "run_id", run.ID, "error", err)
			}
			if waitLabel := strings.TrimSpace(e.cfg.Project.WaitingLabel); waitLabel != "" {
				if err := e.addLabels(ctx, run.IssueNumber, []string{waitLabel}); err != nil {
					e.logger.Warn("failed to add waiting label", "run_id", run.ID, "error", err)
				}
			}

			specStep.Status = "waiting_human"
			specStep.SummaryJSON = mustJSON(stepSummary{
				Summary:   planRes.Summary,
				Questions: planRes.Questions,
			})
			_ = e.store.SaveStep(ctx, specStep)
			activeStep = nil

			cleanupOnce()

			run.Status = "waiting_human"
			if err := e.store.UpdateRun(ctx, *run); err != nil {
				return fmt.Errorf("statemachine: mark run waiting_human: %w", err)
			}
			e.appendEvent(ctx, run.ID, specStep.ID, "waiting_human", "agent", plannerPlugin, map[string]any{
				"questions": planRes.Questions,
				"summary":   planRes.Summary,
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
				labels := ensureLabel(ci.Labels, e.cfg.Project.TriggerLabel)
				var created CreateIssueResult
				if err := e.plugins.Call(ctx, e.githubPlugin, pluginhost.MethodSourceCreateIssue, CreateIssueParams{
					Repo:        e.cfg.Project.Repo,
					Title:       ci.Title,
					Body:        ci.Body,
					Labels:      labels,
					ParentIssue: run.IssueNumber,
				}, &created); err != nil {
					if ctx.Err() != nil {
						return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
					}
					return e.failRun(ctx, run, activeStep, cleanupOnce, fmt.Sprintf("create child issue %q failed: %v", ci.Title, err))
				}
				createdNums = append(createdNums, created.IssueNumber)
				createdURLs = append(createdURLs, created.URL)
			}

			summaryComment := formatSplitSummaryComment(planRes.ChildIssues, createdNums, createdURLs)
			if err := e.postComment(ctx, run.IssueNumber, summaryComment); err != nil {
				e.logger.Warn("failed to post split summary comment", "run_id", run.ID, "error", err)
			}

			specStep.Status = "completed"
			specStep.SummaryJSON = mustJSON(stepSummary{
				Summary:     planRes.Summary,
				ChildIssues: createdNums,
			})
			_ = e.store.SaveStep(ctx, specStep)
			activeStep = nil

			cleanupOnce()

			doneAt := time.Now().UTC()
			run.Status = "done"
			run.FinishedAt = &doneAt
			if err := e.store.UpdateRun(ctx, *run); err != nil {
				return fmt.Errorf("statemachine: mark split parent run done: %w", err)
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
			specStep.SummaryJSON = mustJSON(stepSummary{Summary: planRes.Summary})
			_ = e.store.SaveStep(ctx, specStep)
			e.emitHook(ctx, HookStepFinished, map[string]any{
				"run_id":  run.ID,
				"step":    "spec",
				"step_id": specStep.ID,
				"status":  "failed",
			})
			activeStep = nil
			return e.failRun(ctx, run, nil, cleanupOnce, fmt.Sprintf("planner returned %s: %s", planRes.Status, planRes.Summary))
		}

		// Case D: spec ready — save artifact & checkpoint step.
		specMarkdown = planRes.SpecMarkdown
		plannerRiskFlag = planRes.RiskFlag
		plannerRiskReason = planRes.RiskReason

		if _, err := e.saveArtifact(ctx, run.ID, specStep.ID, "spec", "md", []byte(specMarkdown), map[string]any{
			"summary": planRes.Summary,
		}); err != nil {
			return fmt.Errorf("statemachine: save spec artifact: %w", err)
		}

		specStep.Status = "completed"
		specStep.SummaryJSON = mustJSON(stepSummary{
			Summary:    planRes.Summary,
			RiskFlag:   planRes.RiskFlag,
			RiskReason: planRes.RiskReason,
		})
		if err := e.store.SaveStep(ctx, specStep); err != nil {
			return fmt.Errorf("statemachine: save completed spec step: %w", err)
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
		tiers := e.cfg.Crew.Coder.Tiers
		if len(tiers) == 0 {
			return e.failRun(ctx, run, nil, cleanupOnce, "no coder model tiers configured")
		}
		maxRounds := e.cfg.Crew.MaxRoundsPerTier
		if maxRounds < 1 {
			maxRounds = 1
		}

		coderPlugin := resolvePluginName(e.cfg.Crew.Coder.Plugin, "coder")
		reviewerPlugin := resolvePluginName(e.cfg.Crew.Reviewer.Plugin, "reviewer")

		startTier := run.CurrentTier
		if startTier < 0 {
			startTier = 0
		}

		var priorFailure string
		for tierIndex := startTier; tierIndex < len(tiers); tierIndex++ {
			if tierIndex != run.CurrentTier {
				run.CurrentTier = tierIndex
				if err := e.store.UpdateRun(ctx, *run); err != nil {
					return fmt.Errorf("statemachine: persist tier escalation %d: %w", tierIndex, err)
				}
				e.appendEvent(ctx, run.ID, "", "tier_escalated", "system", "engine", map[string]any{
					"tier_index": tierIndex,
					"model":      tiers[tierIndex].Model,
				})
			}

			coderHarness, coderModel := resolveRoleTier(e.cfg.Crew.Coder, tierIndex)
			revHarness, revModel := resolveRoleTier(e.cfg.Crew.Reviewer, tierIndex)

			for round := 1; round <= maxRounds; round++ {
				if ctx.Err() != nil {
					return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
				}

				skipBuild := hasUnresolvedCompletedStep(rctx.steps, "build", tierIndex, round, "verify", "review")
				skipVerify := hasUnresolvedCompletedStep(rctx.steps, "verify", tierIndex, round, "review")

				// 2a. build (Coder)
				if !skipBuild && !skipVerify {
					run.CurrentStep = "build"
					if err := e.store.UpdateRun(ctx, *run); err != nil {
						return fmt.Errorf("statemachine: update run current_step=build: %w", err)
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
					if err := e.store.SaveStep(ctx, buildStep); err != nil {
						return fmt.Errorf("statemachine: save running build step: %w", err)
					}

					codeRes, err := e.runAgentStep(ctx, run, &buildStep, workspaceDir, coderPlugin, pluginhost.AgentRunParams{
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
					})
					if err != nil {
						if ctx.Err() != nil {
							return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
						}
						now := time.Now().UTC()
						buildStep.Status = "failed"
						buildStep.FinishedAt = &now
						buildStep.SummaryJSON = mustJSON(stepSummary{Summary: err.Error()})
						_ = e.store.SaveStep(ctx, buildStep)
						activeStep = nil
						e.emitHook(ctx, HookStepFinished, map[string]any{
							"run_id":  run.ID,
							"step":    "build",
							"step_id": buildStep.ID,
							"status":  "failed",
							"tier":    tierIndex,
							"round":   round,
						})
						priorFailure = fmt.Sprintf("coder error (tier %d round %d): %v", tierIndex, round, err)
						continue
					}

					now := time.Now().UTC()
					buildStep.TokensIn = codeRes.Usage.TokensIn
					buildStep.TokensOut = codeRes.Usage.TokensOut
					buildStep.EstimatedCostUSD = codeRes.Usage.CostUSD
					buildStep.FinishedAt = &now

					if codeRes.RiskFlag {
						coderRiskFlag = true
						coderRiskReason = appendReason(coderRiskReason, codeRes.RiskReason)
					}

					if codeRes.Status == "failed" || codeRes.Status == "needs_human" {
						buildStep.Status = "failed"
						buildStep.SummaryJSON = mustJSON(stepSummary{
							Summary:    codeRes.Summary,
							RiskFlag:   codeRes.RiskFlag,
							RiskReason: codeRes.RiskReason,
						})
						_ = e.store.SaveStep(ctx, buildStep)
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
						priorFailure = fmt.Sprintf("coder failed: %s", codeRes.Summary)
						continue
					}

					buildStep.Status = "completed"
					buildStep.SummaryJSON = mustJSON(stepSummary{
						Summary:    codeRes.Summary,
						RiskFlag:   codeRes.RiskFlag,
						RiskReason: codeRes.RiskReason,
					})
					if err := e.store.SaveStep(ctx, buildStep); err != nil {
						return fmt.Errorf("statemachine: save completed build step: %w", err)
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
						return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
					}
					run.CurrentStep = "verify"
					if err := e.store.UpdateRun(ctx, *run); err != nil {
						return fmt.Errorf("statemachine: update run current_step=verify: %w", err)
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
					if err := e.store.SaveStep(ctx, verifyStep); err != nil {
						return fmt.Errorf("statemachine: save running verify step: %w", err)
					}

					verifyReport, verifyErr := e.sandbox.RunVerify(ctx, run.ID, workspaceDir, e.cfg.Verify)
					if ctx.Err() != nil {
						return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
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
						verifyStep.Status = "failed"
						verifyStep.SummaryJSON = mustJSON(stepSummary{
							Summary:       verifySummary,
							VerifySummary: verifySummary,
						})
						_ = e.store.SaveStep(ctx, verifyStep)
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
						priorFailure = formatVerifyFailure(verifyReport, verifyErr)
						continue
					}

					verifyStep.Status = "completed"
					verifyStep.SummaryJSON = mustJSON(stepSummary{
						Summary:       verifySummary,
						VerifySummary: verifySummary,
					})
					if err := e.store.SaveStep(ctx, verifyStep); err != nil {
						return fmt.Errorf("statemachine: save completed verify step: %w", err)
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
					return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
				}
				changedFiles, linesChanged, diffPatch, err = e.sandbox.DiffStats(ctx, workspaceDir, e.cfg.Project.DefaultBranch)
				if err != nil {
					if ctx.Err() != nil {
						return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
					}
					return e.failRun(ctx, run, nil, cleanupOnce, fmt.Sprintf("diff stats failed: %v", err))
				}

				run.CurrentStep = "review"
				if err := e.store.UpdateRun(ctx, *run); err != nil {
					return fmt.Errorf("statemachine: update run current_step=review: %w", err)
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
				if err := e.store.SaveStep(ctx, reviewStep); err != nil {
					return fmt.Errorf("statemachine: save running review step: %w", err)
				}

				_, _ = e.saveArtifact(ctx, run.ID, reviewStep.ID, "diff", "patch", []byte(diffPatch), map[string]any{
					"files":         changedFiles,
					"lines_changed": linesChanged,
					"tier":          tierIndex,
					"round":         round,
				})

				revRes, err := e.runAgentStep(ctx, run, &reviewStep, workspaceDir, reviewerPlugin, pluginhost.AgentRunParams{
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
				})
				if err != nil {
					if ctx.Err() != nil {
						return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
					}
					now := time.Now().UTC()
					reviewStep.Status = "failed"
					reviewStep.FinishedAt = &now
					reviewStep.SummaryJSON = mustJSON(stepSummary{Summary: err.Error()})
					_ = e.store.SaveStep(ctx, reviewStep)
					activeStep = nil
					e.emitHook(ctx, HookStepFinished, map[string]any{
						"run_id":  run.ID,
						"step":    "review",
						"step_id": reviewStep.ID,
						"status":  "failed",
						"tier":    tierIndex,
						"round":   round,
					})
					priorFailure = fmt.Sprintf("reviewer error: %v", err)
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
				reviewStep.EstimatedCostUSD = revRes.Usage.CostUSD
				reviewStep.FinishedAt = &now

				if len(revRes.BlockingFindings) > 0 || revRes.Status == "failed" || revRes.Status == "needs_human" {
					reviewStep.Status = "failed"
					reviewStep.SummaryJSON = mustJSON(stepSummary{
						Summary:          revRes.Summary,
						ReviewSummary:    revRes.Summary,
						BlockingFindings: revRes.BlockingFindings,
						RiskFlag:         revRes.RiskFlag,
						RiskReason:       revRes.RiskReason,
					})
					_ = e.store.SaveStep(ctx, reviewStep)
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
					priorFailure = formatReviewFailure(revRes)
					continue
				}

				reviewerRiskFlag = revRes.RiskFlag
				reviewerRiskReason = revRes.RiskReason
				reviewSummary = revRes.Summary

				reviewStep.Status = "completed"
				reviewStep.SummaryJSON = mustJSON(stepSummary{
					Summary:       revRes.Summary,
					ReviewSummary: revRes.Summary,
					RiskFlag:      revRes.RiskFlag,
					RiskReason:    revRes.RiskReason,
				})
				if err := e.store.SaveStep(ctx, reviewStep); err != nil {
					return fmt.Errorf("statemachine: save completed review step: %w", err)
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
			return e.failRun(ctx, run, nil, cleanupOnce, reason)
		}
	}

	// --- Step 5: release (Risk evaluation, PR open, Auto-merge vs Hold for human) ---
	if ctx.Err() != nil {
		return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
	}
	run.CurrentStep = "release"
	if err := e.store.UpdateRun(ctx, *run); err != nil {
		return fmt.Errorf("statemachine: update run current_step=release: %w", err)
	}

	if len(changedFiles) == 0 && diffPatch == "" {
		changedFiles, linesChanged, diffPatch, err = e.sandbox.DiffStats(ctx, workspaceDir, e.cfg.Project.DefaultBranch)
		if err != nil {
			if ctx.Err() != nil {
				return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
			}
			return e.failRun(ctx, run, nil, cleanupOnce, fmt.Sprintf("release diff stats failed: %v", err))
		}
	}

	agentRiskFlag := plannerRiskFlag || coderRiskFlag || reviewerRiskFlag
	agentRiskReason := combineReasons(plannerRiskReason, coderRiskReason, reviewerRiskReason)

	riskResult := risk.Evaluate(e.cfg.RiskPolicy, risk.EvalInput{
		ChangedFiles:    changedFiles,
		IssueLabels:     rctx.issueLabels,
		LinesChanged:    linesChanged,
		AgentRiskFlag:   agentRiskFlag,
		AgentRiskReason: agentRiskReason,
	})

	releasePlugin := resolvePluginName(e.cfg.Crew.Release.Plugin, "release")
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
	if err := e.store.SaveStep(ctx, releaseStep); err != nil {
		return fmt.Errorf("statemachine: save running release step: %w", err)
	}

	riskJSON, _ := json.MarshalIndent(riskResult, "", "  ")
	_, _ = e.saveArtifact(ctx, run.ID, releaseStep.ID, "risk_report", "json", riskJSON, map[string]any{
		"level": riskResult.Level,
	})

	run.RiskLevel = riskResult.Level
	run.RiskReasons = riskResult.Reasons
	if err := e.store.UpdateRun(ctx, *run); err != nil {
		return fmt.Errorf("statemachine: update run risk fields: %w", err)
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
		RiskPolicy:      &e.cfg.RiskPolicy,
		AutoMerge:       e.cfg.Crew.Release.AutoMerge,
		MergeMethod:     e.cfg.Crew.Release.MergeMethod,
	}, &releaseRes); err != nil {
		if ctx.Err() != nil {
			return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
		}
		return e.failRun(ctx, run, activeStep, cleanupOnce, fmt.Sprintf("release plugin failed: %v", err))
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

	if err := e.sandbox.PushBranch(ctx, workspaceDir, run.Branch, e.githubToken); err != nil {
		if ctx.Err() != nil {
			return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
		}
		return e.failRun(ctx, run, activeStep, cleanupOnce, fmt.Sprintf("push branch %s failed: %v", run.Branch, err))
	}

	var prRes OpenPRResult
	if err := e.plugins.Call(ctx, e.githubPlugin, MethodGitHubOpenPR, OpenPRParams{
		Repo:  e.cfg.Project.Repo,
		Title: prTitle,
		Body:  prBody,
		Head:  run.Branch,
		Base:  e.cfg.Project.DefaultBranch,
		Draft: false,
	}, &prRes); err != nil {
		if ctx.Err() != nil {
			return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
		}
		return e.failRun(ctx, run, activeStep, cleanupOnce, fmt.Sprintf("open PR failed: %v", err))
	}

	run.PRNumber = prRes.PRNumber
	run.PRURL = prRes.URL
	if err := e.store.UpdateRun(ctx, *run); err != nil {
		return fmt.Errorf("statemachine: persist opened PR info: %w", err)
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
	if riskResult.Level == "low" && e.cfg.Crew.Release.AutoMerge {
		var mergeRes MergePRResult
		if err := e.plugins.Call(ctx, e.githubPlugin, MethodGitHubMergePR, MergePRParams{
			Repo:        e.cfg.Project.Repo,
			PRNumber:    prRes.PRNumber,
			MergeMethod: e.cfg.Crew.Release.MergeMethod,
			CommitTitle: prTitle,
		}, &mergeRes); err != nil {
			if ctx.Err() != nil {
				return e.handleInterrupted(ctx, run, activeStep, cleanupOnce)
			}
			return e.failRun(ctx, run, activeStep, cleanupOnce, fmt.Sprintf("merge PR #%d failed: %v", prRes.PRNumber, err))
		}
		run.Status = "merged"
		run.FinishedAt = &finishedAt
	} else {
		if riskyLabel := strings.TrimSpace(e.cfg.Project.RiskyLabel); riskyLabel != "" {
			if err := e.addLabels(ctx, prRes.PRNumber, []string{riskyLabel}); err != nil {
				e.logger.Warn("failed to add risky label to PR", "run_id", run.ID, "pr_number", prRes.PRNumber, "error", err)
			}
		}
		commentBody := formatRiskHoldComment(riskResult, e.cfg.Crew.Release.AutoMerge)
		if err := e.postComment(ctx, prRes.PRNumber, commentBody); err != nil {
			e.logger.Warn("failed to post risk hold comment", "run_id", run.ID, "pr_number", prRes.PRNumber, "error", err)
		}
		run.Status = "held_for_human"
		run.FinishedAt = &finishedAt
	}

	releaseStep.Status = "completed"
	releaseStep.FinishedAt = &finishedAt
	releaseStep.SummaryJSON = mustJSON(stepSummary{
		Summary:  releaseRes.Summary,
		PRNumber: prRes.PRNumber,
		PRURL:    prRes.URL,
	})
	if err := e.store.SaveStep(ctx, releaseStep); err != nil {
		return fmt.Errorf("statemachine: save completed release step: %w", err)
	}
	activeStep = nil

	if err := e.store.UpdateRun(ctx, *run); err != nil {
		return fmt.Errorf("statemachine: finalize run %s: %w", run.ID, err)
	}

	cleanupOnce()

	e.appendEvent(ctx, run.ID, releaseStep.ID, "step_finished", "agent", releasePlugin, map[string]any{
		"step":   "release",
		"status": "completed",
	})
	e.appendEvent(ctx, run.ID, "", "run_finished", "system", "engine", map[string]any{
		"status":     run.Status,
		"risk_level": run.RiskLevel,
		"pr_number":  run.PRNumber,
		"pr_url":     run.PRURL,
	})
	e.emitHook(ctx, HookStepFinished, map[string]any{
		"run_id":  run.ID,
		"step":    "release",
		"step_id": releaseStep.ID,
		"status":  "completed",
	})
	e.emitHook(ctx, HookRunFinished, map[string]any{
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
) (pluginhost.AgentRunResult, error) {
	prepParams := params
	prepParams.Mode = "prepare"
	var prepRes pluginhost.AgentRunResult
	if err := e.plugins.Call(ctx, pluginName, pluginhost.MethodAgentRun, prepParams, &prepRes); err != nil {
		return pluginhost.AgentRunResult{}, fmt.Errorf("%s prepare: %w", pluginName, err)
	}

	adapter, err := e.harnesses.Get(params.Harness)
	if err != nil {
		return pluginhost.AgentRunResult{}, fmt.Errorf("resolve harness %q: %w", params.Harness, err)
	}

	containerWorkDir := strings.TrimSpace(e.cfg.Sandbox.WorkDir)
	if containerWorkDir == "" {
		containerWorkDir = "/workspace"
	}
	promptName := fmt.Sprintf(".factory-prompt-%s.txt", step.ID)
	containerPromptPath := path.Join(containerWorkDir, promptName)

	// Write prompt file into workspace if workspaceDir exists on host, and clean it up
	// immediately after sandbox execution so it never pollutes git diff.
	if info, statErr := os.Stat(workspaceDir); statErr == nil && info.IsDir() {
		hostPromptPath := filepath.Join(workspaceDir, promptName)
		if writeErr := os.WriteFile(hostPromptPath, []byte(prepRes.Prompt), 0o600); writeErr == nil {
			defer func() { _ = os.Remove(hostPromptPath) }()
		}
	}

	cmd, err := adapter.BuildCommand(harness.Invocation{
		PromptFile: containerPromptPath,
		Model:      params.Model,
		WorkDir:    containerWorkDir,
	})
	if err != nil {
		return pluginhost.AgentRunResult{}, fmt.Errorf("build harness command (%s): %w", params.Harness, err)
	}

	execRes, err := e.sandbox.RunInSandbox(ctx, sandbox.ExecRequest{
		RunID:        run.ID,
		Project:      e.cfg.Project.Name,
		WorkspaceDir: workspaceDir,
		Command:      cmd,
		WorkDir:      containerWorkDir,
	})
	if err != nil {
		return pluginhost.AgentRunResult{}, fmt.Errorf("sandbox exec (%s/%s): %w", pluginName, params.Step, err)
	}

	hRes, err := adapter.ParseOutput([]byte(execRes.Stdout), []byte(execRes.Stderr))
	if err != nil {
		return pluginhost.AgentRunResult{}, fmt.Errorf("parse harness output (%s): %w", params.Harness, err)
	}

	usage := pluginhost.UsageFromHarness(hRes)
	parseParams := params
	parseParams.Mode = "parse"
	parseParams.RawAgentOutput = hRes.Output
	parseParams.Usage = &usage

	var parseRes pluginhost.AgentRunResult
	if err := e.plugins.Call(ctx, pluginName, pluginhost.MethodAgentRun, parseParams, &parseRes); err != nil {
		return pluginhost.AgentRunResult{}, fmt.Errorf("%s parse: %w", pluginName, err)
	}
	if parseRes.Usage.TokensIn == 0 && parseRes.Usage.TokensOut == 0 && parseRes.Usage.CostUSD == 0 {
		parseRes.Usage = usage
	}
	return parseRes, nil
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
		case "human_answer":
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

func (e *Engine) handleInterrupted(ctx context.Context, run *store.Run, activeStep *store.Step, cleanupOnce func()) error {
	cleanupOnce()

	bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cause := context.Cause(ctx)
	now := time.Now().UTC()

	if errors.Is(cause, ErrPreempted) {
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

func (e *Engine) failRun(ctx context.Context, run *store.Run, activeStep *store.Step, cleanupOnce func(), reason string) error {
	cleanupOnce()

	bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	now := time.Now().UTC()
	if activeStep != nil {
		activeStep.Status = "failed"
		activeStep.FinishedAt = &now
		activeStep.SummaryJSON = mustJSON(stepSummary{Summary: reason})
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
	e.appendEvent(bgCtx, run.ID, stepIDOf(activeStep), "run_failed", "system", "engine", map[string]any{
		"reason": reason,
	})
	e.emitHook(bgCtx, HookRunFinished, map[string]any{
		"run_id":       run.ID,
		"issue_number": run.IssueNumber,
		"status":       run.Status,
		"reason":       reason,
	})
	return nil
}

func (e *Engine) postComment(ctx context.Context, issueOrPR int, body string) error {
	if issueOrPR <= 0 || strings.TrimSpace(body) == "" {
		return nil
	}
	var res PostCommentResult
	return e.plugins.Call(ctx, e.githubPlugin, pluginhost.MethodSinkPostComment, PostCommentParams{
		Repo:      e.cfg.Project.Repo,
		IssueOrPR: issueOrPR,
		Body:      body,
	}, &res)
}

func (e *Engine) addLabels(ctx context.Context, issueOrPR int, labels []string) error {
	if issueOrPR <= 0 || len(labels) == 0 {
		return nil
	}
	var res AddLabelResult
	return e.plugins.Call(ctx, e.githubPlugin, MethodGitHubAddLabel, AddLabelParams{
		Repo:      e.cfg.Project.Repo,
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
	if err := os.WriteFile(fullPath, content, 0o644); err != nil {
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

func resolveRoleTier(role config.RoleConfig, tierIndex int) (harnessName, model string) {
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
		if h := strings.TrimSpace(tier.Harness); h != "" {
			harnessName = h
		}
	}
	if harnessName == "" {
		harnessName = "claude-code"
	}
	return harnessName, model
}

func hasUnresolvedCompletedStep(steps []store.Step, targetStep string, tierIndex, round int, laterSteps ...string) bool {
	completed := false
	for _, st := range steps {
		if st.TierIndex != tierIndex || st.Round != round {
			continue
		}
		if st.StepName == targetStep && st.Status == "completed" {
			completed = true
		}
		for _, later := range laterSteps {
			if st.StepName == later {
				return false
			}
		}
	}
	return completed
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

func formatSplitSummaryComment(children []pluginhost.ChildIssue, nums []int, urls []string) string {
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
