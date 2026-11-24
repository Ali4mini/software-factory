package harness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

const cursorHarnessName = "cursor"

// Compile-time interface checks.
var (
	_ Adapter            = (*CursorAdapter)(nil)
	_ CommandSpecAdapter = (*CursorAdapter)(nil)
	_ QuotaClassifier    = (*CursorAdapter)(nil)
)

// CursorAdapter implements Adapter, CommandSpecAdapter, and QuotaClassifier
// for the Cursor CLI (`agent`, legacy alias `cursor-agent`).
type CursorAdapter struct{}

// NewCursorAdapter returns a new Cursor CLI harness adapter.
func NewCursorAdapter() *CursorAdapter {
	return &CursorAdapter{}
}

// Name returns the canonical harness identifier ("cursor").
func (a *CursorAdapter) Name() string {
	return cursorHarnessName
}

// BuildCommand builds the headless `agent -p` command slice.
func (a *CursorAdapter) BuildCommand(inv Invocation) ([]string, error) {
	spec, err := a.BuildCommandSpec(inv)
	if err != nil {
		return nil, err
	}
	return spec.Command, nil
}

// BuildCommandSpec builds the headless Cursor CLI command.
//
// There is no --system-prompt flag. System text rides in the prompt preamble
// that the role plugin already writes into Prompt or PromptFile.
//
// Model ids are taken from the invocation (factory.yaml). The CLI's own
// default is the Fast variant, which is several times the standard price, so
// an empty model is rejected and standard ids are passed through unchanged.
// A Fast id (suffix "-fast") is an explicit opt-in from config.
func (a *CursorAdapter) BuildCommandSpec(inv Invocation) (CommandSpec, error) {
	if inv.MaxTurns < 0 {
		return CommandSpec{}, fmt.Errorf("cursor adapter: max_turns must be >= 0, got %d", inv.MaxTurns)
	}
	model := strings.TrimSpace(inv.Model)
	if model == "" {
		return CommandSpec{}, errors.New("cursor adapter: model is required (the CLI defaults to the Fast variant; set the standard id in factory.yaml, or a -fast id to opt in)")
	}
	if strings.HasPrefix(model, "-") {
		return CommandSpec{}, fmt.Errorf("cursor adapter: model must not start with '-': %q", model)
	}
	prompt := strings.TrimSpace(inv.Prompt)
	promptFile := strings.TrimSpace(inv.PromptFile)
	if prompt == "" && promptFile == "" {
		return CommandSpec{}, errors.New("cursor adapter: prompt or prompt_file is required")
	}

	env := withMCPConfigEnv(nil, inv)
	if key := strings.TrimSpace(inv.Env["CURSOR_API_KEY"]); key != "" {
		if env == nil {
			env = make(map[string]string, 1)
		}
		env["CURSOR_API_KEY"] = key
	}

	// -p is print mode. --force and --trust skip tool-approval prompts and are
	// only safe because every factory harness command is executed inside
	// RunInSandbox. Do not reuse this command on the host. --approve-mcps is
	// only added when an MCP config is supplied, otherwise configured MCP
	// servers are never invoked.
	args := []string{
		"agent", "-p",
		"--output-format", "stream-json",
		"--force",
		"--trust",
		"--model", model,
	}
	if workDir := strings.TrimSpace(inv.WorkDir); workDir != "" {
		args = append(args, "--workspace", workDir)
	}
	if strings.TrimSpace(inv.MCPConfigPath) != "" {
		args = append(args, "--approve-mcps")
	}

	var cmd []string
	if promptFile != "" {
		cmd = wrapCommandWithPromptFileArg(promptFile, args)
	} else {
		cmd = append(args, prompt)
	}

	return CommandSpec{
		Command: cmd,
		Env:     env,
	}, nil
}

// WithProcessCursorAPIKey copies CURSOR_API_KEY from the process environment
// into env when the invocation has not already set it. The adapter itself
// does not read the process environment, so tests stay deterministic.
func WithProcessCursorAPIKey(env map[string]string) map[string]string {
	key := strings.TrimSpace(os.Getenv("CURSOR_API_KEY"))
	if key == "" {
		return env
	}
	if env == nil {
		env = make(map[string]string, 1)
	}
	if strings.TrimSpace(env["CURSOR_API_KEY"]) == "" {
		env["CURSOR_API_KEY"] = key
	}
	return env
}

