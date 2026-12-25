package orchestrator

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

var (
	ErrCapacityUnknown              = errors.New("capacity claim has unknown external outcome")
	ErrCapacityLedgerReconciliation = errors.New("capacity ledger requires reconciliation")
	ErrCapacityReleaseUnsafe        = errors.New("capacity release is not safe to perform")
	// ErrCapacityPreflightUnavailable reports that the read-only target VMID
	// check could not be completed. Nothing was submitted and the reservation
	// was withdrawn through a recorded refusal, so the attempt may be
	// dispatched again later. It is not an UNKNOWN outcome.
	ErrCapacityPreflightUnavailable = errors.New("capacity target VMID preflight unavailable; nothing was submitted")
)

// releaseCheckpointTimeout bounds persisting one provisioning or release
// outcome after its external operation was submitted.
const releaseCheckpointTimeout = 10 * time.Second

// provisioningStepTimeout bounds one admitted clone or start, including the
// observation of its task. It is longer than the runtime's own bounds (one
// exchange plus the task wait), so in normal operation those decide first.
const provisioningStepTimeout = 5 * time.Minute

var _ Capacity = (*CapacityAdapter)(nil)

type CapacityClaimRequest struct {
	TaskID       string
	AttemptID    string
	Generation   string
	Priority     int
	VMID         int
	TemplateVMID int
	Hostname     string
	Storage      string
	Bridge       string
	Cores        int
	MemoryMiB    int
	DiskGiB      int
}

type WorkerReleaseGate interface {
	MayRelease(context.Context, string, string) error
}

type CapacityAdapter struct {
	releaseGate WorkerReleaseGate
	store       *store.Store
	manager     *capacity.Manager
	config      CapacityAdapterConfig
	releaseOps  capacity.WorkerReleaseOperations
	// releasing holds the attempts whose release this adapter is running, so a
	// second caller on the same adapter does not mistake the live owner's
	// in-flight step for a lost one.
	releasingMu sync.Mutex
	releasing   map[string]struct{}
	// provisioning holds the attempts whose start this adapter has admitted
	// or is about to admit and whose outcome is not yet persisted, so a
	// stopped read-back is never taken while this adapter's own start of the
	// same worker may still be submitted or in flight.
	provisioningMu sync.Mutex
	provisioning   map[string]struct{}
	// cloneSlot admits one clone at a time. It is taken before the clone is
	// admitted in the ledger: a caller that stops waiting for it has submitted
	// nothing and can still withdraw its reservation.
	cloneSlot chan struct{}
	// beforeReleaseIntent is a test seam called after a Release decided what
	// to submit and before its first intent is written. Production leaves it
	// nil.
	beforeReleaseIntent func()
	// afterStartAdmission is a test seam called after the START admission
	// committed and before the start is submitted. Production leaves it nil.
	afterStartAdmission func()
}

type CapacityAdapterConfig struct {
	TemplateVMID      int
	Priority          int
	Hostname          string
	Storage           string
	Bridge            string
	Cores             int
	MemoryMiB         int
	DiskGiB           int
	ReleaseOperations capacity.WorkerReleaseOperations
}

func NewCapacityAdapter(database *store.Store, manager *capacity.Manager, templateVMID int) *CapacityAdapter {
	return NewCapacityAdapterWithConfig(database, manager, CapacityAdapterConfig{TemplateVMID: templateVMID, Priority: 1})
}

// NewControlledCapacityAdapter requires a custody/never-started proof on every
// release entry, including historical DONE and missing-claim shortcuts.
func NewControlledCapacityAdapter(database *store.Store, manager *capacity.Manager, config CapacityAdapterConfig, gate WorkerReleaseGate) (*CapacityAdapter, error) {
	if database == nil || manager == nil || gate == nil {
		return nil, ErrCapacityReleaseUnsafe
	}
	adapter := NewCapacityAdapterWithConfig(database, manager, config)
	adapter.releaseGate = gate
	return adapter, nil
}
func NewCapacityAdapterWithConfig(database *store.Store, manager *capacity.Manager, config CapacityAdapterConfig) *CapacityAdapter {
	return &CapacityAdapter{store: database, manager: manager, config: config, releaseOps: config.ReleaseOperations, cloneSlot: make(chan struct{}, 1)}
}

func (a *CapacityAdapter) Create(ctx context.Context, request ClaimRequest) (Claim, error) {
	if a == nil || a.store == nil || a.manager == nil || request.TaskID == "" || request.AttemptID == "" || a.config.Priority <= 0 {
		return Claim{}, fmt.Errorf("invalid capacity claim request")
	}
	stored, err := a.claim(ctx, CapacityClaimRequest{
		TaskID: request.TaskID, AttemptID: request.AttemptID,
		Generation: deterministicGeneration(request.TaskID, request.AttemptID),
		Priority:   a.config.Priority, TemplateVMID: a.config.TemplateVMID,
		Hostname: a.config.Hostname, Storage: a.config.Storage, Bridge: a.config.Bridge,
		Cores: a.config.Cores, MemoryMiB: a.config.MemoryMiB, DiskGiB: a.config.DiskGiB,
	})
	kubeNode, identityErr := capacity.DynamicHostname(stored.VMID, stored.Generation)
	if err == nil && identityErr != nil {
		err = identityErr
	}
	return Claim{ID: stored.ID, VMID: stored.VMID, TaskID: stored.TaskID, AttemptID: stored.AttemptID, Generation: stored.Generation, KubeNode: kubeNode}, err
}

