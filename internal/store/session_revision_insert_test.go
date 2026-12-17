package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestPublicSessionWritersInsertRevisionOneAndLinkEpochWithRevisionCAS(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "session-revisions.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	if err := s.CreateSession(ctx, Session{ID: "session-revisions", Title: "revision test", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	assertRowRevision(t, s, "sessions", "id", "session-revisions", 1, 0)

	if err := s.CreateSessionEpoch(ctx, SessionEpoch{ID: "epoch-revisions", SessionID: "session-revisions", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "STARTING", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	assertRowRevision(t, s, "session_epochs", "id", "epoch-revisions", 1, 0)

	if err := s.CreateSessionRuntimeBinding(ctx, SessionRuntimeBinding{
		ID: "binding-revisions", SessionID: "session-revisions", EpochID: "epoch-revisions", VMID: 4008,
		Generation: "generation-1", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	binding, err := s.ReadBindingTuple(ctx, "binding-revisions")
	if err != nil || binding.Revision != 1 || binding.ForeignWrite {
		t.Fatalf("new binding tuple = %+v, %v; want revision 1 and not quarantined", binding, err)
	}
	assertRowRevision(t, s, "session_epochs", "id", "epoch-revisions", 2, 0)
}

func assertRowRevision(t *testing.T, s *Store, table, key, value string, revision int64, foreignWrite int) {
	t.Helper()
	var gotRevision int64
	var gotForeignWrite int
	query := "SELECT revision, foreign_write FROM " + table + " WHERE " + key + " = ?"
	if err := s.db.QueryRowContext(context.Background(), query, value).Scan(&gotRevision, &gotForeignWrite); err != nil {
		t.Fatalf("read %s revision: %v", table, err)
	}
	if gotRevision != revision || gotForeignWrite != foreignWrite {
		t.Fatalf("%s revision/foreign_write = %d/%d, want %d/%d", table, gotRevision, gotForeignWrite, revision, foreignWrite)
	}
}
