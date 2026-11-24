package retro

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/gitsign"
	"github.com/Ali4mini/software-factory/internal/harness"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/store"
)

const (
	// ModeApply runs retrospective analysis and applies guardrailed project PRs and issues.
	ModeApply = "apply"
	// ModeScan runs retrospective analysis and classification without mutating repos or retro_actions.
	ModeScan = "scan"

	// KnobMaxPRsPerWeek is the runtime_knobs key overriding retro.max_prs_per_week within safe bounds.
	KnobMaxPRsPerWeek = "retro_max_prs_per_week"
	// MaxKnobWeeklyPRCap is the shared upper bound for the retro_max_prs_per_week runtime knob.
	MaxKnobWeeklyPRCap = 20

	defaultRiskyLabel    = "risky"
	defaultGitHubPlugin  = "github"
	defaultRetroPlugin   = "retro"
	defaultRetroHarness  = "claude-code"
	retroCleanupTimeout  = 30 * time.Second
	retroBranchMaxSuffix = 12
)

// ErrRunInProgress is returned when a retro run is already executing.
var ErrRunInProgress = errors.New("retro: run already in progress")

// PluginCaller abstracts JSON-RPC 2.0 calls to built-in or external plugins.
type PluginCaller interface {
	Call(ctx context.Context, pluginName, method string, params, out any) error
}

// SandboxBackend abstracts sandbox execution, verification, and git workspace operations.
type SandboxBackend interface {
	PrepareWorkspace(ctx context.Context, runID, repoHTTPS, baseBranch, branch, token string) (string, error)
	RunInSandbox(ctx context.Context, req sandbox.ExecRequest) (sandbox.ExecResult, error)
	RunVerify(ctx context.Context, runID, workspaceDir string, verify config.VerifyConfig) (sandbox.VerifyReport, error)
	PushBranch(ctx context.Context, workspaceDir, branch, token string) error
	CleanupRun(ctx context.Context, runID string) error
}

// VerifyRunner runs deterministic project verification checks before any retro PR is pushed.
type VerifyRunner interface {
	RunVerify(ctx context.Context, runID, workspaceDir string, verify config.VerifyConfig) (sandbox.VerifyReport, error)
}

// WorkspaceManager manages ephemeral project branch checkouts for retro PR preparation.
type WorkspaceManager interface {
	PrepareWorkspace(ctx context.Context, runID, repoHTTPS, baseBranch, branch, token string) (string, error)
	PushBranch(ctx context.Context, workspaceDir, branch, token string) error
	CleanupRun(ctx context.Context, runID string) error
}

// OpenPRInput carries parameters for opening a retro pull request.
type OpenPRInput struct {
	Repo      string
	Title     string
	Body      string
	Head      string
	Base      string
	Draft     bool
	AutoMerge bool
	RiskLevel string
	Labels    []string
}

// OpenPROutput reports the opened pull request number and URL.
type OpenPROutput struct {
	PRNumber int
	URL      string
}

// CreateIssueInput carries parameters for filing a project or core GitHub issue.
type CreateIssueInput struct {
	Repo   string
	Title  string
	Body   string
	Labels []string
}

// CreateIssueOutput reports the created issue number and URL.
type CreateIssueOutput struct {
	IssueNumber int
	URL         string
}

// RepoActions abstracts GitHub repository mutations (opening PRs, adding labels, filing issues).
// Notice it intentionally exposes no merge method so retro PRs can never auto-merge.
type RepoActions interface {
	OpenPR(ctx context.Context, in OpenPRInput) (OpenPROutput, error)
	AddLabels(ctx context.Context, repo string, issueOrPR int, labels []string) error
	CreateIssue(ctx context.Context, in CreateIssueInput) (CreateIssueOutput, error)
}

// ClassifyRequest passes recurring failure clusters and repo context to a RetroClassifier.
type ClassifyRequest struct {
	RunID           string
	WorkspaceDir    string
	ProjectRepo     string
	CoreRepo        string
	ProjectRules    string
	VerifySummary   string
	MaxPRsRemaining int
	Clusters        []Cluster
}

// RetroClassifier classifies recurring failure clusters into concrete retro proposals.
type RetroClassifier interface {
	Classify(ctx context.Context, req ClassifyRequest) ([]pluginhost.RetroProposal, error)
}

// Compile-time checks verifying real host/sandbox types satisfy executor interfaces.
var (
	_ PluginCaller     = (*pluginhost.Host)(nil)
	_ SandboxBackend   = (*sandbox.Runner)(nil)
	_ VerifyRunner     = (*sandbox.Runner)(nil)
	_ WorkspaceManager = (*sandbox.Runner)(nil)
)

// ExecutorDeps configures dependencies for the guardrailed retro Executor.
type ExecutorDeps struct {
	Store        *store.Store
	Config       *config.Config
	Host         PluginCaller
	Sandbox      SandboxBackend
	Harnesses    *harness.Registry
	Classifier   RetroClassifier
	Repo         RepoActions
	Verify       VerifyRunner
	Workspace    WorkspaceManager
	ArtifactDir  string
	GitHubToken  string
	RepoHTTPS    string
	GitHubPlugin string
	RetroPlugin  string
	Window       time.Duration
	Now          func() time.Time
	Logger       *slog.Logger
}

// ActionOutcome describes the result of handling a single retro proposal.
type ActionOutcome struct {
	PatternHash string `json:"pattern_hash"`
	ActionType  string `json:"action_type"`
	TargetRepo  string `json:"target_repo"`
	TargetURL   string `json:"target_url,omitempty"`
	Outcome     string `json:"outcome"` // applied|downgraded_cap|verify_failed|skipped_duplicate|error|scanned
	Error       string `json:"error,omitempty"`
}

// RetroSummary summarizes a completed scan or apply retro execution.
type RetroSummary struct {
	RunID               string                     `json:"run_id"`
	Mode                string                     `json:"mode"`
	TriggerActor        string                     `json:"trigger_actor"`
	ClustersFound       int                        `json:"clusters_found"`
	WeeklyPRCap         int                        `json:"weekly_pr_cap"`
	WeeklyPRsUsed       int                        `json:"weekly_prs_used"`
	WeeklyPRsRemaining  int                        `json:"weekly_prs_remaining"`
	PRsOpened           int                        `json:"prs_opened"`
	ProjectIssuesFiled  int                        `json:"project_issues_filed"`
	CoreIssuesFiled     int                        `json:"core_issues_filed"`
	DowngradedToIssue   int                        `json:"downgraded_to_issue"`
	VerifyFailures      int                        `json:"verify_failures"`
	SkippedDuplicates   int                        `json:"skipped_duplicates"`
	RawOutputArtifactID string                     `json:"raw_output_artifact_id,omitempty"`
	Clusters            []Cluster                  `json:"clusters,omitempty"`
	Proposals           []pluginhost.RetroProposal `json:"proposals,omitempty"`
	Results             []ActionOutcome            `json:"results,omitempty"`
}

// Executor runs retrospective analysis, invokes the retro agent classifier,
// and enforces P2/D17 guardrails: core issues-only, verify-gated never-auto-merge
// project PRs, weekly PR caps with runtime knob overrides, and deduplication.
type Executor struct {
	store        *store.Store
	cfgPtr       atomic.Pointer[config.Config]
	host         PluginCaller
	sandbox      SandboxBackend
	harnesses    *harness.Registry
	classifier   RetroClassifier
	repo         RepoActions
	verify       VerifyRunner
	workspace    WorkspaceManager
	artifactDir  string
	githubToken  string
	repoHTTPS    string
	githubPlugin string
	retroPlugin  string
	window       time.Duration
	now          func() time.Time
	logger       *slog.Logger
	running      atomic.Bool
}

