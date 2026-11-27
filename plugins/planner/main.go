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

var plannerManifest = pluginhost.Manifest{
	Name:    "planner",
	Version: "0.1.0",
	API:     "^1",
	Provides: []pluginhost.Capability{
		{Kind: "agent", Role: "planner"},
	},
	Permissions: pluginhost.Permissions{
		Filesystem: "none",
	},
}

type plannerPayload struct {
	Status          string                      `json:"status"`
	Summary         string                      `json:"summary"`
	SpecMarkdown    string                      `json:"spec_markdown"`
	Questions       []string                    `json:"questions"`
	QuestionOptions []pluginhost.QuestionOption `json:"question_options,omitempty"`
	ChildIssues     []pluginhost.ChildIssue     `json:"child_issues"`
	RiskFlag        bool                        `json:"risk_flag"`
	RiskReason      string                      `json:"risk_reason"`
	Usage           *pluginhost.Usage           `json:"usage,omitempty"`
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	handlers := map[string]pluginhost.RPCHandler{
		pluginhost.MethodAgentRun: handleAgentRun,
	}
	if err := pluginhost.ServeStdio(context.Background(), os.Stdin, os.Stdout, plannerManifest, handlers); err != nil {
		logger.Error("planner plugin stdio server failed", "error", err)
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
		return preparePlannerPrompt(params), nil
	case "parse":
		return parsePlannerOutput(params), nil
	case "":
		if strings.TrimSpace(params.RawAgentOutput) != "" {
			return parsePlannerOutput(params), nil
		}
		return preparePlannerPrompt(params), nil
	default:
		return nil, &pluginhost.RPCError{
			Code:    pluginhost.ErrCodeInvalidParams,
			Message: fmt.Sprintf("unsupported planner agent.run mode %q", params.Mode),
		}
	}
}

func preparePlannerPrompt(params pluginhost.AgentRunParams) pluginhost.AgentRunResult {
	if params.ResumeSession && len(params.HumanAnswers) > 0 {
		var b strings.Builder
		b.WriteString("The human provided the following clarification(s) to your previous question(s):\n\n")
		for i, ans := range params.HumanAnswers {
			trimmed := strings.TrimSpace(ans)
			if trimmed == "" {
				continue
			}
			fmt.Fprintf(&b, "%d. %s\n", i+1, trimmed)
		}
		b.WriteString("\nIncorporate these clarifications and finish triaging the issue. Do not re-ask already answered questions.\n")
		b.WriteString("End your response with the single JSON object wrapped strictly between ")
		b.WriteString(pluginhost.FactoryJSONStartMarker)
		b.WriteString(" and ")
		b.WriteString(pluginhost.FactoryJSONEndMarker)
		b.WriteString(" (`status`: `\"done\"` with `spec_markdown` or `child_issues`, or `\"waiting_human\"` with `questions` and `question_options` if still blocked).\n")
		return pluginhost.AgentRunResult{
			Status: "done",
			Prompt: b.String(),
		}
	}

	var b strings.Builder

	b.WriteString("You are the Factory Planner agent. Triage the issue and choose exactly one outcome:\n")
	b.WriteString("1. If requirements are clear and scoped for a single atomic PR, produce a concrete implementation specification in `spec_markdown` with `status: \"done\"`.\n")
	b.WriteString("2. If critical requirements are ambiguous or missing, ask concise blocking questions in `questions` with `status: \"waiting_human\"`, and provide 2-4 concrete pre-defined answer choices per question in `question_options` so the human can pick an option or type a custom reply.\n")
	b.WriteString("3. If the issue is oversized and spans multiple independent deliverables, decompose it into atomic `child_issues` with `status: \"done\"`. Before creating any child issue, check both the issue description and `Other Open Issues in Repository`: NEVER create a child issue that duplicates an already-open issue. If this is a tracking/umbrella issue whose deliverables are already covered by existing open issues, do NOT return `child_issues`; instead return `status: \"waiting_human\"` noting which existing open issues already cover the work and asking the human how to proceed (e.g., close/unlabel this tracking issue or specify any remaining untracked work).\n")
	b.WriteString("Set `risk_flag: true` with a concise `risk_reason` if the work touches security, authentication, migrations, destructive data changes, or factory/CI configuration.\n\n")

	b.WriteString("## Issue\n")
	if params.IssueNumber > 0 {
		fmt.Fprintf(&b, "- Number: #%d\n", params.IssueNumber)
	}
	if title := strings.TrimSpace(params.IssueTitle); title != "" {
		fmt.Fprintf(&b, "- Title: %s\n", title)
	}
	if body := strings.TrimSpace(params.IssueBody); body != "" {
		b.WriteString("\n### Issue Description\n")
		b.WriteString(body)
		b.WriteString("\n")
	}

	if len(params.ExistingOpenIssues) > 0 {
		b.WriteString("\n## Other Open Issues in Repository\n")
		b.WriteString("Do not create duplicate child issues for work already tracked below:\n")
		for _, oi := range params.ExistingOpenIssues {
			if oi.Number <= 0 {
				continue
			}
			if len(oi.Labels) > 0 {
				fmt.Fprintf(&b, "- #%d: %s [%s]\n", oi.Number, strings.TrimSpace(oi.Title), strings.Join(oi.Labels, ", "))
			} else {
				fmt.Fprintf(&b, "- #%d: %s\n", oi.Number, strings.TrimSpace(oi.Title))
			}
		}
	}

	if rules := strings.TrimSpace(params.ProjectRules); rules != "" {
		b.WriteString("\n## Project Rules\n")
		b.WriteString(rules)
		b.WriteString("\n")
	}

	if len(params.HumanAnswers) > 0 {
		b.WriteString("\n## Human Answers to Previous Questions\n")
		b.WriteString("Incorporate these clarifications and do not re-ask already answered questions:\n")
		for i, ans := range params.HumanAnswers {
			trimmed := strings.TrimSpace(ans)
			if trimmed == "" {
				continue
			}
			fmt.Fprintf(&b, "%d. %s\n", i+1, trimmed)
		}
	}

	if prior := strings.TrimSpace(params.PriorFailure); prior != "" {
		b.WriteString("\n## Prior Attempt Feedback\n")
		b.WriteString(prior)
		b.WriteString("\n")
	}

	b.WriteString("\n## Required Output Format\n")
	b.WriteString("End your response with a single JSON object wrapped strictly between ")
	b.WriteString(pluginhost.FactoryJSONStartMarker)
	b.WriteString(" and ")
	b.WriteString(pluginhost.FactoryJSONEndMarker)
	b.WriteString(":\n")
	b.WriteString(pluginhost.FactoryJSONStartMarker + "\n")
	b.WriteString(`{
  "status": "done | waiting_human | failed",
  "summary": "concise one-line summary",
  "spec_markdown": "full markdown specification when ready to build",
  "questions": ["clarifying question if waiting_human"],
  "question_options": [
    {"question": "clarifying question if waiting_human", "options": ["Option A (recommended)", "Option B"]}
  ],
  "child_issues": [
    {"title": "atomic sub-issue title", "body": "scope and acceptance criteria", "labels": []}
  ],
  "risk_flag": false,
  "risk_reason": ""
}` + "\n")
	b.WriteString(pluginhost.FactoryJSONEndMarker + "\n")

	res := pluginhost.AgentRunResult{
		Status:  "done",
		Summary: "prepared planner prompt",
		Prompt:  b.String(),
	}
	if params.Usage != nil {
		res.Usage = *params.Usage
	}
	return res
}

