package queue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/internal/preemption"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/store"
)

// OrphanSweeper removes lingering sandbox containers left behind by a previous
// daemon crash or host reboot. Satisfied by *sandbox.Runner.
type OrphanSweeper interface {
	SweepOrphans(ctx context.Context, project string) ([]string, error)
}

// Compile-time checks guaranteeing real implementations satisfy Scheduler interfaces.
var (
	_ PreemptionMonitor = (*preemption.Monitor)(nil)
	_ OrphanSweeper     = (*sandbox.Runner)(nil)
)

// AttachPreemptionMonitor registers a host resource / CI preemption monitor whose
// ShouldAdmit() check gates new run admission and whose Watch() loop preempts
// active runs immediately when host pressure or CI workloads appear.
func (s *Scheduler) AttachPreemptionMonitor(m *preemption.Monitor) {
	s.mu.Lock()
	if m == nil {
		s.monitor = nil
	} else {
		s.monitor = m
	}
	s.mu.Unlock()
	s.signal()
}

// SetOrphanSweeper configures the container orphan sweeper and project label
// used during RecoverOnStartup.
func (s *Scheduler) SetOrphanSweeper(sweeper OrphanSweeper, project string) {
	s.mu.Lock()
	s.sweeper = sweeper
	s.project = strings.TrimSpace(project)
	s.mu.Unlock()
}

// RecoverOnStartup performs crash recovery before the scheduler begins admitting runs:
//  1. Sweeps any lingering Docker containers labeled for this project (if an
//     OrphanSweeper is configured) and records an `orphans_swept` system event.
//  2. Finds any runs left in `status == "running"` in SQLite (e.g. after SIGKILL
//     or host reboot), transitions any stuck `"running"` steps and the run itself
//     to `status = "preempted"`, and records a `run_recovered` system event so the
//     scheduler immediately re-admits them from their last completed step checkpoint.
func (s *Scheduler) RecoverOnStartup(ctx context.Context) error {
	if s.store == nil {
		return errors.New("queue: store is nil")
	}

	s.mu.Lock()
	sweeper := s.sweeper
	project := s.project
	s.mu.Unlock()

	var errs []error

	if sweeper != nil {
		removed, sweepErr := sweeper.SweepOrphans(ctx, project)
		if len(removed) > 0 {
			s.logger.Warn("swept orphan sandbox containers on startup",
				"project", project,
				"count", len(removed),
				"container_ids", removed,
			)
			s.recordSystemEvent("", "orphans_swept", "recovery", map[string]any{
				"project":       project,
				"count":         len(removed),
				"container_ids": removed,
			})
		}
		if sweepErr != nil {
			errs = append(errs, fmt.Errorf("queue: sweep orphan containers: %w", sweepErr))
		}
	}

	runningRuns, err := s.store.ListRuns(ctx, store.RunFilter{Status: "running"})
	if err != nil {
		errs = append(errs, fmt.Errorf("queue: list running runs for recovery: %w", err))
		return errors.Join(errs...)
	}

	now := time.Now().UTC()
	recoveredCount := 0
	for _, run := range runningRuns {
		steps, stepErr := s.store.ListSteps(ctx, run.ID)
		if stepErr != nil {
			errs = append(errs, fmt.Errorf("queue: list steps for run %s: %w", run.ID, stepErr))
		} else {
			for _, st := range steps {
				if st.Status == "running" {
					st.Status = "preempted"
					st.FinishedAt = &now
					if saveErr := s.store.SaveStep(ctx, st); saveErr != nil {
						errs = append(errs, fmt.Errorf("queue: mark step %s preempted: %w", st.ID, saveErr))
					}
				}
			}
		}

		run.Status = "preempted"
		run.FinishedAt = nil
		if updateErr := s.store.UpdateRun(ctx, run); updateErr != nil {
			errs = append(errs, fmt.Errorf("queue: mark recovered run %s preempted: %w", run.ID, updateErr))
			continue
		}

		recoveredCount++
		s.logger.Info("recovered interrupted run on startup",
			"run_id", run.ID,
			"current_step", run.CurrentStep,
		)
		s.recordSystemEvent(run.ID, "run_recovered", "recovery", map[string]any{
			"previous_status": "running",
			"current_step":    run.CurrentStep,
		})
	}

	if recoveredCount > 0 {
		s.signal()
	}

	return errors.Join(errs...)
}

func (s *Scheduler) startPreemptionWatcher(ctx context.Context) {
	s.mu.Lock()
	mon := s.monitor
	s.mu.Unlock()
	if mon == nil {
		return
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		mon.Watch(ctx, func(reason string) {
			s.logger.Warn("preemption triggered by host monitor", "reason", reason)
			s.PreemptActive(reason)
		})
	}()
}