// NewExecutor constructs a guardrailed retro Executor with sensible production defaults.
func NewExecutor(deps ExecutorDeps) *Executor {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	harnesses := deps.Harnesses
	if harnesses == nil {
		harnesses = harness.NewDefaultRegistry()
	}
	ghPlugin := resolvePluginName(deps.GitHubPlugin, defaultGitHubPlugin)
	retroPlugin := defaultRetroPlugin
	if deps.Config != nil {
		retroPlugin = resolvePluginName(deps.Config.Retro.Plugin, retroPlugin)
	}
	if strings.TrimSpace(deps.RetroPlugin) != "" {
		retroPlugin = resolvePluginName(deps.RetroPlugin, retroPlugin)
	}
	repoHTTPS := strings.TrimSpace(deps.RepoHTTPS)
	if repoHTTPS == "" && deps.Config != nil && strings.TrimSpace(deps.Config.Project.Repo) != "" {
		repoHTTPS = "https://github.com/" + strings.TrimSpace(deps.Config.Project.Repo) + ".git"
	}
	window := deps.Window
	if window <= 0 {
		window = defaultWindow
	}
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	verify := deps.Verify
	if verify == nil && deps.Sandbox != nil {
		verify = deps.Sandbox
	}
	workspace := deps.Workspace
	if workspace == nil && deps.Sandbox != nil {
		workspace = deps.Sandbox
	}
	repo := deps.Repo
	if repo == nil && deps.Host != nil {
		repo = &pluginRepoActions{
			plugins:      deps.Host,
			githubPlugin: ghPlugin,
		}
	}
	artifactDir := strings.TrimSpace(deps.ArtifactDir)
	if artifactDir == "" {
		artifactDir = filepath.Join(os.TempDir(), "factory-artifacts")
	}

	classifier := deps.Classifier
	if classifier == nil && deps.Host != nil {
		pc := &pluginRetroClassifier{
			store:       deps.Store,
			plugins:     deps.Host,
			sandbox:     deps.Sandbox,
			harnesses:   harnesses,
			artifactDir: artifactDir,
			retroPlugin: retroPlugin,
			repoHTTPS:   repoHTTPS,
			githubToken: deps.GitHubToken,
			logger:      logger,
		}
		if deps.Config != nil {
			pc.cfgPtr.Store(deps.Config)
		}
		classifier = pc
	}

	exec := &Executor{
		store:        deps.Store,
		host:         deps.Host,
		sandbox:      deps.Sandbox,
		harnesses:    harnesses,
		classifier:   classifier,
		repo:         repo,
		verify:       verify,
		workspace:    workspace,
		artifactDir:  artifactDir,
		githubToken:  deps.GitHubToken,
		repoHTTPS:    repoHTTPS,
		githubPlugin: ghPlugin,
		retroPlugin:  retroPlugin,
		window:       window,
		now:          nowFn,
		logger:       logger,
	}
	if deps.Config != nil {
		exec.cfgPtr.Store(deps.Config)
	}
	return exec
}

// SetConfig atomically updates the configuration used by subsequent retro executions.
func (e *Executor) SetConfig(cfg *config.Config) {
	if e == nil || cfg == nil {
		return
	}
	e.cfgPtr.Store(cfg)
	if pc, ok := e.classifier.(*pluginRetroClassifier); ok && pc != nil {
		pc.setConfig(cfg)
	}
}

func (e *Executor) currentConfig() *config.Config {
	if e == nil {
		return nil
	}
	return e.cfgPtr.Load()
}

// IsRunning reports whether RunRetro is currently executing.
func (e *Executor) IsRunning() bool {
	if e == nil {
		return false
	}
	return e.running.Load()
}

