package preemption

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
)

const (
	defaultHealthyStreak = 3
	defaultPollInterval  = 10 * time.Second
)

// CapacityStatus captures the latest host preemption evaluation and admission state.
type CapacityStatus struct {
	Admitting       bool      `json:"admitting"`
	Preempted       bool      `json:"preempted"`
	Reason          string    `json:"reason,omitempty"`
	LoadAvgRatio    float64   `json:"load_avg_ratio"`
	FreeMemMB       int64     `json:"free_mem_mb"`
	ActiveCIProcess string    `json:"active_ci_process,omitempty"`
	ActiveLockFile  string    `json:"active_lock_file,omitempty"`
	HealthyStreak   int       `json:"healthy_streak"`
	CheckedAt       time.Time `json:"checked_at"`
}

// Monitor periodically polls a SystemProbe to gate new run admission and trigger
// preemption on host resource pressure or active CI workloads with cooldown hysteresis.
type Monitor struct {
	cfg              config.PreemptionConfig
	probe            SystemProbe
	pollInterval     time.Duration
	healthyThreshold int

	mu         sync.Mutex
	lastReason string
	status     atomic.Pointer[CapacityStatus]
}

// NewMonitor constructs a preemption Monitor configured by cfg and backed by probe.
// If probe is nil, a default LinuxProbe is used.
func NewMonitor(cfg config.PreemptionConfig, probe SystemProbe) *Monitor {
	if probe == nil {
		probe = NewLinuxProbe()
	}
	pollInterval := cfg.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultPollInterval
	}

	m := &Monitor{
		cfg:              cfg,
		probe:            probe,
		pollInterval:     pollInterval,
		healthyThreshold: defaultHealthyStreak,
	}
	initial := CapacityStatus{
		Admitting: true,
	}
	m.status.Store(&initial)
	return m
}

// WithHealthyStreak configures the number of consecutive healthy polls required
// to exit preempted cooldown and re-enable admission.
func (m *Monitor) WithHealthyStreak(n int) *Monitor {
	if n < 1 {
		n = 1
	}
	m.mu.Lock()
	m.healthyThreshold = n
	m.mu.Unlock()
	return m
}

// SetConfig updates the preemption thresholds and CI detection patterns applied on subsequent polls.
func (m *Monitor) SetConfig(cfg config.PreemptionConfig) {
	m.mu.Lock()
	m.cfg = cfg
	if !cfg.Enabled {
		m.status.Store(&CapacityStatus{
			Admitting: true,
			Preempted: false,
			CheckedAt: time.Now().UTC(),
		})
	}
	m.mu.Unlock()
}

func (m *Monitor) currentConfig() config.PreemptionConfig {
	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()
	return cfg
}

// Status returns the most recent atomic CapacityStatus snapshot.
func (m *Monitor) Status() CapacityStatus {
	if !m.currentConfig().Enabled {
		st := *m.status.Load()
		st.Admitting = true
		st.Preempted = false
		st.Reason = ""
		return st
	}
	return *m.status.Load()
}

// ShouldAdmit reports whether the host currently permits admitting new runs,
// returning a human-readable reason when admission is blocked.
func (m *Monitor) ShouldAdmit() (bool, string) {
	if !m.currentConfig().Enabled {
		return true, ""
	}
	st := m.status.Load()
	return st.Admitting, st.Reason
}

// Watch runs an initial poll immediately and continues polling on cfg.PollInterval
// until ctx is cancelled. It invokes onPreempt on transitions into the preempted state.
func (m *Monitor) Watch(ctx context.Context, onPreempt func(reason string)) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !m.currentConfig().Enabled {
		st := CapacityStatus{
			Admitting: true,
			CheckedAt: time.Now().UTC(),
		}
		m.status.Store(&st)
		<-ctx.Done()
		return
	}
	if ctx.Err() != nil {
		return
	}

	m.poll(onPreempt)

	ticker := time.NewTicker(m.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.poll(onPreempt)
		}
	}
}

func (m *Monitor) poll(onPreempt func(reason string)) {
	cfg := m.currentConfig()
	if !cfg.Enabled {
		st := CapacityStatus{
			Admitting: true,
			CheckedAt: time.Now().UTC(),
		}
		m.status.Store(&st)
		return
	}
	lockFile, lockActive := m.probe.AnyLockFileExists(cfg.CILockFiles)
	ciProc, ciActive := m.probe.ActiveCIProcess(cfg.CIProcessPatterns)
	loadRatio, loadErr := m.probe.LoadAvgRatio()
	freeMemMB, memErr := m.probe.FreeMemMB()

	var reasons []string
	if lockActive {
		reasons = append(reasons, fmt.Sprintf("ci lock file active: %s", lockFile))
	}
	if ciActive {
		reasons = append(reasons, fmt.Sprintf("ci process active: %s", ciProc))
	}
	if cfg.MaxLoadAvgRatio > 0 {
		if loadErr != nil {
			reasons = append(reasons, fmt.Sprintf("loadavg probe error: %v", loadErr))
		} else if loadRatio > cfg.MaxLoadAvgRatio {
			reasons = append(reasons, fmt.Sprintf("host load ratio %.2f exceeds max %.2f", loadRatio, cfg.MaxLoadAvgRatio))
		}
	}
	if cfg.MinFreeMemMB > 0 {
		if memErr != nil {
			reasons = append(reasons, fmt.Sprintf("memory probe error: %v", memErr))
		} else if freeMemMB < int64(cfg.MinFreeMemMB) {
			reasons = append(reasons, fmt.Sprintf("free memory %d MB below minimum %d MB", freeMemMB, cfg.MinFreeMemMB))
		}
	}

	m.mu.Lock()
	prev := m.status.Load()
	next := CapacityStatus{
		LoadAvgRatio:    loadRatio,
		FreeMemMB:       freeMemMB,
		ActiveCIProcess: ciProc,
		ActiveLockFile:  lockFile,
		CheckedAt:       time.Now().UTC(),
	}

	var fireOnPreempt bool
	var preemptReason string

	if len(reasons) > 0 {
		combined := strings.Join(reasons, "; ")
		m.lastReason = combined
		next.Admitting = false
		next.Preempted = true
		next.Reason = combined
		next.HealthyStreak = 0
		if !prev.Preempted {
			fireOnPreempt = true
			preemptReason = combined
		}
	} else {
		streak := prev.HealthyStreak + 1
		next.HealthyStreak = streak
		if prev.Preempted && streak < m.healthyThreshold {
			next.Admitting = false
			next.Preempted = true
			if m.lastReason != "" {
				next.Reason = fmt.Sprintf("preemption cooldown (%d/%d healthy polls): %s", streak, m.healthyThreshold, m.lastReason)
			} else {
				next.Reason = fmt.Sprintf("preemption cooldown (%d/%d healthy polls)", streak, m.healthyThreshold)
			}
		} else {
			next.Admitting = true
			next.Preempted = false
			next.Reason = ""
			m.lastReason = ""
		}
	}

	m.status.Store(&next)
	m.mu.Unlock()

	if fireOnPreempt && onPreempt != nil {
		onPreempt(preemptReason)
	}
}
