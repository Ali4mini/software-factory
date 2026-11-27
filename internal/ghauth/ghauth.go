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
