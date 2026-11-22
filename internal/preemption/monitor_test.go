package preemption

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/queue"
)

var _ queue.PreemptionMonitor = (*Monitor)(nil)

type fakeProbe struct {
	mu          sync.Mutex
	loadRatio   float64
	loadErr     error
	freeMemMB   int64
	memErr      error
	ciProcess   string
	ciActive    bool
	lockFile    string
	lockExists  bool
	pollCounter atomic.Int32
}

func newHealthyFakeProbe() *fakeProbe {
	return &fakeProbe{
		loadRatio: 0.25,
		freeMemMB: 4096,
	}
}

func (f *fakeProbe) LoadAvgRatio() (float64, error) {
	f.pollCounter.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.loadRatio, f.loadErr
}

func (f *fakeProbe) FreeMemMB() (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.freeMemMB, f.memErr
}

func (f *fakeProbe) ActiveCIProcess(patterns []string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ciActive {
		return "", false
	}
	for _, pat := range patterns {
		if pat != "" && strings.Contains(f.ciProcess, pat) {
			return f.ciProcess, true
		}
	}
	return "", false
}

func (f *fakeProbe) AnyLockFileExists(paths []string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.lockExists {
		return "", false
	}
	for _, p := range paths {
		if p != "" && p == f.lockFile {
			return f.lockFile, true
		}
	}
	return "", false
}

