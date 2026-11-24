package queue

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/preemption"
	"github.com/Ali4mini/software-factory/internal/statemachine"
	"github.com/Ali4mini/software-factory/internal/store"
)

type fakeExecutor struct {
	mu       sync.Mutex
	executed []string
	fn       func(ctx context.Context, runID string) error
}

func (f *fakeExecutor) ExecuteRun(ctx context.Context, runID string) error {
	f.mu.Lock()
	f.executed = append(f.executed, runID)
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, runID)
	}
	return nil
}

func (f *fakeExecutor) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.executed)
}

func openQueueTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "queue.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestScheduler_PauseResumeAndCancel(t *testing.T) {
	st := openQueueTestStore(t)
	ctx := context.Background()

	// Seed 3 runs:
	// - run-1: will be enqueued while paused, then run upon Resume
	// - run-2: will be cancelled while queued/paused and must never run
	// - run-3: will start running, block on context, then be cancelled mid-flight via CancelRun
	for _, r := range []store.Run{
		{ID: "run-1", IssueNumber: 1, IssueTitle: "First", IssueURL: "https://example/1", Branch: "factory/1", Status: "queued", CurrentStep: "spec"},
		{ID: "run-2", IssueNumber: 2, IssueTitle: "Second", IssueURL: "https://example/2", Branch: "factory/2", Status: "queued", CurrentStep: "spec"},
		{ID: "run-3", IssueNumber: 3, IssueTitle: "Third", IssueURL: "https://example/3", Branch: "factory/3", Status: "queued", CurrentStep: "spec"},
	} {
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatalf("create run %s: %v", r.ID, err)
		}
	}

	run1Done := make(chan struct{})
	run3Started := make(chan struct{})
	run3Cancelled := make(chan error, 1)

	exec := &fakeExecutor{
		fn: func(runCtx context.Context, runID string) error {
			switch runID {
			case "run-1":
				r, err := st.GetRun(context.Background(), runID)
				if err != nil {
					return err
				}
				now := time.Now().UTC()
				r.Status = "merged"
				r.FinishedAt = &now
				if err := st.UpdateRun(context.Background(), *r); err != nil {
					return err
				}
				close(run1Done)
				return nil
			case "run-2":
				t.Errorf("cancelled run-2 must not be executed")
				return nil
			case "run-3":
				r, err := st.GetRun(context.Background(), runID)
				if err != nil {
					return err
				}
				r.Status = "running"
				_ = st.UpdateRun(context.Background(), *r)
				close(run3Started)
				<-runCtx.Done()
				cause := context.Cause(runCtx)
				run3Cancelled <- cause
				return cause
			default:
				return nil
			}
		},
	}

	sched := NewScheduler(st, exec, Config{
		Concurrency:  2,
		PollInterval: 15 * time.Millisecond,
	})

	// Pause BEFORE starting scheduler.
	sched.Pause("alireza")
	if !sched.IsPaused() {
		t.Fatal("expected IsPaused() == true after Pause")
	}

	// Also verify PreemptionMonitor gate works when attached.
	probe := newHealthyTestProbe()
	mon := preemption.NewMonitor(config.PreemptionConfig{
		Enabled:         true,
		PollInterval:    5 * time.Millisecond,
		MaxLoadAvgRatio: 0.85,
		MinFreeMemMB:    512,
	}, probe).WithHealthyStreak(1)
	sched.AttachPreemptionMonitor(mon)

	schedCtx, schedCancel := context.WithCancel(context.Background())
	schedErrCh := make(chan error, 1)
	go func() {
		schedErrCh <- sched.Start(schedCtx)
	}()

	// Enqueue run-1 and run-2 while paused; neither should start.
	if err := sched.Enqueue(ctx, "run-1"); err != nil {
		t.Fatalf("Enqueue(run-1) error = %v", err)
	}
	if err := sched.Enqueue(ctx, "run-2"); err != nil {
		t.Fatalf("Enqueue(run-2) error = %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	if exec.count() != 0 {
		t.Fatalf("expected 0 executed runs while paused, got %d", exec.count())
	}

	// Cancel run-2 while still queued.
	if err := sched.CancelRun(ctx, "run-2", "alireza"); err != nil {
		t.Fatalf("CancelRun(run-2) error = %v", err)
	}
	r2, err := st.GetRun(ctx, "run-2")
	if err != nil {
		t.Fatalf("GetRun(run-2) error = %v", err)
	}
	if r2.Status != "cancelled" {
		t.Fatalf("run-2 status = %q, want cancelled", r2.Status)
	}

	// Block admission via preemption monitor, resume pause, verify still held until monitor admits.
	probe.set(func(p *testSystemProbe) {
		p.loadRatio = 1.50
	})
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if ok, _ := mon.ShouldAdmit(); !ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if ok, _ := mon.ShouldAdmit(); ok {
		t.Fatal("expected preemption monitor to block admission under high load")
	}

	sched.Resume("alireza")
	if sched.IsPaused() {
		t.Fatal("expected IsPaused() == false after Resume")
	}
	time.Sleep(60 * time.Millisecond)
	if exec.count() != 0 {
		t.Fatalf("expected 0 executed runs while preemption monitor blocks admission, got %d", exec.count())
	}

	// Allow admission -> run-1 should finish and run-3 should start.
	probe.set(func(p *testSystemProbe) {
		p.loadRatio = 0.20
	})
	select {
	case <-run1Done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for run-1 to complete after Resume")
	}

	select {
	case <-run3Started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for run-3 to start")
	}

	// Cancel active run-3 mid-flight.
	if err := sched.CancelRun(ctx, "run-3", "partner"); err != nil {
		t.Fatalf("CancelRun(run-3) error = %v", err)
	}
	select {
	case cause := <-run3Cancelled:
		if !errors.Is(cause, statemachine.ErrCancelled) {
			t.Fatalf("run-3 cancel cause = %v, want ErrCancelled", cause)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for active run-3 context cancellation")
	}

	r3, err := st.GetRun(ctx, "run-3")
	if err != nil {
		t.Fatalf("GetRun(run-3) error = %v", err)
	}
	if r3.Status != "cancelled" {
		t.Fatalf("run-3 status = %q, want cancelled", r3.Status)
	}

	// Verify audit events recorded pause, resume, and cancel with operator actor IDs.
	events, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatalf("ListEvents error = %v", err)
	}
	var sawPaused, sawResumed, sawCancelledPartner bool
	for _, ev := range events {
		if ev.EventType == "queue_paused" && ev.ActorID == "alireza" {
			sawPaused = true
		}
		if ev.EventType == "queue_resumed" && ev.ActorID == "alireza" {
			sawResumed = true
		}
		if ev.EventType == "run_cancelled" && ev.RunID == "run-3" && ev.ActorID == "partner" {
			sawCancelledPartner = true
		}
	}
	if !sawPaused || !sawResumed || !sawCancelledPartner {
		t.Fatalf("missing audit events: paused=%v resumed=%v cancelled=%v", sawPaused, sawResumed, sawCancelledPartner)
	}

	// Graceful shutdown.
	schedCancel()
	select {
	case err := <-schedErrCh:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Start returned unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Scheduler.Start to exit")
	}
}

