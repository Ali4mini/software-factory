package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/chat"
	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/store"
)

type chatTestPluginCaller struct{}

func (chatTestPluginCaller) Call(_ context.Context, pluginName, method string, params, out any) error {
	if pluginName == "github" {
		return errors.New("github unavailable")
	}
	if method != pluginhost.MethodAgentRun {
		return nil
	}
	p, ok := params.(pluginhost.AgentRunParams)
	if !ok {
		return errors.New("unexpected params type")
	}
	resPtr, ok := out.(*pluginhost.AgentRunResult)
	if !ok {
		return errors.New("unexpected out type")
	}
	switch p.Mode {
	case "prepare":
		*resPtr = pluginhost.AgentRunResult{
			Status: "done",
			Prompt: "prepared: " + p.ChatMessage,
		}
	case "parse":
		*resPtr = pluginhost.AgentRunResult{
			Status:     "done",
			ChatAnswer: "Run-1 failed in verify.",
			ChatCitations: []pluginhost.ChatCitation{
				{Kind: "run", ID: "run-1", RunID: "run-1", Label: "run-1"},
			},
		}
	}
	return nil
}

type sseEvent struct {
	Event string
	Data  string
}

func readSSEEvents(t *testing.T, body io.Reader) []sseEvent {
	t.Helper()
	scanner := bufio.NewScanner(body)
	var events []sseEvent
	var cur sseEvent
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if cur.Event != "" || cur.Data != "" {
				events = append(events, cur)
				cur = sseEvent{}
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if v, ok := strings.CutPrefix(line, "event:"); ok {
			cur.Event = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "data:"); ok {
			if cur.Data != "" {
				cur.Data += "\n"
			}
			cur.Data += strings.TrimSpace(v)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read SSE stream: %v", err)
	}
	if cur.Event != "" || cur.Data != "" {
		events = append(events, cur)
	}
	return events
}

func newChatTestServer(t *testing.T, chatSvc ChatService) (*Server, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := &config.Config{
		Project: config.ProjectConfig{Name: "test-factory", Repo: "org/repo"},
		Chat:    config.ChatConfig{Enabled: true, Plugin: "chat"},
	}

	srv := NewServer(ServerDeps{
		Config: cfg,
		Store:  st,
		Chat:   chatSvc,
		Operators: map[string]Operator{
			"op-a-tok": {ActorID: "alice", Role: RoleOperator},
			"op-b-tok": {ActorID: "bob", Role: RoleOperator},
			"herm-tok": {ActorID: "hermes", Role: RoleHermes},
		},
	})
	return srv, st
}

func doChatReq(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, reader)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestChatEndpoints_AuthAndRoleEnforcement(t *testing.T) {
	srv, _ := newChatTestServer(t, nil)
	h := srv.Handler()

	endpoints := []struct {
		method string
		path   string
	}{
		{"GET", "/api/v1/chat/sessions"},
		{"POST", "/api/v1/chat/sessions"},
		{"GET", "/api/v1/chat/sessions/chat-1"},
		{"GET", "/api/v1/chat/sessions/chat-1/messages"},
		{"DELETE", "/api/v1/chat/sessions/chat-1"},
		{"POST", "/api/v1/chat/sessions/chat-1/messages"},
	}

	for _, ep := range endpoints {
		unauth := doChatReq(t, h, ep.method, ep.path, "", nil)
		if unauth.Code != http.StatusUnauthorized {
			t.Errorf("%s %s unauth status = %d, want 401", ep.method, ep.path, unauth.Code)
		}

		hermes := doChatReq(t, h, ep.method, ep.path, "herm-tok", nil)
		if hermes.Code != http.StatusForbidden {
			t.Errorf("%s %s hermes status = %d, want 403", ep.method, ep.path, hermes.Code)
		}
	}
}

func TestChatSessions_CRUDAndOwnership(t *testing.T) {
	srv, _ := newChatTestServer(t, nil)
	h := srv.Handler()

	// Create default session for alice.
	rec := doChatReq(t, h, "POST", "/api/v1/chat/sessions", "op-a-tok", nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /sessions status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var s1 store.ChatSession
	if err := json.Unmarshal(rec.Body.Bytes(), &s1); err != nil {
		t.Fatalf("unmarshal s1: %v", err)
	}
	if s1.ID == "" || s1.Title != "New chat" || s1.ActorID != "alice" {
		t.Fatalf("unexpected s1: %+v", s1)
	}

	// Create titled session for alice.
	rec = doChatReq(t, h, "POST", "/api/v1/chat/sessions", "op-a-tok", map[string]string{"title": "Debug run-1"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /sessions titled status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var s2 store.ChatSession
	if err := json.Unmarshal(rec.Body.Bytes(), &s2); err != nil {
		t.Fatalf("unmarshal s2: %v", err)
	}
	if s2.Title != "Debug run-1" {
		t.Fatalf("s2.Title = %q, want Debug run-1", s2.Title)
	}

	// List for alice -> 2 sessions; list for bob -> 0 sessions.
	rec = doChatReq(t, h, "GET", "/api/v1/chat/sessions", "op-a-tok", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /sessions alice status = %d", rec.Code)
	}
	var listAlice ListChatSessionsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &listAlice); err != nil {
		t.Fatalf("unmarshal listAlice: %v", err)
	}
	if len(listAlice.Sessions) != 2 {
		t.Fatalf("alice sessions = %d, want 2", len(listAlice.Sessions))
	}

	rec = doChatReq(t, h, "GET", "/api/v1/chat/sessions", "op-b-tok", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /sessions bob status = %d", rec.Code)
	}
	var listBob ListChatSessionsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &listBob); err != nil {
		t.Fatalf("unmarshal listBob: %v", err)
	}
	if len(listBob.Sessions) != 0 {
		t.Fatalf("bob sessions = %d, want 0", len(listBob.Sessions))
	}

	// Cross-operator access is forbidden.
	if rec := doChatReq(t, h, "GET", "/api/v1/chat/sessions/"+s1.ID, "op-b-tok", nil); rec.Code != http.StatusForbidden {
		t.Errorf("bob GET alice session status = %d, want 403", rec.Code)
	}
	if rec := doChatReq(t, h, "DELETE", "/api/v1/chat/sessions/"+s1.ID, "op-b-tok", nil); rec.Code != http.StatusForbidden {
		t.Errorf("bob DELETE alice session status = %d, want 403", rec.Code)
	}

	// Owner GET detail via /messages.
	rec = doChatReq(t, h, "GET", "/api/v1/chat/sessions/"+s1.ID+"/messages", "op-a-tok", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("alice GET session messages status = %d", rec.Code)
	}
	var detail ChatSessionDetailResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("unmarshal detail: %v", err)
	}
	if detail.Session.ID != s1.ID || len(detail.Messages) != 0 {
		t.Fatalf("unexpected detail: %+v", detail)
	}

	// Owner DELETE.
	rec = doChatReq(t, h, "DELETE", "/api/v1/chat/sessions/"+s1.ID, "op-a-tok", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("alice DELETE session status = %d, want 204", rec.Code)
	}
	if rec := doChatReq(t, h, "GET", "/api/v1/chat/sessions/"+s1.ID+"/messages", "op-a-tok", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("GET deleted session messages status = %d, want 404", rec.Code)
	}
}

func TestChatMessages_SSEStreamingAndPersistence(t *testing.T) {
	srv, st := newChatTestServer(t, nil)
	chatSvc := chat.NewService(chat.ServiceDeps{
		Store:   st,
		Config:  srv.currentConfig(),
		Plugins: chatTestPluginCaller{},
		Runner: chat.HarnessRunnerFunc(func(_ context.Context, req chat.HarnessRequest) (chat.HarnessResponse, error) {
			if req.OnChunk != nil {
				req.OnChunk("Hello ")
				req.OnChunk("operator")
			}
			return chat.HarnessResponse{
				Output:    "Run-1 failed in verify.",
				SessionID: "harness-sess-1",
				TokensIn:  120,
				TokensOut: 45,
			}, nil
		}),
	})
	srv.chat = chatSvc

	sess, err := st.CreateChatSession(t.Context(), store.ChatSession{
		Title:   "Stream test",
		ActorID: "alice",
	})
	if err != nil {
		t.Fatalf("CreateChatSession: %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	reqBody, _ := json.Marshal(PostChatMessageRequest{Content: "Why did run-1 fail?"})
	req, err := http.NewRequest("POST", ts.URL+"/api/v1/chat/sessions/"+sess.ID+"/messages", bytes.NewReader(reqBody))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "Bearer op-a-tok")
	req.Header.Set("Content-Type", "application/json")

	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST message status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}

	events := readSSEEvents(t, resp.Body)
	if len(events) != 4 {
		t.Fatalf("got %d SSE events, want 4: %+v", len(events), events)
	}
	if events[0].Event != "user_message" {
		t.Fatalf("event[0] = %q, want user_message", events[0].Event)
	}
	var userMsg store.ChatMessage
	if err := json.Unmarshal([]byte(events[0].Data), &userMsg); err != nil {
		t.Fatalf("unmarshal user_message: %v", err)
	}
	if userMsg.Role != store.ChatRoleUser || userMsg.Content != "Why did run-1 fail?" {
		t.Fatalf("unexpected user_message: %+v", userMsg)
	}

	if events[1].Event != "delta" || events[2].Event != "delta" {
		t.Fatalf("events[1..2] = %q, %q, want delta, delta", events[1].Event, events[2].Event)
	}
	var d1, d2 map[string]string
	_ = json.Unmarshal([]byte(events[1].Data), &d1)
	_ = json.Unmarshal([]byte(events[2].Data), &d2)
	if d1["text"] != "Hello " || d2["text"] != "operator" {
		t.Fatalf("deltas = %v, %v", d1, d2)
	}

	if events[3].Event != "done" {
		t.Fatalf("event[3] = %q, want done", events[3].Event)
	}
	var assistantMsg store.ChatMessage
	if err := json.Unmarshal([]byte(events[3].Data), &assistantMsg); err != nil {
		t.Fatalf("unmarshal done: %v", err)
	}
	if assistantMsg.Role != store.ChatRoleAssistant || assistantMsg.Content != "Run-1 failed in verify." {
		t.Fatalf("unexpected assistantMsg: %+v", assistantMsg)
	}
	if len(assistantMsg.Citations) != 1 || assistantMsg.Citations[0].ID != "run-1" {
		t.Fatalf("unexpected citations: %+v", assistantMsg.Citations)
	}

	// Verify persisted messages via GET /api/v1/chat/sessions/{id}/messages.
	rec := doChatReq(t, srv.Handler(), "GET", "/api/v1/chat/sessions/"+sess.ID+"/messages", "op-a-tok", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET session messages status = %d", rec.Code)
	}
	var detail ChatSessionDetailResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("unmarshal detail: %v", err)
	}
	if len(detail.Messages) != 2 {
		t.Fatalf("persisted messages = %d, want 2", len(detail.Messages))
	}
}

