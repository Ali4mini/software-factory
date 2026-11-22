package hermes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"
)

const (
	defaultGitHubAPIURL = "https://api.github.com"
	githubAPIVersion    = "2022-11-28"
	doctorUserAgent     = "software-factory-doctor/0.1.0"
	maxAPIErrorBytes    = 64 * 1024
)

// DoctorInput configures the mechanical Hermes / GitHub / checkout safety checks.
type DoctorInput struct {
	Repo              string
	DefaultBranch     string
	BotToken          string
	HermesToken       string
	LocalCheckoutPath string
	GitHubAPIURL      string
	HTTPClient        *http.Client
}

// DoctorCheck records the outcome of a single mechanical verification check.
type DoctorCheck struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

// DoctorReport aggregates all doctor checks and overall readiness.
type DoctorReport struct {
	OK     bool          `json:"ok"`
	Checks []DoctorCheck `json:"checks"`
}

// RunDoctor mechanically verifies:
//  1. The factory GitHub bot token has pull and push permissions on Repo.
//  2. Branch protection is enabled on DefaultBranch.
//  3. When HermesToken is provided, it is strictly read-only (fails loudly if push/admin/maintain is true).
//  4. When LocalCheckoutPath is provided, creating a probe file fails with permission/read-only error.
func RunDoctor(ctx context.Context, in DoctorInput) DoctorReport {
	if ctx == nil {
		ctx = context.Background()
	}

	apiURL := strings.TrimRight(strings.TrimSpace(in.GitHubAPIURL), "/")
	if apiURL == "" {
		apiURL = defaultGitHubAPIURL
	}
	defaultBranch := strings.TrimSpace(in.DefaultBranch)
	if defaultBranch == "" {
		defaultBranch = "main"
	}
	client := in.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}

	owner, repo, err := splitRepo(in.Repo)
	if err != nil {
		return finalizeReport([]DoctorCheck{{
			Name:   "github_bot_permissions",
			Passed: false,
			Detail: err.Error(),
		}})
	}
	fullRepo := owner + "/" + repo

	var checks []DoctorCheck
	checks = append(checks, checkBotPermissions(ctx, client, apiURL, owner, repo, fullRepo, strings.TrimSpace(in.BotToken)))
	checks = append(checks, checkBranchProtection(ctx, client, apiURL, owner, repo, fullRepo, defaultBranch, strings.TrimSpace(in.BotToken)))

	if hermesTok := strings.TrimSpace(in.HermesToken); hermesTok != "" {
		checks = append(checks, checkHermesTokenReadOnly(ctx, client, apiURL, owner, repo, fullRepo, hermesTok))
	}

	if checkoutPath := strings.TrimSpace(in.LocalCheckoutPath); checkoutPath != "" {
		checks = append(checks, checkLocalCheckoutReadOnly(checkoutPath))
	}

	return finalizeReport(checks)
}

func finalizeReport(checks []DoctorCheck) DoctorReport {
	ok := len(checks) > 0
	for _, chk := range checks {
		if !chk.Passed {
			ok = false
			break
		}
	}
	return DoctorReport{
		OK:     ok,
		Checks: checks,
	}
}

func splitRepo(raw string) (string, string, error) {
	trimmed := strings.TrimSpace(raw)
	owner, repo, ok := strings.Cut(trimmed, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", "", fmt.Errorf("repo must be in <owner>/<repo> format, got %q", raw)
	}
	return owner, repo, nil
}

type repoResponse struct {
	FullName    string `json:"full_name"`
	Permissions struct {
		Pull     bool `json:"pull"`
		Triage   bool `json:"triage"`
		Push     bool `json:"push"`
		Maintain bool `json:"maintain"`
		Admin    bool `json:"admin"`
	} `json:"permissions"`
}

func checkBotPermissions(ctx context.Context, client *http.Client, apiURL, owner, repo, fullRepo, token string) DoctorCheck {
	const checkName = "github_bot_permissions"
	if token == "" {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: "bot token is required (--bot-token or FACTORY_GITHUB_TOKEN)",
		}
	}

	endpoint := fmt.Sprintf("%s/repos/%s/%s", apiURL, url.PathEscape(owner), url.PathEscape(repo))
	status, body, err := doGitHubGET(ctx, client, endpoint, token)
	if err != nil {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("request %s failed: %v", fullRepo, err),
		}
	}
	if status != http.StatusOK {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("bot token failed repository check on %s (HTTP %d): %s", fullRepo, status, extractGitHubMessage(body)),
		}
	}

	var parsed repoResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("decode repository response for %s: %v", fullRepo, err),
		}
	}
	if !parsed.Permissions.Pull || !parsed.Permissions.Push {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("bot token lacks required pull/push permissions on %s (pull=%v push=%v)", fullRepo, parsed.Permissions.Pull, parsed.Permissions.Push),
		}
	}

	return DoctorCheck{
		Name:   checkName,
		Passed: true,
		Detail: fmt.Sprintf("bot token has pull and push access on %s", fullRepo),
	}
}

