package sandbox

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Ali4mini/software-factory/internal/gitsign"
)

// PrepareWorkspace clones repoHTTPS on baseBranch into a dedicated host directory
// under baseWorkDir and creates/checks out branch. If token is non-empty, it is
// supplied strictly transiently via `-c http.extraheader=...` before the git
// subcommand so credentials are never persisted into .git/config or remote URLs.
func (r *Runner) PrepareWorkspace(ctx context.Context, runID, repoHTTPS, baseBranch, branch, token string) (string, error) {
	if err := validateRunID(runID); err != nil {
		return "", err
	}
	if strings.TrimSpace(r.baseWorkDir) == "" {
		return "", errors.New("sandbox baseWorkDir is required")
	}
	if strings.TrimSpace(repoHTTPS) == "" {
		return "", errors.New("repoHTTPS is required")
	}
	if err := validateNoLeadingDash("repoHTTPS", repoHTTPS); err != nil {
		return "", err
	}
	if strings.TrimSpace(baseBranch) == "" {
		return "", errors.New("baseBranch is required")
	}
	if err := validateNoLeadingDash("baseBranch", baseBranch); err != nil {
		return "", err
	}
	if strings.TrimSpace(branch) == "" {
		return "", errors.New("branch is required")
	}
	if err := validateNoLeadingDash("branch", branch); err != nil {
		return "", err
	}
	if err := validateRepoURLNoEmbeddedCreds(repoHTTPS); err != nil {
		return "", err
	}

	wsDir, err := r.workspacePath(runID)
	if err != nil {
		return "", err
	}

	if err := os.MkdirAll(r.baseWorkDir, 0o755); err != nil {
		return "", fmt.Errorf("create base work dir %s: %w", r.baseWorkDir, err)
	}

	// If the workspace already exists as a valid git checkout on the expected branch
	// (e.g. resuming after preemption or crash), reuse it intact so completed build
	// edits are preserved for verify/review. Callers re-running an interrupted build
	// explicitly invoke ResetWorkingTree to discard partial dirty edits.
	if r.canReuseWorkspace(ctx, wsDir, branch) {
		ensureFallbackGitAuthor(ctx, wsDir)
		return wsDir, nil
	}

	if err := os.RemoveAll(wsDir); err != nil {
		return "", fmt.Errorf("reset workspace %s: %w", wsDir, err)
	}

	if _, err := runGit(ctx, "", token, "clone", "--branch", baseBranch, "--single-branch", "--", repoHTTPS, wsDir); err != nil {
		return "", fmt.Errorf("git clone %s: %w", repoHTTPS, err)
	}

	if branch != baseBranch {
		if _, err := runGit(ctx, wsDir, "", "checkout", "-b", branch, "--"); err != nil {
			return "", fmt.Errorf("git checkout -b %s: %w", branch, err)
		}
	}

	ensureFallbackGitAuthor(ctx, wsDir)

	return wsDir, nil
}

func ensureFallbackGitAuthor(ctx context.Context, wsDir string) {
	if out, err := runGit(ctx, wsDir, "", "config", "--get", "user.name"); err != nil || strings.TrimSpace(out) == "" {
		_, _ = runGit(ctx, wsDir, "", "config", "user.name", "Software Factory")
	}
	if out, err := runGit(ctx, wsDir, "", "config", "--get", "user.email"); err != nil || strings.TrimSpace(out) == "" {
		_, _ = runGit(ctx, wsDir, "", "config", "user.email", "factory-bot@users.noreply.github.com")
	}
}

// ResetWorkingTree discards uncommitted tracked modifications (`git reset --hard HEAD`)
// and removes untracked files (`git clean -fd`) in workspaceDir. Used when resuming
// an interrupted build step on a reused workspace so partial edits do not pollute retry.
func (r *Runner) ResetWorkingTree(ctx context.Context, workspaceDir string) error {
	if strings.TrimSpace(workspaceDir) == "" {
		return errors.New("workspaceDir is required")
	}
	if _, err := runGit(ctx, workspaceDir, "", "reset", "--hard", "HEAD"); err != nil {
		return fmt.Errorf("git reset --hard HEAD: %w", err)
	}
	if _, err := runGit(ctx, workspaceDir, "", "clean", "-fd"); err != nil {
		return fmt.Errorf("git clean -fd: %w", err)
	}
	return nil
}

func (r *Runner) canReuseWorkspace(ctx context.Context, wsDir, branch string) bool {
	if info, err := os.Stat(filepath.Join(wsDir, ".git")); err != nil || !info.IsDir() {
		return false
	}
	inside, err := runGit(ctx, wsDir, "", "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(inside) != "true" {
		return false
	}
	currentBranch, err := runGit(ctx, wsDir, "", "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil || strings.TrimSpace(currentBranch) != branch {
		return false
	}
	return true
}

