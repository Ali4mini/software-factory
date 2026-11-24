package statemachine

import (
	"context"
	"slices"
	"strings"
	"sync"
)

// DefaultVerifyConcurrency is the default maximum number of heavy verify
// (build/test/lint) executions allowed to run concurrently.
const DefaultVerifyConcurrency = 2

// VerifyGateStatus is a point-in-time snapshot of the heavy verify concurrency tier.
type VerifyGateStatus struct {
	Active       int      `json:"verify_active"`
	Limit        int      `json:"verify_limit"`
	Queued       int      `json:"verify_queued"`
	ActiveRunIDs []string `json:"verify_active_run_ids,omitempty"`
	QueuedRunIDs []string `json:"verify_queued_run_ids,omitempty"`
}

type verifyWaiter struct {
	runID string
	ch    chan struct{}
}

// VerifyGate is a dynamically resizable, FIFO, context-aware semaphore bounding
// heavy local verification steps (build/test/lint) independently of light agent
// slots (planning, coding, reviewing).
type VerifyGate struct {
	mu      sync.Mutex
	limit   int
	activeN int
	active  map[string]int
	waiters []*verifyWaiter
}

// NewVerifyGate constructs a VerifyGate with the given concurrency limit.
// Values < 1 default to DefaultVerifyConcurrency.
func NewVerifyGate(limit int) *VerifyGate {
	if limit < 1 {
		limit = DefaultVerifyConcurrency
	}
	return &VerifyGate{
		limit:  limit,
		active: make(map[string]int),
	}
}

// Limit returns the current heavy verify concurrency limit.
func (g *VerifyGate) Limit() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.limit
}

// SetLimit dynamically adjusts the heavy verify concurrency limit.
// Raising the limit immediately wakes queued waiters up to the new cap;
// lowering the limit lets in-flight verifies complete naturally.
func (g *VerifyGate) SetLimit(n int) {
	if n < 1 {
		n = 1
	}
	g.mu.Lock()
	g.limit = n
	g.wakeWaitersLocked()
	g.mu.Unlock()
}

// Status returns a consistent point-in-time snapshot of active and queued verify runs.
func (g *VerifyGate) Status() VerifyGateStatus {
	g.mu.Lock()
	defer g.mu.Unlock()

	activeIDs := make([]string, 0, len(g.active))
	for id, count := range g.active {
		if count > 0 && id != "" {
			activeIDs = append(activeIDs, id)
		}
	}
	slices.Sort(activeIDs)

	queuedIDs := make([]string, 0, len(g.waiters))
	for _, w := range g.waiters {
		if w.runID != "" {
			queuedIDs = append(queuedIDs, w.runID)
		}
	}

	return VerifyGateStatus{
		Active:       g.activeN,
		Limit:        g.limit,
		Queued:       len(g.waiters),
		ActiveRunIDs: activeIDs,
		QueuedRunIDs: queuedIDs,
	}
}

// Acquire acquires a heavy verify slot for runID, blocking in FIFO order until a
// slot is available or ctx is cancelled. On success, callers must invoke the
// returned release function when verification completes (idempotent).
func (g *VerifyGate) Acquire(ctx context.Context, runID string) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	cleanID := strings.TrimSpace(runID)

	g.mu.Lock()
	if g.activeN < g.limit && len(g.waiters) == 0 {
		g.activeN++
		g.active[cleanID]++
		g.mu.Unlock()
		return g.makeRelease(cleanID), nil
	}

	w := &verifyWaiter{
		runID: cleanID,
		ch:    make(chan struct{}, 1),
	}
	g.waiters = append(g.waiters, w)
	g.mu.Unlock()

	select {
	case <-w.ch:
		if err := ctx.Err(); err != nil {
			g.release(cleanID)
			return nil, err
		}
		return g.makeRelease(cleanID), nil
	case <-ctx.Done():
		g.mu.Lock()
		select {
		case <-w.ch:
			// Slot was granted concurrently with cancellation; release it immediately.
			g.releaseLocked(cleanID)
			g.mu.Unlock()
			return nil, ctx.Err()
		default:
			g.removeWaiterLocked(w)
			g.mu.Unlock()
			return nil, ctx.Err()
		}
	}
}

func (g *VerifyGate) makeRelease(runID string) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			g.release(runID)
		})
	}
}

func (g *VerifyGate) release(runID string) {
	g.mu.Lock()
	g.releaseLocked(runID)
	g.mu.Unlock()
}

func (g *VerifyGate) releaseLocked(runID string) {
	if g.activeN > 0 {
		g.activeN--
	}
	if c := g.active[runID]; c <= 1 {
		delete(g.active, runID)
	} else {
		g.active[runID] = c - 1
	}
	g.wakeWaitersLocked()
}

func (g *VerifyGate) removeWaiterLocked(target *verifyWaiter) {
	for i, w := range g.waiters {
		if w == target {
			g.waiters = append(g.waiters[:i], g.waiters[i+1:]...)
			return
		}
	}
}

func (g *VerifyGate) wakeWaitersLocked() {
	for g.activeN < g.limit && len(g.waiters) > 0 {
		w := g.waiters[0]
		g.waiters = g.waiters[1:]
		g.activeN++
		g.active[w.runID]++
		w.ch <- struct{}{}
	}
}
