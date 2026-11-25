package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	codexUsageURL      = "https://chatgpt.com/backend-api/wham/usage"
	usageCacheTTL      = 60 * time.Second
	usageErrorCacheTTL = 15 * time.Second
)

// SubscriptionWindow describes a single rolling rate-limit window (e.g. 5h or 7d).
type SubscriptionWindow struct {
	ID                 string  `json:"id"`
	Label              string  `json:"label"`
	UsedPercent        float64 `json:"used_percent"`
	LimitWindowSeconds int64   `json:"limit_window_seconds,omitempty"`
	ResetAfterSeconds  int64   `json:"reset_after_seconds,omitempty"`
	ResetAt            int64   `json:"reset_at,omitempty"`
}

// SubscriptionUsage summarizes live quota/rate-limit usage for a configured OAuth subscription.
type SubscriptionUsage struct {
	Provider     string               `json:"provider"`
	Label        string               `json:"label"`
	PlanType     string               `json:"plan_type,omitempty"`
	Allowed      bool                 `json:"allowed"`
	LimitReached bool                 `json:"limit_reached"`
	Windows      []SubscriptionWindow `json:"windows"`
	FetchedAt    string               `json:"fetched_at"`
	Error        string               `json:"error,omitempty"`
}

// SubscriptionUsageResponse is returned by GET /api/v1/subscription-usage.
type SubscriptionUsageResponse struct {
	Subscriptions []SubscriptionUsage `json:"subscriptions"`
}

type codexAuthFile struct {
	Tokens struct {
		AccessToken string `json:"access_token"`
		AccountID   string `json:"account_id"`
	} `json:"tokens"`
}

type whamUsageWindow struct {
	UsedPercent        float64 `json:"used_percent"`
	LimitWindowSeconds int64   `json:"limit_window_seconds"`
	ResetAfterSeconds  int64   `json:"reset_after_seconds"`
	ResetAt            int64   `json:"reset_at"`
}

type whamUsagePayload struct {
	PlanType  string `json:"plan_type"`
	RateLimit struct {
		Allowed         bool             `json:"allowed"`
		LimitReached    bool             `json:"limit_reached"`
		PrimaryWindow   *whamUsageWindow `json:"primary_window"`
		SecondaryWindow *whamUsageWindow `json:"secondary_window"`
	} `json:"rate_limit"`
}

func (s *Server) handleSubscriptionUsage(w http.ResponseWriter, r *http.Request) {
	if _, ok := ActorFromContext(r.Context()); !ok {
		writeUnauthorized(w)
		return
	}
	resp := s.getCachedSubscriptionUsage(r.Context())
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) getCachedSubscriptionUsage(ctx context.Context) SubscriptionUsageResponse {
	now := time.Now().UTC()

	s.usageMu.Lock()
	if s.usageCacheValid && now.Before(s.usageCacheUntil) {
		cached := s.usageCache
		s.usageMu.Unlock()
		return cached
	}
	s.usageMu.Unlock()

	resp := s.fetchSubscriptionUsage(ctx, now)
	ttl := usageCacheTTL
	for _, sub := range resp.Subscriptions {
		if sub.Error != "" {
			ttl = usageErrorCacheTTL
			break
		}
	}

	s.usageMu.Lock()
	s.usageCache = resp
	s.usageCacheUntil = now.Add(ttl)
	s.usageCacheValid = true
	s.usageMu.Unlock()

	return resp
}

func (s *Server) fetchSubscriptionUsage(ctx context.Context, now time.Time) SubscriptionUsageResponse {
	cfg := s.currentConfig()
	oauthDirs := candidateOAuthDirs(cfg.Sandbox.OAuthMountPath)

	var subs []SubscriptionUsage
	if sub, ok := loadFreshWhamUsageFile(oauthDirs, now); ok {
		subs = append(subs, sub)
	} else if tok, acct, ok := loadCodexOAuthCredentials(oauthDirs); ok {
		sub := fetchCodexSubscriptionUsage(ctx, codexUsageURL, tok, acct, now)
		subs = append(subs, sub)
	}
	if subs == nil {
		subs = []SubscriptionUsage{}
	}
	return SubscriptionUsageResponse{Subscriptions: subs}
}

