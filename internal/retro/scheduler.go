package retro

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/preemption"
	"github.com/Ali4mini/software-factory/internal/store"
)

const (
	// SchedulerActorID is the actor_id recorded on scheduled retrospective runs.
	SchedulerActorID = "retro-scheduler"

	defaultSchedulerTick = time.Minute
)

// RetroRunner abstracts retrospective execution for the cron scheduler.
type RetroRunner interface {
	RunRetro(ctx context.Context, triggerActor string, mode string) (RetroSummary, error)
}

// Admitter abstracts host preemption/capacity admission checks.
type Admitter interface {
	ShouldAdmit() (bool, string)
}

var (
	_ RetroRunner = (*Executor)(nil)
	_ Admitter    = (*preemption.Monitor)(nil)
)

// CronExpr represents a parsed 5-field cron expression ("minute hour dom month dow").
type CronExpr struct {
	raw         string
	minutes     uint64 // bits 0..59
	hours       uint32 // bits 0..23
	doms        uint32 // bits 1..31
	months      uint16 // bits 1..12
	dows        uint8  // bits 0..6 (Sunday=0; 7 normalized to 0)
	domWildcard bool
	dowWildcard bool
}

// ParseCron parses a standard 5-field cron expression ("minute hour dom month dow").
// It supports '*', '*/n', single values, ranges 'a-b', stepped ranges 'a-b/n',
// comma-separated lists, and both 0 and 7 for Sunday in day-of-week.
func ParseCron(expr string) (*CronExpr, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron expression %q must have exactly 5 fields, got %d", expr, len(fields))
	}

	minutes, _, err := parseCronField(fields[0], 0, 59, false)
	if err != nil {
		return nil, fmt.Errorf("cron minute field %q: %w", fields[0], err)
	}
	hours, _, err := parseCronField(fields[1], 0, 23, false)
	if err != nil {
		return nil, fmt.Errorf("cron hour field %q: %w", fields[1], err)
	}
	doms, domWild, err := parseCronField(fields[2], 1, 31, false)
	if err != nil {
		return nil, fmt.Errorf("cron day-of-month field %q: %w", fields[2], err)
	}
	months, _, err := parseCronField(fields[3], 1, 12, false)
	if err != nil {
		return nil, fmt.Errorf("cron month field %q: %w", fields[3], err)
	}
	dows, dowWild, err := parseCronField(fields[4], 0, 7, true)
	if err != nil {
		return nil, fmt.Errorf("cron day-of-week field %q: %w", fields[4], err)
	}

	return &CronExpr{
		raw:         strings.Join(fields, " "),
		minutes:     minutes,
		hours:       uint32(hours),
		doms:        uint32(doms),
		months:      uint16(months),
		dows:        uint8(dows),
		domWildcard: domWild,
		dowWildcard: dowWild,
	}, nil
}

// String returns the normalized cron expression string.
func (c *CronExpr) String() string {
	if c == nil {
		return ""
	}
	return c.raw
}

