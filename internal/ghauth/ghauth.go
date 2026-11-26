package ghauth

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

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
