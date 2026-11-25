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

var chatManifest = pluginhost.Manifest{
	Name:    "chat",
	Version: "0.1.0",
	API:     "^1",
	Provides: []pluginhost.Capability{
		{Kind: "agent", Role: "chat"},
	},
	Permissions: pluginhost.Permissions{
		Filesystem: "none",
	},
}

type chatPayload struct {
	Status    string                    `json:"status"`
	Summary   string                    `json:"summary,omitempty"`
	Answer    string                    `json:"answer"`
	Citations []pluginhost.ChatCitation `json:"citations,omitempty"`
	Usage     *pluginhost.Usage         `json:"usage,omitempty"`
}

var validCitationKinds = map[string]bool{
	"run":      true,
	"step":     true,
	"event":    true,
	"artifact": true,
	"knob":     true,
	"issue":    true,
	"pr":       true,
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	handlers := map[string]pluginhost.RPCHandler{
		pluginhost.MethodAgentRun: handleAgentRun,
	}
	if err := pluginhost.ServeStdio(context.Background(), os.Stdin, os.Stdout, chatManifest, handlers); err != nil {
		logger.Error("chat plugin stdio server failed", "error", err)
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
		return prepareChatPrompt(params), nil
	case "parse":
		return parseChatOutput(params), nil
	case "":
		if strings.TrimSpace(params.RawAgentOutput) != "" {
			return parseChatOutput(params), nil
		}
		return prepareChatPrompt(params), nil
	default:
		return nil, &pluginhost.RPCError{
			Code:    pluginhost.ErrCodeInvalidParams,
			Message: fmt.Sprintf("unsupported chat agent.run mode %q", params.Mode),
		}
	}
}

func prepareChatPrompt(params pluginhost.AgentRunParams) pluginhost.AgentRunResult {
	var b strings.Builder

	b.WriteString("You are the Factory Operator Assistant (read-only). Answer the operator's question about this Software Factory instance using ONLY the provided Factory Snapshot and Conversation History.\n\n")

	b.WriteString("## Grounding & Safety Rules\n")
	b.WriteString("1. **Be strictly factual:** Do not invent run IDs, step IDs, artifact IDs, issue/PR numbers, token counts, costs, or statuses that are not present in the snapshot.\n")
	b.WriteString("2. **Acknowledge missing data:** If the snapshot does not contain enough information to answer, state clearly what is missing or unavailable.\n")
	b.WriteString("3. **Read-only scope:** You cannot mutate state, edit files, or execute commands; explain what the operator can inspect or do if action is needed.\n")
	b.WriteString("4. **Cite evidence:** Populate `citations` with every factory entity you reference (`kind` must be one of `run`, `step`, `event`, `artifact`, `knob`, `issue`, `pr`).\n\n")

	if snap := strings.TrimSpace(params.ChatSnapshot); snap != "" {
		b.WriteString("## Factory Snapshot\n")
		b.WriteString(snap)
		b.WriteString("\n\n")
	}

	if len(params.ChatHistory) > 0 {
		b.WriteString("## Conversation History\n")
		for _, turn := range params.ChatHistory {
			role := strings.TrimSpace(turn.Role)
			if role == "" {
				role = "user"
			}
			content := strings.TrimSpace(turn.Content)
			if content == "" {
				continue
			}
			fmt.Fprintf(&b, "- **%s**: %s\n", role, content)
		}
		b.WriteString("\n")
	}

	question := strings.TrimSpace(params.ChatMessage)
	if question == "" {
		question = strings.TrimSpace(params.IssueBody)
	}
	b.WriteString("## Operator Question\n")
	if question != "" {
		b.WriteString(question)
		b.WriteString("\n\n")
	} else {
		b.WriteString("(No question provided.)\n\n")
	}

	b.WriteString("## Required Output Format\n")
	b.WriteString("End your response with a single JSON object wrapped strictly between ")
	b.WriteString(pluginhost.FactoryJSONStartMarker)
	b.WriteString(" and ")
	b.WriteString(pluginhost.FactoryJSONEndMarker)
	b.WriteString(":\n")
	b.WriteString(pluginhost.FactoryJSONStartMarker + "\n")
	b.WriteString(`{
  "status": "done | failed",
  "answer": "clear markdown answer grounded in the factory snapshot",
  "citations": [
    {"kind": "run | step | event | artifact | knob | issue | pr", "id": "entity id or number", "run_id": "optional run id", "label": "optional short label"}
  ]
}` + "\n")
	b.WriteString(pluginhost.FactoryJSONEndMarker + "\n")

	res := pluginhost.AgentRunResult{
		Status:  "done",
		Summary: "prepared chat prompt",
		Prompt:  b.String(),
	}
	if params.Usage != nil {
		res.Usage = *params.Usage
	}
	return res
}

