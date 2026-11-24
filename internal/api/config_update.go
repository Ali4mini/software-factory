package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/store"
)

const (
	maxConfigUpdateBodyBytes = 256 * 1024
	riskPolicyImmutableMsg   = "risk_policy cannot be modified via API; edit factory.yaml directly on the host"
)

func (s *Server) currentConfig() *config.Config {
	s.cfgMu.RLock()
	cfg := s.cfg
	s.cfgMu.RUnlock()
	return cfg
}

// flexDuration unmarshals a Go time.Duration from either a duration string (e.g. "30m", "10s")
// or an integer nanosecond count (matching Go's encoding/json default for time.Duration).
type flexDuration struct {
	Duration time.Duration
	Set      bool
}

func (d *flexDuration) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return fmt.Errorf("duration must not be null")
	}
	if trimmed[0] == '"' {
		var raw string
		if err := json.Unmarshal(trimmed, &raw); err != nil {
			return fmt.Errorf("invalid duration string: %w", err)
		}
		parsed, err := time.ParseDuration(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("invalid duration %q: %w", raw, err)
		}
		d.Duration = parsed
		d.Set = true
		return nil
	}
	var ns int64
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&ns); err != nil {
		return fmt.Errorf("duration must be a Go duration string (e.g. \"30m\") or integer nanoseconds")
	}
	d.Duration = time.Duration(ns)
	d.Set = true
	return nil
}

type sandboxConfigJSON struct {
	DevcontainerDir string       `json:"devcontainer_dir"`
	Image           string       `json:"image,omitempty"`
	CPULimit        string       `json:"cpu_limit"`
	MemoryLimit     string       `json:"memory_limit"`
	IOWeight        int          `json:"io_weight"`
	WorkDir         string       `json:"work_dir"`
	StepTimeout     flexDuration `json:"step_timeout"`
	OAuthMountPath  string       `json:"oauth_mount_path,omitempty"`
}

func (sc sandboxConfigJSON) toConfig() config.SandboxConfig {
	return config.SandboxConfig{
		DevcontainerDir: sc.DevcontainerDir,
		Image:           sc.Image,
		CPULimit:        sc.CPULimit,
		MemoryLimit:     sc.MemoryLimit,
		IOWeight:        sc.IOWeight,
		WorkDir:         sc.WorkDir,
		StepTimeout:     sc.StepTimeout.Duration,
		OAuthMountPath:  sc.OAuthMountPath,
	}
}

type preemptionConfigJSON struct {
	Enabled           bool         `json:"enabled"`
	PollInterval      flexDuration `json:"poll_interval"`
	MaxLoadAvgRatio   float64      `json:"max_load_avg_ratio"`
	MinFreeMemMB      int          `json:"min_free_mem_mb"`
	CIProcessPatterns []string     `json:"ci_process_patterns"`
	CILockFiles       []string     `json:"ci_lock_files"`
}

func (pc preemptionConfigJSON) toConfig() config.PreemptionConfig {
	return config.PreemptionConfig{
		Enabled:           pc.Enabled,
		PollInterval:      pc.PollInterval.Duration,
		MaxLoadAvgRatio:   pc.MaxLoadAvgRatio,
		MinFreeMemMB:      pc.MinFreeMemMB,
		CIProcessPatterns: slices.Clone(pc.CIProcessPatterns),
		CILockFiles:       slices.Clone(pc.CILockFiles),
	}
}

type configUpdatePayload struct {
	APIVersion *string               `json:"api_version,omitempty"`
	Project    *config.ProjectConfig `json:"project,omitempty"`
	Sandbox    *sandboxConfigJSON    `json:"sandbox,omitempty"`
	Verify     *config.VerifyConfig  `json:"verify,omitempty"`
	Crew       *config.CrewConfig    `json:"crew,omitempty"`
	RiskPolicy json.RawMessage       `json:"risk_policy,omitempty"`
	Retro      *config.RetroConfig   `json:"retro,omitempty"`
	Preemption *preemptionConfigJSON `json:"preemption,omitempty"`
	Plugins    *[]config.PluginDecl  `json:"plugins,omitempty"`
}

