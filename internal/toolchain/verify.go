package toolchain

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Ali4mini/software-factory/internal/config"
)

var (
	reEnvAssignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

	shellKeywordsAndBuiltins = map[string]bool{
		"if":       true,
		"then":     true,
		"else":     true,
		"elif":     true,
		"fi":       true,
		"for":      true,
		"in":       true,
		"do":       true,
		"done":     true,
		"while":    true,
		"until":    true,
		"case":     true,
		"esac":     true,
		"{":        true,
		"}":        true,
		"(":        true,
		")":        true,
		"!":        true,
		"[[":       true,
		"]]":       true,
		"[":        true,
		"test":     true,
		"cd":       true,
		"export":   true,
		"unset":    true,
		"set":      true,
		"source":   true,
		".":        true,
		"echo":     true,
		"printf":   true,
		"true":     true,
		"false":    true,
		"exit":     true,
		"return":   true,
		"shift":    true,
		"eval":     true,
		"exec":     true,
		"command":  true,
		"builtin":  true,
		"type":     true,
		"pwd":      true,
		"pushd":    true,
		"popd":     true,
		"read":     true,
		"local":    true,
		"declare":  true,
		"readonly": true,
		"trap":     true,
		"wait":     true,
		"umask":    true,
		"alias":    true,
		"unalias":  true,
	}

	wrapperBinaries = map[string]bool{
		"env":     true,
		"timeout": true,
		"nice":    true,
		"nohup":   true,
		"time":    true,
		"sudo":    true,
		"xargs":   true,
	}

	binaryToTool = map[string]string{
		"python":       "python",
		"python3":      "python",
		"pip":          "python",
		"pip3":         "python",
		"pytest":       "python",
		"poetry":       "python",
		"uv":           "python",
		"ruff":         "python",
		"flake8":       "python",
		"mypy":         "python",
		"black":        "python",
		"django-admin": "python",
		"node":         "node",
		"npm":          "node",
		"npx":          "node",
		"yarn":         "node",
		"pnpm":         "node",
		"vitest":       "node",
		"jest":         "node",
		"eslint":       "node",
		"tsc":          "node",
		"go":           "go",
		"gofmt":        "go",
		"golangci-lint": "go",
		"ruby":         "ruby",
		"bundle":       "ruby",
		"bundler":      "ruby",
		"rake":         "ruby",
		"rspec":        "ruby",
		"rubocop":      "ruby",
		"cargo":        "rust",
		"rustc":        "rust",
		"rustfmt":      "rust",
	}
)

// ExtractVerifyBinaries parses build, test, lint, and custom verify commands and returns
// the deduplicated list of external binary names they invoke.
func ExtractVerifyBinaries(v config.VerifyConfig) []string {
	var cmds []string
	if s := strings.TrimSpace(v.Build); s != "" {
		cmds = append(cmds, s)
	}
	if s := strings.TrimSpace(v.Test); s != "" {
		cmds = append(cmds, s)
	}
	if s := strings.TrimSpace(v.Lint); s != "" {
		cmds = append(cmds, s)
	}
	for _, c := range v.Custom {
		if s := strings.TrimSpace(c.Command); s != "" {
			cmds = append(cmds, s)
		}
	}

	seen := make(map[string]struct{})
	var out []string
	for _, cmd := range cmds {
		for _, bin := range ExtractCommandBinaries(cmd) {
			if _, ok := seen[bin]; ok {
				continue
			}
			seen[bin] = struct{}{}
			out = append(out, bin)
		}
	}
	return out
}

// ExtractCommandBinaries extracts invoked external binary names from a shell command string,
// handling pipelines, && / || / ; lists, env assignments, shell keywords/builtins,
// and common wrapper commands (env, xargs, timeout, sh -c).
func ExtractCommandBinaries(cmd string) []string {
	segments := splitShellSegments(cmd)
	seen := make(map[string]struct{})
	var out []string

	addBin := func(raw string) {
		bin := normalizeBinaryToken(raw)
		if bin == "" {
			return
		}
		if _, ok := seen[bin]; ok {
			return
		}
		seen[bin] = struct{}{}
		out = append(out, bin)
	}

	for _, seg := range segments {
		tokens := tokenizeShellSegment(seg)
		extractFromTokens(tokens, addBin)
	}
	return out
}

