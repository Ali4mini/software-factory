package toolchain

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// ToolSpec describes a single runtime toolchain detected in a repository or pinned by an operator.
type ToolSpec struct {
	Name    string `yaml:"name" json:"name"`
	Version string `yaml:"version,omitempty" json:"version,omitempty"`
	Source  string `yaml:"source,omitempty" json:"source,omitempty"`
}

// DetectedToolchain captures all runtimes, verify binaries, and extra OS packages
// required for a project's sandbox container.
type DetectedToolchain struct {
	Tools          []ToolSpec `json:"tools"`
	VerifyBinaries []string   `json:"verify_binaries,omitempty"`
	ExtraPackages  []string   `json:"extra_packages,omitempty"`
}

// Overrides allows operators to pin or extend detected toolchains and OS packages.
type Overrides struct {
	Tools         []string
	ExtraPackages []string
}

type signalPriority int

const (
	priorityManifest    signalPriority = 10
	priorityVersionFile signalPriority = 20
	priorityDockerfile  signalPriority = 30
	priorityOverride    signalPriority = 40
)

type toolCandidate struct {
	spec            ToolSpec
	versionPriority signalPriority
}

var (
	skipScanDirs = map[string]bool{
		".git":         true,
		"node_modules": true,
		"vendor":       true,
		".venv":        true,
		"venv":         true,
		"__pycache__":  true,
		"dist":         true,
		"build":        true,
		".next":        true,
		"target":       true,
		".devcontainer": true,
	}

	canonicalToolOrder = map[string]int{
		"python": 1,
		"node":   2,
		"go":     3,
		"ruby":   4,
		"rust":   5,
	}

	defaultToolVersions = map[string]string{
		"node":   "22",
		"python": "3.12",
		"go":     "1.22",
		"ruby":   "3.3",
		"rust":   "1.80",
	}

	reVersionNumber     = regexp.MustCompile(`(\d+(?:\.\d+){0,2})`)
	reDockerTagVersion  = regexp.MustCompile(`^[vV]?(\d+(?:\.\d+){0,2})(?:$|[^0-9])`)
	reGoModVersion      = regexp.MustCompile(`(?m)^\s*go\s+(\d+\.\d+(?:\.\d+)?)\b`)
	rePyprojectRequires = regexp.MustCompile(`(?m)^\s*requires-python\s*=\s*["']([^"']+)["']`)
	reGemfileRuby       = regexp.MustCompile(`(?m)^\s*ruby\s+["']([^"']+)["']`)
	reRustChannel       = regexp.MustCompile(`(?m)^\s*channel\s*=\s*["']([^"']+)["']`)
	reCargoRustVersion  = regexp.MustCompile(`(?m)^\s*rust-version\s*=\s*["']([^"']+)["']`)
)

// ParseToolSpec parses an operator toolchain specification such as "python@3.12",
// "node:20", or "rust" into a normalized ToolSpec.
func ParseToolSpec(raw string) (ToolSpec, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ToolSpec{}, fmt.Errorf("empty toolchain spec")
	}

	name := s
	version := ""
	if idx := strings.IndexAny(s, "@:"); idx >= 0 {
		name = strings.TrimSpace(s[:idx])
		version = strings.TrimSpace(s[idx+1:])
	}
	name = normalizeToolName(name)
	if !isSupportedTool(name) {
		return ToolSpec{}, fmt.Errorf("unsupported toolchain %q (supported: go, node, python, ruby, rust)", raw)
	}
	version = strings.TrimPrefix(version, "v")
	return ToolSpec{
		Name:    name,
		Version: version,
		Source:  "override",
	}, nil
}

func isSupportedTool(name string) bool {
	_, ok := defaultToolVersions[name]
	return ok
}

func normalizeToolName(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "node", "nodejs", "node.js":
		return "node"
	case "python", "python3", "py":
		return "python"
	case "go", "golang":
		return "go"
	case "ruby", "rb":
		return "ruby"
	case "rust", "cargo":
		return "rust"
	default:
		return strings.ToLower(strings.TrimSpace(name))
	}
}

