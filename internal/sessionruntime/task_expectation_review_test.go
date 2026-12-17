package sessionruntime

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestTaskContractCloneUsesDurableSourceTemplate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "task-contract.sqlite")
	runtime := &fakeRuntime{available: true}
	_, manager := setupManagerAt(t, path, runtime)
	runtime.onMutationSubmit = func(request MutationRequest) (MutationSubmission, error) {
		if request.Kind == "config" {
			return MutationSubmission{Kind: MutationSynchronousSucceeded}, nil
		}
		// Asynchronous steps complete through their recorded task, never
		// through a synchronous claim.
		return taskAcceptanceSubmission(request), nil
	}
	got, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if err != nil || got.State != "READY" {
		t.Fatalf("real clone task failed: state=%s err=%v", got.State, err)
	}
	fixture, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	var source, target int
	var taskID string
	if err := fixture.QueryRow(`SELECT source_vmid,target_vmid,task_id FROM session_task_expectations WHERE kind='clone'`).Scan(&source, &target, &taskID); err != nil || source != 3900 || target != 4000 || taskID != "3900" {
		t.Fatalf("clone expectation not durable: source=%d target=%d task=%s err=%v", source, target, taskID, err)
	}
}

func TestTaskContractCloneRecoveryUsesRecordedExpectation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	runtime.onMutationSubmit = func(request MutationRequest) (MutationSubmission, error) {
		return MutationSubmission{Kind: MutationTaskAccepted, UPID: "UPID:pve-node:001:002:003:vzclone:3900:root@pam!unit:", Node: "pve-node"}, nil
	}
	runtime.onMutationObserve = func(string) (MutationTaskObservation, error) { return MutationTaskObservation{}, ErrOutcomeUnknown }
	if _, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	runtime.onMutationObserve = nil
	manager.config.TemplateVMID = 3902
	before := len(runtime.mutationCalls)
	if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatalf("recovery guessed current template: %v", err)
	}
	tuple, err := db.ReadBindingTuple(ctx, "binding-a")
	if err != nil || tuple.OpID != "" || tuple.PendingOperation != "create" {
		t.Fatalf("clone recovery=%+v %v", tuple, err)
	}
	if len(runtime.mutationCalls) != before {
		t.Fatal("recovery replayed mutation")
	}
}
