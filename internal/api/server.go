package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/ghauth"
	"github.com/Ali4mini/software-factory/internal/livelog"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/preemption"
	"github.com/Ali4mini/software-factory/internal/queue"
	"github.com/Ali4mini/software-factory/internal/statemachine"
	"github.com/Ali4mini/software-factory/internal/store"
)

const (
	defaultGitHubPlugin         = "github"
	defaultTriggerLabel         = "factory"
	defaultBranchPrefix         = "factory/"
	defaultOperatorRole         = "operator"
	maxSubmitBodyBytes          = 1 << 20 // 1 MiB
	healthCheckTimeout          = 5 * time.Second
	defaultSSEPollInterval      = 50 * time.Millisecond
	defaultSSEHeartbeatInterval = 15 * time.Second
)

// PluginClient abstracts the subset of *pluginhost.Host consumed by the HTTP API.
type PluginClient interface {
	Call(ctx context.Context, pluginName, method string, params, out any) error
	Health(ctx context.Context) map[string]pluginhost.HealthStatus
}

// RunEnqueuer abstracts the subset of *queue.Scheduler consumed by the HTTP API.
type RunEnqueuer interface {
	Enqueue(ctx context.Context, runID string) error
}

// QueueInspector abstracts read-only scheduler state consumed by /api/v1/capacity.
type QueueInspector interface {
	ActiveRunIDs() []string
	IsPaused() bool
}

// PreemptionStatusProvider abstracts host preemption snapshots consumed by /api/v1/capacity.
type PreemptionStatusProvider interface {
	Status() preemption.CapacityStatus
}

// VerifyGateInspector abstracts read-only heavy verify tier snapshots consumed by /api/v1/capacity and /api/v1/health.
type VerifyGateInspector interface {
	Status() statemachine.VerifyGateStatus
}

// Compile-time interface satisfaction checks.
var (
	_ PluginClient             = (*pluginhost.Host)(nil)
	_ RunEnqueuer              = (*queue.Scheduler)(nil)
	_ QueueInspector           = (*queue.Scheduler)(nil)
	_ PreemptionStatusProvider = (*preemption.Monitor)(nil)
	_ VerifyGateInspector      = (*statemachine.VerifyGate)(nil)
)

// Operator represents an authenticated API actor resolved from a Bearer token.
type Operator struct {
	ActorID string `json:"actor_id"`
	Role    string `json:"role"`
}

type operatorContextKey struct{}

// OperatorFromContext retrieves the authenticated Operator stored by RequireAuth,
// falling back to Principal attached by AuthMiddleware if needed.
func OperatorFromContext(ctx context.Context) (Operator, bool) {
	if op, ok := ctx.Value(operatorContextKey{}).(Operator); ok && strings.TrimSpace(op.ActorID) != "" {
		return op, true
	}
	if p, ok := ctx.Value(principalContextKey{}).(Principal); ok && strings.TrimSpace(p.ActorID) != "" {
		return Operator{ActorID: p.ActorID, Role: p.Role}, true
	}
	return Operator{}, false
}

// ServerDeps configures the dependencies for the core HTTP API Server.
type ServerDeps struct {
	Config               *config.Config
	ConfigPath           string
	Lockfile             *config.Lockfile
	ArtifactsDir         string
	Store                *store.Store
	Scheduler            RunEnqueuer
	VerifyGate           VerifyGateInspector
	Preemption           PreemptionStatusProvider
	Plugins              PluginClient
	Chat                 ChatService
	RetroRunner          RetroRunner
	RetroConfig          *config.RetroConfig
	SandboxChecker       SandboxStatusChecker
	SandboxBuilder       SandboxImageBuilder
	GitHubPlugin         string
	Auth                 *AuthConfig
	Operators            map[string]Operator
	OperatorsJSON        string
	GitHubOAuth          *GitHubOAuthConfig
	DefaultConcurrency   int
	OnKnobUpdated        func(key string, value int)
	Ports                *RuntimePorts
	OnConfigUpdated      func(updated *config.Config)
	Version              string
	Logger               *slog.Logger
	LookupEnv            func(string) (string, bool)
	SSEPollInterval      time.Duration
	SSEHeartbeatInterval time.Duration
	LiveLogs             *livelog.Hub
}

