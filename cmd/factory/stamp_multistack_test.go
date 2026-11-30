package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/risk"
	"gopkg.in/yaml.v3"
)

func TestStamp_AndroidAndCppTemplatesProduceValidConfigsAndCacheVolumes(t *testing.T) {
	t.Run("android", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "stamped-android")

		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"stamp",
			"--template", "android",
			"--project", "pilot-android",
			"--repo", "acme/pilot-android",
			"--out", outDir,
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("stamp android exited %d, stderr=%s", code, stderr.String())
		}

		factoryYAMLPath := filepath.Join(outDir, "factory.yaml")
		cfg, err := config.Load(factoryYAMLPath)
		if err != nil {
			raw, _ := os.ReadFile(factoryYAMLPath)
			t.Fatalf("stamped android factory.yaml failed config.Load(): %v\n---\n%s", err, string(raw))
		}
		if cfg.Project.Name != "pilot-android" || cfg.Project.Repo != "acme/pilot-android" {
			t.Fatalf("unexpected project metadata: %+v", cfg.Project)
		}
		if strings.TrimSpace(cfg.Sandbox.Image) == "" {
			t.Fatalf("expected non-empty sandbox.image for android stamp")
		}
		if !strings.Contains(cfg.Verify.Build, "./gradlew assembleDebug") {
			t.Fatalf("expected android verify.build to run ./gradlew assembleDebug, got %q", cfg.Verify.Build)
		}
		if !strings.Contains(cfg.Verify.Test, "./gradlew testDebugUnitTest") {
			t.Fatalf("expected android verify.test to run ./gradlew testDebugUnitTest, got %q", cfg.Verify.Test)
		}
		if !strings.Contains(cfg.Verify.Lint, "./gradlew lintDebug") {
			t.Fatalf("expected android verify.lint to run ./gradlew lintDebug, got %q", cfg.Verify.Lint)
		}

		for _, riskyFile := range []string{
			"app/src/main/AndroidManifest.xml",
			"app/build.gradle.kts",
			"settings.gradle.kts",
			"app/proguard-rules.pro",
			"signing/release.keystore",
			"factory.yaml",
		} {
			res := risk.Evaluate(cfg.RiskPolicy, risk.EvalInput{ChangedFiles: []string{riskyFile}})
			if res.Level != "high" {
				t.Fatalf("expected %q to trigger high risk under android risk_policy, got %+v", riskyFile, res)
			}
		}

		dockerfilePath := filepath.Join(outDir, ".devcontainer", "Dockerfile")
		dfBytes, err := os.ReadFile(dockerfilePath)
		if err != nil {
			t.Fatalf("read android .devcontainer/Dockerfile: %v", err)
		}
		dfText := string(dfBytes)
		for _, want := range []string{"17", "cmdline-tools", "sdkmanager", "GRADLE_USER_HOME=/cache/gradle", "USER "} {
			if !strings.Contains(dfText, want) {
				t.Fatalf("android Dockerfile missing %q:\n%s", want, dfText)
			}
		}
		assertNoBakedSecrets(t, dockerfilePath, dfText)

		composePath := filepath.Join(outDir, "docker-compose.yml")
		assertComposeWithCacheAndDashboard(t, composePath, "factory-pilot-android", "gradle_cache", "/cache/gradle")

		readmePath := filepath.Join(outDir, "README.md")
		readmeBytes, err := os.ReadFile(readmePath)
		if err != nil {
			t.Fatalf("read android README.md: %v", err)
		}
		readmeText := string(readmeBytes)
		if !strings.Contains(readmeText, "pilot-android") || !strings.Contains(readmeText, "gradle_cache") {
			t.Fatalf("expected android README.md to document project and gradle_cache, got:\n%s", readmeText)
		}
	})

	t.Run("cpp", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "stamped-cpp")

		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"stamp",
			"--template", "cpp",
			"--project", "pilot-cpp",
			"--repo", "acme/pilot-cpp",
			"--out", outDir,
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("stamp cpp exited %d, stderr=%s", code, stderr.String())
		}

		factoryYAMLPath := filepath.Join(outDir, "factory.yaml")
		cfg, err := config.Load(factoryYAMLPath)
		if err != nil {
			raw, _ := os.ReadFile(factoryYAMLPath)
			t.Fatalf("stamped cpp factory.yaml failed config.Load(): %v\n---\n%s", err, string(raw))
		}
		if cfg.Project.Name != "pilot-cpp" || cfg.Project.Repo != "acme/pilot-cpp" {
			t.Fatalf("unexpected project metadata: %+v", cfg.Project)
		}
		if strings.TrimSpace(cfg.Sandbox.Image) == "" {
			t.Fatalf("expected non-empty sandbox.image for cpp stamp")
		}
		if !strings.Contains(cfg.Verify.Build, "cmake -S . -B build -G Ninja") || !strings.Contains(cfg.Verify.Build, "cmake --build build") {
			t.Fatalf("expected cpp verify.build to use cmake+Ninja, got %q", cfg.Verify.Build)
		}
		if !strings.Contains(cfg.Verify.Test, "ctest --test-dir build --output-on-failure") {
			t.Fatalf("expected cpp verify.test to run ctest, got %q", cfg.Verify.Test)
		}
		if !strings.Contains(cfg.Verify.Lint, "clang-tidy") {
			t.Fatalf("expected cpp verify.lint to run clang-tidy, got %q", cfg.Verify.Lint)
		}

		var foundSanitizer bool
		for _, chk := range cfg.Verify.Custom {
			if chk.Name == "sanitizers" {
				foundSanitizer = true
				if !strings.Contains(chk.Command, "-fsanitize=address,undefined") ||
					!strings.Contains(chk.Command, "build-san") ||
					!strings.Contains(chk.Command, "ctest --test-dir build-san --output-on-failure") {
					t.Fatalf("unexpected sanitizers custom verify command: %q", chk.Command)
				}
			}
		}
		if !foundSanitizer {
			t.Fatalf("expected cpp factory.yaml verify.custom to include 'sanitizers' check, got %+v", cfg.Verify.Custom)
		}

		for _, riskyFile := range []string{
			"CMakeLists.txt",
			"cmake/sanitizers.cmake",
			"src/security/auth.cpp",
			"src/crypto/cipher.c",
			".devcontainer/Dockerfile",
		} {
			res := risk.Evaluate(cfg.RiskPolicy, risk.EvalInput{ChangedFiles: []string{riskyFile}})
			if res.Level != "high" {
				t.Fatalf("expected %q to trigger high risk under cpp risk_policy, got %+v", riskyFile, res)
			}
		}

		dockerfilePath := filepath.Join(outDir, ".devcontainer", "Dockerfile")
		dfBytes, err := os.ReadFile(dockerfilePath)
		if err != nil {
			t.Fatalf("read cpp .devcontainer/Dockerfile: %v", err)
		}
		dfText := string(dfBytes)
		for _, want := range []string{"clang", "gcc", "cmake", "ninja", "clang-tidy", "ccache", "CCACHE_DIR=/cache/ccache", "USER "} {
			if !strings.Contains(dfText, want) {
				t.Fatalf("cpp Dockerfile missing %q:\n%s", want, dfText)
			}
		}
		assertNoBakedSecrets(t, dockerfilePath, dfText)

		composePath := filepath.Join(outDir, "docker-compose.yml")
		assertComposeWithCacheAndDashboard(t, composePath, "factory-pilot-cpp", "ccache_data", "/cache/ccache")

		readmePath := filepath.Join(outDir, "README.md")
		readmeBytes, err := os.ReadFile(readmePath)
		if err != nil {
			t.Fatalf("read cpp README.md: %v", err)
		}
		readmeText := string(readmeBytes)
		if !strings.Contains(readmeText, "pilot-cpp") || !strings.Contains(readmeText, "ccache_data") || !strings.Contains(readmeText, "sanitizers") {
			t.Fatalf("expected cpp README.md to document project, ccache_data, and sanitizers, got:\n%s", readmeText)
		}
	})

	t.Run("unknown_template_rejected", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "stamped-unknown")
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"stamp",
			"--template", "rust",
			"--project", "pilot-rust",
			"--repo", "acme/pilot-rust",
			"--out", outDir,
		}, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("expected unknown template to fail, stdout=%s", stdout.String())
		}
		errOut := stderr.String()
		for _, want := range []string{"web", "android", "cpp"} {
			if !strings.Contains(errOut, want) {
				t.Fatalf("expected error output to list %q, got:\n%s", want, errOut)
			}
		}
	})

	t.Run("oauth_mount_and_force_overwrite_subdirectories", func(t *testing.T) {
		for _, tmpl := range []string{"android", "cpp"} {
			outDir := filepath.Join(t.TempDir(), "stamped-"+tmpl)
			var stdout, stderr bytes.Buffer
			if code := runCLI([]string{
				"stamp", "--template", tmpl, "--project", "p-" + tmpl, "--repo", "acme/p-" + tmpl, "--out", outDir,
			}, &stdout, &stderr); code != 0 {
				t.Fatalf("initial %s stamp failed: %s", tmpl, stderr.String())
			}

			stdout.Reset()
			stderr.Reset()
			if code := runCLI([]string{
				"stamp", "--template", tmpl, "--project", "p-" + tmpl, "--repo", "acme/p-" + tmpl, "--out", outDir,
			}, &stdout, &stderr); code == 0 {
				t.Fatalf("expected %s stamp to refuse overwrite without --force", tmpl)
			}

			stdout.Reset()
			stderr.Reset()
			if code := runCLI([]string{
				"stamp", "--template", tmpl, "--project", "p-" + tmpl, "--repo", "acme/p-" + tmpl, "--out", outDir, "--oauth-mount", "/home/op/.claude", "--force",
			}, &stdout, &stderr); code != 0 {
				t.Fatalf("%s stamp --force failed: %s", tmpl, stderr.String())
			}

			cfg, err := config.Load(filepath.Join(outDir, "factory.yaml"))
			if err != nil {
				t.Fatalf("config.Load after %s stamp --force: %v", tmpl, err)
			}
			if cfg.Sandbox.OAuthMountPath != "/home/op/.claude" {
				t.Fatalf("expected oauth_mount_path=/home/op/.claude for %s, got %q", tmpl, cfg.Sandbox.OAuthMountPath)
			}
		}
	})
}

