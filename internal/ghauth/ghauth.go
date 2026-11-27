package ghauth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const DefaultGitHubAPIURL = "https://api.github.com"

// TokenCheckResult describes the outcome of verifying a GitHub token against a repository.
type TokenCheckResult struct {
	OK      bool   `json:"ok"`
	Status  string `json:"status"` // "ok" | "missing" | "invalid" | "no_access" | "read_only" | "error"
	Message string `json:"message"`
}

// CheckRepoAccess verifies that token is non-empty, valid, and has push access to repo (owner/name).
// If apiBaseURL is empty, DefaultGitHubAPIURL is used.
func CheckRepoAccess(ctx context.Context, token, repo, apiBaseURL string) TokenCheckResult {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return TokenCheckResult{
			OK:      false,
			Status:  "missing",
			Message: "GitHub token is missing (set GH_TOKEN or GITHUB_TOKEN in .env).",
		}
	}
	base := strings.TrimRight(strings.TrimSpace(apiBaseURL), "/")
	if base == "" {
		base = DefaultGitHubAPIURL
	}

	endpoint := base + "/user"
	if strings.TrimSpace(repo) != "" {
		endpoint = base + "/repos/" + strings.TrimSpace(repo)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return TokenCheckResult{
			OK:      false,
			Status:  "error",
			Message: fmt.Sprintf("failed to build GitHub check request: %v", err),
		}
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "software-factory")

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return TokenCheckResult{
			OK:      false,
			Status:  "error",
			Message: fmt.Sprintf("GitHub API check failed: %v", err),
		}
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return TokenCheckResult{
			OK:      false,
			Status:  "invalid",
			Message: "GitHub token is invalid or expired (HTTP 401).",
		}
	case http.StatusForbidden:
		return TokenCheckResult{
			OK:      false,
			Status:  "no_access",
			Message: fmt.Sprintf("GitHub token lacks access to %s (HTTP 403).", repo),
		}
	case http.StatusNotFound:
		return TokenCheckResult{
			OK:      false,
			Status:  "no_access",
			Message: fmt.Sprintf("Repository %s not found or token lacks access (HTTP 404).", repo),
		}
	case http.StatusOK:
		if strings.TrimSpace(repo) == "" {
			return TokenCheckResult{
				OK:      true,
				Status:  "ok",
				Message: "GitHub token is valid.",
			}
		}
		var payload struct {
			Permissions struct {
				Push bool `json:"push"`
			} `json:"permissions"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&payload); err == nil && !payload.Permissions.Push {
			return TokenCheckResult{
				OK:      false,
				Status:  "read_only",
				Message: fmt.Sprintf("GitHub token has read-only access to %s (push permission required).", repo),
			}
		}
		return TokenCheckResult{
			OK:      true,
			Status:  "ok",
			Message: fmt.Sprintf("GitHub token is valid and has write access to %s.", repo),
		}
	default:
		return TokenCheckResult{
			OK:      false,
			Status:  "error",
			Message: fmt.Sprintf("GitHub API returned unexpected HTTP %d.", resp.StatusCode),
		}
	}
}

// LabelSpec describes a GitHub repository label to create.
type LabelSpec struct {
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description,omitempty"`
}

// LabelsCheckResult describes which required labels are missing from a repository.
type LabelsCheckResult struct {
	OK      bool     `json:"ok"`
	Missing []string `json:"missing"`
	Error   string   `json:"error,omitempty"`
}

// CheckRepoLabels checks whether all required labels exist on repo.
func CheckRepoLabels(ctx context.Context, token, repo, apiBaseURL string, required []string) LabelsCheckResult {
	tok := strings.TrimSpace(token)
	if tok == "" || strings.TrimSpace(repo) == "" {
		return LabelsCheckResult{OK: true}
	}
	base := strings.TrimRight(strings.TrimSpace(apiBaseURL), "/")
	if base == "" {
		base = DefaultGitHubAPIURL
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/repos/"+strings.TrimSpace(repo)+"/labels?per_page=100", nil)
	if err != nil {
		return LabelsCheckResult{OK: false, Error: err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "software-factory")

	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return LabelsCheckResult{OK: false, Error: err.Error()}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return LabelsCheckResult{OK: false, Error: fmt.Sprintf("HTTP %d", resp.StatusCode)}
	}

	var existing []struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&existing); err != nil {
		return LabelsCheckResult{OK: false, Error: err.Error()}
	}

	have := make(map[string]bool, len(existing))
	for _, l := range existing {
		have[strings.ToLower(strings.TrimSpace(l.Name))] = true
	}

	var missing []string
	for _, r := range required {
		trimmed := strings.TrimSpace(r)
		if trimmed != "" && !have[strings.ToLower(trimmed)] {
			missing = append(missing, trimmed)
		}
	}
	return LabelsCheckResult{
		OK:      len(missing) == 0,
		Missing: missing,
	}
}

// CreateRepoLabels creates the given labels on repo (ignoring 422 already-exists).
func CreateRepoLabels(ctx context.Context, token, repo, apiBaseURL string, labels []LabelSpec) error {
	tok := strings.TrimSpace(token)
	if tok == "" || strings.TrimSpace(repo) == "" {
		return fmt.Errorf("github token and repo are required")
	}
	base := strings.TrimRight(strings.TrimSpace(apiBaseURL), "/")
	if base == "" {
		base = DefaultGitHubAPIURL
	}
	client := &http.Client{Timeout: 5 * time.Second}
	endpoint := base + "/repos/" + strings.TrimSpace(repo) + "/labels"

	for _, l := range labels {
		body, _ := json.Marshal(l)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "software-factory")

		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusUnprocessableEntity {
			return fmt.Errorf("create label %q: HTTP %d", l.Name, resp.StatusCode)
		}
	}
	return nil
}

type ghHostEntry struct {
	OAuthToken string `yaml:"oauth_token"`
}

// ResolveToken resolves a GitHub token from standard gh CLI sources:
// 1. GH_TOKEN / GITHUB_TOKEN environment variables
// 2. gh CLI hosts.yml under GH_CONFIG_DIR, XDG_CONFIG_HOME/gh, or ~/.config/gh
// 3. `gh auth token` CLI fallback
func ResolveToken() string {
	for _, envKey := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if tok := strings.TrimSpace(os.Getenv(envKey)); tok != "" {
			return tok
		}
	}

	for _, dir := range candidateConfigDirs() {
		if tok := readHostsToken(filepath.Join(dir, "hosts.yml"), "github.com"); tok != "" {
			return tok
		}
	}

	if _, err := exec.LookPath("gh"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "gh", "auth", "token").Output()
		if err == nil {
			if tok := strings.TrimSpace(string(bytes.TrimSpace(out))); tok != "" {
				return tok
			}
		}
	}

	return ""
}

func candidateConfigDirs() []string {
	var dirs []string
	if dir := strings.TrimSpace(os.Getenv("GH_CONFIG_DIR")); dir != "" {
		dirs = append(dirs, dir)
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		dirs = append(dirs, filepath.Join(xdg, "gh"))
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		dirs = append(dirs, filepath.Join(home, ".config", "gh"))
	}
	return dirs
}

func readHostsToken(path, host string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var hosts map[string]ghHostEntry
	if err := yaml.Unmarshal(raw, &hosts); err != nil {
		return ""
	}
	return strings.TrimSpace(hosts[host].OAuthToken)
}
