package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Ali4mini/software-factory/internal/bench"
	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/store"
)

func runBench(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	fs.SetOutput(stderr)

	role := fs.String("role", "", "agent role to benchmark (coder|reviewer|planner|retro)")
	candidatesSpec := fs.String("candidates", "", "comma-separated <harness>:<model> candidates (e.g. opencode:deepseek-reasoner,claude-code:claude-opus-4-6)")
	last := fs.Int("last", 20, "number of most recent historical runs to replay")
	configPath := fs.String("config", envOrDefault("FACTORY_CONFIG", ""), "path to factory.yaml (optional; defaults to factory.yaml if present)")
	stateDir := fs.String("state-dir", envOrDefault("FACTORY_STATE_DIR", defaultStateDir), "state directory containing factory.db")
	repoDir := fs.String("repo-dir", ".", "local git checkout directory cloned into isolated throwaway workspaces")
	asJSON := fs.Bool("json", false, "output raw JSON")
	listOnly := fs.Bool("list", false, "list persisted benchmark_runs from SQLite without executing replays")

	if err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected extra arguments: %v", fs.Args())
	}

	trimmedRole := strings.TrimSpace(*role)
	if trimmedRole != "" && !store.IsValidBenchmarkRole(trimmedRole) {
		return fmt.Errorf("invalid --role %q (expected coder|reviewer|planner|retro)", trimmedRole)
	}

	dbPath := filepath.Join(strings.TrimSpace(*stateDir), "factory.db")
	ctx := context.Background()

	if *listOnly {
		st, err := store.Open(dbPath)
		if err != nil {
			return fmt.Errorf("open store %s: %w", dbPath, err)
		}
		defer func() { _ = st.Close() }()

		rows, err := st.ListBenchmarkRuns(ctx, trimmedRole)
		if err != nil {
			return err
		}
		if *asJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(rows)
		}
		printBenchmarkRunsTable(stdout, rows)
		return nil
	}

	if trimmedRole == "" {
		return errors.New("--role is required (coder|reviewer|planner|retro)")
	}
	if *last < 1 {
		return fmt.Errorf("--last must be >= 1, got %d", *last)
	}
	candidates, err := bench.ParseCandidates(*candidatesSpec)
	if err != nil {
		return err
	}

	cfg, err := loadBenchConfig(strings.TrimSpace(*configPath))
	if err != nil {
		return err
	}

	st, err := store.Open(dbPath)
	if err != nil {
		return fmt.Errorf("open store %s: %w", dbPath, err)
	}
	defer func() { _ = st.Close() }()

	dockerCli, err := sandbox.NewDockerClient()
	if err != nil {
		return fmt.Errorf("initialize docker client: %w", err)
	}

	var sbCfg config.SandboxConfig
	var projectName string
	if cfg != nil {
		sbCfg = cfg.Sandbox
		projectName = cfg.Project.Name
	}
	workspacesDir := filepath.Join(strings.TrimSpace(*stateDir), "bench-workspaces")
	sbRunner := sandbox.NewRunner(dockerCli, sbCfg, workspacesDir).WithProject(projectName)
	harnesses := harness.NewDefaultRegistry()

	runner := bench.NewRunner(bench.RunnerDeps{
		Store:     st,
		Harnesses: harnesses,
		Config:    cfg,
		Executor: &bench.SandboxReplayExecutor{
			Sandbox:   sbRunner,
			Harnesses: harnesses,
			Config:    cfg,
		},
		WorkspaceProvider: &bench.TempWorkspaceProvider{
			RepoDir: strings.TrimSpace(*repoDir),
		},
	})

	report, err := runner.Run(ctx, bench.RunRequest{
		Role:       trimmedRole,
		Candidates: candidates,
		Last:       *last,
	})
	if err != nil {
		return err
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	_, _ = io.WriteString(stdout, bench.FormatComparisonTable(report))
	return nil
}

func loadBenchConfig(explicitPath string) (*config.Config, error) {
	if explicitPath != "" {
		cfg, err := config.Load(explicitPath)
		if err != nil {
			return nil, fmt.Errorf("load config %s: %w", explicitPath, err)
		}
		return cfg, nil
	}
	if _, err := os.Stat("factory.yaml"); err == nil {
		cfg, loadErr := config.Load("factory.yaml")
		if loadErr != nil {
			return nil, fmt.Errorf("load factory.yaml: %w", loadErr)
		}
		return cfg, nil
	}
	return nil, nil
}

func printBenchmarkRunsTable(w io.Writer, rows []store.BenchmarkRun) {
	if len(rows) == 0 {
		_, _ = fmt.Fprintln(w, "No benchmark runs recorded.")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tROLE\tCANDIDATE\tSOURCE RUN\tSCORE\tCREATED")
	for _, r := range rows {
		_, _ = fmt.Fprintf(
			tw,
			"%s\t%s\t%s:%s\t%s\t%.3f\t%s\n",
			r.ID,
			r.Role,
			r.CandidateHarness,
			r.CandidateModel,
			r.SourceRunID,
			r.Score,
			r.CreatedAt.UTC().Format(time.RFC3339),
		)
	}
	_ = tw.Flush()
}
