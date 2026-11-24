package statemachine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
	"github.com/Ali4mini/software-factory/internal/llmproxy"
	"github.com/Ali4mini/software-factory/internal/mcpbridge"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/store"
)

func TestEngine_EscalatesFromCheapAPITierToFrontierHarnessTier(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := testConfig()
	cfg.Crew.MaxRoundsPerTier = 2
	// Role-level fallback harness is pi, tier 0 overrides to opencode + deepseek-reasoner,
	// tier 1 overrides to claude-code + claude-opus-4-6.
	cfg.Crew.Coder.Harness = "pi"
	cfg.Crew.Coder.Tiers = []config.ModelTier{
		{Model: "deepseek-reasoner", Harness: "opencode"},
		{Model: "claude-opus-4-6", Harness: "claude-code"},
	}

	var observedCoderHarnesses []string
	var observedCoderModels []string
	var sandboxCommands [][]string

	sb := &fakeSandboxRunner{
		wsBase: t.TempDir(),
		onRunInSandbox: func(_ context.Context, req sandbox.ExecRequest, callIndex int) (sandbox.ExecResult, error) {
			sandboxCommands = append(sandboxCommands, slices.Clone(req.Command))
			// Return OpenCode JSON for opencode steps and Claude JSON for claude steps.
			if slices.Contains(req.Command, "opencode") {
				return sandbox.ExecResult{
					ExitCode: 0,
					Stdout:   `{"type":"result","result":"attempted deepseek fix","tokens":{"input":400,"output":100},"cost":0.001}`,
				}, nil
			}
			return sandbox.ExecResult{
				ExitCode: 0,
				Stdout:   `{"type":"result","result":"applied opus fix","usage":{"input_tokens":800,"output_tokens":200},"total_cost_usd":0.04}`,
			}, nil
		},
		onRunVerify: func(_ context.Context, _, _ string, verify config.VerifyConfig, callIndex int) (sandbox.VerifyReport, error) {
			// Tier 0 has MaxRoundsPerTier=2 (verify calls 1 and 2): fail both so engine escalates to Tier 1.
			if callIndex <= 2 {
				return sandbox.VerifyReport{
					Passed:      false,
					FailedCheck: "test",
					Checks: []sandbox.CheckResult{
						{Name: "test", Command: verify.Test, Passed: false, ExitCode: 1, Output: fmt.Sprintf("tier 0 failure #%d", callIndex)},
					},
				}, nil
			}
			// Tier 1 passes verify!
			return sandbox.VerifyReport{
				Passed: true,
				Checks: []sandbox.CheckResult{
					{Name: "test", Command: verify.Test, Passed: true, ExitCode: 0, Output: "PASS"},
					{Name: "lint", Command: verify.Lint, Passed: true, ExitCode: 0, Output: "clean"},
				},
			}, nil
		},
	}

	plugins := &fakePluginCaller{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			switch pluginName {
			case "planner":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "plan prompt"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "spec ready", SpecMarkdown: "# Spec"}, nil
			case "coder":
				if params["mode"] == "prepare" {
					h, _ := params["harness"].(string)
					m, _ := params["model"].(string)
					observedCoderHarnesses = append(observedCoderHarnesses, h)
					observedCoderModels = append(observedCoderModels, m)
					return pluginhost.AgentRunResult{Status: "done", Prompt: "code prompt"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "coded"}, nil
			case "reviewer":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "review prompt"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "LGTM"}, nil
			case "release":
				return pluginhost.AgentRunResult{Status: "done", PRTitle: "Fix issue", PRBody: "Closes #77"}, nil
			case "github":
				switch method {
				case MethodGitHubOpenPR:
					return OpenPRResult{PRNumber: 77, URL: "https://github.com/acme/demo/pull/77"}, nil
				case MethodGitHubMergePR:
					return MergePRResult{Merged: true, SHA: "deadbeef"}, nil
				}
			}
			return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
		},
	}

	seedRun(t, st, store.Run{
		ID:          "run-phase5-escalate",
		IssueNumber: 77,
		IssueTitle:  "Cheap-first tier escalation",
		IssueURL:    "https://github.com/acme/demo/issues/77",
		Branch:      "factory/issue-77",
		Status:      "queued",
		CurrentStep: "spec",
	})

	eng := NewEngine(EngineDeps{
		Config:      cfg,
		Store:       st,
		Sandbox:     sb,
		Plugins:     plugins,
		Harnesses:   harness.NewDefaultRegistry(),
		ArtifactDir: t.TempDir(),
	})

	if err := eng.ExecuteRun(ctx, "run-phase5-escalate"); err != nil {
		t.Fatalf("ExecuteRun() error = %v", err)
	}

	gotRun, err := st.GetRun(ctx, "run-phase5-escalate")
	if err != nil {
		t.Fatalf("GetRun() error = %v", err)
	}
	if gotRun.Status != "merged" {
		t.Fatalf("run.Status = %q, want merged", gotRun.Status)
	}
	if gotRun.CurrentTier != 1 {
		t.Fatalf("run.CurrentTier = %d, want 1", gotRun.CurrentTier)
	}

	wantHarnesses := []string{"opencode", "opencode", "claude-code"}
	if !slices.Equal(observedCoderHarnesses, wantHarnesses) {
		t.Fatalf("observedCoderHarnesses = %v, want %v", observedCoderHarnesses, wantHarnesses)
	}
	wantModels := []string{"deepseek-reasoner", "deepseek-reasoner", "claude-opus-4-6"}
	if !slices.Equal(observedCoderModels, wantModels) {
		t.Fatalf("observedCoderModels = %v, want %v", observedCoderModels, wantModels)
	}

	// Verify sandbox commands invoked opencode CLI for tier 0 builds and claude CLI for tier 1 build.
	// sandboxCommands[0] = spec (claude), [1] = build tier 0 r1 (opencode), [2] = build tier 0 r2 (opencode),
	// [3] = build tier 1 r1 (claude), [4] = review tier 1 r1 (claude).
	if len(sandboxCommands) != 5 {
		t.Fatalf("len(sandboxCommands) = %d, want 5: %v", len(sandboxCommands), sandboxCommands)
	}
	for _, idx := range []int{1, 2} {
		if !slices.Contains(sandboxCommands[idx], "opencode") || !slices.Contains(sandboxCommands[idx], "deepseek-reasoner") {
			t.Errorf("sandboxCommands[%d] = %v, expected opencode + deepseek-reasoner", idx, sandboxCommands[idx])
		}
	}
	if !slices.Contains(sandboxCommands[3], "claude") || !slices.Contains(sandboxCommands[3], "claude-opus-4-6") {
		t.Errorf("sandboxCommands[3] = %v, expected claude + claude-opus-4-6", sandboxCommands[3])
	}

	// Verify steps table recorded exact harness & model per step.
	steps, err := st.ListSteps(ctx, "run-phase5-escalate")
	if err != nil {
		t.Fatalf("ListSteps() error = %v", err)
	}
	type stepRecord struct {
		name    string
		tier    int
		round   int
		harness string
		model   string
		status  string
	}
	var buildSteps []stepRecord
	for _, s := range steps {
		if s.StepName == "build" {
			buildSteps = append(buildSteps, stepRecord{
				name:    s.StepName,
				tier:    s.TierIndex,
				round:   s.Round,
				harness: s.Harness,
				model:   s.Model,
				status:  s.Status,
			})
		}
	}
	wantBuilds := []stepRecord{
		{name: "build", tier: 0, round: 1, harness: "opencode", model: "deepseek-reasoner", status: "completed"},
		{name: "build", tier: 0, round: 2, harness: "opencode", model: "deepseek-reasoner", status: "completed"},
		{name: "build", tier: 1, round: 1, harness: "claude-code", model: "claude-opus-4-6", status: "completed"},
	}
	if !slices.Equal(buildSteps, wantBuilds) {
		t.Fatalf("buildSteps = %+v, want %+v", buildSteps, wantBuilds)
	}

	// Verify tier_escalated event was recorded.
	events, err := st.ListEvents(ctx, "run-phase5-escalate", 0)
	if err != nil {
		t.Fatalf("ListEvents() error = %v", err)
	}
	foundEscalation := false
	for _, ev := range events {
		if ev.EventType == "tier_escalated" {
			var payload map[string]any
			if err := json.Unmarshal([]byte(ev.PayloadJSON), &payload); err == nil {
				if idx, ok := payload["tier_index"].(float64); ok && int(idx) == 1 && payload["model"] == "claude-opus-4-6" {
					foundEscalation = true
				}
			}
		}
	}
	if !foundEscalation {
		t.Fatal("expected tier_escalated event for tier_index=1, model=claude-opus-4-6")
	}
}

