package sandbox

import (
	"context"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
)

// CheckResult records the outcome of a single deterministic verification check.
type CheckResult struct {
	Name     string        `json:"name"`
	Command  string        `json:"command"`
	Passed   bool          `json:"passed"`
	ExitCode int           `json:"exit_code"`
	Output   string        `json:"output"`
	Duration time.Duration `json:"duration"`
}

// VerifyReport aggregates the ordered deterministic verification checks for a run.
type VerifyReport struct {
	Passed      bool          `json:"passed"`
	FailedCheck string        `json:"failed_check,omitempty"`
	Checks      []CheckResult `json:"checks"`
}

type verifyCheckSpec struct {
	name    string
	command string
}

// RunVerify executes deterministic verification checks in order: optional build
// (skipped when empty), test, lint, and custom[]. Execution short-circuits on
// the first failing check and reports its name, exit code, and combined output.
func (r *Runner) RunVerify(ctx context.Context, runID, workspaceDir string, verify config.VerifyConfig) (VerifyReport, error) {
	return runVerifyWithExecutor(ctx, runID, r.projectName, workspaceDir, verify, r.RunInSandbox)
}

func runVerifyWithExecutor(
	ctx context.Context,
	runID string,
	projectName string,
	workspaceDir string,
	verify config.VerifyConfig,
	execFn func(context.Context, ExecRequest) (ExecResult, error),
) (VerifyReport, error) {
	var checks []verifyCheckSpec

	if cmd := strings.TrimSpace(verify.Build); cmd != "" {
		checks = append(checks, verifyCheckSpec{name: "build", command: cmd})
	}
	if cmd := strings.TrimSpace(verify.Test); cmd != "" {
		checks = append(checks, verifyCheckSpec{name: "test", command: cmd})
	}
	if cmd := strings.TrimSpace(verify.Lint); cmd != "" {
		checks = append(checks, verifyCheckSpec{name: "lint", command: cmd})
	}
	for _, custom := range verify.Custom {
		if cmd := strings.TrimSpace(custom.Command); cmd != "" {
			checks = append(checks, verifyCheckSpec{
				name:    strings.TrimSpace(custom.Name),
				command: cmd,
			})
		}
	}

	report := VerifyReport{
		Passed: true,
		Checks: make([]CheckResult, 0, len(checks)),
	}

	for _, chk := range checks {
		res, err := execFn(ctx, ExecRequest{
			RunID:          runID,
			Project:        projectName,
			WorkspaceDir:   workspaceDir,
			Command:        []string{"sh", "-c", chk.command},
			DisableOAuth:   true,
			DisableSigning: true,
		})
		output := combineCheckOutput(res.Stdout, res.Stderr)
		if err != nil {
			if output == "" {
				output = err.Error()
			}
			report.Passed = false
			report.FailedCheck = chk.name
			report.Checks = append(report.Checks, CheckResult{
				Name:     chk.name,
				Command:  chk.command,
				Passed:   false,
				ExitCode: res.ExitCode,
				Output:   output,
				Duration: res.Duration,
			})
			return report, err
		}

		passed := res.ExitCode == 0
		report.Checks = append(report.Checks, CheckResult{
			Name:     chk.name,
			Command:  chk.command,
			Passed:   passed,
			ExitCode: res.ExitCode,
			Output:   output,
			Duration: res.Duration,
		})
		if !passed {
			report.Passed = false
			report.FailedCheck = chk.name
			return report, nil
		}
	}

	return report, nil
}

func combineCheckOutput(stdout, stderr string) string {
	switch {
	case stdout != "" && stderr != "":
		if strings.HasSuffix(stdout, "\n") {
			return stdout + stderr
		}
		return stdout + "\n" + stderr
	case stdout != "":
		return stdout
	default:
		return stderr
	}
}
