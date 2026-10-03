package sessionruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

var (
	ErrOutcomeUnknown       = errors.New("session runtime operation outcome is unknown")
	ErrVMIDOccupied         = errors.New("allocated session VMID is already occupied in Proxmox")
	ErrRuntimeNotReady      = errors.New("session runtime did not reach the requested state")
	ErrReconciliationNeeded = errors.New("session runtime needs operator reconciliation")
	ErrInvalidConfig        = errors.New("session runtime configuration is invalid")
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
}

// Runtime is the dedicated interactive-Session boundary. It deliberately
// excludes K3s, worker cleanup, and short-lived capacity operations.
type Runtime interface {
	TargetAvailable(context.Context, int) (bool, error)
	Clone(context.Context, RuntimeRequest) (string, error)
	WorkspaceVolume(context.Context, int) (string, error)
	DetachWorkspace(context.Context, int, string) error
	WorkspaceVolumeExists(context.Context, string) (bool, error)
	Start(context.Context, int) error
	Stop(context.Context, int) error
	Observe(context.Context, int) (RuntimeState, error)
	VerifyIdentity(context.Context, store.SessionRuntimeBinding) error
	// CheckReady verifies the guest/Codex bootstrap without changing runtime
	// state. RUNNING alone is never sufficient to accept a Session turn.
	CheckReady(context.Context, store.SessionRuntimeBinding) error
	Delete(context.Context, int) error
}

type Config struct {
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
	store   *store.Store
	runtime Runtime
	config  Config
	clock   func() time.Time
}

func NewManager(db *store.Store, runtime Runtime, config Config) (*Manager, error) {
	if db == nil || runtime == nil || config.TemplateVMID < 3900 || config.TemplateVMID > 3902 || config.SystemStorage != SessionSystemStorage || config.WorkspaceStorage != "pool" || config.WorkspaceSizeGiB < 1 {
		return nil, ErrInvalidConfig
	}
	if config.Bootstrap != nil && config.Bootstrap.store != db {
		return nil, ErrInvalidConfig
	}
	return &Manager{store: db, runtime: runtime, config: config, clock: func() time.Time { return time.Now().UTC() }}, nil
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
	if binding, found, err := m.existingCreateBinding(ctx, request); found || err != nil {
		return binding, err
	}
	now := m.clock()
	reservation := store.SessionRuntimeBinding{
		ID: request.ID, SessionID: request.SessionID, EpochID: request.EpochID,
		Generation: request.Generation, State: "ALLOCATING", CreatedAt: now, UpdatedAt: now,
	}
	for vmid := store.SessionVMIDMin; vmid <= store.SessionVMIDMax; vmid++ {
		if vmid != store.SessionVMIDMin {
			if existing, found, lookupErr := m.existingCreateBinding(ctx, request); found || lookupErr != nil {
				return existing, lookupErr
			}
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
	// Refuse before the first state-entering write: an expired operation must
	// not commit CREATING and then record an unresolvable UNKNOWN create.
	if err := ctx.Err(); err != nil {
		return binding, err
	}
	if err := m.transition(ctx, binding.ID, "ALLOCATING", "CREATING", "", m.clock()); err != nil {
		return m.currentBindingWithError(ctx, binding, err)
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
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "CREATING", err))
	}
	runtimeRequest.WorkspaceVolumeID = session.WorkspaceVolumeID
	workspaceVolumeID, err := m.runtime.Clone(ctx, runtimeRequest)
	if err != nil {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "CREATING", err))
	}
	if session.WorkspaceVolumeID == "" {
		if err := m.store.SetSessionWorkspaceVolume(ctx, binding.SessionID, workspaceVolumeID); err != nil {
			return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "CREATING", err))
		}
	} else if workspaceVolumeID != session.WorkspaceVolumeID {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "CREATING", errors.New("runtime attached a different Session workspace volume")))
	}
	if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "CREATING", err))
	}
	if err := m.transition(ctx, binding.ID, "CREATING", "STARTING", "", m.clock()); err != nil {
		return m.currentBindingWithError(ctx, binding, err)
	}
	if err := m.runtime.Start(ctx, binding.VMID); err != nil {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "STARTING", err))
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

