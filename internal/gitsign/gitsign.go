package gitsign

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/Ali4mini/software-factory/internal/config"
)

// PrepareOptions customizes ephemeral key materialization and environment lookup.
type PrepareOptions struct {
	// LookupEnv resolves environment variables (defaults to os.LookupEnv).
	LookupEnv func(string) (string, bool)
	// TempDir is the parent directory for ephemeral signing staging dirs
	// (defaults to os.TempDir()). When set to a dedicated directory (not the
	// system temp dir), that directory is created mode 0700.
	TempDir string
	// SandboxMount stages the key for a read-only bind into a sandbox container.
	// The staged directory is 0700 and key files are 0600, owned by SandboxUID,
	// so the container user can read them and other host users cannot.
	SandboxMount bool
	// SandboxUID and SandboxGID own staged files when SandboxMount is set.
	// Zero means 1000, the uid of the stamped dev sandbox user.
	SandboxUID int
	SandboxGID int
}

const (
	privateDirMode    = os.FileMode(0o700)
	privateFileMode   = os.FileMode(0o600)
	defaultSandboxUID = 1000
)

// Session holds an ephemeral, host-staged signing configuration ready for
// git CLI invocations or read-only mounting into a sandbox container.
// Callers MUST call Close() when finished to stop any ephemeral gpg-agent
// and remove ephemeral key files.
type Session struct {
	Method      string
	SignTags    bool
	SigningKey  string
	KeyFilePath string
	GNUPGHome   string

	tempDir   string
	closeOnce sync.Once
	closeErr  error
}

type keySource struct {
	path     string
	data     []byte
	keyID    string
	fromFile bool
	inline   bool
}

