package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

var (
	ErrCompletionCustodyUnavailable = errors.New("independent result custody is required")
	ErrCompletionInput              = errors.New("completion input is invalid")
	ErrCompletionResultMissing      = errors.New("worker result has no commit SHA")
	ErrCompletionReleasePending     = errors.New("completion is durable but capacity release is pending")
	ErrCompletionNotReady           = errors.New("worker execution is not complete")
	ErrWorkerFailed                 = errors.New("worker execution failed")
	ErrWorkerCancelled              = errors.New("worker execution was cancelled")
	ErrObservationUnavailable       = errors.New("worker observation is unavailable")
	// ErrWorkerNeverStarted reports an attempt whose worker was released
	// before any execution was admitted; it is recorded EXECUTION_FAILED.
	ErrWorkerNeverStarted = errors.New("worker was released before any execution")
)

type ResultCollector interface {
	CollectResult(context.Context, string) (k3s.Result, error)
}

type executionCanceller interface {
	Cancel(context.Context, string) error
}

type ResultObserver interface {
	Observe(context.Context, string) (k3s.Job, error)
}

// attemptReconciler settles an unresolved execution operation by observing
// its own effect.
type attemptReconciler interface {
	Reconcile(context.Context, string) (k3s.Job, error)
}

type CompletionInput struct {
	TaskID            string
	AttemptID         string
	Branch            string
	ValidationCommand []string
}

type CustodiedResults interface {
	VerifyResultCustody(context.Context, string, string, string, []string, string) error
	RecordCustodiedCompletion(context.Context, string, string, string, []string, string) (store.CompletionRecord, error)
}
type ResultConsumer struct {
	requireCustody bool
	store          *store.Store
	results        ResultCollector
	capacity       Capacity
	observer       ResultObserver
}

// NewResultConsumer requires independently verified local Git objects in every
// completion and recovery path. It is the production constructor.
func NewResultConsumer(database *store.Store, results ResultCollector, capacity Capacity) *ResultConsumer {
	c := NewLegacyResultConsumer(database, results, capacity)
	c.requireCustody = true
	return c
}

// NewLegacyResultConsumer preserves archived metadata-only unit seams. It must
// not be wired into a production Controller.
func NewLegacyResultConsumer(database *store.Store, results ResultCollector, capacity Capacity) *ResultConsumer {
	consumer := &ResultConsumer{store: database, results: results, capacity: capacity}
	if observer, ok := results.(ResultObserver); ok {
		consumer.observer = observer
	}
	return consumer
}

// ObserveAndComplete is the background-observer boundary. A worker keeps its
// HTTP result endpoint alive after the initial turn, so a complete result can
// legitimately become available while the Kubernetes Job is still Running.
// In that case the durable result protocol and commit SHA, rather than the Job
// phase alone, authorize Complete.
func (c *ResultConsumer) ObserveAndComplete(ctx context.Context, input CompletionInput) (k3s.Job, store.CompletionRecord, error) {
	if c == nil || c.observer == nil || input.AttemptID == "" {
		return k3s.Job{}, store.CompletionRecord{}, ErrObservationUnavailable
	}
	job, err := c.observer.Observe(ctx, input.AttemptID)
	if err != nil {
		return k3s.Job{}, store.CompletionRecord{}, err
	}
	switch job.State {
	case k3s.JobPending:
		return job, store.CompletionRecord{}, ErrCompletionNotReady
	case k3s.JobRunning:
		completion, err := c.Complete(ctx, input)
		if errors.Is(err, ErrCompletionResultMissing) || errors.Is(err, k3s.ErrWorkerNotReady) {
			return job, store.CompletionRecord{}, ErrCompletionNotReady
		}
		return job, completion, err
	case k3s.JobFailed:
		return job, store.CompletionRecord{}, ErrWorkerFailed
	case k3s.JobCancelled:
		return job, store.CompletionRecord{}, ErrWorkerCancelled
	case k3s.JobSucceeded:
		completion, err := c.Complete(ctx, input)
		return job, completion, err
	default:
		return job, store.CompletionRecord{}, k3s.ErrUnknown
	}
}

