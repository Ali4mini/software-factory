//go:build live_e2e

package e2e

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
	"github.com/Ali4mini/software-factory/internal/mcpbridge"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/sandbox"
)

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func TestLiveCodexCodingAndVerifyLoop(t *testing.T) {
	codexBin := envOr("FACTORY_E2E_CODEX_BIN", filepath.Join(os.Getenv("HOME"), ".local", "bin", "codex"))
	codexAuthDir := envOr("FACTORY_E2E_CODEX_AUTH_DIR", filepath.Join(os.Getenv("HOME"), ".codex"))

	if _, err := os.Stat(codexBin); err != nil {
		t.Skipf("codex binary not found at %s: %v", codexBin, err)
	}
	if _, err := os.Stat(codexAuthDir); err != nil {
		t.Skipf("codex auth dir not found at %s: %v", codexAuthDir, err)
	}

	dockerCli, err := sandbox.NewDockerClient()
	if err != nil {
		t.Fatalf("NewDockerClient: %v", err)
	}

	workspace := t.TempDir()
	// Ensure workspace is readable/writable by container user.
	if err := os.Chmod(workspace, 0o777); err != nil {
		t.Fatalf("chmod workspace: %v", err)
	}

	// Write a tiny JS project with an intentional bug in add().
	mathJS := "export function add(a, b) {\n  return a - b;\n}\n"
	mathTestJS := `import test from 'node:test';
import assert from 'node:assert/strict';
import { add } from './math.js';

test('add sums two numbers', () => {
  assert.equal(add(2, 3), 5);
  assert.equal(add(-1, 4), 3);
});
`
	pkgJSON := "{\"name\":\"e2e-math\",\"type\":\"module\"}\n"
	if err := os.WriteFile(filepath.Join(workspace, "package.json"), []byte(pkgJSON), 0o666); err != nil {
		t.Fatalf("write package.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "math.js"), []byte(mathJS), 0o666); err != nil {
		t.Fatalf("write math.js: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "math.test.js"), []byte(mathTestJS), 0o666); err != nil {
		t.Fatalf("write math.test.js: %v", err)
	}

	sandboxImage := envOr("FACTORY_E2E_SANDBOX_IMAGE", "node:22-alpine")
	runner := sandbox.NewRunner(dockerCli, config.SandboxConfig{
		Image:          sandboxImage,
		CPULimit:       "2.0",
		MemoryLimit:    "1g",
		IOWeight:       500,
		OAuthMountPath: codexAuthDir,
		StepTimeout:    2 * time.Minute,
	}, workspace).WithProject("live-e2e")

	verifyCfg := config.VerifyConfig{
		Test: "node --test",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// 1. Verify BEFORE Codex fix: must fail.
	preReport, err := runner.RunVerify(ctx, "live-e2e-pre", workspace, verifyCfg)
	if err != nil {
		t.Fatalf("pre RunVerify returned error: %v", err)
	}
	if preReport.Passed {
		t.Fatalf("expected pre-fix verify to fail, but it passed")
	}
	t.Logf("Pre-fix verify failed as expected (check=%s)", preReport.FailedCheck)

	// 2. Run real Codex inside sandbox via CodexAdapter (using PromptFile, matching the orchestrator) + Runner.RunInSandbox.
	promptFileHost := filepath.Join(workspace, ".factory-prompt.md")
	promptText := "Fix the bug in math.js so that `node --test` passes. Run `node --test` to confirm, then reply with FIXED."
	if err := os.WriteFile(promptFileHost, []byte(promptText), 0o666); err != nil {
		t.Fatalf("write prompt file: %v", err)
	}
	adapter := harness.NewCodexAdapter()
	spec, err := adapter.BuildCommandSpec(harness.Invocation{
		PromptFile: "/workspace/.factory-prompt.md",
		WorkDir:    "/workspace",
	})
	if err != nil {
		t.Fatalf("BuildCommandSpec: %v", err)
	}

	// Resolve symlinks (e.g. ~/.local/bin/codex -> ~/.codex/packages/standalone/current/bin/codex)
	// and mount sibling codex helper binaries (codex-code-mode-host, codex-exec-server) alongside codex.
	realCodexBin := codexBin
	if resolved, err := filepath.EvalSymlinks(codexBin); err == nil {
		realCodexBin = resolved
	}
	codexBinds := []string{realCodexBin + ":/usr/local/bin/codex:ro"}
	for _, helper := range []string{"codex-code-mode-host", "codex-exec-server"} {
		candidate := filepath.Join(filepath.Dir(realCodexBin), helper)
		if _, err := os.Stat(candidate); err == nil {
			codexBinds = append(codexBinds, candidate+":/usr/local/bin/"+helper+":ro")
		}
	}

	execRes, err := runner.RunInSandbox(ctx, sandbox.ExecRequest{
		RunID:        "live-e2e-codex",
		Project:      "live-e2e",
		WorkspaceDir: workspace,
		Command:      spec.Command,
		ExtraBinds:   codexBinds,
		Timeout:      2 * time.Minute,
	})
	if err != nil {
		t.Fatalf("RunInSandbox(codex) error: %v\nstdout:\n%s\nstderr:\n%s", err, execRes.Stdout, execRes.Stderr)
	}
	if execRes.ExitCode != 0 {
		t.Fatalf("codex exited with %d\nstdout:\n%s\nstderr:\n%s", execRes.ExitCode, execRes.Stdout, execRes.Stderr)
	}

	parsed, err := adapter.ParseOutput([]byte(execRes.Stdout), []byte(execRes.Stderr))
	if err != nil {
		t.Fatalf("CodexAdapter.ParseOutput error: %v\nraw stdout:\n%s", err, execRes.Stdout)
	}
	if parsed.TokensIn <= 0 || parsed.TokensOut <= 0 {
		t.Fatalf("expected non-zero token usage from Codex, got in=%d out=%d", parsed.TokensIn, parsed.TokensOut)
	}
	t.Logf("Codex completed in %s: tokens_in=%d tokens_out=%d output=%q", execRes.Duration.Round(time.Millisecond), parsed.TokensIn, parsed.TokensOut, strings.TrimSpace(parsed.Output))

	// 3. Verify AFTER Codex fix: must pass!
	postReport, err := runner.RunVerify(ctx, "live-e2e-post", workspace, verifyCfg)
	if err != nil {
		t.Fatalf("post RunVerify returned error: %v", err)
	}
	if !postReport.Passed {
		t.Fatalf("expected post-fix verify to PASS, failed check=%s output:\n%s", postReport.FailedCheck, postReport.Checks[0].Output)
	}
	t.Logf("Post-fix verify PASSED! (%d check(s))", len(postReport.Checks))
}

type fakeToolTransport struct {
	manifest pluginhost.Manifest
}

func (f *fakeToolTransport) Start(ctx context.Context) error { return nil }
func (f *fakeToolTransport) Close() error                    { return nil }
func (f *fakeToolTransport) Call(ctx context.Context, req pluginhost.RPCRequest) (pluginhost.RPCResponse, error) {
	switch req.Method {
	case "plugin.manifest":
		raw, _ := json.Marshal(f.manifest)
		return pluginhost.RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: raw}, nil
	case "plugin.health":
		return pluginhost.RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: json.RawMessage(`{"ok":true}`)}, nil
	case mcpbridge.MethodToolList:
		return pluginhost.RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  json.RawMessage(`{"tools":[{"name":"echo_tool","description":"Echoes message"}]}`),
		}, nil
	case mcpbridge.MethodToolCall:
		return pluginhost.RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  json.RawMessage(`{"echoed":"hello-from-host-bridge"}`),
		}, nil
	default:
		return pluginhost.RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &pluginhost.RPCError{Code: -32601, Message: "method not found"},
		}, nil
	}
}