// Prepare resolves and stages the configured signing key for git operations.
// When cfg.Enabled is false, Prepare returns (nil, nil).
func Prepare(cfg config.GitSigningConfig, opts PrepareOptions) (*Session, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	method, err := normalizeMethod(cfg.Method)
	if err != nil {
		return nil, err
	}

	src, err := resolveKeySource(cfg, method, opts.LookupEnv)
	if err != nil {
		return nil, err
	}

	baseTmp := strings.TrimSpace(opts.TempDir)
	if baseTmp != "" && filepath.Clean(baseTmp) != filepath.Clean(os.TempDir()) {
		if err := os.MkdirAll(baseTmp, privateDirMode); err != nil {
			return nil, fmt.Errorf("create signing staging base dir: %w", err)
		}
		if err := os.Chmod(baseTmp, privateDirMode); err != nil {
			return nil, fmt.Errorf("chmod signing staging base dir: %w", err)
		}
		if opts.SandboxMount {
			if err := claimForSandbox(baseTmp, opts); err != nil {
				return nil, err
			}
		}
	}

	switch method {
	case "ssh":
		stageDir, err := os.MkdirTemp(baseTmp, "factory-gitsign-*")
		if err != nil {
			return nil, fmt.Errorf("create ephemeral signing dir: %w", err)
		}
		if err := os.Chmod(stageDir, privateDirMode); err != nil {
			_ = os.RemoveAll(stageDir)
			return nil, fmt.Errorf("chmod ephemeral signing dir: %w", err)
		}
		keyFile := filepath.Join(stageDir, "signing_key")
		payload := ensureTrailingNewline(src.data)
		if err := os.WriteFile(keyFile, payload, privateFileMode); err != nil {
			_ = os.RemoveAll(stageDir)
			return nil, fmt.Errorf("write ephemeral ssh signing key: %w", err)
		}
		if err := tightenPrivatePerms(stageDir); err != nil {
			_ = os.RemoveAll(stageDir)
			return nil, err
		}
		if opts.SandboxMount {
			if err := claimTreeForSandbox(stageDir, opts); err != nil {
				_ = os.RemoveAll(stageDir)
				return nil, err
			}
		}
		return &Session{
			Method:      method,
			SignTags:    cfg.SignTags,
			SigningKey:  keyFile,
			KeyFilePath: keyFile,
			tempDir:     stageDir,
		}, nil

	case "gpg":
		if src.inline || containsPEMBlock(string(src.data)) {
			stageDir, err := os.MkdirTemp(baseTmp, "factory-gitsign-*")
			if err != nil {
				return nil, fmt.Errorf("create ephemeral gpg signing dir: %w", err)
			}
			gnupgDir := filepath.Join(stageDir, "gnupg")
			if err := os.MkdirAll(gnupgDir, 0o700); err != nil {
				_ = os.RemoveAll(stageDir)
				return nil, fmt.Errorf("create ephemeral gnupg dir: %w", err)
			}
			keyID, err := importGPGPrivateKey(gnupgDir, src.data)
			if err != nil {
				stopGPGAgent(gnupgDir)
				_ = os.RemoveAll(stageDir)
				return nil, err
			}
			if opts.SandboxMount {
				// Stop host gpg-agent before mounting so sockets are not exposed.
				stopGPGAgent(gnupgDir)
			}
			if err := tightenPrivatePerms(stageDir); err != nil {
				stopGPGAgent(gnupgDir)
				_ = os.RemoveAll(stageDir)
				return nil, err
			}
			if opts.SandboxMount {
				if err := claimTreeForSandbox(stageDir, opts); err != nil {
					stopGPGAgent(gnupgDir)
					_ = os.RemoveAll(stageDir)
					return nil, err
				}
			}
			return &Session{
				Method:     method,
				SignTags:   cfg.SignTags,
				SigningKey: keyID,
				GNUPGHome:  gnupgDir,
				tempDir:    stageDir,
			}, nil
		}

		keyID := strings.TrimSpace(src.keyID)
		if src.fromFile {
			keyID = strings.TrimSpace(string(src.data))
		}
		if keyID == "" {
			return nil, errors.New("gpg signing key ID is empty")
		}
		lookup := opts.LookupEnv
		if lookup == nil {
			lookup = os.LookupEnv
		}
		gnupgHome, _ := lookup("GNUPGHOME")
		return &Session{
			Method:     method,
			SignTags:   cfg.SignTags,
			SigningKey: keyID,
			GNUPGHome:  strings.TrimSpace(gnupgHome),
		}, nil

	default:
		return nil, fmt.Errorf("unsupported git signing method %q", cfg.Method)
	}
}

// Close stops any ephemeral gpg-agent and removes ephemeral signing key files created by Prepare.
func (s *Session) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		if s.tempDir != "" {
			if s.Method == "gpg" && s.GNUPGHome != "" {
				stopGPGAgent(s.GNUPGHome)
			}
			s.closeErr = os.RemoveAll(s.tempDir)
		}
	})
	return s.closeErr
}

// GitConfigPairs returns ordered git config (key, value) pairs that enforce
// commit (and optionally tag) signing. If signingKeyOverride is non-empty,
// it replaces Session.SigningKey (used when mounting the key inside a sandbox).
func (s *Session) GitConfigPairs(signingKeyOverride string) [][2]string {
	if s == nil {
		return nil
	}
	key := strings.TrimSpace(signingKeyOverride)
	if key == "" {
		key = s.SigningKey
	}

	pairs := make([][2]string, 0, 4)
	pairs = append(pairs, [2]string{"commit.gpgsign", "true"})
	if s.SignTags {
		pairs = append(pairs, [2]string{"tag.gpgsign", "true"})
	}
	switch s.Method {
	case "ssh":
		pairs = append(pairs,
			[2]string{"gpg.format", "ssh"},
			[2]string{"user.signingkey", key},
		)
	case "gpg":
		pairs = append(pairs,
			[2]string{"gpg.format", "openpgp"},
			[2]string{"user.signingkey", key},
		)
	}
	return pairs
}

