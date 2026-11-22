package pluginhost

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Ali4mini/software-factory/internal/config"
	"gopkg.in/yaml.v3"
)

const (
	fsRankNone = 0
	fsRankRO   = 1
	fsRankRW   = 2
)

func filesystemRank(level string) (int, error) {
	switch strings.TrimSpace(level) {
	case "", "none":
		return fsRankNone, nil
	case "run-workspace-ro":
		return fsRankRO, nil
	case "run-workspace-rw":
		return fsRankRW, nil
	default:
		return 0, fmt.Errorf("unknown filesystem permission %q (expected none|run-workspace-ro|run-workspace-rw)", level)
	}
}

// CheckPermissions verifies that every permission requested by a plugin manifest
// is strictly within the host-granted permissions from factory.lock.
func CheckPermissions(requested Permissions, granted config.GrantedPermissions) error {
	reqRank, err := filesystemRank(requested.Filesystem)
	if err != nil {
		return fmt.Errorf("requested %w", err)
	}
	grantRank, err := filesystemRank(granted.Filesystem)
	if err != nil {
		return fmt.Errorf("granted %w", err)
	}
	if reqRank > grantRank {
		reqLabel := strings.TrimSpace(requested.Filesystem)
		if reqLabel == "" {
			reqLabel = "none"
		}
		grantLabel := strings.TrimSpace(granted.Filesystem)
		if grantLabel == "" {
			grantLabel = "none"
		}
		return fmt.Errorf("requested filesystem permission %q exceeds granted %q", reqLabel, grantLabel)
	}

	grantedSecrets := make(map[string]struct{}, len(granted.Secrets))
	for _, s := range granted.Secrets {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			grantedSecrets[trimmed] = struct{}{}
		}
	}
	for _, s := range requested.Secrets {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return errors.New("requested secret name must not be empty")
		}
		if _, ok := grantedSecrets[trimmed]; !ok {
			return fmt.Errorf("requested secret %q is not granted in factory.lock", trimmed)
		}
	}

	grantedHosts := make(map[string]struct{}, len(granted.Network))
	for _, h := range granted.Network {
		if norm := normalizeNetworkHost(h); norm != "" {
			grantedHosts[norm] = struct{}{}
		}
	}
	for _, h := range requested.Network {
		norm := normalizeNetworkHost(h)
		if norm == "" {
			return errors.New("requested network host must not be empty")
		}
		if _, ok := grantedHosts[norm]; !ok {
			return fmt.Errorf("requested network host %q is not granted in factory.lock", norm)
		}
	}

	return nil
}

func normalizeNetworkHost(h string) string {
	return strings.ToLower(strings.TrimSpace(h))
}

// ComputeManifestSHA256 computes the canonical "sha256:<64-hex>" digest of rawManifest bytes.
func ComputeManifestSHA256(rawManifest []byte) string {
	sum := sha256.Sum256(rawManifest)
	return fmt.Sprintf("sha256:%x", sum)
}