func (a *CapacityAdapter) Claim(ctx context.Context, request CapacityClaimRequest) (store.CapacityClaim, error) {
	if a == nil || a.store == nil || a.manager == nil {
		return store.CapacityClaim{}, fmt.Errorf("capacity adapter is not configured")
	}
	return a.claim(ctx, request)
}

// recordOutcome persists what is already known about a claim on a detached,
// bounded context. The outcome must reach the ledger although the caller is
// gone: a lost one strands the claim in a phase that nothing settles.
func recordOutcome(ctx context.Context, write func(context.Context) error) error {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseCheckpointTimeout)
	defer cancel()
	return write(writeCtx)
}

func (a *CapacityAdapter) refuseClaim(ctx context.Context, claim store.CapacityClaim) error {
	return recordOutcome(ctx, func(ctx context.Context) error { return a.store.RefuseCapacityClaim(ctx, claim) })
}

func (a *CapacityAdapter) markClaimUnknown(ctx context.Context, claim store.CapacityClaim) error {
	return recordOutcome(ctx, func(ctx context.Context) error {
		return a.store.TransitionCapacityClaimState(ctx, claim.TaskID, claim.AttemptID, store.CapacityCreating, store.CapacityUnknown)
	})
}

// admitMutation records the intent to clone or start. It is detached so that
// a caller leaving at this moment cannot make the admission itself uncertain.
func (a *CapacityAdapter) admitMutation(ctx context.Context, claim store.CapacityClaim, phase string) error {
	return recordOutcome(ctx, func(ctx context.Context) error {
		return a.store.BeginCapacityMutation(ctx, claim.TaskID, claim.AttemptID, phase)
	})
}

// cloneWorker waits for the clone slot, admits the clone and submits it once.
// admitted reports whether the CLONE admission is recorded. Until then the
// caller's context may stop it; an admitted clone is observed to its end, as
// giving up on it would only turn a known outcome into an UNKNOWN one.
func (a *CapacityAdapter) cloneWorker(ctx context.Context, claim store.CapacityClaim, request capacity.CreateRequest) (node capacity.Node, admitted bool, err error) {
	select {
	case a.cloneSlot <- struct{}{}:
		defer func() { <-a.cloneSlot }()
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		return capacity.Node{}, false, fmt.Errorf("%w: dispatch ended before the clone was admitted: %w", capacity.ErrRejected, context.Cause(ctx))
	}
	if err := a.admitMutation(ctx, claim, "CLONE"); err != nil {
		return capacity.Node{}, false, err
	}
	cloneCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), provisioningStepTimeout)
	defer cancel()
	node, err = a.manager.Create(cloneCtx, request)
	return node, true, err
}

func (a *CapacityAdapter) startWorker(ctx context.Context, node capacity.Node) error {
	startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), provisioningStepTimeout)
	defer cancel()
	return a.manager.Start(startCtx, node)
}

