package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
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
	CoreCPULimit    string
	CoreMemoryLimit string
}

func runStamp(args []string, stdout, stderr io.Writer) error {
	fsFlags := flag.NewFlagSet("stamp", flag.ContinueOnError)
	fsFlags.SetOutput(stderr)

	tmplName := fsFlags.String("template", "web", "project stamp template name (e.g. web)")
	projectName := fsFlags.String("project", "", "project name (required)")
	repo := fsFlags.String("repo", "", "GitHub repository in owner/repo format (required)")
	outDir := fsFlags.String("out", "", "output directory for stamped files (required)")
	defaultBranch := fsFlags.String("default-branch", "main", "repository default branch")
	image := fsFlags.String("image", "software-factory:latest", "factory core container image")
	oauthMount := fsFlags.String("oauth-mount", "", "optional host path for read-only OAuth credentials")
	force := fsFlags.Bool("force", false, "overwrite existing files in --out")

	if err := fsFlags.Parse(args); err != nil {
		return err
	}

	selectedTemplate := strings.TrimSpace(*tmplName)
	if selectedTemplate == "" {
		return errors.New("--template is required")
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

	entries, err := fs.ReadDir(stamps.FS, selectedTemplate)
	if err != nil {
		return fmt.Errorf("unknown stamp template %q: %w", selectedTemplate, err)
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
	}

	written := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		srcPath := selectedTemplate + "/" + entry.Name()
		raw, err := fs.ReadFile(stamps.FS, srcPath)
		if err != nil {
			return fmt.Errorf("read embedded template %s: %w", srcPath, err)
		}

		tmpl, err := template.New(entry.Name()).Option("missingkey=error").Parse(string(raw))
		if err != nil {
			return fmt.Errorf("parse template %s: %w", srcPath, err)
		}

		var rendered bytes.Buffer
		if err := tmpl.Execute(&rendered, data); err != nil {
			return fmt.Errorf("render template %s: %w", srcPath, err)
		}

		destPath := filepath.Join(targetDir, entry.Name())
		if !*force {
			if _, statErr := os.Stat(destPath); statErr == nil {
				return fmt.Errorf("refusing to overwrite existing %s (pass --force to overwrite)", destPath)
			}
		}
		if err := os.WriteFile(destPath, rendered.Bytes(), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", destPath, err)
		}
		written = append(written, destPath)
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
