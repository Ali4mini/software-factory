package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"

	"github.com/Ali4mini/software-factory/internal/pluginhost"
)

var retroManifest = pluginhost.Manifest{
	Name:    "retro",
	Version: "0.1.0",
	API:     "^1",
	Provides: []pluginhost.Capability{
		{Kind: "agent", Role: "retro"},
	},
	Permissions: pluginhost.Permissions{
		Filesystem: "none",
	},
}

type flexFileChanges []pluginhost.RetroFileChange

func (f *flexFileChanges) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = nil
		return nil
	}

	if trimmed[0] == '[' {
		var list []pluginhost.RetroFileChange
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return err
		}
		*f = list
		return nil
	}

	if trimmed[0] == '{' {
		var byPath map[string]string
		if err := json.Unmarshal(trimmed, &byPath); err != nil {
			return err
		}
		paths := make([]string, 0, len(byPath))
		for p := range byPath {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		list := make([]pluginhost.RetroFileChange, 0, len(paths))
		for _, p := range paths {
			list = append(list, pluginhost.RetroFileChange{
				Path:    p,
				Content: byPath[p],
			})
		}
		*f = list
		return nil
	}

	return fmt.Errorf("retro files must be a JSON array or object map")
}

type rawRetroProposal struct {
	PatternHash string          `json:"pattern_hash"`
	ActionType  string          `json:"action_type"`
	Title       string          `json:"title"`
	Body        string          `json:"body"`
	TargetRepo  string          `json:"target_repo"`
	Files       flexFileChanges `json:"files,omitempty"`
	Patch       string          `json:"patch,omitempty"`
	Summary     string          `json:"summary,omitempty"`
}

type retroPayload struct {
	Status    string             `json:"status"`
	Summary   string             `json:"summary"`
	Proposals []rawRetroProposal `json:"proposals"`
	Usage     *pluginhost.Usage  `json:"usage,omitempty"`
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	handlers := map[string]pluginhost.RPCHandler{
		pluginhost.MethodAgentRun: handleAgentRun,
	}
	if err := pluginhost.ServeStdio(context.Background(), os.Stdin, os.Stdout, retroManifest, handlers); err != nil {
		logger.Error("retro plugin stdio server failed", "error", err)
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
		return prepareRetroPrompt(params), nil
	case "parse":
		return parseRetroOutput(params), nil
	case "":
		if strings.TrimSpace(params.RawAgentOutput) != "" {
			return parseRetroOutput(params), nil
		}
		return prepareRetroPrompt(params), nil
	default:
		return nil, &pluginhost.RPCError{
			Code:    pluginhost.ErrCodeInvalidParams,
			Message: fmt.Sprintf("unsupported retro agent.run mode %q", params.Mode),
		}
	}
}