func TestScheduler_PreemptActiveDistinguishesPreemptionFromCancel(t *testing.T) {
	st := openQueueTestStore(t)
	ctx := context.Background()

	if err := st.CreateRun(ctx, store.Run{
		ID:          "run-p1",
		IssueNumber: 91,
		IssueTitle:  "Preemptable run",
		IssueURL:    "https://example/91",
		Branch:      "factory/91",
		Status:      "queued",
		CurrentStep: "spec",
	}); err != nil {
		t.Fatalf("CreateRun error = %v", err)
	}

	started := make(chan struct{})
	causeCh := make(chan error, 1)

	exec := &fakeExecutor{
		fn: func(runCtx context.Context, runID string) error {
			close(started)
			<-runCtx.Done()
			cause := context.Cause(runCtx)
			// Simulate engine marking run as preempted.
			r, err := st.GetRun(context.Background(), runID)
			if err == nil {
				r.Status = "preempted"
				_ = st.UpdateRun(context.Background(), *r)
			}
			causeCh <- cause
			return cause
		},
	}

	sched := NewScheduler(st, exec, Config{
		Concurrency:  1,
		PollInterval: 15 * time.Millisecond,
	})

	schedCtx, schedCancel := context.WithCancel(context.Background())
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- sched.Start(schedCtx)
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for run-p1 to start")
	}

	// Pause further admission before triggering preemption so run-p1 stays preempted.
	sched.Pause("test")
	preempted := sched.PreemptActive("ci runner active")
	if len(preempted) != 1 || preempted[0] != "run-p1" {
		t.Fatalf("PreemptActive returned %v, want [run-p1]", preempted)
	}

	select {
	case cause := <-causeCh:
		if !errors.Is(cause, statemachine.ErrPreempted) {
			t.Fatalf("cancel cause = %v, want ErrPreempted", cause)
		}
		if errors.Is(cause, statemachine.ErrCancelled) {
			t.Fatal("preemption cause must not match ErrCancelled")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for preemption signal")
	}

	schedCancel()
	<-doneCh
}

