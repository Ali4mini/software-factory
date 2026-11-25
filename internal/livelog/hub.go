package livelog

import (
	"bytes"
	"sync"
	"time"
)

const (
	defaultMaxEntriesPerRun = 1500
	defaultMaxBytesPerRun   = 1024 * 1024 // 1 MiB
	defaultMaxLineBytes     = 64 * 1024   // 64 KiB
	defaultInactiveTTL      = 15 * time.Minute
	subscriberBufferSize    = 256
)

// Entry represents a single streamed line or system marker for a run.
type Entry struct {
	Seq       int64     `json:"seq"`
	RunID     string    `json:"run_id"`
	StepID    string    `json:"step_id,omitempty"`
	StepName  string    `json:"step_name,omitempty"`
	Stream    string    `json:"stream"` // "stdout", "stderr", "system"
	Text      string    `json:"text"`
	Timestamp time.Time `json:"timestamp"`
}

// Snapshot is a point-in-time view of a run's live execution log.
type Snapshot struct {
	RunID     string    `json:"run_id"`
	StepID    string    `json:"step_id,omitempty"`
	StepName  string    `json:"step_name,omitempty"`
	Harness   string    `json:"harness,omitempty"`
	Model     string    `json:"model,omitempty"`
	Active    bool      `json:"active"`
	ExitCode  *int      `json:"exit_code,omitempty"`
	StartedAt time.Time `json:"started_at,omitempty"`
	EndedAt   time.Time `json:"ended_at,omitempty"`
	Entries   []Entry   `json:"entries"`
}

type runBuffer struct {
	runID     string
	stepID    string
	stepName  string
	harness   string
	model     string
	active    bool
	exitCode  *int
	startedAt time.Time
	endedAt   time.Time

	nextSeq    int64
	entries    []Entry
	totalBytes int

	partialStdout bytes.Buffer
	partialStderr bytes.Buffer

	subs map[uint64]chan Entry
}

// Hub manages bounded in-memory live log streams keyed by run ID.
type Hub struct {
	mu         sync.Mutex
	runs       map[string]*runBuffer
	nextSubID  uint64
	maxEntries int
	maxBytes   int
}

// NewHub creates a new live log Hub with default bounded buffers.
func NewHub() *Hub {
	return &Hub{
		runs:       make(map[string]*runBuffer),
		maxEntries: defaultMaxEntriesPerRun,
		maxBytes:   defaultMaxBytesPerRun,
	}
}

func (h *Hub) getOrCreateLocked(runID string) *runBuffer {
	rb, ok := h.runs[runID]
	if !ok {
		rb = &runBuffer{
			runID: runID,
			subs:  make(map[uint64]chan Entry),
		}
		h.runs[runID] = rb
	}
	return rb
}

func (h *Hub) pruneInactiveLocked(now time.Time) {
	for id, rb := range h.runs {
		if rb.active || len(rb.subs) > 0 {
			continue
		}
		if !rb.endedAt.IsZero() && now.Sub(rb.endedAt) > defaultInactiveTTL {
			delete(h.runs, id)
		}
	}
}

// StartStep marks a new step as active for runID, clearing previous step lines
// while preserving active subscribers.
func (h *Hub) StartStep(runID, stepID, stepName, harness, model string) {
	if h == nil || runID == "" {
		return
	}
	now := time.Now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()

	h.pruneInactiveLocked(now)
	rb := h.getOrCreateLocked(runID)
	rb.stepID = stepID
	rb.stepName = stepName
	rb.harness = harness
	rb.model = model
	rb.active = true
	rb.exitCode = nil
	rb.startedAt = now
	rb.endedAt = time.Time{}
	rb.entries = nil
	rb.totalBytes = 0
	rb.partialStdout.Reset()
	rb.partialStderr.Reset()

	meta := stepName
	if harness != "" && model != "" {
		meta += " (" + harness + " · " + model + ")"
	} else if harness != "" {
		meta += " (" + harness + ")"
	}
	h.appendLineLocked(rb, "system", "Started step: "+meta, now)
}

// AppendChunk ingests a raw stdout or stderr byte chunk, splitting on newlines
// so JSONL events are emitted as complete lines.
func (h *Hub) AppendChunk(runID, stream string, chunk []byte) {
	if h == nil || runID == "" || len(chunk) == 0 {
		return
	}
	if stream != "stderr" {
		stream = "stdout"
	}
	now := time.Now().UTC()

	h.mu.Lock()
	defer h.mu.Unlock()

	rb := h.getOrCreateLocked(runID)
	buf := &rb.partialStdout
	if stream == "stderr" {
		buf = &rb.partialStderr
	}

	buf.Write(chunk)
	for {
		data := buf.Bytes()
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			if buf.Len() >= defaultMaxLineBytes {
				line := string(bytes.TrimRight(data[:defaultMaxLineBytes], "\r"))
				buf.Next(defaultMaxLineBytes)
				if line != "" {
					h.appendLineLocked(rb, stream, line, now)
				}
				continue
			}
			break
		}
		lineBytes := data[:idx]
		line := string(bytes.TrimRight(lineBytes, "\r"))
		buf.Next(idx + 1)
		if line != "" {
			h.appendLineLocked(rb, stream, line, now)
		}
	}
}

