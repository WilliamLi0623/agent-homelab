package sessionruntime

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

var ErrTaskIdentityMismatch = fmt.Errorf("task identity does not match the issuance: %w", ErrOutcomeUnknown)

func issuanceTaskType(kind string) string {
	// Known PVE task types only. A PUT with an unknown asynchronous worker
	// type remains unresolved; never guess how to correlate its task record.
	return map[string]string{"clone": "vzclone", "start": "vzstart", "stop": "vzstop", "destroy": "vzdestroy", "move": "move_volume"}[kind]
}

func taskObservationEvidence(upid string, expected store.TaskExpectation, observation MutationTaskObservation) (store.Evidence, error) {
	if observation.UPID != upid {
		return store.Evidence{}, ErrTaskIdentityMismatch
	}
	if !observation.Complete {
		return store.Evidence{}, ErrOutcomeUnknown
	}
	evidence, err := store.TaskEvidence(expected, upid, observation.Node, observation.TaskType, observation.TaskID, observation.TaskPrincipal, observation.Status, observation.ExitStatus)
	if errors.Is(err, store.ErrTaskExpectationMismatch) {
		return store.Evidence{}, ErrTaskIdentityMismatch
	}
	if err != nil {
		return store.Evidence{}, ErrOutcomeUnknown
	}
	return evidence, nil
}

func (m *Manager) observeIssuanceTask(ctx context.Context, sessionID, epochID, opID, upid, kind string, vmid int) (store.Evidence, error) {
	expected, err := m.store.ReadTaskExpectation(ctx, opID)
	if err != nil {
		return store.Evidence{}, fmt.Errorf("%w: persisted task expectation unavailable", ErrOutcomeUnknown)
	}
	if expected.SessionID != sessionID || expected.EpochID != epochID || (kind != "destroy" && expected.TargetVMID != vmid) || (kind == "destroy" && expected.SourceVMID != vmid) {
		return store.Evidence{}, ErrTaskIdentityMismatch
	}
	observation, err := m.mutations.ObserveMutationTask(ctx, upid)
	if err == nil {
		var evidence store.Evidence
		evidence, err = taskObservationEvidence(upid, expected, observation)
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

func (m *Manager) prepareBinding(ctx context.Context, tuple store.BindingTuple, request MutationRequest) (PreparedMutation, error) {
	request.VMID = tuple.VMID
	request.SessionID, request.EpochID, request.Generation = tuple.SessionID, tuple.EpochID, tuple.Generation
	return m.mutations.PrepareMutation(ctx, request)
}

func (m *Manager) prepareReplacement(ctx context.Context, tuple store.ReplacementTuple, request MutationRequest) (PreparedMutation, error) {
	request.VMID = tuple.TargetVMID
	if request.Kind == "destroy" {
		request.VMID = tuple.VMID
	}
	request.SessionID, request.EpochID, request.Generation = tuple.SessionID, tuple.EpochID, tuple.TargetGeneration
	return m.mutations.PrepareMutation(ctx, request)
}

func (m *Manager) submitPrepared(ctx context.Context, opID string, plan PreparedMutation) (MutationSubmission, error) {
	expected, err := m.store.ReadTaskExpectation(ctx, opID)
	if err != nil || expected != plan.Expectation {
		return MutationSubmission{}, ErrTaskIdentityMismatch
	}
	return m.mutations.SubmitPreparedMutation(ctx, plan)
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
	plan, err := m.prepareBinding(ctx, tuple, request)
	if err != nil {
		return tuple, store.Evidence{}, err
	}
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
		Kind: request.Kind, TaskExpectation: &plan.Expectation, Now: m.clock(),
	})
	cancel()
	if err != nil {
		return store.BindingTuple{}, store.Evidence{}, err
	}
	return m.submitBinding(ctx, opened, plan)
}

