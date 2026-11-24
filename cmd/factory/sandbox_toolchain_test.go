package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/hermes"
)

func TestStamp_AutoDetectsNodeAndPythonAndBuildsSandboxImage(t *testing.T) {
	repoDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repoDir, "frontend"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, "backend"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "frontend", "package.json"), []byte(`{"name":"web","engines":{"node":">=18"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "frontend", ".nvmrc"), []byte("20.12.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "backend", "pyproject.toml"), []byte("[project]\nrequires-python = \">=3.11\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "backend", "Dockerfile"), []byte("FROM python:3.12-slim-bookworm\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var builtDir, builtTag string
	origBuilder := stampImageBuilder
	stampImageBuilder = func(_ context.Context, dockerfileDir, imageTag string, _, _ io.Writer) error {
		builtDir = dockerfileDir
		builtTag = imageTag
		return nil
	}
	t.Cleanup(func() { stampImageBuilder = origBuilder })

	outDir := filepath.Join(t.TempDir(), "stamped-komak")
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"stamp",
		"--template", "web",
		"--project", "komak",
		"--repo", "acme/komak",
		"--repo-dir", repoDir,
		"--out", outDir,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("stamp exited %d, stderr=%s", code, stderr.String())
	}

	cfg, err := config.Load(filepath.Join(outDir, "factory.yaml"))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if cfg.Sandbox.Image != "factory-komak-sandbox:latest" {
		t.Fatalf("expected sandbox.image=factory-komak-sandbox:latest, got %q", cfg.Sandbox.Image)
	}

	dfBytes, err := os.ReadFile(filepath.Join(outDir, ".devcontainer", "Dockerfile"))
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	df := string(dfBytes)
	for _, want := range []string{"FROM python:3.12-slim-bookworm", "node:20.12.0-bookworm-slim", "USER dev"} {
		if !strings.Contains(df, want) {
			t.Fatalf("Dockerfile missing %q:\n%s", want, df)
		}
	}

	dcBytes, err := os.ReadFile(filepath.Join(outDir, ".devcontainer", "devcontainer.json"))
	if err != nil {
		t.Fatalf("read devcontainer.json: %v", err)
	}
	if !strings.Contains(string(dcBytes), `"factory-komak-sandbox:latest"`) {
		t.Fatalf("devcontainer.json missing sandbox image:\n%s", string(dcBytes))
	}

	if builtTag != "factory-komak-sandbox:latest" {
		t.Fatalf("expected builder to be called with tag factory-komak-sandbox:latest, got %q", builtTag)
	}
	if builtDir != filepath.Join(outDir, ".devcontainer") {
		t.Fatalf("expected builder dir %q, got %q", filepath.Join(outDir, ".devcontainer"), builtDir)
	}

	composeBytes, err := os.ReadFile(filepath.Join(outDir, "docker-compose.yml"))
	if err != nil {
		t.Fatalf("read docker-compose.yml: %v", err)
	}
	if !strings.Contains(string(composeBytes), "./.devcontainer:/etc/factory/.devcontainer:ro") {
		t.Fatalf("expected stamped docker-compose.yml to mount .devcontainer read-only:\n%s", string(composeBytes))
	}
}

func TestStamp_PythonOnlyRepoDoesNotInjectNode(t *testing.T) {
	repoDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(repoDir, "pyproject.toml"), []byte("[project]\nrequires-python = \">=3.12\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(t.TempDir(), "stamped-pyonly")
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"stamp",
		"--template", "web",
		"--project", "pyapi",
		"--repo", "acme/pyapi",
		"--repo-dir", repoDir,
		"--skip-sandbox-build",
		"--out", outDir,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("stamp exited %d, stderr=%s", code, stderr.String())
	}

	cfg, err := config.Load(filepath.Join(outDir, "factory.yaml"))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if cfg.Verify.Test != "pytest" {
		t.Fatalf("expected python verify.test=pytest, got %q", cfg.Verify.Test)
	}

	dfBytes, err := os.ReadFile(filepath.Join(outDir, ".devcontainer", "Dockerfile"))
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	df := string(dfBytes)
	if !strings.Contains(df, "FROM python:3.12-slim-bookworm") {
		t.Fatalf("expected python base image:\n%s", df)
	}
	if strings.Contains(df, "COPY --from=node:") {
		t.Fatalf("Python-only repo must NOT inject node into Dockerfile:\n%s", df)
	}
}

func TestStamp_WebTemplateAlwaysSetsSandboxImageAndSupportsOverrides(t *testing.T) {
	outDir := filepath.Join(t.TempDir(), "stamped-overrides")
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"stamp",
		"--template", "web",
		"--project", "my-app",
		"--repo", "acme/my-app",
		"--toolchains", "python@3.11,node@20",
		"--extra-packages", "libpq-dev,jq",
		"--out", outDir,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("stamp exited %d, stderr=%s", code, stderr.String())
	}

	cfg, err := config.Load(filepath.Join(outDir, "factory.yaml"))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if strings.TrimSpace(cfg.Sandbox.Image) == "" {
		t.Fatalf("expected non-empty sandbox.image after stamp")
	}
	if len(cfg.Sandbox.Toolchains) != 2 || cfg.Sandbox.Toolchains[0] != "python@3.11" {
		t.Fatalf("expected sandbox.toolchains persisted, got %v", cfg.Sandbox.Toolchains)
	}
	if len(cfg.Sandbox.ExtraPackages) != 2 || cfg.Sandbox.ExtraPackages[0] != "libpq-dev" {
		t.Fatalf("expected sandbox.extra_packages persisted, got %v", cfg.Sandbox.ExtraPackages)
	}

	dfBytes, err := os.ReadFile(filepath.Join(outDir, ".devcontainer", "Dockerfile"))
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	df := string(dfBytes)
	for _, want := range []string{"FROM python:3.11-slim-bookworm", "node:20-bookworm-slim", "libpq-dev", "jq"} {
		if !strings.Contains(df, want) {
			t.Fatalf("Dockerfile missing %q:\n%s", want, df)
		}
	}
}

type fakeDoctorInspector struct {
	exists   bool
	versions map[string]string
}

func (f *fakeDoctorInspector) ImageExists(_ context.Context, _ string) (bool, error) {
	return f.exists, nil
}

func (f *fakeDoctorInspector) ProbeBinary(_ context.Context, _, binary string) (string, error) {
	if v, ok := f.versions[binary]; ok {
		return v, nil
	}
	return "", errors.New("not found")
}

func TestDoctor_SandboxPreflightReportsMissingBinaryByNameAndPassesWhenPresent(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "factory.yaml")
	rawCfg := `api_version: v1
project:
  name: komak
  repo: acme/komak
  default_branch: main
sandbox:
  devcontainer_dir: .devcontainer
  image: factory-komak-sandbox:latest
verify:
  build: "cd frontend && npm run build"
  test: "cd backend && pytest -q"
  lint: "cd frontend && npm run lint"
crew:
  max_rounds_per_tier: 2
  planner:
    plugin: builtin/planner
    tiers: [{ model: sol-6.2 }]
  coder:
    plugin: builtin/coder
    tiers: [{ model: sol-6.2 }]
  reviewer:
    plugin: builtin/reviewer
    tiers: [{ model: sol-6.2 }]
  release:
    plugin: builtin/release
`
	if err := os.WriteFile(cfgPath, []byte(rawCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	origInsp := doctorSandboxInspector
	t.Cleanup(func() { doctorSandboxInspector = origInsp })

	t.Run("missing_pytest_reported_by_name", func(t *testing.T) {
		doctorSandboxInspector = &fakeDoctorInspector{
			exists:   true,
			versions: map[string]string{"npm": "10.5.0"},
		}
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{"doctor", "--config", cfgPath, "--sandbox-only", "--json"}, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("expected doctor to fail when pytest is missing, stdout=%s", stdout.String())
		}
		var rep hermes.DoctorReport
		if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
			t.Fatalf("unmarshal doctor JSON: %v\n%s", err, stdout.String())
		}
		if rep.OK {
			t.Fatalf("expected OK=false")
		}
		foundMissing := false
		for _, c := range rep.Checks {
			if c.Name == "sandbox_verify_tools" && !c.Passed && strings.Contains(c.Detail, `"pytest"`) {
				foundMissing = true
			}
		}
		if !foundMissing {
			t.Fatalf("expected sandbox_verify_tools check naming pytest, got %+v", rep.Checks)
		}
	})

	t.Run("all_verify_tools_present_passes", func(t *testing.T) {
		doctorSandboxInspector = &fakeDoctorInspector{
			exists:   true,
			versions: map[string]string{"npm": "10.5.0", "pytest": "pytest 8.3.0"},
		}
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{"doctor", "--config", cfgPath, "--sandbox-only"}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("expected doctor to pass, code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), "[PASS] sandbox_image") || !strings.Contains(stdout.String(), "[PASS] sandbox_verify_tools") {
			t.Fatalf("expected PASS lines for sandbox checks, got:\n%s", stdout.String())
		}
	})

	t.Run("configured_sandbox_toolchains_checked", func(t *testing.T) {
		tcCfgPath := filepath.Join(dir, "factory-tc.yaml")
		tcRaw := strings.Replace(rawCfg, "image: factory-komak-sandbox:latest", "image: factory-komak-sandbox:latest\n  toolchains:\n    - go@1.22", 1)
		if err := os.WriteFile(tcCfgPath, []byte(tcRaw), 0o644); err != nil {
			t.Fatal(err)
		}
		doctorSandboxInspector = &fakeDoctorInspector{
			exists:   true,
			versions: map[string]string{"npm": "10.5.0", "pytest": "pytest 8.3.0"}, // go is missing
		}
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{"doctor", "--config", tcCfgPath, "--sandbox-only"}, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("expected doctor to fail when configured sandbox.toolchains binary 'go' is missing, stdout=%s", stdout.String())
		}
		if !strings.Contains(stdout.String(), `"go"`) {
			t.Fatalf("expected missing 'go' in doctor output:\n%s", stdout.String())
		}
	})
}
