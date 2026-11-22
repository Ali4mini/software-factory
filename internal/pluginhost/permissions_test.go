package pluginhost

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
)

func TestCheckPermissions_RejectsUndeclaredSecretOrNetworkOrFSUpgrade(t *testing.T) {
	t.Run("allows exact match and subset downgrades with normalized network hosts", func(t *testing.T) {
		granted := config.GrantedPermissions{
			Network:    []string{"API.GitHub.com", "  registry.npmjs.org "},
			Secrets:    []string{"REVIEW_API_KEY", "EXTRA_SECRET"},
			Filesystem: "run-workspace-rw",
		}
		requested := Permissions{
			Network:    []string{" api.github.com "},
			Secrets:    []string{"REVIEW_API_KEY"},
			Filesystem: "run-workspace-ro",
		}
		if err := CheckPermissions(requested, granted); err != nil {
			t.Fatalf("CheckPermissions() unexpected error: %v", err)
		}
	})

	t.Run("treats empty filesystem as none", func(t *testing.T) {
		if err := CheckPermissions(Permissions{Filesystem: ""}, config.GrantedPermissions{Filesystem: "none"}); err != nil {
			t.Fatalf("empty -> none unexpected error: %v", err)
		}
		if err := CheckPermissions(Permissions{Filesystem: "none"}, config.GrantedPermissions{Filesystem: ""}); err != nil {
			t.Fatalf("none -> empty unexpected error: %v", err)
		}
	})

	cases := []struct {
		name      string
		requested Permissions
		granted   config.GrantedPermissions
	}{
		{
			name:      "filesystem upgrade ro to rw",
			requested: Permissions{Filesystem: "run-workspace-rw"},
			granted:   config.GrantedPermissions{Filesystem: "run-workspace-ro"},
		},
		{
			name:      "filesystem upgrade none to ro",
			requested: Permissions{Filesystem: "run-workspace-ro"},
			granted:   config.GrantedPermissions{Filesystem: "none"},
		},
		{
			name:      "filesystem upgrade empty to ro",
			requested: Permissions{Filesystem: "run-workspace-ro"},
			granted:   config.GrantedPermissions{Filesystem: ""},
		},
		{
			name:      "unknown requested filesystem",
			requested: Permissions{Filesystem: "host-rw"},
			granted:   config.GrantedPermissions{Filesystem: "run-workspace-rw"},
		},
		{
			name:      "unknown granted filesystem",
			requested: Permissions{Filesystem: "none"},
			granted:   config.GrantedPermissions{Filesystem: "run-workspace"},
		},
		{
			name:      "undeclared secret",
			requested: Permissions{Secrets: []string{"REVIEW_API_KEY", "OPENAI_API_KEY"}, Filesystem: "none"},
			granted:   config.GrantedPermissions{Secrets: []string{"REVIEW_API_KEY"}, Filesystem: "none"},
		},
		{
			name:      "undeclared network host",
			requested: Permissions{Network: []string{"api.github.com", "evil.example.com"}, Filesystem: "none"},
			granted:   config.GrantedPermissions{Network: []string{"api.github.com"}, Filesystem: "none"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := CheckPermissions(tc.requested, tc.granted); err == nil {
				t.Fatalf("CheckPermissions(%+v, %+v) expected error, got nil", tc.requested, tc.granted)
			}
		})
	}
}