func (m *Manager) submitBinding(ctx context.Context, opened store.BindingTuple, plan PreparedMutation) (store.BindingTuple, store.Evidence, error) {
	request := plan.Request
	submission, submitErr := m.submitPrepared(ctx, opened.OpID, plan)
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
		// The task was accepted and its UPID durably recorded: reading back
		// the persisted expectation and polling the recorded task must not
		// be defeated by an expired operation context.
		observeCtx, cancel := persistenceContext(ctx)
		evidence, err := m.observeIssuanceTask(observeCtx, updated.SessionID, updated.EpochID, updated.OpID, updated.TaskUPID, updated.OpKind, updated.OpVMID)
		cancel()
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

func (m *Manager) handoffBinding(ctx context.Context, tuple store.BindingTuple, evidence store.Evidence, state, pending string, request MutationRequest, nextPending string, keepTail bool) (store.BindingTuple, PreparedMutation, error) {
	plan, err := m.prepareBinding(ctx, tuple, request)
	if err != nil {
		return tuple, plan, err
	}
	persistCtx, cancel := persistenceContext(ctx)
	defer cancel()
	opened, err := m.store.HandoffBindingIssuance(persistCtx, store.HandoffInput{
		Settle: store.SettleInput{BindingID: tuple.ID, OpID: tuple.OpID, Expect: tuple, Evidence: evidence, NewState: state, NewPendingOperation: pending, KeepTail: keepTail, Now: m.clock()},
		Next:   store.OpenIssuanceInput{BindingID: tuple.ID, NewState: state, NewPendingOperation: nextPending, Kind: request.Kind, TaskExpectation: &plan.Expectation, Now: m.clock()},
	})
	return opened, plan, err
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

func (m *Manager) handoffReplacement(ctx context.Context, tuple store.ReplacementTuple, evidence store.Evidence, nextPhase string, request MutationRequest, volume string) (store.ReplacementTuple, PreparedMutation, error) {
	plan, err := m.prepareReplacement(ctx, tuple, request)
	if err != nil {
		// The predecessor already succeeded: persist its exact receipt with
		// the same settlement the handoff would have written, so the
		// successor stays provably unsent and explicitly continuable.
		// The predecessor is never resubmitted from this path.
		if _, settleErr := m.settleReplacement(ctx, tuple, evidence, nextPhase, volume, false); settleErr != nil {
			return tuple, plan, fmt.Errorf("successor preparation failed and predecessor receipt could not persist: %v: %w", settleErr, err)
		}
		return tuple, plan, fmt.Errorf("successor never sent; predecessor success persisted for explicit continuation: %w", err)
	}
	persistCtx, cancel := persistenceContext(ctx)
	defer cancel()
	opened, err := m.store.HandoffReplacementIssuance(persistCtx, store.HandoffReplacementInput{
		Settle: store.SettleReplacementInput{Expect: tuple, OpID: tuple.OpID, Evidence: evidence, NewPhase: nextPhase, TargetWorkspaceVolumeID: volume, Now: m.clock()},
		Next:   store.OpenReplacementIssuanceInput{NewPhase: nextPhase, Kind: request.Kind, TaskExpectation: &plan.Expectation, Now: m.clock()},
	})
	return opened, plan, err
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
	plan, err := m.prepareReplacement(ctx, tuple, request)
	if err != nil {
		return tuple, store.Evidence{}, err
	}
	openCtx, cancel := persistenceContext(ctx)
	opened, err := m.store.OpenReplacementIssuance(openCtx, store.OpenReplacementIssuanceInput{
		Expect: tuple, NewPhase: newPhase, Kind: request.Kind, TargetVMID: request.VMID, TaskExpectation: &plan.Expectation, Now: m.clock(),
	})
	cancel()
	if err != nil {
		return store.ReplacementTuple{}, store.Evidence{}, err
	}
	return m.submitReplacement(ctx, opened, plan)
}

func (m *Manager) submitReplacement(ctx context.Context, opened store.ReplacementTuple, plan PreparedMutation) (store.ReplacementTuple, store.Evidence, error) {
	request := plan.Request
	submission, submitErr := m.submitPrepared(ctx, opened.OpID, plan)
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
		observeCtx, cancel := persistenceContext(ctx)
		evidence, err := m.observeIssuanceTask(observeCtx, updated.SessionID, updated.EpochID, updated.OpID, updated.TaskUPID, updated.OpKind, updated.OpTargetVMID)
		cancel()
		if err != nil {
			return updated, store.Evidence{}, fmt.Errorf("%w: observe replacement %s task: %w", ErrOutcomeUnknown, request.Kind, err)
		}
		return updated, evidence, nil
	default:
		return opened, store.Evidence{}, fmt.Errorf("%w: replacement %s returned unrecognized submission result", ErrOutcomeUnknown, request.Kind)
	}
}
