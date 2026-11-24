package onboard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/deploy/stamps"
	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/hermes"
	"github.com/Ali4mini/software-factory/internal/ports"
)

// CheckStatus represents the outcome of a single onboarding checklist item.
type CheckStatus string

const (
	StatusPass CheckStatus = "PASS"
	StatusWarn CheckStatus = "WARN"
	StatusFail CheckStatus = "FAIL"
)

// CheckItem is one named line on the unified onboarding checklist.
type CheckItem struct {
	Name   string      `json:"name"`
	Status CheckStatus `json:"status"`
	Detail string      `json:"detail"`
}

// Report aggregates everything established and verified by `factory onboard`.
type Report struct {
	OK            bool        `json:"ok"`
	Repo          string      `json:"repo"`
	Project       string      `json:"project"`
	OutDir        string      `json:"out_dir"`
	DefaultBranch string      `json:"default_branch"`
	Template      string      `json:"template"`
	OAuthMount    string      `json:"oauth_mount,omitempty"`
	CoreBindAddr  string      `json:"core_bind_addr,omitempty"`
	DashboardAddr string      `json:"dashboard_addr,omitempty"`
	Checks        []CheckItem `json:"checks"`
}

// Options configures a `factory onboard` run.
type Options struct {
	Repo          string
	Project       string
	OutDir        string
	Template      string
	OAuthMount    string
	BotLogin      string
	OperatorsJSON string
	BindHost      string
	APIPort       int
	DashboardPort int
	Image         string
	ProtectBranch bool
	GitHubAPIURL  string
	TokenEnv      string
	Token         string
	// APITimeout bounds network/API/doctor operations AFTER interactive token prompting completes.
	// Defaults to 60s when zero and the caller context has no deadline.
	APITimeout time.Duration

	// Injectable dependencies for testing.
	HTTPClient            *http.Client
	PortProber            *ports.Prober
	LookupEnv             func(string) (string, bool)
	PromptToken           func(promptOut io.Writer, repo string) (string, error)
	PromptOut             io.Writer
	DoctorInsideContainer *bool
}

