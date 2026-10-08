package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestMigration18TaskExpectationsRegistered(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "task-contract.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.RequireTable(context.Background(), "session_task_expectations"); err != nil {
		t.Fatalf("durable task expectations missing: %v", err)
	}
	var version int
	if err := s.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 18 {
		t.Fatalf("version=%d err=%v", version, err)
	}
}
