package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/Ali4mini/software-factory/internal/api"
	"github.com/Ali4mini/software-factory/internal/chat"
	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/ghauth"
	"github.com/Ali4mini/software-factory/internal/gitsign"
	"github.com/Ali4mini/software-factory/internal/harness"
	"github.com/Ali4mini/software-factory/internal/hermes"
	"github.com/Ali4mini/software-factory/internal/livelog"
	"github.com/Ali4mini/software-factory/internal/llmproxy"
	"github.com/Ali4mini/software-factory/internal/mcpbridge"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/ports"
	"github.com/Ali4mini/software-factory/internal/preemption"
	"github.com/Ali4mini/software-factory/internal/queue"
	"github.com/Ali4mini/software-factory/internal/retro"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/statemachine"
	"github.com/Ali4mini/software-factory/internal/store"
)

// Version is overridden at build time via -ldflags "-X main.Version=<version>".
var Version = "dev"

const (
	defaultAPIURL         = "http://127.0.0.1:8080"
	defaultStateDir       = "/data"
	defaultPluginsDir     = "/usr/local/bin"
	defaultBindAddr       = ":8080"
	defaultLLMProxyListen = "127.0.0.1:8082"
	defaultPollInterval   = 20 * time.Second
	pluginStartTimeout    = 30 * time.Second
	httpShutdownTimeout   = 10 * time.Second
)

func main() {
	os.Exit(runCLI(os.Args[1:], os.Stdout, os.Stderr))
}

func runCLI(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}

	var err error
	switch args[0] {
	case "version", "-v", "--version":
		_, _ = fmt.Fprintf(stdout, "factory %s\n", Version)
		return 0
	case "serve":
		err = runServe(args[1:], stderr)
	case "submit":
		err = runSubmit(args[1:], stdout, stderr)
	case "status":
		err = runStatus(args[1:], stdout, stderr)
	case "watch":
		err = runWatch(args[1:], stdout, stderr)
	case "doctor":
		err = runDoctor(args[1:], stdout, stderr)
	case "plugin":
		err = runPlugin(args[1:], stdout, stderr)
	case "retro":
		err = runRetro(args[1:], stdout, stderr)
	case "bench":
		err = runBench(args[1:], stdout, stderr)
	case "stamp":
		err = runStamp(args[1:], stdout, stderr)
	case "onboard":
		err = runOnboard(args[1:], stdout, stderr)
	case "backup":
		err = runBackup(args[1:], stdout, stderr)
	case "restore":
		err = runRestore(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		printUsage(stdout)
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "unknown subcommand %q\n\n", args[0])
		printUsage(stderr)
		return 2
	}

	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "Usage: factory <command> [flags]")
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintln(w, "Commands:")
	_, _ = fmt.Fprintln(w, "  serve    Start the factory core daemon, plugins, poller, scheduler, and HTTP API")
	_, _ = fmt.Fprintln(w, "  submit   Create a backing GitHub issue and enqueue a factory run")
	_, _ = fmt.Fprintln(w, "  status   Show factory runs or details for a specific run ID")
	_, _ = fmt.Fprintln(w, "  watch    Stream live SSE events for a run until completion")
	_, _ = fmt.Fprintln(w, "  doctor   Verify Hermes permissions, branch protection, and checkout isolation")
	_, _ = fmt.Fprintln(w, "  plugin   Install, update, and test external plugins in factory.lock")
	_, _ = fmt.Fprintln(w, "  retro    Trigger or inspect scheduled retrospective analysis and PRs")
	_, _ = fmt.Fprintln(w, "  bench    Replay historical runs offline to benchmark candidate models per role")
	_, _ = fmt.Fprintln(w, "  stamp    Generate a per-project factory.yaml, docker-compose.yml, and README")
	_, _ = fmt.Fprintln(w, "  onboard  Automate end-to-end project onboarding (detect repo, labels, stamp, .env, logins, doctor)")
	_, _ = fmt.Fprintln(w, "  backup   Snapshot factory.yaml, compose, .devcontainer, state/factory.db, and state/artifacts (never .env or workspaces)")
	_, _ = fmt.Fprintln(w, "  restore  Restore a factory snapshot into a clean directory")
	_, _ = fmt.Fprintln(w, "  version  Print the factory binary version")
}

