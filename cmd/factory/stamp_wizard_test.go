package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
)

func TestStampWizard_EnterThroughUsesAvailableHarnessAndValidDefaults(t *testing.T) {
	outDir := filepath.Join(t.TempDir(), "wizard-enter")
	prober := func(string) []HarnessAvailability {
		return []HarnessAvailability{
			{Name: "claude-code", Binary: "claude", BinaryFound: true, BinaryPath: "/usr/bin/claude", LoginFound: true, LoginSource: "env:ANTHROPIC_API_KEY"},
			{Name: "codex", Binary: "codex", BinaryFound: false, LoginFound: false},
			{Name: "opencode", Binary: "opencode", BinaryFound: false, LoginFound: false},
			{Name: "pi", Binary: "pi", BinaryFound: false, LoginFound: false},
		}
	}

	// 3 prompts each for planner, coder, reviewer + 2 prompts for retro = 11 Enters.
	stdin := strings.NewReader(strings.Repeat("\n", 11))
	var stdout, stderr bytes.Buffer

	err := runStampWithIO([]string{
		"--template", "web",
		"--project", "komak-web",
		"--repo", "acme/komak-web",
		"--out", outDir,
		"--interactive",
	}, stdin, &stdout, &stderr, prober)
	if err != nil {
		t.Fatalf("interactive stamp failed: %v\nstderr=%s", err, stderr.String())
	}

	if stderr.Len() != 0 {
		t.Fatalf("expected no warnings on stderr when available harness is selected, got:\n%s", stderr.String())
	}
	if !strings.Contains(stdout.String(), "Ready harnesses on this host: claude-code") {
		t.Fatalf("expected stdout to advertise only claude-code as ready, got:\n%s", stdout.String())
	}

	cfg, err := config.Load(filepath.Join(outDir, "factory.yaml"))
	if err != nil {
		t.Fatalf("config.Load failed: %v", err)
	}
	for _, tc := range []struct {
		name string
		role config.RoleConfig
	}{
		{"planner", cfg.Crew.Planner},
		{"coder", cfg.Crew.Coder},
		{"reviewer", cfg.Crew.Reviewer},
	} {
		if tc.role.Harness != "claude-code" {
			t.Errorf("crew.%s.harness = %q, want claude-code", tc.name, tc.role.Harness)
		}
		if len(tc.role.Tiers) != 1 || tc.role.Tiers[0].Model != "claude-sonnet-4-6" {
			t.Errorf("crew.%s.tiers = %+v, want [{Model:claude-sonnet-4-6}]", tc.name, tc.role.Tiers)
		}
	}
	if cfg.Retro.Harness != "claude-code" {
		t.Errorf("retro.harness = %q, want claude-code", cfg.Retro.Harness)
	}
	if cfg.Retro.Model != "claude-sonnet-4-6" {
		t.Errorf("retro.model = %q, want claude-sonnet-4-6", cfg.Retro.Model)
	}
}