func (s *Server) handlePutConfig(w http.ResponseWriter, r *http.Request) {
	p, ok := ActorFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}

	if r.Body == nil {
		writeError(w, http.StatusBadRequest, "request body is required")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxConfigUpdateBodyBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("read request body: %v", err))
		return
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		writeError(w, http.StatusBadRequest, "request body is required")
		return
	}

	var req configUpdatePayload
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid config payload: %v", err))
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, "request body must contain a single JSON object")
		return
	}

	s.cfgMu.Lock()
	if s.cfg == nil {
		s.cfgMu.Unlock()
		writeError(w, http.StatusServiceUnavailable, "active configuration not initialized")
		return
	}
	if s.configPath == "" {
		s.cfgMu.Unlock()
		writeError(w, http.StatusServiceUnavailable, "config file path not configured; configuration is read-only")
		return
	}

	oldCfg := s.cfg.Clone()

	// HARD EXCEPTION: risk_policy is strictly immutable via the control-plane API.
	if len(bytes.TrimSpace(req.RiskPolicy)) > 0 {
		if err := validateUnchangedRiskPolicy(req.RiskPolicy, oldCfg.RiskPolicy); err != nil {
			s.cfgMu.Unlock()
			writeError(w, http.StatusForbidden, riskPolicyImmutableMsg)
			return
		}
	}

	candidate := oldCfg.Clone()
	if req.APIVersion != nil {
		candidate.APIVersion = *req.APIVersion
	}
	if req.Project != nil {
		candidate.Project = *req.Project
	}
	if req.Sandbox != nil {
		candidate.Sandbox = req.Sandbox.toConfig()
	}
	if req.Verify != nil {
		v := *req.Verify
		v.Custom = slices.Clone(req.Verify.Custom)
		candidate.Verify = v
	}
	if req.Crew != nil {
		c := *req.Crew
		c.Planner.Tiers = slices.Clone(req.Crew.Planner.Tiers)
		c.Coder.Tiers = slices.Clone(req.Crew.Coder.Tiers)
		c.Reviewer.Tiers = slices.Clone(req.Crew.Reviewer.Tiers)
		c.Release.Tiers = slices.Clone(req.Crew.Release.Tiers)
		candidate.Crew = c
	}
	// Never overwrite candidate.RiskPolicy from incoming payload.
	candidate.RiskPolicy = oldCfg.Clone().RiskPolicy
	if req.Retro != nil {
		candidate.Retro = *req.Retro
	}
	if req.Preemption != nil {
		candidate.Preemption = req.Preemption.toConfig()
	}
	if req.Plugins != nil {
		candidate.Plugins = mergePluginDecls(oldCfg.Plugins, *req.Plugins)
	}

	if err := candidate.Validate(); err != nil {
		s.cfgMu.Unlock()
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid config: %v", err))
		return
	}

	changedSections, changes := diffSanitizedConfigs(oldCfg, candidate)
	restartRequired := computeRestartRequired(oldCfg, candidate)

	if err := config.Write(s.configPath, candidate); err != nil {
		s.cfgMu.Unlock()
		s.logger.Error("persist factory.yaml failed", "path", s.configPath, "actor_id", p.ActorID, "error", err)
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("persist config: %v", err))
		return
	}

	s.cfg = candidate
	callback := s.onConfigUpdated
	callbackCfg := candidate.Clone()
	s.cfgMu.Unlock()

	if callback != nil {
		callback(callbackCfg)
	}

	if s.store != nil {
		if _, err := s.store.AppendEvent(r.Context(), store.Event{
			EventType: "config_updated",
			ActorType: p.ActorType,
			ActorID:   p.ActorID,
			PayloadJSON: mustJSON(map[string]any{
				"sections":         changedSections,
				"changes":          changes,
				"restart_required": restartRequired,
			}),
			CreatedAt: time.Now().UTC(),
		}); err != nil {
			s.logger.Warn("failed to append config_updated event", "actor_id", p.ActorID, "error", err)
		}
	}

	writeJSON(w, http.StatusOK, ConfigResponse{
		ReadOnly:        false,
		Editable:        true,
		Config:          sanitizeConfig(candidate),
		Lock:            sanitizeLockfile(s.lockfile),
		ChangedSections: changedSections,
		RestartRequired: restartRequired,
	})
}

func validateUnchangedRiskPolicy(raw json.RawMessage, current config.RiskPolicy) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return fmt.Errorf("risk_policy cannot be null")
	}
	var incoming config.RiskPolicy
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&incoming); err != nil {
		return fmt.Errorf("invalid risk_policy: %w", err)
	}
	if !riskPoliciesEqual(current, incoming) {
		return fmt.Errorf("risk_policy modified")
	}
	return nil
}