// RunRetro executes a retrospective pass in "scan" (read-only) or "apply" mode.
func (e *Executor) RunRetro(ctx context.Context, triggerActor string, mode string) (RetroSummary, error) {
	cfg := e.currentConfig()
	if e == nil || e.store == nil || cfg == nil {
		return RetroSummary{}, errors.New("retro: store and config are required")
	}

	normMode := strings.ToLower(strings.TrimSpace(mode))
	if normMode == "" {
		normMode = ModeApply
	}
	if normMode != ModeScan && normMode != ModeApply {
		return RetroSummary{}, fmt.Errorf("retro: invalid mode %q (expected %q or %q)", mode, ModeScan, ModeApply)
	}

	if !e.running.CompareAndSwap(false, true) {
		return RetroSummary{}, ErrRunInProgress
	}
	defer e.running.Store(false)

	actorID := strings.TrimSpace(triggerActor)
	if actorID == "" {
		actorID = "system"
	}
	actorType := resolveActorType(actorID)

	now := e.now().UTC()
	runID := newRetroID("retro-run")
	prCap := e.resolveWeeklyPRCap(ctx)
	prsUsed, err := e.store.CountRetroPRsSince(ctx, now.Add(-7*24*time.Hour))
	if err != nil {
		return RetroSummary{}, fmt.Errorf("retro: count weekly PRs: %w", err)
	}

	summary := RetroSummary{
		RunID:              runID,
		Mode:               normMode,
		TriggerActor:       actorID,
		WeeklyPRCap:        prCap,
		WeeklyPRsUsed:      prsUsed,
		WeeklyPRsRemaining: maxInt(0, prCap-prsUsed),
	}

	e.pruneRetroRawOutputs(ctx)

	e.appendEvent(ctx, "retro_run_started", actorType, actorID, map[string]any{
		"retro_run_id":    runID,
		"mode":            normMode,
		"weekly_pr_cap":   prCap,
		"weekly_prs_used": prsUsed,
	})

	finishWithError := func(err error) (RetroSummary, error) {
		payload := map[string]any{
			"retro_run_id": runID,
			"mode":         normMode,
			"status":       "failed",
			"error":        err.Error(),
		}
		if rawArt := e.findLatestRawOutputArtifact(context.Background(), runID); rawArt != nil {
			summary.RawOutputArtifactID = rawArt.ID
			payload["raw_output_artifact_id"] = rawArt.ID
			payload["raw_output_artifact_kind"] = rawArt.Kind
			payload["raw_output_artifact_path"] = rawArt.ContentPath
		}
		e.appendEvent(context.Background(), "retro_run_finished", actorType, actorID, payload)
		return summary, err
	}

	minOccurrences := cfg.Retro.MinOccurrences
	if minOccurrences < 1 {
		minOccurrences = 3
	}

	clusters, err := Analyze(ctx, e.store, e.window, minOccurrences)
	if err != nil {
		return finishWithError(fmt.Errorf("retro: analyze clusters: %w", err))
	}
	summary.ClustersFound = len(clusters)
	summary.Clusters = clusters

	if len(clusters) == 0 {
		if normMode == ModeScan {
			e.appendEvent(ctx, "retro_scan_completed", actorType, actorID, map[string]any{
				"retro_run_id":    runID,
				"clusters_found":  0,
				"proposals_count": 0,
			})
		}
		e.appendEvent(ctx, "retro_run_finished", actorType, actorID, map[string]any{
			"retro_run_id":   runID,
			"mode":           normMode,
			"status":         "completed",
			"clusters_found": 0,
		})
		return summary, nil
	}

	if e.classifier == nil {
		return finishWithError(errors.New("retro: classifier is not configured"))
	}

	projectRepo := strings.TrimSpace(cfg.Project.Repo)
	coreRepo := cleanRepoSlug(cfg.Retro.CoreRepo)

	proposals, err := e.classifier.Classify(ctx, ClassifyRequest{
		RunID:           runID,
		ProjectRepo:     projectRepo,
		CoreRepo:        coreRepo,
		VerifySummary:   formatVerifyConfigSummary(cfg.Verify),
		MaxPRsRemaining: summary.WeeklyPRsRemaining,
		Clusters:        clusters,
	})
	if err != nil {
		return finishWithError(fmt.Errorf("retro: classify clusters: %w", err))
	}

	rawArt := e.findLatestRawOutputArtifact(ctx, runID)
	if rawArt != nil {
		summary.RawOutputArtifactID = rawArt.ID
	}

	// Normalize core_repo guardrails in proposals preview as well.
	normalizedProposals := make([]pluginhost.RetroProposal, 0, len(proposals))
	for _, p := range proposals {
		np := p
		np.PatternHash = strings.TrimSpace(np.PatternHash)
		np.ActionType = strings.ToLower(strings.TrimSpace(np.ActionType))
		np.TargetRepo = strings.TrimSpace(np.TargetRepo)
		if isCoreTargetedProposal(np, coreRepo) {
			np.ActionType = store.RetroActionCoreIssue
			if coreRepo != "" {
				np.TargetRepo = coreRepo
			}
			np.Files = nil
			np.Patch = ""
		} else if np.TargetRepo == "" {
			np.TargetRepo = projectRepo
		}
		normalizedProposals = append(normalizedProposals, np)
	}
	summary.Proposals = normalizedProposals

	if normMode == ModeScan {
		for _, p := range normalizedProposals {
			summary.Results = append(summary.Results, ActionOutcome{
				PatternHash: p.PatternHash,
				ActionType:  p.ActionType,
				TargetRepo:  p.TargetRepo,
				Outcome:     "scanned",
			})
		}
		e.appendEvent(ctx, "retro_scan_completed", actorType, actorID, map[string]any{
			"retro_run_id":    runID,
			"clusters_found":  len(clusters),
			"proposals_count": len(normalizedProposals),
		})
		finishedPayload := map[string]any{
			"retro_run_id":    runID,
			"mode":            normMode,
			"status":          "completed",
			"clusters_found":  len(clusters),
			"proposals_count": len(normalizedProposals),
		}
		if rawArt != nil {
			finishedPayload["raw_output_artifact_id"] = rawArt.ID
			finishedPayload["raw_output_artifact_kind"] = rawArt.Kind
			finishedPayload["raw_output_artifact_path"] = rawArt.ContentPath
		}
		e.appendEvent(ctx, "retro_run_finished", actorType, actorID, finishedPayload)
		return summary, nil
	}

	if e.repo == nil {
		return finishWithError(errors.New("retro: repo actions dependency is required in apply mode"))
	}

	clusterByHash := make(map[string]Cluster, len(clusters))
	for _, c := range clusters {
		clusterByHash[c.PatternHash] = c
	}

	seenPatterns := make(map[string]bool)
	capReachedEmitted := false

	for i, rawProp := range proposals {
		patternHash := strings.TrimSpace(rawProp.PatternHash)
		if patternHash == "" {
			summary.Results = append(summary.Results, ActionOutcome{
				ActionType: rawProp.ActionType,
				Outcome:    "error",
				Error:      "missing pattern_hash",
			})
			continue
		}

		if seenPatterns[patternHash] {
			summary.SkippedDuplicates++
			summary.Results = append(summary.Results, ActionOutcome{
				PatternHash: patternHash,
				ActionType:  rawProp.ActionType,
				Outcome:     "skipped_duplicate",
			})
			continue
		}

		acted, err := e.store.HasRetroAction(ctx, patternHash)
		if err != nil {
			summary.Results = append(summary.Results, ActionOutcome{
				PatternHash: patternHash,
				ActionType:  rawProp.ActionType,
				Outcome:     "error",
				Error:       err.Error(),
			})
			continue
		}
		if acted {
			seenPatterns[patternHash] = true
			summary.SkippedDuplicates++
			summary.Results = append(summary.Results, ActionOutcome{
				PatternHash: patternHash,
				ActionType:  rawProp.ActionType,
				Outcome:     "skipped_duplicate",
			})
			continue
		}

		cluster, hasCluster := clusterByHash[patternHash]
		occurrences := cluster.Occurrences
		if !hasCluster || occurrences < 1 {
			occurrences = 1
		}

		// Review Focus #2: Core bugs = issues ONLY, never PR (even if LLM proposed project_pr targeting core_repo).
		if isCoreTargetedProposal(rawProp, coreRepo) {
			if coreRepo == "" {
				summary.Results = append(summary.Results, ActionOutcome{
					PatternHash: patternHash,
					ActionType:  store.RetroActionCoreIssue,
					Outcome:     "error",
					Error:       "retro.core_repo is not configured",
				})
				continue
			}

			downgradedFromPR := strings.EqualFold(strings.TrimSpace(rawProp.ActionType), store.RetroActionProjectPR)
			issueOut, err := e.repo.CreateIssue(ctx, CreateIssueInput{
				Repo:   coreRepo,
				Title:  fallbackTitle(rawProp.Title, "Retro core issue"),
				Body:   formatCoreIssueBody(rawProp, cluster, projectRepo),
				Labels: []string{"retro"},
			})
			if err != nil {
				summary.Results = append(summary.Results, ActionOutcome{
					PatternHash: patternHash,
					ActionType:  store.RetroActionCoreIssue,
					TargetRepo:  coreRepo,
					Outcome:     "error",
					Error:       err.Error(),
				})
				continue
			}

			if err := e.store.RecordRetroAction(ctx, store.RetroAction{
				PatternHash: patternHash,
				Occurrences: occurrences,
				ActionType:  store.RetroActionCoreIssue,
				TargetURL:   issueOut.URL,
				CreatedAt:   e.now().UTC(),
			}); err != nil {
				summary.Results = append(summary.Results, ActionOutcome{
					PatternHash: patternHash,
					ActionType:  store.RetroActionCoreIssue,
					TargetRepo:  coreRepo,
					TargetURL:   issueOut.URL,
					Outcome:     "error",
					Error:       err.Error(),
				})
				continue
			}

			seenPatterns[patternHash] = true
			summary.CoreIssuesFiled++
			e.appendEvent(ctx, "retro_core_issue_filed", actorType, actorID, map[string]any{
				"retro_run_id":       runID,
				"pattern_hash":       patternHash,
				"repo":               coreRepo,
				"issue_number":       issueOut.IssueNumber,
				"url":                issueOut.URL,
				"downgraded_from_pr": downgradedFromPR,
			})
			summary.Results = append(summary.Results, ActionOutcome{
				PatternHash: patternHash,
				ActionType:  store.RetroActionCoreIssue,
				TargetRepo:  coreRepo,
				TargetURL:   issueOut.URL,
				Outcome:     "applied",
			})
			continue
		}

		actionType := strings.ToLower(strings.TrimSpace(rawProp.ActionType))
		switch actionType {
		case store.RetroActionProjectPR:
			// Review Focus #4: Weekly PR cap & runtime knob override.
			if prsUsed >= prCap {
				if !capReachedEmitted {
					capReachedEmitted = true
					e.appendEvent(ctx, "retro_cap_reached", actorType, actorID, map[string]any{
						"retro_run_id":    runID,
						"weekly_pr_cap":   prCap,
						"weekly_prs_used": prsUsed,
						"pattern_hash":    patternHash,
					})
				}

				issueOut, err := e.repo.CreateIssue(ctx, CreateIssueInput{
					Repo:   projectRepo,
					Title:  fallbackTitle(rawProp.Title, "Retro improvement"),
					Body:   formatCapDowngradedIssueBody(rawProp, cluster, prsUsed, prCap),
					Labels: []string{"retro"},
				})
				if err != nil {
					summary.Results = append(summary.Results, ActionOutcome{
						PatternHash: patternHash,
						ActionType:  store.RetroActionProjectIssue,
						TargetRepo:  projectRepo,
						Outcome:     "error",
						Error:       err.Error(),
					})
					continue
				}

				if err := e.store.RecordRetroAction(ctx, store.RetroAction{
					PatternHash: patternHash,
					Occurrences: occurrences,
					ActionType:  store.RetroActionProjectIssue,
					TargetURL:   issueOut.URL,
					CreatedAt:   e.now().UTC(),
				}); err != nil {
					summary.Results = append(summary.Results, ActionOutcome{
						PatternHash: patternHash,
						ActionType:  store.RetroActionProjectIssue,
						TargetRepo:  projectRepo,
						TargetURL:   issueOut.URL,
						Outcome:     "error",
						Error:       err.Error(),
					})
					continue
				}

				seenPatterns[patternHash] = true
				summary.ProjectIssuesFiled++
				summary.DowngradedToIssue++
				e.appendEvent(ctx, "retro_project_issue_filed", actorType, actorID, map[string]any{
					"retro_run_id":    runID,
					"pattern_hash":    patternHash,
					"repo":            projectRepo,
					"issue_number":    issueOut.IssueNumber,
					"url":             issueOut.URL,
					"downgraded_from": store.RetroActionProjectPR,
					"reason":          "weekly_pr_cap_reached",
				})
				summary.Results = append(summary.Results, ActionOutcome{
					PatternHash: patternHash,
					ActionType:  store.RetroActionProjectIssue,
					TargetRepo:  projectRepo,
					TargetURL:   issueOut.URL,
					Outcome:     "downgraded_cap",
				})
				continue
			}

			// Review Focus #3: Apply in project workspace/branch, pass verify gate first, NEVER auto-merge!
			outcome := e.executeProjectPR(ctx, runID, i, actorType, actorID, projectRepo, rawProp, cluster, occurrences)
			summary.Results = append(summary.Results, outcome)
			switch outcome.Outcome {
			case "applied":
				seenPatterns[patternHash] = true
				prsUsed++
				summary.PRsOpened++
			case "verify_failed":
				summary.VerifyFailures++
			}

		case store.RetroActionProjectIssue:
			issueOut, err := e.repo.CreateIssue(ctx, CreateIssueInput{
				Repo:   projectRepo,
				Title:  fallbackTitle(rawProp.Title, "Retro project issue"),
				Body:   formatProjectIssueBody(rawProp, cluster),
				Labels: []string{"retro"},
			})
			if err != nil {
				summary.Results = append(summary.Results, ActionOutcome{
					PatternHash: patternHash,
					ActionType:  store.RetroActionProjectIssue,
					TargetRepo:  projectRepo,
					Outcome:     "error",
					Error:       err.Error(),
				})
				continue
			}

			if err := e.store.RecordRetroAction(ctx, store.RetroAction{
				PatternHash: patternHash,
				Occurrences: occurrences,
				ActionType:  store.RetroActionProjectIssue,
				TargetURL:   issueOut.URL,
				CreatedAt:   e.now().UTC(),
			}); err != nil {
				summary.Results = append(summary.Results, ActionOutcome{
					PatternHash: patternHash,
					ActionType:  store.RetroActionProjectIssue,
					TargetRepo:  projectRepo,
					TargetURL:   issueOut.URL,
					Outcome:     "error",
					Error:       err.Error(),
				})
				continue
			}

			seenPatterns[patternHash] = true
			summary.ProjectIssuesFiled++
			e.appendEvent(ctx, "retro_project_issue_filed", actorType, actorID, map[string]any{
				"retro_run_id": runID,
				"pattern_hash": patternHash,
				"repo":         projectRepo,
				"issue_number": issueOut.IssueNumber,
				"url":          issueOut.URL,
			})
			summary.Results = append(summary.Results, ActionOutcome{
				PatternHash: patternHash,
				ActionType:  store.RetroActionProjectIssue,
				TargetRepo:  projectRepo,
				TargetURL:   issueOut.URL,
				Outcome:     "applied",
			})

		default:
			summary.Results = append(summary.Results, ActionOutcome{
				PatternHash: patternHash,
				ActionType:  actionType,
				Outcome:     "error",
				Error:       fmt.Sprintf("unsupported retro action_type %q", rawProp.ActionType),
			})
		}
	}

	summary.WeeklyPRsUsed = prsUsed
	summary.WeeklyPRsRemaining = maxInt(0, prCap-prsUsed)

	finishedPayload := map[string]any{
		"retro_run_id":         runID,
		"mode":                 normMode,
		"status":               "completed",
		"clusters_found":       summary.ClustersFound,
		"prs_opened":           summary.PRsOpened,
		"project_issues_filed": summary.ProjectIssuesFiled,
		"core_issues_filed":    summary.CoreIssuesFiled,
		"downgraded_to_issue":  summary.DowngradedToIssue,
		"verify_failures":      summary.VerifyFailures,
		"weekly_pr_cap":        summary.WeeklyPRCap,
		"weekly_prs_used":      summary.WeeklyPRsUsed,
	}
	if rawArt != nil {
		finishedPayload["raw_output_artifact_id"] = rawArt.ID
		finishedPayload["raw_output_artifact_kind"] = rawArt.Kind
		finishedPayload["raw_output_artifact_path"] = rawArt.ContentPath
	}
	e.appendEvent(ctx, "retro_run_finished", actorType, actorID, finishedPayload)

	return summary, nil
}