func TestStampWizard_CustomHarnessAndMultiTierSelectionsPerRole(t *testing.T) {
	outDir := filepath.Join(t.TempDir(), "wizard-custom")
	prober := func(string) []HarnessAvailability {
		return []HarnessAvailability{
			{Name: "claude-code", Binary: "claude", BinaryFound: true, BinaryPath: "/usr/bin/claude", LoginFound: true, LoginSource: "~/.claude/.credentials.json"},
			{Name: "codex", Binary: "codex", BinaryFound: true, BinaryPath: "/usr/bin/codex", LoginFound: true, LoginSource: "~/.codex/auth.json"},
			{Name: "opencode", Binary: "opencode", BinaryFound: true, BinaryPath: "/usr/bin/opencode", LoginFound: true, LoginSource: "env:OPENCODE_API_KEY"},
			{Name: "pi", Binary: "pi", BinaryFound: true, BinaryPath: "/usr/bin/pi", LoginFound: true, LoginSource: "env:PI_API_KEY"},
		}
	}

	inputs := strings.Join([]string{
		// planner: claude-code, tier1=claude-sonnet-4-6, tier2=claude-opus-4-6
		"claude-code", "claude-sonnet-4-6", "claude-opus-4-6",
		// coder: codex, tier1=gpt-5.4, tier2=o3
		"codex", "gpt-5.4", "o3",
		// reviewer: opencode, tier1=deepseek-reasoner, tier2=(skip)
		"opencode", "deepseek-reasoner", "",
		// retro: pi, model=custom-retro-model
		"pi", "custom-retro-model",
	}, "\n") + "\n"

	var stdout, stderr bytes.Buffer
	err := runStampWithIO([]string{
		"-i",
		"--template", "web",
		"--project", "multi-crew",
		"--repo", "acme/multi-crew",
		"--out", outDir,
	}, strings.NewReader(inputs), &stdout, &stderr, prober)
	if err != nil {
		t.Fatalf("interactive stamp failed: %v\nstderr=%s", err, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected no warnings on stderr, got:\n%s", stderr.String())
	}

	cfg, err := config.Load(filepath.Join(outDir, "factory.yaml"))
	if err != nil {
		t.Fatalf("config.Load failed: %v", err)
	}

	if cfg.Crew.Planner.Harness != "claude-code" || len(cfg.Crew.Planner.Tiers) != 2 ||
		cfg.Crew.Planner.Tiers[0].Model != "claude-sonnet-4-6" || cfg.Crew.Planner.Tiers[1].Model != "claude-opus-4-6" {
		t.Fatalf("unexpected planner config: %+v", cfg.Crew.Planner)
	}
	if cfg.Crew.Coder.Harness != "codex" || len(cfg.Crew.Coder.Tiers) != 2 ||
		cfg.Crew.Coder.Tiers[0].Model != "gpt-5.4" || cfg.Crew.Coder.Tiers[1].Model != "o3" {
		t.Fatalf("unexpected coder config: %+v", cfg.Crew.Coder)
	}
	if cfg.Crew.Reviewer.Harness != "opencode" || len(cfg.Crew.Reviewer.Tiers) != 1 ||
		cfg.Crew.Reviewer.Tiers[0].Model != "deepseek-reasoner" {
		t.Fatalf("unexpected reviewer config: %+v", cfg.Crew.Reviewer)
	}
	if cfg.Retro.Harness != "pi" || cfg.Retro.Model != "custom-retro-model" {
		t.Fatalf("unexpected retro config: harness=%q model=%q", cfg.Retro.Harness, cfg.Retro.Model)
	}

	// Ensure unrelated stamped sections remain intact.
	if cfg.Project.Name != "multi-crew" || cfg.Project.Repo != "acme/multi-crew" {
		t.Fatalf("unexpected project config: %+v", cfg.Project)
	}
	if cfg.Verify.Test != "npm test" || cfg.Verify.Lint != "npm run lint" {
		t.Fatalf("verify commands were not preserved: %+v", cfg.Verify)
	}
	if cfg.Crew.Release.Plugin != "builtin/release" || cfg.Crew.Release.MergeMethod != "squash" {
		t.Fatalf("crew.release was not preserved: %+v", cfg.Crew.Release)
	}
}

func TestStampWizard_AvailabilityDetectionAndWarnings(t *testing.T) {
	t.Run("probeHarnesses checks binary and login across oauth mount, home, and env", func(t *testing.T) {
		homeDir := t.TempDir()
		oauthDir := t.TempDir()

		// codex: binary + oauth mount .codex/auth.json -> available
		codexOAuthDir := filepath.Join(oauthDir, ".codex")
		if err := os.MkdirAll(codexOAuthDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(codexOAuthDir, "auth.json"), []byte(`{"token":"x"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		// claude-code: binary present, NO login -> unavailable
		// opencode: NO binary, login present in home -> unavailable
		opencodeDir := filepath.Join(homeDir, ".config", "opencode")
		if err := os.MkdirAll(opencodeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(opencodeDir, "auth.json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		// pi: neither binary nor login -> unavailable

		fakeLookPath := func(bin string) (string, error) {
			switch bin {
			case "codex", "claude":
				return "/usr/local/bin/" + bin, nil
			default:
				return "", errors.New("not found")
			}
		}
		fakeGetenv := func(string) string { return "" }

		results := probeHarnesses(oauthDir, homeDir, fakeLookPath, fakeGetenv)
		byName := make(map[string]HarnessAvailability, len(results))
		for _, r := range results {
			byName[r.Name] = r
		}

		if !byName["codex"].Available() {
			t.Fatalf("expected codex to be available, got %+v", byName["codex"])
		}
		if byName["claude-code"].Available() || !byName["claude-code"].BinaryFound || byName["claude-code"].LoginFound {
			t.Fatalf("expected claude-code to have binary but no login, got %+v", byName["claude-code"])
		}
		if !strings.Contains(byName["claude-code"].MissingReason(), "login") {
			t.Fatalf("expected claude-code missing reason to mention login, got %q", byName["claude-code"].MissingReason())
		}
		if byName["opencode"].Available() || byName["opencode"].BinaryFound || !byName["opencode"].LoginFound {
			t.Fatalf("expected opencode to have login but no binary, got %+v", byName["opencode"])
		}
		if !strings.Contains(byName["opencode"].MissingReason(), "binary") {
			t.Fatalf("expected opencode missing reason to mention binary, got %q", byName["opencode"].MissingReason())
		}
		if byName["pi"].Available() || byName["pi"].BinaryFound || byName["pi"].LoginFound {
			t.Fatalf("expected pi to have neither binary nor login, got %+v", byName["pi"])
		}
		if !strings.Contains(byName["pi"].MissingReason(), "binary") || !strings.Contains(byName["pi"].MissingReason(), "login") {
			t.Fatalf("expected pi missing reason to mention both binary and login, got %q", byName["pi"].MissingReason())
		}
	})

	t.Run("selecting unavailable harness emits clear warning naming what is missing", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "wizard-warn")
		prober := func(string) []HarnessAvailability {
			return []HarnessAvailability{
				{Name: "claude-code", Binary: "claude", BinaryFound: true, BinaryPath: "/usr/bin/claude", LoginFound: false},
				{Name: "codex", Binary: "codex", BinaryFound: true, BinaryPath: "/usr/bin/codex", LoginFound: true, LoginSource: "~/.codex/auth.json"},
				{Name: "opencode", Binary: "opencode", BinaryFound: false, LoginFound: false},
				{Name: "pi", Binary: "pi", BinaryFound: false, LoginFound: false},
			}
		}

		// Operator picks unavailable claude-code for planner, then Enter for the rest (which default to available codex).
		inputs := strings.Join([]string{
			"claude-code", "", "",
			"", "", "",
			"", "", "",
			"", "",
		}, "\n") + "\n"

		var stdout, stderr bytes.Buffer
		err := runStampWithIO([]string{
			"--template", "web",
			"--project", "warn-test",
			"--repo", "acme/warn-test",
			"--out", outDir,
			"--interactive",
		}, strings.NewReader(inputs), &stdout, &stderr, prober)
		if err != nil {
			t.Fatalf("interactive stamp failed: %v", err)
		}

		if !strings.Contains(stdout.String(), "Ready harnesses on this host: codex") {
			t.Fatalf("expected only codex to be offered as ready, got:\n%s", stdout.String())
		}
		if strings.Contains(stdout.String(), "Recommended harnesses: claude-code") {
			t.Fatalf("unavailable harness claude-code must not be listed as recommended:\n%s", stdout.String())
		}

		warnOut := stderr.String()
		if !strings.Contains(warnOut, "WARNING:") || !strings.Contains(warnOut, `"claude-code"`) || !strings.Contains(warnOut, "no login/credentials detected") {
			t.Fatalf("expected clear warning naming claude-code and missing login, got:\n%s", warnOut)
		}

		cfg, err := config.Load(filepath.Join(outDir, "factory.yaml"))
		if err != nil {
			t.Fatalf("config.Load failed: %v", err)
		}
		if cfg.Crew.Planner.Harness != "claude-code" {
			t.Fatalf("expected planner harness claude-code, got %q", cfg.Crew.Planner.Harness)
		}
		if cfg.Crew.Coder.Harness != "codex" {
			t.Fatalf("expected coder harness codex, got %q", cfg.Crew.Coder.Harness)
		}
	})

	t.Run("no available harnesses warns upfront and per role", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "wizard-none")
		prober := func(string) []HarnessAvailability {
			return []HarnessAvailability{
				{Name: "claude-code", Binary: "claude", BinaryFound: false, LoginFound: false},
				{Name: "codex", Binary: "codex", BinaryFound: false, LoginFound: false},
				{Name: "opencode", Binary: "opencode", BinaryFound: false, LoginFound: false},
				{Name: "pi", Binary: "pi", BinaryFound: false, LoginFound: false},
			}
		}

		var stdout, stderr bytes.Buffer
		err := runStampWithIO([]string{
			"--template", "web",
			"--project", "none-avail",
			"--repo", "acme/none-avail",
			"--out", outDir,
			"--interactive",
		}, strings.NewReader(strings.Repeat("\n", 11)), &stdout, &stderr, prober)
		if err != nil {
			t.Fatalf("interactive stamp failed: %v", err)
		}

		warnOut := stderr.String()
		if !strings.Contains(warnOut, "WARNING: no harnesses passed availability check") {
			t.Fatalf("expected upfront warning when no harnesses are available, got:\n%s", warnOut)
		}
		if !strings.Contains(warnOut, `binary "codex" not found in PATH`) {
			t.Fatalf("expected warning to name missing binary, got:\n%s", warnOut)
		}

		if _, err := config.Load(filepath.Join(outDir, "factory.yaml")); err != nil {
			t.Fatalf("config.Load failed: %v", err)
		}
	})
}

func TestStampWizard_InvalidHarnessReprompts(t *testing.T) {
	outDir := filepath.Join(t.TempDir(), "wizard-invalid-harness")
	prober := func(string) []HarnessAvailability {
		return []HarnessAvailability{
			{Name: "claude-code", Binary: "claude", BinaryFound: true, BinaryPath: "/usr/bin/claude", LoginFound: true, LoginSource: "env:ANTHROPIC_API_KEY"},
			{Name: "codex", Binary: "codex", BinaryFound: false, LoginFound: false},
			{Name: "opencode", Binary: "opencode", BinaryFound: false, LoginFound: false},
			{Name: "pi", Binary: "pi", BinaryFound: false, LoginFound: false},
		}
	}

	inputs := strings.Join([]string{
		"not-a-harness", "claude-code", "", "",
		"", "", "",
		"", "", "",
		"", "",
	}, "\n") + "\n"

	var stdout, stderr bytes.Buffer
	err := runStampWithIO([]string{
		"--template", "web",
		"--project", "reprompt",
		"--repo", "acme/reprompt",
		"--out", outDir,
		"--interactive",
	}, strings.NewReader(inputs), &stdout, &stderr, prober)
	if err != nil {
		t.Fatalf("interactive stamp failed: %v", err)
	}
	if !strings.Contains(stderr.String(), `invalid harness "not-a-harness"`) {
		t.Fatalf("expected invalid harness message on stderr, got:\n%s", stderr.String())
	}
	cfg, err := config.Load(filepath.Join(outDir, "factory.yaml"))
	if err != nil {
		t.Fatalf("config.Load failed: %v", err)
	}
	if cfg.Crew.Planner.Harness != "claude-code" {
		t.Fatalf("expected planner harness claude-code after reprompt, got %q", cfg.Crew.Planner.Harness)
	}
}

func TestStampWizard_ExistingFactoryYAMLPromptsBeforeOverwrite(t *testing.T) {
	outDir := t.TempDir()
	prober := func(string) []HarnessAvailability {
		return []HarnessAvailability{
			{Name: "claude-code", Binary: "claude", BinaryFound: true, BinaryPath: "/usr/bin/claude", LoginFound: true, LoginSource: "env:ANTHROPIC_API_KEY"},
			{Name: "codex", Binary: "codex", BinaryFound: true, BinaryPath: "/usr/bin/codex", LoginFound: true, LoginSource: "env:OPENAI_API_KEY"},
			{Name: "opencode", Binary: "opencode", BinaryFound: false, LoginFound: false},
			{Name: "pi", Binary: "pi", BinaryFound: false, LoginFound: false},
		}
	}

	// Initial non-interactive stamp creates factory.yaml (with template default codex/gpt-6.2-sol).
	var initOut, initErr bytes.Buffer
	if err := runStamp([]string{
		"--template", "web",
		"--project", "existing-proj",
		"--repo", "acme/existing-proj",
		"--out", outDir,
	}, &initOut, &initErr); err != nil {
		t.Fatalf("initial stamp failed: %v", err)
	}

	factoryYAMLPath := filepath.Join(outDir, "factory.yaml")
	originalBytes, err := os.ReadFile(factoryYAMLPath)
	if err != nil {
		t.Fatalf("read initial factory.yaml: %v", err)
	}

	// Re-run interactive stamp and answer "n" -> must preserve existing file untouched.
	var declineOut, declineErr bytes.Buffer
	if err := runStampWithIO([]string{
		"--template", "web",
		"--project", "existing-proj",
		"--repo", "acme/existing-proj",
		"--out", outDir,
		"--interactive",
	}, strings.NewReader("n\n"), &declineOut, &declineErr, prober); err != nil {
		t.Fatalf("interactive stamp (decline overwrite) returned error: %v", err)
	}
	if !strings.Contains(declineOut.String(), "factory.yaml already exists") {
		t.Fatalf("expected overwrite prompt mentioning factory.yaml, got:\n%s", declineOut.String())
	}
	afterDecline, err := os.ReadFile(factoryYAMLPath)
	if err != nil {
		t.Fatalf("read factory.yaml after decline: %v", err)
	}
	if !bytes.Equal(originalBytes, afterDecline) {
		t.Fatalf("existing factory.yaml was modified after answering 'n'")
	}

	// Re-run interactive stamp and answer "y" -> overwrites with wizard selections.
	confirmInputs := strings.Join([]string{
		"y",
		"claude-code", "claude-opus-4-6", "",
		"claude-code", "claude-sonnet-4-6", "",
		"claude-code", "claude-sonnet-4-6", "",
		"claude-code", "claude-haiku-4-5",
	}, "\n") + "\n"
	var acceptOut, acceptErr bytes.Buffer
	if err := runStampWithIO([]string{
		"--template", "web",
		"--project", "existing-proj",
		"--repo", "acme/existing-proj",
		"--out", outDir,
		"--interactive",
	}, strings.NewReader(confirmInputs), &acceptOut, &acceptErr, prober); err != nil {
		t.Fatalf("interactive stamp (accept overwrite) failed: %v\nstderr=%s", err, acceptErr.String())
	}

	cfg, err := config.Load(factoryYAMLPath)
	if err != nil {
		t.Fatalf("config.Load after overwrite failed: %v", err)
	}
	if cfg.Crew.Planner.Harness != "claude-code" || len(cfg.Crew.Planner.Tiers) != 1 || cfg.Crew.Planner.Tiers[0].Model != "claude-opus-4-6" {
		t.Fatalf("expected overwritten planner config claude-code/claude-opus-4-6, got %+v", cfg.Crew.Planner)
	}
	if cfg.Retro.Model != "claude-haiku-4-5" {
		t.Fatalf("expected overwritten retro model claude-haiku-4-5, got %q", cfg.Retro.Model)
	}
}

func TestStamp_NonInteractiveBackwardsCompatibleAndConflictingFlags(t *testing.T) {
	outDir := filepath.Join(t.TempDir(), "non-interactive")

	var stdout, stderr bytes.Buffer
	if err := runStamp([]string{
		"--template", "web",
		"--project", "auto-proj",
		"--repo", "acme/auto-proj",
		"--out", outDir,
		"--non-interactive",
	}, &stdout, &stderr); err != nil {
		t.Fatalf("non-interactive stamp failed: %v", err)
	}

	cfg, err := config.Load(filepath.Join(outDir, "factory.yaml"))
	if err != nil {
		t.Fatalf("config.Load failed: %v", err)
	}
	if cfg.Crew.Planner.Harness != "codex" {
		t.Fatalf("expected template default harness codex in non-interactive mode, got %q", cfg.Crew.Planner.Harness)
	}

	// Conflicting --interactive and --non-interactive must fail cleanly.
	stdout.Reset()
	stderr.Reset()
	err = runStamp([]string{
		"--template", "web",
		"--project", "auto-proj",
		"--repo", "acme/auto-proj",
		"--out", outDir,
		"--interactive",
		"--non-interactive",
	}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "cannot specify both") {
		t.Fatalf("expected error for conflicting flags, got: %v", err)
	}
}

func TestStampWizard_CodexOAuthMountBasenameGating(t *testing.T) {
	noBin := func(string) (string, error) { return "", errors.New("not found") }
	noEnv := func(string) string { return "" }

	byName := func(results []HarnessAvailability) map[string]HarnessAvailability {
		m := make(map[string]HarnessAvailability, len(results))
		for _, r := range results {
			m[r.Name] = r
		}
		return m
	}

	t.Run("opencode and pi oauth mounts with auth.json do not mark codex logged in", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			relDir      string
			wantHarness string
		}{
			{name: "opencode config dir", relDir: filepath.Join(".config", "opencode"), wantHarness: "opencode"},
			{name: "pi agent dir", relDir: filepath.Join(".pi", "agent"), wantHarness: "pi"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				homeDir := t.TempDir()
				oauthDir := filepath.Join(t.TempDir(), tc.relDir)
				if err := os.MkdirAll(oauthDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(oauthDir, "auth.json"), []byte(`{"token":"x"}`), 0o600); err != nil {
					t.Fatal(err)
				}

				got := byName(probeHarnesses(oauthDir, homeDir, noBin, noEnv))
				if got["codex"].LoginFound {
					t.Fatalf("expected codex LoginFound=false for oauthDir %s, got true (source=%q)", oauthDir, got["codex"].LoginSource)
				}
				if tc.wantHarness == "opencode" && !got["opencode"].LoginFound {
					t.Fatalf("expected opencode LoginFound=true for oauthDir %s", oauthDir)
				}
			})
		}
	})

	t.Run("codex oauth mounts with .codex or codex basename mark codex logged in", func(t *testing.T) {
		for _, base := range []string{".codex", "codex"} {
			t.Run(base, func(t *testing.T) {
				homeDir := t.TempDir()
				oauthDir := filepath.Join(t.TempDir(), base)
				if err := os.MkdirAll(oauthDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(oauthDir, "auth.json"), []byte(`{"token":"x"}`), 0o600); err != nil {
					t.Fatal(err)
				}

				got := byName(probeHarnesses(oauthDir, homeDir, noBin, noEnv))
				if !got["codex"].LoginFound {
					t.Fatalf("expected codex LoginFound=true for oauthDir %s", oauthDir)
				}
			})
		}
	})
}

func TestStampWizard_EOFMidWizardAbortsCleanly(t *testing.T) {
	prober := func(string) []HarnessAvailability {
		return []HarnessAvailability{
			{Name: "claude-code", Binary: "claude", BinaryFound: true, BinaryPath: "/usr/bin/claude", LoginFound: true, LoginSource: "env:ANTHROPIC_API_KEY"},
			{Name: "codex", Binary: "codex", BinaryFound: false, LoginFound: false},
			{Name: "opencode", Binary: "opencode", BinaryFound: false, LoginFound: false},
			{Name: "pi", Binary: "pi", BinaryFound: false, LoginFound: false},
		}
	}

	t.Run("EOF mid-wizard after partial answers aborts without creating files", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "eof-partial")
		// Provide planner harness and tier1 only, then EOF on tier2.
		stdin := strings.NewReader("claude-code\nclaude-sonnet-4-6\n")
		var stdout, stderr bytes.Buffer

		err := runStampWithIO([]string{
			"--template", "web",
			"--project", "eof-proj",
			"--repo", "acme/eof-proj",
			"--out", outDir,
			"--interactive",
		}, stdin, &stdout, &stderr, prober)
		if !errors.Is(err, io.EOF) {
			t.Fatalf("expected error wrapping io.EOF, got: %v", err)
		}
		if _, statErr := os.Stat(outDir); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected output dir %s not to be created on EOF abort, stat err=%v", outDir, statErr)
		}
	})

	t.Run("EOF after invalid harness breaks reprompt loop without writing files", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "eof-invalid")
		stdin := strings.NewReader("not-a-harness\n")
		var stdout, stderr bytes.Buffer

		err := runStampWithIO([]string{
			"--template", "web",
			"--project", "eof-proj",
			"--repo", "acme/eof-proj",
			"--out", outDir,
			"--interactive",
		}, stdin, &stdout, &stderr, prober)
		if !errors.Is(err, io.EOF) {
			t.Fatalf("expected error wrapping io.EOF, got: %v", err)
		}
		if _, statErr := os.Stat(outDir); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected output dir %s not to be created on EOF abort, stat err=%v", outDir, statErr)
		}
	})

	t.Run("EOF on overwrite confirmation preserves existing files", func(t *testing.T) {
		outDir := t.TempDir()
		var initOut, initErr bytes.Buffer
		if err := runStamp([]string{
			"--template", "web",
			"--project", "existing-eof",
			"--repo", "acme/existing-eof",
			"--out", outDir,
		}, &initOut, &initErr); err != nil {
			t.Fatalf("initial stamp failed: %v", err)
		}

		factoryYAMLPath := filepath.Join(outDir, "factory.yaml")
		originalBytes, err := os.ReadFile(factoryYAMLPath)
		if err != nil {
			t.Fatalf("read initial factory.yaml: %v", err)
		}

		var stdout, stderr bytes.Buffer
		err = runStampWithIO([]string{
			"--template", "web",
			"--project", "existing-eof",
			"--repo", "acme/existing-eof",
			"--out", outDir,
			"--interactive",
		}, strings.NewReader(""), &stdout, &stderr, prober)
		if !errors.Is(err, io.EOF) {
			t.Fatalf("expected error wrapping io.EOF, got: %v", err)
		}

		afterBytes, err := os.ReadFile(factoryYAMLPath)
		if err != nil {
			t.Fatalf("read factory.yaml after EOF: %v", err)
		}
		if !bytes.Equal(originalBytes, afterBytes) {
			t.Fatalf("existing factory.yaml was modified after EOF at overwrite confirmation")
		}
	})
}
