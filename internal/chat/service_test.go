package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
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