func assertNoBakedSecrets(t *testing.T, path, content string) {
	t.Helper()
	upper := strings.ToUpper(content)
	for _, forbidden := range []string{
		"GITHUB_TOKEN",
		"FACTORY_GITHUB_TOKEN",
		"ANTHROPIC_API_KEY",
		"OPENAI_API_KEY",
		"OPENROUTER_API_KEY",
		"DEEPSEEK_API_KEY",
		"GH_TOKEN",
		"GITHUB_PAT_",
	} {
		if strings.Contains(upper, forbidden) {
			t.Fatalf("%s must not contain baked secret reference %q", path, forbidden)
		}
	}
}

func assertComposeWithCacheAndDashboard(t *testing.T, composePath, expectedName, expectedVolName, expectedMountTarget string) {
	t.Helper()
	raw, err := os.ReadFile(composePath)
	if err != nil {
		t.Fatalf("read %s: %v", composePath, err)
	}

	var parsed struct {
		Name     string `yaml:"name"`
		Services map[string]struct {
			Ports       []string          `yaml:"ports"`
			Volumes     []string          `yaml:"volumes"`
			Environment map[string]string `yaml:"environment"`
			DependsOn   []string          `yaml:"depends_on"`
		} `yaml:"services"`
		Volumes map[string]any `yaml:"volumes"`
	}
	if err := yaml.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid YAML in %s: %v\n---\n%s", composePath, err, string(raw))
	}
	if parsed.Name != expectedName {
		t.Fatalf("expected compose name %q, got %q", expectedName, parsed.Name)
	}

	core, ok := parsed.Services["core"]
	if !ok {
		t.Fatalf("expected core service in %s", composePath)
	}
	if _, hasHostState := core.Environment["FACTORY_HOST_STATE_DIR"]; !hasHostState {
		t.Fatalf("expected FACTORY_HOST_STATE_DIR in core environment of %s, got %+v", composePath, core.Environment)
	}
	dashboard, ok := parsed.Services["dashboard"]
	if !ok {
		t.Fatalf("expected dashboard service in %s", composePath)
	}

	if _, ok := parsed.Volumes[expectedVolName]; !ok {
		t.Fatalf("expected persistent named volume %q in top-level volumes of %s, got %+v", expectedVolName, composePath, parsed.Volumes)
	}

	expectedMount := expectedVolName + ":" + expectedMountTarget
	foundCacheMount := false
	for _, v := range core.Volumes {
		if strings.HasPrefix(v, expectedMount) {
			foundCacheMount = true
			if strings.Contains(v, "/data") || strings.Contains(v, "oauth") {
				t.Fatalf("cache volume mount %q must remain isolated from state/secrets", v)
			}
		}
	}
	if !foundCacheMount {
		t.Fatalf("expected core service volumes to mount %q, got %v", expectedMount, core.Volumes)
	}

	// Dashboard must be VPN-bound (127.0.0.1 / FACTORY_VPN_BIND_ADDR) and never receive secrets.
	if len(dashboard.Ports) == 0 {
		t.Fatalf("expected dashboard service to expose a VPN-bound port")
	}
	for _, p := range dashboard.Ports {
		if !strings.Contains(p, "FACTORY_VPN_BIND_ADDR") && !strings.Contains(p, "127.0.0.1") {
			t.Fatalf("expected dashboard port %q to bind to VPN/localhost address, never 0.0.0.0", p)
		}
		if strings.HasPrefix(p, "0.0.0.0:") {
			t.Fatalf("dashboard port %q must not bind to 0.0.0.0", p)
		}
	}
	for k := range dashboard.Environment {
		if strings.Contains(strings.ToUpper(k), "TOKEN") || strings.Contains(strings.ToUpper(k), "SECRET") {
			t.Fatalf("dashboard service must not receive secret env var %q", k)
		}
	}
	for _, v := range dashboard.Volumes {
		if strings.Contains(v, "oauth") || strings.Contains(v, "docker.sock") {
			t.Fatalf("dashboard service must not mount sensitive volume %q", v)
		}
	}
}

