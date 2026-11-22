package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
)

const (
	defaultLockfilePath  = "factory.lock"
	defaultPluginTestTO  = 15 * time.Second
	defaultGitTimeout    = 60 * time.Second
	fallbackCoreVersion  = "0.1.0"
)

func runPlugin(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printPluginUsage(stderr)
		return errors.New("plugin subcommand is required (install|update|test)")
	}

	switch args[0] {
	case "install":
		return runPluginInstall(args[1:], stdout, stderr)
	case "update":
		return runPluginUpdate(args[1:], stdout, stderr)
	case "test":
		return runPluginTest(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		printPluginUsage(stdout)
		return nil
	default:
		printPluginUsage(stderr)
		return fmt.Errorf("unknown plugin subcommand %q", args[0])
	}
}

func printPluginUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "Usage: factory plugin <subcommand> [flags]")
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintln(w, "Subcommands:")
	_, _ = fmt.Fprintln(w, "  install <git-url-or-path>   Resolve and pin an external plugin in factory.lock")
	_, _ = fmt.Fprintln(w, "  update [name]               Update pinned plugin(s) in factory.lock from source")
	_, _ = fmt.Fprintln(w, "  test <dir-or-binary>        Validate plugin.yaml and run JSON-RPC stdio smoke test")
}

func runPluginInstall(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("plugin install", flag.ContinueOnError)
	fs.SetOutput(stderr)

	ref := fs.String("ref", "", "git tag, branch, or commit SHA to pin")
	lockPath := fs.String("lock", defaultLockfilePath, "path to factory.lock")
	imageDigest := fs.String("image-digest", "", "explicit sha256:<64-hex> OCI image digest override")
	coreVersion := fs.String("core-version", "", "core_version header when creating a new factory.lock")

	if err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: factory plugin install <git-url-or-local-path> [--ref <tag-or-sha>] [--lock factory.lock]")
	}
	source := strings.TrimSpace(fs.Arg(0))
	if source == "" {
		return errors.New("plugin source must not be empty")
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultGitTimeout)
	defer cancel()

	locked, err := resolveLockedPlugin(ctx, source, strings.TrimSpace(*ref), strings.TrimSpace(*imageDigest))
	if err != nil {
		return err
	}

	lf, err := loadOrInitLockfile(strings.TrimSpace(*lockPath), strings.TrimSpace(*coreVersion))
	if err != nil {
		return err
	}

	upsertLockedPlugin(lf, locked)
	if err := config.WriteLock(*lockPath, lf); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(stdout, "installed plugin %s@%s (commit %s, manifest %s, image %s) into %s\n",
		locked.Name, locked.Version, locked.Commit, locked.ManifestSHA256, locked.ImageDigest, *lockPath)
	return nil
}

func runPluginUpdate(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("plugin update", flag.ContinueOnError)
	fs.SetOutput(stderr)

	lockPath := fs.String("lock", defaultLockfilePath, "path to factory.lock")
	ref := fs.String("ref", "", "optional git tag, branch, or commit SHA (requires plugin name)")
	imageDigest := fs.String("image-digest", "", "optional sha256:<64-hex> OCI image digest override (requires plugin name)")

	if err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}

	lf, err := config.LoadLock(strings.TrimSpace(*lockPath))
	if err != nil {
		return err
	}
	if len(lf.Plugins) == 0 {
		return fmt.Errorf("no plugins pinned in %s", *lockPath)
	}

	targetName := ""
	if fs.NArg() > 0 {
		targetName = strings.TrimSpace(fs.Arg(0))
	}
	if targetName == "" && (strings.TrimSpace(*ref) != "" || strings.TrimSpace(*imageDigest) != "") {
		return errors.New("--ref and --image-digest require specifying a plugin name")
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultGitTimeout)
	defer cancel()

	updatedCount := 0
	for i, existing := range lf.Plugins {
		if targetName != "" && existing.Name != targetName {
			continue
		}
		updated, err := resolveLockedPlugin(ctx, existing.Source, strings.TrimSpace(*ref), strings.TrimSpace(*imageDigest))
		if err != nil {
			return fmt.Errorf("update plugin %s: %w", existing.Name, err)
		}
		lf.Plugins[i] = updated
		updatedCount++
		_, _ = fmt.Fprintf(stdout, "updated plugin %s: %s -> %s (version %s)\n",
			updated.Name, shortSHA(existing.Commit), shortSHA(updated.Commit), updated.Version)
	}

	if targetName != "" && updatedCount == 0 {
		return fmt.Errorf("plugin %q not found in %s", targetName, *lockPath)
	}

	if err := config.WriteLock(*lockPath, lf); err != nil {
		return err
	}
	return nil
}

