//go:build linux

package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/sessionadmission"
)

func stopRevocationFixture(t *testing.T) (*Store, *sessionadmission.InstanceLock, LifecycleTuple) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stop-authority.sqlite")
	lock, err := sessionadmission.AcquireInstanceLock(path)
	if err != nil {
		t.Fatal(err)
	}
	s := openMigrated17Store(t, path)
	t.Cleanup(func() { _ = s.Close() })
	createFixture(t, s, "stop-owned", "READY", "epoch-stop-owned", "STARTING", "binding-stop-owned", "READY")
	tuple, err := s.ReadLifecycleTuple(context.Background(), "stop-owned")
	if err != nil {
		t.Fatal(err)
	}
	intent := recordLifecycleIntent(t, s, tuple, time.Now().UTC())
	ambiguous, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
		Expect: intent, Outcome: SessionEpochThreadStartAmbiguous, Now: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, lock, ambiguous.Tuple
}

func prepareSettledRevocationFixture(t *testing.T) (*Store, *sessionadmission.InstanceLock, LifecycleTuple) {
	t.Helper()
	s, lock, tuple := stopRevocationFixture(t)
	lease, err := lock.AdmissionRegistry().TryAcquire(tuple.Session.ID, tuple.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if err := s.PrepareSessionStopRevocation(context.Background(), lock, lease, tuple.Session.ID, tuple.Epoch.ID); err != nil {
		t.Fatal(err)
	}
	return s, lock, settleRevocationStopAndResume(t, s, tuple.Binding.ID)
}

func TestStopRevocationHistoricalOrLaterUnownedStopCannotAuthorizeE5(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"historical", "later", "reopened"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, lock, tuple := stopRevocationFixture(t)
			lease, err := lock.AdmissionRegistry().TryAcquire(tuple.Session.ID, tuple.Epoch.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Release()
			if mode != "historical" {
				if err := s.PrepareSessionStopRevocation(ctx, lock, lease, tuple.Session.ID, tuple.Epoch.ID); err != nil {
					t.Fatal(err)
				}
			}
			ready := settleRevocationStopAndResume(t, s, tuple.Binding.ID)
			if mode == "historical" {
				if err := s.PrepareSessionStopRevocation(ctx, lock, lease, tuple.Session.ID, tuple.Epoch.ID); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "later" {
				ready = settleRevocationStopAndResume(t, s, tuple.Binding.ID)
			}
			if mode == "reopened" {
				var path string
				if err := s.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
					t.Fatal(err)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				s, err = Open(path)
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
			}
			lease.Release()
			result, err := s.ReconcileSessionEpochThreadObservation(ctx, SessionEpochThreadObservationInput{Complete: true, Expect: ready, ExpectedCWD: "/workspace", Now: time.Now().UTC()})
			if err != nil || result.Changed || !result.Unfenced {
				t.Fatalf("%s adopted unowned Stop: %+v %v", mode, result, err)
			}
		})
	}
}