func TestVerifyAgainstLock_RejectsManifestSHAOrDigestMismatch(t *testing.T) {
	rawManifest := []byte("name: open-code-review\nversion: 1.4.0\napi: ^1\nprovides:\n  - kind: agent\n    role: reviewer\npermissions:\n  network: [api.github.com]\n  secrets: [REVIEW_API_KEY]\n  filesystem: run-workspace-ro\n")
	sum := sha256.Sum256(rawManifest)
	manifestDigest := fmt.Sprintf("sha256:%x", sum)
	imageDigest := "sha256:" + strings.Repeat("a", 64)

	manifest := Manifest{
		Name:    "open-code-review",
		Version: "1.4.0",
		API:     "^1",
		Provides: []Capability{
			{Kind: "agent", Role: "reviewer"},
		},
		Permissions: Permissions{
			Network:    []string{"api.github.com"},
			Secrets:    []string{"REVIEW_API_KEY"},
			Filesystem: "run-workspace-ro",
		},
	}

	validLock := config.LockedPlugin{
		Name:           "open-code-review",
		Source:         "https://github.com/agency/factory-plugin-open-code-review.git",
		Version:        "1.4.0",
		Commit:         "9f3c2a1b4d8e7f6a5b4c3d2e1f0a9b8c7d6e5f4a",
		ImageDigest:    imageDigest,
		ManifestSHA256: manifestDigest,
		API:            "^1",
		GrantedPermissions: config.GrantedPermissions{
			Network:    []string{"api.github.com"},
			Secrets:    []string{"REVIEW_API_KEY"},
			Filesystem: "run-workspace-ro",
		},
	}

	if err := VerifyAgainstLock(manifest, rawManifest, validLock); err != nil {
		t.Fatalf("VerifyAgainstLock(valid) unexpected error: %v", err)
	}

	t.Run("tampered raw manifest fails", func(t *testing.T) {
		tampered := append([]byte(nil), rawManifest...)
		tampered = append(tampered, '\n')
		if err := VerifyAgainstLock(manifest, tampered, validLock); err == nil {
			t.Fatal("expected error when rawManifest does not match manifest_sha256")
		}
	})

	t.Run("tampered lock manifest_sha256 fails", func(t *testing.T) {
		badLock := validLock
		badLock.ManifestSHA256 = "sha256:" + strings.Repeat("f", 64)
		if err := VerifyAgainstLock(manifest, rawManifest, badLock); err == nil {
			t.Fatal("expected error on manifest_sha256 mismatch")
		}
	})

	t.Run("malformed manifest_sha256 length fails", func(t *testing.T) {
		badLock := validLock
		badLock.ManifestSHA256 = "sha256:deadbeef"
		if err := VerifyAgainstLock(manifest, rawManifest, badLock); err == nil {
			t.Fatal("expected error for non-64-char manifest_sha256")
		}
	})

	t.Run("malformed image_digest fails", func(t *testing.T) {
		for _, bad := range []string{"", "sha256:short", "md5:" + strings.Repeat("a", 64), "sha256:" + strings.Repeat("g", 64), "sha256:" + strings.Repeat("A", 64)} {
			badLock := validLock
			badLock.ImageDigest = bad
			if err := VerifyAgainstLock(manifest, rawManifest, badLock); err == nil {
				t.Fatalf("expected error for malformed image_digest %q", bad)
			}
		}
	})

	t.Run("name or version mismatch fails", func(t *testing.T) {
		otherName := manifest
		otherName.Name = "different-plugin"
		if err := VerifyAgainstLock(otherName, rawManifest, validLock); err == nil {
			t.Fatal("expected error on plugin name mismatch")
		}

		otherVer := manifest
		otherVer.Version = "1.5.0"
		if err := VerifyAgainstLock(otherVer, rawManifest, validLock); err == nil {
			t.Fatal("expected error on plugin version mismatch")
		}
	})

	t.Run("excess requested permissions fail", func(t *testing.T) {
		escalated := manifest
		escalated.Permissions.Filesystem = "run-workspace-rw"
		if err := VerifyAgainstLock(escalated, rawManifest, validLock); err == nil {
			t.Fatal("expected error when manifest requests more permissions than lock grants")
		}
	})
}