func runPluginTest(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("plugin test", flag.ContinueOnError)
	fs.SetOutput(stderr)

	binOverride := fs.String("bin", "", "optional path to plugin executable override")
	timeout := fs.Duration("timeout", defaultPluginTestTO, "smoke test timeout")

	if err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: factory plugin test <path-to-plugin-dir-or-binary>")
	}
	target := strings.TrimSpace(fs.Arg(0))
	if target == "" {
		return errors.New("plugin path must not be empty")
	}
	if *timeout <= 0 {
		return fmt.Errorf("--timeout must be > 0, got %v", *timeout)
	}

	info, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("stat plugin target %s: %w", target, err)
	}

	var (
		yamlManifest *pluginhost.Manifest
		binPath      string
		cmdArgs      []string
	)

	if info.IsDir() {
		manifestPath := filepath.Join(target, "plugin.yaml")
		rawManifest, err := os.ReadFile(manifestPath)
		if err != nil {
			return fmt.Errorf("read %s: %w", manifestPath, err)
		}
		m, err := pluginhost.ParseManifestYAML(rawManifest)
		if err != nil {
			return fmt.Errorf("validate %s: %w", manifestPath, err)
		}
		yamlManifest = &m
		_, _ = fmt.Fprintf(stdout, "[PASS] plugin.yaml valid name=%s version=%s api=%s\n", m.Name, m.Version, m.API)

		binPath, cmdArgs, err = resolvePluginCommand(target, m, strings.TrimSpace(*binOverride))
		if err != nil {
			return err
		}
		if binPath == "" {
			_, _ = fmt.Fprintf(stdout, "[INFO] no local executable configured; skipping stdio RPC smoke test\n")
			return nil
		}
	} else {
		if info.Mode()&0o111 == 0 {
			return fmt.Errorf("plugin executable %s is not executable", target)
		}
		binPath = target
		maybeManifest := filepath.Join(filepath.Dir(target), "plugin.yaml")
		if rawManifest, err := os.ReadFile(maybeManifest); err == nil {
			m, err := pluginhost.ParseManifestYAML(rawManifest)
			if err != nil {
				return fmt.Errorf("validate %s: %w", maybeManifest, err)
			}
			yamlManifest = &m
			_, _ = fmt.Fprintf(stdout, "[PASS] plugin.yaml valid name=%s version=%s api=%s\n", m.Name, m.Version, m.API)
		}
	}

	pluginName := filepath.Base(binPath)
	if yamlManifest != nil && strings.TrimSpace(yamlManifest.Name) != "" {
		pluginName = yamlManifest.Name
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	host := pluginhost.NewHost()
	defer func() { _ = host.Close() }()

	transport := pluginhost.NewStdioTransport(pluginName, binPath, cmdArgs, nil, nil)
	if err := host.RegisterTransport(pluginName, transport); err != nil {
		return fmt.Errorf("register plugin transport: %w", err)
	}
	if err := host.Start(ctx); err != nil {
		return fmt.Errorf("start plugin & plugin.manifest handshake: %w", err)
	}

	rpcManifest, ok := host.Manifest(pluginName)
	if !ok {
		return fmt.Errorf("plugin %q manifest unavailable after Start", pluginName)
	}
	if err := pluginhost.ValidateManifest(rpcManifest); err != nil {
		return fmt.Errorf("validate RPC plugin.manifest: %w", err)
	}
	if yamlManifest != nil && rpcManifest.Name != yamlManifest.Name {
		return fmt.Errorf("plugin.manifest name %q does not match plugin.yaml name %q", rpcManifest.Name, yamlManifest.Name)
	}
	_, _ = fmt.Fprintf(stdout, "[PASS] plugin.manifest name=%s version=%s api=%s\n", rpcManifest.Name, rpcManifest.Version, rpcManifest.API)

	healthMap := host.Health(ctx)
	hs, ok := healthMap[pluginName]
	if !ok || !hs.OK {
		return fmt.Errorf("plugin.health failed for %q: ok=%v detail=%q error=%q", pluginName, hs.OK, hs.Detail, hs.Error)
	}
	_, _ = fmt.Fprintf(stdout, "[PASS] plugin.health ok=true detail=%q\n", hs.Detail)

	if len(rpcManifest.Hooks) > 0 {
		sampleHook := strings.TrimSpace(rpcManifest.Hooks[0])
		if sampleHook != "" {
			if err := host.EmitHook(ctx, sampleHook, map[string]any{
				"run_id": "smoke-test-run",
				"step":   "spec",
			}); err != nil {
				return fmt.Errorf("hook.emit (%s) failed: %w", sampleHook, err)
			}
			_, _ = fmt.Fprintf(stdout, "[PASS] hook.emit hook=%s\n", sampleHook)
		}
	}

	tmpWorkspace, err := os.MkdirTemp("", "factory-plugin-test-*")
	if err != nil {
		return fmt.Errorf("create smoke test workspace: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpWorkspace) }()

	testedKinds := make(map[string]bool)
	for _, capDecl := range rpcManifest.Provides {
		kind := strings.TrimSpace(capDecl.Kind)
		if kind == "" || testedKinds[kind] {
			continue
		}
		testedKinds[kind] = true

		switch kind {
		case "agent":
			step := agentStepForRole(capDecl.Role)
			var res pluginhost.AgentRunResult
			params := pluginhost.AgentRunParams{
				RunID:        "smoke-test-run",
				Step:         step,
				WorkspaceDir: tmpWorkspace,
				SpecPath:     "SPEC.md",
				IssueNumber:  1,
				IssueTitle:   "Smoke test fixture",
				IssueBody:    "Automated factory plugin test fixture",
				Harness:      "claude-code",
				Model:        "claude-sonnet-4-6",
				Round:        1,
			}
			if err := host.Call(ctx, pluginName, pluginhost.MethodAgentRun, params, &res); err != nil {
				return fmt.Errorf("agent.run fixture failed: %w", err)
			}
			if strings.TrimSpace(res.Status) == "" {
				return errors.New("agent.run fixture returned empty status")
			}
			_, _ = fmt.Fprintf(stdout, "[PASS] agent.run role=%s status=%s\n", capDecl.Role, res.Status)

		case "gate":
			var out map[string]any
			params := map[string]any{
				"run_id":        "smoke-test-run",
				"workspace_dir": tmpWorkspace,
				"diff_path":     "",
				"verify_results": map[string]any{
					"passed": true,
				},
			}
			if err := host.Call(ctx, pluginName, pluginhost.MethodGateEvaluate, params, &out); err != nil {
				return fmt.Errorf("gate.evaluate fixture failed: %w", err)
			}
			_, _ = fmt.Fprintf(stdout, "[PASS] gate.evaluate\n")

		case "widget":
			var out map[string]any
			if err := host.Call(ctx, pluginName, pluginhost.MethodWidgetQuery, map[string]any{"range": "24h"}, &out); err != nil {
				return fmt.Errorf("widget.query fixture failed: %w", err)
			}
			_, _ = fmt.Fprintf(stdout, "[PASS] widget.query\n")
		}
	}

	return nil
}

func resolvePluginCommand(dir string, m pluginhost.Manifest, binOverride string) (string, []string, error) {
	if binOverride != "" {
		resolved, err := resolveExecutableInDir(dir, binOverride)
		if err != nil {
			return "", nil, err
		}
		return resolved, nil, nil
	}
	if m.Runtime != nil && len(m.Runtime.Command) > 0 {
		resolved, err := resolveExecutableInDir(dir, m.Runtime.Command[0])
		if err != nil {
			return "", nil, err
		}
		return resolved, slices.Clone(m.Runtime.Command[1:]), nil
	}

	candidates := []string{
		filepath.Join(dir, m.Name),
		filepath.Join(dir, "factory-plugin-"+m.Name),
		filepath.Join(dir, "plugin"),
	}
	for _, c := range candidates {
		st, err := os.Stat(c)
		if err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return c, nil, nil
		}
	}
	return "", nil, nil
}

func resolveExecutableInDir(dir, cmd string) (string, error) {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return "", errors.New("plugin command must not be empty")
	}
	if filepath.IsAbs(cmd) {
		if _, err := os.Stat(cmd); err != nil {
			return "", fmt.Errorf("plugin executable %s: %w", cmd, err)
		}
		return cmd, nil
	}
	joined := filepath.Join(dir, cmd)
	if st, err := os.Stat(joined); err == nil && !st.IsDir() {
		return joined, nil
	}
	found, err := exec.LookPath(cmd)
	if err != nil {
		return "", fmt.Errorf("resolve plugin command %q in %s: %w", cmd, dir, err)
	}
	return found, nil
}

func agentStepForRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "planner":
		return "spec"
	case "coder":
		return "build"
	case "reviewer":
		return "review"
	case "release":
		return "release"
	default:
		return "spec"
	}
}

func resolveLockedPlugin(ctx context.Context, source, ref, imageDigestOverride string) (config.LockedPlugin, error) {
	repoDir, commitSHA, cleanup, err := fetchPluginRepo(ctx, source, ref)
	if err != nil {
		return config.LockedPlugin{}, err
	}
	defer cleanup()

	manifestPath := filepath.Join(repoDir, "plugin.yaml")
	rawManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		return config.LockedPlugin{}, fmt.Errorf("read plugin.yaml from %s: %w", source, err)
	}
	manifest, err := pluginhost.ParseManifestYAML(rawManifest)
	if err != nil {
		return config.LockedPlugin{}, fmt.Errorf("invalid plugin.yaml in %s: %w", source, err)
	}

	manifestSHA := pluginhost.ComputeManifestSHA256(rawManifest)
	imageDigest, err := resolveImageDigest(manifest, repoDir, commitSHA, manifestSHA, imageDigestOverride)
	if err != nil {
		return config.LockedPlugin{}, err
	}

	fsPerm := strings.TrimSpace(manifest.Permissions.Filesystem)
	if fsPerm == "" {
		fsPerm = "none"
	}

	network := make([]string, 0, len(manifest.Permissions.Network))
	seenNet := make(map[string]struct{}, len(manifest.Permissions.Network))
	for _, h := range manifest.Permissions.Network {
		norm := strings.ToLower(strings.TrimSpace(h))
		if norm == "" {
			continue
		}
		if _, ok := seenNet[norm]; ok {
			continue
		}
		seenNet[norm] = struct{}{}
		network = append(network, norm)
	}
	sort.Strings(network)

	secrets := make([]string, 0, len(manifest.Permissions.Secrets))
	seenSec := make(map[string]struct{}, len(manifest.Permissions.Secrets))
	for _, s := range manifest.Permissions.Secrets {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		if _, ok := seenSec[trimmed]; ok {
			continue
		}
		seenSec[trimmed] = struct{}{}
		secrets = append(secrets, trimmed)
	}
	sort.Strings(secrets)

	return config.LockedPlugin{
		Name:           manifest.Name,
		Source:         source,
		Version:        manifest.Version,
		Commit:         commitSHA,
		ImageDigest:    imageDigest,
		ManifestSHA256: manifestSHA,
		API:            manifest.API,
		GrantedPermissions: config.GrantedPermissions{
			Network:    network,
			Secrets:    secrets,
			Filesystem: fsPerm,
		},
	}, nil
}