func TestEngine_FallsBackToRoleHarnessWhenTierHarnessOmitted(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := testConfig()
	cfg.Crew.MaxRoundsPerTier = 1
	cfg.Crew.Coder.Harness = "pi"
	cfg.Crew.Coder.Tiers = []config.ModelTier{
		{Model: "deepseek-chat"}, // omits Harness -> falls back to role-level "pi"
	}

	var coderHarness string
	sb := &fakeSandboxRunner{
		wsBase: t.TempDir(),
		onRunInSandbox: func(_ context.Context, req sandbox.ExecRequest, _ int) (sandbox.ExecResult, error) {
			if slices.Contains(req.Command, "pi") {
				return sandbox.ExecResult{
					ExitCode: 0,
					Stdout:   `{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"pi ok"}],"usage":{"input":150,"output":30,"cost":{"total":0.001}}}}`,
				}, nil
			}
			return sandbox.ExecResult{
				ExitCode: 0,
				Stdout:   `{"result":"ok","usage":{"input_tokens":100,"output_tokens":50},"total_cost_usd":0.01}`,
			}, nil
		},
	}

	plugins := &fakePluginCaller{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			switch pluginName {
			case "planner":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "plan"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "spec", SpecMarkdown: "# Spec"}, nil
			case "coder":
				if params["mode"] == "prepare" {
					coderHarness, _ = params["harness"].(string)
					return pluginhost.AgentRunResult{Status: "done", Prompt: "code"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "done"}, nil
			case "reviewer":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "review"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "ok"}, nil
			case "release":
				return pluginhost.AgentRunResult{Status: "done", PRTitle: "PR", PRBody: "Body"}, nil
			case "github":
				switch method {
				case MethodGitHubOpenPR:
					return OpenPRResult{PRNumber: 88, URL: "https://github.com/acme/demo/pull/88"}, nil
				case MethodGitHubMergePR:
					return MergePRResult{Merged: true, SHA: "cafebabe"}, nil
				}
			}
			return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
		},
	}

	seedRun(t, st, store.Run{
		ID:          "run-phase5-fallback",
		IssueNumber: 88,
		IssueTitle:  "Role harness fallback",
		IssueURL:    "https://github.com/acme/demo/issues/88",
		Branch:      "factory/issue-88",
		Status:      "queued",
		CurrentStep: "spec",
	})

	eng := NewEngine(EngineDeps{
		Config:      cfg,
		Store:       st,
		Sandbox:     sb,
		Plugins:     plugins,
		Harnesses:   harness.NewDefaultRegistry(),
		ArtifactDir: t.TempDir(),
	})

	if err := eng.ExecuteRun(ctx, "run-phase5-fallback"); err != nil {
		t.Fatalf("ExecuteRun() error = %v", err)
	}
	gotRun, err := st.GetRun(ctx, "run-phase5-fallback")
	if err != nil {
		t.Fatalf("GetRun() error = %v", err)
	}
	if gotRun.Status != "merged" {
		t.Fatalf("run.Status = %q, want merged", gotRun.Status)
	}
	if coderHarness != "pi" {
		t.Fatalf("coderHarness = %q, want pi", coderHarness)
	}

	steps, err := st.ListSteps(ctx, "run-phase5-fallback")
	if err != nil {
		t.Fatalf("ListSteps() error = %v", err)
	}
	foundPiBuild := false
	for _, s := range steps {
		if s.StepName == "build" && s.Harness == "pi" && s.Model == "deepseek-chat" {
			foundPiBuild = true
		}
	}
	if !foundPiBuild {
		t.Fatalf("expected build step with harness=pi, model=deepseek-chat; got %+v", steps)
	}
}

