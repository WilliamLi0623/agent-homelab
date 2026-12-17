package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type legacyReleaseEffects struct {
	p18Runtime
	messages int
}

func (r *legacyReleaseEffects) SendMessage(context.Context, string, string, string, string) error {
	r.messages++
	return nil
}

func TestLegacyCompletedReleaseFencesExecutionAfterRestart(t *testing.T) {
	t.Parallel()
	for _, hadJob := range []bool{false, true} {
		for _, hadClaim := range []bool{false, true} {
			name := "missing-handle"
			if hadJob {
				name = "resolved-handle"
			}
			if hadClaim {
				name += "/claim-present"
			} else {
				name += "/claim-absent"
			}
			t.Run(name, func(t *testing.T) {
				db, path, task, attempt := p18Fixture(t)
				ctx := context.Background()
				ops := &adapterReleaseOps{}
				adapter := NewCapacityAdapterWithConfig(db, capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops})
				claim, err := adapter.Create(ctx, ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID})
				if err != nil {
					t.Fatal(err)
				}
				if hadJob {
					if _, _, err := db.RecordExecutionHandle(ctx, task.ID, attempt.ID, "k3s", "legacy-job", string(k3s.HandleRunning)); err != nil {
						t.Fatal(err)
					}
				}
				seedLegacyCompletedRelease(t, db, claim)
				if !hadClaim {
					if err := db.DeleteCapacityClaimIfState(ctx, task.ID, attempt.ID, claim.VMID, store.CapacityClaimed); err != nil {
						t.Fatal(err)
					}
				}
				for i := 0; i < 2; i++ {
					err := adapter.Release(ctx, claim)
					if !hadClaim && err != nil {
						t.Fatal(err)
					}
					// A claim next to a release that completed without an
					// admission cannot be attributed to it: it is kept for
					// reconciliation, never deleted by inference.
					if hadClaim && !errors.Is(err, ErrCapacityLedgerReconciliation) {
						t.Fatalf("unattributable claim next to a legacy completion: Release() = %v", err)
					}
				}
				if _, err := db.GetCapacityClaim(ctx, task.ID, attempt.ID); hadClaim != (err == nil) {
					t.Fatalf("claim present=%v after release, read=%v", hadClaim, err)
				}
				if len(ops.order) != 0 {
					t.Fatalf("completed release repeated platform steps: %v", ops.order)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				reopened, err := store.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				handle, handleErr := reopened.GetExecutionHandle(ctx, attempt.ID)
				runtime := &legacyReleaseEffects{}
				executor := k3s.New(runtime, reopened)
				var effectErr error
				if hadJob {
					effectErr = executor.SendMessageForAttempt(ctx, attempt.ID, "after release")
				} else {
					_, effectErr = executor.CreateJob(ctx, k3s.JobRequest{TaskID: task.ID, AttemptID: attempt.ID})
				}
				if handleErr != nil || handle.State != store.ExecutionHandleReleased || handle.Unresolved() || !errors.Is(effectErr, store.ErrExecutionReleased) || runtime.created != 0 || runtime.messages != 0 {
					t.Fatalf("completed release did not fence execution: handle=%+v read=%v effect=%v creates=%d messages=%d", handle, handleErr, effectErr, runtime.created, runtime.messages)
				}
			})
		}
	}
}