func loadFreshWhamUsageFile(dirs []string, now time.Time) (SubscriptionUsage, bool) {
	for _, dir := range dirs {
		p := filepath.Join(dir, "wham-usage.json")
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			continue
		}
		if now.Sub(info.ModTime().UTC()) > 5*time.Minute {
			continue
		}
		body, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		sub, err := parseWhamUsageBody(body, info.ModTime().UTC())
		if err != nil {
			continue
		}
		return sub, true
	}
	return SubscriptionUsage{}, false
}

func loadCodexOAuthCredentials(dirs []string) (accessToken, accountID string, ok bool) {
	for _, dir := range dirs {
		for _, rel := range []string{"auth.json", filepath.Join(".codex", "auth.json")} {
			data, err := os.ReadFile(filepath.Join(dir, rel))
			if err != nil {
				continue
			}
			var parsed codexAuthFile
			if err := json.Unmarshal(data, &parsed); err != nil {
				continue
			}
			tok := strings.TrimSpace(parsed.Tokens.AccessToken)
			if tok != "" {
				return tok, strings.TrimSpace(parsed.Tokens.AccountID), true
			}
		}
	}
	return "", "", false
}

func fetchCodexSubscriptionUsage(ctx context.Context, endpoint, accessToken, accountID string, now time.Time) SubscriptionUsage {
	sub := SubscriptionUsage{
		Provider:  "codex",
		Label:     "Codex",
		Allowed:   true,
		Windows:   []SubscriptionWindow{},
		FetchedAt: now.Format(time.RFC3339),
	}

	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		sub.Error = err.Error()
		return sub
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	if accountID != "" {
		req.Header.Set("ChatGPT-Account-Id", accountID)
	}
	req.Header.Set("User-Agent", "codex-cli")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		sub.Error = fmt.Sprintf("usage lookup failed: %v", err)
		return sub
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		sub.Error = fmt.Sprintf("read usage response: %v", err)
		return sub
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		sub.Error = fmt.Sprintf("usage endpoint returned HTTP %d", resp.StatusCode)
		return sub
	}

	parsedSub, err := parseWhamUsageBody(body, now)
	if err != nil {
		sub.Error = err.Error()
		return sub
	}
	return parsedSub
}

func parseWhamUsageBody(body []byte, fetchedAt time.Time) (SubscriptionUsage, error) {
	sub := SubscriptionUsage{
		Provider:  "codex",
		Label:     "Codex",
		Allowed:   true,
		Windows:   []SubscriptionWindow{},
		FetchedAt: fetchedAt.Format(time.RFC3339),
	}

	var parsed whamUsagePayload
	if err := json.Unmarshal(body, &parsed); err != nil {
		return sub, fmt.Errorf("parse usage response: %w", err)
	}

	plan := strings.TrimSpace(parsed.PlanType)
	sub.PlanType = plan
	if plan != "" {
		sub.Label = fmt.Sprintf("Codex (%s)", strings.ToUpper(plan[:1])+plan[1:])
	}
	sub.Allowed = parsed.RateLimit.Allowed
	sub.LimitReached = parsed.RateLimit.LimitReached

	if pw := parsed.RateLimit.PrimaryWindow; pw != nil {
		sub.Windows = append(sub.Windows, SubscriptionWindow{
			ID:                 "primary",
			Label:              formatWindowLabel(pw.LimitWindowSeconds, "5h window"),
			UsedPercent:        pw.UsedPercent,
			LimitWindowSeconds: pw.LimitWindowSeconds,
			ResetAfterSeconds:  pw.ResetAfterSeconds,
			ResetAt:            pw.ResetAt,
		})
	}
	if sw := parsed.RateLimit.SecondaryWindow; sw != nil {
		sub.Windows = append(sub.Windows, SubscriptionWindow{
			ID:                 "secondary",
			Label:              formatWindowLabel(sw.LimitWindowSeconds, "Weekly window"),
			UsedPercent:        sw.UsedPercent,
			LimitWindowSeconds: sw.LimitWindowSeconds,
			ResetAfterSeconds:  sw.ResetAfterSeconds,
			ResetAt:            sw.ResetAt,
		})
	}
	return sub, nil
}

func formatWindowLabel(seconds int64, fallback string) string {
	if seconds <= 0 {
		return fallback
	}
	if seconds%86400 == 0 {
		days := seconds / 86400
		if days == 7 {
			return "Weekly window"
		}
		return fmt.Sprintf("%dd window", days)
	}
	if seconds%3600 == 0 {
		return fmt.Sprintf("%dh window", seconds/3600)
	}
	return fallback
}
