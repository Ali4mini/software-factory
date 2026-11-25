package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/Ali4mini/software-factory/internal/sandbox"
)

// HarnessCapability describes whether a harness is configured and which models
// can be used with it on this factory instance.
type HarnessCapability struct {
	ID                      string   `json:"id"`
	Label                   string   `json:"label"`
	Available               bool     `json:"available"`
	Reason                  string   `json:"reason,omitempty"`
	Models                  []string `json:"models"`
	SupportsReasoningEffort bool     `json:"supports_reasoning_effort"`
	ReasoningEfforts        []string `json:"reasoning_efforts,omitempty"`
}

// CapabilitiesResponse is returned by GET /api/v1/capabilities.
type CapabilitiesResponse struct {
	Harnesses []HarnessCapability `json:"harnesses"`
}

var defaultCodexOAuthModels = []string{
	"gpt-6.2-sol",
	"gpt-6.2-astra",
	"gpt-6.1-terra",
	"gpt-6.1-sol",
	"gpt-6-sol",
	"gpt-6-astra",
	"gpt-5.6-sol",
	"codex-auto-review",
}

var defaultCodexAPIModels = []string{
	"gpt-5.4",
	"gpt-5.3-codex",
	"o3",
}

func (s *Server) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	if _, ok := ActorFromContext(r.Context()); !ok {
		writeUnauthorized(w)
		return
	}
	writeJSON(w, http.StatusOK, s.detectCapabilities())
}

func (s *Server) detectCapabilities() CapabilitiesResponse {
	cfg := s.currentConfig()
	oauthDirs := candidateOAuthDirs(cfg.Sandbox.OAuthMountPath)

	hasOpenAIKey := envNonEmpty("OPENAI_API_KEY")
	hasAnthropicKey := envNonEmpty("ANTHROPIC_API_KEY")
	hasDeepSeekKey := envNonEmpty("DEEPSEEK_API_KEY")
	hasOpenRouterKey := envNonEmpty("OPENROUTER_API_KEY")
	hasCursorKey := envNonEmpty("CURSOR_API_KEY")

	hasCodexOAuth := anyOAuthFileExists(oauthDirs, "auth.json", filepath.Join(".codex", "auth.json"))
	hasClaudeOAuth := anyOAuthFileExists(oauthDirs, ".credentials.json", filepath.Join(".claude", ".credentials.json"))
	hasAntigravityOAuth := anyOAuthFileExists(oauthDirs, "antigravity-oauth-token", filepath.Join(".gemini", "antigravity-cli", "antigravity-oauth-token"))
	hasCursorOAuth := anyOAuthFileExists(oauthDirs, filepath.Join(".cursor", "auth.json"), "cursor-auth.json")

	codexModels := loadCodexModelsFromCache(oauthDirs)
	if len(codexModels) == 0 {
		if hasCodexOAuth {
			codexModels = append([]string(nil), defaultCodexOAuthModels...)
		} else {
			codexModels = append([]string(nil), defaultCodexAPIModels...)
		}
	}
	if hasOpenAIKey {
		codexModels = appendUniqueStrings(codexModels, defaultCodexAPIModels...)
	}

	anyAPIKey := hasOpenAIKey || hasAnthropicKey || hasDeepSeekKey || hasOpenRouterKey

	harnesses := []HarnessCapability{
		{
			ID:                      "codex",
			Label:                   "Codex (codex)",
			Available:               hasCodexOAuth || hasOpenAIKey,
			Reason:                  availabilityReason(hasCodexOAuth || hasOpenAIKey, "Codex OAuth or OPENAI_API_KEY configured", "No Codex OAuth (auth.json) or OPENAI_API_KEY"),
			Models:                  codexModels,
			SupportsReasoningEffort: true,
			ReasoningEfforts:        []string{"low", "medium", "high"},
		},
		{
			ID:                      "claude-code",
			Label:                   "Claude Code (claude-code)",
			Available:               hasClaudeOAuth || hasAnthropicKey,
			Reason:                  availabilityReason(hasClaudeOAuth || hasAnthropicKey, "Claude OAuth or ANTHROPIC_API_KEY configured", "No Claude OAuth (.credentials.json) or ANTHROPIC_API_KEY"),
			Models:                  []string{"claude-sonnet-4-6", "claude-opus-4-6", "claude-haiku-4-5"},
			SupportsReasoningEffort: true,
			ReasoningEfforts:        []string{"low", "medium", "high"},
		},
		{
			ID:                      "antigravity",
			Label:                   "Antigravity (antigravity)",
			Available:               hasAntigravityOAuth,
			Reason:                  availabilityReason(hasAntigravityOAuth, "Antigravity OAuth configured", "No Antigravity OAuth token mounted"),
			Models:                  []string{"gemini-2.5-pro", "gemini-2.5-flash"},
			SupportsReasoningEffort: false,
		},
		{
			ID:                      "cursor",
			Label:                   "Cursor (cursor)",
			Available:               hasCursorKey || hasCursorOAuth,
			Reason:                  availabilityReason(hasCursorKey || hasCursorOAuth, "Cursor API key or OAuth configured", "No CURSOR_API_KEY or Cursor OAuth"),
			Models:                  []string{"cursor-fast", "claude-sonnet-4-6", "gpt-5.4"},
			SupportsReasoningEffort: false,
		},
		{
			ID:                      "opencode",
			Label:                   "OpenCode (opencode)",
			Available:               anyAPIKey,
			Reason:                  availabilityReason(anyAPIKey, "Provider API key configured", "No provider API key configured"),
			Models:                  []string{"deepseek-reasoner", "claude-sonnet-4-6", "gpt-5.4"},
			SupportsReasoningEffort: false,
		},
		{
			ID:                      "pi",
			Label:                   "Pi (pi)",
			Available:               anyAPIKey,
			Reason:                  availabilityReason(anyAPIKey, "Provider API key configured", "No provider API key configured"),
			Models:                  []string{"deepseek-reasoner", "claude-sonnet-4-6", "gpt-5.4"},
			SupportsReasoningEffort: false,
		},
	}

	return CapabilitiesResponse{Harnesses: harnesses}
}

