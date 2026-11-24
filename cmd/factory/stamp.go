package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/Ali4mini/software-factory/deploy/stamps"
	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/ports"
)

// stampPortProber creates the port prober used by `factory stamp`. Overridable in tests.
var stampPortProber = func() *ports.Prober {
	return ports.DefaultProber()
}

type stampTemplateData struct {
	ProjectName     string
	Repo            string
	DefaultBranch   string
	Image           string
	OAuthMountPath  string
	CorePort        int
	CoreCPULimit    string
	CoreMemoryLimit string
}

func runStamp(args []string, stdout, stderr io.Writer) error {
	fsFlags := flag.NewFlagSet("stamp", flag.ContinueOnError)
	fsFlags.SetOutput(stderr)

	available := stamps.AvailableTemplates()
	tmplName := fsFlags.String("template", "web", fmt.Sprintf("project stamp template name (%s)", strings.Join(available, "|")))
	projectName := fsFlags.String("project", "", "project name (required)")
	repo := fsFlags.String("repo", "", "GitHub repository in owner/repo format (required)")
	outDir := fsFlags.String("out", "", "output directory for stamped files (required)")
	defaultBranch := fsFlags.String("default-branch", "main", "repository default branch")
	image := fsFlags.String("image", "software-factory:latest", "factory core container image")
	oauthMount := fsFlags.String("oauth-mount", "", "optional host path for read-only OAuth credentials")
	corePortFlag := fsFlags.Int("core-port", 0, "alias for --api-port (host port published to the core container; container and nginx stay on 8080)")
	bindHost := fsFlags.String("bind-host", ports.DefaultHost, "host IP to bind core API and dashboard ports")
	apiPortFlag := fsFlags.Int("api-port", 0, "explicit host port for core API (0 = auto-assign free port from 8080)")
	dashboardPortFlag := fsFlags.Int("dashboard-port", 0, "explicit host port for dashboard (0 = auto-assign free port from 8081)")
	allowPortConflict := fsFlags.Bool("allow-port-conflict", false, "keep explicit ports even when another factory already uses them")
	force := fsFlags.Bool("force", false, "overwrite existing files in --out")

	if err := fsFlags.Parse(args); err != nil {
		return err
	}

	selectedTemplate := strings.TrimSpace(*tmplName)
	if selectedTemplate == "" {
		return fmt.Errorf("--template is required (available: %s)", strings.Join(available, ", "))
	}
	if !slices.Contains(available, selectedTemplate) {
		return fmt.Errorf("unknown stamp template %q (available: %s)", selectedTemplate, strings.Join(available, ", "))
	}
	if strings.TrimSpace(*projectName) == "" {
		return errors.New("--project is required")
	}
	owner, repoPart, ok := strings.Cut(strings.TrimSpace(*repo), "/")
	if !ok || owner == "" || repoPart == "" || strings.Contains(repoPart, "/") {
		return fmt.Errorf("--repo must be in <owner>/<repo> format, got %q", *repo)
	}
	if strings.TrimSpace(*outDir) == "" {
		return errors.New("--out is required")
	}
	corePortSet := false
	fsFlags.Visit(func(f *flag.Flag) {
		if f.Name == "core-port" {
			corePortSet = true
		}
	})
	if corePortSet {
		if *corePortFlag < 1 || *corePortFlag > ports.MaxPort {
			return fmt.Errorf("--core-port must be between 1 and %d, got %d", ports.MaxPort, *corePortFlag)
		}
		if *apiPortFlag > 0 && *apiPortFlag != *corePortFlag {
			return fmt.Errorf("--core-port (%d) and --api-port (%d) cannot differ", *corePortFlag, *apiPortFlag)
		}
		*apiPortFlag = *corePortFlag
	}
	if *apiPortFlag < 0 || *apiPortFlag > ports.MaxPort {
		return fmt.Errorf("--api-port must be between 0 and %d, got %d", ports.MaxPort, *apiPortFlag)
	}
	if *dashboardPortFlag < 0 || *dashboardPortFlag > ports.MaxPort {
		return fmt.Errorf("--dashboard-port must be between 0 and %d, got %d", ports.MaxPort, *dashboardPortFlag)
	}
	if *apiPortFlag > 0 && *dashboardPortFlag > 0 && *apiPortFlag == *dashboardPortFlag {
		return fmt.Errorf("--api-port and --dashboard-port must be distinct (both set to %d)", *apiPortFlag)
	}

	if _, err := fs.Stat(stamps.FS, selectedTemplate); err != nil {
		return fmt.Errorf("unknown stamp template %q (available: %s): %w", selectedTemplate, strings.Join(available, ", "), err)
	}

	host := strings.TrimSpace(*bindHost)
	if host == "" {
		host = ports.DefaultHost
	}

	targetDir := strings.TrimSpace(*outDir)
	corePort, dashPort, err := resolveStampPorts(targetDir, host, strings.TrimSpace(*projectName), *apiPortFlag, *dashboardPortFlag, *allowPortConflict)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return fmt.Errorf("create output directory %s: %w", targetDir, err)
	}

	data := stampTemplateData{
		ProjectName:    strings.TrimSpace(*projectName),
		Repo:           strings.TrimSpace(*repo),
		DefaultBranch:  strings.TrimSpace(*defaultBranch),
		Image:          strings.TrimSpace(*image),
		OAuthMountPath: strings.TrimSpace(*oauthMount),
		CorePort:       corePort,
	}

	var written []string
	err = fs.WalkDir(stamps.FS, selectedTemplate, func(srcPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}

		rel := strings.TrimPrefix(srcPath, selectedTemplate+"/")
		if rel == "" || rel == srcPath {
			return fmt.Errorf("unexpected template path %s", srcPath)
		}

		raw, err := fs.ReadFile(stamps.FS, srcPath)
		if err != nil {
			return fmt.Errorf("read embedded template %s: %w", srcPath, err)
		}

		tmpl, err := template.New(pathpkg.Base(srcPath)).Option("missingkey=error").Parse(string(raw))
		if err != nil {
			return fmt.Errorf("parse template %s: %w", srcPath, err)
		}

		var rendered bytes.Buffer
		if err := tmpl.Execute(&rendered, data); err != nil {
			return fmt.Errorf("render template %s: %w", srcPath, err)
		}

		destPath := filepath.Join(targetDir, filepath.FromSlash(rel))
		if !*force {
			if _, statErr := os.Stat(destPath); statErr == nil {
				return fmt.Errorf("refusing to overwrite existing %s (pass --force to overwrite)", destPath)
			}
		}
		if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
			return fmt.Errorf("create directory for %s: %w", destPath, err)
		}
		if err := os.WriteFile(destPath, rendered.Bytes(), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", destPath, err)
		}
		written = append(written, destPath)
		return nil
	})
	if err != nil {
		return err
	}

	envPath := filepath.Join(targetDir, ".env")
	if !*force {
		if _, statErr := os.Stat(envPath); statErr == nil {
			return fmt.Errorf("refusing to overwrite existing %s (pass --force to overwrite)", envPath)
		}
	}
	envContent := renderStampDotEnv(data.ProjectName, host, corePort, dashPort)
	if err := os.WriteFile(envPath, []byte(envContent), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", envPath, err)
	}
	written = append(written, envPath)

	factoryYAMLPath := filepath.Join(targetDir, "factory.yaml")
	if _, err := config.Load(factoryYAMLPath); err != nil {
		return fmt.Errorf("validate generated factory.yaml: %w", err)
	}

	for _, p := range written {
		_, _ = fmt.Fprintf(stdout, "wrote %s\n", p)
	}

	coreAddr := ports.FormatHostPort(host, corePort)
	dashAddr := ports.FormatHostPort(host, dashPort)
	_, _ = fmt.Fprintf(stdout, "assigned ports: core API %s (FACTORY_BIND_ADDR=%s), dashboard %s (FACTORY_DASHBOARD_PORT=%d)\n",
		coreAddr, coreAddr, dashAddr, dashPort)
	_, _ = fmt.Fprintf(stdout, "sibling .env scan only sees directories next to %s; factories stamped elsewhere are noticed once they are running\n", filepath.Dir(targetDir))
	return nil
}

