package sessionruntime

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

var ErrTaskIdentityMismatch = fmt.Errorf("task identity does not match the issuance: %w", ErrOutcomeUnknown)

func issuanceTaskType(kind string) string {
	// Known PVE task types only. A PUT with an unknown asynchronous worker
	// type remains unresolved; never guess how to correlate its task record.
	return map[string]string{"clone": "vzclone", "start": "vzstart", "stop": "vzstop", "destroy": "vzdestroy", "move": "move_volume"}[kind]
}

func taskObservationEvidence(upid, node, kind string, vmid int, observation MutationTaskObservation) (store.Evidence, error) {
	parts := strings.Split(upid, ":")
	if !validMutationUPID(upid, node) {
		return store.Evidence{}, ErrOutcomeUnknown
	}
	if observation.UPID != upid || observation.Node != node {
		return store.Evidence{}, ErrTaskIdentityMismatch
	}
	taskType := issuanceTaskType(kind)
	if taskType == "" || vmid <= 0 || parts[5] != taskType || parts[6] != strconv.Itoa(vmid) || observation.TaskType != taskType || observation.TaskID != strconv.Itoa(vmid) {
		return store.Evidence{}, ErrTaskIdentityMismatch
	}
	if !observation.Complete || observation.Status != "stopped" || strings.TrimSpace(observation.ExitStatus) == "" {
		return store.Evidence{}, fmt.Errorf("%w: task observation is incomplete", ErrOutcomeUnknown)
	}
	outcome := "succeeded"
	if observation.ExitStatus != "OK" {
		outcome = "failed"
	}
	return store.Evidence{Kind: "S1", UPID: upid, Node: node, Outcome: outcome}, nil
}

func (m *Manager) observeIssuanceTask(ctx context.Context, sessionID, epochID, opID, upid, kind string, vmid int) (store.Evidence, error) {
	observation, err := m.mutations.ObserveMutationTask(ctx, upid)
	if err == nil {
		parts := strings.Split(upid, ":")
		if len(parts) < 3 {
			return store.Evidence{}, ErrOutcomeUnknown
		}
		var evidence store.Evidence
		evidence, err = taskObservationEvidence(upid, parts[1], kind, vmid, observation)
		if err == nil {
			return evidence, nil
		}
	}
	if errors.Is(err, ErrTaskIdentityMismatch) {
		persistCtx, cancel := persistenceContext(ctx)
		eventErr := m.store.RecordTaskIdentityMismatch(persistCtx, sessionID, epochID, opID, m.clock())
		cancel()
		if eventErr != nil {
			return store.Evidence{}, errors.Join(err, fmt.Errorf("record task identity invariant: %w", eventErr))
		}
	}
	return store.Evidence{}, err
}

func (m *Manager) issueBinding(ctx context.Context, binding store.SessionRuntimeBinding, request MutationRequest) (store.BindingTuple, store.Evidence, error) {
	if err := ctx.Err(); err != nil {
		return store.BindingTuple{}, store.Evidence{}, err
	}
	tuple, err := m.store.ReadBindingTuple(ctx, binding.ID)
	if err != nil {
		return store.BindingTuple{}, store.Evidence{}, err
	}
	if tuple.OpID != "" {
		return tuple, store.Evidence{}, fmt.Errorf("%s issuance is already open; refusing another send: %w", tuple.OpID, ErrReconciliationNeeded)
	}
	request.VMID = tuple.VMID
	pending := ""
	{
		switch request.Kind {
		case "clone", "config":
			pending = "create"
		case "start":
			pending = "start"
		case "stop":
			pending = "stop"
		case "destroy":
			pending = "delete"
		}
	}
	openCtx, cancel := persistenceContext(ctx)
	opened, err := m.store.OpenBindingIssuance(openCtx, store.OpenIssuanceInput{
		BindingID: tuple.ID, Expect: tuple, NewState: "UNKNOWN", NewPendingOperation: pending,
		Kind: request.Kind, Now: m.clock(),
	})
	cancel()
	if err != nil {
		return store.BindingTuple{}, store.Evidence{}, err
	}
	return m.submitBinding(ctx, opened, request)
}

