package chat

import (
	"context"
	"encoding/json"
	"errors"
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

		if active, err := st.ListRuns(ctx, store.RunFilter{Status: "running", Limit: 10}); err == nil {
			for _, r := range active {
				seenRuns[r.ID] = true
				snap.ActiveRuns = append(snap.ActiveRuns, hydrateSnapshotRun(ctx, st, r))
			}
		}
		if queued, err := st.ListRuns(ctx, store.RunFilter{Status: "queued", Limit: 10}); err == nil {
			for _, r := range queued {
				if seenRuns[r.ID] {
					continue
				}
				seenRuns[r.ID] = true
				snap.QueuedRuns = append(snap.QueuedRuns, hydrateSnapshotRun(ctx, st, r))
			}
		}
		for _, waitStatus := range []string{"waiting_human", "waiting_quota", "needs_human"} {
			if waiting, err := st.ListRuns(ctx, store.RunFilter{Status: waitStatus, Limit: 5}); err == nil {
				for _, r := range waiting {
					if seenRuns[r.ID] {
						continue
					}
					seenRuns[r.ID] = true
					snap.WaitingRuns = append(snap.WaitingRuns, hydrateSnapshotRun(ctx, st, r))
				}
			}
		}
		if failed, err := st.GetLatestRunByStatus(ctx, "failed"); err == nil && failed != nil {
			seenRuns[failed.ID] = true
			hr := hydrateSnapshotRun(ctx, st, *failed)
			snap.LatestFailed = &hr
		}
		if preempted, err := st.GetLatestRunByStatus(ctx, "preempted"); err == nil && preempted != nil {
			seenRuns[preempted.ID] = true
			hr := hydrateSnapshotRun(ctx, st, *preempted)
			snap.LatestPreempted = &hr
		}
		if recent, err := st.ListRuns(ctx, store.RunFilter{Limit: 5}); err == nil {
			for _, r := range recent {
				if seenRuns[r.ID] {
					continue
				}
				seenRuns[r.ID] = true
				snap.RecentRuns = append(snap.RecentRuns, hydrateSnapshotRun(ctx, st, r))
			}
		}

		if events, err := st.ListRecentEvents(ctx, maxRecentEvents); err == nil {
			for _, ev := range events {
				payload, cut := store.TruncateInlinePreview(strings.TrimSpace(ev.PayloadJSON), maxEventPayloadBytes)
				if cut {
					payload += "..."
				}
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
		}

		if u24, err := st.SummarizeLLMUsage(ctx, now.Add(-24*time.Hour)); err == nil {
			snap.LLMUsage24h = u24
		}
		if u7d, err := st.SummarizeLLMUsage(ctx, now.Add(-7*24*time.Hour)); err == nil {
			snap.LLMUsage7d = u7d
		}
		if knobs, err := st.ListKnobs(ctx); err == nil {
			snap.RuntimeKnobs = knobs
		}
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

func hydrateSnapshotRun(ctx context.Context, st *store.Store, r store.Run) SnapshotRun {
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

	if steps, err := st.ListSteps(ctx, r.ID); err == nil {
		for _, step := range steps {
			summary, cut := store.TruncateInlinePreview(strings.TrimSpace(step.SummaryJSON), maxStepSummaryBytes)
			if cut {
				summary += "..."
			}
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
	}

	if arts, err := st.ListArtifacts(ctx, r.ID); err == nil {
		for _, a := range arts {
			sr.Artifacts = append(sr.Artifacts, SnapshotArtifact{
				ID:          a.ID,
				StepID:      a.StepID,
				Kind:        a.Kind,
				ContentPath: a.ContentPath,
			})
		}
	}

	return sr
}

func marshalBoundedSnapshot(snap *FactorySnapshot) (string, error) {
	if snap == nil {
		return "{}", nil
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return "", err
	}
	if len(raw) <= maxSnapshotBytes {
		return string(raw), nil
	}

	// Progressively trim lower-priority sections to fit within maxSnapshotBytes.
	for len(snap.RecentEvents) > 5 {
		snap.RecentEvents = snap.RecentEvents[:len(snap.RecentEvents)/2]
		if raw, err = json.Marshal(snap); err == nil && len(raw) <= maxSnapshotBytes {
			return string(raw), nil
		}
	}
	if len(snap.GitHubItems) > 5 {
		snap.GitHubItems = snap.GitHubItems[:5]
		if raw, err = json.Marshal(snap); err == nil && len(raw) <= maxSnapshotBytes {
			return string(raw), nil
		}
	}
	snap.RecentRuns = nil
	if raw, err = json.Marshal(snap); err == nil && len(raw) <= maxSnapshotBytes {
		return string(raw), nil
	}
	snap.RecentEvents = nil
	if raw, err = json.Marshal(snap); err == nil && len(raw) <= maxSnapshotBytes {
		return string(raw), nil
	}

	truncated, _ := store.TruncateInlinePreview(string(raw), maxSnapshotBytes)
	return truncated, nil
}

func redactConfigSecrets(cfg *config.Config) *config.Config {
	if cfg == nil {
		return nil
	}
	cp := cfg.Clone()
	for i := range cp.Plugins {
		if cp.Plugins[i].Config != nil {
			cp.Plugins[i].Config = redactAnyMap(cp.Plugins[i].Config)
		}
	}
	return cp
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
		switch typed := v.(type) {
		case map[string]any:
			out[k] = redactAnyMap(typed)
		case []any:
			arr := make([]any, len(typed))
			for i, elem := range typed {
				if sub, ok := elem.(map[string]any); ok {
					arr[i] = redactAnyMap(sub)
				} else {
					arr[i] = elem
				}
			}
			out[k] = arr
		default:
			out[k] = v
		}
	}
	return out
}

func isSecretKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return false
	}
	for _, needle := range []string{"token", "secret", "password", "passwd", "api_key", "apikey", "private_key", "credential", "pat", "bearer", "auth"} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// isNotFoundErr is a small helper for callers inspecting store.ErrNotFound.
func isNotFoundErr(err error) bool {
	return errors.Is(err, store.ErrNotFound)
}