// claim reserves and provisions the attempt's worker. The caller's context
// governs it only while nothing was submitted, and a caller that leaves then
// has its reservation withdrawn. Once the clone is admitted the provisioning
// runs to a recorded outcome on its own bounded contexts.
func (a *CapacityAdapter) claim(ctx context.Context, request CapacityClaimRequest) (store.CapacityClaim, error) {
	blocked := map[int]struct{}{}
	for tries := 0; tries < 1000; tries++ {
		// Upgrade recovery for an orphan reservation with no admitted effect.
		if err := a.store.ClearRefusedCapacityAdmission(ctx, request.TaskID, request.AttemptID); err != nil {
			return store.CapacityClaim{}, err
		}
		// Detached: a caller leaving at its commit must not lose track of an
		// inserted reservation. The preflight below then withdraws it.
		var claim store.CapacityClaim
		var created bool
		if err := recordOutcome(ctx, func(ctx context.Context) (err error) {
			claim, created, err = a.store.ClaimCapacityExcluding(ctx, store.CapacityClaimRequest{
				TaskID: request.TaskID, AttemptID: request.AttemptID, Generation: request.Generation,
				Priority: request.Priority, VMID: request.VMID,
			}, blocked)
			return err
		}); err != nil {
			return store.CapacityClaim{}, err
		}
		if !created {
			phase, phaseErr := a.store.CapacityAdmissionPhase(ctx, claim.TaskID, claim.AttemptID)
			if phaseErr != nil {
				return claim, phaseErr
			}
			if phase == "REFUSED" {
				if err := a.store.DeleteRefusedCapacityClaim(ctx, claim); err != nil {
					return claim, err
				}
				continue
			}
			if claim.State == store.CapacityUnknown {
				return claim, ErrCapacityUnknown
			}
			if phase == "START_FAILED" {
				// The start was refused or read back stopped; the clone is
				// waiting for release and is never started again.
				return claim, fmt.Errorf("%w: worker start failed; awaiting release", ErrCapacityLedgerReconciliation)
			}
			if claim.State == store.CapacityCreating {
				return claim, fmt.Errorf("%w: claim remains CREATING", ErrCapacityLedgerReconciliation)
			}
			if claim.State != store.CapacityClaimed {
				return claim, ErrCapacityLedgerReconciliation
			}
			// A reservation and a completed creation share CLAIMED. Recovery
			// may only observe readiness, never infer it or replay creation/start.
			if err := a.manager.VerifyReady(ctx, capacity.Node{
				VMID: claim.VMID, Generation: claim.Generation, TaskID: claim.TaskID,
				AttemptID: claim.AttemptID, KubeNode: workerHostname(claim.VMID, claim.Generation),
			}); err != nil {
				return claim, fmt.Errorf("%w: reserved worker readiness: %w", ErrCapacityLedgerReconciliation, err)
			}
			// A running worker is not a durable provisioning checkpoint: the
			// snapshot above may be a reservation whose owner has since cloned
			// and started the worker without recording READY. Only the same
			// claim, durably READY after the observation, authorizes execution.
			if err := a.durablyReady(ctx, claim); err != nil {
				return claim, err
			}
			return claim, nil
		}

		available, err := a.manager.TargetAvailable(ctx, claim.VMID)
		if err != nil {
			// The inventory read mutates nothing, so its failure is not an
			// uncertain outcome: refuse to proceed for now. This caller just
			// inserted the claim and its admission is still RESERVED (no clone
			// was admitted); RefuseCapacityClaim checks exactly that under the
			// writer lock and withdraws both through the durable REFUSED record,
			// so a later dispatch of the attempt starts from a fresh claim. A
			// claim with any admitted mutation never reaches this branch.
			if refuseErr := a.refuseClaim(ctx, claim); refuseErr != nil {
				return claim, fmt.Errorf("%w: %w: withdraw reservation after failed preflight: %w", ErrCapacityPreflightUnavailable, ErrCapacityLedgerReconciliation, refuseErr)
			}
			return store.CapacityClaim{}, fmt.Errorf("%w: %v", ErrCapacityPreflightUnavailable, err)
		}
		if !available {
			if err := a.refuseClaim(ctx, claim); err != nil {
				return claim, err
			}
			if request.VMID != 0 {
				return claim, capacity.ErrVMIDOccupied
			}
			blocked[claim.VMID] = struct{}{}
			continue
		}
		templateVMID := request.TemplateVMID
		if templateVMID == 0 {
			templateVMID = a.config.TemplateVMID
		}
		// The intent: only the caller that inserted the claim, and only from
		// the CLAIMED state it observed, may record that it is about to clone.
		createdNode, admitted, err := a.cloneWorker(ctx, claim, capacity.CreateRequest{
			VMID: claim.VMID, Generation: claim.Generation, TaskID: claim.TaskID,
			TemplateVMID: templateVMID, Hostname: workerHostname(claim.VMID, claim.Generation),
			Storage: request.Storage, Bridge: request.Bridge, Cores: request.Cores, MemoryMiB: request.MemoryMiB, DiskGiB: request.DiskGiB,
			Metadata: workerMetadata(claim),
		})
		if !admitted {
			if errors.Is(err, capacity.ErrRejected) {
				if cleanupErr := a.refuseClaim(ctx, claim); cleanupErr != nil {
					return claim, fmt.Errorf("%w: withdraw reservation before clone: %w", ErrCapacityLedgerReconciliation, cleanupErr)
				}
			}
			return store.CapacityClaim{}, err
		}
		claim.State = store.CapacityCreating
		if errors.Is(err, capacity.ErrVMIDOccupied) && !errors.Is(err, capacity.ErrUnknown) {
			if cleanupErr := a.refuseClaim(ctx, claim); cleanupErr != nil {
				return claim, cleanupErr
			}
			if request.VMID != 0 {
				return claim, err
			}
			blocked[claim.VMID] = struct{}{}
			continue
		}
		if errors.Is(err, capacity.ErrUnknown) {
			if persistErr := a.markClaimUnknown(ctx, claim); persistErr != nil {
				claim.State = store.CapacityCreating
				return claim, fmt.Errorf("%w: %w: persist UNKNOWN claim: %w", capacity.ErrUnknown, ErrCapacityLedgerReconciliation, persistErr)
			}
			claim.State = store.CapacityUnknown
			return claim, err
		}
		if err != nil {
			if errors.Is(err, capacity.ErrRejected) {
				if cleanupErr := a.refuseClaim(ctx, claim); cleanupErr != nil {
					return claim, fmt.Errorf("%w: rejected capacity claim cleanup: %w", ErrCapacityLedgerReconciliation, cleanupErr)
				}
			}
			return claim, err
		}
		if err := recordOutcome(ctx, func(ctx context.Context) error {
			return a.store.RecordCapacityMutation(ctx, claim.TaskID, claim.AttemptID, "CLONE", "CLONED")
		}); err != nil {
			return claim, err
		}
		// Mark this attempt's start as in flight BEFORE the START admission
		// commits and keep it until the start outcome is persisted (every
		// path below returns). A cancellation's read-back (ReconcileProvisioning)
		// therefore can never observe the clone stopped and record
		// START_FAILED between the admission and the owner's only start, or
		// between the start and its recorded outcome.
		a.beginProvisioning(claim)
		defer a.endProvisioning(claim)
		if err := a.admitMutation(ctx, claim, "START"); err != nil {
			if errors.Is(err, store.ErrCancellationRequested) {
				return claim, err
			}
			return claim, fmt.Errorf("%w: admit capacity start after clone: %w", ErrCapacityLedgerReconciliation, err)
		}
		if a.afterStartAdmission != nil {
			a.afterStartAdmission()
		}
		if err := a.startWorker(ctx, createdNode); errors.Is(err, capacity.ErrUnknown) {
			if persistErr := a.markClaimUnknown(ctx, claim); persistErr != nil {
				claim.State = store.CapacityCreating
				return claim, fmt.Errorf("%w: %w: persist UNKNOWN claim: %w", capacity.ErrUnknown, ErrCapacityLedgerReconciliation, persistErr)
			}
			claim.State = store.CapacityUnknown
			return claim, err
		} else if errors.Is(err, capacity.ErrRejected) {
			// A typed, attributable refusal of the start: no start task exists
			// and the clone is stopped. Record it so the clone goes through the
			// normal release path; nothing is started again. If this write
			// fails the claim stays CREATING/START and only a stopped read-back
			// (ReconcileProvisioning) can settle it.
			if persistErr := recordOutcome(ctx, func(ctx context.Context) error { return a.store.RecordCapacityStartFailed(ctx, claim) }); persistErr != nil {
				return claim, fmt.Errorf("%w: %w: persist refused start: %w", err, ErrCapacityLedgerReconciliation, persistErr)
			}
			claim.State = store.CapacityClaimed
			return claim, err
		} else if err != nil {
			// Untyped: not evidence of refusal. The claim stays CREATING/START
			// until a read-back settles it.
			return claim, err
		}
		if err := recordOutcome(ctx, func(ctx context.Context) error { return a.store.RecordCapacityReady(ctx, claim) }); err != nil {
			return claim, fmt.Errorf("%w: persist completed capacity claim: %w", ErrCapacityLedgerReconciliation, err)
		}
		claim.State = store.CapacityClaimed
		return claim, nil
	}
	return store.CapacityClaim{}, fmt.Errorf("%w: no externally available dynamic VMID", store.ErrCapacityClaimConflict)
}

