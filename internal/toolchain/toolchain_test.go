package toolchain

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
)

func TestDetectRepo_NodeAndPythonMonorepoWithDockerfileAndManifests(t *testing.T) {
	repoDir := t.TempDir()

	// Frontend: package.json + .nvmrc
	frontendDir := filepath.Join(repoDir, "frontend")
	if err := os.MkdirAll(frontendDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(frontendDir, "package.json"), []byte(`{
  "name": "komak-web",
  "engines": { "node": ">=18.0.0" }
}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(frontendDir, ".nvmrc"), []byte("v20.11.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Backend: pyproject.toml + Dockerfile (Dockerfile is strongest version signal)
	backendDir := filepath.Join(repoDir, "backend")
	if err := os.MkdirAll(backendDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backendDir, "pyproject.toml"), []byte(`
[project]
name = "komak-api"
requires-python = ">=3.11"
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backendDir, "Dockerfile"), []byte(`
FROM python:3.12-slim-bookworm AS base
WORKDIR /app
`), 0o644); err != nil {
		t.Fatal(err)
	}

	dt, err := DetectRepo(repoDir, Overrides{})
	if err != nil {
		t.Fatalf("DetectRepo: %v", err)
	}

	toolsByName := map[string]ToolSpec{}
	for _, spec := range dt.Tools {
		toolsByName[spec.Name] = spec
	}

	py, ok := toolsByName["python"]
	if !ok {
		t.Fatalf("expected python to be detected, got %+v", dt.Tools)
	}
	if py.Version != "3.12" {
		t.Fatalf("expected python version 3.12 from Dockerfile (strongest signal), got %q (source=%s)", py.Version, py.Source)
	}

	node, ok := toolsByName["node"]
	if !ok {
		t.Fatalf("expected node to be detected, got %+v", dt.Tools)
	}
	if node.Version != "20.11.0" {
		t.Fatalf("expected node version 20.11.0 from .nvmrc (stronger than package.json engines), got %q (source=%s)", node.Version, node.Source)
	}

	MergeVerifyTools(dt, config.VerifyConfig{
		Build: "cd frontend && npm run build",
		Test:  "cd backend && pytest -q",
		Lint:  "cd frontend && npm run lint && cd ../backend && ruff check .",
	})

	df := GenerateDockerfile("komak", dt)
	for _, want := range []string{
		"FROM python:3.12-slim-bookworm",
		"COPY --from=node:20.11.0-bookworm-slim",
		"pip install --no-cache-dir pytest ruff",
		"USER dev",
		"WORKDIR /workspace",
	} {
		if !strings.Contains(df, want) {
			t.Fatalf("generated Dockerfile missing %q:\n%s", want, df)
		}
	}

	dc := GenerateDevcontainerJSON("komak", DefaultSandboxImage("komak"))
	var parsed struct {
		Name  string `json:"name"`
		Image string `json:"image"`
		Build struct {
			Dockerfile string `json:"dockerfile"`
		} `json:"build"`
	}
	if err := json.Unmarshal([]byte(dc), &parsed); err != nil {
		t.Fatalf("invalid devcontainer.json: %v\n%s", err, dc)
	}
	if parsed.Image != "factory-komak-sandbox:latest" {
		t.Fatalf("unexpected devcontainer.json image: %q", parsed.Image)
	}
	if parsed.Build.Dockerfile != "Dockerfile" {
		t.Fatalf("unexpected devcontainer.json dockerfile: %q", parsed.Build.Dockerfile)
	}
}

