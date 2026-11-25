package harness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const antigravityHarnessName = "antigravity"

// Compile-time interface checks.
var (
	_ Adapter            = (*AntigravityAdapter)(nil)
	_ CommandSpecAdapter = (*AntigravityAdapter)(nil)
	_ QuotaClassifier    = (*AntigravityAdapter)(nil)
)

// AntigravityAdapter implements Adapter, CommandSpecAdapter, and QuotaClassifier
// for Google's official Antigravity CLI (`agy`).
type AntigravityAdapter struct{}

// NewAntigravityAdapter returns a new Antigravity (`agy`) harness adapter.
func NewAntigravityAdapter() *AntigravityAdapter {
	return &AntigravityAdapter{}
}

// Name returns the canonical harness identifier ("antigravity").
func (a *AntigravityAdapter) Name() string {
	return antigravityHarnessName
}

// BuildCommand builds the headless `agy` print-mode command slice.
func (a *AntigravityAdapter) BuildCommand(inv Invocation) ([]string, error) {
	spec, err := a.BuildCommandSpec(inv)
	if err != nil {
		return nil, err
	}
	return spec.Command, nil
}

// BuildCommandSpec builds the headless `agy --output-format stream-json` command
// and environment wiring for subscription-authenticated Antigravity runs.
func (a *AntigravityAdapter) BuildCommandSpec(inv Invocation) (CommandSpec, error) {
	if inv.MaxTurns < 0 {
		return CommandSpec{}, fmt.Errorf("antigravity adapter: max_turns must be >= 0, got %d", inv.MaxTurns)
	}
	model := strings.TrimSpace(inv.Model)
	if strings.HasPrefix(model, "-") {
		return CommandSpec{}, fmt.Errorf("antigravity adapter: model must not start with '-': %q", model)
	}
	prompt := strings.TrimSpace(inv.Prompt)
	promptFile := strings.TrimSpace(inv.PromptFile)
	if prompt == "" && promptFile == "" {
		return CommandSpec{}, errors.New("antigravity adapter: prompt or prompt_file is required")
	}

	env := withMCPConfigEnv(nil, inv)

	// --dangerously-skip-permissions is only safe because every factory harness
	// command runs inside RunInSandbox. Do not reuse this command on the host.
	args := []string{
		"agy",
		"--output-format", "stream-json",
		"--dangerously-skip-permissions",
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	if workDir := strings.TrimSpace(inv.WorkDir); workDir != "" {
		args = append(args, "--add-dir", workDir)
	}

	var cmd []string
	if promptFile != "" {
		args = append(args, "-p")
		cmd = wrapCommandWithPromptFileArg(promptFile, args)
	} else {
		args = append(args, "-p", prompt)
		cmd = args
	}

	return CommandSpec{
		Command: cmd,
		Env:     env,
	}, nil
}

type agyUsage struct {
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	ThinkingTokens   int `json:"thinking_tokens"`
	CacheReadTokens  int `json:"cache_read_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

func (u *agyUsage) inOut() (int, int) {
	if u == nil {
		return 0, 0
	}
	in := u.InputTokens
	if in == 0 {
		in = u.PromptTokens
	}
	out := u.OutputTokens
	if out == 0 {
		out = u.CompletionTokens
	}
	return in, out
}

type agyResultPayload struct {
	ConversationID string    `json:"conversation_id"`
	Status         string    `json:"status"`
	Response       string    `json:"response"`
	Text           string    `json:"text"`
	Output         string    `json:"output"`
	Error          string    `json:"error"`
	FinishedReason string    `json:"finished_reason"`
	Usage          *agyUsage `json:"usage"`
}

type agyStreamEvent struct {
	Event   string          `json:"event"`
	Type    string          `json:"type"`
	Status  string          `json:"status"`
	Delta   string          `json:"delta"`
	Text    string          `json:"text"`
	Output  string          `json:"output"`
	Error   json.RawMessage `json:"error"`
	Result  json.RawMessage `json:"result"`
	Usage   *agyUsage       `json:"usage"`
	Message json.RawMessage `json:"message"`
}

func (e agyStreamEvent) kind() string {
	if e.Event != "" {
		return strings.ToLower(strings.TrimSpace(e.Event))
	}
	return strings.ToLower(strings.TrimSpace(e.Type))
}

// ParseOutput consumes the `agy --output-format stream-json` NDJSON event stream
// (`init`, `step_update`, ..., final `result`) and returns a normalized Result.
// Subscription runs always report CostUSD = 0 with token usage taken from the
// terminal result event when present.
func (a *AntigravityAdapter) ParseOutput(stdout, stderr []byte) (Result, error) {
	events, ok := parseAgyEvents(stdout)
	if !ok {
		res := fallbackRawOutput(stdout, stderr)
		res.CostUSD = 0
		return res, nil
	}

	var res Result
	var deltas []string
	var resultText string
	var fallbackText string
	var resultUsage *agyUsage
	var stepIn, stepOut, stepCacheRead, stepCacheHits int
	hasStepUsage := false

	for _, ev := range events {
		kind := ev.kind()

		if parsed, hasObj := parseAgyResultObject(ev.Result); hasObj {
			if parsed.Response != "" {
				resultText = parsed.Response
			} else if parsed.Output != "" {
				resultText = parsed.Output
			} else if parsed.Text != "" {
				resultText = parsed.Text
			} else if parsed.Error != "" && resultText == "" {
				fallbackText = parsed.Error
			}
			if parsed.Usage != nil {
				resultUsage = parsed.Usage
			}
		} else if str, hasStr := parseAgyResultString(ev.Result); hasStr && str != "" {
			resultText = str
		}

		if ev.Delta != "" {
			deltas = append(deltas, ev.Delta)
		}
		if ev.Text != "" {
			if kind == "result" || kind == "done" || kind == "final" {
				if resultText == "" {
					resultText = ev.Text
				}
			} else {
				fallbackText = ev.Text
			}
		}
		if ev.Output != "" {
			if kind == "result" || kind == "done" || kind == "final" {
				if resultText == "" {
					resultText = ev.Output
				}
			} else {
				fallbackText = ev.Output
			}
		}
		if errMsg := extractErrorMessage(ev.Error); errMsg != "" && fallbackText == "" {
			fallbackText = errMsg
		}

		if ev.Usage != nil {
			if kind == "result" || kind == "done" || kind == "final" {
				resultUsage = ev.Usage
			} else {
				in, out := ev.Usage.inOut()
				if in > stepIn {
					stepIn = in
				}
				if out > stepOut {
					stepOut = out
				}
				if ev.Usage.CacheReadTokens > stepCacheRead {
					stepCacheRead = ev.Usage.CacheReadTokens
				}
				if ev.Usage.CacheReadTokens > 0 && stepCacheHits == 0 {
					stepCacheHits = 1
				}
				hasStepUsage = true
			}
		}
	}

	switch {
	case resultText != "":
		res.Output = resultText
	case len(deltas) > 0:
		res.Output = strings.Join(deltas, "")
	case fallbackText != "":
		res.Output = fallbackText
	default:
		res.Output = fallbackRawOutput(stdout, stderr).Output
	}

	if resultUsage != nil {
		res.TokensIn, res.TokensOut = resultUsage.inOut()
		res.CacheReadTokens = resultUsage.CacheReadTokens
		if resultUsage.CacheReadTokens > 0 {
			res.CacheHits = 1
		}
	} else if hasStepUsage {
		res.TokensIn, res.TokensOut = stepIn, stepOut
		res.CacheReadTokens = stepCacheRead
		res.CacheHits = stepCacheHits
	}

	// Antigravity runs on the owner's Google AI Pro subscription quota, not per-token API billing.
	res.CostUSD = 0
	return res, nil
}

// ClassifyQuotaError inspects an `agy` execution's exit code and NDJSON error
// events to distinguish Google AI Pro quota / rate-limit exhaustion (HTTP 429,
// the "5-hour refresh window" sentence, weekly cap) from ordinary task failures.
// Stderr is only consulted after a non-zero exit or an NDJSON error event, and
// ordinary stdout (including tool output that mentions 429) is not a quota channel.
func (a *AntigravityAdapter) ClassifyQuotaError(exitCode int, stdout, stderr []byte) *QuotaError {
	var errParts []string
	hasErrorSignal := exitCode != 0

	if events, ok := parseAgyEvents(stdout); ok {
		for _, ev := range events {
			if parsed, hasObj := parseAgyResultObject(ev.Result); hasObj {
				if strings.EqualFold(parsed.Status, "ERROR") || strings.EqualFold(parsed.FinishedReason, "error") || parsed.Error != "" {
					hasErrorSignal = true
					if parsed.Error != "" {
						errParts = append(errParts, parsed.Error)
					}
				}
			}
			if strings.EqualFold(ev.Status, "ERROR") || ev.kind() == "error" {
				hasErrorSignal = true
			}
			if msg := extractErrorMessage(ev.Error); msg != "" {
				hasErrorSignal = true
				errParts = append(errParts, msg)
			}
		}
	}

	if !hasErrorSignal {
		return nil
	}
	if stderrText := strings.TrimSpace(string(stderr)); stderrText != "" {
		errParts = append(errParts, stderrText)
	}

	combined := strings.Join(errParts, "\n")
	if !isQuotaErrorText(combined) {
		return nil
	}

	reason := strings.TrimSpace(combined)
	if len(reason) > 300 {
		reason = reason[:300] + "..."
	}
	return &QuotaError{
		Harness: antigravityHarnessName,
		Reason:  reason,
	}
}

func isQuotaErrorText(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	lower := strings.ToLower(text)
	patterns := []string{
		"quota exhausted",
		"quota exceeded",
		"quota limit",
		"out of quota",
		"insufficient quota",
		"resource_exhausted",
		"resource exhausted",
		"weekly limit",
		"weekly cap",
		"weekly quota",
		"rate limit",
		"rate_limit",
		"ratelimit",
		"too many requests",
		// The agy quota sentence is "5-hour refresh window". A bare "refresh window"
		// also appears in unrelated tool output, so only the quota sentence matches.
		"5-hour refresh",
	}
	for _, p := range patterns {
		if strings.Contains(lower, p) {
			return true
		}
	}
	// Check for HTTP 429 as a standalone status/error token (avoid matching "1429" or "4290").
	return containsStandaloneToken(lower, "429")
}

func containsStandaloneToken(s, token string) bool {
	start := 0
	for {
		idx := strings.Index(s[start:], token)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(token)
		leftOK := pos == 0 || !isAlphaNum(s[pos-1])
		rightOK := end == len(s) || !isAlphaNum(s[end])
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
}

func isAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func parseAgyEvents(stdout []byte) ([]agyStreamEvent, bool) {
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 {
		return nil, false
	}

	if trimmed[0] == '{' {
		var single agyStreamEvent
		if err := json.Unmarshal(trimmed, &single); err == nil && isRecognizedAgyEvent(single) {
			return []agyStreamEvent{single}, true
		}
	}

	if trimmed[0] == '[' {
		var events []agyStreamEvent
		if err := json.Unmarshal(trimmed, &events); err == nil && len(events) > 0 {
			return events, true
		}
	}

	var events []agyStreamEvent
	for _, line := range bytes.Split(trimmed, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev agyStreamEvent
		if err := json.Unmarshal(line, &ev); err == nil && isRecognizedAgyEvent(ev) {
			events = append(events, ev)
		}
	}
	if len(events) > 0 {
		return events, true
	}
	return nil, false
}

func isRecognizedAgyEvent(ev agyStreamEvent) bool {
	return ev.Event != "" || ev.Type != "" || len(ev.Result) > 0 || ev.Usage != nil || ev.Delta != "" || ev.Text != "" || ev.Output != "" || len(ev.Error) > 0
}

func parseAgyResultObject(raw json.RawMessage) (agyResultPayload, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return agyResultPayload{}, false
	}
	var payload agyResultPayload
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return agyResultPayload{}, false
	}
	return payload, true
}

func parseAgyResultString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", false
	}
	return s, true
}
