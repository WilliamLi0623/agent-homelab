package sessionruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/sessionadmission"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

var (
	ErrOutcomeUnknown       = errors.New("session runtime operation outcome is unknown")
	ErrVMIDOccupied         = errors.New("allocated session VMID is already occupied in Proxmox")
	ErrRuntimeNotReady      = errors.New("session runtime did not reach the requested state")
	ErrReconciliationNeeded = errors.New("session runtime needs operator reconciliation")
	ErrInvalidConfig        = errors.New("session runtime configuration is invalid")
	// ErrWorkspaceRetained: deleting a runtime destroys its workspace in
	// Proxmox, so Delete requires an explicit discard.
	ErrWorkspaceRetained = errors.New("deleting a Session runtime destroys its workspace; discard it explicitly")
	// ErrOperationInProgress: another lifecycle operation for the same Session
	// epoch is still running in this Controller; retry after it finishes.
	ErrOperationInProgress = fmt.Errorf("another Session runtime operation is in progress: %w", store.ErrSessionRuntimeBindingConflict)
)

const SessionSystemStorage = "local"

type RuntimeState string

const (
	RuntimeMissing RuntimeState = "MISSING"
	RuntimeRunning RuntimeState = "RUNNING"
	RuntimeStopped RuntimeState = "STOPPED"
	RuntimeUnknown RuntimeState = "UNKNOWN"
)

type RuntimeRequest struct {
	VMID              int
	SessionID         string
	EpochID           string
	Generation        string
	TemplateVMID      int
	SystemStorage     string
	WorkspaceVolumeID string
	WorkspaceStorage  string
	WorkspaceSizeGiB  int
	Hostname          string
	// WithoutWorkspace clones an isolated guest with no workspace mount; the
	// existing workspace is then reassigned to it with MoveWorkspace.
	WithoutWorkspace bool
}

// Runtime is the dedicated interactive-Session boundary. It deliberately
// excludes K3s, worker cleanup, and short-lived capacity operations.
type Runtime interface {
	TargetAvailable(context.Context, int) (bool, error)
	Clone(context.Context, RuntimeRequest) (string, error)
	WorkspaceVolume(context.Context, int) (string, error)
	// WorkspaceReferences lists every pool volume (mp*/unused*) a guest
	// config references, keyed by config key. Read-only.
	WorkspaceReferences(context.Context, int) (map[string]string, error)
	// MoveWorkspace reassigns one exact workspace volume from a stopped source
	// guest to the stopped target guest's mp0 and returns its new volume ID.
	MoveWorkspace(ctx context.Context, sourceVMID int, volumeID string, targetVMID int) (string, error)
	// ActiveTasks reports whether a Proxmox task is still running for a guest.
	ActiveTasks(context.Context, int) (bool, error)
	// AttachWorkspace mounts a guest's own unusedN workspace volume at
	// mp0:/workspace (completes a move of a legacy detached workspace).
	AttachWorkspace(ctx context.Context, vmid int, volumeID string) error
	WorkspaceVolumeExists(context.Context, string) (bool, error)
	Start(context.Context, int) error
	Stop(context.Context, int) error
	Observe(context.Context, int) (RuntimeState, error)
	VerifyIdentity(context.Context, store.SessionRuntimeBinding) error
	// VerifyIsolated proves, read-only, that a stopped guest will not start on
	// the network or at boot: onboot 0, shell console, every NIC link_down DHCP.
	VerifyIsolated(context.Context, int) error
	// CheckReady verifies the guest/Codex bootstrap without changing runtime
	// state. RUNNING alone is never sufficient to accept a Session turn.
	CheckReady(context.Context, store.SessionRuntimeBinding) error
	// Delete destroys the guest. PVE destroys every referenced volume with it,
	// so it refuses unless the only pool volume is discardWorkspace (or none).
	Delete(ctx context.Context, vmid int, discardWorkspace string) error
}

type Config struct {
	Admission        *sessionadmission.Registry
	InstanceLock     *sessionadmission.InstanceLock
	TemplateVMID     int
	SystemStorage    string
	WorkspaceStorage string
	WorkspaceSizeGiB int
	// Bootstrap is optional for existing runtimes. When configured, its complete
	// ordered stage readback is the readiness proof; without it, Runtime.CheckReady
	// must provide the fail-closed readiness boundary.
	Bootstrap *BootstrapCoordinator
}

type Manager struct {
	store     *store.Store
	runtime   Runtime
	mutations MutationRuntime
	config    Config
	clock     func() time.Time

	// operationsMu guards operations: the Session epochs with a lifecycle
	// operation in progress in this Controller. A durable state check is not
	// an execution barrier: without this, a Stop could finalize STOPPED in
	// the gap between Create recording STARTING and its Start taking effect.
	admission *sessionadmission.Registry
}

// beginOperation admits one lifecycle operation per Session epoch at a time.
// It never waits: operations can run for many minutes, so an overlapping
// request is refused with ErrOperationInProgress and may be retried.
func (m *Manager) beginOperation(sessionID, epochID string) (func(), error) {
	lease, err := m.beginOperationLease(sessionID, epochID)
	if err != nil {
		return nil, err
	}
	return lease.Release, nil
}

func (m *Manager) beginOperationLease(sessionID, epochID string) (*sessionadmission.Lease, error) {
	lease, err := m.admission.TryAcquire(sessionID, epochID)
	if errors.Is(err, sessionadmission.ErrBusy) {
		return nil, errors.Join(ErrOperationInProgress, err)
	}
	if err != nil {
		return nil, err
	}
	return lease, nil
}

func NewManager(db *store.Store, runtime Runtime, config Config) (*Manager, error) {
	mutations, ok := runtime.(MutationRuntime)
	if db == nil || runtime == nil || !ok || config.TemplateVMID < 3900 || config.TemplateVMID > 3902 || config.SystemStorage != SessionSystemStorage || config.WorkspaceStorage != "pool" || config.WorkspaceSizeGiB < 1 {
		return nil, ErrInvalidConfig
	}
	if config.Bootstrap != nil && config.Bootstrap.store != db {
		return nil, ErrInvalidConfig
	}
	registry := config.Admission
	if registry == nil {
		registry = sessionadmission.NewRegistry()
	}
	if config.InstanceLock != nil && config.InstanceLock.AdmissionRegistry() != registry {
		return nil, ErrInvalidConfig
	}
	return &Manager{store: db, runtime: runtime, mutations: mutations, config: config, admission: registry, clock: func() time.Time { return time.Now().UTC() }}, nil
}

type CreateRequest struct {
	ID         string
	SessionID  string
	EpochID    string
	Generation string
}

func (m *Manager) Create(ctx context.Context, request CreateRequest) (store.SessionRuntimeBinding, error) {
	if strings.TrimSpace(request.ID) != request.ID || request.ID == "" || strings.TrimSpace(request.SessionID) != request.SessionID || request.SessionID == "" || strings.TrimSpace(request.EpochID) != request.EpochID || request.EpochID == "" || strings.TrimSpace(request.Generation) != request.Generation || request.Generation == "" {
		return store.SessionRuntimeBinding{}, fmt.Errorf("%w: request id, session id, epoch id, and generation are required", store.ErrSessionRuntimeBindingInvalid)
	}
	release, err := m.beginOperation(request.SessionID, request.EpochID)
	if err != nil {
		return store.SessionRuntimeBinding{}, err
	}
	defer release()
	if binding, found, err := m.existingCreateBinding(ctx, request); found || err != nil {
		return binding, err
	}
	now := m.clock()
	reservation := store.SessionRuntimeBinding{
		ID: request.ID, SessionID: request.SessionID, EpochID: request.EpochID,
		Generation: request.Generation, State: "ALLOCATING", CreatedAt: now, UpdatedAt: now,
	}
	heldVMIDs, err := m.store.HeldSessionVMIDs(ctx)
	if err != nil {
		return store.SessionRuntimeBinding{}, fmt.Errorf("read held Session VMIDs before allocation: %w", err)
	}
	held := make(map[int]struct{}, len(heldVMIDs))
	for _, vmid := range heldVMIDs {
		held[vmid] = struct{}{}
	}
	for vmid := store.SessionVMIDMin; vmid <= store.SessionVMIDMax; vmid++ {
		if vmid != store.SessionVMIDMin {
			if existing, found, lookupErr := m.existingCreateBinding(ctx, request); found || lookupErr != nil {
				return existing, lookupErr
			}
		}
		if _, isHeld := held[vmid]; isHeld {
			continue
		}
		available, err := m.runtime.TargetAvailable(ctx, vmid)
		if err != nil {
			return store.SessionRuntimeBinding{}, fmt.Errorf("probe Session VMID %d availability before reservation: %w", vmid, err)
		}
		if !available {
			continue
		}
		reservation.VMID = vmid
		binding, err := m.store.ReserveSessionRuntimeBinding(ctx, reservation)
		if err != nil {
			if existing, found, lookupErr := m.existingCreateBinding(ctx, request); found || lookupErr != nil {
				return existing, lookupErr
			}
			if errors.Is(err, store.ErrSessionRuntimeVMIDReserved) {
				continue
			}
			return store.SessionRuntimeBinding{}, err
		}
		return m.createReserved(ctx, binding)
	}
	if existing, found, err := m.existingCreateBinding(ctx, request); found || err != nil {
		return existing, err
	}
	return store.SessionRuntimeBinding{}, fmt.Errorf("%w: no available Session VMID in range %d-%d", store.ErrSessionRuntimeBindingConflict, store.SessionVMIDMin, store.SessionVMIDMax)
}