// ObserveAndCompleteStored reconstructs completion input after a controller
// restart. It deliberately refuses to guess the branch or validation command.
func (c *ResultConsumer) ObserveAndCompleteStored(ctx context.Context, taskID, attemptID string) (k3s.Job, store.CompletionRecord, error) {
	if c == nil || c.store == nil || taskID == "" || attemptID == "" {
		return k3s.Job{}, store.CompletionRecord{}, ErrObservationUnavailable
	}
	spec, err := c.store.GetAttemptExecutionSpec(ctx, taskID, attemptID)
	if err != nil {
		return k3s.Job{}, store.CompletionRecord{}, err
	}
	input := CompletionInput{TaskID: taskID, AttemptID: attemptID, Branch: spec.Branch, ValidationCommand: spec.ValidationCommand}
	completion, completionErr := c.loadExistingCompletion(ctx, input, "completion-"+attemptID, strings.Join(spec.ValidationCommand, " "))
	if completionErr == nil {
		if err := c.store.FinalizeAttemptSuccess(ctx, input.TaskID, input.AttemptID); err != nil {
			return k3s.Job{}, completion, fmt.Errorf("finalize task and attempt state: %w", err)
		}
		if err := c.releaseCompletedAttempt(ctx, input); err != nil {
			return k3s.Job{}, completion, err
		}
		return k3s.Job{ID: attemptID, AttemptID: attemptID, State: k3s.JobSucceeded}, completion, nil
	}
	if !errors.Is(completionErr, store.ErrValidationResultNotFound) {
		return k3s.Job{}, store.CompletionRecord{}, completionErr
	}
	if handled, err := c.settleReleasedWithoutExecution(ctx, input); handled {
		return k3s.Job{}, store.CompletionRecord{}, err
	}
	return c.ObserveAndComplete(ctx, input)
}

// settleReleasedWithoutExecution finishes an attempt whose release began
// with no completion, no cancellation record and no execution ever pinned:
// the release after a definitely refused Job create. Observing a Job is
// meaningless there and is refused while the release holds the admission, so
// the observer resumes the release from its own durable progress (a step
// whose outcome is UNKNOWN stays refused until read back; nothing completed
// is repeated), settles the admission from the durable DONE record when only
// that last write was lost, and then records the terminal outcome from the
// ledger's proof. A release interrupted between its admission and its first
// step has progress NONE/PENDING. Each step records its intent before it
// submits anything, so no step was submitted; the release counts as begun only
// while its own RELEASE operation holds the execution handle, which excludes
// every other operation. A release still running elsewhere is not doubled: the
// first step is acquired by one conditional write. It reports handled=false,
// leaving the ordinary path untouched, whenever that evidence is absent.
func (c *ResultConsumer) settleReleasedWithoutExecution(ctx context.Context, input CompletionInput) (bool, error) {
	progress, err := c.store.GetReleaseProgress(ctx, input.TaskID, input.AttemptID)
	if errors.Is(err, store.ErrReleaseProgressNotFound) {
		return false, nil
	}
	if err != nil {
		return true, fmt.Errorf("load release progress: %w", err)
	}
	if progress.Step == store.ReleaseStepNone {
		if progress.State != store.ReleaseStatePending {
			return false, nil
		}
		handle, err := c.store.GetExecutionHandle(ctx, input.AttemptID)
		if errors.Is(err, store.ErrExecutionHandleNotFound) {
			return false, nil
		}
		if err != nil {
			return true, fmt.Errorf("load execution handle: %w", err)
		}
		if handle.TaskID != input.TaskID || !handle.Unresolved() || handle.OperationKind != store.ExecutionOperationRelease || handle.OperationID == "" {
			return false, nil
		}
	}
	in, err := c.store.GetExecutionInput(ctx, input.TaskID, input.AttemptID)
	if err != nil || in.CancelRequested || in.Revision != 0 || in.JobID != "" || in.Binding.JobUID != "" || in.PodName != "" || in.SealID != "" || in.Sealed != nil {
		return false, nil
	}
	if _, err := c.store.GetExecutionMaintenance(ctx, input.TaskID, input.AttemptID); !errors.Is(err, store.ErrExecutionProtocolNotFound) {
		// A cancellation or failure record owns this attempt's cleanup.
		return false, nil
	}
	claim, err := c.store.GetCapacityClaim(ctx, input.TaskID, input.AttemptID)
	switch {
	case err == nil:
		kubeNode, identityErr := capacity.DynamicHostname(claim.VMID, claim.Generation)
		if identityErr != nil {
			return true, fmt.Errorf("derive worker identity for unstarted release: %w", identityErr)
		}
		if err := c.capacity.Release(ctx, Claim{ID: claim.ID, VMID: claim.VMID, TaskID: claim.TaskID, AttemptID: claim.AttemptID, Generation: claim.Generation, KubeNode: kubeNode}); err != nil {
			return true, fmt.Errorf("%w: resume unstarted release: %v", ErrCompletionReleasePending, err)
		}
	case errors.Is(err, store.ErrCapacityClaimNotFound):
		if progress.Step != store.ReleaseStepDone || progress.State != store.ReleaseStateCompleted {
			return true, fmt.Errorf("%w: unstarted release has no claim and no completed record", ErrCompletionReleasePending)
		}
		handle, err := c.store.GetExecutionHandle(ctx, input.AttemptID)
		if err != nil {
			return true, fmt.Errorf("load execution handle: %w", err)
		}
		if handle.State != store.ExecutionHandleReleased {
			// Only the final admission settlement was lost: settle it from
			// the completed-release record, without any platform call.
			if err := c.store.EndExecutionRelease(ctx, input.TaskID, input.AttemptID); err != nil {
				return true, fmt.Errorf("%w: settle unstarted release admission: %v", ErrCompletionReleasePending, err)
			}
		}
	default:
		return true, fmt.Errorf("load capacity claim: %w", err)
	}
	if err := c.store.FailReleasedUnstartedAttempt(ctx, input.TaskID, input.AttemptID); err != nil {
		return true, fmt.Errorf("record unstarted attempt outcome: %w", err)
	}
	return true, fmt.Errorf("attempt %s: %w", input.AttemptID, ErrWorkerNeverStarted)
}