func runServe(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)

	configPath := fs.String("config", envOrDefault("FACTORY_CONFIG", ""), "path to factory.yaml")
	stateDir := fs.String("state-dir", envOrDefault("FACTORY_STATE_DIR", defaultStateDir), "state directory for SQLite DB, workspaces, and artifacts")
	pluginsDir := fs.String("plugins-dir", envOrDefault("FACTORY_PLUGINS_DIR", defaultPluginsDir), "directory containing built-in factory-plugin-* binaries")
	bindAddr := fs.String("bind", envOrDefault("FACTORY_BIND_ADDR", defaultBindAddr), "HTTP listen address")
	concurrency := fs.Int("concurrency", 0, "maximum number of concurrent runs (0 uses factory.yaml concurrency.agent_slots)")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*configPath) == "" {
		return errors.New("--config is required")
	}
	concurrencyExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "concurrency" {
			concurrencyExplicit = true
		}
	})
	if concurrencyExplicit && *concurrency < 1 {
		return fmt.Errorf("--concurrency must be >= 1, got %d", *concurrency)
	}

	logger := slog.New(slog.NewTextHandler(stderr, nil))

	cfg, err := config.Load(*configPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	if configUsesHarness(cfg, "antigravity") {
		if chk := hermes.CheckAntigravityAuth(cfg.Sandbox.OAuthMountPath); !chk.Passed {
			logger.Warn("antigravity preflight check failed", "check", chk.Name, "detail", chk.Detail)
		}
	}
	if configUsesHarness(cfg, "cursor") {
		reportCursorPreflight(logger, cfg)
	}

	preflightCtx, preflightCancel := context.WithTimeout(context.Background(), 5*time.Second)
	preflightErr := preflightServePort(preflightCtx, servePortProber(), *bindAddr, os.Getenv("FACTORY_HOST_BIND_ADDR"), cfg.Project.Name)
	preflightCancel()
	if preflightErr != nil {
		return preflightErr
	}

	if err := gitsign.ValidateStartup(cfg.Git.Signing, os.LookupEnv); err != nil {
		return fmt.Errorf("git commit signing preflight failed: %w", err)
	}

	lockPath := filepath.Join(filepath.Dir(*configPath), "factory.lock")
	var lockfile *config.Lockfile
	if lf, lfErr := config.LoadLock(lockPath); lfErr == nil {
		lockfile = lf
	} else if !errors.Is(lfErr, os.ErrNotExist) {
		return fmt.Errorf("load lockfile %s: %w", lockPath, lfErr)
	}

	rawOperatorsJSON := os.Getenv("FACTORY_OPERATORS_JSON")
	if _, err := api.ParseOperatorsJSON(rawOperatorsJSON); err != nil {
		return fmt.Errorf("parse FACTORY_OPERATORS_JSON: %w", err)
	}

	workspacesDir := filepath.Join(*stateDir, "workspaces")
	artifactsDir := filepath.Join(*stateDir, "artifacts")
	bridgesDir := filepath.Join(*stateDir, "bridges")
	for _, dir := range []string{*stateDir, workspacesDir, artifactsDir, bridgesDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create state directory %s: %w", dir, err)
		}
	}

	dbPath := filepath.Join(*stateDir, "factory.db")
	st, err := store.Open(dbPath)
	if err != nil {
		return fmt.Errorf("open store %s: %w", dbPath, err)
	}
	defer func() {
		if closeErr := st.Close(); closeErr != nil {
			logger.Warn("failed to close store cleanly", "error", closeErr)
		}
	}()

	sandboxMode := cfg.Sandbox.EffectiveMode()
	needsDocker := sandboxMode != "host" || (lockfile != nil && len(lockfile.Plugins) > 0)

	var dockerCli sandbox.DockerAPI
	dockerCli, dockerErr := sandbox.NewDockerClient()
	if dockerErr != nil {
		if needsDocker {
			return fmt.Errorf("initialize docker client: %w", dockerErr)
		}
		dockerCli = nil
	}

	host := pluginhost.NewHost().WithLogger(logger)
	if dockerCli != nil {
		if pluginDocker, ok := dockerCli.(pluginhost.PluginDockerAPI); ok {
			host.SetDockerClient(pluginDocker)
		} else {
			pluginDockerCli, pdErr := pluginhost.NewPluginDockerClient()
			if pdErr != nil {
				return fmt.Errorf("initialize plugin docker client: %w", pdErr)
			}
			host.SetDockerClient(pluginDockerCli)
		}
	}

	ghEnv := []string{
		"FACTORY_GITHUB_REPO=" + cfg.Project.Repo,
	}
	if apiURL := strings.TrimSpace(os.Getenv("FACTORY_GITHUB_API_URL")); apiURL != "" {
		ghEnv = append(ghEnv, "FACTORY_GITHUB_API_URL="+apiURL)
	}
	if botLogin := strings.TrimSpace(os.Getenv("FACTORY_GITHUB_BOT_LOGIN")); botLogin != "" {
		ghEnv = append(ghEnv, "FACTORY_GITHUB_BOT_LOGIN="+botLogin)
	}
	for _, key := range []string{"GH_CONFIG_DIR", "GH_TOKEN", "GITHUB_TOKEN", "XDG_CONFIG_HOME", "HOME"} {
		if val := strings.TrimSpace(os.Getenv(key)); val != "" {
			ghEnv = append(ghEnv, key+"="+val)
		}
	}
	ghToken := ghauth.ResolveToken()

	builtinPlugins := []struct {
		name   string
		binary string
		env    []string
	}{
		{name: "github", binary: "factory-plugin-github", env: ghEnv},
		{name: "planner", binary: "factory-plugin-planner"},
		{name: "coder", binary: "factory-plugin-coder"},
		{name: "reviewer", binary: "factory-plugin-reviewer"},
		{name: "release", binary: "factory-plugin-release"},
	}
	if cfg.Retro.Enabled && isBuiltinRetroPlugin(cfg.Retro.Plugin) {
		builtinPlugins = append(builtinPlugins, struct {
			name   string
			binary string
			env    []string
		}{name: "retro", binary: "factory-plugin-retro"})
	}
	if cfg.Chat.Enabled && isBuiltinChatPlugin(cfg.Chat.Plugin) {
		builtinPlugins = append(builtinPlugins, struct {
			name   string
			binary string
			env    []string
		}{name: "chat", binary: "factory-plugin-chat"})
	}
	for _, bp := range builtinPlugins {
		host.RegisterBuiltin(bp.name, filepath.Join(*pluginsDir, bp.binary), bp.env)
	}

	if err := registerLockedPlugins(host, lockfile, filepath.Dir(*configPath), os.LookupEnv, os.Getenv("FACTORY_PLUGIN_EGRESS_NETWORK")); err != nil {
		return fmt.Errorf("register external plugins: %w", err)
	}

	startCtx, startCancel := context.WithTimeout(context.Background(), pluginStartTimeout)
	err = host.Start(startCtx)
	startCancel()
	if err != nil {
		return fmt.Errorf("start plugins: %w", err)
	}
	defer func() {
		if closeErr := host.Close(); closeErr != nil {
			logger.Warn("failed to close plugin host cleanly", "error", closeErr)
		}
	}()

	hostRunner := sandbox.NewHostRunner(cfg.Sandbox, workspacesDir).
		WithProject(cfg.Project.Name)
	var containerRunner *sandbox.Runner
	if dockerCli != nil {
		containerRunner = sandbox.NewRunner(dockerCli, cfg.Sandbox, workspacesDir).
			WithProject(cfg.Project.Name).
			WithStateDirs(*stateDir, os.Getenv("FACTORY_HOST_STATE_DIR")).
			WithGitSigning(cfg.Git.Signing)
	}
	if sandboxMode == "host" {
		logger.Warn("using host-worktree sandbox mode (no container isolation)",
			"project", cfg.Project.Name,
			"workspaces_dir", workspacesDir,
		)
	}
	sbRunner := sandbox.NewSwitchableRunner(cfg.Sandbox, hostRunner, containerRunner)

	initialConcurrency, err := resolveInitialConcurrency(cfg, *concurrency, concurrencyExplicit)
	if err != nil {
		return err
	}
	verifyGate := statemachine.NewVerifyGate(cfg.Concurrency.VerifySlots)

	bridge := mcpbridge.NewBridge(host).WithBaseDir(bridgesDir).WithEventLogger(func(eventType string, payload any) {
		ev, ok := payload.(mcpbridge.ToolCalledEvent)
		if !ok {
			return
		}
		if _, recErr := st.RecordToolCall(context.Background(), store.ToolCall{
			RunID:         ev.RunID,
			Plugin:        ev.Plugin,
			Tool:          ev.Tool,
			Status:        ev.Status,
			Error:         ev.Error,
			ArgumentsJSON: ev.ArgumentsJSON,
			ResultPreview: ev.ResultPreview,
			DurationMS:    ev.DurationMS,
			CreatedAt:     time.Now().UTC(),
		}); recErr != nil && logger != nil {
			logger.Warn("failed to record tool call", "run_id", ev.RunID, "plugin", ev.Plugin, "tool", ev.Tool, "error", recErr)
		}
		rawPayload, _ := json.Marshal(ev)
		if _, appErr := st.AppendEvent(context.Background(), store.Event{
			RunID:       ev.RunID,
			EventType:   eventType,
			ActorType:   "plugin",
			ActorID:     ev.Plugin,
			PayloadJSON: string(rawPayload),
			CreatedAt:   time.Now().UTC(),
		}); appErr != nil && logger != nil {
			logger.Warn("failed to append tool_called event", "run_id", ev.RunID, "plugin", ev.Plugin, "tool", ev.Tool, "error", appErr)
		}
	})
	toolBinaryPath := resolveToolBinaryPath(*pluginsDir, os.Getenv("FACTORY_TOOL_BINARY"))
	if sandboxMode == "host" {
		bridge.WithHostMode(toolBinaryPath)
	}

	llmProxy, llmProxyURL, llmProxyLoop, err := setupLLMProxy(os.Getenv, logger)
	if err != nil {
		return fmt.Errorf("initialize llm proxy: %w", err)
	}
	if llmProxy != nil {
		llmProxy.WithRequestLogger(func(entry llmproxy.RequestLog) {
			if _, recErr := st.RecordLLMRequest(context.Background(), store.LLMRequest{
				RunID:               entry.RunID,
				Provider:            entry.Provider,
				Model:               entry.Model,
				Path:                entry.Path,
				StatusCode:          entry.StatusCode,
				TokensIn:            entry.TokensIn,
				TokensOut:           entry.TokensOut,
				CacheReadTokens:     entry.CacheReadTokens,
				CacheCreationTokens: entry.CacheCreationTokens,
				CacheHit:            entry.CacheHit,
				EstimatedCostUSD:    entry.EstimatedCostUSD,
				DurationMS:          entry.DurationMS,
				Error:               entry.Error,
				CreatedAt:           entry.CreatedAt,
			}); recErr != nil && logger != nil {
				logger.Warn("failed to record llm request", "run_id", entry.RunID, "provider", entry.Provider, "error", recErr)
			}
			if entry.StatusCode >= 400 || entry.Error != "" {
				eventType := "llm_request_error"
				if entry.StatusCode == http.StatusTooManyRequests {
					if entry.Error == "budget exceeded" {
						eventType = "llm_budget_exceeded"
					} else {
						eventType = "llm_rate_limited"
					}
				}
				rawPayload, _ := json.Marshal(entry)
				if _, appErr := st.AppendEvent(context.Background(), store.Event{
					RunID:       entry.RunID,
					EventType:   eventType,
					ActorType:   "system",
					ActorID:     "llmproxy",
					PayloadJSON: string(rawPayload),
					CreatedAt:   entry.CreatedAt,
				}); appErr != nil && logger != nil {
					logger.Warn("failed to append llm error event", "run_id", entry.RunID, "event_type", eventType, "error", appErr)
				}
			}
		})
	}
	if llmProxyLoop != nil {
		// Ensure listener is closed if initialization fails before serveLifecycleAll starts background loops.
		proxyLoopStarted := false
		proxyCtx, proxyCancel := context.WithCancel(context.Background())
		defer func() {
			if !proxyLoopStarted {
				proxyCancel()
				llmProxyLoop(proxyCtx)
			}
		}()
		origLoop := llmProxyLoop
		llmProxyLoop = func(ctx context.Context) {
			proxyLoopStarted = true
			origLoop(ctx)
		}
	}

	liveHub := livelog.NewHub()

	engine := statemachine.NewEngine(statemachine.EngineDeps{
		Config:         cfg,
		Store:          st,
		Sandbox:        sbRunner,
		Plugins:        host,
		Harnesses:      harness.NewDefaultRegistry(),
		ArtifactDir:    artifactsDir,
		GitHubToken:    ghToken,
		GitHubPlugin:   "github",
		MCPBridge:      bridge,
		ToolBinaryPath: toolBinaryPath,
		LLMProxy:       llmProxy,
		LLMProxyURL:    llmProxyURL,
		VerifyGate:     verifyGate,
		LiveLogs:       liveHub,
		Logger:         logger,
	})

	scheduler := queue.NewScheduler(st, engine, queue.Config{
		Concurrency:   initialConcurrency,
		Logger:        logger,
		OrphanSweeper: sbRunner,
		Project:       cfg.Project.Name,
	})
	preemptMonitor := preemption.NewMonitor(cfg.Preemption, nil)
	scheduler.AttachPreemptionMonitor(preemptMonitor)

	knobReg := api.NewDefaultKnobRegistry(cfg, initialConcurrency)
	recoverCtx, recoverCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := scheduler.RecoverOnStartup(recoverCtx); err != nil {
		logger.Warn("startup recovery encountered errors", "error", err)
	}
	if !concurrencyExplicit {
		if knob, kErr := st.GetKnob(recoverCtx, api.KnobConcurrency); kErr == nil {
			if n, vErr := knobReg.ValidateKnob(api.KnobConcurrency, json.Number(strings.TrimSpace(knob.Value))); vErr == nil {
				scheduler.SetConcurrency(n)
			}
		}
	}
	if knob, kErr := st.GetKnob(recoverCtx, api.KnobVerifyConcurrency); kErr == nil {
		if n, vErr := knobReg.ValidateKnob(api.KnobVerifyConcurrency, json.Number(strings.TrimSpace(knob.Value))); vErr == nil {
			verifyGate.SetLimit(n)
		}
	}
	recoverCancel()

	retroExec := retro.NewExecutor(retro.ExecutorDeps{
		Store:        st,
		Config:       cfg,
		Host:         host,
		Sandbox:      sbRunner,
		Harnesses:    harness.NewDefaultRegistry(),
		ArtifactDir:  artifactsDir,
		GitHubToken:  ghToken,
		GitHubPlugin: "github",
		Logger:       logger,
	})
	retroSched, err := retro.NewScheduler(retro.SchedulerConfig{
		Config:   cfg.Retro,
		Runner:   retroExec,
		Store:    st,
		Admitter: preemptMonitor,
		Logger:   logger,
	})
	if err != nil {
		return fmt.Errorf("initialize retro scheduler: %w", err)
	}

	sandboxMgr := &api.DefaultSandboxManager{
		Config:          cfg,
		DevcontainerDir: filepath.Join(filepath.Dir(*configPath), cfg.Sandbox.DevcontainerDir),
	}

	poller := &githubPoller{
		cfg:          cfg,
		store:        st,
		plugins:      host,
		resumer:      engine,
		scheduler:    scheduler,
		githubPlugin: "github",
		botLogin:     strings.TrimSpace(os.Getenv("FACTORY_GITHUB_BOT_LOGIN")),
		interval:     resolvePollInterval(cfg),
		logger:       logger,
	}

	var chatCfgMu sync.RWMutex
	currentChatCfg := cfg
	var chatSvc api.ChatService
	if cfg.Chat.Enabled {
		var tokenIssuer chat.TokenIssuer
		if llmProxy != nil {
			tokenIssuer = llmProxy
		}
		chatSvc = chat.NewService(chat.ServiceDeps{
			Store:  st,
			Config: cfg,
			ConfigProvider: func() *config.Config {
				chatCfgMu.RLock()
				defer chatCfgMu.RUnlock()
				return currentChatCfg
			},
			Plugins:      host,
			Sandbox:      sbRunner,
			StateDir:     *stateDir,
			Project:      cfg.Project.Name,
			ProxyBaseURL: llmProxyURL,
			TokenIssuer:  tokenIssuer,
			Logger:       logger,
		})
	}

	apiSrv := api.NewServer(api.ServerDeps{
		Config:             cfg,
		ConfigPath:         *configPath,
		Lockfile:           lockfile,
		ArtifactsDir:       artifactsDir,
		Store:              st,
		Scheduler:          scheduler,
		VerifyGate:         verifyGate,
		Preemption:         preemptMonitor,
		LiveLogs:           liveHub,
		Plugins:            host,
		Chat:               chatSvc,
		RetroRunner:        retroExec,
		SandboxChecker:     sandboxMgr,
		SandboxBuilder:     sandboxMgr,
		GitHubPlugin:       "github",
		OperatorsJSON:      rawOperatorsJSON,
		DefaultConcurrency: initialConcurrency,
		Ports:              api.ResolveRuntimePorts(os.Getenv, *bindAddr),
		OnConfigUpdated: func(updated *config.Config) {
			engine.SetConfig(updated)
			sbRunner.SetConfig(updated.Sandbox)
			bridge.SetHostMode(updated.Sandbox.EffectiveMode() == "host", toolBinaryPath)
			preemptMonitor.SetConfig(updated.Preemption)
			retroExec.SetConfig(updated)
			poller.SetConfig(updated)
			chatCfgMu.Lock()
			currentChatCfg = updated
			chatCfgMu.Unlock()
		},
		Version: Version,
		Logger:  logger,
	})

	httpSrv := &http.Server{
		Addr:              *bindAddr,
		Handler:           apiSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	sigCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()

	logger.Info("factory core serving HTTP API",
		"project", cfg.Project.Name,
		"repo", cfg.Project.Repo,
		"bind", *bindAddr,
		"poll_interval", poller.interval.String(),
		"retro_enabled", cfg.Retro.Enabled,
		"version", Version,
	)

	backgroundLoops := []func(context.Context){poller.Run, retroSched.Start}
	if llmProxyLoop != nil {
		backgroundLoops = append(backgroundLoops, llmProxyLoop)
	}

	return serveLifecycleAll(sigCtx, httpSrv, scheduler.Start, backgroundLoops, logger)
}

