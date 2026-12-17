package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func settledStartTail(t *testing.T, s *Store) BindingTuple {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	tuple := settleCloneForConfig(t, s, createTestBinding(t, s, "binding-tail", 4001, "generation-1"), now)
	config, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: tuple.ID, Expect: tuple, Kind: "config", NewState: "UNKNOWN", NewPendingOperation: "create", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	start, err := s.HandoffBindingIssuance(ctx, HandoffInput{Settle: SettleInput{BindingID: tuple.ID, OpID: config.OpID, Expect: config, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewState: "STARTING", NewPendingOperation: "start", Now: now}, Next: OpenIssuanceInput{BindingID: tuple.ID, Kind: "start", NewState: "STARTING", NewPendingOperation: "start", Now: now}})
	if err != nil {
		t.Fatal(err)
	}
	tail, err := s.SettleBindingIssuance(ctx, SettleInput{BindingID: start.ID, OpID: start.OpID, Expect: start, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewState: "STARTING", NewPendingOperation: "start", KeepTail: true, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	return tail
}

func TestFinishBindingTailExactLineageAndStaleCAS(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "tail.sqlite"))
	defer s.Close()
	ctx := context.Background()
	tail := settledStartTail(t, s)
	if err := s.ValidateBindingTail(ctx, tail); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*BindingTuple){func(t *BindingTuple) { t.Generation = "other" }, func(t *BindingTuple) { t.VMID++ }, func(t *BindingTuple) { t.Revision++ }, func(t *BindingTuple) { t.TailOpID = "forged" }, func(t *BindingTuple) { t.TailOpID = "" }} {
		bad := tail
		mutate(&bad)
		if _, err := s.FinishBindingTail(ctx, bad, "READY", time.Now().UTC()); !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("stale tail accepted: %+v %v", bad, err)
		}
		got, _ := s.ReadBindingTuple(ctx, tail.ID)
		if got != tail {
			t.Fatal("failed CAS wrote binding")
		}
	}
	finished, err := s.FinishBindingTail(ctx, tail, "READY", time.Now().UTC())
	if err != nil || finished.TailOpID != "" || finished.PendingOperation != "" || finished.State != "READY" {
		t.Fatalf("finish=%+v %v", finished, err)
	}
	if _, err := s.FinishBindingTail(ctx, tail, "READY", time.Now().UTC()); !errors.Is(err, ErrIssuanceConflict) {
		t.Fatalf("tail consumed twice: %v", err)
	}
}

func TestFinishDeleteTailRollsBackForQuarantinedSession(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "delete-tail.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()
	tail := settledStartTail(t, s)
	ready, err := s.FinishBindingTail(ctx, tail, "READY", now)
	if err != nil {
		t.Fatal(err)
	}
	op, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: ready.ID, Expect: ready, Kind: "destroy", NewState: "UNKNOWN", NewPendingOperation: "delete", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	tail, err = s.SettleBindingIssuance(ctx, SettleInput{BindingID: op.ID, OpID: op.OpID, Expect: op, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewState: "UNKNOWN", NewPendingOperation: "delete", KeepTail: true, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE sessions SET foreign_write=1,revision=revision+1 WHERE id=?`, tail.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishBindingTail(ctx, tail, "DELETED", now); err == nil {
		t.Fatal("quarantined Session was finalized")
	}
	got, _ := s.ReadBindingTuple(ctx, tail.ID)
	if got != tail {
		t.Fatalf("partial finalization: %+v -> %+v", tail, got)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM session_runtime_binding_history WHERE runtime_binding_id=?`, tail.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial archive=%d %v", count, err)
	}
}
