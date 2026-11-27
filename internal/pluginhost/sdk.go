package pluginhost

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
)

const (
	// FactoryJSONStartMarker delimits the start of a deterministic structured
	// JSON output block emitted by agent harnesses.
	FactoryJSONStartMarker = "<<<FACTORY_JSON>>>"

	// FactoryJSONEndMarker delimits the end of a deterministic structured
	// JSON output block emitted by agent harnesses.
	FactoryJSONEndMarker = "<<<END_FACTORY_JSON>>>"
)

// RPCHandler handles a single JSON-RPC 2.0 method invocation inside a plugin.
// Handlers may return a *RPCError to emit a specific JSON-RPC error code; any
// other non-nil error is mapped to ErrCodeInternalError.
type RPCHandler func(ctx context.Context, params json.RawMessage) (any, error)

// Usage captures normalized token and cost telemetry for an agent run.
type Usage struct {
	TokensIn            int     `json:"tokens_in,omitempty"`
	TokensOut           int     `json:"tokens_out,omitempty"`
	CacheReadTokens     int     `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens int     `json:"cache_creation_tokens,omitempty"`
	CacheHits           int     `json:"cache_hits,omitempty"`
	CostUSD             float64 `json:"cost_usd,omitempty"`
}

// UsageFromHarness converts normalized harness telemetry into a pluginhost Usage payload.
func UsageFromHarness(res harness.Result) Usage {
	return Usage{
		TokensIn:            res.TokensIn,
		TokensOut:           res.TokensOut,
		CacheReadTokens:     res.CacheReadTokens,
		CacheCreationTokens: res.CacheCreationTokens,
		CacheHits:           res.CacheHits,
		CostUSD:             res.CostUSD,
	}
}

// ChildIssue describes a decomposed sub-issue emitted by the planner when an
// issue is too large for a single atomic run.
type ChildIssue struct {
	Title  string   `json:"title"`
	Body   string   `json:"body"`
	Labels []string `json:"labels,omitempty"`
}

// ReviewFinding describes a single structured finding reported by a reviewer.
type ReviewFinding struct {
	Severity string `json:"severity"` // "blocking" | "warning" | "info"
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message"`
	Rule     string `json:"rule,omitempty"`
}

// RetroCluster summarizes a recurring failure or rule-violation cluster passed to
// the retro agent for classification and proposal generation.
type RetroCluster struct {
	PatternHash              string   `json:"pattern_hash"`
	Category                 string   `json:"category"`
	Signature                string   `json:"signature"`
	Occurrences              int      `json:"occurrences"`
	RunIDs                   []string `json:"run_ids,omitempty"`
	SampleLogs               []string `json:"sample_logs,omitempty"`
	PreferDeterministicCheck bool     `json:"prefer_deterministic_check,omitempty"`
}

// RetroFileChange represents a single file create, update, or delete proposed by the retro agent.
type RetroFileChange struct {
	Path    string `json:"path"`
	Content string `json:"content,omitempty"`
	Delete  bool   `json:"delete,omitempty"`
}

// RetroProposal represents one actionable improvement proposal emitted by the retro agent.
type RetroProposal struct {
	PatternHash string            `json:"pattern_hash"`
	ActionType  string            `json:"action_type"` // "project_pr" | "project_issue" | "core_issue"
	Title       string            `json:"title"`
	Body        string            `json:"body"`
	TargetRepo  string            `json:"target_repo"`
	Files       []RetroFileChange `json:"files,omitempty"`
	Patch       string            `json:"patch,omitempty"`
	Summary     string            `json:"summary,omitempty"`
}

// ChatTurn represents a single prior conversation turn passed to the chat agent.
type ChatTurn struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ChatCitation identifies a factory entity referenced in a chat assistant reply.
type ChatCitation struct {
	Kind  string `json:"kind"` // run | step | event | artifact | knob | issue | pr
	ID    string `json:"id"`
	RunID string `json:"run_id,omitempty"`
	Label string `json:"label,omitempty"`
}

