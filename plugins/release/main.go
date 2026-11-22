package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/risk"
)

var releaseManifest = pluginhost.Manifest{
	Name:    "release",
	Version: "0.1.0",
	API:     "^1",
	Provides: []pluginhost.Capability{
		{Kind: "agent", Role: "release"},
	},
	Permissions: pluginhost.Permissions{
		Filesystem: "none",
	},
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	handlers := map[string]pluginhost.RPCHandler{
		pluginhost.MethodAgentRun: handleAgentRun,
	}
	if err := pluginhost.ServeStdio(context.Background(), os.Stdin, os.Stdout, releaseManifest, handlers); err != nil {
		logger.Error("release plugin stdio server failed", "error", err)
		os.Exit(1)
	}
}

func handleAgentRun(_ context.Context, rawParams json.RawMessage) (any, error) {
	var params pluginhost.AgentRunParams
	if err := pluginhost.DecodeParams(rawParams, &params); err != nil {
		return nil, err
	}

	riskLevel, riskReasons := resolveRisk(params)
	shouldAutoMerge := params.AutoMerge && riskLevel == "low"
	mergeMethod := strings.TrimSpace(params.MergeMethod)
	if mergeMethod == "" {
		mergeMethod = "squash"
	}

	prTitle := buildPRTitle(params.IssueNumber, params.IssueTitle)
	prBody := buildPRBody(params, riskLevel, riskReasons, shouldAutoMerge, mergeMethod)

	var summary string
	if riskLevel == "high" {
		summary = fmt.Sprintf("prepared release PR %q (risk=high, held for human review)", prTitle)
	} else if shouldAutoMerge {
		summary = fmt.Sprintf("prepared release PR %q (risk=low, eligible for auto-merge via %s)", prTitle, mergeMethod)
	} else {
		summary = fmt.Sprintf("prepared release PR %q (risk=low, awaiting human merge)", prTitle)
	}

	res := pluginhost.AgentRunResult{
		Status:          "done",
		Summary:         summary,
		RiskFlag:        riskLevel == "high",
		RiskReason:      strings.Join(riskReasons, "; "),
		PRTitle:         prTitle,
		PRBody:          prBody,
		ShouldAutoMerge: shouldAutoMerge,
	}
	if params.Usage != nil {
		res.Usage = *params.Usage
	}
	return res, nil
}

func resolveRisk(params pluginhost.AgentRunParams) (string, []string) {
	var reasons []string
	seen := make(map[string]struct{})
	addReason := func(r string) {
		r = strings.TrimSpace(r)
		if r == "" {
			return
		}
		if _, ok := seen[r]; ok {
			return
		}
		seen[r] = struct{}{}
		reasons = append(reasons, r)
	}

	for _, r := range params.RiskReasons {
		addReason(r)
	}

	level := strings.ToLower(strings.TrimSpace(params.RiskLevel))
	hasEvalSignals := len(params.ChangedFiles) > 0 || len(params.IssueLabels) > 0 || params.LinesChanged > 0 || params.AgentRiskFlag
	if hasEvalSignals {
		policy := config.RiskPolicy{HonorAgentRiskFlag: true}
		if params.RiskPolicy != nil {
			policy = *params.RiskPolicy
		}
		eval := risk.Evaluate(policy, risk.EvalInput{
			ChangedFiles:    params.ChangedFiles,
			IssueLabels:     params.IssueLabels,
			LinesChanged:    params.LinesChanged,
			AgentRiskFlag:   params.AgentRiskFlag,
			AgentRiskReason: params.AgentRiskReason,
		})
		if eval.Level == "high" {
			level = "high"
			for _, r := range eval.Reasons {
				addReason(r)
			}
		} else if level == "" {
			level = eval.Level
		}
	}

	if len(reasons) > 0 {
		level = "high"
	}
	if level != "high" {
		level = "low"
	}
	return level, reasons
}

func buildPRTitle(issueNumber int, issueTitle string) string {
	title := strings.TrimSpace(issueTitle)
	switch {
	case title != "" && issueNumber > 0:
		ref := fmt.Sprintf("#%d", issueNumber)
		if strings.Contains(title, ref) {
			return title
		}
		return fmt.Sprintf("%s (%s)", title, ref)
	case title != "":
		return title
	case issueNumber > 0:
		return fmt.Sprintf("Factory release for #%d", issueNumber)
	default:
		return "Factory automated release"
	}
}

func buildPRBody(params pluginhost.AgentRunParams, riskLevel string, riskReasons []string, shouldAutoMerge bool, mergeMethod string) string {
	var b strings.Builder

	if params.IssueNumber > 0 {
		fmt.Fprintf(&b, "Closes #%d\n\n", params.IssueNumber)
	}

	b.WriteString("## Specification Summary\n")
	if spec := strings.TrimSpace(params.SpecMarkdown); spec != "" {
		b.WriteString(spec)
		b.WriteString("\n\n")
	} else if title := strings.TrimSpace(params.IssueTitle); title != "" {
		b.WriteString(title)
		b.WriteString("\n\n")
	} else {
		b.WriteString("No specification summary provided.\n\n")
	}

	b.WriteString("## Verification Evidence\n")
	if verify := strings.TrimSpace(params.VerifySummary); verify != "" {
		b.WriteString(verify)
		b.WriteString("\n\n")
	} else {
		b.WriteString("No verification evidence recorded.\n\n")
	}

	b.WriteString("## Independent Review Summary\n")
	if review := strings.TrimSpace(params.ReviewSummary); review != "" {
		b.WriteString(review)
		b.WriteString("\n\n")
	} else {
		b.WriteString("No review summary recorded.\n\n")
	}

	b.WriteString("## Risk Summary\n")
	fmt.Fprintf(&b, "- **Risk level:** `%s`\n", riskLevel)
	if len(riskReasons) > 0 {
		b.WriteString("- **Triggered risk reasons:**\n")
		for _, reason := range riskReasons {
			fmt.Fprintf(&b, "  - %s\n", reason)
		}
	} else {
		b.WriteString("- **Triggered risk reasons:** none\n")
	}

	switch {
	case riskLevel == "high":
		b.WriteString("- **Merge policy:** Held for human review and merge (auto-merge is disabled for high-risk PRs).\n")
	case shouldAutoMerge:
		fmt.Fprintf(&b, "- **Merge policy:** Eligible for auto-merge (`%s`) once required checks pass.\n", mergeMethod)
	default:
		b.WriteString("- **Merge policy:** Ready for human review and merge (auto-merge disabled in config).\n")
	}

	if runID := strings.TrimSpace(params.RunID); runID != "" {
		fmt.Fprintf(&b, "\n---\n_Generated by Software Factory (run `%s`)._\n", runID)
	}

	return b.String()
}
