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
	Mode            string       `json:"mode,omitempty"`
	Backend         string       `json:"backend,omitempty"`
	DevcontainerDir string       `json:"devcontainer_dir"`
	Image           string       `json:"image,omitempty"`
	CPULimit        string       `json:"cpu_limit"`
	MemoryLimit     string       `json:"memory_limit"`
	IOWeight        int          `json:"io_weight"`
	WorkDir         string       `json:"work_dir"`
	StepTimeout     flexDuration `json:"step_timeout"`
	OAuthMountPath  string       `json:"oauth_mount_path,omitempty"`
}

func (sc sandboxConfigJSON) toConfig(fallback config.SandboxConfig) config.SandboxConfig {
	mode := strings.ToLower(strings.TrimSpace(sc.Mode))
	backend := strings.ToLower(strings.TrimSpace(sc.Backend))
	switch {
	case mode == "host":
		backend = "host"
	case mode == "container":
		backend = "docker"
	case mode != "":
		// Preserve invalid value so Validate() returns the expected error.
	case backend == "host":
		mode = "host"
	case backend == "docker":
		mode = "container"
	case backend != "":
		// Preserve invalid value so Validate() returns the expected error.
	default:
		mode = fallback.Mode
		backend = fallback.Backend
	}
	return config.SandboxConfig{
		Mode:            mode,
		Backend:         backend,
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
	Chat       *config.ChatConfig    `json:"chat,omitempty"`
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

	// Serialize the full read -> validate -> write -> swap -> callback -> audit sequence
	// so concurrent PUTs cannot deliver out-of-order callbacks or audit logs relative to disk.
	s.cfgUpdateMu.Lock()
	defer s.cfgUpdateMu.Unlock()

	cur := s.currentConfig()
	if cur == nil {
		writeError(w, http.StatusServiceUnavailable, "active configuration not initialized")
		return
	}
	if s.configPath == "" {
		writeError(w, http.StatusServiceUnavailable, "config file path not configured; configuration is read-only")
		return
	}

	oldCfg := cur.Clone()

	// HARD EXCEPTION: risk_policy is strictly immutable via the control-plane API.
	if len(bytes.TrimSpace(req.RiskPolicy)) > 0 {
		if err := validateUnchangedRiskPolicy(req.RiskPolicy, oldCfg.RiskPolicy); err != nil {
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
		candidate.Sandbox = req.Sandbox.toConfig(oldCfg.Sandbox)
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
	if req.Chat != nil {
		ch := *req.Chat
		ch.HarnessArgs = slices.Clone(req.Chat.HarnessArgs)
		candidate.Chat = ch
	}
	if req.Preemption != nil {
		candidate.Preemption = req.Preemption.toConfig()
	}
	if req.Plugins != nil {
		mergedPlugins, mergeErr := mergePluginDecls(oldCfg.Plugins, *req.Plugins)
		if mergeErr != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid plugins config: %v", mergeErr))
			return
		}
		candidate.Plugins = mergedPlugins
	}

	if err := candidate.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid config: %v", err))
		return
	}

	changedSections, changes := diffSanitizedConfigs(oldCfg, candidate)
	restartRequired := computeRestartRequired(oldCfg, candidate)

	if err := config.Write(s.configPath, candidate); err != nil {
		s.logger.Error("persist factory.yaml failed", "path", s.configPath, "actor_id", p.ActorID, "error", err)
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("persist config: %v", err))
		return
	}

	s.cfgMu.Lock()
	s.cfg = candidate
	s.cfgMu.Unlock()

	if s.onConfigUpdated != nil {
		s.onConfigUpdated(candidate.Clone())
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

func containsRedactedPlaceholder(s string) bool {
	return strings.Contains(s, redactedPlaceholder) || strings.Contains(strings.ToUpper(s), "%5BREDACTED%5D")
}

// mergePluginDecls preserves original secrets/credentials on disk when the UI
// round-trips sanitized "[REDACTED]" placeholders from GET /api/v1/config, and
// rejects unresolved placeholders on new or renamed plugins.
func mergePluginDecls(existing, incoming []config.PluginDecl) ([]config.PluginDecl, error) {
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
		} else if containsRedactedPlaceholder(pl.Source) {
			return nil, fmt.Errorf("plugins[%d] (%q).source contains redacted placeholder with no matching original entry; please re-enter the credential", i, pl.Name)
		}
		if pl.Config != nil {
			var origCfg map[string]any
			if hasOrig {
				origCfg = orig.Config
			}
			restored, err := restoreRedactedMap(origCfg, pl.Config, fmt.Sprintf("plugins[%d] (%q).config", i, pl.Name))
			if err != nil {
				return nil, err
			}
			merged.Config = restored
		}
		out[i] = merged
	}
	return out, nil
}

func restoreRedactedMap(orig, incoming map[string]any, path string) (map[string]any, error) {
	if incoming == nil {
		return nil, nil
	}
	out := make(map[string]any, len(incoming))
	for k, v := range incoming {
		var origVal any
		var hasOrig bool
		if orig != nil {
			origVal, hasOrig = orig[k]
		}
		restored, err := restoreRedactedValue(origVal, hasOrig, v, path+"."+k)
		if err != nil {
			return nil, err
		}
		out[k] = restored
	}
	return out, nil
}