func TestStamp_AllTemplatesUseTwoTierSolReasoningEffortShape(t *testing.T) {
	for _, tmpl := range []string{"web", "android", "cpp"} {
		t.Run(tmpl, func(t *testing.T) {
			outDir := filepath.Join(t.TempDir(), "stamped-"+tmpl)
			var stdout, stderr bytes.Buffer
			code := runCLI([]string{
				"stamp",
				"--template", tmpl,
				"--project", "pilot-" + tmpl,
				"--repo", "acme/pilot-" + tmpl,
				"--out", outDir,
			}, &stdout, &stderr)
			if code != 0 {
				t.Fatalf("stamp %s exited %d, stderr=%s", tmpl, code, stderr.String())
			}

			cfg, err := config.Load(filepath.Join(outDir, "factory.yaml"))
			if err != nil {
				t.Fatalf("config.Load(%s) error = %v", tmpl, err)
			}

			for _, role := range []struct {
				name string
				cfg  config.RoleConfig
			}{
				{name: "planner", cfg: cfg.Crew.Planner},
				{name: "coder", cfg: cfg.Crew.Coder},
				{name: "reviewer", cfg: cfg.Crew.Reviewer},
			} {
				if role.cfg.Harness != "codex" {
					t.Errorf("%s.%s.harness = %q, want codex", tmpl, role.name, role.cfg.Harness)
				}
				if len(role.cfg.Tiers) != 2 {
					t.Fatalf("%s.%s.tiers len = %d, want 2: %+v", tmpl, role.name, len(role.cfg.Tiers), role.cfg.Tiers)
				}
				if role.cfg.Tiers[0].Model != "gpt-6.2-sol" || role.cfg.Tiers[0].ReasoningEffort != "low" {
					t.Errorf("%s.%s.tiers[0] = %+v, want gpt-6.2-sol/low", tmpl, role.name, role.cfg.Tiers[0])
				}
				if role.cfg.Tiers[1].Model != "gpt-6.2-sol" || role.cfg.Tiers[1].ReasoningEffort != "high" {
					t.Errorf("%s.%s.tiers[1] = %+v, want gpt-6.2-sol/high", tmpl, role.name, role.cfg.Tiers[1])
				}
			}
		})
	}
}