func riskPoliciesEqual(a, b config.RiskPolicy) bool {
	if a.MaxFilesChanged != b.MaxFilesChanged ||
		a.MaxLinesChanged != b.MaxLinesChanged ||
		a.HonorAgentRiskFlag != b.HonorAgentRiskFlag {
		return false
	}
	return stringSlicesEqual(a.Paths, b.Paths) && stringSlicesEqual(a.Labels, b.Labels)
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// mergePluginDecls preserves original secrets/credentials on disk when the UI
// round-trips sanitized "[REDACTED]" placeholders from GET /api/v1/config.
func mergePluginDecls(existing, incoming []config.PluginDecl) []config.PluginDecl {
	existingByName := make(map[string]config.PluginDecl, len(existing))
	for _, pl := range existing {
		existingByName[pl.Name] = pl
	}
	out := make([]config.PluginDecl, len(incoming))
	for i, pl := range incoming {
		merged := config.PluginDecl{
			Name:   pl.Name,
			Source: pl.Source,
		}
		orig, hasOrig := existingByName[pl.Name]
		if hasOrig && orig.Source != pl.Source && redactURLCredentials(orig.Source) == pl.Source {
			merged.Source = orig.Source
		}
		if pl.Config != nil {
			var origCfg map[string]any
			if hasOrig {
				origCfg = orig.Config
			}
			merged.Config = restoreRedactedMap(origCfg, pl.Config)
		}
		out[i] = merged
	}
	return out
}

func restoreRedactedMap(orig, incoming map[string]any) map[string]any {
	if incoming == nil {
		return nil
	}
	out := make(map[string]any, len(incoming))
	for k, v := range incoming {
		var origVal any
		var hasOrig bool
		if orig != nil {
			origVal, hasOrig = orig[k]
		}
		out[k] = restoreRedactedValue(origVal, hasOrig, v)
	}
	return out
}

func restoreRedactedValue(orig any, hasOrig bool, incoming any) any {
	switch v := incoming.(type) {
	case string:
		if v == redactedPlaceholder && hasOrig {
			return orig
		}
		return v
	case map[string]any:
		origMap, _ := orig.(map[string]any)
		return restoreRedactedMap(origMap, v)
	case []any:
		origSlice, _ := orig.([]any)
		out := make([]any, len(v))
		for i, elem := range v {
			var oe any
			hasOE := i < len(origSlice)
			if hasOE {
				oe = origSlice[i]
			}
			out[i] = restoreRedactedValue(oe, hasOE, elem)
		}
		return out
	default:
		return incoming
	}
}

func diffSanitizedConfigs(oldCfg, newCfg *config.Config) ([]string, map[string]map[string]any) {
	oldSan := sanitizeConfig(oldCfg)
	newSan := sanitizeConfig(newCfg)

	changed := []string{}
	changes := map[string]map[string]any{}

	check := func(section string, oldVal, newVal any) {
		if !reflect.DeepEqual(oldVal, newVal) {
			changed = append(changed, section)
			changes[section] = map[string]any{
				"old": oldVal,
				"new": newVal,
			}
		}
	}

	check("project", oldSan.Project, newSan.Project)
	check("sandbox", oldSan.Sandbox, newSan.Sandbox)
	check("verify", oldSan.Verify, newSan.Verify)
	check("crew", oldSan.Crew, newSan.Crew)
	check("retro", oldSan.Retro, newSan.Retro)
	check("preemption", oldSan.Preemption, newSan.Preemption)
	check("plugins", oldSan.Plugins, newSan.Plugins)

	return changed, changes
}

func computeRestartRequired(oldCfg, newCfg *config.Config) []string {
	var fields []string
	if oldCfg.Project.Repo != newCfg.Project.Repo {
		fields = append(fields, "project.repo")
	}
	if !oldCfg.Retro.Enabled && newCfg.Retro.Enabled {
		fields = append(fields, "retro.enabled")
	}
	if oldCfg.Retro.ScanCron != newCfg.Retro.ScanCron {
		fields = append(fields, "retro.scan_cron")
	}
	if oldCfg.Retro.PRCron != newCfg.Retro.PRCron {
		fields = append(fields, "retro.pr_cron")
	}
	if oldCfg.Preemption.PollInterval != newCfg.Preemption.PollInterval {
		fields = append(fields, "preemption.poll_interval")
	}
	if !reflect.DeepEqual(oldCfg.Plugins, newCfg.Plugins) {
		fields = append(fields, "plugins")
	}
	return fields
}
