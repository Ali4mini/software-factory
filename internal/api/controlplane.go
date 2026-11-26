package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/gitsign"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/ports"
	"github.com/Ali4mini/software-factory/internal/queue"
	"github.com/Ali4mini/software-factory/internal/statemachine"
	"github.com/Ali4mini/software-factory/internal/store"
)

const (
	maxControlPlaneBodyBytes = 64 * 1024
	widgetQueryTimeout       = 5 * time.Second
	redactedPlaceholder      = "[REDACTED]"
)

// RunCanceller abstracts active/queued run cancellation on the scheduler.
type RunCanceller interface {
	CancelRun(ctx context.Context, runID, actorID string) error
}

// QueuePauser abstracts pausing and resuming scheduler admission.
type QueuePauser interface {
	Pause(actorID string)
	Resume(actorID string)
}

// PluginLister is optionally implemented by *pluginhost.Host to expose installed plugin metadata.
type PluginLister interface {
	ListPlugins() []pluginhost.PluginInfo
}

// WidgetCapabilityFinder is optionally implemented by *pluginhost.Host to discover widget plugins.
type WidgetCapabilityFinder interface {
	PluginsWithCapability(kind string) []string
}

var (
	_ RunCanceller           = (*queue.Scheduler)(nil)
	_ QueuePauser            = (*queue.Scheduler)(nil)
	_ PluginLister           = (*pluginhost.Host)(nil)
	_ WidgetCapabilityFinder = (*pluginhost.Host)(nil)
)

// RerunRequest is the optional JSON body accepted by POST /api/v1/runs/{id}/rerun.
type RerunRequest struct {
	StartTier *int `json:"start_tier,omitempty"`
}

// CleanRerunResponse is returned by POST /api/v1/runs/{id}/clean-rerun.
type CleanRerunResponse struct {
	RunID       string `json:"run_id"`
	SourceRunID string `json:"source_run_id"`
	Status      string `json:"status"`
}

// AnswerRequest is the JSON body required by POST /api/v1/runs/{id}/answer.
type AnswerRequest struct {
	Answer string `json:"answer"`
}

// RuntimePorts describes the non-secret host API and dashboard port configuration
// of this factory instance so operators running multiple stacks can tell them apart.
type RuntimePorts struct {
	BindAddr      string `json:"bind_addr,omitempty"`
	CorePort      int    `json:"core_port,omitempty"`
	DashboardAddr string `json:"dashboard_addr,omitempty"`
	DashboardPort int    `json:"dashboard_port,omitempty"`
}

// ResolveRuntimePorts derives non-secret host core API and dashboard addresses/ports
// from environment variables and the server's configured bind address.
func ResolveRuntimePorts(getenv func(string) string, bindAddr string) *RuntimePorts {
	if getenv == nil {
		getenv = os.Getenv
	}

	rawCoreBind := strings.TrimSpace(getenv("FACTORY_HOST_BIND_ADDR"))
	if rawCoreBind == "" {
		rawCoreBind = strings.TrimSpace(bindAddr)
	}
	if rawCoreBind == "" {
		rawCoreBind = strings.TrimSpace(getenv("FACTORY_BIND_ADDR"))
	}

	coreHost := ports.DefaultHost
	corePort := ports.DefaultCorePort
	if rawCoreBind != "" {
		if h, p, err := ports.ParseHostPort(rawCoreBind, ports.DefaultHost, ports.DefaultCorePort); err == nil {
			coreHost = h
			corePort = p
		}
	}
	// FACTORY_CORE_PORT is the published host port. It wins over the port embedded
	// in FACTORY_HOST_BIND_ADDR so an edit to .env moves the address the dashboard
	// shows together with the Compose publish line, which uses the same variable.
	// The process inside the container still listens on 8080.
	if rawCorePort := strings.TrimSpace(getenv("FACTORY_CORE_PORT")); rawCorePort != "" {
		if p, err := strconv.Atoi(rawCorePort); err == nil && p >= 1 && p <= ports.MaxPort {
			corePort = p
		}
	}

	dashHost := strings.TrimSpace(getenv("FACTORY_VPN_BIND_ADDR"))
	if dashHost == "" {
		dashHost = ports.DefaultHost
	}
	dashPort := ports.DefaultDashboardPort
	if rawDashPort := strings.TrimSpace(getenv("FACTORY_DASHBOARD_PORT")); rawDashPort != "" {
		if h, p, err := ports.ParseHostPort(rawDashPort, dashHost, ports.DefaultDashboardPort); err == nil {
			dashHost = h
			dashPort = p
		}
	}

	return &RuntimePorts{
		BindAddr:      ports.FormatHostPort(coreHost, corePort),
		CorePort:      corePort,
		DashboardAddr: ports.FormatHostPort(dashHost, dashPort),
		DashboardPort: dashPort,
	}
}

// GitSigningStatus describes non-secret commit signing configuration and readiness.
type GitSigningStatus struct {
	Enabled       bool   `json:"enabled"`
	Method        string `json:"method,omitempty"`
	SignTags      bool   `json:"sign_tags"`
	KeyConfigured bool   `json:"key_configured"`
}