// servePortProber creates the port prober used by `factory serve` startup preflight. Overridable in tests.
var servePortProber = func() *ports.Prober {
	return ports.DefaultProber()
}

func preflightServePort(ctx context.Context, prober *ports.Prober, bindAddr, hostBindAddr, projectName string) error {
	if prober == nil {
		prober = ports.DefaultProber()
	}

	if hostBind := strings.TrimSpace(hostBindAddr); hostBind != "" {
		host, port, err := ports.ParseHostPort(hostBind, ports.DefaultHost, ports.DefaultCorePort)
		if err != nil {
			return fmt.Errorf("invalid FACTORY_HOST_BIND_ADDR %q: %w", hostBind, err)
		}
		// In container mode, inspect Docker published ports only; never fall back to
		// container-namespace net.Listen against a host/VPN IP when Docker is unavailable.
		res := prober.CheckDockerPortAvailable(ctx, host, port, projectName)
		if !res.Available {
			return fmt.Errorf("%w: %s", ports.ErrPortConflict, res.Detail)
		}
		// Inside a container, bindAddr is container-local (e.g. :8080); only verify local bindability.
		if isEphemeralBindAddr(bindAddr) {
			return nil
		}
		localHost, localPort, err := ports.ParseHostPort(bindAddr, ports.DefaultHost, ports.DefaultCorePort)
		if err != nil {
			return fmt.Errorf("invalid --bind address %q: %w", bindAddr, err)
		}
		localProber := &ports.Prober{ListenCheck: prober.ListenCheck}
		localRes := localProber.CheckPortAvailable(ctx, localHost, localPort, projectName)
		if !localRes.Available {
			return fmt.Errorf("%w: %s", ports.ErrPortConflict, localRes.Detail)
		}
		return nil
	}

	if isEphemeralBindAddr(bindAddr) {
		return nil
	}
	host, port, err := ports.ParseHostPort(bindAddr, ports.DefaultHost, ports.DefaultCorePort)
	if err != nil {
		return fmt.Errorf("invalid --bind address %q: %w", bindAddr, err)
	}
	res := prober.CheckPortAvailable(ctx, host, port, projectName)
	if !res.Available {
		return fmt.Errorf("%w: %s", ports.ErrPortConflict, res.Detail)
	}
	return nil
}

