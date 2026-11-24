package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Ali4mini/software-factory/internal/config"
	"gopkg.in/yaml.v3"
)

// HarnessAvailability captures host readiness for a single agent harness.
type HarnessAvailability struct {
	Name        string
	Binary      string
	BinaryFound bool
	BinaryPath  string
	LoginFound  bool
	LoginSource string
}

// Available reports whether both the harness binary and login/credentials were detected.
func (h HarnessAvailability) Available() bool {
	return h.BinaryFound && h.LoginFound
}

// MissingReason returns a human-readable summary of missing host prerequisites.
func (h HarnessAvailability) MissingReason() string {
	var missing []string
	if !h.BinaryFound {
		missing = append(missing, fmt.Sprintf("binary %q not found in PATH", h.Binary))
	}
	if !h.LoginFound {
		missing = append(missing, "no login/credentials detected")
	}
	return strings.Join(missing, " and ")
}

// HarnessProber inspects host harness availability for the given oauthMountPath.
type HarnessProber func(oauthMountPath string) []HarnessAvailability

type harnessSpec struct {
	Name            string
	Binary          string
	DefaultModel    string
	SuggestedModels []string
}

var knownHarnessSpecs = []harnessSpec{
	{
		Name:            "claude-code",
		Binary:          "claude",
		DefaultModel:    "claude-sonnet-4-6",
		SuggestedModels: []string{"claude-sonnet-4-6", "claude-opus-4-6", "claude-haiku-4-5"},
	},
	{
		Name:            "codex",
		Binary:          "codex",
		DefaultModel:    "gpt-5.3-codex",
		SuggestedModels: []string{"gpt-5.3-codex", "gpt-5.4", "o3"},
	},
	{
		Name:            "opencode",
		Binary:          "opencode",
		DefaultModel:    "deepseek-reasoner",
		SuggestedModels: []string{"deepseek-reasoner", "deepseek-chat", "anthropic/claude-sonnet-4-6"},
	},
	{
		Name:            "pi",
		Binary:          "pi",
		DefaultModel:    "deepseek-chat",
		SuggestedModels: []string{"deepseek-chat", "claude-sonnet-4-6", "gpt-5.3-codex"},
	},
}

func lookupHarnessSpec(name string) (harnessSpec, bool) {
	trimmed := strings.TrimSpace(name)
	for _, spec := range knownHarnessSpecs {
		if spec.Name == trimmed {
			return spec, true
		}
	}
	return harnessSpec{}, false
}

func knownHarnessNames() []string {
	names := make([]string, len(knownHarnessSpecs))
	for i, s := range knownHarnessSpecs {
		names[i] = s.Name
	}
	return names
}

func defaultHarnessProber(oauthMountPath string) []HarnessAvailability {
	homeDir, _ := os.UserHomeDir()
	return probeHarnesses(oauthMountPath, homeDir, exec.LookPath, os.Getenv)
}

func probeHarnesses(
	oauthMountPath string,
	homeDir string,
	lookPath func(string) (string, error),
	getenv func(string) string,
) []HarnessAvailability {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if getenv == nil {
		getenv = os.Getenv
	}

	oauthDir := strings.TrimSpace(oauthMountPath)
	home := strings.TrimSpace(homeDir)

	results := make([]HarnessAvailability, 0, len(knownHarnessSpecs))
	for _, spec := range knownHarnessSpecs {
		avail := HarnessAvailability{
			Name:   spec.Name,
			Binary: spec.Binary,
		}
		if binPath, err := lookPath(spec.Binary); err == nil && strings.TrimSpace(binPath) != "" {
			avail.BinaryFound = true
			avail.BinaryPath = binPath
		}
		avail.LoginFound, avail.LoginSource = detectHarnessLogin(spec.Name, oauthDir, home, getenv)
		results = append(results, avail)
	}
	return results
}

