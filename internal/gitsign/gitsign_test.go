package gitsign

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
)

func TestPrepare_DisabledReturnsNil(t *testing.T) {
	sess, err := Prepare(config.GitSigningConfig{Enabled: false}, PrepareOptions{})
	if err != nil {
		t.Fatalf("Prepare(disabled) error = %v", err)
	}
	if sess != nil {
		t.Fatalf("Prepare(disabled) = %+v, want nil", sess)
	}
	if err := ValidateStartup(config.GitSigningConfig{Enabled: false}, nil); err != nil {
		t.Fatalf("ValidateStartup(disabled) error = %v", err)
	}
}

func TestPrepareAndGitConfigArgs_SSHAndGPG(t *testing.T) {
	t.Run("ssh from key_path with sign_tags true", func(t *testing.T) {
		keyPath := filepath.Join(t.TempDir(), "id_ed25519")
		if err := os.WriteFile(keyPath, []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nfake\n-----END OPENSSH PRIVATE KEY-----\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		sess, err := Prepare(config.GitSigningConfig{
			Enabled:  true,
			Method:   "ssh",
			KeyPath:  keyPath,
			SignTags: true,
		}, PrepareOptions{})
		if err != nil {
			t.Fatalf("Prepare() error = %v", err)
		}
		stagedPath := sess.KeyFilePath
		info, err := os.Stat(stagedPath)
		if err != nil {
			t.Fatalf("stat staged key: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("staged key mode = %o, want 0600", info.Mode().Perm())
		}

		args := sess.GitConfigArgs()
		wantArgs := []string{
			"-c", "commit.gpgsign=true",
			"-c", "tag.gpgsign=true",
			"-c", "gpg.format=ssh",
			"-c", "user.signingkey=" + stagedPath,
		}
		if !slices.Equal(args, wantArgs) {
			t.Fatalf("GitConfigArgs() = %v, want %v", args, wantArgs)
		}

		env := sess.GitConfigEnv("/run/factory-signing/signing_key")
		wantEnv := []string{
			"GIT_CONFIG_COUNT=4",
			"GIT_CONFIG_KEY_0=commit.gpgsign",
			"GIT_CONFIG_VALUE_0=true",
			"GIT_CONFIG_KEY_1=tag.gpgsign",
			"GIT_CONFIG_VALUE_1=true",
			"GIT_CONFIG_KEY_2=gpg.format",
			"GIT_CONFIG_VALUE_2=ssh",
			"GIT_CONFIG_KEY_3=user.signingkey",
			"GIT_CONFIG_VALUE_3=/run/factory-signing/signing_key",
		}
		if !slices.Equal(env, wantEnv) {
			t.Fatalf("GitConfigEnv() = %v, want %v", env, wantEnv)
		}

		if err := sess.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
		if _, err := os.Stat(stagedPath); !os.IsNotExist(err) {
			t.Fatalf("expected staged key %s to be deleted after Close()", stagedPath)
		}
	})

	t.Run("gpg key id from key_env with sign_tags false", func(t *testing.T) {
		lookup := func(k string) (string, bool) {
			switch k {
			case "CUSTOM_GPG_KEY":
				return "ABCDEF1234567890", true
			case "GNUPGHOME":
				return "/tmp/fake-gnupg", true
			default:
				return "", false
			}
		}
		sess, err := Prepare(config.GitSigningConfig{
			Enabled:  true,
			Method:   "gpg",
			KeyEnv:   "CUSTOM_GPG_KEY",
			SignTags: false,
		}, PrepareOptions{LookupEnv: lookup})
		if err != nil {
			t.Fatalf("Prepare() error = %v", err)
		}
		defer func() { _ = sess.Close() }()

		args := sess.GitConfigArgs()
		wantArgs := []string{
			"-c", "commit.gpgsign=true",
			"-c", "gpg.format=openpgp",
			"-c", "user.signingkey=ABCDEF1234567890",
		}
		if !slices.Equal(args, wantArgs) {
			t.Fatalf("GitConfigArgs() = %v, want %v", args, wantArgs)
		}
		if got := sess.Env(); !slices.Equal(got, []string{"GNUPGHOME=/tmp/fake-gnupg"}) {
			t.Fatalf("Env() = %v, want [GNUPGHOME=/tmp/fake-gnupg]", got)
		}
	})
}

func TestValidateStartup_FailsLoudlyWhenKeyMissingOrUnreadable(t *testing.T) {
	emptyLookup := func(string) (string, bool) { return "", false }

	if err := ValidateStartup(config.GitSigningConfig{
		Enabled: true,
		Method:  "ssh",
	}, emptyLookup); err == nil {
		t.Fatalf("expected error when ssh signing enabled and env var missing")
	}

	if err := ValidateStartup(config.GitSigningConfig{
		Enabled: true,
		Method:  "ssh",
		KeyPath: filepath.Join(t.TempDir(), "does-not-exist"),
	}, emptyLookup); err == nil {
		t.Fatalf("expected error when key_path does not exist")
	}

	if err := ValidateStartup(config.GitSigningConfig{
		Enabled: true,
		Method:  "ssh",
	}, func(k string) (string, bool) {
		if k == config.DefaultGitSigningKeyEnv {
			return "/nonexistent/super-secret-path/signing_key", true
		}
		return "", false
	}); err == nil {
		t.Fatalf("expected error when env var points to missing file")
	} else if strings.Contains(err.Error(), "super-secret-path") {
		t.Fatalf("ValidateStartup error leaked raw env var value: %v", err)
	}

	// GPG key ID not present in empty keyring must fail loudly.
	if _, err := exec.LookPath("gpg"); err == nil {
		emptyGNUPG := t.TempDir()
		if err := os.Chmod(emptyGNUPG, 0o700); err != nil {
			t.Fatal(err)
		}
		err := ValidateStartup(config.GitSigningConfig{
			Enabled: true,
			Method:  "gpg",
		}, func(k string) (string, bool) {
			switch k {
			case config.DefaultGitSigningKeyEnv:
				return "DEADBEEF00000000", true
			case "GNUPGHOME":
				return emptyGNUPG, true
			default:
				return "", false
			}
		})
		if err == nil {
			t.Fatalf("expected ValidateStartup to fail when GPG key ID is not in keyring")
		}
	}
}

func TestIsKeyConfigured(t *testing.T) {
	emptyLookup := func(string) (string, bool) { return "", false }

	if IsKeyConfigured(config.GitSigningConfig{Enabled: true, Method: "ssh"}, emptyLookup) {
		t.Fatalf("expected false when key missing")
	}

	keyPath := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyPath, []byte("-----BEGIN OPENSSH PRIVATE KEY-----\ndata\n-----END OPENSSH PRIVATE KEY-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !IsKeyConfigured(config.GitSigningConfig{Enabled: true, Method: "ssh", KeyPath: keyPath}, emptyLookup) {
		t.Fatalf("expected true when key_path exists and is readable")
	}

	inlineLookup := func(k string) (string, bool) {
		if k == config.DefaultGitSigningKeyEnv {
			return "-----BEGIN OPENSSH PRIVATE KEY-----\ndata\n-----END OPENSSH PRIVATE KEY-----\n", true
		}
		return "", false
	}
	if !IsKeyConfigured(config.GitSigningConfig{Enabled: true, Method: "ssh"}, inlineLookup) {
		t.Fatalf("expected true when env var contains key material")
	}
}

func TestRealSSHCommitAndTagSigning(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen not available")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir := t.TempDir()
	keyPath := filepath.Join(tmpDir, "factory_ed25519")
	genCmd := exec.Command("ssh-keygen", "-t", "ed25519", "-N", "", "-f", keyPath, "-C", "factory-bot@example.com")
	if out, err := genCmd.CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen failed: %v: %s", err, out)
	}

	privBytes, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	pubBytes, err := os.ReadFile(keyPath + ".pub")
	if err != nil {
		t.Fatal(err)
	}

	allowedSigners := filepath.Join(tmpDir, "allowed_signers")
	if err := os.WriteFile(allowedSigners, []byte("factory-bot@example.com "+strings.TrimSpace(string(pubBytes))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	repoDir := filepath.Join(tmpDir, "repo")
	runGit := func(env []string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return string(out)
	}

	runGit(nil, "init", repoDir)
	runGit(nil, "-C", repoDir, "config", "user.name", "Factory Bot")
	runGit(nil, "-C", repoDir, "config", "user.email", "factory-bot@example.com")

	// 1. Test commit + tag signing using inline key from env + GitConfigArgs().
	sess, err := Prepare(config.GitSigningConfig{
		Enabled:  true,
		Method:   "ssh",
		SignTags: true,
	}, PrepareOptions{
		LookupEnv: func(k string) (string, bool) {
			if k == config.DefaultGitSigningKeyEnv {
				return string(privBytes), true
			}
			return "", false
		},
	})
	if err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	defer func() { _ = sess.Close() }()

	if err := os.WriteFile(filepath.Join(repoDir, "hello.txt"), []byte("hello signed world\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(nil, "-C", repoDir, "add", "hello.txt")

	commitArgs := append([]string{"-C", repoDir}, sess.GitConfigArgs()...)
	commitArgs = append(commitArgs, "commit", "-m", "feat: signed commit via args")
	runGit(nil, commitArgs...)

	// Verify signature cryptographically with allowed_signers.
	runGit(nil, "-C", repoDir, "-c", "gpg.ssh.allowedSignersFile="+allowedSigners, "verify-commit", "HEAD")

	// Verify signed tag.
	tagArgs := append([]string{"-C", repoDir}, sess.GitConfigArgs()...)
	tagArgs = append(tagArgs, "tag", "-a", "v0.1.0", "-m", "release v0.1.0")
	runGit(nil, tagArgs...)
	runGit(nil, "-C", repoDir, "-c", "gpg.ssh.allowedSignersFile="+allowedSigners, "verify-tag", "v0.1.0")

	// 2. Test commit signing using GIT_CONFIG_COUNT env vars (as used inside sandbox containers).
	if err := os.WriteFile(filepath.Join(repoDir, "sandbox.txt"), []byte("signed inside sandbox\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(nil, "-C", repoDir, "add", "sandbox.txt")
	runGit(sess.GitConfigEnv(""), "-C", repoDir, "commit", "-m", "feat: signed commit via env")
	runGit(nil, "-C", repoDir, "-c", "gpg.ssh.allowedSignersFile="+allowedSigners, "verify-commit", "HEAD")

	// 3. Ensure .git/config in repo was NEVER polluted with signing keys.
	gitConfigBytes, err := os.ReadFile(filepath.Join(repoDir, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(gitConfigBytes), "signingkey") || strings.Contains(string(gitConfigBytes), "BEGIN OPENSSH") {
		t.Fatalf(".git/config leaked signing configuration:\n%s", gitConfigBytes)
	}
}

func TestRealGPGImportSignAndCleanup(t *testing.T) {
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg not available")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir := t.TempDir()
	genGNUPG := filepath.Join(tmpDir, "gen-gnupg")
	if err := os.MkdirAll(genGNUPG, 0o700); err != nil {
		t.Fatal(err)
	}
	defer stopGPGAgent(genGNUPG)

	batchSpec := `%no-protection
Key-Type: eddsa
Key-Curve: ed25519
Name-Real: Factory Bot
Name-Email: factory-bot@example.com
Expire-Date: 0
%commit
`
	genCmd := exec.Command("gpg", "--batch", "--homedir", genGNUPG, "--generate-key")
	genCmd.Stdin = strings.NewReader(batchSpec)
	if out, err := genCmd.CombinedOutput(); err != nil {
		t.Skipf("gpg key generation unavailable in this environment: %v: %s", err, out)
	}

	exportCmd := exec.Command("gpg", "--batch", "--homedir", genGNUPG, "--armor", "--export-secret-keys", "factory-bot@example.com")
	armoredPriv, err := exportCmd.Output()
	if err != nil {
		t.Fatalf("gpg export secret key: %v", err)
	}

	sess, err := Prepare(config.GitSigningConfig{
		Enabled:  true,
		Method:   "gpg",
		SignTags: true,
	}, PrepareOptions{
		LookupEnv: func(k string) (string, bool) {
			if k == config.DefaultGitSigningKeyEnv {
				return string(armoredPriv), true
			}
			return "", false
		},
	})
	if err != nil {
		t.Fatalf("Prepare(gpg) error = %v", err)
	}
	if sess.SigningKey == "" || sess.GNUPGHome == "" {
		t.Fatalf("expected non-empty gpg fingerprint and GNUPGHome, got %+v", sess)
	}

	// Verify ValidateStartup passes for the imported key ID in that GNUPGHOME.
	if err := ValidateStartup(config.GitSigningConfig{
		Enabled: true,
		Method:  "gpg",
	}, func(k string) (string, bool) {
		switch k {
		case config.DefaultGitSigningKeyEnv:
			return sess.SigningKey, true
		case "GNUPGHOME":
			return sess.GNUPGHome, true
		default:
			return "", false
		}
	}); err != nil {
		t.Fatalf("ValidateStartup(gpg keyID) unexpected error: %v", err)
	}

	// Create and verify a GPG-signed commit.
	repoDir := filepath.Join(tmpDir, "gpg-repo")
	runGit := func(extraEnv []string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), extraEnv...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit(nil, "init", repoDir)
	runGit(nil, "-C", repoDir, "config", "user.name", "Factory Bot")
	runGit(nil, "-C", repoDir, "config", "user.email", "factory-bot@example.com")
	if err := os.WriteFile(filepath.Join(repoDir, "gpg.txt"), []byte("signed with gpg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(nil, "-C", repoDir, "add", "gpg.txt")
	commitArgs := append([]string{"-C", repoDir}, sess.GitConfigArgs()...)
	commitArgs = append(commitArgs, "commit", "-m", "feat: gpg signed commit")
	runGit(sess.Env(), commitArgs...)
	runGit(sess.Env(), "-C", repoDir, "verify-commit", "HEAD")

	// Sandbox staging of the same key must stay owner-only on the host.
	// Use a short directory: gpg-agent sockets cannot live under the long
	// testing.T temp path.
	stopGPGAgent(sess.GNUPGHome)
	sandBase, err := os.MkdirTemp("", "sf-sign-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sandBase) })
	sand, err := Prepare(config.GitSigningConfig{
		Enabled: true,
		Method:  "gpg",
	}, PrepareOptions{
		TempDir:      sandBase,
		SandboxMount: true,
		LookupEnv: func(k string) (string, bool) {
			if k == config.DefaultGitSigningKeyEnv {
				return string(armoredPriv), true
			}
			return "", false
		},
	})
	if err != nil {
		t.Fatalf("Prepare(gpg sandbox) error = %v", err)
	}
	if err := filepath.WalkDir(sandBase, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		assertPrivateOwner(t, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := sand.Close(); err != nil {
		t.Fatal(err)
	}

	// Close stops gpg-agent and cleans up ephemeral tempDir.
	stagedGNUPG := sess.GNUPGHome
	if err := sess.Close(); err != nil {
		t.Fatalf("sess.Close() error = %v", err)
	}
	if _, err := os.Stat(stagedGNUPG); !os.IsNotExist(err) {
		t.Fatalf("expected ephemeral GNUPGHOME %s to be deleted after Close()", stagedGNUPG)
	}
}

func TestPrepare_SandboxMountHostFilesArePrivate(t *testing.T) {
	parent := t.TempDir()
	stageBase := filepath.Join(parent, "signing")
	keyBody := []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nfake-sandbox-key\n-----END OPENSSH PRIVATE KEY-----\n")
	sess, err := Prepare(config.GitSigningConfig{
		Enabled: true,
		Method:  "ssh",
	}, PrepareOptions{
		TempDir:      stageBase,
		SandboxMount: true,
		LookupEnv: func(k string) (string, bool) {
			if k == config.DefaultGitSigningKeyEnv {
				return string(keyBody), true
			}
			return "", false
		},
	})
	if err != nil {
		t.Fatalf("Prepare(sandbox) error = %v", err)
	}
	defer func() { _ = sess.Close() }()

	assertPrivateOwner(t, stageBase)
	assertPrivateOwner(t, filepath.Dir(sess.KeyFilePath))
	assertPrivateOwner(t, sess.KeyFilePath)
	if err := filepath.WalkDir(stageBase, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		assertPrivateOwner(t, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPrepare_SandboxMountDoesNotWidenPermsWhenChownFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can chown to any uid")
	}
	stageBase := filepath.Join(t.TempDir(), "signing")
	_, err := Prepare(config.GitSigningConfig{
		Enabled: true,
		Method:  "ssh",
	}, PrepareOptions{
		TempDir:      stageBase,
		SandboxMount: true,
		SandboxUID:   1,
		SandboxGID:   1,
		LookupEnv: func(k string) (string, bool) {
			if k == config.DefaultGitSigningKeyEnv {
				return "-----BEGIN OPENSSH PRIVATE KEY-----\nfake\n-----END OPENSSH PRIVATE KEY-----\n", true
			}
			return "", false
		},
	})
	if err == nil {
		t.Fatal("expected chown failure instead of a world-readable key")
	}
	info, statErr := os.Stat(stageBase)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("staging dir mode %o is group or world accessible after chown failure", info.Mode().Perm())
	}
	entries, readErr := os.ReadDir(stageBase)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("chown failure left staged key material: %v", entries)
	}
}

func TestResolveKeySource_BareIDIsNotALocalFile(t *testing.T) {
	dir := t.TempDir()
	const keyID = "ABCDEF1234567890"
	if err := os.WriteFile(filepath.Join(dir, keyID), []byte("local-file-not-a-key-id\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	src, err := resolveKeySource(config.GitSigningConfig{Method: "gpg"}, "gpg", func(k string) (string, bool) {
		if k == config.DefaultGitSigningKeyEnv {
			return keyID, true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	if src.fromFile || src.keyID != keyID || len(src.data) != 0 {
		t.Fatalf("bare key id was read as a file: %+v", src)
	}

	keyPath := filepath.Join(dir, "id_ed25519")
	body := []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nfrom-path\n-----END OPENSSH PRIVATE KEY-----\n")
	if err := os.WriteFile(keyPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = resolveKeySource(config.GitSigningConfig{Method: "ssh"}, "ssh", func(k string) (string, bool) {
		if k == config.DefaultGitSigningKeyEnv {
			return "id_ed25519", true
		}
		return "", false
	})
	if err == nil {
		t.Fatal("bare ssh name must not be read as a key file even when that file exists")
	}
	src, err = resolveKeySource(config.GitSigningConfig{Method: "ssh"}, "ssh", func(k string) (string, bool) {
		if k == config.DefaultGitSigningKeyEnv {
			return keyPath, true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	if !src.fromFile || string(src.data) != string(body) {
		t.Fatalf("explicit path was not read: fromFile=%v data=%q", src.fromFile, src.data)
	}
}

func TestImportGPGPrivateKey_ErrorOmitsKeyMaterial(t *testing.T) {
	secret := "UNIQUE-GPG-SECRET-MATERIAL-991122"
	_, err := importGPGPrivateKey(t.TempDir(), []byte(secret+"\n"))
	if err == nil {
		t.Fatal("expected gpg import to fail")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "UNIQUE-GPG") {
		t.Fatalf("import error leaked key material: %v", err)
	}
	if _, lookErr := exec.LookPath("gpg"); lookErr == nil && !strings.Contains(err.Error(), "exited") {
		t.Fatalf("expected a fixed sentence with the exit status, got %v", err)
	}
}

func TestRedactKeyMaterial_StripsSecrets(t *testing.T) {
	in := []byte("-----BEGIN PGP PRIVATE KEY BLOCK-----\nSECRETLINE\n-----END PGP PRIVATE KEY BLOCK-----\nfp ABCDEF1234567890ABCD note")
	got := redactKeyMaterial(in)
	for _, leak := range []string{"BEGIN", "SECRETLINE", "ABCDEF1234567890ABCD"} {
		if strings.Contains(got, leak) {
			t.Fatalf("redacted log still contains %q: %q", leak, got)
		}
	}
}

func assertPrivateOwner(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("%s mode %o is group or world accessible", path, info.Mode().Perm())
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("%s has no unix stat", path)
	}
	if int(st.Uid) != defaultSandboxUID || int(st.Gid) != defaultSandboxUID {
		t.Fatalf("%s owner %d:%d, want sandbox uid %d", path, st.Uid, st.Gid, defaultSandboxUID)
	}
}
