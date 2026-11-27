package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// DefaultGitSigningKeyEnv is the default environment variable inspected when
// git.signing.enabled is true and neither key_env nor key_path is specified.
const DefaultGitSigningKeyEnv = "FACTORY_GIT_SIGNING_KEY"

// Config represents the v1 factory.yaml project configuration.
type Config struct {
	APIVersion  string            `yaml:"api_version" json:"api_version"`
	Project     ProjectConfig     `yaml:"project" json:"project"`
	Git         GitConfig         `yaml:"git,omitempty" json:"git,omitempty"`
	Concurrency ConcurrencyConfig `yaml:"concurrency,omitempty" json:"concurrency,omitempty"`
	Sandbox     SandboxConfig     `yaml:"sandbox" json:"sandbox"`
	Verify      VerifyConfig      `yaml:"verify" json:"verify"`
	Crew        CrewConfig        `yaml:"crew" json:"crew"`
	RiskPolicy  RiskPolicy        `yaml:"risk_policy" json:"risk_policy"`
	Retro       RetroConfig       `yaml:"retro" json:"retro"`
	Chat        ChatConfig        `yaml:"chat,omitempty" json:"chat,omitempty"`
	Preemption  PreemptionConfig  `yaml:"preemption" json:"preemption"`
	Plugins     []PluginDecl      `yaml:"plugins" json:"plugins"`
}

// ConcurrencyConfig defines two-tier concurrency defaults and bounds:
// light agent slots (planning, coding, reviewing — LLM-bound) and heavy verify
// slots (build, test, lint — CPU/RAM-bound).
type ConcurrencyConfig struct {
	AgentSlots  int `yaml:"agent_slots,omitempty" json:"agent_slots,omitempty"`
	VerifySlots int `yaml:"verify_slots,omitempty" json:"verify_slots,omitempty"`
	MaxSlots    int `yaml:"max_slots,omitempty" json:"max_slots,omitempty"`
}

// GitConfig defines repository git behavior such as commit and tag signing.
type GitConfig struct {
	Signing GitSigningConfig `yaml:"signing,omitempty" json:"signing"`
}

// GitSigningConfig defines commit and tag signing settings.
// Private key material MUST NEVER be placed in factory.yaml; supply keys via
// KeyEnv (environment variable) or KeyPath (mounted secret file).
type GitSigningConfig struct {
	Enabled  bool   `yaml:"enabled" json:"enabled"`
	Method   string `yaml:"method,omitempty" json:"method,omitempty"`
	KeyEnv   string `yaml:"key_env,omitempty" json:"key_env,omitempty"`
	KeyPath  string `yaml:"key_path,omitempty" json:"key_path,omitempty"`
	SignTags bool   `yaml:"sign_tags" json:"sign_tags"`
}

// EffectiveKeyEnv returns the configured environment variable name, defaulting
// to DefaultGitSigningKeyEnv when KeyEnv is empty.
func (s GitSigningConfig) EffectiveKeyEnv() string {
	if v := strings.TrimSpace(s.KeyEnv); v != "" {
		return v
	}
	return DefaultGitSigningKeyEnv
}

// ProjectConfig defines repository identity and GitHub label conventions.
type ProjectConfig struct {
	Name              string `yaml:"name" json:"name"`
	Repo              string `yaml:"repo" json:"repo"`
	DefaultBranch     string `yaml:"default_branch" json:"default_branch"`
	BranchPrefix      string `yaml:"branch_prefix" json:"branch_prefix"`
	TriggerLabel      string `yaml:"trigger_label" json:"trigger_label"`
	WaitingLabel      string `yaml:"waiting_label" json:"waiting_label"`
	RiskyLabel        string `yaml:"risky_label" json:"risky_label"`
	AutoLabelChildren bool   `yaml:"auto_label_children,omitempty" json:"auto_label_children,omitempty"`
}

// SandboxConfig defines resource caps and execution backend settings for run steps.
// Mode defaults to "container" (isolated sibling devcontainers; legacy Backend: "docker").
// Setting mode: "host" (or backend: "host") executes commands directly on the host
// inside the run's isolated git worktree without creating any container.
type SandboxConfig struct {
	Mode            string        `yaml:"mode,omitempty" json:"mode,omitempty"`
	Backend         string        `yaml:"backend,omitempty" json:"backend,omitempty"`
	DevcontainerDir string        `yaml:"devcontainer_dir" json:"devcontainer_dir"`
	Image           string        `yaml:"image,omitempty" json:"image,omitempty"`
	Toolchains      []string      `yaml:"toolchains,omitempty" json:"toolchains,omitempty"`
	ExtraPackages   []string      `yaml:"extra_packages,omitempty" json:"extra_packages,omitempty"`
	CPULimit        string        `yaml:"cpu_limit" json:"cpu_limit"`
	MemoryLimit     string        `yaml:"memory_limit" json:"memory_limit"`
	IOWeight        int           `yaml:"io_weight" json:"io_weight"`
	WorkDir         string        `yaml:"work_dir" json:"work_dir"`
	StepTimeout     time.Duration `yaml:"step_timeout" json:"step_timeout"`
	OAuthMountPath  string        `yaml:"oauth_mount_path,omitempty" json:"oauth_mount_path,omitempty"`
}

