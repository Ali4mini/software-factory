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
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/gitsign"
	"github.com/Ali4mini/software-factory/internal/ports"
	"github.com/Ali4mini/software-factory/internal/toolchain"
)

const (
	defaultGitHubAPIURL = "https://api.github.com"
	githubAPIVersion    = "2022-11-28"
	doctorUserAgent     = "software-factory-doctor/0.1.0"
	maxAPIErrorBytes    = 64 * 1024
)

// DoctorInput configures the mechanical Hermes / GitHub / checkout / harness / port / sandbox safety checks.
type DoctorInput struct {
	Repo                    string
	DefaultBranch           string
	BotToken                string
	HermesToken             string
	LocalCheckoutPath       string
	GitHubAPIURL            string
	HTTPClient              *http.Client
	AntigravityRequired     bool
	CursorRequired          bool
	CursorAPIKey            string
	OAuthMountPath          string
	SandboxImage            string
	AntigravitySandboxProbe func(ctx context.Context, image string) (exitCode int, stdout, stderr string, err error)
	CursorSandboxProbe      func(ctx context.Context, image string) (exitCode int, stdout, stderr string, err error)

	// Host port preflight checks (enabled when CheckPorts or PortsOnly is true,
	// or when CoreBindAddr / DashboardAddr is explicitly set).
	CheckPorts    bool
	PortsOnly     bool
	ProjectName   string
	CoreBindAddr  string
	DashboardAddr string
	PortProber    *ports.Prober
	// InsideContainer forces the Docker-only port check used when doctor runs
	// in the core container. Nil detects /.dockerenv or FACTORY_HOST_BIND_ADDR.
	InsideContainer  *bool
	GitSigning       config.GitSigningConfig
	LookupEnv        func(string) (string, bool)
	CheckSandbox     bool
	VerifyBinaries   []string
	SandboxInspector toolchain.ImageInspector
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
//  1. The factory GitHub bot token has pull and push permissions on Repo (unless PortsOnly is true).
//  2. Branch protection is enabled on DefaultBranch (unless PortsOnly is true).
//  3. When HermesToken is provided, it is strictly read-only (fails loudly if push/admin/maintain is true).
//  4. When LocalCheckoutPath is provided, creating a probe file fails with permission/read-only error.
//  5. When CheckPorts/PortsOnly or port addresses are provided, host core API and dashboard ports are free
//     or owned by this factory's own running Compose stack.
func RunDoctor(ctx context.Context, in DoctorInput) DoctorReport {
	if ctx == nil {
		ctx = context.Background()
	}

	runSandbox := in.CheckSandbox || strings.TrimSpace(in.SandboxImage) != "" || len(in.VerifyBinaries) > 0
	var checks []DoctorCheck

	if !in.PortsOnly && (strings.TrimSpace(in.Repo) != "" || !runSandbox) {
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
			checks = append(checks, DoctorCheck{
				Name:   "github_bot_permissions",
				Passed: false,
				Detail: err.Error(),
			})
			if !runSandbox {
				return finalizeReport(checks)
			}
		} else {
			fullRepo := owner + "/" + repo

			checks = append(checks, checkBotPermissions(ctx, client, apiURL, owner, repo, fullRepo, strings.TrimSpace(in.BotToken)))
			checks = append(checks, checkBranchProtection(ctx, client, apiURL, owner, repo, fullRepo, defaultBranch, strings.TrimSpace(in.BotToken)))

			if hermesTok := strings.TrimSpace(in.HermesToken); hermesTok != "" {
				checks = append(checks, checkHermesTokenReadOnly(ctx, client, apiURL, owner, repo, fullRepo, hermesTok))
			}

			if checkoutPath := strings.TrimSpace(in.LocalCheckoutPath); checkoutPath != "" {
				checks = append(checks, checkLocalCheckoutReadOnly(checkoutPath))
			}
		}
	}

	if in.PortsOnly || in.CheckPorts || strings.TrimSpace(in.CoreBindAddr) != "" || strings.TrimSpace(in.DashboardAddr) != "" {
		checks = append(checks, checkHostPorts(ctx, in)...)
	}

	if in.AntigravityRequired {
		checks = append(checks, CheckAntigravityAuth(in.OAuthMountPath))
		if img := strings.TrimSpace(in.SandboxImage); img != "" || in.AntigravitySandboxProbe != nil {
			checks = append(checks, CheckAntigravitySandboxCLI(ctx, img, in.AntigravitySandboxProbe))
		}
	}

	if in.CursorRequired {
		checks = append(checks, CheckCursorAuth(in.OAuthMountPath, in.CursorAPIKey))
		checks = append(checks, CheckCursorSandboxCLI(ctx, in.SandboxImage, in.CursorSandboxProbe))
	}

	if in.GitSigning.Enabled {
		checks = append(checks, checkGitSigning(in.GitSigning, in.LookupEnv))
	}

	if runSandbox {
		checks = append(checks, checkSandboxPreflight(ctx, in.SandboxInspector, in.SandboxImage, in.VerifyBinaries)...)
	}

	return finalizeReport(checks)
}