// Match reports whether t matches the cron schedule at minute granularity.
func (c *CronExpr) Match(t time.Time) bool {
	if c == nil {
		return false
	}
	if c.minutes&(1<<uint(t.Minute())) == 0 {
		return false
	}
	if c.hours&(1<<uint(t.Hour())) == 0 {
		return false
	}
	if c.months&(1<<uint(t.Month())) == 0 {
		return false
	}

	domMatch := c.doms&(1<<uint(t.Day())) != 0
	dowMatch := c.dows&(1<<uint(t.Weekday())) != 0

	// Standard Vixie cron behavior: when both day-of-month and day-of-week are
	// explicitly restricted (neither is '*'), either matching triggers the schedule.
	if !c.domWildcard && !c.dowWildcard {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

func parseCronField(field string, minVal, maxVal int, isDOW bool) (uint64, bool, error) {
	if field == "" {
		return 0, false, errors.New("empty field")
	}

	wildcard := field == "*"
	parts := strings.Split(field, ",")
	var mask uint64

	for _, part := range parts {
		if part == "" {
			return 0, false, fmt.Errorf("empty list element in %q", field)
		}

		base := part
		step := 1
		if slashIdx := strings.IndexByte(part, '/'); slashIdx >= 0 {
			base = part[:slashIdx]
			stepStr := part[slashIdx+1:]
			if base == "" || stepStr == "" || strings.ContainsRune(stepStr, '/') {
				return 0, false, fmt.Errorf("malformed step expression %q", part)
			}
			parsedStep, err := strconv.Atoi(stepStr)
			if err != nil || parsedStep <= 0 {
				return 0, false, fmt.Errorf("invalid step %q in %q", stepStr, part)
			}
			step = parsedStep
		}

		var start, end int
		switch {
		case base == "*":
			start, end = minVal, maxVal
		case strings.ContainsRune(base, '-'):
			dashParts := strings.Split(base, "-")
			if len(dashParts) != 2 || dashParts[0] == "" || dashParts[1] == "" {
				return 0, false, fmt.Errorf("malformed range %q", base)
			}
			a, err := strconv.Atoi(dashParts[0])
			if err != nil {
				return 0, false, fmt.Errorf("invalid range start %q", dashParts[0])
			}
			b, err := strconv.Atoi(dashParts[1])
			if err != nil {
				return 0, false, fmt.Errorf("invalid range end %q", dashParts[1])
			}
			if a < minVal || b > maxVal || a > b {
				return 0, false, fmt.Errorf("range %d-%d out of bounds [%d,%d]", a, b, minVal, maxVal)
			}
			start, end = a, b
		default:
			v, err := strconv.Atoi(base)
			if err != nil {
				return 0, false, fmt.Errorf("invalid value %q", base)
			}
			if v < minVal || v > maxVal {
				return 0, false, fmt.Errorf("value %d out of bounds [%d,%d]", v, minVal, maxVal)
			}
			start = v
			if strings.ContainsRune(part, '/') {
				end = maxVal
			} else {
				end = v
			}
		}

		for v := start; v <= end; v += step {
			bit := v
			if isDOW && bit == 7 {
				bit = 0
			}
			mask |= 1 << uint(bit)
		}
	}

	return mask, wildcard, nil
}

// SchedulerConfig configures the retrospective cron scheduler.
type SchedulerConfig struct {
	Config       config.RetroConfig
	Runner       RetroRunner
	Store        *store.Store
	Admitter     Admitter
	Now          func() time.Time
	TickInterval time.Duration
	Logger       *slog.Logger
}

// Scheduler evaluates retro.scan_cron and retro.pr_cron off the hot path,
// deduplicating per-minute triggers, respecting preemption admission checks, and
// serializing overlapping runs.
type Scheduler struct {
	cfg          config.RetroConfig
	runner       RetroRunner
	store        *store.Store
	admitter     Admitter
	now          func() time.Time
	tickInterval time.Duration
	logger       *slog.Logger

	scanExpr *CronExpr
	prExpr   *CronExpr

	runMu        sync.Mutex
	running      atomic.Bool
	lastFired    map[string]time.Time
	lastDeferred map[string]time.Time
}

// NewScheduler validates cron expressions and constructs a retro Scheduler.
func NewScheduler(cfg SchedulerConfig) (*Scheduler, error) {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	tickInterval := cfg.TickInterval
	if tickInterval <= 0 {
		tickInterval = defaultSchedulerTick
	}

	var scanExpr, prExpr *CronExpr
	if raw := strings.TrimSpace(cfg.Config.ScanCron); raw != "" {
		parsed, err := ParseCron(raw)
		if err != nil {
			return nil, fmt.Errorf("retro: invalid scan_cron: %w", err)
		}
		scanExpr = parsed
	}
	if raw := strings.TrimSpace(cfg.Config.PRCron); raw != "" {
		parsed, err := ParseCron(raw)
		if err != nil {
			return nil, fmt.Errorf("retro: invalid pr_cron: %w", err)
		}
		prExpr = parsed
	}

	if cfg.Config.Enabled && cfg.Runner == nil {
		return nil, errors.New("retro: runner is required when retro scheduler is enabled")
	}

	return &Scheduler{
		cfg:          cfg.Config,
		runner:       cfg.Runner,
		store:        cfg.Store,
		admitter:     cfg.Admitter,
		now:          nowFn,
		tickInterval: tickInterval,
		logger:       logger,
		scanExpr:     scanExpr,
		prExpr:       prExpr,
		lastFired:    make(map[string]time.Time),
		lastDeferred: make(map[string]time.Time),
	}, nil
}

// IsRunning reports whether the scheduler is currently executing a retro run.
func (s *Scheduler) IsRunning() bool {
	if s == nil {
		return false
	}
	return s.running.Load()
}

// Start runs the cron evaluation loop until ctx is cancelled.
func (s *Scheduler) Start(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !s.cfg.Enabled {
		<-ctx.Done()
		return
	}
	if ctx.Err() != nil {
		return
	}

	if err := s.Evaluate(ctx, s.now()); err != nil && ctx.Err() == nil {
		s.logger.Warn("initial retro schedule evaluation failed", "error", err)
	}

	ticker := time.NewTicker(s.tickInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.Evaluate(ctx, s.now()); err != nil && ctx.Err() == nil {
				s.logger.Warn("retro schedule evaluation failed", "error", err)
			}
		}
	}
}

// Evaluate checks ScanCron and PRCron against now, triggering at most one run
// per mode per minute while serializing runs and honoring Admitter.ShouldAdmit().
func (s *Scheduler) Evaluate(ctx context.Context, now time.Time) error {
	if s == nil || !s.cfg.Enabled || s.runner == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	t := now.UTC()
	minuteKey := t.Truncate(time.Minute)

	jobs := []struct {
		mode string
		expr *CronExpr
	}{
		{mode: ModeScan, expr: s.scanExpr},
		{mode: ModeApply, expr: s.prExpr},
	}

	var firstErr error
	for _, job := range jobs {
		if job.expr == nil || !job.expr.Match(t) {
			continue
		}
		if err := s.evaluateJob(ctx, job.mode, minuteKey); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (s *Scheduler) evaluateJob(ctx context.Context, mode string, minuteKey time.Time) error {
	s.runMu.Lock()
	defer s.runMu.Unlock()

	if ctx.Err() != nil {
		return ctx.Err()
	}

	if prev, ok := s.lastFired[mode]; ok && prev.Equal(minuteKey) {
		return nil
	}

	if s.admitter != nil {
		if admit, reason := s.admitter.ShouldAdmit(); !admit {
			if prevDef, ok := s.lastDeferred[mode]; !ok || !prevDef.Equal(minuteKey) {
				s.lastDeferred[mode] = minuteKey
				s.logger.Info("retro run deferred by capacity/preemption monitor",
					"mode", mode,
					"minute", minuteKey.Format(time.RFC3339),
					"reason", reason,
				)
				s.emitDeferredEvent(ctx, mode, minuteKey, reason)
			}
			return nil
		}
	}

	s.lastFired[mode] = minuteKey
	s.running.Store(true)
	defer s.running.Store(false)

	s.logger.Info("starting scheduled retro run",
		"mode", mode,
		"actor", SchedulerActorID,
		"minute", minuteKey.Format(time.RFC3339),
	)
	summary, err := s.runner.RunRetro(ctx, SchedulerActorID, mode)
	if err != nil {
		return fmt.Errorf("scheduled retro %s run: %w", mode, err)
	}
	s.logger.Info("scheduled retro run completed",
		"mode", mode,
		"run_id", summary.RunID,
		"clusters_found", summary.ClustersFound,
		"prs_opened", summary.PRsOpened,
		"project_issues_filed", summary.ProjectIssuesFiled,
		"core_issues_filed", summary.CoreIssuesFiled,
	)
	return nil
}

func (s *Scheduler) emitDeferredEvent(ctx context.Context, mode string, minuteKey time.Time, reason string) {
	if s.store == nil {
		return
	}
	payload, err := json.Marshal(map[string]any{
		"mode":   mode,
		"minute": minuteKey.Format(time.RFC3339),
		"reason": reason,
	})
	if err != nil {
		payload = []byte("{}")
	}
	if _, err := s.store.AppendEvent(ctx, store.Event{
		EventType:   "retro_deferred",
		ActorType:   "system",
		ActorID:     SchedulerActorID,
		PayloadJSON: string(payload),
		CreatedAt:   s.now().UTC(),
	}); err != nil {
		s.logger.Warn("failed to append retro_deferred event", "mode", mode, "error", err)
	}
}