// Server serves the /api/v1 HTTP endpoints and provides clean route/middleware
// hooks for Phase 1–4 extensions (SSE, capacity, retro, full control plane).
type Server struct {
	cfgUpdateMu          sync.Mutex
	cfgMu                sync.RWMutex
	cfg                  *config.Config
	configPath           string
	lockfile             *config.Lockfile
	artifactsDir         string
	store                *store.Store
	scheduler            RunEnqueuer
	verifyGate           VerifyGateInspector
	preemption           PreemptionStatusProvider
	plugins              PluginClient
	chat                 ChatService
	retroRunner          RetroRunner
	retroConfig          *config.RetroConfig
	retroRunning         atomic.Bool
	sandboxChecker       SandboxStatusChecker
	sandboxBuilder       SandboxImageBuilder
	usageMu              sync.Mutex
	usageCache           SubscriptionUsageResponse
	usageCacheUntil      time.Time
	usageCacheValid      bool
	liveLogs             *livelog.Hub
	sandboxBuilding      atomic.Bool
	sandboxBuildMu       sync.Mutex
	sandboxBuildErr      string
	githubPlugin         string
	ports                *RuntimePorts
	version              string
	logger               *slog.Logger
	lookupEnv            func(string) (string, bool)
	auth                 *compiledAuth
	knobs                *KnobRegistry
	onKnobUpdated        func(key string, value int)
	onConfigUpdated      func(updated *config.Config)
	mux                  *http.ServeMux
	ssePollInterval      time.Duration
	sseHeartbeatInterval time.Duration
}

// SQLiteHealth reports the SQLite database liveness check result.
type SQLiteHealth struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// HealthCapacitySummary provides a compact two-tier concurrency snapshot in /api/v1/health.
type HealthCapacitySummary struct {
	AgentActive  int `json:"agent_active"`
	AgentLimit   int `json:"agent_limit"`
	VerifyActive int `json:"verify_active"`
	VerifyLimit  int `json:"verify_limit"`
	VerifyQueued int `json:"verify_queued"`
	WaitingSlot  int `json:"waiting_slot"`
	WaitingModel int `json:"waiting_model"`
}

// HealthResponse is returned by GET /api/v1/health.
type HealthResponse struct {
	OK           bool                               `json:"ok"`
	Status       string                             `json:"status"`
	Version      string                             `json:"version,omitempty"`
	SandboxMode  string                             `json:"sandbox_mode,omitempty"`
	SQLite       SQLiteHealth                       `json:"sqlite"`
	Plugins      map[string]pluginhost.HealthStatus `json:"plugins"`
	SandboxImage *SandboxImageStatus                `json:"sandbox_image,omitempty"`
	Capacity     *HealthCapacitySummary             `json:"capacity,omitempty"`
}

// SubmitRequest is the JSON request payload for POST /api/v1/submit.
type SubmitRequest struct {
	Title  string   `json:"title"`
	Body   string   `json:"body"`
	Labels []string `json:"labels,omitempty"`
}

// SubmitResponse is returned by POST /api/v1/submit on 201 Created.
type SubmitResponse struct {
	RunID       string `json:"run_id"`
	IssueNumber int    `json:"issue_number"`
	IssueURL    string `json:"issue_url"`
}

// ListRunsResponse is returned by GET /api/v1/runs.
type ListRunsResponse struct {
	Runs []store.Run `json:"runs"`
}

// RunDetailResponse is returned by GET /api/v1/runs/{id}.
type RunDetailResponse struct {
	Run         store.Run          `json:"run"`
	Steps       []store.Step       `json:"steps"`
	Artifacts   []store.Artifact   `json:"artifacts"`
	ToolCalls   []store.ToolCall   `json:"tool_calls"`
	LLMRequests []store.LLMRequest `json:"llm_requests"`
}

// RunToolCallsResponse is returned by GET /api/v1/runs/{id}/tool-calls.
type RunToolCallsResponse struct {
	RunID     string           `json:"run_id"`
	ToolCalls []store.ToolCall `json:"tool_calls"`
}

// RunLLMRequestsResponse is returned by GET /api/v1/runs/{id}/llm-requests.
type RunLLMRequestsResponse struct {
	RunID       string             `json:"run_id"`
	LLMRequests []store.LLMRequest `json:"llm_requests"`
}

