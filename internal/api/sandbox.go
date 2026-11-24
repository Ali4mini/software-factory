package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/toolchain"
)

const (
	sandboxBuildTimeout   = 15 * time.Minute
	sandboxRecheckTimeout = 5 * time.Second
	maxBuildOutputTail    = 4096
)

// SandboxImageStatus reports whether the project's configured sandbox image is built and usable.
type SandboxImageStatus struct {
	Configured     bool   `json:"configured"`
	Image          string `json:"image,omitempty"`
	Ready          bool   `json:"ready"`
	Reason         string `json:"reason,omitempty"`
	CanBuild       bool   `json:"can_build"`
	Building       bool   `json:"building,omitempty"`
	LastBuildError string `json:"last_build_error,omitempty"`
}

// SandboxStatusChecker inspects local sandbox image readiness.
type SandboxStatusChecker interface {
	CheckSandboxImage(ctx context.Context) SandboxImageStatus
}

// SandboxImageBuilder builds the project's sandbox Docker image on demand.
type SandboxImageBuilder interface {
	BuildSandboxImage(ctx context.Context) (SandboxImageStatus, error)
}

// DefaultSandboxManager inspects and builds the configured sandbox image from .devcontainer/Dockerfile
// (or from sandbox.toolchains / sandbox.extra_packages when no Dockerfile is mounted).
type DefaultSandboxManager struct {
	Config          *config.Config
	DevcontainerDir string
	Inspector       toolchain.ImageInspector
	Builder         func(ctx context.Context, dockerfileDir, imageTag string, stdout, stderr io.Writer) error
}

// CheckSandboxImage checks whether the configured sandbox image exists locally.
func (m *DefaultSandboxManager) CheckSandboxImage(ctx context.Context) SandboxImageStatus {
	img := ""
	if m.Config != nil {
		img = strings.TrimSpace(m.Config.Sandbox.Image)
	}
	canBuild := img != "" && (m.hasDockerfile() || m.hasConfiguredToolchains())
	if img == "" {
		return SandboxImageStatus{
			Configured: false,
			Ready:      false,
			Reason:     "no sandbox image configured (set sandbox.image in factory.yaml)",
			CanBuild:   false,
		}
	}

	insp := m.Inspector
	if insp == nil {
		insp = toolchain.DockerCLIInspector{}
	}
	res := toolchain.CheckSandboxImage(ctx, insp, img, nil)
	return SandboxImageStatus{
		Configured: res.Configured,
		Image:      res.Image,
		Ready:      res.ImagePresent,
		Reason:     res.Reason,
		CanBuild:   canBuild,
	}
}

// PreflightCheck verifies that the configured sandbox image exists locally and contains
// all binaries required by verify: commands and sandbox.toolchains.
func (m *DefaultSandboxManager) PreflightCheck(ctx context.Context) toolchain.SandboxPreflightResult {
	img := ""
	if m.Config != nil {
		img = strings.TrimSpace(m.Config.Sandbox.Image)
	}
	insp := m.Inspector
	if insp == nil {
		insp = toolchain.DockerCLIInspector{}
	}
	return toolchain.CheckSandboxImage(ctx, insp, img, toolchain.RequiredPreflightBinaries(m.Config))
}

// BuildSandboxImage builds the sandbox image from DevcontainerDir/Dockerfile (or a generated
// Dockerfile derived from sandbox.toolchains / sandbox.extra_packages) and re-checks readiness
// with a fresh short context.
func (m *DefaultSandboxManager) BuildSandboxImage(ctx context.Context) (SandboxImageStatus, error) {
	img := ""
	if m.Config != nil {
		img = strings.TrimSpace(m.Config.Sandbox.Image)
	}
	if img == "" {
		return SandboxImageStatus{
			Configured: false,
			Ready:      false,
			Reason:     "no sandbox image configured (set sandbox.image in factory.yaml)",
		}, fmt.Errorf("no sandbox image configured")
	}

	buildDir := m.DevcontainerDir
	var cleanupDir string
	if !m.hasDockerfile() {
		if !m.hasConfiguredToolchains() {
			return SandboxImageStatus{
				Configured: true,
				Image:      img,
				Ready:      false,
				Reason:     fmt.Sprintf("Dockerfile not found in %s", m.DevcontainerDir),
			}, fmt.Errorf("Dockerfile not found in %s", m.DevcontainerDir)
		}
		tmpDir, err := m.generateTempBuildDir()
		if err != nil {
			return m.recheckStatus(), fmt.Errorf("generate sandbox Dockerfile from config: %w", err)
		}
		cleanupDir = tmpDir
		buildDir = tmpDir
	}
	if cleanupDir != "" {
		defer os.RemoveAll(cleanupDir)
	}

	buildFn := m.Builder
	if buildFn == nil {
		buildFn = toolchain.BuildSandboxImage
	}
	tail := newTailBuffer(maxBuildOutputTail)
	if err := buildFn(ctx, buildDir, img, tail, tail); err != nil {
		output := strings.TrimSpace(tail.String())
		if output != "" {
			return m.recheckStatus(), fmt.Errorf("build sandbox image %s: %w\nbuild output (tail):\n%s", img, err, output)
		}
		return m.recheckStatus(), fmt.Errorf("build sandbox image %s: %w", img, err)
	}
	return m.recheckStatus(), nil
}

