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

	"github.com/Ali4mini/software-factory/deploy/stamps"
	"github.com/Ali4mini/software-factory/internal/onboard"
	"github.com/Ali4mini/software-factory/internal/ports"
)

// onboardPortProber creates the port prober used by `factory onboard`. Overridable in tests.
var onboardPortProber = func() *ports.Prober {
	return ports.DefaultProber()
}

// onboardPromptToken prompts for a GitHub token with echo disabled. Overridable in tests.
var onboardPromptToken = onboard.PromptHiddenToken

func runOnboard(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("onboard", flag.ContinueOnError)
	fs.SetOutput(stderr)

	available := stamps.AvailableTemplates()
	repo := fs.String("repo", "", "GitHub repository in owner/repo format (required)")
	project := fs.String("project", "", "project name (required)")
	outDir := fs.String("out", "", "output directory for stamped files and .env (required)")
	tmplName := fs.String("template", "", fmt.Sprintf("fallback stack template if auto-detection finds no markers (%s; default web)", strings.Join(available, "|")))
	oauthMount := fs.String("oauth-mount", "", "host path for shared agent logins folder (default: FACTORY_OAUTH_MOUNT, /srv/factory-auth, or ~/.factory/agent-logins)")
	botLogin := fs.String("bot-login", "", "GitHub bot login for .env (default: FACTORY_GITHUB_BOT_LOGIN or factory-bot-<project>)")
	operatorsJSON := fs.String("operators-json", "", "JSON map of operator bearer tokens for .env (default: FACTORY_OPERATORS_JSON or {})")
	bindHost := fs.String("bind-host", "", "host IP to bind core API and dashboard ports (default: 127.0.0.1)")
	apiPort := fs.Int("api-port", 0, "explicit host port for core API (0 = auto-assign free port)")
	dashboardPort := fs.Int("dashboard-port", 0, "explicit host port for dashboard (0 = auto-assign free port)")
	image := fs.String("image", "software-factory:latest", "factory core container image")
	protectBranch := fs.Bool("protect-branch", false, "enable baseline branch protection on the detected default branch (off by default)")
	githubAPIURL := fs.String("github-api-url", envOrDefault("FACTORY_GITHUB_API_URL", onboard.DefaultGitHubAPIURL), "GitHub REST API base URL")
	tokenEnv := fs.String("token-env", "", "optional environment variable name containing the GitHub PAT (defaults to FACTORY_GITHUB_TOKEN, GITHUB_TOKEN, existing .env, or hidden prompt)")
	asJSON := fs.Bool("json", false, "output checklist report as JSON")

	if err := fs.Parse(args); err != nil {
		return err
	}

	// Do not apply the 60s timeout before interactive token prompting;
	// onboard.Run applies APITimeout after token resolution completes.
	report, err := onboard.Run(context.Background(), onboard.Options{
		Repo:          strings.TrimSpace(*repo),
		Project:       strings.TrimSpace(*project),
		OutDir:        strings.TrimSpace(*outDir),
		Template:      strings.TrimSpace(*tmplName),
		OAuthMount:    strings.TrimSpace(*oauthMount),
		BotLogin:      strings.TrimSpace(*botLogin),
		OperatorsJSON: strings.TrimSpace(*operatorsJSON),
		BindHost:      strings.TrimSpace(*bindHost),
		APIPort:       *apiPort,
		DashboardPort: *dashboardPort,
		Image:         strings.TrimSpace(*image),
		ProtectBranch: *protectBranch,
		GitHubAPIURL:  strings.TrimSpace(*githubAPIURL),
		TokenEnv:      strings.TrimSpace(*tokenEnv),
		APITimeout:    60 * time.Second,
		PortProber:    onboardPortProber(),
		LookupEnv:     os.LookupEnv,
		PromptToken:   onboardPromptToken,
		PromptOut:     stderr,
	})
	if err != nil {
		return err
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if encErr := enc.Encode(report); encErr != nil {
			return encErr
		}
	} else {
		onboard.FormatChecklist(stdout, report)
	}

	if !report.OK {
		return errors.New("onboarding completed with failed checks")
	}
	return nil
}
