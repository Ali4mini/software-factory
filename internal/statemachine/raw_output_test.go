package statemachine_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/api"
	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/statemachine"
	"github.com/Ali4mini/software-factory/internal/store"
)

type rawTestPlugins struct {
	mu      sync.Mutex
	handler func(pluginName, method string, params map[string]any) (any, error)
}

func (p *rawTestPlugins) Call(_ context.Context, pluginName, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	var pmap map[string]any
	if len(raw) > 0 && string(raw) != "null" {
		_ = json.Unmarshal(raw, &pmap)
	}
	res, err := p.handler(pluginName, method, pmap)
	if err != nil {
		return err
	}
	if out != nil && res != nil {
		b, err := json.Marshal(res)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, out)
	}
	return nil
}

func (p *rawTestPlugins) EmitHook(_ context.Context, _ string, _ any) error { return nil }

type rawTestSandbox struct {
	wsBase       string
	mu           sync.Mutex
	runCallCount int
	onExec       func(req sandbox.ExecRequest, callIdx int) (sandbox.ExecResult, error)
}

func (s *rawTestSandbox) PrepareWorkspace(_ context.Context, runID, _, _, _, _ string) (string, error) {
	dir := filepath.Join(s.wsBase, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

func (s *rawTestSandbox) RunInSandbox(_ context.Context, req sandbox.ExecRequest) (sandbox.ExecResult, error) {
	s.mu.Lock()
	idx := s.runCallCount
	s.runCallCount++
	s.mu.Unlock()
	if s.onExec != nil {
		return s.onExec(req, idx)
	}
	return sandbox.ExecResult{ExitCode: 0, Stdout: `{"result":"ok"}`}, nil
}

func (s *rawTestSandbox) RunVerify(_ context.Context, _, _ string, _ config.VerifyConfig) (sandbox.VerifyReport, error) {
	return sandbox.VerifyReport{
		Passed: true,
		Checks: []sandbox.CheckResult{{Name: "test", Command: "go test ./...", Passed: true}},
	}, nil
}

func (s *rawTestSandbox) DiffStats(_ context.Context, _, _ string) ([]string, int, string, error) {
	return []string{"internal/app/foo.go"}, 12, "diff --git a/internal/app/foo.go b/internal/app/foo.go\n+ok\n", nil
}

func (s *rawTestSandbox) PushBranch(_ context.Context, _, _, _ string) error { return nil }
func (s *rawTestSandbox) CleanupRun(_ context.Context, _ string) error       { return nil }

func rawTestConfig() *config.Config {
	return &config.Config{
		APIVersion: "factory/v1",
		Project: config.ProjectConfig{
			Name:          "demo",
			Repo:          "acme/demo",
			DefaultBranch: "main",
			BranchPrefix:  "factory/",
			TriggerLabel:  "factory",
			WaitingLabel:  "waiting-human",
			RiskyLabel:    "risky",
		},
		Sandbox: config.SandboxConfig{WorkDir: "/workspace"},
		Verify:  config.VerifyConfig{Test: "go test ./..."},
		Crew: config.CrewConfig{
			MaxRoundsPerTier: 1,
			Planner: config.RoleConfig{
				Plugin:  "planner",
				Harness: "claude-code",
				Tiers:   []config.ModelTier{{Model: "sonnet"}},
			},
			Coder: config.RoleConfig{
				Plugin:  "coder",
				Harness: "claude-code",
				Tiers:   []config.ModelTier{{Model: "sonnet"}},
			},
			Reviewer: config.RoleConfig{
				Plugin:  "reviewer",
				Harness: "claude-code",
				Tiers:   []config.ModelTier{{Model: "sonnet"}},
			},
			Release: config.RoleConfig{
				Plugin:      "release",
				AutoMerge:   true,
				MergeMethod: "squash",
			},
		},
		RiskPolicy: config.RiskPolicy{
			MaxFilesChanged: 20,
			MaxLinesChanged: 500,
		},
	}
}

func TestEngine_StoresRawOutputForEveryStepOfNormalRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st, err := store.Open(filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatalf("store.Open() failed: %v", err)
	}
	defer st.Close()

	runID := "run-raw-normal-1"
	if err := st.CreateRun(ctx, store.Run{
		ID:          runID,
		IssueNumber: 71,
		IssueTitle:  "Normal run raw outputs",
		IssueURL:    "https://github.com/acme/demo/issues/71",
		Branch:      "factory/issue-71",
		Status:      "queued",
		CurrentStep: "spec",
	}); err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}

	artifactsDir := filepath.Join(t.TempDir(), "artifacts")
	sb := &rawTestSandbox{
		wsBase: t.TempDir(),
		onExec: func(_ sandbox.ExecRequest, callIdx int) (sandbox.ExecResult, error) {
			switch callIdx {
			case 0: // planner
				return sandbox.ExecResult{
					ExitCode: 0,
					Stdout:   `{"result":"planner-full-raw-stdout","usage":{"input_tokens":100,"output_tokens":50}}`,
					Stderr:   "planner-stderr-trace",
					Duration: 25 * time.Millisecond,
				}, nil
			case 1: // coder
				return sandbox.ExecResult{
					ExitCode: 0,
					Stdout:   `{"result":"coder-full-raw-stdout","usage":{"input_tokens":200,"output_tokens":80}}`,
					Stderr:   "coder-stderr-trace",
					Duration: 40 * time.Millisecond,
				}, nil
			default: // reviewer
				return sandbox.ExecResult{
					ExitCode: 0,
					Stdout:   `{"result":"reviewer-full-raw-stdout","usage":{"input_tokens":150,"output_tokens":40}}`,
					Stderr:   "reviewer-stderr-trace",
					Duration: 30 * time.Millisecond,
				}, nil
			}
		},
	}

	plugins := &rawTestPlugins{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			mode, _ := params["mode"].(string)
			switch pluginName {
			case "planner":
				if mode == "prepare" {
					return pluginhost.AgentRunResult{Prompt: "plan prompt"}, nil
				}
				return pluginhost.AgentRunResult{Status: "completed", Summary: "spec ready", SpecMarkdown: "# Spec"}, nil
			case "coder":
				if mode == "prepare" {
					return pluginhost.AgentRunResult{Prompt: "code prompt"}, nil
				}
				return pluginhost.AgentRunResult{Status: "completed", Summary: "implemented"}, nil
			case "reviewer":
				if mode == "prepare" {
					return pluginhost.AgentRunResult{Prompt: "review prompt"}, nil
				}
				return pluginhost.AgentRunResult{Status: "completed", Summary: "looks good"}, nil
			case "release":
				return pluginhost.AgentRunResult{Status: "completed", Summary: "ready to merge", PRTitle: "Fix #71", PRBody: "Closes #71"}, nil
			case "github":
				switch method {
				case statemachine.MethodGitHubOpenPR:
					return statemachine.OpenPRResult{PRNumber: 901, URL: "https://github.com/acme/demo/pull/901"}, nil
				case statemachine.MethodGitHubMergePR:
					return statemachine.MergePRResult{Merged: true, SHA: "abc123"}, nil
				default:
					return map[string]any{"ok": true}, nil
				}
			default:
				return nil, fmt.Errorf("unexpected plugin %s.%s", pluginName, method)
			}
		},
	}

	eng := statemachine.NewEngine(statemachine.EngineDeps{
		Config:      rawTestConfig(),
		Store:       st,
		Sandbox:     sb,
		Plugins:     plugins,
		ArtifactDir: artifactsDir,
	})
	if err := eng.ExecuteRun(ctx, runID); err != nil {
		t.Fatalf("ExecuteRun failed: %v", err)
	}

	steps, err := st.ListSteps(ctx, runID)
	if err != nil {
		t.Fatalf("ListSteps failed: %v", err)
	}
	arts, err := st.ListArtifacts(ctx, runID)
	if err != nil {
		t.Fatalf("ListArtifacts failed: %v", err)
	}

	rawArtByStepID := map[string]store.Artifact{}
	for _, a := range arts {
		if a.Kind == store.ArtifactKindRawOutput {
			rawArtByStepID[a.StepID] = a
		}
	}

	expectedSteps := map[string]string{
		"spec":    "planner-full-raw-stdout",
		"build":   "coder-full-raw-stdout",
		"review":  "reviewer-full-raw-stdout",
		"release": "ready to merge",
	}

	for _, stp := range steps {
		wantSubstring, mustHaveRaw := expectedSteps[stp.StepName]
		if !mustHaveRaw {
			continue
		}
		art, ok := rawArtByStepID[stp.ID]
		if !ok {
			t.Fatalf("missing raw_output artifact for step %s (%s)", stp.StepName, stp.ID)
		}
		rawBytes, err := os.ReadFile(art.ContentPath)
		if err != nil {
			t.Fatalf("read raw_output artifact for %s: %v", stp.StepName, err)
		}
		var payload store.RawAgentOutput
		if err := json.Unmarshal(rawBytes, &payload); err != nil {
			t.Fatalf("unmarshal raw_output artifact for %s: %v", stp.StepName, err)
		}
		if payload.StepName != stp.StepName || payload.ExitCode != 0 {
			t.Fatalf("step %s raw payload metadata mismatch: %+v", stp.StepName, payload)
		}
		if !strings.Contains(payload.Stdout, wantSubstring) {
			t.Fatalf("step %s stdout = %q, want substring %q", stp.StepName, payload.Stdout, wantSubstring)
		}

		var sum map[string]any
		if err := json.Unmarshal([]byte(stp.SummaryJSON), &sum); err != nil {
			t.Fatalf("unmarshal step summary for %s: %v", stp.StepName, err)
		}
		if sum["raw_output_artifact_id"] != art.ID {
			t.Fatalf("step %s summary raw_output_artifact_id = %v, want %s", stp.StepName, sum["raw_output_artifact_id"], art.ID)
		}
		delete(expectedSteps, stp.StepName)
	}
	if len(expectedSteps) != 0 {
		t.Fatalf("some expected steps were not executed: %v", expectedSteps)
	}
}