func isEphemeralBindAddr(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	if _, portStr, err := net.SplitHostPort(trimmed); err == nil {
		return strings.TrimSpace(portStr) == "0"
	}
	return trimmed == "0"
}

func resolveInitialConcurrency(cfg *config.Config, cliConcurrency int, cliExplicit bool) (int, error) {
	maxSlots := 32
	agentDefault := 1
	if cfg != nil {
		if cfg.Concurrency.MaxSlots > 0 {
			maxSlots = cfg.Concurrency.MaxSlots
		}
		if cfg.Concurrency.AgentSlots > 0 {
			agentDefault = cfg.Concurrency.AgentSlots
		}
	}
	if cliExplicit {
		if cliConcurrency < 1 || cliConcurrency > maxSlots {
			return 0, fmt.Errorf("--concurrency must be between 1 and %d, got %d", maxSlots, cliConcurrency)
		}
		return cliConcurrency, nil
	}
	if agentDefault < 1 {
		agentDefault = 1
	}
	if agentDefault > maxSlots {
		agentDefault = maxSlots
	}
	return agentDefault, nil
}

func registerLockedPlugins(
	host *pluginhost.Host,
	lockfile *config.Lockfile,
	configDir string,
	lookupEnv func(string) (string, bool),
	egressNetwork string,
) error {
	if lockfile == nil || len(lockfile.Plugins) == 0 {
		return nil
	}
	egressNetwork = strings.TrimSpace(egressNetwork)
	if egressNetwork != "" {
		host.SetEgressNetwork(egressNetwork)
	}
	for _, lp := range lockfile.Plugins {
		resolvedSecrets := make(map[string]string, len(lp.GrantedPermissions.Secrets))
		for _, rawName := range lp.GrantedPermissions.Secrets {
			key := strings.TrimSpace(rawName)
			if key == "" {
				continue
			}
			if val, ok := lookupEnv(key); ok {
				resolvedSecrets[key] = val
			}
		}

		opts := pluginhost.ExternalPluginOptions{
			ResolvedSecrets: resolvedSecrets,
			EgressNetwork:   egressNetwork,
		}
		if rawManifest := loadLocalPluginManifest(configDir, lp); len(rawManifest) > 0 {
			opts.RawManifest = rawManifest
		}
		if err := host.RegisterExternalWithOptions(lp, opts); err != nil {
			return fmt.Errorf("plugin %q: %w", lp.Name, err)
		}
	}
	return nil
}

