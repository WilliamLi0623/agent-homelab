package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func openRawSQLite(t *testing.T, path string) (*sql.DB, error) {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout%3d5000&_pragma=foreign_keys%3d1")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func TestMigration19ConfirmationLedgerRegistered(t *testing.T) {
	t.Parallel()
	s, err := Open(filepath.Join(t.TempDir(), "recovery-nonce.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.RequireTable(context.Background(), "release_recovery_confirmations"); err != nil {
		t.Fatalf("durable confirmation ledger missing: %v", err)
	}
	assertMigrationAppliedAndLatest(t, s, 19)
}

// assertMigrationAppliedAndLatest checks that the given migration is recorded
// and that the database sits at the latest version this binary knows.
func assertMigrationAppliedAndLatest(t *testing.T, s *Store, version int) {
	t.Helper()
	var applied, max int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, version).Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("migration %d recorded = %d, err = %v", version, applied, err)
	}
	if err := s.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&max); err != nil || max != schemaMigrations[len(schemaMigrations)-1].Version {
		t.Fatalf("latest version = %d, want %d, err = %v", max, schemaMigrations[len(schemaMigrations)-1].Version, err)
	}
}

func TestMigration19UpgradesFrom18AndFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "upgrade-18.sqlite")
	db, err := openRawSQLite(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	for _, migration := range schemaMigrations {
		if migration.Version > 18 {
			continue
		}
		for _, statement := range migration.Statements {
			if _, err := db.Exec(statement); err != nil {
				t.Fatalf("apply migration %d: %v", migration.Version, err)
			}
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version) VALUES (?)`, migration.Version); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatalf("upgrade to 19: %v", err)
	}
	defer s.Close()
	assertMigrationAppliedAndLatest(t, s, 19)
	if err := s.RequireTable(ctx, "release_recovery_confirmations"); err != nil {
		t.Fatalf("confirmation ledger missing after upgrade: %v", err)
	}
	var columns string
	if err := s.db.QueryRow(`SELECT group_concat(name, ',') FROM pragma_table_info('release_recovery_confirmations')`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"task_id", "attempt_id", "step", "nonce", "operator", "confirmation", "evidence_ref", "resolution", "consumed_at"} {
		if !strings.Contains(columns, want) {
			t.Fatalf("ledger columns %q miss %q", columns, want)
		}
	}
}

func TestMigration19ConflictingTableFailsClosed(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "conflict-18.sqlite")
	db, err := openRawSQLite(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	for _, migration := range schemaMigrations {
		if migration.Version > 18 {
			continue
		}
		for _, statement := range migration.Statements {
			if _, err := db.Exec(statement); err != nil {
				t.Fatalf("apply migration %d: %v", migration.Version, err)
			}
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version) VALUES (?)`, migration.Version); err != nil {
			t.Fatal(err)
		}
	}
	// A conflicting object makes the additive migration fail atomically.
	if _, err := db.Exec(`CREATE TABLE release_recovery_confirmations (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if _, err := Open(path); err == nil {
		t.Fatal("migration over a conflicting ledger table succeeded")
	}
	check, err := openRawSQLite(t, path)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	var version int
	if err := check.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 18 {
		t.Fatalf("failed migration changed version to %d, err=%v", version, err)
	}
	var name string
	if err := check.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='release_recovery_confirmations'`).Scan(&name); err != nil || !strings.Contains(name, "id INTEGER PRIMARY KEY") {
		t.Fatalf("failed migration altered the conflicting table: %q %v", name, err)
	}
}