func fetchPluginRepo(ctx context.Context, source, ref string) (string, string, func(), error) {
	info, statErr := os.Stat(source)
	if statErr == nil && info.IsDir() {
		absSource, err := filepath.Abs(source)
		if err != nil {
			absSource = source
		}
		if isGitRepo(ctx, absSource) {
			if ref != "" {
				return cloneAndCheckout(ctx, absSource, ref)
			}
			commit, err := runGitCmd(ctx, absSource, "rev-parse", "HEAD")
			if err != nil {
				return "", "", func() {}, fmt.Errorf("resolve HEAD commit in %s: %w", source, err)
			}
			return absSource, commit, func() {}, nil
		}
		if ref != "" {
			return "", "", func() {}, fmt.Errorf("cannot resolve --ref %q on non-git directory %s", ref, source)
		}
		raw, err := os.ReadFile(filepath.Join(absSource, "plugin.yaml"))
		if err != nil {
			return "", "", func() {}, fmt.Errorf("read plugin.yaml in %s: %w", source, err)
		}
		sum := sha256.Sum256(raw)
		pseudoCommit := fmt.Sprintf("%x", sum)[:40]
		return absSource, pseudoCommit, func() {}, nil
	}

	return cloneAndCheckout(ctx, source, ref)
}

func cloneAndCheckout(ctx context.Context, source, ref string) (string, string, func(), error) {
	tmpDir, err := os.MkdirTemp("", "factory-plugin-src-*")
	if err != nil {
		return "", "", func() {}, fmt.Errorf("create temp clone dir: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }

	if _, err := runGitCmd(ctx, "", "clone", "--quiet", source, tmpDir); err != nil {
		cleanup()
		return "", "", func() {}, fmt.Errorf("git clone %s: %w", source, err)
	}
	if ref != "" {
		if _, err := runGitCmd(ctx, tmpDir, "checkout", "--quiet", ref); err != nil {
			cleanup()
			return "", "", func() {}, fmt.Errorf("git checkout %s in %s: %w", ref, source, err)
		}
	}
	commit, err := runGitCmd(ctx, tmpDir, "rev-parse", "HEAD")
	if err != nil {
		cleanup()
		return "", "", func() {}, fmt.Errorf("resolve commit in %s: %w", source, err)
	}
	return tmpDir, commit, cleanup, nil
}

func isGitRepo(ctx context.Context, dir string) bool {
	_, err := runGitCmd(ctx, dir, "rev-parse", "--is-inside-work-tree")
	return err == nil
}

func runGitCmd(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return "", fmt.Errorf("%w: %s", err, msg)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func resolveImageDigest(manifest pluginhost.Manifest, repoDir, commitSHA, manifestSHA, override string) (string, error) {
	if override != "" {
		if !pluginhost.IsValidSHA256Digest(override) {
			return "", fmt.Errorf("--image-digest must be sha256:<64-hex>, got %q", override)
		}
		return override, nil
	}

	imageRef := ""
	if manifest.Runtime != nil {
		imageRef = strings.TrimSpace(manifest.Runtime.Image)
		if _, digest, ok := strings.Cut(imageRef, "@"); ok {
			if !pluginhost.IsValidSHA256Digest(digest) {
				return "", fmt.Errorf("invalid @sha256 digest in runtime.image %q", imageRef)
			}
			return digest, nil
		}
	}

	h := sha256.New()
	_, _ = fmt.Fprintf(h, "image:%s\ncommit:%s\nmanifest:%s\n", imageRef, commitSHA, manifestSHA)
	if dfBytes, err := os.ReadFile(filepath.Join(repoDir, "Dockerfile")); err == nil {
		_, _ = fmt.Fprintf(h, "dockerfile:%d\n", len(dfBytes))
		_, _ = h.Write(dfBytes)
	}
	return fmt.Sprintf("sha256:%x", h.Sum(nil)), nil
}

func loadOrInitLockfile(path, coreVersionOverride string) (*config.Lockfile, error) {
	if _, err := os.Stat(path); err == nil {
		lf, err := config.LoadLock(path)
		if err != nil {
			return nil, err
		}
		if coreVersionOverride != "" {
			lf.CoreVersion = coreVersionOverride
		}
		return lf, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat lockfile %s: %w", path, err)
	}

	coreVer := coreVersionOverride
	if coreVer == "" {
		if v := strings.TrimSpace(Version); v != "" && v != "dev" {
			coreVer = v
		} else {
			coreVer = fallbackCoreVersion
		}
	}
	return &config.Lockfile{
		APIVersion:  "v1",
		CoreVersion: coreVer,
	}, nil
}

func upsertLockedPlugin(lf *config.Lockfile, entry config.LockedPlugin) {
	for i := range lf.Plugins {
		if lf.Plugins[i].Name == entry.Name {
			lf.Plugins[i] = entry
			return
		}
	}
	lf.Plugins = append(lf.Plugins, entry)
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func parseFlagsInterspersed(fs *flag.FlagSet, args []string) error {
	var flagArgs []string
	var posArgs []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if len(a) > 1 && a[0] == '-' {
			name := strings.TrimLeft(a, "-")
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				flagArgs = append(flagArgs, a)
				continue
			}
			if name == "h" || name == "help" {
				flagArgs = append(flagArgs, a)
				continue
			}
			f := fs.Lookup(name)
			if f != nil {
				if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
					flagArgs = append(flagArgs, a)
					continue
				}
			}
			flagArgs = append(flagArgs, a)
			if i+1 < len(args) {
				flagArgs = append(flagArgs, args[i+1])
				i++
			}
			continue
		}
		posArgs = append(posArgs, a)
	}

	return fs.Parse(append(flagArgs, posArgs...))
}
