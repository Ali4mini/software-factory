package plugins_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/pluginhost"
)

var (
	buildOnce sync.Once
	buildDir  string
	buildErr  error
)

func buildPluginBinaries(t *testing.T) map[string]string {
	t.Helper()

	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "factory-agent-plugins-*")
		if err != nil {
			buildErr = fmt.Errorf("create temp bin dir: %w", err)
			return
		}
		buildDir = dir

		plugins := []struct {
			name string
			pkg  string
		}{
			{name: "planner", pkg: "./planner"},
			{name: "coder", pkg: "./coder"},
			{name: "reviewer", pkg: "./reviewer"},
			{name: "release", pkg: "./release"},
		}

		for _, p := range plugins {
			outPath := filepath.Join(dir, "factory-plugin-"+p.name)
			cmd := exec.Command("go", "build", "-o", outPath, p.pkg)
			cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
			if out, err := cmd.CombinedOutput(); err != nil {
				buildErr = fmt.Errorf("build plugin %s (%s): %w\n%s", p.name, p.pkg, err, string(out))
				return
			}
		}
	})

	if buildErr != nil {
		t.Fatalf("failed to build built-in agent plugins: %v", buildErr)
	}

	return map[string]string{
		"planner":  filepath.Join(buildDir, "factory-plugin-planner"),
		"coder":    filepath.Join(buildDir, "factory-plugin-coder"),
		"reviewer": filepath.Join(buildDir, "factory-plugin-reviewer"),
		"release":  filepath.Join(buildDir, "factory-plugin-release"),
	}
}