// DiffStats computes the changed files, total added+deleted lines, and unified
// diff patch in workspaceDir relative to baseBranch (including both committed
// branch changes and tracked working-tree changes).
func (r *Runner) DiffStats(ctx context.Context, workspaceDir, baseBranch string) (files []string, lines int, patch string, err error) {
	if strings.TrimSpace(workspaceDir) == "" {
		return nil, 0, "", errors.New("workspaceDir is required")
	}
	if strings.TrimSpace(baseBranch) == "" {
		return nil, 0, "", errors.New("baseBranch is required")
	}
	if err := validateNoLeadingDash("baseBranch", baseBranch); err != nil {
		return nil, 0, "", err
	}

	compareRef, err := resolveCompareRef(ctx, workspaceDir, baseBranch)
	if err != nil {
		return nil, 0, "", err
	}

	namesOut, err := runGit(ctx, workspaceDir, "", "diff", "--name-only", compareRef)
	if err != nil {
		return nil, 0, "", fmt.Errorf("git diff --name-only: %w", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(namesOut), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			files = append(files, trimmed)
		}
	}

	numstatOut, err := runGit(ctx, workspaceDir, "", "diff", "--numstat", compareRef)
	if err != nil {
		return nil, 0, "", fmt.Errorf("git diff --numstat: %w", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(numstatOut), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 2 {
			continue
		}
		if fields[0] != "-" {
			if n, parseErr := strconv.Atoi(fields[0]); parseErr == nil {
				lines += n
			}
		}
		if fields[1] != "-" {
			if n, parseErr := strconv.Atoi(fields[1]); parseErr == nil {
				lines += n
			}
		}
	}

	patchOut, err := runGit(ctx, workspaceDir, "", "diff", compareRef)
	if err != nil {
		return nil, 0, "", fmt.Errorf("git diff: %w", err)
	}

	return files, lines, patchOut, nil
}

// PushBranch pushes branch from workspaceDir to origin. When token is non-empty,
// it is passed transiently via `-c http.extraheader=...` without modifying
// .git/config on disk.
func (r *Runner) PushBranch(ctx context.Context, workspaceDir, branch, token string) error {
	if strings.TrimSpace(workspaceDir) == "" {
		return errors.New("workspaceDir is required")
	}
	if strings.TrimSpace(branch) == "" {
		return errors.New("branch is required")
	}
	if err := validateNoLeadingDash("branch", branch); err != nil {
		return err
	}

	if _, err := runGit(ctx, workspaceDir, token, "push", "--", "origin", branch); err != nil {
		return fmt.Errorf("git push origin %s: %w", branch, err)
	}
	return nil
}

// CommitWorkspace stages all uncommitted changes in workspaceDir and creates a
// commit with message, transiently applying git commit signing settings when
// enabled. When the working tree has no uncommitted changes, CommitWorkspace is
// a no-op and returns nil.
func (r *Runner) CommitWorkspace(ctx context.Context, workspaceDir, authorName, authorEmail, message string) error {
	if strings.TrimSpace(workspaceDir) == "" {
		return errors.New("workspaceDir is required")
	}
	if strings.TrimSpace(message) == "" {
		return errors.New("commit message is required")
	}
	statusOut, err := runGit(ctx, workspaceDir, "", "status", "--porcelain")
	if err != nil {
		return fmt.Errorf("git status: %w", err)
	}
	if strings.TrimSpace(statusOut) == "" {
		return nil
	}
	if _, err := runGit(ctx, workspaceDir, "", "add", "-A"); err != nil {
		return fmt.Errorf("git add: %w", err)
	}

	signSess, err := gitsign.Prepare(r.gitSigning, gitsign.PrepareOptions{
		LookupEnv: r.lookupEnv,
	})
	if err != nil {
		return fmt.Errorf("prepare git signing: %w", err)
	}
	defer func() { _ = signSess.Close() }()

	var extraConfig []string
	if name := strings.TrimSpace(authorName); name != "" {
		extraConfig = append(extraConfig, "-c", "user.name="+name)
	}
	if email := strings.TrimSpace(authorEmail); email != "" {
		extraConfig = append(extraConfig, "-c", "user.email="+email)
	}
	if signSess != nil {
		extraConfig = append(extraConfig, signSess.GitConfigArgs()...)
	}

	if _, err := runGitWithConfig(ctx, workspaceDir, "", extraConfig, signSess.Env(), "commit", "-m", message); err != nil {
		return fmt.Errorf("git commit: %w", err)
	}
	return nil
}

// TagWorkspace creates an annotated git tag in workspaceDir, transiently
// applying git tag signing settings when signing and sign_tags are enabled.
func (r *Runner) TagWorkspace(ctx context.Context, workspaceDir, tagName, message string) error {
	if strings.TrimSpace(workspaceDir) == "" {
		return errors.New("workspaceDir is required")
	}
	if strings.TrimSpace(tagName) == "" {
		return errors.New("tagName is required")
	}
	if err := validateNoLeadingDash("tagName", tagName); err != nil {
		return err
	}
	if strings.TrimSpace(message) == "" {
		return errors.New("tag message is required")
	}

	signSess, err := gitsign.Prepare(r.gitSigning, gitsign.PrepareOptions{
		LookupEnv: r.lookupEnv,
	})
	if err != nil {
		return fmt.Errorf("prepare git signing: %w", err)
	}
	defer func() { _ = signSess.Close() }()

	var extraConfig []string
	if signSess != nil {
		extraConfig = append(extraConfig, signSess.GitConfigArgs()...)
	}

	if _, err := runGitWithConfig(ctx, workspaceDir, "", extraConfig, signSess.Env(), "tag", "-a", tagName, "-m", message); err != nil {
		return fmt.Errorf("git tag %s: %w", tagName, err)
	}
	return nil
}

func resolveCompareRef(ctx context.Context, workspaceDir, baseBranch string) (string, error) {
	candidates := []string{baseBranch, "origin/" + baseBranch}
	var baseRef string
	for _, ref := range candidates {
		if _, err := runGit(ctx, workspaceDir, "", "rev-parse", "--verify", "--quiet", ref); err == nil {
			baseRef = ref
			break
		}
	}
	if baseRef == "" {
		return "", fmt.Errorf("resolve base branch %q in %s: ref not found", baseBranch, workspaceDir)
	}

	if mb, err := runGit(ctx, workspaceDir, "", "merge-base", baseRef, "HEAD"); err == nil {
		if trimmed := strings.TrimSpace(mb); trimmed != "" {
			return trimmed, nil
		}
	}
	return baseRef, nil
}

func runGit(ctx context.Context, workDir, token string, subArgs ...string) (string, error) {
	return runGitWithConfig(ctx, workDir, token, nil, nil, subArgs...)
}

func runGitWithConfig(ctx context.Context, workDir, token string, extraConfig, extraEnv []string, subArgs ...string) (string, error) {
	args := make([]string, 0, len(subArgs)+len(extraConfig)+4)
	var encodedAuth string
	if token != "" {
		encodedAuth = base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
		// Global -c BEFORE subcommand is transient and never written to .git/config.
		args = append(args, "-c", "http.extraheader=AUTHORIZATION: basic "+encodedAuth)
	}
	args = append(args, extraConfig...)
	if workDir != "" {
		args = append(args, "-C", workDir)
	}
	args = append(args, subArgs...)

	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.Env = append(cmd.Env, extraEnv...)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		errOut := strings.TrimSpace(stderr.String())
		if errOut == "" {
			errOut = strings.TrimSpace(stdout.String())
		}
		errOut = redactSecrets(errOut, token, encodedAuth)
		subDesc := strings.Join(subArgs, " ")
		if errOut != "" {
			return "", fmt.Errorf("git %s: %w: %s", subDesc, err, errOut)
		}
		return "", fmt.Errorf("git %s: %w", subDesc, err)
	}
	return stdout.String(), nil
}