func seedLegacyCompletedRelease(t *testing.T, db *store.Store, claim Claim) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := db.EnsureReleaseProgress(ctx, store.ReleaseProgressRequest{TaskID: claim.TaskID, AttemptID: claim.AttemptID, VMID: claim.VMID, Generation: claim.Generation, KubeNode: claim.KubeNode}); err != nil {
		t.Fatal(err)
	}
	// Older versions could complete release without an execution admission.
	if err := db.UpdateReleaseProgress(ctx, claim.TaskID, claim.AttemptID, store.ReleaseStepDone, store.ReleaseStateCompleted, ""); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyCompletedProgressRefusesEffectsBeforeFenceRepair(t *testing.T) {
	t.Parallel()
	for _, hadJob := range []bool{false, true} {
		t.Run(map[bool]string{false: "create", true: "message"}[hadJob], func(t *testing.T) {
			db, path, task, attempt := p18Fixture(t)
			ctx := context.Background()
			if hadJob {
				if _, _, err := db.RecordExecutionHandle(ctx, task.ID, attempt.ID, "k3s", "legacy-job", string(k3s.HandleRunning)); err != nil {
					t.Fatal(err)
				}
			}
			seedLegacyCompletedRelease(t, db, Claim{TaskID: task.ID, AttemptID: attempt.ID, VMID: 3001, Generation: "legacy-generation", KubeNode: "legacy-node"})
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			runtime := &legacyReleaseEffects{}
			executor := k3s.New(runtime, reopened)
			if hadJob {
				if _, createErr := executor.CreateJob(ctx, k3s.JobRequest{TaskID: task.ID, AttemptID: attempt.ID}); !errors.Is(createErr, store.ErrExecutionReleased) {
					t.Fatalf("existing legacy handle bypassed completed progress: %v", createErr)
				}
				err = executor.SendMessageForAttempt(ctx, attempt.ID, "must not submit")
			} else {
				_, err = executor.CreateJob(ctx, k3s.JobRequest{TaskID: task.ID, AttemptID: attempt.ID})
			}
			if !errors.Is(err, store.ErrExecutionReleased) || runtime.created != 0 || runtime.messages != 0 {
				t.Fatalf("legacy completion admitted an effect: err=%v creates=%d messages=%d", err, runtime.created, runtime.messages)
			}
		})
	}
}

type releaseNamedOutcomeFailure struct{ *store.Store }

func (s releaseNamedOutcomeFailure) ResolveExecutionOperation(context.Context, string, string, string, string) error {
	return store.ErrExecutionReleased
}

func TestLegacyReleaseNamedPostSubmissionFailureRemainsUnknown(t *testing.T) {
	t.Parallel()
	db, _, task, attempt := p18Fixture(t)
	ctx := context.Background()
	if _, _, err := db.RecordExecutionHandle(ctx, task.ID, attempt.ID, "k3s", "legacy-job", string(k3s.HandleRunning)); err != nil {
		t.Fatal(err)
	}
	runtime := &legacyReleaseEffects{}
	err := k3s.New(runtime, releaseNamedOutcomeFailure{db}).SendMessageForAttempt(ctx, attempt.ID, "submitted once")
	if runtime.messages != 1 || !errors.Is(err, store.ErrContinuationDeliveryUnknown) || errors.Is(err, store.ErrExecutionReleased) {
		t.Fatalf("post-submission failure misclassified: messages=%d err=%v", runtime.messages, err)
	}
	handle, readErr := db.GetExecutionHandle(ctx, attempt.ID)
	if readErr != nil || !handle.Unresolved() || handle.OperationKind != store.ExecutionOperationMessage {
		t.Fatalf("lost post-submission fence: %+v, %v", handle, readErr)
	}
}

func TestLegacyCompletedReleasePreservesUnresolvedExecution(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"pending-message", "legacy-unknown"} {
		t.Run(state, func(t *testing.T) {
			db, _, task, attempt := p18Fixture(t)
			ctx := context.Background()
			ops := &adapterReleaseOps{}
			adapter := NewCapacityAdapterWithConfig(db, capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops})
			claim, err := adapter.Create(ctx, ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID})
			if err != nil {
				t.Fatal(err)
			}
			handleState := string(k3s.HandleRunning)
			if state == "legacy-unknown" {
				handleState = store.ExecutionHandleUnknown
			}
			if _, _, err := db.RecordExecutionHandle(ctx, task.ID, attempt.ID, "k3s", "legacy-job", handleState); err != nil {
				t.Fatal(err)
			}
			if state == "pending-message" {
				if _, err := db.BeginExecutionOperation(ctx, "legacy-job", store.ExecutionOperationMessage, handleState); err != nil {
					t.Fatal(err)
				}
			}
			before, err := db.GetExecutionHandle(ctx, attempt.ID)
			if err != nil {
				t.Fatal(err)
			}
			seedLegacyCompletedRelease(t, db, claim)
			if err := adapter.Release(ctx, claim); !errors.Is(err, store.ErrExecutionOperationInFlight) {
				t.Fatalf("unresolved execution was acknowledged as released: %v", err)
			}
			after, err := db.GetExecutionHandle(ctx, attempt.ID)
			if err != nil || after != before {
				t.Fatalf("unresolved identity changed: before=%+v after=%+v err=%v", before, after, err)
			}
			if _, err := db.GetCapacityClaim(ctx, task.ID, attempt.ID); err != nil || len(ops.order) != 0 {
				t.Fatalf("unresolved release lost its claim or submitted: claim=%v steps=%v", err, ops.order)
			}
		})
	}
}