func (e *Executor) executeProjectPR(
	ctx context.Context,
	retroRunID string,
	idx int,
	actorType, actorID, projectRepo string,
	prop pluginhost.RetroProposal,
	cluster Cluster,
	occurrences int,
) ActionOutcome {
	patternHash := strings.TrimSpace(prop.PatternHash)
	outcome := ActionOutcome{
		PatternHash: patternHash,
		ActionType:  store.RetroActionProjectPR,
		TargetRepo:  projectRepo,
	}

	if e.workspace == nil || e.verify == nil {
		outcome.Outcome = "error"
		outcome.Error = "workspace manager and verify runner are required for project_pr"
		return outcome
	}

	if len(prop.Files) == 0 && strings.TrimSpace(prop.Patch) == "" {
		outcome.Outcome = "error"
		outcome.Error = "project_pr requires non-empty files or patch"
		return outcome
	}

	cfg := e.currentConfig()
	baseBranch := strings.TrimSpace(cfg.Project.DefaultBranch)
	if baseBranch == "" {
		baseBranch = "main"
	}
	branchPrefix := sanitizeBranchPrefix(cfg.Project.BranchPrefix)
	branch := fmt.Sprintf("%sretro-%s", branchPrefix, shortHash(patternHash))
	wsRunID := fmt.Sprintf("%s-p%d", retroRunID, idx)

	wsDir, err := e.workspace.PrepareWorkspace(ctx, wsRunID, e.repoHTTPS, baseBranch, branch, e.githubToken)
	if err != nil {
		outcome.Outcome = "error"
		outcome.Error = fmt.Sprintf("prepare workspace: %v", err)
		return outcome
	}
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), retroCleanupTimeout)
		defer cancel()
		if cleanErr := e.workspace.CleanupRun(cleanCtx, wsRunID); cleanErr != nil {
			e.logger.Warn("retro workspace cleanup failed", "ws_run_id", wsRunID, "error", cleanErr)
		}
	}()

	if err := applyProposalChanges(ctx, wsDir, prop); err != nil {
		e.appendEvent(ctx, "retro_pr_apply_failed", actorType, actorID, map[string]any{
			"retro_run_id": retroRunID,
			"pattern_hash": patternHash,
			"error":        err.Error(),
		})
		outcome.Outcome = "error"
		outcome.Error = fmt.Sprintf("apply proposal changes: %v", err)
		return outcome
	}

	// Review Focus #3: Mandatory verify gate BEFORE pushing or opening PR.
	report, verifyErr := e.verify.RunVerify(ctx, wsRunID, wsDir, cfg.Verify)
	if verifyErr != nil || !report.Passed {
		errMsg := ""
		if verifyErr != nil {
			errMsg = verifyErr.Error()
		}
		e.appendEvent(ctx, "retro_pr_verify_failed", actorType, actorID, map[string]any{
			"retro_run_id": retroRunID,
			"pattern_hash": patternHash,
			"failed_check": report.FailedCheck,
			"error":        errMsg,
		})
		outcome.Outcome = "verify_failed"
		if report.FailedCheck != "" {
			outcome.Error = fmt.Sprintf("verify check %q failed", report.FailedCheck)
		} else if verifyErr != nil {
			outcome.Error = verifyErr.Error()
		} else {
			outcome.Error = "verify failed"
		}
		return outcome
	}

	title := fallbackTitle(prop.Title, fmt.Sprintf("Retro fix for pattern %s", shortHash(patternHash)))
	if err := commitWorkspaceIfGitRepo(ctx, wsDir, "retro: "+title, cfg.Git.Signing); err != nil {
		outcome.Outcome = "error"
		outcome.Error = fmt.Sprintf("commit changes: %v", err)
		return outcome
	}

	if err := e.workspace.PushBranch(ctx, wsDir, branch, e.githubToken); err != nil {
		outcome.Outcome = "error"
		outcome.Error = fmt.Sprintf("push branch %s: %v", branch, err)
		return outcome
	}

	riskyLabel := strings.TrimSpace(cfg.Project.RiskyLabel)
	if riskyLabel == "" {
		riskyLabel = defaultRiskyLabel
	}

	// Unconditionally enforce AutoMerge=false, RiskLevel="high", and risky_label.
	prOut, err := e.repo.OpenPR(ctx, OpenPRInput{
		Repo:      projectRepo,
		Title:     title,
		Body:      formatRetroPRBody(prop, cluster, report, riskyLabel),
		Head:      branch,
		Base:      baseBranch,
		Draft:     false,
		AutoMerge: false,
		RiskLevel: "high",
		Labels:    []string{riskyLabel},
	})
	if err != nil {
		outcome.Outcome = "error"
		outcome.Error = fmt.Sprintf("open PR: %v", err)
		return outcome
	}

	if err := e.repo.AddLabels(ctx, projectRepo, prOut.PRNumber, []string{riskyLabel}); err != nil {
		e.logger.Warn("failed to add risky label to retro PR", "repo", projectRepo, "pr_number", prOut.PRNumber, "error", err)
	}

	if err := e.store.RecordRetroAction(ctx, store.RetroAction{
		PatternHash: patternHash,
		Occurrences: occurrences,
		ActionType:  store.RetroActionProjectPR,
		TargetURL:   prOut.URL,
		CreatedAt:   e.now().UTC(),
	}); err != nil {
		outcome.Outcome = "error"
		outcome.Error = fmt.Sprintf("record retro action: %v", err)
		return outcome
	}

	e.appendEvent(ctx, "retro_pr_opened", actorType, actorID, map[string]any{
		"retro_run_id": retroRunID,
		"pattern_hash": patternHash,
		"repo":         projectRepo,
		"branch":       branch,
		"pr_number":    prOut.PRNumber,
		"pr_url":       prOut.URL,
		"risk_level":   "high",
		"auto_merge":   false,
		"risky_label":  riskyLabel,
	})

	outcome.TargetURL = prOut.URL
	outcome.Outcome = "applied"
	return outcome
}

func (e *Executor) resolveWeeklyPRCap(ctx context.Context) int {
	return ResolveWeeklyPRCap(ctx, e.store, e.currentConfig().Retro, e.logger)
}

// ResolveWeeklyPRCap returns the effective weekly retro PR cap, applying the
// bounded runtime_knobs override (retro_max_prs_per_week) when present.
func ResolveWeeklyPRCap(ctx context.Context, st *store.Store, cfg config.RetroConfig, logger *slog.Logger) int {
	if logger == nil {
		logger = slog.Default()
	}
	capVal := cfg.MaxPRsPerWeek
	if capVal < 0 {
		capVal = 0
	}
	if st == nil {
		return capVal
	}

	knob, err := st.GetKnob(ctx, KnobMaxPRsPerWeek)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			logger.Warn("failed to read retro_max_prs_per_week knob, using config", "error", err)
		}
		return capVal
	}

	parsed, err := strconv.Atoi(strings.TrimSpace(knob.Value))
	if err != nil {
		logger.Warn("invalid retro_max_prs_per_week knob value, using config", "value", knob.Value, "error", err)
		return capVal
	}

	maxBound := MaxKnobWeeklyPRCap
	if capVal > maxBound {
		maxBound = capVal
	}
	if parsed < 0 {
		parsed = 0
	}
	if parsed > maxBound {
		parsed = maxBound
	}
	return parsed
}

