package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestReplacementRejectsPinnedEpochAtomically(t *testing.T) {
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

func TestSessionLoginFenceRequiresExactOwnedClearance(t *testing.T) {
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
