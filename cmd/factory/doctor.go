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

	"github.com/Ali4mini/software-factory/internal/hermes"
)

func runDoctor(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)

	repo := fs.String("repo", envOrDefault("FACTORY_GITHUB_REPO", ""), "target GitHub repository in owner/repo format (required)")
	defaultBranch := fs.String("default-branch", "main", "repository default branch to check protection on")
	botToken := fs.String("bot-token", os.Getenv("FACTORY_GITHUB_TOKEN"), "factory bot GitHub PAT (or FACTORY_GITHUB_TOKEN env)")
	hermesToken := fs.String("hermes-token", os.Getenv("FACTORY_HERMES_GITHUB_TOKEN"), "optional Hermes GitHub token to verify read-only access")
	checkoutPath := fs.String("checkout-path", "", "optional local repo checkout path to verify read-only mount")
	githubAPIURL := fs.String("github-api-url", os.Getenv("FACTORY_GITHUB_API_URL"), "GitHub REST API base URL override")
	asJSON := fs.Bool("json", false, "output JSON report")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*repo) == "" {
		return errors.New("--repo is required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	report := hermes.RunDoctor(ctx, hermes.DoctorInput{
		Repo:              strings.TrimSpace(*repo),
		DefaultBranch:     strings.TrimSpace(*defaultBranch),
		BotToken:          strings.TrimSpace(*botToken),
		HermesToken:       strings.TrimSpace(*hermesToken),
		LocalCheckoutPath: strings.TrimSpace(*checkoutPath),
		GitHubAPIURL:      strings.TrimSpace(*githubAPIURL),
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