type staticTransport struct {
	manifest pluginhost.Manifest
	fn       func(method string, params map[string]any) (any, *pluginhost.RPCError)
}

func (s *staticTransport) Start(context.Context) error { return nil }
func (s *staticTransport) Close() error                { return nil }
func (s *staticTransport) Call(_ context.Context, req pluginhost.RPCRequest) (pluginhost.RPCResponse, error) {
	resp := pluginhost.RPCResponse{JSONRPC: pluginhost.JSONRPCVersion, ID: req.ID}
	var out any
	switch req.Method {
	case pluginhost.MethodPluginManifest:
		out = s.manifest
	case pluginhost.MethodPluginHealth:
		out = pluginhost.HealthStatus{OK: true}
	default:
		var pmap map[string]any
		if raw, err := json.Marshal(req.Params); err == nil && len(raw) > 0 && string(raw) != "null" {
			_ = json.Unmarshal(raw, &pmap)
		}
		var rpcErr *pluginhost.RPCError
		out, rpcErr = s.fn(req.Method, pmap)
		if rpcErr != nil {
			resp.Error = rpcErr
			return resp, nil
		}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return pluginhost.RPCResponse{}, err
	}
	resp.Result = raw
	return resp, nil
}

func TestEngine_WiresMCPBridgeAndLLMProxyLifecycleAcrossSteps(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := testConfig()
	cfg.Crew.MaxRoundsPerTier = 1
	cfg.Crew.Planner.Harness = "claude-code"
	cfg.Crew.Coder.Harness = "opencode"
	cfg.Crew.Coder.Tiers = []config.ModelTier{
		{Model: "deepseek-chat", Harness: "opencode"},
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	proxy := llmproxy.NewProxy(map[string]llmproxy.ProviderConfig{
		"openai": {BaseURL: upstream.URL, APIKey: "sk-upstream-secret"},
	})
	proxySrv := httptest.NewServer(proxy.Handler())
	defer proxySrv.Close()

	host := pluginhost.NewHost()
	agentHandler := func(role string) func(string, map[string]any) (any, *pluginhost.RPCError) {
		return func(method string, params map[string]any) (any, *pluginhost.RPCError) {
			switch role {
			case "planner":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "plan"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "spec", SpecMarkdown: "# Spec"}, nil
			case "coder":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "code"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "coded"}, nil
			case "reviewer":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "review"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "LGTM"}, nil
			case "release":
				return pluginhost.AgentRunResult{Status: "done", PRTitle: "Fix", PRBody: "Closes #99"}, nil
			case "github":
				if method == MethodGitHubOpenPR {
					return OpenPRResult{PRNumber: 99, URL: "https://github.com/acme/demo/pull/99"}, nil
				}
				if method == MethodGitHubMergePR {
					return MergePRResult{Merged: true, SHA: "abc123"}, nil
				}
			}
			return map[string]any{}, nil
		}
	}

	for _, p := range []struct {
		name string
		caps []pluginhost.Capability
	}{
		{"planner", []pluginhost.Capability{{Kind: "agent", Role: "planner"}}},
		{"coder", []pluginhost.Capability{{Kind: "agent", Role: "coder"}}},
		{"reviewer", []pluginhost.Capability{{Kind: "agent", Role: "reviewer"}}},
		{"release", []pluginhost.Capability{{Kind: "agent", Role: "release"}}},
		{"github", []pluginhost.Capability{{Kind: "source"}, {Kind: "sink"}}},
		{"docs", []pluginhost.Capability{{Kind: "tool"}}},
	} {
		fn := agentHandler(p.name)
		if p.name == "docs" {
			fn = func(method string, _ map[string]any) (any, *pluginhost.RPCError) {
				if method == mcpbridge.MethodToolList {
					return map[string]any{"tools": []mcpbridge.ToolDefinition{{Name: "fetch"}}}, nil
				}
				return map[string]any{}, nil
			}
		}
		if err := host.RegisterTransport(p.name, &staticTransport{
			manifest: pluginhost.Manifest{Name: p.name, Version: "1.0.0", API: "^1", Provides: p.caps},
			fn:       fn,
		}); err != nil {
			t.Fatalf("RegisterTransport(%s): %v", p.name, err)
		}
	}
	if err := host.Start(ctx); err != nil {
		t.Fatalf("host.Start: %v", err)
	}
	defer func() { _ = host.Close() }()

	bridgeBase, err := os.MkdirTemp("", "sm-b-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(bridgeBase) })
	bridge := mcpbridge.NewBridge(host).WithBaseDir(bridgeBase)

	var (
		capturedSocketPath string
		capturedMCPPath    string
		capturedProxyToken string
		sawTokenAuthorized bool
		observedReqs       []sandbox.ExecRequest
	)
	sb := &fakeSandboxRunner{
		wsBase: t.TempDir(),
		onRunInSandbox: func(_ context.Context, req sandbox.ExecRequest, _ int) (sandbox.ExecResult, error) {
			observedReqs = append(observedReqs, req)
			capturedSocketPath = req.ToolBridgeSocket
			capturedMCPPath = req.MCPConfigPath
			capturedProxyToken = req.LLMProxyToken

			if _, statErr := os.Stat(req.ToolBridgeSocket); statErr != nil {
				return sandbox.ExecResult{}, fmt.Errorf("expected live tool socket %s: %w", req.ToolBridgeSocket, statErr)
			}
			if _, statErr := os.Stat(req.MCPConfigPath); statErr != nil {
				return sandbox.ExecResult{}, fmt.Errorf("expected live mcp config %s: %w", req.MCPConfigPath, statErr)
			}
			if !sawTokenAuthorized {
				httpReq, _ := http.NewRequest(http.MethodPost, proxySrv.URL+"/v1/openai/chat/completions", strings.NewReader(`{}`))
				httpReq.Header.Set("Authorization", "Bearer "+req.LLMProxyToken)
				resp, err := http.DefaultClient.Do(httpReq)
				if err != nil {
					return sandbox.ExecResult{}, err
				}
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					return sandbox.ExecResult{}, fmt.Errorf("expected proxy token authorized during run, got %d", resp.StatusCode)
				}
				sawTokenAuthorized = true
			}
			return sandbox.ExecResult{
				ExitCode: 0,
				Stdout:   `{"result":"ok","usage":{"input_tokens":50,"output_tokens":20},"total_cost_usd":0.001}`,
			}, nil
		},
	}

	seedRun(t, st, store.Run{
		ID:          "run-bridge-proxy",
		IssueNumber: 99,
		IssueTitle:  "Bridge and proxy wiring",
		IssueURL:    "https://github.com/acme/demo/issues/99",
		Branch:      "factory/issue-99",
		Status:      "queued",
		CurrentStep: "spec",
	})

	eng := NewEngine(EngineDeps{
		Config:         cfg,
		Store:          st,
		Sandbox:        sb,
		Plugins:        host,
		Harnesses:      harness.NewDefaultRegistry(),
		ArtifactDir:    t.TempDir(),
		MCPBridge:      bridge,
		ToolBinaryPath: "/usr/local/bin/factory-tool",
		LLMProxy:       proxy,
		LLMProxyURL:    proxySrv.URL,
	})

	if err := eng.ExecuteRun(ctx, "run-bridge-proxy"); err != nil {
		t.Fatalf("ExecuteRun() error = %v", err)
	}
	if !sawTokenAuthorized {
		t.Fatal("expected proxy token to be authorized during run")
	}
	if len(observedReqs) != 3 {
		t.Fatalf("expected 3 sandbox exec requests (spec, build, review), got %d", len(observedReqs))
	}

	// Verify claude-code received --mcp-config /run/factory/mcp.json and opencode received proxy+mcp env.
	if !slices.Contains(observedReqs[0].Command, sandbox.ContainerMCPConfigPath) {
		t.Fatalf("expected spec claude command to include --mcp-config %s, got %v", sandbox.ContainerMCPConfigPath, observedReqs[0].Command)
	}
	for i, req := range observedReqs {
		if req.ToolBinaryPath != "/usr/local/bin/factory-tool" {
			t.Errorf("req[%d].ToolBinaryPath = %q, want /usr/local/bin/factory-tool", i, req.ToolBinaryPath)
		}
		if req.ToolBridgeSocket == "" || req.MCPConfigPath == "" {
			t.Errorf("req[%d] missing bridge socket or mcp config: %+v", i, req)
		}
		if req.LLMProxyURL != proxySrv.URL || req.LLMProxyToken == "" || req.LLMProxyToken != capturedProxyToken {
			t.Errorf("req[%d] missing or inconsistent LLMProxy fields: url=%q tok=%q", i, req.LLMProxyURL, req.LLMProxyToken)
		}
	}
	if !slices.Contains(observedReqs[1].ExtraEnv, "OPENAI_BASE_URL="+proxySrv.URL+"/v1/openai") {
		t.Fatalf("expected build opencode ExtraEnv to include proxy OPENAI_BASE_URL, got %v", observedReqs[1].ExtraEnv)
	}
	if !slices.Contains(observedReqs[1].ExtraEnv, "FACTORY_MCP_CONFIG="+sandbox.ContainerMCPConfigPath) {
		t.Fatalf("expected build opencode ExtraEnv to include FACTORY_MCP_CONFIG, got %v", observedReqs[1].ExtraEnv)
	}

	// After ExecuteRun exits, bridge socket/config must be closed & cleaned up and proxy token revoked.
	if _, statErr := os.Stat(capturedSocketPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected bridge socket %s removed after ExecuteRun, stat err=%v", capturedSocketPath, statErr)
	}
	if _, statErr := os.Stat(capturedMCPPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected mcp config %s removed after ExecuteRun, stat err=%v", capturedMCPPath, statErr)
	}

	postReq, _ := http.NewRequest(http.MethodPost, proxySrv.URL+"/v1/openai/chat/completions", strings.NewReader(`{}`))
	postReq.Header.Set("Authorization", "Bearer "+capturedProxyToken)
	postResp, err := http.DefaultClient.Do(postReq)
	if err != nil {
		t.Fatalf("post-run proxy request failed: %v", err)
	}
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected revoked token to return 401 after ExecuteRun, got %d", postResp.StatusCode)
	}
}

