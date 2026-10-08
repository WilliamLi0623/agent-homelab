package sessionruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/store"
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

type taskCallbackKey struct{}

func withTaskCallback(ctx context.Context, fn func(upid string) error) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, taskCallbackKey{}, fn)
}

func taskCallbackFromContext(ctx context.Context) func(upid string) error {
	if val := ctx.Value(taskCallbackKey{}); val != nil {
		if fn, ok := val.(func(upid string) error); ok {
			return fn
		}
	}
	return nil
}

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

	// operationsMu guards operations: the Session epochs with a lifecycle
	// operation in progress in this Controller. A durable state check is not
	// an execution barrier: without this, a Stop could finalize STOPPED in
	// the gap between Create recording STARTING and its Start taking effect.
	operationsMu sync.Mutex
	operations   map[string]bool
}

// beginOperation admits one lifecycle operation per Session epoch at a time.
// It never waits: operations can run for many minutes, so an overlapping
// request is refused with ErrOperationInProgress and may be retried.
func (m *Manager) beginOperation(sessionID, epochID string) (func(), error) {
	key := sessionID + "/" + epochID
	m.operationsMu.Lock()
	defer m.operationsMu.Unlock()
	if m.operations[key] {
		return nil, ErrOperationInProgress
	}
	if m.operations == nil {
		m.operations = make(map[string]bool)
	}
	m.operations[key] = true
	return func() {
		m.operationsMu.Lock()
		delete(m.operations, key)
		m.operationsMu.Unlock()
	}, nil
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
	if binding.State == "STARTING" {
		continued, err := m.continueStarting(ctx, binding)
		return continued, true, err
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
	tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
	if err != nil {
		return m.currentBindingWithError(ctx, binding, err)
	}
	tuple, err = m.store.OpenBindingIssuance(ctx, store.OpenIssuanceInput{
		BindingID:           binding.ID,
		Expect:              tuple,
		NewState:            "CREATING",
		NewPendingOperation: "create",
		Kind:                "clone",
		Now:                 m.clock(),
	})
	if err != nil {
		return m.currentBindingWithError(ctx, binding, err)
	}
	callCtx := withTaskCallback(ctx, func(upid string) error {
		var uErr error
		tuple, uErr = m.store.RecordBindingTaskUPID(ctx, binding.ID, tuple.OpID, upid, m.clock())
		return uErr
	})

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
	workspaceVolumeID, err := m.runtime.Clone(callCtx, runtimeRequest)
	if err != nil {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "CREATING", err))
	}

	cloneEvidence := store.Evidence{Kind: "S0", Outcome: "succeeded"}
	if tuple.TaskUPID != "" {
		cloneEvidence = store.Evidence{Kind: "S1", UPID: tuple.TaskUPID, Outcome: "succeeded"}
	}
	tuple, err = m.store.HandoffBindingIssuance(ctx, store.HandoffInput{
		Settle: store.SettleInput{
			BindingID:           binding.ID,
			OpID:                tuple.OpID,
			Expect:              tuple,
			Evidence:            cloneEvidence,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Now:                 m.clock(),
		},
		Next: store.OpenIssuanceInput{
			Kind:                "config",
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Now:                 m.clock(),
		},
	})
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
	binding.State = "CREATING"
	binding.PendingOperation = "create"
	return m.provisionCloned(ctx, binding)
}