// OpenIssueSummary describes an existing open issue passed to the planner so it
// can recognize tracking/umbrella issues and avoid creating duplicate child issues.
type OpenIssueSummary struct {
	Number int      `json:"number"`
	Title  string   `json:"title"`
	Labels []string `json:"labels,omitempty"`
}

// AgentRunParams is the request payload for agent.run across built-in crew plugins.
type AgentRunParams struct {
	Mode               string             `json:"mode,omitempty"` // "prepare" | "parse" | ""
	RunID              string             `json:"run_id,omitempty"`
	Step               string             `json:"step,omitempty"`
	WorkspaceDir       string             `json:"workspace_dir,omitempty"`
	SpecPath           string             `json:"spec_path,omitempty"`
	IssueNumber        int                `json:"issue_number,omitempty"`
	IssueTitle         string             `json:"issue_title,omitempty"`
	IssueBody          string             `json:"issue_body,omitempty"`
	ExistingOpenIssues []OpenIssueSummary `json:"existing_open_issues,omitempty"`
	HumanAnswers       []string           `json:"human_answers,omitempty"`
	ResumeSession   bool               `json:"resume_session,omitempty"`
	SpecMarkdown    string             `json:"spec_markdown,omitempty"`
	ProjectRules    string             `json:"project_rules,omitempty"`
	PriorFailure    string             `json:"prior_failure,omitempty"`
	DiffPatch       string             `json:"diff_patch,omitempty"`
	VerifySummary   string             `json:"verify_summary,omitempty"`
	ReviewSummary   string             `json:"review_summary,omitempty"`
	RiskLevel       string             `json:"risk_level,omitempty"`
	RiskReasons     []string           `json:"risk_reasons,omitempty"`
	ChangedFiles    []string           `json:"changed_files,omitempty"`
	IssueLabels     []string           `json:"issue_labels,omitempty"`
	LinesChanged    int                `json:"lines_changed,omitempty"`
	AgentRiskFlag   bool               `json:"agent_risk_flag,omitempty"`
	AgentRiskReason string             `json:"agent_risk_reason,omitempty"`
	RiskPolicy      *config.RiskPolicy `json:"risk_policy,omitempty"`
	AutoMerge       bool               `json:"auto_merge,omitempty"`
	MergeMethod     string             `json:"merge_method,omitempty"`
	Harness         string             `json:"harness,omitempty"`
	Model           string             `json:"model,omitempty"`
	Round           int                `json:"round,omitempty"`
	RawAgentOutput  string             `json:"raw_agent_output,omitempty"`
	Usage           *Usage             `json:"usage,omitempty"`
	ProjectRepo     string             `json:"project_repo,omitempty"`
	CoreRepo        string             `json:"core_repo,omitempty"`
	MaxPRsRemaining *int               `json:"max_prs_remaining,omitempty"`
	Clusters        []RetroCluster     `json:"clusters,omitempty"`
	ChatSnapshot    string             `json:"chat_snapshot,omitempty"`
	ChatHistory     []ChatTurn         `json:"chat_history,omitempty"`
	ChatMessage     string             `json:"chat_message,omitempty"`
}

// QuestionOption pairs a clarifying question with optional suggested answers.
type QuestionOption struct {
	Question string   `json:"question"`
	Options  []string `json:"options,omitempty"`
}