func TestLiveMCPBridgeAndFactoryToolInContainer(t *testing.T) {
	dockerCli, err := sandbox.NewDockerClient()
	if err != nil {
		t.Fatalf("NewDockerClient: %v", err)
	}

	// Build static factory-tool binary for Linux container.
	binDir := t.TempDir()
	toolBin := filepath.Join(binDir, "factory-tool")
	buildCmd := exec.Command("go", "build", "-trimpath", "-o", toolBin, "../../cmd/factory-tool")
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build factory-tool: %v\n%s", err, string(out))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Register two tool plugins: allowed-tool (granted to run) and secret-tool (NOT granted).
	host := pluginhost.NewHost()
	defer host.Close()

	for _, name := range []string{"allowed-tool", "secret-tool"} {
		tr := &fakeToolTransport{
			manifest: pluginhost.Manifest{
				Name:    name,
				Version: "1.0.0",
				API:     "^1",
				Provides: []pluginhost.Capability{
					{Kind: "tool"},
				},
			},
		}
		if err := host.RegisterTransport(name, tr); err != nil {
			t.Fatalf("RegisterTransport(%s): %v", name, err)
		}
	}
	if err := host.Start(ctx); err != nil {
		t.Fatalf("host.Start: %v", err)
	}

	bridge := mcpbridge.NewBridge(host)
	handle, err := bridge.StartForRun(ctx, "live-mcp-run", []string{"allowed-tool"})
	if err != nil {
		t.Fatalf("StartForRun: %v", err)
	}
	defer handle.Close()

	workspace := t.TempDir()
	runner := sandbox.NewRunner(dockerCli, config.SandboxConfig{
		Image:       "alpine:3.21",
		CPULimit:    "1.0",
		MemoryLimit: "256m",
		IOWeight:    500,
		StepTimeout: 30 * time.Second,
	}, workspace).WithProject("live-e2e")

	// 1. Call allowed-tool from inside container using mounted factory-tool + Unix socket.
	okRes, err := runner.RunInSandbox(ctx, sandbox.ExecRequest{
		RunID:            "live-mcp-ok",
		Project:          "live-e2e",
		WorkspaceDir:     workspace,
		Command:          []string{"/usr/local/bin/factory-tool", "call", "allowed-tool", "echo_tool", "--json", `{"msg":"hi"}`},
		DisableOAuth:     true,
		ToolBridgeSocket: handle.SocketPath,
		ToolBinaryPath:   toolBin,
		MCPConfigPath:    handle.MCPConfigPath,
	})
	if err != nil {
		t.Fatalf("RunInSandbox(allowed-tool) error: %v\nstdout:\n%s\nstderr:\n%s", err, okRes.Stdout, okRes.Stderr)
	}
	if okRes.ExitCode != 0 || !strings.Contains(okRes.Stdout, "hello-from-host-bridge") {
		t.Fatalf("expected echoed tool output, got exit=%d stdout=%q stderr=%q", okRes.ExitCode, okRes.Stdout, okRes.Stderr)
	}
	t.Logf("Container factory-tool -> host mcpbridge succeeded: %s", strings.TrimSpace(okRes.Stdout))

	// 2. Attempt to call unpermitted secret-tool -> must be denied!
	denyRes, err := runner.RunInSandbox(ctx, sandbox.ExecRequest{
		RunID:            "live-mcp-deny",
		Project:          "live-e2e",
		WorkspaceDir:     workspace,
		Command:          []string{"/usr/local/bin/factory-tool", "call", "secret-tool", "echo_tool", "--json", `{}`},
		DisableOAuth:     true,
		ToolBridgeSocket: handle.SocketPath,
		ToolBinaryPath:   toolBin,
		MCPConfigPath:    handle.MCPConfigPath,
	})
	if err != nil {
		t.Fatalf("RunInSandbox(secret-tool) error: %v", err)
	}
	if denyRes.ExitCode == 0 {
		t.Fatalf("expected secret-tool call to be denied (non-zero exit), got exit=0 stdout=%q", denyRes.Stdout)
	}
	t.Logf("Container unpermitted tool call properly denied (exit=%d, stderr=%q)", denyRes.ExitCode, strings.TrimSpace(denyRes.Stderr))
}

