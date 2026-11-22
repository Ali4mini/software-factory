package statemachine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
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
