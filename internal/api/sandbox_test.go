package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/store"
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

type noopPlugins struct{}

func (noopPlugins) Call(context.Context, string, string, any, any) error { return nil }
func (noopPlugins) Health(context.Context) map[string]pluginhost.HealthStatus {
	return map[string]pluginhost.HealthStatus{}
}

func TestSandboxStatusAndAsyncBuildEndpoints(t *testing.T) {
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

	var buildCalls atomic.Int32
	buildDone := make(chan struct{})
	mgr := &DefaultSandboxManager{
		Config:          cfg,
		DevcontainerDir: devDir,
		Inspector:       insp,
		Builder: func(_ context.Context, _, _ string, _, _ io.Writer) error {
			buildCalls.Add(1)
			insp.ready.Store(true)
			close(buildDone)
			return nil
		},
	}

	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	srv := NewServer(ServerDeps{
		Config:         cfg,
		Store:          st,
		Plugins:        noopPlugins{},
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
	var sbStatus SandboxImageStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &sbStatus); err != nil {
		t.Fatal(err)
	}
	if !sbStatus.Configured || sbStatus.Ready || !sbStatus.CanBuild || sbStatus.Image != "factory-komak-sandbox:latest" {
		t.Fatalf("unexpected pre-build sandbox status: %+v", sbStatus)
	}

	// 2. POST /api/v1/submit is guarded when sandbox image is not built -> 409 Conflict
	submitReq := httptest.NewRequest(http.MethodPost, "/api/v1/submit", bytes.NewBufferString(`{"title":"test","body":"hi"}`))
	submitReq.Header.Set("Authorization", "Bearer op-tok")
	submitRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(submitRec, submitReq)
	if submitRec.Code != http.StatusConflict || !strings.Contains(submitRec.Body.String(), "sandbox image not built") {
		t.Fatalf("expected 409 sandbox image not built on submit, got %d: %s", submitRec.Code, submitRec.Body.String())
	}

	// 3. POST /api/v1/sandbox/build rejects non-operator (hermes) with 403
	req = httptest.NewRequest(http.MethodPost, "/api/v1/sandbox/build", nil)
	req.Header.Set("Authorization", "Bearer hermes-tok")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for hermes build attempt, got %d", rec.Code)
	}

	// 4. POST /api/v1/sandbox/build returns 202 Accepted and completes asynchronously
	req = httptest.NewRequest(http.MethodPost, "/api/v1/sandbox/build", nil)
	req.Header.Set("Authorization", "Bearer op-tok")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/v1/sandbox/build = %d, want 202, body=%s", rec.Code, rec.Body.String())
	}

	select {
	case <-buildDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for async sandbox build")
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		req = httptest.NewRequest(http.MethodGet, "/api/v1/sandbox/status", nil)
		req.Header.Set("Authorization", "Bearer op-tok")
		rec = httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		var polled SandboxImageStatus
		if err := json.Unmarshal(rec.Body.Bytes(), &polled); err != nil {
			t.Fatal(err)
		}
		if polled.Ready && !polled.Building {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for ready=true, last=%+v", polled)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if buildCalls.Load() != 1 {
		t.Fatalf("expected 1 build call, got %d", buildCalls.Load())
	}
}

func TestSandboxBuildFailureRetainsBoundedTailAndBuildsFromToolchainsConfig(t *testing.T) {
	insp := &fakeSandboxInspector{}
	cfg := &config.Config{
		APIVersion: "v1",
		Project:    config.ProjectConfig{Name: "komak", Repo: "acme/komak"},
		Sandbox: config.SandboxConfig{
			DevcontainerDir: ".devcontainer",
			Image:           "factory-komak-sandbox:latest",
			Toolchains:      []string{"python@3.12"},
			ExtraPackages:   []string{"jq"},
		},
		Verify: config.VerifyConfig{Test: "pytest", Lint: "ruff check ."},
	}

	var generatedDF string
	mgr := &DefaultSandboxManager{
		Config:          cfg,
		DevcontainerDir: filepath.Join(t.TempDir(), "nonexistent"),
		Inspector:       insp,
		Builder: func(_ context.Context, dockerfileDir, _ string, stdout, stderr io.Writer) error {
			raw, err := os.ReadFile(filepath.Join(dockerfileDir, "Dockerfile"))
			if err != nil {
				return err
			}
			generatedDF = string(raw)
			_, _ = io.WriteString(stdout, strings.Repeat("x", maxBuildOutputTail*2))
			_, _ = io.WriteString(stderr, "FATAL: apt-get failed on pkg-foo\n")
			return errors.New("exit status 1")
		},
	}

	if st := mgr.CheckSandboxImage(context.Background()); !st.CanBuild {
		t.Fatalf("expected CanBuild=true when sandbox.toolchains is configured, got %+v", st)
	}

	_, err := mgr.BuildSandboxImage(context.Background())
	if err == nil {
		t.Fatal("expected build error")
	}
	if !strings.Contains(err.Error(), "FATAL: apt-get failed on pkg-foo") {
		t.Fatalf("expected build error to include stderr tail, got: %v", err)
	}
	if len(err.Error()) > maxBuildOutputTail+512 {
		t.Fatalf("expected bounded error length, got %d bytes", len(err.Error()))
	}
	if !strings.Contains(generatedDF, "FROM python:3.12-slim-bookworm") || !strings.Contains(generatedDF, "jq") {
		t.Fatalf("expected generated Dockerfile from sandbox.toolchains + extra_packages, got:\n%s", generatedDF)
	}
}
