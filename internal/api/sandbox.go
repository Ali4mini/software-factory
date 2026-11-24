package api

import (
	"bytes"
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

const sandboxBuildTimeout = 15 * time.Minute

// SandboxImageStatus reports whether the project's configured sandbox image is built and usable.
type SandboxImageStatus struct {
	Configured bool   `json:"configured"`
	Image      string `json:"image,omitempty"`
	Ready      bool   `json:"ready"`
	Reason     string `json:"reason,omitempty"`
	CanBuild   bool   `json:"can_build"`
}

// SandboxStatusChecker inspects local sandbox image readiness.
type SandboxStatusChecker interface {
	CheckSandboxImage(ctx context.Context) SandboxImageStatus
}

// SandboxImageBuilder builds the project's sandbox Docker image on demand.
type SandboxImageBuilder interface {
	BuildSandboxImage(ctx context.Context) (SandboxImageStatus, error)
}

// DefaultSandboxManager inspects and builds the configured sandbox image from .devcontainer/Dockerfile.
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
	canBuild := m.hasDockerfile() && img != ""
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

// BuildSandboxImage builds the sandbox image from DevcontainerDir/Dockerfile and returns its updated status.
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
	if !m.hasDockerfile() {
		return SandboxImageStatus{
			Configured: true,
			Image:      img,
			Ready:      false,
			Reason:     fmt.Sprintf("Dockerfile not found in %s", m.DevcontainerDir),
		}, fmt.Errorf("Dockerfile not found in %s", m.DevcontainerDir)
	}

	buildFn := m.Builder
	if buildFn == nil {
		buildFn = toolchain.BuildSandboxImage
	}
	var outBuf bytes.Buffer
	if err := buildFn(ctx, m.DevcontainerDir, img, &outBuf, &outBuf); err != nil {
		return m.CheckSandboxImage(ctx), fmt.Errorf("build sandbox image %s: %w", img, err)
	}
	return m.CheckSandboxImage(ctx), nil
}

func (m *DefaultSandboxManager) hasDockerfile() bool {
	if strings.TrimSpace(m.DevcontainerDir) == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(m.DevcontainerDir, "Dockerfile"))
	return err == nil && !info.IsDir()
}

func (s *Server) currentSandboxImageStatus(ctx context.Context) *SandboxImageStatus {
	if s.sandboxChecker != nil {
		st := s.sandboxChecker.CheckSandboxImage(ctx)
		if s.sandboxBuilder == nil {
			st.CanBuild = false
		}
		return &st
	}
	if s.cfg == nil {
		return nil
	}
	img := strings.TrimSpace(s.cfg.Sandbox.Image)
	if img == "" {
		return &SandboxImageStatus{
			Configured: false,
			Ready:      false,
			Reason:     "no sandbox image configured (set sandbox.image in factory.yaml)",
			CanBuild:   false,
		}
	}
	return &SandboxImageStatus{
		Configured: true,
		Image:      img,
		Ready:      true,
		CanBuild:   s.sandboxBuilder != nil,
	}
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
	defer s.sandboxBuilding.Store(false)

	buildCtx, cancel := context.WithTimeout(r.Context(), sandboxBuildTimeout)
	defer cancel()

	status, err := s.sandboxBuilder.BuildSandboxImage(buildCtx)
	if err != nil {
		s.logger.Error("sandbox image build failed", "actor_id", p.ActorID, "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, status)
}