// FinishStep flushes any trailing partial output and marks the active step finished.
func (h *Hub) FinishStep(runID string, exitCode int) {
	if h == nil || runID == "" {
		return
	}
	now := time.Now().UTC()

	h.mu.Lock()
	defer h.mu.Unlock()

	rb, ok := h.runs[runID]
	if !ok {
		return
	}
	if rb.partialStdout.Len() > 0 {
		line := string(bytes.TrimRight(rb.partialStdout.Bytes(), "\r\n"))
		rb.partialStdout.Reset()
		if line != "" {
			h.appendLineLocked(rb, "stdout", line, now)
		}
	}
	if rb.partialStderr.Len() > 0 {
		line := string(bytes.TrimRight(rb.partialStderr.Bytes(), "\r\n"))
		rb.partialStderr.Reset()
		if line != "" {
			h.appendLineLocked(rb, "stderr", line, now)
		}
	}
	rb.active = false
	code := exitCode
	rb.exitCode = &code
	rb.endedAt = now
	h.appendLineLocked(rb, "system", "Step finished (exit "+itoa(exitCode)+")", now)
}

func (h *Hub) appendLineLocked(rb *runBuffer, stream, text string, ts time.Time) {
	if len(text) > defaultMaxLineBytes {
		text = text[:defaultMaxLineBytes] + "... [truncated]"
	}
	rb.nextSeq++
	entry := Entry{
		Seq:       rb.nextSeq,
		RunID:     rb.runID,
		StepID:    rb.stepID,
		StepName:  rb.stepName,
		Stream:    stream,
		Text:      text,
		Timestamp: ts,
	}
	rb.entries = append(rb.entries, entry)
	rb.totalBytes += len(entry.Text)

	for len(rb.entries) > h.maxEntries || (rb.totalBytes > h.maxBytes && len(rb.entries) > 1) {
		evicted := rb.entries[0]
		rb.entries = rb.entries[1:]
		rb.totalBytes -= len(evicted.Text)
	}

	for _, ch := range rb.subs {
		select {
		case ch <- entry:
		default:
			// Slow subscriber; drop oldest queued item if possible, otherwise skip
			// so agent execution is never blocked.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- entry:
			default:
			}
		}
	}
}

// Snapshot returns the current buffered live log state for runID after afterSeq.
func (h *Hub) Snapshot(runID string, afterSeq int64) Snapshot {
	if h == nil || runID == "" {
		return Snapshot{RunID: runID, Entries: []Entry{}}
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	rb, ok := h.runs[runID]
	if !ok {
		return Snapshot{RunID: runID, Entries: []Entry{}}
	}
	return snapshotLocked(rb, afterSeq)
}

// Subscribe returns the current snapshot (entries with Seq > afterSeq), a channel
// of subsequent entries, and an unsubscribe function.
func (h *Hub) Subscribe(runID string, afterSeq int64) (Snapshot, <-chan Entry, func()) {
	if h == nil || runID == "" {
		ch := make(chan Entry)
		close(ch)
		return Snapshot{RunID: runID, Entries: []Entry{}}, ch, func() {}
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	rb := h.getOrCreateLocked(runID)
	snap := snapshotLocked(rb, afterSeq)

	h.nextSubID++
	subID := h.nextSubID
	ch := make(chan Entry, subscriberBufferSize)
	rb.subs[subID] = ch

	unsub := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if cur, ok := h.runs[runID]; ok {
			if existing, ok := cur.subs[subID]; ok {
				delete(cur.subs, subID)
				close(existing)
			}
		}
	}
	return snap, ch, unsub
}

func snapshotLocked(rb *runBuffer, afterSeq int64) Snapshot {
	entries := make([]Entry, 0, len(rb.entries))
	for _, e := range rb.entries {
		if e.Seq > afterSeq {
			entries = append(entries, e)
		}
	}
	var exitCopy *int
	if rb.exitCode != nil {
		v := *rb.exitCode
		exitCopy = &v
	}
	return Snapshot{
		RunID:     rb.runID,
		StepID:    rb.stepID,
		StepName:  rb.stepName,
		Harness:   rb.harness,
		Model:     rb.model,
		Active:    rb.active,
		ExitCode:  exitCopy,
		StartedAt: rb.startedAt,
		EndedAt:   rb.endedAt,
		Entries:   entries,
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := false
	if n < 0 {
		neg = true
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