func (m *Manager) submitBinding(ctx context.Context, opened store.BindingTuple, request MutationRequest) (store.BindingTuple, store.Evidence, error) {
	request.VMID = opened.OpVMID
	submission, submitErr := m.mutations.SubmitMutation(ctx, request)
	if submitErr != nil {
		return opened, store.Evidence{}, fmt.Errorf("%w: submit %s: %v", ErrOutcomeUnknown, request.Kind, submitErr)
	}
	switch submission.Kind {
	case MutationSynchronousSucceeded, MutationSynchronousRejected:
		outcome := "succeeded"
		if submission.Kind == MutationSynchronousRejected {
			outcome = "rejected"
		}
		return opened, store.Evidence{Kind: "S0", Outcome: outcome}, nil
	case MutationTaskAccepted:
		if !validMutationUPID(submission.UPID, submission.Node) {
			return opened, store.Evidence{}, fmt.Errorf("%w: %s returned malformed task acceptance", ErrOutcomeUnknown, request.Kind)
		}
		persistCtx, cancel := persistenceContext(ctx)
		updated, err := m.store.RecordBindingTaskUPID(persistCtx, opened.ID, opened.OpID, submission.UPID, m.clock())
		cancel()
		if err != nil {
			return opened, store.Evidence{}, fmt.Errorf("%w: persist %s task UPID: %v", ErrOutcomeUnknown, request.Kind, err)
		}
		evidence, err := m.observeIssuanceTask(ctx, updated.SessionID, updated.EpochID, updated.OpID, updated.TaskUPID, updated.OpKind, updated.OpVMID)
		if err != nil {
			return updated, store.Evidence{}, fmt.Errorf("%w: observe %s task: %w", ErrOutcomeUnknown, request.Kind, err)
		}
		return updated, evidence, nil
	default:
		return opened, store.Evidence{}, fmt.Errorf("%w: %s returned unrecognized submission result", ErrOutcomeUnknown, request.Kind)
	}
}

func (m *Manager) settleBinding(ctx context.Context, binding store.SessionRuntimeBinding, tuple store.BindingTuple, evidence store.Evidence, state, pending string, keepTail bool) (store.SessionRuntimeBinding, error) {
	persistCtx, cancel := persistenceContext(ctx)
	settled, err := m.store.SettleBindingIssuance(persistCtx, store.SettleInput{
		BindingID: tuple.ID, OpID: tuple.OpID, Expect: tuple, Evidence: evidence,
		NewState: state, NewPendingOperation: pending, KeepTail: keepTail, Now: m.clock(),
	})
	cancel()
	if err != nil {
		return binding, err
	}
	binding.State, binding.PendingOperation = settled.State, settled.PendingOperation
	return binding, nil
}

func (m *Manager) handoffBinding(ctx context.Context, tuple store.BindingTuple, evidence store.Evidence, state, pending, kind string, nextPending string, keepTail bool) (store.BindingTuple, error) {
	persistCtx, cancel := persistenceContext(ctx)
	defer cancel()
	return m.store.HandoffBindingIssuance(persistCtx, store.HandoffInput{
		Settle: store.SettleInput{BindingID: tuple.ID, OpID: tuple.OpID, Expect: tuple, Evidence: evidence,
			NewState: state, NewPendingOperation: pending, KeepTail: keepTail, Now: m.clock()},
		Next: store.OpenIssuanceInput{BindingID: tuple.ID, NewState: state, NewPendingOperation: nextPending, Kind: kind, Now: m.clock()},
	})
}

func (m *Manager) settleReplacement(ctx context.Context, tuple store.ReplacementTuple, evidence store.Evidence, nextPhase, targetWorkspace string, complete bool) (store.ReplacementTuple, error) {
	persistCtx, cancel := persistenceContext(ctx)
	defer cancel()
	var completeFlag *bool
	if complete {
		value := true
		completeFlag = &value
	}
	return m.store.SettleReplacementIssuance(persistCtx, store.SettleReplacementInput{
		Expect: tuple, OpID: tuple.OpID, Evidence: evidence, NewPhase: nextPhase,
		TargetWorkspaceVolumeID: targetWorkspace, Complete: completeFlag, Now: m.clock(),
	})
}

