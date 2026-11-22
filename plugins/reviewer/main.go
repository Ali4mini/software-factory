package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/Ali4mini/software-factory/internal/pluginhost"
)

var reviewerManifest = pluginhost.Manifest{
	Name:    "reviewer",
	Version: "0.1.0",
	API:     "^1",
	Provides: []pluginhost.Capability{
		{Kind: "agent", Role: "reviewer"},
	},
	Permissions: pluginhost.Permissions{
		Filesystem: "none",
	},
}

type reviewerPayload struct {
	Status           string                     `json:"status"`
	Summary          string                     `json:"summary"`
	BlockingFindings []string                   `json:"blocking_findings"`
	Warnings         []string                   `json:"warnings"`
	Findings         []pluginhost.ReviewFinding `json:"findings"`
	RiskFlag         bool                       `json:"risk_flag"`
	RiskReason       string                     `json:"risk_reason"`
	Usage            *pluginhost.Usage          `json:"usage,omitempty"`
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	handlers := map[string]pluginhost.RPCHandler{
		pluginhost.MethodAgentRun: handleAgentRun,
	}
	if err := pluginhost.ServeStdio(context.Background(), os.Stdin, os.Stdout, reviewerManifest, handlers); err != nil {
		logger.Error("reviewer plugin stdio server failed", "error", err)
		os.Exit(1)
	}
}

func handleAgentRun(_ context.Context, rawParams json.RawMessage) (any, error) {
	var params pluginhost.AgentRunParams
	if err := pluginhost.DecodeParams(rawParams, &params); err != nil {
		return nil, err
	}

	mode := strings.ToLower(strings.TrimSpace(params.Mode))
	switch mode {
	case "prepare":
		return prepareReviewerPrompt(params), nil
	case "parse":
		return parseReviewerOutput(params), nil
	case "":
		if strings.TrimSpace(params.RawAgentOutput) != "" {
			return parseReviewerOutput(params), nil
		}
		return prepareReviewerPrompt(params), nil
	default:
		return nil, &pluginhost.RPCError{
			Code:    pluginhost.ErrCodeInvalidParams,
			Message: fmt.Sprintf("unsupported reviewer agent.run mode %q", params.Mode),
		}
	}
}

func prepareReviewerPrompt(params pluginhost.AgentRunParams) pluginhost.AgentRunResult {
	var b strings.Builder

	b.WriteString("You are the Factory Reviewer agent performing an independent code review.\n")
	b.WriteString("Inspect the diff against the specification, project rules, and verification results.\n")
	b.WriteString("- Report bugs, security vulnerabilities, missing edge cases, or spec violations as blocking findings (`severity: \"blocking\"`).\n")
	b.WriteString("- Report style nits or optional follow-ups as non-blocking warnings (`severity: \"warning\"` or `\"info\"`).\n")
	b.WriteString("- Set `risk_flag: true` with a clear `risk_reason` if the change warrants mandatory human review/merge even when technically clean.\n\n")

	if params.IssueNumber > 0 || strings.TrimSpace(params.IssueTitle) != "" {
		b.WriteString("## Issue\n")
		if params.IssueNumber > 0 {
			fmt.Fprintf(&b, "- Number: #%d\n", params.IssueNumber)
		}
		if title := strings.TrimSpace(params.IssueTitle); title != "" {
			fmt.Fprintf(&b, "- Title: %s\n", title)
		}
		if params.Round > 0 {
			fmt.Fprintf(&b, "- Review Round: %d\n", params.Round)
		}
		b.WriteString("\n")
	}

	if spec := strings.TrimSpace(params.SpecMarkdown); spec != "" {
		b.WriteString("## Specification\n")
		b.WriteString(spec)
		b.WriteString("\n\n")
	}

	if rules := strings.TrimSpace(params.ProjectRules); rules != "" {
		b.WriteString("## Project Rules\n")
		b.WriteString(rules)
		b.WriteString("\n\n")
	}

	if verify := strings.TrimSpace(params.VerifySummary); verify != "" {
		b.WriteString("## Verification Summary\n")
		b.WriteString(verify)
		b.WriteString("\n\n")
	}

	if diff := strings.TrimSpace(params.DiffPatch); diff != "" {
		b.WriteString("## Diff\n```diff\n")
		b.WriteString(diff)
		b.WriteString("\n```\n\n")
	}

	b.WriteString("## Required Output Format\n")
	b.WriteString("End your review with a single JSON object wrapped strictly between ")
	b.WriteString(pluginhost.FactoryJSONStartMarker)
	b.WriteString(" and ")
	b.WriteString(pluginhost.FactoryJSONEndMarker)
	b.WriteString(":\n")
	b.WriteString(pluginhost.FactoryJSONStartMarker + "\n")
	b.WriteString(`{
  "status": "done | failed",
  "summary": "concise overall review assessment",
  "blocking_findings": ["path/file.go:42: concise blocking defect"],
  "warnings": ["non-blocking suggestion"],
  "findings": [
    {"severity": "blocking | warning | info", "file": "path/file.go", "line": 42, "message": "detail"}
  ],
  "risk_flag": false,
  "risk_reason": ""
}` + "\n")
	b.WriteString(pluginhost.FactoryJSONEndMarker + "\n")

	res := pluginhost.AgentRunResult{
		Status:  "done",
		Summary: "prepared reviewer prompt",
		Prompt:  b.String(),
	}
	if params.Usage != nil {
		res.Usage = *params.Usage
	}
	return res
}