// continueStarting resumes an interrupted bootstrap of a running generation
// recorded as STARTING (no ambiguous step outstanding). Resolved stages are
// only observed; only stages that were never claimed are applied.
func (m *Manager) continueStarting(ctx context.Context, binding store.SessionRuntimeBinding) (store.SessionRuntimeBinding, error) {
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
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "CREATING", errors.New("Session runtime does not mount the recorded workspace volume")))
	}
	if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "CREATING", err))
	}
	// Never start a guest that could reach the network or boot by itself
	// before bootstrap; nothing has been started yet, so state is unchanged.
	if err := m.runtime.VerifyIsolated(ctx, binding.VMID); err != nil {
		return m.currentBindingWithError(ctx, binding, fmt.Errorf("refusing to start a Session guest that is not isolated: %v: %w", err, ErrReconciliationNeeded))
	}

	tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
	if err != nil {
		return m.currentBindingWithError(ctx, binding, err)
	}

	var startTuple store.BindingTuple
	if tuple.OpID != "" && tuple.OpKind == "config" {
		configEvidence := store.Evidence{Kind: "S0", Outcome: "succeeded"}
		if tuple.TaskUPID != "" {
			configEvidence = store.Evidence{Kind: "S1", UPID: tuple.TaskUPID, Outcome: "succeeded"}
		}
		tuple, err = m.store.SettleBindingIssuance(ctx, store.SettleInput{
			BindingID:           binding.ID,
			OpID:                tuple.OpID,
			Expect:              tuple,
			Evidence:            configEvidence,
			NewState:            "STARTING",
			NewPendingOperation: "start",
			KeepTail:            false,
			Now:                 m.clock(),
		})
		if err != nil {
			return m.currentBindingWithError(ctx, binding, err)
		}
		startTuple, err = m.store.OpenBindingIssuance(ctx, store.OpenIssuanceInput{
			BindingID:           binding.ID,
			Expect:              tuple,
			NewState:            "STARTING",
			NewPendingOperation: "start",
			Kind:                "start",
			Now:                 m.clock(),
		})
		if err != nil {
			return m.currentBindingWithError(ctx, binding, err)
		}
	} else if binding.State == "CREATING" {
		repTuple, err := m.store.ReadReplacementTuple(ctx, binding.ID, binding.Generation)
		if err == nil && repTuple.State == "COMPLETE" {
			configOpID, err := m.store.GetReplacedConfigSettlementOpID(ctx, binding.ID, binding.Generation)
			if err != nil {
				return m.currentBindingWithError(ctx, binding, err)
			}
			startTuple, err = m.store.StartReplacedGeneration(ctx, store.StartReplacedGenerationInput{
				BindingExpect:     tuple,
				ReplacementExpect: repTuple,
				ConfigOpID:        configOpID,
				Now:               m.clock(),
			})
			if err != nil {
				return m.currentBindingWithError(ctx, binding, err)
			}
		} else {
			if err := m.transition(ctx, binding.ID, "CREATING", "STARTING", "", m.clock()); err != nil {
				return m.currentBindingWithError(ctx, binding, err)
			}
			tuple, err = m.store.ReadBindingTuple(ctx, binding.ID)
			if err != nil {
				return m.currentBindingWithError(ctx, binding, err)
			}
			startTuple, err = m.store.OpenBindingIssuance(ctx, store.OpenIssuanceInput{
				BindingID:           binding.ID,
				Expect:              tuple,
				NewState:            "STARTING",
				NewPendingOperation: "start",
				Kind:                "start",
				Now:                 m.clock(),
			})
			if err != nil {
				return m.currentBindingWithError(ctx, binding, err)
			}
		}
	} else {
		startTuple, err = m.store.OpenBindingIssuance(ctx, store.OpenIssuanceInput{
			BindingID:           binding.ID,
			Expect:              tuple,
			NewState:            "STARTING",
			NewPendingOperation: "start",
			Kind:                "start",
			Now:                 m.clock(),
		})
		if err != nil {
			return m.currentBindingWithError(ctx, binding, err)
		}
	}

	startCtx := withTaskCallback(ctx, func(upid string) error {
		var uErr error
		startTuple, uErr = m.store.RecordBindingTaskUPID(ctx, binding.ID, startTuple.OpID, upid, m.clock())
		return uErr
	})

	if err := m.runtime.Start(startCtx, binding.VMID); err != nil {
		return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, "STARTING", err))
	}

	startEvidence := store.Evidence{Kind: "S0", Outcome: "succeeded"}
	if startTuple.TaskUPID != "" {
		startEvidence = store.Evidence{Kind: "S1", UPID: startTuple.TaskUPID, Outcome: "succeeded"}
	}
	_, err = m.store.SettleBindingIssuance(ctx, store.SettleInput{
		BindingID:           binding.ID,
		OpID:                startTuple.OpID,
		Expect:              startTuple,
		Evidence:            startEvidence,
		NewState:            "STARTING",
		NewPendingOperation: "start",
		KeepTail:            true,
		Now:                 m.clock(),
	})
	if err != nil {
		return m.currentBindingWithError(ctx, binding, err)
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
	pending, err := m.store.GetPendingSessionRuntimeReplacement(ctx, binding.ID)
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
func (m *Manager) advanceReplacement(ctx context.Context, binding store.SessionRuntimeBinding, observeOnly bool) (store.SessionRuntimeBinding, error) {
	for {
		current, err := m.store.GetSessionRuntimeBinding(ctx, binding.SessionID, binding.EpochID)
		if err != nil {
			return binding, err
		}
		binding = current
		intent, err := m.store.GetPendingSessionRuntimeReplacement(ctx, binding.ID)
		if errors.Is(err, store.ErrSessionRuntimeReplacementNotFound) {
			return binding, fmt.Errorf("replacement is no longer pending; retry the request: %w", store.ErrSessionRuntimeBindingConflict)
		}
		if err != nil {
			return binding, err
		}
		if binding.PendingOperation != "replace" || (binding.State != "REPLACING" && binding.State != "UNKNOWN") || intent.SourceGeneration != binding.Generation || intent.VMID != binding.VMID {
			return binding, fmt.Errorf("replacement intent does not match the current Session runtime: %w", ErrReconciliationNeeded)
		}
		target := replacementTargetBinding(binding, intent)
		switch intent.Phase {
		case store.ReplacementReserved:
			if observeOnly {
				return binding, nil
			}
			if err := m.observeReplacementSource(ctx, binding, intent); err != nil {
				return binding, err
			}
			if err := m.reserveReplacementTarget(ctx, binding, intent); err != nil {
				return m.currentBindingWithError(ctx, binding, err)
			}
		case store.ReplacementTargetReserved:
			if observeOnly {
				return binding, nil
			}
			if err := ctx.Err(); err != nil {
				return binding, err
			}
			repTuple, err := m.store.ReadReplacementTuple(ctx, intent.RuntimeBindingID, intent.TargetGeneration)
			if err != nil {
				return m.currentBindingWithError(ctx, binding, err)
			}
			repTuple, err = m.store.OpenReplacementIssuance(ctx, store.OpenReplacementIssuanceInput{
				Expect:     repTuple,
				NewPhase:   store.ReplacementCloneRequested,
				Kind:       "clone",
				TargetVMID: target.VMID,
				Now:        m.clock(),
			})
			if err != nil {
				return m.currentBindingWithError(ctx, binding, err)
			}
			callCtx := withTaskCallback(ctx, func(upid string) error {
				var uErr error
				repTuple, uErr = m.store.RecordReplacementTaskUPID(ctx, intent.RuntimeBindingID, intent.TargetGeneration, repTuple.OpID, upid, m.clock())
				return uErr
			})
			_, err = m.runtime.Clone(callCtx, RuntimeRequest{
				VMID: target.VMID, SessionID: target.SessionID, EpochID: target.EpochID, Generation: target.Generation,
				TemplateVMID: m.config.TemplateVMID, SystemStorage: m.config.SystemStorage,
				WorkspaceStorage: m.config.WorkspaceStorage, WorkspaceSizeGiB: m.config.WorkspaceSizeGiB,
				Hostname:         sessionHostname(target.SessionID, target.EpochID, target.Generation),
				WithoutWorkspace: true,
			})
			if err != nil {
				return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, binding.State, fmt.Errorf("clone replacement generation: %w", err)))
			}
			cloneEvidence := store.Evidence{Kind: "S0", Outcome: "succeeded"}
			if repTuple.TaskUPID != "" {
				cloneEvidence = store.Evidence{Kind: "S1", UPID: repTuple.TaskUPID, Outcome: "succeeded"}
			}
			repTuple, err = m.store.HandoffReplacementIssuance(ctx, store.HandoffReplacementInput{
				Settle: store.SettleReplacementInput{
					Expect:   repTuple,
					OpID:     repTuple.OpID,
					Evidence: cloneEvidence,
					NewPhase: store.ReplacementCloneRequested,
					Now:      m.clock(),
				},
				Next: store.OpenReplacementIssuanceInput{
					Kind:       "config",
					TargetVMID: target.VMID,
					NewPhase:   store.ReplacementCloneRequested,
					Now:        m.clock(),
				},
			})
			if err != nil {
				return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, binding.State, fmt.Errorf("handoff replacement clone: %w", err)))
			}
			continue
		case store.ReplacementCloneRequested:
			if err := m.observeReplacementClone(ctx, target); err != nil {
				return binding, err
			}
			if observeOnly {
				return binding, nil
			}
			if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
				return m.currentBindingWithError(ctx, binding, fmt.Errorf("verify replaced Session runtime before moving its workspace: %w", err))
			}
			if state, err := m.runtime.Observe(ctx, binding.VMID); err != nil {
				return binding, fmt.Errorf("observe replaced Session runtime before moving its workspace: %w", err)
			} else if state != RuntimeStopped {
				return binding, fmt.Errorf("replaced Session runtime is %s; refusing to move its workspace: %w", state, ErrReconciliationNeeded)
			}
			repTuple, err := m.store.ReadReplacementTuple(ctx, intent.RuntimeBindingID, intent.TargetGeneration)
			if err != nil {
				return m.currentBindingWithError(ctx, binding, err)
			}
			if repTuple.OpID != "" {
				if repTuple.OpKind == "clone" {
					cloneEvidence := store.Evidence{Kind: "S0", Outcome: "succeeded"}
					if repTuple.TaskUPID != "" {
						cloneEvidence = store.Evidence{Kind: "S1", UPID: repTuple.TaskUPID, Outcome: "succeeded"}
					}
					repTuple, err = m.store.HandoffReplacementIssuance(ctx, store.HandoffReplacementInput{
						Settle: store.SettleReplacementInput{
							Expect:   repTuple,
							OpID:     repTuple.OpID,
							Evidence: cloneEvidence,
							NewPhase: store.ReplacementCloneRequested,
							Now:      m.clock(),
						},
						Next: store.OpenReplacementIssuanceInput{
							Kind:       "config",
							TargetVMID: target.VMID,
							NewPhase:   store.ReplacementCloneRequested,
							Now:        m.clock(),
						},
					})
					if err != nil {
						return m.currentBindingWithError(ctx, binding, err)
					}
				}
				if repTuple.OpKind == "config" {
					_, err = m.store.SettleReplacementIssuance(ctx, store.SettleReplacementInput{
						Expect:   repTuple,
						OpID:     repTuple.OpID,
						Evidence: store.Evidence{Kind: "S0", Outcome: "succeeded"},
						NewPhase: store.ReplacementMoveRequested,
						Now:      m.clock(),
					})
					if err != nil {
						return m.currentBindingWithError(ctx, binding, err)
					}
				}
			} else {
				openCfg, err := m.store.OpenReplacementIssuance(ctx, store.OpenReplacementIssuanceInput{
					Expect:     repTuple,
					NewPhase:   store.ReplacementCloneRequested,
					Kind:       "config",
					TargetVMID: target.VMID,
					Now:        m.clock(),
				})
				if err != nil {
					return m.currentBindingWithError(ctx, binding, err)
				}
				_, err = m.store.SettleReplacementIssuance(ctx, store.SettleReplacementInput{
					Expect:   openCfg,
					OpID:     openCfg.OpID,
					Evidence: store.Evidence{Kind: "S0", Outcome: "succeeded"},
					NewPhase: store.ReplacementMoveRequested,
					Now:      m.clock(),
				})
				if err != nil {
					return m.currentBindingWithError(ctx, binding, err)
				}
			}
			continue
		case store.ReplacementMoveRequested:
			repTuple, err := m.store.ReadReplacementTuple(ctx, intent.RuntimeBindingID, intent.TargetGeneration)
			if err != nil {
				return m.currentBindingWithError(ctx, binding, err)
			}
			if repTuple.OpID == "" {
				if observeOnly {
					return binding, nil
				}
				repTuple, err = m.store.OpenReplacementIssuance(ctx, store.OpenReplacementIssuanceInput{
					Expect:     repTuple,
					NewPhase:   store.ReplacementMoveRequested,
					Kind:       "move",
					TargetVMID: target.VMID,
					Now:        m.clock(),
				})
				if err != nil {
					return m.currentBindingWithError(ctx, binding, err)
				}
				moveCtx := withTaskCallback(ctx, func(upid string) error {
					var uErr error
					repTuple, uErr = m.store.RecordReplacementTaskUPID(ctx, intent.RuntimeBindingID, intent.TargetGeneration, repTuple.OpID, upid, m.clock())
					return uErr
				})
				if _, err := m.runtime.MoveWorkspace(moveCtx, binding.VMID, intent.WorkspaceVolumeID, target.VMID); err != nil {
					return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, binding.State, fmt.Errorf("move Session workspace to replacement: %w", err)))
				}
			}
			status, moved, err := m.observeReplacementMove(ctx, binding, target, intent)
			if err != nil {
				return binding, err
			}
			switch status {
			case moveNeedsAttach:
				if observeOnly {
					return binding, nil
				}
				repTuple, err := m.store.ReadReplacementTuple(ctx, intent.RuntimeBindingID, intent.TargetGeneration)
				if err != nil {
					return m.currentBindingWithError(ctx, binding, err)
				}
				if repTuple.OpID != "" && repTuple.OpKind == "move" {
					moveEvidence := store.Evidence{Kind: "S0", Outcome: "succeeded"}
					if repTuple.TaskUPID != "" {
						moveEvidence = store.Evidence{Kind: "S1", UPID: repTuple.TaskUPID, Outcome: "succeeded"}
					}
					repTuple, err = m.store.HandoffReplacementIssuance(ctx, store.HandoffReplacementInput{
						Settle: store.SettleReplacementInput{
							Expect:   repTuple,
							OpID:     repTuple.OpID,
							Evidence: moveEvidence,
							NewPhase: store.ReplacementMoveRequested,
							Now:      m.clock(),
						},
						Next: store.OpenReplacementIssuanceInput{
							Kind:       "attach",
							TargetVMID: target.VMID,
							NewPhase:   store.ReplacementMoveRequested,
							Now:        m.clock(),
						},
					})
					if err != nil {
						return m.currentBindingWithError(ctx, binding, err)
					}
				} else if repTuple.OpID == "" {
					repTuple, err = m.store.OpenReplacementIssuance(ctx, store.OpenReplacementIssuanceInput{
						Expect:     repTuple,
						NewPhase:   store.ReplacementMoveRequested,
						Kind:       "attach",
						TargetVMID: target.VMID,
						Now:        m.clock(),
					})
					if err != nil {
						return m.currentBindingWithError(ctx, binding, err)
					}
				}
				if err := m.runtime.AttachWorkspace(ctx, target.VMID, moved); err != nil {
					return m.currentBindingWithError(ctx, binding, fmt.Errorf("attach moved Session workspace: %w", err))
				}
				_, err = m.store.SettleReplacementIssuance(ctx, store.SettleReplacementInput{
					Expect:                  repTuple,
					OpID:                    repTuple.OpID,
					Evidence:                store.Evidence{Kind: "S0", Outcome: "succeeded"},
					NewPhase:                store.ReplacementDestroyRequested,
					TargetWorkspaceVolumeID: moved,
					Now:                     m.clock(),
				})
				if err != nil {
					return m.currentBindingWithError(ctx, binding, err)
				}
				continue
			case moveNotStarted:
				if binding.State == "UNKNOWN" {
					if err := m.clearReplacementUnknown(ctx, binding); err != nil {
						return m.currentBindingWithError(ctx, binding, err)
					}
					binding.State = "REPLACING"
				}
				if observeOnly {
					return binding, nil
				}
				if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
					return m.currentBindingWithError(ctx, binding, fmt.Errorf("verify replaced Session runtime before moving its workspace: %w", err))
				}
				if state, err := m.runtime.Observe(ctx, binding.VMID); err != nil {
					return binding, fmt.Errorf("observe replaced Session runtime before moving its workspace: %w", err)
				} else if state != RuntimeStopped {
					return binding, fmt.Errorf("replaced Session runtime is %s; refusing to move its workspace: %w", state, ErrReconciliationNeeded)
				}
				repTuple, err := m.store.ReadReplacementTuple(ctx, intent.RuntimeBindingID, intent.TargetGeneration)
				if err != nil {
					return m.currentBindingWithError(ctx, binding, err)
				}
				if repTuple.OpID == "" {
					repTuple, err = m.store.OpenReplacementIssuance(ctx, store.OpenReplacementIssuanceInput{
						Expect:     repTuple,
						NewPhase:   store.ReplacementMoveRequested,
						Kind:       "move",
						TargetVMID: target.VMID,
						Now:        m.clock(),
					})
					if err != nil {
						return m.currentBindingWithError(ctx, binding, err)
					}
				}
				moveCtx := withTaskCallback(ctx, func(upid string) error {
					var uErr error
					repTuple, uErr = m.store.RecordReplacementTaskUPID(ctx, intent.RuntimeBindingID, intent.TargetGeneration, repTuple.OpID, upid, m.clock())
					return uErr
				})
				movedVol, err := m.runtime.MoveWorkspace(moveCtx, binding.VMID, intent.WorkspaceVolumeID, target.VMID)
				if err != nil {
					return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, binding.State, fmt.Errorf("move Session workspace to replacement: %w", err)))
				}
				moveEvidence := store.Evidence{Kind: "S0", Outcome: "succeeded"}
				if repTuple.TaskUPID != "" {
					moveEvidence = store.Evidence{Kind: "S1", UPID: repTuple.TaskUPID, Outcome: "succeeded"}
				}
				attachStatus, movedCheck, attachErr := m.observeReplacementMove(ctx, binding, target, intent)
				if attachErr == nil && attachStatus == moveNeedsAttach {
					repTuple, err = m.store.HandoffReplacementIssuance(ctx, store.HandoffReplacementInput{
						Settle: store.SettleReplacementInput{
							Expect:   repTuple,
							OpID:     repTuple.OpID,
							Evidence: moveEvidence,
							NewPhase: store.ReplacementMoveRequested,
							Now:      m.clock(),
						},
						Next: store.OpenReplacementIssuanceInput{
							Kind:       "attach",
							TargetVMID: target.VMID,
							NewPhase:   store.ReplacementMoveRequested,
							Now:        m.clock(),
						},
					})
					if err != nil {
						return m.currentBindingWithError(ctx, binding, err)
					}
					if err := m.runtime.AttachWorkspace(ctx, target.VMID, movedCheck); err != nil {
						return m.currentBindingWithError(ctx, binding, fmt.Errorf("attach moved Session workspace: %w", err))
					}
					_, err = m.store.SettleReplacementIssuance(ctx, store.SettleReplacementInput{
						Expect:                  repTuple,
						OpID:                    repTuple.OpID,
						Evidence:                store.Evidence{Kind: "S0", Outcome: "succeeded"},
						NewPhase:                store.ReplacementDestroyRequested,
						TargetWorkspaceVolumeID: movedCheck,
						Now:                     m.clock(),
					})
					if err != nil {
						return m.currentBindingWithError(ctx, binding, err)
					}
				} else {
					_, err = m.store.SettleReplacementIssuance(ctx, store.SettleReplacementInput{
						Expect:                  repTuple,
						OpID:                    repTuple.OpID,
						Evidence:                moveEvidence,
						NewPhase:                store.ReplacementDestroyRequested,
						TargetWorkspaceVolumeID: movedVol,
						Now:                     m.clock(),
					})
					if err != nil {
						return m.currentBindingWithError(ctx, binding, err)
					}
				}
				continue
			}
			if observeOnly {
				return binding, nil
			}
			if err := ctx.Err(); err != nil {
				return binding, err
			}
			repTuple, err = m.store.ReadReplacementTuple(ctx, intent.RuntimeBindingID, intent.TargetGeneration)
			if err != nil {
				return m.currentBindingWithError(ctx, binding, err)
			}
			if repTuple.OpID != "" {
				evidence := store.Evidence{Kind: "S0", Outcome: "succeeded"}
				if repTuple.TaskUPID != "" {
					evidence = store.Evidence{Kind: "S1", UPID: repTuple.TaskUPID, Outcome: "succeeded"}
				}
				_, err = m.store.SettleReplacementIssuance(ctx, store.SettleReplacementInput{
					Expect:                  repTuple,
					OpID:                    repTuple.OpID,
					Evidence:                evidence,
					NewPhase:                store.ReplacementDestroyRequested,
					TargetWorkspaceVolumeID: moved,
					Now:                     m.clock(),
				})
				if err != nil {
					return m.currentBindingWithError(ctx, binding, err)
				}
			} else {
				openMove, err := m.store.OpenReplacementIssuance(ctx, store.OpenReplacementIssuanceInput{
					Expect:     repTuple,
					NewPhase:   store.ReplacementMoveRequested,
					Kind:       "move",
					TargetVMID: target.VMID,
					Now:        m.clock(),
				})
				if err != nil {
					return m.currentBindingWithError(ctx, binding, err)
				}
				_, err = m.store.SettleReplacementIssuance(ctx, store.SettleReplacementInput{
					Expect:                  openMove,
					OpID:                    openMove.OpID,
					Evidence:                store.Evidence{Kind: "S0", Outcome: "succeeded"},
					NewPhase:                store.ReplacementDestroyRequested,
					TargetWorkspaceVolumeID: moved,
					Now:                     m.clock(),
				})
				if err != nil {
					return m.currentBindingWithError(ctx, binding, err)
				}
			}
			continue
		case store.ReplacementDestroyRequested:
			if observeOnly {
				if err := m.observeReplacementDestroyed(ctx, binding, target, intent); err != nil {
					return binding, err
				}
				if err := m.completeReplacement(ctx, binding.ID, intent.SourceGeneration, intent.TargetGeneration, m.clock()); err != nil {
					return m.currentBindingWithError(ctx, binding, err)
				}
				completed, err := m.store.GetSessionRuntimeBinding(ctx, binding.SessionID, binding.EpochID)
				if err != nil {
					return binding, err
				}
				return completed, nil
			}
			repTuple, err := m.store.ReadReplacementTuple(ctx, intent.RuntimeBindingID, intent.TargetGeneration)
			if err != nil {
				return m.currentBindingWithError(ctx, binding, err)
			}
			if repTuple.OpID == "" {
				repTuple, err = m.store.OpenReplacementIssuance(ctx, store.OpenReplacementIssuanceInput{
					Expect:     repTuple,
					NewPhase:   store.ReplacementDestroyRequested,
					Kind:       "destroy",
					TargetVMID: binding.VMID,
					Now:        m.clock(),
				})
				if err != nil {
					return m.currentBindingWithError(ctx, binding, err)
				}
				deleteCtx := withTaskCallback(ctx, func(upid string) error {
					var uErr error
					repTuple, uErr = m.store.RecordReplacementTaskUPID(ctx, intent.RuntimeBindingID, intent.TargetGeneration, repTuple.OpID, upid, m.clock())
					return uErr
				})
				if err := m.runtime.Delete(deleteCtx, binding.VMID, ""); err != nil {
					return m.currentBindingWithError(ctx, binding, m.markUnknown(ctx, binding, binding.State, fmt.Errorf("destroy replaced Session runtime: %w", err)))
				}
			}
			if err := m.observeReplacementDestroyed(ctx, binding, target, intent); err != nil {
				return binding, err
			}
			if err := m.completeReplacement(ctx, binding.ID, intent.SourceGeneration, intent.TargetGeneration, m.clock()); err != nil {
				return m.currentBindingWithError(ctx, binding, err)
			}
			completed, err := m.store.GetSessionRuntimeBinding(ctx, binding.SessionID, binding.EpochID)
			if err != nil {
				return binding, err
			}
			return m.provisionCloned(ctx, completed)
		default:
			return binding, fmt.Errorf("unsupported replacement phase %q: %w", intent.Phase, ErrReconciliationNeeded)
		}
	}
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
	for vmid := store.SessionVMIDMin; vmid <= store.SessionVMIDMax; vmid++ {
		if vmid == binding.VMID {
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
		return m.provisionCloned(ctx, binding)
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
	release, err := m.beginOperation(sessionID, epochID)
	if err != nil {
		return err
	}
	defer release()
	return m.stop(ctx, sessionID, epochID)
}

func (m *Manager) stop(ctx context.Context, sessionID, epochID string) error {
	binding, err := m.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	if err != nil {
		return err
	}
	// Besides READY, a generation whose start/bootstrap is stuck (UNKNOWN with
	// pending start, or STARTING) may be stopped: stopping converges to a
	// definite state, replays nothing, and lets the generation be replaced.
	stuck := (binding.State == "UNKNOWN" && binding.PendingOperation == "start") || binding.State == "STARTING"
	if binding.State != "READY" && !stuck {
		return fmt.Errorf("stop session runtime in state %s: %w", binding.State, store.ErrSessionRuntimeBindingConflict)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if stuck {
		state, err := m.runtime.Observe(ctx, binding.VMID)
		if err != nil {
			return fmt.Errorf("observe Session runtime before stopping: %w", err)
		}
		if state == RuntimeStopped {
			if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
				return fmt.Errorf("verify stopped Session runtime: %v: %w", err, ErrReconciliationNeeded)
			}
			// A Start issued earlier (for example before a Controller restart)
			// may still be queued in Proxmox while the guest looks stopped.
			tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
			if err != nil {
				return err
			}
			if tuple.OpID != "" {
				return fmt.Errorf("pending start issuance is still open; refusing to record STOPPED: %w", ErrReconciliationNeeded)
			}
			settled, err := m.store.HasBindingSettlement(ctx, binding.ID, binding.Generation, "start")
			if err != nil {
				return fmt.Errorf("check start settlement before recording STOPPED: %w", err)
			}
			if !settled {
				return fmt.Errorf("pending start has no settlement evidence S; refusing to record STOPPED: %w", ErrReconciliationNeeded)
			}
			active, err := m.runtime.ActiveTasks(ctx, binding.VMID)
			if err != nil {
				return fmt.Errorf("check Proxmox tasks before recording STOPPED: %w", err)
			}
			if active {
				return fmt.Errorf("a Proxmox task is still active for the Session guest; refusing to record STOPPED: %w", ErrReconciliationNeeded)
			}
			return m.transition(ctx, binding.ID, binding.State, "STOPPED", "", m.clock())
		}
		if state != RuntimeRunning {
			return fmt.Errorf("Session runtime is %s; refusing to stop: %w", state, ErrReconciliationNeeded)
		}
	}

	tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
	if err != nil {
		return err
	}
	tuple, err = m.store.OpenBindingIssuance(ctx, store.OpenIssuanceInput{
		BindingID:           binding.ID,
		Expect:              tuple,
		NewState:            "STOPPING",
		NewPendingOperation: "stop",
		Kind:                "stop",
		Now:                 m.clock(),
	})
	if err != nil {
		return err
	}
	stopCtx := withTaskCallback(ctx, func(upid string) error {
		var uErr error
		tuple, uErr = m.store.RecordBindingTaskUPID(ctx, binding.ID, tuple.OpID, upid, m.clock())
		return uErr
	})

	if err := m.runtime.VerifyIdentity(stopCtx, binding); err != nil {
		return m.markUnknown(ctx, binding, "STOPPING", err)
	}
	if err := m.runtime.Stop(stopCtx, binding.VMID); err != nil {
		return m.markUnknown(ctx, binding, "STOPPING", err)
	}
	state, err := m.runtime.Observe(ctx, binding.VMID)
	if err != nil {
		return m.markUnknown(ctx, binding, "STOPPING", err)
	}
	if state != RuntimeStopped {
		return m.markUnknown(ctx, binding, "STOPPING", ErrRuntimeNotReady)
	}

	stopEvidence := store.Evidence{Kind: "S0", Outcome: "succeeded"}
	if tuple.TaskUPID != "" {
		stopEvidence = store.Evidence{Kind: "S1", UPID: tuple.TaskUPID, Outcome: "succeeded"}
	}
	persistCtx, cancel := persistenceContext(ctx)
	defer cancel()
	_, err = m.store.SettleBindingIssuance(persistCtx, store.SettleInput{
		BindingID:           binding.ID,
		OpID:                tuple.OpID,
		Expect:              tuple,
		Evidence:            stopEvidence,
		NewState:            "STOPPED",
		NewPendingOperation: "",
		KeepTail:            false,
		Now:                 m.clock(),
	})
	if err != nil {
		return err
	}
	return nil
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

	tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
	if err != nil {
		return err
	}
	tuple, err = m.store.OpenBindingIssuance(ctx, store.OpenIssuanceInput{
		BindingID:           binding.ID,
		Expect:              tuple,
		NewState:            "RESUMING",
		NewPendingOperation: "start",
		Kind:                "start",
		Now:                 m.clock(),
	})
	if err != nil {
		return err
	}
	resumeCtx := withTaskCallback(ctx, func(upid string) error {
		var uErr error
		tuple, uErr = m.store.RecordBindingTaskUPID(ctx, binding.ID, tuple.OpID, upid, m.clock())
		return uErr
	})

	if err := m.runtime.VerifyIdentity(resumeCtx, binding); err != nil {
		return m.markUnknown(ctx, binding, "RESUMING", err)
	}
	if err := m.runtime.Start(resumeCtx, binding.VMID); err != nil {
		return m.markUnknown(ctx, binding, "RESUMING", err)
	}

	startEvidence := store.Evidence{Kind: "S0", Outcome: "succeeded"}
	if tuple.TaskUPID != "" {
		startEvidence = store.Evidence{Kind: "S1", UPID: tuple.TaskUPID, Outcome: "succeeded"}
	}
	tuple, err = m.store.SettleBindingIssuance(ctx, store.SettleInput{
		BindingID:           binding.ID,
		OpID:                tuple.OpID,
		Expect:              tuple,
		Evidence:            startEvidence,
		NewState:            "RESUMING",
		NewPendingOperation: "start",
		KeepTail:            true,
		Now:                 m.clock(),
	})
	if err != nil {
		return err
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
	if binding.State != "STOPPED" && binding.State != "FAILED" {
		return fmt.Errorf("delete session runtime in state %s: %w", binding.State, store.ErrSessionRuntimeBindingConflict)
	}
	if !discardWorkspace {
		return ErrWorkspaceRetained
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

	tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
	if err != nil {
		return err
	}
	tuple, err = m.store.OpenBindingIssuance(ctx, store.OpenIssuanceInput{
		BindingID:           binding.ID,
		Expect:              tuple,
		NewState:            "DELETING",
		NewPendingOperation: "delete",
		Kind:                "destroy",
		Now:                 m.clock(),
	})
	if err != nil {
		return err
	}
	deleteCtx := withTaskCallback(ctx, func(upid string) error {
		var uErr error
		tuple, uErr = m.store.RecordBindingTaskUPID(ctx, binding.ID, tuple.OpID, upid, m.clock())
		return uErr
	})

	if err := m.runtime.VerifyIdentity(deleteCtx, binding); err != nil {
		return m.markUnknown(ctx, binding, "DELETING", err)
	}
	if err := m.runtime.Delete(deleteCtx, binding.VMID, session.WorkspaceVolumeID); err != nil {
		return m.markUnknown(ctx, binding, "DELETING", err)
	}
	return m.finishDiscard(ctx, binding, "DELETING", session.WorkspaceVolumeID, true)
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

	tuple, err := m.store.ReadBindingTuple(persistCtx, binding.ID)
	if err != nil {
		return fail(err)
	}
	if tuple.OpID != "" && tuple.OpKind == "destroy" {
		evidence := store.Evidence{Kind: "S0", Outcome: "succeeded"}
		if tuple.TaskUPID != "" {
			evidence = store.Evidence{Kind: "S1", UPID: tuple.TaskUPID, Outcome: "succeeded"}
		}
		_, err = m.store.SettleBindingIssuance(persistCtx, store.SettleInput{
			BindingID:           binding.ID,
			OpID:                tuple.OpID,
			Expect:              tuple,
			Evidence:            evidence,
			NewState:            "DELETED",
			NewPendingOperation: "",
			DiscardWorkspace:    workspace,
			Now:                 m.clock(),
		})
		if err != nil {
			return fail(err)
		}
		return nil
	}
	return m.store.DeleteSessionRuntimeDiscardingWorkspace(persistCtx, binding.ID, from, workspace, m.clock())
}

// Reconcile reads Proxmox state only. It never retries clone/start/stop/
// move/delete. A pending replacement (UNKNOWN, or REPLACING left by an
// interrupted Controller) only records what observation proves, and completes
// once the old guest is proven gone; UNKNOWN/allocate (no clone ever
// requested) returns to ALLOCATING. Issuing the next replacement step or
// provisioning is left to a Replace retry; Create never produces
// UNKNOWN/allocate and still rejects a non-READY existing binding.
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
		return m.advanceReplacement(ctx, binding, true)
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
		tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
		if err != nil {
			return binding, err
		}
		if tuple.OpKind != "config" {
			return binding, fmt.Errorf("ambiguous create requires settled config; refusing status-only completion: %w", ErrReconciliationNeeded)
		}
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
			if err := m.runtime.VerifyIsolated(ctx, binding.VMID); err != nil {
				return binding, fmt.Errorf("ambiguous creation is not network-isolated: %v: %w", err, ErrReconciliationNeeded)
			}
			if err := m.reconcileWorkspaceVolume(ctx, binding); err != nil {
				return binding, err
			}
			next = "STOPPED"
		default:
			return binding, fmt.Errorf("ambiguous create has no matching Proxmox runtime; refusing clone retry: %w", ErrReconciliationNeeded)
		}
	case "start":
		tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
		if err != nil {
			return binding, err
		}
		if tuple.OpID == "" {
			settled, err := m.store.HasBindingSettlement(ctx, binding.ID, binding.Generation, "start")
			if err != nil {
				return binding, err
			}
			if !settled {
				return binding, fmt.Errorf("ambiguous start has no open issuance or settlement evidence S; refusing status-only completion: %w", ErrReconciliationNeeded)
			}
		} else if tuple.OpKind != "start" {
			return binding, fmt.Errorf("ambiguous start has mismatching issuance kind %q: %w", tuple.OpKind, ErrReconciliationNeeded)
		}
		if state == RuntimeRunning {
			next = "READY"
		} else if state == RuntimeStopped {
			next = "STOPPED"
		} else {
			return binding, fmt.Errorf("ambiguous start runtime is missing: %w", ErrReconciliationNeeded)
		}
	case "stop":
		tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
		if err != nil {
			return binding, err
		}
		if tuple.OpID == "" {
			settled, err := m.store.HasBindingSettlement(ctx, binding.ID, binding.Generation, "stop")
			if err != nil {
				return binding, err
			}
			if !settled {
				return binding, fmt.Errorf("ambiguous stop has no open issuance or settlement evidence S; refusing status-only completion: %w", ErrReconciliationNeeded)
			}
		} else if tuple.OpKind != "stop" {
			return binding, fmt.Errorf("ambiguous stop has mismatching issuance kind %q: %w", tuple.OpKind, ErrReconciliationNeeded)
		}
		if state == RuntimeStopped {
			next = "STOPPED"
		} else if state == RuntimeRunning {
			next = "READY"
		} else {
			return binding, fmt.Errorf("ambiguous stop runtime is missing: %w", ErrReconciliationNeeded)
		}
	case "delete":
		tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
		if err != nil {
			return binding, err
		}
		if tuple.OpID == "" {
			settled, err := m.store.HasBindingSettlement(ctx, binding.ID, binding.Generation, "destroy")
			if err != nil {
				return binding, err
			}
			if !settled {
				return binding, fmt.Errorf("ambiguous delete has no open issuance or settlement evidence S; refusing status-only completion: %w", ErrReconciliationNeeded)
			}
		} else if tuple.OpKind != "destroy" {
			return binding, fmt.Errorf("ambiguous delete has mismatching issuance kind %q: %w", tuple.OpKind, ErrReconciliationNeeded)
		}
		if state != RuntimeMissing {
			return binding, fmt.Errorf("ambiguous delete runtime still exists; refusing to replay it: %w", ErrReconciliationNeeded)
		}
		// Every delete discards its workspace (Delete requires it explicitly).
		session, err := m.store.GetSession(ctx, sessionID)
		if err != nil {
			return binding, err
		}
		if err := m.finishDiscard(ctx, binding, "UNKNOWN", session.WorkspaceVolumeID, false); err != nil {
			return binding, fmt.Errorf("reconcile ambiguous delete: %w", err)
		}
		return m.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	default:
		return binding, fmt.Errorf("unsupported pending operation %q: %w", binding.PendingOperation, ErrReconciliationNeeded)
	}
	if next == "READY" {
		if m.config.Bootstrap != nil {
			if err := m.config.Bootstrap.Reconcile(ctx, binding); err != nil {
				if !errors.Is(err, ErrBootstrapIncomplete) {
					return binding, err
				}
				// The guest is running and every claimed stage is resolved, so
				// nothing is ambiguous: record STARTING and let a Create/Replace
				// retry continue with the never-claimed stages.
				if err := m.transition(ctx, binding.ID, "UNKNOWN", "STARTING", "", m.clock()); err != nil {
					return m.currentBindingWithError(ctx, binding, err)
				}
				return m.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
			}
		}
		if err := m.verifyReadiness(ctx, binding); err != nil {
			return binding, fmt.Errorf("verify Session runtime readiness before reconciliation: %w", err)
		}
	}
	if binding.PendingOperation == "create" {
		tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
		if err != nil {
			return binding, err
		}
		configEvidence := store.Evidence{Kind: "S0", Outcome: "succeeded"}
		if tuple.TaskUPID != "" {
			configEvidence = store.Evidence{Kind: "S1", UPID: tuple.TaskUPID, Outcome: "succeeded"}
		}
		_, err = m.store.SettleBindingIssuance(ctx, store.SettleInput{
			BindingID:           binding.ID,
			OpID:                tuple.OpID,
			Expect:              tuple,
			Evidence:            configEvidence,
			NewState:            next,
			NewPendingOperation: pendingOpForState(next),
			Now:                 m.clock(),
		})
		if err != nil {
			return binding, err
		}
		binding.State = next
		binding.PendingOperation = pendingOpForState(next)
		return binding, nil
	}
	if binding.PendingOperation == "start" {
		tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
		if err != nil {
			return binding, err
		}
		if tuple.OpID != "" && tuple.OpKind == "start" {
			startEvidence := store.Evidence{Kind: "S0", Outcome: "succeeded"}
			if tuple.TaskUPID != "" {
				startEvidence = store.Evidence{Kind: "S1", UPID: tuple.TaskUPID, Outcome: "succeeded"}
			}
			_, err = m.store.SettleBindingIssuance(ctx, store.SettleInput{
				BindingID:           binding.ID,
				OpID:                tuple.OpID,
				Expect:              tuple,
				Evidence:            startEvidence,
				NewState:            next,
				NewPendingOperation: pendingOpForState(next),
				Now:                 m.clock(),
			})
			if err != nil {
				return binding, err
			}
			binding.State = next
			binding.PendingOperation = pendingOpForState(next)
			return binding, nil
		}
		if err := m.transition(ctx, binding.ID, "UNKNOWN", next, "", m.clock()); err != nil {
			return binding, err
		}
		binding.State = next
		binding.PendingOperation = pendingOpForState(next)
		return binding, nil
	}
	if binding.PendingOperation == "stop" {
		tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
		if err != nil {
			return binding, err
		}
		if tuple.OpID != "" && tuple.OpKind == "stop" {
			stopEvidence := store.Evidence{Kind: "S0", Outcome: "succeeded"}
			if tuple.TaskUPID != "" {
				stopEvidence = store.Evidence{Kind: "S1", UPID: tuple.TaskUPID, Outcome: "succeeded"}
			}
			_, err = m.store.SettleBindingIssuance(ctx, store.SettleInput{
				BindingID:           binding.ID,
				OpID:                tuple.OpID,
				Expect:              tuple,
				Evidence:            stopEvidence,
				NewState:            next,
				NewPendingOperation: pendingOpForState(next),
				Now:                 m.clock(),
			})
			if err != nil {
				return binding, err
			}
			binding.State = next
			binding.PendingOperation = pendingOpForState(next)
			return binding, nil
		}
		if err := m.transition(ctx, binding.ID, "UNKNOWN", next, "", m.clock()); err != nil {
			return binding, err
		}
		binding.State = next
		binding.PendingOperation = pendingOpForState(next)
		return binding, nil
	}
	return binding, fmt.Errorf("unsupported pending operation %q: %w", binding.PendingOperation, ErrReconciliationNeeded)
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

func pendingOpForState(state string) string {
	switch state {
	case "ALLOCATING":
		return "allocate"
	case "CREATING":
		return "create"
	case "STARTING", "RESUMING":
		return "start"
	case "STOPPING":
		return "stop"
	case "REPLACING":
		return "replace"
	case "DELETING":
		return "delete"
	default:
		return ""
	}
}