// GitConfigArgs returns transient `-c key=value` flags to place before a git
// subcommand so signing settings are never persisted into .git/config.
func (s *Session) GitConfigArgs() []string {
	if s == nil {
		return nil
	}
	pairs := s.GitConfigPairs("")
	args := make([]string, 0, len(pairs)*2)
	for _, kv := range pairs {
		args = append(args, "-c", kv[0]+"="+kv[1])
	}
	return args
}

// GitConfigEnv returns GIT_CONFIG_COUNT / GIT_CONFIG_KEY_i / GIT_CONFIG_VALUE_i
// environment variables (supported by Git >= 2.31) that inject signing settings
// into every git invocation in a child process or container without touching .git/config.
func (s *Session) GitConfigEnv(signingKeyOverride string) []string {
	if s == nil {
		return nil
	}
	pairs := s.GitConfigPairs(signingKeyOverride)
	env := make([]string, 0, 1+len(pairs)*2)
	env = append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(len(pairs)))
	for i, kv := range pairs {
		idx := strconv.Itoa(i)
		env = append(env,
			"GIT_CONFIG_KEY_"+idx+"="+kv[0],
			"GIT_CONFIG_VALUE_"+idx+"="+kv[1],
		)
	}
	return env
}

// Env returns additional environment variables needed for host git signing
// (such as GNUPGHOME for an ephemeral GPG keyring).
func (s *Session) Env() []string {
	if s == nil {
		return nil
	}
	if s.Method == "gpg" && strings.TrimSpace(s.GNUPGHome) != "" {
		return []string{"GNUPGHOME=" + s.GNUPGHome}
	}
	return nil
}

// ValidateStartup verifies that git commit signing is properly configured and
// ready to sign commits at startup / doctor time. Returns nil when disabled.
func ValidateStartup(cfg config.GitSigningConfig, lookupEnv func(string) (string, bool)) error {
	if !cfg.Enabled {
		return nil
	}
	method, err := normalizeMethod(cfg.Method)
	if err != nil {
		return err
	}
	src, err := resolveKeySource(cfg, method, lookupEnv)
	if err != nil {
		return err
	}
	switch method {
	case "ssh":
		if _, err := exec.LookPath("ssh-keygen"); err != nil {
			return fmt.Errorf("git signing method %q requires ssh-keygen on PATH: %w", method, err)
		}
	case "gpg":
		if _, err := exec.LookPath("gpg"); err != nil {
			return fmt.Errorf("git signing method %q requires gpg on PATH: %w", method, err)
		}
		// When a GPG key ID (rather than inline armored private key material) is configured,
		// verify that the secret key actually exists in the GPG keyring.
		if !src.inline && !containsPEMBlock(string(src.data)) {
			keyID := strings.TrimSpace(src.keyID)
			if src.fromFile {
				keyID = strings.TrimSpace(string(src.data))
			}
			if keyID == "" {
				return errors.New("gpg signing key ID is empty")
			}
			lookup := lookupEnv
			if lookup == nil {
				lookup = os.LookupEnv
			}
			gnupgHome, _ := lookup("GNUPGHOME")
			if err := verifyGPGSecretKeyPresent(keyID, strings.TrimSpace(gnupgHome)); err != nil {
				return err
			}
		}
	}
	return nil
}

// IsKeyConfigured reports whether a signing key reference is present and
// readable without exposing any key material.
func IsKeyConfigured(cfg config.GitSigningConfig, lookupEnv func(string) (string, bool)) bool {
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}
	if cfg.Enabled {
		method, err := normalizeMethod(cfg.Method)
		if err != nil {
			return false
		}
		_, err = resolveKeySource(cfg, method, lookupEnv)
		return err == nil
	}
	if kp := strings.TrimSpace(cfg.KeyPath); kp != "" {
		data, err := readNonEmptyFile(kp)
		return err == nil && len(data) > 0
	}
	val, ok := lookupEnv(cfg.EffectiveKeyEnv())
	return ok && strings.TrimSpace(val) != ""
}

func normalizeMethod(raw string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(raw))
	switch m {
	case "ssh", "gpg":
		return m, nil
	case "":
		return "", errors.New("git.signing.method is required when git.signing.enabled is true (must be ssh or gpg)")
	default:
		return "", fmt.Errorf("git.signing.method must be ssh or gpg, got %q", raw)
	}
}

