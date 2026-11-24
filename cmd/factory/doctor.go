package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/hermes"
	"github.com/Ali4mini/software-factory/internal/sandbox"
)

func runDoctor(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)

	configPath := fs.String("config", "", "optional path to factory.yaml (auto-populates repo, default-branch, and harness checks)")
	repo := fs.String("repo", envOrDefault("FACTORY_GITHUB_REPO", ""), "target GitHub repository in owner/repo format (required unless set in --config)")
	defaultBranch := fs.String("default-branch", "", "repository default branch to check protection on (defaults to main or --config)")
	botToken := fs.String("bot-token", os.Getenv("FACTORY_GITHUB_TOKEN"), "factory bot GitHub PAT (or FACTORY_GITHUB_TOKEN env)")
	hermesToken := fs.String("hermes-token", os.Getenv("FACTORY_HERMES_GITHUB_TOKEN"), "optional Hermes GitHub token to verify read-only access")
	checkoutPath := fs.String("checkout-path", "", "optional local repo checkout path to verify read-only mount")
	oauthMountPath := fs.String("oauth-mount", "", "optional OAuth credentials directory path to verify (defaults to sandbox.oauth_mount_path from --config)")
	sandboxImage := fs.String("sandbox-image", "", "optional sandbox Docker image to probe for harness CLIs (defaults to sandbox.image from --config)")
	checkAntigravity := fs.Bool("check-antigravity", false, "verify Antigravity (agy) auth credentials and sandbox CLI installation")
	githubAPIURL := fs.String("github-api-url", os.Getenv("FACTORY_GITHUB_API_URL"), "GitHub REST API base URL override")
	asJSON := fs.Bool("json", false, "output JSON report")

	if err := fs.Parse(args); err != nil {
		return err
	}

	resolvedRepo := strings.TrimSpace(*repo)
	resolvedBranch := strings.TrimSpace(*defaultBranch)
	resolvedOAuth := strings.TrimSpace(*oauthMountPath)
	resolvedImage := strings.TrimSpace(*sandboxImage)
	antigravityRequired := *checkAntigravity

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
		if configUsesHarness(cfg, "antigravity") {
			antigravityRequired = true
		}
	}

	if resolvedBranch == "" {
		resolvedBranch = "main"
	}
	if resolvedRepo == "" {
		return errors.New("--repo is required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var sandboxProbe func(ctx context.Context, image string) (int, string, string, error)
	if antigravityRequired && resolvedImage != "" {
		sandboxProbe = probeAntigravityInSandbox
	}

	report := hermes.RunDoctor(ctx, hermes.DoctorInput{
		Repo:                    resolvedRepo,
		DefaultBranch:           resolvedBranch,
		BotToken:                strings.TrimSpace(*botToken),
		HermesToken:             strings.TrimSpace(*hermesToken),
		LocalCheckoutPath:       strings.TrimSpace(*checkoutPath),
		GitHubAPIURL:            strings.TrimSpace(*githubAPIURL),
		AntigravityRequired:     antigravityRequired,
		OAuthMountPath:          resolvedOAuth,
		SandboxImage:            resolvedImage,
		AntigravitySandboxProbe: sandboxProbe,
	})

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