func (m *DefaultSandboxManager) recheckStatus() SandboxImageStatus {
	checkCtx, cancel := context.WithTimeout(context.Background(), sandboxRecheckTimeout)
	defer cancel()
	return m.CheckSandboxImage(checkCtx)
}

func (m *DefaultSandboxManager) hasDockerfile() bool {
	if strings.TrimSpace(m.DevcontainerDir) == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(m.DevcontainerDir, "Dockerfile"))
	return err == nil && !info.IsDir()
}

func (m *DefaultSandboxManager) hasConfiguredToolchains() bool {
	return m.Config != nil && (len(m.Config.Sandbox.Toolchains) > 0 || len(m.Config.Sandbox.ExtraPackages) > 0)
}

func (m *DefaultSandboxManager) generateTempBuildDir() (string, error) {
	dt, err := toolchain.DetectRepo("", toolchain.Overrides{
		Tools:         m.Config.Sandbox.Toolchains,
		ExtraPackages: m.Config.Sandbox.ExtraPackages,
	})
	if err != nil {
		return "", err
	}
	toolchain.MergeVerifyTools(dt, m.Config.Verify)
	df := toolchain.GenerateDockerfile(m.Config.Project.Name, dt)
	tmpDir, err := os.MkdirTemp("", "factory-sandbox-build-*")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "Dockerfile"), []byte(df), 0o644); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", err
	}
	return tmpDir, nil
}

// tailBuffer retains only the last maxBytes written to it.
type tailBuffer struct {
	maxBytes int
	buf      []byte
}

func newTailBuffer(maxBytes int) *tailBuffer {
	if maxBytes <= 0 {
		maxBytes = maxBuildOutputTail
	}
	return &tailBuffer{maxBytes: maxBytes}
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if n >= t.maxBytes {
		t.buf = append(t.buf[:0], p[n-t.maxBytes:]...)
		return n, nil
	}
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.maxBytes {
		excess := len(t.buf) - t.maxBytes
		copy(t.buf, t.buf[excess:])
		t.buf = t.buf[:t.maxBytes]
	}
	return n, nil
}

func (t *tailBuffer) String() string {
	return string(t.buf)
}

func (s *Server) currentSandboxImageStatus(ctx context.Context) *SandboxImageStatus {
	var st *SandboxImageStatus
	if s.sandboxChecker != nil {
		checked := s.sandboxChecker.CheckSandboxImage(ctx)
		if s.sandboxBuilder == nil {
			checked.CanBuild = false
		}
		st = &checked
	} else if s.cfg != nil {
		img := strings.TrimSpace(s.cfg.Sandbox.Image)
		if img == "" {
			st = &SandboxImageStatus{
				Configured: false,
				Ready:      false,
				Reason:     "no sandbox image configured (set sandbox.image in factory.yaml)",
				CanBuild:   false,
			}
		} else {
			st = &SandboxImageStatus{
				Configured: true,
				Image:      img,
				Ready:      true,
				CanBuild:   s.sandboxBuilder != nil,
			}
		}
	}
	if st == nil {
		return nil
	}
	st.Building = s.sandboxBuilding.Load()
	s.sandboxBuildMu.Lock()
	lastErr := s.sandboxBuildErr
	s.sandboxBuildMu.Unlock()
	if !st.Ready && !st.Building && lastErr != "" {
		st.LastBuildError = lastErr
	}
	return st
}

func (s *Server) handleGetSandboxStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := ActorFromContext(r.Context()); !ok {
		writeUnauthorized(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), healthCheckTimeout)
	defer cancel()

	st := s.currentSandboxImageStatus(ctx)
	if st == nil {
		st = &SandboxImageStatus{
			Configured: false,
			Ready:      false,
			Reason:     "sandbox configuration unavailable",
		}
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handlePostSandboxBuild(w http.ResponseWriter, r *http.Request) {
	p, ok := ActorFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}
	if s.sandboxBuilder == nil {
		writeError(w, http.StatusServiceUnavailable, "sandbox image builder is not configured on this server")
		return
	}
	if !s.sandboxBuilding.CompareAndSwap(false, true) {
		writeError(w, http.StatusConflict, "sandbox image build already in progress")
		return
	}

	s.sandboxBuildMu.Lock()
	s.sandboxBuildErr = ""
	s.sandboxBuildMu.Unlock()

	// Decouple build lifetime from the HTTP request context so reverse proxies
	// (e.g. nginx 60s proxy_read_timeout) never cancel long Docker image builds.
	go func(actorID string) {
		defer s.sandboxBuilding.Store(false)
		buildCtx, cancel := context.WithTimeout(context.Background(), sandboxBuildTimeout)
		defer cancel()

		if _, err := s.sandboxBuilder.BuildSandboxImage(buildCtx); err != nil {
			s.logger.Error("sandbox image build failed", "actor_id", actorID, "error", err)
			s.sandboxBuildMu.Lock()
			s.sandboxBuildErr = err.Error()
			s.sandboxBuildMu.Unlock()
		}
	}(p.ActorID)

	checkCtx, cancel := context.WithTimeout(r.Context(), healthCheckTimeout)
	defer cancel()
	st := s.currentSandboxImageStatus(checkCtx)
	if st == nil {
		st = &SandboxImageStatus{Building: true}
	} else {
		st.Building = true
	}
	writeJSON(w, http.StatusAccepted, st)
}