func resolveKeySource(cfg config.GitSigningConfig, method string, lookupEnv func(string) (string, bool)) (keySource, error) {
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}

	if kp := strings.TrimSpace(cfg.KeyPath); kp != "" {
		data, err := readNonEmptyFile(kp)
		if err != nil {
			return keySource{}, fmt.Errorf("git signing key_path %q is missing or unreadable: %w", kp, err)
		}
		return keySource{
			path:     kp,
			data:     data,
			fromFile: true,
		}, nil
	}

	envName := cfg.EffectiveKeyEnv()
	rawVal, ok := lookupEnv(envName)
	trimmed := strings.TrimSpace(rawVal)
	if !ok || trimmed == "" {
		return keySource{}, fmt.Errorf("git signing is enabled (method=%s) but signing key is missing: set environment variable %s or configure git.signing.key_path", method, envName)
	}

	if containsPEMBlock(rawVal) {
		return keySource{
			data:   []byte(rawVal),
			inline: true,
		}, nil
	}

	// Only an explicit path (or git.signing.key_path) is read as a file.
	// A bare GPG key id must not be Stat'd: an id that matches a filename in
	// the working directory would otherwise be loaded as key material.
	if looksLikePath(trimmed) {
		info, err := os.Stat(trimmed)
		if err != nil || info.IsDir() {
			return keySource{}, fmt.Errorf("git signing key file referenced by %s does not exist or is unreadable", envName)
		}
		data, readErr := readNonEmptyFile(trimmed)
		if readErr != nil {
			return keySource{}, fmt.Errorf("git signing key file referenced by %s is unreadable: %w", envName, readErr)
		}
		return keySource{
			path:     trimmed,
			data:     data,
			fromFile: true,
		}, nil
	}

	if method == "gpg" {
		return keySource{keyID: trimmed}, nil
	}

	return keySource{}, fmt.Errorf("git signing key in %s is neither a readable key file path nor valid SSH private key material", envName)
}

func readNonEmptyFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, errors.New("path is a directory")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("file is empty")
	}
	return data, nil
}

func containsPEMBlock(s string) bool {
	return strings.Contains(strings.ToUpper(s), "-----BEGIN")
}

// looksLikePath is true only for an explicit path prefix. A bare GPG key id is
// not a path, even when a file with that name exists in the working directory.
func looksLikePath(s string) bool {
	return strings.HasPrefix(s, "/") ||
		strings.HasPrefix(s, "./") ||
		strings.HasPrefix(s, "../") ||
		strings.HasPrefix(s, "~/")
}

func ensureTrailingNewline(b []byte) []byte {
	if len(b) == 0 || b[len(b)-1] == '\n' {
		return b
	}
	out := make([]byte, len(b)+1)
	copy(out, b)
	out[len(b)] = '\n'
	return out
}

func importGPGPrivateKey(gnupgDir string, keyData []byte) (string, error) {
	importCmd := exec.Command("gpg", "--batch", "--homedir", gnupgDir, "--import")
	importCmd.Stdin = bytes.NewReader(keyData)
	out, err := importCmd.CombinedOutput()
	if err != nil {
		// gpg's own output can echo key metadata. Keep it out of the returned
		// error. Debug logs receive only a redacted copy.
		slog.Debug("gpg --import failed", "exit_status", exitStatus(err), "output", redactKeyMaterial(out))
		if _, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("import gpg signing key failed: gpg --import exited %d", exitStatus(err))
		}
		return "", errors.New("import gpg signing key failed: gpg --import could not be run")
	}

	listCmd := exec.Command("gpg", "--batch", "--homedir", gnupgDir, "--with-colons", "--list-secret-keys")
	out, err = listCmd.Output()
	if err != nil {
		return "", fmt.Errorf("list imported gpg secret keys: %w", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "fpr:") {
			fields := strings.Split(line, ":")
			if len(fields) > 9 && strings.TrimSpace(fields[9]) != "" {
				return strings.TrimSpace(fields[9]), nil
			}
		}
	}
	return "", errors.New("imported gpg key contains no secret key fingerprint")
}

