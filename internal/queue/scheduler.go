package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Ali4mini/software-factory/internal/statemachine"
	"github.com/Ali4mini/software-factory/internal/store"
)

const (
	defaultConcurrency     = 1
	defaultPollInterval    = 500 * time.Millisecond
	defaultQuotaRetryDelay = 5 * time.Minute
)

// RunExecutor executes a single run through the checkpointed state machine.
type RunExecutor interface {
	ExecuteRun(ctx context.Context, runID string) error
}

// PreemptionMonitor controls whether host resources currently permit admitting new runs
// and watches host load/RAM/CI signals to preempt active runs.
type PreemptionMonitor interface {
	ShouldAdmit() (bool, string)
	Watch(ctx context.Context, onPreempt func(reason string))
}

// Compile-time check guaranteeing *statemachine.Engine implements RunExecutor.
var _ RunExecutor = (*statemachine.Engine)(nil)

// Config configures the concurrency-bounded run queue Scheduler.
type Config struct {
	Concurrency     int
	PollInterval    time.Duration
	QuotaRetryDelay time.Duration
	Logger          *slog.Logger
	OrphanSweeper   OrphanSweeper
	Project         string
}

// Scheduler polls queued, preempted, and eligible waiting_quota runs from SQLite and
// executes them up to the configured concurrency cap, supporting pause/resume,
// operator cancellation, preemption monitor admission gating, and startup crash recovery.
type Scheduler struct {
	store    *store.Store
	executor RunExecutor
	logger   *slog.Logger

	mu              sync.Mutex
	paused          bool
	concurrency     int
	pollInterval    time.Duration
	quotaRetryDelay time.Duration
	monitor         PreemptionMonitor
	sweeper         OrphanSweeper
	project         string
	active          map[string]context.CancelCauseFunc

	notifyCh chan struct{}
	wg       sync.WaitGroup
}

// NewScheduler constructs a Scheduler backed by SQLite store and executor.
func NewScheduler(st *store.Store, executor RunExecutor, cfg Config) *Scheduler {
	concurrency := cfg.Concurrency
	if concurrency < 1 {
		concurrency = defaultConcurrency
	}
	pollInterval := cfg.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultPollInterval
	}
	quotaRetryDelay := cfg.QuotaRetryDelay
	if quotaRetryDelay <= 0 {
		quotaRetryDelay = defaultQuotaRetryDelay
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &Scheduler{
		store:           st,
		executor:        executor,
		logger:          logger,
		concurrency:     concurrency,
		pollInterval:    pollInterval,
		quotaRetryDelay: quotaRetryDelay,
		sweeper:         cfg.OrphanSweeper,
		project:         strings.TrimSpace(cfg.Project),
		active:          make(map[string]context.CancelCauseFunc),
		notifyCh:        make(chan struct{}, 1),
	}
}

// SetConcurrency dynamically adjusts the maximum number of concurrently executing runs.
func (s *Scheduler) SetConcurrency(n int) {
	if n < 1 {
		n = 1
	}
	s.mu.Lock()
	s.concurrency = n
	s.mu.Unlock()
	s.signal()
}

// Concurrency returns the currently configured maximum number of concurrently executing runs.
func (s *Scheduler) Concurrency() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.concurrency
}

// Enqueue ensures runID is marked queued in SQLite and wakes up the admission loop.
func (s *Scheduler) Enqueue(ctx context.Context, runID string) error {
	if s.store == nil {
		return errors.New("queue: store is nil")
	}
	run, err := s.store.GetRun(ctx, runID)
	if err != nil {
		return fmt.Errorf("queue: get run %s: %w", runID, err)
	}
	if run.Status != "queued" && run.Status != "preempted" {
		run.Status = "queued"
		run.FinishedAt = nil
		if err := s.store.UpdateRun(ctx, *run); err != nil {
			return fmt.Errorf("queue: update run %s to queued: %w", runID, err)
		}
	}
	s.signal()
	return nil
}

// Pause halts admission of new runs without interrupting already-running runs.
func (s *Scheduler) Pause(actorID string) {
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		actorID = "operator"
	}
	s.mu.Lock()
	s.paused = true
	s.mu.Unlock()

	s.recordAuditEvent("", "queue_paused", actorID, map[string]any{
		"paused": true,
	})
}

