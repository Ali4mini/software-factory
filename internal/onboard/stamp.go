package onboard

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/Ali4mini/software-factory/deploy/stamps"
	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/ports"
	"github.com/Ali4mini/software-factory/internal/toolchain"
)

type stampTemplateData struct {
	ProjectName     string
	Repo            string
	DefaultBranch   string
	Image           string
	SandboxImage    string
	Toolchains      []string
	ExtraPackages   []string
	VerifyBuild     string
	VerifyTest      string
	VerifyLint      string
	OAuthMountPath  string
	CorePort        int
	CoreCPULimit    string
	CoreMemoryLimit string
}

// StampConfig configures idempotent project stamping during onboarding.
type StampConfig struct {
	Template      string
	ProjectName   string
	Repo          string
	DefaultBranch string
	OutDir        string
	Image         string
	OAuthMount    string
	BindHost      string
	ExplicitAPI   int
	ExplicitDash  int
	PortProber    *ports.Prober
}

// StampResult summarizes what files were written or preserved and which ports were assigned.
type StampResult struct {
	Written       []string
	Preserved     []string
	BindHost      string
	CorePort      int
	DashboardPort int
}

// StampProjectIdempotent stamps the selected template into cfg.OutDir without clobbering
// existing files on re-run, validates factory.yaml, and assigns or preserves distinct host ports.
func StampProjectIdempotent(ctx context.Context, cfg StampConfig) (StampResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	host := strings.TrimSpace(cfg.BindHost)
	if host == "" {
		host = ports.DefaultHost
	}

	// Preserve existing ports from <OutDir>/.env on re-run if not explicitly overridden.
	existingEnv, _ := ports.ParseDotEnv(filepath.Join(cfg.OutDir, ".env"))
	if existingHost := strings.TrimSpace(existingEnv["FACTORY_VPN_BIND_ADDR"]); existingHost != "" && strings.TrimSpace(cfg.BindHost) == "" {
		host = existingHost
	}

	explicitAPI := cfg.ExplicitAPI
	explicitDash := cfg.ExplicitDash
	reusingExistingPorts := false
	if explicitAPI == 0 {
		if p, ok := parsePortFromEnv(existingEnv["FACTORY_CORE_PORT"], existingEnv["FACTORY_BIND_ADDR"]); ok {
			explicitAPI = p
			reusingExistingPorts = true
		}
	}
	if explicitDash == 0 {
		if p, ok := parsePortFromEnv(existingEnv["FACTORY_DASHBOARD_PORT"], ""); ok {
			explicitDash = p
			reusingExistingPorts = true
		}
	}

	corePort, dashPort, err := resolveOnboardPorts(ctx, cfg.OutDir, host, cfg.ProjectName, explicitAPI, explicitDash, reusingExistingPorts, cfg.PortProber)
	if err != nil {
		return StampResult{}, err
	}

	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		return StampResult{}, fmt.Errorf("create output directory %s: %w", cfg.OutDir, err)
	}

	image := strings.TrimSpace(cfg.Image)
	if image == "" {
		image = "software-factory:latest"
	}

	cleanProject := strings.TrimSpace(cfg.ProjectName)
	data := stampTemplateData{
		ProjectName:    cleanProject,
		Repo:           strings.TrimSpace(cfg.Repo),
		DefaultBranch:  strings.TrimSpace(cfg.DefaultBranch),
		Image:          image,
		SandboxImage:   toolchain.DefaultSandboxImage(cleanProject),
		VerifyBuild:    "npm run build",
		VerifyTest:     "npm test",
		VerifyLint:     "npm run lint",
		OAuthMountPath: strings.TrimSpace(cfg.OAuthMount),
		CorePort:       corePort,
	}

	res := StampResult{
		BindHost:      host,
		CorePort:      corePort,
		DashboardPort: dashPort,
	}

	selectedTemplate := strings.TrimSpace(cfg.Template)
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

		destPath := filepath.Join(cfg.OutDir, filepath.FromSlash(rel))
		if _, statErr := os.Stat(destPath); statErr == nil {
			res.Preserved = append(res.Preserved, destPath)
			return nil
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

		if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
			return fmt.Errorf("create directory for %s: %w", destPath, err)
		}
		if err := os.WriteFile(destPath, rendered.Bytes(), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", destPath, err)
		}
		res.Written = append(res.Written, destPath)
		return nil
	})
	if err != nil {
		return res, err
	}

	factoryYAMLPath := filepath.Join(cfg.OutDir, "factory.yaml")
	if _, err := config.Load(factoryYAMLPath); err != nil {
		return res, fmt.Errorf("validate factory.yaml: %w", err)
	}

	return res, nil
}

func resolveOnboardPorts(ctx context.Context, outDir, host, project string, explicitAPI, explicitDash int, reusingExisting bool, prober *ports.Prober) (int, int, error) {
	if prober == nil {
		prober = ports.DefaultProber()
	}

	reserved := ports.ScanSiblingReservedPorts(outDir)

	// When both ports are already preserved from this project's existing .env, keep them as-is
	// (doctor checks will still validate port availability).
	if reusingExisting && explicitAPI > 0 && explicitDash > 0 {
		return explicitAPI, explicitDash, nil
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
