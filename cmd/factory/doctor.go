package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/hermes"
	"github.com/Ali4mini/software-factory/internal/ports"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/toolchain"
)

// doctorPortProber creates the port prober used by `factory doctor`. Overridable in tests.
var doctorPortProber = func() *ports.Prober {
	return ports.DefaultProber()
}

// doctorSandboxInspector is injectable for unit tests.
var doctorSandboxInspector toolchain.ImageInspector = toolchain.DockerCLIInspector{}

func runDoctor(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)

	configPath := fs.String("config", envOrDefault("FACTORY_CONFIG", ""), "optional path to factory.yaml (auto-populates repo, default-branch, git signing, sandbox image, verify tools, and harness checks)")
	sandboxOnly := fs.Bool("sandbox-only", false, "run only sandbox image and verify-tool preflight checks")
	repo := fs.String("repo", envOrDefault("FACTORY_GITHUB_REPO", ""), "target GitHub repository in owner/repo format (required unless set in --config, --ports-only, or --sandbox-only)")
	defaultBranch := fs.String("default-branch", "", "repository default branch to check protection on (defaults to main or --config)")
	botToken := fs.String("bot-token", os.Getenv("FACTORY_GITHUB_TOKEN"), "factory bot GitHub PAT (or FACTORY_GITHUB_TOKEN env)")
	hermesToken := fs.String("hermes-token", os.Getenv("FACTORY_HERMES_GITHUB_TOKEN"), "optional Hermes GitHub token to verify read-only access")
	checkoutPath := fs.String("checkout-path", "", "optional local repo checkout path to verify read-only mount")
	oauthMountPath := fs.String("oauth-mount", "", "optional OAuth credentials directory path to verify (defaults to sandbox.oauth_mount_path from --config)")
	sandboxImage := fs.String("sandbox-image", "", "optional sandbox Docker image to probe for harness CLIs (defaults to sandbox.image from --config)")
	checkAntigravity := fs.Bool("check-antigravity", false, "verify Antigravity (agy) auth credentials and sandbox CLI installation")
	checkCursor := fs.Bool("check-cursor", false, "verify Cursor CLI (agent) auth and sandbox installation")
	githubAPIURL := fs.String("github-api-url", os.Getenv("FACTORY_GITHUB_API_URL"), "GitHub REST API base URL override")
	envFile := fs.String("env-file", "", "optional .env file to load port and project settings from (defaults to ./.env if present)")
	project := fs.String("project", "", "factory project name used to recognize this factory's own running containers")
	bindAddr := fs.String("bind-addr", "", "configured host core API bind address (defaults to FACTORY_BIND_ADDR or 127.0.0.1:8080)")
	vpnBindAddr := fs.String("vpn-bind-addr", "", "configured host dashboard bind IP (defaults to FACTORY_VPN_BIND_ADDR or 127.0.0.1)")
	dashboardPort := fs.String("dashboard-port", "", "configured host dashboard port (defaults to FACTORY_DASHBOARD_PORT or 8081)")
	checkPorts := fs.Bool("check-ports", true, "verify configured core API and dashboard host ports are free or owned by this factory")
	portsOnly := fs.Bool("ports-only", false, "run only host port conflict preflight checks (skip GitHub API checks)")
	asJSON := fs.Bool("json", false, "output JSON report")

	if err := fs.Parse(args); err != nil {
		return err
	}

	var gitSigning config.GitSigningConfig
	resolvedRepo := strings.TrimSpace(*repo)
	resolvedBranch := strings.TrimSpace(*defaultBranch)
	resolvedOAuth := strings.TrimSpace(*oauthMountPath)
	resolvedImage := strings.TrimSpace(*sandboxImage)
	resolvedSandboxImage := resolvedImage
	antigravityRequired := *checkAntigravity
	cursorRequired := *checkCursor
	var verifyBinaries []string
	checkSandbox := *sandboxOnly || resolvedSandboxImage != ""
	sandboxBackend := "docker"

	if cfgFile := strings.TrimSpace(*configPath); cfgFile != "" {
		cfg, err := config.Load(cfgFile)
		if err != nil {
			return fmt.Errorf("load config %s: %w", cfgFile, err)
		}
		if resolvedRepo == "" {
			resolvedRepo = strings.TrimSpace(cfg.Project.Repo)
		}
		if resolvedBranch == "" {
			resolvedBranch = strings.TrimSpace(cfg.Project.DefaultBranch)
		}
		if resolvedOAuth == "" {
			resolvedOAuth = strings.TrimSpace(cfg.Sandbox.OAuthMountPath)
		}
		if resolvedImage == "" {
			resolvedImage = strings.TrimSpace(cfg.Sandbox.Image)
		}
		if resolvedSandboxImage == "" {
			resolvedSandboxImage = resolveConfigSandboxImage(cfgFile, cfg)
		}
		if b := strings.ToLower(strings.TrimSpace(cfg.Sandbox.Backend)); b != "" {
			sandboxBackend = b
		}
		if configUsesHarness(cfg, "antigravity") {
			antigravityRequired = true
		}
		if configUsesHarness(cfg, "cursor") {
			cursorRequired = true
		}
		gitSigning = cfg.Git.Signing
		if resolvedSandboxImage != "" {
			checkSandbox = true
		}
		if checkSandbox {
			verifyBinaries = toolchain.RequiredPreflightBinaries(cfg)
		}
	}

	if resolvedBranch == "" {
		resolvedBranch = "main"
	}
	if *sandboxOnly {
		resolvedRepo = ""
	} else if !*portsOnly && resolvedRepo == "" && !checkSandbox {
		return errors.New("--repo is required")
	}

	dotEnv, err := loadDoctorDotEnv(strings.TrimSpace(*envFile))
	if err != nil {
		return err
	}

	resolvedProject := firstNonEmpty(
		strings.TrimSpace(*project),
		strings.TrimSpace(os.Getenv("FACTORY_PROJECT")),
		strings.TrimSpace(dotEnv["FACTORY_PROJECT"]),
		detectProjectNameFromConfig(strings.TrimSpace(*envFile)),
	)

	resolvedBindAddr := firstNonEmpty(
		strings.TrimSpace(*bindAddr),
		strings.TrimSpace(os.Getenv("FACTORY_BIND_ADDR")),
		strings.TrimSpace(dotEnv["FACTORY_BIND_ADDR"]),
	)
	if resolvedBindAddr == "" {
		if corePort := firstNonEmpty(strings.TrimSpace(os.Getenv("FACTORY_CORE_PORT")), strings.TrimSpace(dotEnv["FACTORY_CORE_PORT"])); corePort != "" {
			resolvedBindAddr = net.JoinHostPort(ports.DefaultHost, corePort)
		} else {
			resolvedBindAddr = ports.FormatHostPort(ports.DefaultHost, ports.DefaultCorePort)
		}
	}

	resolvedDashHost := firstNonEmpty(
		strings.TrimSpace(*vpnBindAddr),
		strings.TrimSpace(os.Getenv("FACTORY_VPN_BIND_ADDR")),
		strings.TrimSpace(dotEnv["FACTORY_VPN_BIND_ADDR"]),
		ports.DefaultHost,
	)
	resolvedDashPort := firstNonEmpty(
		strings.TrimSpace(*dashboardPort),
		strings.TrimSpace(os.Getenv("FACTORY_DASHBOARD_PORT")),
		strings.TrimSpace(dotEnv["FACTORY_DASHBOARD_PORT"]),
		fmt.Sprintf("%d", ports.DefaultDashboardPort),
	)
	resolvedDashAddr := resolvedDashPort
	if !strings.Contains(resolvedDashAddr, ":") {
		resolvedDashAddr = net.JoinHostPort(resolvedDashHost, resolvedDashPort)
	}

	var prober *ports.Prober
	if *checkPorts || *portsOnly {
		prober = doctorPortProber()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var sandboxProbe func(ctx context.Context, image string) (int, string, string, error)
	effectiveSandboxImage := firstNonEmpty(resolvedSandboxImage, resolvedImage)
	if sandboxBackend == "host" {
		// Host-worktree backend does not run Docker devcontainers; skip Docker-daemon probes.
		effectiveSandboxImage = ""
		checkSandbox = false
		verifyBinaries = nil
	} else if antigravityRequired && effectiveSandboxImage != "" {
		sandboxProbe = probeAntigravityInSandbox
	}
	var cursorProbe func(ctx context.Context, image string) (int, string, string, error)
	if cursorRequired && effectiveSandboxImage != "" {
		cursorProbe = probeCursorInSandbox
	}

	report := hermes.RunDoctor(ctx, hermes.DoctorInput{
		Repo:                    resolvedRepo,
		DefaultBranch:           resolvedBranch,
		BotToken:                strings.TrimSpace(*botToken),
		HermesToken:             strings.TrimSpace(*hermesToken),
		LocalCheckoutPath:       strings.TrimSpace(*checkoutPath),
		GitHubAPIURL:            strings.TrimSpace(*githubAPIURL),
		AntigravityRequired:     antigravityRequired,
		CursorRequired:          cursorRequired,
		CursorAPIKey:            os.Getenv("CURSOR_API_KEY"),
		OAuthMountPath:          resolvedOAuth,
		SandboxImage:            effectiveSandboxImage,
		AntigravitySandboxProbe: sandboxProbe,
		CursorSandboxProbe:      cursorProbe,
		CheckPorts:              *checkPorts,
		PortsOnly:               *portsOnly,
		ProjectName:             resolvedProject,
		CoreBindAddr:            resolvedBindAddr,
		DashboardAddr:           resolvedDashAddr,
		PortProber:              prober,
		GitSigning:              gitSigning,
		CheckSandbox:            checkSandbox,
		VerifyBinaries:          verifyBinaries,
		SandboxInspector:        doctorSandboxInspector,
	})
	if sandboxBackend == "host" {
		report.Checks = append(report.Checks, hermes.DoctorCheck{
			Name:   "sandbox_backend",
			Passed: true,
			Detail: "host-worktree backend configured (Docker sandbox probes skipped; no container isolation)",
		})
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return err
		}
	} else {
		for _, chk := range report.Checks {
			status := "PASS"
			if !chk.Passed {
				status = "FAIL"
			}
			_, _ = fmt.Fprintf(stdout, "[%s] %s: %s\n", status, chk.Name, chk.Detail)
		}
	}

	if !report.OK {
		return errors.New("doctor checks failed")
	}
	return nil
}