// durablyReady re-reads the claim and its admission after a readiness
// observation. READY is the last provisioning phase and never regresses; a
// later release is fenced by its own records.
func (a *CapacityAdapter) durablyReady(ctx context.Context, claim store.CapacityClaim) error {
	current, err := a.store.GetCapacityClaim(ctx, claim.TaskID, claim.AttemptID)
	if err != nil {
		return fmt.Errorf("%w: re-read claim after readiness: %w", ErrCapacityLedgerReconciliation, err)
	}
	if current.ID != claim.ID || current.VMID != claim.VMID || current.Generation != claim.Generation || current.State != store.CapacityClaimed {
		return fmt.Errorf("%w: claim changed to %s while its readiness was observed", ErrCapacityLedgerReconciliation, current.State)
	}
	phase, err := a.store.CapacityAdmissionPhase(ctx, claim.TaskID, claim.AttemptID)
	if err != nil {
		return fmt.Errorf("%w: re-read capacity admission after readiness: %w", ErrCapacityLedgerReconciliation, err)
	}
	// LEGACY marks a claim recorded before admissions existed (migration 23):
	// no provisioning owner can advance it, so its observed readiness stands
	// as before.
	if phase != "READY" && phase != "LEGACY" {
		return fmt.Errorf("%w: capacity admission is %s, not durably READY", ErrCapacityLedgerReconciliation, phase)
	}
	return nil
}

func workerHostname(vmid int, generation string) string {
	hostname, err := capacity.DynamicHostname(vmid, generation)
	if err != nil {
		return ""
	}
	return hostname
}

func workerMetadata(claim store.CapacityClaim) map[string]string {
	metadata, err := capacity.WorkerMetadata(claim.Generation, claim.TaskID, claim.CreatedAt)
	if err != nil {
		return nil
	}
	return metadata
}

func deterministicGeneration(taskID, attemptID string) string {
	sum := sha256.Sum256([]byte("codex-homelab/capacity-generation/v1\x00" + taskID + "\x00" + attemptID))
	return fmt.Sprintf("sha256:%x", sum[:])
}

