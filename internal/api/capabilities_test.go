package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
)

func TestHandleCapabilities_DetectsCodexOAuthAndModels(t *testing.T) {
	for _, key := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "DEEPSEEK_API_KEY", "OPENROUTER_API_KEY", "CURSOR_API_KEY"} {
		t.Setenv(key, "")
	}

	oauthDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(oauthDir, "auth.json"), []byte(`{"tokens":{}}`), 0o600); err != nil {
		t.Fatalf("write auth.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(oauthDir, "models_cache.json"), []byte(`{"models":[{"slug":"gpt-6.2-sol","visibility":"list","supported_in_api":true},{"slug":"gpt-6.1-sol","visibility":"list","supported_in_api":true},{"slug":"hidden-model","visibility":"hide","supported_in_api":true}]}`), 0o600); err != nil {
		t.Fatalf("write models_cache.json: %v", err)
	}

	srv, _, _ := setupEditableConfigServer(t, func(c *config.Config) {
		c.Sandbox.OAuthMountPath = oauthDir
	})
	srv.cfg.Sandbox.OAuthMountPath = oauthDir

	// Unauthenticated request should fail.
	unauthReq := httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil)
	unauthRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d", unauthRec.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil)
	req.Header.Set("Authorization", "Bearer tok-op")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp CapabilitiesResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	byID := make(map[string]HarnessCapability, len(resp.Harnesses))
	for _, h := range resp.Harnesses {
		byID[h.ID] = h
	}

	codex, ok := byID["codex"]
	if !ok {
		t.Fatalf("expected codex capability in response")
	}
	if !codex.Available {
		t.Fatalf("expected codex to be available when auth.json exists, reason=%q", codex.Reason)
	}
	if !codex.SupportsReasoningEffort {
		t.Fatalf("expected codex to support reasoning effort")
	}
	if len(codex.Models) != 2 || codex.Models[0] != "gpt-6.2-sol" || codex.Models[1] != "gpt-6.1-sol" {
		t.Fatalf("unexpected codex models from cache: %#v", codex.Models)
	}

	claude, ok := byID["claude-code"]
	if !ok {
		t.Fatalf("expected claude-code capability in response")
	}
	if claude.Available {
		t.Fatalf("expected claude-code to be unavailable when no credentials exist")
	}
}