func verifyGPGSecretKeyPresent(keyID, gnupgHome string) error {
	args := []string{"--batch"}
	if gnupgHome != "" {
		args = append(args, "--homedir", gnupgHome)
	}
	args = append(args, "--list-secret-keys", "--", keyID)
	cmd := exec.Command("gpg", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		slog.Debug("gpg --list-secret-keys failed", "exit_status", exitStatus(err), "output", redactKeyMaterial(out))
		if _, ok := err.(*exec.ExitError); ok {
			return fmt.Errorf("gpg secret key not found in keyring: gpg exited %d", exitStatus(err))
		}
		return errors.New("gpg secret key not found in keyring: gpg could not be run")
	}
	return nil
}

func stopGPGAgent(gnupgDir string) {
	if strings.TrimSpace(gnupgDir) == "" {
		return
	}
	if _, err := exec.LookPath("gpgconf"); err != nil {
		return
	}
	_ = exec.Command("gpgconf", "--homedir", gnupgDir, "--kill", "gpg-agent").Run()
}

func sandboxIDs(opts PrepareOptions) (uid, gid int) {
	uid = opts.SandboxUID
	if uid == 0 {
		uid = defaultSandboxUID
	}
	gid = opts.SandboxGID
	if gid == 0 {
		gid = uid
	}
	return uid, gid
}

func tightenPrivatePerms(root string) error {
	info, err := os.Stat(root)
	if err != nil {
		return fmt.Errorf("stat signing staging path: %w", err)
	}
	mode := privateFileMode
	if info.IsDir() {
		mode = privateDirMode
	}
	if err := os.Chmod(root, mode); err != nil {
		return fmt.Errorf("chmod signing staging path: %w", err)
	}
	if !info.IsDir() {
		return nil
	}
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if p == root {
			return nil
		}
		st, statErr := d.Info()
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				return nil
			}
			return statErr
		}
		if st.Mode()&os.ModeSocket != 0 {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return nil
		}
		if d.IsDir() {
			return os.Chmod(p, privateDirMode)
		}
		return os.Chmod(p, privateFileMode)
	})
}

func claimTreeForSandbox(root string, opts PrepareOptions) error {
	if err := claimForSandbox(root, opts); err != nil {
		return err
	}
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == root {
			return nil
		}
		st, statErr := d.Info()
		if statErr != nil {
			return statErr
		}
		if st.Mode()&os.ModeSocket != 0 {
			return nil
		}
		return claimForSandbox(p, opts)
	})
}

func claimForSandbox(path string, opts PrepareOptions) error {
	uid, gid := sandboxIDs(opts)
	if ownerMatches(path, uid, gid) {
		return nil
	}
	if err := os.Chown(path, uid, gid); err != nil {
		return fmt.Errorf("signing key must be owned by sandbox uid %d and stay unreadable to other users; chown failed: %w", uid, err)
	}
	return nil
}

func ownerMatches(path string, uid, gid int) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return int(st.Uid) == uid && int(st.Gid) == gid
}

func exitStatus(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

var (
	pemBlockRE   = regexp.MustCompile(`(?s)-----BEGIN [^-]+-----.*?-----END [^-]+-----`)
	longSecretRE = regexp.MustCompile(`[A-Za-z0-9+/=]{24,}|[A-Fa-f0-9]{16,}`)
)

// redactKeyMaterial strips PEM blocks and long tokens before a debug log.
// The returned error path never includes gpg output.
func redactKeyMaterial(b []byte) string {
	s := pemBlockRE.ReplaceAllString(string(b), "[redacted]")
	s = longSecretRE.ReplaceAllString(s, "[redacted]")
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 180 {
		s = s[:180] + "..."
	}
	return s
}
