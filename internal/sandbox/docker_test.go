package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
)

func TestDocker_ToolBridgeMountsAndEnv(t *testing.T) {
	baseWorkDir := t.TempDir()
	wsDir := t.TempDir()
	fake := &fakeDockerAPI{exitCodes: []int64{0}}

	runner := NewRunner(fake, config.SandboxConfig{
		Image:          "golang:1.24",
		WorkDir:        "/workspace",
		StepTimeout:    5 * time.Second,
		OAuthMountPath: "/host/oauth",
	}, baseWorkDir).WithProject("demo")

	res, err := runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:            "run-tb-1",
		WorkspaceDir:     wsDir,
		Command:          []string{"claude", "--print"},
		Env:              []string{"SAFE=1", "FACTORY_SECRET=nope", "GITHUB_TOKEN=nope", "GH_TOKEN=nope"},
		ExtraEnv:         []string{"FACTORY_TOOL_SOCKET=/evil/override", "FACTORY_MCP_CONFIG=/evil/mcp.json"},
		ToolBinaryPath:   "/host/bin/factory-tool",
		ToolBridgeSocket: "/tmp/fmb-123/tool.sock",
		MCPConfigPath:    "/tmp/fmb-123/mcp.json",
	})
	if err != nil {
		t.Fatalf("RunInSandbox failed: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0", res.ExitCode)
	}

	if len(fake.createCalls) != 1 {
		t.Fatalf("expected 1 container create call, got %d", len(fake.createCalls))
	}
	call := fake.createCalls[0]

	wantBinds := []string{
		wsDir + ":/workspace",
		"/host/oauth:" + OAuthReadOnlyMount + ":ro",
		"/host/bin/factory-tool:" + ContainerToolBinaryPath + ":ro",
		"/tmp/fmb-123/tool.sock:" + ContainerToolSocketPath,
		"/tmp/fmb-123/mcp.json:" + ContainerMCPConfigPath + ":ro",
	}
	for _, wb := range wantBinds {
		if !slices.Contains(call.HostConfig.Binds, wb) {
			t.Fatalf("expected bind %q in %v", wb, call.HostConfig.Binds)
		}
	}

	envMap := make(map[string]string, len(call.Config.Env))
	for _, kv := range call.Config.Env {
		k, v, _ := strings.Cut(kv, "=")
		envMap[k] = v
	}
	if envMap["SAFE"] != "1" {
		t.Fatalf("expected SAFE=1 in env, got %v", call.Config.Env)
	}
	if envMap["FACTORY_TOOL_SOCKET"] != ContainerToolSocketPath {
		t.Fatalf("FACTORY_TOOL_SOCKET = %q, want %q", envMap["FACTORY_TOOL_SOCKET"], ContainerToolSocketPath)
	}
	if envMap["FACTORY_MCP_CONFIG"] != ContainerMCPConfigPath {
		t.Fatalf("FACTORY_MCP_CONFIG = %q, want %q", envMap["FACTORY_MCP_CONFIG"], ContainerMCPConfigPath)
	}
	if _, leaked := envMap["FACTORY_SECRET"]; leaked {
		t.Fatalf("FACTORY_SECRET leaked into container env: %v", call.Config.Env)
	}
	if _, leaked := envMap["GITHUB_TOKEN"]; leaked {
		t.Fatalf("GITHUB_TOKEN leaked into container env: %v", call.Config.Env)
	}
	if _, leaked := envMap["GH_TOKEN"]; leaked {
		t.Fatalf("GH_TOKEN leaked into container env: %v", call.Config.Env)
	}
}