func (e *Executor) appendEvent(ctx context.Context, eventType, actorType, actorID string, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		raw = []byte("{}")
	}
	if _, err := e.store.AppendEvent(ctx, store.Event{
		EventType:   eventType,
		ActorType:   actorType,
		ActorID:     actorID,
		PayloadJSON: string(raw),
		CreatedAt:   e.now().UTC(),
	}); err != nil {
		e.logger.Warn("failed to append retro event", "event_type", eventType, "error", err)
	}
}

func cleanRepoSlug(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	for _, prefix := range []string{
		"https://github.com/",
		"http://github.com/",
		"ssh://git@github.com/",
		"git@github.com:",
		"github.com/",
	} {
		if strings.HasPrefix(lower, prefix) {
			s = s[len(prefix):]
			break
		}
	}
	s = strings.Trim(s, "/")
	if strings.HasSuffix(strings.ToLower(s), ".git") {
		s = s[:len(s)-4]
	}
	return strings.Trim(s, "/")
}

func normalizeRepoSlug(s string) string {
	return strings.ToLower(cleanRepoSlug(s))
}

func isCoreTargetedProposal(prop pluginhost.RetroProposal, coreRepo string) bool {
	if strings.EqualFold(strings.TrimSpace(prop.ActionType), store.RetroActionCoreIssue) {
		return true
	}
	core := normalizeRepoSlug(coreRepo)
	target := normalizeRepoSlug(prop.TargetRepo)
	return core != "" && target != "" && target == core
}

func applyProposalChanges(ctx context.Context, wsDir string, prop pluginhost.RetroProposal) error {
	baseAbs, err := filepath.Abs(wsDir)
	if err != nil {
		return fmt.Errorf("resolve workspace dir: %w", err)
	}
	baseReal, err := filepath.EvalSymlinks(baseAbs)
	if err != nil {
		return fmt.Errorf("resolve workspace symlinks: %w", err)
	}

	patchText := strings.TrimSpace(prop.Patch)
	if patchText != "" {
		if err := validatePatchContent(patchText, baseAbs, baseReal); err != nil {
			return err
		}
	}

	for _, fc := range prop.Files {
		relPath, err := sanitizeWorkspaceRelPath(fc.Path)
		if err != nil {
			return err
		}
		fullPath, err := validateWorkspaceFileTarget(baseAbs, baseReal, relPath, fc.Path)
		if err != nil {
			return err
		}

		if fc.Delete {
			if err := os.Remove(fullPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("delete %s: %w", relPath, err)
			}
			continue
		}

		if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
			return fmt.Errorf("mkdir for %s: %w", relPath, err)
		}
		if err := os.WriteFile(fullPath, []byte(fc.Content), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", relPath, err)
		}
	}

	if patchText != "" {
		cmd := exec.CommandContext(ctx, "git", "-C", baseAbs, "apply", "--whitespace=nowarn", "-")
		cmd.Stdin = strings.NewReader(patchText + "\n")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("git apply patch: %w: %s", err, strings.TrimSpace(stderr.String()))
		}
	}

	return nil
}

func isWithinBase(baseReal, targetReal string) bool {
	rel, err := filepath.Rel(baseReal, targetReal)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

func validateWorkspaceFileTarget(baseAbs, baseReal, relPath, rawPath string) (string, error) {
	fullPath := filepath.Join(baseAbs, filepath.FromSlash(relPath))
	relCheck, err := filepath.Rel(baseAbs, fullPath)
	if err != nil || relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("file path %q escapes workspace", rawPath)
	}

	if info, lstatErr := os.Lstat(fullPath); lstatErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("refusing to modify symlink target %q", rawPath)
		}
		resolvedFull, evalErr := filepath.EvalSymlinks(fullPath)
		if evalErr != nil {
			return "", fmt.Errorf("resolve symlinks for %q: %w", rawPath, evalErr)
		}
		if !isWithinBase(baseReal, resolvedFull) || resolvedFull == baseReal {
			return "", fmt.Errorf("file path %q escapes workspace", rawPath)
		}
	} else if !errors.Is(lstatErr, os.ErrNotExist) {
		return "", fmt.Errorf("stat %q: %w", rawPath, lstatErr)
	}

	cur := filepath.Dir(fullPath)
	for {
		if info, statErr := os.Lstat(cur); statErr == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				resolvedAncestor, evalErr := filepath.EvalSymlinks(cur)
				if evalErr != nil || !isWithinBase(baseReal, resolvedAncestor) {
					return "", fmt.Errorf("file path %q traverses symlink outside workspace", rawPath)
				}
			}
			resolvedAncestor, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				return "", fmt.Errorf("resolve ancestor symlinks for %q: %w", rawPath, evalErr)
			}
			if !isWithinBase(baseReal, resolvedAncestor) {
				return "", fmt.Errorf("file path %q escapes workspace via symlink", rawPath)
			}
			break
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return "", fmt.Errorf("stat ancestor for %q: %w", rawPath, statErr)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("file path %q has no valid workspace ancestor", rawPath)
		}
		cur = parent
	}

	return fullPath, nil
}