func (a *CapacityAdapter) Release(ctx context.Context, claim Claim) error {
	if a == nil || a.store == nil || a.manager == nil || a.releaseOps == nil || claim.ID == "" || claim.TaskID == "" || claim.AttemptID == "" || claim.Generation == "" || claim.KubeNode == "" {
		return ErrCapacityReleaseUnsafe
	}
	var releaseRevision int64
	if a.releaseGate != nil {
		in, err := a.store.GetExecutionInput(ctx, claim.TaskID, claim.AttemptID)
		if err != nil {
			return ErrCapacityReleaseUnsafe
		}
		releaseRevision = in.Revision
		if err := a.releaseGate.MayRelease(ctx, claim.TaskID, claim.AttemptID); err != nil {
			return ErrCapacityReleaseUnsafe
		}
	}
	stored, err := a.store.GetCapacityClaim(ctx, claim.TaskID, claim.AttemptID)
	if errors.Is(err, store.ErrCapacityClaimNotFound) {
		progress, progressErr := a.store.GetReleaseProgress(ctx, claim.TaskID, claim.AttemptID)
		if progressErr == nil && releaseProgressMatchesClaim(progress, claim) && progress.Step == store.ReleaseStepDone && progress.State == store.ReleaseStateCompleted {
			return a.settleAdmission(ctx, claim)
		}
		return ErrCapacityReleaseUnsafe
	}
	if err != nil || stored.ID != claim.ID || stored.VMID != claim.VMID || stored.Generation != claim.Generation || stored.State != store.CapacityClaimed {
		return ErrCapacityReleaseUnsafe
	}
	progress, _, err := a.store.EnsureReleaseProgress(ctx, store.ReleaseProgressRequest{TaskID: claim.TaskID, AttemptID: claim.AttemptID, VMID: claim.VMID, Generation: claim.Generation, KubeNode: claim.KubeNode})
	if err != nil || progress.State == store.ReleaseStateUnknown {
		return ErrCapacityReleaseUnsafe
	}
	if progress.Step == store.ReleaseStepDone && progress.State == store.ReleaseStateCompleted {
		// A claim found next to an earlier DONE is the released one only
		// while that release still holds the admission: it deletes its claim
		// before settling the admission. Any other claim (one recorded after
		// the release settled, or next to a release that completed before
		// admissions existed) cannot be attributed to it and is kept for
		// reconciliation; the completed release still fences execution.
		if err := a.releaseHoldsAdmission(ctx, claim); err != nil {
			if settleErr := a.settleAdmission(ctx, claim); settleErr != nil {
				return settleErr
			}
			return err
		}
		return a.finishRelease(ctx, claim)
	}
	// Admission: before any release step may submit, the release takes the
	// one exclusive admission on the attempt's execution handle, durably and
	// in the row executor operations acquire. An unresolved executor
	// operation (a CANCEL whose DELETE outcome is unknown, a CREATE, a
	// delivery) refuses it, and while it is held every executor operation is
	// refused, so DRAIN can never repeat a deletion the executor may have
	// submitted. It is released only when the release completes.
	var admitErr error
	if a.releaseGate != nil {
		_, admitErr = a.store.BeginExecutionReleaseAtRevision(ctx, claim.TaskID, claim.AttemptID, releaseRevision)
	} else {
		_, admitErr = a.store.BeginExecutionRelease(ctx, claim.TaskID, claim.AttemptID)
	}
	if admitErr != nil {
		return fmt.Errorf("%w: execution admission: %w", ErrCapacityReleaseUnsafe, admitErr)
	}
	// Every decision below was taken from this occurrence of the progress row.
	// Each write that acts on it is conditional on the row still being exactly
	// that occurrence, and returns the next one: the occurrence is the owner's
	// token, so of several overlapping callers only one can record an intent.
	occurrence := progress.Occurrence()
	if progress.State == store.ReleaseStateRunning && releaseStepMutates(progress.Step) {
		if a.releaseInFlight(claim) {
			// This adapter's own run owns the step: it is in flight, not lost.
			return fmt.Errorf("%w: release step %s is in flight", ErrCapacityReleaseUnsafe, progress.Step)
		}
		// The step was submitted (or may have been) and its outcome never
		// reached the ledger: the external result is unknown, not absent.
		summary := fmt.Sprintf("release step %s was in flight and its outcome was not recorded; external outcome is unknown", progress.Step)
		if _, err := a.store.AdvanceReleaseProgress(ctx, claim.TaskID, claim.AttemptID, occurrence, progress.Step, store.ReleaseStateUnknown, summary); err != nil {
			return fmt.Errorf("%w: persist UNKNOWN for in-flight step %s: %w", ErrCapacityReleaseUnsafe, progress.Step, err)
		}
		return fmt.Errorf("%w: step %s is UNKNOWN until reconciled", ErrCapacityReleaseUnsafe, progress.Step)
	}
	start := capacity.ReleaseStepCordon
	if progress.Step != store.ReleaseStepNone {
		if progress.State == store.ReleaseStateUnknown {
			return ErrCapacityReleaseUnsafe
		}
		if progress.State == store.ReleaseStateCompleted {
			start, err = nextReleaseStep(progress.Step)
		} else {
			start, err = releaseStepFromStore(progress.Step)
		}
		if err != nil {
			return err
		}
		if start == "" {
			if _, err := a.store.AdvanceReleaseProgress(ctx, claim.TaskID, claim.AttemptID, occurrence, store.ReleaseStepDone, store.ReleaseStateCompleted, ""); err != nil {
				return err
			}
			return a.finishRelease(ctx, claim)
		}
	}
	node := capacity.Node{VMID: claim.VMID, Generation: claim.Generation, TaskID: claim.TaskID, AttemptID: claim.AttemptID, KubeNode: claim.KubeNode, State: capacity.NodeStopped}
	if releaseResumeNeedsIdentity(start) {
		// A resumed run no longer holds the identity verification of the run
		// that checkpointed it: the VMID may have been reused since. Observe
		// ownership again before anything is submitted. The check is a read:
		// when it fails or is ambiguous nothing was submitted, so the last
		// completed checkpoint stays as it is (an UNKNOWN here would invent an
		// uncertain mutation) and a later call repeats the read before it may
		// acquire and submit the step.
		if err := a.releaseOps.VerifyIdentity(ctx, node); err != nil {
			return fmt.Errorf("%w: identity re-verification before resumed %s failed; nothing was submitted: %w", ErrCapacityReleaseUnsafe, start, err)
		}
	}
	if a.beforeReleaseIntent != nil {
		a.beforeReleaseIntent()
	}
	if !a.beginRelease(claim) {
		return fmt.Errorf("%w: release is already in flight", ErrCapacityReleaseUnsafe)
	}
	defer a.endRelease(claim)
	intent := func(intentCtx context.Context, _ capacity.Node, step capacity.ReleaseStep) error {
		next, err := a.store.AdvanceReleaseProgress(intentCtx, claim.TaskID, claim.AttemptID, occurrence, string(step), store.ReleaseStateRunning, "")
		if errors.Is(err, store.ErrReleaseProgressConflict) {
			return fmt.Errorf("%w: release step %s is owned by another release: %w", ErrCapacityReleaseUnsafe, step, err)
		}
		if err != nil {
			return err
		}
		occurrence = next
		return nil
	}
	checkpoint := func(checkpointCtx context.Context, _ capacity.Node, step capacity.ReleaseStep, stepErr error) error {
		// The operation has already been submitted: its outcome, notably
		// UNKNOWN, must be persisted even when the caller cancelled the
		// context the operation ran under, or the next Release would replay it.
		checkpointCtx, cancel := context.WithTimeout(context.WithoutCancel(checkpointCtx), releaseCheckpointTimeout)
		defer cancel()
		state := store.ReleaseStateCompleted
		summary := ""
		if stepErr != nil {
			state = store.ReleaseStateUnknown
			summary = fmt.Sprintf("external release outcome is unknown: %v", stepErr)
			if len(summary) > 2048 {
				summary = summary[:2048]
			}
		}
		next, err := a.store.AdvanceReleaseProgress(checkpointCtx, claim.TaskID, claim.AttemptID, occurrence, string(step), state, summary)
		if err != nil {
			return err
		}
		occurrence = next
		return nil
	}
	if err := capacity.ReleaseWorkerFromStepWithIntent(ctx, node, a.releaseOps, start, intent, checkpoint); err != nil {
		return err
	}
	if _, err := a.store.AdvanceReleaseProgress(ctx, claim.TaskID, claim.AttemptID, occurrence, store.ReleaseStepDone, store.ReleaseStateCompleted, ""); err != nil {
		return err
	}
	return a.finishRelease(ctx, claim)
}

