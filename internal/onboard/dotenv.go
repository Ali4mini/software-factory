package onboard

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/Ali4mini/software-factory/internal/ports"
)

// DotEnvConfig holds the values to write or merge into a project's .env file.
type DotEnvConfig struct {
	ProjectName   string
	BindHost      string
	CorePort      int
	DashboardPort int
	GitHubToken   string
	BotLogin      string
	OperatorsJSON string
	OAuthMount    string
}

// DotEnvResult describes the outcome of writing or updating .env.
type DotEnvResult struct {
	Path      string
	Created   bool
	Updated   bool
	Preserved bool
	Mode      os.FileMode
}

// WriteOrUpdateDotEnv creates or idempotently updates <outDir>/.env with strict 0600 permissions.
// Existing keys and secrets are preserved unless missing or explicitly overridden.
func WriteOrUpdateDotEnv(outDir string, cfg DotEnvConfig) (DotEnvResult, error) {
	envPath := filepath.Join(outDir, ".env")
	res := DotEnvResult{Path: envPath, Mode: 0o600}

	var existing map[string]string
	var existingRaw []byte
	var existingMode os.FileMode
	fileExists := false

	if info, err := os.Stat(envPath); err == nil {
		fileExists = true
		existingMode = info.Mode().Perm()
		existingRaw, _ = os.ReadFile(envPath)
		parsed, parseErr := ports.ParseDotEnv(envPath)
		if parseErr != nil {
			return res, fmt.Errorf("parse existing .env: %w", parseErr)
		}
		existing = parsed
	} else if !os.IsNotExist(err) {
		return res, fmt.Errorf("stat %s: %w", envPath, err)
	} else {
		existing = make(map[string]string)
	}

	// Resolve effective values: explicit config takes precedence where provided,
	// otherwise preserve existing values from .env on re-run.
	projectName := firstNonEmpty(existing["FACTORY_PROJECT"], cfg.ProjectName)
	bindHost := firstNonEmpty(cfg.BindHost, existing["FACTORY_VPN_BIND_ADDR"], ports.DefaultHost)
	corePort := cfg.CorePort
	if corePort <= 0 {
		if p, ok := parsePortFromEnv(existing["FACTORY_CORE_PORT"], existing["FACTORY_BIND_ADDR"]); ok {
			corePort = p
		} else {
			corePort = ports.DefaultCorePort
		}
	}
	dashPort := cfg.DashboardPort
	if dashPort <= 0 {
		if p, ok := parsePortFromEnv(existing["FACTORY_DASHBOARD_PORT"], ""); ok {
			dashPort = p
		} else {
			dashPort = ports.DefaultDashboardPort
		}
	}

	coreAddr := ports.FormatHostPort(bindHost, corePort)
	token := firstNonEmpty(cfg.GitHubToken, existing["FACTORY_GITHUB_TOKEN"])
	botLogin := firstNonEmpty(cfg.BotLogin, existing["FACTORY_GITHUB_BOT_LOGIN"], "factory-bot-"+projectName)
	operatorsJSON := firstNonEmpty(cfg.OperatorsJSON, existing["FACTORY_OPERATORS_JSON"], "{}")
	oauthMount := firstNonEmpty(cfg.OAuthMount, existing["FACTORY_OAUTH_MOUNT"])

	managed := map[string]string{
		"FACTORY_PROJECT":          projectName,
		"FACTORY_BIND_ADDR":        coreAddr,
		"FACTORY_CORE_PORT":        strconv.Itoa(corePort),
		"FACTORY_VPN_BIND_ADDR":    bindHost,
		"FACTORY_DASHBOARD_PORT":   strconv.Itoa(dashPort),
		"FACTORY_GITHUB_TOKEN":     token,
		"FACTORY_GITHUB_BOT_LOGIN": botLogin,
		"FACTORY_OPERATORS_JSON":   operatorsJSON,
	}
	if oauthMount != "" {
		managed["FACTORY_OAUTH_MOUNT"] = oauthMount
	}

	// Preserve any extra user-defined keys from existing .env.
	var extraKeys []string
	for k := range existing {
		if _, isManaged := managed[k]; !isManaged {
			extraKeys = append(extraKeys, k)
		}
	}
	sort.Strings(extraKeys)

	rendered := renderOnboardDotEnv(projectName, managed, existing, extraKeys)

	if fileExists && string(existingRaw) == rendered && existingMode == 0o600 {
		res.Preserved = true
		res.Mode = existingMode
		return res, nil
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return res, fmt.Errorf("create output directory %s: %w", outDir, err)
	}

	// Write atomically via a same-directory 0600 temp file + Sync + Close + Rename
	// so .env is never partially written or world-readable.
	tmpFile, err := os.CreateTemp(outDir, ".env.tmp.*")
	if err != nil {
		return res, fmt.Errorf("create temp file for %s: %w", envPath, err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if chmodErr := tmpFile.Chmod(0o600); chmodErr != nil {
		_ = tmpFile.Close()
		return res, fmt.Errorf("chmod 0600 %s: %w", tmpPath, chmodErr)
	}
	if _, writeErr := tmpFile.WriteString(rendered); writeErr != nil {
		_ = tmpFile.Close()
		return res, fmt.Errorf("write %s: %w", tmpPath, writeErr)
	}
	if syncErr := tmpFile.Sync(); syncErr != nil {
		_ = tmpFile.Close()
		return res, fmt.Errorf("sync %s: %w", tmpPath, syncErr)
	}
	if closeErr := tmpFile.Close(); closeErr != nil {
		return res, fmt.Errorf("close %s: %w", tmpPath, closeErr)
	}
	if renameErr := os.Rename(tmpPath, envPath); renameErr != nil {
		return res, fmt.Errorf("rename %s -> %s: %w", tmpPath, envPath, renameErr)
	}
	cleanupTmp = false
	if chmodErr := os.Chmod(envPath, 0o600); chmodErr != nil {
		return res, fmt.Errorf("chmod 0600 %s: %w", envPath, chmodErr)
	}

	if fileExists {
		res.Updated = true
	} else {
		res.Created = true
	}
	res.Mode = 0o600
	return res, nil
}

func renderOnboardDotEnv(projectName string, managed, existing map[string]string, extraKeys []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Generated by `factory onboard` for project %s\n", projectName)
	b.WriteString("# Permissions are restricted to 0600. Never commit this file.\n\n")

	fmt.Fprintf(&b, "FACTORY_PROJECT=%s\n", managed["FACTORY_PROJECT"])
	fmt.Fprintf(&b, "FACTORY_BIND_ADDR=%s\n", managed["FACTORY_BIND_ADDR"])
	b.WriteString("# FACTORY_CORE_PORT is the published host port. Compose maps it to container port 8080.\n")
	fmt.Fprintf(&b, "FACTORY_CORE_PORT=%s\n", managed["FACTORY_CORE_PORT"])
	fmt.Fprintf(&b, "FACTORY_VPN_BIND_ADDR=%s\n", managed["FACTORY_VPN_BIND_ADDR"])
	fmt.Fprintf(&b, "FACTORY_DASHBOARD_PORT=%s\n", managed["FACTORY_DASHBOARD_PORT"])
	if oauth := managed["FACTORY_OAUTH_MOUNT"]; oauth != "" {
		fmt.Fprintf(&b, "FACTORY_OAUTH_MOUNT=%s\n", oauth)
	}
	b.WriteString("\n")

	fmt.Fprintf(&b, "FACTORY_GITHUB_TOKEN=%s\n", managed["FACTORY_GITHUB_TOKEN"])
	fmt.Fprintf(&b, "FACTORY_GITHUB_BOT_LOGIN=%s\n", managed["FACTORY_GITHUB_BOT_LOGIN"])
	fmt.Fprintf(&b, "FACTORY_OPERATORS_JSON=%s\n", formatDotEnvValue(managed["FACTORY_OPERATORS_JSON"]))

	if len(extraKeys) > 0 {
		b.WriteString("\n# Preserved custom variables\n")
		for _, k := range extraKeys {
			fmt.Fprintf(&b, "%s=%s\n", k, formatDotEnvValue(existing[k]))
		}
	}

	return b.String()
}

func formatDotEnvValue(v string) string {
	if v == "" {
		return ""
	}
	if strings.ContainsAny(v, "\r\n") {
		v = strings.ReplaceAll(v, "\r", "")
		v = strings.ReplaceAll(v, "\n", "")
	}
	// Single-quote values with whitespace, JSON punctuation, or '#' when they contain no single quote
	// so both Docker Compose and ports.ParseDotEnv round-trip them without escaping.
	if strings.ContainsAny(v, " \t\"{}[]#") && !strings.Contains(v, "'") {
		return "'" + v + "'"
	}
	// When the value contains a single quote, avoid strconv.Quote (which escapes `"` to `\"`
	// and does not round-trip through ports.ParseDotEnv). Leaving it unquoted preserves
	// embedded quotes and JSON structure verbatim.
	return v
}

func parsePortFromEnv(portVal, hostPortVal string) (int, bool) {
	if pStr := strings.TrimSpace(portVal); pStr != "" {
		if p, err := strconv.Atoi(pStr); err == nil && p >= 1 && p <= ports.MaxPort {
			return p, true
		}
	}
	if hp := strings.TrimSpace(hostPortVal); hp != "" {
		if _, p, err := ports.ParseHostPort(hp, ports.DefaultHost, ports.DefaultCorePort); err == nil && p >= 1 && p <= ports.MaxPort {
			return p, true
		}
	}
	return 0, false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