func restoreRedactedValue(orig any, hasOrig bool, incoming any, path string) (any, error) {
	switch v := incoming.(type) {
	case string:
		if v == redactedPlaceholder {
			if hasOrig {
				return orig, nil
			}
			return nil, fmt.Errorf("%s contains redacted placeholder with no matching original value; please re-enter the secret", path)
		}
		if origStr, ok := orig.(string); hasOrig && ok && origStr != v && redactURLCredentials(origStr) == v {
			return origStr, nil
		}
		if containsRedactedPlaceholder(v) {
			return nil, fmt.Errorf("%s contains redacted placeholder with no matching original value; please re-enter the secret", path)
		}
		return v, nil
	case map[string]any:
		origMap, _ := orig.(map[string]any)
		return restoreRedactedMap(origMap, v, path)
	case map[string]string:
		origMap := toAnyMap(orig)
		out := make(map[string]string, len(v))
		for k, elem := range v {
			origVal, ok := origMap[k]
			restored, err := restoreRedactedValue(origVal, ok, elem, path+"."+k)
			if err != nil {
				return nil, err
			}
			if s, ok := restored.(string); ok {
				out[k] = s
			} else {
				out[k] = elem
			}
		}
		return out, nil
	case []any:
		origSlice := toAnySlice(orig)
		out := make([]any, len(v))
		for i, elem := range v {
			var oe any
			hasOE := i < len(origSlice)
			if hasOE {
				oe = origSlice[i]
			}
			restored, err := restoreRedactedValue(oe, hasOE, elem, fmt.Sprintf("%s[%d]", path, i))
			if err != nil {
				return nil, err
			}
			out[i] = restored
		}
		return out, nil
	case []string:
		origSlice := toAnySlice(orig)
		out := make([]string, len(v))
		for i, elem := range v {
			var oe any
			hasOE := i < len(origSlice)
			if hasOE {
				oe = origSlice[i]
			}
			restored, err := restoreRedactedValue(oe, hasOE, elem, fmt.Sprintf("%s[%d]", path, i))
			if err != nil {
				return nil, err
			}
			if s, ok := restored.(string); ok {
				out[i] = s
			} else {
				out[i] = elem
			}
		}
		return out, nil
	default:
		return incoming, nil
	}
}

func toAnyMap(v any) map[string]any {
	switch m := v.(type) {
	case map[string]any:
		return m
	case map[string]string:
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[k] = val
		}
		return out
	default:
		return nil
	}
}

func toAnySlice(v any) []any {
	switch s := v.(type) {
	case []any:
		return s
	case []string:
		out := make([]any, len(s))
		for i, elem := range s {
			out[i] = elem
		}
		return out
	default:
		return nil
	}
}

// canonicalEqual compares two values after JSON canonicalization so equivalent
// numeric representations (e.g. int vs float64) and empty collections (nil vs [])
// never produce spurious diffs.
func canonicalEqual(a, b any) bool {
	return reflect.DeepEqual(canonicalizeForDiff(a), canonicalizeForDiff(b))
}

func canonicalizeForDiff(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var decoded any
	if err := json.Unmarshal(b, &decoded); err != nil {
		return v
	}
	return normalizeCanonicalValue(decoded)
}

func normalizeCanonicalValue(v any) any {
	switch typed := v.(type) {
	case []any:
		if len(typed) == 0 {
			return nil
		}
		out := make([]any, len(typed))
		for i, elem := range typed {
			out[i] = normalizeCanonicalValue(elem)
		}
		return out
	case map[string]any:
		if len(typed) == 0 {
			return nil
		}
		out := make(map[string]any, len(typed))
		for k, val := range typed {
			norm := normalizeCanonicalValue(val)
			if norm != nil {
				out[k] = norm
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	default:
		return typed
	}
}

func diffSanitizedConfigs(oldCfg, newCfg *config.Config) ([]string, map[string]map[string]any) {
	oldSan := sanitizeConfig(oldCfg)
	newSan := sanitizeConfig(newCfg)

	changed := []string{}
	changes := map[string]map[string]any{}

	check := func(section string, oldVal, newVal any) {
		if !canonicalEqual(oldVal, newVal) {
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
	check("chat", oldSan.Chat, newSan.Chat)
	check("preemption", oldSan.Preemption, newSan.Preemption)
	check("plugins", oldSan.Plugins, newSan.Plugins)

	return changed, changes
}

func computeRestartRequired(oldCfg, newCfg *config.Config) []string {
	var fields []string
	if oldCfg.Project.Name != newCfg.Project.Name {
		fields = append(fields, "project.name")
	}
	if oldCfg.Project.Repo != newCfg.Project.Repo {
		fields = append(fields, "project.repo")
	}
	if oldCfg.Retro.Enabled != newCfg.Retro.Enabled {
		fields = append(fields, "retro.enabled")
	}
	if oldCfg.Retro.Plugin != newCfg.Retro.Plugin {
		fields = append(fields, "retro.plugin")
	}
	if oldCfg.Retro.ScanCron != newCfg.Retro.ScanCron {
		fields = append(fields, "retro.scan_cron")
	}
	if oldCfg.Retro.PRCron != newCfg.Retro.PRCron {
		fields = append(fields, "retro.pr_cron")
	}
	if oldCfg.Chat.Enabled != newCfg.Chat.Enabled {
		fields = append(fields, "chat.enabled")
	}
	if oldCfg.Preemption.Enabled != newCfg.Preemption.Enabled {
		fields = append(fields, "preemption.enabled")
	}
	if oldCfg.Preemption.PollInterval != newCfg.Preemption.PollInterval {
		fields = append(fields, "preemption.poll_interval")
	}
	if !canonicalEqual(oldCfg.Plugins, newCfg.Plugins) {
		fields = append(fields, "plugins")
	}
	return fields
}
