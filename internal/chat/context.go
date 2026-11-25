package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/store"
)

const (
	maxSnapshotBytes     = 32 * 1024
	maxStepSummaryBytes  = 512
	maxEventPayloadBytes = 256
	maxGitHubBodyBytes   = 256
	maxRecentEvents      = 25
	maxGitHubEvents      = 15
	githubPollTimeout    = 5 * time.Second
)

// PluginCaller invokes RPC methods on registered plugins (satisfied by *pluginhost.Host).
type PluginCaller interface {
	Call(ctx context.Context, pluginName, method string, params, out any) error
}

// SnapshotStep summarizes a step within a run for the factory snapshot.
type SnapshotStep struct {
	ID        string `json:"id"`
	StepName  string `json:"step_name"`
	TierIndex int    `json:"tier_index"`
	Round     int    `json:"round"`
	Status    string `json:"status"`
	Harness   string `json:"harness,omitempty"`
	Model     string `json:"model,omitempty"`
	Summary   string `json:"summary,omitempty"`
}

// SnapshotArtifact summarizes an artifact ID and metadata for a run.
type SnapshotArtifact struct {
	ID          string `json:"id"`
	StepID      string `json:"step_id,omitempty"`
	Kind        string `json:"kind"`
	ContentPath string `json:"content_path,omitempty"`
}

// SnapshotRun summarizes a run along with its steps and artifact IDs.
type SnapshotRun struct {
	ID               string             `json:"id"`
	IssueNumber      int                `json:"issue_number"`
	IssueTitle       string             `json:"issue_title"`
	IssueURL         string             `json:"issue_url,omitempty"`
	Branch           string             `json:"branch,omitempty"`
	PRNumber         int                `json:"pr_number,omitempty"`
	PRURL            string             `json:"pr_url,omitempty"`
	Status           string             `json:"status"`
	CurrentStep      string             `json:"current_step,omitempty"`
	CurrentTier      int                `json:"current_tier"`
	AttemptCount     int                `json:"attempt_count"`
	RiskLevel        string             `json:"risk_level,omitempty"`
	RiskReasons      []string           `json:"risk_reasons,omitempty"`
	TokensIn         int                `json:"tokens_in,omitempty"`
	TokensOut        int                `json:"tokens_out,omitempty"`
	EstimatedCostUSD float64            `json:"estimated_cost_usd,omitempty"`
	CreatedAt        time.Time          `json:"created_at"`
	UpdatedAt        time.Time          `json:"updated_at"`
	FinishedAt       *time.Time         `json:"finished_at,omitempty"`
	Steps            []SnapshotStep     `json:"steps,omitempty"`
	Artifacts        []SnapshotArtifact `json:"artifacts,omitempty"`
}