func redactSecrets(s string, secrets ...string) string {
	out := s
	for _, sec := range secrets {
		if sec != "" {
			out = strings.ReplaceAll(out, sec, "[REDACTED]")
		}
	}
	return out
}

func validateNoLeadingDash(field, val string) error {
	if strings.HasPrefix(strings.TrimSpace(val), "-") {
		return fmt.Errorf("%s must not start with '-': %q", field, val)
	}
	return nil
}

func validateRepoURLNoEmbeddedCreds(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	if (u.Scheme == "http" || u.Scheme == "https") && u.User != nil {
		return errors.New("repoHTTPS must not embed credentials in URL")
	}
	return nil
}

func validateRunID(runID string) error {
	trimmed := strings.TrimSpace(runID)
	if trimmed == "" {
		return errors.New("runID is required")
	}
	if trimmed != runID {
		return fmt.Errorf("runID %q must not have leading/trailing whitespace", runID)
	}
	if trimmed == "." || trimmed == ".." || strings.Contains(trimmed, "..") || strings.ContainsAny(trimmed, "/\\\x00") {
		return fmt.Errorf("invalid runID %q", runID)
	}
	return nil
}

func (r *Runner) workspacePath(runID string) (string, error) {
	if err := validateRunID(runID); err != nil {
		return "", err
	}
	baseAbs, err := filepath.Abs(r.baseWorkDir)
	if err != nil {
		return "", fmt.Errorf("resolve baseWorkDir: %w", err)
	}
	wsDir := filepath.Join(baseAbs, runID)
	rel, err := filepath.Rel(baseAbs, wsDir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("workspace path %q escapes baseWorkDir", wsDir)
	}
	return wsDir, nil
}
