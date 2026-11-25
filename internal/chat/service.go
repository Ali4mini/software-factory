package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/store"
)

const (
	defaultChatPlugin  = "chat"
	defaultChatHarness = "claude-code"
	maxHistoryTurns    = 20
)

// StreamCallback receives incremental output chunks while a harness is running.
type StreamCallback func(chunk string)

// HarnessRequest describes a single chat harness execution.
type HarnessRequest struct {
	SessionID        string
	Harness          string
	Model            string
	ReasoningEffort  string
	HarnessArgs      []string
	Prompt           string
	HarnessSessionID string
	WorkDir          string
	ProxyBaseURL     string
	OnChunk          StreamCallback
}

// HarnessResponse holds the completed harness execution output and telemetry.
type HarnessResponse struct {
	Output              string
	SessionID           string
	TokensIn            int
	TokensOut           int
	CacheReadTokens     int
	CacheCreationTokens int
	CacheHits           int
	CostUSD             float64
}

// HarnessRunner executes a prepared chat prompt against an agent harness and
// optionally streams output chunks via req.OnChunk.
type HarnessRunner interface {
	Run(ctx context.Context, req HarnessRequest) (HarnessResponse, error)
}

// HarnessRunnerFunc adapts a function to the HarnessRunner interface.
type HarnessRunnerFunc func(ctx context.Context, req HarnessRequest) (HarnessResponse, error)

// Run implements HarnessRunner.
func (f HarnessRunnerFunc) Run(ctx context.Context, req HarnessRequest) (HarnessResponse, error) {
	return f(ctx, req)
}

// ResolvedModel holds the resolved harness, model, reasoning effort, and CLI args for chat.
type ResolvedModel struct {
	Harness         string
	Model           string
	ReasoningEffort string
	HarnessArgs     []string
}

// ResolveModelAndHarness selects the configured chat model/harness, falling back
// to the cheapest tier (Tiers[0]) in cfg.Crew or cfg.Retro.
func ResolveModelAndHarness(cfg *config.Config) ResolvedModel {
	if cfg == nil {
		return ResolvedModel{Harness: defaultChatHarness}
	}

	if h, m := strings.TrimSpace(cfg.Chat.Harness), strings.TrimSpace(cfg.Chat.Model); h != "" || m != "" {
		if h == "" {
			h = fallbackHarness(cfg)
		}
		return ResolvedModel{
			Harness:         h,
			Model:           m,
			ReasoningEffort: strings.TrimSpace(cfg.Chat.ReasoningEffort),
			HarnessArgs:     harness.CompactArgs(cfg.Chat.HarnessArgs),
		}
	}

	// Fall back to cheapest tier (Tiers[0]) across crew roles.
	for _, role := range []config.RoleConfig{cfg.Crew.Planner, cfg.Crew.Reviewer, cfg.Crew.Coder} {
		if len(role.Tiers) > 0 && strings.TrimSpace(role.Tiers[0].Model) != "" {
			tier := role.Tiers[0]
			h := strings.TrimSpace(tier.Harness)
			var args []string
			if h == "" {
				h = strings.TrimSpace(role.Harness)
				args = harness.CompactArgs(role.HarnessArgs)
			}
			if h == "" {
				h = fallbackHarness(cfg)
			}
			return ResolvedModel{
				Harness:         h,
				Model:           strings.TrimSpace(tier.Model),
				ReasoningEffort: strings.TrimSpace(tier.ReasoningEffort),
				HarnessArgs:     args,
			}
		}
	}

	// Fall back to retro config if it specifies a model/harness.
	if h, m := strings.TrimSpace(cfg.Retro.Harness), strings.TrimSpace(cfg.Retro.Model); h != "" || m != "" {
		if h == "" {
			h = fallbackHarness(cfg)
		}
		return ResolvedModel{
			Harness:         h,
			Model:           m,
			ReasoningEffort: strings.TrimSpace(cfg.Retro.ReasoningEffort),
			HarnessArgs:     harness.CompactArgs(cfg.Retro.HarnessArgs),
		}
	}

	return ResolvedModel{Harness: fallbackHarness(cfg)}
}

func fallbackHarness(cfg *config.Config) string {
	if cfg != nil {
		for _, role := range []config.RoleConfig{cfg.Crew.Planner, cfg.Crew.Reviewer, cfg.Crew.Coder} {
			if h := strings.TrimSpace(role.Harness); h != "" {
				return h
			}
		}
		if h := strings.TrimSpace(cfg.Retro.Harness); h != "" {
			return h
		}
	}
	return defaultChatHarness
}