func startAgentPluginHost(t *testing.T) *pluginhost.Host {
	t.Helper()

	bins := buildPluginBinaries(t)
	host := pluginhost.NewHost()
	for _, name := range []string{"planner", "coder", "reviewer", "release"} {
		host.RegisterBuiltin(name, bins[name], nil)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := host.Start(ctx); err != nil {
		t.Fatalf("host.Start() error = %v", err)
	}
	t.Cleanup(func() {
		if err := host.Close(); err != nil {
			t.Errorf("host.Close() error = %v", err)
		}
	})

	// Verify manifests and health across all 4 built-in crew agent plugins.
	expectedRoles := map[string]string{
		"planner":  "planner",
		"coder":    "coder",
		"reviewer": "reviewer",
		"release":  "release",
	}
	for name, wantRole := range expectedRoles {
		m, ok := host.Manifest(name)
		if !ok {
			t.Fatalf("Manifest(%q) missing", name)
		}
		if m.API != "^1" {
			t.Fatalf("plugin %q API = %q, want %q", name, m.API, "^1")
		}
		if len(m.Provides) == 0 || m.Provides[0].Kind != "agent" || m.Provides[0].Role != wantRole {
			t.Fatalf("plugin %q Provides = %+v, want kind=agent role=%q", name, m.Provides, wantRole)
		}
		if len(m.Permissions.Network) != 0 || len(m.Permissions.Secrets) != 0 {
			t.Fatalf("plugin %q should not request network or secret permissions: %+v", name, m.Permissions)
		}
	}

	health := host.Health(ctx)
	for name := range expectedRoles {
		st, ok := health[name]
		if !ok || !st.OK {
			t.Fatalf("plugin %q health = %+v (present=%v), want OK=true", name, st, ok)
		}
	}

	return host
}

func TestMain(m *testing.M) {
	code := m.Run()
	if buildDir != "" {
		_ = os.RemoveAll(buildDir)
	}
	os.Exit(code)
}

func TestPlanner_ParsesSpecWaitingHumanAndChildIssues(t *testing.T) {
	host := startAgentPluginHost(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	t.Run("prepare prompt includes issue rules answers and strict JSON contract", func(t *testing.T) {
		var res pluginhost.AgentRunResult
		err := host.Call(ctx, "planner", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			Mode:         "prepare",
			RunID:        "run-101",
			Step:         "spec",
			IssueNumber:  42,
			IssueTitle:   "Add CSV export endpoint",
			IssueBody:    "Export filtered invoices as CSV.",
			ProjectRules: "All HTTP handlers must return structured JSON errors.",
			HumanAnswers: []string{"Use RFC 4180 CSV with UTF-8 BOM disabled."},
			Round:        1,
		}, &res)
		if err != nil {
			t.Fatalf("planner prepare error = %v", err)
		}
		if res.Status != "done" {
			t.Fatalf("Status = %q, want done", res.Status)
		}
		for _, want := range []string{
			"#42",
			"Add CSV export endpoint",
			"Export filtered invoices as CSV.",
			"All HTTP handlers must return structured JSON errors.",
			"Use RFC 4180 CSV with UTF-8 BOM disabled.",
			pluginhost.FactoryJSONStartMarker,
			pluginhost.FactoryJSONEndMarker,
		} {
			if !strings.Contains(res.Prompt, want) {
				t.Errorf("planner prompt missing %q\nprompt:\n%s", want, res.Prompt)
			}
		}
	})

	t.Run("clean spec returns done", func(t *testing.T) {
		rawOutput := `Here is the implementation plan after reviewing the issue:
<<<FACTORY_JSON>>>
{
  "status": "done",
  "summary": "Prepared spec for CSV export endpoint",
  "spec_markdown": "# Spec: CSV Export\n\n## Acceptance Criteria\n- GET /api/v1/invoices.csv streams RFC 4180 CSV",
  "risk_flag": false,
  "risk_reason": ""
}
<<<END_FACTORY_JSON>>>`

		var res pluginhost.AgentRunResult
		err := host.Call(ctx, "planner", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			Mode:           "parse",
			RunID:          "run-101",
			Step:           "spec",
			RawAgentOutput: rawOutput,
			Usage:          &pluginhost.Usage{TokensIn: 1200, TokensOut: 450, CostUSD: 0.012},
		}, &res)
		if err != nil {
			t.Fatalf("planner parse clean spec error = %v", err)
		}
		if res.Status != "done" {
			t.Fatalf("Status = %q, want done", res.Status)
		}
		if !strings.Contains(res.SpecMarkdown, "# Spec: CSV Export") {
			t.Errorf("SpecMarkdown = %q, want spec heading", res.SpecMarkdown)
		}
		if res.Summary != "Prepared spec for CSV export endpoint" {
			t.Errorf("Summary = %q", res.Summary)
		}
		if len(res.Questions) != 0 || len(res.ChildIssues) != 0 {
			t.Errorf("expected no questions or child issues, got questions=%v child_issues=%v", res.Questions, res.ChildIssues)
		}
		if res.Usage.TokensIn != 1200 || res.Usage.TokensOut != 450 {
			t.Errorf("Usage = %+v, want tokens_in=1200 tokens_out=450", res.Usage)
		}
	})

	t.Run("questions returns waiting_human", func(t *testing.T) {
		rawOutput := `I need clarification before writing the spec.
<<<FACTORY_JSON>>>
{
  "status": "waiting_human",
  "summary": "Clarification needed on invoice date range and pagination limits",
  "questions": [
    "Should the CSV export include voided invoices?",
    "What is the maximum number of rows per export?"
  ],
  "risk_flag": false
}
<<<END_FACTORY_JSON>>>`

		var res pluginhost.AgentRunResult
		err := host.Call(ctx, "planner", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			Mode:           "parse",
			RunID:          "run-102",
			Step:           "spec",
			RawAgentOutput: rawOutput,
		}, &res)
		if err != nil {
			t.Fatalf("planner parse waiting_human error = %v", err)
		}
		if res.Status != "waiting_human" {
			t.Fatalf("Status = %q, want waiting_human", res.Status)
		}
		if len(res.Questions) != 2 {
			t.Fatalf("len(Questions) = %d, want 2 (%v)", len(res.Questions), res.Questions)
		}
		if res.Questions[0] != "Should the CSV export include voided invoices?" {
			t.Errorf("Questions[0] = %q", res.Questions[0])
		}
	})

	t.Run("oversized issue returns child_issues", func(t *testing.T) {
		rawOutput := `This issue spans backend schema, API, and frontend UI. Splitting into atomic issues:
<<<FACTORY_JSON>>>
{
  "status": "done",
  "summary": "Split oversized billing overhaul into 2 child issues",
  "child_issues": [
    {
      "title": "Add billing_exports table migration",
      "body": "Create SQL migration and repository layer.",
      "labels": ["factory", "database"]
    },
    {
      "title": "Expose CSV download endpoint",
      "body": "Add GET /api/v1/exports/{id} handler and tests.",
      "labels": ["factory"]
    }
  ],
  "risk_flag": true,
  "risk_reason": "Includes database schema migration"
}
<<<END_FACTORY_JSON>>>`

		var res pluginhost.AgentRunResult
		err := host.Call(ctx, "planner", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			Mode:           "parse",
			RunID:          "run-103",
			Step:           "spec",
			RawAgentOutput: rawOutput,
		}, &res)
		if err != nil {
			t.Fatalf("planner parse child_issues error = %v", err)
		}
		if res.Status != "done" {
			t.Fatalf("Status = %q, want done", res.Status)
		}
		if len(res.ChildIssues) != 2 {
			t.Fatalf("len(ChildIssues) = %d, want 2", len(res.ChildIssues))
		}
		if res.ChildIssues[0].Title != "Add billing_exports table migration" {
			t.Errorf("ChildIssues[0].Title = %q", res.ChildIssues[0].Title)
		}
		if len(res.ChildIssues[0].Labels) != 2 || res.ChildIssues[0].Labels[1] != "database" {
			t.Errorf("ChildIssues[0].Labels = %v", res.ChildIssues[0].Labels)
		}
		if !res.RiskFlag || res.RiskReason != "Includes database schema migration" {
			t.Errorf("risk = (%v, %q), want (true, Includes database schema migration)", res.RiskFlag, res.RiskReason)
		}
	})
}

