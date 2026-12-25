package sessionruntime

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func submittedKinds(runtime *fakeRuntime) map[string]int {
	counts := map[string]int{}
	for _, request := range runtime.mutationCalls {
		counts[request.Kind]++
	}
	return counts
}

// failCloneTasks makes every clone task end failed. PVE removes a partly
// created guest when its clone fails; leaveGuest models an incomplete cleanup.
func failCloneTasks(runtime *fakeRuntime, leaveGuest bool) {
	runtime.onMutationObserve = func(upid string) (MutationTaskObservation, error) {
		observation := completeTestTaskObservation(upid)
		if strings.Contains(upid, ":vzclone:") {
			observation.ExitStatus = "clone failed: storage is full"
			if !leaveGuest {
				delete(runtime.guests, 4001)
			}
		}
		return observation, nil
	}
}

func requireHeldReplacement(t *testing.T, db *store.Store, phase string) {
	t.Helper()
	ctx := context.Background()
	binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || binding.State != "UNKNOWN" || binding.PendingOperation != "replace" || binding.Generation != "gen-1" {
		t.Fatalf("binding = %+v, %v; want gen-1 held with its replacement pending", binding, err)
	}
	tuple, err := db.ReadReplacementTuple(ctx, "binding-a", "gen-2")
	if err != nil || tuple.OpID != "" || tuple.Phase != phase || tuple.State != "INTENT" {
		t.Fatalf("replacement = %+v, %v; want %s with no open issuance", tuple, err, phase)
	}
}

func requireReplaced(t *testing.T, manager *Manager, runtime *fakeRuntime, generation string, vmid int) {
	t.Helper()
	replaced, err := manager.Replace(context.Background(), "session-a", "epoch-a", generation)
	if err != nil || replaced.State != "READY" || replaced.Generation != generation || replaced.VMID != vmid || runtime.workspaceOwner != vmid {
		t.Fatalf("Replace(retry) = %+v, %v, workspace on %d; want READY %s on %d", replaced, err, runtime.workspaceOwner, generation, vmid)
	}
}

// A definite rejection of any step is settled, reported as an error and left
// retryable; the retry sends the rejected step again and nothing before it.
func TestReplaceRejectedStepIsReportedAndRetryable(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ kind, phase string }{
		{"clone", store.ReplacementCloneRequested},
		{"config", store.ReplacementCloneRequested},
		{"move", store.ReplacementMoveRequested},
		{"attach", store.ReplacementMoveRequested},
		{"destroy", store.ReplacementDestroyRequested},
	} {
		t.Run(test.kind, func(t *testing.T) {
			ctx := context.Background()
			runtime := &fakeRuntime{available: true}
			db, manager := setupManager(t, runtime)
			createReadyRuntime(t, manager)
			if test.kind == "attach" {
				if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
					t.Fatal(err)
				}
				runtime.workspaceKey = "unused0"
			}
			before := submittedKinds(runtime)
			runtime.rejectKind = test.kind
			// The second attempt is rejected again from the resumed phase.
			for attempt := 1; attempt <= 2; attempt++ {
				if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) || errors.Is(err, ErrOutcomeUnknown) {
					t.Fatalf("Replace(attempt %d) error = %v; want a definite reconciliation error", attempt, err)
				}
				requireHeldReplacement(t, db, test.phase)
			}
			runtime.rejectKind = ""
			requireReplaced(t, manager, runtime, "gen-2", 4001)
			after := submittedKinds(runtime)
			for _, kind := range []string{"clone", "config", "move", "attach", "destroy"} {
				want := 1
				if kind == "attach" && test.kind != "attach" {
					want = 0
				}
				if kind == test.kind {
					want = 3
				}
				if got := after[kind] - before[kind]; got != want {
					t.Errorf("%s sent %d times, want %d", kind, got, want)
				}
			}
		})
	}
}

// A config retry first proves that the guest on the reserved VMID belongs to
// this replacement: nothing is sent to, or recorded for, a foreign guest.
func TestReplaceConfigRetryRequiresTargetOwnership(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	before := submittedKinds(runtime)
	runtime.rejectKind = "config"
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatalf("Replace() error = %v; want reconciliation needed", err)
	}
	runtime.rejectKind = ""
	runtime.foreignVMID = 4001
	sent := len(runtime.mutationCalls)
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, errForeignGuest) {
		t.Errorf("Replace(foreign target) error = %v; want the ownership failure", err)
	}
	if got := runtime.mutationCalls[sent:]; len(got) != 0 {
		t.Fatalf("Replace(foreign target) sent %d mutations, first %s; want none", len(got), got[0].Kind)
	}
	// No config issuance was opened either, so a later retry can still send it.
	requireHeldReplacement(t, db, store.ReplacementCloneRequested)
	runtime.foreignVMID = 0
	requireReplaced(t, manager, runtime, "gen-2", 4001)
	after := submittedKinds(runtime)
	if clones, configs := after["clone"]-before["clone"], after["config"]-before["config"]; clones != 1 || configs != 2 {
		t.Fatalf("clone sent %d times and config %d; want 1 and 2", clones, configs)
	}
}

