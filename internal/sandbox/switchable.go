package sandbox

import (
	"context"
	"errors"
	"sync"

	"github.com/Ali4mini/software-factory/internal/config"
)

// SwitchableRunner delegates sandbox operations to either HostRunner ("host")
// or Runner ("container") based on the live SandboxConfig.EffectiveMode().
type SwitchableRunner struct {
	mu        sync.RWMutex
	mode      string
	host      *HostRunner
	container *Runner
}

// NewSwitchableRunner creates a runtime-switchable sandbox runner.
// Either host or container may be nil if that backend is unavailable, though at
// least one must be non-nil.
func NewSwitchableRunner(cfg config.SandboxConfig, host *HostRunner, container *Runner) *SwitchableRunner {
	return &SwitchableRunner{
		mode:      cfg.EffectiveMode(),
		host:      host,
		container: container,
	}
}

func (s *SwitchableRunner) active() (interface {
	PrepareWorkspace(ctx context.Context, runID, repoHTTPS, baseBranch, branch, token string) (string, error)
	ResetWorkingTree(ctx context.Context, workspaceDir string) error
	DiffStats(ctx context.Context, workspaceDir, baseBranch string) ([]string, int, string, error)
	CommitWorkspace(ctx context.Context, workspaceDir, authorName, authorEmail, message string) error
	TagWorkspace(ctx context.Context, workspaceDir, tagName, message string) error
	PushBranch(ctx context.Context, workspaceDir, branch, token string) error
	CleanupContainers(ctx context.Context, runID string) error
	CleanupRun(ctx context.Context, runID string) error
	SweepOrphans(ctx context.Context, project string) ([]string, error)
	RunVerify(ctx context.Context, runID, workspaceDir string, verify config.VerifyConfig) (VerifyReport, error)
	RunInSandbox(ctx context.Context, req ExecRequest) (ExecResult, error)
}, error) {
	s.mu.RLock()
	mode := s.mode
	host := s.host
	container := s.container
	s.mu.RUnlock()

	if mode == "host" {
		if host != nil {
			return host, nil
		}
		if container != nil {
			return container, nil
		}
		return nil, errors.New("sandbox: host runner not initialized")
	}
	if container != nil {
		return container, nil
	}
	if host != nil {
		return host, nil
	}
	return nil, errors.New("sandbox: container runner requires docker client (switch sandbox.mode to host or enable docker)")
}

// SetConfig updates the active sandbox mode and propagates cfg to both backends.
func (s *SwitchableRunner) SetConfig(cfg config.SandboxConfig) {
	s.mu.Lock()
	s.mode = cfg.EffectiveMode()
	if s.host != nil {
		s.host.SetConfig(cfg)
	}
	if s.container != nil {
		s.container.SetConfig(cfg)
	}
	s.mu.Unlock()
}

func (s *SwitchableRunner) PrepareWorkspace(ctx context.Context, runID, repoHTTPS, baseBranch, branch, token string) (string, error) {
	a, err := s.active()
	if err != nil {
		return "", err
	}
	return a.PrepareWorkspace(ctx, runID, repoHTTPS, baseBranch, branch, token)
}

func (s *SwitchableRunner) ResetWorkingTree(ctx context.Context, workspaceDir string) error {
	a, err := s.active()
	if err != nil {
		return err
	}
	return a.ResetWorkingTree(ctx, workspaceDir)
}

func (s *SwitchableRunner) DiffStats(ctx context.Context, workspaceDir, baseBranch string) ([]string, int, string, error) {
	a, err := s.active()
	if err != nil {
		return nil, 0, "", err
	}
	return a.DiffStats(ctx, workspaceDir, baseBranch)
}

func (s *SwitchableRunner) CommitWorkspace(ctx context.Context, workspaceDir, authorName, authorEmail, message string) error {
	a, err := s.active()
	if err != nil {
		return err
	}
	return a.CommitWorkspace(ctx, workspaceDir, authorName, authorEmail, message)
}

func (s *SwitchableRunner) TagWorkspace(ctx context.Context, workspaceDir, tagName, message string) error {
	a, err := s.active()
	if err != nil {
		return err
	}
	return a.TagWorkspace(ctx, workspaceDir, tagName, message)
}

func (s *SwitchableRunner) PushBranch(ctx context.Context, workspaceDir, branch, token string) error {
	a, err := s.active()
	if err != nil {
		return err
	}
	return a.PushBranch(ctx, workspaceDir, branch, token)
}

func (s *SwitchableRunner) CleanupContainers(ctx context.Context, runID string) error {
	s.mu.RLock()
	container := s.container
	s.mu.RUnlock()
	if container != nil {
		return container.CleanupContainers(ctx, runID)
	}
	return nil
}

func (s *SwitchableRunner) CleanupRun(ctx context.Context, runID string) error {
	a, err := s.active()
	if err != nil {
		return err
	}
	return a.CleanupRun(ctx, runID)
}

func (s *SwitchableRunner) SweepOrphans(ctx context.Context, project string) ([]string, error) {
	s.mu.RLock()
	container := s.container
	s.mu.RUnlock()
	if container != nil {
		return container.SweepOrphans(ctx, project)
	}
	return nil, nil
}

func (s *SwitchableRunner) RunVerify(ctx context.Context, runID, workspaceDir string, verify config.VerifyConfig) (VerifyReport, error) {
	a, err := s.active()
	if err != nil {
		return VerifyReport{}, err
	}
	return a.RunVerify(ctx, runID, workspaceDir, verify)
}

func (s *SwitchableRunner) RunInSandbox(ctx context.Context, req ExecRequest) (ExecResult, error) {
	a, err := s.active()
	if err != nil {
		return ExecResult{}, err
	}
	return a.RunInSandbox(ctx, req)
}