// ExecHarnessRunner runs harness CLIs directly on the host using harness.Registry.
type ExecHarnessRunner struct {
	Harnesses *harness.Registry
}

// Run executes the resolved harness CLI, streaming stdout chunks to req.OnChunk.
func (r *ExecHarnessRunner) Run(ctx context.Context, req HarnessRequest) (HarnessResponse, error) {
	reg := r.Harnesses
	if reg == nil {
		reg = harness.NewDefaultRegistry()
	}
	adapter, err := reg.Get(req.Harness)
	if err != nil {
		return HarnessResponse{}, fmt.Errorf("resolve chat harness %q: %w", req.Harness, err)
	}

	tmpDir, err := os.MkdirTemp("", "factory-chat-*")
	if err != nil {
		return HarnessResponse{}, fmt.Errorf("create chat temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	promptPath := filepath.Join(tmpDir, "prompt.txt")
	if err := os.WriteFile(promptPath, []byte(req.Prompt), 0o600); err != nil {
		return HarnessResponse{}, fmt.Errorf("write chat prompt file: %w", err)
	}

	workDir := strings.TrimSpace(req.WorkDir)
	if workDir == "" {
		workDir = tmpDir
	}

	inv := harness.Invocation{
		PromptFile:      promptPath,
		Model:           req.Model,
		ReasoningEffort: req.ReasoningEffort,
		HarnessArgs:     sanitizeReadOnlyCmdArgs(req.HarnessArgs),
		WorkDir:         workDir,
		MaxTurns:        1,
		ProxyBaseURL:    req.ProxyBaseURL,
		Env:             harness.WithProcessCursorAPIKey(nil),
		SessionID:       req.HarnessSessionID,
		PersistSession:  true,
	}

	var (
		cmdArgs  []string
		extraEnv map[string]string
	)
	if specAdapter, ok := adapter.(harness.CommandSpecAdapter); ok {
		spec, buildErr := specAdapter.BuildCommandSpec(inv)
		if buildErr != nil {
			return HarnessResponse{}, fmt.Errorf("build chat harness command: %w", buildErr)
		}
		cmdArgs = spec.Command
		extraEnv = spec.Env
	} else {
		var buildErr error
		cmdArgs, buildErr = adapter.BuildCommand(inv)
		if buildErr != nil {
			return HarnessResponse{}, fmt.Errorf("build chat harness command: %w", buildErr)
		}
	}
	cmdArgs = sanitizeReadOnlyCmdArgs(cmdArgs)
	if len(cmdArgs) == 0 {
		return HarnessResponse{}, errors.New("chat harness command is empty")
	}

	cmd := exec.CommandContext(ctx, cmdArgs[0], cmdArgs[1:]...)
	cmd.Dir = workDir
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), harness.EnvMapToSortedSlice(extraEnv)...)
	}

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return HarnessResponse{}, fmt.Errorf("chat harness stdout pipe: %w", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return HarnessResponse{}, fmt.Errorf("start chat harness %q: %w", req.Harness, err)
	}

	var stdoutBuf bytes.Buffer
	var readWG sync.WaitGroup
	var readErr error
	readWG.Add(1)
	go func() {
		defer readWG.Done()
		var lineBuf bytes.Buffer
		buf := make([]byte, 4096)
		emitLine := func(line string) {
			if req.OnChunk == nil {
				return
			}
			if text, isFrame := extractStreamText(line); isFrame {
				if text != "" {
					req.OnChunk(text)
				}
			} else if line != "" {
				req.OnChunk(line)
			}
		}
		for {
			n, rErr := stdoutPipe.Read(buf)
			if n > 0 {
				stdoutBuf.Write(buf[:n])
				if req.OnChunk != nil {
					lineBuf.Write(buf[:n])
					for {
						data := lineBuf.Bytes()
						idx := bytes.IndexByte(data, '\n')
						if idx < 0 {
							break
						}
						line := string(data[:idx+1])
						lineBuf.Next(idx + 1)
						emitLine(line)
					}
				}
			}
			if rErr != nil {
				if req.OnChunk != nil && lineBuf.Len() > 0 {
					emitLine(lineBuf.String())
					lineBuf.Reset()
				}
				if !errors.Is(rErr, io.EOF) {
					readErr = rErr
				}
				return
			}
		}
	}()

	readWG.Wait()
	waitErr := cmd.Wait()
	if readErr != nil {
		return HarnessResponse{}, fmt.Errorf("read chat harness stdout: %w", readErr)
	}
	if waitErr != nil {
		return HarnessResponse{}, fmt.Errorf("chat harness %q failed: %w: %s", req.Harness, waitErr, strings.TrimSpace(stderrBuf.String()))
	}

	parsed, parseErr := adapter.ParseOutput(stdoutBuf.Bytes(), stderrBuf.Bytes())
	if parseErr != nil {
		return HarnessResponse{}, fmt.Errorf("parse chat harness output: %w", parseErr)
	}

	return HarnessResponse{
		Output:              parsed.Output,
		SessionID:           parsed.SessionID,
		TokensIn:            parsed.TokensIn,
		TokensOut:           parsed.TokensOut,
		CacheReadTokens:     parsed.CacheReadTokens,
		CacheCreationTokens: parsed.CacheCreationTokens,
		CacheHits:           parsed.CacheHits,
		CostUSD:             parsed.CostUSD,
	}, nil
}