func configUsesHarness(cfg *config.Config, target string) bool {
	if cfg == nil {
		return false
	}
	target = strings.TrimSpace(target)
	for _, role := range []config.RoleConfig{cfg.Crew.Planner, cfg.Crew.Coder, cfg.Crew.Reviewer} {
		if strings.EqualFold(strings.TrimSpace(role.Harness), target) {
			return true
		}
		for _, tier := range role.Tiers {
			if strings.EqualFold(strings.TrimSpace(tier.Harness), target) {
				return true
			}
		}
	}
	if cfg.Retro.Enabled && strings.EqualFold(strings.TrimSpace(cfg.Retro.Harness), target) {
		return true
	}
	return false
}

func probeAntigravityInSandbox(ctx context.Context, image string) (int, string, string, error) {
	dockerCli, err := sandbox.NewDockerClient()
	if err != nil {
		return 0, "", "", err
	}
	runner := sandbox.NewRunner(dockerCli, config.SandboxConfig{
		Image:       image,
		WorkDir:     "/workspace",
		StepTimeout: 15 * time.Second,
	}, "")
	res, err := runner.RunInSandbox(ctx, sandbox.ExecRequest{
		RunID:        "doctor-antigravity-probe",
		Project:      "doctor",
		WorkspaceDir: os.TempDir(),
		Image:        image,
		Command:      []string{"sh", "-c", "command -v agy"},
		DisableOAuth: true,
		Timeout:      15 * time.Second,
	})
	if err != nil {
		return 0, res.Stdout, res.Stderr, err
	}
	return res.ExitCode, res.Stdout, res.Stderr, nil
}