// RunEventsResponse is returned by GET /api/v1/runs/{id}/events.
type RunEventsResponse struct {
	RunID  string        `json:"run_id"`
	Events []store.Event `json:"events"`
}

// ParseOperatorsJSON parses FACTORY_OPERATORS_JSON, supporting both:
//   - {"tok": "alireza"} (shorthand, role defaults to "operator")
//   - {"tok": {"actor_id": "alireza", "role": "operator"}} (Phase 4 role-aware form)
func ParseOperatorsJSON(raw string) (map[string]Operator, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]Operator{}, nil
	}

	var entries map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &entries); err != nil {
		return nil, fmt.Errorf("parse operators JSON: %w", err)
	}

	ops := make(map[string]Operator, len(entries))
	for tok, val := range entries {
		if strings.TrimSpace(tok) == "" {
			return nil, errors.New("parse operators JSON: token key must not be empty")
		}
		v := bytes.TrimSpace(val)
		if len(v) == 0 || bytes.Equal(v, []byte("null")) {
			return nil, fmt.Errorf("parse operators JSON: operator value for token must not be empty")
		}

		var actorStr string
		if err := json.Unmarshal(v, &actorStr); err == nil {
			actorStr = strings.TrimSpace(actorStr)
			if actorStr == "" {
				return nil, errors.New("parse operators JSON: actor_id must not be empty")
			}
			ops[tok] = Operator{
				ActorID: actorStr,
				Role:    defaultOperatorRole,
			}
			continue
		}

		var obj struct {
			ActorID string `json:"actor_id"`
			Role    string `json:"role"`
		}
		dec := json.NewDecoder(bytes.NewReader(v))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&obj); err != nil {
			return nil, fmt.Errorf("parse operators JSON: invalid operator entry: %w", err)
		}
		obj.ActorID = strings.TrimSpace(obj.ActorID)
		if obj.ActorID == "" {
			return nil, errors.New("parse operators JSON: actor_id must not be empty")
		}
		obj.Role = strings.TrimSpace(obj.Role)
		if obj.Role == "" {
			obj.Role = defaultOperatorRole
		}
		ops[tok] = Operator{
			ActorID: obj.ActorID,
			Role:    obj.Role,
		}
	}

	return ops, nil
}

