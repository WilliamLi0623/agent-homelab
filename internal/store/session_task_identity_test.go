package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestTaskIdentityInvariantPreservesOpenIssuance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "identity.sqlite"))
	defer s.Close()
	tuple := createTestBinding(t, s, "binding-a", 4001, "gen-1")
	now := time.Now().UTC()
	opened, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: tuple.ID, Expect: tuple, NewState: "CREATING", NewPendingOperation: "create", Kind: "clone", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	checkUnchanged := func() {
		t.Helper()
		got, err := s.ReadBindingTuple(ctx, tuple.ID)
		if err != nil || got != opened {
			t.Fatalf("identity observation changed lifecycle: %+v %v", got, err)
		}
		var settled int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_op_settlements WHERE op_id=?`, opened.OpID).Scan(&settled); err != nil || settled != 0 {
			t.Fatalf("unexpected settlement %d %v", settled, err)
		}
	}
	for _, tc := range []struct{ epoch, op string }{{"stale-epoch", opened.OpID}, {opened.EpochID, "stale-op"}} {
		if err := s.RecordTaskIdentityMismatch(ctx, opened.SessionID, tc.epoch, tc.op, now); !errors.Is(err, ErrLifecycleConflict) {
			t.Fatalf("stale observation accepted: %v", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER identity_event_fault BEFORE INSERT ON session_events WHEN NEW.event_type='session.invariant_violation' BEGIN SELECT RAISE(ABORT, 'fixture identity event failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTaskIdentityMismatch(ctx, opened.SessionID, opened.EpochID, opened.OpID, now); err == nil {
		t.Fatal("event failure swallowed")
	}
	checkUnchanged()
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER identity_event_fault`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.RecordTaskIdentityMismatch(ctx, opened.SessionID, opened.EpochID, opened.OpID, now.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	checkUnchanged()
	var events int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_events WHERE event_type='session.invariant_violation' AND payload_json='{"reason":"task_identity_mismatch"}'`).Scan(&events); err != nil || events != 1 {
		t.Fatalf("events=%d err=%v", events, err)
	}
}