func candidateOAuthDirs(configuredPath string) []string {
	seen := make(map[string]struct{})
	var dirs []string
	for _, candidate := range []string{sandbox.OAuthReadOnlyMount, strings.TrimSpace(configuredPath)} {
		if candidate == "" {
			continue
		}
		if _, ok := seen[candidate]; ok {
			continue
		}
		seen[candidate] = struct{}{}
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			dirs = append(dirs, candidate)
		}
	}
	return dirs
}

func anyOAuthFileExists(dirs []string, relPaths ...string) bool {
	for _, dir := range dirs {
		for _, rel := range relPaths {
			full := filepath.Join(dir, rel)
			if info, err := os.Stat(full); err == nil && !info.IsDir() {
				return true
			}
		}
	}
	return false
}

func loadCodexModelsFromCache(dirs []string) []string {
	type cacheFile struct {
		Models []struct {
			Slug       string `json:"slug"`
			Visibility string `json:"visibility"`
		} `json:"models"`
	}
	for _, dir := range dirs {
		for _, rel := range []string{"models_cache.json", filepath.Join(".codex", "models_cache.json")} {
			data, err := os.ReadFile(filepath.Join(dir, rel))
			if err != nil {
				continue
			}
			var parsed cacheFile
			if err := json.Unmarshal(data, &parsed); err != nil {
				continue
			}
			var slugs []string
			for _, m := range parsed.Models {
				if strings.EqualFold(strings.TrimSpace(m.Visibility), "hide") {
					continue
				}
				if slug := strings.TrimSpace(m.Slug); slug != "" {
					slugs = append(slugs, slug)
				}
			}
			if len(slugs) > 0 {
				return appendUniqueStrings(nil, slugs...)
			}
		}
	}
	return nil
}

func appendUniqueStrings(base []string, extra ...string) []string {
	seen := make(map[string]struct{}, len(base))
	out := make([]string, 0, len(base)+len(extra))
	for _, s := range base {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	for _, s := range extra {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

func envNonEmpty(key string) bool {
	return strings.TrimSpace(os.Getenv(key)) != ""
}

func availabilityReason(ok bool, okMsg, failMsg string) string {
	if ok {
		return okMsg
	}
	return failMsg
}