// EffectiveMode returns the resolved sandbox execution mode: "host" or "container".
// SandboxConfig.Mode takes precedence over legacy SandboxConfig.Backend.
func (s SandboxConfig) EffectiveMode() string {
	switch strings.ToLower(strings.TrimSpace(s.Mode)) {
	case "host":
		return "host"
	case "container", "docker":
		return "container"
	}
	if strings.EqualFold(strings.TrimSpace(s.Backend), "host") {
		return "host"
	}
	return "container"
}

// VerifyCustomCheck defines an optional custom deterministic verification command.
type VerifyCustomCheck struct {
	Name    string `yaml:"name" json:"name"`
	Command string `yaml:"command" json:"command"`
}

// VerifyConfig defines deterministic build, test, lint, and custom checks.
type VerifyConfig struct {
	Build  string              `yaml:"build,omitempty" json:"build,omitempty"`
	Test   string              `yaml:"test" json:"test"`
	Lint   string              `yaml:"lint" json:"lint"`
	Custom []VerifyCustomCheck `yaml:"custom,omitempty" json:"custom,omitempty"`
}

// ModelTier defines a model tier, optional per-tier harness override, and optional reasoning effort.
// reasoning_effort is lowercase low, medium, or high. Only codex and claude-code can express it.
type ModelTier struct {
	Model           string `yaml:"model" json:"model"`
	Harness         string `yaml:"harness,omitempty" json:"harness,omitempty"`
	ReasoningEffort string `yaml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`
}

// RoleConfig defines plugin, harness, model tiers, extra harness CLI args, and release options for a crew role.
// HarnessArgs are flags for RoleConfig.Harness. A tier that overrides Harness does not receive them.
type RoleConfig struct {
	Plugin      string      `yaml:"plugin" json:"plugin"`
	Harness     string      `yaml:"harness,omitempty" json:"harness,omitempty"`
	HarnessArgs []string    `yaml:"harness_args,omitempty" json:"harness_args,omitempty"`
	Tiers       []ModelTier `yaml:"tiers,omitempty" json:"tiers,omitempty"`
	AutoMerge   bool        `yaml:"auto_merge" json:"auto_merge,omitempty"`
	MergeMethod string      `yaml:"merge_method,omitempty" json:"merge_method,omitempty"`
}

// CrewConfig defines retry limits and role configurations for the agent crew.
type CrewConfig struct {
	MaxRoundsPerTier int        `yaml:"max_rounds_per_tier" json:"max_rounds_per_tier"`
	Planner          RoleConfig `yaml:"planner" json:"planner"`
	Coder            RoleConfig `yaml:"coder" json:"coder"`
	Reviewer         RoleConfig `yaml:"reviewer" json:"reviewer"`
	Release          RoleConfig `yaml:"release" json:"release"`
}

// RiskPolicy defines project-specific risk escalation rules.
type RiskPolicy struct {
	Paths              []string `yaml:"paths" json:"paths"`
	Labels             []string `yaml:"labels" json:"labels"`
	MaxFilesChanged    int      `yaml:"max_files_changed" json:"max_files_changed"`
	MaxLinesChanged    int      `yaml:"max_lines_changed" json:"max_lines_changed"`
	HonorAgentRiskFlag bool     `yaml:"honor_agent_risk_flag" json:"honor_agent_risk_flag"`
}

// RetroConfig defines scheduled retrospective agent settings.
type RetroConfig struct {
	Enabled         bool     `yaml:"enabled" json:"enabled"`
	Plugin          string   `yaml:"plugin" json:"plugin"`
	Harness         string   `yaml:"harness" json:"harness"`
	Model           string   `yaml:"model" json:"model"`
	ReasoningEffort string   `yaml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`
	HarnessArgs     []string `yaml:"harness_args,omitempty" json:"harness_args,omitempty"`
	ScanCron        string   `yaml:"scan_cron" json:"scan_cron"`
	PRCron          string   `yaml:"pr_cron" json:"pr_cron"`
	MaxPRsPerWeek   int      `yaml:"max_prs_per_week" json:"max_prs_per_week"`
	MinOccurrences  int      `yaml:"min_occurrences" json:"min_occurrences"`
	CoreRepo        string   `yaml:"core_repo" json:"core_repo"`
}