func TestDetectRepo_GoRubyRustAndOperatorOverrides(t *testing.T) {
	repoDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(repoDir, "go.mod"), []byte("module example.com/app\n\ngo 1.23.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "Gemfile"), []byte("source 'https://rubygems.org'\nruby '3.3.4'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "Cargo.toml"), []byte("[package]\nname = \"x\"\nrust-version = \"1.79\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	dt, err := DetectRepo(repoDir, Overrides{
		Tools:         []string{"go@1.24", "python@3.11"},
		ExtraPackages: []string{"libpq-dev", "ffmpeg", "libpq-dev"},
	})
	if err != nil {
		t.Fatalf("DetectRepo: %v", err)
	}

	got := map[string]ToolSpec{}
	for _, s := range dt.Tools {
		got[s.Name] = s
	}
	if got["go"].Version != "1.24" || got["go"].Source != "override" {
		t.Fatalf("expected operator override go@1.24, got %+v", got["go"])
	}
	if got["python"].Version != "3.11" || got["python"].Source != "override" {
		t.Fatalf("expected operator override python@3.11, got %+v", got["python"])
	}
	if got["ruby"].Version != "3.3.4" {
		t.Fatalf("expected ruby 3.3.4, got %+v", got["ruby"])
	}
	if got["rust"].Version != "1.79" {
		t.Fatalf("expected rust 1.79, got %+v", got["rust"])
	}
	if !slices.Equal(dt.ExtraPackages, []string{"libpq-dev", "ffmpeg"}) {
		t.Fatalf("unexpected extra packages: %v", dt.ExtraPackages)
	}

	df := GenerateDockerfile("multi", dt)
	if !strings.Contains(df, "libpq-dev") || !strings.Contains(df, "ffmpeg") {
		t.Fatalf("expected extra_packages in Dockerfile:\n%s", df)
	}
}

func TestExtractVerifyBinaries(t *testing.T) {
	v := config.VerifyConfig{
		Build: "cd frontend && NODE_ENV=production npm run build",
		Test:  "FOO=1 BAR=2 pytest -q && go test ./...",
		Lint:  "find . -name '*.cpp' -print0 | xargs -0 -r clang-tidy -p build",
		Custom: []config.VerifyCustomCheck{
			{Name: "shell", Command: `sh -c "cd api && python3 -m unittest"`},
			{Name: "wrapper", Command: "./gradlew testDebugUnitTest && timeout 30s env CI=1 ruff check ."},
		},
	}

	bins := ExtractVerifyBinaries(v)
	want := []string{"npm", "pytest", "go", "find", "clang-tidy", "python3", "ruff"}
	if !slices.Equal(bins, want) {
		t.Fatalf("ExtractVerifyBinaries = %v, want %v", bins, want)
	}
}

type fakeInspector struct {
	exists   bool
	existErr error
	versions map[string]string
}

func (f *fakeInspector) ImageExists(_ context.Context, _ string) (bool, error) {
	return f.exists, f.existErr
}

func (f *fakeInspector) ProbeBinary(_ context.Context, _, binary string) (string, error) {
	if v, ok := f.versions[binary]; ok {
		return v, nil
	}
	return "", errors.New("exit status 127")
}