func TestScheduler_GracefulShutdownPreemptsInFlightRuns(t *testing.T) {
	st := openQueueTestStore(t)
	ctx := context.Background()

	if err := st.CreateRun(ctx, store.Run{
		ID:          "run-shutdown-1",
		IssueNumber: 92,
		IssueTitle:  "In-flight during graceful shutdown",
		IssueURL:    "https://example/92",
		Branch:      "factory/92",
		Status:      "queued",
		CurrentStep: "spec",
	}); err != nil {
		t.Fatalf("CreateRun error = %v", err)
	}

	started := make(chan struct{})
	causeCh := make(chan error, 1)

	exec := &fakeExecutor{
		fn: func(runCtx context.Context, runID string) error {
			r, err := st.GetRun(context.Background(), runID)
			if err != nil {
				return err
			}
			r.Status = "running"
			_ = st.UpdateRun(context.Background(), *r)
			close(started)

			<-runCtx.Done()
			cause := context.Cause(runCtx)
			causeCh <- cause

			// Mirror statemachine.Engine.handleInterrupted behavior.
			r, err = st.GetRun(context.Background(), runID)
			if err == nil {
				if errors.Is(cause, statemachine.ErrPreempted) {
					r.Status = "preempted"
					r.FinishedAt = nil
				} else {
					now := time.Now().UTC()
					r.Status = "cancelled"
					r.FinishedAt = &now
				}
				_ = st.UpdateRun(context.Background(), *r)
			}
			return cause
		},
	}

	sched := NewScheduler(st, exec, Config{
		Concurrency:  1,
		PollInterval: 15 * time.Millisecond,
	})

	schedCtx, schedCancel := context.WithCancel(context.Background())
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- sched.Start(schedCtx)
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for run-shutdown-1 to start")
	}

	// Trigger graceful daemon shutdown via Start's context cancellation.
	schedCancel()

	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("Scheduler.Start returned unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Scheduler.Start to drain and exit")
	}

	select {
	case cause := <-causeCh:
		if !errors.Is(cause, statemachine.ErrPreempted) {
			t.Fatalf("shutdown cancel cause = %v, want ErrPreempted", cause)
		}
		if errors.Is(cause, statemachine.ErrCancelled) {
			t.Fatal("shutdown must preempt, not permanently cancel")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for run-shutdown-1 cancel cause")
	}

	got, err := st.GetRun(context.Background(), "run-shutdown-1")
	if err != nil {
		t.Fatalf("GetRun error = %v", err)
	}
	if got.Status != "preempted" {
		t.Fatalf("run status after graceful shutdown = %q, want preempted", got.Status)
	}
	if got.FinishedAt != nil {
		t.Fatal("preempted run must have nil FinishedAt so it resumes on restart")
	}
}

func TestScheduler_ResumesWaitingQuotaRunsAfterRetryDelay(t *testing.T) {
	st := openQueueTestStore(t)
	ctx := context.Background()

	run := store.Run{
		ID:          "run-quota-wait-1",
		IssueNumber: 91,
		IssueTitle:  "Quota waiting run",
		IssueURL:    "https://example.com/91",
		Branch:      "factory/91",
		Status:      "waiting_quota",
		CurrentStep: "build",
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	executed := make(chan string, 1)
	exec := &fakeExecutor{
		fn: func(rctx context.Context, runID string) error {
			r, err := st.GetRun(rctx, runID)
			if err == nil {
				now := time.Now().UTC()
				r.Status = "merged"
				r.FinishedAt = &now
				_ = st.UpdateRun(rctx, *r)
			}
			executed <- runID
			return nil
		},
	}

	sched := NewScheduler(st, exec, Config{
		Concurrency:     1,
		PollInterval:    15 * time.Millisecond,
		QuotaRetryDelay: 60 * time.Millisecond,
	})

	schedCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- sched.Start(schedCtx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	// Should NOT be admitted immediately while inside QuotaRetryDelay.
	select {
	case id := <-executed:
		t.Fatalf("run %s admitted too early before QuotaRetryDelay elapsed", id)
	case <-time.After(30 * time.Millisecond):
	}

	// Should be admitted once QuotaRetryDelay elapses.
	select {
	case id := <-executed:
		if id != "run-quota-wait-1" {
			t.Fatalf("admitted run = %q, want run-quota-wait-1", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for waiting_quota run to resume after QuotaRetryDelay")
	}
}