type cursorUsage struct {
	InputTokens          int `json:"input_tokens"`
	OutputTokens         int `json:"output_tokens"`
	PromptTokens         int `json:"prompt_tokens"`
	CompletionTokens     int `json:"completion_tokens"`
	InputTokensCamel     int `json:"inputTokens"`
	OutputTokensCamel    int `json:"outputTokens"`
	PromptTokensCamel    int `json:"promptTokens"`
	CompletionCamel      int `json:"completionTokens"`
	CacheReadTokens      int `json:"cache_read_tokens"`
	CacheReadTokensCamel int `json:"cacheReadTokens"`
}

func (u *cursorUsage) inOut() (int, int) {
	if u == nil {
		return 0, 0
	}
	in := u.InputTokens
	if in == 0 {
		in = u.InputTokensCamel
	}
	if in == 0 {
		in = u.PromptTokens
	}
	if in == 0 {
		in = u.PromptTokensCamel
	}
	out := u.OutputTokens
	if out == 0 {
		out = u.OutputTokensCamel
	}
	if out == 0 {
		out = u.CompletionTokens
	}
	if out == 0 {
		out = u.CompletionCamel
	}
	return in, out
}

type cursorEvent struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype"`
	IsError   *bool           `json:"is_error"`
	Result    json.RawMessage `json:"result"`
	Error     json.RawMessage `json:"error"`
	Text      string          `json:"text"`
	Output    string          `json:"output"`
	Usage     *cursorUsage    `json:"usage"`
	Message   json.RawMessage `json:"message"`
	RequestID string          `json:"request_id"`
}

func (e cursorEvent) isTerminal() bool {
	kind := strings.ToLower(strings.TrimSpace(e.Type))
	return kind == "result" || kind == "done" || kind == "final"
}

// ParseOutput consumes Cursor `stream-json` NDJSON. The final result event
// carries duration_ms, is_error, request_id, and usage; token counts from that
// event become the normalized Result. The weekly pool does not report a
// per-call USD figure, so CostUSD stays 0.
func (a *CursorAdapter) ParseOutput(stdout, stderr []byte) (Result, error) {
	events, ok := parseCursorEvents(stdout)
	if !ok {
		res := fallbackRawOutput(stdout, stderr)
		return res, nil
	}

	var res Result
	var resultText string
	var fallbackText string
	var resultUsage *cursorUsage

	for _, ev := range events {
		if txt := cursorEventText(ev); txt != "" {
			if ev.isTerminal() {
				resultText = txt
			} else if fallbackText == "" {
				fallbackText = txt
			}
		}
		if ev.Usage != nil && ev.isTerminal() {
			resultUsage = ev.Usage
		}
	}

	switch {
	case resultText != "":
		res.Output = resultText
	case fallbackText != "":
		res.Output = fallbackText
	default:
		res.Output = fallbackRawOutput(stdout, stderr).Output
	}
	if resultUsage != nil {
		res.TokensIn, res.TokensOut = resultUsage.inOut()
		cached := resultUsage.CacheReadTokens
		if cached == 0 {
			cached = resultUsage.CacheReadTokensCamel
		}
		res.CacheReadTokens = cached
		if cached > 0 {
			res.CacheHits = 1
		}
	}
	return res, nil
}

