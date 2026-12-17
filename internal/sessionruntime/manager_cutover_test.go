package sessionruntime

import (
	"context"
	"errors"
	"fmt"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"strings"
	"testing"
)

type tailCheckingBootstrapDriver struct {
	managerBootstrapDriver
	t  *testing.T
	db *store.Store
}

func TestMutationCutoverDestroyRetainsTailUntilDiscardedVolumeIsGone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	session, err := db.GetSession(ctx, "session-a")
	if err != nil {
		t.Fatal(err)
	}
	runtime.onMutationSubmit = func(request MutationRequest) (MutationSubmission, error) {
		if request.Kind != "destroy" {
			t.Fatalf("unexpected mutation: %s", request.Kind)
		}
		delete(runtime.guests, request.VMID)
		return taskAcceptanceSubmission(request), nil
	}
	runtime.onWorkspaceExists = func() { runtime.workspaceVolumeID = session.WorkspaceVolumeID }
	if err := manager.Delete(ctx, "session-a", "epoch-a", true); !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatalf("retained volume was accepted as discarded: %v", err)
	}
	tuple, err := db.ReadBindingTuple(ctx, "binding-a")
	if err != nil || tuple.State != "UNKNOWN" || tuple.PendingOperation != "delete" || tuple.TailOpID == "" || tuple.OpID != "" {
		t.Fatalf("destroy tail lost: %+v %v", tuple, err)
	}
	retained, err := db.GetSession(ctx, "session-a")
	if err != nil || retained.WorkspaceVolumeID != session.WorkspaceVolumeID {
		t.Fatalf("workspace record lost: %+v %v", retained, err)
	}
	runtime.workspaceMissing = true
	if got, err := manager.Reconcile(ctx, "session-a", "epoch-a"); err != nil || got.State != "DELETED" {
		t.Fatalf("discard tail recovery: %+v %v", got, err)
	}
}

func TestMutationCutoverCloneRecoveryClaimsOnlyNeverSentConfig(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	_, manager := setupManager(t, runtime)
	runtime.onMutationObserve = func(upid string) (MutationTaskObservation, error) {
		return MutationTaskObservation{}, ErrOutcomeUnknown
	}
	request := CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}
	if _, err := manager.Create(ctx, request); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	runtime.onMutationObserve = nil
	before := len(runtime.mutationCalls)
	if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	if len(runtime.mutationCalls) != before {
		t.Fatal("recovery sent config")
	}
	got, err := manager.Create(ctx, request)
	if err != nil || got.State != "READY" || runtime.cloneCalls != 1 || runtime.startCalls != 1 {
		t.Fatalf("explicit continuation=%+v %v", got, err)
	}
}

func TestMutationCutoverPersistsTaskBeforePollAndCancelledReceipt(t *testing.T) {
	t.Parallel()
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancelled=%t", cancelled), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			runtime := &fakeRuntime{available: true}
			db, manager := setupManager(t, runtime)
			runtime.onMutationSubmit = func(request MutationRequest) (MutationSubmission, error) {
				if request.Kind == "config" {
					return MutationSubmission{Kind: MutationSynchronousSucceeded}, nil
				}
				tuple, err := db.ReadBindingTuple(context.Background(), "binding-a")
				if err != nil {
					return MutationSubmission{}, err
				}
				// A real PVE clone task is issued against the source template, so
				// its task ID is the template VMID, not the destination.
				taskID := "4000"
				if request.Kind == "clone" {
					taskID = fmt.Sprint(request.Clone.TemplateVMID)
				}
				upid := fmt.Sprintf("UPID:pve-node:%s:002:003:%s:%s:root@pam!unit:", tuple.OpID, issuanceTaskType(request.Kind), taskID)
				if cancelled {
					cancel()
				}
				return MutationSubmission{Kind: MutationTaskAccepted, UPID: upid, Node: "pve-node"}, nil
			}
			runtime.onMutationObserve = func(upid string) (MutationTaskObservation, error) {
				tuple, err := db.ReadBindingTuple(context.Background(), "binding-a")
				if err != nil {
					return MutationTaskObservation{}, err
				}
				if tuple.TaskUPID != upid || tuple.OpID == "" {
					t.Errorf("polled before durable receipt: %+v upid=%s", tuple, upid)
				}
				if cancelled {
					return MutationTaskObservation{}, ctx.Err()
				}
				return completeTestTaskObservation(upid), nil
			}
			got, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
			if cancelled {
				tuple, _ := db.ReadBindingTuple(context.Background(), "binding-a")
				if !errors.Is(err, ErrOutcomeUnknown) || tuple.TaskUPID == "" || tuple.OpKind != "clone" || tuple.OpID == "" || len(runtime.mutationCalls) != 1 {
					t.Fatalf("cancelled receipt lost: %+v %v", tuple, err)
				}
			} else if err != nil || got.State != "READY" {
				t.Fatalf("create=%+v %v", got, err)
			}
		})
	}
}

func TestMutationCutoverRejectedStopDoesNotReportSuccess(t *testing.T) {
	t.Parallel()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	runtime.onMutationSubmit = func(request MutationRequest) (MutationSubmission, error) {
		return MutationSubmission{Kind: MutationSynchronousRejected}, nil
	}
	if err := manager.Stop(context.Background(), "session-a", "epoch-a"); err == nil {
		t.Fatal("rejected stop reported success")
	}
	tuple, _ := db.ReadBindingTuple(context.Background(), "binding-a")
	if tuple.State != "READY" || tuple.PendingOperation != "" || tuple.OpID != "" {
		t.Fatalf("rejected stop not closed correctly: %+v", tuple)
	}
}