// SettleRefusedDispatch releases the worker of an attempt whose Job create
// was definitely refused, then records the attempt's terminal outcome from the
// ledger's own proof (store.FailReleasedUnstartedAttempt). A failure of either
// step leaves the durable release record from which observation resumes.
func (a *CapacityAdapter) SettleRefusedDispatch(ctx context.Context, claim Claim) error {
	if err := a.Release(ctx, claim); err != nil {
		return err
	}
	return a.store.FailReleasedUnstartedAttempt(ctx, claim.TaskID, claim.AttemptID)
}

// finishRelease removes the released claim and then settles the admission.
// While the admission is held, a claim next to DONE is attributable to this
// release; a crash after the claim deletion leaves only the admission, which
// recovery settles from the DONE record without a claim.
func (a *CapacityAdapter) finishRelease(ctx context.Context, claim Claim) error {
	// The stored completion is the evidence the deletion relies on: it must
	// read back valid, DONE/COMPLETED and for this claim before the claim goes.
	progress, err := a.store.GetReleaseProgress(ctx, claim.TaskID, claim.AttemptID)
	if err != nil {
		return fmt.Errorf("%w: completed release evidence: %w", ErrCapacityLedgerReconciliation, err)
	}
	if !releaseProgressMatchesClaim(progress, claim) || progress.Step != store.ReleaseStepDone || progress.State != store.ReleaseStateCompleted {
		return fmt.Errorf("%w: completed release evidence does not match claim %s", ErrCapacityLedgerReconciliation, claim.ID)
	}
	if err := a.deleteReleasedClaim(ctx, claim); err != nil {
		return err
	}
	return a.settleAdmission(ctx, claim)
}