func TestCoder_BuildsPromptWithSpecRulesAndPriorFailure(t *testing.T) {
	host := startAgentPluginHost(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	spec := "# Spec: Retry Backoff\n\nImplement exponential backoff with jitter capped at 30s."
	rules := "Use Go stdlib only; no external retry libraries; table-driven unit tests required."

	t.Run("round 1 prompt includes spec and project rules without prior failure", func(t *testing.T) {
		var res pluginhost.AgentRunResult
		err := host.Call(ctx, "coder", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			Mode:         "prepare",
			RunID:        "run-201",
			Step:         "build",
			IssueNumber:  77,
			IssueTitle:   "Add exponential backoff to webhook client",
			SpecMarkdown: spec,
			ProjectRules: rules,
			Round:        1,
		}, &res)
		if err != nil {
			t.Fatalf("coder prepare round 1 error = %v", err)
		}
		if res.Status != "done" {
			t.Fatalf("Status = %q, want done", res.Status)
		}
		for _, want := range []string{
			spec,
			rules,
			pluginhost.FactoryJSONStartMarker,
			pluginhost.FactoryJSONEndMarker,
		} {
			if !strings.Contains(res.Prompt, want) {
				t.Errorf("round 1 prompt missing %q\nprompt:\n%s", want, res.Prompt)
			}
		}
		if strings.Contains(res.Prompt, "Prior Round Failure") {
			t.Errorf("round 1 prompt should not contain prior failure section")
		}
	})

	t.Run("round > 1 prompt injects verify and review failure feedback", func(t *testing.T) {
		priorErr := "verify(test) failed:\n--- FAIL: TestBackoffCap (0.00s)\n    backoff_test.go:44: got 64s, want <= 30s\nreview blocking:\n- internal/webhook/backoff.go:29: missing context cancellation check"

		var res pluginhost.AgentRunResult
		err := host.Call(ctx, "coder", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			Mode:         "prepare",
			RunID:        "run-201",
			Step:         "build",
			IssueNumber:  77,
			IssueTitle:   "Add exponential backoff to webhook client",
			SpecMarkdown: spec,
			ProjectRules: rules,
			PriorFailure: priorErr,
			Round:        2,
		}, &res)
		if err != nil {
			t.Fatalf("coder prepare round 2 error = %v", err)
		}
		if res.Status != "done" {
			t.Fatalf("Status = %q, want done", res.Status)
		}
		for _, want := range []string{
			spec,
			rules,
			"Round 2",
			"FAIL: TestBackoffCap",
			"missing context cancellation check",
		} {
			if !strings.Contains(res.Prompt, want) {
				t.Errorf("round 2 prompt missing %q\nprompt:\n%s", want, res.Prompt)
			}
		}
	})

	t.Run("parse mode extracts structured coder completion", func(t *testing.T) {
		rawOutput := `Implemented capped exponential backoff and fixed the context cancellation check.
<<<FACTORY_JSON>>>
{
  "status": "done",
  "summary": "Fixed backoff cap at 30s and added ctx.Done() check in sleep loop",
  "risk_flag": false
}
<<<END_FACTORY_JSON>>>`

		var res pluginhost.AgentRunResult
		err := host.Call(ctx, "coder", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			Mode:           "parse",
			RunID:          "run-201",
			Step:           "build",
			Round:          2,
			RawAgentOutput: rawOutput,
			Usage:          &pluginhost.Usage{TokensIn: 3000, TokensOut: 900, CostUSD: 0.04},
		}, &res)
		if err != nil {
			t.Fatalf("coder parse error = %v", err)
		}
		if res.Status != "done" {
			t.Fatalf("Status = %q, want done", res.Status)
		}
		if !strings.Contains(res.Summary, "Fixed backoff cap") {
			t.Errorf("Summary = %q", res.Summary)
		}
		if res.Usage.TokensIn != 3000 {
			t.Errorf("Usage = %+v", res.Usage)
		}
	})

	t.Run("malformed output returns failed status", func(t *testing.T) {
		var res pluginhost.AgentRunResult
		err := host.Call(ctx, "coder", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			Mode:           "parse",
			RunID:          "run-201",
			Step:           "build",
			RawAgentOutput: "unstructured output with no json block",
		}, &res)
		if err != nil {
			t.Fatalf("coder parse malformed error = %v", err)
		}
		if res.Status != "failed" {
			t.Fatalf("Status = %q, want failed", res.Status)
		}
	})
}

