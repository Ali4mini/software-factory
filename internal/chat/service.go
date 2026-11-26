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
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
	"github.com/Ali4mini/software-factory/internal/llmproxy"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/store"
)

// SandboxRunner abstracts sandboxed command execution (satisfied by *sandbox.SwitchableRunner).
type SandboxRunner interface {
	RunInSandbox(ctx context.Context, req sandbox.ExecRequest) (sandbox.ExecResult, error)
}

// TokenIssuer issues ephemeral LLM proxy tokens scoped to a chat turn.
// Satisfied by *llmproxy.Proxy.
type TokenIssuer interface {
	IssueRunToken(runID string, budget llmproxy.Budget) (token string, revoke func())
}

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
	ProxyToken       string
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
			// Do not pair cfg.Chat.Model with an unrelated role's harness when cfg.Chat.Harness is unset.
			h = defaultChatHarness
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

// ExecHarnessRunner runs harness CLIs via SandboxRunner when configured, or
// directly on the host using harness.Registry when Sandbox is nil.
type ExecHarnessRunner struct {
	Harnesses      *harness.Registry
	TokenIssuer    TokenIssuer
	Sandbox        SandboxRunner
	StateDir       string
	Project        string
	ConfigProvider func() *config.Config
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

	tmpParent := ""
	if r.Sandbox != nil && strings.TrimSpace(r.StateDir) != "" {
		tmpParent = filepath.Join(strings.TrimSpace(r.StateDir), "chat-tmp")
		if mkErr := os.MkdirAll(tmpParent, 0o755); mkErr != nil {
			return HarnessResponse{}, fmt.Errorf("create chat temp parent dir: %w", mkErr)
		}
	}
	tmpDir, err := os.MkdirTemp(tmpParent, "factory-chat-*")
	if err != nil {
		return HarnessResponse{}, fmt.Errorf("create chat temp dir: %w", err)
	}
	if r.Sandbox != nil {
		_ = os.Chmod(tmpDir, 0o755)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	promptPerm := os.FileMode(0o600)
	if r.Sandbox != nil {
		promptPerm = 0o644
	}
	promptPath := filepath.Join(tmpDir, "prompt.txt")
	if err := os.WriteFile(promptPath, []byte(req.Prompt), promptPerm); err != nil {
		return HarnessResponse{}, fmt.Errorf("write chat prompt file: %w", err)
	}

	explicitWorkDir := strings.TrimSpace(req.WorkDir)
	persistSession := explicitWorkDir != "" && r.Sandbox == nil
	workDir := explicitWorkDir
	if workDir == "" || r.Sandbox != nil {
		workDir = tmpDir
	}
	harnessSessionID := ""
	if persistSession {
		harnessSessionID = req.HarnessSessionID
	}

	proxyBase := strings.TrimRight(strings.TrimSpace(req.ProxyBaseURL), "/")
	proxyToken := strings.TrimSpace(req.ProxyToken)
	if proxyToken == "" && proxyBase != "" && r.TokenIssuer != nil {
		runID := "chat"
		if sid := strings.TrimSpace(req.SessionID); sid != "" {
			runID = "chat-" + sid
		}
		tok, revoke := r.TokenIssuer.IssueRunToken(runID, llmproxy.Budget{})
		defer revoke()
		proxyToken = tok
	}

	isHostBackend := false
	sandboxWorkDir := "/workspace"
	if r.ConfigProvider != nil {
		if cfg := r.ConfigProvider(); cfg != nil {
			isHostBackend = strings.EqualFold(strings.TrimSpace(cfg.Sandbox.EffectiveMode()), "host")
			if w := strings.TrimSpace(cfg.Sandbox.WorkDir); w != "" {
				sandboxWorkDir = w
			}
		}
	}

	execPromptPath := promptPath
	execWorkDir := workDir
	if r.Sandbox != nil && !isHostBackend {
		execWorkDir = sandboxWorkDir
		execPromptPath = path.Join(execWorkDir, "prompt.txt")
	}

	inv := harness.Invocation{
		PromptFile:      execPromptPath,
		Model:           req.Model,
		ReasoningEffort: req.ReasoningEffort,
		HarnessArgs:     sanitizeReadOnlyCmdArgs(req.HarnessArgs),
		WorkDir:         execWorkDir,
		MaxTurns:        1,
		ProxyBaseURL:    proxyBase,
		ProxyToken:      proxyToken,
		Env:             harness.WithProcessCursorAPIKey(nil),
		SessionID:       harnessSessionID,
		PersistSession:  persistSession,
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
	cmdArgs = enforceReadOnlyHarnessArgs(req.Harness, cmdArgs)
	if len(cmdArgs) == 0 {
		return HarnessResponse{}, errors.New("chat harness command is empty")
	}

	if r.Sandbox != nil {
		runID := sanitizeChatRunID(req.SessionID)
		emitter := newStreamLineEmitter(req.OnChunk)
		var onOutput func(stream string, chunk []byte)
		if emitter != nil {
			onOutput = func(stream string, chunk []byte) {
				if stream == "stdout" && len(chunk) > 0 {
					emitter.write(chunk)
				}
			}
		}
		execRes, sbErr := r.Sandbox.RunInSandbox(ctx, sandbox.ExecRequest{
			RunID:          runID,
			Project:        strings.TrimSpace(r.Project),
			WorkspaceDir:   tmpDir,
			Command:        cmdArgs,
			WorkDir:        execWorkDir,
			ExtraEnv:       harness.EnvMapToSortedSlice(extraEnv),
			DisableSigning: true,
			LLMProxyURL:    proxyBase,
			LLMProxyToken:  proxyToken,
			OnOutput:       onOutput,
		})
		if emitter != nil {
			emitter.flush()
		}
		if sbErr != nil {
			return HarnessResponse{}, fmt.Errorf("chat harness %q failed: %w: %s", req.Harness, sbErr, strings.TrimSpace(execRes.Stderr))
		}
		if execRes.ExitCode != 0 {
			return HarnessResponse{}, fmt.Errorf("chat harness %q exited with code %d: %s", req.Harness, execRes.ExitCode, strings.TrimSpace(execRes.Stderr))
		}
		parsed, parseErr := adapter.ParseOutput([]byte(execRes.Stdout), []byte(execRes.Stderr))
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

	if proxyBase != "" && proxyToken != "" {
		if extraEnv == nil {
			extraEnv = make(map[string]string, 10)
		}
		extraEnv["FACTORY_LLM_TOKEN"] = proxyToken
		extraEnv["FACTORY_LLM_PROXY_URL"] = proxyBase
		extraEnv["ANTHROPIC_BASE_URL"] = proxyBase + "/v1/anthropic"
		extraEnv["ANTHROPIC_API_KEY"] = proxyToken
		extraEnv["OPENAI_BASE_URL"] = proxyBase + "/v1/openai"
		extraEnv["OPENAI_API_KEY"] = proxyToken
		extraEnv["OPENROUTER_BASE_URL"] = proxyBase + "/v1/openrouter"
		extraEnv["OPENROUTER_API_KEY"] = proxyToken
		extraEnv["DEEPSEEK_BASE_URL"] = proxyBase + "/v1/deepseek"
		extraEnv["DEEPSEEK_API_KEY"] = proxyToken
	}

	cmd := exec.CommandContext(ctx, cmdArgs[0], cmdArgs[1:]...)
	cmd.Dir = workDir
	cmd.Env = buildSanitizedChatEnv(extraEnv)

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
	emitter := newStreamLineEmitter(req.OnChunk)
	readWG.Add(1)
	go func() {
		defer readWG.Done()
		buf := make([]byte, 4096)
		for {
			n, rErr := stdoutPipe.Read(buf)
			if n > 0 {
				stdoutBuf.Write(buf[:n])
				if emitter != nil {
					emitter.write(buf[:n])
				}
			}
			if rErr != nil {
				if emitter != nil {
					emitter.flush()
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

type streamLineEmitter struct {
	onChunk       StreamCallback
	lineBuf       bytes.Buffer
	inFactoryJSON bool
}

func newStreamLineEmitter(onChunk StreamCallback) *streamLineEmitter {
	if onChunk == nil {
		return nil
	}
	return &streamLineEmitter{onChunk: onChunk}
}

func (e *streamLineEmitter) emitLine(line string) {
	if e == nil || e.onChunk == nil || e.inFactoryJSON {
		return
	}
	var out string
	if text, isFrame := extractStreamText(line); isFrame {
		out = text
	} else {
		out = line
	}
	if out == "" {
		return
	}
	const marker = "<<<FACTORY_JSON>>>"
	if idx := strings.Index(out, marker); idx >= 0 {
		e.inFactoryJSON = true
		out = out[:idx]
		if out == "" {
			return
		}
	}
	e.onChunk(out)
}

func (e *streamLineEmitter) write(p []byte) {
	if e == nil || len(p) == 0 {
		return
	}
	e.lineBuf.Write(p)
	for {
		data := e.lineBuf.Bytes()
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			break
		}
		line := string(data[:idx+1])
		e.lineBuf.Next(idx + 1)
		e.emitLine(line)
	}
}

func (e *streamLineEmitter) flush() {
	if e == nil || e.lineBuf.Len() == 0 {
		return
	}
	e.emitLine(e.lineBuf.String())
	e.lineBuf.Reset()
}

func sanitizeChatRunID(sessionID string) string {
	trimmed := strings.TrimSpace(sessionID)
	if trimmed == "" {
		return "chat-session"
	}
	var b strings.Builder
	b.Grow(len(trimmed) + 5)
	if !strings.HasPrefix(trimmed, "chat-") {
		b.WriteString("chat-")
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	out := b.String()
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}

// ServiceDeps configures the operator chatbot Service.
type ServiceDeps struct {
	Store          *store.Store
	Config         *config.Config
	ConfigProvider func() *config.Config
	Plugins        PluginCaller
	Runner         HarnessRunner
	Sandbox        SandboxRunner
	StateDir       string
	Project        string
	ChatPlugin     string
	WorkDir        string
	ProxyBaseURL   string
	TokenIssuer    TokenIssuer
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
	tokenIssuer  TokenIssuer
	logger       *slog.Logger
}

// NewService constructs a chat Service.
func NewService(deps ServiceDeps) *Service {
	runner := deps.Runner
	if runner == nil {
		cfgProvider := deps.ConfigProvider
		if cfgProvider == nil && deps.Config != nil {
			staticCfg := deps.Config
			cfgProvider = func() *config.Config { return staticCfg }
		}
		runner = &ExecHarnessRunner{
			Harnesses:      harness.NewDefaultRegistry(),
			TokenIssuer:    deps.TokenIssuer,
			Sandbox:        deps.Sandbox,
			StateDir:       deps.StateDir,
			Project:        deps.Project,
			ConfigProvider: cfgProvider,
		}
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
		tokenIssuer:  deps.TokenIssuer,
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

	var proxyToken string
	if s.proxyBaseURL != "" && s.tokenIssuer != nil {
		tok, revoke := s.tokenIssuer.IssueRunToken("chat-"+sess.ID, llmproxy.Budget{})
		defer revoke()
		proxyToken = tok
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
		ProxyToken:       proxyToken,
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

func enforceReadOnlyHarnessArgs(harnessName string, args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args)+2)
	switch strings.TrimSpace(harnessName) {
	case "claude-code":
		for i := 0; i < len(args); i++ {
			trimmed := strings.TrimSpace(args[i])
			if trimmed == "--tools" {
				if i+1 < len(args) {
					i++
				}
				continue
			}
			if strings.HasPrefix(trimmed, "--tools=") {
				continue
			}
			out = append(out, args[i])
		}
		out = append(out, "--tools", "")
	case "codex":
		for i := 0; i < len(args); i++ {
			trimmed := strings.TrimSpace(args[i])
			if trimmed == "--sandbox" || trimmed == "-s" {
				if i+1 < len(args) {
					i++
				}
				continue
			}
			if strings.HasPrefix(trimmed, "--sandbox=") {
				continue
			}
			out = append(out, args[i])
		}
		if len(out) > 0 && out[len(out)-1] == "-" {
			out = append(out[:len(out)-1], "--sandbox", "read-only", "-")
		} else {
			out = append(out, "--sandbox", "read-only")
		}
	default:
		out = append(out, args...)
	}
	return out
}

var safeChatEnvVars = []string{
	"PATH",
	"LANG",
	"LC_ALL",
	"LC_CTYPE",
	"TERM",
	"TMPDIR",
	"HOME",
	"USER",
	"LOGNAME",
	"SHELL",
	"XDG_CONFIG_HOME",
	"XDG_CACHE_HOME",
	"XDG_DATA_HOME",
	"SSL_CERT_FILE",
	"SSL_CERT_DIR",
	"NODE_EXTRA_CA_CERTS",
	"CLAUDE_CONFIG_DIR",
	"CODEX_HOME",
}

func buildSanitizedChatEnv(extraEnv map[string]string) []string {
	base := make([]string, 0, len(safeChatEnvVars))
	for _, key := range safeChatEnvVars {
		if val, ok := os.LookupEnv(key); ok && val != "" {
			base = append(base, key+"="+val)
		}
	}
	if len(extraEnv) == 0 {
		return base
	}
	return mergeEnv(base, harness.EnvMapToSortedSlice(extraEnv))
}

func mergeEnv(base, overrides []string) []string {
	if len(overrides) == 0 {
		return append([]string(nil), base...)
	}
	index := make(map[string]int, len(base)+len(overrides))
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if idx, exists := index[k]; exists {
			out[idx] = kv
		} else {
			index[k] = len(out)
			out = append(out, kv)
		}
	}
	for _, kv := range overrides {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if idx, exists := index[k]; exists {
			out[idx] = kv
		} else {
			index[k] = len(out)
			out = append(out, kv)
		}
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