// ClassifyQuotaError reports a Cursor weekly-pool (or other usage-quota) stop
// so the run can park instead of failing. A quota phrase counts only after a
// non-zero exit or an is_error / error result event. Successful assistant text
// and stderr that merely mention limits are ignored.
func (a *CursorAdapter) ClassifyQuotaError(exitCode int, stdout, stderr []byte) *QuotaError {
	var errParts []string
	hasErrorSignal := exitCode != 0
	parsedEvents := false

	if events, ok := parseCursorEvents(stdout); ok {
		parsedEvents = true
		for _, ev := range events {
			if !cursorEventLooksLikeError(ev) {
				continue
			}
			hasErrorSignal = true
			if txt := cursorEventText(ev); txt != "" {
				errParts = append(errParts, txt)
			}
			if msg := extractErrorMessage(ev.Error); msg != "" {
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
	// Unstructured stdout is only a quota channel when the process failed and
	// there is no event stream to take error text from. A parsed success or
	// error event already contributed its own text above.
	if exitCode != 0 && !parsedEvents {
		if stdoutText := strings.TrimSpace(string(stdout)); stdoutText != "" {
			errParts = append(errParts, stdoutText)
		}
	}

	combined := strings.Join(errParts, "\n")
	if !isCursorPoolText(combined) {
		return nil
	}
	reason := strings.TrimSpace(combined)
	if len(reason) > 300 {
		reason = reason[:300] + "..."
	}
	return &QuotaError{
		Harness: cursorHarnessName,
		Reason:  reason,
	}
}

func cursorEventLooksLikeError(ev cursorEvent) bool {
	if ev.IsError != nil && *ev.IsError {
		return true
	}
	kind := strings.ToLower(strings.TrimSpace(ev.Type))
	sub := strings.ToLower(strings.TrimSpace(ev.Subtype))
	return kind == "error" || sub == "error"
}

func isCursorPoolText(text string) bool {
	if isQuotaErrorText(text) {
		return true
	}
	lower := strings.ToLower(text)
	// "cursor models" is intentionally not a phrase: successful and failed
	// steps both mention it ("using cursor models") without being exhausted.
	patterns := []string{
		"usage limit",
		"usage pool",
		"included usage",
		"included pool",
		"pool exhausted",
		"pool is exhausted",
		"out of usage",
		"spend limit",
		"weekly pool",
		"hit your usage",
	}
	for _, p := range patterns {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

func parseCursorEvents(stdout []byte) ([]cursorEvent, bool) {
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 {
		return nil, false
	}

	if trimmed[0] == '{' {
		var single cursorEvent
		if err := json.Unmarshal(trimmed, &single); err == nil && isRecognizedCursorEvent(single) {
			return []cursorEvent{single}, true
		}
	}
	if trimmed[0] == '[' {
		var events []cursorEvent
		if err := json.Unmarshal(trimmed, &events); err == nil && len(events) > 0 {
			return events, true
		}
	}

	var events []cursorEvent
	for _, line := range bytes.Split(trimmed, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev cursorEvent
		if err := json.Unmarshal(line, &ev); err == nil && isRecognizedCursorEvent(ev) {
			events = append(events, ev)
		}
	}
	if len(events) > 0 {
		return events, true
	}
	return nil, false
}

func isRecognizedCursorEvent(ev cursorEvent) bool {
	return ev.Type != "" || ev.Subtype != "" || len(ev.Result) > 0 || ev.Usage != nil || ev.Text != "" || ev.Output != "" || len(ev.Error) > 0 || len(ev.Message) > 0
}

func cursorEventText(ev cursorEvent) string {
	if s, ok := rawJSONString(ev.Result); ok && s != "" {
		return s
	}
	if msg := extractErrorMessage(ev.Error); msg != "" && cursorEventLooksLikeError(ev) {
		return msg
	}
	if ev.isTerminal() {
		if ev.Text != "" {
			return ev.Text
		}
		if ev.Output != "" {
			return ev.Output
		}
	}
	if txt := extractRawContentText(ev.Message); txt != "" {
		return txt
	}
	if trimmed := bytes.TrimSpace(ev.Message); len(trimmed) > 0 && trimmed[0] == '{' {
		var msgObj struct {
			Content json.RawMessage `json:"content"`
			Text    string          `json:"text"`
		}
		if err := json.Unmarshal(trimmed, &msgObj); err == nil {
			if msgObj.Text != "" {
				return msgObj.Text
			}
			if txt := extractRawContentText(msgObj.Content); txt != "" {
				return txt
			}
		}
	}
	return ""
}

func rawJSONString(raw json.RawMessage) (string, bool) {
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