func loadLocalPluginManifest(configDir string, lp config.LockedPlugin) []byte {
	var candidates []string
	if strings.TrimSpace(configDir) != "" && strings.TrimSpace(lp.Name) != "" {
		candidates = append(candidates, filepath.Join(configDir, ".factory", "plugins", lp.Name, "plugin.yaml"))
	}
	if src := strings.TrimSpace(lp.Source); src != "" && !strings.Contains(src, "://") {
		srcDir := src
		if !filepath.IsAbs(srcDir) && strings.TrimSpace(configDir) != "" {
			srcDir = filepath.Join(configDir, srcDir)
		}
		candidates = append(candidates, filepath.Join(srcDir, "plugin.yaml"))
	}
	for _, path := range candidates {
		if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 {
			return raw
		}
	}
	return nil
}

func resolveToolBinaryPath(pluginsDir, envOverride string) string {
	if trimmed := strings.TrimSpace(envOverride); trimmed != "" {
		return trimmed
	}
	candidates := []string{
		filepath.Join(strings.TrimSpace(pluginsDir), "factory-tool"),
		"/usr/local/bin/factory-tool",
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

func setupLLMProxy(getenv func(string) string, logger *slog.Logger) (*llmproxy.Proxy, string, func(context.Context), error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	providers := buildLLMProxyProviders(getenv)
	listenOverride := strings.TrimSpace(getenv("FACTORY_LLM_PROXY_LISTEN"))
	if len(providers) == 0 && listenOverride == "" {
		return nil, "", nil, nil
	}

	listenAddr := listenOverride
	if listenAddr == "" {
		listenAddr = defaultLLMProxyListen
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, "", nil, fmt.Errorf("listen %s: %w", listenAddr, err)
	}

	advertiseURL := strings.TrimRight(strings.TrimSpace(getenv("FACTORY_LLM_PROXY_ADVERTISE_URL")), "/")
	if advertiseURL == "" {
		advertiseURL = "http://" + ln.Addr().String()
	}

	proxy := llmproxy.NewProxy(providers)
	srv := &http.Server{
		Handler:           proxy.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	loop := func(ctx context.Context) {
		errCh := make(chan error, 1)
		go func() {
			if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				errCh <- serveErr
			}
			close(errCh)
		}()

		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), httpShutdownTimeout)
			if sErr := srv.Shutdown(shutdownCtx); sErr != nil && logger != nil {
				logger.Warn("llm proxy shutdown error", "error", sErr)
			}
			cancel()
		case serveErr := <-errCh:
			if serveErr != nil && logger != nil {
				logger.Error("llm proxy exited with error", "error", serveErr)
			}
		}
		<-errCh
	}

	if logger != nil {
		logger.Info("llm proxy initialized",
			"listen", ln.Addr().String(),
			"advertise_url", advertiseURL,
			"providers", len(providers),
		)
	}
	return proxy, advertiseURL, loop, nil
}

func buildLLMProxyProviders(getenv func(string) string) map[string]llmproxy.ProviderConfig {
	providers := make(map[string]llmproxy.ProviderConfig)
	addIfSet := func(name, keyEnv, baseURLEnv, defaultBaseURL string, extraHeaders map[string]string) {
		apiKey := strings.TrimSpace(getenv(keyEnv))
		if apiKey == "" {
			return
		}
		baseURL := strings.TrimSpace(getenv(baseURLEnv))
		if baseURL == "" {
			baseURL = defaultBaseURL
		}
		providers[name] = llmproxy.ProviderConfig{
			BaseURL:      baseURL,
			APIKey:       apiKey,
			ExtraHeaders: extraHeaders,
		}
	}

	addIfSet("anthropic", "ANTHROPIC_API_KEY", "FACTORY_LLM_ANTHROPIC_BASE_URL", "https://api.anthropic.com", map[string]string{
		"anthropic-version": "2023-06-01",
	})
	addIfSet("openai", "OPENAI_API_KEY", "FACTORY_LLM_OPENAI_BASE_URL", "https://api.openai.com/v1", nil)
	addIfSet("openrouter", "OPENROUTER_API_KEY", "FACTORY_LLM_OPENROUTER_BASE_URL", "https://openrouter.ai/api/v1", nil)
	addIfSet("deepseek", "DEEPSEEK_API_KEY", "FACTORY_LLM_DEEPSEEK_BASE_URL", "https://api.deepseek.com", nil)
	return providers
}

