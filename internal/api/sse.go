package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/internal/preemption"
	"github.com/Ali4mini/software-factory/internal/statemachine"
	"github.com/Ali4mini/software-factory/internal/store"
)

// TenantCaps summarizes sandbox resource caps and backend enforced on run steps.
type TenantCaps struct {
	Backend     string `json:"backend,omitempty"`
	CPULimit    string `json:"cpu_limit"`
	MemoryLimit string `json:"memory_limit"`
	IOWeight    int    `json:"io_weight"`
	StepTimeout string `json:"step_timeout,omitempty"`
}

// CapacityResponse is returned by GET /api/v1/capacity.
type CapacityResponse struct {
	Project            string                    `json:"project,omitempty"`
	TenantCaps         TenantCaps                `json:"tenant_caps"`
	ActiveRuns         int                       `json:"active_runs"`
	ActiveRunIDs       []string                  `json:"active_run_ids"`
	AgentActive        int                       `json:"agent_active"`
	AgentLimit         int                       `json:"agent_limit"`
	VerifyActive       int                       `json:"verify_active"`
	VerifyLimit        int                       `json:"verify_limit"`
	VerifyQueued       int                       `json:"verify_queued"`
	VerifyActiveRunIDs []string                  `json:"verify_active_run_ids,omitempty"`
	VerifyQueuedRunIDs []string                  `json:"verify_queued_run_ids,omitempty"`
	WaitingSlot        int                       `json:"waiting_slot"`
	WaitingModel       int                       `json:"waiting_model"`
	WaitingHuman       int                       `json:"waiting_human"`
	QueuePaused        bool                      `json:"queue_paused"`
	Preemption         preemption.CapacityStatus `json:"preemption"`
}

func (s *Server) collectCapacitySnapshot(ctx context.Context) CapacityResponse {
	var caps TenantCaps
	project := ""
	if cfg := s.currentConfig(); cfg != nil {
		project = cfg.Project.Name
		backend := strings.TrimSpace(cfg.Sandbox.Backend)
		if cfg.Sandbox.EffectiveMode() == "host" {
			backend = "host"
		} else if backend == "" {
			backend = "docker"
		}
		caps = TenantCaps{
			Backend:     backend,
			CPULimit:    cfg.Sandbox.CPULimit,
			MemoryLimit: cfg.Sandbox.MemoryLimit,
			IOWeight:    cfg.Sandbox.IOWeight,
		}
		if cfg.Sandbox.StepTimeout > 0 {
			caps.StepTimeout = cfg.Sandbox.StepTimeout.String()
		}
	}

	activeIDs := []string{}
	queuePaused := false
	if qi, ok := s.scheduler.(QueueInspector); ok && qi != nil {
		if ids := qi.ActiveRunIDs(); len(ids) > 0 {
			activeIDs = ids
		}
		queuePaused = qi.IsPaused()
	} else if s.store != nil {
		if runs, err := s.store.ListRuns(ctx, store.RunFilter{Status: "running"}); err == nil {
			for _, run := range runs {
				activeIDs = append(activeIDs, run.ID)
			}
		}
	}

	agentLimit := defaultConcurrencyValue
	if cp, ok := s.scheduler.(interface{ Concurrency() int }); ok && cp != nil {
		if n := cp.Concurrency(); n > 0 {
			agentLimit = n
		}
	} else if spec, ok := s.knobs.Spec(KnobConcurrency); ok {
		agentLimit = spec.Default
	}

	var verifyStatus statemachine.VerifyGateStatus
	if s.verifyGate != nil {
		verifyStatus = s.verifyGate.Status()
	} else if spec, ok := s.knobs.Spec(KnobVerifyConcurrency); ok {
		verifyStatus.Limit = spec.Default
	} else {
		verifyStatus.Limit = defaultVerifyConcurrencyValue
	}

	waitingSlot := 0
	waitingModel := 0
	waitingHuman := 0
	if s.store != nil {
		if queued, err := s.store.ListRuns(ctx, store.RunFilter{Status: "queued"}); err == nil {
			waitingSlot += len(queued)
		}
		if preempted, err := s.store.ListRuns(ctx, store.RunFilter{Status: "preempted"}); err == nil {
			waitingSlot += len(preempted)
		}
		if quotaRuns, err := s.store.ListRuns(ctx, store.RunFilter{Status: "waiting_quota"}); err == nil {
			waitingModel = len(quotaRuns)
		}
		if humanRuns, err := s.store.ListRuns(ctx, store.RunFilter{Status: "waiting_human"}); err == nil {
			waitingHuman = len(humanRuns)
		}
	}

	preemptStatus := preemption.CapacityStatus{Admitting: true}
	if s.preemption != nil {
		preemptStatus = s.preemption.Status()
	}

	return CapacityResponse{
		Project:            project,
		TenantCaps:         caps,
		ActiveRuns:         len(activeIDs),
		ActiveRunIDs:       activeIDs,
		AgentActive:        len(activeIDs),
		AgentLimit:         agentLimit,
		VerifyActive:       verifyStatus.Active,
		VerifyLimit:        verifyStatus.Limit,
		VerifyQueued:       verifyStatus.Queued,
		VerifyActiveRunIDs: verifyStatus.ActiveRunIDs,
		VerifyQueuedRunIDs: verifyStatus.QueuedRunIDs,
		WaitingSlot:        waitingSlot,
		WaitingModel:       waitingModel,
		WaitingHuman:       waitingHuman,
		QueuePaused:        queuePaused,
		Preemption:         preemptStatus,
	}
}