// Replace destroys only the exact stopped Session runtime, archives its
// generation, then provisions a replacement for the same logical epoch on the
// same reserved VMID. Workspace data must be mounted independently from the
// runtime root disk. The exact source/target intent is persisted before any
// external detach/delete; a retry of the same target only observes Proxmox and
// continues, and never replays an ambiguous detach or delete.
func (m *Manager) Replace(ctx context.Context, sessionID, epochID, generation string) (store.SessionRuntimeBinding, error) {
	if strings.TrimSpace(generation) != generation || generation == "" {
		return store.SessionRuntimeBinding{}, fmt.Errorf("replacement generation is required: %w", ErrInvalidConfig)
	}
	binding, err := m.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	if err != nil {
		return store.SessionRuntimeBinding{}, err
	}
	pending, err := m.store.GetPendingSessionRuntimeReplacement(ctx, binding.ID)
	if err == nil {
		if pending.TargetGeneration != generation || pending.SourceGeneration != binding.Generation {
			return binding, fmt.Errorf("Session runtime has a pending replacement %s -> %s: %w", pending.SourceGeneration, pending.TargetGeneration, store.ErrSessionRuntimeBindingConflict)
		}
		binding, err = m.reconcileReplacement(ctx, binding)
		if err != nil {
			return binding, err
		}
		return m.createAllocated(ctx, binding)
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
		if err := m.Stop(ctx, sessionID, epochID); err != nil {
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
	if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "REPLACING", err))
	}
	if err := m.runtime.DetachWorkspace(ctx, binding.VMID, intent.WorkspaceVolumeID); err != nil {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "REPLACING", err))
	}
	if err := m.runtime.Delete(ctx, binding.VMID); err != nil {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "REPLACING", err))
	}
	if err := m.verifyReplacementDeleted(ctx, binding, intent); err != nil {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "REPLACING", err))
	}
	if err := m.completeReplacement(ctx, binding.ID, intent.SourceGeneration, intent.TargetGeneration, m.clock()); err != nil {
		return m.currentBindingWithError(ctx, binding, err)
	}
	binding, err = m.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	if err != nil {
		return store.SessionRuntimeBinding{}, err
	}
	return m.createAllocated(ctx, binding)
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
	case binding.State == "ALLOCATING":
		// ALLOCATING is persisted before Clone is ever issued for this generation.
		return m.createAllocated(ctx, binding)
	default:
		return binding, fmt.Errorf("replacement generation is %s with pending operation %q; reconcile before retry: %w", binding.State, binding.PendingOperation, store.ErrSessionRuntimeBindingConflict)
	}
}

// reconcileReplacement completes a pending replacement only from read-only
// Proxmox evidence: the exact old guest is gone and the recorded workspace
// volume still exists. It never detaches, deletes, or clones.
func (m *Manager) reconcileReplacement(ctx context.Context, binding store.SessionRuntimeBinding) (store.SessionRuntimeBinding, error) {
	if binding.PendingOperation != "replace" || (binding.State != "UNKNOWN" && binding.State != "REPLACING") {
		return binding, fmt.Errorf("Session runtime is %s with pending operation %q, not a pending replacement: %w", binding.State, binding.PendingOperation, ErrReconciliationNeeded)
	}
	intent, err := m.store.GetPendingSessionRuntimeReplacement(ctx, binding.ID)
	if err != nil {
		return binding, fmt.Errorf("read pending replacement intent: %v: %w", err, ErrReconciliationNeeded)
	}
	if intent.SourceGeneration != binding.Generation || intent.VMID != binding.VMID || intent.SessionID != binding.SessionID || intent.EpochID != binding.EpochID {
		return binding, fmt.Errorf("replacement intent does not match the current Session runtime: %w", ErrReconciliationNeeded)
	}
	session, err := m.store.GetSession(ctx, binding.SessionID)
	if err != nil {
		return binding, err
	}
	if session.WorkspaceVolumeID != intent.WorkspaceVolumeID {
		return binding, fmt.Errorf("Session workspace volume differs from replacement intent: %w", ErrReconciliationNeeded)
	}
	if err := m.verifyReplacementDeleted(ctx, binding, intent); err != nil {
		return binding, err
	}
	if err := m.completeReplacement(ctx, binding.ID, intent.SourceGeneration, intent.TargetGeneration, m.clock()); err != nil {
		return m.currentBindingWithError(ctx, binding, err)
	}
	return m.store.GetSessionRuntimeBinding(ctx, binding.SessionID, binding.EpochID)
}