// Resume re-enables admission of queued and preempted runs and wakes the scheduler immediately.
func (s *Scheduler) Resume(actorID string) {
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		actorID = "operator"
	}
	s.mu.Lock()
	s.paused = false
	s.mu.Unlock()

	s.recordAuditEvent("", "queue_resumed", actorID, map[string]any{
		"paused": false,
	})
	s.signal()
}

// IsPaused reports whether new run admission is currently paused.
func (s *Scheduler) IsPaused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paused
}

// ActiveRunIDs returns a snapshot of currently executing run IDs.
func (s *Scheduler) ActiveRunIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, 0, len(s.active))
	for id := range s.active {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// PreemptActive cancels all currently executing run contexts with statemachine.ErrPreempted
// (distinguished from user cancellation) and returns the preempted run IDs.
func (s *Scheduler) PreemptActive(reason string) []string {
	cause := statemachine.ErrPreempted
	if trimmed := strings.TrimSpace(reason); trimmed != "" {
		cause = fmt.Errorf("%w: %s", statemachine.ErrPreempted, trimmed)
	}

	s.mu.Lock()
	ids := make([]string, 0, len(s.active))
	cancels := make([]context.CancelCauseFunc, 0, len(s.active))
	for id, cancel := range s.active {
		ids = append(ids, id)
		cancels = append(cancels, cancel)
	}
	s.mu.Unlock()

	for _, cancel := range cancels {
		cancel(cause)
	}
	slices.Sort(ids)
	return ids
}

// CancelRun cancels a queued, waiting, preempted, or actively running run, marks it
// cancelled in SQLite, and appends an operator-attributed run_cancelled audit event.
func (s *Scheduler) CancelRun(ctx context.Context, runID, actorID string) error {
	if s.store == nil {
		return errors.New("queue: store is nil")
	}
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		actorID = "operator"
	}

	s.mu.Lock()
	cancelFn, isActive := s.active[runID]
	s.mu.Unlock()

	if isActive && cancelFn != nil {
		cancelFn(statemachine.ErrCancelled)
	}

	run, err := s.store.GetRun(ctx, runID)
	if err != nil {
		return fmt.Errorf("queue: get run %s: %w", runID, err)
	}

	switch run.Status {
	case "merged", "held_for_human", "failed", "cancelled", "done":
		// Already terminal; do not overwrite terminal outcome.
	default:
		now := time.Now().UTC()
		run.Status = "cancelled"
		run.FinishedAt = &now
		if err := s.store.UpdateRun(ctx, *run); err != nil {
			return fmt.Errorf("queue: mark run %s cancelled: %w", runID, err)
		}
	}

	s.recordAuditEvent(runID, "run_cancelled", actorID, map[string]any{
		"was_active": isActive,
	})
	return nil
}

// Start runs the scheduler polling and admission loop until ctx is cancelled,
// preempting any in-flight runs so they checkpoint cleanly for restart and
// waiting for all active workers to finish cleanup before returning nil.
func (s *Scheduler) Start(ctx context.Context) error {
	if s.store == nil {
		return errors.New("queue: store is nil")
	}
	if s.executor == nil {
		return errors.New("queue: executor is nil")
	}

	s.startPreemptionWatcher(ctx)

	ticker := time.NewTicker(s.pollInterval)
	defer ticker.Stop()

	s.admit(ctx)

	for {
		select {
		case <-ctx.Done():
			s.PreemptActive("scheduler shutdown")
			s.wg.Wait()
			return nil
		case <-s.notifyCh:
			s.admit(ctx)
		case <-ticker.C:
			s.admit(ctx)
		}
	}
}

