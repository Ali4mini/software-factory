package risk

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/bmatcuk/doublestar/v4"
)

// ProtectedFactoryPaths defines repository paths that are always treated as high
// risk regardless of project risk_policy configuration.
var ProtectedFactoryPaths = []string{
	"factory.yaml",
	"factory.lock",
	".devcontainer/**",
	".factory/**",
}

// EvalInput contains all deterministic signals evaluated against a RiskPolicy.
type EvalInput struct {
	ChangedFiles    []string
	IssueLabels     []string
	LinesChanged    int
	AgentRiskFlag   bool
	AgentRiskReason string
}

// EvalResult reports the deterministic risk level ("low" or "high") and reasons.
type EvalResult struct {
	Level   string
	Reasons []string
}

// Evaluate deterministically evaluates a change set and issue metadata against policy.
// ProtectedFactoryPaths are always enforced before any user-configured rules.
func Evaluate(policy config.RiskPolicy, in EvalInput) EvalResult {
	var reasons []string

	normalizedFiles := make([]string, 0, len(in.ChangedFiles))
	for _, f := range in.ChangedFiles {
		if norm := normalizePath(f); norm != "" {
			normalizedFiles = append(normalizedFiles, norm)
		}
	}

	policyPatterns := make([]string, 0, len(policy.Paths))
	for _, p := range policy.Paths {
		normPattern := normalizePattern(p)
		if normPattern == "" {
			continue
		}
		if _, err := doublestar.Match(normPattern, ""); err != nil {
			reasons = append(reasons, fmt.Sprintf("invalid risk_policy path pattern %q: %v", p, err))
			continue
		}
		policyPatterns = append(policyPatterns, normPattern)
	}

	for _, file := range normalizedFiles {
		protectedMatched := false
		for _, pattern := range ProtectedFactoryPaths {
			matched, err := doublestar.Match(pattern, file)
			if err != nil {
				reasons = append(reasons, fmt.Sprintf("invalid protected factory path pattern %q: %v", pattern, err))
				protectedMatched = true
				break
			}
			if matched {
				reasons = append(reasons, fmt.Sprintf("protected factory path %q matched %q", file, pattern))
				protectedMatched = true
				break
			}
		}
		if protectedMatched {
			continue
		}

		for _, pattern := range policyPatterns {
			matched, err := doublestar.Match(pattern, file)
			if err != nil {
				reasons = append(reasons, fmt.Sprintf("invalid risk_policy path pattern %q: %v", pattern, err))
				break
			}
			if matched {
				reasons = append(reasons, fmt.Sprintf("changed path %q matched policy glob %q", file, pattern))
				break
			}
		}
	}

	for _, issueLabel := range in.IssueLabels {
		trimmedIssueLabel := strings.TrimSpace(issueLabel)
		if trimmedIssueLabel == "" {
			continue
		}
		for _, policyLabel := range policy.Labels {
			trimmedPolicyLabel := strings.TrimSpace(policyLabel)
			if trimmedPolicyLabel == "" {
				continue
			}
			if strings.EqualFold(trimmedIssueLabel, trimmedPolicyLabel) {
				reasons = append(reasons, fmt.Sprintf("issue label %q matched policy label %q", issueLabel, policyLabel))
				break
			}
		}
	}

	if policy.MaxFilesChanged > 0 && len(normalizedFiles) > policy.MaxFilesChanged {
		reasons = append(reasons, fmt.Sprintf("files changed (%d) exceeds max_files_changed (%d)", len(normalizedFiles), policy.MaxFilesChanged))
	}

	if policy.MaxLinesChanged > 0 && in.LinesChanged > policy.MaxLinesChanged {
		reasons = append(reasons, fmt.Sprintf("lines changed (%d) exceeds max_lines_changed (%d)", in.LinesChanged, policy.MaxLinesChanged))
	}

	if policy.HonorAgentRiskFlag && in.AgentRiskFlag {
		if reason := strings.TrimSpace(in.AgentRiskReason); reason != "" {
			reasons = append(reasons, fmt.Sprintf("agent flagged risk: %s", reason))
		} else {
			reasons = append(reasons, "agent flagged risk")
		}
	}

	if len(reasons) > 0 {
		return EvalResult{
			Level:   "high",
			Reasons: reasons,
		}
	}

	return EvalResult{Level: "low"}
}

func normalizePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = filepath.ToSlash(p)
	p = strings.ReplaceAll(p, "\\", "/")
	p = path.Clean(p)
	for strings.HasPrefix(p, "/") || strings.HasPrefix(p, "./") {
		p = strings.TrimPrefix(p, "/")
		p = strings.TrimPrefix(p, "./")
	}
	if p == "." {
		return ""
	}
	return p
}

func normalizePattern(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = filepath.ToSlash(p)
	p = strings.ReplaceAll(p, "\\", "/")
	for strings.HasPrefix(p, "/") || strings.HasPrefix(p, "./") {
		p = strings.TrimPrefix(p, "/")
		p = strings.TrimPrefix(p, "./")
	}
	return p
}
