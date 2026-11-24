package onboard

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultOAuthMountPath resolves the default shared agent logins directory.
func DefaultOAuthMountPath(lookupEnv func(string) (string, bool)) string {
	if lookupEnv != nil {
		if val, ok := lookupEnv("FACTORY_OAUTH_MOUNT"); ok && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
	}
	if info, err := os.Stat("/srv/factory-auth"); err == nil && info.IsDir() {
		return "/srv/factory-auth"
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".factory", "agent-logins")
	}
	return "/srv/factory-auth"
}

// CheckSharedLogins inspects the shared agent logins folder and returns named checklist
// items for Codex (.codex/auth.json), Claude (.claude / .claude.json / .claude/.credentials.json),
// and Gemini/Antigravity (.gemini). Missing logins emit WARN (never FAIL or silent skip).
func CheckSharedLogins(oauthMountPath string) []CheckItem {
	mountPath := strings.TrimSpace(oauthMountPath)
	if mountPath == "" {
		return []CheckItem{
			{
				Name:   "login_codex",
				Status: StatusWarn,
				Detail: "shared logins path (--oauth-mount) is not set; .codex/auth.json was not verified",
			},
			{
				Name:   "login_claude",
				Status: StatusWarn,
				Detail: "shared logins path (--oauth-mount) is not set; .claude login was not verified",
			},
			{
				Name:   "login_gemini",
				Status: StatusWarn,
				Detail: "shared logins path (--oauth-mount) is not set; .gemini login was not verified (optional until Antigravity adapter lands)",
			},
		}
	}

	info, err := os.Stat(mountPath)
	if err != nil || !info.IsDir() {
		reason := fmt.Sprintf("directory %q does not exist", mountPath)
		if err != nil && !os.IsNotExist(err) {
			reason = fmt.Sprintf("path %q is not accessible (%v)", mountPath, err)
		} else if err == nil && !info.IsDir() {
			reason = fmt.Sprintf("path %q is not a directory", mountPath)
		}
		return []CheckItem{
			{
				Name:   "login_codex",
				Status: StatusWarn,
				Detail: fmt.Sprintf("shared logins %s; missing .codex/auth.json", reason),
			},
			{
				Name:   "login_claude",
				Status: StatusWarn,
				Detail: fmt.Sprintf("shared logins %s; missing .claude", reason),
			},
			{
				Name:   "login_gemini",
				Status: StatusWarn,
				Detail: fmt.Sprintf("shared logins %s; missing .gemini (optional until Antigravity adapter lands)", reason),
			},
		}
	}

	return []CheckItem{
		checkCodexLogin(mountPath),
		checkClaudeLogin(mountPath),
		checkGeminiLogin(mountPath),
	}
}

func checkCodexLogin(mountPath string) CheckItem {
	candidates := []string{
		filepath.Join(mountPath, ".codex", "auth.json"),
		filepath.Join(mountPath, "codex", "auth.json"),
	}
	for _, path := range candidates {
		if st, err := os.Stat(path); err == nil && !st.IsDir() && st.Size() > 0 {
			return CheckItem{
				Name:   "login_codex",
				Status: StatusPass,
				Detail: fmt.Sprintf("found Codex login at %s", path),
			}
		}
	}
	return CheckItem{
		Name:   "login_codex",
		Status: StatusWarn,
		Detail: fmt.Sprintf("missing .codex/auth.json in %s (sign in with Codex CLI on the host and copy ~/.codex/auth.json)", mountPath),
	}
}

func checkClaudeLogin(mountPath string) CheckItem {
	fileCandidates := []string{
		filepath.Join(mountPath, ".claude", ".credentials.json"),
		filepath.Join(mountPath, ".claude.json"),
		filepath.Join(mountPath, "claude", ".credentials.json"),
	}
	for _, path := range fileCandidates {
		if st, err := os.Stat(path); err == nil && !st.IsDir() && st.Size() > 0 {
			return CheckItem{
				Name:   "login_claude",
				Status: StatusPass,
				Detail: fmt.Sprintf("found Claude login at %s", path),
			}
		}
	}

	dirCandidates := []string{
		filepath.Join(mountPath, ".claude"),
		filepath.Join(mountPath, "claude"),
	}
	for _, dir := range dirCandidates {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			return CheckItem{
				Name:   "login_claude",
				Status: StatusPass,
				Detail: fmt.Sprintf("found Claude login directory at %s", dir),
			}
		}
	}

	return CheckItem{
		Name:   "login_claude",
		Status: StatusWarn,
		Detail: fmt.Sprintf("missing .claude (or .claude.json / .claude/.credentials.json) in %s (sign in with Claude Code on the host and copy ~/.claude)", mountPath),
	}
}

func checkGeminiLogin(mountPath string) CheckItem {
	fileCandidates := []string{
		filepath.Join(mountPath, ".gemini", "antigravity-cli", "antigravity-oauth-token"),
		filepath.Join(mountPath, "antigravity", "antigravity-oauth-token"),
	}
	for _, path := range fileCandidates {
		if st, err := os.Stat(path); err == nil && !st.IsDir() && st.Size() > 0 {
			return CheckItem{
				Name:   "login_gemini",
				Status: StatusPass,
				Detail: fmt.Sprintf("found Gemini/Antigravity login at %s", path),
			}
		}
	}

	dirCandidates := []string{
		filepath.Join(mountPath, ".gemini"),
		filepath.Join(mountPath, "gemini"),
	}
	for _, dir := range dirCandidates {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			return CheckItem{
				Name:   "login_gemini",
				Status: StatusPass,
				Detail: fmt.Sprintf("found Gemini login directory at %s", dir),
			}
		}
	}

	return CheckItem{
		Name:   "login_gemini",
		Status: StatusWarn,
		Detail: fmt.Sprintf("missing .gemini in %s (optional warning until Antigravity adapter lands)", mountPath),
	}
}