func isBuiltinRetroPlugin(configured string) bool {
	trimmed := strings.TrimSpace(configured)
	trimmed = strings.TrimPrefix(trimmed, "builtin://")
	trimmed = strings.TrimPrefix(trimmed, "builtin/")
	return trimmed == "" || trimmed == "retro"
}

func isBuiltinChatPlugin(configured string) bool {
	trimmed := strings.TrimSpace(configured)
	trimmed = strings.TrimPrefix(trimmed, "builtin://")
	trimmed = strings.TrimPrefix(trimmed, "builtin/")
	return trimmed == "" || trimmed == "chat"
}

func serveLifecycle(
	ctx context.Context,
	httpSrv *http.Server,
	startScheduler func(context.Context) error,
	runPoller func(context.Context),
	logger *slog.Logger,
) error {
	return serveLifecycleAll(ctx, httpSrv, startScheduler, []func(context.Context){runPoller}, logger)
}

func serveLifecycleAll(
	ctx context.Context,
	httpSrv *http.Server,
	startScheduler func(context.Context) error,
	backgroundLoops []func(context.Context),
	logger *slog.Logger,
) error {
	if logger == nil {
		logger = slog.Default()
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	var wg sync.WaitGroup
	wg.Add(1 + len(backgroundLoops))

	schedErrCh := make(chan error, 1)
	go func() {
		defer wg.Done()
		if err := startScheduler(runCtx); err != nil {
			logger.Error("scheduler exited with error", "error", err)
			schedErrCh <- err
			cancelRun()
		}
	}()

	for _, loop := range backgroundLoops {
		fn := loop
		go func() {
			defer wg.Done()
			if fn != nil {
				fn(runCtx)
			}
		}()
	}

	httpErrCh := make(chan error, 1)
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			httpErrCh <- err
		}
		close(httpErrCh)
	}()

	var serveErr error
	select {
	case err := <-httpErrCh:
		if err != nil {
			serveErr = fmt.Errorf("http server: %w", err)
		}
	case <-runCtx.Done():
	}

	logger.Info("shutting down factory core")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), httpShutdownTimeout)
	if err := httpSrv.Shutdown(shutdownCtx); err != nil && serveErr == nil {
		logger.Warn("http server shutdown error", "error", err)
	}
	shutdownCancel()

	// Wait for ListenAndServe goroutine to exit and ensure any concurrent bind/listen error is never swallowed.
	if err := <-httpErrCh; err != nil && serveErr == nil {
		serveErr = fmt.Errorf("http server: %w", err)
	}

	cancelRun()
	wg.Wait()

	if serveErr == nil {
		select {
		case err := <-schedErrCh:
			if err != nil {
				serveErr = fmt.Errorf("scheduler: %w", err)
			}
		default:
		}
	}

	return serveErr
}

// --- Outbound GitHub ETag poller ---

type pollCaller interface {
	Call(ctx context.Context, pluginName, method string, params, out any) error
}

type waitingHumanResumer interface {
	ResumeWaitingHuman(ctx context.Context, runID, answer, actorID string) error
}

type runEnqueuer interface {
	Enqueue(ctx context.Context, runID string) error
}

type githubPollConfig struct {
	Repo          string `json:"repo"`
	TriggerLabel  string `json:"trigger_label"`
	WaitingLabel  string `json:"waiting_label"`
	WaitingIssues []int  `json:"waiting_issues"`
	BotLogin      string `json:"bot_login,omitempty"`
}

type githubPollParams struct {
	ETag   string           `json:"etag"`
	Cursor string           `json:"cursor"`
	Config githubPollConfig `json:"config"`
}

type githubSourceEvent struct {
	Type        string   `json:"type"`
	IssueNumber int      `json:"issue_number"`
	Title       string   `json:"title,omitempty"`
	Body        string   `json:"body,omitempty"`
	URL         string   `json:"url,omitempty"`
	Labels      []string `json:"labels,omitempty"`
	Author      string   `json:"author,omitempty"`
	CommentID   int64    `json:"comment_id,omitempty"`
	CreatedAt   string   `json:"created_at,omitempty"`
	UpdatedAt   string   `json:"updated_at,omitempty"`
}

type githubPollResult struct {
	ETag   string              `json:"etag"`
	Cursor string              `json:"cursor"`
	Events []githubSourceEvent `json:"events"`
}

type githubPoller struct {
	cfgMu        sync.RWMutex
	cfg          *config.Config
	store        *store.Store
	plugins      pollCaller
	resumer      waitingHumanResumer
	scheduler    runEnqueuer
	githubPlugin string
	botLogin     string
	interval     time.Duration
	logger       *slog.Logger
}

func (p *githubPoller) SetConfig(cfg *config.Config) {
	if p == nil || cfg == nil {
		return
	}
	p.cfgMu.Lock()
	p.cfg = cfg
	p.cfgMu.Unlock()
}

func (p *githubPoller) currentConfig() *config.Config {
	p.cfgMu.RLock()
	cfg := p.cfg
	p.cfgMu.RUnlock()
	return cfg
}

func (p *githubPoller) Run(ctx context.Context) {
	interval := p.interval
	if interval <= 0 {
		interval = defaultPollInterval
	}
	logger := p.logger
	if logger == nil {
		logger = slog.Default()
	}

	if err := p.pollOnce(ctx); err != nil && ctx.Err() == nil {
		logger.Warn("initial github poll failed", "error", err)
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := p.pollOnce(ctx); err != nil && ctx.Err() == nil {
				logger.Warn("github poll failed", "error", err)
			}
		}
	}
}

