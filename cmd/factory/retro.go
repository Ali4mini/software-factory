package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Ali4mini/software-factory/internal/api"
	"github.com/Ali4mini/software-factory/internal/retro"
)

const retroHTTPTimeout = 10 * time.Minute

func runRetro(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printRetroUsage(stderr)
		return errors.New("retro subcommand is required (run|status)")
	}

	switch args[0] {
	case "run":
		return runRetroRun(args[1:], stdout, stderr)
	case "status":
		return runRetroStatus(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		printRetroUsage(stdout)
		return nil
	default:
		printRetroUsage(stderr)
		return fmt.Errorf("unknown retro subcommand %q", args[0])
	}
}

func printRetroUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "Usage: factory retro <subcommand> [flags]")
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintln(w, "Subcommands:")
	_, _ = fmt.Fprintln(w, "  run      Trigger an immediate retrospective scan or apply pass")
	_, _ = fmt.Fprintln(w, "  status   Show retro schedule, weekly PR cap usage, and recorded actions")
}

func runRetroRun(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("retro run", flag.ContinueOnError)
	fs.SetOutput(stderr)

	scanOnly := fs.Bool("scan-only", false, "analyze and classify recurring patterns without opening PRs or filing issues")
	apiURL := fs.String("api", envOrDefault("FACTORY_API_URL", defaultAPIURL), "factory core API base URL")
	token := fs.String("token", envOrDefault("FACTORY_API_TOKEN", os.Getenv("FACTORY_TOKEN")), "operator Bearer token (or FACTORY_API_TOKEN / FACTORY_TOKEN env)")
	asJSON := fs.Bool("json", false, "output raw JSON response")

	if err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected extra arguments: %v", fs.Args())
	}
	baseURL := strings.TrimRight(strings.TrimSpace(*apiURL), "/")
	if baseURL == "" {
		return errors.New("--api is required")
	}

	mode := retro.ModeApply
	if *scanOnly {
		mode = retro.ModeScan
	}

	payload, err := json.Marshal(api.RetroRunRequest{Mode: mode})
	if err != nil {
		return fmt.Errorf("encode retro run request: %w", err)
	}

	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/v1/retro/run", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build retro run request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(*token); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	client := &http.Client{Timeout: retroHTTPTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("retro run request failed: %w", err)
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("read retro run response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return formatAPIError(resp.StatusCode, rawResp)
	}

	var summary retro.RetroSummary
	if err := json.Unmarshal(rawResp, &summary); err != nil {
		return fmt.Errorf("decode retro run response: %w", err)
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(summary)
	}

	printRetroSummary(stdout, summary)
	return nil
}

func runRetroStatus(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("retro status", flag.ContinueOnError)
	fs.SetOutput(stderr)

	apiURL := fs.String("api", envOrDefault("FACTORY_API_URL", defaultAPIURL), "factory core API base URL")
	token := fs.String("token", envOrDefault("FACTORY_API_TOKEN", os.Getenv("FACTORY_TOKEN")), "operator Bearer token (or FACTORY_API_TOKEN / FACTORY_TOKEN env)")
	asJSON := fs.Bool("json", false, "output raw JSON response")

	if err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected extra arguments: %v", fs.Args())
	}
	baseURL := strings.TrimRight(strings.TrimSpace(*apiURL), "/")
	if baseURL == "" {
		return errors.New("--api is required")
	}

	req, err := http.NewRequest(http.MethodGet, baseURL+"/api/v1/retro", nil)
	if err != nil {
		return fmt.Errorf("build retro status request: %w", err)
	}
	if tok := strings.TrimSpace(*token); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("retro status request failed: %w", err)
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("read retro status response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return formatAPIError(resp.StatusCode, rawResp)
	}

	var status api.RetroStatusResponse
	if err := json.Unmarshal(rawResp, &status); err != nil {
		return fmt.Errorf("decode retro status response: %w", err)
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(status)
	}

	printRetroStatus(stdout, status)
	return nil
}

func printRetroSummary(w io.Writer, s retro.RetroSummary) {
	_, _ = fmt.Fprintf(w, "Retro Run ID:      %s\n", s.RunID)
	_, _ = fmt.Fprintf(w, "Mode:              %s\n", s.Mode)
	_, _ = fmt.Fprintf(w, "Actor:             %s\n", s.TriggerActor)
	_, _ = fmt.Fprintf(w, "Clusters Found:    %d\n", s.ClustersFound)
	_, _ = fmt.Fprintf(w, "Weekly PR Cap:     %d/%d used (%d remaining)\n", s.WeeklyPRsUsed, s.WeeklyPRCap, s.WeeklyPRsRemaining)
	_, _ = fmt.Fprintf(w, "PRs Opened:        %d\n", s.PRsOpened)
	_, _ = fmt.Fprintf(w, "Project Issues:    %d\n", s.ProjectIssuesFiled)
	_, _ = fmt.Fprintf(w, "Core Issues:       %d\n", s.CoreIssuesFiled)
	if s.DowngradedToIssue > 0 || s.VerifyFailures > 0 || s.SkippedDuplicates > 0 {
		_, _ = fmt.Fprintf(w, "Downgraded:        %d  Verify Failures: %d  Skipped Duplicates: %d\n",
			s.DowngradedToIssue, s.VerifyFailures, s.SkippedDuplicates)
	}
	if len(s.Results) > 0 {
		_, _ = fmt.Fprintln(w)
		tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "PATTERN\tACTION\tOUTCOME\tTARGET")
		for _, res := range s.Results {
			target := res.TargetURL
			if target == "" {
				target = res.TargetRepo
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", res.PatternHash, res.ActionType, res.Outcome, target)
		}
		_ = tw.Flush()
	}
}

func printRetroStatus(w io.Writer, st api.RetroStatusResponse) {
	_, _ = fmt.Fprintf(w, "Enabled:       %t\n", st.Enabled)
	_, _ = fmt.Fprintf(w, "Running:       %t\n", st.Running)
	_, _ = fmt.Fprintf(w, "Scan Cron:     %s\n", st.ScanCron)
	_, _ = fmt.Fprintf(w, "PR Cron:       %s\n", st.PRCron)
	_, _ = fmt.Fprintf(w, "Core Repo:     %s\n", st.CoreRepo)
	_, _ = fmt.Fprintf(w, "Weekly PR Cap: %d/%d used (%d remaining)\n", st.PRsUsedLast7d, st.MaxPRsPerWeek, st.CapRemaining)
	if len(st.Actions) > 0 {
		_, _ = fmt.Fprintln(w)
		tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "ID\tPATTERN\tOCCURRENCES\tTYPE\tCREATED\tURL")
		for _, a := range st.Actions {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\n",
				a.ID, a.PatternHash, a.Occurrences, a.ActionType, a.CreatedAt.UTC().Format(time.RFC3339), a.TargetURL)
		}
		_ = tw.Flush()
	}
}