func validatePatchContent(patchText, baseAbs, baseReal string) error {
	lines := strings.Split(strings.ReplaceAll(patchText, "\r\n", "\n"), "\n")
	inHunk := false
	oldRem, newRem := 0, 0

	for _, line := range lines {
		if strings.HasPrefix(line, "diff --git ") {
			inHunk = false
			oldRem, newRem = 0, 0
			paths, err := parseDiffGitPaths(strings.TrimPrefix(line, "diff --git "))
			if err != nil {
				return err
			}
			for _, p := range paths {
				if err := validatePatchPath(p, baseAbs, baseReal); err != nil {
					return err
				}
			}
			continue
		}

		if inHunk {
			switch {
			case strings.HasPrefix(line, " "):
				oldRem--
				newRem--
			case strings.HasPrefix(line, "-"):
				oldRem--
			case strings.HasPrefix(line, "+"):
				newRem--
			case strings.HasPrefix(line, `\`):
				// "\ No newline at end of file"
			default:
				// Treat unexpected non-hunk line as leaving hunk so header checks still apply.
				inHunk = false
				oldRem, newRem = 0, 0
			}
			if oldRem <= 0 && newRem <= 0 {
				inHunk = false
			}
			if inHunk {
				continue
			}
		}

		if strings.HasPrefix(line, "@@ ") {
			if o, n, ok := parseUnifiedHunkHeader(line); ok {
				oldRem, newRem = o, n
				inHunk = oldRem > 0 || newRem > 0
			}
			continue
		}

		for _, modePrefix := range []string{"new file mode ", "deleted file mode ", "old mode ", "new mode "} {
			if strings.HasPrefix(line, modePrefix) {
				mode := strings.TrimSpace(strings.TrimPrefix(line, modePrefix))
				if mode == "120000" {
					return errors.New("symlink file mode 120000 is not allowed in retro patch")
				}
			}
		}
		if strings.HasPrefix(line, "index ") {
			fields := strings.Fields(line)
			if len(fields) >= 3 && fields[len(fields)-1] == "120000" {
				return errors.New("symlink file mode 120000 is not allowed in retro patch")
			}
		}

		switch {
		case strings.HasPrefix(line, "--- "):
			if err := validatePatchHeaderPath(strings.TrimPrefix(line, "--- "), true, baseAbs, baseReal); err != nil {
				return err
			}
		case strings.HasPrefix(line, "+++ "):
			if err := validatePatchHeaderPath(strings.TrimPrefix(line, "+++ "), true, baseAbs, baseReal); err != nil {
				return err
			}
		case strings.HasPrefix(line, "rename from "):
			if err := validatePatchHeaderPath(strings.TrimPrefix(line, "rename from "), false, baseAbs, baseReal); err != nil {
				return err
			}
		case strings.HasPrefix(line, "rename to "):
			if err := validatePatchHeaderPath(strings.TrimPrefix(line, "rename to "), false, baseAbs, baseReal); err != nil {
				return err
			}
		case strings.HasPrefix(line, "copy from "):
			if err := validatePatchHeaderPath(strings.TrimPrefix(line, "copy from "), false, baseAbs, baseReal); err != nil {
				return err
			}
		case strings.HasPrefix(line, "copy to "):
			if err := validatePatchHeaderPath(strings.TrimPrefix(line, "copy to "), false, baseAbs, baseReal); err != nil {
				return err
			}
		}
	}

	return nil
}

func parseUnifiedHunkHeader(line string) (oldCount, newCount int, ok bool) {
	if !strings.HasPrefix(line, "@@ ") {
		return 0, 0, false
	}
	end := strings.Index(line[3:], " @@")
	if end < 0 {
		return 0, 0, false
	}
	ranges := strings.Fields(line[3 : 3+end])
	if len(ranges) != 2 || !strings.HasPrefix(ranges[0], "-") || !strings.HasPrefix(ranges[1], "+") {
		return 0, 0, false
	}
	parseCount := func(spec string) (int, bool) {
		idx := strings.IndexByte(spec, ',')
		if idx < 0 {
			return 1, true
		}
		v, err := strconv.Atoi(spec[idx+1:])
		if err != nil || v < 0 {
			return 0, false
		}
		return v, true
	}
	o, ok1 := parseCount(ranges[0][1:])
	n, ok2 := parseCount(ranges[1][1:])
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	return o, n, true
}

func parseDiffGitPaths(rest string) ([]string, error) {
	trimmed := strings.TrimSpace(rest)
	if trimmed == "" {
		return nil, errors.New("empty diff --git header in retro patch")
	}
	if strings.HasPrefix(trimmed, `"`) {
		p1, rem, ok := splitQuotedToken(trimmed)
		if !ok {
			return nil, fmt.Errorf("malformed quoted diff --git header %q", rest)
		}
		rem = strings.TrimSpace(rem)
		if strings.HasPrefix(rem, `"`) {
			p2, _, ok2 := splitQuotedToken(rem)
			if !ok2 {
				return nil, fmt.Errorf("malformed quoted diff --git header %q", rest)
			}
			return []string{p1, p2}, nil
		}
		if rem == "" {
			return nil, fmt.Errorf("malformed diff --git header %q", rest)
		}
		return []string{p1, rem}, nil
	}
	if strings.HasPrefix(trimmed, "a/") {
		if idx := strings.Index(trimmed, " b/"); idx >= 0 {
			return []string{trimmed[:idx], trimmed[idx+1:]}, nil
		}
	}
	fields := strings.Fields(trimmed)
	if len(fields) < 2 {
		return nil, fmt.Errorf("malformed diff --git header %q", rest)
	}
	return fields, nil
}

func splitQuotedToken(s string) (unquoted, remainder string, ok bool) {
	if !strings.HasPrefix(s, `"`) {
		return "", "", false
	}
	escaped := false
	for i := 1; i < len(s); i++ {
		if escaped {
			escaped = false
			continue
		}
		if s[i] == '\\' {
			escaped = true
			continue
		}
		if s[i] == '"' {
			val, err := strconv.Unquote(s[:i+1])
			if err != nil {
				return "", "", false
			}
			return val, s[i+1:], true
		}
	}
	return "", "", false
}

func validatePatchHeaderPath(raw string, allowTimestamp bool, baseAbs, baseReal string) error {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, `"`) {
		unquoted, _, ok := splitQuotedToken(trimmed)
		if !ok {
			return fmt.Errorf("malformed quoted patch path %q", raw)
		}
		trimmed = unquoted
	} else if allowTimestamp {
		if tabIdx := strings.IndexByte(trimmed, '\t'); tabIdx >= 0 {
			trimmed = trimmed[:tabIdx]
		}
	}
	return validatePatchPath(trimmed, baseAbs, baseReal)
}

func validatePatchPath(rawPath, baseAbs, baseReal string) error {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "/dev/null" {
		return nil
	}
	if strings.HasPrefix(trimmed, "a/") {
		trimmed = trimmed[2:]
	} else if strings.HasPrefix(trimmed, "b/") {
		trimmed = trimmed[2:]
	}
	relPath, err := sanitizeWorkspaceRelPath(trimmed)
	if err != nil {
		return err
	}
	_, err = validateWorkspaceFileTarget(baseAbs, baseReal, relPath, rawPath)
	return err
}

func sanitizeWorkspaceRelPath(p string) (string, error) {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return "", errors.New("empty file path in retro proposal")
	}
	slashed := filepath.ToSlash(trimmed)
	if strings.HasPrefix(slashed, "/") {
		return "", fmt.Errorf("absolute path %q is not allowed in retro proposal", p)
	}
	cleaned := path.Clean(slashed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.ContainsRune(cleaned, '\x00') {
		return "", fmt.Errorf("invalid relative path %q in retro proposal", p)
	}
	if cleaned == ".git" || strings.HasPrefix(cleaned, ".git/") {
		return "", fmt.Errorf("modifying .git path %q is not allowed", p)
	}
	return cleaned, nil
}

func commitWorkspaceIfGitRepo(ctx context.Context, wsDir, message string, signing config.GitSigningConfig) error {
	if info, err := os.Stat(filepath.Join(wsDir, ".git")); err != nil || !info.IsDir() {
		return nil
	}

	statusCmd := exec.CommandContext(ctx, "git", "-C", wsDir, "status", "--porcelain")
	statusOut, err := statusCmd.Output()
	if err != nil {
		return fmt.Errorf("git status: %w", err)
	}
	if strings.TrimSpace(string(statusOut)) == "" {
		return errors.New("retro proposal produced no git changes")
	}

	addCmd := exec.CommandContext(ctx, "git", "-C", wsDir, "add", "-A")
	if out, err := addCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git add: %w: %s", err, strings.TrimSpace(string(out)))
	}

	signSess, err := gitsign.Prepare(signing, gitsign.PrepareOptions{})
	if err != nil {
		return fmt.Errorf("prepare git signing: %w", err)
	}
	defer func() { _ = signSess.Close() }()

	commitArgs := []string{
		"-C", wsDir,
		"-c", "user.name=Software Factory Retro",
		"-c", "user.email=factory-retro@users.noreply.github.com",
	}
	if signSess != nil {
		commitArgs = append(commitArgs, signSess.GitConfigArgs()...)
	}
	commitArgs = append(commitArgs, "commit", "-m", message)

	commitCmd := exec.CommandContext(ctx, "git", commitArgs...)
	if extraEnv := signSess.Env(); len(extraEnv) > 0 {
		commitCmd.Env = append(os.Environ(), extraEnv...)
	}
	if out, err := commitCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git commit: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// --- Default pluginhost / sandbox / harness implementations ---

type pluginRepoActions struct {
	plugins      PluginCaller
	githubPlugin string
}

func (a *pluginRepoActions) OpenPR(ctx context.Context, in OpenPRInput) (OpenPROutput, error) {
	var res struct {
		PRNumber int    `json:"pr_number"`
		URL      string `json:"url"`
	}
	err := a.plugins.Call(ctx, a.githubPlugin, "github.open_pr", map[string]any{
		"repo":  in.Repo,
		"title": in.Title,
		"body":  in.Body,
		"head":  in.Head,
		"base":  in.Base,
		"draft": in.Draft,
	}, &res)
	if err != nil {
		return OpenPROutput{}, err
	}
	return OpenPROutput{
		PRNumber: res.PRNumber,
		URL:      res.URL,
	}, nil
}

func (a *pluginRepoActions) AddLabels(ctx context.Context, repo string, issueOrPR int, labels []string) error {
	if issueOrPR <= 0 || len(labels) == 0 {
		return nil
	}
	var res struct {
		OK bool `json:"ok"`
	}
	return a.plugins.Call(ctx, a.githubPlugin, "github.add_label", map[string]any{
		"repo":        repo,
		"issue_or_pr": issueOrPR,
		"labels":      labels,
	}, &res)
}

func (a *pluginRepoActions) CreateIssue(ctx context.Context, in CreateIssueInput) (CreateIssueOutput, error) {
	var res struct {
		IssueNumber int    `json:"issue_number"`
		URL         string `json:"url"`
	}
	err := a.plugins.Call(ctx, a.githubPlugin, pluginhost.MethodSourceCreateIssue, map[string]any{
		"repo":   in.Repo,
		"title":  in.Title,
		"body":   in.Body,
		"labels": in.Labels,
	}, &res)
	if err != nil {
		return CreateIssueOutput{}, err
	}
	return CreateIssueOutput{
		IssueNumber: res.IssueNumber,
		URL:         res.URL,
	}, nil
}

func (e *Executor) pruneRetroRawOutputs(ctx context.Context) {
	if e == nil || e.store == nil {
		return
	}
	now := time.Now().UTC()
	if e.now != nil {
		now = e.now().UTC()
	}
	cutoff := now.Add(-store.RetroRawOutputRetention)
	removed, err := e.store.DeleteRetroRawOutputsOlderThan(ctx, cutoff)
	if err != nil {
		e.logger.Warn("failed to prune retro raw output artifacts", "error", err)
		return
	}
	for _, art := range removed {
		if path := strings.TrimSpace(art.ContentPath); path != "" {
			if rmErr := os.Remove(path); rmErr != nil && !os.IsNotExist(rmErr) {
				e.logger.Warn("failed to remove pruned retro raw output file", "path", path, "error", rmErr)
			}
		}
	}
}

func (e *Executor) findLatestRawOutputArtifact(ctx context.Context, runID string) *store.Artifact {
	if e == nil || e.store == nil || strings.TrimSpace(runID) == "" {
		return nil
	}
	arts, err := e.store.ListArtifacts(ctx, runID)
	if err != nil {
		return nil
	}
	var latest *store.Artifact
	for i := range arts {
		if arts[i].Kind == store.ArtifactKindRawOutput {
			cp := arts[i]
			latest = &cp
		}
	}
	return latest
}

type pluginRetroClassifier struct {
	cfgPtr      atomic.Pointer[config.Config]
	store       *store.Store
	plugins     PluginCaller
	sandbox     SandboxBackend
	harnesses   *harness.Registry
	artifactDir string
	retroPlugin string
	repoHTTPS   string
	githubToken string
	logger      *slog.Logger
}

func (c *pluginRetroClassifier) setConfig(cfg *config.Config) {
	if c == nil || cfg == nil {
		return
	}
	c.cfgPtr.Store(cfg)
}

func (c *pluginRetroClassifier) Classify(ctx context.Context, req ClassifyRequest) ([]pluginhost.RetroProposal, error) {
	cfg := c.cfgPtr.Load()
	if c.plugins == nil || c.sandbox == nil || c.harnesses == nil || cfg == nil {
		return nil, errors.New("retro classifier requires plugins, sandbox, harnesses, and config")
	}

	harnessName := strings.TrimSpace(cfg.Retro.Harness)
	if harnessName == "" {
		harnessName = defaultRetroHarness
	}
	model := strings.TrimSpace(cfg.Retro.Model)

	wsDir := strings.TrimSpace(req.WorkspaceDir)
	projectRules := strings.TrimSpace(req.ProjectRules)
	if wsDir == "" {
		baseBranch := strings.TrimSpace(cfg.Project.DefaultBranch)
		if baseBranch == "" {
			baseBranch = "main"
		}
		prepWS, err := c.sandbox.PrepareWorkspace(ctx, req.RunID, c.repoHTTPS, baseBranch, baseBranch, c.githubToken)
		if err != nil {
			return nil, fmt.Errorf("prepare retro analysis workspace: %w", err)
		}
		wsDir = prepWS
		defer func() {
			cleanCtx, cancel := context.WithTimeout(context.Background(), retroCleanupTimeout)
			defer cancel()
			if cleanErr := c.sandbox.CleanupRun(cleanCtx, req.RunID); cleanErr != nil {
				c.logger.Warn("retro classifier workspace cleanup failed", "run_id", req.RunID, "error", cleanErr)
			}
		}()
	}

	if projectRules == "" {
		projectRules = loadProjectRules(wsDir)
	}

	pluginClusters := make([]pluginhost.RetroCluster, 0, len(req.Clusters))
	for _, cl := range req.Clusters {
		pluginClusters = append(pluginClusters, pluginhost.RetroCluster{
			PatternHash:              cl.PatternHash,
			Category:                 cl.Category,
			Signature:                cl.Signature,
			Occurrences:              cl.Occurrences,
			RunIDs:                   cl.RunIDs,
			SampleLogs:               cl.SampleLogs,
			PreferDeterministicCheck: cl.PreferDeterministicCheck,
		})
	}

	maxRemaining := req.MaxPRsRemaining
	var prepRes pluginhost.AgentRunResult
	if err := c.plugins.Call(ctx, c.retroPlugin, pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
		Mode:            "prepare",
		RunID:           req.RunID,
		Step:            "retro",
		WorkspaceDir:    wsDir,
		ProjectRepo:     req.ProjectRepo,
		CoreRepo:        req.CoreRepo,
		ProjectRules:    projectRules,
		VerifySummary:   req.VerifySummary,
		MaxPRsRemaining: &maxRemaining,
		Clusters:        pluginClusters,
		Harness:         harnessName,
		Model:           model,
	}, &prepRes); err != nil {
		return nil, fmt.Errorf("retro prepare: %w", err)
	}

	adapter, err := c.harnesses.Get(harnessName)
	if err != nil {
		return nil, fmt.Errorf("resolve retro harness %q: %w", harnessName, err)
	}

	isHostBackend := strings.EqualFold(strings.TrimSpace(cfg.Sandbox.Backend), "host")
	execWorkDir := strings.TrimSpace(cfg.Sandbox.WorkDir)
	if execWorkDir == "" {
		execWorkDir = "/workspace"
	}
	promptName := fmt.Sprintf(".factory-retro-prompt-%s.txt", req.RunID)
	execPromptPath := path.Join(execWorkDir, promptName)
	hostPromptPath := filepath.Join(wsDir, promptName)
	if isHostBackend {
		execWorkDir = wsDir
		execPromptPath = hostPromptPath
	}
	if err := os.WriteFile(hostPromptPath, []byte(prepRes.Prompt), 0o600); err != nil {
		return nil, fmt.Errorf("write retro prompt file: %w", err)
	}
	defer func() { _ = os.Remove(hostPromptPath) }()

	inv := harness.Invocation{
		PromptFile:      execPromptPath,
		Model:           model,
		ReasoningEffort: strings.TrimSpace(cfg.Retro.ReasoningEffort),
		HarnessArgs:     harness.CompactArgs(cfg.Retro.HarnessArgs),
		WorkDir:         execWorkDir,
		Env:             harness.WithProcessCursorAPIKey(nil),
	}
	var (
		cmd      []string
		extraEnv []string
	)
	if specAdapter, ok := adapter.(harness.CommandSpecAdapter); ok {
		spec, buildErr := specAdapter.BuildCommandSpec(inv)
		if buildErr != nil {
			return nil, fmt.Errorf("build retro harness command: %w", buildErr)
		}
		cmd = spec.Command
		extraEnv = harness.EnvMapToSortedSlice(spec.Env)
	} else {
		var buildErr error
		cmd, buildErr = adapter.BuildCommand(inv)
		if buildErr != nil {
			return nil, fmt.Errorf("build retro harness command: %w", buildErr)
		}
	}

	execRes, err := c.sandbox.RunInSandbox(ctx, sandbox.ExecRequest{
		RunID:          req.RunID,
		Project:        cfg.Project.Name,
		WorkspaceDir:   wsDir,
		Command:        cmd,
		WorkDir:        execWorkDir,
		ExtraEnv:       extraEnv,
		DisableSigning: true,
	})
	if err != nil {
		c.saveRawOutputArtifact(ctx, req.RunID, store.RawAgentOutput{
			StepName:   "retro",
			Harness:    harnessName,
			Model:      model,
			ExitCode:   execRes.ExitCode,
			TimedOut:   execRes.TimedOut,
			DurationMS: execRes.Duration.Milliseconds(),
			Stdout:     execRes.Stdout,
			Stderr:     execRes.Stderr,
			Error:      err.Error(),
		})
		return nil, fmt.Errorf("run retro in sandbox: %w", err)
	}

	hRes, parseErr := adapter.ParseOutput([]byte(execRes.Stdout), []byte(execRes.Stderr))
	if parseErr != nil || strings.TrimSpace(execRes.Stdout) == "" || strings.TrimSpace(hRes.Output) == "" {
		var retErr error
		if execRes.TimedOut {
			retErr = fmt.Errorf("retro harness timed out (exit_code=%d, parse_err=%v): %s", execRes.ExitCode, parseErr, strings.TrimSpace(execRes.Stderr))
		} else if execRes.ExitCode != 0 {
			retErr = fmt.Errorf("retro harness failed (exit_code=%d, parse_err=%v): %s", execRes.ExitCode, parseErr, strings.TrimSpace(execRes.Stderr))
		} else if parseErr != nil {
			retErr = fmt.Errorf("parse retro harness output: %w", parseErr)
		}
		if retErr != nil {
			c.saveRawOutputArtifact(ctx, req.RunID, store.RawAgentOutput{
				StepName:   "retro",
				Harness:    harnessName,
				Model:      model,
				ExitCode:   execRes.ExitCode,
				TimedOut:   execRes.TimedOut,
				DurationMS: execRes.Duration.Milliseconds(),
				Stdout:     execRes.Stdout,
				Stderr:     execRes.Stderr,
				ParsedText: hRes.Output,
				Error:      retErr.Error(),
			})
			return nil, retErr
		}
	}

	usage := pluginhost.UsageFromHarness(hRes)
	var parseRes pluginhost.AgentRunResult
	parsePluginErr := c.plugins.Call(ctx, c.retroPlugin, pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
		Mode:           "parse",
		RunID:          req.RunID,
		Step:           "retro",
		RawAgentOutput: hRes.Output,
		Usage:          &usage,
	}, &parseRes)

	rawPayload := store.RawAgentOutput{
		StepName:   "retro",
		Harness:    harnessName,
		Model:      model,
		ExitCode:   execRes.ExitCode,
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
	c.saveRawOutputArtifact(ctx, req.RunID, rawPayload)

	if parsePluginErr != nil {
		return nil, fmt.Errorf("retro parse: %w", parsePluginErr)
	}
	if parseRes.Status == "failed" {
		return nil, fmt.Errorf("retro plugin parse failed: %s", parseRes.Summary)
	}
	return parseRes.Proposals, nil
}

func (c *pluginRetroClassifier) saveRawOutputArtifact(ctx context.Context, runID string, payload store.RawAgentOutput) {
	if c.store == nil || strings.TrimSpace(runID) == "" {
		return
	}
	artifactDir := strings.TrimSpace(c.artifactDir)
	if artifactDir == "" {
		artifactDir = filepath.Join(os.TempDir(), "factory-artifacts")
	}

	if payload.TimedOut && payload.ExitCode == 0 {
		payload.ExitCode = -1
	}
	stdoutBytes := len(payload.Stdout)
	stderrBytes := len(payload.Stderr)
	payload, storedTruncated := store.CapRawAgentOutput(payload)

	rawJSON, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		c.logger.Warn("failed to marshal retro raw output", "run_id", runID, "error", err)
		return
	}

	artID := newRetroID("art")
	dir := filepath.Join(artifactDir, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		c.logger.Warn("failed to create retro artifact dir", "run_id", runID, "error", err)
		return
	}
	fileName := fmt.Sprintf("%s-%s.json", store.ArtifactKindRawOutput, artID)
	fullPath := filepath.Join(dir, fileName)
	if err := os.WriteFile(fullPath, rawJSON, 0o600); err != nil {
		c.logger.Warn("failed to write retro raw output artifact", "run_id", runID, "error", err)
		return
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
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		metaJSON = []byte("{}")
	}

	saveCtx := ctx
	var cancel context.CancelFunc
	if saveCtx == nil || saveCtx.Err() != nil {
		saveCtx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}

	sum := sha256.Sum256(rawJSON)
	if err := c.store.SaveArtifact(saveCtx, store.Artifact{
		ID:           artID,
		RunID:        runID,
		Kind:         store.ArtifactKindRawOutput,
		ContentPath:  fullPath,
		SHA256:       hex.EncodeToString(sum[:]),
		MetadataJSON: string(metaJSON),
		CreatedAt:    time.Now().UTC(),
	}); err != nil {
		c.logger.Warn("failed to save retro raw output artifact record", "run_id", runID, "error", err)
	}
}