func prepareRetroPrompt(params pluginhost.AgentRunParams) pluginhost.AgentRunResult {
	var b strings.Builder

	b.WriteString("You are the Factory Retro agent. Analyze recurring failure, retry, review-finding, and human-rejection clusters from past runs and propose targeted improvements.\n\n")

	b.WriteString("## Principle P2 — Solution Hierarchy (Strictly Enforce Order)\n")
	b.WriteString("1. **Deterministic verify/lint checks first:** Whenever a recurring bug or rule violation can be caught mechanically (especially when `prefer_deterministic_check: true`), propose adding or tightening a deterministic check in `verify.lint`, `verify.test`, `verify.custom` in `factory.yaml` or project verify/lint scripts.\n")
	b.WriteString("2. **Template and config fixes second:** If no deterministic check applies, fix the project template, `.devcontainer`, or `factory.yaml` configuration.\n")
	b.WriteString("3. **Prose rules last:** Only propose prose edits to `AGENTS.md` / `CLAUDE.md` as a last resort when neither a deterministic check nor a template/config fix can express the constraint.\n\n")

	b.WriteString("## Classification & Repository Scope Rules\n")
	b.WriteString("Classify each cluster into exactly one `action_type`:\n")
	b.WriteString("- `project_pr`: Fix belongs in this project's own repository (`factory.yaml`, verify scripts, templates, rules, or project code/tests). Provide concrete file edits in `files` or a unified diff in `patch`, and set `target_repo` to the project repo.\n")
	b.WriteString("- `project_issue`: Issue belongs in this project's own repository, but is ambiguous or requires human judgment rather than an automated patch. Set `target_repo` to the project repo.\n")
	b.WriteString("- `core_issue`: Failure indicates a bug or limitation in the shared Software Factory core. Set `target_repo` to `core_repo`. **NEVER propose a PR against the shared core repo** (`core_repo`) — only file `core_issue` without code patches.\n\n")

	b.WriteString("## Target Repositories\n")
	if proj := strings.TrimSpace(params.ProjectRepo); proj != "" {
		fmt.Fprintf(&b, "- Project repo (`project_repo`): %s\n", proj)
	}
	if core := strings.TrimSpace(params.CoreRepo); core != "" {
		fmt.Fprintf(&b, "- Shared core repo (`core_repo`): %s (ISSUES ONLY — NEVER propose a PR against this repo)\n", core)
	}
	if params.MaxPRsRemaining != nil {
		fmt.Fprintf(&b, "- Weekly retro PR budget remaining: %d\n", *params.MaxPRsRemaining)
	}
	b.WriteString("\n")

	if verify := strings.TrimSpace(params.VerifySummary); verify != "" {
		b.WriteString("## Current Project Verify Configuration\n")
		b.WriteString(verify)
		b.WriteString("\n\n")
	}

	if rules := strings.TrimSpace(params.ProjectRules); rules != "" {
		b.WriteString("## Current Project Rules\n")
		b.WriteString(rules)
		b.WriteString("\n\n")
	}

	b.WriteString("## Recurring Failure Clusters\n")
	if len(params.Clusters) == 0 {
		if body := strings.TrimSpace(params.IssueBody); body != "" {
			b.WriteString(body)
			b.WriteString("\n\n")
		} else {
			b.WriteString("No clusters supplied.\n\n")
		}
	} else {
		for i, c := range params.Clusters {
			fmt.Fprintf(&b, "### Cluster %d\n", i+1)
			fmt.Fprintf(&b, "- `pattern_hash`: `%s`\n", strings.TrimSpace(c.PatternHash))
			fmt.Fprintf(&b, "- `category`: `%s`\n", strings.TrimSpace(c.Category))
			fmt.Fprintf(&b, "- `occurrences`: %d\n", c.Occurrences)
			fmt.Fprintf(&b, "- `prefer_deterministic_check`: %v\n", c.PreferDeterministicCheck)
			fmt.Fprintf(&b, "- `signature`: %s\n", strings.TrimSpace(c.Signature))
			if len(c.RunIDs) > 0 {
				fmt.Fprintf(&b, "- `run_ids`: %s\n", strings.Join(c.RunIDs, ", "))
			}
			if len(c.SampleLogs) > 0 {
				b.WriteString("- `sample_logs`:\n")
				for _, sample := range c.SampleLogs {
					trimmed := strings.TrimSpace(sample)
					if trimmed != "" {
						fmt.Fprintf(&b, "  - %s\n", trimmed)
					}
				}
			}
			b.WriteString("\n")
		}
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
  "summary": "concise summary of retrospective findings and proposed actions",
  "proposals": [
    {
      "pattern_hash": "exact pattern_hash from input cluster",
      "action_type": "project_pr | project_issue | core_issue",
      "title": "concise PR or issue title",
      "body": "rationale, run evidence, and Principle P2 justification",
      "target_repo": "owner/repo",
      "files": [
        {"path": "relative/path/in/repo", "content": "full file content", "delete": false}
      ],
      "patch": "optional unified git diff when files is not provided",
      "summary": "one-line summary of this proposal"
    }
  ]
}` + "\n")
	b.WriteString(pluginhost.FactoryJSONEndMarker + "\n")

	res := pluginhost.AgentRunResult{
		Status:  "done",
		Summary: fmt.Sprintf("prepared retro prompt for %d cluster(s)", len(params.Clusters)),
		Prompt:  b.String(),
	}
	if params.Usage != nil {
		res.Usage = *params.Usage
	}
	return res
}

func parseRetroOutput(params pluginhost.AgentRunParams) pluginhost.AgentRunResult {
	var usage pluginhost.Usage
	if params.Usage != nil {
		usage = *params.Usage
	}

	var parsed retroPayload
	if err := pluginhost.ExtractFactoryJSON(params.RawAgentOutput, &parsed); err != nil {
		return pluginhost.AgentRunResult{
			Status:  "failed",
			Summary: fmt.Sprintf("failed to parse retro output: %v", err),
			Usage:   usage,
		}
	}

	if params.Usage == nil && parsed.Usage != nil {
		usage = *parsed.Usage
	}

	rawStatus := strings.ToLower(strings.TrimSpace(parsed.Status))
	if rawStatus == "failed" {
		summary := strings.TrimSpace(parsed.Summary)
		if summary == "" {
			summary = "retro agent reported failure"
		}
		return pluginhost.AgentRunResult{
			Status:  "failed",
			Summary: summary,
			Usage:   usage,
		}
	}

	proposals := make([]pluginhost.RetroProposal, 0, len(parsed.Proposals))
	for i, raw := range parsed.Proposals {
		prop, err := validateAndNormalizeProposal(raw)
		if err != nil {
			return pluginhost.AgentRunResult{
				Status:  "failed",
				Summary: fmt.Sprintf("invalid retro proposal[%d]: %v", i, err),
				Usage:   usage,
			}
		}
		proposals = append(proposals, prop)
	}

	summary := strings.TrimSpace(parsed.Summary)
	if summary == "" {
		summary = fmt.Sprintf("parsed %d retro proposal(s)", len(proposals))
	}

	return pluginhost.AgentRunResult{
		Status:    "done",
		Summary:   summary,
		Proposals: proposals,
		Usage:     usage,
	}
}

func validateAndNormalizeProposal(raw rawRetroProposal) (pluginhost.RetroProposal, error) {
	hash := strings.TrimSpace(raw.PatternHash)
	if hash == "" {
		return pluginhost.RetroProposal{}, fmt.Errorf("pattern_hash is required")
	}

	actionType := strings.ToLower(strings.TrimSpace(raw.ActionType))
	switch actionType {
	case "project_pr", "project_issue", "core_issue":
	default:
		return pluginhost.RetroProposal{}, fmt.Errorf("unsupported action_type %q (expected project_pr, project_issue, or core_issue)", raw.ActionType)
	}

	title := strings.TrimSpace(raw.Title)
	if title == "" {
		return pluginhost.RetroProposal{}, fmt.Errorf("title is required")
	}

	files := make([]pluginhost.RetroFileChange, 0, len(raw.Files))
	for _, fc := range raw.Files {
		p := strings.TrimSpace(fc.Path)
		if p == "" {
			continue
		}
		files = append(files, pluginhost.RetroFileChange{
			Path:    p,
			Content: fc.Content,
			Delete:  fc.Delete,
		})
	}
	patch := strings.TrimSpace(raw.Patch)

	if actionType == "project_pr" && len(files) == 0 && patch == "" {
		return pluginhost.RetroProposal{}, fmt.Errorf("project_pr proposal %q requires non-empty files or patch", title)
	}

	summary := strings.TrimSpace(raw.Summary)
	if summary == "" {
		summary = title
	}

	return pluginhost.RetroProposal{
		PatternHash: hash,
		ActionType:  actionType,
		Title:       title,
		Body:        strings.TrimSpace(raw.Body),
		TargetRepo:  strings.TrimSpace(raw.TargetRepo),
		Files:       files,
		Patch:       patch,
		Summary:     summary,
	}, nil
}
