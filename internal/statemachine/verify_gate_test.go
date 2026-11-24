package statemachine

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestVerifyGate_LimitsConcurrencyAndQueuesFIFO(t *testing.T) {
	gate := NewVerifyGate(2)
	ctx := context.Background()

	rel1, err := gate.Acquire(ctx, "run-1")
	if err != nil {
		t.Fatalf("Acquire run-1: %v", err)
	}
	rel2, err := gate.Acquire(ctx, "run-2")
	if err != nil {
		t.Fatalf("Acquire run-2: %v", err)
	}

	st := gate.Status()
	if st.Active != 2 || st.Limit != 2 || st.Queued != 0 {
		t.Fatalf("unexpected status with 2 active: %+v", st)
	}

	// Release one slot (and verify double-release is idempotent): run-3 must acquire first while run-4 remains queued.
	acquiredCh := make(chan string, 2)
	var wg sync.WaitGroup

	// Enqueue run-3 and run-4 in deterministic order.
	for _, id := range []string{"run-3", "run-4"} {
		wg.Add(1)
		expectedQueued := 1
		if id == "run-4" {
			expectedQueued = 2
		}
		go func(runID string) {
			defer wg.Done()
			rel, acqErr := gate.Acquire(ctx, runID)
			if acqErr != nil {
				t.Errorf("Acquire %s: %v", runID, acqErr)
				return
			}
			acquiredCh <- runID
			// Hold briefly only if run-3? No, just notify and release after we read?
			// Actually releasing immediately frees the slot for run-4, so we read run-3 first!
			rel()
		}(id)

		deadline := time.Now().Add(2 * time.Second)
		for gate.Status().Queued < expectedQueued && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if gate.Status().Queued != expectedQueued {
			t.Fatalf("expected queued=%d after enqueuing %s, got %+v", expectedQueued, id, gate.Status())
		}
	}

	st = gate.Status()
	if !slices.Equal(st.QueuedRunIDs, []string{"run-3", "run-4"}) {
		t.Fatalf("expected FIFO queued order [run-3 run-4], got %v", st.QueuedRunIDs)
	}

	// Release slot 1 (double-release must be idempotent): run-3 is woken first.
	rel1()
	rel1()

	first := <-acquiredCh
	if first != "run-3" {
		t.Fatalf("expected run-3 to acquire first in FIFO order, got %q", first)
	}
	second := <-acquiredCh
	if second != "run-4" {
		t.Fatalf("expected run-4 to acquire second in FIFO order, got %q", second)
	}
	rel2()
	wg.Wait()

	final := gate.Status()
	if final.Active != 0 || final.Queued != 0 {
		t.Fatalf("expected clean final gate status, got %+v", final)
	}
}

func TestVerifyGate_DynamicSetLimitUnblocksWaiters(t *testing.T) {
	gate := NewVerifyGate(1)
	ctx := context.Background()

	rel1, err := gate.Acquire(ctx, "run-1")
	if err != nil {
		t.Fatalf("Acquire run-1: %v", err)
	}
	defer rel1()

	acquired := make(chan struct{})
	var rel2 func()
	go func() {
		var acqErr error
		rel2, acqErr = gate.Acquire(ctx, "run-2")
		if acqErr == nil {
			close(acquired)
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for gate.Status().Queued != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	// Raising limit from 1 -> 2 must immediately unblock run-2.
	gate.SetLimit(2)
	select {
	case <-acquired:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for run-2 to unblock after SetLimit(2)")
	}

	if st := gate.Status(); st.Active != 2 || st.Limit != 2 || st.Queued != 0 {
		t.Fatalf("unexpected status after SetLimit(2): %+v", st)
	}
	rel2()
}

func TestVerifyGate_ContextCancelWhileQueuedDoesNotLeakSlot(t *testing.T) {
	gate := NewVerifyGate(1)
	rel1, err := gate.Acquire(context.Background(), "run-1")
	if err != nil {
		t.Fatalf("Acquire run-1: %v", err)
	}

	waitCtx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, acqErr := gate.Acquire(waitCtx, "run-cancelled")
		errCh <- acqErr
	}()

	deadline := time.Now().Add(2 * time.Second)
	for gate.Status().Queued != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()

	select {
	case acqErr := <-errCh:
		if acqErr == nil {
			t.Fatalf("expected context cancellation error")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for cancelled waiter")
	}

	rel1()

	// Next acquire must succeed immediately.
	var ok atomic.Bool
	rel2, err := gate.Acquire(context.Background(), "run-after")
	if err != nil {
		t.Fatalf("Acquire after cancel failed: %v", err)
	}
	ok.Store(true)
	rel2()

	if !ok.Load() || gate.Status().Active != 0 || gate.Status().Queued != 0 {
		t.Fatalf("unexpected gate status: %+v", gate.Status())
	}
}