func TestVerifyAgainstLock_RejectsNonV1API(t *testing.T) {
	rawManifest := []byte("name: test\nversion: 1.0.0\napi: ^2\n")
	sum := sha256.Sum256(rawManifest)
	digest := fmt.Sprintf("sha256:%x", sum)

	lock := config.LockedPlugin{
		Name:           "test",
		Source:         "https://example.com/test.git",
		Version:        "1.0.0",
		Commit:         strings.Repeat("a", 40),
		ImageDigest:    "sha256:" + strings.Repeat("b", 64),
		ManifestSHA256: digest,
		API:            "^1",
		GrantedPermissions: config.GrantedPermissions{
			Filesystem: "none",
		},
	}

	for _, badAPI := range []string{"^2", "2", "0.9", ""} {
		m := Manifest{Name: "test", Version: "1.0.0", API: badAPI}
		if err := VerifyAgainstLock(m, rawManifest, lock); err == nil {
			t.Fatalf("VerifyAgainstLock(manifest.API=%q) expected error, got nil", badAPI)
		}
	}

	mOK := Manifest{Name: "test", Version: "1.0.0", API: "^1"}
	for _, badLockAPI := range []string{"^2", "2", ""} {
		badLock := lock
		badLock.API = badLockAPI
		if err := VerifyAgainstLock(mOK, rawManifest, badLock); err == nil {
			t.Fatalf("VerifyAgainstLock(lock.API=%q) expected error, got nil", badLockAPI)
		}
	}
}

func TestParseManifestYAML_StrictValidation(t *testing.T) {
	validSliceCmd := `
name: my-tool
version: 0.1.0
api: ^1
provides:
  - kind: tool
runtime:
  type: container
  image: ghcr.io/org/my-tool:0.1.0
  protocol: mcp
  command: ["./my-tool", "--stdio"]
permissions:
  network: [api.example.com]
  secrets: [TOOL_KEY]
  filesystem: none
config:
  timeout: { type: string, default: 10s }
hooks: [on_run_started]
`
	m, err := ParseManifestYAML([]byte(validSliceCmd))
	if err != nil {
		t.Fatalf("ParseManifestYAML(validSliceCmd) error = %v", err)
	}
	if m.Runtime == nil || len(m.Runtime.Command) != 2 || m.Runtime.Command[1] != "--stdio" {
		t.Fatalf("unexpected Runtime: %+v", m.Runtime)
	}

	validScalarCmd := `
name: my-scalar-tool
version: 0.1.0
api: ^1
provides:
  - kind: gate
runtime:
  type: builtin-stdio
  protocol: jsonrpc-stdio
  command: ./run.sh
`
	m2, err := ParseManifestYAML([]byte(validScalarCmd))
	if err != nil {
		t.Fatalf("ParseManifestYAML(validScalarCmd) error = %v", err)
	}
	if m2.Runtime == nil || len(m2.Runtime.Command) != 1 || m2.Runtime.Command[0] != "./run.sh" {
		t.Fatalf("unexpected scalar Runtime.Command: %+v", m2.Runtime)
	}

	invalidCases := []struct {
		name string
		yaml string
	}{
		{name: "empty", yaml: ""},
		{name: "unknown field", yaml: "name: x\napi: ^1\nunknown_key: 1\n"},
		{name: "missing name", yaml: "api: ^1\n"},
		{name: "non-v1 api", yaml: "name: x\napi: ^2\n"},
		{name: "invalid capability kind", yaml: "name: x\napi: ^1\nprovides:\n  - kind: bogus\n"},
		{name: "invalid runtime type", yaml: "name: x\napi: ^1\nruntime:\n  type: vm\n"},
		{name: "invalid runtime protocol", yaml: "name: x\napi: ^1\nruntime:\n  protocol: grpc\n"},
		{name: "invalid filesystem permission", yaml: "name: x\napi: ^1\npermissions:\n  filesystem: run-workspace\n"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseManifestYAML([]byte(tc.yaml)); err == nil {
				t.Fatalf("ParseManifestYAML(%s) expected error, got nil", tc.name)
			}
		})
	}
}
