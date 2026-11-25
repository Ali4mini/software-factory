package harness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
)

// Invocation describes a single agent harness CLI execution request.
type Invocation struct {
	PromptFile      string
	Prompt          string
	Model           string
	ReasoningEffort string
	HarnessArgs     []string
	WorkDir         string
	MCPConfigPath   string
	MaxTurns        int
	ExtraEnv        []string
	BaseURL         string
	ProxyBaseURL    string
	ProxyToken      string
	Env             map[string]string
	SessionID       string
	PersistSession  bool
}

// CommandSpec bundles a harness CLI command slice with resolved environment variables.
type CommandSpec struct {
	Command []string
	Env     map[string]string
}

// Result contains the normalized output text and token/cost telemetry from a harness run.
type Result struct {
	Output              string
	TokensIn            int
	TokensOut           int
	CacheReadTokens     int
	CacheCreationTokens int
	CacheHits           int
	CostUSD             float64
	SessionID           string
}

// Adapter translates an Invocation into a harness-specific CLI command and
// parses stdout/stderr into a normalized Result.
type Adapter interface {
	Name() string
	BuildCommand(inv Invocation) ([]string, error)
	ParseOutput(stdout, stderr []byte) (Result, error)
}

// ErrQuotaExhausted is wrapped by QuotaError when a harness stops due to a
// provider or subscription quota/rate-limit window rather than a task failure.
var ErrQuotaExhausted = errors.New("harness quota exhausted")

// QuotaError describes a quota or rate-limit stop from a harness CLI.
type QuotaError struct {
	Harness string
	Reason  string
}

func (e *QuotaError) Error() string {
	if e == nil {
		return ErrQuotaExhausted.Error()
	}
	if e.Harness != "" && e.Reason != "" {
		return fmt.Sprintf("%s quota exhausted: %s", e.Harness, e.Reason)
	}
	if e.Reason != "" {
		return fmt.Sprintf("quota exhausted: %s", e.Reason)
	}
	if e.Harness != "" {
		return fmt.Sprintf("%s quota exhausted", e.Harness)
	}
	return ErrQuotaExhausted.Error()
}

func (e *QuotaError) Unwrap() error {
	return ErrQuotaExhausted
}

// CommandSpecAdapter is optionally implemented by adapters that produce
// harness-specific environment wiring alongside the CLI command.
type CommandSpecAdapter interface {
	Adapter
	BuildCommandSpec(inv Invocation) (CommandSpec, error)
}

// QuotaClassifier is optionally implemented by adapters that can detect
// subscription/provider quota or rate-limit exits so the state machine can
// transition the run into a waiting state instead of marking it failed.
type QuotaClassifier interface {
	ClassifyQuotaError(exitCode int, stdout, stderr []byte) *QuotaError
}

// Registry maps harness names (such as "claude-code" and "codex") to Adapter implementations.
type Registry struct {
	mu       sync.RWMutex
	adapters map[string]Adapter
}

// NewRegistry returns an empty harness Adapter registry.
func NewRegistry() *Registry {
	return &Registry{
		adapters: make(map[string]Adapter),
	}
}

// NewDefaultRegistry returns a Registry pre-populated with built-in adapters.
func NewDefaultRegistry() *Registry {
	r := NewRegistry()
	_ = r.Register(NewClaudeCodeAdapter())
	_ = r.Register(NewCodexAdapter())
	_ = r.Register(NewOpenCodeAdapter())
	_ = r.Register(NewPiAdapter())
	_ = r.Register(NewAntigravityAdapter())
	_ = r.Register(NewCursorAdapter())
	return r
}