func TestMutationCutoverRecordedMoveContinuesWithNeverSentAttach(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	runtime.workspaceKey = "unused0"
	runtime.onMutationObserve = func(upid string) (MutationTaskObservation, error) {
		if strings.Contains(upid, ":move_volume:") {
			return MutationTaskObservation{}, ErrOutcomeUnknown
		}
		return completeTestTaskObservation(upid), nil
	}
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	tuple, err := db.ReadReplacementTuple(ctx, "binding-a", "gen-2")
	if err != nil || tuple.OpKind != "move" || tuple.TaskUPID == "" {
		t.Fatalf("missing durable move: %+v %v", tuple, err)
	}
	runtime.onMutationObserve = nil
	before := len(runtime.mutationCalls)
	if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	if len(runtime.mutationCalls) != before {
		t.Fatal("recovery sent next mutation")
	}
	got, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
	if err != nil || got.State != "READY" || runtime.moveCalls != 1 || runtime.attachCalls != 1 || runtime.deleteCalls != 1 {
		t.Fatalf("continuation=%+v %v move/attach/delete=%d/%d/%d", got, err, runtime.moveCalls, runtime.attachCalls, runtime.deleteCalls)
	}
}

func (d *tailCheckingBootstrapDriver) Apply(ctx context.Context, b store.SessionRuntimeBinding, stage store.SessionBootstrapStage) (store.SessionBootstrapEvidence, error) {
	tuple, err := d.db.ReadBindingTuple(context.Background(), b.ID)
	if err != nil || tuple.OpID != "" || tuple.TailOpID == "" || tuple.PendingOperation != "start" {
		d.t.Errorf("bootstrap ran before successful start settlement: %+v %v", tuple, err)
	}
	return d.managerBootstrapDriver.Apply(ctx, b, stage)
}

func TestMutationCutoverBootstrapHasSettledStartTail(t *testing.T) {
	t.Parallel()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	driver := &tailCheckingBootstrapDriver{managerBootstrapDriver: managerBootstrapDriver{observeReady: true}, t: t, db: db}
	coordinator, err := NewBootstrapCoordinator(db, driver)
	if err != nil {
		t.Fatal(err)
	}
	manager.config.Bootstrap = coordinator
	runtime.onStartCall = func() {} // caller later inspects tail through bootstrap completion.
	got, err := manager.Create(context.Background(), CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if err != nil || got.State != "READY" {
		t.Fatalf("Create=%+v %v", got, err)
	}
	tuple, err := db.ReadBindingTuple(context.Background(), got.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tuple.OpID != "" || tuple.TailOpID != "" {
		t.Fatalf("completed row retains issuance/tail: %+v", tuple)
	}
}

func TestMutationCutoverReplacementConfigCannotBeSentAgain(t *testing.T) {
	t.Parallel()
	runtime := &fakeRuntime{available: true}
	_, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	configSends := 0
	runtime.onMutationSubmit = func(request MutationRequest) (MutationSubmission, error) {
		if request.Kind == "config" {
			configSends++
			return MutationSubmission{}, ErrOutcomeUnknown
		}
		return taskAcceptanceSubmission(request), nil
	}
	if _, err := manager.Replace(context.Background(), "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	before := len(runtime.mutationCalls)
	if _, err := manager.Replace(context.Background(), "session-a", "epoch-a", "gen-2"); err == nil {
		t.Fatal("ambiguous config retry accepted")
	}
	if configSends != 1 || len(runtime.mutationCalls) != before {
		t.Fatalf("replayed config: sends=%d before=%d after=%d", configSends, before, len(runtime.mutationCalls))
	}
}

func TestMutationCutoverConfigGateFailureRetainsOpenConfig(t *testing.T) {
	t.Parallel()
	runtime := &fakeRuntime{available: true, isolatedErr: errors.New("network is live")}
	db, manager := setupManager(t, runtime)
	_, err := manager.Create(context.Background(), CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if err == nil {
		t.Fatal("unsafe config accepted")
	}
	tuple, err := db.ReadBindingTuple(context.Background(), "binding-a")
	if err != nil {
		t.Fatal(err)
	}
	// The definite config receipt is settled while start stays unsent.
	if tuple.OpID != "" {
		t.Fatalf("config issuance still open: %+v", tuple)
	}
	if _, err := db.SuccessfulBindingConfigOp(context.Background(), tuple); err != nil {
		t.Fatalf("config S0 receipt lost: %v", err)
	}
	for _, request := range runtime.mutationCalls {
		if request.Kind == "start" {
			t.Fatal("started without C2 checks")
		}
	}
	if !errors.Is(manager.Stop(context.Background(), "session-a", "epoch-a"), store.ErrSessionRuntimeBindingConflict) {
		t.Fatal("stop admitted over config")
	}
	// Once the gate recovers, explicit continuation re-verifies and opens
	// the never-sent start without resending config.
	runtime.isolatedErr = nil
	created, err := manager.Create(context.Background(), CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if err != nil || created.State != "READY" {
		t.Fatalf("continuation = %+v, %v; want READY", created, err)
	}
}