// releaseHoldsAdmission reports whether the attempt's RELEASE admission is
// still held, the only durable evidence that ties a present claim to a
// release that already reached DONE.
func (a *CapacityAdapter) releaseHoldsAdmission(ctx context.Context, claim Claim) error {
	handle, err := a.store.GetExecutionHandle(ctx, claim.AttemptID)
	if err != nil {
		return fmt.Errorf("%w: claim next to a completed release has no attributable admission: %v", ErrCapacityLedgerReconciliation, err)
	}
	if handle.TaskID != claim.TaskID || handle.OperationKind != store.ExecutionOperationRelease || handle.OperationID == "" {
		return fmt.Errorf("%w: claim %s next to a completed release cannot be attributed to it; kept for reconciliation", ErrCapacityLedgerReconciliation, claim.ID)
	}
	return nil
}

// settleAdmission releases the execution admission of a completed release.
func (a *CapacityAdapter) settleAdmission(ctx context.Context, claim Claim) error {
	if err := a.store.EndExecutionRelease(ctx, claim.TaskID, claim.AttemptID); err != nil {
		return fmt.Errorf("%w: settle execution admission: %w", ErrCapacityLedgerReconciliation, err)
	}
	return nil
}

func (a *CapacityAdapter) beginProvisioning(claim store.CapacityClaim) {
	a.provisioningMu.Lock()
	defer a.provisioningMu.Unlock()
	if a.provisioning == nil {
		a.provisioning = map[string]struct{}{}
	}
	a.provisioning[claim.TaskID+"\x00"+claim.AttemptID] = struct{}{}
}

func (a *CapacityAdapter) endProvisioning(claim store.CapacityClaim) {
	a.provisioningMu.Lock()
	defer a.provisioningMu.Unlock()
	delete(a.provisioning, claim.TaskID+"\x00"+claim.AttemptID)
}

func (a *CapacityAdapter) provisioningInFlight(task, attempt string) bool {
	a.provisioningMu.Lock()
	defer a.provisioningMu.Unlock()
	_, running := a.provisioning[task+"\x00"+attempt]
	return running
}

func releaseKey(claim Claim) string { return claim.TaskID + "\x00" + claim.AttemptID }