func resolveStampPorts(outDir, host, project string, explicitAPI, explicitDash int, allowConflict bool) (int, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	prober := stampPortProber()
	if prober == nil {
		prober = ports.DefaultProber()
	}

	reserved := ports.ScanSiblingReservedPorts(outDir)
	if err := checkExplicitStampPort(ctx, prober, host, project, explicitAPI, "core API", reserved, allowConflict); err != nil {
		return 0, 0, err
	}
	if err := checkExplicitStampPort(ctx, prober, host, project, explicitDash, "dashboard", reserved, allowConflict); err != nil {
		return 0, 0, err
	}

	if explicitAPI > 0 && explicitDash > 0 {
		return explicitAPI, explicitDash, nil
	}

	if explicitAPI == 0 && explicitDash == 0 {
		return prober.AllocatePairExcluding(ctx, host, ports.DefaultCorePort, ports.DefaultDashboardPort, reserved, project)
	}

	if explicitAPI == 0 {
		reserved[explicitDash] = true
		corePort, err := prober.FindFreePort(ctx, host, ports.DefaultCorePort, reserved, project)
		if err != nil {
			return 0, 0, fmt.Errorf("allocate core API port: %w", err)
		}
		return corePort, explicitDash, nil
	}

	reserved[explicitAPI] = true
	dashPort, err := prober.FindFreePort(ctx, host, ports.DefaultDashboardPort, reserved, project)
	if err != nil {
		return 0, 0, fmt.Errorf("allocate dashboard port: %w", err)
	}
	return explicitAPI, dashPort, nil
}