func TestStamp_AllTemplatesExcludeGitHubPAT(t *testing.T) {
	for _, tmpl := range []string{"web", "android", "cpp"} {
		t.Run(tmpl, func(t *testing.T) {
			outDir := filepath.Join(t.TempDir(), "stamped-"+tmpl)
			var stdout, stderr bytes.Buffer
			code := runCLI([]string{
				"stamp",
				"--template", tmpl,
				"--project", "pilot-" + tmpl,
				"--repo", "acme/pilot-" + tmpl,
				"--out", outDir,
			}, &stdout, &stderr)
			if code != 0 {
				t.Fatalf("stamp %s exited %d, stderr=%s", tmpl, code, stderr.String())
			}

			for _, rel := range []string{"docker-compose.yml", ".env", "README.md"} {
				raw, err := os.ReadFile(filepath.Join(outDir, rel))
				if err != nil {
					t.Fatalf("read %s/%s: %v", tmpl, rel, err)
				}
				content := string(raw)
				for _, forbidden := range []string{"FACTORY_GITHUB_TOKEN", "github_pat_", "--bot-token"} {
					if strings.Contains(content, forbidden) {
						t.Fatalf("%s/%s must not contain %q:\n%s", tmpl, rel, forbidden, content)
					}
				}
			}
		})
	}
}
