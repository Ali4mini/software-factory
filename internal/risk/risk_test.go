package risk

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
)

func TestEvaluate_NonRiskyReturnsLow(t *testing.T) {
	policy := config.RiskPolicy{
		Paths:              []string{"migrations/**", "src/auth/**"},
		Labels:             []string{"security", "breaking-change"},
		MaxFilesChanged:    25,
		MaxLinesChanged:    800,
		HonorAgentRiskFlag: true,
	}

	res := Evaluate(policy, EvalInput{
		ChangedFiles: []string{"src/app.ts", "src/app_test.ts"},
		IssueLabels:  []string{"enhancement", "factory"},
		LinesChanged: 120,
	})

	if res.Level != "low" {
		t.Fatalf("expected Level %q, got %q (reasons: %v)", "low", res.Level, res.Reasons)
	}
	if len(res.Reasons) != 0 {
		t.Fatalf("expected empty Reasons, got %v", res.Reasons)
	}
}

func TestEvaluate_ProtectedFactoryPathsAlwaysHigh(t *testing.T) {
	if len(ProtectedFactoryPaths) != 4 {
		t.Fatalf("expected 4 ProtectedFactoryPaths, got %d: %v", len(ProtectedFactoryPaths), ProtectedFactoryPaths)
	}

	cases := []struct {
		name string
		file string
	}{
		{name: "factory.yaml", file: "factory.yaml"},
		{name: "factory.lock", file: "factory.lock"},
		{name: "devcontainer dockerfile", file: ".devcontainer/Dockerfile"},
		{name: "factory rules", file: ".factory/rules.md"},
		{name: "leading dot slash", file: "./factory.yaml"},
		{name: "leading slash", file: "/factory.lock"},
		{name: "nested devcontainer file", file: ".devcontainer/scripts/setup.sh"},
		{name: "windows backslash path", file: `.factory\sub\policy.yaml`},
		{name: "parent traversal to factory.yaml", file: "src/../factory.yaml"},
	}

	// Empty policy.Paths must still enforce ProtectedFactoryPaths.
	emptyPolicy := config.RiskPolicy{}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := Evaluate(emptyPolicy, EvalInput{
				ChangedFiles: []string{tc.file},
			})
			if res.Level != "high" {
				t.Fatalf("file %q with empty policy: expected Level %q, got %q", tc.file, "high", res.Level)
			}
			if len(res.Reasons) == 0 {
				t.Fatalf("file %q with empty policy: expected non-empty Reasons", tc.file)
			}
		})
	}
}