func detectHarnessLogin(harnessName, oauthDir, homeDir string, getenv func(string) string) (bool, string) {
	var fileCandidates []string
	var envCandidates []string

	switch harnessName {
	case "claude-code":
		if oauthDir != "" {
			fileCandidates = append(fileCandidates,
				filepath.Join(oauthDir, ".credentials.json"),
				filepath.Join(oauthDir, "credentials.json"),
				filepath.Join(oauthDir, ".claude.json"),
				filepath.Join(oauthDir, ".claude", ".credentials.json"),
				filepath.Join(oauthDir, ".claude", "credentials.json"),
			)
		}
		if cfgDir := strings.TrimSpace(getenv("CLAUDE_CONFIG_DIR")); cfgDir != "" {
			fileCandidates = append(fileCandidates,
				filepath.Join(cfgDir, ".credentials.json"),
				filepath.Join(cfgDir, "credentials.json"),
			)
		}
		if homeDir != "" {
			fileCandidates = append(fileCandidates,
				filepath.Join(homeDir, ".claude", ".credentials.json"),
				filepath.Join(homeDir, ".claude", "credentials.json"),
				filepath.Join(homeDir, ".claude.json"),
			)
		}
		envCandidates = []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"}

	case "codex":
		if oauthDir != "" {
			fileCandidates = append(fileCandidates,
				filepath.Join(oauthDir, ".codex", "auth.json"),
			)
			base := filepath.Base(filepath.Clean(oauthDir))
			if base == ".codex" || base == "codex" {
				fileCandidates = append(fileCandidates, filepath.Join(oauthDir, "auth.json"))
			}
		}
		if codexHome := strings.TrimSpace(getenv("CODEX_HOME")); codexHome != "" {
			fileCandidates = append(fileCandidates, filepath.Join(codexHome, "auth.json"))
		}
		if homeDir != "" {
			fileCandidates = append(fileCandidates, filepath.Join(homeDir, ".codex", "auth.json"))
		}
		envCandidates = []string{"OPENAI_API_KEY"}

	case "opencode":
		if oauthDir != "" {
			fileCandidates = append(fileCandidates,
				filepath.Join(oauthDir, ".config", "opencode", "auth.json"),
				filepath.Join(oauthDir, ".local", "share", "opencode", "auth.json"),
				filepath.Join(oauthDir, "opencode", "auth.json"),
			)
			if filepath.Base(filepath.Clean(oauthDir)) == "opencode" {
				fileCandidates = append(fileCandidates,
					filepath.Join(oauthDir, "auth.json"),
					filepath.Join(oauthDir, "opencode.json"),
				)
			}
		}
		if homeDir != "" {
			fileCandidates = append(fileCandidates,
				filepath.Join(homeDir, ".config", "opencode", "auth.json"),
				filepath.Join(homeDir, ".local", "share", "opencode", "auth.json"),
				filepath.Join(homeDir, ".config", "opencode", "opencode.json"),
			)
		}
		envCandidates = []string{"OPENCODE_API_KEY", "OPENCODE_AUTH_TOKEN"}

	case "pi":
		if oauthDir != "" {
			fileCandidates = append(fileCandidates,
				filepath.Join(oauthDir, ".pi", "agent", "auth.json"),
				filepath.Join(oauthDir, ".pi", "auth.json"),
				filepath.Join(oauthDir, "pi", "auth.json"),
			)
			base := filepath.Base(filepath.Clean(oauthDir))
			if base == ".pi" || base == "pi" {
				fileCandidates = append(fileCandidates, filepath.Join(oauthDir, "auth.json"))
			}
		}
		if homeDir != "" {
			fileCandidates = append(fileCandidates,
				filepath.Join(homeDir, ".pi", "agent", "auth.json"),
				filepath.Join(homeDir, ".pi", "auth.json"),
				filepath.Join(homeDir, ".config", "pi", "auth.json"),
			)
		}
		envCandidates = []string{"PI_API_KEY"}
	}

	for _, path := range fileCandidates {
		if regularFileExists(path) {
			return true, path
		}
	}
	for _, key := range envCandidates {
		if strings.TrimSpace(getenv(key)) != "" {
			return true, "env:" + key
		}
	}
	return false, ""
}

func regularFileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

type roleSelection struct {
	Harness string
	Tiers   []config.ModelTier
}

type retroSelection struct {
	Harness string
	Model   string
}

type crewWizardSelections struct {
	Planner  roleSelection
	Coder    roleSelection
	Reviewer roleSelection
	Retro    retroSelection
}