// Run executes the end-to-end idempotent project onboarding workflow and returns
// the unified checklist report.
func Run(ctx context.Context, opts Options) (Report, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	report := Report{
		Repo:    strings.TrimSpace(opts.Repo),
		Project: strings.TrimSpace(opts.Project),
		OutDir:  strings.TrimSpace(opts.OutDir),
	}

	owner, repoName, err := splitRepo(report.Repo)
	if err != nil {
		return report, err
	}
	if report.Project == "" {
		return report, errors.New("--project is required")
	}
	if report.OutDir == "" {
		return report, errors.New("--out is required")
	}

	fallbackTmpl := strings.TrimSpace(opts.Template)
	if fallbackTmpl != "" {
		available := stamps.AvailableTemplates()
		if !slices.Contains(available, fallbackTmpl) {
			return report, fmt.Errorf("unknown --template %q (available: %s)", fallbackTmpl, strings.Join(available, ", "))
		}
	}
	if opts.APIPort < 0 || opts.APIPort > ports.MaxPort {
		return report, fmt.Errorf("--api-port must be between 0 and %d, got %d", ports.MaxPort, opts.APIPort)
	}
	if opts.DashboardPort < 0 || opts.DashboardPort > ports.MaxPort {
		return report, fmt.Errorf("--dashboard-port must be between 0 and %d, got %d", ports.MaxPort, opts.DashboardPort)
	}
	if opts.APIPort > 0 && opts.DashboardPort > 0 && opts.APIPort == opts.DashboardPort {
		return report, fmt.Errorf("--api-port and --dashboard-port must be distinct (both set to %d)", opts.APIPort)
	}

	lookupEnv := opts.LookupEnv
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}

	existingEnv, _ := ports.ParseDotEnv(filepath.Join(report.OutDir, ".env"))

	// Resolve GitHub token BEFORE starting any API timeout so interactive PAT creation/pasting never expires.
	token, tokenErr := resolveToken(opts, existingEnv, lookupEnv, report.Repo)
	if tokenErr != nil {
		return report, fmt.Errorf("resolve GitHub token: %w", tokenErr)
	}

	// Bound network/API and doctor calls after interactive token resolution.
	apiCtx := ctx
	var apiCancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		timeout := opts.APITimeout
		if timeout <= 0 {
			timeout = 60 * time.Second
		}
		apiCtx, apiCancel = context.WithTimeout(ctx, timeout)
		defer apiCancel()
	}

	// Resolve shared logins mount path (explicit -> existing factory.yaml -> existing .env -> default).
	oauthMount := resolveOAuthMount(opts.OAuthMount, report.OutDir, existingEnv, lookupEnv)
	report.OAuthMount = oauthMount

	gh := NewGitHubClient(opts.GitHubAPIURL, token, opts.HTTPClient)

	// Step 1: Detect default branch and stack template from GitHub API.
	// If GetRepo fails, abort before stamping guessed files or writing an unverified token into .env.
	repoInfo, _, repoErr := gh.GetRepo(apiCtx, owner, repoName)
	if repoErr != nil {
		report.Checks = append(report.Checks, CheckItem{
			Name:   "repo_detection",
			Status: StatusFail,
			Detail: fmt.Sprintf("failed to inspect %s: %v (aborted before stamping files or writing .env)", report.Repo, repoErr),
		})
		report.OK = false
		return report, nil
	}

	defaultBranch := strings.TrimSpace(repoInfo.DefaultBranch)
	if defaultBranch == "" {
		defaultBranch = "main"
	}
	entries, _, contentsErr := gh.ListRootContents(apiCtx, owner, repoName, defaultBranch)
	tmpl, detected, marker := DetectTemplate(entries, fallbackTmpl)
	report.DefaultBranch = defaultBranch
	report.Template = tmpl
	if contentsErr != nil {
		report.Checks = append(report.Checks, CheckItem{
			Name:   "repo_detection",
			Status: StatusWarn,
			Detail: fmt.Sprintf("detected default_branch=%s; could not list root contents (%v), using template=%s", defaultBranch, contentsErr, tmpl),
		})
	} else if detected {
		report.Checks = append(report.Checks, CheckItem{
			Name:   "repo_detection",
			Status: StatusPass,
			Detail: fmt.Sprintf("detected default_branch=%s, template=%s (matched %s)", defaultBranch, tmpl, marker),
		})
	} else {
		report.Checks = append(report.Checks, CheckItem{
			Name:   "repo_detection",
			Status: StatusPass,
			Detail: fmt.Sprintf("detected default_branch=%s; no stack markers in root, using fallback template=%s", defaultBranch, tmpl),
		})
	}

	// Step 2: Create the three required labels idempotently.
	labelRes, labelErr := gh.EnsureLabels(apiCtx, owner, repoName)
	if labelErr != nil {
		report.Checks = append(report.Checks, CheckItem{
			Name:   "github_labels",
			Status: StatusFail,
			Detail: fmt.Sprintf("failed to ensure required labels on %s: %v", report.Repo, labelErr),
		})
	} else {
		report.Checks = append(report.Checks, CheckItem{
			Name:   "github_labels",
			Status: StatusPass,
			Detail: formatLabelDetail(labelRes),
		})
	}

	// Step 3: Stamp project files into --out idempotently.
	stampRes, stampErr := StampProjectIdempotent(apiCtx, StampConfig{
		Template:      report.Template,
		ProjectName:   report.Project,
		Repo:          report.Repo,
		DefaultBranch: report.DefaultBranch,
		OutDir:        report.OutDir,
		Image:         opts.Image,
		OAuthMount:    oauthMount,
		BindHost:      opts.BindHost,
		ExplicitAPI:   opts.APIPort,
		ExplicitDash:  opts.DashboardPort,
		PortProber:    opts.PortProber,
	})
	if stampErr != nil {
		report.Checks = append(report.Checks, CheckItem{
			Name:   "stamped_files",
			Status: StatusFail,
			Detail: fmt.Sprintf("failed to stamp project files into %s: %v", report.OutDir, stampErr),
		})
		report.Checks = append(report.Checks, CheckItem{
			Name:   "dotenv_file",
			Status: StatusFail,
			Detail: "skipped writing .env because stamping failed",
		})
	} else {
		report.CoreBindAddr = ports.FormatHostPort(stampRes.BindHost, stampRes.CorePort)
		report.DashboardAddr = ports.FormatHostPort(stampRes.BindHost, stampRes.DashboardPort)
		report.Checks = append(report.Checks, CheckItem{
			Name:   "stamped_files",
			Status: StatusPass,
			Detail: formatStampDetail(report.OutDir, stampRes),
		})

		// Step 4: Generate or idempotently update .env with mode 0600 (never echoing token).
		botLogin := strings.TrimSpace(opts.BotLogin)
		if botLogin == "" {
			if v, ok := lookupEnv("FACTORY_GITHUB_BOT_LOGIN"); ok {
				botLogin = strings.TrimSpace(v)
			}
		}
		operatorsJSON := strings.TrimSpace(opts.OperatorsJSON)
		if operatorsJSON == "" {
			if v, ok := lookupEnv("FACTORY_OPERATORS_JSON"); ok {
				operatorsJSON = strings.TrimSpace(v)
			}
		}

		envRes, envErr := WriteOrUpdateDotEnv(report.OutDir, DotEnvConfig{
			ProjectName:   report.Project,
			BindHost:      stampRes.BindHost,
			CorePort:      stampRes.CorePort,
			DashboardPort: stampRes.DashboardPort,
			GitHubToken:   token,
			BotLogin:      botLogin,
			OperatorsJSON: operatorsJSON,
			OAuthMount:    oauthMount,
		})
		if envErr != nil {
			report.Checks = append(report.Checks, CheckItem{
				Name:   "dotenv_file",
				Status: StatusFail,
				Detail: fmt.Sprintf("failed to write .env: %v", envErr),
			})
		} else {
			action := "created"
			if envRes.Preserved {
				action = "preserved"
			} else if envRes.Updated {
				action = "updated"
			}
			report.Checks = append(report.Checks, CheckItem{
				Name:   "dotenv_file",
				Status: StatusPass,
				Detail: fmt.Sprintf("%s %s (mode %04o)", action, envRes.Path, envRes.Mode.Perm()),
			})
		}
	}

	// Step 5: Verify token permissions against the repo.
	permRes := gh.VerifyTokenPermissions(apiCtx, owner, repoName, labelRes.IssuesWriteVerified)
	if permRes.OK {
		report.Checks = append(report.Checks, CheckItem{
			Name:   "token_permissions",
			Status: StatusPass,
			Detail: permRes.Detail,
		})
	} else {
		report.Checks = append(report.Checks, CheckItem{
			Name:   "token_permissions",
			Status: StatusFail,
			Detail: permRes.Detail,
		})
	}

	// Step 6: Check shared logins folder (warn on missing logins, never silently skip).
	report.Checks = append(report.Checks, CheckSharedLogins(oauthMount)...)

	// Step 7: Optionally enable branch protection ONLY when --protect-branch is explicitly passed.
	if opts.ProtectBranch {
		bpRes, bpErr := gh.EnableBranchProtection(apiCtx, owner, repoName, report.DefaultBranch)
		if bpErr != nil {
			report.Checks = append(report.Checks, CheckItem{
				Name:   "branch_protection_setup",
				Status: StatusFail,
				Detail: bpErr.Error(),
			})
		} else {
			report.Checks = append(report.Checks, CheckItem{
				Name:   "branch_protection_setup",
				Status: StatusPass,
				Detail: bpRes.Detail,
			})
		}
	}

	// Step 8: Run doctor checks automatically and append to the unified checklist.
	doctorReport := hermes.RunDoctor(apiCtx, hermes.DoctorInput{
		Repo:            report.Repo,
		DefaultBranch:   report.DefaultBranch,
		BotToken:        token,
		GitHubAPIURL:    opts.GitHubAPIURL,
		HTTPClient:      opts.HTTPClient,
		OAuthMountPath:  oauthMount,
		CheckPorts:      true,
		ProjectName:     report.Project,
		CoreBindAddr:    report.CoreBindAddr,
		DashboardAddr:   report.DashboardAddr,
		PortProber:      opts.PortProber,
		InsideContainer: opts.DoctorInsideContainer,
		LookupEnv:       lookupEnv,
	})
	for _, chk := range doctorReport.Checks {
		status := StatusPass
		detail := chk.Detail
		if !chk.Passed {
			status = StatusFail
			if chk.Name == "branch_protection" && !opts.ProtectBranch {
				detail += " (re-run with --protect-branch to enable)"
			}
		}
		report.Checks = append(report.Checks, CheckItem{
			Name:   chk.Name,
			Status: status,
			Detail: detail,
		})
	}

	report.OK = true
	for _, item := range report.Checks {
		if item.Status == StatusFail {
			report.OK = false
			break
		}
	}

	return report, nil
}