func (m *Manager) handoffReplacement(ctx context.Context, tuple store.ReplacementTuple, evidence store.Evidence, nextPhase, nextKind string, volume string) (store.ReplacementTuple, error) {
	persistCtx, cancel := persistenceContext(ctx)
	defer cancel()
	return m.store.HandoffReplacementIssuance(persistCtx, store.HandoffReplacementInput{
		Settle: store.SettleReplacementInput{Expect: tuple, OpID: tuple.OpID, Evidence: evidence,
			NewPhase: nextPhase, TargetWorkspaceVolumeID: volume, Now: m.clock()},
		Next: store.OpenReplacementIssuanceInput{NewPhase: nextPhase, Kind: nextKind, Now: m.clock()},
	})
}

func (m *Manager) verifyCreatedConfig(ctx context.Context, binding store.SessionRuntimeBinding, request RuntimeRequest, recordedVolume string) error {
	if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
		return fmt.Errorf("verify cloned runtime ownership: %w", err)
	}
	if err := m.runtime.VerifyIsolated(ctx, binding.VMID); err != nil {
		return fmt.Errorf("verify cloned runtime isolation: %w", err)
	}
	volume, err := m.runtime.WorkspaceVolume(ctx, binding.VMID)
	if err != nil {
		return fmt.Errorf("read configured workspace mount: %w", err)
	}
	if !strings.HasPrefix(volume, "pool:") || (recordedVolume != "" && volume != recordedVolume) {
		return fmt.Errorf("configured workspace volume %q differs from the recorded pool volume", volume)
	}
	exists, err := m.runtime.WorkspaceVolumeExists(ctx, volume)
	if err != nil || !exists {
		return fmt.Errorf("verify configured workspace volume exists: %w", ErrReconciliationNeeded)
	}
	if recordedVolume == "" {
		if err := m.store.SetSessionWorkspaceVolume(ctx, binding.SessionID, volume); err != nil {
			return fmt.Errorf("record configured workspace: %w", err)
		}
	}
	_ = request // the exact request is checked by the runtime's identity/isolation readbacks.
	return nil
}

func (m *Manager) finishStartedBinding(ctx context.Context, fallback store.SessionRuntimeBinding, tuple store.BindingTuple, evidence store.Evidence, ensureBootstrap bool) (store.SessionRuntimeBinding, error) {
	persistCtx, cancel := persistenceContext(ctx)
	settled, err := m.store.SettleBindingIssuance(persistCtx, store.SettleInput{BindingID: tuple.ID, OpID: tuple.OpID, Expect: tuple, Evidence: evidence, NewState: "STARTING", NewPendingOperation: "start", KeepTail: true, Now: m.clock()})
	cancel()
	if err != nil {
		return fallback, err
	}
	return m.finishStartedTail(ctx, fallback, settled, ensureBootstrap)
}

func (m *Manager) finishStartedTail(ctx context.Context, fallback store.SessionRuntimeBinding, tuple store.BindingTuple, ensureBootstrap bool) (store.SessionRuntimeBinding, error) {
	binding, err := m.store.GetSessionRuntimeBinding(ctx, fallback.SessionID, fallback.EpochID)
	if err != nil {
		return fallback, err
	}
	fail := func(cause error) (store.SessionRuntimeBinding, error) {
		persistCtx, cancel := persistenceContext(ctx)
		defer cancel()
		if err := m.transition(persistCtx, binding.ID, binding.State, "UNKNOWN", binding.RuntimeID, m.clock()); err != nil {
			return binding, errors.Join(fmt.Errorf("%w: post-start verification: %w", ErrOutcomeUnknown, cause), fmt.Errorf("persist verification failure: %w", err))
		}
		return m.currentBindingWithError(persistCtx, binding, fmt.Errorf("%w: post-start verification: %w", ErrOutcomeUnknown, cause))
	}
	state, err := m.runtime.Observe(ctx, binding.VMID)
	if err != nil {
		return fail(err)
	}
	if state != RuntimeRunning {
		return fail(ErrRuntimeNotReady)
	}
	if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
		return fail(err)
	}
	session, err := m.store.GetSession(ctx, binding.SessionID)
	if err != nil {
		return fail(err)
	}
	volume, err := m.runtime.WorkspaceVolume(ctx, binding.VMID)
	if err != nil || volume == "" || volume != session.WorkspaceVolumeID {
		return fail(ErrReconciliationNeeded)
	}
	if m.config.Bootstrap != nil {
		if ensureBootstrap {
			err = m.config.Bootstrap.Ensure(ctx, binding)
		} else {
			err = m.config.Bootstrap.Reconcile(ctx, binding)
		}
		if err != nil {
			return fail(err)
		}
	}
	if err := m.verifyReadiness(ctx, binding); err != nil {
		return fail(err)
	}
	persistCtx, cancel := persistenceContext(ctx)
	_, err = m.store.FinishBindingTail(persistCtx, tuple, "READY", m.clock())
	cancel()
	if err != nil {
		return binding, err
	}
	persistCtx, cancel = persistenceContext(ctx)
	defer cancel()
	return m.store.GetSessionRuntimeBinding(persistCtx, binding.SessionID, binding.EpochID)
}

