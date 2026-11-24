package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/Ali4mini/software-factory/internal/config"
)

type fakeSandboxInspector struct {
	ready atomic.Bool
}

func (f *fakeSandboxInspector) ImageExists(_ context.Context, _ string) (bool, error) {
	return f.ready.Load(), nil
}

func (f *fakeSandboxInspector) ProbeBinary(_ context.Context, _, _ string) (string, error) {
	return "1.0.0", nil
}

func TestSandboxStatusAndBuildEndpoints(t *testing.T) {
	devDir := filepath.Join(t.TempDir(), ".devcontainer")
	if err := os.MkdirAll(devDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(devDir, "Dockerfile"), []byte("FROM debian:bookworm-slim\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	insp := &fakeSandboxInspector{}
	cfg := &config.Config{
		APIVersion: "v1",
		Project:    config.ProjectConfig{Name: "komak", Repo: "acme/komak"},
		Sandbox: config.SandboxConfig{
			DevcontainerDir: ".devcontainer",
			Image:           "factory-komak-sandbox:latest",
		},
	}

	buildCalls := 0
	mgr := &DefaultSandboxManager{
		Config:          cfg,
		DevcontainerDir: devDir,
		Inspector:       insp,
		Builder: func(_ context.Context, _, _ string, _, _ io.Writer) error {
			buildCalls++
			insp.ready.Store(true)
			return nil
		},
	}

	srv := NewServer(ServerDeps{
		Config:         cfg,
		SandboxChecker: mgr,
		SandboxBuilder: mgr,
		Operators: map[string]Operator{
			"op-tok":     {ActorID: "alireza", Role: RoleOperator},
			"hermes-tok": {ActorID: "hermes:komak", Role: RoleHermes},
		},
	})

	// 1. GET /api/v1/sandbox/status before build -> ready=false, can_build=true
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sandbox/status", nil)
	req.Header.Set("Authorization", "Bearer op-tok")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/sandbox/status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var st SandboxImageStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Configured || st.Ready || !st.CanBuild || st.Image != "factory-komak-sandbox:latest" {
		t.Fatalf("unexpected pre-build sandbox status: %+v", st)
	}

	// 2. GET /api/v1/config exposes sandbox_image
	req = httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	req.Header.Set("Authorization", "Bearer op-tok")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/config = %d", rec.Code)
	}
	var cfgResp ConfigResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatal(err)
	}
	if cfgResp.SandboxImage == nil || cfgResp.SandboxImage.Ready {
		t.Fatalf("expected unready sandbox_image in /api/v1/config, got %+v", cfgResp.SandboxImage)
	}

	// 3. POST /api/v1/sandbox/build rejects non-operator (hermes) with 403
	req = httptest.NewRequest(http.MethodPost, "/api/v1/sandbox/build", nil)
	req.Header.Set("Authorization", "Bearer hermes-tok")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for hermes build attempt, got %d", rec.Code)
	}

	// 4. POST /api/v1/sandbox/build succeeds for operator and flips ready=true
	req = httptest.NewRequest(http.MethodPost, "/api/v1/sandbox/build", nil)
	req.Header.Set("Authorization", "Bearer op-tok")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/sandbox/build = %d, body=%s", rec.Code, rec.Body.String())
	}
	if buildCalls != 1 {
		t.Fatalf("expected 1 build call, got %d", buildCalls)
	}
	var built SandboxImageStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &built); err != nil {
		t.Fatal(err)
	}
	if !built.Ready {
		t.Fatalf("expected ready=true after build, got %+v", built)
	}
}