// NewServer constructs a core HTTP API Server with Phase 0 routes registered.
func NewServer(deps ServerDeps) *Server {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}

	ghPlugin := strings.TrimSpace(deps.GitHubPlugin)
	ghPlugin = strings.TrimPrefix(ghPlugin, "builtin://")
	ghPlugin = strings.TrimPrefix(ghPlugin, "builtin/")
	if ghPlugin == "" {
		ghPlugin = defaultGitHubPlugin
	}

	authCfg := AuthConfig{
		Operators:     deps.Operators,
		OperatorsJSON: deps.OperatorsJSON,
		GitHubOAuth:   deps.GitHubOAuth,
		Logger:        logger,
	}
	if deps.Auth != nil {
		authCfg = *deps.Auth
		if authCfg.Logger == nil {
			authCfg.Logger = logger
		}
		if authCfg.Operators == nil && deps.Operators != nil {
			authCfg.Operators = deps.Operators
		}
		if strings.TrimSpace(authCfg.OperatorsJSON) == "" && strings.TrimSpace(deps.OperatorsJSON) != "" {
			authCfg.OperatorsJSON = deps.OperatorsJSON
		}
		if authCfg.GitHubOAuth == nil && deps.GitHubOAuth != nil {
			authCfg.GitHubOAuth = deps.GitHubOAuth
		}
	}
	if authCfg.Operators == nil && strings.TrimSpace(authCfg.OperatorsJSON) == "" {
		if envJSON := strings.TrimSpace(os.Getenv("FACTORY_OPERATORS_JSON")); envJSON != "" {
			authCfg.OperatorsJSON = envJSON
		}
	}
	if authCfg.GitHubOAuth == nil {
		authCfg.GitHubOAuth = loadGitHubOAuthFromEnv()
	}
	if len(authCfg.SessionSecret) == 0 {
		if envSecret := strings.TrimSpace(os.Getenv("FACTORY_SESSION_SECRET")); envSecret != "" {
			authCfg.SessionSecret = []byte(envSecret)
		} else if envSecret := strings.TrimSpace(os.Getenv("FACTORY_GITHUB_OAUTH_SESSION_SECRET")); envSecret != "" {
			authCfg.SessionSecret = []byte(envSecret)
		}
	}
	if deps.Store != nil {
		authCfg.EnableSession = true
	}
	compiledAuth := compileAuthConfig(authCfg)

	initialConcurrency := deps.DefaultConcurrency
	if initialConcurrency <= 0 {
		if cp, ok := deps.Scheduler.(interface{ Concurrency() int }); ok && cp != nil {
			initialConcurrency = cp.Concurrency()
		}
	}
	knobReg := NewDefaultKnobRegistry(deps.Config, initialConcurrency)

	ssePoll := deps.SSEPollInterval
	if ssePoll <= 0 {
		ssePoll = defaultSSEPollInterval
	}
	sseHeartbeat := deps.SSEHeartbeatInterval
	if sseHeartbeat <= 0 {
		sseHeartbeat = defaultSSEHeartbeatInterval
	}

	runtimePorts := deps.Ports
	if runtimePorts == nil {
		runtimePorts = ResolveRuntimePorts(os.Getenv, "")
	} else {
		cp := *runtimePorts
		runtimePorts = &cp
	}

	s := &Server{
		cfg:                  deps.Config.Clone(),
		configPath:           strings.TrimSpace(deps.ConfigPath),
		lockfile:             deps.Lockfile,
		artifactsDir:         strings.TrimSpace(deps.ArtifactsDir),
		store:                deps.Store,
		scheduler:            deps.Scheduler,
		verifyGate:           deps.VerifyGate,
		preemption:           deps.Preemption,
		plugins:              deps.Plugins,
		chat:                 deps.Chat,
		retroRunner:          deps.RetroRunner,
		retroConfig:          deps.RetroConfig,
		sandboxChecker:       deps.SandboxChecker,
		sandboxBuilder:       deps.SandboxBuilder,
		githubPlugin:         ghPlugin,
		ports:                runtimePorts,
		version:              strings.TrimSpace(deps.Version),
		logger:               logger,
		lookupEnv:            deps.LookupEnv,
		auth:                 compiledAuth,
		knobs:                knobReg,
		onKnobUpdated:        deps.OnKnobUpdated,
		onConfigUpdated:      deps.OnConfigUpdated,
		mux:                  http.NewServeMux(),
		ssePollInterval:      ssePoll,
		sseHeartbeatInterval: sseHeartbeat,
		liveLogs:             deps.LiveLogs,
	}
	s.registerPhase0Routes()
	s.registerPhase1Routes()
	s.registerPhase3Routes()
	s.registerPhase4Routes()
	s.registerChatRoutes()
	return s
}

func (s *Server) registerPhase0Routes() {
	s.mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/v1/github/check", s.handleGitHubCheck)
	s.mux.HandleFunc("GET /api/v1/github/labels/check", s.handleGitHubLabelsCheck)
	s.mux.HandleFunc("POST /api/v1/github/labels/create", s.handleGitHubLabelsCreate)
	s.mux.Handle("POST /api/v1/submit", s.RequireAuth(http.HandlerFunc(s.handleSubmit)))
	s.mux.Handle("GET /api/v1/runs", s.RequireAuth(http.HandlerFunc(s.handleListRuns)))
	s.mux.Handle("GET /api/v1/runs/{id}", s.RequireAuth(http.HandlerFunc(s.handleGetRun)))
	s.mux.Handle("GET /api/v1/runs/{id}/events", s.RequireAuth(http.HandlerFunc(s.handleListRunEvents)))
	s.mux.Handle("GET /api/v1/runs/{id}/tool-calls", s.RequireAuth(http.HandlerFunc(s.handleListRunToolCalls)))
	s.mux.Handle("GET /api/v1/runs/{id}/llm-requests", s.RequireAuth(http.HandlerFunc(s.handleListRunLLMRequests)))
	s.mux.Handle("GET /api/v1/runs/{id}/live", s.RequireAuth(http.HandlerFunc(s.handleRunLive)))
}

func (s *Server) registerPhase1Routes() {
	s.mux.Handle("GET /api/v1/events/stream", s.RequireAuth(http.HandlerFunc(s.handleEventsStream)))
	s.mux.Handle("GET /api/v1/capacity", s.RequireAuth(http.HandlerFunc(s.handleCapacity)))
}