// ConfigResponse is returned by GET /api/v1/config and PUT /api/v1/config.
type ConfigResponse struct {
	ReadOnly        bool                `json:"read_only"`
	Editable        bool                `json:"editable"`
	Config          *config.Config      `json:"config"`
	Lock            *config.Lockfile    `json:"lock"`
	Ports           *RuntimePorts       `json:"ports,omitempty"`
	GitSigning      *GitSigningStatus   `json:"git_signing,omitempty"`
	ChangedSections []string            `json:"changed_sections,omitempty"`
	RestartRequired []string            `json:"restart_required,omitempty"`
	SandboxImage    *SandboxImageStatus `json:"sandbox_image,omitempty"`
}

// PluginInfoResponse describes a single plugin entry returned by GET /api/v1/plugins.
type PluginInfoResponse struct {
	Name           string                  `json:"name"`
	Builtin        bool                    `json:"builtin"`
	Started        bool                    `json:"started"`
	Version        string                  `json:"version,omitempty"`
	API            string                  `json:"api,omitempty"`
	Source         string                  `json:"source,omitempty"`
	Commit         string                  `json:"commit,omitempty"`
	ImageDigest    string                  `json:"image_digest,omitempty"`
	ManifestSHA256 string                  `json:"manifest_sha256,omitempty"`
	Provides       []pluginhost.Capability `json:"provides"`
	Hooks          []string                `json:"hooks"`
	Permissions    pluginhost.Permissions  `json:"permissions"`
	Health         pluginhost.HealthStatus `json:"health"`
}

// PluginsResponse is returned by GET /api/v1/plugins.
type PluginsResponse struct {
	Plugins []PluginInfoResponse `json:"plugins"`
}

