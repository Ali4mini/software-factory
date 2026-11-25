package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/internal/livelog"
	"github.com/Ali4mini/software-factory/internal/store"
)

func (s *Server) handleRunLive(w http.ResponseWriter, r *http.Request) {
	runID := strings.TrimSpace(r.PathValue("id"))
	if runID == "" {
		writeError(w, http.StatusBadRequest, "run id is required")
		return
	}
	if s.store != nil {
		if _, err := s.store.GetRun(r.Context(), runID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "run not found")
				return
			}
			writeError(w, http.StatusInternalServerError, "failed to load run")
			return
		}
	}

	var afterSeq int64
	if rawHeader := strings.TrimSpace(r.Header.Get("Last-Event-ID")); rawHeader != "" {
		if n, err := strconv.ParseInt(rawHeader, 10, 64); err == nil && n >= 0 {
			afterSeq = n
		}
	} else if rawAfter := strings.TrimSpace(r.URL.Query().Get("after_seq")); rawAfter != "" {
		if n, err := strconv.ParseInt(rawAfter, 10, 64); err == nil && n >= 0 {
			afterSeq = n
		}
	}

	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("format")), "json") {
		if s.liveLogs == nil {
			writeJSON(w, http.StatusOK, livelog.Snapshot{RunID: runID, Entries: []livelog.Entry{}})
			return
		}
		writeJSON(w, http.StatusOK, s.liveLogs.Snapshot(runID, afterSeq))
		return
	}

	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if s.liveLogs == nil {
		snap := livelog.Snapshot{RunID: runID, Entries: []livelog.Entry{}}
		if payload, err := json.Marshal(snap); err == nil {
			_, _ = fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", payload)
		}
		if flusher != nil {
			flusher.Flush()
		}
		return
	}

	snap, ch, unsub := s.liveLogs.Subscribe(runID, afterSeq)
	defer unsub()

	if payload, err := json.Marshal(snap); err == nil {
		if _, err := fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", payload); err != nil {
			return
		}
		if flusher != nil {
			flusher.Flush()
		}
	}
	var lastSeq int64 = afterSeq
	if len(snap.Entries) > 0 {
		lastSeq = snap.Entries[len(snap.Entries)-1].Seq
	}

	heartbeatInterval := s.sseHeartbeatInterval
	if heartbeatInterval <= 0 {
		heartbeatInterval = 15 * time.Second
	}
	heartbeatTicker := time.NewTicker(heartbeatInterval)
	defer heartbeatTicker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case entry, ok := <-ch:
			if !ok {
				return
			}
			if entry.Seq <= lastSeq {
				continue
			}
			payload, err := json.Marshal(entry)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "id: %d\nevent: log\ndata: %s\n\n", entry.Seq, payload); err != nil {
				return
			}
			lastSeq = entry.Seq
			if flusher != nil {
				flusher.Flush()
			}
		case <-heartbeatTicker.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}