func (m *Manager) verifyReplacementDeleted(ctx context.Context, binding store.SessionRuntimeBinding, intent store.SessionRuntimeReplacement) error {
	state, err := m.runtime.Observe(ctx, binding.VMID)
	if err != nil {
		return fmt.Errorf("observe replaced Session runtime: %w", err)
	}
	if state != RuntimeMissing {
		return fmt.Errorf("replaced Session runtime %d is %s; refusing to replay delete: %w", binding.VMID, state, ErrReconciliationNeeded)
	}
	workspaceExists, err := m.runtime.WorkspaceVolumeExists(ctx, intent.WorkspaceVolumeID)
	if err != nil {
		return fmt.Errorf("verify detached Session workspace volume: %w", err)
	}
	if !workspaceExists {
		return fmt.Errorf("detached Session workspace volume was not found in Proxmox storage: %w", ErrReconciliationNeeded)
	}
	return nil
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
	binding, err := m.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	if err != nil {
		return err
	}
	if binding.State != "READY" {
		return fmt.Errorf("stop session runtime in state %s: %w", binding.State, store.ErrSessionRuntimeBindingConflict)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.transition(ctx, binding.ID, "READY", "STOPPING", "", m.clock()); err != nil {
		return err
	}
	if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
		return m.markUnknown(ctx, binding, "STOPPING", err)
	}
	if err := m.runtime.Stop(ctx, binding.VMID); err != nil {
		return m.markUnknown(ctx, binding, "STOPPING", err)
	}
	state, err := m.runtime.Observe(ctx, binding.VMID)
	if err != nil {
		return m.markUnknown(ctx, binding, "STOPPING", err)
	}
	if state != RuntimeStopped {
		return m.markUnknown(ctx, binding, "STOPPING", ErrRuntimeNotReady)
	}
	return m.transition(ctx, binding.ID, "STOPPING", "STOPPED", "", m.clock())
}

func (m *Manager) Resume(ctx context.Context, sessionID, epochID string) error {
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
	if err := m.transition(ctx, binding.ID, "STOPPED", "RESUMING", "", m.clock()); err != nil {
		return err
	}
	if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
		return m.markUnknown(ctx, binding, "RESUMING", err)
	}
	if err := m.runtime.Start(ctx, binding.VMID); err != nil {
		return m.markUnknown(ctx, binding, "RESUMING", err)
	}
	state, err := m.runtime.Observe(ctx, binding.VMID)
	if err != nil {
		return m.markUnknown(ctx, binding, "RESUMING", err)
	}
	if state != RuntimeRunning {
		return m.markUnknown(ctx, binding, "RESUMING", ErrRuntimeNotReady)
	}
	if m.config.Bootstrap != nil {
		if err := m.config.Bootstrap.Reconcile(ctx, binding); err != nil {
			_, persistErr := m.bootstrapUnknown(ctx, binding, "RESUMING", err)
			return persistErr
		}
	}
	if err := m.verifyReadiness(ctx, binding); err != nil {
		return m.markUnknown(ctx, binding, "RESUMING", err)
	}
	return m.transition(ctx, binding.ID, "RESUMING", "READY", "", m.clock())
}

func (m *Manager) Delete(ctx context.Context, sessionID, epochID string) error {
	binding, err := m.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	if err != nil {
		return err
	}
	if binding.State != "STOPPED" && binding.State != "FAILED" {
		return fmt.Errorf("delete session runtime in state %s: %w", binding.State, store.ErrSessionRuntimeBindingConflict)
	}
	session, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if session.WorkspaceVolumeID == "" {
		return errors.New("refusing to delete Session runtime without a recorded persistent workspace volume")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.transition(ctx, binding.ID, binding.State, "DELETING", "", m.clock()); err != nil {
		return err
	}
	if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
		return m.markUnknown(ctx, binding, "DELETING", err)
	}
	if err := m.runtime.DetachWorkspace(ctx, binding.VMID, session.WorkspaceVolumeID); err != nil {
		return m.markUnknown(ctx, binding, "DELETING", err)
	}
	if err := m.runtime.Delete(ctx, binding.VMID); err != nil {
		return m.markUnknown(ctx, binding, "DELETING", err)
	}
	state, err := m.runtime.Observe(ctx, binding.VMID)
	if err != nil {
		return m.markUnknown(ctx, binding, "DELETING", err)
	}
	if state != RuntimeMissing {
		return m.markUnknown(ctx, binding, "DELETING", ErrRuntimeNotReady)
	}
	workspaceExists, err := m.runtime.WorkspaceVolumeExists(ctx, session.WorkspaceVolumeID)
	if err != nil || !workspaceExists {
		if err == nil {
			err = errors.New("detached Session workspace volume was not found in Proxmox storage")
		}
		return m.markUnknown(ctx, binding, "DELETING", err)
	}
	return m.transition(ctx, binding.ID, "DELETING", "DELETED", "", m.clock())
}