// ServiceDeps configures the operator chatbot Service.
type ServiceDeps struct {
	Store          *store.Store
	Config         *config.Config
	ConfigProvider func() *config.Config
	Plugins        PluginCaller
	Runner         HarnessRunner
	ChatPlugin     string
	WorkDir        string
	ProxyBaseURL   string
	Logger         *slog.Logger
}

// Service orchestrates read-only operator chat sessions: snapshot building,
// prompt preparation via plugins/chat, streaming harness execution, output
// parsing, and message/citation persistence.
type Service struct {
	store        *store.Store
	cfg          *config.Config
	cfgProvider  func() *config.Config
	plugins      PluginCaller
	runner       HarnessRunner
	chatPlugin   string
	workDir      string
	proxyBaseURL string
	logger       *slog.Logger
}

// NewService constructs a chat Service.
func NewService(deps ServiceDeps) *Service {
	runner := deps.Runner
	if runner == nil {
		runner = &ExecHarnessRunner{Harnesses: harness.NewDefaultRegistry()}
	}
	chatPlugin := strings.TrimSpace(deps.ChatPlugin)
	if chatPlugin == "" {
		chatPlugin = defaultChatPlugin
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		store:        deps.Store,
		cfg:          deps.Config,
		cfgProvider:  deps.ConfigProvider,
		plugins:      deps.Plugins,
		runner:       runner,
		chatPlugin:   chatPlugin,
		workDir:      strings.TrimSpace(deps.WorkDir),
		proxyBaseURL: strings.TrimSpace(deps.ProxyBaseURL),
		logger:       logger,
	}
}

// SendMessageRequest describes an incoming operator chat turn.
type SendMessageRequest struct {
	SessionID     string
	ActorID       string
	Content       string
	OnUserMessage func(*store.ChatMessage)
	OnChunk       StreamCallback
}

// SendMessageResult returns the updated session and persisted user/assistant messages.
type SendMessageResult struct {
	Session          *store.ChatSession `json:"session"`
	UserMessage      *store.ChatMessage `json:"user_message"`
	AssistantMessage *store.ChatMessage `json:"assistant_message"`
}