// Register adds or replaces an Adapter keyed by adapter.Name().
func (r *Registry) Register(adapter Adapter) error {
	if r == nil {
		return errors.New("harness registry is nil")
	}
	if adapter == nil {
		return errors.New("harness adapter is nil")
	}
	name := strings.TrimSpace(adapter.Name())
	if name == "" {
		return errors.New("harness adapter name is empty")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.adapters == nil {
		r.adapters = make(map[string]Adapter)
	}
	r.adapters[name] = adapter
	return nil
}

// Get returns the Adapter registered for name or an error if unknown.
func (r *Registry) Get(name string) (Adapter, error) {
	if r == nil {
		return nil, errors.New("harness registry is nil")
	}
	key := strings.TrimSpace(name)
	if key == "" {
		return nil, errors.New("harness name is required")
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	adapter, ok := r.adapters[key]
	if !ok {
		return nil, fmt.Errorf("unknown harness %q", key)
	}
	return adapter, nil
}

// wrapCommandWithPromptStdin redirects promptFile into stdin via positional sh args
// so arbitrary file paths are passed safely without shell interpolation or host I/O.
func wrapCommandWithPromptStdin(promptFile string, cmd []string) []string {
	wrapped := make([]string, 0, 5+len(cmd))
	wrapped = append(wrapped,
		"sh", "-c",
		`prompt_file="$1"; shift; exec "$@" < "$prompt_file"`,
		"_",
		promptFile,
	)
	wrapped = append(wrapped, cmd...)
	return wrapped
}

// wrapCommandWithPromptFileArg reads promptFile via positional sh args and passes
// its contents as the final positional prompt argument without shell interpolation.
func wrapCommandWithPromptFileArg(promptFile string, cmd []string) []string {
	wrapped := make([]string, 0, 5+len(cmd))
	wrapped = append(wrapped,
		"sh", "-c",
		`prompt_file="$1"; shift; prompt=$(cat "$prompt_file") || exit 1; exec "$@" "$prompt"`,
		"_",
		promptFile,
	)
	wrapped = append(wrapped, cmd...)
	return wrapped
}

// CompactArgs drops blank harness_args so an empty YAML entry is not forwarded
// to the CLI as an empty argument.
func CompactArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args))
	for _, arg := range args {
		if strings.TrimSpace(arg) == "" {
			continue
		}
		out = append(out, arg)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func validateReasoningEffort(effort string) (string, error) {
	e := strings.TrimSpace(effort)
	if e == "" {
		return "", nil
	}
	switch e {
	case "low", "medium", "high":
		return e, nil
	default:
		return "", fmt.Errorf("reasoning_effort must be one of low|medium|high, got %q", effort)
	}
}

func validateHTTPBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid base URL %q: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("invalid base URL %q: scheme must be http or https", raw)
	}
	if u.Host == "" {
		return "", fmt.Errorf("invalid base URL %q: host is required", raw)
	}
	if u.User != nil {
		return "", fmt.Errorf("invalid base URL %q: userinfo is not allowed", raw)
	}
	if u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(trimmed, "?#") {
		return "", fmt.Errorf("invalid base URL %q: query and fragment are not allowed", raw)
	}
	return strings.TrimRight(trimmed, "/"), nil
}

func resolveProxyBaseURL(inv Invocation) (string, error) {
	candidates := []string{
		inv.ProxyBaseURL,
		inv.BaseURL,
		inv.Env["FACTORY_LLM_PROXY_URL"],
	}
	for _, kv := range inv.ExtraEnv {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.TrimSpace(k) == "FACTORY_LLM_PROXY_URL" {
			candidates = append(candidates, v)
		}
	}
	for _, c := range candidates {
		if strings.TrimSpace(c) == "" {
			continue
		}
		validated, err := validateHTTPBaseURL(c)
		if err != nil {
			return "", err
		}
		return strings.TrimSuffix(validated, "/v1"), nil
	}
	return "", nil
}

func buildProxyEnvMap(inv Invocation, harnessBaseKey string) (map[string]string, error) {
	proxyBase, err := resolveProxyBaseURL(inv)
	if err != nil {
		return nil, err
	}
	if proxyBase != "" {
		env := map[string]string{
			"OPENAI_BASE_URL":     proxyBase + "/v1/openai",
			"ANTHROPIC_BASE_URL":  proxyBase + "/v1/anthropic",
			"DEEPSEEK_BASE_URL":   proxyBase + "/v1/deepseek",
			"OPENROUTER_BASE_URL": proxyBase + "/v1/openrouter",
		}
		if harnessBaseKey != "" {
			env[harnessBaseKey] = proxyBase + "/v1/openai"
		}
		return env, nil
	}

	// No explicit proxy prefix: preserve only validated provider base URL overrides if supplied,
	// never forwarding raw provider API keys or tokens.
	allowedKeys := []string{
		"OPENAI_BASE_URL",
		"ANTHROPIC_BASE_URL",
		"DEEPSEEK_BASE_URL",
		"OPENROUTER_BASE_URL",
	}
	if harnessBaseKey != "" {
		allowedKeys = append(allowedKeys, harnessBaseKey)
	}
	var env map[string]string
	for _, k := range allowedKeys {
		if v := strings.TrimSpace(inv.Env[k]); v != "" {
			validated, err := validateHTTPBaseURL(v)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			if env == nil {
				env = make(map[string]string)
			}
			env[k] = validated
		}
	}
	return env, nil
}

