package sandbox

import (
	"context"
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