func checkBranchProtection(ctx context.Context, client *http.Client, apiURL, owner, repo, fullRepo, branch, botToken string) DoctorCheck {
	const checkName = "branch_protection"
	if botToken == "" {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("cannot verify branch protection on %s:%s without bot token", fullRepo, branch),
		}
	}

	endpoint := fmt.Sprintf("%s/repos/%s/%s/branches/%s/protection",
		apiURL, url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(branch))
	status, body, err := doGitHubGET(ctx, client, endpoint, botToken)
	if err != nil {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("branch protection check on %s:%s failed: %v", fullRepo, branch, err),
		}
	}
	if status == http.StatusNotFound {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("branch protection is NOT enabled on %s:%s", fullRepo, branch),
		}
	}
	if status != http.StatusOK {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("branch protection check on %s:%s failed (HTTP %d): %s", fullRepo, branch, status, extractGitHubMessage(body)),
		}
	}

	return DoctorCheck{
		Name:   checkName,
		Passed: true,
		Detail: fmt.Sprintf("branch protection is enabled on %s:%s", fullRepo, branch),
	}
}

func checkHermesTokenReadOnly(ctx context.Context, client *http.Client, apiURL, owner, repo, fullRepo, token string) DoctorCheck {
	const checkName = "hermes_token_read_only"

	endpoint := fmt.Sprintf("%s/repos/%s/%s", apiURL, url.PathEscape(owner), url.PathEscape(repo))
	status, body, err := doGitHubGET(ctx, client, endpoint, token)
	if err != nil {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("hermes token probe on %s failed: %v", fullRepo, err),
		}
	}
	if status != http.StatusOK {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("hermes token probe on %s failed (HTTP %d): %s", fullRepo, status, extractGitHubMessage(body)),
		}
	}

	var parsed repoResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("decode hermes repository response for %s: %v", fullRepo, err),
		}
	}
	if parsed.Permissions.Push || parsed.Permissions.Admin || parsed.Permissions.Maintain {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("hermes token MUST be read-only on %s, but has write/admin permissions (push=%v maintain=%v admin=%v)", fullRepo, parsed.Permissions.Push, parsed.Permissions.Maintain, parsed.Permissions.Admin),
		}
	}

	return DoctorCheck{
		Name:   checkName,
		Passed: true,
		Detail: fmt.Sprintf("hermes token is strictly read-only on %s", fullRepo),
	}
}

func checkLocalCheckoutReadOnly(checkoutPath string) DoctorCheck {
	const checkName = "local_checkout_read_only"

	info, err := os.Stat(checkoutPath)
	if err != nil {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("local checkout path %q is not accessible: %v", checkoutPath, err),
		}
	}
	if !info.IsDir() {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("local checkout path %q is not a directory", checkoutPath),
		}
	}

	f, err := os.CreateTemp(checkoutPath, ".factory-doctor-probe-*")
	if err == nil {
		probePath := f.Name()
		_ = f.Close()
		_ = os.Remove(probePath)
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("local checkout path %q is writable; Hermes checkout must be read-only", checkoutPath),
		}
	}

	if errors.Is(err, os.ErrPermission) ||
		errors.Is(err, syscall.EROFS) ||
		errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.EPERM) {
		return DoctorCheck{
			Name:   checkName,
			Passed: true,
			Detail: fmt.Sprintf("local checkout path %q is read-only (%v)", checkoutPath, err),
		}
	}

	return DoctorCheck{
		Name:   checkName,
		Passed: false,
		Detail: fmt.Sprintf("local checkout write probe on %q failed unexpectedly: %v", checkoutPath, err),
	}
}

func doGitHubGET(ctx context.Context, client *http.Client, endpoint, token string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
	req.Header.Set("User-Agent", doctorUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIErrorBytes))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

func extractGitHubMessage(body []byte) string {
	var msg struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &msg); err == nil && strings.TrimSpace(msg.Message) != "" {
		return msg.Message
	}
	return strings.TrimSpace(string(body))
}
