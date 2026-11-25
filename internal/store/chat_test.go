package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/store"
)

func openTestChatStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("store.Open(:memory:) failed: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("st.Close() failed: %v", err)
		}
	})
	return st
}

func TestStore_ChatSessionLifecycleAndCascade(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestChatStore(t)

	// Empty list returns non-nil empty slice.
	initial, err := st.ListChatSessions(ctx, "", 0)
	if err != nil {
		t.Fatalf("ListChatSessions() initial failed: %v", err)
	}
	if len(initial) != 0 {
		t.Fatalf("expected 0 initial sessions, got %d", len(initial))
	}

	// Missing session returns ErrNotFound.
	if _, err := st.GetChatSession(ctx, "missing-session"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing session, got %v", err)
	}
	if err := st.UpdateChatSessionHarnessID(ctx, "missing-session", "h-1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on UpdateChatSessionHarnessID, got %v", err)
	}
	if err := st.DeleteChatSession(ctx, "missing-session"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on DeleteChatSession, got %v", err)
	}

	t0 := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(2 * time.Minute)

	// Create session with generated ID and default title.
	s1, err := st.CreateChatSession(ctx, store.ChatSession{
		ActorID:   "alice",
		CreatedAt: t0,
		UpdatedAt: t0,
	})
	if err != nil {
		t.Fatalf("CreateChatSession(s1) failed: %v", err)
	}
	if s1.ID == "" {
		t.Fatalf("expected generated session ID")
	}
	if s1.Title != "New chat" {
		t.Fatalf("expected default title 'New chat', got %q", s1.Title)
	}

	// Create second session for different actor with explicit ID and title.
	s2, err := st.CreateChatSession(ctx, store.ChatSession{
		ID:        "chat-explicit-2",
		Title:     "Why did run-42 fail?",
		ActorID:   "bob",
		CreatedAt: t1,
		UpdatedAt: t1,
	})
	if err != nil {
		t.Fatalf("CreateChatSession(s2) failed: %v", err)
	}
	if s2.ID != "chat-explicit-2" || s2.Title != "Why did run-42 fail?" {
		t.Fatalf("unexpected s2: %+v", s2)
	}

	// ListChatSessions orders newest updated_at first and supports actor/limit filtering.
	all, err := st.ListChatSessions(ctx, "", 0)
	if err != nil {
		t.Fatalf("ListChatSessions(all) failed: %v", err)
	}
	if len(all) != 2 || all[0].ID != s2.ID || all[1].ID != s1.ID {
		t.Fatalf("unexpected session ordering: %+v", all)
	}

	aliceOnly, err := st.ListChatSessions(ctx, "alice", 0)
	if err != nil {
		t.Fatalf("ListChatSessions(alice) failed: %v", err)
	}
	if len(aliceOnly) != 1 || aliceOnly[0].ID != s1.ID {
		t.Fatalf("expected only alice's session, got %+v", aliceOnly)
	}

	limited, err := st.ListChatSessions(ctx, "", 1)
	if err != nil {
		t.Fatalf("ListChatSessions(limit=1) failed: %v", err)
	}
	if len(limited) != 1 || limited[0].ID != s2.ID {
		t.Fatalf("expected 1 newest session, got %+v", limited)
	}

	// UpdateChatSessionHarnessID persists harness_session_id and bumps updated_at.
	if err := st.UpdateChatSessionHarnessID(ctx, s1.ID, "harness-abc"); err != nil {
		t.Fatalf("UpdateChatSessionHarnessID() failed: %v", err)
	}
	gotS1, err := st.GetChatSession(ctx, s1.ID)
	if err != nil {
		t.Fatalf("GetChatSession(s1) failed: %v", err)
	}
	if gotS1.HarnessSessionID != "harness-abc" {
		t.Fatalf("expected harness_session_id='harness-abc', got %q", gotS1.HarnessSessionID)
	}
	if !gotS1.UpdatedAt.After(t0) {
		t.Fatalf("expected updated_at to advance beyond %v, got %v", t0, gotS1.UpdatedAt)
	}

	// Append messages to s1 and verify cascade delete removes them.
	if _, err := st.AppendChatMessage(ctx, store.ChatMessage{
		SessionID: s1.ID,
		Role:      store.ChatRoleUser,
		Content:   "hello",
		CreatedAt: t1.Add(time.Minute),
	}); err != nil {
		t.Fatalf("AppendChatMessage() failed: %v", err)
	}

	if err := st.DeleteChatSession(ctx, s1.ID); err != nil {
		t.Fatalf("DeleteChatSession(s1) failed: %v", err)
	}
	if _, err := st.GetChatSession(ctx, s1.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	var remaining int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM chat_messages WHERE session_id = ?`, s1.ID).Scan(&remaining); err != nil {
		t.Fatalf("count remaining chat_messages failed: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("expected ON DELETE CASCADE to remove messages, got %d remaining", remaining)
	}
}

func TestStore_ChatMessagesValidationAndCitations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestChatStore(t)

	sess, err := st.CreateChatSession(ctx, store.ChatSession{
		ID:      "chat-msg-1",
		Title:   "Diagnostics",
		ActorID: "operator",
	})
	if err != nil {
		t.Fatalf("CreateChatSession() failed: %v", err)
	}

	// Reject invalid role and missing session.
	if _, err := st.AppendChatMessage(ctx, store.ChatMessage{
		SessionID: sess.ID,
		Role:      "system",
		Content:   "nope",
	}); err == nil {
		t.Fatalf("expected error for invalid role")
	}
	if _, err := st.AppendChatMessage(ctx, store.ChatMessage{
		SessionID: "no-such-session",
		Role:      store.ChatRoleUser,
		Content:   "nope",
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing session, got %v", err)
	}

	t0 := time.Date(2026, 11, 25, 11, 0, 0, 0, time.UTC)
	m1, err := st.AppendChatMessage(ctx, store.ChatMessage{
		SessionID: sess.ID,
		Role:      store.ChatRoleUser,
		Content:   "Why did run-99 fail?",
		CreatedAt: t0,
	})
	if err != nil {
		t.Fatalf("AppendChatMessage(user) failed: %v", err)
	}
	if m1.ID <= 0 || m1.Citations == nil || len(m1.Citations) != 0 {
		t.Fatalf("unexpected user message: %+v", m1)
	}

	t1 := t0.Add(5 * time.Second)
	m2, err := st.AppendChatMessage(ctx, store.ChatMessage{
		SessionID: sess.ID,
		Role:      store.ChatRoleAssistant,
		Content:   "Run run-99 failed at verify step.",
		Citations: []store.ChatCitation{
			{Kind: "run", ID: "run-99", RunID: "run-99", Label: "#99"},
			{Kind: "step", ID: "step-verify-1", RunID: "run-99", Label: "verify"},
		},
		Model:     "claude-haiku-4-5",
		TokensIn:  320,
		TokensOut: 85,
		CreatedAt: t1,
	})
	if err != nil {
		t.Fatalf("AppendChatMessage(assistant) failed: %v", err)
	}
	if m2.ID <= m1.ID {
		t.Fatalf("expected increasing message IDs, got m1=%d m2=%d", m1.ID, m2.ID)
	}

	gotSess, err := st.GetChatSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetChatSession() failed: %v", err)
	}
	if !gotSess.UpdatedAt.Equal(t1) {
		t.Fatalf("expected session updated_at = %v, got %v", t1, gotSess.UpdatedAt)
	}

	msgs, err := st.ListChatMessages(ctx, sess.ID, 0)
	if err != nil {
		t.Fatalf("ListChatMessages() failed: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(msgs))
	}
	if msgs[0].Role != store.ChatRoleUser || msgs[0].Content != "Why did run-99 fail?" {
		t.Fatalf("unexpected msgs[0]: %+v", msgs[0])
	}
	if msgs[1].Role != store.ChatRoleAssistant || msgs[1].Model != "claude-haiku-4-5" ||
		msgs[1].TokensIn != 320 || msgs[1].TokensOut != 85 ||
		len(msgs[1].Citations) != 2 || msgs[1].Citations[1].RunID != "run-99" {
		t.Fatalf("unexpected msgs[1]: %+v", msgs[1])
	}

	// Limit parameter caps returned messages.
	limited, err := st.ListChatMessages(ctx, sess.ID, 1)
	if err != nil {
		t.Fatalf("ListChatMessages(limit=1) failed: %v", err)
	}
	if len(limited) != 1 || limited[0].ID != m1.ID {
		t.Fatalf("expected 1 message (m1), got %+v", limited)
	}
}

func TestStore_FactoryQAReadHelpers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestChatStore(t)

	// Empty state checks.
	if _, err := st.GetLatestRunByStatus(ctx, ""); err == nil {
		t.Fatalf("expected error for empty status")
	}
	if _, err := st.GetLatestRunByStatus(ctx, "failed"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for empty runs, got %v", err)
	}
	recentEmpty, err := st.ListRecentEvents(ctx, 10)
	if err != nil {
		t.Fatalf("ListRecentEvents(empty) failed: %v", err)
	}
	if len(recentEmpty) != 0 {
		t.Fatalf("expected 0 events, got %d", len(recentEmpty))
	}
	summaryEmpty, err := st.SummarizeLLMUsage(ctx, time.Time{})
	if err != nil {
		t.Fatalf("SummarizeLLMUsage(empty) failed: %v", err)
	}
	if summaryEmpty.TotalRequests != 0 || len(summaryEmpty.ByProviderModel) != 0 || len(summaryEmpty.ByStep) != 0 {
		t.Fatalf("expected empty summary, got %+v", summaryEmpty)
	}

	base := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

	// Seed runs with same status at different updated_at times (including sub-second RFC3339Nano variance).
	if err := st.CreateRun(ctx, store.Run{
		ID:          "run-fail-old",
		IssueNumber: 101,
		IssueTitle:  "Older failure",
		IssueURL:    "https://github.com/acme/repo/issues/101",
		Branch:      "factory/101",
		Status:      "failed",
		CurrentStep: "verify",
		CreatedAt:   base,
		UpdatedAt:   base.Add(500 * time.Millisecond),
	}); err != nil {
		t.Fatalf("CreateRun(old) failed: %v", err)
	}
	if err := st.CreateRun(ctx, store.Run{
		ID:          "run-fail-new",
		IssueNumber: 102,
		IssueTitle:  "Newer failure",
		IssueURL:    "https://github.com/acme/repo/issues/102",
		Branch:      "factory/102",
		Status:      "failed",
		CurrentStep: "build",
		CreatedAt:   base.Add(time.Second),
		UpdatedAt:   base.Add(2 * time.Second),
	}); err != nil {
		t.Fatalf("CreateRun(new) failed: %v", err)
	}
	if err := st.CreateRun(ctx, store.Run{
		ID:          "run-running",
		IssueNumber: 103,
		IssueTitle:  "Active run",
		IssueURL:    "https://github.com/acme/repo/issues/103",
		Branch:      "factory/103",
		Status:      "running",
		CurrentStep: "review",
		CreatedAt:   base.Add(3 * time.Second),
		UpdatedAt:   base.Add(3 * time.Second),
	}); err != nil {
		t.Fatalf("CreateRun(running) failed: %v", err)
	}

	latestFailed, err := st.GetLatestRunByStatus(ctx, "failed")
	if err != nil {
		t.Fatalf("GetLatestRunByStatus(failed) failed: %v", err)
	}
	if latestFailed.ID != "run-fail-new" {
		t.Fatalf("expected run-fail-new, got %q", latestFailed.ID)
	}

	// Seed steps for LLM usage step_name join.
	if err := st.SaveStep(ctx, store.Step{
		ID:        "step-build-102",
		RunID:     "run-fail-new",
		StepName:  "build",
		Status:    "failed",
		StartedAt: base,
	}); err != nil {
		t.Fatalf("SaveStep(build) failed: %v", err)
	}
	if err := st.SaveStep(ctx, store.Step{
		ID:        "step-review-103",
		RunID:     "run-running",
		StepName:  "review",
		Status:    "running",
		StartedAt: base,
	}); err != nil {
		t.Fatalf("SaveStep(review) failed: %v", err)
	}

	// Seed events across runs + system event and verify ListRecentEvents returns newest first.
	ev1ID, err := st.AppendEvent(ctx, store.Event{
		EventType: "factory_started",
		ActorType: "system",
		ActorID:   "daemon",
		CreatedAt: base,
	})
	if err != nil {
		t.Fatalf("AppendEvent(1) failed: %v", err)
	}
	ev2ID, err := st.AppendEvent(ctx, store.Event{
		RunID:     "run-fail-new",
		StepID:    "step-build-102",
		EventType: "run_failed",
		ActorType: "system",
		ActorID:   "orchestrator",
		CreatedAt: base.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("AppendEvent(2) failed: %v", err)
	}
	ev3ID, err := st.AppendEvent(ctx, store.Event{
		RunID:     "run-running",
		EventType: "run_preempted",
		ActorType: "system",
		ActorID:   "scheduler",
		CreatedAt: base.Add(2 * time.Second),
	})
	if err != nil {
		t.Fatalf("AppendEvent(3) failed: %v", err)
	}

	recent, err := st.ListRecentEvents(ctx, 2)
	if err != nil {
		t.Fatalf("ListRecentEvents(2) failed: %v", err)
	}
	if len(recent) != 2 || recent[0].ID != ev3ID || recent[1].ID != ev2ID {
		t.Fatalf("expected newest 2 events [%d, %d], got %+v", ev3ID, ev2ID, recent)
	}
	allEvents, err := st.ListRecentEvents(ctx, 10)
	if err != nil {
		t.Fatalf("ListRecentEvents(10) failed: %v", err)
	}
	if len(allEvents) != 3 || allEvents[2].ID != ev1ID || allEvents[2].RunID != "" {
		t.Fatalf("expected oldest system event at index 2, got %+v", allEvents)
	}

	// Seed LLM requests: one outside window, two inside window (with sub-second boundary check).
	if _, err := st.RecordLLMRequest(ctx, store.LLMRequest{
		RunID:            "run-fail-old",
		Provider:         "anthropic",
		Model:            "claude-haiku-4-5",
		StatusCode:       200,
		TokensIn:         999,
		TokensOut:        111,
		EstimatedCostUSD: 0.99,
		CreatedAt:        base.Add(-2 * time.Hour),
	}); err != nil {
		t.Fatalf("RecordLLMRequest(old) failed: %v", err)
	}
	if _, err := st.RecordLLMRequest(ctx, store.LLMRequest{
		RunID:               "run-fail-new",
		StepID:              "step-build-102",
		Provider:            "anthropic",
		Model:               "claude-sonnet-4-6",
		StatusCode:          200,
		TokensIn:            1000,
		TokensOut:           200,
		CacheReadTokens:     500,
		CacheCreationTokens: 100,
		CacheHit:            true,
		EstimatedCostUSD:    0.025,
		CreatedAt:           base.Add(500 * time.Millisecond),
	}); err != nil {
		t.Fatalf("RecordLLMRequest(build) failed: %v", err)
	}
	if _, err := st.RecordLLMRequest(ctx, store.LLMRequest{
		RunID:            "run-running",
		StepID:           "step-review-103",
		Provider:         "openai",
		Model:            "gpt-5-mini",
		StatusCode:       429,
		TokensIn:         300,
		TokensOut:        0,
		EstimatedCostUSD: 0.005,
		Error:            "rate limited",
		CreatedAt:        base.Add(time.Second),
	}); err != nil {
		t.Fatalf("RecordLLMRequest(review) failed: %v", err)
	}

	// Query since base (exact second without sub-second) must include base+500ms and exclude base-2h.
	summary, err := st.SummarizeLLMUsage(ctx, base)
	if err != nil {
		t.Fatalf("SummarizeLLMUsage(base) failed: %v", err)
	}
	if summary.TotalRequests != 2 || summary.ErrorRequests != 1 {
		t.Fatalf("unexpected request counts: %+v", summary)
	}
	if summary.TokensIn != 1300 || summary.TokensOut != 200 || summary.CacheReadTokens != 500 || summary.CacheCreationTokens != 100 || summary.CacheHits != 1 {
		t.Fatalf("unexpected token totals: %+v", summary)
	}
	if summary.EstimatedCostUSD < 0.0299 || summary.EstimatedCostUSD > 0.0301 {
		t.Fatalf("unexpected cost total: %v", summary.EstimatedCostUSD)
	}
	if len(summary.ByProviderModel) != 2 {
		t.Fatalf("expected 2 provider/model groups, got %+v", summary.ByProviderModel)
	}
	if summary.ByProviderModel[0].Provider != "anthropic" || summary.ByProviderModel[0].Model != "claude-sonnet-4-6" {
		t.Fatalf("expected highest-cost provider/model first, got %+v", summary.ByProviderModel)
	}
	if len(summary.ByStep) != 2 {
		t.Fatalf("expected 2 step groups, got %+v", summary.ByStep)
	}
	if summary.ByStep[0].StepName != "build" || summary.ByStep[1].StepName != "review" {
		t.Fatalf("unexpected step breakdown order: %+v", summary.ByStep)
	}

	// Zero since includes all requests including the older -2h request.
	summaryAll, err := st.SummarizeLLMUsage(ctx, time.Time{})
	if err != nil {
		t.Fatalf("SummarizeLLMUsage(zero) failed: %v", err)
	}
	if summaryAll.TotalRequests != 3 || summaryAll.TokensIn != 2299 {
		t.Fatalf("expected all 3 requests (2299 tokens_in), got %+v", summaryAll)
	}
}