func (s *Server) registerPhase3Routes() {
	s.mux.Handle("GET /api/v1/retro", s.RequireAuth(http.HandlerFunc(s.handleGetRetro)))
	s.mux.Handle("POST /api/v1/retro/run", s.RequireAuth(RequireRole(RoleOperator)(http.HandlerFunc(s.handlePostRetroRun))))
}

func (s *Server) registerPhase4Routes() {
	s.mux.Handle("GET /api/v1/me", s.RequireAuth(http.HandlerFunc(s.handleMe)))
	s.mux.Handle("GET /api/v1/knobs", s.RequireAuth(http.HandlerFunc(s.handleListKnobs)))
	s.mux.Handle("PATCH /api/v1/knobs/{key}", s.RequireAuth(RequireRole(RoleOperator)(http.HandlerFunc(s.handlePatchKnob))))
	s.mux.Handle("GET /api/v1/capabilities", s.RequireAuth(http.HandlerFunc(s.handleCapabilities)))
	s.mux.Handle("GET /api/v1/subscription-usage", s.RequireAuth(http.HandlerFunc(s.handleSubscriptionUsage)))
	s.registerControlPlaneRoutes()
	if s.auth != nil && s.auth.githubOAuthEnabled() {
		s.mux.HandleFunc("GET /api/v1/auth/github/login", s.handleGitHubLogin)
		s.mux.HandleFunc("GET /api/v1/auth/github/callback", s.handleGitHubCallback)
	}
	if s.auth != nil && s.auth.sessionEnabled() {
		s.mux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	}
	s.registerWebAuthnRoutes()
}

// Handle registers an additional route on the server mux (extension hook for Phases 1–4).
func (s *Server) Handle(pattern string, h http.Handler) {
	s.mux.Handle(pattern, h)
}

// HandleFunc registers an additional handler function on the server mux.
func (s *Server) HandleFunc(pattern string, fn http.HandlerFunc) {
	s.mux.HandleFunc(pattern, fn)
}

// Handler returns the root http.Handler serving all registered routes.
func (s *Server) Handler() http.Handler {
	return s.mux
}

// RequireAuth enforces Bearer token or GitHub OAuth session cookie authentication,
// rejecting missing or invalid credentials with 401 Unauthorized.
func (s *Server) RequireAuth(next http.Handler) http.Handler {
	if s.auth == nil {
		return AuthMiddleware(AuthConfig{Logger: s.logger})(next)
	}
	return s.auth.middleware()(next)
}

func extractBearerToken(header string) (string, bool) {
	trimmed := strings.TrimSpace(header)
	if len(trimmed) < 7 {
		return "", false
	}
	if !strings.EqualFold(trimmed[:7], "Bearer ") {
		return "", false
	}
	tok := strings.TrimSpace(trimmed[7:])
	if tok == "" {
		return "", false
	}
	return tok, true
}

func writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeError(w, http.StatusUnauthorized, "unauthorized")
}

func (s *Server) handleGitHubCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	repo := ""
	if s.cfg != nil {
		repo = s.cfg.Project.Repo
	}
	res := ghauth.CheckRepoAccess(ctx, ghauth.ResolveToken(), repo, "")
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) requiredRepoLabels() []string {
	if s.cfg == nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	add := func(l string) {
		l = strings.TrimSpace(l)
		if l != "" && !seen[strings.ToLower(l)] {
			seen[strings.ToLower(l)] = true
			out = append(out, l)
		}
	}
	add(s.cfg.Project.TriggerLabel)
	add(s.cfg.Project.WaitingLabel)
	add(s.cfg.Project.RiskyLabel)
	for _, l := range s.cfg.RiskPolicy.Labels {
		add(l)
	}
	return out
}