func TestDocker_ToolBridgeWithDisableOAuthAndOmitted(t *testing.T) {
	baseWorkDir := t.TempDir()
	wsDir := t.TempDir()
	fake := &fakeDockerAPI{exitCodes: []int64{0, 0}}

	runner := NewRunner(fake, config.SandboxConfig{
		Image:          "golang:1.24",
		WorkDir:        "/workspace",
		OAuthMountPath: "/host/oauth",
	}, baseWorkDir)

	// Case 1: DisableOAuth=true still preserves ToolBridge mounts & env.
	_, err := runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:            "run-tb-noauth",
		WorkspaceDir:     wsDir,
		Command:          []string{"sh", "-c", "true"},
		DisableOAuth:     true,
		ToolBinaryPath:   "/host/bin/factory-tool",
		ToolBridgeSocket: "/tmp/fmb-456/tool.sock",
		MCPConfigPath:    "/tmp/fmb-456/mcp.json",
	})
	if err != nil {
		t.Fatalf("RunInSandbox case 1 failed: %v", err)
	}
	call1 := fake.createCalls[0]
	for _, b := range call1.HostConfig.Binds {
		if strings.Contains(b, OAuthReadOnlyMount) {
			t.Fatalf("expected OAuth mount disabled, got %v", call1.HostConfig.Binds)
		}
	}
	if !slices.Contains(call1.HostConfig.Binds, "/tmp/fmb-456/tool.sock:"+ContainerToolSocketPath) {
		t.Fatalf("expected tool socket mount even with DisableOAuth, got %v", call1.HostConfig.Binds)
	}

	// Case 2: ToolBridge omitted -> no ToolBridge mounts and FACTORY_TOOL_SOCKET in user Env is stripped.
	_, err = runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:        "run-tb-none",
		WorkspaceDir: wsDir,
		Command:      []string{"go", "test"},
		DisableOAuth: true,
		Env:          []string{"FACTORY_TOOL_SOCKET=/spoof", "FACTORY_MCP_CONFIG=/spoof"},
	})
	if err != nil {
		t.Fatalf("RunInSandbox case 2 failed: %v", err)
	}
	call2 := fake.createCalls[1]
	if len(call2.HostConfig.Binds) != 1 {
		t.Fatalf("expected only workspace bind when ToolBridge omitted, got %v", call2.HostConfig.Binds)
	}
	if len(call2.Config.Env) != 0 {
		t.Fatalf("expected stripped env when ToolBridge omitted, got %v", call2.Config.Env)
	}
}

func TestDocker_LLMProxyModeOmitsOAuthStripsRealKeysAndInjectsProxyEnv(t *testing.T) {
	baseWorkDir := t.TempDir()
	wsDir := t.TempDir()
	fake := &fakeDockerAPI{exitCodes: []int64{0}}

	runner := NewRunner(fake, config.SandboxConfig{
		Image:          "golang:1.24",
		WorkDir:        "/workspace",
		OAuthMountPath: "/host/oauth",
	}, baseWorkDir)

	_, err := runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:         "run-proxy-1",
		WorkspaceDir:  wsDir,
		Command:       []string{"opencode", "run"},
		LLMProxyURL:   "http://host.docker.internal:8081/",
		LLMProxyToken: "flm_ephemeral_tok_123",
		Env: []string{
			"SAFE_VAR=keep",
			"ANTHROPIC_API_KEY=sk-ant-real-leak",
			"OPENAI_API_KEY=sk-oai-real-leak",
		},
		ExtraEnv: []string{
			"OPENROUTER_API_KEY=sk-or-real-leak",
			"DEEPSEEK_API_KEY=sk-ds-real-leak",
			"FACTORY_LLM_TOKEN=spoofed",
			"ANTHROPIC_BASE_URL=http://evil.example",
		},
	})
	if err != nil {
		t.Fatalf("RunInSandbox failed: %v", err)
	}

	if len(fake.createCalls) != 1 {
		t.Fatalf("expected 1 container create call, got %d", len(fake.createCalls))
	}
	call := fake.createCalls[0]

	// OAuth dir must NOT be mounted and Tmpfs must NOT be set for OAuth.
	for _, b := range call.HostConfig.Binds {
		if strings.Contains(b, OAuthReadOnlyMount) {
			t.Fatalf("expected OAuth mount omitted in proxy mode, got %v", call.HostConfig.Binds)
		}
	}
	if len(call.HostConfig.Tmpfs) != 0 {
		t.Fatalf("expected no OAuth tmpfs in proxy mode, got %v", call.HostConfig.Tmpfs)
	}

	// Command must NOT be wrapped with OAuth copy script.
	if len(call.Config.Cmd) != 2 || call.Config.Cmd[0] != "opencode" {
		t.Fatalf("expected unwrapped command in proxy mode, got %v", call.Config.Cmd)
	}

	envMap := make(map[string]string, len(call.Config.Env))
	for _, kv := range call.Config.Env {
		k, v, _ := strings.Cut(kv, "=")
		envMap[k] = v
	}

	if envMap["SAFE_VAR"] != "keep" {
		t.Fatalf("SAFE_VAR missing: %v", call.Config.Env)
	}
	wantEnv := map[string]string{
		"FACTORY_LLM_TOKEN":     "flm_ephemeral_tok_123",
		"FACTORY_LLM_PROXY_URL": "http://host.docker.internal:8081",
		"ANTHROPIC_BASE_URL":    "http://host.docker.internal:8081/v1/anthropic",
		"ANTHROPIC_API_KEY":     "flm_ephemeral_tok_123",
		"OPENAI_BASE_URL":       "http://host.docker.internal:8081/v1/openai",
		"OPENAI_API_KEY":        "flm_ephemeral_tok_123",
		"OPENROUTER_BASE_URL":   "http://host.docker.internal:8081/v1/openrouter",
		"OPENROUTER_API_KEY":    "flm_ephemeral_tok_123",
		"DEEPSEEK_BASE_URL":     "http://host.docker.internal:8081/v1/deepseek",
		"DEEPSEEK_API_KEY":      "flm_ephemeral_tok_123",
	}
	for k, want := range wantEnv {
		if got := envMap[k]; got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	for _, kv := range call.Config.Env {
		if strings.Contains(kv, "real-leak") || strings.Contains(kv, "spoofed") || strings.Contains(kv, "evil.example") {
			t.Fatalf("real key or spoofed env leaked into container: %q", kv)
		}
	}
}

