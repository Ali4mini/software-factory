package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeTempFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp file %s: %v", name, err)
	}
	return p
}

const minimalValidYAML = `
api_version: v1
project:
  name: my-web-app
  repo: owner/my-web-app
verify:
  test: "npm test"
  lint: "npm run lint"
crew:
  planner:
    tiers:
      - { model: claude-sonnet-4-6 }
  coder:
    tiers:
      - { model: claude-sonnet-4-6 }
      - { model: claude-opus-4-6, harness: codex }
  reviewer:
    tiers:
      - { model: claude-sonnet-4-6 }
`

func TestLoadConfig_DefaultsAndValidation(t *testing.T) {
	t.Run("minimal valid config applies defaults and allows optional verify.build", func(t *testing.T) {
		p := writeTempFile(t, "factory.yaml", minimalValidYAML)
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}

		if cfg.APIVersion != "v1" {
			t.Errorf("APIVersion = %q, want v1", cfg.APIVersion)
		}
		if cfg.Project.DefaultBranch != "main" {
			t.Errorf("Project.DefaultBranch = %q, want main", cfg.Project.DefaultBranch)
		}
		if cfg.Project.BranchPrefix != "factory/" {
			t.Errorf("Project.BranchPrefix = %q, want factory/", cfg.Project.BranchPrefix)
		}
		if cfg.Project.TriggerLabel != "factory" {
			t.Errorf("Project.TriggerLabel = %q, want factory", cfg.Project.TriggerLabel)
		}
		if cfg.Project.WaitingLabel != "factory:waiting-human" {
			t.Errorf("Project.WaitingLabel = %q, want factory:waiting-human", cfg.Project.WaitingLabel)
		}
		if cfg.Project.RiskyLabel != "factory:needs-human" {
			t.Errorf("Project.RiskyLabel = %q, want factory:needs-human", cfg.Project.RiskyLabel)
		}
		if cfg.Sandbox.Backend != "docker" {
			t.Errorf("Sandbox.Backend = %q, want docker", cfg.Sandbox.Backend)
		}
		if cfg.Sandbox.DevcontainerDir != ".devcontainer" {
			t.Errorf("Sandbox.DevcontainerDir = %q, want .devcontainer", cfg.Sandbox.DevcontainerDir)
		}
		if cfg.Sandbox.CPULimit != "1.0" {
			t.Errorf("Sandbox.CPULimit = %q, want 1.0", cfg.Sandbox.CPULimit)
		}
		if cfg.Sandbox.MemoryLimit != "2g" {
			t.Errorf("Sandbox.MemoryLimit = %q, want 2g", cfg.Sandbox.MemoryLimit)
		}
		if cfg.Concurrency.AgentSlots != 1 || cfg.Concurrency.VerifySlots != 2 || cfg.Concurrency.MaxSlots != 32 {
			t.Errorf("Concurrency defaults = %+v, want {AgentSlots:1 VerifySlots:2 MaxSlots:32}", cfg.Concurrency)
		}
		if cfg.Sandbox.IOWeight != 100 {
			t.Errorf("Sandbox.IOWeight = %d, want 100", cfg.Sandbox.IOWeight)
		}
		if cfg.Sandbox.WorkDir != "/workspace" {
			t.Errorf("Sandbox.WorkDir = %q, want /workspace", cfg.Sandbox.WorkDir)
		}
		if cfg.Sandbox.StepTimeout != 30*time.Minute {
			t.Errorf("Sandbox.StepTimeout = %v, want 30m", cfg.Sandbox.StepTimeout)
		}
		if cfg.Verify.Build != "" {
			t.Errorf("Verify.Build = %q, want empty", cfg.Verify.Build)
		}
		if cfg.Crew.MaxRoundsPerTier != 2 {
			t.Errorf("Crew.MaxRoundsPerTier = %d, want 2", cfg.Crew.MaxRoundsPerTier)
		}
		if cfg.Crew.Planner.Plugin != "builtin/planner" || cfg.Crew.Planner.Harness != "claude-code" {
			t.Errorf("Planner defaults = %+v", cfg.Crew.Planner)
		}
		if cfg.Crew.Coder.Tiers[1].Harness != "codex" {
			t.Errorf("Coder tier 1 harness = %q, want codex", cfg.Crew.Coder.Tiers[1].Harness)
		}
		if !cfg.Crew.Release.AutoMerge || cfg.Crew.Release.MergeMethod != "squash" {
			t.Errorf("Release defaults = %+v", cfg.Crew.Release)
		}
		if cfg.RiskPolicy.MaxFilesChanged != 25 || cfg.RiskPolicy.MaxLinesChanged != 800 || !cfg.RiskPolicy.HonorAgentRiskFlag {
			t.Errorf("RiskPolicy defaults = %+v", cfg.RiskPolicy)
		}
		if !cfg.Retro.Enabled || cfg.Retro.MaxPRsPerWeek != 3 || cfg.Retro.MinOccurrences != 3 {
			t.Errorf("Retro defaults = %+v", cfg.Retro)
		}
		if !cfg.Preemption.Enabled || cfg.Preemption.PollInterval != 10*time.Second || cfg.Preemption.MinFreeMemMB != 1024 {
			t.Errorf("Preemption defaults = %+v", cfg.Preemption)
		}
		if len(cfg.Preemption.CIProcessPatterns) != 3 || len(cfg.Preemption.CILockFiles) != 1 {
			t.Errorf("Preemption slices = patterns:%v locks:%v", cfg.Preemption.CIProcessPatterns, cfg.Preemption.CILockFiles)
		}
	})

	t.Run("full contract example parses cleanly", func(t *testing.T) {
		fullYAML := `
api_version: v1

project:
  name: my-web-app
  repo: owner/my-web-app
  default_branch: main
  branch_prefix: factory/
  trigger_label: factory
  waiting_label: factory:waiting-human
  risky_label: factory:needs-human

sandbox:
  devcontainer_dir: .devcontainer
  image: ""
  cpu_limit: "2.0"
  memory_limit: "4g"
  io_weight: 100
  work_dir: /workspace
  step_timeout: 30m
  oauth_mount_path: ""

verify:
  build: "npm run build"
  test: "npm test"
  lint: "npm run lint"
  custom:
    - name: typecheck
      command: "npx tsc --noEmit"

crew:
  max_rounds_per_tier: 2
  planner:
    plugin: builtin/planner
    harness: claude-code
    tiers:
      - { model: claude-sonnet-4-6 }
      - { model: claude-opus-4-6 }
  coder:
    plugin: builtin/coder
    harness: claude-code
    tiers:
      - { model: claude-sonnet-4-6 }
      - { model: claude-opus-4-6 }
  reviewer:
    plugin: builtin/reviewer
    harness: claude-code
    tiers:
      - { model: claude-sonnet-4-6 }
  release:
    plugin: builtin/release
    auto_merge: true
    merge_method: squash

risk_policy:
  paths:
    - "migrations/**"
    - "src/auth/**"
  labels:
    - "security"
    - "breaking-change"
    - "risky"
  max_files_changed: 25
  max_lines_changed: 800
  honor_agent_risk_flag: true

retro:
  enabled: true
  plugin: builtin/retro
  harness: claude-code
  model: claude-sonnet-4-6
  scan_cron: "0 2 * * *"
  pr_cron: "0 3 * * 1"
  max_prs_per_week: 3
  min_occurrences: 3
  core_repo: Ali4mini/software-factory

preemption:
  enabled: true
  poll_interval: 10s
  max_load_avg_ratio: 0.85
  min_free_mem_mb: 1024
  ci_process_patterns: ["Runner.Worker", "gitlab-runner", "actions-runner"]
  ci_lock_files: ["/var/run/ci-active.lock"]

plugins:
  - name: github
    source: builtin://github
    config:
      poll_interval: 20s
`
		p := writeTempFile(t, "factory.yaml", fullYAML)
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load(full contract) unexpected error: %v", err)
		}
		if cfg.Verify.Build != "npm run build" || len(cfg.Verify.Custom) != 1 || cfg.Verify.Custom[0].Name != "typecheck" {
			t.Errorf("Verify = %+v", cfg.Verify)
		}
		if len(cfg.Plugins) != 1 || cfg.Plugins[0].Name != "github" || cfg.Plugins[0].Source != "builtin://github" {
			t.Errorf("Plugins = %+v", cfg.Plugins)
		}
	})

	t.Run("explicit false and zero overrides are preserved", func(t *testing.T) {
		yml := `
api_version: v1
project:
  name: my-web-app
  repo: owner/my-web-app
verify:
  test: "npm test"
  lint: "npm run lint"
crew:
  max_rounds_per_tier: 3
  planner:
    tiers: [{ model: m1 }]
  coder:
    tiers: [{ model: m1 }]
  reviewer:
    tiers: [{ model: m1 }]
  release:
    auto_merge: false
    merge_method: rebase
risk_policy:
  max_files_changed: 0
  max_lines_changed: 0
  honor_agent_risk_flag: false
retro:
  enabled: false
preemption:
  enabled: false
  ci_process_patterns: []
`
		p := writeTempFile(t, "factory.yaml", yml)
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		if cfg.Crew.Release.AutoMerge {
			t.Errorf("expected AutoMerge=false")
		}
		if cfg.RiskPolicy.MaxFilesChanged != 0 || cfg.RiskPolicy.MaxLinesChanged != 0 || cfg.RiskPolicy.HonorAgentRiskFlag {
			t.Errorf("expected explicit zero/false RiskPolicy overrides, got %+v", cfg.RiskPolicy)
		}
		if cfg.Retro.Enabled {
			t.Errorf("expected Retro.Enabled=false")
		}
		if cfg.Preemption.Enabled || len(cfg.Preemption.CIProcessPatterns) != 0 {
			t.Errorf("expected Preemption disabled with empty patterns, got %+v", cfg.Preemption)
		}
	})

	invalidCases := []struct {
		name string
		yaml string
	}{
		{
			name: "missing api_version",
			yaml: `
project: { name: app, repo: owner/app }
verify: { test: "go test ./...", lint: "golangci-lint run" }
crew:
  planner: { tiers: [{ model: m1 }] }
  coder: { tiers: [{ model: m1 }] }
  reviewer: { tiers: [{ model: m1 }] }
`,
		},
		{
			name: "wrong api_version",
			yaml: `
api_version: v2
project: { name: app, repo: owner/app }
verify: { test: "go test ./...", lint: "golangci-lint run" }
crew:
  planner: { tiers: [{ model: m1 }] }
  coder: { tiers: [{ model: m1 }] }
  reviewer: { tiers: [{ model: m1 }] }
`,
		},
		{
			name: "missing project.name",
			yaml: `
api_version: v1
project: { repo: owner/app }
verify: { test: "go test ./...", lint: "golangci-lint run" }
crew:
  planner: { tiers: [{ model: m1 }] }
  coder: { tiers: [{ model: m1 }] }
  reviewer: { tiers: [{ model: m1 }] }
`,
		},
		{
			name: "missing project.repo",
			yaml: `
api_version: v1
project: { name: app }
verify: { test: "go test ./...", lint: "golangci-lint run" }
crew:
  planner: { tiers: [{ model: m1 }] }
  coder: { tiers: [{ model: m1 }] }
  reviewer: { tiers: [{ model: m1 }] }
`,
		},
		{
			name: "missing verify.test",
			yaml: `
api_version: v1
project: { name: app, repo: owner/app }
verify: { lint: "golangci-lint run" }
crew:
  planner: { tiers: [{ model: m1 }] }
  coder: { tiers: [{ model: m1 }] }
  reviewer: { tiers: [{ model: m1 }] }
`,
		},
		{
			name: "missing verify.lint",
			yaml: `
api_version: v1
project: { name: app, repo: owner/app }
verify: { test: "go test ./..." }
crew:
  planner: { tiers: [{ model: m1 }] }
  coder: { tiers: [{ model: m1 }] }
  reviewer: { tiers: [{ model: m1 }] }
`,
		},
		{
			name: "empty tiers for coder",
			yaml: `
api_version: v1
project: { name: app, repo: owner/app }
verify: { test: "go test ./...", lint: "golangci-lint run" }
crew:
  planner: { tiers: [{ model: m1 }] }
  coder: { tiers: [] }
  reviewer: { tiers: [{ model: m1 }] }
`,
		},
		{
			name: "unknown YAML field fails",
			yaml: minimalValidYAML + "\nunknown_top_level: true\n",
		},
		{
			name: "invalid step_timeout duration fails",
			yaml: minimalValidYAML + "\nsandbox:\n  step_timeout: bogus\n",
		},
		{
			name: "non-positive step_timeout fails",
			yaml: minimalValidYAML + "\nsandbox:\n  step_timeout: -1m\n",
		},
		{
			name: "non-positive preemption poll_interval fails",
			yaml: minimalValidYAML + "\npreemption:\n  enabled: true\n  poll_interval: 0s\n",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTempFile(t, "factory.yaml", tc.yaml)
			if _, err := Load(p); err == nil {
				t.Fatalf("Load() expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestLoadConfig_InvalidMergeMethod(t *testing.T) {
	for _, valid := range []string{"squash", "merge", "rebase"} {
		yml := minimalValidYAML + "\n  release:\n    merge_method: " + valid + "\n"
		p := writeTempFile(t, "factory.yaml", yml)
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load() with merge_method=%s failed: %v", valid, err)
		}
		if cfg.Crew.Release.MergeMethod != valid {
			t.Errorf("MergeMethod = %q, want %q", cfg.Crew.Release.MergeMethod, valid)
		}
	}

	for _, invalid := range []string{"fast-forward", "ff-only", `""`} {
		yml := minimalValidYAML + "\n  release:\n    merge_method: " + invalid + "\n"
		p := writeTempFile(t, "factory.yaml", yml)
		if _, err := Load(p); err == nil {
			t.Fatalf("Load() expected error for merge_method=%s, got nil", invalid)
		}
	}
}

func TestLoadLock_ValidatesPinnedDigests(t *testing.T) {
	validLock := `
api_version: v1
core_version: "0.1.0"
plugins:
  - name: open-code-review
    source: https://github.com/agency/factory-plugin-open-code-review.git
    version: "1.4.0"
    commit: "9f3c2a1b4d8e7f6a5b4c3d2e1f0a9b8c7d6e5f4a"
    image_digest: "sha256:0000000000000000000000000000000000000000000000000000000000000000"
    manifest_sha256: "sha256:1111111111111111111111111111111111111111111111111111111111111111"
    api: "^1"
    granted_permissions:
      network: ["api.github.com"]
      secrets: ["REVIEW_API_KEY"]
      filesystem: "run-workspace-ro"
`
	p := writeTempFile(t, "factory.lock", validLock)
	lock, err := LoadLock(p)
	if err != nil {
		t.Fatalf("LoadLock() unexpected error: %v", err)
	}
	if lock.APIVersion != "v1" || lock.CoreVersion != "0.1.0" {
		t.Errorf("lock header = %+v", lock)
	}
	if len(lock.Plugins) != 1 {
		t.Fatalf("len(Plugins) = %d, want 1", len(lock.Plugins))
	}
	got := lock.Plugins[0]
	if got.API != "^1" || got.Commit != "9f3c2a1b4d8e7f6a5b4c3d2e1f0a9b8c7d6e5f4a" {
		t.Errorf("plugin = %+v", got)
	}
	if got.ImageDigest == "" || got.ManifestSHA256 == "" {
		t.Errorf("expected pinned digests, got %+v", got)
	}
	if got.GrantedPermissions.Filesystem != "run-workspace-ro" || len(got.GrantedPermissions.Network) != 1 {
		t.Errorf("granted_permissions = %+v", got.GrantedPermissions)
	}

	invalidLocks := []struct {
		name string
		yaml string
	}{
		{
			name: "missing image_digest",
			yaml: `
api_version: v1
core_version: "0.1.0"
plugins:
  - name: open-code-review
    source: https://github.com/agency/factory-plugin-open-code-review.git
    version: "1.4.0"
    commit: "9f3c2a1b4d8e7f6a5b4c3d2e1f0a9b8c7d6e5f4a"
    manifest_sha256: "sha256:1111111111111111111111111111111111111111111111111111111111111111"
    api: "^1"
`,
		},
		{
			name: "missing manifest_sha256",
			yaml: `
api_version: v1
core_version: "0.1.0"
plugins:
  - name: open-code-review
    source: https://github.com/agency/factory-plugin-open-code-review.git
    version: "1.4.0"
    commit: "9f3c2a1b4d8e7f6a5b4c3d2e1f0a9b8c7d6e5f4a"
    image_digest: "sha256:0000000000000000000000000000000000000000000000000000000000000000"
    api: "^1"
`,
		},
		{
			name: "incompatible api ^2",
			yaml: `
api_version: v1
core_version: "0.1.0"
plugins:
  - name: open-code-review
    source: https://github.com/agency/factory-plugin-open-code-review.git
    version: "1.4.0"
    commit: "9f3c2a1b4d8e7f6a5b4c3d2e1f0a9b8c7d6e5f4a"
    image_digest: "sha256:0000000000000000000000000000000000000000000000000000000000000000"
    manifest_sha256: "sha256:1111111111111111111111111111111111111111111111111111111111111111"
    api: "^2"
`,
		},
		{
			name: "unknown lock field",
			yaml: validLock + "\nextra_field: bad\n",
		},
	}

	for _, tc := range invalidLocks {
		t.Run(tc.name, func(t *testing.T) {
			lp := writeTempFile(t, "factory.lock", tc.yaml)
			if _, err := LoadLock(lp); err == nil {
				t.Fatalf("LoadLock() expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestLoadConfig_PerTierAndRoleHarnessValidation(t *testing.T) {
	t.Run("accepts opencode and pi at role and tier levels", func(t *testing.T) {
		yml := `
api_version: v1
project:
  name: my-app
  repo: owner/my-app
verify:
  test: "go test ./..."
  lint: "golangci-lint run"
crew:
  planner:
    harness: pi
    tiers:
      - { model: deepseek-chat }
  coder:
    harness: opencode
    tiers:
      - { model: deepseek-reasoner, harness: opencode }
      - { model: deepseek-chat, harness: pi }
      - { model: claude-opus-4-6, harness: claude-code }
      - { model: gpt-5.3-codex, harness: codex }
  reviewer:
    harness: claude-code
    tiers:
      - { model: claude-sonnet-4-6 }
retro:
  enabled: true
  harness: opencode
  model: deepseek-reasoner
`
		p := writeTempFile(t, "factory.yaml", yml)
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		if cfg.Crew.Planner.Harness != "pi" {
			t.Errorf("Planner.Harness = %q, want pi", cfg.Crew.Planner.Harness)
		}
		if cfg.Crew.Coder.Harness != "opencode" {
			t.Errorf("Coder.Harness = %q, want opencode", cfg.Crew.Coder.Harness)
		}
		if cfg.Crew.Coder.Tiers[0].Harness != "opencode" || cfg.Crew.Coder.Tiers[1].Harness != "pi" ||
			cfg.Crew.Coder.Tiers[2].Harness != "claude-code" || cfg.Crew.Coder.Tiers[3].Harness != "codex" {
			t.Errorf("unexpected tier harnesses: %+v", cfg.Crew.Coder.Tiers)
		}
		if cfg.Retro.Harness != "opencode" {
			t.Errorf("Retro.Harness = %q, want opencode", cfg.Retro.Harness)
		}
	})

	invalidHarnessCases := []struct {
		name string
		yml  string
	}{
		{
			name: "unknown role harness",
			yml: `
api_version: v1
project: { name: app, repo: owner/app }
verify: { test: "go test ./...", lint: "golangci-lint run" }
crew:
  planner: { tiers: [{ model: m1 }] }
  coder: { harness: unknown-cli, tiers: [{ model: m1 }] }
  reviewer: { tiers: [{ model: m1 }] }
`,
		},
		{
			name: "unknown tier harness",
			yml: `
api_version: v1
project: { name: app, repo: owner/app }
verify: { test: "go test ./...", lint: "golangci-lint run" }
crew:
  planner: { tiers: [{ model: m1 }] }
  coder:
    harness: opencode
    tiers:
      - { model: deepseek-reasoner, harness: opencode }
      - { model: bad-model, harness: invalid-harness }
  reviewer: { tiers: [{ model: m1 }] }
`,
		},
		{
			name: "unknown retro harness",
			yml: `
api_version: v1
project: { name: app, repo: owner/app }
verify: { test: "go test ./...", lint: "golangci-lint run" }
crew:
  planner: { tiers: [{ model: m1 }] }
  coder: { tiers: [{ model: m1 }] }
  reviewer: { tiers: [{ model: m1 }] }
retro:
  enabled: true
  harness: bogus-harness
`,
		},
	}

	for _, tc := range invalidHarnessCases {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTempFile(t, "factory.yaml", tc.yml)
			if _, err := Load(p); err == nil {
				t.Fatalf("Load() expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestWriteLock_DeterministicRoundTrip(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "sub", "factory.lock")
	lf := &Lockfile{
		APIVersion:  "v1",
		CoreVersion: "0.2.0",
		Plugins: []LockedPlugin{
			{
				Name:           "zeta-plugin",
				Source:         "https://example.com/zeta.git",
				Version:        "1.0.0",
				Commit:         "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				ImageDigest:    "sha256:0000000000000000000000000000000000000000000000000000000000000000",
				ManifestSHA256: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
				API:            "^1",
				GrantedPermissions: GrantedPermissions{
					Network:    []string{"b.example.com", "a.example.com"},
					Secrets:    []string{"Z_KEY", "A_KEY"},
					Filesystem: "none",
				},
			},
			{
				Name:           "alpha-plugin",
				Source:         "https://example.com/alpha.git",
				Version:        "2.1.0",
				Commit:         "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				ImageDigest:    "sha256:2222222222222222222222222222222222222222222222222222222222222222",
				ManifestSHA256: "sha256:3333333333333333333333333333333333333333333333333333333333333333",
				API:            "^1",
				GrantedPermissions: GrantedPermissions{
					Filesystem: "run-workspace-ro",
				},
			},
		},
	}

	if err := WriteLock(lockPath, lf); err != nil {
		t.Fatalf("WriteLock() error = %v", err)
	}
	firstBytes, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadLock(lockPath)
	if err != nil {
		t.Fatalf("LoadLock() error = %v", err)
	}
	if len(loaded.Plugins) != 2 || loaded.Plugins[0].Name != "alpha-plugin" || loaded.Plugins[1].Name != "zeta-plugin" {
		t.Fatalf("expected sorted plugins [alpha-plugin, zeta-plugin], got %+v", loaded.Plugins)
	}
	if loaded.Plugins[1].GrantedPermissions.Network[0] != "a.example.com" || loaded.Plugins[1].GrantedPermissions.Secrets[0] != "A_KEY" {
		t.Fatalf("expected sorted permissions, got %+v", loaded.Plugins[1].GrantedPermissions)
	}

	// Second write produces identical bytes.
	if err := WriteLock(lockPath, lf); err != nil {
		t.Fatalf("second WriteLock() error = %v", err)
	}
	secondBytes, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(firstBytes) != string(secondBytes) {
		t.Fatalf("WriteLock not deterministic:\nfirst:\n%s\nsecond:\n%s", firstBytes, secondBytes)
	}
}

func TestLoadConfig_AntigravityHarnessSelectableAcrossRolesAndTiers(t *testing.T) {
	yml := `
api_version: v1
project:
  name: agy-app
  repo: acme/agy-app
sandbox:
  oauth_mount_path: /srv/factory-auth/antigravity
verify:
  test: "go test ./..."
  lint: "golangci-lint run"
crew:
  planner:
    harness: antigravity
    tiers:
      - model: gemini-3.8-flash
      - model: gemini-4-neon
  coder:
    harness: antigravity
    tiers:
      - model: gemini-3.8-flash
      - model: gemini-4-neon
        harness: antigravity
  reviewer:
    harness: antigravity
    tiers:
      - model: gemini-4-neon
retro:
  enabled: true
  harness: antigravity
  model: gemini-4-neon
`
	p := writeTempFile(t, "factory.yaml", yml)
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load() with antigravity harness failed: %v", err)
	}
	if cfg.Crew.Planner.Harness != "antigravity" || cfg.Crew.Coder.Harness != "antigravity" || cfg.Crew.Reviewer.Harness != "antigravity" || cfg.Retro.Harness != "antigravity" {
		t.Fatalf("expected antigravity harness across roles, got planner=%q coder=%q reviewer=%q retro=%q",
			cfg.Crew.Planner.Harness, cfg.Crew.Coder.Harness, cfg.Crew.Reviewer.Harness, cfg.Retro.Harness)
	}
	if len(cfg.Crew.Coder.Tiers) != 2 || cfg.Crew.Coder.Tiers[0].Model != "gemini-3.8-flash" || cfg.Crew.Coder.Tiers[1].Model != "gemini-4-neon" {
		t.Fatalf("unexpected coder tiers: %+v", cfg.Crew.Coder.Tiers)
	}
}
func TestLoadConfig_CursorHarnessSelectable(t *testing.T) {
	yml := `
api_version: v1
project:
  name: cursor-app
  repo: acme/cursor-app
sandbox:
  image: factory-sandbox-cursor-app:latest
verify:
  test: "go test ./..."
  lint: "golangci-lint run"
crew:
  planner:
    harness: cursor
    tiers:
      - model: grok-4.7
  coder:
    harness: cursor
    tiers:
      - model: composer-2.5
      - model: grok-4.7
  reviewer:
    harness: cursor
    tiers:
      - model: composer-2.5
retro:
  enabled: true
  harness: cursor
  model: grok-4.7
`
	p := writeTempFile(t, "factory.yaml", yml)
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load() with cursor harness failed: %v", err)
	}
	if cfg.Crew.Planner.Tiers[0].Model != "grok-4.7" {
		t.Fatalf("planner model = %q, want grok-4.7", cfg.Crew.Planner.Tiers[0].Model)
	}
	if cfg.Crew.Coder.Tiers[0].Model != "composer-2.5" || cfg.Crew.Coder.Tiers[1].Model != "grok-4.7" {
		t.Fatalf("coder tiers = %+v", cfg.Crew.Coder.Tiers)
	}
	if cfg.Crew.Coder.Harness != "cursor" || cfg.Retro.Harness != "cursor" {
		t.Fatalf("harness coder=%q retro=%q", cfg.Crew.Coder.Harness, cfg.Retro.Harness)
	}
}

func TestLoadConfig_ExampleCursorCrew(t *testing.T) {
	cfg, err := Load(filepath.Join("..", "..", "examples", "factory.cursor.yaml"))
	if err != nil {
		t.Fatalf("Load(examples/factory.cursor.yaml) = %v", err)
	}
	if cfg.Crew.Coder.Harness != "cursor" || cfg.Crew.Coder.Tiers[0].Model != "composer-2.5" {
		t.Fatalf("coder = %+v", cfg.Crew.Coder)
	}
	if cfg.Crew.Planner.Harness != "cursor" || cfg.Crew.Planner.Tiers[0].Model != "grok-4.7" {
		t.Fatalf("planner = %+v", cfg.Crew.Planner)
	}
	if len(cfg.Crew.Coder.Tiers) < 2 || cfg.Crew.Coder.Tiers[1].Model != "grok-4.7" {
		t.Fatalf("coder escalation = %+v", cfg.Crew.Coder.Tiers)
	}
}

func TestConfig_ReasoningEffortAndHarnessArgs(t *testing.T) {
	t.Run("valid reasoning_effort values and harness_args", func(t *testing.T) {
		yml := `
api_version: v1
project:
  name: komak
  repo: owner/komak
verify:
  test: "go test ./..."
  lint: "golangci-lint run"
crew:
  planner:
    harness: codex
    harness_args: ["--no-daemon"]
    tiers:
      - { model: sol-6.2, reasoning_effort: low }
      - { model: sol-6.2, reasoning_effort: high }
  coder:
    harness: codex
    harness_args: ["--no-daemon", "--profile", "ci"]
    tiers:
      - { model: sol-6.2, reasoning_effort: low }
      - { model: sol-6.2, reasoning_effort: medium }
      - { model: sol-6.2, reasoning_effort: high }
  reviewer:
    harness: codex
    tiers:
      - { model: sol-6.2 }
retro:
  enabled: true
  harness: codex
  model: sol-6.2
  reasoning_effort: medium
  harness_args: ["--no-daemon"]
`
		p := writeTempFile(t, "factory.yaml", yml)
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}

		if len(cfg.Crew.Planner.HarnessArgs) != 1 || cfg.Crew.Planner.HarnessArgs[0] != "--no-daemon" {
			t.Errorf("Planner.HarnessArgs = %v, want [--no-daemon]", cfg.Crew.Planner.HarnessArgs)
		}
		if cfg.Crew.Planner.Tiers[0].ReasoningEffort != "low" || cfg.Crew.Planner.Tiers[1].ReasoningEffort != "high" {
			t.Errorf("Planner.Tiers = %+v, want low/high reasoning_effort", cfg.Crew.Planner.Tiers)
		}
		if len(cfg.Crew.Coder.HarnessArgs) != 3 || cfg.Crew.Coder.HarnessArgs[0] != "--no-daemon" || cfg.Crew.Coder.HarnessArgs[2] != "ci" {
			t.Errorf("Coder.HarnessArgs = %v, want [--no-daemon --profile ci]", cfg.Crew.Coder.HarnessArgs)
		}
		if cfg.Crew.Coder.Tiers[1].ReasoningEffort != "medium" {
			t.Errorf("Coder.Tiers[1].ReasoningEffort = %q, want medium", cfg.Crew.Coder.Tiers[1].ReasoningEffort)
		}
		if cfg.Crew.Reviewer.Tiers[0].ReasoningEffort != "" {
			t.Errorf("Reviewer.Tiers[0].ReasoningEffort = %q, want empty", cfg.Crew.Reviewer.Tiers[0].ReasoningEffort)
		}
		if len(cfg.Crew.Reviewer.HarnessArgs) != 0 {
			t.Errorf("Reviewer.HarnessArgs = %v, want empty", cfg.Crew.Reviewer.HarnessArgs)
		}
		if cfg.Retro.ReasoningEffort != "medium" {
			t.Errorf("Retro.ReasoningEffort = %q, want medium", cfg.Retro.ReasoningEffort)
		}
		if len(cfg.Retro.HarnessArgs) != 1 || cfg.Retro.HarnessArgs[0] != "--no-daemon" {
			t.Errorf("Retro.HarnessArgs = %v, want [--no-daemon]", cfg.Retro.HarnessArgs)
		}
	})

	invalidCases := []struct {
		name string
		yml  string
	}{
		{
			name: "invalid coder tier reasoning_effort",
			yml: `
api_version: v1
project: { name: app, repo: owner/app }
verify: { test: "go test ./...", lint: "golangci-lint run" }
crew:
  planner: { tiers: [{ model: sol-6.2 }] }
  coder:
    harness: codex
    tiers:
      - { model: sol-6.2, reasoning_effort: turbo }
  reviewer: { tiers: [{ model: sol-6.2 }] }
`,
		},
		{
			name: "opencode tier cannot set reasoning_effort",
			yml: `
api_version: v1
project: { name: app, repo: owner/app }
verify: { test: "go test ./...", lint: "golangci-lint run" }
crew:
  planner:
    harness: codex
    tiers:
      - { model: sol-6.2, harness: opencode, reasoning_effort: high }
  coder: { tiers: [{ model: sol-6.2 }] }
  reviewer: { tiers: [{ model: sol-6.2 }] }
`,
		},
		{
			name: "pi role cannot set reasoning_effort",
			yml: `
api_version: v1
project: { name: app, repo: owner/app }
verify: { test: "go test ./...", lint: "golangci-lint run" }
crew:
  planner: { tiers: [{ model: sol-6.2 }] }
  coder:
    harness: pi
    tiers:
      - { model: deepseek-chat, reasoning_effort: low }
  reviewer: { tiers: [{ model: sol-6.2 }] }
`,
		},
		{
			name: "reasoning_effort is case-sensitive",
			yml: `
api_version: v1
project: { name: app, repo: owner/app }
verify: { test: "go test ./...", lint: "golangci-lint run" }
crew:
  planner: { harness: codex, tiers: [{ model: sol-6.2, reasoning_effort: Low }] }
  coder: { tiers: [{ model: sol-6.2 }] }
  reviewer: { tiers: [{ model: sol-6.2 }] }
`,
		},
		{
			name: "invalid retro reasoning_effort",
			yml: `
api_version: v1
project: { name: app, repo: owner/app }
verify: { test: "go test ./...", lint: "golangci-lint run" }
crew:
  planner: { tiers: [{ model: sol-6.2 }] }
  coder: { tiers: [{ model: sol-6.2 }] }
  reviewer: { tiers: [{ model: sol-6.2 }] }
retro:
  enabled: true
  harness: codex
  model: sol-6.2
  reasoning_effort: extreme
`,
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTempFile(t, "factory.yaml", tc.yml)
			if _, err := Load(p); err == nil {
				t.Fatalf("Load() expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestLoadConfig_GitSigning(t *testing.T) {
	t.Run("disabled by default with sign_tags true", func(t *testing.T) {
		p := writeTempFile(t, "factory.yaml", minimalValidYAML)
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.Git.Signing.Enabled {
			t.Fatalf("expected git.signing.enabled=false by default")
		}
		if !cfg.Git.Signing.SignTags {
			t.Fatalf("expected git.signing.sign_tags=true by default")
		}
		if got := cfg.Git.Signing.EffectiveKeyEnv(); got != DefaultGitSigningKeyEnv {
			t.Fatalf("EffectiveKeyEnv() = %q, want %q", got, DefaultGitSigningKeyEnv)
		}
	})

	t.Run("valid ssh signing with key_env and sign_tags false", func(t *testing.T) {
		yamlData := minimalValidYAML + `
git:
  signing:
    enabled: true
    method: ssh
    key_env: MY_SIGNING_KEY
    sign_tags: false
`
		p := writeTempFile(t, "factory.yaml", yamlData)
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if !cfg.Git.Signing.Enabled || cfg.Git.Signing.Method != "ssh" || cfg.Git.Signing.KeyEnv != "MY_SIGNING_KEY" || cfg.Git.Signing.SignTags {
			t.Fatalf("unexpected git.signing config: %+v", cfg.Git.Signing)
		}
		if got := cfg.Git.Signing.EffectiveKeyEnv(); got != "MY_SIGNING_KEY" {
			t.Fatalf("EffectiveKeyEnv() = %q, want MY_SIGNING_KEY", got)
		}
	})

	t.Run("valid gpg signing with key_path", func(t *testing.T) {
		yamlData := minimalValidYAML + `
git:
  signing:
    enabled: true
    method: gpg
    key_path: /run/secrets/gpg_signing_key
`
		p := writeTempFile(t, "factory.yaml", yamlData)
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if !cfg.Git.Signing.Enabled || cfg.Git.Signing.Method != "gpg" || cfg.Git.Signing.KeyPath != "/run/secrets/gpg_signing_key" || !cfg.Git.Signing.SignTags {
			t.Fatalf("unexpected git.signing config: %+v", cfg.Git.Signing)
		}
	})

	t.Run("rejects enabled without method", func(t *testing.T) {
		yamlData := minimalValidYAML + `
git:
  signing:
    enabled: true
`
		p := writeTempFile(t, "factory.yaml", yamlData)
		if _, err := Load(p); err == nil {
			t.Fatalf("expected error when git.signing.enabled=true without method")
		}
	})

	t.Run("rejects invalid method", func(t *testing.T) {
		yamlData := minimalValidYAML + `
git:
  signing:
    enabled: true
    method: x509
`
		p := writeTempFile(t, "factory.yaml", yamlData)
		if _, err := Load(p); err == nil {
			t.Fatalf("expected error for unsupported git.signing.method")
		}
	})

	t.Run("rejects inline private key in key_env or key_path", func(t *testing.T) {
		cases := []string{
			minimalValidYAML + `
git:
  signing:
    enabled: true
    method: ssh
    key_env: "-----BEGIN OPENSSH PRIVATE KEY-----"
`,
			minimalValidYAML + `
git:
  signing:
    enabled: false
    key_path: |
      -----BEGIN OPENSSH PRIVATE KEY-----
      b3BlbnNzaC1rZXktdjE=
      -----END OPENSSH PRIVATE KEY-----
`,
			minimalValidYAML + `
git:
  signing:
    enabled: true
    method: ssh
    key_env: "/run/secrets/not-an-env-name"
`,
		}
		for i, tc := range cases {
			p := writeTempFile(t, "factory.yaml", tc)
			if _, err := Load(p); err == nil {
				t.Fatalf("case %d: expected validation error for inline key / invalid key_env", i)
			}
		}
	})
}

func TestWriteConfig_RoundTripAndModePreservation(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "factory.yaml")
	if err := os.WriteFile(cfgPath, []byte("placeholder"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := defaultConfig()
	cfg.APIVersion = "v1"
	cfg.Project.Name = "demo-app"
	cfg.Project.Repo = "acme/demo-app"
	cfg.Verify.Test = "go test ./..."
	cfg.Verify.Lint = "golangci-lint run"
	cfg.Crew.Planner.Tiers = []ModelTier{{Model: "claude-sonnet-4-6"}}
	cfg.Crew.Coder.Tiers = []ModelTier{{Model: "claude-sonnet-4-6"}, {Model: "claude-opus-4-6", Harness: "claude-code"}}
	cfg.Crew.Reviewer.Tiers = []ModelTier{{Model: "claude-sonnet-4-6"}}
	cfg.RiskPolicy.Paths = []string{"internal/auth/**"}
	cfg.Plugins = []PluginDecl{{Name: "github", Source: "builtin://github", Config: map[string]any{"retries": 3}}}

	if err := Write(cfgPath, &cfg); err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected file mode 0600 preserved, got %o", info.Mode().Perm())
	}

	reloaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load() after Write() error = %v", err)
	}
	if reloaded.Project.Name != "demo-app" || reloaded.Crew.Coder.Tiers[1].Model != "claude-opus-4-6" {
		t.Fatalf("unexpected reloaded config: %+v", reloaded)
	}

	// Invalid config must be rejected without modifying the file.
	origBytes, _ := os.ReadFile(cfgPath)
	bad := reloaded.Clone()
	bad.Crew.Coder.Harness = "invalid-harness"
	if err := Write(cfgPath, bad); err == nil {
		t.Fatal("expected Write() to fail for invalid config")
	}
	afterBytes, _ := os.ReadFile(cfgPath)
	if string(origBytes) != string(afterBytes) {
		t.Fatal("factory.yaml was modified despite validation error")
	}
}

func TestConfigClone_DeepCopy(t *testing.T) {
	cfg := defaultConfig()
	cfg.APIVersion = "v1"
	cfg.RiskPolicy.Paths = []string{"auth/**"}
	cfg.Crew.Coder.Tiers = []ModelTier{{Model: "m1"}}
	cfg.Plugins = []PluginDecl{{
		Name:   "custom",
		Source: "https://example.com/custom",
		Config: map[string]any{"nested": map[string]any{"k": "v"}},
	}}

	cloned := cfg.Clone()
	cloned.RiskPolicy.Paths[0] = "changed/**"
	cloned.Crew.Coder.Tiers[0].Model = "m2"
	cloned.Plugins[0].Config["nested"].(map[string]any)["k"] = "mutated"

	if cfg.RiskPolicy.Paths[0] != "auth/**" {
		t.Fatal("Clone() aliased RiskPolicy.Paths")
	}
	if cfg.Crew.Coder.Tiers[0].Model != "m1" {
		t.Fatal("Clone() aliased Crew.Coder.Tiers")
	}
	if cfg.Plugins[0].Config["nested"].(map[string]any)["k"] != "v" {
		t.Fatal("Clone() aliased Plugins.Config nested map")
	}
}

func TestValidate_CronResourceLimitsAndDuplicatePlugins(t *testing.T) {
	base := func() Config {
		cfg := defaultConfig()
		cfg.APIVersion = "v1"
		cfg.Project.Name = "demo"
		cfg.Project.Repo = "acme/demo"
		cfg.Verify.Test = "go test ./..."
		cfg.Verify.Lint = "golangci-lint run"
		cfg.Crew.Planner.Tiers = []ModelTier{{Model: "claude-sonnet-4-6"}}
		cfg.Crew.Coder.Tiers = []ModelTier{{Model: "claude-sonnet-4-6"}}
		cfg.Crew.Reviewer.Tiers = []ModelTier{{Model: "claude-sonnet-4-6"}}
		return cfg
	}

	valid := base()
	valid.Sandbox.CPULimit = "2.5"
	valid.Sandbox.MemoryLimit = "4GiB"
	valid.Retro.ScanCron = "*/15 2 * * 1-5"
	valid.Retro.PRCron = "0 3 * * 7"
	valid.Plugins = []PluginDecl{
		{Name: "github", Source: "builtin://github"},
		{Name: "metrics", Source: "https://example.com/metrics"},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("expected valid config to pass, got: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"bad cpu_limit text", func(c *Config) { c.Sandbox.CPULimit = "two" }},
		{"negative cpu_limit", func(c *Config) { c.Sandbox.CPULimit = "-1.5" }},
		{"zero cpu_limit", func(c *Config) { c.Sandbox.CPULimit = "0" }},
		{"bad memory_limit unit", func(c *Config) { c.Sandbox.MemoryLimit = "4xb" }},
		{"negative memory_limit", func(c *Config) { c.Sandbox.MemoryLimit = "-512m" }},
		{"zero memory_limit", func(c *Config) { c.Sandbox.MemoryLimit = "0g" }},
		{"bad scan_cron fields", func(c *Config) { c.Retro.ScanCron = "0 2 * *" }},
		{"out of bounds scan_cron", func(c *Config) { c.Retro.ScanCron = "61 2 * * *" }},
		{"bad pr_cron step", func(c *Config) { c.Retro.PRCron = "*/0 3 * * 1" }},
		{"duplicate plugin name", func(c *Config) {
			c.Plugins = []PluginDecl{
				{Name: "github", Source: "builtin://github"},
				{Name: "github", Source: "https://example.com/gh"},
			}
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base()
			tc.mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatalf("expected Validate() error for %s, got nil", tc.name)
			}
		})
	}
}

func TestLoadConfig_TwoTierConcurrencyAndSandboxBackend(t *testing.T) {
	t.Run("accepts two-tier concurrency and host sandbox backend", func(t *testing.T) {
		yml := minimalValidYAML + `
concurrency:
  agent_slots: 12
  verify_slots: 2
  max_slots: 32
sandbox:
  backend: host
`
		p := writeTempFile(t, "factory.yaml", yml)
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		if cfg.Concurrency.AgentSlots != 12 || cfg.Concurrency.VerifySlots != 2 || cfg.Concurrency.MaxSlots != 32 {
			t.Fatalf("unexpected concurrency config: %+v", cfg.Concurrency)
		}
		if cfg.Sandbox.Backend != "host" {
			t.Fatalf("Sandbox.Backend = %q, want host", cfg.Sandbox.Backend)
		}
	})

	t.Run("rejects invalid sandbox backend", func(t *testing.T) {
		yml := minimalValidYAML + `
sandbox:
  backend: podman
`
		p := writeTempFile(t, "factory.yaml", yml)
		if _, err := Load(p); err == nil {
			t.Fatalf("expected error for invalid sandbox.backend")
		}
	})

	t.Run("rejects concurrency agent_slots exceeding max_slots", func(t *testing.T) {
		yml := minimalValidYAML + `
concurrency:
  agent_slots: 16
  verify_slots: 2
  max_slots: 10
`
		p := writeTempFile(t, "factory.yaml", yml)
		if _, err := Load(p); err == nil {
			t.Fatalf("expected error when agent_slots > max_slots")
		}
	})

	t.Run("rejects non-positive verify_slots", func(t *testing.T) {
		yml := minimalValidYAML + `
concurrency:
  verify_slots: 0
`
		p := writeTempFile(t, "factory.yaml", yml)
		if _, err := Load(p); err == nil {
			t.Fatalf("expected error for verify_slots: 0")
		}
	})
}

func TestChatConfigValidation(t *testing.T) {
	baseValid := func() Config {
		cfg := defaultConfig()
		cfg.APIVersion = "v1"
		cfg.Project.Name = "demo"
		cfg.Project.Repo = "acme/demo"
		cfg.Verify.Test = "go test ./..."
		cfg.Verify.Lint = "golangci-lint run"
		cfg.Crew.Planner.Tiers = []ModelTier{{Model: "claude-sonnet-4-6"}}
		cfg.Crew.Coder.Tiers = []ModelTier{{Model: "claude-sonnet-4-6"}}
		cfg.Crew.Reviewer.Tiers = []ModelTier{{Model: "claude-sonnet-4-6"}}
		return cfg
	}

	t.Run("accepts valid chat config", func(t *testing.T) {
		cfg := baseValid()
		cfg.Chat = ChatConfig{
			Enabled:         true,
			Plugin:          "builtin/chat",
			Harness:         "codex",
			Model:           "gpt-5-mini",
			ReasoningEffort: "low",
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("rejects invalid chat.plugin", func(t *testing.T) {
		cfg := baseValid()
		cfg.Chat = ChatConfig{Enabled: true, Plugin: "builtin/"}
		if err := cfg.Validate(); err == nil {
			t.Fatalf("expected error for invalid chat.plugin")
		}
	})

	t.Run("rejects invalid chat.harness", func(t *testing.T) {
		cfg := baseValid()
		cfg.Chat = ChatConfig{Enabled: true, Harness: "unknown-cli"}
		if err := cfg.Validate(); err == nil {
			t.Fatalf("expected error for invalid chat.harness")
		}
	})

	t.Run("rejects chat.model without chat.harness", func(t *testing.T) {
		cfg := baseValid()
		cfg.Chat = ChatConfig{Enabled: true, Model: "claude-haiku-4-5"}
		if err := cfg.Validate(); err == nil {
			t.Fatalf("expected error for chat.model without chat.harness")
		}
	})

	t.Run("rejects unsupported chat.reasoning_effort", func(t *testing.T) {
		cfg := baseValid()
		cfg.Chat = ChatConfig{Enabled: true, Harness: "opencode", Model: "m1", ReasoningEffort: "high"}
		if err := cfg.Validate(); err == nil {
			t.Fatalf("expected error for chat.reasoning_effort on opencode")
		}
	})
}