func (m *Manager) existingCreateBinding(ctx context.Context, request CreateRequest) (store.SessionRuntimeBinding, bool, error) {
	binding, err := m.store.GetSessionRuntimeBinding(ctx, request.SessionID, request.EpochID)
	if errors.Is(err, store.ErrSessionRuntimeBindingNotFound) {
		return store.SessionRuntimeBinding{}, false, nil
	}
	if err != nil {
		return store.SessionRuntimeBinding{}, false, err
	}
	if binding.ID != request.ID || binding.SessionID != request.SessionID || binding.EpochID != request.EpochID || binding.Generation != request.Generation {
		return binding, true, fmt.Errorf("Session Epoch is already bound to a different immutable request identity: %w", store.ErrSessionRuntimeBindingConflict)
	}
	if binding.State == "STARTING" {
		continued, err := m.continueStarting(ctx, binding)
		return continued, true, err
	}
	if binding.State == "UNKNOWN" && binding.PendingOperation == "create" {
		continued, err := m.continueCreate(ctx, binding)
		return continued, true, err
	}
	if binding.State == "UNKNOWN" && binding.PendingOperation == "start" {
		tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
		if err != nil {
			return binding, true, err
		}
		if tuple.OpID == "" {
			// Settled config with no open issuance: continue the never-sent
			// start instead of resubmitting config. An open start issuance
			// still falls through to reconcile-before-retry below.
			continued, err := m.continueCreate(ctx, binding)
			return continued, true, err
		}
	}
	if binding.State != "READY" || binding.PendingOperation != "" {
		return binding, true, fmt.Errorf("existing Session runtime is %s with pending operation %q; reconcile before retry: %w", binding.State, binding.PendingOperation, store.ErrSessionRuntimeBindingConflict)
	}
	return binding, true, nil
}

func (m *Manager) createAllocated(ctx context.Context, binding store.SessionRuntimeBinding) (store.SessionRuntimeBinding, error) {
	available, err := m.runtime.TargetAvailable(ctx, binding.VMID)
	if err != nil {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "ALLOCATING", err))
	}
	if !available {
		return m.currentBindingWithError(ctx, binding, m.markFailed(ctx, binding, "ALLOCATING", ErrVMIDOccupied))
	}
	return m.createReserved(ctx, binding)
}

func (m *Manager) createReserved(ctx context.Context, binding store.SessionRuntimeBinding) (store.SessionRuntimeBinding, error) {
	if err := ctx.Err(); err != nil {
		return binding, err
	}
	runtimeRequest := RuntimeRequest{
		VMID: binding.VMID, SessionID: binding.SessionID, EpochID: binding.EpochID,
		Generation: binding.Generation, TemplateVMID: m.config.TemplateVMID,
		SystemStorage: m.config.SystemStorage, WorkspaceStorage: m.config.WorkspaceStorage,
		WorkspaceSizeGiB: m.config.WorkspaceSizeGiB,
		Hostname:         sessionHostname(binding.SessionID, binding.EpochID, binding.Generation),
	}
	sessionCtx, cancelSession := persistenceContext(ctx)
	session, err := m.store.GetSession(sessionCtx, binding.SessionID)
	cancelSession()
	if err != nil {
		return m.currentBindingWithError(ctx, binding, err)
	}
	runtimeRequest.WorkspaceVolumeID = session.WorkspaceVolumeID
	cloneTuple, evidence, err := m.issueBinding(ctx, binding, MutationRequest{Kind: "clone", VMID: binding.VMID, Clone: runtimeRequest})
	if err != nil {
		return m.currentBindingWithError(ctx, binding, err)
	}
	if evidence.Outcome != "succeeded" {
		return m.settleBinding(ctx, binding, cloneTuple, evidence, "FAILED", "", false)
	}
	configTuple, configPlan, err := m.handoffBinding(ctx, cloneTuple, evidence, "UNKNOWN", "create", MutationRequest{Kind: "config", Clone: runtimeRequest}, "create", false)
	if err != nil {
		return m.currentBindingWithError(ctx, binding, err)
	}
	configTuple, configEvidence, err := m.submitBinding(ctx, configTuple, configPlan)
	if err != nil {
		return m.currentBindingWithError(ctx, binding, err)
	}
	return m.completeCreateConfig(ctx, binding, configTuple, configEvidence, runtimeRequest, session.WorkspaceVolumeID)
}

func (m *Manager) completeCreateConfig(ctx context.Context, binding store.SessionRuntimeBinding, configTuple store.BindingTuple, configEvidence store.Evidence, runtimeRequest RuntimeRequest, workspace string) (store.SessionRuntimeBinding, error) {
	if configEvidence.Outcome != "succeeded" {
		return m.settleBinding(ctx, binding, configTuple, configEvidence, "FAILED", "", false)
	}
	// The definite config receipt persists before verification: a later
	// failure leaves start provably unsent for explicit continuation.
	// Pending stays on start exactly as the handoff would record it, so the
	// create-needs-config trigger and the Create router observe the same row.
	binding, err := m.settleBinding(ctx, binding, configTuple, configEvidence, "UNKNOWN", "start", false)
	if err != nil {
		return m.currentBindingWithError(ctx, binding, err)
	}
	return m.finishVerifiedConfig(ctx, binding, runtimeRequest, workspace)
}

// finishVerifiedConfig re-verifies settled config, opens the never-sent
// start and drives it to READY. It never resubmits config: the receipt is
// already durable, and the verification gate still precedes the start.
func (m *Manager) finishVerifiedConfig(ctx context.Context, binding store.SessionRuntimeBinding, runtimeRequest RuntimeRequest, workspace string) (store.SessionRuntimeBinding, error) {
	if err := m.verifyCreatedConfig(ctx, binding, runtimeRequest, workspace); err != nil {
		return m.currentBindingWithError(ctx, binding, fmt.Errorf("%w: config verification: %v: %w", ErrOutcomeUnknown, err, ErrReconciliationNeeded))
	}
	startTuple, startEvidence, err := m.issueBinding(ctx, binding, MutationRequest{Kind: "start", VMID: binding.VMID})
	if err != nil {
		return m.currentBindingWithError(ctx, binding, err)
	}
	if startEvidence.Outcome != "succeeded" {
		return m.settleBinding(ctx, binding, startTuple, startEvidence, "STOPPED", "", false)
	}
	return m.finishStartedBinding(ctx, binding, startTuple, startEvidence, true)
}

// Explicit Create continuation can claim a never-sent config, or settle an
// already-recorded config task and hand off to a new start. It never resends an
// existing issuance. The store validates clone success and all CAS predicates.
func (m *Manager) continueCreate(ctx context.Context, binding store.SessionRuntimeBinding) (store.SessionRuntimeBinding, error) {
	if err := ctx.Err(); err != nil {
		return binding, err
	}
	tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
	if err != nil {
		return binding, err
	}
	session, err := m.store.GetSession(ctx, binding.SessionID)
	if err != nil {
		return binding, err
	}
	request := RuntimeRequest{VMID: binding.VMID, SessionID: binding.SessionID, EpochID: binding.EpochID, Generation: binding.Generation, TemplateVMID: m.config.TemplateVMID, SystemStorage: m.config.SystemStorage, WorkspaceStorage: m.config.WorkspaceStorage, WorkspaceSizeGiB: m.config.WorkspaceSizeGiB, WorkspaceVolumeID: session.WorkspaceVolumeID, Hostname: sessionHostname(binding.SessionID, binding.EpochID, binding.Generation)}
	var evidence store.Evidence
	if tuple.OpID == "" {
		if _, err := m.store.SuccessfulBindingConfigOp(ctx, tuple); err == nil {
			// Config already succeeded: re-verify and open the never-sent
			// start instead of resubmitting config.
			return m.finishVerifiedConfig(ctx, binding, request, session.WorkspaceVolumeID)
		} else if !errors.Is(err, store.ErrIssuanceInvalid) {
			return binding, err
		}
		plan, prepareErr := m.prepareBinding(ctx, tuple, MutationRequest{Kind: "config", Clone: request})
		if prepareErr != nil {
			return binding, prepareErr
		}
		persistCtx, cancel := persistenceContext(ctx)
		tuple, err = m.store.OpenBindingIssuance(persistCtx, store.OpenIssuanceInput{BindingID: tuple.ID, Expect: tuple, NewState: "UNKNOWN", NewPendingOperation: "create", Kind: "config", TaskExpectation: &plan.Expectation, Now: m.clock()})
		cancel()
		if err != nil {
			return binding, fmt.Errorf("no never-sent config proof: %v: %w", err, store.ErrSessionRuntimeBindingConflict)
		}
		tuple, evidence, err = m.submitBinding(ctx, tuple, plan)
		if err != nil {
			return m.currentBindingWithError(ctx, binding, err)
		}
	} else {
		if tuple.OpKind != "config" || tuple.TaskUPID == "" {
			return binding, fmt.Errorf("existing create issuance cannot be resent: %w", store.ErrSessionRuntimeBindingConflict)
		}
		evidence, err = m.observeIssuanceTask(ctx, tuple.SessionID, tuple.EpochID, tuple.OpID, tuple.TaskUPID, tuple.OpKind, tuple.OpVMID)
		if err != nil {
			return binding, err
		}
	}
	return m.completeCreateConfig(ctx, binding, tuple, evidence, request, session.WorkspaceVolumeID)
}

// continueStarting resumes an interrupted bootstrap of a running generation
// recorded as STARTING (no ambiguous step outstanding). Resolved stages are
// only observed; only stages that were never claimed are applied.
func (m *Manager) continueStarting(ctx context.Context, binding store.SessionRuntimeBinding) (store.SessionRuntimeBinding, error) {
	tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
	if err != nil {
		return binding, err
	}
	if err := m.store.ValidateBindingTail(ctx, tuple); err != nil {
		return binding, fmt.Errorf("no exact settled start tail: %w", ErrReconciliationNeeded)
	}
	return m.finishStartedTail(ctx, binding, tuple, true)
}

func (m *Manager) continueStartingLegacy(ctx context.Context, binding store.SessionRuntimeBinding) (store.SessionRuntimeBinding, error) {
	state, err := m.runtime.Observe(ctx, binding.VMID)
	if err != nil {
		return binding, fmt.Errorf("observe Session runtime before continuing bootstrap: %w", err)
	}
	if state != RuntimeRunning {
		return binding, fmt.Errorf("Session runtime is %s while recorded STARTING: %w", state, ErrReconciliationNeeded)
	}
	if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
		return binding, fmt.Errorf("verify Session runtime before continuing bootstrap: %v: %w", err, ErrReconciliationNeeded)
	}
	if m.config.Bootstrap != nil {
		if err := m.config.Bootstrap.Ensure(ctx, binding); err != nil {
			return m.bootstrapUnknown(ctx, binding, "STARTING", err)
		}
	}
	if err := m.verifyReadiness(ctx, binding); err != nil {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "STARTING", err))
	}
	if err := m.transition(ctx, binding.ID, "STARTING", "READY", "", m.clock()); err != nil {
		return m.currentBindingWithError(ctx, binding, err)
	}
	return m.store.GetSessionRuntimeBinding(ctx, binding.SessionID, binding.EpochID)
}

