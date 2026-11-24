package main

import (
	"bytes"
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

	"github.com/Ali4mini/software-factory/deploy/stamps"
	"github.com/Ali4mini/software-factory/internal/config"
)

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
	corePort := fsFlags.Int("core-port", 8080, "host port published to the core container (the process and nginx stay on 8080)")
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
	if *corePort < 1 || *corePort > 65535 {
		return fmt.Errorf("--core-port must be between 1 and 65535, got %d", *corePort)
	}

	if _, err := fs.Stat(stamps.FS, selectedTemplate); err != nil {
		return fmt.Errorf("unknown stamp template %q (available: %s): %w", selectedTemplate, strings.Join(available, ", "), err)
	}

	targetDir := strings.TrimSpace(*outDir)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return fmt.Errorf("create output directory %s: %w", targetDir, err)
	}

	data := stampTemplateData{
		ProjectName:    strings.TrimSpace(*projectName),
		Repo:           strings.TrimSpace(*repo),
		DefaultBranch:  strings.TrimSpace(*defaultBranch),
		Image:          strings.TrimSpace(*image),
		OAuthMountPath: strings.TrimSpace(*oauthMount),
		CorePort:       *corePort,
	}

	var written []string
	err := fs.WalkDir(stamps.FS, selectedTemplate, func(srcPath string, d fs.DirEntry, walkErr error) error {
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

	factoryYAMLPath := filepath.Join(targetDir, "factory.yaml")
	if _, err := config.Load(factoryYAMLPath); err != nil {
		return fmt.Errorf("validate generated factory.yaml: %w", err)
	}

	for _, p := range written {
		_, _ = fmt.Fprintf(stdout, "wrote %s\n", p)
	}
	return nil
}
