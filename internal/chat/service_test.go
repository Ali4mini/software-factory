package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/harness"
	"github.com/Ali4mini/software-factory/internal/llmproxy"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/store"
)

type stubPluginCaller struct {
	calls []string
	fn    func(ctx context.Context, pluginName, method string, params, out any) error
}

func (s *stubPluginCaller) Call(ctx context.Context, pluginName, method string, params, out any) error {
	s.calls = append(s.calls, pluginName+":"+method)
	return s.fn(ctx, pluginName, method, params, out)
}

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestBuildFactorySnapshot_IncludesStateAndRedactsSecrets(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Now().UTC()
	for _, r := range []store.Run{
		{ID: "run-active", IssueNumber: 10, IssueTitle: "Active issue", Status: "running", CurrentStep: "code", CreatedAt: now, UpdatedAt: now},
		{ID: "run-queued", IssueNumber: 11, IssueTitle: "Queued issue", Status: "queued", CurrentStep: "spec", CreatedAt: now, UpdatedAt: now},
		{ID: "run-failed", IssueNumber: 12, IssueTitle: "Failed issue", Status: "failed", CurrentStep: "verify", CreatedAt: now, UpdatedAt: now},
		{ID: "run-preempted", IssueNumber: 13, IssueTitle: "Preempted issue", Status: "preempted", CurrentStep: "code", CreatedAt: now, UpdatedAt: now},
	} {
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatalf("CreateRun(%s): %v", r.ID, err)
		}
	}

	if err := st.SaveStep(ctx, store.Step{
		ID:          "step-fail-1",
		RunID:       "run-failed",
		StepName:    "verify",
		Status:      "failed",
		Harness:     "claude-code",
		Model:       "claude-haiku-4-5",
		StartedAt:   now,
		SummaryJSON: `{"error":"golangci-lint failed on pkg/foo.go"}`,
	}); err != nil {
		t.Fatalf("SaveStep: %v", err)
	}
	if err := st.SaveArtifact(ctx, store.Artifact{
		ID:           "art-fail-log",
		RunID:        "run-failed",
		StepID:       "step-fail-1",
		Kind:         "raw_output",
		ContentPath:  "/tmp/verify.log",
		MetadataJSON: "{}",
		CreatedAt:    now,
	}); err != nil {
		t.Fatalf("SaveArtifact: %v", err)
	}
	if _, err := st.AppendEvent(ctx, store.Event{
		RunID:       "run-preempted",
		EventType:   "run_preempted",
		ActorType:   "system",
		ActorID:     "preemptor",
		PayloadJSON: `{"reason":"high load average"}`,
		CreatedAt:   now,
	}); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	if _, err := st.RecordLLMRequest(ctx, store.LLMRequest{
		RunID:            "run-failed",
		Provider:         "anthropic",
		Model:            "claude-haiku-4-5",
		Path:             "/v1/messages",
		StatusCode:       200,
		TokensIn:         500,
		TokensOut:        150,
		EstimatedCostUSD: 0.012,
		CreatedAt:        now.Add(-2 * time.Hour),
	}); err != nil {
		t.Fatalf("RecordLLMRequest: %v", err)
	}
	if err := st.SetKnob(ctx, store.Knob{
		Key:       "concurrency.agent_slots",
		Value:     "3",
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SetKnob: %v", err)
	}

	cfg := &config.Config{
		APIVersion: "v1",
		Project: config.ProjectConfig{
			Name:          "demo",
			Repo:          "acme/demo",
			DefaultBranch: "main",
			TriggerLabel:  "factory",
			WaitingLabel:  "factory:waiting-human",
		},
		Plugins: []config.PluginDecl{
			{
				Name:   "slack",
				Source: "ghcr.io/acme/slack:v1",
				Config: map[string]any{
					"channel":       "#ops",
					"webhook_token": "xoxb-super-secret-token",
					"nested": map[string]any{
						"api_key": "secret-key-value",
						"region":  "us-east-1",
					},
				},
			},
		},
	}

	plugins := &stubPluginCaller{
		fn: func(_ context.Context, pluginName, method string, _ any, out any) error {
			if pluginName != "github" || method != pluginhost.MethodSourcePoll {
				return errors.New("unexpected call")
			}
			b, _ := json.Marshal(map[string]any{
				"events": []map[string]any{
					{"type": "issue", "issue_number": 99, "title": "Open issue from GitHub"},
				},
			})
			return json.Unmarshal(b, out)
		},
	}

	rawSnap, err := BuildFactorySnapshot(ctx, st, cfg, plugins)
	if err != nil {
		t.Fatalf("BuildFactorySnapshot: %v", err)
	}
	if len(rawSnap) > maxSnapshotBytes {
		t.Fatalf("snapshot size %d exceeds max %d", len(rawSnap), maxSnapshotBytes)
	}
	if strings.Contains(rawSnap, "xoxb-super-secret-token") || strings.Contains(rawSnap, "secret-key-value") {
		t.Fatalf("snapshot leaked secret in config: %s", rawSnap)
	}

	var snap FactorySnapshot
	if err := json.Unmarshal([]byte(rawSnap), &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if len(snap.ActiveRuns) != 1 || snap.ActiveRuns[0].ID != "run-active" {
		t.Errorf("ActiveRuns = %+v", snap.ActiveRuns)
	}
	if len(snap.QueuedRuns) != 1 || snap.QueuedRuns[0].ID != "run-queued" {
		t.Errorf("QueuedRuns = %+v", snap.QueuedRuns)
	}
	if snap.LatestFailed == nil || snap.LatestFailed.ID != "run-failed" {
		t.Fatalf("LatestFailed = %+v", snap.LatestFailed)
	}
	if len(snap.LatestFailed.Steps) != 1 || !strings.Contains(snap.LatestFailed.Steps[0].Summary, "golangci-lint") {
		t.Errorf("LatestFailed.Steps = %+v", snap.LatestFailed.Steps)
	}
	if len(snap.LatestFailed.Artifacts) != 1 || snap.LatestFailed.Artifacts[0].ID != "art-fail-log" {
		t.Errorf("LatestFailed.Artifacts = %+v", snap.LatestFailed.Artifacts)
	}
	if snap.LatestPreempted == nil || snap.LatestPreempted.ID != "run-preempted" {
		t.Errorf("LatestPreempted = %+v", snap.LatestPreempted)
	}
	if len(snap.RecentEvents) == 0 || snap.RecentEvents[0].EventType != "run_preempted" {
		t.Errorf("RecentEvents = %+v", snap.RecentEvents)
	}
	if snap.LLMUsage24h == nil || snap.LLMUsage24h.TotalRequests != 1 {
		t.Errorf("LLMUsage24h = %+v", snap.LLMUsage24h)
	}
	if snap.LLMUsage7d == nil || snap.LLMUsage7d.TotalRequests != 1 {
		t.Errorf("LLMUsage7d = %+v", snap.LLMUsage7d)
	}
	if len(snap.RuntimeKnobs) != 1 || snap.RuntimeKnobs[0].Key != "concurrency.agent_slots" {
		t.Errorf("RuntimeKnobs = %+v", snap.RuntimeKnobs)
	}
	if len(snap.GitHubItems) != 1 || snap.GitHubItems[0].IssueNumber != 99 {
		t.Errorf("GitHubItems = %+v", snap.GitHubItems)
	}
}

func TestBuildFactorySnapshot_GitHubErrorIsNonFatal(t *testing.T) {
	st := openTestStore(t)
	cfg := &config.Config{
		Project: config.ProjectConfig{Repo: "acme/demo"},
	}
	plugins := &stubPluginCaller{
		fn: func(context.Context, string, string, any, any) error {
			return errors.New("github rate limited")
		},
	}

	rawSnap, err := BuildFactorySnapshot(context.Background(), st, cfg, plugins)
	if err != nil {
		t.Fatalf("BuildFactorySnapshot should not fail on github error: %v", err)
	}
	var snap FactorySnapshot
	if err := json.Unmarshal([]byte(rawSnap), &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if !strings.Contains(snap.GitHubError, "github rate limited") {
		t.Errorf("GitHubError = %q, want rate limited", snap.GitHubError)
	}
}

func TestResolveModelAndHarness(t *testing.T) {
	t.Run("explicit chat config wins", func(t *testing.T) {
		cfg := &config.Config{
			Chat: config.ChatConfig{
				Harness:         "codex",
				Model:           "gpt-5-mini",
				ReasoningEffort: "low",
			},
			Crew: config.CrewConfig{
				Planner: config.RoleConfig{
					Harness: "claude-code",
					Tiers:   []config.ModelTier{{Model: "claude-haiku-4-5"}},
				},
			},
		}
		got := ResolveModelAndHarness(cfg)
		if got.Harness != "codex" || got.Model != "gpt-5-mini" || got.ReasoningEffort != "low" {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("falls back to cheapest crew tier", func(t *testing.T) {
		cfg := &config.Config{
			Crew: config.CrewConfig{
				Planner: config.RoleConfig{
					Harness: "claude-code",
					Tiers: []config.ModelTier{
						{Model: "claude-haiku-4-5"},
						{Model: "claude-opus-4-5"},
					},
				},
			},
			Retro: config.RetroConfig{
				Harness: "claude-code",
				Model:   "claude-sonnet-4-6",
			},
		}
		got := ResolveModelAndHarness(cfg)
		if got.Harness != "claude-code" || got.Model != "claude-haiku-4-5" {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("falls back to retro when crew tiers empty", func(t *testing.T) {
		cfg := &config.Config{
			Retro: config.RetroConfig{
				Harness: "claude-code",
				Model:   "claude-sonnet-4-6",
			},
		}
		got := ResolveModelAndHarness(cfg)
		if got.Harness != "claude-code" || got.Model != "claude-sonnet-4-6" {
			t.Fatalf("got %+v", got)
		}
	})
}

func TestService_SendMessage_StreamsAndPersists(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	sess, err := st.CreateChatSession(ctx, store.ChatSession{
		Title:   "Ops check",
		ActorID: "alice",
	})
	if err != nil {
		t.Fatalf("CreateChatSession: %v", err)
	}

	cfg := &config.Config{
		APIVersion: "v1",
		Project:    config.ProjectConfig{Name: "demo", Repo: "acme/demo", DefaultBranch: "main"},
		Crew: config.CrewConfig{
			Planner: config.RoleConfig{
				Harness: "claude-code",
				Tiers:   []config.ModelTier{{Model: "claude-haiku-4-5"}},
			},
		},
	}

	var preparedPrompt string
	plugins := &stubPluginCaller{
		fn: func(_ context.Context, pluginName, method string, params, out any) error {
			if pluginName == "github" && method == pluginhost.MethodSourcePoll {
				b, _ := json.Marshal(sourcePollResponse{})
				return json.Unmarshal(b, out)
			}
			if pluginName != "chat" || method != pluginhost.MethodAgentRun {
				return errors.New("unexpected plugin call: " + pluginName + ":" + method)
			}
			p := params.(pluginhost.AgentRunParams)
			switch p.Mode {
			case "prepare":
				preparedPrompt = "PROMPT:" + p.ChatMessage + "\nSNAP:" + p.ChatSnapshot
				b, _ := json.Marshal(pluginhost.AgentRunResult{
					Status: "done",
					Prompt: preparedPrompt,
				})
				return json.Unmarshal(b, out)
			case "parse":
				b, _ := json.Marshal(pluginhost.AgentRunResult{
					Status:     "done",
					ChatAnswer: "Everything looks healthy; 0 failed runs.",
					ChatCitations: []pluginhost.ChatCitation{
						{Kind: "knob", ID: "concurrency.agent_slots", Label: "agent_slots"},
					},
				})
				return json.Unmarshal(b, out)
			default:
				return errors.New("unexpected mode: " + p.Mode)
			}
		},
	}

	var seenHarnessReq HarnessRequest
	runner := HarnessRunnerFunc(func(_ context.Context, req HarnessRequest) (HarnessResponse, error) {
		seenHarnessReq = req
		if req.OnChunk != nil {
			req.OnChunk("Everything looks ")
			req.OnChunk("healthy.")
		}
		return HarnessResponse{
			Output:    "<<<FACTORY_JSON>>>{\"status\":\"done\",\"answer\":\"Everything looks healthy; 0 failed runs.\"}<<<END_FACTORY_JSON>>>",
			SessionID: "harness-sess-123",
			TokensIn:  210,
			TokensOut: 34,
		}, nil
	})

	svc := NewService(ServiceDeps{
		Store:   st,
		Config:  cfg,
		Plugins: plugins,
		Runner:  runner,
	})

	var streamed []string
	res, err := svc.SendMessage(ctx, SendMessageRequest{
		SessionID: sess.ID,
		ActorID:   "alice",
		Content:   "How is the factory doing?",
		OnChunk: func(chunk string) {
			streamed = append(streamed, chunk)
		},
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	if len(streamed) != 2 || strings.Join(streamed, "") != "Everything looks healthy." {
		t.Errorf("streamed chunks = %v", streamed)
	}
	if seenHarnessReq.Harness != "claude-code" || seenHarnessReq.Model != "claude-haiku-4-5" {
		t.Errorf("harness req = %+v", seenHarnessReq)
	}
	if !strings.Contains(preparedPrompt, "How is the factory doing?") {
		t.Errorf("preparedPrompt missing user question")
	}
	if res.Session.HarnessSessionID != "harness-sess-123" {
		t.Errorf("HarnessSessionID = %q, want harness-sess-123", res.Session.HarnessSessionID)
	}
	if res.AssistantMessage.Content != "Everything looks healthy; 0 failed runs." {
		t.Errorf("AssistantMessage.Content = %q", res.AssistantMessage.Content)
	}
	if len(res.AssistantMessage.Citations) != 1 || res.AssistantMessage.Citations[0].Kind != "knob" {
		t.Errorf("Citations = %+v", res.AssistantMessage.Citations)
	}
	if res.AssistantMessage.Model != "claude-haiku-4-5" || res.AssistantMessage.TokensIn != 210 || res.AssistantMessage.TokensOut != 34 {
		t.Errorf("AssistantMessage telemetry = %+v", res.AssistantMessage)
	}

	// Verify persistence in store and that a second turn resumes HarnessSessionID.
	msgs, err := st.ListChatMessages(ctx, sess.ID, 0)
	if err != nil {
		t.Fatalf("ListChatMessages: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("len(msgs) = %d, want 2", len(msgs))
	}

	_, err = svc.SendMessage(ctx, SendMessageRequest{
		SessionID: sess.ID,
		ActorID:   "alice",
		Content:   "And what about costs?",
	})
	if err != nil {
		t.Fatalf("second SendMessage: %v", err)
	}
	if seenHarnessReq.HarnessSessionID != "harness-sess-123" {
		t.Errorf("second turn HarnessSessionID = %q, want harness-sess-123", seenHarnessReq.HarnessSessionID)
	}
}

func TestService_SendMessage_Errors(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	svc := NewService(ServiceDeps{
		Store:   st,
		Config:  &config.Config{},
		Plugins: &stubPluginCaller{fn: func(context.Context, string, string, any, any) error { return nil }},
		Runner:  HarnessRunnerFunc(func(context.Context, HarnessRequest) (HarnessResponse, error) { return HarnessResponse{}, nil }),
	})

	if _, err := svc.SendMessage(ctx, SendMessageRequest{Content: "   "}); err == nil {
		t.Fatal("expected error for empty content")
	}
	if _, err := svc.SendMessage(ctx, SendMessageRequest{SessionID: "missing-id", Content: "hi"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing session, got %v", err)
	}
}

func TestMarshalBoundedSnapshot_Over32KiBRemainsValidJSON(t *testing.T) {
	bigText := strings.Repeat("x", 4000)
	snap := &FactorySnapshot{
		GeneratedAt: time.Now().UTC(),
		GitHubError: "non-fatal notice",
	}
	for i := 0; i < 15; i++ {
		snap.ActiveRuns = append(snap.ActiveRuns, SnapshotRun{
			ID:         fmt.Sprintf("run-%d", i),
			IssueTitle: bigText,
			Steps: []SnapshotStep{
				{ID: fmt.Sprintf("step-%d", i), StepName: "verify", Summary: bigText},
			},
			Artifacts: []SnapshotArtifact{
				{ID: fmt.Sprintf("art-%d", i), Kind: "raw_output", ContentPath: "/tmp/" + bigText},
			},
		})
		snap.RecentEvents = append(snap.RecentEvents, SnapshotEvent{
			ID:        int64(i + 1),
			EventType: "step_failed",
			Payload:   bigText,
		})
		snap.GitHubItems = append(snap.GitHubItems, SnapshotGitHubItem{
			Type:        "issue",
			IssueNumber: i + 1,
			Title:       bigText,
		})
	}

	out, err := marshalBoundedSnapshot(snap)
	if err != nil {
		t.Fatalf("marshalBoundedSnapshot: %v", err)
	}
	if len(out) > maxSnapshotBytes {
		t.Fatalf("len(out) = %d, want <= %d", len(out), maxSnapshotBytes)
	}
	if !json.Valid([]byte(out)) {
		t.Fatalf("marshalBoundedSnapshot produced invalid JSON")
	}
}

func TestBuildFactorySnapshot_PropagatesStoreErrors(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	_ = st.Close()

	if _, err := BuildFactorySnapshot(context.Background(), st, &config.Config{}, nil); err == nil {
		t.Fatal("expected error when store is closed")
	}
}

func TestService_SendMessage_UsesMostRecentHistoryTurns(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	sess, err := st.CreateChatSession(ctx, store.ChatSession{Title: "Long chat"})
	if err != nil {
		t.Fatalf("CreateChatSession: %v", err)
	}
	for i := 1; i <= 25; i++ {
		role := store.ChatRoleUser
		if i%2 == 0 {
			role = store.ChatRoleAssistant
		}
		if _, err := st.AppendChatMessage(ctx, store.ChatMessage{
			SessionID: sess.ID,
			Role:      role,
			Content:   fmt.Sprintf("msg-%02d", i),
		}); err != nil {
			t.Fatalf("AppendChatMessage(%d): %v", i, err)
		}
	}

	var gotHistory []pluginhost.ChatTurn
	plugins := &stubPluginCaller{
		fn: func(_ context.Context, pluginName, method string, params, out any) error {
			p := params.(pluginhost.AgentRunParams)
			switch p.Mode {
			case "prepare":
				gotHistory = p.ChatHistory
				b, _ := json.Marshal(pluginhost.AgentRunResult{Status: "done", Prompt: "prompt"})
				return json.Unmarshal(b, out)
			case "parse":
				b, _ := json.Marshal(pluginhost.AgentRunResult{Status: "done", ChatAnswer: "ok"})
				return json.Unmarshal(b, out)
			default:
				return errors.New("unexpected mode")
			}
		},
	}

	svc := NewService(ServiceDeps{
		Store:   st,
		Config:  &config.Config{},
		Plugins: plugins,
		Runner: HarnessRunnerFunc(func(_ context.Context, _ HarnessRequest) (HarnessResponse, error) {
			return HarnessResponse{Output: "ok"}, nil
		}),
	})

	if _, err := svc.SendMessage(ctx, SendMessageRequest{
		SessionID: sess.ID,
		Content:   "latest question",
	}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	if len(gotHistory) != maxHistoryTurns {
		t.Fatalf("len(gotHistory) = %d, want %d", len(gotHistory), maxHistoryTurns)
	}
	if gotHistory[0].Content != "msg-06" || gotHistory[len(gotHistory)-1].Content != "msg-25" {
		t.Fatalf("history range = [%q .. %q], want [msg-06 .. msg-25]", gotHistory[0].Content, gotHistory[len(gotHistory)-1].Content)
	}
}

func TestSanitizeReadOnlyCmdArgsAndExtractStreamText(t *testing.T) {
	cleaned := sanitizeReadOnlyCmdArgs([]string{
		"codex", "exec",
		"--dangerously-bypass-approvals-and-sandbox",
		"--dangerously-skip-permissions",
		"--force",
		"--trust",
		"--json", "-",
	})
	for _, a := range cleaned {
		switch a {
		case "--dangerously-bypass-approvals-and-sandbox",
			"--dangerously-skip-permissions",
			"--force",
			"--trust":
			t.Fatalf("unsafe flag %q was not stripped: %v", a, cleaned)
		}
	}
	if len(cleaned) != 4 {
		t.Fatalf("cleaned = %v, want 4 args", cleaned)
	}

	cases := []struct {
		name      string
		line      string
		wantText  string
		wantFrame bool
	}{
		{"plain text", "Hello operator\n", "", false},
		{"json array open", "[\n", "", true},
		{"json array close", "]\n", "", true},
		{"multiline json open", "{\n", "", true},
		{"multiline json field", `  "type": "assistant",` + "\n", "", true},
		{"multiline json close", "},\n", "", true},
		{"codex metadata frame", `{"type":"thread.started","thread_id":"t1"}` + "\n", "", true},
		{"codex agent message", `{"type":"item.completed","item":{"type":"agent_message","text":"All good"}}` + "\n", "All good", true},
		{"claude delta", `{"type":"content_block_delta","delta":{"type":"text_delta","text":"chunk"}}` + "\n", "chunk", true},
		{"claude message", `{"type":"assistant","message":{"content":[{"type":"text","text":"Hi"}]}}` + "\n", "Hi", true},
		{"claude result", `{"type":"result","result":"Done"}` + "\n", "Done", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotText, gotFrame := extractStreamText(tc.line)
			if gotFrame != tc.wantFrame || gotText != tc.wantText {
				t.Fatalf("extractStreamText(%q) = (%q, %v), want (%q, %v)", tc.line, gotText, gotFrame, tc.wantText, tc.wantFrame)
			}
		})
	}
}

func TestResolveModelAndHarness_ChatModelWithoutHarness(t *testing.T) {
	cfg := &config.Config{
		Crew: config.CrewConfig{
			Planner: config.RoleConfig{
				Harness: "codex",
				Tiers:   []config.ModelTier{{Model: "gpt-5", Harness: "codex"}},
			},
		},
		Chat: config.ChatConfig{
			Model: "claude-haiku-4-5",
		},
	}
	res := ResolveModelAndHarness(cfg)
	if res.Harness != defaultChatHarness {
		t.Fatalf("Harness = %q, want %q (must not pair chat.model with planner harness)", res.Harness, defaultChatHarness)
	}
	if res.Model != "claude-haiku-4-5" {
		t.Fatalf("Model = %q, want claude-haiku-4-5", res.Model)
	}
}

func TestEnforceReadOnlyHarnessArgs(t *testing.T) {
	claudeArgs := enforceReadOnlyHarnessArgs("claude-code", []string{"claude", "--print", "--tools", "Bash", "--max-turns", "1"})
	if !slices.Contains(claudeArgs, "--tools") {
		t.Fatalf("expected --tools in %v", claudeArgs)
	}
	if claudeArgs[len(claudeArgs)-2] != "--tools" || claudeArgs[len(claudeArgs)-1] != "" {
		t.Fatalf("expected trailing --tools \"\", got %v", claudeArgs)
	}
	if slices.Contains(claudeArgs, "Bash") {
		t.Fatalf("expected user --tools value stripped, got %v", claudeArgs)
	}

	codexArgs := enforceReadOnlyHarnessArgs("codex", []string{"codex", "exec", "--json", "-"})
	wantCodex := []string{"codex", "exec", "--json", "--sandbox", "read-only", "-"}
	if !slices.Equal(codexArgs, wantCodex) {
		t.Fatalf("codex args = %v, want %v", codexArgs, wantCodex)
	}
}

func TestBuildSanitizedChatEnv_StripsHostSecrets(t *testing.T) {
	t.Setenv("FACTORY_GITHUB_TOKEN", "ghp_secret_host")
	t.Setenv("FACTORY_OPERATORS_JSON", `[{"token":"op-secret"}]`)
	t.Setenv("OPENAI_API_KEY", "sk-host-secret")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-host-secret")
	t.Setenv("CUSTOM_SECRET", "super-secret")
	t.Setenv("PATH", "/usr/bin:/bin")

	env := buildSanitizedChatEnv(map[string]string{
		"OPENAI_API_KEY": "flm_ephemeral",
		"OPENAI_BASE_URL": "http://127.0.0.1:9999/v1/openai",
	})

	joined := strings.Join(env, "\n")
	for _, forbidden := range []string{"ghp_secret_host", "op-secret", "sk-host-secret", "sk-ant-host-secret", "super-secret", "FACTORY_GITHUB_TOKEN", "FACTORY_OPERATORS_JSON"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("sanitized env leaked %q:\n%s", forbidden, joined)
		}
	}
	if !strings.Contains(joined, "OPENAI_API_KEY=flm_ephemeral") {
		t.Fatalf("expected ephemeral OPENAI_API_KEY in env:\n%s", joined)
	}
	if !strings.Contains(joined, "PATH=/usr/bin:/bin") {
		t.Fatalf("expected PATH preserved in env:\n%s", joined)
	}
}

type stubTokenIssuer struct {
	runIDs  []string
	revoked bool
}

func (s *stubTokenIssuer) IssueRunToken(runID string, _ llmproxy.Budget) (string, func()) {
	s.runIDs = append(s.runIDs, runID)
	return "flm_chat_tok_123", func() { s.revoked = true }
}

type stubExecAdapter struct {
	name    string
	lastInv harness.Invocation
	script  string
}

func (a *stubExecAdapter) Name() string { return a.name }
func (a *stubExecAdapter) BuildCommand(inv harness.Invocation) ([]string, error) {
	a.lastInv = inv
	return []string{"sh", "-c", a.script}, nil
}
func (a *stubExecAdapter) ParseOutput(stdout, _ []byte) (harness.Result, error) {
	return harness.Result{Output: string(stdout)}, nil
}

func TestExecHarnessRunner_TokenEnvEphemeralAndMarkerSuppression(t *testing.T) {
	t.Setenv("FACTORY_GITHUB_TOKEN", "ghp_must_not_leak")

	adapter := &stubExecAdapter{
		name: "claude-code",
		script: `printf 'TOK=%s\nLEAK=%s\n' "$FACTORY_LLM_TOKEN" "$FACTORY_GITHUB_TOKEN"
printf '{"type":"result","result":"Visible answer\\n<<<FACTORY_JSON>>>{\\"answer\\":\\"hidden\\"}"}\n'
printf 'should also be suppressed\n'`,
	}
	reg := harness.NewRegistry()
	if err := reg.Register(adapter); err != nil {
		t.Fatalf("Register: %v", err)
	}
	issuer := &stubTokenIssuer{}
	runner := &ExecHarnessRunner{
		Harnesses:   reg,
		TokenIssuer: issuer,
	}

	var chunks []string
	res, err := runner.Run(context.Background(), HarnessRequest{
		SessionID:        "sess-99",
		Harness:          "claude-code",
		HarnessSessionID: "old-codex-sess",
		ProxyBaseURL:     "http://127.0.0.1:4123",
		Prompt:           "hello",
		OnChunk: func(c string) {
			chunks = append(chunks, c)
		},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(issuer.runIDs) != 1 || issuer.runIDs[0] != "chat-sess-99" {
		t.Fatalf("issued runIDs = %v, want [chat-sess-99]", issuer.runIDs)
	}
	if !issuer.revoked {
		t.Fatalf("expected token to be revoked after Run")
	}
	if adapter.lastInv.PersistSession || adapter.lastInv.SessionID != "" {
		t.Fatalf("ephemeral WorkDir should disable PersistSession and SessionID, got persist=%v sid=%q", adapter.lastInv.PersistSession, adapter.lastInv.SessionID)
	}
	if adapter.lastInv.ProxyToken != "flm_chat_tok_123" {
		t.Fatalf("ProxyToken = %q, want flm_chat_tok_123", adapter.lastInv.ProxyToken)
	}
	if !strings.Contains(res.Output, "TOK=flm_chat_tok_123") {
		t.Fatalf("expected FACTORY_LLM_TOKEN in child env, output=%q", res.Output)
	}
	if strings.Contains(res.Output, "ghp_must_not_leak") {
		t.Fatalf("host secret leaked to child env: %q", res.Output)
	}
	streamed := strings.Join(chunks, "")
	if !strings.Contains(streamed, "Visible answer") {
		t.Fatalf("expected visible answer in streamed chunks, got %q", streamed)
	}
	if strings.Contains(streamed, "<<<FACTORY_JSON>>>") || strings.Contains(streamed, "hidden") || strings.Contains(streamed, "should also be suppressed") {
		t.Fatalf("marker or trailing content leaked to OnChunk: %q", streamed)
	}
	if !strings.Contains(res.Output, "<<<FACTORY_JSON>>>") {
		t.Fatalf("expected full raw output preserved for ParseOutput, got %q", res.Output)
	}
}

func TestSnapshotSecretRedaction_BoundaryAndTokens(t *testing.T) {
	// False positives on pat/auth must not trigger.
	for _, safe := range []string{"path", "socket_path", "pattern", "author", "auth_method"} {
		if isSecretKey(safe) {
			t.Fatalf("isSecretKey(%q) = true, want false", safe)
		}
	}
	for _, secret := range []string{"pat", "github_pat", "auth", "auth_token", "auth_header", "basic_auth", "api_key"} {
		if !isSecretKey(secret) {
			t.Fatalf("isSecretKey(%q) = false, want true", secret)
		}
	}

	ctx := context.Background()
	st := openTestStore(t)
	now := time.Now().UTC()
	_ = st.CreateRun(ctx, store.Run{ID: "run-sec", IssueNumber: 1, IssueTitle: "Sec", Status: "failed", CreatedAt: now, UpdatedAt: now})
	_ = st.SaveStep(ctx, store.Step{
		ID:          "step-sec",
		RunID:       "run-sec",
		StepName:    "code",
		Status:      "failed",
		StartedAt:   now,
		SummaryJSON: `{"err":"failed with ghp_secret123456 and sk-proj-abcd1234"}`,
	})
	_, _ = st.AppendEvent(ctx, store.Event{
		RunID:       "run-sec",
		EventType:   "log",
		PayloadJSON: `{"hdr":"Bearer my.jwt.token","aws":"AKIAIOSFODNN7EXAMPLE"}`,
		CreatedAt:   now,
	})
	_ = st.SetKnob(ctx, store.Knob{
		Key:       "notes",
		Value:     "github_pat_11ABCDefg",
		UpdatedAt: now,
	})

	cfg := &config.Config{
		APIVersion: "v1",
		Git: config.GitConfig{
			Signing: config.GitSigningConfig{
				KeyEnv: "-----BEGIN OPENSSH PRIVATE KEY-----",
			},
		},
		Plugins: []config.PluginDecl{
			{
				Name:   "ext",
				Source: "https://x-access-token:ghp_urlsecret@github.com/acme/plugin.git",
				Config: map[string]any{
					"socket_path": "/var/run/sock",
					"author":      "alice",
					"auth_method": "oauth",
					"auth_token":  "secret-tok",
				},
			},
		},
	}

	raw, err := BuildFactorySnapshot(ctx, st, cfg, nil)
	if err != nil {
		t.Fatalf("BuildFactorySnapshot: %v", err)
	}
	for _, leak := range []string{"ghp_secret123456", "sk-proj-abcd1234", "my.jwt.token", "AKIAIOSFODNN7EXAMPLE", "github_pat_11ABCDefg", "ghp_urlsecret", "BEGIN OPENSSH PRIVATE KEY", "secret-tok"} {
		if strings.Contains(raw, leak) {
			t.Fatalf("snapshot leaked secret %q:\n%s", leak, raw)
		}
	}
	for _, keep := range []string{"/var/run/sock", "alice", "oauth"} {
		if !strings.Contains(raw, keep) {
			t.Fatalf("snapshot over-redacted safe value %q:\n%s", keep, raw)
		}
	}
	// Ensure os.TempDir isn't unused if we didn't need it.
	_ = os.DevNull
}

type stubSandboxRunner struct {
	fn func(ctx context.Context, req sandbox.ExecRequest) (sandbox.ExecResult, error)
}

func (s *stubSandboxRunner) RunInSandbox(ctx context.Context, req sandbox.ExecRequest) (sandbox.ExecResult, error) {
	return s.fn(ctx, req)
}

func TestExecHarnessRunner_SandboxRunner(t *testing.T) {
	stateDir := t.TempDir()
	var gotReq sandbox.ExecRequest
	var promptContent string

	sb := &stubSandboxRunner{
		fn: func(ctx context.Context, req sandbox.ExecRequest) (sandbox.ExecResult, error) {
			gotReq = req
			b, err := os.ReadFile(filepath.Join(req.WorkspaceDir, "prompt.txt"))
			if err != nil {
				return sandbox.ExecResult{}, fmt.Errorf("read prompt.txt: %w", err)
			}
			promptContent = string(b)

			chunk1 := `{"type":"item.completed","item":{"type":"agent_message","text":"Hello "}}` + "\n"
			chunk2 := `{"type":"item.completed","item":{"type":"agent_message","text":"operator!"}}` + "\n"
			if req.OnOutput != nil {
				req.OnOutput("stdout", []byte(chunk1))
				req.OnOutput("stdout", []byte(chunk2))
				req.OnOutput("stderr", []byte("ignored stderr chunk\n"))
			}
			return sandbox.ExecResult{
				ExitCode: 0,
				Stdout:   chunk1 + chunk2,
			}, nil
		},
	}

	runner := &ExecHarnessRunner{
		Harnesses: harness.NewDefaultRegistry(),
		Sandbox:   sb,
		StateDir:  stateDir,
		Project:   "demo-proj",
		ConfigProvider: func() *config.Config {
			return &config.Config{
				Sandbox: config.SandboxConfig{
					Backend: "docker",
					WorkDir: "/workspace",
				},
			}
		},
	}

	var streamed strings.Builder
	res, err := runner.Run(context.Background(), HarnessRequest{
		SessionID: "chat-abc123",
		Harness:   "codex",
		Model:     "gpt-5-mini",
		Prompt:    "What failed?",
		OnChunk: func(chunk string) {
			streamed.WriteString(chunk)
		},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if promptContent != "What failed?" {
		t.Fatalf("promptContent = %q, want %q", promptContent, "What failed?")
	}
	if !strings.HasPrefix(gotReq.WorkspaceDir, filepath.Join(stateDir, "chat-tmp")) {
		t.Fatalf("WorkspaceDir = %q, want prefix %q", gotReq.WorkspaceDir, filepath.Join(stateDir, "chat-tmp"))
	}
	if gotReq.WorkDir != "/workspace" {
		t.Fatalf("WorkDir = %q, want /workspace", gotReq.WorkDir)
	}
	if !gotReq.DisableSigning {
		t.Fatalf("expected DisableSigning=true")
	}
	if !slices.Contains(gotReq.Command, "--sandbox") || !slices.Contains(gotReq.Command, "read-only") {
		t.Fatalf("expected --sandbox read-only in command %v", gotReq.Command)
	}
	if streamed.String() != "Hello operator!" {
		t.Fatalf("streamed = %q, want %q", streamed.String(), "Hello operator!")
	}
	if !strings.Contains(res.Output, "operator!") {
		t.Fatalf("res.Output = %q, want operator!", res.Output)
	}
}
