package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/preemption"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/statemachine"
	"github.com/Ali4mini/software-factory/internal/store"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/pkg/stdcopy"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

type testSystemProbe struct {
	mu         sync.Mutex
	loadRatio  float64
	freeMemMB  int64
	ciProcess  string
	ciActive   bool
	lockFile   string
	lockExists bool
}

func newHealthyTestProbe() *testSystemProbe {
	return &testSystemProbe{
		loadRatio: 0.20,
		freeMemMB: 4096,
	}
}

func (p *testSystemProbe) LoadAvgRatio() (float64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.loadRatio, nil
}

func (p *testSystemProbe) FreeMemMB() (int64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.freeMemMB, nil
}

func (p *testSystemProbe) ActiveCIProcess(patterns []string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.ciActive {
		return "", false
	}
	for _, pat := range patterns {
		if pat != "" && strings.Contains(p.ciProcess, pat) {
			return p.ciProcess, true
		}
	}
	return "", false
}

func (p *testSystemProbe) AnyLockFileExists(paths []string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.lockExists {
		return "", false
	}
	for _, candidate := range paths {
		if candidate != "" && candidate == p.lockFile {
			return p.lockFile, true
		}
	}
	return "", false
}

func (p *testSystemProbe) set(fn func(*testSystemProbe)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn(p)
}

type preemptionFakeDocker struct {
	mu sync.Mutex

	nextID         int
	created        []string
	removed        []containerRemoveRecord
	listCalls      []container.ListOptions
	listContainers []container.Summary

	onWait func(ctx context.Context, callNum int, containerID string, binds []string) (exitCode int64, stdout string, err error)

	bindsByID   map[string][]string
	stdoutByID  map[string]string
	waitCallNum int
}

type containerRemoveRecord struct {
	ID      string
	Options container.RemoveOptions
}

func newPreemptionFakeDocker() *preemptionFakeDocker {
	return &preemptionFakeDocker{
		bindsByID:  make(map[string][]string),
		stdoutByID: make(map[string]string),
	}
}

func (d *preemptionFakeDocker) ContainerCreate(_ context.Context, _ *container.Config, hostCfg *container.HostConfig, _ *network.NetworkingConfig, _ *ocispec.Platform, _ string) (container.CreateResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.nextID++
	id := fmt.Sprintf("ctr-%d", d.nextID)
	d.created = append(d.created, id)
	if hostCfg != nil {
		d.bindsByID[id] = append([]string(nil), hostCfg.Binds...)
	}
	return container.CreateResponse{ID: id}, nil
}

func (d *preemptionFakeDocker) ContainerStart(_ context.Context, _ string, _ container.StartOptions) error {
	return nil
}

func (d *preemptionFakeDocker) ContainerWait(ctx context.Context, containerID string, _ container.WaitCondition) (<-chan container.WaitResponse, <-chan error) {
	statusCh := make(chan container.WaitResponse, 1)
	errCh := make(chan error, 1)

	d.mu.Lock()
	d.waitCallNum++
	callNum := d.waitCallNum
	binds := append([]string(nil), d.bindsByID[containerID]...)
	fn := d.onWait
	d.mu.Unlock()

	go func() {
		if fn == nil {
			statusCh <- container.WaitResponse{StatusCode: 0}
			return
		}
		code, stdout, err := fn(ctx, callNum, containerID, binds)
		d.mu.Lock()
		d.stdoutByID[containerID] = stdout
		d.mu.Unlock()
		if err != nil {
			errCh <- err
			return
		}
		statusCh <- container.WaitResponse{StatusCode: code}
	}()

	return statusCh, errCh
}

func (d *preemptionFakeDocker) ContainerLogs(_ context.Context, containerID string, _ container.LogsOptions) (io.ReadCloser, error) {
	d.mu.Lock()
	stdout := d.stdoutByID[containerID]
	d.mu.Unlock()

	var buf bytes.Buffer
	if stdout != "" {
		w := stdcopy.NewStdWriter(&buf, stdcopy.Stdout)
		_, _ = io.WriteString(w, stdout)
	}
	return io.NopCloser(&buf), nil
}

func (d *preemptionFakeDocker) ContainerRemove(_ context.Context, containerID string, options container.RemoveOptions) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.removed = append(d.removed, containerRemoveRecord{ID: containerID, Options: options})
	return nil
}