func extractFromTokens(tokens []string, addBin func(string)) {
	i := 0
	for i < len(tokens) {
		tok := tokens[i]
		if tok == "" {
			i++
			continue
		}
		// Skip redirections like >file, 2>&1, <file.
		if isRedirectionToken(tok) {
			if tok == ">" || tok == ">>" || tok == "<" || tok == "2>" || tok == "1>" || tok == "&>" {
				i += 2
			} else {
				i++
			}
			continue
		}
		// Skip leading env assignments like FOO=bar.
		if reEnvAssignment.MatchString(tok) {
			i++
			continue
		}
		// Skip shell keywords and builtins.
		if shellKeywordsAndBuiltins[tok] {
			// If it's `if`/`while`/`elif`/`!` followed by a command, continue scanning.
			if tok == "if" || tok == "elif" || tok == "while" || tok == "until" || tok == "then" || tok == "do" || tok == "else" || tok == "!" {
				i++
				continue
			}
			// Builtins like `cd backend` consume the rest of this segment.
			return
		}

		// Handle `sh -c "..."` / `bash -c "..."` by parsing the inner script.
		baseTok := filepath.Base(tok)
		if baseTok == "sh" || baseTok == "bash" {
			for j := i + 1; j < len(tokens)-1; j++ {
				if tokens[j] == "-c" || tokens[j] == "-lc" || tokens[j] == "-ec" {
					for _, inner := range ExtractCommandBinaries(tokens[j+1]) {
						addBin(inner)
					}
					return
				}
			}
			return
		}

		// Handle wrapper binaries (e.g. xargs -0 -r clang-tidy, env FOO=1 pytest, timeout 30 go test).
		if wrapperBinaries[baseTok] {
			nextIdx := skipWrapperArgs(baseTok, tokens, i+1)
			if nextIdx < len(tokens) {
				extractFromTokens(tokens[nextIdx:], addBin)
			}
			return
		}

		addBin(tok)
		return
	}
}

func skipWrapperArgs(wrapper string, tokens []string, idx int) int {
	for idx < len(tokens) {
		tok := tokens[idx]
		if tok == "--" {
			return idx + 1
		}
		if wrapper == "env" && reEnvAssignment.MatchString(tok) {
			idx++
			continue
		}
		if wrapper == "timeout" && !strings.HasPrefix(tok, "-") {
			// First non-flag arg to timeout is the duration (e.g. 30s).
			idx++
			return idx
		}
		if strings.HasPrefix(tok, "-") {
			// Flags that take a separate argument.
			if (wrapper == "xargs" && (tok == "-n" || tok == "-P" || tok == "-I" || tok == "-L" || tok == "-d")) ||
				(wrapper == "env" && (tok == "-u" || tok == "-C")) ||
				(wrapper == "timeout" && (tok == "-k" || tok == "-s")) ||
				(wrapper == "nice" && tok == "-n") ||
				(wrapper == "sudo" && (tok == "-u" || tok == "-g")) {
				idx += 2
				continue
			}
			idx++
			continue
		}
		break
	}
	return idx
}

func normalizeBinaryToken(tok string) string {
	s := strings.TrimSpace(tok)
	if s == "" {
		return ""
	}
	// Ignore variable expansions, flags, or repo-relative scripts (e.g. ./gradlew, ../scripts/test.sh).
	if strings.HasPrefix(s, "$") || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") {
		return ""
	}
	if strings.Contains(s, "/") {
		// Relative paths like scripts/run.sh live inside the repo workspace.
		if !strings.HasPrefix(s, "/") {
			return ""
		}
		s = filepath.Base(s)
	}
	if shellKeywordsAndBuiltins[s] {
		return ""
	}
	return s
}