// AgentRunResult is the structured response payload returned by agent.run.
type AgentRunResult struct {
	Status           string           `json:"status"` // "done" | "waiting_human" | "needs_human" | "failed"
	Summary          string           `json:"summary,omitempty"`
	Prompt           string           `json:"prompt,omitempty"`
	SpecMarkdown     string           `json:"spec_markdown,omitempty"`
	RiskFlag         bool             `json:"risk_flag,omitempty"`
	RiskReason       string           `json:"risk_reason,omitempty"`
	Questions        []string         `json:"questions,omitempty"`
	QuestionOptions  []QuestionOption `json:"question_options,omitempty"`
	ChildIssues      []ChildIssue     `json:"child_issues,omitempty"`
	BlockingFindings []string        `json:"blocking_findings,omitempty"`
	Warnings         []string        `json:"warnings,omitempty"`
	Findings         []ReviewFinding `json:"findings,omitempty"`
	PRTitle          string          `json:"pr_title,omitempty"`
	PRBody           string          `json:"pr_body,omitempty"`
	ShouldAutoMerge  bool            `json:"should_auto_merge,omitempty"`
	Proposals        []RetroProposal `json:"proposals,omitempty"`
	ChatAnswer       string          `json:"chat_answer,omitempty"`
	ChatCitations    []ChatCitation  `json:"chat_citations,omitempty"`
	Usage            Usage           `json:"usage,omitempty"`
}

type rawRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// ServeStdio serves newline-delimited JSON-RPC 2.0 requests from r and writes
// single-line JSON-RPC 2.0 responses to w. It handles plugin.manifest and a
// default plugin.health automatically unless overridden in handlers.
func ServeStdio(ctx context.Context, r io.Reader, w io.Writer, manifest Manifest, handlers map[string]RPCHandler) error {
	if r == nil {
		return errors.New("stdio reader is nil")
	}
	if w == nil {
		return errors.New("stdio writer is nil")
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), MaxRPCLineBytes)

	var (
		writeMu sync.Mutex
		wg      sync.WaitGroup
	)

	writeResp := func(id any, result any, rpcErr *RPCError) {
		resp := RPCResponse{
			JSONRPC: JSONRPCVersion,
			ID:      id,
			Error:   rpcErr,
		}
		if rpcErr == nil {
			raw, err := json.Marshal(result)
			if err != nil {
				resp.Error = &RPCError{
					Code:    ErrCodeInternalError,
					Message: "marshal result: " + err.Error(),
				}
			} else {
				resp.Result = raw
			}
		}

		payload, err := json.Marshal(resp)
		if err != nil {
			logger.Error("marshal json-rpc response failed", "error", err)
			return
		}
		payload = append(payload, '\n')

		writeMu.Lock()
		_, wErr := w.Write(payload)
		writeMu.Unlock()
		if wErr != nil {
			logger.Error("write json-rpc response failed", "error", wErr)
		}
	}

	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			wg.Wait()
			return err
		}

		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}

		var req rawRPCRequest
		if err := json.Unmarshal(line, &req); err != nil {
			writeResp(nil, nil, &RPCError{
				Code:    ErrCodeParseError,
				Message: "invalid JSON: " + err.Error(),
			})
			continue
		}

		idBytes := bytes.TrimSpace(req.ID)
		isNotification := len(idBytes) == 0 || bytes.Equal(idBytes, []byte("null"))

		if req.JSONRPC != JSONRPCVersion || strings.TrimSpace(req.Method) == "" {
			if !isNotification {
				writeResp(decodeRPCID(req.ID), nil, &RPCError{
					Code:    ErrCodeInvalidRequest,
					Message: "invalid JSON-RPC 2.0 request",
				})
			}
			continue
		}

		reqCopy := req
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, rpcErr := dispatchSDKMethod(ctx, manifest, handlers, reqCopy.Method, reqCopy.Params)
			if !isNotification {
				writeResp(decodeRPCID(reqCopy.ID), res, rpcErr)
			}
		}()
	}

	wg.Wait()
	if err := scanner.Err(); err != nil {
		return err
	}
	return ctx.Err()
}

func dispatchSDKMethod(ctx context.Context, manifest Manifest, handlers map[string]RPCHandler, method string, rawParams json.RawMessage) (any, *RPCError) {
	if handlers != nil {
		if fn, ok := handlers[method]; ok && fn != nil {
			res, err := fn(ctx, rawParams)
			if err != nil {
				return nil, toRPCError(err)
			}
			return res, nil
		}
	}

	switch method {
	case MethodPluginManifest:
		return manifest, nil
	case MethodPluginHealth:
		return HealthStatus{OK: true, Detail: "ready"}, nil
	default:
		return nil, &RPCError{
			Code:    ErrCodeMethodNotFound,
			Message: "method not found: " + method,
		}
	}
}