func (d *preemptionFakeDocker) ContainerList(_ context.Context, options container.ListOptions) ([]container.Summary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.listCalls = append(d.listCalls, options)
	return append([]container.Summary(nil), d.listContainers...), nil
}

func (d *preemptionFakeDocker) wasRemoved(containerID string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range d.removed {
		if r.ID == containerID && r.Options.Force && r.Options.RemoveVolumes {
			return true
		}
	}
	return false
}

type fakePreemptionPluginCaller struct {
	mu      sync.Mutex
	handler func(pluginName, method string, params map[string]any) (any, error)
}

func (f *fakePreemptionPluginCaller) Call(_ context.Context, pluginName, method string, params, out any) error {
	var paramMap map[string]any
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &paramMap); err != nil {
			return err
		}
	}

	res, err := f.handler(pluginName, method, paramMap)
	if err != nil {
		return err
	}
	if out != nil && res != nil {
		raw, err := json.Marshal(res)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (f *fakePreemptionPluginCaller) EmitHook(_ context.Context, _ string, _ any) error {
	return nil
}

func runGitHelper(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test User",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test User",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func setupPreemptionBareRepo(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	bareDir := filepath.Join(tmp, "remote.git")
	seedDir := filepath.Join(tmp, "seed")

	runGitHelper(t, tmp, "init", "--bare", "--initial-branch=main", bareDir)
	runGitHelper(t, tmp, "clone", bareDir, seedDir)
	if err := os.WriteFile(filepath.Join(seedDir, "README.md"), []byte("# Demo\nclean head\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitHelper(t, seedDir, "add", "README.md")
	runGitHelper(t, seedDir, "commit", "-m", "initial commit")
	runGitHelper(t, seedDir, "push", "-u", "origin", "main")
	return bareDir
}

func hostWorkspaceFromBinds(binds []string) string {
	for _, b := range binds {
		hostPath, containerPath, ok := strings.Cut(b, ":")
		if ok && containerPath == "/workspace" {
			return hostPath
		}
	}
	return ""
}

func TestScheduler_PreemptStopsSandboxRequeuesAndResumesFromCheckpoint(t *testing.T) {
	ctx := context.Background()
	st := openQueueTestStore(t)
	bareRepo := setupPreemptionBareRepo(t)
	workspacesDir := t.TempDir()
	artifactsDir := t.TempDir()

	cfg := &config.Config{
		APIVersion: "v1",
		Project: config.ProjectConfig{
			Name:          "pilot-app",
			Repo:          "acme/pilot-app",
			DefaultBranch: "main",
			BranchPrefix:  "factory/",
			TriggerLabel:  "factory",
			WaitingLabel:  "factory:waiting-human",
			RiskyLabel:    "factory:risky",
		},
		Sandbox: config.SandboxConfig{
			Image:       "golang:1.24",
			CPULimit:    "1.0",
			MemoryLimit: "1g",
			IOWeight:    100,
			WorkDir:     "/workspace",
			StepTimeout: 10 * time.Second,
		},
		Verify: config.VerifyConfig{
			Test: "go test ./...",
		},
		Crew: config.CrewConfig{
			MaxRoundsPerTier: 2,
			Planner: config.RoleConfig{
				Plugin:  "builtin://planner",
				Harness: "claude-code",
				Tiers:   []config.ModelTier{{Model: "claude-sonnet-4-6"}},
			},
			Coder: config.RoleConfig{
				Plugin:  "builtin://coder",
				Harness: "claude-code",
				Tiers:   []config.ModelTier{{Model: "claude-sonnet-4-6"}},
			},
			Reviewer: config.RoleConfig{
				Plugin:  "builtin://reviewer",
				Harness: "claude-code",
				Tiers:   []config.ModelTier{{Model: "claude-sonnet-4-6"}},
			},
			Release: config.RoleConfig{
				Plugin:      "builtin://release",
				AutoMerge:   true,
				MergeMethod: "squash",
			},
		},
		RiskPolicy: config.RiskPolicy{
			MaxFilesChanged: 10,
			MaxLinesChanged: 200,
		},
		Preemption: config.PreemptionConfig{
			Enabled:           true,
			PollInterval:      10 * time.Millisecond,
			MaxLoadAvgRatio:   0.85,
			MinFreeMemMB:      512,
			CIProcessPatterns: []string{"Runner.Worker"},
		},
	}

	buildStarted := make(chan string, 1)
	var dirtyStateVerified atomic.Bool
	var resumedBuildSawCleanTree atomic.Bool

	fakeDocker := newPreemptionFakeDocker()
	fakeDocker.onWait = func(waitCtx context.Context, callNum int, containerID string, binds []string) (int64, string, error) {
		wsDir := hostWorkspaceFromBinds(binds)
		switch callNum {
		case 1:
			// spec step completes cleanly.
			return 0, `{"result":"spec done","usage":{"input_tokens":10,"output_tokens":5}}`, nil
		case 2:
			// First build attempt: write partial dirty edits + untracked junk file, then block until preempted.
			if wsDir != "" {
				_ = os.WriteFile(filepath.Join(wsDir, "README.md"), []byte("# Demo\nPARTIAL DIRTY BUILD EDIT\n"), 0o644)
				_ = os.WriteFile(filepath.Join(wsDir, "partial.tmp"), []byte("incomplete"), 0o644)
			}
			select {
			case buildStarted <- containerID:
			default:
			}
			<-waitCtx.Done()
			return 0, "", waitCtx.Err()
		case 3:
			// Resumed build attempt: verify dirty partial edits from preempted build were cleanly reset.
			if wsDir != "" {
				readme, err := os.ReadFile(filepath.Join(wsDir, "README.md"))
				_, untrackedErr := os.Stat(filepath.Join(wsDir, "partial.tmp"))
				if err == nil && !strings.Contains(string(readme), "PARTIAL DIRTY BUILD EDIT") && os.IsNotExist(untrackedErr) {
					resumedBuildSawCleanTree.Store(true)
				}
				dirtyStateVerified.Store(true)
				// Apply clean final edit and commit so PushBranch publishes a real branch commit.
				_ = os.WriteFile(filepath.Join(wsDir, "README.md"), []byte("# Demo\nclean head\nfinal change\n"), 0o644)
				runGitHelper(t, wsDir, "add", "README.md")
				runGitHelper(t, wsDir, "commit", "-m", "feat: clean implementation")
			}
			return 0, `{"result":"build done","usage":{"input_tokens":20,"output_tokens":10}}`, nil
		case 4:
			// verify step succeeds.
			return 0, "PASS\n", nil
		case 5:
			// review step succeeds.
			return 0, `{"result":"approved","usage":{"input_tokens":15,"output_tokens":5}}`, nil
		default:
			return 0, `{"result":"ok"}`, nil
		}
	}

	sbRunner := sandbox.NewRunner(fakeDocker, cfg.Sandbox, workspacesDir).WithProject(cfg.Project.Name)

	var plannerPrepareCalls atomic.Int32
	var coderPrepareCalls atomic.Int32
	plugins := &fakePreemptionPluginCaller{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			switch pluginName {
			case "planner":
				if params["mode"] == "prepare" {
					plannerPrepareCalls.Add(1)
					return pluginhost.AgentRunResult{Status: "done", Prompt: "plan prompt"}, nil
				}
				return pluginhost.AgentRunResult{
					Status:       "done",
					Summary:      "spec ready",
					SpecMarkdown: "# Spec\nImplement clean change.",
				}, nil
			case "coder":
				if params["mode"] == "prepare" {
					coderPrepareCalls.Add(1)
					return pluginhost.AgentRunResult{Status: "done", Prompt: "code prompt"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "clean build"}, nil
			case "reviewer":
				if params["mode"] == "prepare" {
					return pluginhost.AgentRunResult{Status: "done", Prompt: "review prompt"}, nil
				}
				return pluginhost.AgentRunResult{Status: "done", Summary: "looks good"}, nil
			case "release":
				return pluginhost.AgentRunResult{
					Status:          "done",
					PRTitle:         "Clean change (#101)",
					PRBody:          "Closes #101",
					ShouldAutoMerge: true,
				}, nil
			case "github":
				switch method {
				case statemachine.MethodGitHubOpenPR:
					return statemachine.OpenPRResult{PRNumber: 501, URL: "https://github.com/acme/pilot-app/pull/501"}, nil
				case statemachine.MethodGitHubMergePR:
					return statemachine.MergePRResult{Merged: true, SHA: "abc123"}, nil
				}
			}
			return nil, fmt.Errorf("unexpected plugin call %s.%s", pluginName, method)
		},
	}

	engine := statemachine.NewEngine(statemachine.EngineDeps{
		Config:      cfg,
		Store:       st,
		Sandbox:     sbRunner,
		Plugins:     plugins,
		Harnesses:   harness.NewDefaultRegistry(),
		ArtifactDir: artifactsDir,
		RepoHTTPS:   bareRepo,
	})

	if err := st.CreateRun(ctx, store.Run{
		ID:          "run-preempt-e2e",
		IssueNumber: 101,
		IssueTitle:  "Preempted mid-build then resumed",
		IssueURL:    "https://github.com/acme/pilot-app/issues/101",
		Branch:      "factory/issue-101",
		Status:      "queued",
		CurrentStep: "spec",
	}); err != nil {
		t.Fatalf("CreateRun error = %v", err)
	}

	probe := newHealthyTestProbe()
	monitor := preemption.NewMonitor(cfg.Preemption, probe)

	sched := NewScheduler(st, engine, Config{
		Concurrency:  1,
		PollInterval: 15 * time.Millisecond,
	})
	sched.AttachPreemptionMonitor(monitor)

	schedCtx, schedCancel := context.WithCancel(context.Background())
	schedDone := make(chan error, 1)
	go func() {
		schedDone <- sched.Start(schedCtx)
	}()
	defer func() {
		schedCancel()
		<-schedDone
	}()

	// Wait until spec finishes and build container is running.
	var buildContainerID string
	select {
	case buildContainerID = <-buildStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for build step to start inside sandbox")
	}

	// Simulate CI runner starting on host -> monitor.Watch must immediately preempt active build.
	probe.set(func(p *testSystemProbe) {
		p.ciActive = true
		p.ciProcess = "Runner.Worker"
	})

	// Wait for build container destruction and run status="preempted".
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := st.GetRun(ctx, "run-preempt-e2e")
		if err == nil && r.Status == "preempted" && fakeDocker.wasRemoved(buildContainerID) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if !fakeDocker.wasRemoved(buildContainerID) {
		t.Fatalf("expected preempted build devcontainer %s to be forcefully removed", buildContainerID)
	}
	preemptedRun, err := st.GetRun(ctx, "run-preempt-e2e")
	if err != nil {
		t.Fatalf("GetRun after preemption error = %v", err)
	}
	if preemptedRun.Status != "preempted" {
		t.Fatalf("run status after preemption = %q, want preempted", preemptedRun.Status)
	}
	if preemptedRun.FinishedAt != nil {
		t.Fatal("preempted run must have nil FinishedAt so it can be re-admitted")
	}

	// Workspace should be retained on disk across preemption (with the dirty partial file
	// from the interrupted build), proving resume reuses the workspace and explicitly resets it.
	wsPath := filepath.Join(workspacesDir, "run-preempt-e2e")
	if _, err := os.Stat(filepath.Join(wsPath, "partial.tmp")); err != nil {
		t.Fatalf("expected dirty partial.tmp to exist in retained workspace before resume reset: %v", err)
	}

	// Verify run_preempted event recorded with the CI reason.
	events, err := st.ListEvents(ctx, "run-preempt-e2e", 0)
	if err != nil {
		t.Fatalf("ListEvents error = %v", err)
	}
	var sawPreemptEvent bool
	for _, ev := range events {
		if ev.EventType == "run_preempted" && strings.Contains(ev.PayloadJSON, "Runner.Worker") {
			sawPreemptEvent = true
			break
		}
	}
	if !sawPreemptEvent {
		t.Fatalf("expected run_preempted event with Runner.Worker reason; got events: %+v", events)
	}

	// While CI remains active, run must NOT be re-admitted.
	time.Sleep(60 * time.Millisecond)
	if coderPrepareCalls.Load() != 1 {
		t.Fatalf("expected coder not to re-run while CI active, got %d calls", coderPrepareCalls.Load())
	}

	// Clear CI pressure -> after 3 healthy polls cooldown, monitor re-enables admission and
	// scheduler re-admits run-preempt-e2e from checkpoint, skipping completed spec step.
	probe.set(func(p *testSystemProbe) {
		p.ciActive = false
		p.ciProcess = ""
	})

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := st.GetRun(ctx, "run-preempt-e2e")
		if err == nil && r.Status == "merged" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	finalRun, err := st.GetRun(ctx, "run-preempt-e2e")
	if err != nil {
		t.Fatalf("GetRun final error = %v", err)
	}
	if finalRun.Status != "merged" {
		t.Fatalf("final run status = %q, want merged", finalRun.Status)
	}
	if plannerPrepareCalls.Load() != 1 {
		t.Fatalf("planner called %d times, want 1 (completed spec step MUST be skipped on resume)", plannerPrepareCalls.Load())
	}
	if coderPrepareCalls.Load() != 2 {
		t.Fatalf("coder called %d times, want 2 (initial preempted build + resumed build)", coderPrepareCalls.Load())
	}
	if !dirtyStateVerified.Load() || !resumedBuildSawCleanTree.Load() {
		t.Fatalf("expected resumed build to see clean reset working tree (verified=%v clean=%v)",
			dirtyStateVerified.Load(), resumedBuildSawCleanTree.Load())
	}
	// Terminal completion must remove the workspace directory cleanly.
	if _, err := os.Stat(wsPath); !os.IsNotExist(err) {
		t.Fatalf("expected workspace %s to be cleaned up on terminal merge; stat err=%v", wsPath, err)
	}
}

func TestScheduler_RecoverOnStartupSweepsOrphansAndRequeuesRunning(t *testing.T) {
	ctx := context.Background()
	st := openQueueTestStore(t)

	// Seed lingering containers belonging to this project.
	fakeDocker := newPreemptionFakeDocker()
	fakeDocker.listContainers = []container.Summary{
		{ID: "orphan-ctr-1", Labels: map[string]string{"factory.project": "demo-app", "factory.run": "run-crashed-1"}},
		{ID: "orphan-ctr-2", Labels: map[string]string{"factory.project": "demo-app", "factory.run": "run-crashed-2"}},
	}
	sbRunner := sandbox.NewRunner(fakeDocker, config.SandboxConfig{}, t.TempDir()).WithProject("demo-app")

	// Seed DB rows simulating a hard SIGKILL / host reboot mid-run.
	for _, r := range []store.Run{
		{ID: "run-crashed-1", IssueNumber: 1, IssueTitle: "Crashed during build", IssueURL: "https://example/1", Branch: "factory/1", Status: "running", CurrentStep: "build"},
		{ID: "run-crashed-2", IssueNumber: 2, IssueTitle: "Crashed during verify", IssueURL: "https://example/2", Branch: "factory/2", Status: "running", CurrentStep: "verify"},
		{ID: "run-merged-3", IssueNumber: 3, IssueTitle: "Already merged", IssueURL: "https://example/3", Branch: "factory/3", Status: "merged", CurrentStep: "release"},
		{ID: "run-waiting-4", IssueNumber: 4, IssueTitle: "Waiting human", IssueURL: "https://example/4", Branch: "factory/4", Status: "waiting_human", CurrentStep: "spec"},
	} {
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatalf("CreateRun(%s) error = %v", r.ID, err)
		}
	}

	now := time.Now().UTC()
	if err := st.SaveStep(ctx, store.Step{
		ID:         "step-spec-done",
		RunID:      "run-crashed-1",
		StepName:   "spec",
		TierIndex:  0,
		Round:      1,
		Status:     "completed",
		StartedAt:  now.Add(-2 * time.Minute),
		FinishedAt: &now,
	}); err != nil {
		t.Fatalf("SaveStep spec error = %v", err)
	}
	if err := st.SaveStep(ctx, store.Step{
		ID:        "step-build-stuck",
		RunID:     "run-crashed-1",
		StepName:  "build",
		TierIndex: 0,
		Round:     1,
		Status:    "running",
		StartedAt: now.Add(-1 * time.Minute),
	}); err != nil {
		t.Fatalf("SaveStep build error = %v", err)
	}

	var recoveredMu sync.Mutex
	resumedIDs := make(map[string]bool)
	bothResumed := make(chan struct{})
	exec := &fakeExecutor{
		fn: func(_ context.Context, runID string) error {
			r, err := st.GetRun(context.Background(), runID)
			if err != nil {
				return err
			}
			doneAt := time.Now().UTC()
			r.Status = "merged"
			r.FinishedAt = &doneAt
			if err := st.UpdateRun(context.Background(), *r); err != nil {
				return err
			}
			recoveredMu.Lock()
			resumedIDs[runID] = true
			if len(resumedIDs) == 2 {
				select {
				case <-bothResumed:
				default:
					close(bothResumed)
				}
			}
			recoveredMu.Unlock()
			return nil
		},
	}

	sched := NewScheduler(st, exec, Config{
		Concurrency:  2,
		PollInterval: 15 * time.Millisecond,
	})
	sched.SetOrphanSweeper(sbRunner, "demo-app")

	if err := sched.RecoverOnStartup(ctx); err != nil {
		t.Fatalf("RecoverOnStartup error = %v", err)
	}

	// 1. Verify Docker orphans were listed by factory.project=demo-app and forcefully removed.
	if len(fakeDocker.listCalls) != 1 {
		t.Fatalf("ContainerList calls = %d, want 1", len(fakeDocker.listCalls))
	}
	if !fakeDocker.listCalls[0].All {
		t.Fatal("expected ContainerList All=true")
	}
	labels := fakeDocker.listCalls[0].Filters.Get("label")
	if len(labels) != 1 || labels[0] != "factory.project=demo-app" {
		t.Fatalf("label filter = %v, want [factory.project=demo-app]", labels)
	}
	if !fakeDocker.wasRemoved("orphan-ctr-1") || !fakeDocker.wasRemoved("orphan-ctr-2") {
		t.Fatalf("expected both orphan containers removed, got %+v", fakeDocker.removed)
	}

	// 2. Verify running DB rows were reset to preempted while other statuses remain untouched.
	for _, id := range []string{"run-crashed-1", "run-crashed-2"} {
		r, err := st.GetRun(ctx, id)
		if err != nil {
			t.Fatalf("GetRun(%s) error = %v", id, err)
		}
		if r.Status != "preempted" {
			t.Fatalf("run %s status = %q, want preempted", id, r.Status)
		}
		if r.FinishedAt != nil {
			t.Fatalf("recovered run %s must have nil FinishedAt", id)
		}
	}
	rMerged, err := st.GetRun(ctx, "run-merged-3")
	if err != nil || rMerged.Status != "merged" {
		t.Fatalf("run-merged-3 changed unexpectedly: %+v, err=%v", rMerged, err)
	}
	rWaiting, err := st.GetRun(ctx, "run-waiting-4")
	if err != nil || rWaiting.Status != "waiting_human" {
		t.Fatalf("run-waiting-4 changed unexpectedly: %+v, err=%v", rWaiting, err)
	}

	// Verify stuck running step was also marked preempted while completed spec step remained completed.
	steps, err := st.ListSteps(ctx, "run-crashed-1")
	if err != nil {
		t.Fatalf("ListSteps error = %v", err)
	}
	for _, step := range steps {
		switch step.ID {
		case "step-spec-done":
			if step.Status != "completed" {
				t.Fatalf("completed spec step status = %q, want completed", step.Status)
			}
		case "step-build-stuck":
			if step.Status != "preempted" {
				t.Fatalf("stuck build step status = %q, want preempted", step.Status)
			}
		}
	}

	// 3. Verify orphans_swept and run_recovered system events were appended.
	allEvents, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatalf("ListEvents error = %v", err)
	}
	var sawOrphansSwept bool
	recoveredEvents := make(map[string]bool)
	for _, ev := range allEvents {
		if ev.EventType == "orphans_swept" && ev.ActorType == "system" &&
			strings.Contains(ev.PayloadJSON, "orphan-ctr-1") &&
			strings.Contains(ev.PayloadJSON, "orphan-ctr-2") {
			sawOrphansSwept = true
		}
		if ev.EventType == "run_recovered" && ev.ActorType == "system" {
			recoveredEvents[ev.RunID] = true
		}
	}
	if !sawOrphansSwept {
		t.Fatalf("expected orphans_swept event with both orphan container IDs; got %+v", allEvents)
	}
	if !recoveredEvents["run-crashed-1"] || !recoveredEvents["run-crashed-2"] {
		t.Fatalf("expected run_recovered events for both crashed runs, got %+v", recoveredEvents)
	}

	// 4. Verify Scheduler.Start immediately re-admits the recovered runs.
	schedCtx, schedCancel := context.WithCancel(context.Background())
	schedDone := make(chan error, 1)
	go func() {
		schedDone <- sched.Start(schedCtx)
	}()

	select {
	case <-bothResumed:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for recovered runs to be re-admitted; resumed=%v", resumedIDs)
	}

	schedCancel()
	<-schedDone
}