func parsePlannerOutput(params pluginhost.AgentRunParams) pluginhost.AgentRunResult {
	var usage pluginhost.Usage
	if params.Usage != nil {
		usage = *params.Usage
	}

	var parsed plannerPayload
	if err := pluginhost.ExtractFactoryJSON(params.RawAgentOutput, &parsed); err != nil {
		return pluginhost.AgentRunResult{
			Status:  "failed",
			Summary: fmt.Sprintf("failed to parse planner output: %v", err),
			Usage:   usage,
		}
	}

	if params.Usage == nil && parsed.Usage != nil {
		usage = *parsed.Usage
	}

	questions := cleanStrings(parsed.Questions)
	questionOptions := cleanQuestionOptions(parsed.QuestionOptions)
	if len(questions) == 0 && len(questionOptions) > 0 {
		for _, qo := range questionOptions {
			questions = append(questions, qo.Question)
		}
	}
	childIssues := cleanChildIssues(parsed.ChildIssues)
	specMarkdown := strings.TrimSpace(parsed.SpecMarkdown)
	summary := strings.TrimSpace(parsed.Summary)
	rawStatus := strings.ToLower(strings.TrimSpace(parsed.Status))

	status := rawStatus
	switch {
	case len(questions) > 0 || rawStatus == "waiting_human":
		status = "waiting_human"
		if summary == "" {
			summary = fmt.Sprintf("planner requested clarification (%d question(s))", len(questions))
		}
	case len(childIssues) > 0:
		if status == "" || status == "done" {
			status = "done"
		}
		if summary == "" {
			summary = fmt.Sprintf("planner split issue into %d child issue(s)", len(childIssues))
		}
	case specMarkdown != "":
		if status == "" {
			status = "done"
		}
		if summary == "" {
			summary = "planner produced implementation specification"
		}
	case rawStatus == "failed" || rawStatus == "needs_human":
		status = rawStatus
		if summary == "" {
			summary = "planner reported " + rawStatus
		}
	default:
		status = "failed"
		if summary == "" {
			summary = "planner output missing spec_markdown, questions, or child_issues"
		}
	}

	return pluginhost.AgentRunResult{
		Status:          status,
		Summary:         summary,
		SpecMarkdown:    specMarkdown,
		RiskFlag:        parsed.RiskFlag,
		RiskReason:      strings.TrimSpace(parsed.RiskReason),
		Questions:       questions,
		QuestionOptions: questionOptions,
		ChildIssues:     childIssues,
		Usage:           usage,
	}
}

func cleanQuestionOptions(in []pluginhost.QuestionOption) []pluginhost.QuestionOption {
	var out []pluginhost.QuestionOption
	for _, item := range in {
		q := strings.TrimSpace(item.Question)
		if q == "" {
			continue
		}
		opts := cleanStrings(item.Options)
		out = append(out, pluginhost.QuestionOption{
			Question: q,
			Options:  opts,
		})
	}
	return out
}

func cleanStrings(in []string) []string {
	var out []string
	for _, s := range in {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func cleanChildIssues(in []pluginhost.ChildIssue) []pluginhost.ChildIssue {
	var out []pluginhost.ChildIssue
	for _, ci := range in {
		title := strings.TrimSpace(ci.Title)
		if title == "" {
			continue
		}
		out = append(out, pluginhost.ChildIssue{
			Title:  title,
			Body:   strings.TrimSpace(ci.Body),
			Labels: cleanStrings(ci.Labels),
		})
	}
	return out
}