func (f *fakeProbe) set(fn func(p *fakeProbe)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func defaultTestPreemptionConfig() config.PreemptionConfig {
	return config.PreemptionConfig{
		Enabled:           true,
		PollInterval:      10 * time.Millisecond,
		MaxLoadAvgRatio:   0.85,
		MinFreeMemMB:      1024,
		CIProcessPatterns: []string{"Runner.Worker", "gitlab-runner", "actions-runner"},
		CILockFiles:       []string{"/var/run/ci-active.lock"},
	}
}

func TestMonitor_TriggersOnCIProcessLockFileLoadOrLowRAM(t *testing.T) {
	cases := []struct {
		name           string
		configureProbe func(p *fakeProbe)
		wantSubstr     string
		checkStatus    func(t *testing.T, st CapacityStatus)
	}{
		{
			name: "ci_process_pattern",
			configureProbe: func(p *fakeProbe) {
				p.ciActive = true
				p.ciProcess = "Runner.Worker"
			},
			wantSubstr: "Runner.Worker",
			checkStatus: func(t *testing.T, st CapacityStatus) {
				t.Helper()
				if st.ActiveCIProcess != "Runner.Worker" {
					t.Fatalf("expected ActiveCIProcess=Runner.Worker, got %q", st.ActiveCIProcess)
				}
			},
		},
		{
			name: "ci_lock_file",
			configureProbe: func(p *fakeProbe) {
				p.lockExists = true
				p.lockFile = "/var/run/ci-active.lock"
			},
			wantSubstr: "/var/run/ci-active.lock",
			checkStatus: func(t *testing.T, st CapacityStatus) {
				t.Helper()
				if st.ActiveLockFile != "/var/run/ci-active.lock" {
					t.Fatalf("expected ActiveLockFile=/var/run/ci-active.lock, got %q", st.ActiveLockFile)
				}
			},
		},
		{
			name: "high_load_avg_ratio",
			configureProbe: func(p *fakeProbe) {
				p.loadRatio = 1.25
			},
			wantSubstr: "load",
			checkStatus: func(t *testing.T, st CapacityStatus) {
				t.Helper()
				if math.Abs(st.LoadAvgRatio-1.25) > 1e-6 {
					t.Fatalf("expected LoadAvgRatio=1.25, got %v", st.LoadAvgRatio)
				}
			},
		},
		{
			name: "low_free_ram",
			configureProbe: func(p *fakeProbe) {
				p.freeMemMB = 512
			},
			wantSubstr: "memory",
			checkStatus: func(t *testing.T, st CapacityStatus) {
				t.Helper()
				if st.FreeMemMB != 512 {
					t.Fatalf("expected FreeMemMB=512, got %d", st.FreeMemMB)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			probe := newHealthyFakeProbe()
			probe.set(tc.configureProbe)

			cfg := defaultTestPreemptionConfig()
			m := NewMonitor(cfg, probe)

			var mu sync.Mutex
			var reasons []string
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			done := make(chan struct{})
			go func() {
				m.Watch(ctx, func(reason string) {
					mu.Lock()
					reasons = append(reasons, reason)
					mu.Unlock()
				})
				close(done)
			}()

			deadline := time.Now().Add(500 * time.Millisecond)
			for time.Now().Before(deadline) {
				admit, _ := m.ShouldAdmit()
				if !admit {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}

			cancel()
			<-done

			admit, reason := m.ShouldAdmit()
			if admit {
				t.Fatalf("expected ShouldAdmit()=false for %s", tc.name)
			}
			if !strings.Contains(strings.ToLower(reason), strings.ToLower(tc.wantSubstr)) {
				t.Fatalf("expected ShouldAdmit reason to contain %q, got %q", tc.wantSubstr, reason)
			}

			mu.Lock()
			gotReasons := append([]string(nil), reasons...)
			mu.Unlock()
			if len(gotReasons) == 0 {
				t.Fatalf("expected onPreempt callback to be invoked for %s", tc.name)
			}
			if !strings.Contains(strings.ToLower(gotReasons[0]), strings.ToLower(tc.wantSubstr)) {
				t.Fatalf("expected onPreempt reason to contain %q, got %q", tc.wantSubstr, gotReasons[0])
			}

			st := m.Status()
			if st.Admitting || !st.Preempted {
				t.Fatalf("expected Status Admitting=false Preempted=true, got %+v", st)
			}
			if st.HealthyStreak != 0 {
				t.Fatalf("expected HealthyStreak=0, got %d", st.HealthyStreak)
			}
			if st.CheckedAt.IsZero() {
				t.Fatalf("expected non-zero CheckedAt")
			}
			tc.checkStatus(t, st)
		})
	}

	t.Run("disabled_always_admits", func(t *testing.T) {
		probe := newHealthyFakeProbe()
		probe.set(func(p *fakeProbe) {
			p.loadRatio = 9.99
			p.freeMemMB = 16
			p.ciActive = true
			p.ciProcess = "Runner.Worker"
			p.lockExists = true
			p.lockFile = "/var/run/ci-active.lock"
		})
		cfg := defaultTestPreemptionConfig()
		cfg.Enabled = false

		m := NewMonitor(cfg, probe)
		var preemptCalls atomic.Int32
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			m.Watch(ctx, func(string) {
				preemptCalls.Add(1)
			})
			close(done)
		}()

		time.Sleep(30 * time.Millisecond)
		cancel()
		<-done

		admit, reason := m.ShouldAdmit()
		if !admit || reason != "" {
			t.Fatalf("expected disabled monitor ShouldAdmit()=(true, \"\"), got (%v, %q)", admit, reason)
		}
		if preemptCalls.Load() != 0 {
			t.Fatalf("expected 0 onPreempt calls when disabled, got %d", preemptCalls.Load())
		}
	})
}

func TestMonitor_CooldownHysteresisPreventsFlapping(t *testing.T) {
	probe := newHealthyFakeProbe()
	probe.set(func(p *fakeProbe) {
		p.loadRatio = 1.10
	})

	cfg := defaultTestPreemptionConfig()
	m := NewMonitor(cfg, probe)

	var preemptCount atomic.Int32
	onPreempt := func(reason string) {
		preemptCount.Add(1)
	}

	// Poll 1: high load triggers preemption.
	m.poll(onPreempt)
	if admit, _ := m.ShouldAdmit(); admit {
		t.Fatalf("expected ShouldAdmit()=false after high load poll")
	}
	if preemptCount.Load() != 1 {
		t.Fatalf("expected 1 onPreempt call, got %d", preemptCount.Load())
	}

	// Poll 2: still high load -> must NOT spam onPreempt.
	m.poll(onPreempt)
	if preemptCount.Load() != 1 {
		t.Fatalf("expected onPreempt not to spam while pressure persists, got %d", preemptCount.Load())
	}

	// Recover probe to healthy.
	probe.set(func(p *fakeProbe) {
		p.loadRatio = 0.20
	})

	// Healthy poll 1 of 3 -> still blocked.
	m.poll(onPreempt)
	if admit, reason := m.ShouldAdmit(); admit {
		t.Fatalf("expected ShouldAdmit()=false after 1/3 healthy polls, got true (reason=%q)", reason)
	}
	if st := m.Status(); st.HealthyStreak != 1 || !st.Preempted || st.Admitting {
		t.Fatalf("expected HealthyStreak=1 Preempted=true Admitting=false, got %+v", st)
	}

	// Healthy poll 2 of 3 -> still blocked.
	m.poll(onPreempt)
	if admit, _ := m.ShouldAdmit(); admit {
		t.Fatalf("expected ShouldAdmit()=false after 2/3 healthy polls")
	}
	if st := m.Status(); st.HealthyStreak != 2 || !st.Preempted || st.Admitting {
		t.Fatalf("expected HealthyStreak=2 Preempted=true Admitting=false, got %+v", st)
	}

	// Flap back to unhealthy before 3rd healthy poll -> streak resets to 0.
	probe.set(func(p *fakeProbe) {
		p.freeMemMB = 256
	})
	m.poll(onPreempt)
	if admit, _ := m.ShouldAdmit(); admit {
		t.Fatalf("expected ShouldAdmit()=false after flap back to low RAM")
	}
	if st := m.Status(); st.HealthyStreak != 0 || !st.Preempted || st.Admitting {
		t.Fatalf("expected HealthyStreak=0 after flap, got %+v", st)
	}
	if preemptCount.Load() != 1 {
		t.Fatalf("expected onPreempt not to re-fire while already preempted, got %d", preemptCount.Load())
	}

	// Recover again and require 3 consecutive healthy polls.
	probe.set(func(p *fakeProbe) {
		p.freeMemMB = 4096
	})
	for i := 1; i <= 2; i++ {
		m.poll(onPreempt)
		if admit, _ := m.ShouldAdmit(); admit {
			t.Fatalf("expected ShouldAdmit()=false on healthy poll %d/3 after flap", i)
		}
		if st := m.Status(); st.HealthyStreak != i {
			t.Fatalf("expected HealthyStreak=%d, got %d", i, st.HealthyStreak)
		}
	}

	// Healthy poll 3 of 3 -> admission re-enabled!
	m.poll(onPreempt)
	admit, reason := m.ShouldAdmit()
	if !admit || reason != "" {
		t.Fatalf("expected ShouldAdmit()=(true, \"\") after 3 consecutive healthy polls, got (%v, %q)", admit, reason)
	}
	if st := m.Status(); st.HealthyStreak != 3 || st.Preempted || !st.Admitting || st.Reason != "" {
		t.Fatalf("expected recovered status, got %+v", st)
	}

	// Subsequent pressure after full recovery triggers a new transition.
	probe.set(func(p *fakeProbe) {
		p.ciActive = true
		p.ciProcess = "gitlab-runner"
	})
	m.poll(onPreempt)
	if admit, _ := m.ShouldAdmit(); admit {
		t.Fatalf("expected ShouldAdmit()=false on new preemption after recovery")
	}
	if preemptCount.Load() != 2 {
		t.Fatalf("expected 2nd onPreempt call after full recovery, got %d", preemptCount.Load())
	}
}

func TestLinuxProbe_ParsesProcLoadAndMeminfo(t *testing.T) {
	procDir := filepath.Join(t.TempDir(), "proc")
	if err := os.MkdirAll(procDir, 0o755); err != nil {
		t.Fatalf("mkdir proc: %v", err)
	}

	loadAvgContent := "3.40 2.10 1.50 2/412 98765\n"
	if err := os.WriteFile(filepath.Join(procDir, "loadavg"), []byte(loadAvgContent), 0o644); err != nil {
		t.Fatalf("write loadavg: %v", err)
	}

	meminfoContent := `MemTotal:       16384000 kB
MemFree:         1024000 kB
MemAvailable:    2097152 kB
Buffers:          256000 kB
Cached:           768000 kB
`
	if err := os.WriteFile(filepath.Join(procDir, "meminfo"), []byte(meminfoContent), 0o644); err != nil {
		t.Fatalf("write meminfo: %v", err)
	}

	// Create fixture PID directories and a non-PID directory.
	for pid, cmdline := range map[string][]byte{
		"101": []byte("/usr/bin/sleep\x0060\x00"),
		"202": []byte("/opt/actions-runner/bin/Runner.Worker\x00run\x00--once\x00"),
		"303": {},
		"sys": []byte("Runner.Worker\x00"), // non-numeric dir must be ignored
	} {
		dir := filepath.Join(procDir, pid)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", pid, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), cmdline, 0o644); err != nil {
			t.Fatalf("write cmdline %s: %v", pid, err)
		}
	}

	lockPath := filepath.Join(t.TempDir(), "ci-active.lock")
	if err := os.WriteFile(lockPath, []byte("1234\n"), 0o644); err != nil {
		t.Fatalf("write lock file: %v", err)
	}

	probe := &LinuxProbe{
		ProcRoot: procDir,
		NumCPU:   4,
	}

	ratio, err := probe.LoadAvgRatio()
	if err != nil {
		t.Fatalf("LoadAvgRatio() unexpected error: %v", err)
	}
	if math.Abs(ratio-0.85) > 1e-6 {
		t.Fatalf("expected LoadAvgRatio=0.85, got %v", ratio)
	}

	freeMB, err := probe.FreeMemMB()
	if err != nil {
		t.Fatalf("FreeMemMB() unexpected error: %v", err)
	}
	if freeMB != 2048 {
		t.Fatalf("expected FreeMemMB=2048, got %d", freeMB)
	}

	procMatch, active := probe.ActiveCIProcess([]string{"gitlab-runner", "Runner.Worker"})
	if !active || procMatch != "Runner.Worker" {
		t.Fatalf("expected ActiveCIProcess=(\"Runner.Worker\", true), got (%q, %v)", procMatch, active)
	}

	if procNone, ok := probe.ActiveCIProcess([]string{"gitlab-runner"}); ok || procNone != "" {
		t.Fatalf("expected ActiveCIProcess=(\"\", false), got (%q, %v)", procNone, ok)
	}

	missingLock := filepath.Join(t.TempDir(), "does-not-exist.lock")
	if matchedLock, ok := probe.AnyLockFileExists([]string{missingLock, lockPath}); !ok || matchedLock != lockPath {
		t.Fatalf("expected AnyLockFileExists=(%q, true), got (%q, %v)", lockPath, matchedLock, ok)
	}
	if matchedLock, ok := probe.AnyLockFileExists([]string{missingLock}); ok || matchedLock != "" {
		t.Fatalf("expected AnyLockFileExists=(\"\", false), got (%q, %v)", matchedLock, ok)
	}

	// Verify malformed/missing proc files return errors.
	badProbe := &LinuxProbe{ProcRoot: filepath.Join(t.TempDir(), "missing"), NumCPU: 2}
	if _, err := badProbe.LoadAvgRatio(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist from missing loadavg, got %v", err)
	}
	if _, err := badProbe.FreeMemMB(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist from missing meminfo, got %v", err)
	}
}

func TestMonitor_WatchConcurrentStatusAndJSON(t *testing.T) {
	probe := newHealthyFakeProbe()
	probe.set(func(p *fakeProbe) {
		p.loadRatio = 1.50
	})

	cfg := defaultTestPreemptionConfig()
	cfg.PollInterval = 5 * time.Millisecond
	m := NewMonitor(cfg, probe)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var preempted atomic.Int32
	done := make(chan struct{})
	go func() {
		m.Watch(ctx, func(reason string) {
			// Verify callback can read Status/ShouldAdmit without deadlocking.
			admit, _ := m.ShouldAdmit()
			if admit {
				t.Errorf("expected ShouldAdmit()=false inside onPreempt")
			}
			_ = m.Status()
			preempted.Add(1)
		})
		close(done)
	}()

	// Wait for initial preemption poll.
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if preempted.Load() >= 1 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if preempted.Load() != 1 {
		t.Fatalf("expected 1 preemption, got %d", preempted.Load())
	}

	// Verify JSON serialization of CapacityStatus.
	raw, err := json.Marshal(m.Status())
	if err != nil {
		t.Fatalf("json.Marshal(Status()): %v", err)
	}
	var decoded CapacityStatus
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal(Status()): %v", err)
	}
	if decoded.Admitting || !decoded.Preempted || decoded.Reason == "" {
		t.Fatalf("unexpected decoded CapacityStatus: %+v", decoded)
	}

	// Recover probe and verify Watch clears preemption after 3 healthy polls while concurrent readers run.
	probe.set(func(p *fakeProbe) {
		p.loadRatio = 0.15
	})

	var readerWG sync.WaitGroup
	for i := 0; i < 4; i++ {
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			for j := 0; j < 20; j++ {
				_, _ = m.ShouldAdmit()
				_ = m.Status()
				time.Sleep(time.Millisecond)
			}
		}()
	}

	deadline = time.Now().Add(500 * time.Millisecond)
	recovered := false
	for time.Now().Before(deadline) {
		if admit, _ := m.ShouldAdmit(); admit {
			recovered = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	readerWG.Wait()
	cancel()
	<-done

	if !recovered {
		t.Fatalf("expected Watch to recover admission after 3 healthy polls; last status=%+v", m.Status())
	}
}