func TestChatMessages_ErrorsAndSSEErrorEvent(t *testing.T) {
	srv, st := newChatTestServer(t, nil)
	h := srv.Handler()

	// Unconfigured chat service -> 503.
	rec := doChatReq(t, h, "POST", "/api/v1/chat/sessions/chat-1/messages", "op-a-tok", PostChatMessageRequest{Content: "hi"})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured chat status = %d, want 503", rec.Code)
	}

	// Wire failing harness runner.
	srv.chat = chat.NewService(chat.ServiceDeps{
		Store:   st,
		Config:  srv.currentConfig(),
		Plugins: chatTestPluginCaller{},
		Runner: chat.HarnessRunnerFunc(func(_ context.Context, _ chat.HarnessRequest) (chat.HarnessResponse, error) {
			return chat.HarnessResponse{}, errors.New("harness crashed")
		}),
	})

	// Empty content -> 400.
	rec = doChatReq(t, h, "POST", "/api/v1/chat/sessions/chat-1/messages", "op-a-tok", PostChatMessageRequest{Content: "   "})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty content status = %d, want 400", rec.Code)
	}

	// Missing session -> 404.
	rec = doChatReq(t, h, "POST", "/api/v1/chat/sessions/does-not-exist/messages", "op-a-tok", PostChatMessageRequest{Content: "hi"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing session status = %d, want 404", rec.Code)
	}

	// Existing session with failing runner -> 200 SSE with user_message + error event.
	sess, err := st.CreateChatSession(t.Context(), store.ChatSession{Title: "Err test", ActorID: "alice"})
	if err != nil {
		t.Fatalf("CreateChatSession: %v", err)
	}
	rec = doChatReq(t, h, "POST", "/api/v1/chat/sessions/"+sess.ID+"/messages", "op-a-tok", PostChatMessageRequest{Content: "hi"})
	if rec.Code != http.StatusOK {
		t.Fatalf("SSE error test status = %d, want 200", rec.Code)
	}
	events := readSSEEvents(t, rec.Body)
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(events), events)
	}
	if events[0].Event != "user_message" || events[1].Event != "error" {
		t.Fatalf("events = %+v, want [user_message, error]", events)
	}
	var errPayload map[string]string
	if err := json.Unmarshal([]byte(events[1].Data), &errPayload); err != nil {
		t.Fatalf("unmarshal error event: %v", err)
	}
	if !strings.Contains(errPayload["error"], "harness crashed") {
		t.Fatalf("error payload = %v, want harness crashed", errPayload)
	}
}
