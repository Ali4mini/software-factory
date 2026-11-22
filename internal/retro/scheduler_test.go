package retro

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/store"
)

type recordedRetroCall struct {
	actor string
	mode  string
	at    time.Time
}

type fakeRetroRunner struct {
	mu            sync.Mutex
	calls         []recordedRetroCall
	summary       RetroSummary
	err           error
	blockCh       chan struct{}
	enteredCh     chan struct{}
	activeCount   atomic.Int32
	maxConcurrent atomic.Int32
}

func (f *fakeRetroRunner) RunRetro(ctx context.Context, triggerActor string, mode string) (RetroSummary, error) {
	cur := f.activeCount.Add(1)
	for {
		prev := f.maxConcurrent.Load()
		if cur <= prev || f.maxConcurrent.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer f.activeCount.Add(-1)

	if f.enteredCh != nil {
		select {
		case f.enteredCh <- struct{}{}:
		default:
		}
	}
	if f.blockCh != nil {
		select {
		case <-f.blockCh:
		case <-ctx.Done():
			return RetroSummary{}, ctx.Err()
		}
	}

	f.mu.Lock()
	f.calls = append(f.calls, recordedRetroCall{
		actor: triggerActor,
		mode:  mode,
		at:    time.Now().UTC(),
	})
	sum := f.summary
	err := f.err
	f.mu.Unlock()

	if sum.Mode == "" {
		sum.Mode = mode
	}
	if sum.TriggerActor == "" {
		sum.TriggerActor = triggerActor
	}
	return sum, err
}

func (f *fakeRetroRunner) snapshotCalls() []recordedRetroCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]recordedRetroCall, len(f.calls))
	copy(out, f.calls)
	return out
}

type fakeAdmitter struct {
	admit  atomic.Bool
	reason string
}

func (a *fakeAdmitter) ShouldAdmit() (bool, string) {
	if a.admit.Load() {
		return true, ""
	}
	if a.reason != "" {
		return false, a.reason
	}
	return false, "ci process active"
}

func openSchedulerTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestParseCron_ValidAndMalformedExpressions(t *testing.T) {
	validCases := []struct {
		expr    string
		match   time.Time
		noMatch time.Time
	}{
		{
			expr:    "0 2 * * *",
			match:   time.Date(2026, 11, 22, 2, 0, 15, 0, time.UTC),
			noMatch: time.Date(2026, 11, 22, 2, 1, 0, 0, time.UTC),
		},
		{
			expr:    "*/15 9-17 * * 1-5",
			match:   time.Date(2026, 11, 23, 14, 30, 0, 0, time.UTC), // Monday
			noMatch: time.Date(2026, 11, 22, 14, 30, 0, 0, time.UTC), // Sunday
		},
		{
			expr:    "5-25/10 0 1,15 1,6,11 *",
			match:   time.Date(2026, 11, 15, 0, 15, 0, 0, time.UTC),
			noMatch: time.Date(2026, 11, 15, 0, 20, 0, 0, time.UTC),
		},
		{
			expr:    "0 3 * * 7", // 7 == Sunday
			match:   time.Date(2026, 11, 22, 3, 0, 0, 0, time.UTC),
			noMatch: time.Date(2026, 11, 23, 3, 0, 0, 0, time.UTC),
		},
		{
			expr:    "0 3 * * 0", // 0 == Sunday
			match:   time.Date(2026, 11, 22, 3, 0, 0, 0, time.UTC),
			noMatch: time.Date(2026, 11, 23, 3, 0, 0, 0, time.UTC),
		},
		{
			expr:    "0 4 * * 5-7", // Fri, Sat, Sun
			match:   time.Date(2026, 11, 22, 4, 0, 0, 0, time.UTC),
			noMatch: time.Date(2026, 11, 26, 4, 0, 0, 0, time.UTC),
		},
		{
			expr:    "0 0 15 * 1",                                  // 15th OR Monday (standard cron OR when both dom and dow are restricted)
			match:   time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC), // Monday Nov 23
			noMatch: time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC), // Tuesday Nov 24
		},
	}

	for _, tc := range validCases {
		parsed, err := ParseCron(tc.expr)
		if err != nil {
			t.Fatalf("ParseCron(%q) unexpected error: %v", tc.expr, err)
		}
		if !parsed.Match(tc.match) {
			t.Fatalf("expected %q to match %s", tc.expr, tc.match)
		}
		if parsed.Match(tc.noMatch) {
			t.Fatalf("expected %q NOT to match %s", tc.expr, tc.noMatch)
		}
	}

	invalidExprs := []string{
		"",
		"   ",
		"* * * *",
		"* * * * * *",
		"60 * * * *",
		"* 24 * * *",
		"* * 0 * *",
		"* * 32 * *",
		"* * * 0 *",
		"* * * 13 *",
		"* * * * 8",
		"*/0 * * * *",
		"*/-5 * * * *",
		"10-5 * * * *",
		"1-10/0 * * * *",
		"1,,2 * * * *",
		",1 * * * *",
		"1, * * * *",
		"abc * * * *",
		"1-2-3 * * * *",
		"1/2/3 * * * *",
	}
	for _, expr := range invalidExprs {
		if _, err := ParseCron(expr); err == nil {
			t.Fatalf("expected ParseCron(%q) to fail, got nil", expr)
		}
	}
}