func (s *Server) handleGitHubLabelsCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	repo := ""
	if s.cfg != nil {
		repo = s.cfg.Project.Repo
	}
	res := ghauth.CheckRepoLabels(ctx, ghauth.ResolveToken(), repo, "", s.requiredRepoLabels())
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGitHubLabelsCreate(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	repo := ""
	if s.cfg != nil {
		repo = s.cfg.Project.Repo
	}
	tok := ghauth.ResolveToken()
	required := s.requiredRepoLabels()
	check := ghauth.CheckRepoLabels(ctx, tok, repo, "", required)
	if len(check.Missing) > 0 {
		specs := make([]ghauth.LabelSpec, 0, len(check.Missing))
		for _, name := range check.Missing {
			specs = append(specs, ghauth.LabelSpec{
				Name:        name,
				Color:       "1D76DB",
				Description: "Managed by software-factory",
			})
		}
		if err := ghauth.CreateRepoLabels(ctx, tok, repo, "", specs); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
	}
	updated := ghauth.CheckRepoLabels(ctx, tok, repo, "", required)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), healthCheckTimeout)
	defer cancel()

	sqlHealth := SQLiteHealth{OK: true}
	if s.store == nil || s.store.DB() == nil {
		sqlHealth.OK = false
		sqlHealth.Error = "store not initialized"
	} else if err := s.store.DB().PingContext(ctx); err != nil {
		sqlHealth.OK = false
		sqlHealth.Error = err.Error()
	}

	pluginHealth := make(map[string]pluginhost.HealthStatus)
	allPluginsOK := true
	if s.plugins != nil {
		pluginHealth = s.plugins.Health(ctx)
		for _, status := range pluginHealth {
			if !status.OK {
				allPluginsOK = false
			}
		}
	}

	overallOK := sqlHealth.OK && allPluginsOK
	statusText := "ok"
	httpCode := http.StatusOK
	if !overallOK {
		statusText = "degraded"
		httpCode = http.StatusServiceUnavailable
	}

	var capSummary *HealthCapacitySummary
	if s.scheduler != nil || s.verifyGate != nil {
		snap := s.collectCapacitySnapshot(ctx)
		capSummary = &HealthCapacitySummary{
			AgentActive:  snap.AgentActive,
			AgentLimit:   snap.AgentLimit,
			VerifyActive: snap.VerifyActive,
			VerifyLimit:  snap.VerifyLimit,
			VerifyQueued: snap.VerifyQueued,
			WaitingSlot:  snap.WaitingSlot,
			WaitingModel: snap.WaitingModel,
		}
	}

	sandboxMode := "container"
	if cfg := s.currentConfig(); cfg != nil {
		sandboxMode = cfg.Sandbox.EffectiveMode()
	}

	writeJSON(w, httpCode, HealthResponse{
		OK:           overallOK,
		Status:       statusText,
		Version:      s.version,
		SandboxMode:  sandboxMode,
		SQLite:       sqlHealth,
		Plugins:      pluginHealth,
		SandboxImage: s.currentSandboxImageStatus(ctx),
		Capacity:     capSummary,
	})
}