func TestReviewer_ParsesBlockingVsNonBlockingFindings(t *testing.T) {
	host := startAgentPluginHost(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	t.Run("prepare prompt includes spec diff verify summary and JSON schema", func(t *testing.T) {
		var res pluginhost.AgentRunResult
		err := host.Call(ctx, "reviewer", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			Mode:          "prepare",
			RunID:         "run-301",
			Step:          "review",
			IssueNumber:   88,
			IssueTitle:    "Sanitize redirect URL",
			SpecMarkdown:  "Reject external hosts in redirect parameter.",
			ProjectRules:  "Never log raw session tokens.",
			VerifySummary: "go test ./... PASS (42 tests)",
			DiffPatch:     "diff --git a/auth.go b/auth.go\n+if !isRelative(next) { return ErrInvalidRedirect }",
		}, &res)
		if err != nil {
			t.Fatalf("reviewer prepare error = %v", err)
		}
		for _, want := range []string{
			"Reject external hosts in redirect parameter.",
			"Never log raw session tokens.",
			"go test ./... PASS",
			"diff --git a/auth.go b/auth.go",
			pluginhost.FactoryJSONStartMarker,
			pluginhost.FactoryJSONEndMarker,
		} {
			if !strings.Contains(res.Prompt, want) {
				t.Errorf("reviewer prompt missing %q", want)
			}
		}
	})

	t.Run("blocking finding forces status failed and populates blocking_findings", func(t *testing.T) {
		rawOutput := `Review complete. Found one blocking bug and one style nit.
<<<FACTORY_JSON>>>
{
  "status": "done",
  "summary": "Found protocol-relative redirect bypass",
  "findings": [
    {
      "severity": "blocking",
      "file": "internal/auth/redirect.go",
      "line": 27,
      "message": "isRelative allows //evil.example.com protocol-relative URLs"
    },
    {
      "severity": "warning",
      "file": "internal/auth/redirect.go",
      "line": 12,
      "message": "consider precompiling helper comment"
    }
  ],
  "risk_flag": false
}
<<<END_FACTORY_JSON>>>`

		var res pluginhost.AgentRunResult
		err := host.Call(ctx, "reviewer", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			Mode:           "parse",
			RunID:          "run-301",
			Step:           "review",
			RawAgentOutput: rawOutput,
		}, &res)
		if err != nil {
			t.Fatalf("reviewer parse blocking error = %v", err)
		}
		if res.Status != "failed" {
			t.Fatalf("Status = %q, want failed when blocking findings exist", res.Status)
		}
		if len(res.BlockingFindings) != 1 {
			t.Fatalf("len(BlockingFindings) = %d, want 1 (%v)", len(res.BlockingFindings), res.BlockingFindings)
		}
		if !strings.Contains(res.BlockingFindings[0], "internal/auth/redirect.go:27") ||
			!strings.Contains(res.BlockingFindings[0], "protocol-relative") {
			t.Errorf("BlockingFindings[0] = %q", res.BlockingFindings[0])
		}
		if len(res.Warnings) != 1 {
			t.Fatalf("len(Warnings) = %d, want 1 (%v)", len(res.Warnings), res.Warnings)
		}
	})

	t.Run("clean review with only non-blocking warnings returns done", func(t *testing.T) {
		rawOutput := `<<<FACTORY_JSON>>>
{
  "status": "done",
  "summary": "Redirect validation handles relative and protocol-relative edge cases cleanly",
  "blocking_findings": [],
  "warnings": ["minor: could add fuzz test for malformed URLs"],
  "risk_flag": false
}
<<<END_FACTORY_JSON>>>`

		var res pluginhost.AgentRunResult
		err := host.Call(ctx, "reviewer", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			Mode:           "parse",
			RunID:          "run-301",
			Step:           "review",
			RawAgentOutput: rawOutput,
		}, &res)
		if err != nil {
			t.Fatalf("reviewer parse clean error = %v", err)
		}
		if res.Status != "done" {
			t.Fatalf("Status = %q, want done", res.Status)
		}
		if len(res.BlockingFindings) != 0 {
			t.Errorf("BlockingFindings = %v, want empty", res.BlockingFindings)
		}
		if len(res.Warnings) != 1 {
			t.Errorf("Warnings = %v, want 1 warning", res.Warnings)
		}
		if res.RiskFlag {
			t.Errorf("RiskFlag = true, want false")
		}
	})

	t.Run("clean review with risk escalation preserves done and risk_flag", func(t *testing.T) {
		rawOutput := `<<<FACTORY_JSON>>>
{
  "status": "done",
  "summary": "Implementation looks solid, but touches authentication token parsing",
  "blocking_findings": [],
  "risk_flag": true,
  "risk_reason": "Modifies JWT verification middleware; requires human sign-off"
}
<<<END_FACTORY_JSON>>>`

		var res pluginhost.AgentRunResult
		err := host.Call(ctx, "reviewer", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			Mode:           "parse",
			RunID:          "run-302",
			Step:           "review",
			RawAgentOutput: rawOutput,
		}, &res)
		if err != nil {
			t.Fatalf("reviewer parse risk escalation error = %v", err)
		}
		if res.Status != "done" {
			t.Fatalf("Status = %q, want done", res.Status)
		}
		if !res.RiskFlag {
			t.Fatalf("RiskFlag = false, want true")
		}
		if res.RiskReason != "Modifies JWT verification middleware; requires human sign-off" {
			t.Errorf("RiskReason = %q", res.RiskReason)
		}
	})
}