func TestScheduler_Evaluates5FieldCronAndTriggersExecutor(t *testing.T) {
	runner := &fakeRetroRunner{}
	now := time.Date(2026, 11, 23, 2, 0, 0, 0, time.UTC) // Monday 02:00 UTC

	sched, err := NewScheduler(SchedulerConfig{
		Config: config.RetroConfig{
			Enabled:  true,
			ScanCron: "0 2 * * *",
			PRCron:   "0 3 * * 1", // Monday 03:00 UTC
		},
		Runner: runner,
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewScheduler: %v", err)
	}

	ctx := context.Background()

	// Non-matching minute -> 0 calls.
	if err := sched.Evaluate(ctx, time.Date(2026, 11, 23, 1, 59, 0, 0, time.UTC)); err != nil {
		t.Fatalf("Evaluate non-matching: %v", err)
	}
	if calls := runner.snapshotCalls(); len(calls) != 0 {
		t.Fatalf("expected 0 calls on non-matching minute, got %+v", calls)
	}

	// 02:00 -> triggers scan mode with retro-scheduler actor.
	if err := sched.Evaluate(ctx, time.Date(2026, 11, 23, 2, 0, 12, 0, time.UTC)); err != nil {
		t.Fatalf("Evaluate 02:00: %v", err)
	}
	// Same minute 02:00:45 -> deduplicated, must NOT fire again.
	if err := sched.Evaluate(ctx, time.Date(2026, 11, 23, 2, 0, 45, 0, time.UTC)); err != nil {
		t.Fatalf("Evaluate 02:00 repeat: %v", err)
	}

	calls := runner.snapshotCalls()
	if len(calls) != 1 {
		t.Fatalf("expected 1 call after 02:00 deduplication, got %d (%+v)", len(calls), calls)
	}
	if calls[0].mode != ModeScan || calls[0].actor != SchedulerActorID {
		t.Fatalf("expected scan/retro-scheduler call, got %+v", calls[0])
	}

	// Monday 03:00 -> triggers apply mode with retro-scheduler actor.
	if err := sched.Evaluate(ctx, time.Date(2026, 11, 23, 3, 0, 5, 0, time.UTC)); err != nil {
		t.Fatalf("Evaluate Monday 03:00: %v", err)
	}
	calls = runner.snapshotCalls()
	if len(calls) != 2 {
		t.Fatalf("expected 2 calls after Monday 03:00, got %d (%+v)", len(calls), calls)
	}
	if calls[1].mode != ModeApply || calls[1].actor != SchedulerActorID {
		t.Fatalf("expected apply/retro-scheduler call, got %+v", calls[1])
	}

	// Tuesday 03:00 -> PRCron is Monday-only, must NOT fire.
	if err := sched.Evaluate(ctx, time.Date(2026, 11, 24, 3, 0, 5, 0, time.UTC)); err != nil {
		t.Fatalf("Evaluate Tuesday 03:00: %v", err)
	}
	if len(runner.snapshotCalls()) != 2 {
		t.Fatalf("expected no trigger on Tuesday 03:00, got %+v", runner.snapshotCalls())
	}
}

func TestScheduler_DefersWhenShouldAdmitFalse(t *testing.T) {
	st := openSchedulerTestStore(t)
	runner := &fakeRetroRunner{}
	admitter := &fakeAdmitter{reason: "ci lock file active"}
	admitter.admit.Store(false)

	sched, err := NewScheduler(SchedulerConfig{
		Config: config.RetroConfig{
			Enabled:  true,
			ScanCron: "0 2 * * *",
			PRCron:   "0 3 * * 1",
		},
		Runner:   runner,
		Store:    st,
		Admitter: admitter,
	})
	if err != nil {
		t.Fatalf("NewScheduler: %v", err)
	}

	ctx := context.Background()
	targetTime := time.Date(2026, 11, 23, 2, 0, 10, 0, time.UTC)

	if err := sched.Evaluate(ctx, targetTime); err != nil {
		t.Fatalf("Evaluate deferred: %v", err)
	}
	if calls := runner.snapshotCalls(); len(calls) != 0 {
		t.Fatalf("expected 0 calls when ShouldAdmit()=false, got %+v", calls)
	}

	// Verify retro_deferred event was recorded in store.
	events, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	deferredCount := 0
	for _, ev := range events {
		if ev.EventType == "retro_deferred" {
			deferredCount++
		}
	}
	if deferredCount != 1 {
		t.Fatalf("expected 1 retro_deferred event, got %d (%+v)", deferredCount, events)
	}

	// Repeated evaluation in same minute while still blocked should not spam events.
	if err := sched.Evaluate(ctx, targetTime.Add(20*time.Second)); err != nil {
		t.Fatalf("Evaluate repeated deferred: %v", err)
	}
	events, _ = st.ListEvents(ctx, "", 0)
	deferredCount = 0
	for _, ev := range events {
		if ev.EventType == "retro_deferred" {
			deferredCount++
		}
	}
	if deferredCount != 1 {
		t.Fatalf("expected deduplicated retro_deferred event count=1, got %d", deferredCount)
	}

	// Once capacity recovers in the same minute, it can now execute.
	admitter.admit.Store(true)
	if err := sched.Evaluate(ctx, targetTime.Add(30*time.Second)); err != nil {
		t.Fatalf("Evaluate after recovery: %v", err)
	}
	if calls := runner.snapshotCalls(); len(calls) != 1 || calls[0].mode != ModeScan {
		t.Fatalf("expected scan run after ShouldAdmit recovered, got %+v", calls)
	}
}

func TestScheduler_SerializesOverlappingTriggersAndRejectsBadConfig(t *testing.T) {
	if _, err := NewScheduler(SchedulerConfig{
		Config: config.RetroConfig{
			Enabled:  true,
			ScanCron: "bad cron",
			PRCron:   "0 3 * * 1",
		},
		Runner: &fakeRetroRunner{},
	}); err == nil {
		t.Fatalf("expected malformed ScanCron to fail NewScheduler")
	}

	if _, err := NewScheduler(SchedulerConfig{
		Config: config.RetroConfig{
			Enabled:  true,
			ScanCron: "0 2 * * *",
			PRCron:   "99 3 * * 1",
		},
		Runner: &fakeRetroRunner{},
	}); err == nil {
		t.Fatalf("expected malformed PRCron to fail NewScheduler")
	}

	runner := &fakeRetroRunner{
		blockCh:   make(chan struct{}),
		enteredCh: make(chan struct{}, 2),
	}
	sched, err := NewScheduler(SchedulerConfig{
		Config: config.RetroConfig{
			Enabled:  true,
			ScanCron: "* * * * *",
			PRCron:   "0 3 * * 1",
		},
		Runner: runner,
	})
	if err != nil {
		t.Fatalf("NewScheduler: %v", err)
	}

	ctx := context.Background()
	t1 := time.Date(2026, 11, 23, 2, 0, 0, 0, time.UTC)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = sched.Evaluate(ctx, t1)
	}()
	<-runner.enteredCh
	if !sched.IsRunning() {
		t.Fatalf("expected scheduler IsRunning()=true while RunRetro is blocked")
	}
	go func() {
		defer wg.Done()
		// Same minute overlapping trigger must serialize and deduplicate.
		_ = sched.Evaluate(ctx, t1.Add(10*time.Second))
	}()

	time.Sleep(25 * time.Millisecond)
	close(runner.blockCh)
	wg.Wait()

	if sched.IsRunning() {
		t.Fatalf("expected scheduler IsRunning()=false after completion")
	}
	if runner.maxConcurrent.Load() != 1 {
		t.Fatalf("expected max concurrent RunRetro == 1, got %d", runner.maxConcurrent.Load())
	}
	if calls := runner.snapshotCalls(); len(calls) != 1 {
		t.Fatalf("expected 1 deduplicated serialized call, got %d", len(calls))
	}
}

func TestScheduler_StartTickLoopAndCleanStop(t *testing.T) {
	runner := &fakeRetroRunner{}
	var tick atomic.Int64
	base := time.Date(2026, 11, 23, 2, 0, 0, 0, time.UTC)

	sched, err := NewScheduler(SchedulerConfig{
		Config: config.RetroConfig{
			Enabled:  true,
			ScanCron: "* * * * *",
			PRCron:   "",
		},
		Runner:       runner,
		TickInterval: 10 * time.Millisecond,
		Now: func() time.Time {
			n := tick.Add(1) - 1
			return base.Add(time.Duration(n) * time.Minute)
		},
	})
	if err != nil {
		t.Fatalf("NewScheduler: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		sched.Start(ctx)
		close(done)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(runner.snapshotCalls()) >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("scheduler Start did not exit after ctx cancellation")
	}

	if calls := runner.snapshotCalls(); len(calls) < 2 {
		t.Fatalf("expected at least 2 ticked retro runs, got %d", len(calls))
	}
}
