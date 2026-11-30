package statemachine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/store"
)

type hostPathCheckAdapter struct{}

func (hostPathCheckAdapter) Name() string { return "claude-code" }

func (hostPathCheckAdapter) BuildCommand(inv harness.Invocation) ([]string, error) {
	// Execute a real shell command on the host that verifies PromptFile and MCPConfigPath
	// exist at the exact paths passed in inv, and prints PWD + prompt content + mcp content.
	script := fmt.Sprintf(
		`set -e; test -f %q; test -f %q; echo "PWD=$(pwd)"; echo "PROMPT=$(cat %q)"; echo "MCP=$(cat %q)"`,
		inv.PromptFile, inv.MCPConfigPath, inv.PromptFile, inv.MCPConfigPath,
	)
	return []string{"sh", "-c", script}, nil
}

func (hostPathCheckAdapter) ParseOutput(stdout, _ []byte) (harness.Result, error) {
	return harness.Result{Output: string(stdout)}, nil
}

type hostStepFakePlugins struct {
	parsedRawOutput string
}

func (f *hostStepFakePlugins) Call(_ context.Context, _ string, _ string, params, out any) error {
	req, ok := params.(pluginhost.AgentRunParams)
	if !ok {
		return nil
	}
	res := out.(*pluginhost.AgentRunResult)
	if req.Mode == "prepare" {
		res.Prompt = "host-backend-prompt-ok"
		return nil
	}
	f.parsedRawOutput = req.RawAgentOutput
	res.Status = "completed"
	res.Summary = "ok"
	return nil
}

func (f *hostStepFakePlugins) EmitHook(_ context.Context, _ string, _ any) error { return nil }

func TestEngine_RunAgentStep_HostBackendUsesRealHostPaths(t *testing.T) {
	baseWorkDir := t.TempDir()
	wsDir := filepath.Join(baseWorkDir, "run-host-e2e")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}

	mcpFile := filepath.Join(t.TempDir(), "mcp.json")
	mcpPayload, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"demo": map[string]any{"command": "/host/bin/factory-tool"}}})
	if err := os.WriteFile(mcpFile, mcpPayload, 0o600); err != nil {
		t.Fatalf("write mcp.json: %v", err)
	}

	cfg := &config.Config{
		APIVersion: "v1",
		Project:    config.ProjectConfig{Name: "host-e2e", Repo: "acme/host-e2e", DefaultBranch: "main"},
		Sandbox: config.SandboxConfig{
			Backend:     "host",
			WorkDir:     "/workspace", // deliberately container path; host backend must NOT pass /workspace!
			StepTimeout: 10 * time.Second,
		},
	}

	hostRunner := sandbox.NewHostRunner(cfg.Sandbox, baseWorkDir).WithProject("host-e2e")
	plugins := &hostStepFakePlugins{}
	reg := harness.NewRegistry()
	reg.Register(hostPathCheckAdapter{})

	eng := NewEngine(EngineDeps{
		Config:    cfg,
		Sandbox:   hostRunner,
		Plugins:   plugins,
		Harnesses: reg,
	})

	run := &store.Run{ID: "run-host-e2e", IssueNumber: 42, IssueTitle: "Host path check"}
	step := &store.Step{ID: "step-host-1", RunID: run.ID, StepName: "spec", Harness: "claude-code", Model: "m1"}

	res, _, err := eng.runAgentStep(context.Background(), run, step, wsDir, "planner", pluginhost.AgentRunParams{
		RunID:        run.ID,
		Step:         "spec",
		WorkspaceDir: wsDir,
		Harness:      "claude-code",
		Model:        "m1",
	}, "", nil, agentRuntimeOptions{
		mcpConfigPath: mcpFile,
	})
	if err != nil {
		t.Fatalf("runAgentStep with host backend failed: %v", err)
	}
	if res.Status != "completed" {
		t.Fatalf("expected status=completed, got %+v", res)
	}
	if !strings.Contains(plugins.parsedRawOutput, "PROMPT=host-backend-prompt-ok") {
		t.Fatalf("expected prompt content read from real host path, got: %q", plugins.parsedRawOutput)
	}
	if !strings.Contains(plugins.parsedRawOutput, "/host/bin/factory-tool") {
		t.Fatalf("expected MCP config read from real host path, got: %q", plugins.parsedRawOutput)
	}
	if !strings.Contains(plugins.parsedRawOutput, "PWD="+wsDir) {
		t.Fatalf("expected PWD=%s, got: %q", wsDir, plugins.parsedRawOutput)
	}
}

func TestEngine_HostModeUsesRealWorkspacePaths(t *testing.T) {
	baseWorkDir := t.TempDir()
	wsDir := filepath.Join(baseWorkDir, "run-host-mode-e2e")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatalf("mkdir wsDir: %v", err)
	}
	mcpFile := filepath.Join(t.TempDir(), "mcp.json")
	mcpPayload, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"demo": map[string]any{"command": "/host/bin/factory-tool"}}})
	if err := os.WriteFile(mcpFile, mcpPayload, 0o600); err != nil {
		t.Fatalf("write mcp.json: %v", err)
	}

	cfg := &config.Config{
		APIVersion: "v1",
		Project:    config.ProjectConfig{Name: "host-mode-e2e", Repo: "acme/host-mode-e2e", DefaultBranch: "main"},
		Sandbox: config.SandboxConfig{
			Mode:        "host",
			Backend:     "docker", // legacy default; Mode: "host" must take precedence
			WorkDir:     "/workspace",
			StepTimeout: 10 * time.Second,
		},
	}

	hostRunner := sandbox.NewHostRunner(cfg.Sandbox, baseWorkDir).WithProject("host-mode-e2e")
	plugins := &hostStepFakePlugins{}
	reg := harness.NewRegistry()
	reg.Register(hostPathCheckAdapter{})

	eng := NewEngine(EngineDeps{
		Config:    cfg,
		Sandbox:   hostRunner,
		Plugins:   plugins,
		Harnesses: reg,
	})

	run := &store.Run{ID: "run-host-mode-e2e", IssueNumber: 49, IssueTitle: "Host mode path check"}
	step := &store.Step{ID: "step-host-mode-1", RunID: run.ID, StepName: "spec", Harness: "claude-code", Model: "m1"}

	res, _, err := eng.runAgentStep(context.Background(), run, step, wsDir, "planner", pluginhost.AgentRunParams{
		RunID:        run.ID,
		Step:         "spec",
		WorkspaceDir: wsDir,
		Harness:      "claude-code",
		Model:        "m1",
	}, "", nil, agentRuntimeOptions{
		mcpConfigPath: mcpFile,
	})
	if err != nil {
		t.Fatalf("runAgentStep with sandbox.mode=host failed: %v", err)
	}
	if res.Status != "completed" {
		t.Fatalf("expected status=completed, got %+v", res)
	}
	if !strings.Contains(plugins.parsedRawOutput, "PROMPT=host-backend-prompt-ok") {
		t.Fatalf("expected prompt content read from real host path, got: %q", plugins.parsedRawOutput)
	}
	if !strings.Contains(plugins.parsedRawOutput, "PWD="+wsDir) {
		t.Fatalf("expected PWD=%s, got: %q", wsDir, plugins.parsedRawOutput)
	}
}