// provisionCloned takes an already-cloned generation in CREATING, whose
// workspace is mounted, through identity, start, bootstrap and readiness.
func (m *Manager) provisionCloned(ctx context.Context, binding store.SessionRuntimeBinding) (store.SessionRuntimeBinding, error) {
	sessionCtx, cancelSession := persistenceContext(ctx)
	session, err := m.store.GetSession(sessionCtx, binding.SessionID)
	cancelSession()
	if err != nil {
		return m.currentBindingWithError(ctx, binding, err)
	}
	if mounted, err := m.runtime.WorkspaceVolume(ctx, binding.VMID); err != nil || session.WorkspaceVolumeID == "" || mounted != session.WorkspaceVolumeID {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "STARTING", errors.New("Session runtime does not mount the recorded workspace volume")))
	}
	if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "STARTING", err))
	}
	// Never start a guest that could reach the network or boot by itself
	// before bootstrap; nothing has been started yet, so state is unchanged.
	if err := m.runtime.VerifyIsolated(ctx, binding.VMID); err != nil {
		return m.currentBindingWithError(ctx, binding, fmt.Errorf("refusing to start a Session guest that is not isolated: %v: %w", err, ErrReconciliationNeeded))
	}
	if binding.State == "CREATING" {
		return binding, fmt.Errorf("create has no settled config handoff; refusing start: %w", ErrReconciliationNeeded)
	}
	state, err := m.runtime.Observe(ctx, binding.VMID)
	if err != nil {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "STARTING", err))
	}
	if state != RuntimeRunning {
		return m.currentBindingWithError(ctx, binding, m.markFailed(ctx, binding, "STARTING", ErrRuntimeNotReady))
	}
	if m.config.Bootstrap != nil {
		if err := m.config.Bootstrap.Ensure(ctx, binding); err != nil {
			return m.bootstrapUnknown(ctx, binding, "STARTING", err)
		}
	}
	if err := m.verifyReadiness(ctx, binding); err != nil {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "STARTING", err))
	}
	if err := m.transition(ctx, binding.ID, "STARTING", "READY", "", m.clock()); err != nil {
		return m.currentBindingWithError(ctx, binding, err)
	}
	binding.State = "READY"
	binding.PendingOperation = ""
	return binding, nil
}

// Replace provisions a new generation for the same logical Session epoch on a
// fresh Session VMID and moves the persistent workspace into it. Proxmox
// destroys every volume a guest references, so the workspace is reassigned to
// the new guest (move_volume --target-vmid) before the old guest is destroyed,
// and a guest is never destroyed while it still references the workspace.
//
// Each external step is single-shot. Its phase is persisted before the step is
// issued; a retry of the same target observes Proxmox to learn whether the
// step happened and never replays it.
func (m *Manager) Replace(ctx context.Context, sessionID, epochID, generation string) (store.SessionRuntimeBinding, error) {
	if strings.TrimSpace(generation) != generation || generation == "" {
		return store.SessionRuntimeBinding{}, fmt.Errorf("replacement generation is required: %w", ErrInvalidConfig)
	}
	release, err := m.beginOperation(sessionID, epochID)
	if err != nil {
		return store.SessionRuntimeBinding{}, err
	}
	defer release()
	binding, err := m.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	if err != nil {
		return store.SessionRuntimeBinding{}, err
	}
	if err := m.store.GuardSessionReplacementAdmission(ctx, sessionID, epochID); err != nil {
		return binding, err
	}
	pending, err := m.store.GetPendingSessionRuntimeReplacement(ctx, binding.ID)
	if errors.Is(err, store.ErrSessionRuntimeReplacementNotFound) && binding.PendingOperation == "replace" {
		// Every step may already be settled with only the cutover missing.
		pending, err = m.store.GetSettledSessionRuntimeReplacement(ctx, binding.ID, binding.Generation)
	}
	if err == nil {
		if pending.TargetGeneration != generation || pending.SourceGeneration != binding.Generation {
			return binding, fmt.Errorf("Session runtime has a pending replacement %s -> %s: %w", pending.SourceGeneration, pending.TargetGeneration, store.ErrSessionRuntimeBindingConflict)
		}
		return m.advanceReplacement(ctx, binding, false)
	}
	if !errors.Is(err, store.ErrSessionRuntimeReplacementNotFound) {
		return binding, err
	}
	if generation == binding.Generation {
		return m.replacementRetry(ctx, binding)
	}
	history, err := m.store.ListSessionRuntimeBindingHistory(ctx, sessionID, epochID)
	if err != nil {
		return binding, err
	}
	for _, archived := range history {
		if archived.RuntimeBindingID == binding.ID && archived.Generation == generation {
			return binding, fmt.Errorf("replacement generation %s was already archived: %w", generation, store.ErrSessionRuntimeBindingConflict)
		}
	}
	session, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return binding, err
	}
	if session.WorkspaceVolumeID == "" {
		return binding, errors.New("refusing to replace Session runtime without a recorded persistent workspace volume")
	}
	if binding.State == "READY" {
		if err := m.stop(ctx, sessionID, epochID); err != nil {
			return m.currentBindingWithError(ctx, binding, err)
		}
		binding, err = m.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
		if err != nil {
			return store.SessionRuntimeBinding{}, err
		}
	}
	if binding.State != "STOPPED" {
		return binding, fmt.Errorf("replace session runtime in state %s: %w", binding.State, store.ErrSessionRuntimeBindingConflict)
	}
	intent := store.SessionRuntimeReplacement{
		RuntimeBindingID: binding.ID, SessionID: binding.SessionID, EpochID: binding.EpochID, VMID: binding.VMID,
		SourceGeneration: binding.Generation, TargetGeneration: generation,
		WorkspaceVolumeID: session.WorkspaceVolumeID, CreatedAt: m.clock(),
	}
	if err := ctx.Err(); err != nil {
		return binding, err
	}
	if err := m.beginReplacement(ctx, intent); err != nil {
		return m.currentBindingWithError(ctx, binding, err)
	}
	binding.State, binding.PendingOperation = "REPLACING", "replace"
	return m.advanceReplacement(ctx, binding, false)
}

// replacementTargetBinding is the binding view of the replacement guest used
// for its ownership checks before the epoch is rebound to it.
func replacementTargetBinding(binding store.SessionRuntimeBinding, intent store.SessionRuntimeReplacement) store.SessionRuntimeBinding {
	target := binding
	target.VMID = intent.TargetVMID
	target.Generation = intent.TargetGeneration
	target.RuntimeID = ""
	return target
}

