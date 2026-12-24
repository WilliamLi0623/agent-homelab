package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type ObservationReport struct {
	Inspected int
	NotReady  int
	Completed int
	Failed    int
	Unknown   int
	// Paused counts attempts whose initial worker turn was withheld because
	// Controller intake is paused. It is not an error: nothing was sent.
	Paused int
	Errors []error
	// MaintenanceErrors holds the failures of single cancellation and cleanup
	// records in the same pass; those records stay pending.
	MaintenanceErrors []error
}

// ObservationLoop polls durable dispatch specifications. It is deliberately
// a separate component so the Controller can start it after dependencies are
// assembled and tests can run one bounded pass without sleeping.
type ObservationLoop struct {
	store       *store.Store
	consumer    *ResultConsumer
	maintenance *ExecutionMaintenance
}

func NewObservationLoop(database *store.Store, consumer *ResultConsumer) *ObservationLoop {
	return &ObservationLoop{store: database, consumer: consumer}
}

func (l *ObservationLoop) WithMaintenance(m *ExecutionMaintenance) *ObservationLoop {
	l.maintenance = m
	return l
}

func (l *ObservationLoop) RunOnce(ctx context.Context) (ObservationReport, error) {
	if l == nil || l.store == nil || l.consumer == nil {
		return ObservationReport{}, ErrObservationUnavailable
	}
	var report ObservationReport
	if l.maintenance != nil {
		var err error
		if report.MaintenanceErrors, err = l.maintenance.runPass(ctx); err != nil {
			return report, err
		}
	}
	specs, err := l.store.ListPendingAttemptExecutionSpecs(ctx)
	if err != nil {
		return report, err
	}
	report.Inspected = len(specs)
	for _, spec := range specs {
		_, _, err := l.consumer.ObserveAndCompleteStored(ctx, spec.TaskID, spec.AttemptID)
		switch {
		case err == nil:
			report.Completed++
		case errors.Is(err, ErrCompletionNotReady):
			report.NotReady++
		case errors.Is(err, ErrWorkerFailed), errors.Is(err, ErrWorkerCancelled):
			if l.maintenance != nil && errors.Is(err, ErrWorkerFailed) {
				if _, settleErr := l.store.QueueFailedTurn(ctx, spec.TaskID, spec.AttemptID); settleErr != nil {
					report.Errors = append(report.Errors, fmt.Errorf("attempt %s: record failed turn: %w", spec.AttemptID, settleErr))
				}
			}
			report.Failed++
			report.Errors = append(report.Errors, fmt.Errorf("attempt %s: %w", spec.AttemptID, err))
		case errors.Is(err, k3s.ErrIntakePaused):
			report.Paused++
		case errors.Is(err, ErrWorkerNeverStarted):
			report.Failed++
			report.Errors = append(report.Errors, err)
		case errors.Is(err, k3s.ErrUnknown), errors.Is(err, k3s.ErrUnknownUnresolved):
			report.Unknown++
			report.Errors = append(report.Errors, fmt.Errorf("attempt %s: %w", spec.AttemptID, err))
		default:
			report.Errors = append(report.Errors, fmt.Errorf("attempt %s: %w", spec.AttemptID, err))
		}
		if err := ctx.Err(); err != nil {
			return report, err
		}
	}
	return report, nil
}

// Run keeps polling until cancellation. Per-attempt errors are returned in
// the report and do not stop unrelated attempts in the same pass; each is
// logged once and again only after errorRepeatInterval, so a stuck attempt is
// visible without a line on every pass. Logging changes no retry. A failed
// pass (for example a store that stayed busy past its wait) is logged and
// retried after the interval: every pass only reads back durable records and
// resumes them, so retrying it never replays an UNKNOWN mutation, and the
// recovery loop must outlive a transient failure of its database.
func (l *ObservationLoop) Run(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		return errors.New("observation interval must be positive")
	}
	if l == nil || l.store == nil || l.consumer == nil {
		return ErrObservationUnavailable
	}
	journal := errorJournal{}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		report, err := l.RunOnce(ctx)
		if ctx.Err() == nil {
			for _, message := range journal.fresh(time.Now(), append(report.MaintenanceErrors, report.Errors...)) {
				log.Printf("observation error (repeats suppressed for %s): %s", errorRepeatInterval, message)
			}
			if err != nil {
				log.Printf("observation pass failed; retrying in %s: %v", interval, err)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}