func runCrewWizard(
	reader *bufio.Reader,
	stdout, stderr io.Writer,
	oauthMount string,
	templateYAML []byte,
	prober HarnessProber,
) (crewWizardSelections, error) {
	if prober == nil {
		prober = defaultHarnessProber
	}

	probed := prober(oauthMount)
	availByName := make(map[string]HarnessAvailability, len(probed))
	var availableNames []string
	for _, h := range probed {
		availByName[h.Name] = h
		if h.Available() {
			availableNames = append(availableNames, h.Name)
		}
	}

	_, _ = fmt.Fprintln(stdout, "Crew setup wizard (press Enter to accept defaults):")
	if len(availableNames) > 0 {
		_, _ = fmt.Fprintf(stdout, "  Ready harnesses on this host: %s\n", strings.Join(availableNames, ", "))
	} else {
		_, _ = fmt.Fprintln(stdout, "  Ready harnesses on this host: none")
		_, _ = fmt.Fprintln(stderr, "WARNING: no harnesses passed availability check on this host (binary + login required):")
		for _, h := range probed {
			_, _ = fmt.Fprintf(stderr, "  - %s: %s\n", h.Name, h.MissingReason())
		}
	}

	var tmplCfg config.Config
	_ = yaml.Unmarshal(templateYAML, &tmplCfg)

	chooseDefaultHarness := func(templateDefault string) string {
		trimmed := strings.TrimSpace(templateDefault)
		if trimmed != "" && slices.Contains(availableNames, trimmed) {
			return trimmed
		}
		if len(availableNames) > 0 {
			return availableNames[0]
		}
		if trimmed != "" {
			return trimmed
		}
		return knownHarnessSpecs[0].Name
	}

	promptRole := func(roleName, templateDefaultHarness string) (roleSelection, error) {
		_, _ = fmt.Fprintf(stdout, "\n[%s]\n", roleName)
		harnessName, err := promptHarness(reader, stdout, stderr, roleName, chooseDefaultHarness(templateDefaultHarness), availableNames, availByName)
		if err != nil {
			return roleSelection{}, err
		}

		spec, _ := lookupHarnessSpec(harnessName)
		_, _ = fmt.Fprintf(stdout, "  Suggested models for %s: %s\n", harnessName, strings.Join(spec.SuggestedModels, ", "))

		tier1, err := promptLine(reader, stdout, fmt.Sprintf("  Everyday model (tier 1) [%s]: ", spec.DefaultModel))
		if err != nil {
			return roleSelection{}, err
		}
		if tier1 == "" {
			tier1 = spec.DefaultModel
		}

		tier2, err := promptLine(reader, stdout, "  Escalation model (tier 2, optional; Enter to skip): ")
		if err != nil {
			return roleSelection{}, err
		}

		tiers := []config.ModelTier{{Model: tier1}}
		if tier2 != "" {
			tiers = append(tiers, config.ModelTier{Model: tier2})
		}

		return roleSelection{
			Harness: harnessName,
			Tiers:   tiers,
		}, nil
	}

	planner, err := promptRole("planner", tmplCfg.Crew.Planner.Harness)
	if err != nil {
		return crewWizardSelections{}, err
	}
	coder, err := promptRole("coder", tmplCfg.Crew.Coder.Harness)
	if err != nil {
		return crewWizardSelections{}, err
	}
	reviewer, err := promptRole("reviewer", tmplCfg.Crew.Reviewer.Harness)
	if err != nil {
		return crewWizardSelections{}, err
	}

	_, _ = fmt.Fprintln(stdout, "\n[retro]")
	retroHarness, err := promptHarness(reader, stdout, stderr, "retro", chooseDefaultHarness(tmplCfg.Retro.Harness), availableNames, availByName)
	if err != nil {
		return crewWizardSelections{}, err
	}
	retroSpec, _ := lookupHarnessSpec(retroHarness)
	_, _ = fmt.Fprintf(stdout, "  Suggested models for %s: %s\n", retroHarness, strings.Join(retroSpec.SuggestedModels, ", "))
	retroModel, err := promptLine(reader, stdout, fmt.Sprintf("  Model [%s]: ", retroSpec.DefaultModel))
	if err != nil {
		return crewWizardSelections{}, err
	}
	if retroModel == "" {
		retroModel = retroSpec.DefaultModel
	}

	return crewWizardSelections{
		Planner:  planner,
		Coder:    coder,
		Reviewer: reviewer,
		Retro: retroSelection{
			Harness: retroHarness,
			Model:   retroModel,
		},
	}, nil
}

func promptHarness(
	reader *bufio.Reader,
	stdout, stderr io.Writer,
	roleName string,
	defaultHarness string,
	availableNames []string,
	availByName map[string]HarnessAvailability,
) (string, error) {
	if len(availableNames) > 0 {
		_, _ = fmt.Fprintf(stdout, "  Recommended harnesses: %s\n", strings.Join(availableNames, ", "))
	}

	validNames := knownHarnessNames()
	for {
		ans, err := promptLine(reader, stdout, fmt.Sprintf("  Harness [%s]: ", defaultHarness))
		if err != nil {
			return "", err
		}
		chosen := ans
		if chosen == "" {
			chosen = defaultHarness
		}
		if _, ok := lookupHarnessSpec(chosen); !ok {
			_, _ = fmt.Fprintf(stderr, "invalid harness %q for %s; choose one of: %s\n", chosen, roleName, strings.Join(validNames, ", "))
			continue
		}
		if avail, exists := availByName[chosen]; exists && !avail.Available() {
			_, _ = fmt.Fprintf(stderr, "WARNING: harness %q for role %q is not ready on this host (%s)\n", chosen, roleName, avail.MissingReason())
		}
		return chosen, nil
	}
}