// FormatChecklist prints a single unified pass/warn/fail checklist to w.
func FormatChecklist(w io.Writer, report Report) {
	if w == nil {
		return
	}
	_, _ = fmt.Fprintf(w, "Onboarding checklist for %s (%s)\n", report.Project, report.Repo)
	_, _ = fmt.Fprintf(w, "  Directory:      %s\n", report.OutDir)
	_, _ = fmt.Fprintf(w, "  Default branch: %s\n", report.DefaultBranch)
	_, _ = fmt.Fprintf(w, "  Template:       %s\n", report.Template)
	if report.CoreBindAddr != "" || report.DashboardAddr != "" {
		_, _ = fmt.Fprintf(w, "  Ports:          core=%s dashboard=%s\n", report.CoreBindAddr, report.DashboardAddr)
	}
	_, _ = fmt.Fprintln(w)

	var passed, warned, failed int
	for _, item := range report.Checks {
		switch item.Status {
		case StatusPass:
			passed++
		case StatusWarn:
			warned++
		case StatusFail:
			failed++
		}
		_, _ = fmt.Fprintf(w, "[%s] %s: %s\n", item.Status, item.Name, item.Detail)
	}

	_, _ = fmt.Fprintln(w)
	if report.OK {
		_, _ = fmt.Fprintf(w, "Result: READY (%d passed, %d warnings, %d failed)\n", passed, warned, failed)
	} else {
		_, _ = fmt.Fprintf(w, "Result: ACTION REQUIRED (%d passed, %d warnings, %d failed)\n", passed, warned, failed)
	}
}

