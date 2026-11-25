package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Ali4mini/software-factory/internal/chat"
	"github.com/Ali4mini/software-factory/internal/store"
)

const (
	defaultChatSessionLimit = 50
	maxChatSessionLimit     = 200
)

// ChatService abstracts the subset of *chat.Service consumed by the HTTP API.
type ChatService interface {
	SendMessage(ctx context.Context, req chat.SendMessageRequest) (*chat.SendMessageResult, error)
}

var _ ChatService = (*chat.Service)(nil)

// ListChatSessionsResponse is returned by GET /api/v1/chat/sessions.
type ListChatSessionsResponse struct {
	Sessions []store.ChatSession `json:"sessions"`
}

// CreateChatSessionRequest is the optional JSON payload for POST /api/v1/chat/sessions.
type CreateChatSessionRequest struct {
	Title string `json:"title"`
}

// ChatSessionDetailResponse is returned by GET /api/v1/chat/sessions/{id}.
type ChatSessionDetailResponse struct {
	Session  store.ChatSession   `json:"session"`
	Messages []store.ChatMessage `json:"messages"`
}

// PostChatMessageRequest is the JSON payload for POST /api/v1/chat/sessions/{id}/messages.
type PostChatMessageRequest struct {
	Content string `json:"content"`
}

func (s *Server) registerChatRoutes() {
	guard := func(fn http.HandlerFunc) http.Handler {
		return s.RequireAuth(RequireRole(RoleOperator)(fn))
	}
	s.mux.Handle("GET /api/v1/chat/sessions", guard(s.handleListChatSessions))
	s.mux.Handle("POST /api/v1/chat/sessions", guard(s.handleCreateChatSession))
	s.mux.Handle("GET /api/v1/chat/sessions/{id}", guard(s.handleGetChatSession))
	s.mux.Handle("GET /api/v1/chat/sessions/{id}/messages", guard(s.handleGetChatSession))
	s.mux.Handle("DELETE /api/v1/chat/sessions/{id}", guard(s.handleDeleteChatSession))
	s.mux.Handle("POST /api/v1/chat/sessions/{id}/messages", guard(s.handlePostChatMessage))
}

func (s *Server) handleListChatSessions(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}

	limit := defaultChatSessionLimit
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		if n > maxChatSessionLimit {
			n = maxChatSessionLimit
		}
		limit = n
	}

	op, _ := OperatorFromContext(r.Context())
	sessions, err := s.store.ListChatSessions(r.Context(), op.ActorID, limit)
	if err != nil {
		s.logger.Error("list chat sessions failed", "actor_id", op.ActorID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list chat sessions")
		return
	}
	if sessions == nil {
		sessions = []store.ChatSession{}
	}

	writeJSON(w, http.StatusOK, ListChatSessionsResponse{Sessions: sessions})
}

func (s *Server) handleCreateChatSession(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}

	var req CreateChatSessionRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxSubmitBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}

	op, _ := OperatorFromContext(r.Context())
	sess, err := s.store.CreateChatSession(r.Context(), store.ChatSession{
		Title:   strings.TrimSpace(req.Title),
		ActorID: op.ActorID,
	})
	if err != nil {
		s.logger.Error("create chat session failed", "actor_id", op.ActorID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create chat session")
		return
	}

	writeJSON(w, http.StatusCreated, sess)
}

func (s *Server) handleGetChatSession(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}

	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "session id is required")
		return
	}

	limit := 0
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "limit must be a non-negative integer")
			return
		}
		limit = n
	}

	sess, err := s.store.GetChatSession(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "chat session not found")
			return
		}
		s.logger.Error("get chat session failed", "session_id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load chat session")
		return
	}

	op, _ := OperatorFromContext(r.Context())
	if sess.ActorID != "" && op.ActorID != "" && sess.ActorID != op.ActorID {
		writeError(w, http.StatusForbidden, "forbidden: chat session belongs to another operator")
		return
	}

	msgs, err := s.store.ListChatMessages(r.Context(), id, limit)
	if err != nil {
		s.logger.Error("list chat messages failed", "session_id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list chat messages")
		return
	}
	if msgs == nil {
		msgs = []store.ChatMessage{}
	}

	writeJSON(w, http.StatusOK, ChatSessionDetailResponse{
		Session:  *sess,
		Messages: msgs,
	})
}

func (s *Server) handleDeleteChatSession(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}

	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "session id is required")
		return
	}

	sess, err := s.store.GetChatSession(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "chat session not found")
			return
		}
		s.logger.Error("get chat session for delete failed", "session_id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load chat session")
		return
	}

	op, _ := OperatorFromContext(r.Context())
	if sess.ActorID != "" && op.ActorID != "" && sess.ActorID != op.ActorID {
		writeError(w, http.StatusForbidden, "forbidden: chat session belongs to another operator")
		return
	}

	if err := s.store.DeleteChatSession(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "chat session not found")
			return
		}
		s.logger.Error("delete chat session failed", "session_id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to delete chat session")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePostChatMessage(w http.ResponseWriter, r *http.Request) {
	if s.chat == nil {
		writeError(w, http.StatusServiceUnavailable, "chat service not configured")
		return
	}

	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "session id is required")
		return
	}

	var req PostChatMessageRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxSubmitBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	content := strings.TrimSpace(req.Content)
	if content == "" {
		writeError(w, http.StatusBadRequest, "message content is required")
		return
	}

	op, _ := OperatorFromContext(r.Context())
	if s.store != nil {
		sess, err := s.store.GetChatSession(r.Context(), id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "chat session not found")
				return
			}
			s.logger.Error("get chat session for message failed", "session_id", id, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to load chat session")
			return
		}
		if sess.ActorID != "" && op.ActorID != "" && sess.ActorID != op.ActorID {
			writeError(w, http.StatusForbidden, "forbidden: chat session belongs to another operator")
			return
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	rc := http.NewResponseController(w)
	_ = rc.Flush()

	var sseMu sync.Mutex
	emitSSE := func(eventName string, payload any) {
		data, err := json.Marshal(payload)
		if err != nil {
			return
		}
		sseMu.Lock()
		defer sseMu.Unlock()
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", sanitizeSSEField(eventName), data)
		_ = rc.Flush()
	}

	var userMsgEmitted atomic.Bool
	res, err := s.chat.SendMessage(r.Context(), chat.SendMessageRequest{
		SessionID: id,
		ActorID:   op.ActorID,
		Content:   content,
		OnUserMessage: func(msg *store.ChatMessage) {
			if msg != nil {
				userMsgEmitted.Store(true)
				emitSSE("user_message", msg)
			}
		},
		OnChunk: func(chunk string) {
			if chunk != "" {
				emitSSE("delta", map[string]string{"text": chunk})
			}
		},
	})
	if err != nil {
		emitSSE("error", map[string]string{"error": err.Error()})
		return
	}

	if !userMsgEmitted.Load() && res != nil && res.UserMessage != nil {
		emitSSE("user_message", res.UserMessage)
	}
	if res != nil && res.AssistantMessage != nil {
		emitSSE("done", res.AssistantMessage)
	} else {
		emitSSE("done", map[string]any{})
	}
}