// releaseCompletedAttempt resumes only the cleanup half of a durable
// completion. It must not observe or recollect the worker result: the worker
// Job may already have been removed while release was in an UNKNOWN state.
func (c *ResultConsumer) releaseCompletedAttempt(ctx context.Context, input CompletionInput) error {
	if c.requireCustody {
		ref, err := c.store.GetGitRef(ctx, input.TaskID, input.AttemptID)
		if err != nil {
			return err
		}
		v, ok := c.results.(CustodiedResults)
		if !ok {
			return ErrCompletionCustodyUnavailable
		}
		if err = v.VerifyResultCustody(ctx, input.TaskID, input.AttemptID, input.Branch, input.ValidationCommand, ref.CommitSHA); err != nil {
			return err
		}
	}

	if err := c.settleExecutionBeforeRelease(ctx, input); err != nil {
		return fmt.Errorf("%w: %v", ErrCompletionReleasePending, err)
	}
	claim, err := c.store.GetCapacityClaim(ctx, input.TaskID, input.AttemptID)
	if errors.Is(err, store.ErrCapacityClaimNotFound) {
		handle, handleErr := c.store.GetExecutionHandle(ctx, input.AttemptID)
		progress, progressErr := c.store.GetReleaseProgress(ctx, input.TaskID, input.AttemptID)
		if handleErr == nil && handle.TaskID == input.TaskID && handle.State == store.ExecutionHandleReleased &&
			progressErr == nil && progress.Step == store.ReleaseStepDone && progress.State == store.ReleaseStateCompleted {
			return nil
		}
		// The release reached DONE and deleted its claim, but its admission
		// was not settled yet: settle it from the completed-release record.
		if handleErr == nil && handle.TaskID == input.TaskID && handle.OperationKind == store.ExecutionOperationRelease && handle.OperationID != "" &&
			progressErr == nil && progress.Step == store.ReleaseStepDone && progress.State == store.ReleaseStateCompleted {
			if err := c.store.EndExecutionRelease(ctx, input.TaskID, input.AttemptID); err != nil {
				return fmt.Errorf("%w: settle completed release admission: %v", ErrCompletionReleasePending, err)
			}
			return nil
		}
		return fmt.Errorf("%w: completed release evidence missing", ErrCompletionReleasePending)
	}
	if err != nil {
		return fmt.Errorf("load capacity claim for completed release: %w", err)
	}
	kubeNode, err := capacity.DynamicHostname(claim.VMID, claim.Generation)
	if err != nil {
		return fmt.Errorf("derive worker identity for completed release: %w", err)
	}
	if err := c.capacity.Release(ctx, Claim{ID: claim.ID, VMID: claim.VMID, TaskID: claim.TaskID, AttemptID: claim.AttemptID, Generation: claim.Generation, KubeNode: kubeNode}); err != nil {
		return fmt.Errorf("%w: %v", ErrCompletionReleasePending, err)
	}
	return nil
}