func (s *Server) handleSubmit(w http.ResponseWriter, r *http.Request) {
	op, ok := OperatorFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}
	if s.store == nil || s.plugins == nil {
		writeError(w, http.StatusServiceUnavailable, "server dependencies not initialized")
		return
	}
	if s.sandboxChecker != nil {
		sbCtx, sbCancel := context.WithTimeout(r.Context(), healthCheckTimeout)
		sbStatus := s.currentSandboxImageStatus(sbCtx)
		sbCancel()
		if sbStatus != nil && !sbStatus.Ready {
			msg := "sandbox image not built"
			if !sbStatus.Configured {
				msg = "sandbox image not configured"
			}
			if sbStatus.Reason != "" {
				msg = fmt.Sprintf("%s: %s", msg, sbStatus.Reason)
			}
			writeError(w, http.StatusConflict, msg)
			return
		}
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxSubmitBodyBytes)
	var req SubmitRequest
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid request body: %v", err))
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, "request body must contain a single JSON object")
		return
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		writeError(w, http.StatusBadRequest, "title is required")
		return
	}

	repo := ""
	triggerLabel := defaultTriggerLabel
	branchPrefix := defaultBranchPrefix
	if cfg := s.currentConfig(); cfg != nil {
		repo = strings.TrimSpace(cfg.Project.Repo)
		if tl := strings.TrimSpace(cfg.Project.TriggerLabel); tl != "" {
			triggerLabel = tl
		}
		if bp := strings.TrimSpace(cfg.Project.BranchPrefix); bp != "" {
			branchPrefix = bp
		}
	}

	labels := ensureLabel(req.Labels, triggerLabel)

	var created statemachine.CreateIssueResult
	if err := s.plugins.Call(r.Context(), s.githubPlugin, pluginhost.MethodSourceCreateIssue, statemachine.CreateIssueParams{
		Repo:   repo,
		Title:  title,
		Body:   req.Body,
		Labels: labels,
	}, &created); err != nil {
		s.logger.Error("submit failed to create backing GitHub issue", "actor_id", op.ActorID, "error", err)
		writeError(w, http.StatusBadGateway, fmt.Sprintf("create backing GitHub issue: %v", err))
		return
	}
	if created.IssueNumber <= 0 {
		writeError(w, http.StatusBadGateway, "github plugin returned invalid issue number")
		return
	}

	runID := newRunID()
	now := time.Now().UTC()
	run := store.Run{
		ID:          runID,
		IssueNumber: created.IssueNumber,
		IssueTitle:  title,
		IssueURL:    created.URL,
		Branch:      fmt.Sprintf("%sissue-%d", branchPrefix, created.IssueNumber),
		Status:      "queued",
		CurrentStep: "spec",
		RiskLevel:   "low",
		RiskReasons: []string{},
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	if err := s.store.CreateRun(r.Context(), run); err != nil {
		if errors.Is(err, store.ErrDuplicateIssue) {
			writeError(w, http.StatusConflict, fmt.Sprintf("run for issue #%d already exists", created.IssueNumber))
			return
		}
		s.logger.Error("submit failed to persist run", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("persist run: %v", err))
		return
	}

	actorType := ActorTypeHuman
	if p, hasP := ActorFromContext(r.Context()); hasP && p.ActorType != "" {
		actorType = p.ActorType
	}
	submittedPayload := mustJSON(map[string]any{
		"issue_number": created.IssueNumber,
		"issue_title":  title,
		"issue_url":    created.URL,
		"issue_body":   req.Body,
		"issue_labels": labels,
		"actor_role":   op.Role,
	})
	if _, err := s.store.AppendEvent(r.Context(), store.Event{
		RunID:       runID,
		EventType:   "run_submitted",
		ActorType:   actorType,
		ActorID:     op.ActorID,
		PayloadJSON: submittedPayload,
		CreatedAt:   now,
	}); err != nil {
		s.logger.Warn("failed to append run_submitted event", "run_id", runID, "error", err)
	}

	// Also emit issue_triggered so statemachine.Engine.loadRunContext picks up issue_body and issue_labels.
	if _, err := s.store.AppendEvent(r.Context(), store.Event{
		RunID:       runID,
		EventType:   "issue_triggered",
		ActorType:   actorType,
		ActorID:     op.ActorID,
		PayloadJSON: mustJSON(map[string]any{"source": "api", "issue_body": req.Body, "issue_labels": labels}),
		CreatedAt:   now,
	}); err != nil {
		s.logger.Warn("failed to append issue_triggered event", "run_id", runID, "error", err)
	}

	if s.scheduler != nil {
		if err := s.scheduler.Enqueue(r.Context(), runID); err != nil {
			s.logger.Error("submit failed to enqueue run", "run_id", runID, "error", err)
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("enqueue run: %v", err))
			return
		}
	}

	writeJSON(w, http.StatusCreated, SubmitResponse{
		RunID:       runID,
		IssueNumber: created.IssueNumber,
		IssueURL:    created.URL,
	})
}

