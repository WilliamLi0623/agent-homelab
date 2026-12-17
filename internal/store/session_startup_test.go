package store

import (
	"context"
	"testing"
	"time"
)

type sessionStartupAPI interface {
	PrepareSessionStartup(context.Context, time.Time) error
}

func TestSessionStartupPreservesIssuanceAndConvertsCheckpoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, tuple := lifecycleEpochFixture(t, "startup-runtime")
	api, ok := any(s).(sessionStartupAPI)
	if !ok {
		t.Fatal("startup has no durable Session preparation API")
	}
	binding, err := s.ReadBindingTuple(ctx, tuple.Binding.ID)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: binding.ID, Expect: binding, Kind: "start", NewState: "STARTING", NewPendingOperation: "start", Now: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	opened, err = s.RecordBindingTaskUPID(ctx, binding.ID, opened.OpID, "UPID:pve-node:1:2:3:start:4000:root@pam:", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.BeginSessionBootstrapStage(ctx, binding.ID, binding.Generation, SessionBootstrapIsolation); err != nil {
		t.Fatal(err)
	}
	if err := api.PrepareSessionStartup(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	after, err := s.ReadBindingTuple(ctx, binding.ID)
	expect := opened
	expect.State, expect.Revision = "UNKNOWN", opened.Revision+1
	if err != nil || after != expect {
		t.Fatalf("startup changed issuance: %+v want %+v %v", after, expect, err)
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM session_bootstrap_checkpoints WHERE runtime_binding_id=? AND stage='isolation'`, binding.ID).Scan(&status); err != nil || status != "UNKNOWN" {
		t.Fatalf("checkpoint=%s %v", status, err)
	}
	if err := api.PrepareSessionStartup(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	repeated, _ := s.ReadBindingTuple(ctx, binding.ID)
	if repeated != after {
		t.Fatal("second startup changed binding")
	}
}

func TestSessionStartupConvertsUnresolvedThreadIntentWithoutSending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, tuple := lifecycleEpochFixture(t, "startup-thread")
	tuple = recordLifecycleIntent(t, s, tuple, time.Now().UTC())
	api, ok := any(s).(sessionStartupAPI)
	if !ok {
		t.Fatal("missing startup API")
	}
	if err := api.PrepareSessionStartup(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	after, err := s.ReadLifecycleTuple(ctx, tuple.Session.ID)
	if err != nil || after.Epoch.State != "UNKNOWN" || after.Epoch.ThreadStartIntentAt != tuple.Epoch.ThreadStartIntentAt || !after.Epoch.ProviderThreadIDNull {
		t.Fatalf("startup thread=%+v %v", after, err)
	}
}

func TestSessionStartupInspectsQuarantineBeforeRecoveryAndKeepsFlags(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, tuple := lifecycleEpochFixture(t, "startup-foreign")
	binding, _ := s.ReadBindingTuple(ctx, tuple.Binding.ID)
	if _, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: binding.ID, Expect: binding, Kind: "start", NewState: "STARTING", NewPendingOperation: "start", Now: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE sessions SET foreign_write=1,revision=revision+1 WHERE id=?`, tuple.Session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER test_require_quarantine_audit BEFORE UPDATE OF state ON session_runtime_bindings WHEN OLD.state!='UNKNOWN' AND NEW.state='UNKNOWN' AND NOT EXISTS(SELECT 1 FROM session_events WHERE session_id=OLD.session_id AND event_type='runtime.foreign_write_quarantined') BEGIN SELECT RAISE(ABORT,'test: startup wrote before quarantine inspection'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.PrepareSessionStartup(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	after, err := s.ReadLifecycleTuple(ctx, tuple.Session.ID)
	if err != nil || !after.Session.ForeignWrite || after.Binding.State != "UNKNOWN" || after.Session.State != "UNKNOWN" {
		t.Fatalf("startup quarantine=%+v %v", after, err)
	}
	if err := s.recordStartupForeignWrites(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var beforeCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM session_events WHERE event_type='runtime.foreign_write_quarantined'`).Scan(&beforeCount); err != nil {
		t.Fatal(err)
	}
	if err := s.recordStartupForeignWrites(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var afterCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM session_events WHERE event_type='runtime.foreign_write_quarantined'`).Scan(&afterCount); err != nil {
		t.Fatal(err)
	}
	if beforeCount != afterCount {
		t.Fatal("quarantine audit duplicated unchanged row revision")
	}
}
