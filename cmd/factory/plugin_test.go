package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
)

func TestPluginHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_PLUGIN_HELPER") != "1" {
		return
	}

	apiVer := os.Getenv("HELPER_PLUGIN_API")
	if apiVer == "" {
		apiVer = "^1"
	}
	name := os.Getenv("HELPER_PLUGIN_NAME")
	if name == "" {
		name = "sample-reviewer"
	}
	unhealthy := os.Getenv("HELPER_PLUGIN_UNHEALTHY") == "1"

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	writeResp := func(resp pluginhost.RPCResponse) {
		b, err := json.Marshal(resp)
		if err != nil {
			os.Exit(2)
		}
		_, _ = os.Stdout.Write(append(b, '\n'))
	}

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var req pluginhost.RPCRequest
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}

		switch req.Method {
		case pluginhost.MethodPluginManifest:
			m := pluginhost.Manifest{
				Name:    name,
				Version: "1.0.0",
				API:     apiVer,
				Provides: []pluginhost.Capability{
					{Kind: "agent", Role: "reviewer"},
				},
				Permissions: pluginhost.Permissions{
					Filesystem: "run-workspace-ro",
				},
				Hooks: []string{"on_step_finished"},
			}
			raw, _ := json.Marshal(m)
			writeResp(pluginhost.RPCResponse{JSONRPC: pluginhost.JSONRPCVersion, ID: req.ID, Result: raw})
		case pluginhost.MethodPluginHealth:
			hs := pluginhost.HealthStatus{OK: !unhealthy, Detail: "ok"}
			if unhealthy {
				hs.Detail = "unhealthy"
				hs.Error = "simulated health failure"
			}
			raw, _ := json.Marshal(hs)
			writeResp(pluginhost.RPCResponse{JSONRPC: pluginhost.JSONRPCVersion, ID: req.ID, Result: raw})
		case pluginhost.MethodHookEmit:
			raw, _ := json.Marshal(pluginhost.HookEmitResult{OK: true})
			writeResp(pluginhost.RPCResponse{JSONRPC: pluginhost.JSONRPCVersion, ID: req.ID, Result: raw})
		case pluginhost.MethodAgentRun:
			raw, _ := json.Marshal(pluginhost.AgentRunResult{
				Status:  "done",
				Summary: "smoke test ok",
			})
			writeResp(pluginhost.RPCResponse{JSONRPC: pluginhost.JSONRPCVersion, ID: req.ID, Result: raw})
		default:
			writeResp(pluginhost.RPCResponse{
				JSONRPC: pluginhost.JSONRPCVersion,
				ID:      req.ID,
				Error: &pluginhost.RPCError{
					Code:    pluginhost.ErrCodeMethodNotFound,
					Message: "method not found: " + req.Method,
				},
			})
		}
	}
	os.Exit(0)
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestPluginInstallAndUpdateCLI(t *testing.T) {
	repoDir := filepath.Join(t.TempDir(), "plugin-repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runGit(t, repoDir, "init")
	runGit(t, repoDir, "config", "user.email", "test@example.com")
	runGit(t, repoDir, "config", "user.name", "Test User")

	manifestV1 := `name: open-code-review
version: 1.0.0
api: ^1
provides:
  - kind: agent
    role: reviewer
runtime:
  type: container
  image: ghcr.io/agency/plugin-open-code-review:1.0.0
  protocol: jsonrpc-stdio
permissions:
  network:
    - API.GitHub.com
  secrets:
    - REVIEW_API_KEY
  filesystem: run-workspace-ro
hooks:
  - on_step_finished
`
	if err := os.WriteFile(filepath.Join(repoDir, "plugin.yaml"), []byte(manifestV1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	runGit(t, repoDir, "add", ".")
	runGit(t, repoDir, "commit", "-m", "v1.0.0")
	runGit(t, repoDir, "tag", "v1.0.0")
	commitV1 := runGit(t, repoDir, "rev-parse", "HEAD")

	// Add v1.1.0 commit so --ref v1.0.0 proves ref checkout works, and later update picks up HEAD.
	manifestV11 := strings.ReplaceAll(manifestV1, "1.0.0", "1.1.0")
	if err := os.WriteFile(filepath.Join(repoDir, "plugin.yaml"), []byte(manifestV11), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repoDir, "add", "plugin.yaml")
	runGit(t, repoDir, "commit", "-m", "v1.1.0")
	commitV11 := runGit(t, repoDir, "rev-parse", "HEAD")

	lockPath := filepath.Join(t.TempDir(), "factory.lock")

	var out, errBuf bytes.Buffer
	code := runCLI([]string{"plugin", "install", repoDir, "--ref", "v1.0.0", "--lock", lockPath}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("plugin install exited %d, stderr=%s", code, errBuf.String())
	}

	lf, err := config.LoadLock(lockPath)
	if err != nil {
		t.Fatalf("LoadLock() error = %v", err)
	}
	if len(lf.Plugins) != 1 {
		t.Fatalf("len(Plugins) = %d, want 1", len(lf.Plugins))
	}
	lp := lf.Plugins[0]
	if lp.Name != "open-code-review" || lp.Version != "1.0.0" || lp.Commit != commitV1 {
		t.Fatalf("unexpected locked plugin: %+v (want commit %s)", lp, commitV1)
	}
	wantSHA := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(manifestV1)))
	if lp.ManifestSHA256 != wantSHA {
		t.Fatalf("ManifestSHA256 = %s, want %s", lp.ManifestSHA256, wantSHA)
	}
	if !pluginhost.IsValidSHA256Digest(lp.ImageDigest) {
		t.Fatalf("ImageDigest %q is not valid sha256:<64hex>", lp.ImageDigest)
	}
	if lp.GrantedPermissions.Filesystem != "run-workspace-ro" || len(lp.GrantedPermissions.Network) != 1 || lp.GrantedPermissions.Network[0] != "api.github.com" {
		t.Fatalf("unexpected granted_permissions: %+v", lp.GrantedPermissions)
	}

	parsedManifest, err := pluginhost.ParseManifestYAML([]byte(manifestV1))
	if err != nil {
		t.Fatalf("ParseManifestYAML() error = %v", err)
	}
	if err := pluginhost.VerifyAgainstLock(parsedManifest, []byte(manifestV1), lp); err != nil {
		t.Fatalf("VerifyAgainstLock() error = %v", err)
	}

	// Update to latest HEAD (v1.1.0).
	out.Reset()
	errBuf.Reset()
	code = runCLI([]string{"plugin", "update", "--lock", lockPath, "open-code-review"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("plugin update exited %d, stderr=%s", code, errBuf.String())
	}

	lfUpdated, err := config.LoadLock(lockPath)
	if err != nil {
		t.Fatalf("LoadLock() after update error = %v", err)
	}
	if lfUpdated.Plugins[0].Commit != commitV11 || lfUpdated.Plugins[0].Version != "1.1.0" {
		t.Fatalf("expected updated commit %s and version 1.1.0, got %+v", commitV11, lfUpdated.Plugins[0])
	}
	wantSHAV11 := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(manifestV11)))
	if lfUpdated.Plugins[0].ManifestSHA256 != wantSHAV11 {
		t.Fatalf("updated ManifestSHA256 = %s, want %s", lfUpdated.Plugins[0].ManifestSHA256, wantSHAV11)
	}

	// Explicit --image-digest override and second plugin sorted deterministically.
	secondDir := t.TempDir()
	secondManifest := `name: alpha-gate
version: 0.3.0
api: ^1
provides:
  - kind: gate
permissions:
  filesystem: none
`
	if err := os.WriteFile(filepath.Join(secondDir, "plugin.yaml"), []byte(secondManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	explicitDigest := "sha256:" + strings.Repeat("c", 64)
	out.Reset()
	errBuf.Reset()
	code = runCLI([]string{"plugin", "install", secondDir, "--lock", lockPath, "--image-digest", explicitDigest}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("second plugin install exited %d, stderr=%s", code, errBuf.String())
	}
	lfTwo, err := config.LoadLock(lockPath)
	if err != nil {
		t.Fatalf("LoadLock() after second install error = %v", err)
	}
	if len(lfTwo.Plugins) != 2 || lfTwo.Plugins[0].Name != "alpha-gate" || lfTwo.Plugins[0].ImageDigest != explicitDigest {
		t.Fatalf("unexpected lockfile plugins after second install: %+v", lfTwo.Plugins)
	}

	// Rejects non-v1 manifest on install without modifying lockfile.
	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, "plugin.yaml"), []byte("name: bad\nversion: 2.0.0\napi: ^2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := runCLI([]string{"plugin", "install", badDir, "--lock", lockPath}, &out, &errBuf); code == 0 {
		t.Fatalf("expected non-zero exit when installing api ^2 plugin")
	}
}

func TestPluginTestCLI_RunsFixtureLifecycleSmokeTest(t *testing.T) {
	writeWrapper := func(t *testing.T, dir, name, api string, unhealthy bool) string {
		t.Helper()
		scriptPath := filepath.Join(dir, "run-plugin.sh")
		unhealthyVal := "0"
		if unhealthy {
			unhealthyVal = "1"
		}
		script := fmt.Sprintf("#!/bin/sh\nGO_WANT_PLUGIN_HELPER=1 HELPER_PLUGIN_NAME=%q HELPER_PLUGIN_API=%q HELPER_PLUGIN_UNHEALTHY=%q exec %q -test.run=^TestPluginHelperProcess$ \"$@\"\n",
			name, api, unhealthyVal, os.Args[0])
		if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return scriptPath
	}

	t.Run("valid plugin dir runs plugin.manifest + plugin.health + hook.emit + agent.run", func(t *testing.T) {
		dir := t.TempDir()
		writeWrapper(t, dir, "sample-reviewer", "^1", false)
		manifest := `name: sample-reviewer
version: 1.0.0
api: ^1
provides:
  - kind: agent
    role: reviewer
runtime:
  type: builtin-stdio
  protocol: jsonrpc-stdio
  command: ./run-plugin.sh
permissions:
  filesystem: run-workspace-ro
hooks:
  - on_step_finished
`
		if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}

		var out, errBuf bytes.Buffer
		code := runCLI([]string{"plugin", "test", dir}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("plugin test exited %d, stdout=%s stderr=%s", code, out.String(), errBuf.String())
		}
		combined := out.String()
		for _, want := range []string{"plugin.manifest", "plugin.health", "hook.emit", "agent.run"} {
			if !strings.Contains(combined, want) {
				t.Fatalf("expected smoke test output to mention %q, got:\n%s", want, combined)
			}
		}
	})

	t.Run("rejects incompatible api ^2", func(t *testing.T) {
		dir := t.TempDir()
		writeWrapper(t, dir, "bad-plugin", "^2", false)
		manifest := `name: bad-plugin
version: 2.0.0
api: ^2
provides:
  - kind: agent
    role: reviewer
runtime:
  type: builtin-stdio
  protocol: jsonrpc-stdio
  command: ./run-plugin.sh
permissions:
  filesystem: none
`
		if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}

		var out, errBuf bytes.Buffer
		code := runCLI([]string{"plugin", "test", dir}, &out, &errBuf)
		if code == 0 {
			t.Fatalf("expected non-zero exit for api ^2, stdout=%s", out.String())
		}
	})

	t.Run("fails when plugin.health returns ok=false", func(t *testing.T) {
		dir := t.TempDir()
		writeWrapper(t, dir, "sick-plugin", "^1", true)
		manifest := `name: sick-plugin
version: 1.0.0
api: ^1
provides:
  - kind: agent
    role: reviewer
runtime:
  type: builtin-stdio
  protocol: jsonrpc-stdio
  command: ./run-plugin.sh
permissions:
  filesystem: none
`
		if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}

		var out, errBuf bytes.Buffer
		code := runCLI([]string{"plugin", "test", dir}, &out, &errBuf)
		if code == 0 {
			t.Fatalf("expected non-zero exit for unhealthy plugin, stdout=%s", out.String())
		}
	})

	t.Run("accepts direct executable binary path", func(t *testing.T) {
		dir := t.TempDir()
		scriptPath := writeWrapper(t, dir, "direct-bin", "^1", false)
		var out, errBuf bytes.Buffer
		code := runCLI([]string{"plugin", "test", scriptPath}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("plugin test binary exited %d, stdout=%s stderr=%s", code, out.String(), errBuf.String())
		}
		if !strings.Contains(out.String(), "agent.run") {
			t.Fatalf("expected agent.run in output, got:\n%s", out.String())
		}
	})

	t.Run("validates manifest-only dir without local executable", func(t *testing.T) {
		dir := t.TempDir()
		manifest := `name: container-only
version: 1.0.0
api: ^1
provides:
  - kind: source
runtime:
  type: container
  image: ghcr.io/org/container-only:1.0.0
  protocol: jsonrpc-stdio
permissions:
  filesystem: none
`
		if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		var out, errBuf bytes.Buffer
		code := runCLI([]string{"plugin", "test", dir}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("plugin test manifest-only dir exited %d, stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "plugin.yaml valid") {
			t.Fatalf("expected manifest valid output, got:\n%s", out.String())
		}
	})
}