func checkHostPorts(ctx context.Context, in DoctorInput) []DoctorCheck {
	prober := in.PortProber
	if prober == nil {
		prober = ports.DefaultProber()
	}

	var checks []DoctorCheck

	coreHost, corePort, coreErr := ports.ParseHostPort(in.CoreBindAddr, ports.DefaultHost, ports.DefaultCorePort)
	if coreErr != nil {
		checks = append(checks, DoctorCheck{
			Name:   "host_port_core",
			Passed: false,
			Detail: fmt.Sprintf("invalid core bind address %q: %v", in.CoreBindAddr, coreErr),
		})
	} else {
		res := doctorPortCheck(ctx, prober, in, coreHost, corePort)
		checks = append(checks, DoctorCheck{
			Name:   "host_port_core",
			Passed: res.Available,
			Detail: res.Detail,
		})
	}

	dashHost, dashPort, dashErr := ports.ParseHostPort(in.DashboardAddr, ports.DefaultHost, ports.DefaultDashboardPort)
	if dashErr != nil {
		checks = append(checks, DoctorCheck{
			Name:   "host_port_dashboard",
			Passed: false,
			Detail: fmt.Sprintf("invalid dashboard address %q: %v", in.DashboardAddr, dashErr),
		})
	} else if coreErr == nil && corePort == dashPort {
		checks = append(checks, DoctorCheck{
			Name:   "host_port_dashboard",
			Passed: false,
			Detail: fmt.Sprintf("dashboard port %d conflicts with core API port %d", dashPort, corePort),
		})
	} else {
		res := doctorPortCheck(ctx, prober, in, dashHost, dashPort)
		checks = append(checks, DoctorCheck{
			Name:   "host_port_dashboard",
			Passed: res.Available,
			Detail: res.Detail,
		})
	}

	return checks
}

func checkSandboxPreflight(ctx context.Context, inspector toolchain.ImageInspector, image string, verifyBinaries []string) []DoctorCheck {
	res := toolchain.CheckSandboxImage(ctx, inspector, image, verifyBinaries)
	if !res.Configured || !res.ImagePresent {
		return []DoctorCheck{{
			Name:   "sandbox_image",
			Passed: false,
			Detail: res.Reason,
		}}
	}

	checks := []DoctorCheck{{
		Name:   "sandbox_image",
		Passed: true,
		Detail: fmt.Sprintf("sandbox image %q is present locally", res.Image),
	}}

	if len(verifyBinaries) > 0 {
		if len(res.MissingBinaries) > 0 {
			checks = append(checks, DoctorCheck{
				Name:   "sandbox_verify_tools",
				Passed: false,
				Detail: res.Reason,
			})
		} else {
			parts := make([]string, 0, len(res.BinaryChecks))
			for _, bc := range res.BinaryChecks {
				if bc.Version != "" {
					parts = append(parts, fmt.Sprintf("%s (%s)", bc.Binary, bc.Version))
				} else {
					parts = append(parts, bc.Binary)
				}
			}
			checks = append(checks, DoctorCheck{
				Name:   "sandbox_verify_tools",
				Passed: true,
				Detail: fmt.Sprintf("verified tools in %q: %s", res.Image, strings.Join(parts, ", ")),
			})
		}
	}

	return checks
}