// ChatConfig defines optional operator chatbot plugin, harness, and model settings.
type ChatConfig struct {
	Enabled         bool     `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Plugin          string   `yaml:"plugin,omitempty" json:"plugin,omitempty"`
	Harness         string   `yaml:"harness,omitempty" json:"harness,omitempty"`
	Model           string   `yaml:"model,omitempty" json:"model,omitempty"`
	ReasoningEffort string   `yaml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`
	HarnessArgs     []string `yaml:"harness_args,omitempty" json:"harness_args,omitempty"`
}

// PreemptionConfig defines host resource and CI preemption thresholds.
type PreemptionConfig struct {
	Enabled           bool          `yaml:"enabled" json:"enabled"`
	PollInterval      time.Duration `yaml:"poll_interval" json:"poll_interval"`
	MaxLoadAvgRatio   float64       `yaml:"max_load_avg_ratio" json:"max_load_avg_ratio"`
	MinFreeMemMB      int           `yaml:"min_free_mem_mb" json:"min_free_mem_mb"`
	CIProcessPatterns []string      `yaml:"ci_process_patterns" json:"ci_process_patterns"`
	CILockFiles       []string      `yaml:"ci_lock_files" json:"ci_lock_files"`
}

// PluginDecl declares an installed built-in or external plugin in factory.yaml.
type PluginDecl struct {
	Name   string         `yaml:"name" json:"name"`
	Source string         `yaml:"source" json:"source"`
	Config map[string]any `yaml:"config,omitempty" json:"config,omitempty"`
}

// GrantedPermissions defines host-granted capabilities for a locked external plugin.
type GrantedPermissions struct {
	Network    []string `yaml:"network,omitempty" json:"network,omitempty"`
	Secrets    []string `yaml:"secrets,omitempty" json:"secrets,omitempty"`
	Filesystem string   `yaml:"filesystem,omitempty" json:"filesystem,omitempty"`
}

// LockedPlugin pins an external plugin's exact git commit, container digest, and permissions.
type LockedPlugin struct {
	Name               string             `yaml:"name" json:"name"`
	Source             string             `yaml:"source" json:"source"`
	Version            string             `yaml:"version" json:"version"`
	Commit             string             `yaml:"commit" json:"commit"`
	ImageDigest        string             `yaml:"image_digest" json:"image_digest"`
	ManifestSHA256     string             `yaml:"manifest_sha256" json:"manifest_sha256"`
	API                string             `yaml:"api" json:"api"`
	GrantedPermissions GrantedPermissions `yaml:"granted_permissions" json:"granted_permissions"`
}

// Lockfile represents the v1 factory.lock plugin pin file.
type Lockfile struct {
	APIVersion  string         `yaml:"api_version" json:"api_version"`
	CoreVersion string         `yaml:"core_version" json:"core_version"`
	Plugins     []LockedPlugin `yaml:"plugins" json:"plugins"`
}

func defaultConfig() Config {
	return Config{
		Project: ProjectConfig{
			DefaultBranch: "main",
			BranchPrefix:  "factory/",
			TriggerLabel:  "factory",
			WaitingLabel:  "factory:waiting-human",
			RiskyLabel:    "factory:needs-human",
		},
		Git: GitConfig{
			Signing: GitSigningConfig{
				Enabled:  false,
				SignTags: true,
			},
		},
		Concurrency: ConcurrencyConfig{
			AgentSlots:  1,
			VerifySlots: 2,
			MaxSlots:    32,
		},
		Sandbox: SandboxConfig{
			Backend:         "docker",
			DevcontainerDir: ".devcontainer",
			CPULimit:        "1.0",
			MemoryLimit:     "2g",
			IOWeight:        100,
			WorkDir:         "/workspace",
			StepTimeout:     30 * time.Minute,
		},
		Crew: CrewConfig{
			MaxRoundsPerTier: 2,
			Planner: RoleConfig{
				Plugin:  "builtin/planner",
				Harness: "claude-code",
			},
			Coder: RoleConfig{
				Plugin:  "builtin/coder",
				Harness: "claude-code",
			},
			Reviewer: RoleConfig{
				Plugin:  "builtin/reviewer",
				Harness: "claude-code",
			},
			Release: RoleConfig{
				Plugin:      "builtin/release",
				AutoMerge:   true,
				MergeMethod: "squash",
			},
		},
		RiskPolicy: RiskPolicy{
			MaxFilesChanged:    25,
			MaxLinesChanged:    800,
			HonorAgentRiskFlag: true,
		},
		Retro: RetroConfig{
			Enabled:        true,
			Plugin:         "builtin/retro",
			Harness:        "claude-code",
			Model:          "claude-sonnet-4-6",
			ScanCron:       "0 2 * * *",
			PRCron:         "0 3 * * 1",
			MaxPRsPerWeek:  3,
			MinOccurrences: 3,
			CoreRepo:       "Ali4mini/software-factory",
		},
		Chat: ChatConfig{
			Enabled: true,
		},
		Preemption: PreemptionConfig{
			Enabled:         false,
			PollInterval:    10 * time.Second,
			MaxLoadAvgRatio: 1.75,
			MinFreeMemMB:    1024,
		},
	}
}

// Load reads, strictly decodes, applies defaults to, and validates a v1 factory.yaml file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}

	cfg := defaultConfig()
	if err := decodeStrictYAML(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}

	// Apply slice defaults only when omitted (nil), preserving explicit empty slices ([]).
	if cfg.Preemption.CIProcessPatterns == nil {
		cfg.Preemption.CIProcessPatterns = []string{"Runner.Worker", "gitlab-runner", "actions-runner"}
	}
	if cfg.Preemption.CILockFiles == nil {
		cfg.Preemption.CILockFiles = []string{"/var/run/ci-active.lock"}
	}

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate config %s: %w", path, err)
	}
	return &cfg, nil
}

// Clone returns a deep copy of Config so callers can safely inspect or mutate
// a candidate configuration without aliasing slices or maps.
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	cp := *c
	cp.Verify.Custom = slices.Clone(c.Verify.Custom)
	cp.Crew.Planner.Tiers = slices.Clone(c.Crew.Planner.Tiers)
	cp.Crew.Coder.Tiers = slices.Clone(c.Crew.Coder.Tiers)
	cp.Crew.Reviewer.Tiers = slices.Clone(c.Crew.Reviewer.Tiers)
	cp.Crew.Release.Tiers = slices.Clone(c.Crew.Release.Tiers)
	cp.RiskPolicy.Paths = slices.Clone(c.RiskPolicy.Paths)
	cp.RiskPolicy.Labels = slices.Clone(c.RiskPolicy.Labels)
	cp.Preemption.CIProcessPatterns = slices.Clone(c.Preemption.CIProcessPatterns)
	cp.Preemption.CILockFiles = slices.Clone(c.Preemption.CILockFiles)
	cp.Chat.HarnessArgs = slices.Clone(c.Chat.HarnessArgs)
	if c.Plugins != nil {
		cp.Plugins = make([]PluginDecl, len(c.Plugins))
		for i, pl := range c.Plugins {
			plCopy := pl
			plCopy.Config = cloneAnyMap(pl.Config)
			cp.Plugins[i] = plCopy
		}
	}
	return &cp
}

func cloneAnyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneAnyValue(v)
	}
	return out
}

func cloneAnyValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		return cloneAnyMap(typed)
	case []any:
		out := make([]any, len(typed))
		for i, elem := range typed {
			out[i] = cloneAnyValue(elem)
		}
		return out
	case []string:
		return slices.Clone(typed)
	default:
		return typed
	}
}

// Write validates and writes a v1 factory.yaml file atomically, preserving
// existing file permissions when the target already exists.
func Write(path string, cfg *Config) error {
	if cfg == nil {
		return errors.New("config must not be nil")
	}
	cleanPath := strings.TrimSpace(path)
	if cleanPath == "" {
		return errors.New("config path is required")
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("validate config %s: %w", cleanPath, err)
	}

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(cfg); err != nil {
		return fmt.Errorf("encode config %s: %w", cleanPath, err)
	}
	if err := enc.Close(); err != nil {
		return fmt.Errorf("close config encoder %s: %w", cleanPath, err)
	}

	mode := os.FileMode(0o644)
	if info, err := os.Stat(cleanPath); err == nil {
		mode = info.Mode().Perm()
	}

	dir := filepath.Dir(cleanPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create config directory %s: %w", dir, err)
	}

	tmpFile, err := os.CreateTemp(dir, ".factory.yaml.*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config in %s: %w", dir, err)
	}
	tmpPath := tmpFile.Name()
	cleanup := func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}

	if _, err := tmpFile.Write(buf.Bytes()); err != nil {
		cleanup()
		return fmt.Errorf("write temp config %s: %w", tmpPath, err)
	}
	if err := tmpFile.Chmod(mode); err != nil {
		cleanup()
		return fmt.Errorf("chmod temp config %s: %w", tmpPath, err)
	}
	if err := tmpFile.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync temp config %s: %w", tmpPath, err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp config %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, cleanPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename temp config to %s: %w", cleanPath, err)
	}
	return nil
}

// Validate checks all required fields, durations, bounds, and enums in Config.
func (c *Config) Validate() error {
	if c.APIVersion != "v1" {
		return fmt.Errorf("api_version must be %q, got %q", "v1", c.APIVersion)
	}
	if strings.TrimSpace(c.Project.Name) == "" {
		return errors.New("project.name is required")
	}
	if strings.TrimSpace(c.Project.Repo) == "" {
		return errors.New("project.repo is required")
	}
	if strings.TrimSpace(c.Project.DefaultBranch) == "" {
		return errors.New("project.default_branch is required")
	}

	if err := validateGitSigning(c.Git.Signing); err != nil {
		return err
	}

	switch strings.ToLower(strings.TrimSpace(c.Sandbox.Mode)) {
	case "", "container", "host":
	default:
		return fmt.Errorf("sandbox.mode must be one of container|host, got %q", c.Sandbox.Mode)
	}
	switch strings.ToLower(strings.TrimSpace(c.Sandbox.Backend)) {
	case "", "docker", "host":
	default:
		return fmt.Errorf("sandbox.backend must be one of docker|host, got %q", c.Sandbox.Backend)
	}
	if strings.TrimSpace(c.Sandbox.DevcontainerDir) == "" {
		return errors.New("sandbox.devcontainer_dir is required")
	}
	if strings.TrimSpace(c.Sandbox.WorkDir) == "" {
		return errors.New("sandbox.work_dir is required")
	}
	if err := validateCPULimit(c.Sandbox.CPULimit); err != nil {
		return fmt.Errorf("sandbox.cpu_limit: %w", err)
	}
	if err := validateMemoryLimit(c.Sandbox.MemoryLimit); err != nil {
		return fmt.Errorf("sandbox.memory_limit: %w", err)
	}
	if c.Sandbox.IOWeight < 10 || c.Sandbox.IOWeight > 1000 {
		return fmt.Errorf("sandbox.io_weight must be between 10 and 1000, got %d", c.Sandbox.IOWeight)
	}
	if c.Sandbox.StepTimeout <= 0 {
		return fmt.Errorf("sandbox.step_timeout must be > 0, got %v", c.Sandbox.StepTimeout)
	}
	for i, tc := range c.Sandbox.Toolchains {
		if !isValidToolchainSpec(tc) {
			return fmt.Errorf("sandbox.toolchains[%d] unsupported toolchain %q (supported: go, node, python, ruby, rust)", i, tc)
		}
	}

	if c.Concurrency.MaxSlots < 1 {
		return fmt.Errorf("concurrency.max_slots must be >= 1, got %d", c.Concurrency.MaxSlots)
	}
	if c.Concurrency.AgentSlots < 1 || c.Concurrency.AgentSlots > c.Concurrency.MaxSlots {
		return fmt.Errorf("concurrency.agent_slots must be between 1 and %d, got %d", c.Concurrency.MaxSlots, c.Concurrency.AgentSlots)
	}
	if c.Concurrency.VerifySlots < 1 || c.Concurrency.VerifySlots > c.Concurrency.MaxSlots {
		return fmt.Errorf("concurrency.verify_slots must be between 1 and %d, got %d", c.Concurrency.MaxSlots, c.Concurrency.VerifySlots)
	}

	if strings.TrimSpace(c.Verify.Test) == "" {
		return errors.New("verify.test is required")
	}
	if strings.TrimSpace(c.Verify.Lint) == "" {
		return errors.New("verify.lint is required")
	}
	for i, chk := range c.Verify.Custom {
		if strings.TrimSpace(chk.Name) == "" {
			return fmt.Errorf("verify.custom[%d].name is required", i)
		}
		if strings.TrimSpace(chk.Command) == "" {
			return fmt.Errorf("verify.custom[%d].command is required", i)
		}
	}

	if c.Crew.MaxRoundsPerTier < 1 {
		return fmt.Errorf("crew.max_rounds_per_tier must be >= 1, got %d", c.Crew.MaxRoundsPerTier)
	}
	for _, role := range []struct {
		name string
		cfg  RoleConfig
	}{
		{name: "planner", cfg: c.Crew.Planner},
		{name: "coder", cfg: c.Crew.Coder},
		{name: "reviewer", cfg: c.Crew.Reviewer},
	} {
		if strings.TrimSpace(role.cfg.Plugin) == "" {
			return fmt.Errorf("crew.%s.plugin is required", role.name)
		}
		if h := strings.TrimSpace(role.cfg.Harness); h != "" && !isValidHarness(h) {
			return fmt.Errorf("crew.%s.harness must be one of claude-code|codex|opencode|pi|antigravity|cursor, got %q", role.name, role.cfg.Harness)
		}
		if len(role.cfg.Tiers) == 0 {
			return fmt.Errorf("crew.%s.tiers must be non-empty", role.name)
		}
		for i, tier := range role.cfg.Tiers {
			if strings.TrimSpace(tier.Model) == "" {
				return fmt.Errorf("crew.%s.tiers[%d].model is required", role.name, i)
			}
			if h := strings.TrimSpace(tier.Harness); h != "" && !isValidHarness(h) {
				return fmt.Errorf("crew.%s.tiers[%d].harness must be one of claude-code|codex|opencode|pi|antigravity|cursor, got %q", role.name, i, tier.Harness)
			}
			if e := strings.TrimSpace(tier.ReasoningEffort); e != "" {
				if !isValidReasoningEffort(e) {
					return fmt.Errorf("crew.%s.tiers[%d].reasoning_effort must be lowercase low|medium|high, got %q", role.name, i, tier.ReasoningEffort)
				}
				selected := effectiveHarness(role.cfg.Harness, tier.Harness)
				if !harnessSupportsReasoningEffort(selected) {
					return fmt.Errorf("crew.%s.tiers[%d].reasoning_effort is not supported by harness %q (only codex and claude-code accept it)", role.name, i, selected)
				}
			}
		}
	}

	if strings.TrimSpace(c.Crew.Release.Plugin) == "" {
		return errors.New("crew.release.plugin is required")
	}
	switch c.Crew.Release.MergeMethod {
	case "squash", "merge", "rebase":
	default:
		return fmt.Errorf("crew.release.merge_method must be one of squash|merge|rebase, got %q", c.Crew.Release.MergeMethod)
	}

	if c.RiskPolicy.MaxFilesChanged < 0 {
		return fmt.Errorf("risk_policy.max_files_changed must be >= 0, got %d", c.RiskPolicy.MaxFilesChanged)
	}
	if c.RiskPolicy.MaxLinesChanged < 0 {
		return fmt.Errorf("risk_policy.max_lines_changed must be >= 0, got %d", c.RiskPolicy.MaxLinesChanged)
	}

	if c.Retro.Enabled {
		if strings.TrimSpace(c.Retro.Plugin) == "" {
			return errors.New("retro.plugin is required when retro is enabled")
		}
		if h := strings.TrimSpace(c.Retro.Harness); h != "" && !isValidHarness(h) {
			return fmt.Errorf("retro.harness must be one of claude-code|codex|opencode|pi|antigravity|cursor, got %q", c.Retro.Harness)
		}
		if e := strings.TrimSpace(c.Retro.ReasoningEffort); e != "" {
			if !isValidReasoningEffort(e) {
				return fmt.Errorf("retro.reasoning_effort must be lowercase low|medium|high, got %q", c.Retro.ReasoningEffort)
			}
			selected := effectiveHarness(c.Retro.Harness, "")
			if !harnessSupportsReasoningEffort(selected) {
				return fmt.Errorf("retro.reasoning_effort is not supported by harness %q (only codex and claude-code accept it)", selected)
			}
		}
		if c.Retro.MaxPRsPerWeek < 0 {
			return fmt.Errorf("retro.max_prs_per_week must be >= 0, got %d", c.Retro.MaxPRsPerWeek)
		}
		if c.Retro.MinOccurrences < 1 {
			return fmt.Errorf("retro.min_occurrences must be >= 1, got %d", c.Retro.MinOccurrences)
		}
	}
	if raw := strings.TrimSpace(c.Retro.ScanCron); raw != "" {
		if err := validateCronExpr(raw); err != nil {
			return fmt.Errorf("retro.scan_cron: %w", err)
		}
	}
	if raw := strings.TrimSpace(c.Retro.PRCron); raw != "" {
		if err := validateCronExpr(raw); err != nil {
			return fmt.Errorf("retro.pr_cron: %w", err)
		}
	}

	if c.Chat.Plugin != "" {
		trimmed := strings.TrimSpace(c.Chat.Plugin)
		stripped := strings.TrimPrefix(strings.TrimPrefix(trimmed, "builtin://"), "builtin/")
		if trimmed == "" || stripped == "" || strings.ContainsAny(stripped, " \t\r\n") {
			return fmt.Errorf("chat.plugin is invalid: %q", c.Chat.Plugin)
		}
	}
	if h := strings.TrimSpace(c.Chat.Harness); h != "" && !isValidHarness(h) {
		return fmt.Errorf("chat.harness must be one of claude-code|codex|opencode|pi|antigravity|cursor, got %q", c.Chat.Harness)
	}
	if strings.TrimSpace(c.Chat.Model) != "" && strings.TrimSpace(c.Chat.Harness) == "" {
		return errors.New("chat.harness is required when chat.model is set")
	}
	if e := strings.TrimSpace(c.Chat.ReasoningEffort); e != "" {
		if !isValidReasoningEffort(e) {
			return fmt.Errorf("chat.reasoning_effort must be lowercase low|medium|high, got %q", c.Chat.ReasoningEffort)
		}
		selected := effectiveHarness(c.Chat.Harness, "")
		if !harnessSupportsReasoningEffort(selected) {
			return fmt.Errorf("chat.reasoning_effort is not supported by harness %q (only codex and claude-code accept it)", selected)
		}
	}

	if c.Preemption.Enabled {
		if c.Preemption.PollInterval <= 0 {
			return fmt.Errorf("preemption.poll_interval must be > 0, got %v", c.Preemption.PollInterval)
		}
		if c.Preemption.MaxLoadAvgRatio <= 0 {
			return fmt.Errorf("preemption.max_load_avg_ratio must be > 0, got %v", c.Preemption.MaxLoadAvgRatio)
		}
		if c.Preemption.MinFreeMemMB < 0 {
			return fmt.Errorf("preemption.min_free_mem_mb must be >= 0, got %d", c.Preemption.MinFreeMemMB)
		}
	}

	seenPlugins := make(map[string]struct{}, len(c.Plugins))
	for i, p := range c.Plugins {
		name := strings.TrimSpace(p.Name)
		if name == "" {
			return fmt.Errorf("plugins[%d].name is required", i)
		}
		if _, dup := seenPlugins[name]; dup {
			return fmt.Errorf("plugins[%d].name %q is duplicated", i, name)
		}
		seenPlugins[name] = struct{}{}
		if strings.TrimSpace(p.Source) == "" {
			return fmt.Errorf("plugins[%d].source is required", i)
		}
	}

	return nil
}

// LoadLock reads, strictly decodes, and validates a v1 factory.lock file.
func LoadLock(path string) (*Lockfile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read lockfile %s: %w", path, err)
	}

	var lock Lockfile
	if err := decodeStrictYAML(data, &lock); err != nil {
		return nil, fmt.Errorf("parse lockfile %s: %w", path, err)
	}

	if err := lock.Validate(); err != nil {
		return nil, fmt.Errorf("validate lockfile %s: %w", path, err)
	}
	return &lock, nil
}

// WriteLock validates and writes a deterministic v1 factory.lock file atomically.
func WriteLock(path string, lf *Lockfile) error {
	if lf == nil {
		return errors.New("lockfile must not be nil")
	}

	copyLF := Lockfile{
		APIVersion:  lf.APIVersion,
		CoreVersion: lf.CoreVersion,
		Plugins:     make([]LockedPlugin, len(lf.Plugins)),
	}
	for i, p := range lf.Plugins {
		cp := p
		cp.GrantedPermissions.Network = slices.Clone(p.GrantedPermissions.Network)
		cp.GrantedPermissions.Secrets = slices.Clone(p.GrantedPermissions.Secrets)
		sort.Strings(cp.GrantedPermissions.Network)
		sort.Strings(cp.GrantedPermissions.Secrets)
		copyLF.Plugins[i] = cp
	}
	sort.Slice(copyLF.Plugins, func(i, j int) bool {
		if copyLF.Plugins[i].Name != copyLF.Plugins[j].Name {
			return copyLF.Plugins[i].Name < copyLF.Plugins[j].Name
		}
		return copyLF.Plugins[i].Source < copyLF.Plugins[j].Source
	})

	if err := copyLF.Validate(); err != nil {
		return fmt.Errorf("validate lockfile %s: %w", path, err)
	}

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&copyLF); err != nil {
		return fmt.Errorf("encode lockfile %s: %w", path, err)
	}
	if err := enc.Close(); err != nil {
		return fmt.Errorf("close lockfile encoder %s: %w", path, err)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create lockfile directory %s: %w", dir, err)
	}

	tmpFile, err := os.CreateTemp(dir, ".factory.lock.*.tmp")
	if err != nil {
		return fmt.Errorf("create temp lockfile in %s: %w", dir, err)
	}
	tmpPath := tmpFile.Name()
	cleanup := func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}

	if _, err := tmpFile.Write(buf.Bytes()); err != nil {
		cleanup()
		return fmt.Errorf("write temp lockfile %s: %w", tmpPath, err)
	}
	if err := tmpFile.Chmod(0o644); err != nil {
		cleanup()
		return fmt.Errorf("chmod temp lockfile %s: %w", tmpPath, err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp lockfile %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename temp lockfile to %s: %w", path, err)
	}
	return nil
}

// Validate checks schema version and pinned plugin digests/API constraints in Lockfile.
func (l *Lockfile) Validate() error {
	if l.APIVersion != "v1" {
		return fmt.Errorf("api_version must be %q, got %q", "v1", l.APIVersion)
	}
	if strings.TrimSpace(l.CoreVersion) == "" {
		return errors.New("core_version is required")
	}

	for i, p := range l.Plugins {
		if strings.TrimSpace(p.Name) == "" {
			return fmt.Errorf("plugins[%d].name is required", i)
		}
		if strings.TrimSpace(p.Source) == "" {
			return fmt.Errorf("plugins[%d].source is required", i)
		}
		if strings.TrimSpace(p.Commit) == "" {
			return fmt.Errorf("plugins[%d].commit is required", i)
		}
		if !isValidSHA256Digest(p.ImageDigest) {
			return fmt.Errorf("plugins[%d].image_digest must be a non-empty sha256:<digest>, got %q", i, p.ImageDigest)
		}
		if !isValidSHA256Digest(p.ManifestSHA256) {
			return fmt.Errorf("plugins[%d].manifest_sha256 must be a non-empty sha256:<digest>, got %q", i, p.ManifestSHA256)
		}
		if !isAPIv1Compatible(p.API) {
			return fmt.Errorf("plugins[%d].api must satisfy ^1, got %q", i, p.API)
		}
		switch p.GrantedPermissions.Filesystem {
		case "", "none", "run-workspace-ro", "run-workspace-rw":
		default:
			return fmt.Errorf("plugins[%d].granted_permissions.filesystem invalid: %q", i, p.GrantedPermissions.Filesystem)
		}
	}

	return nil
}

func decodeStrictYAML(data []byte, out any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(out); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("empty YAML document")
		}
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("unexpected multiple YAML documents")
		}
		return err
	}
	return nil
}

func isValidSHA256Digest(s string) bool {
	if !strings.HasPrefix(s, "sha256:") {
		return false
	}
	hexPart := strings.TrimPrefix(s, "sha256:")
	if len(hexPart) != 64 {
		return false
	}
	for i := 0; i < len(hexPart); i++ {
		c := hexPart[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isAPIv1Compatible(api string) bool {
	return api == "^1" || api == "1" || strings.HasPrefix(api, "1.") || strings.HasPrefix(api, "^1.")
}

func isValidHarness(h string) bool {
	switch strings.TrimSpace(h) {
	case "claude-code", "codex", "opencode", "pi", "antigravity", "cursor":
		return true
	default:
		return false
	}
}

func effectiveHarness(roleHarness, tierHarness string) string {
	if h := strings.TrimSpace(tierHarness); h != "" {
		return h
	}
	if h := strings.TrimSpace(roleHarness); h != "" {
		return h
	}
	return "claude-code"
}

// harnessSupportsReasoningEffort is true only for CLIs that have an effort flag
// in this tree: Codex (`-c model_reasoning_effort`) and Claude Code (`--effort`).
// OpenCode and Pi do not. Cursor and Antigravity are added by other changes and
// are not adapters here, so they are not accepted until those commands grow a flag.
func harnessSupportsReasoningEffort(h string) bool {
	switch strings.TrimSpace(h) {
	case "codex", "claude-code":
		return true
	default:
		return false
	}
}

func isValidReasoningEffort(e string) bool {
	switch strings.TrimSpace(e) {
	case "low", "medium", "high":
		return true
	default:
		return false
	}
}

func validateGitSigning(s GitSigningConfig) error {
	for _, field := range []struct {
		name string
		val  string
	}{
		{name: "git.signing.method", val: s.Method},
		{name: "git.signing.key_env", val: s.KeyEnv},
		{name: "git.signing.key_path", val: s.KeyPath},
	} {
		if containsInlineKeyMaterial(field.val) {
			return fmt.Errorf("%s must not contain inline private key material; supply signing keys via environment variable or mounted secret file", field.name)
		}
	}

	if envName := strings.TrimSpace(s.KeyEnv); envName != "" && !isValidEnvVarName(envName) {
		return fmt.Errorf("git.signing.key_env must be a valid environment variable name, got %q", s.KeyEnv)
	}

	method := strings.ToLower(strings.TrimSpace(s.Method))
	if method != "" && method != "ssh" && method != "gpg" {
		return fmt.Errorf("git.signing.method must be one of ssh|gpg, got %q", s.Method)
	}
	if s.Enabled && method == "" {
		return errors.New("git.signing.method is required when git.signing.enabled is true (must be ssh or gpg)")
	}
	return nil
}

func containsInlineKeyMaterial(raw string) bool {
	if strings.ContainsAny(raw, "\r\n") {
		return true
	}
	return strings.Contains(strings.ToUpper(raw), "-----BEGIN")
}

func isValidEnvVarName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func validateCPULimit(raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return fmt.Errorf("invalid cpu_limit %q (expected positive number)", raw)
	}
	return nil
}

func validateMemoryLimit(raw string) error {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return nil
	}
	suffixes := []string{
		"tib", "gib", "mib", "kib",
		"tb", "gb", "mb", "kb",
		"ti", "gi", "mi", "ki",
		"t", "g", "m", "k", "b",
	}
	numPart := s
	for _, suf := range suffixes {
		if strings.HasSuffix(s, suf) {
			numPart = strings.TrimSpace(strings.TrimSuffix(s, suf))
			break
		}
	}
	v, err := strconv.ParseFloat(numPart, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return fmt.Errorf("invalid memory_limit %q (expected size like 512m or 4g)", raw)
	}
	return nil
}

func validateCronExpr(expr string) error {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return fmt.Errorf("cron expression %q must have exactly 5 fields, got %d", expr, len(fields))
	}
	bounds := [5]struct {
		name string
		min  int
		max  int
	}{
		{"minute", 0, 59},
		{"hour", 0, 23},
		{"day-of-month", 1, 31},
		{"month", 1, 12},
		{"day-of-week", 0, 7},
	}
	for i, b := range bounds {
		if err := validateCronField(fields[i], b.min, b.max); err != nil {
			return fmt.Errorf("cron %s field %q: %w", b.name, fields[i], err)
		}
	}
	return nil
}

func validateCronField(field string, minVal, maxVal int) error {
	if field == "" {
		return errors.New("empty field")
	}
	for _, part := range strings.Split(field, ",") {
		if part == "" {
			return fmt.Errorf("empty list element in %q", field)
		}
		base := part
		if slashIdx := strings.IndexByte(part, '/'); slashIdx >= 0 {
			base = part[:slashIdx]
			stepStr := part[slashIdx+1:]
			if base == "" || stepStr == "" || strings.ContainsRune(stepStr, '/') {
				return fmt.Errorf("malformed step expression %q", part)
			}
			parsedStep, err := strconv.Atoi(stepStr)
			if err != nil || parsedStep <= 0 {
				return fmt.Errorf("invalid step %q in %q", stepStr, part)
			}
		}
		switch {
		case base == "*":
		case strings.ContainsRune(base, '-'):
			dashParts := strings.Split(base, "-")
			if len(dashParts) != 2 || dashParts[0] == "" || dashParts[1] == "" {
				return fmt.Errorf("malformed range %q", base)
			}
			a, err := strconv.Atoi(dashParts[0])
			if err != nil {
				return fmt.Errorf("invalid range start %q", dashParts[0])
			}
			b, err := strconv.Atoi(dashParts[1])
			if err != nil {
				return fmt.Errorf("invalid range end %q", dashParts[1])
			}
			if a < minVal || b > maxVal || a > b {
				return fmt.Errorf("range %d-%d out of bounds [%d,%d]", a, b, minVal, maxVal)
			}
		default:
			v, err := strconv.Atoi(base)
			if err != nil {
				return fmt.Errorf("invalid value %q", base)
			}
			if v < minVal || v > maxVal {
				return fmt.Errorf("value %d out of bounds [%d,%d]", v, minVal, maxVal)
			}
		}
	}
	return nil
}

func isValidToolchainSpec(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	name := s
	if idx := strings.IndexAny(s, "@:"); idx >= 0 {
		name = strings.TrimSpace(s[:idx])
	}
	switch strings.ToLower(name) {
	case "node", "nodejs", "node.js", "python", "python3", "py", "go", "golang", "ruby", "rb", "rust", "cargo":
		return true
	default:
		return false
	}
}
