package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

var _ Capacity = (*PodCapacityAdapter)(nil)

// PodCapacityAdapter manages logical attempt capacity claims and Kubernetes
// Job/Pod cleanup directly on a static K3s cluster without Proxmox LXC clones
// or Kubernetes Node lifecycle mutations.
type PodCapacityAdapter struct {
	releaseGate WorkerReleaseGate
	store       *store.Store
	runtime     *k3s.KubernetesRuntime
	releasingMu sync.Mutex
	releasing   map[string]struct{}
}

// NewControlledPodCapacityAdapter constructs a Pod-only capacity adapter bound
// to the Controller's durable release gate and pinned Kubernetes cleanup.
func NewControlledPodCapacityAdapter(database *store.Store, runtime *k3s.KubernetesRuntime, gate WorkerReleaseGate) (*PodCapacityAdapter, error) {
	if database == nil || runtime == nil || gate == nil {
		return nil, ErrCapacityReleaseUnsafe
	}
	return &PodCapacityAdapter{
		store:       database,
		runtime:     runtime,
		releaseGate: gate,
	}, nil
}

func (a *PodCapacityAdapter) Create(ctx context.Context, request ClaimRequest) (Claim, error) {
	if a == nil || a.store == nil || a.runtime == nil || request.TaskID == "" || request.AttemptID == "" {
		return Claim{}, fmt.Errorf("invalid pod capacity claim request")
	}
	generation := deterministicGeneration(request.TaskID, request.AttemptID)
	stored, _, err := a.store.ClaimStaticCapacity(ctx, store.CapacityClaimRequest{
		TaskID:     request.TaskID,
		AttemptID:  request.AttemptID,
		Generation: generation,
		Priority:   1,
	})
	if err != nil {
		return Claim{}, err
	}
	// KubeNode is intentionally empty so Broker.Dispatch leaves podSpec.nodeName
	// unset and lets Kueue + kube-scheduler place the Pod on worker Nodes.
	return Claim{
		ID:         stored.ID,
		VMID:       stored.VMID,
		TaskID:     stored.TaskID,
		AttemptID:  stored.AttemptID,
		Generation: stored.Generation,
	}, nil
}