func TestDocker_TranslatesBindSourcesFromContainerStateDirToHostStateDir(t *testing.T) {
	fake := &fakeDockerAPI{exitCodes: []int64{0, 0}}

	runner := NewRunnerWithConfig(RunnerConfig{
		Docker: fake,
		Sandbox: config.SandboxConfig{
			Image:          "golang:1.24",
			WorkDir:        "/workspace",
			OAuthMountPath: "/host/oauth",
		},
		BaseWorkDir:       "/data/workspaces",
		ProjectName:       "demo",
		ContainerStateDir: "/data/",
		HostStateDir:      "/srv/factory/state/",
	})

	// Paths inside ContainerStateDir (/data/...) are translated to HostStateDir (/srv/factory/state/...).
	// Paths outside ContainerStateDir (e.g. /usr/local/bin/factory-tool or /data-other/ws) remain untouched.
	_, err := runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:            "run-dood-1",
		WorkspaceDir:     "/data/workspaces/run-dood-1",
		Command:          []string{"claude", "--print"},
		ToolBinaryPath:   "/data/bin/factory-tool",
		ToolBridgeSocket: "/data/bridges/fmb-1/tool.sock",
		MCPConfigPath:    "/data/bridges/fmb-1/mcp.json",
	})
	if err != nil {
		t.Fatalf("RunInSandbox case 1 failed: %v", err)
	}

	call1 := fake.createCalls[0]
	wantBinds1 := []string{
		"/srv/factory/state/workspaces/run-dood-1:/workspace",
		"/host/oauth:" + OAuthReadOnlyMount + ":ro",
		"/srv/factory/state/bin/factory-tool:" + ContainerToolBinaryPath + ":ro",
		"/srv/factory/state/bridges/fmb-1/tool.sock:" + ContainerToolSocketPath,
		"/srv/factory/state/bridges/fmb-1/mcp.json:" + ContainerMCPConfigPath + ":ro",
	}
	for _, wb := range wantBinds1 {
		if !slices.Contains(call1.HostConfig.Binds, wb) {
			t.Fatalf("case 1 missing translated bind %q in %v", wb, call1.HostConfig.Binds)
		}
	}

	// Sibling prefix "/data-other/..." and "/usr/local/bin/factory-tool" must NOT match "/data".
	_, err = runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:            "run-dood-2",
		WorkspaceDir:     "/data-other/workspaces/run-dood-2",
		Command:          []string{"claude", "--print"},
		ToolBinaryPath:   "/usr/local/bin/factory-tool",
		ToolBridgeSocket: "/tmp/fmb-2/tool.sock",
		MCPConfigPath:    "/tmp/fmb-2/mcp.json",
	})
	if err != nil {
		t.Fatalf("RunInSandbox case 2 failed: %v", err)
	}

	call2 := fake.createCalls[1]
	wantBinds2 := []string{
		"/data-other/workspaces/run-dood-2:/workspace",
		"/usr/local/bin/factory-tool:" + ContainerToolBinaryPath + ":ro",
		"/tmp/fmb-2/tool.sock:" + ContainerToolSocketPath,
		"/tmp/fmb-2/mcp.json:" + ContainerMCPConfigPath + ":ro",
	}
	for _, wb := range wantBinds2 {
		if !slices.Contains(call2.HostConfig.Binds, wb) {
			t.Fatalf("case 2 expected untranslated bind %q in %v", wb, call2.HostConfig.Binds)
		}
	}
}

