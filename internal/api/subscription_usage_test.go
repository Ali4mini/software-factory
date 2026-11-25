package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFetchCodexSubscriptionUsage(t *testing.T) {
	oauthDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(oauthDir, "auth.json"), []byte(`{"tokens":{"access_token":"tok-abc","account_id":"acct-123"}}`), 0o600); err != nil {
		t.Fatalf("write auth.json: %v", err)
	}

	tok, acct, ok := loadCodexOAuthCredentials([]string{oauthDir})
	if !ok || tok != "tok-abc" || acct != "acct-123" {
		t.Fatalf("unexpected creds: ok=%v tok=%q acct=%q", ok, tok, acct)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok-abc" {
			t.Fatalf("Authorization = %q, want Bearer tok-abc", got)
		}
		if got := r.Header.Get("ChatGPT-Account-Id"); got != "acct-123" {
			t.Fatalf("ChatGPT-Account-Id = %q, want acct-123", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"plan_type": "plus",
			"rate_limit": {
				"allowed": true,
				"limit_reached": false,
				"primary_window": {"used_percent": 19, "limit_window_seconds": 18000, "reset_after_seconds": 14982, "reset_at": 1795576682},
				"secondary_window": {"used_percent": 33, "limit_window_seconds": 604800, "reset_after_seconds": 492343, "reset_at": 1796054043}
			}
		}`))
	}))
	defer srv.Close()

	now := time.Date(2026, 11, 24, 23, 0, 0, 0, time.UTC)
	sub := fetchCodexSubscriptionUsage(context.Background(), srv.URL, tok, acct, now)
	if sub.Error != "" {
		t.Fatalf("unexpected error: %s", sub.Error)
	}
	if sub.Label != "Codex (Plus)" || sub.PlanType != "plus" {
		t.Fatalf("unexpected label/plan: %+v", sub)
	}
	if len(sub.Windows) != 2 {
		t.Fatalf("expected 2 windows, got %d", len(sub.Windows))
	}
	if sub.Windows[0].Label != "5h window" || sub.Windows[0].UsedPercent != 19 {
		t.Fatalf("unexpected primary window: %+v", sub.Windows[0])
	}
	if sub.Windows[1].Label != "Weekly window" || sub.Windows[1].UsedPercent != 33 {
		t.Fatalf("unexpected secondary window: %+v", sub.Windows[1])
	}
}

func TestLoadFreshWhamUsageFile(t *testing.T) {
	oauthDir := t.TempDir()
	path := filepath.Join(oauthDir, "wham-usage.json")
	payload := `{
		"plan_type": "plus",
		"rate_limit": {
			"allowed": true,
			"limit_reached": false,
			"primary_window": {"used_percent": 25, "limit_window_seconds": 18000, "reset_after_seconds": 12000, "reset_at": 1795576682},
			"secondary_window": {"used_percent": 40, "limit_window_seconds": 604800, "reset_after_seconds": 400000, "reset_at": 1796054043}
		}
	}`
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatalf("write wham-usage.json: %v", err)
	}
	now := time.Now().UTC()
	sub, ok := loadFreshWhamUsageFile([]string{oauthDir}, now)
	if !ok {
		t.Fatalf("expected fresh wham-usage.json to load")
	}
	if sub.Error != "" || len(sub.Windows) != 2 || sub.Windows[0].UsedPercent != 25 {
		t.Fatalf("unexpected sub: %+v", sub)
	}

	// Stale file (>5m old) should be ignored.
	staleTime := now.Add(-10 * time.Minute)
	if err := os.Chtimes(path, staleTime, staleTime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	if _, ok := loadFreshWhamUsageFile([]string{oauthDir}, now); ok {
		t.Fatalf("expected stale wham-usage.json to be ignored")
	}
}