// advanceReplacement drives the pending intent to completion. With
// observeOnly (Reconcile) it only verifies and records what Proxmox proves and
// never issues a side effect; it then returns so a Replace retry continues.
func (m *Manager) advanceReplacement(ctx context.Context, binding store.SessionRuntimeBinding, observeOnly bool) (result store.SessionRuntimeBinding, resultErr error) {
	defer func() {
		if resultErr != nil && binding.State == "REPLACING" {
			if err := m.transition(ctx, binding.ID, "REPLACING", "UNKNOWN", binding.RuntimeID, m.clock()); err != nil {
				resultErr = fmt.Errorf("%w (persist replacement hold: %v)", resultErr, err)
			} else {
				result.State = "UNKNOWN"
			}
		}
	}()
	if observeOnly {
		return binding, fmt.Errorf("replacement reconciliation is observation-only through persisted task UPIDs: %w", ErrReconciliationNeeded)
	}
	configOpID := ""
	for {
		current, err := m.store.GetSessionRuntimeBinding(ctx, binding.SessionID, binding.EpochID)
		if err != nil {
			return binding, err
		}
		binding = current
		intent, err := m.store.GetPendingSessionRuntimeReplacement(ctx, binding.ID)
		if errors.Is(err, store.ErrSessionRuntimeReplacementNotFound) {
			binding, err = m.cutOverSettledReplacement(ctx, binding)
			if err != nil {
				return binding, err
			}
			return m.replacementRetry(ctx, binding)
		}
		if err != nil {
			return binding, err
		}
		if binding.PendingOperation != "replace" || (binding.State != "REPLACING" && binding.State != "UNKNOWN") || intent.SourceGeneration != binding.Generation || intent.VMID != binding.VMID {
			return binding, fmt.Errorf("replacement intent does not match current runtime: %w", ErrReconciliationNeeded)
		}
		target := replacementTargetBinding(binding, intent)
		switch intent.Phase {
		case store.ReplacementReserved:
			if err := m.observeReplacementSource(ctx, binding, intent); err != nil {
				return binding, err
			}
			if err := m.reserveReplacementTarget(ctx, binding, intent); err != nil {
				return binding, err
			}
		case store.ReplacementTargetReserved, store.ReplacementCloneRequested:
			tuple, err := m.store.ReadReplacementTuple(ctx, binding.ID, intent.TargetGeneration)
			if err != nil {
				return binding, err
			}
			request := RuntimeRequest{VMID: target.VMID, SessionID: target.SessionID, EpochID: target.EpochID, Generation: target.Generation,
				TemplateVMID: m.config.TemplateVMID, SystemStorage: m.config.SystemStorage, WorkspaceStorage: m.config.WorkspaceStorage,
				WorkspaceSizeGiB: m.config.WorkspaceSizeGiB, Hostname: sessionHostname(target.SessionID, target.EpochID, target.Generation), WithoutWorkspace: true}
			var configPlan PreparedMutation
			sendClone := intent.Phase == store.ReplacementTargetReserved
			if !sendClone && tuple.OpID == "" {
				sendClone, err = m.replacementCloneMayBeRetried(ctx, tuple)
				if err != nil {
					return binding, err
				}
			}
			if sendClone {
				if tuple.OpID != "" {
					return binding, fmt.Errorf("replacement clone issuance is already open: %w", ErrReconciliationNeeded)
				}
				request = RuntimeRequest{VMID: target.VMID, SessionID: target.SessionID, EpochID: target.EpochID, Generation: target.Generation,
					TemplateVMID: m.config.TemplateVMID, SystemStorage: m.config.SystemStorage, WorkspaceStorage: m.config.WorkspaceStorage,
					WorkspaceSizeGiB: m.config.WorkspaceSizeGiB, Hostname: sessionHostname(target.SessionID, target.EpochID, target.Generation), WithoutWorkspace: true}
				opened, evidence, issueErr := m.issueReplacement(ctx, tuple, MutationRequest{Kind: "clone", VMID: target.VMID, Clone: request})
				if issueErr != nil {
					return binding, issueErr
				}
				if evidence.Outcome != "succeeded" {
					return binding, m.settleUnsuccessfulReplacementStep(ctx, opened, evidence)
				}
				configTuple, plan, handoffErr := m.handoffReplacement(ctx, opened, evidence, store.ReplacementCloneRequested, MutationRequest{Kind: "config", Clone: request}, "")
				if handoffErr != nil {
					return binding, handoffErr
				}
				tuple, configPlan = configTuple, plan
			} else if tuple.OpID == "" {
				// The clone succeeded and its config was never sent or was definitely
				// rejected. OpenReplacementIssuance checks both in the ledger atomically.
				if err := m.runtime.VerifyIdentity(ctx, target); err != nil {
					return binding, fmt.Errorf("verify replacement ownership before config: %w", err)
				}
				tuple, configPlan, err = m.openReplacement(ctx, tuple, MutationRequest{Kind: "config", Clone: request})
				if err != nil {
					return binding, err
				}
			} else {
				// An existing issuance may already have reached PVE. Only the
				// in-process handoff above or a fresh never-sent claim can send.
				return binding, fmt.Errorf("replacement issuance is already open; reconcile its persisted task: %w", ErrReconciliationNeeded)
			}
			if tuple.OpID == "" {
				return binding, fmt.Errorf("replacement clone settlement is unresolved: %w", ErrReconciliationNeeded)
			}
			if tuple.OpKind != "config" {
				return binding, fmt.Errorf("replacement has open %s issuance: %w", tuple.OpKind, ErrReconciliationNeeded)
			}
			configOpID = tuple.OpID
			request = RuntimeRequest{VMID: target.VMID, SessionID: target.SessionID, EpochID: target.EpochID, Generation: target.Generation,
				TemplateVMID: m.config.TemplateVMID, SystemStorage: m.config.SystemStorage, WorkspaceStorage: m.config.WorkspaceStorage,
				WorkspaceSizeGiB: m.config.WorkspaceSizeGiB, Hostname: sessionHostname(target.SessionID, target.EpochID, target.Generation), WithoutWorkspace: true}
			opened, evidence, issueErr := m.submitReplacement(ctx, tuple, configPlan)
			if issueErr != nil {
				return binding, issueErr
			}
			if evidence.Outcome != "succeeded" {
				return binding, m.settleUnsuccessfulReplacementStep(ctx, opened, evidence)
			}
			// The definite config receipt persists before any readback: a later
			// failure leaves move provably unsent for explicit continuation.
			opened, err = m.settleReplacement(ctx, opened, evidence, store.ReplacementMoveRequested, "", false)
			if err != nil {
				return binding, err
			}
			if err := m.observeReplacementClone(ctx, target); err != nil {
				return binding, fmt.Errorf("config result held pending ownership/isolation checks: %w", err)
			}
			if state, err := m.runtime.Observe(ctx, binding.VMID); err != nil || state != RuntimeStopped {
				return binding, fmt.Errorf("source runtime is not proven stopped for workspace move: %w", ErrReconciliationNeeded)
			}
			if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
				return binding, fmt.Errorf("verify source ownership before move: %w", err)
			}
			moveTuple, movePlan, err := m.openReplacement(ctx, opened, MutationRequest{Kind: "move", SourceVMID: binding.VMID, TargetVMID: target.VMID, VolumeID: intent.WorkspaceVolumeID})
			if err != nil {
				return binding, err
			}
			moveTuple, moveEvidence, moveErr := m.submitReplacement(ctx, moveTuple, movePlan)
			if moveErr != nil {
				return binding, moveErr
			}
			if moveEvidence.Outcome != "succeeded" {
				return binding, m.settleUnsuccessfulReplacementStep(ctx, moveTuple, moveEvidence)
			}
			status, moved, err := m.observeReplacementMove(ctx, binding, target, intent)
			if err != nil {
				return binding, err
			}
			var destroyPlan PreparedMutation
			if status == moveNeedsAttach {
				attachTuple, attachPlan, handoffErr := m.handoffReplacement(ctx, moveTuple, moveEvidence, store.ReplacementMoveRequested, MutationRequest{Kind: "attach", VolumeID: moved}, "")
				if handoffErr != nil {
					return binding, handoffErr
				}
				attachTuple, attachEvidence, attachErr := m.submitReplacement(ctx, attachTuple, attachPlan)
				if attachErr != nil {
					return binding, attachErr
				}
				if attachEvidence.Outcome != "succeeded" {
					return binding, m.settleUnsuccessfulReplacementStep(ctx, attachTuple, attachEvidence)
				}
				// The definite attach receipt persists before any readback: a later
				// failure leaves destroy provably unsent for explicit continuation.
				attachTuple, err = m.settleReplacement(ctx, attachTuple, attachEvidence, store.ReplacementDestroyRequested, moved, false)
				if err != nil {
					return binding, err
				}
				if mounted, err := m.runtime.WorkspaceVolume(ctx, target.VMID); err != nil || mounted != moved {
					return binding, fmt.Errorf("attach result failed workspace verification: %w", ErrReconciliationNeeded)
				}
				destroyTuple, plan, err := m.openReplacement(ctx, attachTuple, MutationRequest{Kind: "destroy"})
				if err != nil {
					return binding, err
				}
				moveTuple, destroyPlan = destroyTuple, plan
			} else {
				if status != moveComplete {
					return binding, fmt.Errorf("workspace move did not settle to a complete state: %w", ErrReconciliationNeeded)
				}
				moveTuple, err = m.settleReplacement(ctx, moveTuple, moveEvidence, store.ReplacementDestroyRequested, moved, false)
				if err != nil {
					return binding, err
				}
				moveTuple, destroyPlan, err = m.openReplacement(ctx, moveTuple, MutationRequest{Kind: "destroy"})
				if err != nil {
					return binding, err
				}
			}
			intent.Phase = store.ReplacementDestroyRequested
			intent.TargetWorkspaceVolumeID = moved
			if err := m.observeReplacementDestroyedPreflight(ctx, binding, target, moved); err != nil {
				return binding, err
			}
			destroyTuple, destroyEvidence, err := m.submitReplacement(ctx, moveTuple, destroyPlan)
			if err != nil {
				return binding, err
			}
			if destroyEvidence.Outcome != "succeeded" {
				return binding, m.settleUnsuccessfulReplacementStep(ctx, destroyTuple, destroyEvidence)
			}
			if err := m.observeReplacementDestroyed(ctx, binding, target, intent); err != nil {
				return binding, err
			}
			completed, err := m.settleReplacement(ctx, destroyTuple, destroyEvidence, store.ReplacementDestroyRequested, "", true)
			if err != nil {
				return binding, err
			}
			if err := m.completeReplacement(ctx, binding.ID, intent.SourceGeneration, intent.TargetGeneration, m.clock()); err != nil {
				return binding, err
			}
			return m.startReplacedGeneration(ctx, binding, completed, configOpID)
		case store.ReplacementMoveRequested, store.ReplacementDestroyRequested:
			return m.continueReplacementPhase(ctx, binding, intent)
		default:
			return binding, fmt.Errorf("unsupported replacement phase %q: %w", intent.Phase, ErrReconciliationNeeded)
		}
	}
}

// settleUnsuccessfulReplacementStep records a step that Proxmox definitely
// rejected or whose task ended failed. The phase stays where it is, so a
// Replace retry may send the step again; the caller always gets an error
// because the replacement has not completed.
func (m *Manager) settleUnsuccessfulReplacementStep(ctx context.Context, tuple store.ReplacementTuple, evidence store.Evidence) error {
	if _, err := m.settleReplacement(ctx, tuple, evidence, tuple.Phase, "", false); err != nil {
		return err
	}
	return fmt.Errorf("replacement %s was %s: %w", tuple.OpKind, evidence.Outcome, ErrReconciliationNeeded)
}

// replacementCloneMayBeRetried reports whether a clone_requested replacement
// with no open issuance must send its clone again. That needs settled proof
// that every earlier clone ended without success; a clone whose outcome was
// never settled is not proof and is not sent again. The target VMID must also
// be free: a guest left there is never cloned over or adopted.
func (m *Manager) replacementCloneMayBeRetried(ctx context.Context, tuple store.ReplacementTuple) (bool, error) {
	unsuccessful, err := m.store.ReplacementKindUnsuccessful(ctx, tuple, "clone")
	if err != nil || !unsuccessful {
		return false, err
	}
	available, err := m.runtime.TargetAvailable(ctx, tuple.TargetVMID)
	if err != nil {
		return false, fmt.Errorf("probe replacement Session VMID %d before cloning again: %w", tuple.TargetVMID, err)
	}
	if !available {
		return false, fmt.Errorf("replacement Session VMID %d is still occupied after its unsuccessful clone: %w", tuple.TargetVMID, ErrReconciliationNeeded)
	}
	return true, nil
}