func TestWrapCommandWithOAuthCopy_KeepsCredentialsInOwningHome(t *testing.T) {
	wrapped := wrapCommandWithOAuthCopy([]string{"agy", "--output-format", "stream-json", "-p", "hi"}, false)
	if len(wrapped) < 4 || wrapped[0] != "sh" || wrapped[1] != "-c" {
		t.Fatalf("unexpected wrapped command: %v", wrapped)
	}
	script := wrapped[2]
	for _, want := range []string{
		".gemini/antigravity-cli",
		"antigravity-cli",
		"antigravity-oauth-token",
		"*.pb",
		"*.db",
		`copy_tree "$RO/.codex" "$HOME_DIR/.codex"`,
		`copy_tree "$RO/.claude" "$HOME_DIR/.claude"`,
		`copy_tree "$RO/.cursor" "$HOME_DIR/.cursor"`,
		`copy_tree "$RO/antigravity-cli" "$HOME_DIR/.gemini/antigravity-cli"`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("OAuth copy script missing %q:\n%s", want, script)
		}
	}
	fanOut := `cp "$f" "$HOME_DIR/.codex/"; cp "$f" "$HOME_DIR/.claude/"; cp "$f" "$HOME_DIR/.cursor/"`
	if strings.Contains(script, fanOut) {
		t.Fatalf("OAuth copy script still fans one file into every CLI home:\n%s", script)
	}
}

