package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

const codexHarnessName = "codex"

// Compile-time interface checks.
var (
	_ Adapter            = (*CodexAdapter)(nil)
	_ CommandSpecAdapter = (*CodexAdapter)(nil)
	_ QuotaClassifier    = (*CodexAdapter)(nil)
)

// CodexAdapter implements Adapter and CommandSpecAdapter for the OpenAI Codex CLI (`codex exec`).
type CodexAdapter struct{}

// NewCodexAdapter returns a new Codex CLI harness adapter.
func NewCodexAdapter() *CodexAdapter {
	return &CodexAdapter{}
}

// Name returns the canonical harness identifier ("codex").
func (a *CodexAdapter) Name() string {
	return codexHarnessName
}

// BuildCommand builds the headless `codex exec --model <model> --json` command slice.
func (a *CodexAdapter) BuildCommand(inv Invocation) ([]string, error) {
	spec, err := a.BuildCommandSpec(inv)
	if err != nil {
		return nil, err
	}
	return spec.Command, nil
}

// BuildCommandSpec builds the headless Codex CLI command and proxy/MCP environment.
func (a *CodexAdapter) BuildCommandSpec(inv Invocation) (CommandSpec, error) {
	effort, err := validateReasoningEffort(inv.ReasoningEffort)
	if err != nil {
		return CommandSpec{}, fmt.Errorf("codex adapter: %w", err)
	}
	env, err := buildProxyEnvMap(inv, "")
	if err != nil {
		return CommandSpec{}, fmt.Errorf("codex adapter: %w", err)
	}
	env = withMCPConfigEnv(env, inv)

	sessionID := strings.TrimSpace(inv.SessionID)
	var args []string
	if sessionID != "" {
		args = []string{
			"codex", "exec", "resume",
			"--dangerously-bypass-approvals-and-sandbox",
			"--ignore-user-config",
			"--skip-git-repo-check",
		}
		if !inv.PersistSession {
			args = append(args, "--ephemeral")
		}
		if model := strings.TrimSpace(inv.Model); model != "" {
			args = append(args, "--model", model)
		}
		if effort != "" {
			args = append(args, "-c", "model_reasoning_effort="+effort)
		}
		args = append(args, "--json")
		if extra := CompactArgs(inv.HarnessArgs); len(extra) > 0 {
			args = append(args, extra...)
		}
		args = append(args, sessionID)
	} else {
		args = []string{
			"codex", "exec",
			"--dangerously-bypass-approvals-and-sandbox",
		}
		if !inv.PersistSession {
			args = append(args, "--ephemeral")
		}
		args = append(args,
			"--ignore-user-config",
			"--skip-git-repo-check",
		)
		if model := strings.TrimSpace(inv.Model); model != "" {
			args = append(args, "--model", model)
		}
		if effort != "" {
			args = append(args, "-c", "model_reasoning_effort="+effort)
		}
		args = append(args, "--json")
		if workDir := strings.TrimSpace(inv.WorkDir); workDir != "" {
			args = append(args, "--cd", workDir)
		}
		if extra := CompactArgs(inv.HarnessArgs); len(extra) > 0 {
			args = append(args, extra...)
		}
	}

	cmd := args
	if promptFile := strings.TrimSpace(inv.PromptFile); promptFile != "" {
		args = append(args, "-")
		cmd = wrapCommandWithPromptStdin(promptFile, args)
	} else if prompt := strings.TrimSpace(inv.Prompt); prompt != "" {
		args = append(args, prompt)
		cmd = args
	}
	return CommandSpec{
		Command: cmd,
		Env:     env,
	}, nil
}

type codexTokenDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

type codexUsage struct {
	InputTokens         int                `json:"input_tokens"`
	OutputTokens        int                `json:"output_tokens"`
	CachedTokens        int                `json:"cached_tokens"`
	InputTokensDetails  *codexTokenDetails `json:"input_tokens_details"`
	PromptTokensDetails *codexTokenDetails `json:"prompt_tokens_details"`
}

func (u *codexUsage) cachedTokens() int {
	if u == nil {
		return 0
	}
	if u.CachedTokens > 0 {
		return u.CachedTokens
	}
	if u.InputTokensDetails != nil && u.InputTokensDetails.CachedTokens > 0 {
		return u.InputTokensDetails.CachedTokens
	}
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
		return u.PromptTokensDetails.CachedTokens
	}
	return 0
}

type codexContentPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type codexItem struct {
	Type    string             `json:"type"`
	Role    string             `json:"role"`
	Text    string             `json:"text"`
	Message string             `json:"message"`
	Content []codexContentPart `json:"content"`
}

type codexResponse struct {
	Output []codexItem `json:"output"`
	Usage  *codexUsage `json:"usage"`
}

type codexEvent struct {
	Type         string          `json:"type"`
	ThreadID     string          `json:"thread_id"`
	Role         string          `json:"role"`
	Output       string          `json:"output"`
	Result       string          `json:"result"`
	Text         string          `json:"text"`
	Message      string          `json:"message"`
	Content      json.RawMessage `json:"content"`
	Item         *codexItem      `json:"item"`
	Response     *codexResponse  `json:"response"`
	Usage        *codexUsage     `json:"usage"`
	Error        json.RawMessage `json:"error"`
	TotalCostUSD *float64        `json:"total_cost_usd"`
	CostUSD      *float64        `json:"cost_usd"`
}