func TestStopRevocationE5RollbackPreservesPrivateReceipt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, ready := prepareSettledRevocationFixture(t)
	if _, err := s.db.Exec(`CREATE TRIGGER test_block_e5 BEFORE UPDATE OF state ON session_epochs WHEN OLD.state='UNKNOWN' AND NEW.state='STARTING' BEGIN SELECT RAISE(ABORT,'fixture E5 rollback'); END`); err != nil {
		t.Fatal(err)
	}
	in := SessionEpochThreadObservationInput{Complete: true, Expect: ready, ExpectedCWD: "/workspace", Now: time.Now().UTC()}
	if _, err := s.ReconcileSessionEpochThreadObservation(ctx, in); err == nil {
		t.Fatal("fixture did not reject E5")
	}
	after, err := s.ReadLifecycleTuple(ctx, ready.Session.ID)
	if err != nil || after != ready {
		t.Fatalf("failed E5 changed tuple: %+v %v", after, err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER test_block_e5`); err != nil {
		t.Fatal(err)
	}
	result, err := s.ReconcileSessionEpochThreadObservation(ctx, in)
	if err != nil || !result.Changed {
		t.Fatalf("rollback lost receipt: %+v %v", result, err)
	}
	s.stopRevocationsMu.Lock()
	defer s.stopRevocationsMu.Unlock()
	if len(s.stopRevocations) != 0 {
		t.Fatal("committed E5 retained receipt")
	}
}

func TestStopRevocationFailedFreshStopCannotAdoptOlderSuccessfulStop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, lock, tuple := stopRevocationFixture(t)
	_ = settleRevocationStopAndResume(t, s, tuple.Binding.ID)
	lease, err := lock.AdmissionRegistry().TryAcquire(tuple.Session.ID, tuple.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if err := s.PrepareSessionStopRevocation(ctx, lock, lease, tuple.Session.ID, tuple.Epoch.ID); err != nil {
		t.Fatal(err)
	}
	op := openLoginFenceStop(t, s, tuple.Binding.ID)
	upid := fmt.Sprintf("UPID:node:%X:1:1:stop:%d:root@pam:", op.Revision, op.VMID)
	op, err = s.RecordBindingTaskUPID(ctx, op.ID, op.OpID, upid, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SettleBindingIssuance(ctx, SettleInput{BindingID: op.ID, OpID: op.OpID, Expect: op, Evidence: Evidence{Kind: "S1", UPID: upid, Outcome: "failed"}, NewState: "READY", Now: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	ready, err := s.ReadLifecycleTuple(ctx, tuple.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ready.Binding.StoppedRevisionNull || ready.Binding.StoppedRevision <= ready.Epoch.ThreadStartBindingRevision {
		t.Fatal("fixture lacks misleading historical stop fence")
	}
	result, err := s.ReconcileSessionEpochThreadObservation(ctx, SessionEpochThreadObservationInput{Complete: true, Expect: ready, ExpectedCWD: "/workspace", Now: time.Now().UTC()})
	if err != nil || result.Changed || !result.Unfenced {
		t.Fatalf("failed Stop adopted historical fence: %+v %v", result, err)
	}
}

func TestStopRevocationE5BeforeResumeAndConsumedReceiptReplayRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, lock, tuple := stopRevocationFixture(t)
	lease, err := lock.AdmissionRegistry().TryAcquire(tuple.Session.ID, tuple.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if err := s.PrepareSessionStopRevocation(ctx, lock, lease, tuple.Session.ID, tuple.Epoch.ID); err != nil {
		t.Fatal(err)
	}
	tail := settleLoginFenceStop(t, s, openLoginFenceStop(t, s, tuple.Binding.ID))
	if _, err := s.FinishBindingTail(ctx, tail, "STOPPED", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	stopped, err := s.ReadLifecycleTuple(ctx, tuple.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.ReconcileSessionEpochThreadObservation(ctx, SessionEpochThreadObservationInput{Complete: true, Expect: stopped, ExpectedCWD: "/workspace", Now: time.Now().UTC()})
	if err != nil || result.Changed || !result.Unfenced {
		t.Fatalf("pre-Resume E5 accepted: %+v %v", result, err)
	}

	s2, _, ready := prepareSettledRevocationFixture(t)
	in := SessionEpochThreadObservationInput{Complete: true, Expect: ready, ExpectedCWD: "/workspace", Now: time.Now().UTC()}
	first, err := s2.ReconcileSessionEpochThreadObservation(ctx, in)
	if err != nil || !first.Changed {
		t.Fatalf("initial E5: %+v %v", first, err)
	}
	if _, err := s2.ReconcileSessionEpochThreadObservation(ctx, in); !errors.Is(err, ErrLifecycleConflict) {
		t.Fatalf("stale E5 replay: %v", err)
	}
	in.Expect = first.Tuple
	if _, err := s2.ReconcileSessionEpochThreadObservation(ctx, in); !errors.Is(err, ErrLifecycleConflict) {
		t.Fatalf("consumed receipt replay: %v", err)
	}
}

func TestStopRevocationConcurrentE5ConsumesExactlyOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, ready := prepareSettledRevocationFixture(t)
	in := SessionEpochThreadObservationInput{Complete: true, Expect: ready, ExpectedCWD: "/workspace", Now: time.Now().UTC()}
	start := make(chan struct{})
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			result, err := s.ReconcileSessionEpochThreadObservation(ctx, in)
			if err == nil && !result.Changed {
				err = fmt.Errorf("E5 did not change state")
			}
			results <- err
		}()
	}
	close(start)
	winners, conflicts := 0, 0
	for i := 0; i < 2; i++ {
		err := <-results
		if err == nil {
			winners++
		} else if errors.Is(err, ErrLifecycleConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if winners != 1 || conflicts != 1 {
		t.Fatalf("winners=%d conflicts=%d", winners, conflicts)
	}
}

func TestStopRevocationE4E5RaceCommitsExactlyOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, ready := prepareSettledRevocationFixture(t)
	inputs := []SessionEpochThreadObservationInput{
		{Complete: true, Expect: ready, ExpectedCWD: "/workspace", Now: time.Now().UTC()},
		{Complete: true, Expect: ready, ExpectedCWD: "/workspace", Now: time.Now().UTC(), Threads: []ObservedSessionThread{{ID: "thread-race", CWD: "/workspace", Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}}}},
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, input := range inputs {
		wg.Add(1)
		go func(in SessionEpochThreadObservationInput) {
			defer wg.Done()
			<-start
			result, err := s.ReconcileSessionEpochThreadObservation(ctx, in)
			if err == nil && !result.Changed {
				err = fmt.Errorf("winning observation did not change state")
			}
			results <- err
		}(input)
	}
	close(start)
	wg.Wait()
	close(results)
	winners, conflicts := 0, 0
	for err := range results {
		if err == nil {
			winners++
		} else if errors.Is(err, ErrLifecycleConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if winners != 1 || conflicts != 1 {
		t.Fatalf("winners=%d conflicts=%d", winners, conflicts)
	}
}

func settleRevocationStopAndResume(t *testing.T, s *Store, bindingID string, direct ...bool) LifecycleTuple {
	t.Helper()
	ctx := context.Background()
	stop := openLoginFenceStop(t, s, bindingID)
	stopUPID := fmt.Sprintf("UPID:node:%X:1:1:stop:%d:root@pam:", stop.Revision, stop.VMID)
	stop, err := s.RecordBindingTaskUPID(ctx, bindingID, stop.OpID, stopUPID, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	stopInput := SettleInput{BindingID: bindingID, OpID: stop.OpID, Expect: stop, Evidence: Evidence{Kind: "S1", UPID: stopUPID, Outcome: "succeeded"}, NewState: "UNKNOWN", NewPendingOperation: "stop", KeepTail: true, Now: time.Now().UTC()}
	if len(direct) > 0 && direct[0] {
		stopInput.NewState, stopInput.NewPendingOperation, stopInput.KeepTail = "STOPPED", "", false
	}
	tail, err := s.SettleBindingIssuance(ctx, stopInput)
	if err != nil {
		t.Fatal(err)
	}
	if stopInput.KeepTail {
		if _, err := s.FinishBindingTail(ctx, tail, "STOPPED", time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	stopped, err := s.ReadBindingTuple(ctx, bindingID)
	if err != nil {
		t.Fatal(err)
	}
	start, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: bindingID, Expect: stopped, Kind: "start", NewState: "STARTING", NewPendingOperation: "start", Now: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	upid := fmt.Sprintf("UPID:node:%X:1:1:start:%d:root@pam:", start.Revision, start.VMID)
	start, err = s.RecordBindingTaskUPID(ctx, bindingID, start.OpID, upid, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	tail, err = s.SettleBindingIssuance(ctx, SettleInput{BindingID: bindingID, OpID: start.OpID, Expect: start, Evidence: Evidence{Kind: "S1", UPID: upid, Outcome: "succeeded"}, NewState: "UNKNOWN", NewPendingOperation: "start", KeepTail: true, Now: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishBindingTail(ctx, tail, "READY", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	tuple, err := s.ReadLifecycleTuple(ctx, stopped.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	return tuple
}

func TestStopRevocationGenuineFreshSettledStopAuthorizesE5AfterResume(t *testing.T) {
	t.Parallel()
	for _, direct := range []bool{false, true} {
		t.Run(fmt.Sprintf("direct-%t", direct), func(t *testing.T) {
			ctx := context.Background()
			s, lock, tuple := stopRevocationFixture(t)
			lease, err := lock.AdmissionRegistry().TryAcquire(tuple.Session.ID, tuple.Epoch.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PrepareSessionStopRevocation(ctx, lock, lease, tuple.Session.ID, tuple.Epoch.ID); err != nil {
				t.Fatal(err)
			}
			ready := settleRevocationStopAndResume(t, s, tuple.Binding.ID, direct)
			lease.Release()
			result, err := s.ReconcileSessionEpochThreadObservation(ctx, SessionEpochThreadObservationInput{Complete: true, Expect: ready, ExpectedCWD: "/workspace", Now: time.Now().UTC()})
			if err != nil || !result.Changed || result.Tuple.Epoch.State != "STARTING" || !result.Tuple.Epoch.ThreadStartIntentAtNull {
				t.Fatalf("genuine settled stop did not authorize E5: %+v %v", result, err)
			}
		})
	}
}

func TestStopRevocationBindsGenuineLiveLeaseBeforeFirstWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, lock, tuple := stopRevocationFixture(t)
	lease, err := lock.AdmissionRegistry().TryAcquire(tuple.Session.ID, tuple.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if err := s.PrepareSessionStopRevocation(ctx, lock, lease, tuple.Session.ID, tuple.Epoch.ID); err != nil {
		t.Fatal(err)
	}
	op := openLoginFenceStop(t, s, tuple.Binding.ID)
	s.stopRevocationsMu.Lock()
	owned := s.stopRevocations[loginFenceKey{tuple.Session.ID, tuple.Epoch.ID}]
	valid := owned != nil && owned.opID == op.OpID && owned.tuple == tuple
	s.stopRevocationsMu.Unlock()
	if !valid {
		t.Fatal("Stop first write did not bind genuine pre-write ownership")
	}
}

func TestStopRevocationRejectsForeignCopiedStaleWrongKeyAndDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, lock, tuple := stopRevocationFixture(t)
	lease, err := lock.AdmissionRegistry().TryAcquire(tuple.Session.ID, tuple.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	copied := *lease
	foreign, err := sessionadmission.NewRegistry().TryAcquire(tuple.Session.ID, tuple.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Release()
	wrongKey, err := lock.AdmissionRegistry().TryAcquire("other-session", tuple.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer wrongKey.Release()
	for _, invalid := range []*sessionadmission.Lease{foreign, &copied, wrongKey} {
		if err := s.PrepareSessionStopRevocation(ctx, lock, invalid, tuple.Session.ID, tuple.Epoch.ID); !errors.Is(err, sessionadmission.ErrRevocationInvalid) {
			t.Fatalf("invalid lease accepted: %v", err)
		}
	}
	lease.Release()
	if err := s.PrepareSessionStopRevocation(ctx, lock, lease, tuple.Session.ID, tuple.Epoch.ID); !errors.Is(err, sessionadmission.ErrRevocationInvalid) {
		t.Fatalf("stale lease accepted: %v", err)
	}
	otherLock, err := sessionadmission.AcquireInstanceLock(filepath.Join(t.TempDir(), "other.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	otherLease, err := otherLock.AdmissionRegistry().TryAcquire(tuple.Session.ID, tuple.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer otherLease.Release()
	if err := s.PrepareSessionStopRevocation(ctx, otherLock, otherLease, tuple.Session.ID, tuple.Epoch.ID); !errors.Is(err, sessionadmission.ErrRevocationInvalid) {
		t.Fatalf("wrong database authority accepted: %v", err)
	}
	after, err := s.ReadLifecycleTuple(ctx, tuple.Session.ID)
	if err != nil || after != tuple {
		t.Fatalf("invalid authority changed rows: %+v %v", after, err)
	}
}

func TestStopRevocationDoesNotBindLeaseReleasedBeforeFirstWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, lock, tuple := stopRevocationFixture(t)
	lease, err := lock.AdmissionRegistry().TryAcquire(tuple.Session.ID, tuple.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PrepareSessionStopRevocation(ctx, lock, lease, tuple.Session.ID, tuple.Epoch.ID); err != nil {
		t.Fatal(err)
	}
	lease.Release()
	_ = openLoginFenceStop(t, s, tuple.Binding.ID)
	s.stopRevocationsMu.Lock()
	defer s.stopRevocationsMu.Unlock()
	if owned := s.stopRevocations[loginFenceKey{tuple.Session.ID, tuple.Epoch.ID}]; owned == nil || owned.opID != "" {
		t.Fatal("released lease authorized Stop first write")
	}
}