func (s *Server) handleCapacity(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.collectCapacitySnapshot(r.Context()))
}

func (s *Server) handleEventsStream(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}

	runID := strings.TrimSpace(r.URL.Query().Get("run_id"))

	var lastID int64
	if rawHeader := strings.TrimSpace(r.Header.Get("Last-Event-ID")); rawHeader != "" {
		n, err := strconv.ParseInt(rawHeader, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "Last-Event-ID must be a non-negative integer")
			return
		}
		lastID = n
	} else if rawAfter := strings.TrimSpace(r.URL.Query().Get("after_id")); rawAfter != "" {
		n, err := strconv.ParseInt(rawAfter, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "after_id must be a non-negative integer")
			return
		}
		lastID = n
	}

	flusher, _ := w.(http.Flusher)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if flusher != nil {
		flusher.Flush()
	}

	flushPending := func() bool {
		events, err := s.store.ListEvents(r.Context(), runID, lastID)
		if err != nil {
			if r.Context().Err() == nil {
				s.logger.Warn("sse list events failed", "run_id", runID, "last_id", lastID, "error", err)
			}
			return false
		}
		wrote := false
		for _, ev := range events {
			if ev.ID <= lastID {
				continue
			}
			payload, err := json.Marshal(ev)
			if err != nil {
				s.logger.Warn("sse marshal event failed", "event_id", ev.ID, "error", err)
				continue
			}
			eventName := sanitizeSSEField(ev.EventType)
			if eventName == "" {
				eventName = "message"
			}
			if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.ID, eventName, payload); err != nil {
				return false
			}
			lastID = ev.ID
			wrote = true
		}
		if wrote && flusher != nil {
			flusher.Flush()
		}
		return true
	}

	if !flushPending() {
		return
	}

	pollTicker := time.NewTicker(s.ssePollInterval)
	defer pollTicker.Stop()

	heartbeatTicker := time.NewTicker(s.sseHeartbeatInterval)
	defer heartbeatTicker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-pollTicker.C:
			if !flushPending() {
				return
			}
		case <-heartbeatTicker.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

func sanitizeSSEField(v string) string {
	v = strings.ReplaceAll(v, "\r", "")
	v = strings.ReplaceAll(v, "\n", "")
	return strings.TrimSpace(v)
}