// ParseOutput parses Codex CLI JSONL or JSON stdout into Result, extracting token usage
// and the final assistant message, falling back cleanly to raw stdout text if non-JSON.
func (a *CodexAdapter) ParseOutput(stdout, stderr []byte) (Result, error) {
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 {
		return fallbackRawOutput(stdout, stderr), nil
	}

	// Handle single (potentially multi-line) JSON object first.
	if trimmed[0] == '{' {
		var single codexEvent
		if err := json.Unmarshal(trimmed, &single); err == nil {
			res, ok := reduceCodexEvents([]codexEvent{single})
			if ok {
				return res, nil
			}
			return Result{}, nil
		}
	}

	// Parse JSONL events line by line without line-length limits.
	var events []codexEvent
	for _, line := range bytes.Split(trimmed, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev codexEvent
		if err := json.Unmarshal(line, &ev); err == nil {
			events = append(events, ev)
		}
	}

	if len(events) > 0 {
		res, _ := reduceCodexEvents(events)
		return res, nil
	}

	return fallbackRawOutput(stdout, stderr), nil
}

func reduceCodexEvents(events []codexEvent) (Result, bool) {
	var res Result
	hasData := false

	for _, ev := range events {
		if tid := strings.TrimSpace(ev.ThreadID); tid != "" {
			res.SessionID = tid
			hasData = true
		}
		if msg := extractCodexEventMessage(ev); msg != "" {
			res.Output = msg
			hasData = true
		}

		if ev.Usage != nil {
			res.TokensIn += ev.Usage.InputTokens
			res.TokensOut += ev.Usage.OutputTokens
			if cached := ev.Usage.cachedTokens(); cached > 0 {
				res.CacheReadTokens += cached
				res.CacheHits++
			}
			hasData = true
		} else if ev.Response != nil && ev.Response.Usage != nil {
			res.TokensIn += ev.Response.Usage.InputTokens
			res.TokensOut += ev.Response.Usage.OutputTokens
			if cached := ev.Response.Usage.cachedTokens(); cached > 0 {
				res.CacheReadTokens += cached
				res.CacheHits++
			}
			hasData = true
		}

		if ev.TotalCostUSD != nil {
			res.CostUSD = *ev.TotalCostUSD
			hasData = true
		} else if ev.CostUSD != nil {
			res.CostUSD = *ev.CostUSD
			hasData = true
		}
	}

	return res, hasData
}

func extractCodexEventMessage(ev codexEvent) string {
	if ev.Item != nil {
		if isAssistantItem(*ev.Item) {
			if txt := extractCodexItemText(*ev.Item); txt != "" {
				return txt
			}
		}
	}

	if ev.Response != nil {
		var last string
		for _, item := range ev.Response.Output {
			if isAssistantItem(item) {
				if txt := extractCodexItemText(item); txt != "" {
					last = txt
				}
			}
		}
		if last != "" {
			return last
		}
	}

	if ev.Output != "" {
		return ev.Output
	}
	if ev.Result != "" {
		return ev.Result
	}
	if ev.Type == "message" || ev.Role == "assistant" {
		if ev.Text != "" {
			return ev.Text
		}
		if ev.Message != "" {
			return ev.Message
		}
		if len(ev.Content) > 0 {
			var contentStr string
			if err := json.Unmarshal(ev.Content, &contentStr); err == nil && contentStr != "" {
				return contentStr
			}
			var parts []codexContentPart
			if err := json.Unmarshal(ev.Content, &parts); err == nil {
				if txt := joinCodexParts(parts); txt != "" {
					return txt
				}
			}
		}
	}
	return ""
}

func isAssistantItem(item codexItem) bool {
	switch item.Type {
	case "agent_message", "assistant_message", "message":
		if item.Role != "" && item.Role != "assistant" {
			return false
		}
		return true
	default:
		return item.Role == "assistant"
	}
}

func extractCodexItemText(item codexItem) string {
	if item.Text != "" {
		return item.Text
	}
	if item.Message != "" {
		return item.Message
	}
	return joinCodexParts(item.Content)
}

func joinCodexParts(parts []codexContentPart) string {
	if len(parts) == 0 {
		return ""
	}
	var texts []string
	for _, part := range parts {
		if part.Text != "" {
			texts = append(texts, part.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// ClassifyQuotaError inspects a `codex exec` exit code and JSONL error events
// to distinguish ChatGPT/OpenAI usage-limit or rate-limit stops from ordinary task failures.
func (a *CodexAdapter) ClassifyQuotaError(exitCode int, stdout, stderr []byte) *QuotaError {
	var errParts []string
	hasErrorSignal := exitCode != 0

	for _, line := range bytes.Split(bytes.TrimSpace(stdout), []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev codexEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		if ev.Type == "error" || ev.Type == "turn.failed" {
			hasErrorSignal = true
			if msg := strings.TrimSpace(ev.Message); msg != "" {
				errParts = append(errParts, msg)
			}
		}
		if msg := extractErrorMessage(ev.Error); msg != "" {
			hasErrorSignal = true
			errParts = append(errParts, msg)
		}
	}

	if !hasErrorSignal {
		return nil
	}
	if stderrText := strings.TrimSpace(string(stderr)); stderrText != "" {
		errParts = append(errParts, stderrText)
	}

	combined := strings.Join(errParts, "\n")
	if !isCodexQuotaText(combined) {
		return nil
	}

	reason := strings.TrimSpace(combined)
	if len(reason) > 300 {
		reason = reason[:300] + "..."
	}
	return &QuotaError{
		Harness: codexHarnessName,
		Reason:  reason,
	}
}

func isCodexQuotaText(text string) bool {
	if isQuotaErrorText(text) {
		return true
	}
	lower := strings.ToLower(text)
	for _, p := range []string{"usage limit", "hit your usage"} {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}