func parseReviewerOutput(params pluginhost.AgentRunParams) pluginhost.AgentRunResult {
	var usage pluginhost.Usage
	if params.Usage != nil {
		usage = *params.Usage
	}

	var parsed reviewerPayload
	if err := pluginhost.ExtractFactoryJSON(params.RawAgentOutput, &parsed); err != nil {
		return pluginhost.AgentRunResult{
			Status:  "failed",
			Summary: fmt.Sprintf("failed to parse reviewer output: %v", err),
			Usage:   usage,
		}
	}

	if params.Usage == nil && parsed.Usage != nil {
		usage = *parsed.Usage
	}

	var (
		blocking     []string
		warnings     []string
		findings     []pluginhost.ReviewFinding
		seenBlocking = make(map[string]struct{})
		seenWarnings = make(map[string]struct{})
	)

	addBlocking := func(msg string) {
		msg = strings.TrimSpace(msg)
		if msg == "" {
			return
		}
		if _, ok := seenBlocking[msg]; ok {
			return
		}
		seenBlocking[msg] = struct{}{}
		blocking = append(blocking, msg)
	}
	addWarning := func(msg string) {
		msg = strings.TrimSpace(msg)
		if msg == "" {
			return
		}
		if _, ok := seenWarnings[msg]; ok {
			return
		}
		seenWarnings[msg] = struct{}{}
		warnings = append(warnings, msg)
	}

	for _, b := range parsed.BlockingFindings {
		addBlocking(b)
	}
	for _, w := range parsed.Warnings {
		addWarning(w)
	}
	for _, f := range parsed.Findings {
		msg := strings.TrimSpace(f.Message)
		if msg == "" {
			continue
		}
		sev := strings.ToLower(strings.TrimSpace(f.Severity))
		if sev == "" {
			sev = "warning"
		}
		normalized := pluginhost.ReviewFinding{
			Severity: sev,
			File:     strings.TrimSpace(f.File),
			Line:     f.Line,
			Message:  msg,
			Rule:     strings.TrimSpace(f.Rule),
		}
		findings = append(findings, normalized)

		formatted := formatFinding(normalized)
		if isBlockingSeverity(sev) {
			addBlocking(formatted)
		} else {
			addWarning(formatted)
		}
	}

	rawStatus := strings.ToLower(strings.TrimSpace(parsed.Status))
	status := "done"
	switch {
	case len(blocking) > 0:
		status = "failed"
	case rawStatus == "failed" || rawStatus == "needs_human":
		status = rawStatus
	default:
		status = "done"
	}

	summary := strings.TrimSpace(parsed.Summary)
	if summary == "" {
		if len(blocking) > 0 {
			summary = fmt.Sprintf("review failed with %d blocking finding(s)", len(blocking))
		} else {
			summary = "review passed with no blocking findings"
		}
	}

	return pluginhost.AgentRunResult{
		Status:           status,
		Summary:          summary,
		RiskFlag:         parsed.RiskFlag,
		RiskReason:       strings.TrimSpace(parsed.RiskReason),
		BlockingFindings: blocking,
		Warnings:         warnings,
		Findings:         findings,
		Usage:            usage,
	}
}

func isBlockingSeverity(sev string) bool {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "blocking", "blocker", "error", "critical", "high":
		return true
	default:
		return false
	}
}

func formatFinding(f pluginhost.ReviewFinding) string {
	switch {
	case f.File != "" && f.Line > 0:
		return fmt.Sprintf("%s:%d: %s", f.File, f.Line, f.Message)
	case f.File != "":
		return fmt.Sprintf("%s: %s", f.File, f.Message)
	default:
		return f.Message
	}
}