func (p *githubPoller) pollOnce(ctx context.Context) error {
	cfg := p.currentConfig()
	if cfg == nil || p.store == nil || p.plugins == nil {
		return errors.New("poller dependencies not initialized")
	}
	logger := p.logger
	if logger == nil {
		logger = slog.Default()
	}
	pluginName := strings.TrimSpace(p.githubPlugin)
	if pluginName == "" {
		pluginName = "github"
	}

	var etag, cursor string
	if state, err := p.store.GetPollState(ctx, pluginName); err == nil {
		etag = state.ETag
		cursor = state.LastCursor
	} else if !errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("load poll state: %w", err)
	}

	waitingRuns, err := p.store.ListRuns(ctx, store.RunFilter{Status: "waiting_human"})
	if err != nil {
		return fmt.Errorf("list waiting_human runs: %w", err)
	}
	waitingIssues := make([]int, 0, len(waitingRuns))
	for _, r := range waitingRuns {
		if r.IssueNumber > 0 {
			waitingIssues = append(waitingIssues, r.IssueNumber)
		}
	}

	params := githubPollParams{
		ETag:   etag,
		Cursor: cursor,
		Config: githubPollConfig{
			Repo:          cfg.Project.Repo,
			TriggerLabel:  cfg.Project.TriggerLabel,
			WaitingLabel:  cfg.Project.WaitingLabel,
			WaitingIssues: waitingIssues,
			BotLogin:      p.botLogin,
		},
	}

	var result githubPollResult
	if err := p.plugins.Call(ctx, pluginName, pluginhost.MethodSourcePoll, params, &result); err != nil {
		return fmt.Errorf("github source.poll: %w", err)
	}

	branchPrefix := strings.TrimSpace(cfg.Project.BranchPrefix)
	if branchPrefix == "" {
		branchPrefix = "factory/"
	}

	for _, ev := range result.Events {
		switch ev.Type {
		case "issue_labeled":
			if ev.IssueNumber <= 0 {
				continue
			}
			if existing, lookupErr := p.store.GetRunByIssue(ctx, ev.IssueNumber); lookupErr == nil && existing != nil {
				continue
			} else if lookupErr != nil && !errors.Is(lookupErr, store.ErrNotFound) {
				logger.Warn("failed to check existing run for polled issue", "issue", ev.IssueNumber, "error", lookupErr)
				continue
			}

			now := time.Now().UTC()
			runID := generateRunID()
			run := store.Run{
				ID:          runID,
				IssueNumber: ev.IssueNumber,
				IssueTitle:  ev.Title,
				IssueURL:    ev.URL,
				Branch:      fmt.Sprintf("%sissue-%d", branchPrefix, ev.IssueNumber),
				Status:      "queued",
				CurrentStep: "spec",
				RiskLevel:   "low",
				RiskReasons: []string{},
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			if err := p.store.CreateRun(ctx, run); err != nil {
				if errors.Is(err, store.ErrDuplicateIssue) {
					continue
				}
				logger.Warn("failed to create polled run", "issue", ev.IssueNumber, "error", err)
				continue
			}

			actorID := strings.TrimSpace(ev.Author)
			if actorID == "" {
				actorID = "github"
			}
			payload, _ := json.Marshal(map[string]any{
				"source":       "github",
				"issue_number": ev.IssueNumber,
				"issue_body":   ev.Body,
				"issue_labels": ev.Labels,
				"author":       ev.Author,
			})
			if _, err := p.store.AppendEvent(ctx, store.Event{
				RunID:       runID,
				EventType:   "issue_triggered",
				ActorType:   "plugin",
				ActorID:     actorID,
				PayloadJSON: string(payload),
				CreatedAt:   now,
			}); err != nil {
				logger.Warn("failed to append issue_triggered event", "run_id", runID, "error", err)
			}

			if p.scheduler != nil {
				if err := p.scheduler.Enqueue(ctx, runID); err != nil {
					logger.Warn("failed to enqueue polled run", "run_id", runID, "error", err)
				}
			}

		case "human_reply":
			if ev.IssueNumber <= 0 || strings.TrimSpace(ev.Body) == "" || p.resumer == nil {
				continue
			}
			run, err := p.store.GetRunByIssue(ctx, ev.IssueNumber)
			if err != nil {
				if !errors.Is(err, store.ErrNotFound) {
					logger.Warn("failed to look up run for human_reply", "issue", ev.IssueNumber, "error", err)
				}
				continue
			}
			if run.Status != "waiting_human" {
				continue
			}
			if err := p.resumer.ResumeWaitingHuman(ctx, run.ID, ev.Body, ev.Author); err != nil {
				logger.Warn("failed to resume waiting_human run", "run_id", run.ID, "issue", ev.IssueNumber, "error", err)
				continue
			}
			if p.scheduler != nil {
				if err := p.scheduler.Enqueue(ctx, run.ID); err != nil {
					logger.Warn("failed to re-enqueue resumed run", "run_id", run.ID, "error", err)
				}
			}
		}
	}

	nextETag := result.ETag
	if nextETag == "" {
		nextETag = etag
	}
	nextCursor := result.Cursor
	if nextCursor == "" {
		nextCursor = cursor
	}

	if err := p.store.SavePollState(ctx, store.PollState{
		SourceName: pluginName,
		ETag:       nextETag,
		LastCursor: nextCursor,
		UpdatedAt:  time.Now().UTC(),
	}); err != nil {
		return fmt.Errorf("save poll state: %w", err)
	}

	return nil
}

func resolvePollInterval(cfg *config.Config) time.Duration {
	if cfg == nil {
		return defaultPollInterval
	}
	for _, p := range cfg.Plugins {
		if strings.EqualFold(strings.TrimSpace(p.Name), "github") && p.Config != nil {
			if raw, ok := p.Config["poll_interval"]; ok {
				switch v := raw.(type) {
				case string:
					if d, err := time.ParseDuration(strings.TrimSpace(v)); err == nil && d > 0 {
						return d
					}
				case int:
					if v > 0 {
						return time.Duration(v) * time.Second
					}
				}
			}
		}
	}
	return defaultPollInterval
}

// --- Client CLI subcommands: submit & status ---