// cutOverSettledReplacement finishes a replacement whose last step is settled
// but whose separate cutover transaction did not commit. It writes only the
// database and returns the binding of the new generation.
func (m *Manager) cutOverSettledReplacement(ctx context.Context, binding store.SessionRuntimeBinding) (store.SessionRuntimeBinding, error) {
	settled, err := m.store.GetSettledSessionRuntimeReplacement(ctx, binding.ID, binding.Generation)
	if err != nil {
		return binding, err
	}
	if err := m.completeReplacement(ctx, binding.ID, settled.SourceGeneration, settled.TargetGeneration, m.clock()); err != nil {
		return binding, err
	}
	persistCtx, cancel := persistenceContext(ctx)
	defer cancel()
	return m.store.GetSessionRuntimeBinding(persistCtx, binding.SessionID, binding.EpochID)
}

func (m *Manager) openReplacement(ctx context.Context, tuple store.ReplacementTuple, request MutationRequest) (store.ReplacementTuple, PreparedMutation, error) {
	if err := ctx.Err(); err != nil {
		return tuple, PreparedMutation{}, err
	}
	plan, err := m.prepareReplacement(ctx, tuple, request)
	if err != nil {
		return tuple, plan, err
	}
	persistCtx, cancel := persistenceContext(ctx)
	defer cancel()
	opened, err := m.store.OpenReplacementIssuance(persistCtx, store.OpenReplacementIssuanceInput{Expect: tuple, NewPhase: tuple.Phase, Kind: request.Kind, TaskExpectation: &plan.Expectation, Now: m.clock()})
	return opened, plan, err
}

func (m *Manager) observeReplacementDestroyedPreflight(ctx context.Context, binding, target store.SessionRuntimeBinding, moved string) error {
	source, err := m.runtime.WorkspaceReferences(ctx, binding.VMID)
	if err != nil {
		return err
	}
	for _, volume := range source {
		if volume == moved {
			return fmt.Errorf("source still references workspace: %w", ErrReconciliationNeeded)
		}
	}
	mounted, err := m.runtime.WorkspaceVolume(ctx, target.VMID)
	if err != nil || mounted != moved {
		return fmt.Errorf("target does not own the moved workspace: %w", ErrReconciliationNeeded)
	}
	return nil
}

func (m *Manager) startReplacedGeneration(ctx context.Context, binding store.SessionRuntimeBinding, replacement store.ReplacementTuple, configOpID string) (store.SessionRuntimeBinding, error) {
	if configOpID == "" {
		return binding, fmt.Errorf("exact successful replacement config op ID unavailable: %w", ErrReconciliationNeeded)
	}
	bindingTuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
	if err != nil {
		return binding, err
	}
	plan, err := m.prepareBinding(ctx, bindingTuple, MutationRequest{Kind: "start"})
	if err != nil {
		return binding, err
	}
	persistCtx, cancel := persistenceContext(ctx)
	started, err := m.store.StartReplacedGeneration(persistCtx, store.StartReplacedGenerationInput{BindingExpect: bindingTuple, ReplacementExpect: replacement, ConfigOpID: configOpID, TaskExpectation: &plan.Expectation, Now: m.clock()})
	cancel()
	if err != nil {
		return binding, err
	}
	started, evidence, err := m.submitBinding(ctx, started, plan)
	if err != nil {
		return binding, err
	}
	if evidence.Outcome != "succeeded" {
		return m.settleBinding(ctx, binding, started, evidence, "STOPPED", "", false)
	}
	return m.finishStartedBinding(ctx, binding, started, evidence, true)
}

func (m *Manager) advancePhase(ctx context.Context, intent store.SessionRuntimeReplacement, from, to, targetWorkspace string) error {
	ctx, cancel := persistenceContext(ctx)
	defer cancel()
	return m.store.AdvanceSessionRuntimeReplacement(ctx, intent.RuntimeBindingID, intent.TargetGeneration, from, to, targetWorkspace)
}

// observeReplacementSource proves, before any replacement guest is created,
// that the exact source guest still exists stopped and references the
// recorded workspace (as mp0, or unusedN for a legacy detached intent).
func (m *Manager) observeReplacementSource(ctx context.Context, binding store.SessionRuntimeBinding, intent store.SessionRuntimeReplacement) error {
	state, err := m.runtime.Observe(ctx, binding.VMID)
	if err != nil {
		return fmt.Errorf("observe replaced Session runtime: %w", err)
	}
	if state != RuntimeStopped {
		return fmt.Errorf("replaced Session runtime is %s before its replacement started: %w", state, ErrReconciliationNeeded)
	}
	if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
		return fmt.Errorf("verify replaced Session runtime: %v: %w", err, ErrReconciliationNeeded)
	}
	references, err := m.runtime.WorkspaceReferences(ctx, binding.VMID)
	if err != nil {
		return fmt.Errorf("read replaced Session runtime volumes: %w", err)
	}
	for _, volumeID := range references {
		if volumeID == intent.WorkspaceVolumeID {
			return nil
		}
	}
	return fmt.Errorf("replaced Session runtime no longer references workspace %s: %w", intent.WorkspaceVolumeID, ErrReconciliationNeeded)
}

// reserveReplacementTarget preflights candidate Session VMIDs read-only and
// atomically reserves the first one free in both Proxmox and SQLite.
func (m *Manager) reserveReplacementTarget(ctx context.Context, binding store.SessionRuntimeBinding, intent store.SessionRuntimeReplacement) error {
	heldVMIDs, err := m.store.HeldSessionVMIDs(ctx)
	if err != nil {
		return fmt.Errorf("read held Session VMIDs before replacement allocation: %w", err)
	}
	held := make(map[int]struct{}, len(heldVMIDs))
	for _, vmid := range heldVMIDs {
		held[vmid] = struct{}{}
	}
	for vmid := store.SessionVMIDMin; vmid <= store.SessionVMIDMax; vmid++ {
		if vmid == binding.VMID {
			continue
		}
		if _, isHeld := held[vmid]; isHeld {
			continue
		}
		available, err := m.runtime.TargetAvailable(ctx, vmid)
		if err != nil {
			return fmt.Errorf("probe replacement Session VMID %d before reservation: %w", vmid, err)
		}
		if !available {
			continue
		}
		reserveCtx, cancel := persistenceContext(ctx)
		err = m.store.ReserveSessionRuntimeReplacementTarget(reserveCtx, binding.ID, intent.TargetGeneration, vmid, m.clock())
		cancel()
		if errors.Is(err, store.ErrSessionRuntimeVMIDReserved) {
			continue
		}
		return err
	}
	return fmt.Errorf("%w: no available Session VMID for the replacement generation", store.ErrSessionRuntimeBindingConflict)
}

// observeReplacementClone proves the requested clone exists, is ours, is
// stopped and isolated, and holds no workspace yet. A missing clone is never
// re-requested.
func (m *Manager) observeReplacementClone(ctx context.Context, target store.SessionRuntimeBinding) error {
	state, err := m.runtime.Observe(ctx, target.VMID)
	if err != nil {
		return fmt.Errorf("observe replacement generation: %w", err)
	}
	if state != RuntimeStopped {
		return fmt.Errorf("replacement generation on VMID %d is %s after its clone request; refusing to replay or adopt it: %w", target.VMID, state, ErrReconciliationNeeded)
	}
	if err := m.runtime.VerifyIdentity(ctx, target); err != nil {
		return fmt.Errorf("verify replacement generation ownership: %v: %w", err, ErrReconciliationNeeded)
	}
	if err := m.runtime.VerifyIsolated(ctx, target.VMID); err != nil {
		return fmt.Errorf("replacement generation is not network-isolated: %v: %w", err, ErrReconciliationNeeded)
	}
	references, err := m.runtime.WorkspaceReferences(ctx, target.VMID)
	if err != nil {
		return fmt.Errorf("read replacement generation volumes: %w", err)
	}
	if len(references) != 0 {
		return fmt.Errorf("replacement generation already references a pool volume before the workspace move: %w", ErrReconciliationNeeded)
	}
	return nil
}

type moveStatus int

const (
	moveComplete moveStatus = iota
	moveNeedsAttach
	moveNotStarted
)

// observeReplacementMove classifies the workspace move from both guest
// configs. Only three states are provable: complete (target mp0, source
// empty), moved-but-unattached (target unusedN, source empty), and not started
// (source still references the existing volume, target empty, no PVE lock).
// Anything else holds for an operator.
func (m *Manager) observeReplacementMove(ctx context.Context, binding, target store.SessionRuntimeBinding, intent store.SessionRuntimeReplacement) (moveStatus, string, error) {
	sourceRefs, err := m.runtime.WorkspaceReferences(ctx, binding.VMID)
	if err != nil {
		return 0, "", fmt.Errorf("read replaced Session runtime volumes: %w", err)
	}
	targetRefs, err := m.runtime.WorkspaceReferences(ctx, target.VMID)
	if err != nil {
		return 0, "", fmt.Errorf("read replacement generation volumes: %w", err)
	}
	if len(sourceRefs) == 0 && len(targetRefs) == 1 {
		for key, moved := range targetRefs {
			if key == "mp0" {
				mounted, err := m.runtime.WorkspaceVolume(ctx, target.VMID)
				if err != nil || mounted != moved {
					return 0, "", fmt.Errorf("moved workspace is not mounted at /workspace on the replacement: %w", ErrReconciliationNeeded)
				}
				return moveComplete, moved, nil
			}
			if strings.HasPrefix(key, "unused") {
				// Only our own move can have produced it: the clone held no pool
				// volume, it is named for the target VMID, the original volume is
				// gone, and the target is still stopped.
				if !strings.HasPrefix(moved, fmt.Sprintf("pool:subvol-%d-", target.VMID)) {
					return 0, "", fmt.Errorf("unused volume %s on the replacement is not named for it: %w", moved, ErrReconciliationNeeded)
				}
				if exists, err := m.runtime.WorkspaceVolumeExists(ctx, intent.WorkspaceVolumeID); err != nil {
					return 0, "", fmt.Errorf("verify original workspace volume: %w", err)
				} else if exists {
					return 0, "", fmt.Errorf("original workspace volume still exists beside the moved copy: %w", ErrReconciliationNeeded)
				}
				if state, err := m.runtime.Observe(ctx, target.VMID); err != nil {
					return 0, "", fmt.Errorf("observe replacement before attach: %w", err)
				} else if state != RuntimeStopped {
					return 0, "", fmt.Errorf("replacement is %s; refusing to attach the workspace: %w", state, ErrReconciliationNeeded)
				}
				return moveNeedsAttach, moved, nil
			}
		}
	}
	if len(targetRefs) == 0 {
		for _, volumeID := range sourceRefs {
			if volumeID != intent.WorkspaceVolumeID {
				continue
			}
			exists, err := m.runtime.WorkspaceVolumeExists(ctx, intent.WorkspaceVolumeID)
			if err != nil {
				return 0, "", fmt.Errorf("verify Session workspace volume before move: %w", err)
			}
			if !exists {
				continue
			}
			// The config cannot show a reassign in flight (it holds only a file
			// lock), so also require that no PVE task is active on either guest.
			for _, vmid := range []int{binding.VMID, target.VMID} {
				active, err := m.runtime.ActiveTasks(ctx, vmid)
				if err != nil {
					return 0, "", fmt.Errorf("list active Proxmox tasks: %w", err)
				}
				if active {
					return 0, "", fmt.Errorf("a Proxmox task is still active on VMID %d: %w", vmid, ErrReconciliationNeeded)
				}
			}
			return moveNotStarted, "", nil
		}
	}
	return 0, "", fmt.Errorf("workspace move is not in a provable state (source %v, target %v): %w", sourceRefs, targetRefs, ErrReconciliationNeeded)
}