func TestLegacyCompletedReleaseDoesNotFenceANewRetryAttempt(t *testing.T) {
	t.Parallel()
	db, path, task, attempt := p18Fixture(t)
	ctx := context.Background()
	seedLegacyCompletedRelease(t, db, Claim{TaskID: task.ID, AttemptID: attempt.ID, VMID: 3001, Generation: "legacy-generation", KubeNode: "legacy-node"})
	if err := db.EndExecutionRelease(ctx, task.ID, attempt.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CancelTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	// Supply the historical terminal attempt in this synthetic legacy fixture.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE task_attempts SET state='CANCELLED' WHERE id=?`, attempt.ID); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	_, next, err := db.RetryTask(ctx, task.ID)
	if err != nil || next.ID == attempt.ID {
		t.Fatalf("fresh retry: %+v, %v", next, err)
	}
	runtime := &legacyReleaseEffects{}
	executor := k3s.New(runtime, db)
	if _, err := executor.CreateJob(ctx, k3s.JobRequest{TaskID: task.ID, AttemptID: next.ID}); err != nil || runtime.created != 1 {
		t.Fatalf("old completion blocked a different attempt: creates=%d err=%v", runtime.created, err)
	}
	if _, err := executor.CreateJob(ctx, k3s.JobRequest{TaskID: task.ID, AttemptID: attempt.ID}); !errors.Is(err, store.ErrExecutionReleased) || runtime.created != 1 {
		t.Fatalf("retry reopened the old attempt: creates=%d err=%v", runtime.created, err)
	}
}

func TestLegacyCompletedReleaseAdmissionAcrossIndependentStores(t *testing.T) {
	t.Parallel()
	for _, hadJob := range []bool{false, true} {
		t.Run(map[bool]string{false: "create", true: "message"}[hadJob], func(t *testing.T) {
			db, path, task, attempt := p18Fixture(t)
			ctx := context.Background()
			if hadJob {
				if _, _, err := db.RecordExecutionHandle(ctx, task.ID, attempt.ID, "k3s", "legacy-job", string(k3s.HandleRunning)); err != nil {
					t.Fatal(err)
				}
			}
			seedLegacyCompletedRelease(t, db, Claim{TaskID: task.ID, AttemptID: attempt.ID, VMID: 3001, Generation: "legacy-generation", KubeNode: "legacy-node"})
			other, err := store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			start := make(chan struct{})
			settled := make(chan error, 1)
			go func() {
				<-start
				settled <- db.EndExecutionRelease(ctx, task.ID, attempt.ID)
			}()
			close(start)
			if hadJob {
				op, err := other.BeginExecutionOperation(ctx, "legacy-job", store.ExecutionOperationMessage, string(k3s.HandleRunning))
				if op != "" || !errors.Is(err, store.ErrExecutionReleased) {
					t.Fatalf("independent message admission: op=%q err=%v", op, err)
				}
			} else {
				handle, acquired, err := other.BeginExecutionCreate(ctx, task.ID, attempt.ID, "k3s", "new-job")
				if acquired || (err != nil && !errors.Is(err, store.ErrExecutionReleased)) || (err == nil && handle.State != store.ExecutionHandleReleased) {
					t.Fatalf("independent create admission: acquired=%v state=%s err=%v", acquired, handle.State, err)
				}
			}
			if err := <-settled; err != nil {
				t.Fatalf("terminal fence settlement: %v", err)
			}
		})
	}
}