// DetectRepo scans repoDir (up to depth 2 for monorepo layouts like frontend/ + backend/)
// for toolchain manifests, version files, and Dockerfiles, then applies operator overrides.
func DetectRepo(repoDir string, overrides Overrides) (*DetectedToolchain, error) {
	candidates := make(map[string]toolCandidate)

	record := func(name, version, source string, prio signalPriority) {
		name = normalizeToolName(name)
		if name == "" {
			return
		}
		version = strings.TrimSpace(strings.TrimPrefix(version, "v"))
		existing, ok := candidates[name]
		if !ok {
			vPrio := signalPriority(0)
			if version != "" {
				vPrio = prio
			}
			candidates[name] = toolCandidate{
				spec:            ToolSpec{Name: name, Version: version, Source: source},
				versionPriority: vPrio,
			}
			return
		}
		// Fill in or upgrade version whenever the new signal has a concrete version
		// and either existing has no version or the new signal has strictly higher priority.
		if version != "" && (existing.spec.Version == "" || prio > existing.versionPriority) {
			candidates[name] = toolCandidate{
				spec:            ToolSpec{Name: name, Version: version, Source: source},
				versionPriority: prio,
			}
		}
	}

	cleanDir := strings.TrimSpace(repoDir)
	if cleanDir != "" {
		info, err := os.Stat(cleanDir)
		if err != nil {
			return nil, fmt.Errorf("stat repo dir %s: %w", cleanDir, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("repo path %s is not a directory", cleanDir)
		}

		err = filepath.WalkDir(cleanDir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			rel, err := filepath.Rel(cleanDir, path)
			if err != nil {
				return nil
			}
			if rel == "." {
				return nil
			}
			depth := strings.Count(filepath.ToSlash(rel), "/")
			if d.IsDir() {
				if skipScanDirs[d.Name()] || depth >= 2 {
					return filepath.SkipDir
				}
				return nil
			}
			if depth > 2 {
				return nil
			}

			base := d.Name()
			relSlash := filepath.ToSlash(rel)

			switch {
			case isDockerfileName(base):
				for _, spec := range parseDockerfileSignals(path, relSlash) {
					record(spec.Name, spec.Version, spec.Source, priorityDockerfile)
				}
			case base == "package.json":
				ver := parsePackageJSONNodeVersion(path)
				record("node", ver, relSlash, priorityManifest)
			case base == ".nvmrc" || base == ".node-version":
				ver := parseSimpleVersionFile(path)
				record("node", ver, relSlash, priorityVersionFile)
			case base == "pyproject.toml":
				ver := parsePyprojectPythonVersion(path)
				record("python", ver, relSlash, priorityManifest)
			case base == ".python-version":
				ver := parseSimpleVersionFile(path)
				record("python", ver, relSlash, priorityVersionFile)
			case base == "Pipfile" || base == "requirements.txt" || (strings.HasPrefix(base, "requirements") && strings.HasSuffix(base, ".txt")):
				record("python", "", relSlash, priorityManifest)
			case base == "go.mod":
				ver := parseGoModVersion(path)
				record("go", ver, relSlash, priorityManifest)
			case base == "Gemfile":
				ver := parseGemfileRubyVersion(path)
				record("ruby", ver, relSlash, priorityManifest)
			case base == ".ruby-version":
				ver := parseSimpleVersionFile(path)
				record("ruby", ver, relSlash, priorityVersionFile)
			case base == "Cargo.toml":
				ver := parseCargoRustVersion(path)
				record("rust", ver, relSlash, priorityManifest)
			case base == "rust-toolchain.toml" || base == "rust-toolchain":
				ver := parseRustToolchainVersion(path)
				record("rust", ver, relSlash, priorityVersionFile)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("scan repo %s: %w", cleanDir, err)
		}
	}

	// Apply operator overrides (highest priority).
	for _, raw := range overrides.Tools {
		spec, err := ParseToolSpec(raw)
		if err != nil {
			return nil, err
		}
		record(spec.Name, spec.Version, "override", priorityOverride)
	}

	// Fill default versions for any detected runtime without a pinned version.
	tools := make([]ToolSpec, 0, len(candidates))
	for _, c := range candidates {
		spec := c.spec
		if spec.Version == "" {
			if def, ok := defaultToolVersions[spec.Name]; ok {
				spec.Version = def
			}
		}
		tools = append(tools, spec)
	}
	sortTools(tools)

	extraPkgs := dedupeTrimmed(overrides.ExtraPackages)

	return &DetectedToolchain{
		Tools:         tools,
		ExtraPackages: extraPkgs,
	}, nil
}

func sortTools(tools []ToolSpec) {
	sort.Slice(tools, func(i, j int) bool {
		oi, oki := canonicalToolOrder[tools[i].Name]
		oj, okj := canonicalToolOrder[tools[j].Name]
		if oki && okj {
			return oi < oj
		}
		if oki != okj {
			return oki
		}
		return tools[i].Name < tools[j].Name
	})
}

func isDockerfileName(name string) bool {
	return name == "Dockerfile" ||
		strings.HasPrefix(name, "Dockerfile.") ||
		strings.HasSuffix(name, ".Dockerfile")
}

func parseDockerfileSignals(path, relSource string) []ToolSpec {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	var found []ToolSpec
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.EqualFold(fields[0], "FROM") {
			continue
		}
		imgRef := ""
		for _, tok := range fields[1:] {
			if strings.HasPrefix(tok, "--") {
				continue
			}
			imgRef = tok
			break
		}
		if imgRef == "" || strings.EqualFold(imgRef, "scratch") {
			continue
		}
		// Strip digest if present.
		if at := strings.IndexByte(imgRef, '@'); at >= 0 {
			imgRef = imgRef[:at]
		}
		repoPart, tag := imgRef, ""
		if colon := strings.LastIndexByte(imgRef, ':'); colon >= 0 {
			// Make sure colon is not part of a registry port (e.g. localhost:5000/node)
			if !strings.Contains(imgRef[colon:], "/") {
				repoPart = imgRef[:colon]
				tag = imgRef[colon+1:]
			}
		}
		// Take final path segment of image name (e.g. docker.io/library/python -> python).
		if slash := strings.LastIndexByte(repoPart, '/'); slash >= 0 {
			repoPart = repoPart[slash+1:]
		}

		toolName := ""
		switch strings.ToLower(repoPart) {
		case "node":
			toolName = "node"
		case "python":
			toolName = "python"
		case "golang", "go":
			toolName = "go"
		case "ruby":
			toolName = "ruby"
		case "rust":
			toolName = "rust"
		}
		if toolName == "" {
			continue
		}
		ver := extractDockerTagVersion(tag)
		found = append(found, ToolSpec{
			Name:    toolName,
			Version: ver,
			Source:  relSource,
		})
	}
	return found
}

func parsePackageJSONNodeVersion(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var pkg struct {
		Engines struct {
			Node string `json:"node"`
		} `json:"engines"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return ""
	}
	return extractLeadingVersion(pkg.Engines.Node)
}

func parseSimpleVersionFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		return extractLeadingVersion(trimmed)
	}
	return ""
}

func parsePyprojectPythonVersion(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if m := rePyprojectRequires.FindStringSubmatch(string(data)); len(m) == 2 {
		return extractLeadingVersion(m[1])
	}
	return ""
}

func parseGoModVersion(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if m := reGoModVersion.FindStringSubmatch(string(data)); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func parseGemfileRubyVersion(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if m := reGemfileRuby.FindStringSubmatch(string(data)); len(m) == 2 {
		return extractLeadingVersion(m[1])
	}
	return ""
}

func parseCargoRustVersion(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if m := reCargoRustVersion.FindStringSubmatch(string(data)); len(m) == 2 {
		return extractLeadingVersion(m[1])
	}
	return ""
}

func parseRustToolchainVersion(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	text := string(data)
	if m := reRustChannel.FindStringSubmatch(text); len(m) == 2 {
		return extractDockerTagVersion(m[1])
	}
	return parseSimpleVersionFile(path)
}

func extractDockerTagVersion(tag string) string {
	s := strings.TrimSpace(tag)
	if s == "" {
		return ""
	}
	m := reDockerTagVersion.FindStringSubmatch(s)
	if len(m) == 2 {
		return m[1]
	}
	return ""
}

func extractLeadingVersion(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	m := reVersionNumber.FindStringSubmatch(s)
	if len(m) == 2 {
		return m[1]
	}
	return ""
}

func dedupeTrimmed(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}