func checkExplicitStampPort(ctx context.Context, prober *ports.Prober, host, project string, port int, what string, reserved map[int]bool, allowConflict bool) error {
	if port <= 0 || allowConflict {
		return nil
	}
	if reserved[port] {
		return fmt.Errorf("%s port %d is already reserved by a sibling factory .env (pass --allow-port-conflict to keep it)", what, port)
	}
	res := prober.CheckPortAvailable(ctx, host, port, project)
	if res.Available {
		return nil
	}
	detail := strings.ToLower(res.Detail)
	// A VPN address that is not configured on this host is not a collision.
	if strings.Contains(detail, "cannot assign requested address") || strings.Contains(detail, "no such device") {
		return nil
	}
	return fmt.Errorf("%s port: %s (pass --allow-port-conflict to keep it)", what, res.Detail)
}

func renderStampDotEnv(projectName, bindHost string, corePort, dashboardPort int) string {
	coreAddr := ports.FormatHostPort(bindHost, corePort)
	var b strings.Builder
	fmt.Fprintf(&b, "# Generated by `factory stamp` for project %s\n", projectName)
	b.WriteString("# Add your secrets below before running `docker compose up -d`. Never commit this file.\n\n")
	fmt.Fprintf(&b, "FACTORY_PROJECT=%s\n", projectName)
	fmt.Fprintf(&b, "FACTORY_BIND_ADDR=%s\n", coreAddr)
	b.WriteString("# FACTORY_CORE_PORT is the published host port. Compose maps it to container port 8080.\n")
	fmt.Fprintf(&b, "FACTORY_CORE_PORT=%d\n", corePort)
	fmt.Fprintf(&b, "FACTORY_VPN_BIND_ADDR=%s\n", bindHost)
	fmt.Fprintf(&b, "FACTORY_DASHBOARD_PORT=%d\n\n", dashboardPort)
	b.WriteString("# Required secrets (uncomment and configure before starting):\n")
	b.WriteString("# FACTORY_GITHUB_TOKEN=github_pat_...\n")
	fmt.Fprintf(&b, "# FACTORY_GITHUB_BOT_LOGIN=factory-bot-%s\n", projectName)
	fmt.Fprintf(&b, "# FACTORY_OPERATORS_JSON='{\"<vpn-op-token>\":{\"actor_id\":\"operator\",\"role\":\"operator\"},\"<hermes-token>\":{\"actor_id\":\"hermes:%s\",\"role\":\"operator\"}}'\n", projectName)
	return b.String()
}