func resolveToken(opts Options, existingEnv map[string]string, lookupEnv func(string) (string, bool), repo string) (string, error) {
	if tok := strings.TrimSpace(opts.Token); tok != "" {
		return tok, nil
	}
	if envName := strings.TrimSpace(opts.TokenEnv); envName != "" {
		if val, ok := lookupEnv(envName); ok && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val), nil
		}
	}
	for _, name := range []string{"FACTORY_GITHUB_TOKEN", "GITHUB_TOKEN"} {
		if val, ok := lookupEnv(name); ok && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val), nil
		}
	}
	if existingTok := strings.TrimSpace(existingEnv["FACTORY_GITHUB_TOKEN"]); existingTok != "" {
		return existingTok, nil
	}
	promptFn := opts.PromptToken
	if promptFn == nil {
		promptFn = PromptHiddenToken
	}
	return promptFn(opts.PromptOut, repo)
}

func resolveOAuthMount(explicit, outDir string, existingEnv map[string]string, lookupEnv func(string) (string, bool)) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	if cfg, err := config.Load(filepath.Join(outDir, "factory.yaml")); err == nil && cfg != nil {
		if v := strings.TrimSpace(cfg.Sandbox.OAuthMountPath); v != "" {
			return v
		}
	}
	if v := strings.TrimSpace(existingEnv["FACTORY_OAUTH_MOUNT"]); v != "" {
		return v
	}
	return DefaultOAuthMountPath(lookupEnv)
}

func splitRepo(raw string) (string, string, error) {
	trimmed := strings.TrimSpace(raw)
	owner, repo, ok := strings.Cut(trimmed, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", "", fmt.Errorf("--repo must be in <owner>/<repo> format, got %q", raw)
	}
	return owner, repo, nil
}

func formatLabelDetail(res LabelSyncResult) string {
	var parts []string
	if len(res.Created) > 0 {
		parts = append(parts, "created: "+strings.Join(res.Created, ", "))
	}
	if len(res.Existing) > 0 {
		parts = append(parts, "already present: "+strings.Join(res.Existing, ", "))
	}
	if len(parts) == 0 {
		return "all required labels verified"
	}
	return strings.Join(parts, "; ")
}

func formatStampDetail(outDir string, res StampResult) string {
	switch {
	case len(res.Written) > 0 && len(res.Preserved) > 0:
		return fmt.Sprintf("wrote %d file(s), preserved %d existing file(s) in %s (factory.yaml valid)", len(res.Written), len(res.Preserved), outDir)
	case len(res.Written) > 0:
		return fmt.Sprintf("wrote %d file(s) into %s (factory.yaml valid)", len(res.Written), outDir)
	case len(res.Preserved) > 0:
		return fmt.Sprintf("preserved %d existing file(s) in %s (factory.yaml valid)", len(res.Preserved), outDir)
	default:
		return fmt.Sprintf("verified stamped directory %s (factory.yaml valid)", outDir)
	}
}
