package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/retro"
	"github.com/Ali4mini/software-factory/internal/store"
)

const (
	defaultRetroActionLimit     = 50
	defaultRetroRecentRunsLimit = 20
	maxRetroRunBodyBytes        = 64 * 1024
)

// RetroRunner abstracts *retro.Executor for manual HTTP triggers.
type RetroRunner interface {
	RunRetro(ctx context.Context, triggerActor string, mode string) (retro.RetroSummary, error)
}

// RetroRunningChecker is optionally implemented by RetroRunner (including *retro.Executor)
// so /api/v1/retro and /api/v1/retro/run observe scheduled background runs too.
type RetroRunningChecker interface {
	IsRunning() bool
}

var (
	_ RetroRunner         = (*retro.Executor)(nil)
	_ RetroRunningChecker = (*retro.Executor)(nil)
)

// RetroRecentRun summarizes a recent retro run (succeeded or failed) along with
// its raw agent output artifact reference when captured.
type RetroRecentRun struct {
	RunID               string    `json:"run_id"`
	Mode                string    `json:"mode,omitempty"`
	Status              string    `json:"status"`
	Error               string    `json:"error,omitempty"`
	RawOutputArtifactID string    `json:"raw_output_artifact_id,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
}

// RetroStatusResponse is returned by GET /api/v1/retro.
type RetroStatusResponse struct {
	Enabled       bool                `json:"enabled"`
	ScanCron      string              `json:"scan_cron"`
	PRCron        string              `json:"pr_cron"`
	CoreRepo      string              `json:"core_repo"`
	MaxPRsPerWeek int                 `json:"max_prs_per_week"`
	PRsUsedLast7d int                 `json:"prs_used_last_7d"`
	CapRemaining  int                 `json:"cap_remaining"`
	Actions       []store.RetroAction `json:"actions"`
	RecentRuns    []RetroRecentRun    `json:"recent_runs"`
	Running       bool                `json:"running"`
}

// RetroRunRequest is the optional JSON body accepted by POST /api/v1/retro/run.
type RetroRunRequest struct {
	Mode string `json:"mode,omitempty"`
}

// SetRetroRunner attaches or replaces the RetroRunner used by /api/v1/retro/run.
func (s *Server) SetRetroRunner(runner RetroRunner) {
	s.retroRunner = runner
}

func (s *Server) resolveRetroConfig() config.RetroConfig {
	if s.retroConfig != nil {
		return *s.retroConfig
	}
	if cfg := s.currentConfig(); cfg != nil {
		return cfg.Retro
	}
	return config.RetroConfig{}
}

func (s *Server) isRetroRunning() bool {
	if s.retroRunning.Load() {
		return true
	}
	if checker, ok := s.retroRunner.(RetroRunningChecker); ok && checker != nil {
		return checker.IsRunning()
	}
	return false
}

func (s *Server) handleGetRetro(w http.ResponseWriter, r *http.Request) {
	if _, ok := OperatorFromContext(r.Context()); !ok {
		writeUnauthorized(w)
		return
	}
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}

	retroCfg := s.resolveRetroConfig()
	effectiveCap := retro.ResolveWeeklyPRCap(r.Context(), s.store, retroCfg, s.logger)

	prsUsed, err := s.store.CountRetroPRsSince(r.Context(), time.Now().UTC().Add(-7*24*time.Hour))
	if err != nil {
		s.logger.Error("count weekly retro PRs failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to count weekly retro PRs")
		return
	}

	actions, err := s.store.ListRetroActions(r.Context(), defaultRetroActionLimit)
	if err != nil {
		s.logger.Error("list retro actions failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list retro actions")
		return
	}
	if actions == nil {
		actions = []store.RetroAction{}
	}

	capRemaining := effectiveCap - prsUsed
	if capRemaining < 0 {
		capRemaining = 0
	}

	recentRuns := s.loadRecentRetroRuns(r.Context(), defaultRetroRecentRunsLimit)

	writeJSON(w, http.StatusOK, RetroStatusResponse{
		Enabled:       retroCfg.Enabled,
		ScanCron:      retroCfg.ScanCron,
		PRCron:        retroCfg.PRCron,
		CoreRepo:      retroCfg.CoreRepo,
		MaxPRsPerWeek: effectiveCap,
		PRsUsedLast7d: prsUsed,
		CapRemaining:  capRemaining,
		Actions:       actions,
		RecentRuns:    recentRuns,
		Running:       s.isRetroRunning(),
	})
}

func (s *Server) loadRecentRetroRuns(ctx context.Context, limit int) []RetroRecentRun {
	events, err := s.store.ListEventsByType(ctx, "retro_run_finished", limit)
	if err != nil {
		s.logger.Warn("list retro_run_finished events failed", "error", err)
		return []RetroRecentRun{}
	}
	runs := make([]RetroRecentRun, 0, len(events))
	for _, ev := range events {
		var payload struct {
			RetroRunID          string `json:"retro_run_id"`
			Mode                string `json:"mode"`
			Status              string `json:"status"`
			Error               string `json:"error"`
			RawOutputArtifactID string `json:"raw_output_artifact_id"`
		}
		if err := json.Unmarshal([]byte(ev.PayloadJSON), &payload); err != nil {
			continue
		}
		runID := strings.TrimSpace(payload.RetroRunID)
		if runID == "" {
			continue
		}
		status := strings.TrimSpace(payload.Status)
		if status == "" {
			status = "completed"
		}
		runs = append(runs, RetroRecentRun{
			RunID:               runID,
			Mode:                strings.TrimSpace(payload.Mode),
			Status:              status,
			Error:               strings.TrimSpace(payload.Error),
			RawOutputArtifactID: strings.TrimSpace(payload.RawOutputArtifactID),
			CreatedAt:           ev.CreatedAt,
		})
	}
	return runs
}

func (s *Server) handlePostRetroRun(w http.ResponseWriter, r *http.Request) {
	op, ok := OperatorFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}
	if s.retroRunner == nil {
		writeError(w, http.StatusServiceUnavailable, "retro runner not configured")
		return
	}

	mode := retro.ModeApply
	if r.Body != nil {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRetroRunBodyBytes))
		if err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("read request body: %v", err))
			return
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 {
			var req RetroRunRequest
			dec := json.NewDecoder(bytes.NewReader(trimmed))
			if err := dec.Decode(&req); err != nil {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid request body: %v", err))
				return
			}
			if err := dec.Decode(&struct{}{}); err != io.EOF {
				writeError(w, http.StatusBadRequest, "request body must contain a single JSON object")
				return
			}
			norm := strings.ToLower(strings.TrimSpace(req.Mode))
			if norm != "" {
				mode = norm
			}
		}
	}

	if mode != retro.ModeScan && mode != retro.ModeApply {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid mode %q (expected %q or %q)", mode, retro.ModeScan, retro.ModeApply))
		return
	}

	if !s.retroRunning.CompareAndSwap(false, true) {
		writeError(w, http.StatusConflict, "retro run already in progress")
		return
	}
	defer s.retroRunning.Store(false)

	if checker, ok := s.retroRunner.(RetroRunningChecker); ok && checker != nil && checker.IsRunning() {
		writeError(w, http.StatusConflict, "retro run already in progress")
		return
	}

	summary, err := s.retroRunner.RunRetro(r.Context(), op.ActorID, mode)
	if err != nil {
		if errors.Is(err, retro.ErrRunInProgress) {
			writeError(w, http.StatusConflict, "retro run already in progress")
			return
		}
		s.logger.Error("manual retro run failed",
			"actor_id", op.ActorID,
			"mode", mode,
			"retro_run_id", summary.RunID,
			"raw_output_artifact_id", summary.RawOutputArtifactID,
			"error", err,
		)
		if summary.RunID != "" || summary.RawOutputArtifactID != "" {
			errPayload := map[string]any{
				"error": fmt.Sprintf("retro run failed: %v", err),
			}
			if summary.RunID != "" {
				errPayload["run_id"] = summary.RunID
				errPayload["retro_run_id"] = summary.RunID
			}
			if summary.RawOutputArtifactID != "" {
				errPayload["raw_output_artifact_id"] = summary.RawOutputArtifactID
			}
			writeJSON(w, http.StatusInternalServerError, errPayload)
			return
		}
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("retro run failed: %v", err))
		return
	}

	writeJSON(w, http.StatusOK, summary)
}