// A clone task that ended failed is a definite outcome, whether Replace or a
// later Reconcile reads it: the clone may be requested once more.
func TestReplaceRetriesCloneAfterItsTaskFailed(t *testing.T) {
	t.Parallel()
	for _, reconciled := range []bool{false, true} {
		name := "observed by Replace"
		if reconciled {
			name = "observed by Reconcile"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "sessions.sqlite")
			runtime := &fakeRuntime{available: true}
			db, manager := setupManagerAt(t, path, runtime)
			createReadyRuntime(t, manager)
			failCloneTasks(runtime, false)
			if reconciled {
				failed := runtime.onMutationObserve
				runtime.onMutationObserve = func(upid string) (MutationTaskObservation, error) {
					if strings.Contains(upid, ":vzclone:") {
						return MutationTaskObservation{}, errors.New("connection reset")
					}
					return failed(upid)
				}
				if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
					t.Fatalf("Replace() error = %v; want unknown outcome", err)
				}
				// Until the task is read back, the clone is not sent again.
				if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) || runtime.cloneCalls != 2 {
					t.Fatalf("Replace(unknown clone) error = %v, clones = %d; want refusal", err, runtime.cloneCalls)
				}
				// A clone without a settled outcome is not proof that it failed.
				tuple, err := db.ReadReplacementTuple(ctx, "binding-a", "gen-2")
				if err != nil {
					t.Fatal(err)
				}
				if unsuccessful, err := db.ReplacementKindUnsuccessful(ctx, tuple, "clone"); err != nil || unsuccessful {
					t.Fatalf("unsettled clone counted as unsuccessful: %t, %v", unsuccessful, err)
				}
				runtime.onMutationObserve = failed
				_ = db.Close()
				db, manager = reopenManager(t, path, runtime)
				if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); err != nil {
					t.Fatalf("Reconcile() error = %v", err)
				}
			} else if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) {
				t.Fatalf("Replace() error = %v; want reconciliation needed", err)
			}
			requireHeldReplacement(t, db, store.ReplacementCloneRequested)
			runtime.onMutationObserve = nil
			requireReplaced(t, manager, runtime, "gen-2", 4001)
			if runtime.cloneCalls != 3 {
				t.Fatalf("clone calls = %d; want create, failed and retried clone", runtime.cloneCalls)
			}
		})
	}
}

// A failed clone that left a guest behind is not cloned over or adopted; the
// retry works once the target VMID is proven free. An ambiguous retry holds.
func TestReplaceCloneRetryRequiresFreeTargetAndHoldsWhenAmbiguous(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	failCloneTasks(runtime, true)
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatalf("Replace() error = %v; want reconciliation needed", err)
	}
	requireHeldReplacement(t, db, store.ReplacementCloneRequested)
	runtime.onMutationObserve = nil
	sent := len(runtime.mutationCalls)
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) || len(runtime.mutationCalls) != sent {
		t.Fatalf("Replace(occupied target) error = %v, sends %d -> %d; want refusal without a send", err, sent, len(runtime.mutationCalls))
	}
	runtime.availableErr = errors.New("connection reset")
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); err == nil || len(runtime.mutationCalls) != sent {
		t.Fatalf("Replace(unproven target) error = %v; want refusal without a send", err)
	}
	runtime.availableErr = nil
	delete(runtime.guests, 4001)
	runtime.cloneErr = ErrOutcomeUnknown
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) || len(runtime.mutationCalls) != sent+1 {
		t.Fatalf("Replace(lost retry) error = %v; want one ambiguous send", err)
	}
	runtime.cloneErr = nil
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) || len(runtime.mutationCalls) != sent+1 {
		t.Fatalf("Replace(after lost retry) error = %v; want refusal without a send", err)
	}
}

// The destroy settlement and the cutover are separate transactions. A
// replacement that is COMPLETE but not cut over must be found again, also when
// an earlier replacement targeted the current generation.
func TestReplaceCutoverInterruptedAfterDestroySettlementResumes(t *testing.T) {
	t.Parallel()
	for _, recovery := range []string{"reconcile", "replace"} {
		for _, earlier := range []bool{false, true} {
			name := recovery
			if earlier {
				name += " after an earlier replacement"
			}
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				path := filepath.Join(t.TempDir(), "sessions.sqlite")
				runtime := &fakeRuntime{available: true}
				db, manager := setupManagerAt(t, path, runtime)
				createReadyRuntime(t, manager)
				target, vmid := "gen-2", 4001
				if earlier {
					requireReplaced(t, manager, runtime, "gen-2", 4001)
					target, vmid = "gen-3", 4000
				}
				fixture, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				defer fixture.Close()
				if _, err := fixture.Exec(`CREATE TRIGGER fail_cutover BEFORE INSERT ON session_runtime_binding_history BEGIN SELECT RAISE(ABORT, 'injected cutover failure'); END`); err != nil {
					t.Fatal(err)
				}
				if _, err := manager.Replace(ctx, "session-a", "epoch-a", target); err == nil {
					t.Fatal("Replace() succeeded without its cutover")
				}
				if tuple, err := db.ReadReplacementTuple(ctx, "binding-a", target); err != nil || tuple.State != "COMPLETE" {
					t.Fatalf("replacement = %+v, %v; want COMPLETE before the cutover", tuple, err)
				}
				if _, err := fixture.Exec(`DROP TRIGGER fail_cutover`); err != nil {
					t.Fatal(err)
				}
				_ = db.Close()
				_, manager = reopenManager(t, path, runtime)
				before := submittedKinds(runtime)
				if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-9"); !errors.Is(err, store.ErrSessionRuntimeBindingConflict) {
					t.Fatalf("Replace(other target) error = %v; want conflict", err)
				}
				if recovery == "reconcile" {
					binding, err := manager.Reconcile(ctx, "session-a", "epoch-a")
					if err != nil || binding.Generation != target || binding.VMID != vmid || binding.State != "CREATING" {
						t.Fatalf("Reconcile() = %+v, %v; want %s cut over to %d", binding, err, target, vmid)
					}
				}
				requireReplaced(t, manager, runtime, target, vmid)
				after := submittedKinds(runtime)
				for _, kind := range []string{"clone", "config", "move", "destroy"} {
					if after[kind] != before[kind] {
						t.Errorf("recovery sent %s again", kind)
					}
				}
			})
		}
	}
}
