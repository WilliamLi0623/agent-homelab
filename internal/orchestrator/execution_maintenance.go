package orchestrator

import (
	"context"
	"errors"
	"fmt"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type MaintenanceWorker interface {
	ReconcileMaintenance(context.Context, store.ExecutionMaintenance) error
}
type ExecutionMaintenance struct {
	store    *store.Store
	worker   MaintenanceWorker
	capacity Capacity
}

func NewExecutionMaintenance(db *store.Store, worker MaintenanceWorker, capacity Capacity) (*ExecutionMaintenance, error) {
	if db == nil || worker == nil || capacity == nil {
		return nil, ErrObservationUnavailable
	}
	return &ExecutionMaintenance{db, worker, capacity}, nil
}

// RequestCancellation only persists intent. The same Controller observation
// loop performs external work; the request's disconnect cannot erase intent.
func (m *ExecutionMaintenance) RequestCancellation(ctx context.Context, task string, in store.CancellationRequest) (store.ExecutionMaintenance, error) {
	return m.store.RequestTaskCancellation(ctx, task, in)
}
func (m *ExecutionMaintenance) RunOnce(ctx context.Context) error {
	_, err := m.runPass(ctx)
	return err
}

// runPass is RunOnce that also returns the errors of single items. They name
// their attempt, stay pending and do not stop the pass.
func (m *ExecutionMaintenance) runPass(ctx context.Context) ([]error, error) {
	if err := m.store.RetainLegacyTerminalMaintenance(ctx); err != nil {
		return nil, err
	}
	items, err := m.store.ListPendingExecutionMaintenance(ctx)
	if err != nil {
		return nil, err
	}
	var failed []error
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return failed, err
		}
		if err := m.Reconcile(ctx, item); err != nil {
			failed = append(failed, fmt.Errorf("maintenance of task %s attempt %s: %w", item.TaskID, item.AttemptID, err))
		}
	}
	return failed, nil
}
func (m *ExecutionMaintenance) Reconcile(ctx context.Context, item store.ExecutionMaintenance) error {
	if item.State != "SETTLED" {
		if err := m.worker.ReconcileMaintenance(ctx, item); err != nil {
			// Worker stop/absence proof is independent of provisioning readback.
			// Recover a pre-Job START for the next pass, without resubmitting work.
			if recovery, ok := m.capacity.(interface {
				ReconcileProvisioning(context.Context, string, string) error
			}); ok {
				_ = recovery.ReconcileProvisioning(ctx, item.TaskID, item.AttemptID)
			}
			return err
		}
		var err error
		item, err = m.store.GetCancellation(ctx, item.ID)
		if err != nil {
			return err
		}
	}
	if item.State != "SETTLED" || !item.TerminalRecorded {
		return ErrCapacityReleaseUnsafe
	}
	claim, err := m.store.GetCapacityClaim(ctx, item.TaskID, item.AttemptID)
	if errors.Is(err, store.ErrCapacityClaimNotFound) {
		return m.store.CompleteMaintenanceCleanup(ctx, item.ID)
	}
	if err != nil {
		return err
	}
	node, err := capacity.DynamicHostname(claim.VMID, claim.Generation)
	if err != nil {
		return err
	}
	if err = m.capacity.Release(ctx, Claim{ID: claim.ID, TaskID: claim.TaskID, AttemptID: claim.AttemptID, VMID: claim.VMID, Generation: claim.Generation, KubeNode: node}); err != nil {
		return err
	}
	return m.store.CompleteMaintenanceCleanup(ctx, item.ID)
}