// SnapshotEvent summarizes a recent audit event.
type SnapshotEvent struct {
	ID        int64     `json:"id"`
	RunID     string    `json:"run_id,omitempty"`
	StepID    string    `json:"step_id,omitempty"`
	EventType string    `json:"event_type"`
	ActorType string    `json:"actor_type,omitempty"`
	ActorID   string    `json:"actor_id,omitempty"`
	Payload   string    `json:"payload,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// SnapshotGitHubItem summarizes a polled GitHub issue or PR event.
type SnapshotGitHubItem struct {
	Type        string   `json:"type"`
	IssueNumber int      `json:"issue_number"`
	Title       string   `json:"title,omitempty"`
	Body        string   `json:"body,omitempty"`
	URL         string   `json:"url,omitempty"`
	Labels      []string `json:"labels,omitempty"`
	Author      string   `json:"author,omitempty"`
	UpdatedAt   string   `json:"updated_at,omitempty"`
}

// FactorySnapshot is the bounded, read-only state summary passed to the chat agent.
type FactorySnapshot struct {
	GeneratedAt     time.Time              `json:"generated_at"`
	ActiveRuns      []SnapshotRun          `json:"active_runs,omitempty"`
	QueuedRuns      []SnapshotRun          `json:"queued_runs,omitempty"`
	WaitingRuns     []SnapshotRun          `json:"waiting_runs,omitempty"`
	LatestFailed    *SnapshotRun           `json:"latest_failed,omitempty"`
	LatestPreempted *SnapshotRun           `json:"latest_preempted,omitempty"`
	RecentRuns      []SnapshotRun          `json:"recent_runs,omitempty"`
	RecentEvents    []SnapshotEvent        `json:"recent_events,omitempty"`
	LLMUsage24h     *store.LLMUsageSummary `json:"llm_usage_24h,omitempty"`
	LLMUsage7d      *store.LLMUsageSummary `json:"llm_usage_7d,omitempty"`
	RuntimeKnobs    []store.Knob           `json:"runtime_knobs,omitempty"`
	Config          *config.Config         `json:"config,omitempty"`
	GitHubItems     []SnapshotGitHubItem   `json:"github_items,omitempty"`
	GitHubError     string                 `json:"github_error,omitempty"`
}

type sourcePollRequest struct {
	Config map[string]any `json:"config"`
}

type sourcePollResponse struct {
	Events []struct {
		Type        string   `json:"type"`
		IssueNumber int      `json:"issue_number"`
		Title       string   `json:"title,omitempty"`
		Body        string   `json:"body,omitempty"`
		URL         string   `json:"url,omitempty"`
		Labels      []string `json:"labels,omitempty"`
		Author      string   `json:"author,omitempty"`
		UpdatedAt   string   `json:"updated_at,omitempty"`
	} `json:"events"`
}

// BuildFactorySnapshot gathers a concise, bounded JSON snapshot of factory state
// (runs, steps, artifacts, events, LLM usage, knobs, redacted config, and GitHub items).
func BuildFactorySnapshot(ctx context.Context, st *store.Store, cfg *config.Config, plugins PluginCaller) (string, error) {
	now := time.Now().UTC()
	snap := FactorySnapshot{
		GeneratedAt: now,
		Config:      redactConfigSecrets(cfg),
	}

	if st != nil {
		seenRuns := make(map[string]bool)

		active, err := st.ListRuns(ctx, store.RunFilter{Status: "running", Limit: 10})
		if err != nil {
			return "", fmt.Errorf("chat snapshot: list active runs: %w", err)
		}
		for _, r := range active {
			seenRuns[r.ID] = true
			hr, hErr := hydrateSnapshotRun(ctx, st, r)
			if hErr != nil {
				return "", hErr
			}
			snap.ActiveRuns = append(snap.ActiveRuns, hr)
		}

		queued, err := st.ListRuns(ctx, store.RunFilter{Status: "queued", Limit: 10})
		if err != nil {
			return "", fmt.Errorf("chat snapshot: list queued runs: %w", err)
		}
		for _, r := range queued {
			if seenRuns[r.ID] {
				continue
			}
			seenRuns[r.ID] = true
			hr, hErr := hydrateSnapshotRun(ctx, st, r)
			if hErr != nil {
				return "", hErr
			}
			snap.QueuedRuns = append(snap.QueuedRuns, hr)
		}

		for _, waitStatus := range []string{"waiting_human", "waiting_quota", "needs_human"} {
			waiting, err := st.ListRuns(ctx, store.RunFilter{Status: waitStatus, Limit: 5})
			if err != nil {
				return "", fmt.Errorf("chat snapshot: list %s runs: %w", waitStatus, err)
			}
			for _, r := range waiting {
				if seenRuns[r.ID] {
					continue
				}
				seenRuns[r.ID] = true
				hr, hErr := hydrateSnapshotRun(ctx, st, r)
				if hErr != nil {
					return "", hErr
				}
				snap.WaitingRuns = append(snap.WaitingRuns, hr)
			}
		}

		failed, err := st.GetLatestRunByStatus(ctx, "failed")
		if err != nil && !isNotFoundErr(err) {
			return "", fmt.Errorf("chat snapshot: get latest failed run: %w", err)
		}
		if failed != nil {
			seenRuns[failed.ID] = true
			hr, hErr := hydrateSnapshotRun(ctx, st, *failed)
			if hErr != nil {
				return "", hErr
			}
			snap.LatestFailed = &hr
		}

		preempted, err := st.GetLatestRunByStatus(ctx, "preempted")
		if err != nil && !isNotFoundErr(err) {
			return "", fmt.Errorf("chat snapshot: get latest preempted run: %w", err)
		}
		if preempted != nil {
			seenRuns[preempted.ID] = true
			hr, hErr := hydrateSnapshotRun(ctx, st, *preempted)
			if hErr != nil {
				return "", hErr
			}
			snap.LatestPreempted = &hr
		}

		recent, err := st.ListRuns(ctx, store.RunFilter{Limit: 5})
		if err != nil {
			return "", fmt.Errorf("chat snapshot: list recent runs: %w", err)
		}
		for _, r := range recent {
			if seenRuns[r.ID] {
				continue
			}
			seenRuns[r.ID] = true
			hr, hErr := hydrateSnapshotRun(ctx, st, r)
			if hErr != nil {
				return "", hErr
			}
			snap.RecentRuns = append(snap.RecentRuns, hr)
		}

		events, err := st.ListRecentEvents(ctx, maxRecentEvents)
		if err != nil {
			return "", fmt.Errorf("chat snapshot: list recent events: %w", err)
		}
		for _, ev := range events {
			payload, cut := store.TruncateInlinePreview(strings.TrimSpace(ev.PayloadJSON), maxEventPayloadBytes)
			if cut {
				payload += "..."
			}
			payload = redactSecretTokens(redactURLUserinfo(payload))
			snap.RecentEvents = append(snap.RecentEvents, SnapshotEvent{
				ID:        ev.ID,
				RunID:     ev.RunID,
				StepID:    ev.StepID,
				EventType: ev.EventType,
				ActorType: ev.ActorType,
				ActorID:   ev.ActorID,
				Payload:   payload,
				CreatedAt: ev.CreatedAt,
			})
		}

		u24, err := st.SummarizeLLMUsage(ctx, now.Add(-24*time.Hour))
		if err != nil {
			return "", fmt.Errorf("chat snapshot: summarize 24h llm usage: %w", err)
		}
		snap.LLMUsage24h = u24

		u7d, err := st.SummarizeLLMUsage(ctx, now.Add(-7*24*time.Hour))
		if err != nil {
			return "", fmt.Errorf("chat snapshot: summarize 7d llm usage: %w", err)
		}
		snap.LLMUsage7d = u7d

		knobs, err := st.ListKnobs(ctx)
		if err != nil {
			return "", fmt.Errorf("chat snapshot: list runtime knobs: %w", err)
		}
		for i := range knobs {
			if isSecretKey(knobs[i].Key) {
				knobs[i].Value = "[REDACTED]"
			} else {
				knobs[i].Value = redactSecretTokens(redactURLUserinfo(knobs[i].Value))
			}
		}
		snap.RuntimeKnobs = knobs
	}

	if plugins != nil && cfg != nil && strings.TrimSpace(cfg.Project.Repo) != "" {
		pollCtx, cancel := context.WithTimeout(ctx, githubPollTimeout)
		var pollRes sourcePollResponse
		err := plugins.Call(pollCtx, "github", pluginhost.MethodSourcePoll, sourcePollRequest{
			Config: map[string]any{
				"repo":          cfg.Project.Repo,
				"trigger_label": cfg.Project.TriggerLabel,
				"waiting_label": cfg.Project.WaitingLabel,
			},
		}, &pollRes)
		cancel()
		if err != nil {
			snap.GitHubError = err.Error()
		} else {
			limit := len(pollRes.Events)
			if limit > maxGitHubEvents {
				limit = maxGitHubEvents
			}
			for _, ev := range pollRes.Events[:limit] {
				body, cut := store.TruncateInlinePreview(strings.TrimSpace(ev.Body), maxGitHubBodyBytes)
				if cut {
					body += "..."
				}
				snap.GitHubItems = append(snap.GitHubItems, SnapshotGitHubItem{
					Type:        ev.Type,
					IssueNumber: ev.IssueNumber,
					Title:       ev.Title,
					Body:        body,
					URL:         ev.URL,
					Labels:      ev.Labels,
					Author:      ev.Author,
					UpdatedAt:   ev.UpdatedAt,
				})
			}
		}
	}

	return marshalBoundedSnapshot(&snap)
}

func hydrateSnapshotRun(ctx context.Context, st *store.Store, r store.Run) (SnapshotRun, error) {
	sr := SnapshotRun{
		ID:               r.ID,
		IssueNumber:      r.IssueNumber,
		IssueTitle:       r.IssueTitle,
		IssueURL:         r.IssueURL,
		Branch:           r.Branch,
		PRNumber:         r.PRNumber,
		PRURL:            r.PRURL,
		Status:           r.Status,
		CurrentStep:      r.CurrentStep,
		CurrentTier:      r.CurrentTier,
		AttemptCount:     r.AttemptCount,
		RiskLevel:        r.RiskLevel,
		RiskReasons:      r.RiskReasons,
		TokensIn:         r.TokensIn,
		TokensOut:        r.TokensOut,
		EstimatedCostUSD: r.EstimatedCostUSD,
		CreatedAt:        r.CreatedAt,
		UpdatedAt:        r.UpdatedAt,
		FinishedAt:       r.FinishedAt,
	}

	steps, err := st.ListSteps(ctx, r.ID)
	if err != nil {
		return SnapshotRun{}, fmt.Errorf("chat snapshot: list steps for %s: %w", r.ID, err)
	}
	for _, step := range steps {
		summary, cut := store.TruncateInlinePreview(strings.TrimSpace(step.SummaryJSON), maxStepSummaryBytes)
		if cut {
			summary += "..."
		}
		summary = redactSecretTokens(redactURLUserinfo(summary))
		sr.Steps = append(sr.Steps, SnapshotStep{
			ID:        step.ID,
			StepName:  step.StepName,
			TierIndex: step.TierIndex,
			Round:     step.Round,
			Status:    step.Status,
			Harness:   step.Harness,
			Model:     step.Model,
			Summary:   summary,
		})
	}

	arts, err := st.ListArtifacts(ctx, r.ID)
	if err != nil {
		return SnapshotRun{}, fmt.Errorf("chat snapshot: list artifacts for %s: %w", r.ID, err)
	}
	for _, a := range arts {
		sr.Artifacts = append(sr.Artifacts, SnapshotArtifact{
			ID:          a.ID,
			StepID:      a.StepID,
			Kind:        a.Kind,
			ContentPath: a.ContentPath,
		})
	}

	return sr, nil
}

func marshalBoundedSnapshot(snap *FactorySnapshot) (string, error) {
	if snap == nil {
		return "{}", nil
	}
	fits := func() (string, bool, error) {
		raw, err := json.Marshal(snap)
		if err != nil {
			return "", false, err
		}
		return string(raw), len(raw) <= maxSnapshotBytes, nil
	}

	if out, ok, err := fits(); err != nil || ok {
		return out, err
	}

	// Progressively trim lower-priority sections to fit within maxSnapshotBytes
	// while always returning valid JSON.
	for len(snap.RecentEvents) > 5 {
		snap.RecentEvents = snap.RecentEvents[:len(snap.RecentEvents)/2]
		if out, ok, err := fits(); err != nil || ok {
			return out, err
		}
	}
	for len(snap.GitHubItems) > 5 {
		snap.GitHubItems = snap.GitHubItems[:len(snap.GitHubItems)/2]
		if out, ok, err := fits(); err != nil || ok {
			return out, err
		}
	}
	snap.RecentRuns = nil
	if out, ok, err := fits(); err != nil || ok {
		return out, err
	}
	snap.RecentEvents = nil
	if out, ok, err := fits(); err != nil || ok {
		return out, err
	}
	snap.GitHubItems = nil
	if out, ok, err := fits(); err != nil || ok {
		return out, err
	}

	stripRunDetails := func(runs []SnapshotRun) {
		for i := range runs {
			runs[i].Artifacts = nil
			for j := range runs[i].Steps {
				runs[i].Steps[j].Summary = ""
			}
		}
	}
	stripRunDetails(snap.WaitingRuns)
	stripRunDetails(snap.QueuedRuns)
	stripRunDetails(snap.ActiveRuns)
	if snap.LatestFailed != nil {
		snap.LatestFailed.Artifacts = nil
		for j := range snap.LatestFailed.Steps {
			snap.LatestFailed.Steps[j].Summary = ""
		}
	}
	if snap.LatestPreempted != nil {
		snap.LatestPreempted.Artifacts = nil
		for j := range snap.LatestPreempted.Steps {
			snap.LatestPreempted.Steps[j].Summary = ""
		}
	}
	if out, ok, err := fits(); err != nil || ok {
		return out, err
	}

	snap.Config = nil
	if out, ok, err := fits(); err != nil || ok {
		return out, err
	}
	snap.RuntimeKnobs = nil
	snap.LLMUsage7d = nil
	snap.LLMUsage24h = nil
	if out, ok, err := fits(); err != nil || ok {
		return out, err
	}

	for _, list := range []*[]SnapshotRun{&snap.WaitingRuns, &snap.QueuedRuns, &snap.ActiveRuns} {
		for len(*list) > 0 {
			if len(*list) == 1 {
				*list = nil
			} else {
				*list = (*list)[:len(*list)/2]
			}
			if out, ok, err := fits(); err != nil || ok {
				return out, err
			}
		}
	}

	snap.LatestPreempted = nil
	if out, ok, err := fits(); err != nil || ok {
		return out, err
	}
	snap.LatestFailed = nil
	snap.GitHubError = ""
	out, _, err := fits()
	return out, err
}

func redactConfigSecrets(cfg *config.Config) *config.Config {
	if cfg == nil {
		return nil
	}
	cp := cfg.Clone()
	if containsInlineKeyOrSecret(cp.Git.Signing.KeyEnv) {
		cp.Git.Signing.KeyEnv = "[REDACTED]"
	}
	if containsInlineKeyOrSecret(cp.Git.Signing.KeyPath) {
		cp.Git.Signing.KeyPath = "[REDACTED]"
	}
	for i := range cp.Plugins {
		cp.Plugins[i].Source = redactURLUserinfo(cp.Plugins[i].Source)
		if cp.Plugins[i].Config != nil {
			cp.Plugins[i].Config = redactAnyMap(cp.Plugins[i].Config)
		}
	}
	return cp
}

func containsInlineKeyOrSecret(s string) bool {
	if s == "" {
		return false
	}
	if strings.Contains(strings.ToUpper(s), "-----BEGIN") || strings.ContainsAny(s, "\r\n") {
		return true
	}
	return secretTokenPattern.MatchString(s)
}

func redactAnyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if isSecretKey(k) {
			out[k] = "[REDACTED]"
			continue
		}
		out[k] = redactAnyValue(v)
	}
	return out
}

func redactAnyValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		return redactAnyMap(typed)
	case map[string]string:
		out := make(map[string]string, len(typed))
		for k, val := range typed {
			if isSecretKey(k) {
				out[k] = "[REDACTED]"
			} else {
				out[k] = redactSecretTokens(redactURLUserinfo(val))
			}
		}
		return out
	case []any:
		arr := make([]any, len(typed))
		for i, elem := range typed {
			arr[i] = redactAnyValue(elem)
		}
		return arr
	case []string:
		arr := make([]string, len(typed))
		for i, elem := range typed {
			arr[i] = redactSecretTokens(redactURLUserinfo(elem))
		}
		return arr
	case string:
		return redactSecretTokens(redactURLUserinfo(typed))
	default:
		return v
	}
}

func isSecretKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return false
	}
	for _, needle := range []string{
		"token",
		"secret",
		"password",
		"passwd",
		"api_key",
		"apikey",
		"private_key",
		"credential",
		"bearer",
		"authorization",
		"github_pat",
		"auth_token",
		"auth_header",
		"auth_key",
		"auth_secret",
		"basic_auth",
		"bearer_auth",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	if lower == "pat" || strings.HasPrefix(lower, "pat_") || strings.HasSuffix(lower, "_pat") || strings.Contains(lower, "_pat_") {
		return true
	}
	if lower == "auth" {
		return true
	}
	return false
}

var secretTokenPattern = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]+|\b(?:ghp|github_pat)_[A-Za-z0-9_]+|\bAKIA[0-9A-Z]{8,}|(?:^|[^A-Za-z0-9_])(sk-[A-Za-z0-9_-]{4,})`)

func redactSecretTokens(s string) string {
	if s == "" {
		return s
	}
	return secretTokenPattern.ReplaceAllStringFunc(s, func(match string) string {
		if len(match) > 0 && match[0] != 's' && match[0] != 'S' && match[0] != 'g' && match[0] != 'G' && match[0] != 'A' && match[0] != 'a' && match[0] != 'B' && match[0] != 'b' {
			// Preserve leading non-alphanumeric delimiter before sk-...
			return match[:1] + "[REDACTED]"
		}
		return "[REDACTED]"
	})
}

func redactURLUserinfo(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.Contains(trimmed, "://") || !strings.Contains(trimmed, "@") {
		return raw
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.User == nil {
		return raw
	}
	if _, hasPass := parsed.User.Password(); hasPass || parsed.User.Username() != "" {
		parsed.User = url.User("[REDACTED]")
		return parsed.String()
	}
	return raw
}

// isNotFoundErr is a small helper for callers inspecting store.ErrNotFound.
func isNotFoundErr(err error) bool {
	return errors.Is(err, store.ErrNotFound)
}