func (a *PodCapacityAdapter) Release(ctx context.Context, claim Claim) error {
	if a == nil || a.store == nil || a.runtime == nil || a.releaseGate == nil || claim.ID == "" || claim.TaskID == "" || claim.AttemptID == "" || claim.Generation == "" {
		return ErrCapacityReleaseUnsafe
	}
	kubeNode := claim.KubeNode
	if kubeNode == "" {
		derived, err := capacity.DynamicHostname(claim.VMID, claim.Generation)
		if err != nil {
			return ErrCapacityReleaseUnsafe
		}
		kubeNode = derived
	}
	ledgerClaim := Claim{
		ID:         claim.ID,
		VMID:       claim.VMID,
		TaskID:     claim.TaskID,
		AttemptID:  claim.AttemptID,
		Generation: claim.Generation,
		KubeNode:   kubeNode,
	}

	in, err := a.store.GetExecutionInput(ctx, ledgerClaim.TaskID, ledgerClaim.AttemptID)
	if err != nil {
		return ErrCapacityReleaseUnsafe
	}
	releaseRevision := in.Revision
	if err := a.releaseGate.MayRelease(ctx, ledgerClaim.TaskID, ledgerClaim.AttemptID); err != nil {
		return ErrCapacityReleaseUnsafe
	}

	stored, err := a.store.GetCapacityClaim(ctx, ledgerClaim.TaskID, ledgerClaim.AttemptID)
	if errors.Is(err, store.ErrCapacityClaimNotFound) {
		progress, progressErr := a.store.GetReleaseProgress(ctx, ledgerClaim.TaskID, ledgerClaim.AttemptID)
		if progressErr == nil && releaseProgressMatchesClaim(progress, ledgerClaim) && progress.Step == store.ReleaseStepDone && progress.State == store.ReleaseStateCompleted {
			return a.settleAdmission(ctx, ledgerClaim)
		}
		return ErrCapacityReleaseUnsafe
	}
	if err != nil || stored.ID != ledgerClaim.ID || stored.VMID != ledgerClaim.VMID || stored.Generation != ledgerClaim.Generation || stored.State != store.CapacityClaimed {
		return ErrCapacityReleaseUnsafe
	}

	progress, _, err := a.store.EnsureReleaseProgress(ctx, store.ReleaseProgressRequest{
		TaskID:     ledgerClaim.TaskID,
		AttemptID:  ledgerClaim.AttemptID,
		VMID:       ledgerClaim.VMID,
		Generation: ledgerClaim.Generation,
		KubeNode:   ledgerClaim.KubeNode,
	})
	if err != nil || progress.State == store.ReleaseStateUnknown {
		return ErrCapacityReleaseUnsafe
	}
	if progress.Step == store.ReleaseStepDone && progress.State == store.ReleaseStateCompleted {
		if err := a.releaseHoldsAdmission(ctx, ledgerClaim); err != nil {
			if settleErr := a.settleAdmission(ctx, ledgerClaim); settleErr != nil {
				return settleErr
			}
			return err
		}
		return a.finishRelease(ctx, ledgerClaim)
	}

	if _, err := a.store.BeginExecutionReleaseAtRevision(ctx, ledgerClaim.TaskID, ledgerClaim.AttemptID, releaseRevision); err != nil {
		return fmt.Errorf("%w: execution admission: %w", ErrCapacityReleaseUnsafe, err)
	}

	occurrence := progress.Occurrence()
	if progress.State == store.ReleaseStateRunning && releaseStepMutates(progress.Step) {
		if a.releaseInFlight(ledgerClaim) {
			return fmt.Errorf("%w: release step %s is in flight", ErrCapacityReleaseUnsafe, progress.Step)
		}
		summary := fmt.Sprintf("release step %s was in flight and its outcome was not recorded; external outcome is unknown", progress.Step)
		if _, err := a.store.AdvanceReleaseProgress(ctx, ledgerClaim.TaskID, ledgerClaim.AttemptID, occurrence, progress.Step, store.ReleaseStateUnknown, summary); err != nil {
			return fmt.Errorf("%w: persist UNKNOWN for in-flight step %s: %w", ErrCapacityReleaseUnsafe, progress.Step, err)
		}
		return fmt.Errorf("%w: step %s is UNKNOWN until reconciled", ErrCapacityReleaseUnsafe, progress.Step)
	}

	needCleanup := true
	if progress.Step == store.ReleaseStepDrain && progress.State == store.ReleaseStateCompleted {
		needCleanup = false
	} else if progress.Step != store.ReleaseStepNone && progress.Step != store.ReleaseStepDrain {
		return ErrCapacityReleaseUnsafe
	}

	if !a.beginRelease(ledgerClaim) {
		return fmt.Errorf("%w: release is already in flight", ErrCapacityReleaseUnsafe)
	}
	defer a.endRelease(ledgerClaim)

	if needCleanup {
		next, err := a.store.AdvanceReleaseProgress(ctx, ledgerClaim.TaskID, ledgerClaim.AttemptID, occurrence, store.ReleaseStepDrain, store.ReleaseStateRunning, "")
		if errors.Is(err, store.ErrReleaseProgressConflict) {
			return fmt.Errorf("%w: release step %s is owned by another release: %w", ErrCapacityReleaseUnsafe, store.ReleaseStepDrain, err)
		}
		if err != nil {
			return err
		}
		occurrence = next

		cleanupErr := a.cleanupExecution(ctx, ledgerClaim.TaskID, ledgerClaim.AttemptID)
		checkpointCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseCheckpointTimeout)
		state := store.ReleaseStateCompleted
		summary := ""
		if cleanupErr != nil {
			state = store.ReleaseStateUnknown
			summary = fmt.Sprintf("external release outcome is unknown: %v", cleanupErr)
			if len(summary) > 2048 {
				summary = summary[:2048]
			}
		}
		next, cpErr := a.store.AdvanceReleaseProgress(checkpointCtx, ledgerClaim.TaskID, ledgerClaim.AttemptID, occurrence, store.ReleaseStepDrain, state, summary)
		cancel()
		if cpErr != nil {
			return cpErr
		}
		occurrence = next
		if cleanupErr != nil {
			return cleanupErr
		}
	}

	if _, err := a.store.AdvanceReleaseProgress(ctx, ledgerClaim.TaskID, ledgerClaim.AttemptID, occurrence, store.ReleaseStepDone, store.ReleaseStateCompleted, ""); err != nil {
		return err
	}
	return a.finishRelease(ctx, ledgerClaim)
}