func toRPCError(err error) *RPCError {
	if err == nil {
		return nil
	}
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) && rpcErr != nil {
		return rpcErr
	}
	return &RPCError{
		Code:    ErrCodeInternalError,
		Message: err.Error(),
	}
}

func decodeRPCID(raw json.RawMessage) any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var id any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&id); err != nil {
		return nil
	}
	return id
}

// DecodeParams decodes JSON-RPC params into dst. Empty or null params leave dst
// unmodified and return nil; malformed params return an ErrCodeInvalidParams *RPCError.
func DecodeParams(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return &RPCError{
			Code:    ErrCodeInvalidParams,
			Message: "invalid params: " + err.Error(),
		}
	}
	return nil
}

// ExtractFactoryJSON extracts and unmarshals structured agent output into out.
// It prefers the last <<<FACTORY_JSON>>> ... <<<END_FACTORY_JSON>>> block, and
// falls back cleanly to raw JSON or markdown fenced ```json blocks when markers
// are absent.
func ExtractFactoryJSON(raw string, out any) error {
	if out == nil {
		return errors.New("ExtractFactoryJSON target out is nil")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errors.New("agent output is empty")
	}

	// 1. Prefer <<<FACTORY_JSON>>> ... <<<END_FACTORY_JSON>>> blocks (last valid first).
	var markerErr error
	foundMarkerPair := false
	search := trimmed
	for {
		endIdx := strings.LastIndex(search, FactoryJSONEndMarker)
		if endIdx < 0 {
			break
		}
		startIdx := strings.LastIndex(search[:endIdx], FactoryJSONStartMarker)
		if startIdx < 0 {
			break
		}
		foundMarkerPair = true
		block := strings.TrimSpace(search[startIdx+len(FactoryJSONStartMarker) : endIdx])
		block = stripSingleCodeFence(block)
		if err := json.Unmarshal([]byte(block), out); err == nil {
			return nil
		} else if markerErr == nil {
			markerErr = err
		}
		search = search[:startIdx]
	}
	if foundMarkerPair {
		return fmt.Errorf("invalid JSON inside %s block: %w", FactoryJSONStartMarker, markerErr)
	}

	// 2. Fallback: entire response is valid JSON.
	if err := json.Unmarshal([]byte(trimmed), out); err == nil {
		return nil
	}

	// 3. Fallback: markdown fenced ```json or ``` blocks (last valid first).
	fenced := extractFencedBlocks(trimmed)
	for i := len(fenced) - 1; i >= 0; i-- {
		if err := json.Unmarshal([]byte(fenced[i]), out); err == nil {
			return nil
		}
	}

	return fmt.Errorf("no valid %s block or JSON payload found in agent output", FactoryJSONStartMarker)
}

func stripSingleCodeFence(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	nl := strings.IndexByte(s, '\n')
	if nl < 0 {
		return s
	}
	rest := s[nl+1:]
	end := strings.LastIndex(rest, "```")
	if end < 0 {
		return s
	}
	return strings.TrimSpace(rest[:end])
}

func extractFencedBlocks(s string) []string {
	lines := strings.Split(s, "\n")
	var (
		blocks   []string
		inFence  bool
		buf      strings.Builder
		isJSONOk bool
	)
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inFence {
			if strings.HasPrefix(trimmed, "```") {
				lang := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, "```")))
				if lang == "" || lang == "json" {
					inFence = true
					isJSONOk = true
					buf.Reset()
				}
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			if isJSONOk {
				if content := strings.TrimSpace(buf.String()); content != "" {
					blocks = append(blocks, content)
				}
			}
			inFence = false
			isJSONOk = false
			buf.Reset()
			continue
		}
		if buf.Len() > 0 {
			buf.WriteByte('\n')
		}
		buf.WriteString(line)
	}
	return blocks
}