func (m *Manager) issueReplacement(ctx context.Context, tuple store.ReplacementTuple, request MutationRequest) (store.ReplacementTuple, store.Evidence, error) {
	if err := ctx.Err(); err != nil {
		return store.ReplacementTuple{}, store.Evidence{}, err
	}
	if tuple.OpID != "" {
		return tuple, store.Evidence{}, fmt.Errorf("%s replacement issuance is already open; refusing another send: %w", tuple.OpID, ErrReconciliationNeeded)
	}
	request.VMID = tuple.TargetVMID
	newPhase := tuple.Phase
	if tuple.Phase == store.ReplacementTargetReserved {
		newPhase = store.ReplacementCloneRequested
	}
	if tuple.Phase == store.ReplacementDestroyRequested {
		request.VMID = tuple.VMID
	}
	openCtx, cancel := persistenceContext(ctx)
	opened, err := m.store.OpenReplacementIssuance(openCtx, store.OpenReplacementIssuanceInput{
		Expect: tuple, NewPhase: newPhase, Kind: request.Kind, TargetVMID: request.VMID, Now: m.clock(),
	})
	cancel()
	if err != nil {
		return store.ReplacementTuple{}, store.Evidence{}, err
	}
	return m.submitReplacement(ctx, opened, request)
}

func (m *Manager) submitReplacement(ctx context.Context, opened store.ReplacementTuple, request MutationRequest) (store.ReplacementTuple, store.Evidence, error) {
	request.VMID = opened.OpTargetVMID
	submission, submitErr := m.mutations.SubmitMutation(ctx, request)
	if submitErr != nil {
		return opened, store.Evidence{}, fmt.Errorf("%w: submit replacement %s: %v", ErrOutcomeUnknown, request.Kind, submitErr)
	}
	switch submission.Kind {
	case MutationSynchronousSucceeded, MutationSynchronousRejected:
		outcome := "succeeded"
		if submission.Kind == MutationSynchronousRejected {
			outcome = "rejected"
		}
		return opened, store.Evidence{Kind: "S0", Outcome: outcome}, nil
	case MutationTaskAccepted:
		if !validMutationUPID(submission.UPID, submission.Node) {
			return opened, store.Evidence{}, fmt.Errorf("%w: replacement %s returned malformed task acceptance", ErrOutcomeUnknown, request.Kind)
		}
		persistCtx, cancel := persistenceContext(ctx)
		updated, err := m.store.RecordReplacementTaskUPID(persistCtx, opened.RuntimeBindingID, opened.TargetGeneration, opened.OpID, submission.UPID, m.clock())
		cancel()
		if err != nil {
			return opened, store.Evidence{}, fmt.Errorf("%w: persist replacement %s task UPID: %v", ErrOutcomeUnknown, request.Kind, err)
		}
		evidence, err := m.observeIssuanceTask(ctx, updated.SessionID, updated.EpochID, updated.OpID, updated.TaskUPID, updated.OpKind, updated.OpTargetVMID)
		if err != nil {
			return updated, store.Evidence{}, fmt.Errorf("%w: observe replacement %s task: %w", ErrOutcomeUnknown, request.Kind, err)
		}
		return updated, evidence, nil
	default:
		return opened, store.Evidence{}, fmt.Errorf("%w: replacement %s returned unrecognized submission result", ErrOutcomeUnknown, request.Kind)
	}
}