// settleExecutionBeforeRelease observes the effect of an unresolved execution
// operation (a CANCEL whose DELETE reply was lost) before capacity release may
// run. Release's DRAIN deletes the same Job: it must not be the thing that
// repeats the unresolved deletion. Nothing is recollected or resubmitted here;
// an operation whose effect is not observed keeps the release pending.
func (c *ResultConsumer) settleExecutionBeforeRelease(ctx context.Context, input CompletionInput) error {
	handle, err := c.store.GetExecutionHandle(ctx, input.AttemptID)
	if errors.Is(err, store.ErrExecutionHandleNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load execution handle: %w", err)
	}
	if !handle.Unresolved() || handle.OperationKind == store.ExecutionOperationRelease {
		// A release holds the admission: it is the thing being resumed.
		return nil
	}
	reconciler, ok := c.results.(attemptReconciler)
	if !ok {
		return k3s.ErrUnknownUnresolved
	}
	if _, err := reconciler.Reconcile(ctx, input.AttemptID); err != nil {
		return err
	}
	settled, err := c.store.GetExecutionHandle(ctx, input.AttemptID)
	if err != nil {
		return fmt.Errorf("reload execution handle: %w", err)
	}
	if settled.Unresolved() {
		return k3s.ErrUnknownUnresolved
	}
	return nil
}