func TestRelease_FormatsPRBodyWithEvidenceAndRiskSummary(t *testing.T) {
	host := startAgentPluginHost(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	t.Run("low risk with auto_merge enabled formats evidence and allows auto-merge", func(t *testing.T) {
		var res pluginhost.AgentRunResult
		err := host.Call(ctx, "release", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			RunID:         "run-401",
			Step:          "release",
			IssueNumber:   55,
			IssueTitle:    "Add healthcheck latency metric",
			SpecMarkdown:  "Expose healthcheck duration histogram on /metrics.",
			VerifySummary: "build: PASS\ntest: PASS (128 passed)\nlint: PASS",
			ReviewSummary: "Clean implementation with full unit test coverage.",
			RiskLevel:     "low",
			AutoMerge:     true,
			MergeMethod:   "squash",
		}, &res)
		if err != nil {
			t.Fatalf("release low-risk error = %v", err)
		}
		if res.Status != "done" {
			t.Fatalf("Status = %q, want done", res.Status)
		}
		if !strings.Contains(res.PRTitle, "Add healthcheck latency metric") || !strings.Contains(res.PRTitle, "#55") {
			t.Errorf("PRTitle = %q", res.PRTitle)
		}
		if !res.ShouldAutoMerge {
			t.Errorf("ShouldAutoMerge = false, want true for low-risk PR with auto_merge=true")
		}
		if res.RiskFlag {
			t.Errorf("RiskFlag = true, want false for low-risk PR")
		}
		for _, want := range []string{
			"Closes #55",
			"Expose healthcheck duration histogram on /metrics.",
			"test: PASS (128 passed)",
			"Clean implementation with full unit test coverage.",
			"low",
			"auto",
		} {
			if !strings.Contains(strings.ToLower(res.PRBody), strings.ToLower(want)) {
				t.Errorf("PRBody missing %q\nbody:\n%s", want, res.PRBody)
			}
		}
	})

	t.Run("high risk with auto_merge enabled holds for human and lists exact risk reasons", func(t *testing.T) {
		reasons := []string{
			`changed path "src/auth/jwt.go" matched policy glob "src/auth/**"`,
			"agent flagged risk: modifies token signature verification",
		}
		var res pluginhost.AgentRunResult
		err := host.Call(ctx, "release", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			RunID:         "run-402",
			Step:          "release",
			IssueNumber:   99,
			IssueTitle:    "Rotate JWT signing keys",
			SpecMarkdown:  "Support dual active signing keys during rotation window.",
			VerifySummary: "build: PASS\ntest: PASS\nlint: PASS",
			ReviewSummary: "Code is clean; escalated for human review due to auth touch.",
			RiskLevel:     "high",
			RiskReasons:   reasons,
			AutoMerge:     true,
			MergeMethod:   "squash",
		}, &res)
		if err != nil {
			t.Fatalf("release high-risk error = %v", err)
		}
		if res.Status != "done" {
			t.Fatalf("Status = %q, want done", res.Status)
		}
		if res.ShouldAutoMerge {
			t.Fatalf("ShouldAutoMerge = true, want false for high-risk PR")
		}
		if !res.RiskFlag {
			t.Fatalf("RiskFlag = false, want true for high-risk PR")
		}
		for _, want := range []string{
			"Closes #99",
			"high",
			reasons[0],
			reasons[1],
			"human",
		} {
			if !strings.Contains(res.PRBody, want) {
				t.Errorf("PRBody missing %q\nbody:\n%s", want, res.PRBody)
			}
		}
	})

	t.Run("protected factory path fallback evaluates high risk via internal/risk", func(t *testing.T) {
		var res pluginhost.AgentRunResult
		err := host.Call(ctx, "release", pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
			RunID:         "run-403",
			Step:          "release",
			IssueNumber:   104,
			IssueTitle:    "Tune lint timeout",
			SpecMarkdown:  "Update verify step timeout in factory.yaml.",
			VerifySummary: "test: PASS",
			ReviewSummary: "Looks good.",
			ChangedFiles:  []string{"factory.yaml"},
			AutoMerge:     true,
		}, &res)
		if err != nil {
			t.Fatalf("release protected-path error = %v", err)
		}
		if res.ShouldAutoMerge {
			t.Fatalf("ShouldAutoMerge = true, want false when factory.yaml changed")
		}
		if !res.RiskFlag {
			t.Fatalf("RiskFlag = false, want true when factory.yaml changed")
		}
		if !strings.Contains(res.PRBody, "factory.yaml") {
			t.Errorf("PRBody missing protected factory path reason\nbody:\n%s", res.PRBody)
		}
	})
}