func isRedirectionToken(tok string) bool {
	return strings.HasPrefix(tok, ">") ||
		strings.HasPrefix(tok, "<") ||
		strings.HasPrefix(tok, "2>") ||
		strings.HasPrefix(tok, "1>") ||
		strings.HasPrefix(tok, "&>")
}

// splitShellSegments splits a shell command line on &&, ||, ;, |, and newlines
// while respecting single quotes, double quotes, and backslash escapes.
func splitShellSegments(cmd string) []string {
	var segments []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false

	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			segments = append(segments, s)
		}
		cur.Reset()
	}

	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && !inSingle {
			cur.WriteByte(ch)
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			cur.WriteByte(ch)
			continue
		}
		if !inSingle && !inDouble {
			if ch == ';' || ch == '\n' {
				flush()
				continue
			}
			if ch == '&' && i+1 < len(cmd) && cmd[i+1] == '&' {
				flush()
				i++
				continue
			}
			if ch == '|' {
				flush()
				if i+1 < len(cmd) && cmd[i+1] == '|' {
					i++
				}
				continue
			}
		}
		cur.WriteByte(ch)
	}
	flush()
	return segments
}

// tokenizeShellSegment splits a single command segment into shell words, stripping outer quotes.
func tokenizeShellSegment(seg string) []string {
	var tokens []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false
	hasToken := false

	flush := func() {
		if hasToken {
			tokens = append(tokens, cur.String())
			cur.Reset()
			hasToken = false
		}
	}

	for i := 0; i < len(seg); i++ {
		ch := seg[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			hasToken = true
			continue
		}
		if ch == '\\' && !inSingle {
			escaped = true
			hasToken = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			hasToken = true
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			hasToken = true
			continue
		}
		if !inSingle && !inDouble && (ch == ' ' || ch == '\t') {
			flush()
			continue
		}
		cur.WriteByte(ch)
		hasToken = true
	}
	flush()
	return tokens
}

// ToolchainsToBinaries maps configured sandbox.toolchains entries (e.g. "python@3.12", "node@20")
// to their primary runtime binaries so preflight doctor checks verify them as well.
func ToolchainsToBinaries(toolchains []string) []string {
	toolToBin := map[string]string{
		"node":   "node",
		"python": "python3",
		"go":     "go",
		"ruby":   "ruby",
		"rust":   "cargo",
	}
	seen := make(map[string]struct{}, len(toolchains))
	var out []string
	for _, raw := range toolchains {
		spec, err := ParseToolSpec(raw)
		if err != nil {
			continue
		}
		bin, ok := toolToBin[spec.Name]
		if !ok {
			continue
		}
		if _, exists := seen[bin]; exists {
			continue
		}
		seen[bin] = struct{}{}
		out = append(out, bin)
	}
	return out
}

// RequiredPreflightBinaries combines verify-command binaries and configured sandbox.toolchains binaries.
func RequiredPreflightBinaries(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	bins := ExtractVerifyBinaries(cfg.Verify)
	tcBins := ToolchainsToBinaries(cfg.Sandbox.Toolchains)
	return dedupeTrimmed(append(bins, tcBins...))
}

// MergeVerifyTools attaches verify binaries to dt and ensures any runtime inferred from
// verify binaries (e.g. pytest -> python, npm -> node) is present in dt.Tools.
func MergeVerifyTools(dt *DetectedToolchain, v config.VerifyConfig) {
	if dt == nil {
		return
	}
	bins := ExtractVerifyBinaries(v)
	dt.VerifyBinaries = dedupeTrimmed(append(dt.VerifyBinaries, bins...))

	have := make(map[string]bool, len(dt.Tools))
	for _, t := range dt.Tools {
		have[t.Name] = true
	}

	for _, bin := range dt.VerifyBinaries {
		toolName, ok := binaryToTool[bin]
		if !ok || have[toolName] {
			continue
		}
		have[toolName] = true
		dt.Tools = append(dt.Tools, ToolSpec{
			Name:    toolName,
			Version: defaultToolVersions[toolName],
			Source:  "verify:" + bin,
		})
	}
	sortTools(dt.Tools)
}