func parseChatOutput(params pluginhost.AgentRunParams) pluginhost.AgentRunResult {
	var usage pluginhost.Usage
	if params.Usage != nil {
		usage = *params.Usage
	}

	var parsed chatPayload
	if err := pluginhost.ExtractFactoryJSON(params.RawAgentOutput, &parsed); err != nil {
		clean := stripFactoryJSONMarkers(params.RawAgentOutput)
		if clean == "" {
			return pluginhost.AgentRunResult{
				Status:  "failed",
				Summary: fmt.Sprintf("failed to parse chat output: %v", err),
				Usage:   usage,
			}
		}
		return pluginhost.AgentRunResult{
			Status:     "done",
			Summary:    "parsed chat reply (raw text fallback)",
			ChatAnswer: clean,
			Usage:      usage,
		}
	}

	if params.Usage == nil && parsed.Usage != nil {
		usage = *parsed.Usage
	}

	rawStatus := strings.ToLower(strings.TrimSpace(parsed.Status))
	if rawStatus == "failed" {
		summary := strings.TrimSpace(parsed.Summary)
		if summary == "" {
			summary = strings.TrimSpace(parsed.Answer)
		}
		if summary == "" {
			summary = "chat agent reported failure"
		}
		return pluginhost.AgentRunResult{
			Status:  "failed",
			Summary: summary,
			Usage:   usage,
		}
	}

	answer := strings.TrimSpace(parsed.Answer)
	if answer == "" {
		answer = strings.TrimSpace(parsed.Summary)
	}
	if answer == "" {
		return pluginhost.AgentRunResult{
			Status:  "failed",
			Summary: "chat output missing non-empty answer",
			Usage:   usage,
		}
	}

	citations := normalizeCitations(parsed.Citations)
	summary := strings.TrimSpace(parsed.Summary)
	if summary == "" {
		summary = fmt.Sprintf("parsed chat reply (%d citation(s))", len(citations))
	}

	return pluginhost.AgentRunResult{
		Status:        "done",
		Summary:       summary,
		ChatAnswer:    answer,
		ChatCitations: citations,
		Usage:         usage,
	}
}

func stripFactoryJSONMarkers(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if idx := strings.Index(s, pluginhost.FactoryJSONStartMarker); idx >= 0 {
		before := strings.TrimSpace(s[:idx])
		if before != "" {
			return before
		}
	}
	s = strings.ReplaceAll(s, pluginhost.FactoryJSONStartMarker, "")
	s = strings.ReplaceAll(s, pluginhost.FactoryJSONEndMarker, "")
	return strings.TrimSpace(s)
}

func normalizeCitations(raw []pluginhost.ChatCitation) []pluginhost.ChatCitation {
	if len(raw) == 0 {
		return nil
	}
	out := make([]pluginhost.ChatCitation, 0, len(raw))
	for _, c := range raw {
		kind := strings.ToLower(strings.TrimSpace(c.Kind))
		id := strings.TrimSpace(c.ID)
		if !validCitationKinds[kind] || id == "" {
			continue
		}
		out = append(out, pluginhost.ChatCitation{
			Kind:  kind,
			ID:    id,
			RunID: strings.TrimSpace(c.RunID),
			Label: strings.TrimSpace(c.Label),
		})
	}
	return out
}