func loadDoctorDotEnv(explicitPath string) (map[string]string, error) {
	if explicitPath != "" {
		vals, err := ports.ParseDotEnv(explicitPath)
		if err != nil {
			return nil, fmt.Errorf("read env file %s: %w", explicitPath, err)
		}
		return vals, nil
	}
	if _, err := os.Stat(".env"); err == nil {
		vals, parseErr := ports.ParseDotEnv(".env")
		if parseErr != nil {
			return nil, fmt.Errorf("read .env: %w", parseErr)
		}
		return vals, nil
	}
	return map[string]string{}, nil
}

func detectProjectNameFromConfig(envFilePath string) string {
	dir := "."
	if envFilePath != "" {
		dir = filepath.Dir(envFilePath)
	}
	cfgPath := filepath.Join(dir, "factory.yaml")
	if cfg, err := config.Load(cfgPath); err == nil && cfg != nil {
		return strings.TrimSpace(cfg.Project.Name)
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func reportCursorPreflight(logger *slog.Logger, cfg *config.Config) {
	if logger == nil {
		logger = slog.Default()
	}
	auth := hermes.CheckCursorAuth(cfg.Sandbox.OAuthMountPath, os.Getenv("CURSOR_API_KEY"))
	if !auth.Passed {
		logger.Error("cursor preflight check failed", "check", auth.Name, "detail", auth.Detail)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var probe func(context.Context, string) (int, string, string, error)
	if strings.TrimSpace(cfg.Sandbox.Image) != "" {
		probe = probeCursorInSandbox
	}
	cli := hermes.CheckCursorSandboxCLI(ctx, cfg.Sandbox.Image, probe)
	if !cli.Passed {
		logger.Error("cursor preflight check failed", "check", cli.Name, "detail", cli.Detail)
	}
}

func probeCursorInSandbox(ctx context.Context, image string) (int, string, string, error) {
	dockerCli, err := sandbox.NewDockerClient()
	if err != nil {
		return 0, "", "", err
	}
	runner := sandbox.NewRunner(dockerCli, config.SandboxConfig{
		Image:       image,
		WorkDir:     "/workspace",
		StepTimeout: 15 * time.Second,
	}, "")
	res, err := runner.RunInSandbox(ctx, sandbox.ExecRequest{
		RunID:        "doctor-cursor-probe",
		Project:      "doctor",
		WorkspaceDir: os.TempDir(),
		Image:        image,
		Command:      []string{"sh", "-c", "command -v agent || command -v cursor-agent"},
		DisableOAuth: true,
		Timeout:      15 * time.Second,
	})
	if err != nil {
		return 0, res.Stdout, res.Stderr, err
	}
	return res.ExitCode, res.Stdout, res.Stderr, nil
}

func resolveConfigSandboxImage(configPath string, cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	if img := strings.TrimSpace(cfg.Sandbox.Image); img != "" {
		return img
	}
	devDir := strings.TrimSpace(cfg.Sandbox.DevcontainerDir)
	if devDir == "" {
		devDir = ".devcontainer"
	}
	dcPath := filepath.Join(filepath.Dir(configPath), devDir, "devcontainer.json")
	raw, err := os.ReadFile(dcPath)
	if err != nil {
		return ""
	}
	var parsed struct {
		Image string `json:"image"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ""
	}
	return strings.TrimSpace(parsed.Image)
}