func (s *Scheduler) admit(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}

	s.mu.Lock()
	if s.paused {
		s.mu.Unlock()
		return
	}
	mon := s.monitor
	slots := s.concurrency - len(s.active)
	s.mu.Unlock()

	if slots <= 0 {
		return
	}
	if mon != nil {
		if ok, reason := mon.ShouldAdmit(); !ok {
			s.logger.Debug("admission held by preemption monitor", "reason", reason)
			return
		}
	}

	candidates, err := s.collectCandidates(ctx)
	if err != nil {
		s.logger.Warn("scheduler failed to list candidate runs", "error", err)
		return
	}

	for _, run := range candidates {
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		if s.paused || len(s.active) >= s.concurrency {
			s.mu.Unlock()
			return
		}
		if s.monitor != nil {
			if ok, reason := s.monitor.ShouldAdmit(); !ok {
				s.mu.Unlock()
				s.logger.Debug("admission held by preemption monitor", "reason", reason)
				return
			}
		}
		if _, alreadyActive := s.active[run.ID]; alreadyActive {
			s.mu.Unlock()
			continue
		}
		// Derive runCtx from Background so graceful daemon shutdown can cancel in-flight
		// runs with ErrPreempted (resumable on restart) instead of permanent cancellation.
		runCtx, cancelCause := context.WithCancelCause(context.Background())
		s.active[run.ID] = cancelCause
		s.wg.Add(1)
		s.mu.Unlock()

		go func(id string, rctx context.Context, cancel context.CancelCauseFunc) {
			defer func() {
				cancel(nil)
				s.mu.Lock()
				delete(s.active, id)
				s.mu.Unlock()
				s.signal()
				s.wg.Done()
			}()

			if execErr := s.executor.ExecuteRun(rctx, id); execErr != nil {
				if errors.Is(execErr, statemachine.ErrQuotaWaiting) {
					s.logger.Warn("run paused waiting for harness quota refresh", "run_id", id, "reason", execErr)
				} else if !errors.Is(execErr, statemachine.ErrPreempted) &&
					!errors.Is(execErr, statemachine.ErrCancelled) &&
					!errors.Is(execErr, context.Canceled) {
					s.logger.Error("run execution returned error", "run_id", id, "error", execErr)
				}
			}
		}(run.ID, runCtx, cancelCause)
	}
}

// collectCandidates returns preempted runs first (FIFO), followed by eligible
// waiting_quota runs whose retry cooldown has elapsed (FIFO), then queued runs (FIFO).
func (s *Scheduler) collectCandidates(ctx context.Context) ([]store.Run, error) {
	preempted, err := s.store.ListRuns(ctx, store.RunFilter{Status: "preempted"})
	if err != nil {
		return nil, err
	}
	waitingQuota, err := s.store.ListRuns(ctx, store.RunFilter{Status: "waiting_quota"})
	if err != nil {
		return nil, err
	}
	queued, err := s.store.ListRuns(ctx, store.RunFilter{Status: "queued"})
	if err != nil {
		return nil, err
	}

	// ListRuns returns newest first; reverse each bucket to preserve FIFO fairness.
	slices.Reverse(preempted)
	slices.Reverse(waitingQuota)
	slices.Reverse(queued)

	now := time.Now().UTC()
	var eligibleQuota []store.Run
	for _, r := range waitingQuota {
		if r.UpdatedAt.IsZero() || now.Sub(r.UpdatedAt) >= s.quotaRetryDelay {
			eligibleQuota = append(eligibleQuota, r)
		}
	}

	out := make([]store.Run, 0, len(preempted)+len(eligibleQuota)+len(queued))
	out = append(out, preempted...)
	out = append(out, eligibleQuota...)
	out = append(out, queued...)
	return out, nil
}

func (s *Scheduler) signal() {
	select {
	case s.notifyCh <- struct{}{}:
	default:
	}
}

func (s *Scheduler) recordAuditEvent(runID, eventType, actorID string, payload any) {
	s.recordEvent(runID, eventType, "human", actorID, payload)
}

func (s *Scheduler) recordSystemEvent(runID, eventType, actorID string, payload any) {
	s.recordEvent(runID, eventType, "system", actorID, payload)
}

func (s *Scheduler) recordEvent(runID, eventType, actorType, actorID string, payload any) {
	if s.store == nil {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	raw := "{}"
	if payload != nil {
		if b, err := json.Marshal(payload); err == nil {
			raw = string(b)
		}
	}
	if _, err := s.store.AppendEvent(bgCtx, store.Event{
		RunID:       runID,
		EventType:   eventType,
		ActorType:   actorType,
		ActorID:     actorID,
		PayloadJSON: raw,
		CreatedAt:   time.Now().UTC(),
	}); err != nil {
		s.logger.Warn("failed to record scheduler event", "event_type", eventType, "error", err)
	}
}