func promptConfirmOverwrite(reader *bufio.Reader, stdout io.Writer, targetDir string, existing []string) (bool, error) {
	hasFactoryYAML := false
	for _, p := range existing {
		if filepath.Base(p) == "factory.yaml" {
			hasFactoryYAML = true
			break
		}
	}

	var prompt string
	if hasFactoryYAML {
		prompt = fmt.Sprintf("factory.yaml already exists in %s. Overwrite existing files? [y/N]: ", targetDir)
	} else {
		prompt = fmt.Sprintf("Existing stamped files found in %s (%d file(s)). Overwrite? [y/N]: ", targetDir, len(existing))
	}

	ans, err := promptLine(reader, stdout, prompt)
	if err != nil {
		return false, err
	}
	lower := strings.ToLower(ans)
	return lower == "y" || lower == "yes", nil
}

func promptLine(reader *bufio.Reader, stdout io.Writer, prompt string) (string, error) {
	_, _ = fmt.Fprint(stdout, prompt)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if errors.Is(err, io.EOF) && line == "" {
		return "", io.EOF
	}
	return strings.TrimSpace(line), nil
}

func applyCrewSelectionsToYAML(rawYAML []byte, sel crewWizardSelections) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(rawYAML, &doc); err != nil {
		return nil, fmt.Errorf("parse rendered factory.yaml: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("unexpected factory.yaml structure: root must be a YAML mapping")
	}
	root := doc.Content[0]

	crewNode := findOrCreateMappingKey(root, "crew")
	if err := applyRoleNode(crewNode, "planner", sel.Planner); err != nil {
		return nil, err
	}
	if err := applyRoleNode(crewNode, "coder", sel.Coder); err != nil {
		return nil, err
	}
	if err := applyRoleNode(crewNode, "reviewer", sel.Reviewer); err != nil {
		return nil, err
	}

	retroNode := findOrCreateMappingKey(root, "retro")
	setMappingScalar(retroNode, "harness", sel.Retro.Harness)
	setMappingScalar(retroNode, "model", sel.Retro.Model)

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, fmt.Errorf("encode updated factory.yaml: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("close yaml encoder: %w", err)
	}
	return buf.Bytes(), nil
}

func applyRoleNode(crewNode *yaml.Node, roleName string, sel roleSelection) error {
	roleNode := findOrCreateMappingKey(crewNode, roleName)
	setMappingScalar(roleNode, "harness", sel.Harness)

	tiersSeq := &yaml.Node{
		Kind: yaml.SequenceNode,
		Tag:  "!!seq",
	}
	for _, t := range sel.Tiers {
		item := &yaml.Node{
			Kind:  yaml.MappingNode,
			Tag:   "!!map",
			Style: yaml.FlowStyle,
			Content: []*yaml.Node{
				scalarNode("model"),
				scalarNode(t.Model),
			},
		}
		if h := strings.TrimSpace(t.Harness); h != "" {
			item.Content = append(item.Content, scalarNode("harness"), scalarNode(h))
		}
		tiersSeq.Content = append(tiersSeq.Content, item)
	}
	setMappingNode(roleNode, "tiers", tiersSeq)
	return nil
}

func findOrCreateMappingKey(parent *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(parent.Content); i += 2 {
		if parent.Content[i].Value == key {
			if parent.Content[i+1].Kind == yaml.MappingNode {
				return parent.Content[i+1]
			}
			m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			parent.Content[i+1] = m
			return m
		}
	}
	m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	parent.Content = append(parent.Content, scalarNode(key), m)
	return m
}

func setMappingScalar(parent *yaml.Node, key, value string) {
	setMappingNode(parent, key, scalarNode(value))
}

func setMappingNode(parent *yaml.Node, key string, val *yaml.Node) {
	for i := 0; i+1 < len(parent.Content); i += 2 {
		if parent.Content[i].Value == key {
			parent.Content[i+1] = val
			return
		}
	}
	parent.Content = append(parent.Content, scalarNode(key), val)
}

func scalarNode(v string) *yaml.Node {
	return &yaml.Node{
		Kind:  yaml.ScalarNode,
		Tag:   "!!str",
		Value: v,
	}
}