func dockerImageID(t *testing.T, tag string) string {
	t.Helper()
	out, err := exec.Command("docker", "image", "inspect", "--format", "{{.Id}}", tag).CombinedOutput()
	if err != nil {
		t.Skipf("docker image %s not built locally: %v (%s)", tag, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out))
}

func TestLivePluginHostContainerTransport(t *testing.T) {
	dockerCli, err := pluginhost.NewPluginDockerClient()
	if err != nil {
		t.Fatalf("NewPluginDockerClient: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// 1. HTTP container plugin: factory-plugin-webhook-sink:e2e
	t.Run("webhook-sink-http", func(t *testing.T) {
		imgID := dockerImageID(t, "factory-plugin-webhook-sink:e2e")
		tr, err := pluginhost.NewContainerTransport(dockerCli, pluginhost.ContainerTransportConfig{
			Locked: config.LockedPlugin{
				Name:        "webhook-sink",
				Source:      "factory-plugin-webhook-sink:e2e",
				API:         "^1",
				ImageDigest: imgID,
				GrantedPermissions: config.GrantedPermissions{
					Network:    []string{"hooks.slack.com"},
					Filesystem: "none",
				},
			},
			EgressNetwork: "bridge",
			Protocol:      "http",
			Manifest: &pluginhost.Manifest{
				Name:    "webhook-sink",
				Version: "1.0.0",
				API:     "^1",
				Provides: []pluginhost.Capability{
					{Kind: "sink"},
				},
				Permissions: pluginhost.Permissions{
					Network:    []string{"hooks.slack.com"},
					Filesystem: "none",
				},
			},
		})
		if err != nil {
			t.Fatalf("NewContainerTransport(webhook-sink): %v", err)
		}
		defer tr.Close()

		if err := tr.Start(ctx); err != nil {
			t.Fatalf("Start(webhook-sink): %v", err)
		}
		resp, err := tr.Call(ctx, pluginhost.RPCRequest{Method: "plugin.health"})
		if err != nil {
			t.Fatalf("Call(plugin.health): %v", err)
		}
		if resp.Error != nil || !strings.Contains(string(resp.Result), `"ok":true`) {
			t.Fatalf("unexpected health response: result=%s err=%v", string(resp.Result), resp.Error)
		}
		t.Logf("ContainerTransport HTTP webhook-sink health: %s", string(resp.Result))
	})

	// 2. jsonrpc-stdio container plugin: factory-plugin-open-code-review:e2e (NetworkMode: none!)
	t.Run("open-code-review-stdio", func(t *testing.T) {
		imgID := dockerImageID(t, "factory-plugin-open-code-review:e2e")
		tr, err := pluginhost.NewContainerTransport(dockerCli, pluginhost.ContainerTransportConfig{
			Locked: config.LockedPlugin{
				Name:        "open-code-review",
				Source:      "factory-plugin-open-code-review:e2e",
				API:         "^1",
				ImageDigest: imgID,
				GrantedPermissions: config.GrantedPermissions{
					Filesystem: "none",
				},
			},
			Protocol: "jsonrpc-stdio",
			Command:  []string{"--stdio"},
			Manifest: &pluginhost.Manifest{
				Name:    "open-code-review",
				Version: "1.0.0",
				API:     "^1",
				Provides: []pluginhost.Capability{
					{Kind: "agent", Role: "reviewer"},
				},
				Permissions: pluginhost.Permissions{
					Filesystem: "none",
				},
			},
		})
		if err != nil {
			t.Fatalf("NewContainerTransport(open-code-review): %v", err)
		}
		defer tr.Close()

		if err := tr.Start(ctx); err != nil {
			t.Fatalf("Start(open-code-review): %v", err)
		}
		resp, err := tr.Call(ctx, pluginhost.RPCRequest{Method: "plugin.health"})
		if err != nil {
			t.Fatalf("Call(plugin.health): %v", err)
		}
		var health struct {
			OK bool `json:"ok"`
		}
		if resp.Error != nil || json.Unmarshal(resp.Result, &health) != nil || !health.OK {
			t.Fatalf("unexpected health response: result=%s err=%v", string(resp.Result), resp.Error)
		}
		t.Logf("ContainerTransport stdio open-code-review health: %s", string(resp.Result))
	})
}
