package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func openLoginFenceStop(t *testing.T, s *Store, bindingID string) BindingTuple {
	t.Helper()
	ctx := context.Background()
	binding, err := s.ReadBindingTuple(ctx, bindingID)
	if err != nil {
		t.Fatal(err)
	}
	op, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: binding.ID, Expect: binding, Kind: "stop", NewState: "STOPPING", NewPendingOperation: "stop", TaskExpectation: fixtureStopExpectation(t, s, binding), Now: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	return op
}

func settleLoginFenceStop(t *testing.T, s *Store, op BindingTuple) BindingTuple {
	t.Helper()
	ctx := context.Background()
	upid, evidence := fixtureStopEvidence(t, s, op)
	op, err := s.RecordBindingTaskUPID(ctx, op.ID, op.OpID, upid, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	tail, err := s.SettleBindingIssuance(ctx, SettleInput{BindingID: op.ID, OpID: op.OpID, Expect: op, Evidence: evidence, NewState: "UNKNOWN", NewPendingOperation: "stop", KeepTail: true, Now: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	return tail
}

func TestFencedStopRequiresSenderReapedBeforeFirstWrite(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"before", "direct", "after", "never", "copied"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, tuple := lifecycleEpochFixture(t, "login-stop-"+mode)
			owned, err := s.BeginOwnedSessionLogin(ctx, tuple.Session.ID, tuple.Epoch.ID)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "before" || mode == "direct" {
				owned.ConfirmSenderReaped()
			}
			if mode == "copied" {
				copied := *owned
				copied.ConfirmSenderReaped()
			}
			op := openLoginFenceStop(t, s, tuple.Binding.ID)
			if mode == "after" {
				owned.ConfirmSenderReaped()
			}
			if mode == "direct" {
				upid, evidence := fixtureStopEvidence(t, s, op)
				op, err = s.RecordBindingTaskUPID(ctx, op.ID, op.OpID, upid, time.Now().UTC())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.SettleBindingIssuance(ctx, SettleInput{BindingID: op.ID, OpID: op.OpID, Expect: op, Evidence: evidence, NewState: "STOPPED", NewPendingOperation: "", Now: time.Now().UTC()}); err != nil {
					t.Fatal(err)
				}
			} else {
				tail := settleLoginFenceStop(t, s, op)
				if _, err := s.FinishBindingTail(ctx, tail, "STOPPED", time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
			}
			after, err := s.ReadLifecycleTuple(ctx, tuple.Session.ID)
			if err != nil || after.Epoch.LoginFenceGenerationNull != (mode == "before" || mode == "direct") {
				t.Fatalf("mode %s cleared=%v err=%v", mode, after.Epoch.LoginFenceGenerationNull, err)
			}
		})
	}
}

func TestFencedStopClearanceAndStopTailRollBackTogether(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, tuple := lifecycleEpochFixture(t, "login-clearance-rollback")
	owned, err := s.BeginOwnedSessionLogin(ctx, tuple.Session.ID, tuple.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	owned.ConfirmSenderReaped()
	tail := settleLoginFenceStop(t, s, openLoginFenceStop(t, s, tuple.Binding.ID))
	if _, err := s.db.Exec(`CREATE TRIGGER test_block_fenced_clearance BEFORE INSERT ON session_login_fence_clearances WHEN NEW.reason='fenced_stop' BEGIN SELECT RAISE(ABORT,'test clearance failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishBindingTail(ctx, tail, "STOPPED", time.Now().UTC()); err == nil {
		t.Fatal("clearance rejection did not roll back Stop tail")
	}
	unchanged, err := s.ReadBindingTuple(ctx, tail.ID)
	if err != nil || unchanged != tail {
		t.Fatalf("failed clearance consumed tail: %+v %v", unchanged, err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER test_block_fenced_clearance`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishBindingTail(ctx, tail, "STOPPED", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM session_login_fence_clearances WHERE epoch_id=? AND reason='fenced_stop'`, tuple.Epoch.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("clearances=%d %v", count, err)
	}
}

func TestFencedStopOwnershipIsNotRecoveredAfterRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, tuple := lifecycleEpochFixture(t, "login-stop-restart")
	owned, err := s.BeginOwnedSessionLogin(ctx, tuple.Session.ID, tuple.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	owned.ConfirmSenderReaped()
	var path string
	if err := s.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	op := openLoginFenceStop(t, restarted, tuple.Binding.ID)
	tail := settleLoginFenceStop(t, restarted, op)
	if _, err := restarted.FinishBindingTail(ctx, tail, "STOPPED", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	after, err := restarted.ReadLifecycleTuple(ctx, tuple.Session.ID)
	if err != nil || after.Epoch.LoginFenceGenerationNull {
		t.Fatalf("restart reconstructed sender death: %+v %v", after, err)
	}
}

func TestReplacementRejectsPinnedEpochAtomically(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStoppedReplacementStore(t, filepath.Join(t.TempDir(), "pinned.sqlite"))
	defer s.Close()
	if _, err := s.db.Exec(`UPDATE session_epochs SET provider_thread_id='thread-pinned',revision=revision+1 WHERE id='epoch-1'`); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginSessionRuntimeReplacement(ctx, replacementIntent("gen-1", "gen-2")); !errors.Is(err, ErrSessionRuntimeBindingConflict) {
		t.Fatalf("pinned epoch replacement=%v", err)
	}
	binding, err := s.GetSessionRuntimeBinding(ctx, "session-1", "epoch-1")
	if err != nil || binding.State != "STOPPED" || binding.PendingOperation != "" {
		t.Fatalf("rejected replacement changed binding: %+v %v", binding, err)
	}
	if _, err := s.GetPendingSessionRuntimeReplacement(ctx, "binding-1"); !errors.Is(err, ErrSessionRuntimeReplacementNotFound) {
		t.Fatalf("rejected replacement left intent: %v", err)
	}
}

func TestSessionLoginFenceSurvivesRestartWithoutCapability(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, tuple := lifecycleEpochFixture(t, "login-restart")
	api, ok := any(s).(loginFenceAPI)
	if !ok {
		t.Fatal("missing login fence API")
	}
	if _, err := api.BeginSessionLogin(ctx, tuple.Session.ID, tuple.Epoch.ID); err != nil {
		t.Fatal(err)
	}
	var path string
	if err := s.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if err := restarted.GuardSessionAccountAccess(ctx, tuple.Session.ID, tuple.Epoch.ID); !errors.Is(err, ErrSessionLoginFenced) {
		t.Fatalf("restart account guard=%v", err)
	}
	if err := restarted.GuardSessionThreadAccess(ctx, tuple.Session.ID, tuple.Epoch.ID); !errors.Is(err, ErrSessionLoginFenced) {
		t.Fatalf("restart thread guard=%v", err)
	}
	if _, err := restarted.BeginSessionLogin(ctx, tuple.Session.ID, tuple.Epoch.ID); !errors.Is(err, ErrSessionLoginFenced) {
		t.Fatalf("restart login guard=%v", err)
	}
}

type loginFenceAPI interface {
	BeginSessionLogin(context.Context, string, string) (func(context.Context) error, error)
	GuardSessionAccountAccess(context.Context, string, string) error
}

func TestSessionLoginOldClearanceCannotConsumeNewFence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, tuple := lifecycleEpochFixture(t, "login-clearance-replay")
	oldClear, err := s.BeginSessionLogin(ctx, tuple.Session.ID, tuple.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := oldClear(ctx); err != nil {
		t.Fatal(err)
	}
	newClear, err := s.BeginSessionLogin(ctx, tuple.Session.ID, tuple.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.ReadLifecycleTuple(ctx, tuple.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := oldClear(ctx); !errors.Is(err, ErrLifecycleConflict) {
		t.Fatalf("old clearance consumed successor fence: %v", err)
	}
	after, err := s.ReadLifecycleTuple(ctx, tuple.Session.ID)
	if err != nil || after != before {
		t.Fatalf("old clearance changed successor: %+v %v", after, err)
	}
	if err := newClear(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestSessionLoginCopiedOwnerCannotClearFence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, tuple := lifecycleEpochFixture(t, "login-owner-copy")
	owned, err := s.BeginOwnedSessionLogin(ctx, tuple.Session.ID, tuple.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	copied := *owned
	if err := copied.ClearCleanEnd(ctx); !errors.Is(err, ErrLifecycleConflict) {
		t.Fatalf("copied owner cleared fence: %v", err)
	}
	if err := owned.ClearCleanEnd(ctx); err != nil {
		t.Fatal(err)
	}
	s.loginOwnersMu.Lock()
	defer s.loginOwnersMu.Unlock()
	if len(s.loginOwners) != 0 {
		t.Fatal("committed clearance retained private owner")
	}
}

func TestSessionLoginClearanceRollbackRetainsOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, tuple := lifecycleEpochFixture(t, "login-owner-rollback")
	owned, err := s.BeginOwnedSessionLogin(ctx, tuple.Session.ID, tuple.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER test_block_clean_clearance BEFORE INSERT ON session_login_fence_clearances WHEN NEW.reason='clean_end' BEGIN SELECT RAISE(ABORT,'fixture rollback'); END`); err != nil {
		t.Fatal(err)
	}
	before, err := s.ReadLifecycleTuple(ctx, tuple.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := owned.ClearCleanEnd(ctx); err == nil {
		t.Fatal("fixture did not reject clearance")
	}
	after, err := s.ReadLifecycleTuple(ctx, tuple.Session.ID)
	if err != nil || before != after {
		t.Fatalf("rollback changed fence: %+v %v", after, err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER test_block_clean_clearance`); err != nil {
		t.Fatal(err)
	}
	if err := owned.ClearCleanEnd(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestSessionLoginFenceRequiresExactOwnedClearance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, before := lifecycleEpochFixture(t, "login-fence")
	api, ok := any(s).(loginFenceAPI)
	if !ok {
		t.Fatal("store has no durable login admission API")
	}
	clear, err := api.BeginSessionLogin(ctx, before.Session.ID, before.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	after, err := s.ReadLifecycleTuple(ctx, before.Session.ID)
	if err != nil || after.Epoch.LoginFenceGenerationNull || after.Epoch.LoginFenceGeneration != before.Binding.Generation || after.Epoch.LoginFenceVMID != before.Binding.VMID || after.Epoch.LoginFenceBindingRevision != before.Binding.Revision {
		t.Fatalf("fence tuple=%+v %v", after, err)
	}
	if err := api.GuardSessionAccountAccess(ctx, before.Session.ID, before.Epoch.ID); err == nil {
		t.Fatal("fenced account read admitted")
	}
	if _, err := api.BeginSessionLogin(ctx, before.Session.ID, before.Epoch.ID); err == nil {
		t.Fatal("second login admitted")
	}
	if err := clear(ctx); err != nil {
		t.Fatal(err)
	}
	if err := clear(ctx); err == nil {
		t.Fatal("clearance consumed twice")
	}
	if err := api.GuardSessionAccountAccess(ctx, before.Session.ID, before.Epoch.ID); err != nil {
		t.Fatal(err)
	}
}

func TestSessionLoginRefusesPinnedEpochBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, before := lifecycleEpochFixture(t, "login-pinned")
	api, ok := any(s).(loginFenceAPI)
	if !ok {
		t.Fatal("store has no durable login admission API")
	}
	if _, err := s.db.Exec(`UPDATE session_epochs SET thread_start_intent_at='2026-10-07T00:00:00Z',revision=revision+1 WHERE id=?`, before.Epoch.ID); err != nil {
		t.Fatal(err)
	}
	before, _ = s.ReadLifecycleTuple(ctx, before.Session.ID)
	if _, err := api.BeginSessionLogin(ctx, before.Session.ID, before.Epoch.ID); err == nil {
		t.Fatal("pinned identity admitted login")
	}
	after, _ := s.ReadLifecycleTuple(ctx, before.Session.ID)
	if after != before {
		t.Fatal("rejected login changed tuple")
	}
}

func TestSessionLoginClearanceRollsBackOnQuarantine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, tuple := lifecycleEpochFixture(t, "login-quarantine")
	clear, err := s.BeginSessionLogin(ctx, tuple.Session.ID, tuple.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE sessions SET foreign_write=1,revision=revision+1 WHERE id=?`, tuple.Session.ID); err != nil {
		t.Fatal(err)
	}
	before, _ := s.ReadLifecycleTuple(ctx, tuple.Session.ID)
	if err := clear(ctx); err == nil {
		t.Fatal("quarantine cleared owned fence")
	}
	after, _ := s.ReadLifecycleTuple(ctx, tuple.Session.ID)
	if after != before {
		t.Fatal("rejected clearance changed tuple")
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM session_login_fence_clearances WHERE epoch_id=?`, tuple.Epoch.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("rejected clearance wrote ledger")
	}
}