func formatRetroPRBody(prop pluginhost.RetroProposal, cluster Cluster, report sandbox.VerifyReport, riskyLabel string) string {
	var b strings.Builder
	b.WriteString("## Retrospective Summary\n")
	if body := strings.TrimSpace(prop.Body); body != "" {
		b.WriteString(body)
		b.WriteString("\n\n")
	} else if prop.Summary != "" {
		b.WriteString(prop.Summary)
		b.WriteString("\n\n")
	}

	if cluster.PatternHash != "" {
		b.WriteString("## Recurring Pattern Evidence\n")
		fmt.Fprintf(&b, "- **Pattern Hash:** `%s`\n", cluster.PatternHash)
		fmt.Fprintf(&b, "- **Category:** `%s`\n", cluster.Category)
		fmt.Fprintf(&b, "- **Occurrences:** %d\n", cluster.Occurrences)
		if len(cluster.RunIDs) > 0 {
			fmt.Fprintf(&b, "- **Affected Runs:** %s\n", strings.Join(cluster.RunIDs, ", "))
		}
		b.WriteString("\n")
	}

	b.WriteString("## Verification Evidence\n")
	if len(report.Checks) == 0 {
		b.WriteString("- Verification passed.\n\n")
	} else {
		for _, chk := range report.Checks {
			status := "PASS"
			if !chk.Passed {
				status = "FAIL"
			}
			fmt.Fprintf(&b, "- `%s`: %s\n", chk.Name, status)
		}
		b.WriteString("\n")
	}

	b.WriteString("## Risk & Merge Policy\n")
	b.WriteString("- **Risk level:** `high`\n")
	fmt.Fprintf(&b, "- **Label:** `%s`\n", riskyLabel)
	b.WriteString("- **Merge policy:** Retro PRs never auto-merge (`auto_merge=false`); human review and merge required.\n")
	return b.String()
}