func doctorPortCheck(ctx context.Context, prober *ports.Prober, in DoctorInput, host string, port int) ports.PortCheckResult {
	if doctorInsideContainer(in) {
		return prober.CheckDockerPortAvailable(ctx, host, port, in.ProjectName)
	}
	return prober.CheckPortAvailable(ctx, host, port, in.ProjectName)
}

func doctorInsideContainer(in DoctorInput) bool {
	if in.InsideContainer != nil {
		return *in.InsideContainer
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	return strings.TrimSpace(os.Getenv("FACTORY_HOST_BIND_ADDR")) != ""
}

func checkGitSigning(cfg config.GitSigningConfig, lookupEnv func(string) (string, bool)) DoctorCheck {
	const checkName = "git_commit_signing"
	if err := gitsign.ValidateStartup(cfg, lookupEnv); err != nil {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: err.Error(),
		}
	}
	return DoctorCheck{
		Name:   checkName,
		Passed: true,
		Detail: fmt.Sprintf("git commit signing configured (method=%s, sign_tags=%v)", strings.ToLower(strings.TrimSpace(cfg.Method)), cfg.SignTags),
	}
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

// CheckAntigravityAuth verifies that sandbox.oauth_mount_path is configured and
// contains a non-empty `antigravity-oauth-token` credential file in one of the
// supported layouts (root, .gemini/antigravity-cli/, or antigravity-cli/).
func CheckAntigravityAuth(oauthMountPath string) DoctorCheck {
	const checkName = "antigravity_auth"
	mountPath := strings.TrimSpace(oauthMountPath)
	if mountPath == "" {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: "sandbox.oauth_mount_path is not set; sign in with `agy` on the host and mount ~/.gemini/antigravity-cli read-only",
		}
	}
	info, err := os.Stat(mountPath)
	if err != nil {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("antigravity oauth_mount_path %q is not accessible: %v", mountPath, err),
		}
	}
	if !info.IsDir() {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("antigravity oauth_mount_path %q is not a directory", mountPath),
		}
	}

	candidates := []string{
		filepath.Join(mountPath, "antigravity-oauth-token"),
		filepath.Join(mountPath, ".gemini", "antigravity-cli", "antigravity-oauth-token"),
		filepath.Join(mountPath, "antigravity-cli", "antigravity-oauth-token"),
	}
	for _, path := range candidates {
		st, statErr := os.Stat(path)
		if statErr == nil && !st.IsDir() && st.Size() > 0 {
			return DoctorCheck{
				Name:   checkName,
				Passed: true,
				Detail: fmt.Sprintf("antigravity OAuth token found at %s", path),
			}
		}
	}

	return DoctorCheck{
		Name:   checkName,
		Passed: false,
		Detail: fmt.Sprintf("antigravity OAuth token (antigravity-oauth-token) not found in %q: run `agy` interactively on the host to sign in, then copy ~/.gemini/antigravity-cli/ into %s", mountPath, mountPath),
	}
}

// CheckAntigravitySandboxCLI verifies that the official `agy` binary is installed
// and executable inside the configured sandbox image.
func CheckAntigravitySandboxCLI(ctx context.Context, image string, probe func(ctx context.Context, image string) (int, string, string, error)) DoctorCheck {
	const checkName = "antigravity_sandbox_cli"
	img := strings.TrimSpace(image)
	if img == "" {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: "sandbox.image is empty; cannot verify `agy` CLI installation inside sandbox image",
		}
	}
	if probe == nil {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("Docker sandbox probe unavailable to verify `agy` in image %q", img),
		}
	}

	exitCode, stdout, stderr, err := probe(ctx, img)
	if err != nil {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("failed to probe `agy` in sandbox image %q: %v", img, err),
		}
	}
	if exitCode != 0 {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = strings.TrimSpace(stdout)
		}
		if msg != "" {
			msg = " (" + msg + ")"
		}
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("`agy` CLI not found in sandbox image %q%s: install it with `curl -fsSL https://antigravity.google/cli/install.sh | bash`", img, msg),
		}
	}

	binPath := strings.TrimSpace(stdout)
	if binPath == "" {
		binPath = "agy"
	}
	return DoctorCheck{
		Name:   checkName,
		Passed: true,
		Detail: fmt.Sprintf("`agy` CLI found in sandbox image %q at %s", img, binPath),
	}
}