// EnvMapToSortedSlice converts an environment map into sorted KEY=VALUE entries.
func EnvMapToSortedSlice(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

func withMCPConfigEnv(env map[string]string, inv Invocation) map[string]string {
	if mcp := strings.TrimSpace(inv.MCPConfigPath); mcp != "" {
		if env == nil {
			env = make(map[string]string, 1)
		}
		env["FACTORY_MCP_CONFIG"] = mcp
	}
	return env
}

func fallbackRawOutput(stdout, stderr []byte) Result {
	if out := strings.TrimSpace(string(stdout)); out != "" {
		return Result{Output: out}
	}
	if errOut := strings.TrimSpace(string(stderr)); errOut != "" {
		return Result{Output: errOut}
	}
	return Result{}
}

type streamCost struct {
	Total float64 `json:"total"`
}

type streamCache struct {
	Read  int `json:"read"`
	Write int `json:"write"`
}

type streamUsage struct {
	InputTokens              int          `json:"input_tokens"`
	OutputTokens             int          `json:"output_tokens"`
	PromptTokens             int          `json:"prompt_tokens"`
	CompletionTokens         int          `json:"completion_tokens"`
	Input                    int          `json:"input"`
	Output                   int          `json:"output"`
	CacheRead                int          `json:"cache_read"`
	CacheWrite               int          `json:"cache_write"`
	CacheReadTokens          int          `json:"cache_read_tokens"`
	CacheReadInputTokens     int          `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int          `json:"cache_creation_input_tokens"`
	Cache                    *streamCache `json:"cache"`
	Cost                     *streamCost  `json:"cost"`
}

func (u *streamUsage) inOut() (int, int) {
	if u == nil {
		return 0, 0
	}
	in := u.InputTokens
	if in == 0 {
		in = u.PromptTokens
	}
	if in == 0 {
		in = u.Input
	}
	out := u.OutputTokens
	if out == 0 {
		out = u.CompletionTokens
	}
	if out == 0 {
		out = u.Output
	}
	return in, out
}

func (u *streamUsage) cacheTokens() (read, creation int) {
	if u == nil {
		return 0, 0
	}
	read = u.CacheReadInputTokens
	if read == 0 {
		read = u.CacheReadTokens
	}
	if read == 0 {
		read = u.CacheRead
	}
	if read == 0 && u.Cache != nil {
		read = u.Cache.Read
	}
	creation = u.CacheCreationInputTokens
	if creation == 0 {
		creation = u.CacheWrite
	}
	if creation == 0 && u.Cache != nil {
		creation = u.Cache.Write
	}
	return read, creation
}

type streamPart struct {
	Type   string       `json:"type"`
	Text   string       `json:"text"`
	Tokens *streamUsage `json:"tokens"`
	Usage  *streamUsage `json:"usage"`
	Cost   *float64     `json:"cost"`
}

type streamChoice struct {
	Message *struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type streamEvent struct {
	Type             string          `json:"type"`
	Role             string          `json:"role"`
	Result           string          `json:"result"`
	Output           string          `json:"output"`
	Text             string          `json:"text"`
	Error            json.RawMessage `json:"error"`
	Content          json.RawMessage `json:"content"`
	Message          json.RawMessage `json:"message"`
	Part             *streamPart     `json:"part"`
	Parts            []streamPart    `json:"parts"`
	Choices          []streamChoice  `json:"choices"`
	Usage            *streamUsage    `json:"usage"`
	Tokens           *streamUsage    `json:"tokens"`
	EstimatedCostUSD *float64        `json:"estimated_cost_usd"`
	TotalCostUSD     *float64        `json:"total_cost_usd"`
	CostUSD          *float64        `json:"cost_usd"`
	Cost             *float64        `json:"cost"`
}

func parseFlexibleAgentOutput(stdout, stderr []byte) (Result, error) {
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 {
		return fallbackRawOutput(stdout, stderr), nil
	}

	if trimmed[0] == '{' {
		var single streamEvent
		if err := json.Unmarshal(trimmed, &single); err == nil {
			if res, ok := reduceStreamEvents([]streamEvent{single}); ok {
				return res, nil
			}
		}
	}

	if trimmed[0] == '[' {
		var events []streamEvent
		if err := json.Unmarshal(trimmed, &events); err == nil && len(events) > 0 {
			if res, ok := reduceStreamEvents(events); ok {
				return res, nil
			}
		}
	}

	var events []streamEvent
	for _, line := range bytes.Split(trimmed, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev streamEvent
		if err := json.Unmarshal(line, &ev); err == nil {
			events = append(events, ev)
		}
	}
	if len(events) > 0 {
		if res, ok := reduceStreamEvents(events); ok {
			return res, nil
		}
	}

	return fallbackRawOutput(stdout, stderr), nil
}

func reduceStreamEvents(events []streamEvent) (Result, bool) {
	var res Result
	hasData := false
	stepTokensSeen := false
	stepCostSeen := false

	for _, ev := range events {
		if msg := extractStreamText(ev); msg != "" {
			res.Output = msg
			hasData = true
		}

		in, out, cacheRead, cacheCreate, hasUsage := extractStreamUsage(ev)
		if hasUsage {
			isSummary := ev.Type == "result" || ev.Type == "done" || ev.Type == "final"
			if isSummary {
				if !stepTokensSeen {
					res.TokensIn = in
					res.TokensOut = out
					res.CacheReadTokens = cacheRead
					res.CacheCreationTokens = cacheCreate
					if cacheRead > 0 && res.CacheHits == 0 {
						res.CacheHits = 1
					}
				} else {
					if in > res.TokensIn {
						res.TokensIn = in
					}
					if out > res.TokensOut {
						res.TokensOut = out
					}
					if cacheRead > res.CacheReadTokens {
						res.CacheReadTokens = cacheRead
					}
					if cacheCreate > res.CacheCreationTokens {
						res.CacheCreationTokens = cacheCreate
					}
				}
			} else {
				res.TokensIn += in
				res.TokensOut += out
				res.CacheReadTokens += cacheRead
				res.CacheCreationTokens += cacheCreate
				if cacheRead > 0 {
					res.CacheHits++
				}
				stepTokensSeen = true
			}
			hasData = true
		}

		if cost, hasCost := extractStreamCost(ev); hasCost {
			isSummary := ev.Type == "result" || ev.Type == "done" || ev.Type == "final"
			if isSummary {
				if !stepCostSeen || cost > res.CostUSD {
					res.CostUSD = cost
				}
			} else {
				res.CostUSD += cost
				stepCostSeen = true
			}
			hasData = true
		}
	}

	return res, hasData
}

func extractStreamUsage(ev streamEvent) (int, int, int, int, bool) {
	for _, u := range []*streamUsage{ev.Usage, ev.Tokens} {
		if u != nil {
			in, out := u.inOut()
			cr, cc := u.cacheTokens()
			return in, out, cr, cc, true
		}
	}
	if ev.Part != nil {
		for _, u := range []*streamUsage{ev.Part.Usage, ev.Part.Tokens} {
			if u != nil {
				in, out := u.inOut()
				cr, cc := u.cacheTokens()
				return in, out, cr, cc, true
			}
		}
	}
	if trimmedMsg := bytes.TrimSpace(ev.Message); len(trimmedMsg) > 0 && trimmedMsg[0] == '{' {
		var msgMeta struct {
			Usage  *streamUsage `json:"usage"`
			Tokens *streamUsage `json:"tokens"`
		}
		if err := json.Unmarshal(trimmedMsg, &msgMeta); err == nil {
			for _, u := range []*streamUsage{msgMeta.Usage, msgMeta.Tokens} {
				if u != nil {
					in, out := u.inOut()
					cr, cc := u.cacheTokens()
					return in, out, cr, cc, true
				}
			}
		}
	}
	return 0, 0, 0, 0, false
}

func extractStreamCost(ev streamEvent) (float64, bool) {
	for _, c := range []*float64{ev.EstimatedCostUSD, ev.TotalCostUSD, ev.CostUSD, ev.Cost} {
		if c != nil {
			return *c, true
		}
	}
	if ev.Part != nil && ev.Part.Cost != nil {
		return *ev.Part.Cost, true
	}
	if ev.Usage != nil && ev.Usage.Cost != nil {
		return ev.Usage.Cost.Total, true
	}
	if trimmedMsg := bytes.TrimSpace(ev.Message); len(trimmedMsg) > 0 && trimmedMsg[0] == '{' {
		var msgMeta struct {
			EstimatedCostUSD *float64     `json:"estimated_cost_usd"`
			TotalCostUSD     *float64     `json:"total_cost_usd"`
			CostUSD          *float64     `json:"cost_usd"`
			Cost             *float64     `json:"cost"`
			Usage            *streamUsage `json:"usage"`
		}
		if err := json.Unmarshal(trimmedMsg, &msgMeta); err == nil {
			for _, c := range []*float64{msgMeta.EstimatedCostUSD, msgMeta.TotalCostUSD, msgMeta.CostUSD, msgMeta.Cost} {
				if c != nil {
					return *c, true
				}
			}
			if msgMeta.Usage != nil && msgMeta.Usage.Cost != nil {
				return msgMeta.Usage.Cost.Total, true
			}
		}
	}
	return 0, false
}

func extractStreamText(ev streamEvent) string {
	if ev.Result != "" {
		return ev.Result
	}
	if ev.Output != "" {
		return ev.Output
	}
	if ev.Role == "" || ev.Role == "assistant" {
		if ev.Text != "" {
			return ev.Text
		}
		if ev.Part != nil && ev.Part.Text != "" {
			return ev.Part.Text
		}
		if txt := joinStreamParts(ev.Parts); txt != "" {
			return txt
		}
		if txt := extractRawContentText(ev.Content); txt != "" {
			return txt
		}
	}
	if trimmedMsg := bytes.TrimSpace(ev.Message); len(trimmedMsg) > 0 {
		if trimmedMsg[0] == '"' && (ev.Role == "" || ev.Role == "assistant") {
			var msgStr string
			if err := json.Unmarshal(trimmedMsg, &msgStr); err == nil && msgStr != "" {
				return msgStr
			}
		}
		if trimmedMsg[0] == '{' {
			var msgObj struct {
				Role    string          `json:"role"`
				Text    string          `json:"text"`
				Content json.RawMessage `json:"content"`
				Parts   []streamPart    `json:"parts"`
			}
			if err := json.Unmarshal(trimmedMsg, &msgObj); err == nil {
				if msgObj.Role == "" || msgObj.Role == "assistant" {
					if msgObj.Text != "" {
						return msgObj.Text
					}
					if txt := extractRawContentText(msgObj.Content); txt != "" {
						return txt
					}
					if txt := joinStreamParts(msgObj.Parts); txt != "" {
						return txt
					}
				}
			}
		}
	}
	for _, ch := range ev.Choices {
		if ch.Message != nil && (ch.Message.Role == "" || ch.Message.Role == "assistant") {
			if txt := extractRawContentText(ch.Message.Content); txt != "" {
				return txt
			}
		}
	}
	if errMsg := extractErrorMessage(ev.Error); errMsg != "" {
		return errMsg
	}
	return ""
}

func extractErrorMessage(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			return s
		}
	}
	if trimmed[0] == '{' {
		var errObj struct {
			Message string `json:"message"`
			Error   string `json:"error"`
		}
		if err := json.Unmarshal(trimmed, &errObj); err == nil {
			if errObj.Message != "" {
				return errObj.Message
			}
			return errObj.Error
		}
	}
	return ""
}

func extractRawContentText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			return s
		}
	}
	if trimmed[0] == '[' {
		var parts []streamPart
		if err := json.Unmarshal(trimmed, &parts); err == nil {
			return joinStreamParts(parts)
		}
	}
	return ""
}

func joinStreamParts(parts []streamPart) string {
	if len(parts) == 0 {
		return ""
	}
	var texts []string
	for _, p := range parts {
		if p.Text != "" {
			texts = append(texts, p.Text)
		}
	}
	return strings.Join(texts, "\n")
}