func TestEngine_PlannerParseFailurePersistsRawOutputAndLinksRunFailedAndAPI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st, err := store.Open(filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatalf("store.Open() failed: %v", err)
	}
	defer st.Close()

	runID := "run-planner-parse-fail"
	if err := st.CreateRun(ctx, store.Run{
		ID:          runID,
		IssueNumber: 66,
		IssueTitle:  "Broken planner prose reply",
		IssueURL:    "https://github.com/acme/demo/issues/66",
		Branch:      "factory/issue-66",
		Status:      "queued",
		CurrentStep: "spec",
	}); err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}

	brokenProse := "I reviewed the repository and think we should refactor auth first, without any JSON block."
	rawHarnessStdout := fmt.Sprintf(`{"result":%q,"usage":{"input_tokens":500,"output_tokens":90}}`, brokenProse)
	rawHarnessStderr := "warning: model emitted plain prose instead of structured JSON"

	artifactsDir := filepath.Join(t.TempDir(), "artifacts")
	sb := &rawTestSandbox{
		wsBase: t.TempDir(),
		onExec: func(_ sandbox.ExecRequest, _ int) (sandbox.ExecResult, error) {
			return sandbox.ExecResult{
				ExitCode: 0,
				Stdout:   rawHarnessStdout,
				Stderr:   rawHarnessStderr,
				Duration: 150 * time.Millisecond,
			}, nil
		},
	}

	plugins := &rawTestPlugins{
		handler: func(pluginName, method string, params map[string]any) (any, error) {
			mode, _ := params["mode"].(string)
			switch pluginName {
			case "planner":
				if mode == "prepare" {
					return pluginhost.AgentRunResult{Prompt: "plan issue #66"}, nil
				}
				return pluginhost.AgentRunResult{
					Status:  "failed",
					Summary: "failed to parse planner output: no valid <<<FACTORY_JSON>>> block or JSON payload found in agent output",
				}, nil
			case "github":
				return map[string]any{"comment_id": 1}, nil
			default:
				return nil, fmt.Errorf("unexpected plugin %s.%s", pluginName, method)
			}
		},
	}

	eng := statemachine.NewEngine(statemachine.EngineDeps{
		Config:      rawTestConfig(),
		Store:       st,
		Sandbox:     sb,
		Plugins:     plugins,
		ArtifactDir: artifactsDir,
	})
	if err := eng.ExecuteRun(ctx, runID); err != nil {
		t.Fatalf("ExecuteRun returned unexpected error: %v", err)
	}

	run, err := st.GetRun(ctx, runID)
	if err != nil {
		t.Fatalf("GetRun failed: %v", err)
	}
	if run.Status != "failed" {
		t.Fatalf("run.Status = %q, want failed", run.Status)
	}

	steps, err := st.ListSteps(ctx, runID)
	if err != nil || len(steps) != 1 {
		t.Fatalf("ListSteps = %+v, err=%v", steps, err)
	}
	specStep := steps[0]
	if specStep.Status != "failed" {
		t.Fatalf("specStep.Status = %q, want failed", specStep.Status)
	}

	var stepSum map[string]any
	if err := json.Unmarshal([]byte(specStep.SummaryJSON), &stepSum); err != nil {
		t.Fatalf("unmarshal specStep.SummaryJSON: %v", err)
	}
	rawArtID, _ := stepSum["raw_output_artifact_id"].(string)
	if rawArtID == "" {
		t.Fatalf("expected raw_output_artifact_id in specStep.SummaryJSON, got %s", specStep.SummaryJSON)
	}
	if stepSum["raw_output_artifact_kind"] != store.ArtifactKindRawOutput {
		t.Fatalf("raw_output_artifact_kind = %v, want %s", stepSum["raw_output_artifact_kind"], store.ArtifactKindRawOutput)
	}

	events, err := st.ListEvents(ctx, runID, 0)
	if err != nil {
		t.Fatalf("ListEvents failed: %v", err)
	}
	var runFailedEvent *store.Event
	for i := range events {
		if events[i].EventType == "run_failed" {
			runFailedEvent = &events[i]
		}
	}
	if runFailedEvent == nil {
		t.Fatalf("expected run_failed event, got %+v", events)
	}
	if runFailedEvent.StepID != specStep.ID {
		t.Fatalf("run_failed.StepID = %q, want %q", runFailedEvent.StepID, specStep.ID)
	}
	var failPayload map[string]any
	if err := json.Unmarshal([]byte(runFailedEvent.PayloadJSON), &failPayload); err != nil {
		t.Fatalf("unmarshal run_failed payload: %v", err)
	}
	if failPayload["raw_output_artifact_id"] != rawArtID {
		t.Fatalf("run_failed raw_output_artifact_id = %v, want %q", failPayload["raw_output_artifact_id"], rawArtID)
	}

	// Verify the full raw model response is retrievable over HTTP without host SSH.
	srv := api.NewServer(api.ServerDeps{
		Config:       rawTestConfig(),
		Store:        st,
		ArtifactsDir: artifactsDir,
		Operators:    map[string]api.Operator{"tok-op": {ActorID: "alireza", Role: "operator"}},
	})

	// 1. GET /api/v1/runs/{id}/artifacts/{artifactId}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+runID+"/artifacts/"+rawArtID, nil)
	req.Header.Set("Authorization", "Bearer tok-op")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET artifact status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var apiRaw store.RawAgentOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &apiRaw); err != nil {
		t.Fatalf("unmarshal API raw_output: %v", err)
	}
	if apiRaw.Stdout != rawHarnessStdout || apiRaw.Stderr != rawHarnessStderr || apiRaw.ParsedText != brokenProse {
		t.Fatalf("unexpected API raw output payload: %+v", apiRaw)
	}

	// 2. GET /api/v1/runs/{id}/artifacts/{artifactId}?download=1
	dlReq := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+runID+"/artifacts/"+rawArtID+"?download=1", nil)
	dlReq.Header.Set("Authorization", "Bearer tok-op")
	dlRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(dlRec, dlReq)
	if dlRec.Code != http.StatusOK {
		t.Fatalf("GET artifact download status = %d", dlRec.Code)
	}
	if cd := dlRec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment;") {
		t.Fatalf("expected attachment Content-Disposition, got %q", cd)
	}

	// 3. GET /api/v1/runs/{id}/steps/{stepId}/raw-output
	stepReq := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+runID+"/steps/"+specStep.ID+"/raw-output", nil)
	stepReq.Header.Set("Authorization", "Bearer tok-op")
	stepRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(stepRec, stepReq)
	if stepRec.Code != http.StatusOK {
		t.Fatalf("GET step raw-output status = %d, body = %s", stepRec.Code, stepRec.Body.String())
	}
	var stepRaw store.RawAgentOutput
	if err := json.Unmarshal(stepRec.Body.Bytes(), &stepRaw); err != nil {
		t.Fatalf("unmarshal step raw-output: %v", err)
	}
	if stepRaw.ParsedText != brokenProse || stepRaw.Stderr != rawHarnessStderr {
		t.Fatalf("unexpected step raw-output response: %+v", stepRaw)
	}
}