func (s *Server) handleListRuns(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}

	q := r.URL.Query()
	filter := store.RunFilter{
		Status:    strings.TrimSpace(q.Get("status")),
		RiskLevel: strings.TrimSpace(q.Get("risk_level")),
	}
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "limit must be a non-negative integer")
			return
		}
		filter.Limit = n
	}
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		n, err := strconv.Atoi(rawOffset)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "offset must be a non-negative integer")
			return
		}
		filter.Offset = n
	}

	runs, err := s.store.ListRuns(r.Context(), filter)
	if err != nil {
		s.logger.Error("list runs failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list runs")
		return
	}
	if runs == nil {
		runs = []store.Run{}
	}

	writeJSON(w, http.StatusOK, ListRunsResponse{Runs: runs})
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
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
		s.logger.Error("get run failed", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load run")
		return
	}

	steps, err := s.store.ListSteps(r.Context(), runID)
	if err != nil {
		s.logger.Error("list steps failed", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load run steps")
		return
	}
	if steps == nil {
		steps = []store.Step{}
	}

	artifacts, err := s.store.ListArtifacts(r.Context(), runID)
	if err != nil {
		s.logger.Error("list artifacts failed", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load run artifacts")
		return
	}
	if artifacts == nil {
		artifacts = []store.Artifact{}
	}

	toolCalls, err := s.store.ListToolCalls(r.Context(), runID, 0)
	if err != nil {
		s.logger.Error("list tool calls failed", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load run tool calls")
		return
	}
	if toolCalls == nil {
		toolCalls = []store.ToolCall{}
	}

	llmReqs, err := s.store.ListLLMRequests(r.Context(), runID, 0)
	if err != nil {
		s.logger.Error("list llm requests failed", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load run llm requests")
		return
	}
	if llmReqs == nil {
		llmReqs = []store.LLMRequest{}
	}

	writeJSON(w, http.StatusOK, RunDetailResponse{
		Run:         *run,
		Steps:       steps,
		Artifacts:   artifacts,
		ToolCalls:   toolCalls,
		LLMRequests: llmReqs,
	})
}

func (s *Server) handleListRunToolCalls(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}
	runID := strings.TrimSpace(r.PathValue("id"))
	if runID == "" {
		writeError(w, http.StatusBadRequest, "run id is required")
		return
	}
	if _, err := s.store.GetRun(r.Context(), runID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "run not found")
			return
		}
		s.logger.Error("get run failed", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load run")
		return
	}
	calls, err := s.store.ListToolCalls(r.Context(), runID, 0)
	if err != nil {
		s.logger.Error("list tool calls failed", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list tool calls")
		return
	}
	if calls == nil {
		calls = []store.ToolCall{}
	}
	writeJSON(w, http.StatusOK, RunToolCallsResponse{
		RunID:     runID,
		ToolCalls: calls,
	})
}

func (s *Server) handleListRunLLMRequests(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}
	runID := strings.TrimSpace(r.PathValue("id"))
	if runID == "" {
		writeError(w, http.StatusBadRequest, "run id is required")
		return
	}
	if _, err := s.store.GetRun(r.Context(), runID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "run not found")
			return
		}
		s.logger.Error("get run failed", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load run")
		return
	}
	reqs, err := s.store.ListLLMRequests(r.Context(), runID, 0)
	if err != nil {
		s.logger.Error("list llm requests failed", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list llm requests")
		return
	}
	if reqs == nil {
		reqs = []store.LLMRequest{}
	}
	writeJSON(w, http.StatusOK, RunLLMRequestsResponse{
		RunID:       runID,
		LLMRequests: reqs,
	})
}

func (s *Server) handleListRunEvents(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}

	runID := strings.TrimSpace(r.PathValue("id"))
	if runID == "" {
		writeError(w, http.StatusBadRequest, "run id is required")
		return
	}

	if _, err := s.store.GetRun(r.Context(), runID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "run not found")
			return
		}
		s.logger.Error("get run for events failed", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load run")
		return
	}

	var afterID int64
	if rawAfter := strings.TrimSpace(r.URL.Query().Get("after_id")); rawAfter != "" {
		n, err := strconv.ParseInt(rawAfter, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "after_id must be a non-negative integer")
			return
		}
		afterID = n
	}

	events, err := s.store.ListEvents(r.Context(), runID, afterID)
	if err != nil {
		s.logger.Error("list run events failed", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list run events")
		return
	}
	if events == nil {
		events = []store.Event{}
	}

	writeJSON(w, http.StatusOK, RunEventsResponse{
		RunID:  runID,
		Events: events,
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func ensureLabel(labels []string, required string) []string {
	out := make([]string, 0, len(labels)+1)
	seen := make(map[string]struct{}, len(labels)+1)
	for _, raw := range labels {
		l := strings.TrimSpace(raw)
		if l == "" {
			continue
		}
		if _, ok := seen[l]; ok {
			continue
		}
		seen[l] = struct{}{}
		out = append(out, l)
	}
	if req := strings.TrimSpace(required); req != "" {
		if _, ok := seen[req]; !ok {
			out = append(out, req)
		}
	}
	return out
}

func newRunID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("run-%d", time.Now().UTC().UnixNano())
	}
	return "run-" + hex.EncodeToString(b[:])
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}