func TestEvaluate_GlobsLabelsThresholdsAndAgentFlag(t *testing.T) {
	basePolicy := config.RiskPolicy{
		Paths:              []string{"migrations/**", "src/auth/**"},
		Labels:             []string{"security", "breaking-change"},
		MaxFilesChanged:    25,
		MaxLinesChanged:    800,
		HonorAgentRiskFlag: true,
	}

	t.Run("doublestar path glob match", func(t *testing.T) {
		res := Evaluate(basePolicy, EvalInput{
			ChangedFiles: []string{"./migrations/001.sql"},
		})
		if res.Level != "high" {
			t.Fatalf("expected Level %q, got %q", "high", res.Level)
		}
		if len(res.Reasons) == 0 {
			t.Fatal("expected non-empty Reasons")
		}
	})

	t.Run("case-insensitive issue label match", func(t *testing.T) {
		res := Evaluate(basePolicy, EvalInput{
			ChangedFiles: []string{"src/app.ts"},
			IssueLabels:  []string{"Security"},
		})
		if res.Level != "high" {
			t.Fatalf("expected Level %q, got %q", "high", res.Level)
		}
		if len(res.Reasons) == 0 {
			t.Fatal("expected non-empty Reasons")
		}
	})

	t.Run("max_files_changed boundary and exceeded", func(t *testing.T) {
		filesAtLimit := make([]string, 25)
		for i := range filesAtLimit {
			filesAtLimit[i] = fmt.Sprintf("src/file_%02d.go", i)
		}
		atLimit := Evaluate(basePolicy, EvalInput{ChangedFiles: filesAtLimit})
		if atLimit.Level != "low" {
			t.Fatalf("at max_files_changed=25 expected %q, got %q (reasons: %v)", "low", atLimit.Level, atLimit.Reasons)
		}

		filesOverLimit := append(filesAtLimit, "src/file_25.go")
		overLimit := Evaluate(basePolicy, EvalInput{ChangedFiles: filesOverLimit})
		if overLimit.Level != "high" {
			t.Fatalf("over max_files_changed=25 expected %q, got %q", "high", overLimit.Level)
		}
		if len(overLimit.Reasons) == 0 {
			t.Fatal("expected non-empty Reasons")
		}
	})

	t.Run("max_lines_changed boundary and exceeded", func(t *testing.T) {
		atLimit := Evaluate(basePolicy, EvalInput{
			ChangedFiles: []string{"src/app.ts"},
			LinesChanged: 800,
		})
		if atLimit.Level != "low" {
			t.Fatalf("at max_lines_changed=800 expected %q, got %q (reasons: %v)", "low", atLimit.Level, atLimit.Reasons)
		}

		overLimit := Evaluate(basePolicy, EvalInput{
			ChangedFiles: []string{"src/app.ts"},
			LinesChanged: 801,
		})
		if overLimit.Level != "high" {
			t.Fatalf("over max_lines_changed=800 expected %q, got %q", "high", overLimit.Level)
		}
		if len(overLimit.Reasons) == 0 {
			t.Fatal("expected non-empty Reasons")
		}
	})

	t.Run("zero thresholds disable limits", func(t *testing.T) {
		disabledPolicy := config.RiskPolicy{
			MaxFilesChanged: 0,
			MaxLinesChanged: 0,
		}
		files := make([]string, 30)
		for i := range files {
			files[i] = fmt.Sprintf("src/f%d.go", i)
		}
		res := Evaluate(disabledPolicy, EvalInput{
			ChangedFiles: files,
			LinesChanged: 5000,
		})
		if res.Level != "low" {
			t.Fatalf("expected %q when thresholds disabled (0), got %q (reasons: %v)", "low", res.Level, res.Reasons)
		}
	})

	t.Run("honor_agent_risk_flag true vs false", func(t *testing.T) {
		resTrue := Evaluate(basePolicy, EvalInput{
			ChangedFiles:    []string{"src/app.ts"},
			AgentRiskFlag:   true,
			AgentRiskReason: "touches billing invariants",
		})
		if resTrue.Level != "high" {
			t.Fatalf("expected %q when AgentRiskFlag=true and honored, got %q", "high", resTrue.Level)
		}
		if len(resTrue.Reasons) == 0 || !strings.Contains(resTrue.Reasons[0], "touches billing invariants") {
			t.Fatalf("expected AgentRiskReason in Reasons, got %v", resTrue.Reasons)
		}

		noHonorPolicy := basePolicy
		noHonorPolicy.HonorAgentRiskFlag = false
		resFalse := Evaluate(noHonorPolicy, EvalInput{
			ChangedFiles:    []string{"src/app.ts"},
			AgentRiskFlag:   true,
			AgentRiskReason: "touches billing invariants",
		})
		if resFalse.Level != "low" {
			t.Fatalf("expected %q when HonorAgentRiskFlag=false, got %q (reasons: %v)", "low", resFalse.Level, resFalse.Reasons)
		}
	})

	t.Run("invalid glob pattern fails closed", func(t *testing.T) {
		badPolicy := config.RiskPolicy{
			Paths: []string{"[unclosed"},
		}
		res := Evaluate(badPolicy, EvalInput{
			ChangedFiles: []string{"src/app.ts"},
		})
		if res.Level != "high" {
			t.Fatalf("expected fail-closed %q for invalid glob pattern, got %q", "high", res.Level)
		}
		if len(res.Reasons) == 0 {
			t.Fatal("expected non-empty Reasons for invalid glob pattern")
		}
	})
}