// SendMessage executes one chat turn end-to-end.
func (s *Service) SendMessage(ctx context.Context, req SendMessageRequest) (*SendMessageResult, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("chat: store is not initialized")
	}
	if s.plugins == nil {
		return nil, errors.New("chat: plugin caller is not initialized")
	}
	content := strings.TrimSpace(req.Content)
	if content == "" {
		return nil, errors.New("chat: message content is required")
	}

	var (
		sess *store.ChatSession
		err  error
	)
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		sess, err = s.store.CreateChatSession(ctx, store.ChatSession{
			Title:   deriveSessionTitle(content),
			ActorID: strings.TrimSpace(req.ActorID),
		})
		if err != nil {
			return nil, fmt.Errorf("chat: create session: %w", err)
		}
	} else {
		sess, err = s.store.GetChatSession(ctx, sessionID)
		if err != nil {
			return nil, fmt.Errorf("chat: load session: %w", err)
		}
	}

	priorMsgs, err := s.store.ListRecentChatMessages(ctx, sess.ID, maxHistoryTurns)
	if err != nil {
		return nil, fmt.Errorf("chat: list history: %w", err)
	}

	userMsg, err := s.store.AppendChatMessage(ctx, store.ChatMessage{
		SessionID: sess.ID,
		Role:      store.ChatRoleUser,
		Content:   content,
	})
	if err != nil {
		return nil, fmt.Errorf("chat: persist user message: %w", err)
	}
	if req.OnUserMessage != nil {
		req.OnUserMessage(userMsg)
	}

	cfg := s.effectiveConfig()
	snapshot, err := BuildFactorySnapshot(ctx, s.store, cfg, s.plugins)
	if err != nil {
		return nil, fmt.Errorf("chat: build factory snapshot: %w", err)
	}

	resolved := ResolveModelAndHarness(cfg)
	pluginName := s.resolveChatPlugin(cfg)

	var prepRes pluginhost.AgentRunResult
	if err := s.plugins.Call(ctx, pluginName, pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
		Mode:         "prepare",
		Step:         "chat",
		Harness:      resolved.Harness,
		Model:        resolved.Model,
		ChatSnapshot: snapshot,
		ChatHistory:  toPluginHistory(priorMsgs),
		ChatMessage:  content,
	}, &prepRes); err != nil {
		return nil, fmt.Errorf("chat: prepare prompt: %w", err)
	}
	if strings.TrimSpace(prepRes.Prompt) == "" {
		return nil, errors.New("chat: prepare returned empty prompt")
	}

	hRes, err := s.runner.Run(ctx, HarnessRequest{
		SessionID:        sess.ID,
		Harness:          resolved.Harness,
		Model:            resolved.Model,
		ReasoningEffort:  resolved.ReasoningEffort,
		HarnessArgs:      resolved.HarnessArgs,
		Prompt:           prepRes.Prompt,
		HarnessSessionID: sess.HarnessSessionID,
		WorkDir:          s.workDir,
		ProxyBaseURL:     s.proxyBaseURL,
		OnChunk:          req.OnChunk,
	})
	if err != nil {
		return nil, fmt.Errorf("chat: run harness: %w", err)
	}

	if newHarnessID := strings.TrimSpace(hRes.SessionID); newHarnessID != "" && newHarnessID != sess.HarnessSessionID {
		if updErr := s.store.UpdateChatSessionHarnessID(ctx, sess.ID, newHarnessID); updErr != nil {
			s.logger.Warn("failed to update chat harness session id", "session_id", sess.ID, "error", updErr)
		} else {
			sess.HarnessSessionID = newHarnessID
		}
	}

	usage := pluginhost.Usage{
		TokensIn:            hRes.TokensIn,
		TokensOut:           hRes.TokensOut,
		CacheReadTokens:     hRes.CacheReadTokens,
		CacheCreationTokens: hRes.CacheCreationTokens,
		CacheHits:           hRes.CacheHits,
		CostUSD:             hRes.CostUSD,
	}
	var parseRes pluginhost.AgentRunResult
	if err := s.plugins.Call(ctx, pluginName, pluginhost.MethodAgentRun, pluginhost.AgentRunParams{
		Mode:           "parse",
		Step:           "chat",
		RawAgentOutput: hRes.Output,
		Usage:          &usage,
	}, &parseRes); err != nil {
		return nil, fmt.Errorf("chat: parse output: %w", err)
	}

	if parseRes.Status != "done" {
		return nil, fmt.Errorf("chat: plugin parse failed: %s", parseRes.Summary)
	}
	answer := strings.TrimSpace(parseRes.ChatAnswer)
	if answer == "" {
		answer = strings.TrimSpace(parseRes.Summary)
	}
	citations := toStoreCitations(parseRes.ChatCitations)

	assistantMsg, err := s.store.AppendChatMessage(ctx, store.ChatMessage{
		SessionID: sess.ID,
		Role:      store.ChatRoleAssistant,
		Content:   answer,
		Citations: citations,
		Model:     resolved.Model,
		TokensIn:  hRes.TokensIn,
		TokensOut: hRes.TokensOut,
	})
	if err != nil {
		return nil, fmt.Errorf("chat: persist assistant message: %w", err)
	}

	return &SendMessageResult{
		Session:          sess,
		UserMessage:      userMsg,
		AssistantMessage: assistantMsg,
	}, nil
}

func (s *Service) effectiveConfig() *config.Config {
	if s.cfgProvider != nil {
		if c := s.cfgProvider(); c != nil {
			return c
		}
	}
	return s.cfg
}