func formatCoreIssueBody(prop pluginhost.RetroProposal, cluster Cluster, projectRepo string) string {
	var b strings.Builder
	if body := strings.TrimSpace(prop.Body); body != "" {
		b.WriteString(body)
		b.WriteString("\n\n")
	}
	b.WriteString("## Retrospective Context\n")
	if projectRepo != "" {
		fmt.Fprintf(&b, "- **Source Project Repo:** `%s`\n", projectRepo)
	}
	fmt.Fprintf(&b, "- **Pattern Hash:** `%s`\n", strings.TrimSpace(prop.PatternHash))
	if cluster.Category != "" {
		fmt.Fprintf(&b, "- **Category:** `%s`\n", cluster.Category)
	}
	if cluster.Occurrences > 0 {
		fmt.Fprintf(&b, "- **Occurrences:** %d\n", cluster.Occurrences)
	}
	if cluster.Signature != "" {
		fmt.Fprintf(&b, "- **Signature:** `%s`\n", cluster.Signature)
	}
	return b.String()
}

func formatProjectIssueBody(prop pluginhost.RetroProposal, cluster Cluster) string {
	var b strings.Builder
	if body := strings.TrimSpace(prop.Body); body != "" {
		b.WriteString(body)
		b.WriteString("\n\n")
	}
	b.WriteString("## Retrospective Evidence\n")
	fmt.Fprintf(&b, "- **Pattern Hash:** `%s`\n", strings.TrimSpace(prop.PatternHash))
	if cluster.Category != "" {
		fmt.Fprintf(&b, "- **Category:** `%s`\n", cluster.Category)
	}
	if cluster.Occurrences > 0 {
		fmt.Fprintf(&b, "- **Occurrences:** %d\n", cluster.Occurrences)
	}
	if len(cluster.RunIDs) > 0 {
		fmt.Fprintf(&b, "- **Affected Runs:** %s\n", strings.Join(cluster.RunIDs, ", "))
	}
	return b.String()
}

func formatCapDowngradedIssueBody(prop pluginhost.RetroProposal, cluster Cluster, used, capVal int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "> **Note:** Downgraded from `project_pr` to `project_issue` because the weekly retro PR cap (`%d/%d`) was reached.\n\n", used, capVal)
	b.WriteString(formatProjectIssueBody(prop, cluster))
	return b.String()
}

func formatVerifyConfigSummary(v config.VerifyConfig) string {
	var parts []string
	if strings.TrimSpace(v.Build) != "" {
		parts = append(parts, "build: "+strings.TrimSpace(v.Build))
	}
	if strings.TrimSpace(v.Test) != "" {
		parts = append(parts, "test: "+strings.TrimSpace(v.Test))
	}
	if strings.TrimSpace(v.Lint) != "" {
		parts = append(parts, "lint: "+strings.TrimSpace(v.Lint))
	}
	for _, c := range v.Custom {
		parts = append(parts, fmt.Sprintf("custom(%s): %s", strings.TrimSpace(c.Name), strings.TrimSpace(c.Command)))
	}
	return strings.Join(parts, "\n")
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

func resolvePluginName(configured, fallback string) string {
	name := strings.TrimSpace(configured)
	name = strings.TrimPrefix(name, "builtin://")
	name = strings.TrimPrefix(name, "builtin/")
	if name == "" {
		return fallback
	}
	return name
}

func resolveActorType(actorID string) string {
	switch strings.ToLower(strings.TrimSpace(actorID)) {
	case "", "system", "scheduler", "cron", SchedulerActorID:
		return "system"
	default:
		return "human"
	}
}

func fallbackTitle(title, fallback string) string {
	if trimmed := strings.TrimSpace(title); trimmed != "" {
		return trimmed
	}
	return fallback
}

func shortHash(h string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.TrimSpace(h) {
		isSafe := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-'
		if isSafe {
			b.WriteRune(r)
			prevDash = (r == '-')
		} else if b.Len() > 0 && !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	cleaned := strings.Trim(b.String(), "-_")
	if len(cleaned) > retroBranchMaxSuffix {
		cleaned = strings.TrimRight(cleaned[:retroBranchMaxSuffix], "-_")
	}
	if cleaned == "" {
		return "fix"
	}
	return cleaned
}

func sanitizeBranchPrefix(prefix string) string {
	trimmed := strings.TrimSpace(prefix)
	if trimmed == "" {
		return "factory/"
	}
	hadTrailingSlash := strings.HasSuffix(trimmed, "/")

	s := trimmed
	for strings.Contains(s, "@{") {
		s = strings.ReplaceAll(s, "@{", "-")
	}

	var b strings.Builder
	for _, r := range s {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
			continue
		}
		if strings.ContainsRune(":~^?*[\\{}", r) {
			continue
		}
		b.WriteRune(r)
	}
	s = b.String()
	for strings.Contains(s, "..") {
		s = strings.ReplaceAll(s, "..", ".")
	}

	parts := strings.Split(s, "/")
	cleanParts := make([]string, 0, len(parts))
	for _, seg := range parts {
		seg = strings.TrimLeft(seg, ".-")
		seg = strings.TrimRight(seg, ".")
		for strings.HasSuffix(seg, ".lock") {
			seg = strings.TrimSuffix(seg, ".lock")
			seg = strings.TrimRight(seg, ".")
		}
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		cleanParts = append(cleanParts, seg)
	}

	out := strings.Join(cleanParts, "/")
	out = strings.TrimLeft(out, "/-")
	if out == "" {
		return "factory/"
	}
	if hadTrailingSlash {
		return out + "/"
	}
	return out
}

func newRetroID(prefix string) string {
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UTC().UnixNano())
	}
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(buf[:]))
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