// Reconcile reads Proxmox state only. It never retries clone/start/stop/delete.
// A pending replacement (UNKNOWN, or REPLACING left by an interrupted
// Controller) is advanced only to its persisted target generation in
// ALLOCATING, and UNKNOWN/allocate (no clone ever requested) returns to
// ALLOCATING. Provisioning either is left to a Replace retry; Create never
// produces UNKNOWN/allocate and still rejects a non-READY existing binding.
func (m *Manager) Reconcile(ctx context.Context, sessionID, epochID string) (store.SessionRuntimeBinding, error) {
	binding, err := m.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	if err != nil {
		return store.SessionRuntimeBinding{}, err
	}
	if binding.PendingOperation == "replace" {
		return m.reconcileReplacement(ctx, binding)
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
	if binding.PendingOperation == "start" || binding.PendingOperation == "stop" {
		if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
			return binding, fmt.Errorf("verify runtime before reconciliation: %w", err)
		}
	}
	state, err := m.runtime.Observe(ctx, binding.VMID)
	if err != nil {
		return binding, err
	}
	var next string
	switch binding.PendingOperation {
	case "create":
		switch state {
		case RuntimeRunning:
			if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
				return binding, fmt.Errorf("verify ambiguous creation: %w", err)
			}
			if err := m.reconcileWorkspaceVolume(ctx, binding); err != nil {
				return binding, err
			}
			next = "READY"
		case RuntimeStopped:
			if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
				return binding, fmt.Errorf("verify ambiguous creation: %w", err)
			}
			if err := m.reconcileWorkspaceVolume(ctx, binding); err != nil {
				return binding, err
			}
			next = "STOPPED"
		default:
			return binding, fmt.Errorf("ambiguous create has no matching Proxmox runtime; refusing clone retry: %w", ErrReconciliationNeeded)
		}
	case "start":
		if state == RuntimeRunning {
			next = "READY"
		} else if state == RuntimeStopped {
			next = "STOPPED"
		} else {
			return binding, fmt.Errorf("ambiguous start runtime is missing: %w", ErrReconciliationNeeded)
		}
	case "stop":
		if state == RuntimeStopped {
			next = "STOPPED"
		} else if state == RuntimeRunning {
			next = "READY"
		} else {
			return binding, fmt.Errorf("ambiguous stop runtime is missing: %w", ErrReconciliationNeeded)
		}
	case "delete":
		if state != RuntimeMissing {
			return binding, fmt.Errorf("ambiguous delete runtime still exists; identity re-verification required: %w", ErrReconciliationNeeded)
		}
		session, err := m.store.GetSession(ctx, sessionID)
		if err != nil {
			return binding, err
		}
		workspaceExists, err := m.runtime.WorkspaceVolumeExists(ctx, session.WorkspaceVolumeID)
		if err != nil || !workspaceExists {
			if err == nil {
				err = errors.New("detached Session workspace volume was not found in Proxmox storage")
			}
			return binding, fmt.Errorf("reconcile ambiguous delete: %w", err)
		}
		next = "DELETED"
	default:
		return binding, fmt.Errorf("unsupported pending operation %q: %w", binding.PendingOperation, ErrReconciliationNeeded)
	}
	if next == "READY" {
		if m.config.Bootstrap != nil {
			if err := m.config.Bootstrap.Reconcile(ctx, binding); err != nil {
				return binding, err
			}
		}
		if err := m.verifyReadiness(ctx, binding); err != nil {
			return binding, fmt.Errorf("verify Session runtime readiness before reconciliation: %w", err)
		}
	}
	if err := m.transition(ctx, binding.ID, "UNKNOWN", next, "", m.clock()); err != nil {
		return binding, err
	}
	binding.State = next
	binding.PendingOperation = ""
	return binding, nil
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