func (m *Manager) clearReplacementUnknown(ctx context.Context, binding store.SessionRuntimeBinding) error {
	ctx, cancel := persistenceContext(ctx)
	defer cancel()
	return m.store.ClearSessionRuntimeReplacementUnknown(ctx, binding.ID, binding.Generation)
}

func (m *Manager) observeReplacementDestroyed(ctx context.Context, binding, target store.SessionRuntimeBinding, intent store.SessionRuntimeReplacement) error {
	state, err := m.runtime.Observe(ctx, binding.VMID)
	if err != nil {
		return fmt.Errorf("observe replaced Session runtime: %w", err)
	}
	if state != RuntimeMissing {
		return fmt.Errorf("replaced Session runtime %d is %s; refusing to replay its destroy: %w", binding.VMID, state, ErrReconciliationNeeded)
	}
	mounted, err := m.runtime.WorkspaceVolume(ctx, target.VMID)
	if err != nil || mounted != intent.TargetWorkspaceVolumeID {
		return fmt.Errorf("replacement no longer mounts the moved workspace: %w", ErrReconciliationNeeded)
	}
	exists, err := m.runtime.WorkspaceVolumeExists(ctx, intent.TargetWorkspaceVolumeID)
	if err != nil {
		return fmt.Errorf("verify moved Session workspace volume: %w", err)
	}
	if !exists {
		return fmt.Errorf("moved Session workspace volume was not found in Proxmox storage: %w", ErrReconciliationNeeded)
	}
	return nil
}

// replacementRetry handles a request whose target is already the current
// generation. Only a recorded completed replacement makes this a retry.
func (m *Manager) replacementRetry(ctx context.Context, binding store.SessionRuntimeBinding) (store.SessionRuntimeBinding, error) {
	completed, err := m.store.GetSessionRuntimeReplacement(ctx, binding.ID, binding.Generation)
	if errors.Is(err, store.ErrSessionRuntimeReplacementNotFound) {
		return binding, fmt.Errorf("replacement generation must differ from the current generation: %w", ErrInvalidConfig)
	}
	if err != nil {
		return binding, err
	}
	if completed.State != "COMPLETE" {
		return binding, fmt.Errorf("replacement %s is not complete: %w", binding.Generation, ErrReconciliationNeeded)
	}
	switch {
	case binding.State == "READY" && binding.PendingOperation == "":
		return binding, nil
	case binding.State == "CREATING" && completed.TargetVMID == binding.VMID:
		// Completion leaves the already-cloned generation in CREATING; STARTING
		// is persisted before Start, so CREATING proves nothing was started.
		tuple, err := m.store.ReadReplacementTuple(ctx, binding.ID, completed.TargetGeneration)
		if err != nil {
			return binding, err
		}
		op, err := m.store.SuccessfulReplacementConfigOp(ctx, tuple)
		if err != nil {
			return binding, err
		}
		return m.startReplacedGeneration(ctx, binding, tuple, op)
	case binding.State == "STARTING" && completed.TargetVMID == binding.VMID:
		return m.continueStarting(ctx, binding)
	case binding.State == "ALLOCATING":
		// ALLOCATING is persisted before Clone is ever issued for this generation.
		return m.createAllocated(ctx, binding)
	default:
		return binding, fmt.Errorf("replacement generation is %s with pending operation %q; reconcile before retry: %w", binding.State, binding.PendingOperation, store.ErrSessionRuntimeBindingConflict)
	}
}

// outcomePersistenceTimeout exceeds SQLite's 5s busy_timeout so a contended
// write is not abandoned before the database itself gives up.
const outcomePersistenceTimeout = 10 * time.Second

// persistenceContext detaches state persistence from the caller's
// cancellation or deadline: once a side effect has been requested or
// observed, an expired operation context must never prevent recording its
// state. It is used only for SQLite, never for guest actions; every write it
// carries is still a compare-and-set on the exact expected state.
func persistenceContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), outcomePersistenceTimeout)
}

func (m *Manager) transition(ctx context.Context, id, from, to, runtimeID string, at time.Time) error {
	ctx, cancel := persistenceContext(ctx)
	defer cancel()
	return m.store.UpdateSessionRuntimeBindingState(ctx, id, from, to, runtimeID, at)
}

func (m *Manager) beginReplacement(ctx context.Context, intent store.SessionRuntimeReplacement) error {
	ctx, cancel := persistenceContext(ctx)
	defer cancel()
	return m.store.BeginSessionRuntimeReplacement(ctx, intent)
}

func (m *Manager) completeReplacement(ctx context.Context, id, source, target string, at time.Time) error {
	ctx, cancel := persistenceContext(ctx)
	defer cancel()
	return m.store.CompleteSessionRuntimeReplacement(ctx, id, source, target, at)
}

func (m *Manager) currentBindingWithError(ctx context.Context, fallback store.SessionRuntimeBinding, cause error) (store.SessionRuntimeBinding, error) {
	ctx, cancel := persistenceContext(ctx)
	defer cancel()
	current, err := m.store.GetSessionRuntimeBinding(ctx, fallback.SessionID, fallback.EpochID)
	if err != nil {
		return fallback, fmt.Errorf("%w (refresh Session runtime binding: %v)", cause, err)
	}
	return current, cause
}

func (m *Manager) Stop(ctx context.Context, sessionID, epochID string) error {
	lease, err := m.beginOperationLease(sessionID, epochID)
	if err != nil {
		return err
	}
	defer lease.Release()
	if m.config.InstanceLock != nil {
		if err := m.store.PrepareSessionStopRevocation(ctx, m.config.InstanceLock, lease, sessionID, epochID); err != nil {
			return err
		}
	}
	return m.stop(ctx, sessionID, epochID)
}