func (a *CapacityAdapter) beginRelease(claim Claim) bool {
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

func (a *CapacityAdapter) endRelease(claim Claim) {
	a.releasingMu.Lock()
	defer a.releasingMu.Unlock()
	delete(a.releasing, releaseKey(claim))
}

func (a *CapacityAdapter) releaseInFlight(claim Claim) bool {
	a.releasingMu.Lock()
	defer a.releasingMu.Unlock()
	_, running := a.releasing[releaseKey(claim)]
	return running
}

func releaseProgressMatchesClaim(progress store.ReleaseProgress, claim Claim) bool {
	return progress.TaskID == claim.TaskID && progress.AttemptID == claim.AttemptID && progress.VMID == claim.VMID && progress.Generation == claim.Generation && progress.KubeNode == claim.KubeNode
}

func (a *CapacityAdapter) deleteReleasedClaim(ctx context.Context, claim Claim) error {
	if err := a.store.DeleteCapacityClaimIfState(ctx, claim.TaskID, claim.AttemptID, claim.VMID, store.CapacityClaimed); err != nil && !errors.Is(err, store.ErrCapacityClaimConflict) {
		return fmt.Errorf("%w: released claim cleanup: %v", ErrCapacityLedgerReconciliation, err)
	}
	return nil
}

// ReconcileRelease records an explicit external observation before a later
// Release call may retry an UNKNOWN step. The observation stays attached to
// its exact step with attributable audit; it never advances the sequence.
func (a *CapacityAdapter) ReconcileRelease(ctx context.Context, claim Claim, observation store.ReleaseObservation) error {
	if a == nil || a.store == nil || claim.ID == "" || claim.TaskID == "" || claim.AttemptID == "" || claim.Generation == "" || claim.KubeNode == "" {
		return ErrCapacityReleaseUnsafe
	}
	stored, err := a.store.GetCapacityClaim(ctx, claim.TaskID, claim.AttemptID)
	if err != nil || stored.ID != claim.ID || stored.VMID != claim.VMID || stored.Generation != claim.Generation {
		return ErrCapacityReleaseUnsafe
	}
	return a.store.ReconcileReleaseObservation(ctx, claim.TaskID, claim.AttemptID, claim.VMID, claim.Generation, claim.KubeNode, observation.ExpectedStep, observation.Resolution, observation.Nonce, observation.ExpectedUpdatedAt, observation.Audit, observation.Proof)
}

// releaseResumeNeedsIdentity reports whether resuming at start would reach a
// step that depends on the guest still being the verified one, without passing
// through VERIFY_IDENTITY itself.
func releaseResumeNeedsIdentity(start capacity.ReleaseStep) bool {
	switch start {
	case capacity.ReleaseStepStop, capacity.ReleaseStepVerifyStopped, capacity.ReleaseStepDestroy:
		return true
	}
	return false
}

// releaseStepMutates reports whether a store release step submits an external
// mutation. Verification steps only observe and may be re-run.
func releaseStepMutates(step string) bool {
	switch step {
	case store.ReleaseStepCordon, store.ReleaseStepDrain, store.ReleaseStepRemoveNode, store.ReleaseStepStop, store.ReleaseStepDestroy:
		return true
	}
	return false
}

func nextReleaseStep(step string) (capacity.ReleaseStep, error) {
	switch step {
	case store.ReleaseStepCordon:
		return capacity.ReleaseStepDrain, nil
	case store.ReleaseStepDrain:
		return capacity.ReleaseStepRemoveNode, nil
	case store.ReleaseStepRemoveNode:
		return capacity.ReleaseStepVerifyNodeRemoved, nil
	case store.ReleaseStepVerifyNodeRemoved:
		return capacity.ReleaseStepVerifyIdentity, nil
	case store.ReleaseStepVerifyIdentity:
		return capacity.ReleaseStepStop, nil
	case store.ReleaseStepStop:
		return capacity.ReleaseStepVerifyStopped, nil
	case store.ReleaseStepVerifyStopped:
		return capacity.ReleaseStepDestroy, nil
	case store.ReleaseStepDestroy:
		return "", nil
	default:
		return "", ErrCapacityReleaseUnsafe
	}
}

func releaseStepFromStore(step string) (capacity.ReleaseStep, error) {
	switch step {
	case store.ReleaseStepCordon:
		return capacity.ReleaseStepCordon, nil
	case store.ReleaseStepDrain:
		return capacity.ReleaseStepDrain, nil
	case store.ReleaseStepRemoveNode:
		return capacity.ReleaseStepRemoveNode, nil
	case store.ReleaseStepVerifyNodeRemoved:
		return capacity.ReleaseStepVerifyNodeRemoved, nil
	case store.ReleaseStepVerifyIdentity:
		return capacity.ReleaseStepVerifyIdentity, nil
	case store.ReleaseStepStop:
		return capacity.ReleaseStepStop, nil
	case store.ReleaseStepVerifyStopped:
		return capacity.ReleaseStepVerifyStopped, nil
	case store.ReleaseStepDestroy:
		return capacity.ReleaseStepDestroy, nil
	default:
		return "", ErrCapacityReleaseUnsafe
	}
}

// ReconcileProvisioning reads back an admitted START, never resubmits it. A
// cancellation with no Job can then use the durable READY checkpoint for
// cleanup. When the owned guest instead reads back STOPPED with its full
// identity verified, the start did not leave a running worker: START_FAILED is
// recorded and cancellation releases the clone through the normal path. Any
// other observation settles nothing.
func (a *CapacityAdapter) ReconcileProvisioning(ctx context.Context, task, attempt string) error {
	in, err := a.store.GetExecutionInput(ctx, task, attempt)
	if err != nil {
		return err
	}
	if in.JobID != "" || in.Binding.JobUID != "" {
		return nil
	}
	if _, err := a.store.GetExecutionHandle(ctx, attempt); !errors.Is(err, store.ErrExecutionHandleNotFound) {
		if err != nil {
			return err
		}
		return nil
	}
	claim, err := a.store.GetCapacityClaim(ctx, task, attempt)
	if errors.Is(err, store.ErrCapacityClaimNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	phase, err := a.store.CapacityAdmissionPhase(ctx, task, attempt)
	if err != nil {
		return err
	}
	if phase != "START" {
		return nil
	}
	node := capacity.Node{VMID: claim.VMID, Generation: claim.Generation, TaskID: task, AttemptID: attempt, KubeNode: workerHostname(claim.VMID, claim.Generation)}
	readyErr := a.manager.VerifyReady(ctx, node)
	if readyErr == nil {
		return a.store.RecordCapacityReady(ctx, claim)
	}
	if !errors.Is(readyErr, capacity.ErrLifecycleNotReady) {
		return readyErr
	}
	if claim.State != store.CapacityCreating && claim.State != store.CapacityUnknown {
		return readyErr
	}
	if a.provisioningInFlight(task, attempt) {
		// This adapter's own start may still be running: a stopped guest now
		// does not prove the start left it stopped.
		return readyErr
	}
	if err := a.manager.VerifyStoppedOwned(ctx, node); err != nil {
		return err
	}
	return a.store.RecordCapacityStartFailed(ctx, claim)
}
