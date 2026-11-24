package queue

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/statemachine"
	"github.com/Ali4mini/software-factory/internal/store"
)

// TestTwoTierConcurrency_TenPlusRunsAdmittedWhileVerifyQueuesAtLimit verifies the
// core Issue #4 behavior:
//   - 12 runs are admitted concurrently on light agent slots (Concurrency=12).
//   - Heavy verify steps queue at verify_limit=2 via statemachine.VerifyGate.
//   - While 2 runs hold the heavy verify slots, the remaining runs continue
//     progressing through light agent steps around them without blocking.
//   - All 12 runs complete cleanly and leave zero leaked verify slots.
func TestTwoTierConcurrency_TenPlusRunsAdmittedWhileVerifyQueuesAtLimit(t *testing.T) {
	st := openQueueTestStore(t)
	ctx := context.Background()

	const (
		totalRuns   = 12
		verifyLimit = 2
	)

	for i := 1; i <= totalRuns; i++ {
		id := fmt.Sprintf("run-tier-%02d", i)
		if err := st.CreateRun(ctx, store.Run{
			ID:          id,
			IssueNumber: 500 + i,
			IssueTitle:  fmt.Sprintf("Concurrent issue #%d", i),
			Status:      "queued",
			CurrentStep: "spec",
			RiskLevel:   "low",
		}); err != nil {
			t.Fatalf("CreateRun(%s): %v", id, err)
		}
	}

	gate := statemachine.NewVerifyGate(verifyLimit)

	var (
		lightInFlight    atomic.Int32
		maxLightInFlight atomic.Int32
		verifyInFlight   atomic.Int32
		maxVerifyFlight  atomic.Int32
		lightProgressed  atomic.Int32
		verifyGateFull   = make(chan struct{})
		releaseVerifyCh  = make(chan struct{})
		gateFullOnce     sync.Once
		completed        atomic.Int32
		allDone          = make(chan struct{})
	)

	recordMax := func(target *atomic.Int32, val int32) {
		for {
			cur := target.Load()
			if val <= cur {
				return
			}
			if target.CompareAndSwap(cur, val) {
				return
			}
		}
	}

	exec := &funcExecutor{
		fn: func(rctx context.Context, runID string) error {
			// Light phase 1: planning/coding (LLM-bound).
			curLight := lightInFlight.Add(1)
			recordMax(&maxLightInFlight, curLight)
			defer lightInFlight.Add(-1)

			// First 4 runs enter verify immediately; the other 8 do light work while verify is saturated!
			isEarlyVerifier := runID <= "run-tier-04"
			if !isEarlyVerifier {
				// Wait until the verify gate is saturated (2 active), then confirm light agent work
				// still runs concurrently while verify is full.
				select {
				case <-verifyGateFull:
					lightProgressed.Add(1)
				case <-rctx.Done():
					return rctx.Err()
				}
			}

			// Heavy phase: acquire verify slot (bounded at verifyLimit=2).
			rel, err := gate.Acquire(rctx, runID)
			if err != nil {
				return err
			}
			curV := verifyInFlight.Add(1)
			recordMax(&maxVerifyFlight, curV)
			if curV == verifyLimit {
				gateFullOnce.Do(func() { close(verifyGateFull) })
			}

			if isEarlyVerifier {
				// Hold the heavy verify slot until the test verifies light work progressed around us.
				select {
				case <-releaseVerifyCh:
				case <-rctx.Done():
					verifyInFlight.Add(-1)
					rel()
					return rctx.Err()
				}
			} else {
				time.Sleep(5 * time.Millisecond)
			}

			verifyInFlight.Add(-1)
			rel()

			// Mark run merged in store.
			run, getErr := st.GetRun(context.Background(), runID)
			if getErr == nil {
				now := time.Now().UTC()
				run.Status = "merged"
				run.FinishedAt = &now
				_ = st.UpdateRun(context.Background(), *run)
			}
			if completed.Add(1) == totalRuns {
				close(allDone)
			}
			return nil
		},
	}

	sched := NewScheduler(st, exec, Config{
		Concurrency:  totalRuns,
		PollInterval: 10 * time.Millisecond,
	})

	schedCtx, cancelSched := context.WithCancel(ctx)
	schedErrCh := make(chan error, 1)
	go func() {
		schedErrCh <- sched.Start(schedCtx)
	}()

	// Wait for verify gate to be full AND light agent runs to have progressed around it.
	select {
	case <-verifyGateFull:
	case <-time.After(5 * time.Second):
		cancelSched()
		t.Fatalf("timed out waiting for verify gate to reach limit %d", verifyLimit)
	}

	deadline := time.Now().Add(5 * time.Second)
	for (lightProgressed.Load() < 8 || gate.Status().Queued < 2) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	// Assert all 12 runs are admitted concurrently while verify is capped at 2 and queued >= 2.
	if got := len(sched.ActiveRunIDs()); got < 10 {
		cancelSched()
		t.Fatalf("expected >= 10 concurrently active runs, got %d", got)
	}
	vStatus := gate.Status()
	if vStatus.Active != verifyLimit || vStatus.Queued < 2 {
		cancelSched()
		t.Fatalf("expected verify active=%d queued>=2 while saturated, got %+v", verifyLimit, vStatus)
	}
	if got := lightProgressed.Load(); got < 8 {
		cancelSched()
		t.Fatalf("expected all 8 light agent runs to progress while verify was full, got %d", got)
	}

	// Unblock held verifiers and wait for all 12 runs to complete.
	close(releaseVerifyCh)
	select {
	case <-allDone:
	case <-time.After(5 * time.Second):
		cancelSched()
		t.Fatalf("timed out waiting for all %d runs to finish (completed=%d)", totalRuns, completed.Load())
	}

	cancelSched()
	if err := <-schedErrCh; err != nil {
		t.Fatalf("scheduler shutdown error: %v", err)
	}

	if peak := maxLightInFlight.Load(); peak < 10 {
		t.Fatalf("expected peak concurrent light runs >= 10, got %d", peak)
	}
	if peakV := maxVerifyFlight.Load(); peakV > verifyLimit {
		t.Fatalf("verify concurrency exceeded limit %d: peak=%d", verifyLimit, peakV)
	}
	if finalStatus := gate.Status(); finalStatus.Active != 0 || finalStatus.Queued != 0 {
		t.Fatalf("expected zero active/queued verify slots after completion, got %+v", finalStatus)
	}
}

type funcExecutor struct {
	fn func(ctx context.Context, runID string) error
}

func (f *funcExecutor) ExecuteRun(ctx context.Context, runID string) error {
	return f.fn(ctx, runID)
}
