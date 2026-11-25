package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"text/template"
	"time"

	"github.com/Ali4mini/software-factory/internal/api"
	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/llmproxy"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/store"
	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"gopkg.in/yaml.v3"
)

func TestCLI_VersionAndSubmitFlags(t *testing.T) {
	// 1. factory version
	{
		var out, errBuf bytes.Buffer
		code := runCLI([]string{"version"}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("version exited %d, stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(out.String(), Version) {
			t.Fatalf("expected version output to contain %q, got %q", Version, out.String())
		}
	}

	// 2. factory submit with flags against mock API server
	var (
		gotAuth string
		gotReq  api.SubmitRequest
	)
	mockAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/submit":
			gotAuth = r.Header.Get("Authorization")
			if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(api.SubmitResponse{
				RunID:       "run-abc123",
				IssueNumber: 17,
				IssueURL:    "https://github.com/acme/demo/issues/17",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/runs":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(api.ListRunsResponse{
				Runs: []store.Run{
					{
						ID:          "run-abc123",
						IssueNumber: 17,
						IssueTitle:  "Fix login",
						Status:      "queued",
						CurrentStep: "spec",
						RiskLevel:   "low",
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/runs/run-abc123":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(api.RunDetailResponse{
				Run: store.Run{
					ID:          "run-abc123",
					IssueNumber: 17,
					IssueTitle:  "Fix login",
					IssueURL:    "https://github.com/acme/demo/issues/17",
					Status:      "running",
					CurrentStep: "build",
					RiskLevel:   "low",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockAPI.Close()

	{
		var out, errBuf bytes.Buffer
		code := runCLI([]string{
			"submit",
			"--api", mockAPI.URL,
			"--token", "op-secret",
			"--title", "Fix login",
			"--body", "Details here",
			"--labels", "bug,urgent",
		}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("submit exited %d, stderr=%s", code, errBuf.String())
		}
		if gotAuth != "Bearer op-secret" {
			t.Fatalf("expected Bearer op-secret, got %q", gotAuth)
		}
		if gotReq.Title != "Fix login" || gotReq.Body != "Details here" || len(gotReq.Labels) != 2 {
			t.Fatalf("unexpected submit payload: %+v", gotReq)
		}
		if !strings.Contains(out.String(), "run-abc123") || !strings.Contains(out.String(), "https://github.com/acme/demo/issues/17") {
			t.Fatalf("expected run ID and issue URL in output, got %q", out.String())
		}
	}

	// 3. factory submit using FACTORY_API_URL and FACTORY_TOKEN env vars
	{
		t.Setenv("FACTORY_API_URL", mockAPI.URL)
		t.Setenv("FACTORY_TOKEN", "env-token")
		var out, errBuf bytes.Buffer
		code := runCLI([]string{"submit", "--title", "From env"}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("env submit exited %d, stderr=%s", code, errBuf.String())
		}
		if gotAuth != "Bearer env-token" {
			t.Fatalf("expected Bearer env-token, got %q", gotAuth)
		}
	}

	// 4. factory submit without --title fails cleanly
	{
		var out, errBuf bytes.Buffer
		code := runCLI([]string{"submit", "--api", mockAPI.URL}, &out, &errBuf)
		if code == 0 {
			t.Fatalf("expected non-zero exit when --title is missing")
		}
	}

	// 5. factory status (list and detail)
	{
		var out, errBuf bytes.Buffer
		code := runCLI([]string{"status", "--api", mockAPI.URL}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("status list exited %d, stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "run-abc123") || !strings.Contains(out.String(), "Fix login") {
			t.Fatalf("unexpected status list output: %q", out.String())
		}
	}
	{
		var out, errBuf bytes.Buffer
		code := runCLI([]string{"status", "--api", mockAPI.URL, "run-abc123"}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("status detail exited %d, stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "run-abc123") || !strings.Contains(out.String(), "build") {
			t.Fatalf("unexpected status detail output: %q", out.String())
		}
	}
	{
		var out, errBuf bytes.Buffer
		code := runCLI([]string{"status", "--api", mockAPI.URL, "--json", "run-abc123"}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("status --json exited %d, stderr=%s", code, errBuf.String())
		}
		var detail api.RunDetailResponse
		if err := json.Unmarshal(out.Bytes(), &detail); err != nil {
			t.Fatalf("decode status --json output: %v", err)
		}
		if detail.Run.ID != "run-abc123" || detail.Run.CurrentStep != "build" {
			t.Fatalf("unexpected json detail: %+v", detail)
		}
	}

	// 6. factory serve without --config fails cleanly
	{
		t.Setenv("FACTORY_CONFIG", "")
		var out, errBuf bytes.Buffer
		code := runCLI([]string{"serve"}, &out, &errBuf)
		if code == 0 {
			t.Fatalf("expected non-zero exit when serve --config is missing")
		}
	}
}

type fakePollCaller struct {
	mu       sync.Mutex
	requests []githubPollParams
	results  []githubPollResult
}

func (f *fakePollCaller) Call(_ context.Context, _ string, method string, params, out any) error {
	if method != pluginhost.MethodSourcePoll {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := params.(githubPollParams); ok {
		f.requests = append(f.requests, p)
	}
	if len(f.results) == 0 {
		return nil
	}
	res := f.results[0]
	f.results = f.results[1:]
	raw, _ := json.Marshal(res)
	return json.Unmarshal(raw, out)
}

type fakeResumer struct {
	mu      sync.Mutex
	resumed []struct {
		runID  string
		answer string
		actor  string
	}
}

func (f *fakeResumer) ResumeWaitingHuman(_ context.Context, runID, answer, actorID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resumed = append(f.resumed, struct {
		runID  string
		answer string
		actor  string
	}{runID: runID, answer: answer, actor: actorID})
	return nil
}

type fakeEnqueuer struct {
	mu  sync.Mutex
	ids []string
}

func (f *fakeEnqueuer) Enqueue(_ context.Context, runID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ids = append(f.ids, runID)
	return nil
}

func TestPoller_ETagPersistenceIdempotencyAndHumanReply(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	cfg := &config.Config{
		APIVersion: "v1",
		Project: config.ProjectConfig{
			Name:         "demo",
			Repo:         "acme/demo",
			BranchPrefix: "factory/",
			TriggerLabel: "factory",
			WaitingLabel: "factory:waiting-human",
		},
	}

	caller := &fakePollCaller{
		results: []githubPollResult{
			{
				ETag:   `"etag-1"`,
				Cursor: "2026-11-22T01:00:00Z",
				Events: []githubSourceEvent{
					{
						Type:        "issue_labeled",
						IssueNumber: 10,
						Title:       "Implement cache",
						Body:        "Add LRU cache",
						URL:         "https://github.com/acme/demo/issues/10",
						Labels:      []string{"factory"},
						Author:      "alireza",
					},
				},
			},
			{
				ETag:   `"etag-2"`,
				Cursor: "2026-11-22T02:00:00Z",
				Events: []githubSourceEvent{
					{
						Type:        "issue_labeled",
						IssueNumber: 10, // duplicate issue: must be ignored idempotently
						Title:       "Implement cache",
					},
					{
						Type:        "human_reply",
						IssueNumber: 10,
						Body:        "Use 128 MB max cache size.",
						Author:      "alireza",
						CommentID:   501,
					},
				},
			},
		},
	}
	resumer := &fakeResumer{}
	enq := &fakeEnqueuer{}

	poller := &githubPoller{
		cfg:          cfg,
		store:        st,
		plugins:      caller,
		resumer:      resumer,
		scheduler:    enq,
		githubPlugin: "github",
	}

	ctx := context.Background()
	if err := poller.pollOnce(ctx); err != nil {
		t.Fatalf("first pollOnce: %v", err)
	}

	run, err := st.GetRunByIssue(ctx, 10)
	if err != nil {
		t.Fatalf("expected run for issue 10: %v", err)
	}
	if len(enq.ids) != 1 || enq.ids[0] != run.ID {
		t.Fatalf("expected run %s enqueued, got %v", run.ID, enq.ids)
	}

	// Put run in waiting_human state before second poll.
	run.Status = "waiting_human"
	if err := st.UpdateRun(ctx, *run); err != nil {
		t.Fatalf("update run to waiting_human: %v", err)
	}

	if err := poller.pollOnce(ctx); err != nil {
		t.Fatalf("second pollOnce: %v", err)
	}

	if len(caller.requests) != 2 {
		t.Fatalf("expected 2 poll requests, got %d", len(caller.requests))
	}
	if caller.requests[1].ETag != `"etag-1"` || caller.requests[1].Cursor != "2026-11-22T01:00:00Z" {
		t.Fatalf("expected persisted ETag/cursor on 2nd poll, got %+v", caller.requests[1])
	}
	if len(caller.requests[1].Config.WaitingIssues) != 1 || caller.requests[1].Config.WaitingIssues[0] != 10 {
		t.Fatalf("expected waiting issue 10 in 2nd poll config, got %+v", caller.requests[1].Config.WaitingIssues)
	}
	if len(resumer.resumed) != 1 || resumer.resumed[0].runID != run.ID || resumer.resumed[0].answer != "Use 128 MB max cache size." {
		t.Fatalf("expected ResumeWaitingHuman called, got %+v", resumer.resumed)
	}

	ps, err := st.GetPollState(ctx, "github")
	if err != nil {
		t.Fatalf("get saved poll state: %v", err)
	}
	if ps.ETag != `"etag-2"` || ps.LastCursor != "2026-11-22T02:00:00Z" {
		t.Fatalf("unexpected persisted poll state: %+v", ps)
	}
}

func TestDeployComposeTemplateRendersValidYAML(t *testing.T) {
	tmplPath := filepath.Join("..", "..", "deploy", "docker-compose.tmpl.yml")
	raw, err := os.ReadFile(tmplPath)
	if err != nil {
		t.Fatalf("read compose template: %v", err)
	}
	tmpl, err := template.New("compose").Parse(string(raw))
	if err != nil {
		t.Fatalf("parse compose template: %v", err)
	}

	for _, tc := range []struct {
		name     string
		data     map[string]any
		wantPort string
	}{
		{
			name: "without oauth mount",
			data: map[string]any{
				"ProjectName": "demo-app",
			},
			wantPort: "8080",
		},
		{
			name: "with oauth mount",
			data: map[string]any{
				"ProjectName":     "demo-app",
				"Image":           "ghcr.io/ali4mini/software-factory:v0.1.0",
				"OAuthMountPath":  "/home/operator/.claude",
				"CoreCPULimit":    "1.5",
				"CoreMemoryLimit": "2g",
			},
			wantPort: "8080",
		},
		{
			name: "with custom core port",
			data: map[string]any{
				"ProjectName": "demo-app",
				"CorePort":    8888,
			},
			wantPort: "8888",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := tmpl.Execute(&buf, tc.data); err != nil {
				t.Fatalf("execute template: %v", err)
			}
			var parsed map[string]any
			if err := yaml.Unmarshal(buf.Bytes(), &parsed); err != nil {
				t.Fatalf("rendered yaml invalid: %v\n---\n%s", err, buf.String())
			}
			if parsed["name"] != "factory-demo-app" {
				t.Fatalf("expected compose project name factory-demo-app, got %v", parsed["name"])
			}
			services, ok := parsed["services"].(map[string]any)
			if !ok || services["core"] == nil {
				t.Fatalf("expected services.core in rendered compose YAML")
			}
			assertComposeCorePortWiring(t, tmplPath, buf.Bytes(), tc.wantPort)
		})
	}
}

func TestServeLifecycle_ReturnsBindErrorDeterministically(t *testing.T) {
	// Occupy an ephemeral localhost port so httpSrv.ListenAndServe fails with bind error.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen occupied port: %v", err)
	}
	defer ln.Close()
	occupiedAddr := ln.Addr().String()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Run repeatedly to catch any non-deterministic select race between httpErrCh and runCtx.Done().
	for i := 0; i < 30; i++ {
		var schedStopped, pollerStopped atomic.Bool
		httpSrv := &http.Server{
			Addr:              occupiedAddr,
			Handler:           http.NewServeMux(),
			ReadHeaderTimeout: time.Second,
		}

		err := serveLifecycle(
			context.Background(),
			httpSrv,
			func(ctx context.Context) error {
				<-ctx.Done()
				schedStopped.Store(true)
				return nil
			},
			func(ctx context.Context) {
				<-ctx.Done()
				pollerStopped.Store(true)
			},
			logger,
		)
		if err == nil {
			t.Fatalf("iteration %d: expected bind error from serveLifecycle, got nil", i)
		}
		if !strings.Contains(err.Error(), "http server:") {
			t.Fatalf("iteration %d: expected wrapped http server error, got %v", i, err)
		}
		if !schedStopped.Load() || !pollerStopped.Load() {
			t.Fatalf("iteration %d: expected scheduler and poller to stop cleanly", i)
		}
	}
}

func TestServeLifecycle_GracefulShutdownReturnsNil(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())

	httpSrv := &http.Server{
		Addr:              "127.0.0.1:0",
		Handler:           http.NewServeMux(),
		ReadHeaderTimeout: time.Second,
	}

	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()

	err := serveLifecycle(
		ctx,
		httpSrv,
		func(ctx context.Context) error {
			<-ctx.Done()
			return nil
		},
		func(ctx context.Context) {
			<-ctx.Done()
		},
		logger,
	)
	if err != nil {
		t.Fatalf("expected nil on graceful shutdown, got %v", err)
	}
}

func TestRunServe_FailsClosedOnInvalidLockfile(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "factory.yaml")
	if err := os.WriteFile(cfgPath, []byte(`api_version: v1
project:
  name: demo
  repo: acme/demo
verify:
  test: "true"
  lint: "true"
crew:
  planner:
    tiers:
      - model: claude-sonnet-4-6
  coder:
    tiers:
      - model: claude-sonnet-4-6
  reviewer:
    tiers:
      - model: claude-sonnet-4-6
`), 0o644); err != nil {
		t.Fatalf("write factory.yaml: %v", err)
	}

	lockPath := filepath.Join(dir, "factory.lock")
	if err := os.WriteFile(lockPath, []byte("api_version: invalid_lockfile\nnot: [valid"), 0o644); err != nil {
		t.Fatalf("write factory.lock: %v", err)
	}

	var stderr bytes.Buffer
	err := runServe([]string{"--config", cfgPath, "--state-dir", filepath.Join(dir, "state")}, &stderr)
	if err == nil {
		t.Fatal("expected runServe to fail closed when factory.lock is invalid, got nil")
	}
	if !strings.Contains(err.Error(), "lockfile") {
		t.Fatalf("expected lockfile error, got %v", err)
	}
}

type fakeMainPluginDocker struct {
	mu           sync.Mutex
	createdCtrCf []*container.Config
	createdHost  []*container.HostConfig
}

func (f *fakeMainPluginDocker) ContainerCreate(_ context.Context, cfg *container.Config, hostCfg *container.HostConfig, _ *network.NetworkingConfig, _ *ocispec.Platform, _ string) (container.CreateResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createdCtrCf = append(f.createdCtrCf, cfg)
	f.createdHost = append(f.createdHost, hostCfg)
	return container.CreateResponse{ID: "ctr-ext-1"}, nil
}

func (f *fakeMainPluginDocker) ContainerAttach(context.Context, string, container.AttachOptions) (types.HijackedResponse, error) {
	c1, c2 := net.Pipe()
	_ = c2.Close()
	return types.HijackedResponse{
		Conn:   c1,
		Reader: bufio.NewReader(c1),
	}, nil
}
func (f *fakeMainPluginDocker) ContainerStart(context.Context, string, container.StartOptions) error {
	return nil
}
func (f *fakeMainPluginDocker) ContainerRemove(context.Context, string, container.RemoveOptions) error {
	return nil
}
func (f *fakeMainPluginDocker) ContainerInspect(context.Context, string) (container.InspectResponse, error) {
	return container.InspectResponse{}, nil
}
func (f *fakeMainPluginDocker) ContainerLogs(context.Context, string, container.LogsOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}

func TestRegisterLockedPlugins_EnforcesGrantedSecretsAndEgressNetwork(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	lf := &config.Lockfile{
		APIVersion:  "v1",
		CoreVersion: "0.1.0",
		Plugins: []config.LockedPlugin{
			{
				Name:           "ext-tool",
				Source:         "https://example.com/ext-tool.git",
				Version:        "1.0.0",
				Commit:         strings.Repeat("b", 40),
				ImageDigest:    digest,
				ManifestSHA256: "sha256:" + strings.Repeat("c", 64),
				API:            "^1",
				GrantedPermissions: config.GrantedPermissions{
					Secrets: []string{"EXT_API_KEY"},
					Network: []string{"api.example.com"},
				},
			},
		},
	}

	envMap := map[string]string{
		"EXT_API_KEY":               "secret-ext-value",
		"UNGRANTED_ANTHROPIC_TOKEN": "should-never-pass",
		"UNGRANTED_SECRET_TOKEN":    "should-never-pass",
	}
	lookupEnv := func(k string) (string, bool) {
		v, ok := envMap[k]
		return v, ok
	}

	fakeDocker := &fakeMainPluginDocker{}
	host := pluginhost.NewHost()
	host.SetDockerClient(fakeDocker)

	if err := registerLockedPlugins(host, lf, t.TempDir(), lookupEnv, "factory-egress-net"); err != nil {
		t.Fatalf("registerLockedPlugins() error = %v", err)
	}

	// Verify plugin is registered and ContainerTransport validates granted secrets + egress network.
	info := host.ListPlugins()
	if len(info) != 1 || info[0].Name != "ext-tool" || info[0].Builtin {
		t.Fatalf("unexpected plugin list after registerLockedPlugins: %+v", info)
	}

	// Starting host invokes ContainerCreate on fakeDocker (fails on ContainerAttach hijack, which is expected cleanly with empty HijackedResponse; inspect created container config!).
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_ = host.Start(ctx)

	fakeDocker.mu.Lock()
	defer fakeDocker.mu.Unlock()
	if len(fakeDocker.createdCtrCf) != 1 {
		t.Fatalf("expected 1 ContainerCreate call, got %d", len(fakeDocker.createdCtrCf))
	}
	ctrEnv := fakeDocker.createdCtrCf[0].Env
	joined := strings.Join(ctrEnv, "\n")
	if !strings.Contains(joined, "EXT_API_KEY=secret-ext-value") {
		t.Fatalf("expected granted secret in container env, got %v", ctrEnv)
	}
	if strings.Contains(joined, "UNGRANTED_ANTHROPIC_TOKEN") || strings.Contains(joined, "UNGRANTED_SECRET_TOKEN") {
		t.Fatalf("ungranted host secret leaked into external plugin container env: %v", ctrEnv)
	}
	if string(fakeDocker.createdHost[0].NetworkMode) != "factory-egress-net" {
		t.Fatalf("NetworkMode = %q, want factory-egress-net", fakeDocker.createdHost[0].NetworkMode)
	}

	// Missing granted secret must fail closed.
	hostMissing := pluginhost.NewHost()
	hostMissing.SetDockerClient(&fakeMainPluginDocker{})
	if err := registerLockedPlugins(hostMissing, lf, t.TempDir(), func(string) (string, bool) { return "", false }, "factory-egress-net"); err == nil {
		t.Fatal("expected error when granted secret is missing from host env")
	}
}

func TestSetupLLMProxy_ConditionalAndShutdown(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. Disabled when no provider keys and no listen override are configured.
	p, urlStr, loop, err := setupLLMProxy(func(string) string { return "" }, logger)
	if err != nil {
		t.Fatalf("setupLLMProxy(disabled) unexpected error: %v", err)
	}
	if p != nil || urlStr != "" || loop != nil {
		t.Fatalf("expected nil proxy when unconfigured, got p=%v url=%q loop=%v", p, urlStr, loop != nil)
	}

	// 2. Enabled when any provider key or FACTORY_LLM_PROXY_LISTEN is set; respects advertise URL override and shuts down cleanly.
	env := map[string]string{
		"OPENAI_API_KEY":             "sk-test-openai",
		"ANTHROPIC_API_KEY":          "sk-test-anthropic",
		"FACTORY_LLM_PROXY_LISTEN":   "127.0.0.1:0",
	}
	p, urlStr, loop, err = setupLLMProxy(func(k string) string { return env[k] }, logger)
	if err != nil {
		t.Fatalf("setupLLMProxy(enabled) error: %v", err)
	}
	if p == nil || !strings.HasPrefix(urlStr, "http://127.0.0.1:") || loop == nil {
		t.Fatalf("expected active proxy, got p=%v url=%q loop=%v", p, urlStr, loop != nil)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		loop(runCtx)
		close(done)
	}()

	tok, revoke := p.IssueRunToken("run-proxy-smoke", llmproxy.Budget{})
	defer revoke()

	// Wait briefly until proxy accepts connections and returns 403 for unknown provider with valid auth or 401 without token.
	req, _ := http.NewRequest(http.MethodGet, urlStr+"/unknown/path", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	var resp *http.Response
	for i := 0; i < 20; i++ {
		resp, err = http.DefaultClient.Do(req)
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		cancel()
		<-done
		t.Fatalf("proxy request failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		cancel()
		<-done
		t.Fatalf("expected 403 for unconfigured provider path on proxy, got %d", resp.StatusCode)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("expected llmproxy loop to shut down cleanly after context cancellation")
	}

	// 3. Advertise URL override takes precedence over listener URL.
	env["FACTORY_LLM_PROXY_ADVERTISE_URL"] = "http://host.docker.internal:8082/"
	p2, urlStr2, loop2, err := setupLLMProxy(func(k string) string { return env[k] }, logger)
	if err != nil {
		t.Fatalf("setupLLMProxy(advertise) error: %v", err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	go func() {
		loop2(ctx2)
		close(done2)
	}()
	cancel2()
	<-done2
	if p2 == nil || urlStr2 != "http://host.docker.internal:8082" {
		t.Fatalf("expected advertise URL http://host.docker.internal:8082, got %q", urlStr2)
	}
}

func TestResolveToolBinaryPath(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "factory-tool")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write factory-tool: %v", err)
	}
	if got := resolveToolBinaryPath(dir, ""); got != bin {
		t.Fatalf("resolveToolBinaryPath(dir, \"\") = %q, want %q", got, bin)
	}
	if got := resolveToolBinaryPath(dir, "/custom/factory-tool"); got != "/custom/factory-tool" {
		t.Fatalf("resolveToolBinaryPath(dir, override) = %q, want /custom/factory-tool", got)
	}
}

func TestRunServe_FailsLoudlyWhenGitSigningKeyMissing(t *testing.T) {
	t.Setenv("FACTORY_GIT_SIGNING_KEY", "")
	t.Setenv("CUSTOM_MISSING_SIGNING_KEY", "")

	cfgPath := filepath.Join(t.TempDir(), "factory.yaml")
	cfgYAML := `
api_version: v1
project:
  name: signing-test
  repo: owner/signing-test
git:
  signing:
    enabled: true
    method: ssh
    key_env: CUSTOM_MISSING_SIGNING_KEY
verify:
  test: "go test ./..."
  lint: "go vet ./..."
crew:
  planner:
    tiers:
      - { model: claude-sonnet-4-6 }
  coder:
    tiers:
      - { model: claude-sonnet-4-6 }
  reviewer:
    tiers:
      - { model: claude-sonnet-4-6 }
`
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	var stderr bytes.Buffer
	err := runServe([]string{"--config", cfgPath, "--state-dir", t.TempDir()}, &stderr)
	if err == nil {
		t.Fatalf("expected runServe to fail loudly when git.signing.enabled=true and key missing")
	}
	if !strings.Contains(err.Error(), "git commit signing preflight failed") || !strings.Contains(err.Error(), "CUSTOM_MISSING_SIGNING_KEY") {
		t.Fatalf("unexpected error: %v", err)
	}
}



