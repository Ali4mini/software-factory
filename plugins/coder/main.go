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

var coderManifest = pluginhost.Manifest{
	Name:    "coder",
	Version: "0.1.0",
	API:     "^1",
	Provides: []pluginhost.Capability{
		{Kind: "agent", Role: "coder"},
	},
	Permissions: pluginhost.Permissions{
		Filesystem: "none",
	},
}

type coderPayload struct {
	Status     string            `json:"status"`
	Summary    string            `json:"summary"`
	RiskFlag   bool              `json:"risk_flag"`
	RiskReason string            `json:"risk_reason"`
	Usage      *pluginhost.Usage `json:"usage,omitempty"`
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	handlers := map[string]pluginhost.RPCHandler{
		pluginhost.MethodAgentRun: handleAgentRun,
	}
	if err := pluginhost.ServeStdio(context.Background(), os.Stdin, os.Stdout, coderManifest, handlers); err != nil {
		logger.Error("coder plugin stdio server failed", "error", err)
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
		return prepareCoderPrompt(params), nil
	case "parse":
		return parseCoderOutput(params), nil
	case "":
		if strings.TrimSpace(params.RawAgentOutput) != "" {
			return parseCoderOutput(params), nil
		}
		return prepareCoderPrompt(params), nil
	default:
		return nil, &pluginhost.RPCError{
			Code:    pluginhost.ErrCodeInvalidParams,
			Message: fmt.Sprintf("unsupported coder agent.run mode %q", params.Mode),
		}
	}
}

func prepareCoderPrompt(params pluginhost.AgentRunParams) pluginhost.AgentRunResult {
	var b strings.Builder

	b.WriteString("You are the Factory Coder agent operating inside an isolated project devcontainer.\n")
	b.WriteString("Implement the specification below cleanly, follow all project rules, add or update tests covering your changes, and keep the diff focused.\n")
	b.WriteString("Do not modify factory configuration or protected paths unless explicitly required by the specification.\n\n")

	if params.IssueNumber > 0 || strings.TrimSpace(params.IssueTitle) != "" {
		b.WriteString("## Issue Context\n")
		if params.IssueNumber > 0 {
			fmt.Fprintf(&b, "- Issue: #%d\n", params.IssueNumber)
		}
		if title := strings.TrimSpace(params.IssueTitle); title != "" {
			fmt.Fprintf(&b, "- Title: %s\n", title)
		}
		if body := strings.TrimSpace(params.IssueBody); body != "" {
			b.WriteString("\n")
			b.WriteString(body)
			b.WriteString("\n")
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

	if len(params.HumanAnswers) > 0 {
		b.WriteString("## Clarifications\n")
		for i, ans := range params.HumanAnswers {
			if trimmed := strings.TrimSpace(ans); trimmed != "" {
				fmt.Fprintf(&b, "%d. %s\n", i+1, trimmed)
			}
		}
		b.WriteString("\n")
	}

	priorFailure := strings.TrimSpace(params.PriorFailure)
	if priorFailure != "" {
		if params.Round > 0 {
			fmt.Fprintf(&b, "## Prior Round Failure Feedback (Round %d)\n", params.Round)
		} else {
			b.WriteString("## Prior Round Failure Feedback\n")
		}
		b.WriteString("The previous attempt failed verification or independent review. Diagnose and fix every issue below before finishing:\n\n")
		b.WriteString(priorFailure)
		b.WriteString("\n\n")
	}

	b.WriteString("## Required Output Format\n")
	b.WriteString("After completing your workspace edits and local checks, end your response with a single JSON object wrapped strictly between ")
	b.WriteString(pluginhost.FactoryJSONStartMarker)
	b.WriteString(" and ")
	b.WriteString(pluginhost.FactoryJSONEndMarker)
	b.WriteString(":\n")
	b.WriteString(pluginhost.FactoryJSONStartMarker + "\n")
	b.WriteString(`{
  "status": "done | needs_human | failed",
  "summary": "concise summary of code and test changes",
  "risk_flag": false,
  "risk_reason": ""
}` + "\n")
	b.WriteString(pluginhost.FactoryJSONEndMarker + "\n")

	res := pluginhost.AgentRunResult{
		Status:  "done",
		Summary: "prepared coder prompt",
		Prompt:  b.String(),
	}
	if params.Usage != nil {
		res.Usage = *params.Usage
	}
	return res
}

func parseCoderOutput(params pluginhost.AgentRunParams) pluginhost.AgentRunResult {
	var usage pluginhost.Usage
	if params.Usage != nil {
		usage = *params.Usage
	}

	var parsed coderPayload
	if err := pluginhost.ExtractFactoryJSON(params.RawAgentOutput, &parsed); err != nil {
		return pluginhost.AgentRunResult{
			Status:  "failed",
			Summary: fmt.Sprintf("failed to parse coder output: %v", err),
			Usage:   usage,
		}
	}

	if params.Usage == nil && parsed.Usage != nil {
		usage = *parsed.Usage
	}

	status := strings.ToLower(strings.TrimSpace(parsed.Status))
	summary := strings.TrimSpace(parsed.Summary)
	switch status {
	case "done", "needs_human", "waiting_human", "failed":
	case "":
		if summary != "" {
			status = "done"
		} else {
			status = "failed"
		}
	default:
		status = "failed"
	}

	if summary == "" {
		summary = "coder finished with status " + status
	}

	return pluginhost.AgentRunResult{
		Status:     status,
		Summary:    summary,
		RiskFlag:   parsed.RiskFlag,
		RiskReason: strings.TrimSpace(parsed.RiskReason),
		Usage:      usage,
	}
}