const cursorInstallHint = "curl https://cursor.com/install -fsS | bash"

// CheckCursorAuth verifies that a Cursor user API key is set or that an
// `agent login` credential file is present on the shared auth mount.
// The API key is preferred for servers; browser login is the fallback.
func CheckCursorAuth(oauthMountPath, apiKey string) DoctorCheck {
	const checkName = "cursor_auth"
	if strings.TrimSpace(apiKey) != "" {
		return DoctorCheck{
			Name:   checkName,
			Passed: true,
			Detail: "CURSOR_API_KEY is set",
		}
	}

	mountPath := strings.TrimSpace(oauthMountPath)
	if mountPath == "" {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: "CURSOR_API_KEY is unset and sandbox.oauth_mount_path is empty; set CURSOR_API_KEY or run `agent login` and mount the Cursor auth directory read-only",
		}
	}
	info, err := os.Stat(mountPath)
	if err != nil {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("CURSOR_API_KEY is unset and cursor oauth_mount_path %q is not accessible: %v", mountPath, err),
		}
	}
	if !info.IsDir() {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("CURSOR_API_KEY is unset and cursor oauth_mount_path %q is not a directory", mountPath),
		}
	}

	candidates := []string{
		filepath.Join(mountPath, "auth.json"),
		filepath.Join(mountPath, ".cursor", "auth.json"),
		filepath.Join(mountPath, ".config", "cursor", "auth.json"),
	}
	for _, path := range candidates {
		st, statErr := os.Stat(path)
		if statErr == nil && !st.IsDir() && st.Size() > 0 {
			return DoctorCheck{
				Name:   checkName,
				Passed: true,
				Detail: fmt.Sprintf("Cursor login found at %s (CURSOR_API_KEY is unset; API key is preferred on servers)", path),
			}
		}
	}

	return DoctorCheck{
		Name:   checkName,
		Passed: false,
		Detail: fmt.Sprintf("CURSOR_API_KEY is unset and no Cursor login (auth.json) was found in %q; set CURSOR_API_KEY or run `agent login` and mount the auth directory", mountPath),
	}
}

// CheckCursorSandboxCLI verifies that the `agent` binary (or its `cursor-agent`
// alias) is installed inside the configured sandbox image.
func CheckCursorSandboxCLI(ctx context.Context, image string, probe func(ctx context.Context, image string) (int, string, string, error)) DoctorCheck {
	const checkName = "cursor_sandbox_cli"
	img := strings.TrimSpace(image)
	if img == "" {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: "sandbox.image is empty; cannot verify the `agent` binary inside the sandbox image. Set sandbox.image and install Cursor CLI with `" + cursorInstallHint + "`",
		}
	}
	if probe == nil {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("Docker sandbox probe unavailable to verify `agent` in image %q", img),
		}
	}

	exitCode, stdout, stderr, err := probe(ctx, img)
	if err != nil {
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("failed to probe `agent` in sandbox image %q: %v. Install with `%s`", img, err, cursorInstallHint),
		}
	}
	if exitCode != 0 {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = strings.TrimSpace(stdout)
		}
		if msg != "" {
			msg = " (" + msg + ")"
		}
		return DoctorCheck{
			Name:   checkName,
			Passed: false,
			Detail: fmt.Sprintf("`agent` (or `cursor-agent`) not found in sandbox image %q%s. Install with `%s`", img, msg, cursorInstallHint),
		}
	}

	binPath := strings.TrimSpace(stdout)
	if binPath == "" {
		binPath = "agent"
	}
	return DoctorCheck{
		Name:   checkName,
		Passed: true,
		Detail: fmt.Sprintf("`agent` found in sandbox image %q at %s", img, binPath),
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