func (m *Manager) stop(ctx context.Context, sessionID, epochID string) error {
	binding, err := m.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	if err != nil {
		return err
	}
	if binding.State != "READY" {
		tuple, tailErr := m.store.ReadBindingTuple(ctx, binding.ID)
		if tailErr == nil && (binding.State == "UNKNOWN" || binding.State == "STARTING") && tuple.PendingOperation == "start" && m.store.ValidateBindingTail(ctx, tuple) == nil {
			active, err := m.runtime.ActiveTasks(ctx, binding.VMID)
			if err != nil {
				return err
			}
			if active {
				return ErrReconciliationNeeded
			}
		} else {
			return fmt.Errorf("stop session runtime in state %s: %w", binding.State, store.ErrSessionRuntimeBindingConflict)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
		return fmt.Errorf("verify Session runtime before stop: %w", err)
	}
	tuple, evidence, err := m.issueBinding(ctx, binding, MutationRequest{Kind: "stop", VMID: binding.VMID})
	if err != nil {
		return err
	}
	if evidence.Outcome != "succeeded" {
		_, settleErr := m.settleBinding(ctx, binding, tuple, evidence, "READY", "", false)
		if settleErr != nil {
			return settleErr
		}
		return fmt.Errorf("stop rejected by mutation endpoint: %w", ErrReconciliationNeeded)
	}
	persistCtx, cancel := persistenceContext(ctx)
	tail, err := m.store.SettleBindingIssuance(persistCtx, store.SettleInput{BindingID: tuple.ID, OpID: tuple.OpID, Expect: tuple, Evidence: evidence, NewState: "UNKNOWN", NewPendingOperation: "stop", KeepTail: true, Now: m.clock()})
	cancel()
	if err != nil {
		return err
	}
	state, err := m.runtime.Observe(ctx, binding.VMID)
	if err != nil {
		return err
	}
	if state != RuntimeStopped {
		return ErrReconciliationNeeded
	}
	persistCtx, cancel = persistenceContext(ctx)
	defer cancel()
	_, err = m.store.FinishBindingTail(persistCtx, tail, "STOPPED", m.clock())
	return err
}

func (m *Manager) Resume(ctx context.Context, sessionID, epochID string) error {
	release, err := m.beginOperation(sessionID, epochID)
	if err != nil {
		return err
	}
	defer release()
	binding, err := m.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	if err != nil {
		return err
	}
	if binding.State != "STOPPED" {
		return fmt.Errorf("resume session runtime in state %s: %w", binding.State, store.ErrSessionRuntimeBindingConflict)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
		return err
	}
	tuple, evidence, err := m.issueBinding(ctx, binding, MutationRequest{Kind: "start", VMID: binding.VMID})
	if err != nil {
		return err
	}
	if evidence.Outcome != "succeeded" {
		_, settleErr := m.settleBinding(ctx, binding, tuple, evidence, "STOPPED", "", false)
		if settleErr != nil {
			return settleErr
		}
		return fmt.Errorf("start rejected by mutation endpoint: %w", ErrReconciliationNeeded)
	}
	_, err = m.finishStartedBinding(ctx, binding, tuple, evidence, false)
	return err
}

// Delete destroys the Session runtime. Proxmox destroys every volume a guest
// references, so deleting a runtime also deletes its persistent workspace;
// this is refused unless the caller explicitly discards the workspace.
func (m *Manager) Delete(ctx context.Context, sessionID, epochID string, discardWorkspace bool) error {
	release, err := m.beginOperation(sessionID, epochID)
	if err != nil {
		return err
	}
	defer release()
	binding, err := m.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	if err != nil {
		return err
	}
	if err := m.store.GuardSessionDestructiveAdmission(ctx, sessionID, epochID); err != nil {
		return err
	}
	if binding.State != "STOPPED" && binding.State != "FAILED" {
		return fmt.Errorf("delete session runtime in state %s: %w", binding.State, store.ErrSessionRuntimeBindingConflict)
	}
	if !discardWorkspace {
		return ErrWorkspaceRetained
	}
	checkpoint, checkpointErr := m.store.GetSessionBootstrapStage(ctx, binding.ID, binding.Generation, store.SessionBootstrapNetworkEnabled)
	if checkpointErr != nil && !errors.Is(checkpointErr, store.ErrSessionBootstrapNotFound) {
		return checkpointErr
	}
	if checkpointErr == nil && checkpoint.Status != store.SessionBootstrapComplete {
		// The literal issuance trigger also checks this atomically. Preflight
		// gives the operator a conflict instead of a generic SQLite failure.
		return store.ErrSessionBootstrapConflict
	}
	session, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	// Refuse before any state change if the guest references a pool volume
	// other than the workspace being discarded: destroying it would lose data.
	references, err := m.runtime.WorkspaceReferences(ctx, binding.VMID)
	if err != nil {
		return fmt.Errorf("read Session runtime volumes before delete: %w", err)
	}
	for key, volumeID := range references {
		if volumeID != session.WorkspaceVolumeID {
			return fmt.Errorf("%w: %s references %s", ErrWorkspaceStillReferenced, key, volumeID)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
		return err
	}
	tuple, evidence, err := m.issueBinding(ctx, binding, MutationRequest{Kind: "destroy", VMID: binding.VMID, DiscardWorkspace: session.WorkspaceVolumeID})
	if err != nil {
		return err
	}
	if evidence.Outcome != "succeeded" {
		_, settleErr := m.settleBinding(ctx, binding, tuple, evidence, binding.State, "", false)
		if settleErr != nil {
			return settleErr
		}
		return fmt.Errorf("destroy rejected by mutation endpoint: %w", ErrReconciliationNeeded)
	}
	persistCtx, cancel := persistenceContext(ctx)
	tail, err := m.store.SettleBindingIssuance(persistCtx, store.SettleInput{BindingID: tuple.ID, OpID: tuple.OpID, Expect: tuple, Evidence: evidence, NewState: "UNKNOWN", NewPendingOperation: "delete", KeepTail: true, Now: m.clock()})
	cancel()
	if err != nil {
		return err
	}
	if err := m.validateSettledBindingOutcome(ctx, binding, "destroy", "succeeded"); err != nil {
		return err
	}
	persistCtx, cancel = persistenceContext(ctx)
	defer cancel()
	_, err = m.store.FinishBindingTail(persistCtx, tail, "DELETED", m.clock())
	return err
}

// finishDiscard proves the guest and its discarded workspace are gone, then
// atomically archives the binding as DELETED and clears the workspace record.
func (m *Manager) finishDiscard(ctx context.Context, binding store.SessionRuntimeBinding, from, workspace string, markOnFailure bool) error {
	fail := func(cause error) error {
		if markOnFailure {
			return m.markUnknown(ctx, binding, from, cause)
		}
		return cause
	}
	state, err := m.runtime.Observe(ctx, binding.VMID)
	if err != nil {
		return fail(err)
	}
	if state != RuntimeMissing {
		return fail(fmt.Errorf("deleted Session runtime is %s: %w", state, ErrReconciliationNeeded))
	}
	if workspace != "" {
		exists, err := m.runtime.WorkspaceVolumeExists(ctx, workspace)
		if err != nil {
			return fail(err)
		}
		if exists {
			return fail(fmt.Errorf("discarded Session workspace volume still exists: %w", ErrReconciliationNeeded))
		}
	}
	persistCtx, cancel := persistenceContext(ctx)
	defer cancel()
	return m.store.DeleteSessionRuntimeDiscardingWorkspace(persistCtx, binding.ID, from, workspace, m.clock())
}

// Reconcile reads Proxmox state only. It never retries clone/start/stop/
// move/delete. Only exact persisted UPID evidence settles an open issuance.
// Successful tails permit read-only verification and atomic completion;
// missing receipts remain unresolved. Issuing a never-sent successor requires
// an explicit Create or Replace request. UNKNOWN/allocate contains no sent
// mutation and may return to ALLOCATING.
func (m *Manager) Reconcile(ctx context.Context, sessionID, epochID string) (store.SessionRuntimeBinding, error) {
	release, err := m.beginOperation(sessionID, epochID)
	if err != nil {
		return store.SessionRuntimeBinding{}, err
	}
	defer release()
	binding, err := m.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	if err != nil {
		return store.SessionRuntimeBinding{}, err
	}
	if binding.PendingOperation == "replace" {
		return m.reconcileReplacementIssuance(ctx, binding)
	}
	if binding.State == "UNKNOWN" && binding.PendingOperation == "allocate" {
		// Only read-only preflight can fail in ALLOCATING; no clone was ever
		// requested, so the reserved generation may safely await provisioning.
		if err := m.transition(ctx, binding.ID, "UNKNOWN", "ALLOCATING", "", m.clock()); err != nil {
			return m.currentBindingWithError(ctx, binding, err)
		}
		return m.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	}
	if binding.State != "UNKNOWN" || binding.PendingOperation == "" {
		return binding, fmt.Errorf("session runtime has no reconcilable pending operation: %w", ErrReconciliationNeeded)
	}
	tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
	if err != nil {
		return binding, err
	}
	if tuple.OpID == "" {
		if tuple.TailOpID != "" {
			return m.reconcileBindingTail(ctx, binding, tuple)
		}
		return binding, fmt.Errorf("pending operation has no schema-17 issuance; legacy evidence remains unresolved: %w", ErrReconciliationNeeded)
	}
	if tuple.TaskUPID == "" {
		return binding, fmt.Errorf("issuance %s has no recorded task UPID; refusing status-based settlement: %w", tuple.OpID, ErrReconciliationNeeded)
	}
	evidence, err := m.observeIssuanceTask(ctx, tuple.SessionID, tuple.EpochID, tuple.OpID, tuple.TaskUPID, tuple.OpKind, tuple.OpVMID)
	if err != nil {
		return binding, err
	}
	if tuple.OpKind == "config" && evidence.Outcome == "succeeded" {
		// Successful config cannot be cleared while retaining create, and
		// recovery cannot issue start. Keep the issuance for requested continuation.
		return binding, fmt.Errorf("successful config requires explicit gated continuation: %w", ErrReconciliationNeeded)
	}
	if tuple.OpKind == "start" && evidence.Outcome == "succeeded" {
		return m.finishStartedBinding(ctx, binding, tuple, evidence, false)
	}
	if err := m.validateSettledBindingOutcome(ctx, binding, tuple.OpKind, evidence.Outcome); err != nil {
		return binding, err
	}
	next := "UNKNOWN"
	pending := binding.PendingOperation
	switch tuple.OpKind {
	case "clone": // recovery never opens config; this is config_unissued only if store evidence says so.
		if evidence.Outcome != "succeeded" {
			next, pending = "FAILED", ""
		}
	case "config": // recovery never opens start.
		next, pending = "FAILED", ""
	case "start":
		if evidence.Outcome == "succeeded" {
			next, pending = "READY", ""
		} else {
			next, pending = "STOPPED", ""
		}
	case "stop":
		if evidence.Outcome == "succeeded" {
			next, pending = "STOPPED", ""
		} else {
			next, pending = "READY", ""
		}
	case "destroy":
		if evidence.Outcome != "succeeded" {
			return binding, fmt.Errorf("destroy task failed; retained for operator: %w", ErrReconciliationNeeded)
		}
		next, pending = "UNKNOWN", "delete"
	default:
		return binding, fmt.Errorf("unsupported open issuance kind %q: %w", tuple.OpKind, ErrReconciliationNeeded)
	}
	persistCtx, cancel := persistenceContext(ctx)
	settled, err := m.store.SettleBindingIssuance(persistCtx, store.SettleInput{BindingID: tuple.ID, OpID: tuple.OpID, Expect: tuple, Evidence: evidence, NewState: next, NewPendingOperation: pending, KeepTail: tuple.OpKind == "destroy", Now: m.clock()})
	cancel()
	if err != nil {
		return binding, err
	}
	if tuple.OpKind == "destroy" {
		return m.reconcileBindingTail(ctx, binding, settled)
	}
	return m.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
}

func (m *Manager) reconcileBindingTail(ctx context.Context, binding store.SessionRuntimeBinding, tuple store.BindingTuple) (store.SessionRuntimeBinding, error) {
	if err := m.store.ValidateBindingTail(ctx, tuple); err != nil {
		return binding, fmt.Errorf("invalid settled tail: %w", ErrReconciliationNeeded)
	}
	if tuple.PendingOperation == "start" {
		state, err := m.runtime.Observe(ctx, binding.VMID)
		if err != nil {
			return binding, err
		}
		if state != RuntimeRunning {
			return binding, ErrReconciliationNeeded
		}
		if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
			return binding, err
		}
		if m.config.Bootstrap != nil {
			err := m.config.Bootstrap.Reconcile(ctx, binding)
			if errors.Is(err, ErrBootstrapIncomplete) {
				if err := m.transition(ctx, binding.ID, binding.State, "STARTING", binding.RuntimeID, m.clock()); err != nil {
					return binding, err
				}
				return m.store.GetSessionRuntimeBinding(ctx, binding.SessionID, binding.EpochID)
			}
			if err != nil {
				return binding, err
			}
		}
		return m.finishStartedTail(ctx, binding, tuple, false)
	}
	kind, state := "stop", "STOPPED"
	if tuple.PendingOperation == "delete" {
		kind, state = "destroy", "DELETED"
	}
	if err := m.validateSettledBindingOutcome(ctx, binding, kind, "succeeded"); err != nil {
		return binding, err
	}
	persistCtx, cancel := persistenceContext(ctx)
	defer cancel()
	if _, err := m.store.FinishBindingTail(persistCtx, tuple, state, m.clock()); err != nil {
		return binding, err
	}
	return m.store.GetSessionRuntimeBinding(persistCtx, binding.SessionID, binding.EpochID)
}

func (m *Manager) validateSettledBindingOutcome(ctx context.Context, binding store.SessionRuntimeBinding, kind, outcome string) error {
	if kind == "clone" || kind == "config" {
		if outcome != "succeeded" {
			return nil
		}
		if kind == "config" {
			session, err := m.store.GetSession(ctx, binding.SessionID)
			if err != nil {
				return err
			}
			req := RuntimeRequest{VMID: binding.VMID, SessionID: binding.SessionID, EpochID: binding.EpochID, Generation: binding.Generation}
			return m.verifyCreatedConfig(ctx, binding, req, session.WorkspaceVolumeID)
		}
		return nil
	}
	state, err := m.runtime.Observe(ctx, binding.VMID)
	if err != nil {
		return err
	}
	if kind != "destroy" {
		if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
			return fmt.Errorf("verify exact binding before task settlement: %w", err)
		}
	}
	if kind == "start" && outcome == "succeeded" && state != RuntimeRunning {
		return fmt.Errorf("successful start task is not running: %w", ErrReconciliationNeeded)
	}
	if kind == "stop" && outcome == "succeeded" && state != RuntimeStopped {
		return fmt.Errorf("successful stop task is not stopped: %w", ErrReconciliationNeeded)
	}
	if kind == "destroy" && outcome == "succeeded" && state != RuntimeMissing {
		return fmt.Errorf("successful destroy task still has a guest: %w", ErrReconciliationNeeded)
	}
	if kind == "destroy" && outcome == "succeeded" {
		session, err := m.store.GetSession(ctx, binding.SessionID)
		if err != nil {
			return err
		}
		if session.WorkspaceVolumeID != "" {
			exists, err := m.runtime.WorkspaceVolumeExists(ctx, session.WorkspaceVolumeID)
			if err != nil {
				return err
			}
			if exists {
				return fmt.Errorf("discarded Session workspace volume still exists: %w", ErrReconciliationNeeded)
			}
		}
	}
	if kind == "start" && outcome == "failed" && state != RuntimeStopped {
		return fmt.Errorf("failed start task is not stopped: %w", ErrReconciliationNeeded)
	}
	if kind == "stop" && outcome == "failed" && state != RuntimeRunning {
		return fmt.Errorf("failed stop task is not running: %w", ErrReconciliationNeeded)
	}
	if outcome == "succeeded" && kind == "start" || outcome == "failed" && kind == "stop" {
		if m.config.Bootstrap != nil {
			if err := m.config.Bootstrap.Reconcile(ctx, binding); err != nil {
				return err
			}
		}
		if err := m.verifyReadiness(ctx, binding); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) reconcileReplacementIssuance(ctx context.Context, binding store.SessionRuntimeBinding) (store.SessionRuntimeBinding, error) {
	intent, err := m.store.GetPendingSessionRuntimeReplacement(ctx, binding.ID)
	if errors.Is(err, store.ErrSessionRuntimeReplacementNotFound) {
		return m.cutOverSettledReplacement(ctx, binding)
	}
	if err != nil {
		return binding, err
	}
	tuple, err := m.store.ReadReplacementTuple(ctx, binding.ID, intent.TargetGeneration)
	if err != nil {
		return binding, err
	}
	if tuple.OpID == "" {
		return binding, fmt.Errorf("replacement phase has no open persisted task; readback cannot settle it: %w", ErrReconciliationNeeded)
	}
	if tuple.TaskUPID == "" {
		return binding, fmt.Errorf("replacement issuance has no UPID; refusing replay or status settlement: %w", ErrReconciliationNeeded)
	}
	evidence, err := m.observeIssuanceTask(ctx, tuple.SessionID, tuple.EpochID, tuple.OpID, tuple.TaskUPID, tuple.OpKind, tuple.OpTargetVMID)
	if err != nil {
		return binding, err
	}
	target := replacementTargetBinding(binding, intent)
	newPhase, volume := tuple.Phase, ""
	complete := false
	if evidence.Outcome == "succeeded" {
		switch tuple.OpKind {
		case "clone":
		case "config":
			if err := m.observeReplacementClone(ctx, target); err != nil {
				return binding, err
			}
			newPhase = store.ReplacementMoveRequested
		case "move":
			status, moved, err := m.observeReplacementMove(ctx, binding, target, intent)
			if err != nil {
				return binding, err
			}
			if status == moveNeedsAttach {
				newPhase = store.ReplacementMoveRequested
			} else if status == moveComplete {
				newPhase, volume = store.ReplacementDestroyRequested, moved
			} else {
				return binding, fmt.Errorf("successful move lacks matching workspace readback: %w", ErrReconciliationNeeded)
			}
		case "attach":
			mounted, err := m.runtime.WorkspaceVolume(ctx, target.VMID)
			if err != nil {
				return binding, err
			}
			refs, err := m.runtime.WorkspaceReferences(ctx, target.VMID)
			if err != nil {
				return binding, err
			}
			if refs["mp0"] != mounted || mounted == "" {
				return binding, fmt.Errorf("successful attach lacks exact workspace readback: %w", ErrReconciliationNeeded)
			}
			newPhase, volume = store.ReplacementDestroyRequested, mounted
		case "destroy":
			if err := m.observeReplacementDestroyed(ctx, binding, target, intent); err != nil {
				return binding, err
			}
			newPhase, complete = store.ReplacementDestroyRequested, true
		default:
			return binding, fmt.Errorf("unsupported replacement issuance kind %q: %w", tuple.OpKind, ErrReconciliationNeeded)
		}
	} else if tuple.OpKind == "config" {
		// A failed configured clone is retained UNKNOWN for operator cleanup.
		newPhase = tuple.Phase
	}
	persistCtx, cancel := persistenceContext(ctx)
	settled, err := m.store.SettleReplacementIssuance(persistCtx, store.SettleReplacementInput{Expect: tuple, OpID: tuple.OpID, Evidence: evidence, NewPhase: newPhase, TargetWorkspaceVolumeID: volume, Complete: func() *bool {
		if complete {
			value := true
			return &value
		}
		return nil
	}(), Now: m.clock()})
	cancel()
	if err != nil {
		return binding, err
	}
	if complete {
		persistCtx, cancel = persistenceContext(ctx)
		err = m.store.CompleteSessionRuntimeReplacement(persistCtx, binding.ID, intent.SourceGeneration, intent.TargetGeneration, m.clock())
		cancel()
		if err != nil {
			return binding, err
		}
	}
	_ = settled
	return m.store.GetSessionRuntimeBinding(ctx, binding.SessionID, binding.EpochID)
}

func (m *Manager) reconcileWorkspaceVolume(ctx context.Context, binding store.SessionRuntimeBinding) error {
	volumeID, err := m.runtime.WorkspaceVolume(ctx, binding.VMID)
	if err != nil {
		return fmt.Errorf("read ambiguous Session workspace mount: %w", err)
	}
	if !strings.HasPrefix(volumeID, "pool:") {
		return fmt.Errorf("Session workspace mount is not backed by pool storage: %w", ErrReconciliationNeeded)
	}
	session, err := m.store.GetSession(ctx, binding.SessionID)
	if err != nil {
		return err
	}
	if session.WorkspaceVolumeID == "" {
		return m.store.SetSessionWorkspaceVolume(ctx, binding.SessionID, volumeID)
	}
	if session.WorkspaceVolumeID != volumeID {
		return fmt.Errorf("runtime workspace volume differs from Session record: %w", ErrReconciliationNeeded)
	}
	return nil
}

func (m *Manager) verifyReadiness(ctx context.Context, binding store.SessionRuntimeBinding) error {
	if m.config.Bootstrap != nil {
		return m.config.Bootstrap.VerifyReady(ctx, binding)
	}
	return m.runtime.CheckReady(ctx, binding)
}

func (m *Manager) markUnknown(ctx context.Context, binding store.SessionRuntimeBinding, from string, cause error) error {
	ctx, cancel := persistenceContext(ctx)
	defer cancel()
	if err := m.transition(ctx, binding.ID, from, "UNKNOWN", "", m.clock()); err != nil {
		return fmt.Errorf("operation failed (%v); persist UNKNOWN outcome: %w", cause, err)
	}
	return fmt.Errorf("%w: %v", ErrOutcomeUnknown, cause)
}

// Bootstrap cancellation must not prevent recording the ambiguous binding.
// This bounded context is used only for persistence, never for guest actions.
func (m *Manager) bootstrapUnknown(ctx context.Context, binding store.SessionRuntimeBinding, from string, cause error) (store.SessionRuntimeBinding, error) {
	persistCtx, cancel := persistenceContext(ctx)
	defer cancel()
	return m.currentBindingWithError(persistCtx, binding, m.markUnknown(persistCtx, binding, from, cause))
}

func (m *Manager) markFailed(ctx context.Context, binding store.SessionRuntimeBinding, from string, cause error) error {
	ctx, cancel := persistenceContext(ctx)
	defer cancel()
	if err := m.transition(ctx, binding.ID, from, "FAILED", "", m.clock()); err != nil {
		return fmt.Errorf("operation failed (%v); persist FAILED state: %w", cause, err)
	}
	return cause
}

func sessionHostname(sessionID, epochID, generation string) string {
	sum := sha256.Sum256([]byte(sessionID + "\x00" + epochID + "\x00" + generation))
	return "codex-session-" + hex.EncodeToString(sum[:8])
}