// Complete collects one durable worker result, atomically records validation
// and the local git ref, then attempts capacity release. A release failure is
// returned after durable completion so reconciliation can retry cleanup without
// rerunning the worker or commit.
func (c *ResultConsumer) Complete(ctx context.Context, input CompletionInput) (store.CompletionRecord, error) {
	if c == nil || c.store == nil || c.results == nil || c.capacity == nil || input.TaskID == "" || input.AttemptID == "" || input.Branch == "" || len(input.ValidationCommand) == 0 {
		return store.CompletionRecord{}, ErrCompletionInput
	}
	for _, part := range input.ValidationCommand {
		if strings.TrimSpace(part) == "" {
			return store.CompletionRecord{}, ErrCompletionInput
		}
	}
	if c.requireCustody {
		if _, ok := c.results.(CustodiedResults); !ok {
			return store.CompletionRecord{}, ErrCompletionCustodyUnavailable
		}
	}
	command := strings.Join(input.ValidationCommand, " ")
	completionID := "completion-" + input.AttemptID

	completion, err := c.loadExistingCompletion(ctx, input, completionID, command)
	if errors.Is(err, store.ErrValidationResultConflict) || errors.Is(err, store.ErrGitRefNotFound) {
		return store.CompletionRecord{}, fmt.Errorf("load completion: %w", err)
	}
	if err != nil && !errors.Is(err, store.ErrValidationResultNotFound) {
		return store.CompletionRecord{}, err
	}
	if err == nil {
		if err := c.store.FinalizeAttemptSuccess(ctx, input.TaskID, input.AttemptID); err != nil {
			return completion, fmt.Errorf("finalize task and attempt state: %w", err)
		}
		return completion, c.releaseCompletedAttempt(ctx, input)
	}
	claim, err := c.store.GetCapacityClaim(ctx, input.TaskID, input.AttemptID)
	if err != nil {
		return store.CompletionRecord{}, fmt.Errorf("load capacity claim: %w", err)
	}
	// No durable completion exists yet; collect only while the handle permits it.
	handle, err := c.store.GetExecutionHandle(ctx, input.AttemptID)
	if err != nil {
		return store.CompletionRecord{}, fmt.Errorf("load execution handle: %w", err)
	}
	if handle.State == store.ExecutionHandleReleased {
		return store.CompletionRecord{}, store.ErrExecutionReleased
	}
	if handle.State == string(k3s.HandleUnknown) {
		return store.CompletionRecord{}, k3s.ErrUnknownUnresolved
	}
	result, err := c.results.CollectResult(ctx, handle.ExternalID)
	if errors.Is(err, controllercustody.ErrResultInvalid) {
		// A deterministic custody verdict on the sealed bytes (never a read
		// failure or timeout): record the attempt's terminal failure once. The
		// maintenance path stops the worker and releases capacity exactly once;
		// nothing is collected or downloaded again.
		if _, qerr := c.store.QueueInvalidResult(ctx, input.TaskID, input.AttemptID); qerr != nil {
			return store.CompletionRecord{}, fmt.Errorf("record %s outcome: %v: %w", store.ResultInvalidReason, qerr, err)
		}
		return store.CompletionRecord{}, fmt.Errorf("%w: %s: %w", ErrWorkerFailed, store.ResultInvalidReason, err)
	}
	if err != nil {
		return store.CompletionRecord{}, err
	}
	if result.CommitSHA == "" {
		return store.CompletionRecord{}, ErrCompletionResultMissing
	}
	_ = c.store.AdvanceAttemptLifecycle(ctx, input.TaskID, input.AttemptID, domain.TaskValidating, "")
	if c.requireCustody {
		completion, err = c.results.(CustodiedResults).RecordCustodiedCompletion(ctx, input.TaskID, input.AttemptID, input.Branch, input.ValidationCommand, result.CommitSHA)
	} else {
		completion, err = c.store.RecordAttemptCompletion(ctx, store.CompletionRecord{ID: completionID, TaskID: input.TaskID, AttemptID: input.AttemptID, Command: command, ValidationState: "PASSED", Branch: input.Branch, CommitSHA: result.CommitSHA})
	}
	if err != nil {
		return store.CompletionRecord{}, fmt.Errorf("record completion: %w", err)
	}
	if c.requireCustody {
		if err := c.results.(CustodiedResults).VerifyResultCustody(ctx, input.TaskID, input.AttemptID, input.Branch, input.ValidationCommand, result.CommitSHA); err != nil {
			return completion, err
		}
	}
	_ = c.store.AdvanceAttemptLifecycle(ctx, input.TaskID, input.AttemptID, domain.TaskPublishing, "")
	// A release that already holds the admission has deleted (or is deleting)
	// the Job itself; the executor is refused for its lifetime and a second
	// cancellation is neither needed nor admissible.
	if canceller, ok := c.results.(executionCanceller); ok && handle.OperationKind != store.ExecutionOperationRelease && handle.State != store.ExecutionHandleReleased {
		if err := canceller.Cancel(ctx, handle.ExternalID); err != nil {
			return completion, fmt.Errorf("%w: cancel execution: %v", ErrCompletionReleasePending, err)
		}
	}
	if err := c.store.FinalizeAttemptSuccess(ctx, input.TaskID, input.AttemptID); err != nil {
		return completion, fmt.Errorf("finalize task and attempt state: %w", err)
	}
	kubeNode, identityErr := capacity.DynamicHostname(claim.VMID, claim.Generation)
	if identityErr != nil {
		return completion, fmt.Errorf("derive worker identity: %w", identityErr)
	}
	if err := c.capacity.Release(ctx, Claim{ID: claim.ID, VMID: claim.VMID, TaskID: claim.TaskID, AttemptID: claim.AttemptID, Generation: claim.Generation, KubeNode: kubeNode}); err != nil {
		return completion, fmt.Errorf("%w: %v", ErrCompletionReleasePending, err)
	}
	return completion, nil
}

func (c *ResultConsumer) loadExistingCompletion(ctx context.Context, input CompletionInput, id, command string) (store.CompletionRecord, error) {
	validation, err := c.store.GetValidationResult(ctx, id)
	if errors.Is(err, store.ErrValidationResultNotFound) {
		return store.CompletionRecord{}, err
	}
	if err != nil {
		return store.CompletionRecord{}, err
	}
	ref, err := c.store.GetGitRef(ctx, input.TaskID, input.AttemptID)
	if err != nil {
		return store.CompletionRecord{}, err
	}
	if validation.AttemptID != input.AttemptID || validation.Command != command || validation.State != "PASSED" {
		return store.CompletionRecord{}, store.ErrCompletionConflict
	}
	if c.requireCustody {
		verifier, ok := c.results.(CustodiedResults)
		if !ok {
			return store.CompletionRecord{}, ErrCompletionCustodyUnavailable
		}
		if err := verifier.VerifyResultCustody(ctx, input.TaskID, input.AttemptID, input.Branch, input.ValidationCommand, ref.CommitSHA); err != nil {
			return store.CompletionRecord{}, err
		}
	}
	return store.CompletionRecord{ID: id, TaskID: input.TaskID, AttemptID: input.AttemptID, Command: command, ValidationState: validation.State, Branch: ref.Branch, CommitSHA: ref.CommitSHA}, nil
}