func TestEngine_LargeRawOutputTruncatesInlinePreviewButPreservesFullArtifact(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st, err := store.Open(filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatalf("store.Open() failed: %v", err)
	}
	defer st.Close()

	runID := "run-large-raw-1"
	if err := st.CreateRun(ctx, store.Run{
		ID:          runID,
		IssueNumber: 77,
		IssueTitle:  "Large output test",
		IssueURL:    "https://github.com/acme/demo/issues/77",
		Branch:      "factory/issue-77",
		Status:      "queued",
		CurrentStep: "spec",
	}); err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}

	largeText := strings.Repeat("X", store.MaxInlineRawOutputBytes*3) + "-END-MARKER"
	rawStdout := fmt.Sprintf(`{"result":%q}`, largeText)

	artifactsDir := filepath.Join(t.TempDir(), "artifacts")
	sb := &rawTestSandbox{
		wsBase: t.TempDir(),
		onExec: func(_ sandbox.ExecRequest, _ int) (sandbox.ExecResult, error) {
			return sandbox.ExecResult{
				ExitCode: 0,
				Stdout:   rawStdout,
				Stderr:   "large output stderr",
			}, nil
		},
	}
	plugins := &rawTestPlugins{
		handler: func(pluginName, _ string, params map[string]any) (any, error) {
			mode, _ := params["mode"].(string)
			if pluginName == "planner" {
				if mode == "prepare" {
					return pluginhost.AgentRunResult{Prompt: "plan"}, nil
				}
				return pluginhost.AgentRunResult{Status: "failed", Summary: "failed to parse planner output: no JSON"}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	}

	eng := statemachine.NewEngine(statemachine.EngineDeps{
		Config:      rawTestConfig(),
		Store:       st,
		Sandbox:     sb,
		Plugins:     plugins,
		ArtifactDir: artifactsDir,
	})
	if err := eng.ExecuteRun(ctx, runID); err != nil {
		t.Fatalf("ExecuteRun failed: %v", err)
	}

	steps, err := st.ListSteps(ctx, runID)
	if err != nil || len(steps) != 1 {
		t.Fatalf("ListSteps = %+v, err=%v", steps, err)
	}
	var sum struct {
		RawOutputArtifactID   string `json:"raw_output_artifact_id"`
		RawOutputArtifactPath string `json:"raw_output_artifact_path"`
		RawOutputPreview      string `json:"raw_output_preview"`
		Truncated             bool   `json:"truncated"`
	}
	if err := json.Unmarshal([]byte(steps[0].SummaryJSON), &sum); err != nil {
		t.Fatalf("unmarshal step summary: %v", err)
	}
	if !sum.Truncated {
		t.Fatalf("expected inline summary truncated=true for large output")
	}
	if len(sum.RawOutputPreview) > store.MaxInlineRawOutputBytes {
		t.Fatalf("inline preview length %d exceeds cap %d", len(sum.RawOutputPreview), store.MaxInlineRawOutputBytes)
	}

	// Verify the full untruncated copy is intact in the artifact store.
	info, err := os.Stat(sum.RawOutputArtifactPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("raw output file mode = %o, want 0600", info.Mode().Perm())
	}
	rawBytes, err := os.ReadFile(sum.RawOutputArtifactPath)
	if err != nil {
		t.Fatalf("read artifact file: %v", err)
	}
	var full store.RawAgentOutput
	if err := json.Unmarshal(rawBytes, &full); err != nil {
		t.Fatalf("unmarshal full artifact: %v", err)
	}
	if full.Stdout != rawStdout || !strings.HasSuffix(full.ParsedText, "-END-MARKER") {
		t.Fatalf("expected full untruncated stdout in artifact store, len(got)=%d want=%d", len(full.Stdout), len(rawStdout))
	}
}

func TestEngine_TimedOutStepNormalizesZeroExitCode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st, err := store.Open(filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatalf("store.Open() failed: %v", err)
	}
	defer st.Close()

	artifactsDir := t.TempDir()
	runID := "run-raw-timeout"
	if err := st.CreateRun(ctx, store.Run{
		ID:          runID,
		IssueNumber: 99,
		IssueTitle:  "Timed out planner step",
		IssueURL:    "https://github.com/acme/demo/issues/99",
		Branch:      "factory/issue-99",
		Status:      "queued",
		CurrentStep: "spec",
	}); err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}

	sb := &rawTestSandbox{
		wsBase: t.TempDir(),
		onExec: func(_ sandbox.ExecRequest, _ int) (sandbox.ExecResult, error) {
			return sandbox.ExecResult{
				ExitCode: 0,
				TimedOut: true,
				Stdout:   "partial output before timeout",
				Stderr:   "context deadline exceeded",
				Duration: 30 * time.Second,
			}, fmt.Errorf("step timed out")
		},
	}

	plugins := &rawTestPlugins{
		handler: func(pluginName, method string, _ map[string]any) (any, error) {
			switch pluginName {
			case "planner":
				return pluginhost.AgentRunResult{Status: "ok", Prompt: "Plan issue #99"}, nil
			case "github":
				return map[string]any{"comment_id": 1}, nil
			default:
				return nil, fmt.Errorf("unexpected plugin %s.%s", pluginName, method)
			}
		},
	}

	eng := statemachine.NewEngine(statemachine.EngineDeps{
		Config:      rawTestConfig(),
		Store:       st,
		Sandbox:     sb,
		Plugins:     plugins,
		ArtifactDir: artifactsDir,
	})
	if err := eng.ExecuteRun(ctx, runID); err != nil {
		t.Fatalf("ExecuteRun returned unexpected error: %v", err)
	}

	steps, err := st.ListSteps(ctx, runID)
	if err != nil || len(steps) != 1 {
		t.Fatalf("ListSteps = %+v, err=%v", steps, err)
	}
	var sum struct {
		RawOutputArtifactPath string `json:"raw_output_artifact_path"`
		ExitCode              int    `json:"exit_code"`
	}
	if err := json.Unmarshal([]byte(steps[0].SummaryJSON), &sum); err != nil {
		t.Fatalf("unmarshal step summary: %v", err)
	}
	if sum.ExitCode != -1 {
		t.Fatalf("step summary exit_code = %d, want -1 when timed out with exit 0", sum.ExitCode)
	}

	rawBytes, err := os.ReadFile(sum.RawOutputArtifactPath)
	if err != nil {
		t.Fatalf("read artifact file: %v", err)
	}
	var full store.RawAgentOutput
	if err := json.Unmarshal(rawBytes, &full); err != nil {
		t.Fatalf("unmarshal full artifact: %v", err)
	}
	if !full.TimedOut {
		t.Fatalf("expected timed_out=true in raw output artifact")
	}
	if full.ExitCode != -1 {
		t.Fatalf("raw output artifact exit_code = %d, want -1", full.ExitCode)
	}
}