func (a *PodCapacityAdapter) cleanupExecution(ctx context.Context, taskID, attemptID string) error {
	in, err := a.store.GetExecutionInput(ctx, taskID, attemptID)
	if err != nil {
		return err
	}
	in = neverStartedCleanupPinForStore(ctx, a.store, in)
	route, err := k3s.ExpectedRouteLabels(ctx, a.store, taskID, attemptID)
	if err != nil {
		return err
	}
	return a.runtime.CleanupExecutionPinned(ctx, in, route)
}

func (a *PodCapacityAdapter) SettleRefusedDispatch(ctx context.Context, claim Claim) error {
	if err := a.Release(ctx, claim); err != nil {
		return err
	}
	return a.store.FailReleasedUnstartedAttempt(ctx, claim.TaskID, claim.AttemptID)
}

func (a *PodCapacityAdapter) ReconcileRelease(ctx context.Context, claim Claim, observation store.ReleaseObservation) error {
	if a == nil || a.store == nil || claim.ID == "" || claim.TaskID == "" || claim.AttemptID == "" || claim.Generation == "" || claim.KubeNode == "" {
		return ErrCapacityReleaseUnsafe
	}
	stored, err := a.store.GetCapacityClaim(ctx, claim.TaskID, claim.AttemptID)
	if err != nil || stored.ID != claim.ID || stored.VMID != claim.VMID || stored.Generation != claim.Generation {
		return ErrCapacityReleaseUnsafe
	}
	return a.store.ReconcileReleaseObservation(ctx, claim.TaskID, claim.AttemptID, claim.VMID, claim.Generation, claim.KubeNode, observation.ExpectedStep, observation.Resolution, observation.Nonce, observation.ExpectedUpdatedAt, observation.Audit, observation.Proof)
}

func (a *PodCapacityAdapter) finishRelease(ctx context.Context, claim Claim) error {
	progress, err := a.store.GetReleaseProgress(ctx, claim.TaskID, claim.AttemptID)
	if err != nil {
		return fmt.Errorf("%w: completed release evidence: %w", ErrCapacityLedgerReconciliation, err)
	}
	if !releaseProgressMatchesClaim(progress, claim) || progress.Step != store.ReleaseStepDone || progress.State != store.ReleaseStateCompleted {
		return fmt.Errorf("%w: completed release evidence does not match claim %s", ErrCapacityLedgerReconciliation, claim.ID)
	}
	if err := a.store.DeleteCapacityClaimIfState(ctx, claim.TaskID, claim.AttemptID, claim.VMID, store.CapacityClaimed); err != nil && !errors.Is(err, store.ErrCapacityClaimConflict) {
		return fmt.Errorf("%w: released claim cleanup: %v", ErrCapacityLedgerReconciliation, err)
	}
	return a.settleAdmission(ctx, claim)
}

func (a *PodCapacityAdapter) releaseHoldsAdmission(ctx context.Context, claim Claim) error {
	handle, err := a.store.GetExecutionHandle(ctx, claim.AttemptID)
	if err != nil {
		return fmt.Errorf("%w: claim next to a completed release has no attributable admission: %v", ErrCapacityLedgerReconciliation, err)
	}
	if handle.TaskID != claim.TaskID || handle.OperationKind != store.ExecutionOperationRelease || handle.OperationID == "" {
		return fmt.Errorf("%w: claim %s next to a completed release cannot be attributed to it; kept for reconciliation", ErrCapacityLedgerReconciliation, claim.ID)
	}
	return nil
}

func (a *PodCapacityAdapter) settleAdmission(ctx context.Context, claim Claim) error {
	if err := a.store.EndExecutionRelease(ctx, claim.TaskID, claim.AttemptID); err != nil {
		return fmt.Errorf("%w: settle execution admission: %w", ErrCapacityLedgerReconciliation, err)
	}
	return nil
}

func (a *PodCapacityAdapter) beginRelease(claim Claim) bool {
	a.releasingMu.Lock()
	defer a.releasingMu.Unlock()
	if a.releasing == nil {
		a.releasing = map[string]struct{}{}
	}
	if _, exists := a.releasing[releaseKey(claim)]; exists {
		return false
	}
	a.releasing[releaseKey(claim)] = struct{}{}
	return true
}

func (a *PodCapacityAdapter) endRelease(claim Claim) {
	a.releasingMu.Lock()
	defer a.releasingMu.Unlock()
	delete(a.releasing, releaseKey(claim))
}

func (a *PodCapacityAdapter) releaseInFlight(claim Claim) bool {
	a.releasingMu.Lock()
	defer a.releasingMu.Unlock()
	_, running := a.releasing[releaseKey(claim)]
	return running
}