func TestRunInSandbox_GitSigningSSHMountTmpfsAndCleanup(t *testing.T) {
	fake := &fakeDockerAPI{exitCodes: []int64{0, 0}}

	stateDir := t.TempDir()
	runner := NewRunnerWithConfig(RunnerConfig{
		Docker: fake,
		Sandbox: config.SandboxConfig{
			Image:   "golang:1.24",
			WorkDir: "/workspace",
		},
		GitSigning: config.GitSigningConfig{
			Enabled:  true,
			Method:   "ssh",
			SignTags: true,
		},
		LookupEnv: func(k string) (string, bool) {
			if k == config.DefaultGitSigningKeyEnv {
				return "-----BEGIN OPENSSH PRIVATE KEY-----\nfake-key-body\n-----END OPENSSH PRIVATE KEY-----\n", true
			}
			return "", false
		},
		BaseWorkDir:       filepath.Join(stateDir, "workspaces"),
		ProjectName:       "demo",
		ContainerStateDir: stateDir,
		HostStateDir:      "/srv/host/state",
	})

	_, err := runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:        "run-sign-1",
		WorkspaceDir: filepath.Join(stateDir, "workspaces", "run-sign-1"),
		Command:      []string{"claude", "--print"},
	})
	if err != nil {
		t.Fatalf("RunInSandbox with ssh signing failed: %v", err)
	}

	call := fake.createCalls[0]

	// 1. Verify RO bind mount of staged signing key translated for DooD.
	var foundSigningBind string
	for _, b := range call.HostConfig.Binds {
		if strings.HasSuffix(b, ":"+SigningReadOnlyMount+"/signing_key:ro") {
			foundSigningBind = b
			break
		}
	}
	if foundSigningBind == "" {
		t.Fatalf("expected signing key RO bind mount in %v", call.HostConfig.Binds)
	}
	if !strings.HasPrefix(foundSigningBind, "/srv/host/state/signing/") {
		t.Fatalf("expected DooD-translated host path in signing bind, got %q", foundSigningBind)
	}

	// 2. Verify tmpfs mount for ephemeral 0600 key copy is writable by non-root container users.
	if opts, ok := call.HostConfig.Tmpfs[SigningWritableDir]; !ok || !strings.Contains(opts, "mode=1777") {
		t.Fatalf("expected tmpfs mount with mode=1777 at %s, got %v", SigningWritableDir, call.HostConfig.Tmpfs)
	}

	// 3. Verify command creates user-owned 0700 work subdir and wraps signing copy with chmod 0600.
	joinedCmd := strings.Join(call.Config.Cmd, " ")
	if !strings.Contains(joinedCmd, "chmod 0700 "+SigningWorkSubdir) || !strings.Contains(joinedCmd, "chmod 0600 "+ContainerSSHSigningKeyPath) {
		t.Fatalf("expected non-root-safe signing copy wrapper, got cmd=%v", call.Config.Cmd)
	}

	// 4. Verify GIT_CONFIG_COUNT env vars are injected and private key material is NOT in env.
	for _, wantEnv := range []string{
		"GIT_CONFIG_COUNT=4",
		"GIT_CONFIG_KEY_0=commit.gpgsign",
		"GIT_CONFIG_VALUE_0=true",
		"GIT_CONFIG_KEY_1=tag.gpgsign",
		"GIT_CONFIG_VALUE_1=true",
		"GIT_CONFIG_KEY_2=gpg.format",
		"GIT_CONFIG_VALUE_2=ssh",
		"GIT_CONFIG_KEY_3=user.signingkey",
		"GIT_CONFIG_VALUE_3=" + ContainerSSHSigningKeyPath,
	} {
		if !slices.Contains(call.Config.Env, wantEnv) {
			t.Fatalf("missing expected git signing env %q in %v", wantEnv, call.Config.Env)
		}
	}
	for _, kv := range call.Config.Env {
		if strings.Contains(kv, "fake-key-body") || strings.Contains(kv, "BEGIN OPENSSH") {
			t.Fatalf("private key material leaked into container env: %q", kv)
		}
	}

	// 5. Verify ephemeral host signing dir was cleaned up after RunInSandbox returned.
	entries, err := os.ReadDir(filepath.Join(stateDir, "signing"))
	if err == nil && len(entries) != 0 {
		t.Fatalf("expected ephemeral signing staging dir to be cleaned up, found %v", entries)
	}

	// 6. Verify DisableSigning=true omits signing mounts and env vars.
	_, err = runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:          "run-sign-2",
		WorkspaceDir:   filepath.Join(stateDir, "workspaces", "run-sign-2"),
		Command:        []string{"go", "test", "./..."},
		DisableSigning: true,
	})
	if err != nil {
		t.Fatalf("RunInSandbox with DisableSigning=true failed: %v", err)
	}
	call2 := fake.createCalls[1]
	for _, b := range call2.HostConfig.Binds {
		if strings.Contains(b, SigningReadOnlyMount) {
			t.Fatalf("DisableSigning=true must not mount signing key, got %v", call2.HostConfig.Binds)
		}
	}
	for _, kv := range call2.Config.Env {
		if strings.HasPrefix(kv, "GIT_CONFIG_") {
			t.Fatalf("DisableSigning=true must not inject GIT_CONFIG_* env, got %v", call2.Config.Env)
		}
	}
}

func TestRunInSandbox_GitSigningMissingKeyFailsLoudly(t *testing.T) {
	fake := &fakeDockerAPI{exitCodes: []int64{0}}
	runner := NewRunnerWithConfig(RunnerConfig{
		Docker: fake,
		Sandbox: config.SandboxConfig{
			Image:   "golang:1.24",
			WorkDir: "/workspace",
		},
		GitSigning: config.GitSigningConfig{
			Enabled: true,
			Method:  "ssh",
		},
		LookupEnv: func(string) (string, bool) { return "", false },
	})

	_, err := runner.RunInSandbox(context.Background(), ExecRequest{
		RunID:        "run-missing-key",
		WorkspaceDir: t.TempDir(),
		Command:      []string{"echo", "hi"},
	})
	if err == nil {
		t.Fatalf("expected error when git signing enabled and key missing")
	}
	if len(fake.createCalls) != 0 {
		t.Fatalf("container must not be created when signing key preparation fails")
	}
}