func TestEngine_EscalatesSameModelByReasoningEffortAndPassesHarnessArgs(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := testConfig()
	cfg.Crew.MaxRoundsPerTier = 1
	cfg.Crew.Planner.Harness = "codex"
	cfg.Crew.Planner.HarnessArgs = []string{"--no-daemon"}
	cfg.Crew.Planner.Tiers = []config.ModelTier{
		{Model: "sol-6.2", ReasoningEffort: "low"},
		{Model: "sol-6.2", ReasoningEffort: "high"},
	}
	cfg.Crew.Coder.Harness = "codex"
	cfg.Crew.Coder.HarnessArgs = []string{"--no-daemon"}
	cfg.Crew.Coder.Tiers = []config.ModelTier{
		{Model: "sol-6.2", ReasoningEffort: "low"},
		{Model: "sol-6.2", ReasoningEffort: "high"},
	}
	cfg.Crew.Reviewer.Harness = "codex"
	cfg.Crew.Reviewer.HarnessArgs = []string{"--no-daemon"}
	cfg.Crew.Reviewer.Tiers = []config.ModelTier{
		{Model: "sol-6.2", ReasoningEffort: "low"},
		{Model: "sol-6.2", ReasoningEffort: "high"},
	}

	var sandboxCommands [][]string

	sb := &fakeSandboxRunner{
		wsBase: t.TempDir(),
		onRunInSandbox: func(_ context.Context, req sandbox.ExecRequest, _ int) (sandbox.ExecResult, error) {
			sandboxCommands = append(sandboxCommands, slices.Clone(req.Command))
			return sandbox.ExecResult{
				ExitCode: 0,
				Stdout:   `{"type":"item.completed","item":{"type":"agent_message","text":"done"}}`,
			}, nil
		},
		onRunVerify: func(_ context.Context, _, _ string, verify config.VerifyConfig, callIndex int) (sandbox.VerifyReport, error) {
			if callIndex == 1 {
				return sandbox.VerifyReport{
					Passed:      false,
					FailedCheck: "test",
					Checks: []sandbox.CheckResult{
						{Name: "test", Command: verify.Test, Passed: false, ExitCode: 1, Output: "tier 0 failure"},
					},
				}, nil
			}
			return sandbox.VerifyReport{
				Passed: true,
				Checks: []sandbox.CheckResult{
					{Name: "test", Command: verify.Test, Passed: true, ExitCode: 0, Output: "PASS"},
					{Name: "lint", Command: verify.Lint, Passed: true, ExitCode: 0, Output: "clean"},
				},
			}, nil
		},
	}

	plugins := &fakePluginCaller{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			switch pluginName {
			case "planner":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "plan prompt"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "spec ready", SpecMarkdown: "# Spec"}, nil
			case "coder":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "code prompt"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "coded"}, nil
			case "reviewer":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "review prompt"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "LGTM"}, nil
			case "release":
				return pluginhost.AgentRunResult{Status: "done", PRTitle: "Fix issue", PRBody: "Closes #88"}, nil
			case "github":
				switch method {
				case MethodGitHubOpenPR:
					return OpenPRResult{PRNumber: 88, URL: "https://github.com/acme/demo/pull/88"}, nil
				case MethodGitHubMergePR:
					return MergePRResult{Merged: true, SHA: "cafebabe"}, nil
				}
			}
			return nil, fmt.Errorf("unexpected call %s.%s", pluginName, method)
		},
	}

	seedRun(t, st, store.Run{
		ID:          "run-effort-escalate",
		IssueNumber: 88,
		IssueTitle:  "Effort-based tier escalation",
		IssueURL:    "https://github.com/acme/demo/issues/88",
		Branch:      "factory/issue-88",
		Status:      "queued",
	})

	eng := NewEngine(EngineDeps{
		Config:    cfg,
		Store:     st,
		Plugins:   plugins,
		Sandbox:   sb,
		Harnesses: harness.NewDefaultRegistry(),
	})

	if err := eng.ExecuteRun(ctx, "run-effort-escalate"); err != nil {
		t.Fatalf("ExecuteRun() error = %v", err)
	}

	// Expected sandbox calls:
	// 0: planner (tier 0 -> low)
	// 1: coder tier 0 (low) -> fails verify
	// 2: coder tier 1 (high) -> passes verify
	// 3: reviewer tier 1 (high) -> LGTM
	if len(sandboxCommands) != 4 {
		t.Fatalf("expected 4 sandbox harness commands, got %d: %v", len(sandboxCommands), sandboxCommands)
	}

	for i, cmd := range sandboxCommands {
		if !slices.Contains(cmd, "--no-daemon") {
			t.Errorf("sandboxCommands[%d] missing --no-daemon: %v", i, cmd)
		}
		if !slices.Contains(cmd, "sol-6.2") {
			t.Errorf("sandboxCommands[%d] missing sol-6.2: %v", i, cmd)
		}
	}

	if !slices.Contains(sandboxCommands[0], "model_reasoning_effort=low") {
		t.Errorf("planner command expected model_reasoning_effort=low, got %v", sandboxCommands[0])
	}
	if !slices.Contains(sandboxCommands[1], "model_reasoning_effort=low") {
		t.Errorf("coder tier 0 command expected model_reasoning_effort=low, got %v", sandboxCommands[1])
	}
	if !slices.Contains(sandboxCommands[2], "model_reasoning_effort=high") {
		t.Errorf("coder tier 1 command expected model_reasoning_effort=high, got %v", sandboxCommands[2])
	}
	if !slices.Contains(sandboxCommands[3], "model_reasoning_effort=high") {
		t.Errorf("reviewer tier 1 command expected model_reasoning_effort=high, got %v", sandboxCommands[3])
	}
}

func TestHarnessArgsForSelection_DropsArgsWhenTierHarnessDiffers(t *testing.T) {
	role := config.RoleConfig{
		Harness:     "codex",
		HarnessArgs: []string{"--no-daemon", "", "  "},
	}
	got := harnessArgsForSelection(role, "codex")
	if !slices.Equal(got, []string{"--no-daemon"}) {
		t.Fatalf("same-harness args = %v, want [--no-daemon]", got)
	}
	if args := harnessArgsForSelection(role, "claude-code"); args != nil {
		t.Fatalf("tier harness override should drop role harness_args, got %v", args)
	}
	if args := harnessArgsForSelection(role, "opencode"); args != nil {
		t.Fatalf("opencode tier should drop codex harness_args, got %v", args)
	}
}