// IsValidSHA256Digest validates that s has the exact format "sha256:<64 lowercase hex chars>".
func IsValidSHA256Digest(s string) bool {
	if !strings.HasPrefix(s, "sha256:") {
		return false
	}
	hexPart := strings.TrimPrefix(s, "sha256:")
	if len(hexPart) != 64 {
		return false
	}
	for i := 0; i < len(hexPart); i++ {
		c := hexPart[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// VerifyAgainstLock enforces API compatibility, manifest identity, exact SHA-256
// manifest integrity, valid OCI image_digest format, and permission subset rules
// against a pinned factory.lock entry.
func VerifyAgainstLock(manifest Manifest, rawManifest []byte, lock config.LockedPlugin) error {
	if err := CheckAPIv1(manifest.API); err != nil {
		return fmt.Errorf("manifest api check failed: %w", err)
	}
	if err := CheckAPIv1(lock.API); err != nil {
		return fmt.Errorf("lockfile api check failed: %w", err)
	}

	manifestName := strings.TrimSpace(manifest.Name)
	lockName := strings.TrimSpace(lock.Name)
	if manifestName == "" {
		return errors.New("manifest name is required")
	}
	if lockName == "" {
		return errors.New("lockfile plugin name is required")
	}
	if manifestName != lockName {
		return fmt.Errorf("plugin name mismatch: manifest=%q lock=%q", manifestName, lockName)
	}

	if lockVer := strings.TrimSpace(lock.Version); lockVer != "" && strings.TrimSpace(manifest.Version) != lockVer {
		return fmt.Errorf("plugin %q version mismatch: manifest=%q lock=%q", lockName, manifest.Version, lock.Version)
	}

	if !IsValidSHA256Digest(lock.ManifestSHA256) {
		return fmt.Errorf("plugin %q lockfile manifest_sha256 must be sha256:<64-hex>, got %q", lockName, lock.ManifestSHA256)
	}
	if !IsValidSHA256Digest(lock.ImageDigest) {
		return fmt.Errorf("plugin %q lockfile image_digest must be sha256:<64-hex>, got %q", lockName, lock.ImageDigest)
	}

	actualSHA := ComputeManifestSHA256(rawManifest)
	if actualSHA != lock.ManifestSHA256 {
		return fmt.Errorf("plugin %q manifest_sha256 mismatch: computed=%s lock=%s", lockName, actualSHA, lock.ManifestSHA256)
	}

	if err := CheckPermissions(manifest.Permissions, lock.GrantedPermissions); err != nil {
		return fmt.Errorf("plugin %q permission check failed: %w", lockName, err)
	}

	return nil
}

// ParseManifestYAML strictly decodes and validates a plugin.yaml manifest document.
func ParseManifestYAML(raw []byte) (Manifest, error) {
	var m Manifest
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		if errors.Is(err, io.EOF) {
			return Manifest{}, errors.New("empty plugin.yaml document")
		}
		return Manifest{}, fmt.Errorf("parse plugin.yaml: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return Manifest{}, errors.New("unexpected multiple YAML documents in plugin.yaml")
		}
		return Manifest{}, fmt.Errorf("parse trailing plugin.yaml content: %w", err)
	}
	if err := ValidateManifest(m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// ValidateManifest checks required fields, api: ^1 compatibility, capabilities,
// runtime fields, and filesystem permission enum values on a Manifest.
func ValidateManifest(m Manifest) error {
	if strings.TrimSpace(m.Name) == "" {
		return errors.New("plugin manifest name is required")
	}
	if err := CheckAPIv1(m.API); err != nil {
		return fmt.Errorf("plugin %q %w", m.Name, err)
	}
	if _, err := filesystemRank(m.Permissions.Filesystem); err != nil {
		return fmt.Errorf("plugin %q %w", m.Name, err)
	}
	for i, capDecl := range m.Provides {
		kind := strings.TrimSpace(capDecl.Kind)
		switch kind {
		case "agent", "tool", "gate", "source", "sink", "widget":
		default:
			return fmt.Errorf("plugin %q provides[%d].kind invalid: %q", m.Name, i, capDecl.Kind)
		}
	}
	if m.Runtime != nil {
		if rtType := strings.TrimSpace(m.Runtime.Type); rtType != "" {
			switch rtType {
			case "builtin-stdio", "container":
			default:
				return fmt.Errorf("plugin %q runtime.type invalid: %q", m.Name, m.Runtime.Type)
			}
		}
		if proto := strings.TrimSpace(m.Runtime.Protocol); proto != "" {
			switch proto {
			case "jsonrpc-stdio", "http", "mcp":
			default:
				return fmt.Errorf("plugin %q runtime.protocol invalid: %q", m.Name, m.Runtime.Protocol)
			}
		}
	}
	return nil
}