func TestCheckSandboxImage(t *testing.T) {
	ctx := context.Background()

	t.Run("unconfigured", func(t *testing.T) {
		res := CheckSandboxImage(ctx, &fakeInspector{exists: true}, "", []string{"node"})
		if res.Configured || res.Ready || !strings.Contains(res.Reason, "no sandbox image configured") {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("image_missing", func(t *testing.T) {
		res := CheckSandboxImage(ctx, &fakeInspector{exists: false}, "factory-demo-sandbox:latest", []string{"node"})
		if !res.Configured || res.ImagePresent || res.Ready {
			t.Fatalf("unexpected result: %+v", res)
		}
		if !strings.Contains(res.Reason, "not built locally") {
			t.Fatalf("expected not built reason, got %q", res.Reason)
		}
	})

	t.Run("missing_verify_binary_named", func(t *testing.T) {
		insp := &fakeInspector{
			exists:   true,
			versions: map[string]string{"node": "v20.11.0", "npm": "10.2.4"},
		}
		res := CheckSandboxImage(ctx, insp, "factory-demo-sandbox:latest", []string{"node", "npm", "pytest"})
		if res.Ready {
			t.Fatalf("expected Ready=false when pytest is missing: %+v", res)
		}
		if !slices.Equal(res.MissingBinaries, []string{"pytest"}) {
			t.Fatalf("expected missing=[pytest], got %v", res.MissingBinaries)
		}
		if !strings.Contains(res.Reason, `"pytest"`) {
			t.Fatalf("expected reason to name missing binary pytest, got %q", res.Reason)
		}
	})

	t.Run("all_present", func(t *testing.T) {
		insp := &fakeInspector{
			exists:   true,
			versions: map[string]string{"node": "v20.11.0", "pytest": "pytest 8.3.0"},
		}
		res := CheckSandboxImage(ctx, insp, "factory-demo-sandbox:latest", []string{"node", "pytest"})
		if !res.Ready || !res.ImagePresent || len(res.MissingBinaries) != 0 {
			t.Fatalf("expected Ready=true, got %+v", res)
		}
	})
}

func TestDetectRepo_AnchoredDockerTagsRustChannelAndPriorityFallback(t *testing.T) {
	repoDir := t.TempDir()

	// FROM node:lts-alpine3.20 must NOT parse 3.20; FROM python:latest must let pyproject.toml fill 3.11;
	// rust-toolchain.toml channel="stable" must NOT emit rust:stable-slim-bookworm.
	if err := os.WriteFile(filepath.Join(repoDir, "Dockerfile"), []byte(
		"FROM node:lts-alpine3.20 AS fe\nFROM python:bookworm-20241104 AS be\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "pyproject.toml"), []byte(
		"[project]\nrequires-python = \">=3.11\"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "rust-toolchain.toml"), []byte(
		"[toolchain]\nchannel = \"stable\"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	dt, err := DetectRepo(repoDir, Overrides{})
	if err != nil {
		t.Fatalf("DetectRepo: %v", err)
	}
	got := map[string]ToolSpec{}
	for _, s := range dt.Tools {
		got[s.Name] = s
	}
	if got["node"].Version != "22" {
		t.Fatalf("expected node default 22 (not 3.20 from alpine3.20), got %+v", got["node"])
	}
	if got["python"].Version != "3.11" {
		t.Fatalf("expected python 3.11 from pyproject.toml fallback (not 20241104 or default 3.12), got %+v", got["python"])
	}
	if got["rust"].Version != "1.80" {
		t.Fatalf("expected rust numeric default 1.80 (not 'stable'), got %+v", got["rust"])
	}
}

func TestGenerateDockerfile_PythonRubyRustPermsAndUnknownToolRejected(t *testing.T) {
	if _, err := ParseToolSpec("unknownlang@1.0"); err == nil {
		t.Fatalf("expected unknown toolchain to be rejected by ParseToolSpec")
	}

	dt, err := DetectRepo("", Overrides{Tools: []string{"python@3.12", "ruby@3.3", "rust@1.80"}})
	if err != nil {
		t.Fatalf("DetectRepo: %v", err)
	}
	df := GenerateDockerfile("polyglot", dt)
	for _, want := range []string{
		"FROM python:3.12-slim-bookworm",
		"ruby-full",
		"COPY --from=rust:1.80-slim-bookworm /usr/local/cargo /usr/local/cargo",
		"chown -R dev:dev /usr/local/cargo /usr/local/rustup",
	} {
		if !strings.Contains(df, want) {
			t.Fatalf("Dockerfile missing %q:\n%s", want, df)
		}
	}
}

func TestImageNotFoundStderrClassificationAndRequiredPreflightBinaries(t *testing.T) {
	if !isImageNotFoundStderr("Error: No such image: factory-x:latest") {
		t.Fatal("expected No such image to be classified as not found")
	}
	if !isImageNotFoundStderr("Error response from daemon: No such object: factory-x:latest") {
		t.Fatal("expected No such object to be classified as not found")
	}
	if isImageNotFoundStderr("permission denied while trying to connect to the Docker daemon socket") {
		t.Fatal("permission denied must NOT be classified as image not found")
	}
	if isImageNotFoundStderr("Cannot connect to the Docker daemon at unix:///var/run/docker.sock") {
		t.Fatal("daemon connection error must NOT be classified as image not found")
	}

	bins := RequiredPreflightBinaries(&config.Config{
		Sandbox: config.SandboxConfig{Toolchains: []string{"go@1.22", "rust@1.80"}},
		Verify:  config.VerifyConfig{Test: "pytest -q", Lint: "ruff check ."},
	})
	for _, want := range []string{"pytest", "ruff", "go", "cargo"} {
		if !slices.Contains(bins, want) {
			t.Fatalf("expected RequiredPreflightBinaries to contain %q, got %v", want, bins)
		}
	}
}