// WidgetPanel describes a declarative panel returned by a plugin implementing widget.query.
type WidgetPanel struct {
	Plugin string `json:"plugin"`
	Title  string `json:"title,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Data   any    `json:"data,omitempty"`
	Error  string `json:"error,omitempty"`
}

// WidgetsResponse is returned by GET /api/v1/widgets.
type WidgetsResponse struct {
	Widgets []WidgetPanel `json:"widgets"`
}

func (s *Server) registerControlPlaneRoutes() {
	opOnly := func(fn http.HandlerFunc) http.Handler {
		return s.RequireAuth(RequireRole(RoleOperator)(fn))
	}

	s.mux.Handle("POST /api/v1/runs/{id}/cancel", opOnly(s.handleCancelRun))
	s.mux.Handle("POST /api/v1/runs/{id}/rerun", opOnly(s.handleRerunRun))
	s.mux.Handle("POST /api/v1/runs/{id}/clean-rerun", opOnly(s.handleCleanRerunRun))
	s.mux.Handle("POST /api/v1/runs/{id}/answer", opOnly(s.handleAnswerRun))
	s.mux.Handle("POST /api/v1/queue/pause", opOnly(s.handleQueuePause))
	s.mux.Handle("POST /api/v1/queue/resume", opOnly(s.handleQueueResume))

	s.mux.Handle("GET /api/v1/config", s.RequireAuth(http.HandlerFunc(s.handleGetConfig)))
	s.mux.Handle("PUT /api/v1/config", opOnly(s.handlePutConfig))
	s.mux.Handle("/api/v1/config", s.RequireAuth(http.HandlerFunc(s.handleConfigMethodNotAllowed)))

	s.mux.Handle("GET /api/v1/plugins", s.RequireAuth(http.HandlerFunc(s.handleGetPlugins)))
	s.mux.Handle("/api/v1/plugins", s.RequireAuth(http.HandlerFunc(s.handleReadOnlyMethodNotAllowed)))

	s.mux.Handle("GET /api/v1/runs/{id}/artifacts/{artifactId}", s.RequireAuth(http.HandlerFunc(s.handleGetArtifact)))
	s.mux.Handle("GET /api/v1/runs/{id}/steps/{stepId}/raw-output", s.RequireAuth(http.HandlerFunc(s.handleGetStepRawOutput)))
	s.mux.Handle("GET /api/v1/widgets", s.RequireAuth(http.HandlerFunc(s.handleGetWidgets)))
	s.mux.Handle("GET /api/v1/sandbox/status", s.RequireAuth(http.HandlerFunc(s.handleGetSandboxStatus)))
	s.mux.Handle("POST /api/v1/sandbox/build", opOnly(s.handlePostSandboxBuild))
}

func (s *Server) handleReadOnlyMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Allow", "GET, HEAD")
	writeError(w, http.StatusMethodNotAllowed, fmt.Sprintf("method %s not allowed: resource is strictly read-only", r.Method))
}

func (s *Server) handleConfigMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Allow", "GET, HEAD, PUT")
	writeError(w, http.StatusMethodNotAllowed, fmt.Sprintf("method %s not allowed on /api/v1/config", r.Method))
}

func (s *Server) handleCancelRun(w http.ResponseWriter, r *http.Request) {
	p, ok := ActorFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}

	runID := strings.TrimSpace(r.PathValue("id"))
	if runID == "" {
		writeError(w, http.StatusBadRequest, "run id is required")
		return
	}

	run, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "run not found")
			return
		}
		s.logger.Error("get run for cancel failed", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load run")
		return
	}

	switch run.Status {
	case "merged", "cancelled", "failed", "done", "held_for_human":
		writeError(w, http.StatusConflict, fmt.Sprintf("cannot cancel run in terminal status %q", run.Status))
		return
	}

	wasActive := false
	if qi, ok := s.scheduler.(QueueInspector); ok && qi != nil {
		wasActive = slices.Contains(qi.ActiveRunIDs(), runID)
	}

	if canceller, ok := s.scheduler.(RunCanceller); ok && canceller != nil {
		if err := canceller.CancelRun(r.Context(), runID, p.ActorID); err != nil && !errors.Is(err, store.ErrNotFound) {
			s.logger.Error("scheduler cancel run failed", "run_id", runID, "actor_id", p.ActorID, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to cancel run")
			return
		}
	}

	updated, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		s.logger.Error("reload run after cancel failed", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to reload cancelled run")
		return
	}

	if updated.Status != "cancelled" {
		now := time.Now().UTC()
		updated.Status = "cancelled"
		updated.FinishedAt = &now
		if err := s.store.UpdateRun(r.Context(), *updated); err != nil {
			s.logger.Error("update run cancelled failed", "run_id", runID, "actor_id", p.ActorID, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to update run status")
			return
		}
		if _, err := s.store.AppendEvent(r.Context(), store.Event{
			RunID:       runID,
			EventType:   "run_cancelled",
			ActorType:   ActorTypeHuman,
			ActorID:     p.ActorID,
			PayloadJSON: mustJSON(map[string]any{"was_active": wasActive}),
			CreatedAt:   now,
		}); err != nil {
			s.logger.Warn("failed to append run_cancelled event", "run_id", runID, "actor_id", p.ActorID, "error", err)
		}
		if reloaded, rErr := s.store.GetRun(r.Context(), runID); rErr == nil {
			updated = reloaded
		}
	}

	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleRerunRun(w http.ResponseWriter, r *http.Request) {
	p, ok := ActorFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}

	runID := strings.TrimSpace(r.PathValue("id"))
	if runID == "" {
		writeError(w, http.StatusBadRequest, "run id is required")
		return
	}

	var req RerunRequest
	if r.Body != nil {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxControlPlaneBodyBytes))
		if err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("read request body: %v", err))
			return
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 {
			dec := json.NewDecoder(bytes.NewReader(trimmed))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid request body: %v", err))
				return
			}
			if err := dec.Decode(&struct{}{}); err != io.EOF {
				writeError(w, http.StatusBadRequest, "request body must contain a single JSON object")
				return
			}
		}
	}

	startTier := 0
	hasTierOverride := false
	if req.StartTier != nil {
		hasTierOverride = true
		startTier = *req.StartTier
		if startTier < 0 {
			writeError(w, http.StatusBadRequest, "start_tier must be >= 0")
			return
		}
		if cfg := s.currentConfig(); cfg != nil && len(cfg.Crew.Coder.Tiers) > 0 && startTier >= len(cfg.Crew.Coder.Tiers) {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("start_tier %d out of range [0, %d)", startTier, len(cfg.Crew.Coder.Tiers)))
			return
		}
	}

	run, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "run not found")
			return
		}
		s.logger.Error("get run for rerun failed", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load run")
		return
	}

	if run.Status == "running" {
		writeError(w, http.StatusConflict, "cannot rerun an actively running run")
		return
	}
	if qi, ok := s.scheduler.(QueueInspector); ok && qi != nil && slices.Contains(qi.ActiveRunIDs(), runID) {
		writeError(w, http.StatusConflict, "cannot rerun an actively running run")
		return
	}

	updated, err := s.store.ResetRunForRerun(r.Context(), runID, startTier)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "run not found")
			return
		}
		s.logger.Error("reset run for rerun failed", "run_id", runID, "actor_id", p.ActorID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to reset run for rerun")
		return
	}

	if _, err := s.store.AppendEvent(r.Context(), store.Event{
		RunID:     runID,
		EventType: "run_rerun",
		ActorType: ActorTypeHuman,
		ActorID:   p.ActorID,
		PayloadJSON: mustJSON(map[string]any{
			"start_tier":          startTier,
			"start_tier_override": hasTierOverride,
			"previous_status":     run.Status,
		}),
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		s.logger.Warn("failed to append run_rerun event", "run_id", runID, "actor_id", p.ActorID, "error", err)
	}

	if s.scheduler != nil {
		if err := s.scheduler.Enqueue(r.Context(), runID); err != nil {
			s.logger.Error("enqueue rerun failed", "run_id", runID, "actor_id", p.ActorID, "error", err)
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("enqueue rerun: %v", err))
			return
		}
	}

	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleCleanRerunRun(w http.ResponseWriter, r *http.Request) {
	p, ok := ActorFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}

	runID := strings.TrimSpace(r.PathValue("id"))
	if runID == "" {
		writeError(w, http.StatusBadRequest, "run id is required")
		return
	}

	oldRun, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "run not found")
			return
		}
		s.logger.Error("get run for clean-rerun failed", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load run")
		return
	}

	switch oldRun.Status {
	case "failed", "cancelled", "merged", "superseded":
	default:
		writeError(w, http.StatusConflict, fmt.Sprintf("cannot clean-rerun run in status %q", oldRun.Status))
		return
	}

	var issueBody string
	var issueLabels []string
	if events, evErr := s.store.ListEvents(r.Context(), runID, 0); evErr == nil {
		for _, ev := range events {
			if ev.EventType != "run_queued" && ev.EventType != "issue_triggered" {
				continue
			}
			var payload map[string]any
			if json.Unmarshal([]byte(ev.PayloadJSON), &payload) != nil {
				continue
			}
			if b, ok := payload["issue_body"].(string); ok && strings.TrimSpace(b) != "" {
				issueBody = b
			}
			if rawLabels, ok := payload["issue_labels"].([]any); ok && len(rawLabels) > 0 {
				issueLabels = nil
				for _, item := range rawLabels {
					if lbl, ok := item.(string); ok && strings.TrimSpace(lbl) != "" {
						issueLabels = append(issueLabels, strings.TrimSpace(lbl))
					}
				}
			}
		}
	}

	newRunID := newRunID()
	now := time.Now().UTC()
	newRun := store.Run{
		ID:          newRunID,
		IssueNumber: oldRun.IssueNumber,
		IssueTitle:  oldRun.IssueTitle,
		IssueURL:    oldRun.IssueURL,
		Branch:      oldRun.Branch,
		Status:      "queued",
		CurrentStep: "spec",
		CurrentTier: 0,
		RiskLevel:   "low",
		ParentRunID: oldRun.ID,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.store.CreateRun(r.Context(), newRun); err != nil {
		if errors.Is(err, store.ErrDuplicateIssue) {
			writeError(w, http.StatusConflict, fmt.Sprintf("an active run already exists for issue #%d", oldRun.IssueNumber))
			return
		}
		s.logger.Error("create clean-rerun failed", "source_run_id", runID, "new_run_id", newRunID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create clean run")
		return
	}

	queuedPayload := map[string]any{
		"issue_number":     oldRun.IssueNumber,
		"clean_rerun_from": oldRun.ID,
	}
	if issueBody != "" {
		queuedPayload["issue_body"] = issueBody
	}
	if len(issueLabels) > 0 {
		queuedPayload["issue_labels"] = issueLabels
	}
	if _, err := s.store.AppendEvent(r.Context(), store.Event{
		RunID:       newRunID,
		EventType:   "run_queued",
		ActorType:   ActorTypeHuman,
		ActorID:     p.ActorID,
		PayloadJSON: mustJSON(queuedPayload),
		CreatedAt:   now,
	}); err != nil {
		s.logger.Warn("failed to append run_queued for clean-rerun", "new_run_id", newRunID, "error", err)
	}

	if _, err := s.store.AppendEvent(r.Context(), store.Event{
		RunID:     oldRun.ID,
		EventType: "run_clean_rerun",
		ActorType: ActorTypeHuman,
		ActorID:   p.ActorID,
		PayloadJSON: mustJSON(map[string]any{
			"new_run_id": newRunID,
		}),
		CreatedAt: now,
	}); err != nil {
		s.logger.Warn("failed to append run_clean_rerun audit event", "source_run_id", oldRun.ID, "error", err)
	}

	if s.scheduler != nil {
		if err := s.scheduler.Enqueue(r.Context(), newRunID); err != nil {
			s.logger.Error("enqueue clean-rerun failed", "new_run_id", newRunID, "error", err)
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("enqueue clean-rerun: %v", err))
			return
		}
	}

	writeJSON(w, http.StatusCreated, CleanRerunResponse{
		RunID:       newRunID,
		SourceRunID: oldRun.ID,
		Status:      "queued",
	})
}

func (s *Server) handleAnswerRun(w http.ResponseWriter, r *http.Request) {
	p, ok := ActorFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}

	runID := strings.TrimSpace(r.PathValue("id"))
	if runID == "" {
		writeError(w, http.StatusBadRequest, "run id is required")
		return
	}

	if r.Body == nil {
		writeError(w, http.StatusBadRequest, "request body is required")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxControlPlaneBodyBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("read request body: %v", err))
		return
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		writeError(w, http.StatusBadRequest, "request body is required")
		return
	}

	var req AnswerRequest
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid request body: %v", err))
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, "request body must contain a single JSON object")
		return
	}

	answer := strings.TrimSpace(req.Answer)
	if answer == "" {
		writeError(w, http.StatusBadRequest, "answer must not be empty")
		return
	}

	run, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "run not found")
			return
		}
		s.logger.Error("get run for answer failed", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load run")
		return
	}

	if run.Status != "waiting_human" {
		writeError(w, http.StatusConflict, fmt.Sprintf("run status is %q, expected waiting_human", run.Status))
		return
	}

	var commentRes statemachine.PostCommentResult
	if s.plugins != nil && run.IssueNumber > 0 {
		repo := ""
		if cfg := s.currentConfig(); cfg != nil {
			repo = strings.TrimSpace(cfg.Project.Repo)
		}
		commentBody := fmt.Sprintf("Answer from %s:\n\n%s", p.ActorID, answer)
		if err := s.plugins.Call(r.Context(), s.githubPlugin, pluginhost.MethodSinkPostComment, statemachine.PostCommentParams{
			Repo:      repo,
			IssueOrPR: run.IssueNumber,
			Body:      commentBody,
		}, &commentRes); err != nil {
			s.logger.Error("post human answer comment failed", "run_id", runID, "issue", run.IssueNumber, "actor_id", p.ActorID, "error", err)
			writeError(w, http.StatusBadGateway, fmt.Sprintf("post GitHub issue comment: %v", err))
			return
		}
	}

	run.Status = "queued"
	run.FinishedAt = nil
	if err := s.store.UpdateRun(r.Context(), *run); err != nil {
		s.logger.Error("update run after answer failed", "run_id", runID, "actor_id", p.ActorID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to requeue run")
		return
	}

	now := time.Now().UTC()
	if _, err := s.store.AppendEvent(r.Context(), store.Event{
		RunID:     runID,
		EventType: "human_answered",
		ActorType: ActorTypeHuman,
		ActorID:   p.ActorID,
		PayloadJSON: mustJSON(map[string]any{
			"answer":     answer,
			"comment_id": commentRes.CommentID,
		}),
		CreatedAt: now,
	}); err != nil {
		s.logger.Warn("failed to append human_answered event", "run_id", runID, "actor_id", p.ActorID, "error", err)
	}

	if s.scheduler != nil {
		if err := s.scheduler.Enqueue(r.Context(), runID); err != nil {
			s.logger.Error("enqueue answered run failed", "run_id", runID, "actor_id", p.ActorID, "error", err)
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("enqueue run: %v", err))
			return
		}
	}

	updated, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		updated = run
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleQueuePause(w http.ResponseWriter, r *http.Request) {
	p, ok := ActorFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}
	pauser, hasPauser := s.scheduler.(QueuePauser)
	if s.scheduler == nil || !hasPauser || pauser == nil {
		writeError(w, http.StatusServiceUnavailable, "scheduler does not support pause")
		return
	}

	pauser.Pause(p.ActorID)

	// *queue.Scheduler.Pause already logs queue_paused synchronously; only log here for non-*queue.Scheduler implementations.
	if _, isReal := s.scheduler.(*queue.Scheduler); !isReal && s.store != nil {
		if _, err := s.store.AppendEvent(r.Context(), store.Event{
			EventType:   "queue_paused",
			ActorType:   ActorTypeHuman,
			ActorID:     p.ActorID,
			PayloadJSON: `{"paused":true}`,
			CreatedAt:   time.Now().UTC(),
		}); err != nil {
			s.logger.Warn("failed to append queue_paused event", "actor_id", p.ActorID, "error", err)
		}
	}

	writeJSON(w, http.StatusOK, map[string]bool{"paused": true})
}

func (s *Server) handleQueueResume(w http.ResponseWriter, r *http.Request) {
	p, ok := ActorFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}
	pauser, hasPauser := s.scheduler.(QueuePauser)
	if s.scheduler == nil || !hasPauser || pauser == nil {
		writeError(w, http.StatusServiceUnavailable, "scheduler does not support resume")
		return
	}

	pauser.Resume(p.ActorID)

	if _, isReal := s.scheduler.(*queue.Scheduler); !isReal && s.store != nil {
		if _, err := s.store.AppendEvent(r.Context(), store.Event{
			EventType:   "queue_resumed",
			ActorType:   ActorTypeHuman,
			ActorID:     p.ActorID,
			PayloadJSON: `{"paused":false}`,
			CreatedAt:   time.Now().UTC(),
		}); err != nil {
			s.logger.Warn("failed to append queue_resumed event", "actor_id", p.ActorID, "error", err)
		}
	}

	writeJSON(w, http.StatusOK, map[string]bool{"paused": false})
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	if _, ok := ActorFromContext(r.Context()); !ok {
		writeUnauthorized(w)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), healthCheckTimeout)
	defer cancel()

	var rp *RuntimePorts
	if s.ports != nil {
		cp := *s.ports
		rp = &cp
	}

	cfg := s.currentConfig()
	editable := s.configPath != "" && cfg != nil
	writeJSON(w, http.StatusOK, ConfigResponse{
		ReadOnly:     !editable,
		Editable:     editable,
		Config:       sanitizeConfig(cfg),
		Lock:         sanitizeLockfile(s.lockfile),
		Ports:        rp,
		GitSigning:   buildGitSigningStatus(cfg, s.lookupEnv),
		SandboxImage: s.currentSandboxImageStatus(ctx),
	})
}

func buildGitSigningStatus(cfg *config.Config, lookupEnv func(string) (string, bool)) *GitSigningStatus {
	if cfg == nil {
		return nil
	}
	return &GitSigningStatus{
		Enabled:       cfg.Git.Signing.Enabled,
		Method:        strings.ToLower(strings.TrimSpace(cfg.Git.Signing.Method)),
		SignTags:      cfg.Git.Signing.SignTags,
		KeyConfigured: gitsign.IsKeyConfigured(cfg.Git.Signing, lookupEnv),
	}
}

func (s *Server) handleGetPlugins(w http.ResponseWriter, r *http.Request) {
	if _, ok := ActorFromContext(r.Context()); !ok {
		writeUnauthorized(w)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), healthCheckTimeout)
	defer cancel()

	healthMap := map[string]pluginhost.HealthStatus{}
	if s.plugins != nil {
		healthMap = s.plugins.Health(ctx)
	}

	lockByName := map[string]config.LockedPlugin{}
	if s.lockfile != nil {
		for _, lp := range s.lockfile.Plugins {
			lockByName[lp.Name] = lp
		}
	}
	cfgByName := map[string]config.PluginDecl{}
	if cfg := s.currentConfig(); cfg != nil {
		for _, pd := range cfg.Plugins {
			cfgByName[pd.Name] = pd
		}
	}

	var result []PluginInfoResponse
	seen := map[string]struct{}{}

	if lister, ok := s.plugins.(PluginLister); ok && lister != nil {
		for _, info := range lister.ListPlugins() {
			seen[info.Name] = struct{}{}

			provides := slices.Clone(info.Manifest.Provides)
			if provides == nil {
				provides = []pluginhost.Capability{}
			}
			hooks := slices.Clone(info.Manifest.Hooks)
			if hooks == nil {
				hooks = []string{}
			}
			perms := pluginhost.Permissions{
				Network:    nonNilStrings(info.Manifest.Permissions.Network),
				Secrets:    nonNilStrings(info.Manifest.Permissions.Secrets),
				Filesystem: info.Manifest.Permissions.Filesystem,
			}

			version := info.Manifest.Version
			apiVer := info.Manifest.API
			source := ""
			commit := ""
			imgDigest := ""
			manifestDigest := ""
			builtin := info.Builtin

			var locked *config.LockedPlugin
			if info.Locked != nil {
				locked = info.Locked
			} else if lp, ok := lockByName[info.Name]; ok {
				cp := lp
				locked = &cp
			}
			if locked != nil {
				builtin = false
				if version == "" {
					version = locked.Version
				}
				if apiVer == "" {
					apiVer = locked.API
				}
				source = redactURLCredentials(locked.Source)
				commit = locked.Commit
				imgDigest = locked.ImageDigest
				manifestDigest = locked.ManifestSHA256
				if len(perms.Secrets) == 0 && len(locked.GrantedPermissions.Secrets) > 0 {
					perms.Secrets = nonNilStrings(locked.GrantedPermissions.Secrets)
				}
				if len(perms.Network) == 0 && len(locked.GrantedPermissions.Network) > 0 {
					perms.Network = nonNilStrings(locked.GrantedPermissions.Network)
				}
				if perms.Filesystem == "" {
					perms.Filesystem = locked.GrantedPermissions.Filesystem
				}
			} else if cfgDecl, ok := cfgByName[info.Name]; ok {
				source = redactURLCredentials(cfgDecl.Source)
				if !strings.HasPrefix(cfgDecl.Source, "builtin://") && !strings.HasPrefix(cfgDecl.Source, "builtin/") && cfgDecl.Source != "" {
					builtin = false
				}
			} else if builtin {
				source = "builtin://" + info.Name
			}

			health, hasHealth := healthMap[info.Name]
			if !hasHealth {
				health = pluginhost.HealthStatus{OK: false, Detail: "unavailable"}
			}

			result = append(result, PluginInfoResponse{
				Name:           info.Name,
				Builtin:        builtin,
				Started:        info.Started,
				Version:        version,
				API:            apiVer,
				Source:         source,
				Commit:         commit,
				ImageDigest:    imgDigest,
				ManifestSHA256: manifestDigest,
				Provides:       provides,
				Hooks:          hooks,
				Permissions:    perms,
				Health:         health,
			})
		}
	}

	// Include any configured/locked/health-reported plugins if s.plugins does not implement PluginLister.
	extraNames := make([]string, 0)
	for name := range lockByName {
		if _, ok := seen[name]; !ok {
			extraNames = append(extraNames, name)
		}
	}
	for name := range cfgByName {
		if _, ok := seen[name]; !ok {
			if _, inLock := lockByName[name]; !inLock {
				extraNames = append(extraNames, name)
			}
		}
	}
	for name := range healthMap {
		if _, ok := seen[name]; !ok {
			if _, inLock := lockByName[name]; !inLock {
				if _, inCfg := cfgByName[name]; !inCfg {
					extraNames = append(extraNames, name)
				}
			}
		}
	}
	sort.Strings(extraNames)

	for _, name := range extraNames {
		item := PluginInfoResponse{
			Name:     name,
			Builtin:  true,
			Provides: []pluginhost.Capability{},
			Hooks:    []string{},
			Permissions: pluginhost.Permissions{
				Network: []string{},
				Secrets: []string{},
			},
			Health: healthMap[name],
		}
		if cfgDecl, ok := cfgByName[name]; ok {
			item.Source = redactURLCredentials(cfgDecl.Source)
			if !strings.HasPrefix(cfgDecl.Source, "builtin://") && !strings.HasPrefix(cfgDecl.Source, "builtin/") && cfgDecl.Source != "" {
				item.Builtin = false
			}
		}
		if lp, ok := lockByName[name]; ok {
			item.Builtin = false
			item.Version = lp.Version
			item.API = lp.API
			item.Source = redactURLCredentials(lp.Source)
			item.Commit = lp.Commit
			item.ImageDigest = lp.ImageDigest
			item.ManifestSHA256 = lp.ManifestSHA256
			item.Permissions = pluginhost.Permissions{
				Network:    nonNilStrings(lp.GrantedPermissions.Network),
				Secrets:    nonNilStrings(lp.GrantedPermissions.Secrets),
				Filesystem: lp.GrantedPermissions.Filesystem,
			}
		}
		result = append(result, item)
	}

	if result == nil {
		result = []PluginInfoResponse{}
	}
	writeJSON(w, http.StatusOK, PluginsResponse{Plugins: result})
}

func (s *Server) handleGetArtifact(w http.ResponseWriter, r *http.Request) {
	if _, ok := ActorFromContext(r.Context()); !ok {
		writeUnauthorized(w)
		return
	}
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}
	if strings.TrimSpace(s.artifactsDir) == "" {
		writeError(w, http.StatusServiceUnavailable, "artifacts directory not configured")
		return
	}

	runID := strings.TrimSpace(r.PathValue("id"))
	artifactID := strings.TrimSpace(r.PathValue("artifactId"))
	if runID == "" || artifactID == "" {
		writeError(w, http.StatusBadRequest, "run id and artifact id are required")
		return
	}

	art, err := s.store.GetArtifact(r.Context(), artifactID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "artifact not found")
			return
		}
		s.logger.Error("get artifact failed", "artifact_id", artifactID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load artifact")
		return
	}
	if art.RunID != runID {
		writeError(w, http.StatusNotFound, "artifact not found")
		return
	}

	s.serveArtifactFile(w, r, art)
}

// handleGetStepRawOutput returns the newest raw_output artifact for the step.
// ListArtifacts is chronological, so the last matching row is the latest attempt.
// A resumed step does not expose earlier attempts on this route.
func (s *Server) handleGetStepRawOutput(w http.ResponseWriter, r *http.Request) {
	if _, ok := ActorFromContext(r.Context()); !ok {
		writeUnauthorized(w)
		return
	}
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}
	if strings.TrimSpace(s.artifactsDir) == "" {
		writeError(w, http.StatusServiceUnavailable, "artifacts directory not configured")
		return
	}

	runID := strings.TrimSpace(r.PathValue("id"))
	stepID := strings.TrimSpace(r.PathValue("stepId"))
	if runID == "" || stepID == "" {
		writeError(w, http.StatusBadRequest, "run id and step id are required")
		return
	}

	arts, err := s.store.ListArtifacts(r.Context(), runID)
	if err != nil {
		s.logger.Error("list artifacts for step raw output failed", "run_id", runID, "step_id", stepID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load step artifacts")
		return
	}

	var matched *store.Artifact
	for i := range arts {
		if arts[i].StepID == stepID && arts[i].Kind == store.ArtifactKindRawOutput {
			cp := arts[i]
			matched = &cp
		}
	}
	if matched == nil {
		writeError(w, http.StatusNotFound, "raw output artifact not found for step")
		return
	}

	s.serveArtifactFile(w, r, matched)
}

func (s *Server) serveArtifactFile(w http.ResponseWriter, r *http.Request, art *store.Artifact) {
	resolved, statusCode, errMsg := resolveContainedArtifactPath(s.artifactsDir, art.ContentPath)
	if errMsg != "" {
		writeError(w, statusCode, errMsg)
		return
	}

	info, err := os.Stat(resolved)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "artifact file not found")
			return
		}
		s.logger.Error("stat artifact file failed", "artifact_id", art.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to access artifact file")
		return
	}
	if info.IsDir() {
		writeError(w, http.StatusForbidden, "artifact path must reference a file")
		return
	}

	f, err := os.Open(resolved)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "artifact file not found")
			return
		}
		s.logger.Error("open artifact file failed", "artifact_id", art.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to open artifact file")
		return
	}
	defer f.Close()

	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", safeArtifactContentType(resolved))
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	if dl := strings.TrimSpace(r.URL.Query().Get("download")); dl == "1" || strings.EqualFold(dl, "true") {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(resolved)))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}

func resolveContainedArtifactPath(artifactsDir, contentPath string) (string, int, string) {
	rawPath := strings.TrimSpace(contentPath)
	if rawPath == "" || strings.ContainsRune(rawPath, 0) {
		return "", http.StatusBadRequest, "invalid artifact path"
	}

	baseAbs, err := filepath.Abs(artifactsDir)
	if err != nil {
		return "", http.StatusInternalServerError, "failed to resolve artifacts directory"
	}
	baseReal, err := filepath.EvalSymlinks(baseAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", http.StatusNotFound, "artifacts directory does not exist"
		}
		return "", http.StatusInternalServerError, "failed to resolve artifacts directory"
	}

	var candidate string
	if filepath.IsAbs(rawPath) {
		candidate = filepath.Clean(rawPath)
		if !isStrictSubpath(baseAbs, candidate) && !isStrictSubpath(baseReal, candidate) {
			return "", http.StatusForbidden, "artifact path escapes artifacts directory"
		}
	} else {
		cleaned := filepath.Clean(rawPath)
		if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
			return "", http.StatusForbidden, "artifact path escapes artifacts directory"
		}
		candidate = filepath.Join(baseAbs, cleaned)
	}

	linfo, lerr := os.Lstat(candidate)
	if lerr != nil {
		if errors.Is(lerr, os.ErrNotExist) {
			return "", http.StatusNotFound, "artifact file not found"
		}
		return "", http.StatusForbidden, "artifact path is not accessible"
	}

	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		if linfo.Mode()&os.ModeSymlink != 0 {
			return "", http.StatusForbidden, "artifact symlink escapes artifacts directory"
		}
		if errors.Is(err, os.ErrNotExist) {
			return "", http.StatusNotFound, "artifact file not found"
		}
		return "", http.StatusForbidden, "artifact path cannot be resolved"
	}

	if !isStrictSubpath(baseReal, resolved) {
		return "", http.StatusForbidden, "artifact path escapes artifacts directory"
	}

	return resolved, 0, ""
}

func isStrictSubpath(baseDir, target string) bool {
	rel, err := filepath.Rel(baseDir, target)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func safeArtifactContentType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".markdown":
		return "text/markdown; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".txt", ".log", ".diff", ".patch", ".yaml", ".yml":
		return "text/plain; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}

func (s *Server) handleGetWidgets(w http.ResponseWriter, r *http.Request) {
	if _, ok := ActorFromContext(r.Context()); !ok {
		writeUnauthorized(w)
		return
	}

	panels := []WidgetPanel{}
	if finder, ok := s.plugins.(WidgetCapabilityFinder); ok && finder != nil {
		rangeParam := strings.TrimSpace(r.URL.Query().Get("range"))
		names := finder.PluginsWithCapability("widget")
		for _, pluginName := range names {
			callCtx, cancel := context.WithTimeout(r.Context(), widgetQueryTimeout)
			var res struct {
				Title string `json:"title"`
				Kind  string `json:"kind"`
				Data  any    `json:"data"`
			}
			err := s.plugins.Call(callCtx, pluginName, pluginhost.MethodWidgetQuery, map[string]any{
				"range": rangeParam,
			}, &res)
			cancel()

			if err != nil {
				panels = append(panels, WidgetPanel{
					Plugin: pluginName,
					Error:  err.Error(),
				})
				continue
			}
			panels = append(panels, WidgetPanel{
				Plugin: pluginName,
				Title:  res.Title,
				Kind:   res.Kind,
				Data:   res.Data,
			})
		}
	}

	writeJSON(w, http.StatusOK, WidgetsResponse{Widgets: panels})
}

func sanitizeConfig(cfg *config.Config) *config.Config {
	if cfg == nil {
		return nil
	}
	cp := *cfg
	cp.Verify.Custom = slices.Clone(cfg.Verify.Custom)
	cp.Crew.Planner.Tiers = slices.Clone(cfg.Crew.Planner.Tiers)
	cp.Crew.Coder.Tiers = slices.Clone(cfg.Crew.Coder.Tiers)
	cp.Crew.Reviewer.Tiers = slices.Clone(cfg.Crew.Reviewer.Tiers)
	cp.Crew.Release.Tiers = slices.Clone(cfg.Crew.Release.Tiers)
	cp.RiskPolicy.Paths = slices.Clone(cfg.RiskPolicy.Paths)
	cp.RiskPolicy.Labels = slices.Clone(cfg.RiskPolicy.Labels)
	cp.Preemption.CIProcessPatterns = slices.Clone(cfg.Preemption.CIProcessPatterns)
	cp.Preemption.CILockFiles = slices.Clone(cfg.Preemption.CILockFiles)
	cp.Chat.HarnessArgs = slices.Clone(cfg.Chat.HarnessArgs)
	if strings.Contains(strings.ToUpper(cp.Git.Signing.KeyEnv), "-----BEGIN") || strings.ContainsAny(cp.Git.Signing.KeyEnv, "\r\n") {
		cp.Git.Signing.KeyEnv = "[REDACTED]"
	}
	if strings.Contains(strings.ToUpper(cp.Git.Signing.KeyPath), "-----BEGIN") || strings.ContainsAny(cp.Git.Signing.KeyPath, "\r\n") {
		cp.Git.Signing.KeyPath = "[REDACTED]"
	}

	if cfg.Plugins != nil {
		cp.Plugins = make([]config.PluginDecl, len(cfg.Plugins))
		for i, pl := range cfg.Plugins {
			plCopy := pl
			plCopy.Source = redactURLCredentials(pl.Source)
			plCopy.Config = sanitizeMap(pl.Config)
			cp.Plugins[i] = plCopy
		}
	}
	return &cp
}

func sanitizeLockfile(lf *config.Lockfile) *config.Lockfile {
	if lf == nil {
		return nil
	}
	cp := *lf
	if lf.Plugins != nil {
		cp.Plugins = make([]config.LockedPlugin, len(lf.Plugins))
		for i, pl := range lf.Plugins {
			plCopy := pl
			plCopy.Source = redactURLCredentials(pl.Source)
			plCopy.GrantedPermissions.Network = nonNilStrings(pl.GrantedPermissions.Network)
			plCopy.GrantedPermissions.Secrets = nonNilStrings(pl.GrantedPermissions.Secrets)
			cp.Plugins[i] = plCopy
		}
	}
	return &cp
}

func sanitizeMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = sanitizeValue(k, v)
	}
	return out
}

func sanitizeValue(key string, val any) any {
	switch v := val.(type) {
	case map[string]any:
		return sanitizeMap(v)
	case map[string]string:
		out := make(map[string]string, len(v))
		for mk, mv := range v {
			if s, ok := sanitizeValue(mk, mv).(string); ok {
				out[mk] = s
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, elem := range v {
			out[i] = sanitizeValue(key, elem)
		}
		return out
	case []string:
		out := make([]string, len(v))
		for i, elem := range v {
			if s, ok := sanitizeValue(key, elem).(string); ok {
				out[i] = s
			}
		}
		return out
	case string:
		if isEnvVarRef(v) {
			return v
		}
		if isSensitiveKeyName(key) || looksLikeSecretValue(v) {
			if strings.TrimSpace(v) == "" {
				return v
			}
			return redactedPlaceholder
		}
		return redactURLCredentials(v)
	default:
		return v
	}
}

func isEnvVarRef(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "$") {
		return true
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "env:") {
		return true
	}
	return false
}

func isSensitiveKeyName(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return false
	}
	// Keys like "secrets" or "secret_names" listing env var names are handled cleanly when slices/refs,
	// while literal secret/token/password/api_key fields are redacted.
	for _, pat := range []string{"token", "secret", "password", "passwd", "api_key", "apikey", "private_key", "credential", "auth_header", "authorization", "bearer"} {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return false
}

func looksLikeSecretValue(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	for _, prefix := range []string{"ghp_", "gho_", "ghu_", "ghs_", "github_pat_", "sk-", "xoxb-", "xoxp-", "AKIA", "Bearer "} {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

func redactURLCredentials(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.Contains(trimmed, "://") || !strings.Contains(trimmed, "@") {
		return raw
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.User == nil {
		return raw
	}
	if _, hasPass := parsed.User.Password(); hasPass || parsed.User.Username() != "" {
		parsed.User = url.User(redactedPlaceholder)
		return parsed.String()
	}
	return raw
}

func nonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return slices.Clone(in)
}