func (s *Service) resolveChatPlugin(cfg *config.Config) string {
	if cfg != nil {
		if p := strings.TrimSpace(cfg.Chat.Plugin); p != "" {
			p = strings.TrimPrefix(p, "builtin://")
			p = strings.TrimPrefix(p, "builtin/")
			if p != "" {
				return p
			}
		}
	}
	return s.chatPlugin
}

func toPluginHistory(msgs []store.ChatMessage) []pluginhost.ChatTurn {
	if len(msgs) == 0 {
		return nil
	}
	out := make([]pluginhost.ChatTurn, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, pluginhost.ChatTurn{
			Role:    m.Role,
			Content: m.Content,
		})
	}
	return out
}

func toStoreCitations(in []pluginhost.ChatCitation) []store.ChatCitation {
	if len(in) == 0 {
		return []store.ChatCitation{}
	}
	out := make([]store.ChatCitation, 0, len(in))
	for _, c := range in {
		out = append(out, store.ChatCitation{
			Kind:  c.Kind,
			ID:    c.ID,
			RunID: c.RunID,
			Label: c.Label,
		})
	}
	return out
}

func deriveSessionTitle(content string) string {
	trimmed := strings.TrimSpace(content)
	if idx := strings.IndexByte(trimmed, '\n'); idx >= 0 {
		trimmed = strings.TrimSpace(trimmed[:idx])
	}
	const maxTitleLen = 60
	if len(trimmed) <= maxTitleLen {
		return trimmed
	}
	title, _ := store.TruncateInlinePreview(trimmed, maxTitleLen)
	return strings.TrimSpace(title) + "..."
}

func sanitizeReadOnlyCmdArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args))
	for _, a := range args {
		switch strings.TrimSpace(a) {
		case "--dangerously-bypass-approvals-and-sandbox",
			"--dangerously-skip-permissions",
			"--force",
			"--trust":
			continue
		}
		out = append(out, a)
	}
	return out
}

// extractStreamText inspects a single stdout line from a harness CLI. If the
// line is a JSON/NDJSON protocol frame or structural multi-line JSON line, it
// returns (extractedText, true) where extractedText may be empty for
// non-content metadata frames. Plain text lines return ("", false) so the
// caller can emit the raw line as-is.
func extractStreamText(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return "", false
	}
	if trimmed[0] == '[' || trimmed == "]" || trimmed == "]," || trimmed == "}" || trimmed == "}," {
		return "", true
	}
	if trimmed[0] == '"' && strings.Contains(trimmed, `":`) {
		return "", true
	}
	if trimmed[0] != '{' {
		return "", false
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		// Opening brace of a multi-line JSON object or partial JSON frame.
		return "", true
	}

	// 1. Streaming delta objects: {"delta": "..."} or {"delta": {"text": "..."}}
	if delta, ok := obj["delta"]; ok {
		switch d := delta.(type) {
		case string:
			return d, true
		case map[string]any:
			if t, ok := d["text"].(string); ok {
				return t, true
			}
		}
	}
	// 2. Claude content_block / content_block_delta
	if cb, ok := obj["content_block"].(map[string]any); ok {
		if t, ok := cb["text"].(string); ok {
			return t, true
		}
	}
	// 3. Codex item.completed / item: {"item": {"type": "agent_message", "text": "..."}}
	if item, ok := obj["item"].(map[string]any); ok {
		itemType, _ := item["type"].(string)
		if itemType == "agent_message" || itemType == "message" || itemType == "" {
			if t, ok := item["text"].(string); ok {
				return t, true
			}
		}
	}
	// 4. OpenCode / Pi part.text
	if part, ok := obj["part"].(map[string]any); ok {
		if t, ok := part["text"].(string); ok {
			return t, true
		}
	}
	// 5. Claude message.content[].text
	if msg, ok := obj["message"].(map[string]any); ok {
		if parts, ok := msg["content"].([]any); ok {
			var b strings.Builder
			for _, p := range parts {
				if pm, ok := p.(map[string]any); ok {
					if t, ok := pm["text"].(string); ok {
						b.WriteString(t)
					}
				}
			}
			if b.Len() > 0 {
				return b.String(), true
			}
		}
	}
	// 6. Top-level result / text (e.g., Claude final JSON or generic text event)
	if res, ok := obj["result"].(string); ok && res != "" {
		return res, true
	}
	if txt, ok := obj["text"].(string); ok && txt != "" {
		return txt, true
	}
	return "", true
}
