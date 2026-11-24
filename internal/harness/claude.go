package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

const claudeHarnessName = "claude-code"

// ClaudeCodeAdapter implements Adapter for the Claude Code CLI (`claude`).
type ClaudeCodeAdapter struct{}

// NewClaudeCodeAdapter returns a new Claude Code harness adapter.
func NewClaudeCodeAdapter() *ClaudeCodeAdapter {
	return &ClaudeCodeAdapter{}
}

// Name returns the canonical harness identifier ("claude-code").
func (a *ClaudeCodeAdapter) Name() string {
	return claudeHarnessName
}

// BuildCommand builds the headless `claude --print --output-format json` command slice.
func (a *ClaudeCodeAdapter) BuildCommand(inv Invocation) ([]string, error) {
	if inv.MaxTurns < 0 {
		return nil, fmt.Errorf("claude-code adapter: max_turns must be >= 0, got %d", inv.MaxTurns)
	}
	effort, err := validateReasoningEffort(inv.ReasoningEffort)
	if err != nil {
		return nil, fmt.Errorf("claude-code adapter: %w", err)
	}

	args := []string{"claude", "--print", "--output-format", "json"}
	if model := strings.TrimSpace(inv.Model); model != "" {
		args = append(args, "--model", model)
	}
	if effort != "" {
		args = append(args, "--effort", effort)
	}
	if mcp := strings.TrimSpace(inv.MCPConfigPath); mcp != "" {
		args = append(args, "--mcp-config", mcp)
	}
	if inv.MaxTurns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(inv.MaxTurns))
	}
	if extra := CompactArgs(inv.HarnessArgs); len(extra) > 0 {
		args = append(args, extra...)
	}

	if promptFile := strings.TrimSpace(inv.PromptFile); promptFile != "" {
		return wrapCommandWithPromptStdin(promptFile, args), nil
	}
	return args, nil
}

type claudeUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}

type claudeContentPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type claudeOutputPayload struct {
	Type         string          `json:"type"`
	Result       string          `json:"result"`
	Text         string          `json:"text"`
	Error        string          `json:"error"`
	TotalCostUSD *float64        `json:"total_cost_usd"`
	CostUSD      *float64        `json:"cost_usd"`
	Usage        *claudeUsage    `json:"usage"`
	Message      json.RawMessage `json:"message"`
}

// ParseOutput parses Claude Code JSON (or JSON array / JSONL) stdout into Result,
// falling back cleanly to raw stdout text if the output is non-JSON.
func (a *ClaudeCodeAdapter) ParseOutput(stdout, stderr []byte) (Result, error) {
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 {
		return fallbackRawOutput(stdout, stderr), nil
	}

	if trimmed[0] == '{' {
		var payload claudeOutputPayload
		if err := json.Unmarshal(trimmed, &payload); err == nil {
			return payloadToClaudeResult(payload), nil
		}
	}

	if trimmed[0] == '[' {
		var events []claudeOutputPayload
		if err := json.Unmarshal(trimmed, &events); err == nil && len(events) > 0 {
			if res, ok := reduceClaudeEvents(events); ok {
				return res, nil
			}
		}
	}

	// Fallback check for newline-delimited JSON events (stream-json).
	var events []claudeOutputPayload
	for _, line := range bytes.Split(trimmed, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev claudeOutputPayload
		if err := json.Unmarshal(line, &ev); err == nil {
			events = append(events, ev)
		}
	}
	if len(events) > 0 {
		if res, ok := reduceClaudeEvents(events); ok {
			return res, nil
		}
	}

	return fallbackRawOutput(stdout, stderr), nil
}

func reduceClaudeEvents(events []claudeOutputPayload) (Result, bool) {
	var res Result
	parsed := false

	for _, ev := range events {
		evRes := payloadToClaudeResult(ev)
		if ev.Type == "result" || ev.Result != "" || ev.Usage != nil || ev.TotalCostUSD != nil || ev.CostUSD != nil {
			parsed = true
		}
		if evRes.Output != "" {
			res.Output = evRes.Output
			parsed = true
		}
		if ev.Usage != nil {
			res.TokensIn = evRes.TokensIn
			res.TokensOut = evRes.TokensOut
			res.CacheReadTokens = evRes.CacheReadTokens
			res.CacheCreationTokens = evRes.CacheCreationTokens
			if evRes.CacheHits > 0 {
				res.CacheHits = evRes.CacheHits
			}
		}
		if ev.TotalCostUSD != nil || ev.CostUSD != nil {
			res.CostUSD = evRes.CostUSD
		}
	}

	return res, parsed
}

func payloadToClaudeResult(p claudeOutputPayload) Result {
	res := Result{
		Output: extractClaudeText(p),
	}
	if p.Usage != nil {
		res.TokensIn = p.Usage.InputTokens
		res.TokensOut = p.Usage.OutputTokens
		res.CacheReadTokens = p.Usage.CacheReadInputTokens
		res.CacheCreationTokens = p.Usage.CacheCreationInputTokens
		if p.Usage.CacheReadInputTokens > 0 {
			res.CacheHits = 1
		}
	}
	if p.TotalCostUSD != nil {
		res.CostUSD = *p.TotalCostUSD
	} else if p.CostUSD != nil {
		res.CostUSD = *p.CostUSD
	}
	return res
}

func extractClaudeText(p claudeOutputPayload) string {
	if p.Result != "" {
		return p.Result
	}
	if p.Text != "" {
		return p.Text
	}
	if len(p.Message) > 0 {
		var msgStr string
		if err := json.Unmarshal(p.Message, &msgStr); err == nil && msgStr != "" {
			return msgStr
		}
		var msgObj struct {
			Content []claudeContentPart `json:"content"`
		}
		if err := json.Unmarshal(p.Message, &msgObj); err == nil && len(msgObj.Content) > 0 {
			var parts []string
			for _, part := range msgObj.Content {
				if part.Text != "" {
					parts = append(parts, part.Text)
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, "\n")
			}
		}
	}
	if p.Error != "" {
		return p.Error
	}
	return ""
}