func runSubmit(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("submit", flag.ContinueOnError)
	fs.SetOutput(stderr)

	apiURL := fs.String("api", envOrDefault("FACTORY_API_URL", defaultAPIURL), "factory core API base URL")
	token := fs.String("token", os.Getenv("FACTORY_TOKEN"), "operator Bearer token (or FACTORY_TOKEN env)")
	title := fs.String("title", "", "issue/task title (required)")
	body := fs.String("body", "", "issue/task description")
	labelsCSV := fs.String("labels", "", "comma-separated GitHub labels")
	asJSON := fs.Bool("json", false, "output raw JSON response")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*title) == "" {
		return errors.New("--title is required")
	}
	baseURL := strings.TrimRight(strings.TrimSpace(*apiURL), "/")
	if baseURL == "" {
		return errors.New("--api is required")
	}

	var labels []string
	for _, part := range strings.Split(*labelsCSV, ",") {
		if l := strings.TrimSpace(part); l != "" {
			labels = append(labels, l)
		}
	}

	payload, err := json.Marshal(api.SubmitRequest{
		Title:  strings.TrimSpace(*title),
		Body:   *body,
		Labels: labels,
	})
	if err != nil {
		return fmt.Errorf("encode submit request: %w", err)
	}

	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/v1/submit", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build submit request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(*token); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("submit request failed: %w", err)
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("read submit response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return formatAPIError(resp.StatusCode, rawResp)
	}

	var result api.SubmitResponse
	if err := json.Unmarshal(rawResp, &result); err != nil {
		return fmt.Errorf("decode submit response: %w", err)
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(result)
	}

	_, _ = fmt.Fprintf(stdout, "Run ID:    %s\nIssue:     #%d\nIssue URL: %s\n",
		result.RunID, result.IssueNumber, result.IssueURL)
	return nil
}

func runStatus(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)

	apiURL := fs.String("api", envOrDefault("FACTORY_API_URL", defaultAPIURL), "factory core API base URL")
	token := fs.String("token", os.Getenv("FACTORY_TOKEN"), "operator Bearer token (or FACTORY_TOKEN env)")
	statusFilter := fs.String("status", "", "filter runs by status")
	riskFilter := fs.String("risk-level", "", "filter runs by risk level (low|high)")
	limit := fs.Int("limit", 0, "maximum number of runs to return")
	asJSON := fs.Bool("json", false, "output JSON")

	if err := fs.Parse(args); err != nil {
		return err
	}
	baseURL := strings.TrimRight(strings.TrimSpace(*apiURL), "/")
	if baseURL == "" {
		return errors.New("--api is required")
	}

	client := &http.Client{Timeout: 30 * time.Second}
	doGET := func(endpoint string) ([]byte, error) {
		req, err := http.NewRequest(http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		if tok := strings.TrimSpace(*token); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()

		raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, formatAPIError(resp.StatusCode, raw)
		}
		return raw, nil
	}

	if fs.NArg() > 0 {
		runID := strings.TrimSpace(fs.Arg(0))
		raw, err := doGET(baseURL + "/api/v1/runs/" + url.PathEscape(runID))
		if err != nil {
			return err
		}
		var detail api.RunDetailResponse
		if err := json.Unmarshal(raw, &detail); err != nil {
			return fmt.Errorf("decode run detail: %w", err)
		}
		if *asJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(detail)
		}
		printRunDetail(stdout, detail)
		return nil
	}

	q := url.Values{}
	if s := strings.TrimSpace(*statusFilter); s != "" {
		q.Set("status", s)
	}
	if r := strings.TrimSpace(*riskFilter); r != "" {
		q.Set("risk_level", r)
	}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	endpoint := baseURL + "/api/v1/runs"
	if encoded := q.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}

	raw, err := doGET(endpoint)
	if err != nil {
		return err
	}
	var list api.ListRunsResponse
	if err := json.Unmarshal(raw, &list); err != nil {
		return fmt.Errorf("decode runs list: %w", err)
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(list)
	}
	printRunsTable(stdout, list.Runs)
	return nil
}

func printRunsTable(w io.Writer, runs []store.Run) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tISSUE\tSTATUS\tSTEP\tRISK\tTITLE")
	for _, r := range runs {
		_, _ = fmt.Fprintf(tw, "%s\t#%d\t%s\t%s\t%s\t%s\n",
			r.ID, r.IssueNumber, r.Status, r.CurrentStep, r.RiskLevel, r.IssueTitle)
	}
	_ = tw.Flush()
}

func printRunDetail(w io.Writer, detail api.RunDetailResponse) {
	r := detail.Run
	_, _ = fmt.Fprintf(w, "Run ID:   %s\n", r.ID)
	_, _ = fmt.Fprintf(w, "Issue:    #%d %s\n", r.IssueNumber, r.IssueTitle)
	if r.IssueURL != "" {
		_, _ = fmt.Fprintf(w, "URL:      %s\n", r.IssueURL)
	}
	_, _ = fmt.Fprintf(w, "Status:   %s\n", r.Status)
	_, _ = fmt.Fprintf(w, "Step:     %s (tier %d, attempts %d)\n", r.CurrentStep, r.CurrentTier, r.AttemptCount)
	_, _ = fmt.Fprintf(w, "Risk:     %s\n", r.RiskLevel)
	if r.PRURL != "" {
		_, _ = fmt.Fprintf(w, "PR:       #%d %s\n", r.PRNumber, r.PRURL)
	}
	if len(r.RiskReasons) > 0 {
		_, _ = fmt.Fprintf(w, "Reasons:  %s\n", strings.Join(r.RiskReasons, "; "))
	}
	if len(detail.Steps) > 0 {
		_, _ = fmt.Fprintln(w)
		tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "STEP\tSTATUS\tTIER\tROUND\tMODEL")
		for _, st := range detail.Steps {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\n",
				st.StepName, st.Status, st.TierIndex, st.Round, st.Model)
		}
		_ = tw.Flush()
	}
	if len(detail.Artifacts) > 0 {
		_, _ = fmt.Fprintf(w, "\nArtifacts: %d\n", len(detail.Artifacts))
	}
}

func formatAPIError(statusCode int, raw []byte) error {
	var apiErr struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &apiErr); err == nil && strings.TrimSpace(apiErr.Error) != "" {
		return fmt.Errorf("API error (%d): %s", statusCode, apiErr.Error)
	}
	return fmt.Errorf("API error (%d): %s", statusCode, strings.TrimSpace(string(raw)))
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func generateRunID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("run-%d", time.Now().UTC().UnixNano())
	}
	return "run-" + hex.EncodeToString(b[:])
}
