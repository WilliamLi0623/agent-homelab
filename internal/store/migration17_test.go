package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// applyMigration17 executes schema-17 statements in one transaction and records version 17
// in schema_migrations, matching the steps Store.migrate performs.
func applyMigration17(ctx context.Context, s *Store) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration 17: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, stmt := range migration17Statements() {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("apply migration 17 statement: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version) VALUES (17)"); err != nil {
		return fmt.Errorf("record migration 17: %w", err)
	}
	return tx.Commit()
}

// openMigrated17Store pins historical schema-17 contract tests to version 17.
func openMigrated17Store(t *testing.T, path string) *Store {
	t.Helper()
	s := openV16Store(t, path)
	if err := applyMigration17(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	return s
}

// openV16Store creates and returns a Store migrated only through version 16,
// suitable for testing the legacy upgrade step to version 17.
func openV16Store(t *testing.T, path string) *Store {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout%3d5000&_pragma=foreign_keys%3d1")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)
	reserved, _ := normalizeReservedVMIDs([]int{3900})
	s := &Store{db: db, reservedVMIDs: reserved}
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		_ = db.Close()
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY)"); err != nil {
		_ = db.Close()
		t.Fatalf("create migration ledger: %v", err)
	}
	for _, migration := range schemaMigrations {
		if migration.Version > 16 {
			continue
		}
		for _, statement := range migration.Statements {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				_ = db.Close()
				t.Fatalf("apply migration %d: %v", migration.Version, err)
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version) VALUES (?)", migration.Version); err != nil {
			_ = db.Close()
			t.Fatalf("record migration %d: %v", migration.Version, err)
		}
	}
	if err := tx.Commit(); err != nil {
		_ = db.Close()
		t.Fatalf("commit migrations: %v", err)
	}
	return s
}

func TestMigration17_IsRegistered(t *testing.T) {
	t.Parallel()
	s, err := Open(filepath.Join(t.TempDir(), "registered.sqlite"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	var count int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM schema_migrations WHERE version = 17").Scan(&count); err != nil {
		t.Fatalf("query schema_migrations: %v", err)
	}
	if count != 1 {
		t.Fatalf("schema_migrations version 17 count = %d, want 1", count)
	}
}

func TestMigration17_SchemaObjectsAndGuard(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_4a.sqlite"))
	defer s.Close()

	// Verify schema_migrations contains 17
	var count int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM schema_migrations WHERE version = 17").Scan(&count); err != nil || count != 1 {
		t.Fatalf("schema_migrations version 17 count = %d, err = %v", count, err)
	}

	// Verify session_schema_guard has one row: (1, 17)
	var guardID, minWriterSchema int
	if err := s.db.QueryRow("SELECT id, min_writer_schema FROM session_schema_guard").Scan(&guardID, &minWriterSchema); err != nil {
		t.Fatalf("query session_schema_guard: %v", err)
	}
	if guardID != 1 || minWriterSchema != 17 {
		t.Fatalf("session_schema_guard = (%d, %d), want (1, 17)", guardID, minWriterSchema)
	}

	// Verify new tables and view exist
	expectedObjects := map[string]string{
		"session_op_settlements":         "table",
		"session_quarantine_clearances":  "table",
		"session_login_fence_clearances": "table",
		"session_net_holds":              "table",
		"session_net_hold_releases":      "table",
		"session_vmid_net_holds":         "view",
	}
	for name, wantType := range expectedObjects {
		var gotType string
		if err := s.db.QueryRow("SELECT type FROM sqlite_master WHERE name = ?", name).Scan(&gotType); err != nil {
			t.Fatalf("sqlite_master lookup %s: %v", name, err)
		}
		if gotType != wantType {
			t.Errorf("object %s type = %q, want %q", name, gotType, wantType)
		}
	}
}

func TestMigration17_NetHoldBehavior(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_4b.sqlite"))
	defer s.Close()
	ctx := context.Background()

	// Base session, epoch, and binding
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (id, title, state, preferred_backend, revision, foreign_write, created_at, updated_at)
		VALUES ('s-hold-1', 'Session 1', 'READY', 'codex-a', 1, 0, '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z');
		INSERT INTO session_epochs (id, session_id, sequence, backend, identity_id, state, revision, foreign_write, started_at)
		VALUES ('e-hold-1', 's-hold-1', 1, 'codex-a', 'id-1', 'STARTING', 1, 0, '2026-10-05T00:00:00Z');
		INSERT INTO session_runtime_bindings (id, session_id, epoch_id, vmid, generation, state, pending_operation, revision, foreign_write, created_at, updated_at)
		VALUES ('b-hold-1', 's-hold-1', 'e-hold-1', 4000, 'gen-1', 'READY', '', 1, 0, '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z');
	`); err != nil {
		t.Fatalf("setup base records: %v", err)
	}

	t.Run("checkpoint_intent_creates_hold_and_shows_in_view", func(t *testing.T) {
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO session_bootstrap_checkpoints (runtime_binding_id, generation, stage, status, evidence_sha256)
			VALUES ('b-hold-1', 'gen-1', 'network_enabled', 'INTENT', '')
		`)
		if err != nil {
			t.Fatalf("insert intent checkpoint: %v", err)
		}
		var holdCount int
		if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_net_holds WHERE runtime_binding_id = 'b-hold-1' AND generation = 'gen-1' AND vmid = 4000").Scan(&holdCount); err != nil || holdCount != 1 {
			t.Fatalf("session_net_holds count = %d, err = %v", holdCount, err)
		}
		var viewCount int
		if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_vmid_net_holds WHERE vmid = 4000 AND runtime_binding_id = 'b-hold-1' AND generation = 'gen-1'").Scan(&viewCount); err != nil || viewCount != 1 {
			t.Fatalf("session_vmid_net_holds count = %d, err = %v", viewCount, err)
		}
	})

	t.Run("second_binding_at_held_vmid_refused", func(t *testing.T) {
		if _, err := s.db.ExecContext(ctx, `
			INSERT INTO sessions (id, title, state, preferred_backend, revision, foreign_write, created_at, updated_at)
			VALUES ('s-hold-2', 'Session 2', 'READY', 'codex-a', 1, 0, '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z');
			INSERT INTO session_epochs (id, session_id, sequence, backend, identity_id, state, revision, foreign_write, started_at)
			VALUES ('e-hold-2', 's-hold-2', 1, 'codex-a', 'id-2', 'STARTING', 1, 0, '2026-10-05T00:00:00Z');
		`); err != nil {
			t.Fatal(err)
		}
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO session_runtime_bindings (id, session_id, epoch_id, vmid, generation, state, pending_operation, revision, foreign_write, created_at, updated_at)
			VALUES ('b-hold-2', 's-hold-2', 'e-hold-2', 4000, 'gen-2', 'READY', '', 1, 0, '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z')
		`)
		wantMsg := "schema17: a held VMID cannot be reserved"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
		}
	})

	t.Run("held_binding_cannot_move_to_deleted", func(t *testing.T) {
		_, err := s.db.ExecContext(ctx, "UPDATE session_runtime_bindings SET state = 'DELETED' WHERE id = 'b-hold-1'")
		wantMsg := "schema17: the VMID is held while the network release is unresolved"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
		}
	})

	assertVMIDHeld := func(t *testing.T) {
		t.Helper()
		var count int
		if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_vmid_net_holds WHERE vmid = 4000").Scan(&count); err != nil || count != 1 {
			t.Fatalf("vmid 4000 not listed in session_vmid_net_holds: count=%d, err=%v", count, err)
		}
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO session_runtime_bindings (id, session_id, epoch_id, vmid, generation, state, pending_operation, revision, foreign_write, created_at, updated_at)
			VALUES ('b-probe-conflict', 's-hold-2', 'e-hold-2', 4000, 'gen-probe', 'READY', '', 1, 0, '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z')
		`)
		wantMsg := "schema17: a held VMID cannot be reserved"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected second binding reservation to fail with %q, got: %v", wantMsg, err)
		}
	}

	t.Run("held_binding_cannot_change_id", func(t *testing.T) {
		_, err := s.db.ExecContext(ctx, "UPDATE session_runtime_bindings SET id = 'b-hold-new' WHERE id = 'b-hold-1'")
		requireAnyMessage(t, err,
			"the VMID is held while the network release is unresolved",
			"a held VMID cannot be reserved",
			"a held generation keeps its VMID",
		)
		assertVMIDHeld(t)
	})

	t.Run("held_binding_cannot_change_generation", func(t *testing.T) {
		_, err := s.db.ExecContext(ctx, "UPDATE session_runtime_bindings SET generation = 'gen-2' WHERE id = 'b-hold-1'")
		requireAnyMessage(t, err,
			"the VMID is held while the network release is unresolved",
			"a held VMID cannot be reserved",
			"a held generation keeps its VMID",
		)
		assertVMIDHeld(t)
	})

	t.Run("held_binding_cannot_change_vmid", func(t *testing.T) {
		_, err := s.db.ExecContext(ctx, "UPDATE session_runtime_bindings SET vmid = 4001 WHERE id = 'b-hold-1'")
		requireAnyMessage(t, err,
			"the VMID is held while the network release is unresolved",
			"a held VMID cannot be reserved",
			"a held generation keeps its VMID",
		)
		assertVMIDHeld(t)
	})

	t.Run("held_binding_cannot_be_deleted", func(t *testing.T) {
		_, err := s.db.ExecContext(ctx, "DELETE FROM session_runtime_bindings WHERE id = 'b-hold-1'")
		wantMsg := "schema17: the VMID is held while the network release is unresolved"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
		}
	})

	t.Run("evasion_attempts_never_make_vmid_reservable", func(t *testing.T) {
		// Deleting the checkpoint does not remove the immutable hold
		_, err := s.db.ExecContext(ctx, "DELETE FROM session_bootstrap_checkpoints WHERE runtime_binding_id = 'b-hold-1' AND generation = 'gen-1' AND stage = 'network_enabled'")
		if err != nil {
			t.Fatalf("delete checkpoint: %v", err)
		}
		var viewCount int
		if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_vmid_net_holds WHERE vmid = 4000").Scan(&viewCount); err != nil || viewCount != 1 {
			t.Fatalf("vmid 4000 should still be in session_vmid_net_holds, count=%d, err=%v", viewCount, err)
		}

		// INSERT OR REPLACE with held VMID is rejected
		_, err = s.db.ExecContext(ctx, `
			INSERT OR REPLACE INTO session_runtime_bindings (id, session_id, epoch_id, vmid, generation, state, pending_operation, revision, foreign_write, created_at, updated_at)
			VALUES ('b-hold-2', 's-hold-2', 'e-hold-2', 4000, 'gen-2', 'READY', '', 1, 0, '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z')
		`)
		wantMsg := "schema17: a held VMID cannot be reserved"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("INSERT OR REPLACE expected %q, got: %v", wantMsg, err)
		}

		// Re-insert checkpoint at INTENT
		_, err = s.db.ExecContext(ctx, `
			INSERT INTO session_bootstrap_checkpoints (runtime_binding_id, generation, stage, status, evidence_sha256)
			VALUES ('b-hold-1', 'gen-1', 'network_enabled', 'INTENT', '')
		`)
		if err != nil {
			t.Fatalf("re-insert checkpoint: %v", err)
		}
	})

	t.Run("checkpoint_complete_releases_hold_and_allows_delete_and_reserve", func(t *testing.T) {
		hexEvidence := strings.Repeat("b", 64)
		_, err := s.db.ExecContext(ctx, `
			UPDATE session_bootstrap_checkpoints
			SET status = 'COMPLETE', evidence_sha256 = ?
			WHERE runtime_binding_id = 'b-hold-1' AND generation = 'gen-1' AND stage = 'network_enabled'
		`, hexEvidence)
		if err != nil {
			t.Fatalf("update checkpoint to COMPLETE: %v", err)
		}

		// View must now be empty for VMID 4000
		var viewCount int
		if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_vmid_net_holds WHERE vmid = 4000").Scan(&viewCount); err != nil || viewCount != 0 {
			t.Fatalf("session_vmid_net_holds should be empty for 4000, got count=%d, err=%v", viewCount, err)
		}

		// Binding can now be moved to DELETED
		_, err = s.db.ExecContext(ctx, "UPDATE session_runtime_bindings SET state = 'DELETED' WHERE id = 'b-hold-1'")
		if err != nil {
			t.Fatalf("update binding to DELETED after release: %v", err)
		}

		// New binding can now reserve VMID 4000
		_, err = s.db.ExecContext(ctx, `
			INSERT INTO session_runtime_bindings (id, session_id, epoch_id, vmid, generation, state, pending_operation, revision, foreign_write, created_at, updated_at)
			VALUES ('b-hold-2', 's-hold-2', 'e-hold-2', 4000, 'gen-2', 'READY', '', 1, 0, '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z')
		`)
		if err != nil {
			t.Fatalf("reserve VMID 4000 after release: %v", err)
		}
	})

	t.Run("complete_checkpoint_cannot_be_reopened", func(t *testing.T) {
		_, err := s.db.ExecContext(ctx, `
			UPDATE session_bootstrap_checkpoints
			SET status = 'INTENT', evidence_sha256 = ''
			WHERE runtime_binding_id = 'b-hold-1' AND generation = 'gen-1' AND stage = 'network_enabled'
		`)
		wantMsg := "schema17: a COMPLETE network checkpoint is never reopened"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
		}
	})

	t.Run("forged_release_row_refused", func(t *testing.T) {
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO session_net_hold_releases (runtime_binding_id, generation, seq, released_at)
			VALUES ('b-hold-2', 'gen-2', 1, '2026-10-05T00:00:00Z')
		`)
		wantMsg := "schema17: a hold is released only by a COMPLETE network checkpoint"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
		}
	})
}

func TestMigration17_LoginFence(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_4c.sqlite"))
	defer s.Close()
	ctx := context.Background()

	// Base session, epoch e-fence, binding b-fence
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (id, title, state, preferred_backend, revision, foreign_write, created_at, updated_at)
		VALUES ('s-fence', 'Fence Session', 'READY', 'codex-a', 1, 0, '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z');
		INSERT INTO session_epochs (id, session_id, sequence, backend, identity_id, state, revision, foreign_write, started_at)
		VALUES ('e-fence', 's-fence', 1, 'codex-a', 'id-1', 'STARTING', 1, 0, '2026-10-05T00:00:00Z');
		INSERT INTO session_runtime_bindings (id, session_id, epoch_id, vmid, generation, state, pending_operation, revision, foreign_write, created_at, updated_at)
		VALUES ('b-fence', 's-fence', 'e-fence', 4010, 'gen-fence', 'ALLOCATING', '', 1, 0, '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z');
	`); err != nil {
		t.Fatalf("setup base records: %v", err)
	}

	t.Run("insert_with_login_fence_refused", func(t *testing.T) {
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO session_epochs (id, session_id, sequence, backend, identity_id, state, login_fence_generation, login_fence_vmid, login_fence_binding_revision, revision, foreign_write, started_at)
			VALUES ('e-fence-bad', 's-fence', 2, 'codex-a', 'id-bad', 'STARTING', 'gen-fence', 4010, 1, 1, 0, '2026-10-05T00:00:00Z')
		`)
		wantMsg := "schema17: a login fence is never inserted"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
		}
	})

	t.Run("fence_requires_ready_binding", func(t *testing.T) {
		// b-fence is currently ALLOCATING (not READY)
		_, err := s.db.ExecContext(ctx, `
			UPDATE session_epochs SET
				login_fence_generation = 'gen-fence',
				login_fence_vmid = 4010,
				login_fence_binding_revision = 1
			WHERE id = 'e-fence'
		`)
		wantMsg := "schema17: a login fence is set only against the READY binding tuple of an unpinned STARTING epoch"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
		}
	})

	t.Run("fence_set_success_on_ready_binding_and_starting_epoch", func(t *testing.T) {
		// Update binding to READY
		if _, err := s.db.ExecContext(ctx, `
			UPDATE session_runtime_bindings SET
				revision = 2,
				state = 'READY'
			WHERE id = 'b-fence'
		`); err != nil {
			t.Fatalf("update binding to READY: %v", err)
		}

		// Now set login fence: should succeed
		_, err := s.db.ExecContext(ctx, `
			UPDATE session_epochs SET
				login_fence_generation = 'gen-fence',
				login_fence_vmid = 4010,
				login_fence_binding_revision = 2
			WHERE id = 'e-fence'
		`)
		if err != nil {
			t.Fatalf("set login fence: %v", err)
		}
	})

	t.Run("fence_blocks_thread_intent", func(t *testing.T) {
		_, err := s.db.ExecContext(ctx, `
			UPDATE session_epochs SET
				thread_start_intent_at = '2026-10-05T00:00:00Z'
			WHERE id = 'e-fence'
		`)
		wantMsg := "schema17: no thread intent, thread or activation while a login fence is set"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
		}
	})

	t.Run("fence_blocks_provider_thread", func(t *testing.T) {
		_, err := s.db.ExecContext(ctx, `
			UPDATE session_epochs SET
				provider_thread_id = 'thread-123'
			WHERE id = 'e-fence'
		`)
		wantMsg := "schema17: no thread intent, thread or activation while a login fence is set"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
		}
	})

	t.Run("fence_blocks_stray_thread", func(t *testing.T) {
		_, err := s.db.ExecContext(ctx, `
			UPDATE session_epochs SET
				thread_start_stray_thread_id = 'stray-123'
			WHERE id = 'e-fence'
		`)
		wantMsg := "schema17: no thread intent, thread or activation while a login fence is set"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
		}
	})

	t.Run("fence_blocks_active_transition", func(t *testing.T) {
		_, err := s.db.ExecContext(ctx, `
			UPDATE session_epochs SET
				state = 'ACTIVE'
			WHERE id = 'e-fence'
		`)
		wantMsg := "schema17: no thread intent, thread or activation while a login fence is set"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
		}
	})

	t.Run("fence_blocks_unknown_transition", func(t *testing.T) {
		_, err := s.db.ExecContext(ctx, `
			UPDATE session_epochs SET
				state = 'UNKNOWN'
			WHERE id = 'e-fence'
		`)
		wantMsg := "schema17: no thread intent, thread or activation while a login fence is set"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
		}
	})

	t.Run("fence_clearance_and_subsequent_activation", func(t *testing.T) {
		// Attempt clearing without matching clearance row
		_, err := s.db.ExecContext(ctx, `
			UPDATE session_epochs SET
				login_fence_generation = NULL,
				login_fence_vmid = NULL,
				login_fence_binding_revision = NULL
			WHERE id = 'e-fence'
		`)
		wantMsg := "schema17: a login fence clears only with a matching clearance"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
		}

		// Insert valid clearance row
		_, err = s.db.ExecContext(ctx, `
			INSERT INTO session_login_fence_clearances (
				epoch_id, generation, vmid, binding_revision, cleared_epoch_revision, reason, actor, cleared_at
			) VALUES (
				'e-fence', 'gen-fence', 4010, 2, 1, 'operator', 'test-operator', '2026-10-05T00:00:00Z'
			)
		`)
		if err != nil {
			t.Fatalf("insert login fence clearance: %v", err)
		}

		// Clear fence
		_, err = s.db.ExecContext(ctx, `
			UPDATE session_epochs SET
				login_fence_generation = NULL,
				login_fence_vmid = NULL,
				login_fence_binding_revision = NULL
			WHERE id = 'e-fence'
		`)
		if err != nil {
			t.Fatalf("clear login fence: %v", err)
		}

		// Now activation is permitted
		_, err = s.db.ExecContext(ctx, "UPDATE session_epochs SET state = 'ACTIVE' WHERE id = 'e-fence'")
		if err != nil {
			t.Fatalf("activate epoch after fence cleared: %v", err)
		}
	})
}

func TestMigration17_LegacyUpgrade(t *testing.T) {
	t.Parallel()
	t.Run("legacy_upgrade_holds_vmid", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "v16_hold.sqlite")
		s := openV16Store(t, dbPath)
		defer s.Close()

		if _, err := s.db.Exec(`
			INSERT INTO sessions (id, title, state, preferred_backend, created_at, updated_at)
			VALUES ('s-leg', 'Legacy Session', 'READY', 'codex-a', '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z');
			INSERT INTO session_epochs (id, session_id, sequence, backend, identity_id, state, started_at)
			VALUES ('e-leg', 's-leg', 1, 'codex-a', 'id-leg', 'STARTING', '2026-10-05T00:00:00Z');
			INSERT INTO session_runtime_bindings (id, session_id, epoch_id, vmid, generation, state, created_at, updated_at)
			VALUES ('b-leg', 's-leg', 'e-leg', 4020, 'gen-leg', 'DELETED', '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z');
			INSERT INTO session_runtime_binding_history (runtime_binding_id, session_id, epoch_id, vmid, generation, final_state, created_at, deleted_at)
			VALUES ('b-leg', 's-leg', 'e-leg', 4020, 'gen-leg', 'DELETED', '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z');
			INSERT INTO session_bootstrap_checkpoints (runtime_binding_id, generation, stage, status, evidence_sha256)
			VALUES ('b-leg', 'gen-leg', 'network_enabled', 'UNKNOWN', '');
		`); err != nil {
			t.Fatalf("insert legacy data: %v", err)
		}

		// Apply migration 17 explicitly
		if err := applyMigration17(context.Background(), s); err != nil {
			t.Fatalf("applyMigration17 error = %v", err)
		}

		// Verify legacy VMID is held
		var count int
		if err := s.db.QueryRow("SELECT count(*) FROM session_net_holds WHERE runtime_binding_id = 'b-leg' AND generation = 'gen-leg' AND vmid = 4020").Scan(&count); err != nil || count != 1 {
			t.Fatalf("session_net_holds count = %d, err = %v", count, err)
		}
		if err := s.db.QueryRow("SELECT count(*) FROM session_vmid_net_holds WHERE vmid = 4020").Scan(&count); err != nil || count != 1 {
			t.Fatalf("session_vmid_net_holds count = %d, err = %v", count, err)
		}

		// Verify reserving 4020 is rejected
		_, err := s.db.Exec(`
			INSERT INTO sessions (id, title, state, preferred_backend, revision, foreign_write, created_at, updated_at)
			VALUES ('s-new', 'New', 'READY', 'codex-a', 1, 0, '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z');
			INSERT INTO session_epochs (id, sequence, backend, identity_id, state, revision, foreign_write, started_at, session_id)
			VALUES ('e-new', 1, 'codex-a', 'id-new', 'STARTING', 1, 0, '2026-10-05T00:00:00Z', 's-new');
			INSERT INTO session_runtime_bindings (id, session_id, epoch_id, vmid, generation, state, pending_operation, revision, foreign_write, created_at, updated_at)
			VALUES ('b-new', 's-new', 'e-new', 4020, 'gen-new', 'READY', '', 1, 0, '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z');
		`)
		wantMsg := "schema17: a held VMID cannot be reserved"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
		}
	})

	t.Run("legacy_unresolved_checkpoint_aborts_migration", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "v16_unresolved.sqlite")
		s := openV16Store(t, dbPath)
		defer s.Close()

		if _, err := s.db.Exec(`
			INSERT INTO sessions (id, title, state, preferred_backend, created_at, updated_at)
			VALUES ('s-unresolved', 'Unresolved Session', 'READY', 'codex-a', '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z');
			INSERT INTO session_epochs (id, session_id, sequence, backend, identity_id, state, started_at)
			VALUES ('e-unresolved', 's-unresolved', 1, 'codex-a', 'id-unres', 'STARTING', '2026-10-05T00:00:00Z');
			INSERT INTO session_runtime_bindings (id, session_id, epoch_id, vmid, generation, state, created_at, updated_at)
			VALUES ('b-unresolved', 's-unresolved', 'e-unresolved', 4030, 'gen-valid', 'ALLOCATING', '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z');
			INSERT INTO session_bootstrap_checkpoints (runtime_binding_id, generation, stage, status, evidence_sha256)
			VALUES ('b-unresolved', 'gen-unmapped', 'network_enabled', 'UNKNOWN', '');
		`); err != nil {
			t.Fatalf("insert data: %v", err)
		}

		// applyMigration17 should fail because preflight CHECK (unmapped = 0) fails
		err := applyMigration17(context.Background(), s)
		if err == nil {
			t.Fatal("expected applyMigration17 to fail due to unresolved checkpoint preflight, got nil")
		}

		// Verify database state: must be at version 16 with no schema 17 tables (transaction rollback)
		var maxVersion int
		if err := s.db.QueryRow("SELECT MAX(version) FROM schema_migrations").Scan(&maxVersion); err != nil {
			t.Fatal(err)
		}
		if maxVersion != 16 {
			t.Fatalf("maxVersion = %d, want 16 (transaction rollback expected)", maxVersion)
		}

		var tableCount int
		if err := s.db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'session_net_holds'").Scan(&tableCount); err != nil {
			t.Fatal(err)
		}
		if tableCount != 0 {
			t.Fatalf("session_net_holds should not exist after rollback, got count=%d", tableCount)
		}
	})
}

func TestMigration17_IssuanceSpotChecks(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_4e.sqlite"))
	defer s.Close()
	ctx := context.Background()

	t.Run("settlement_ledger_is_insert_only", func(t *testing.T) {
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO session_op_settlements (
				op_id, table_name, row_id, row_generation, kind, vmid, issued_revision,
				evidence, outcome, settled_revision, settled_at
			) VALUES (
				'op-spot-1', 'session_runtime_bindings', 'b-spot-1', 'gen-1', 'start', 4040, 1,
				'S0', 'succeeded', 2, '2026-10-05T00:00:00Z'
			)
		`)
		if err != nil {
			t.Fatalf("insert settlement: %v", err)
		}

		// UPDATE fails
		_, err = s.db.ExecContext(ctx, "UPDATE session_op_settlements SET outcome = 'rejected' WHERE op_id = 'op-spot-1'")
		wantMsg := "schema17: settlement ledger is insert-only"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("UPDATE expected %q, got: %v", wantMsg, err)
		}

		// DELETE fails
		_, err = s.db.ExecContext(ctx, "DELETE FROM session_op_settlements WHERE op_id = 'op-spot-1'")
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("DELETE expected %q, got: %v", wantMsg, err)
		}
	})

	t.Run("issuance_cleared_only_with_matching_settlement", func(t *testing.T) {
		// Setup session, epoch, binding
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO sessions (id, title, state, preferred_backend, revision, foreign_write, created_at, updated_at)
			VALUES ('s-spot-2', 'Spot 2', 'READY', 'codex-a', 1, 0, '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z');
			INSERT INTO session_epochs (id, session_id, sequence, backend, identity_id, state, revision, foreign_write, started_at)
			VALUES ('e-spot-2', 's-spot-2', 1, 'codex-a', 'id-spot', 'STARTING', 1, 0, '2026-10-05T00:00:00Z');
			INSERT INTO session_runtime_bindings (id, session_id, epoch_id, vmid, generation, state, pending_operation, revision, foreign_write, created_at, updated_at)
			VALUES ('b-spot-2', 's-spot-2', 'e-spot-2', 4041, 'gen-spot-2', 'READY', '', 1, 0, '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z');
		`)
		if err != nil {
			t.Fatal(err)
		}

		// Set open issuance
		_, err = s.db.ExecContext(ctx, `
			UPDATE session_runtime_bindings SET
				revision = 2,
				pending_operation = 'start',
				pending_op_id = 'op-issuance-2',
				pending_op_kind = 'start',
				pending_op_vmid = 4041,
				pending_op_issued_at = '2026-10-05T00:00:00Z',
				pending_op_issued_revision = 2
			WHERE id = 'b-spot-2'
		`)
		if err != nil {
			t.Fatalf("set open issuance: %v", err)
		}

		// Attempt clearing issuance without settlement
		_, err = s.db.ExecContext(ctx, `
			UPDATE session_runtime_bindings SET
				revision = 3,
				pending_op_id = NULL,
				pending_op_kind = NULL,
				pending_op_vmid = NULL,
				pending_op_issued_at = NULL,
				pending_op_issued_revision = NULL
			WHERE id = 'b-spot-2'
		`)
		wantMsg := "schema17: issuance cleared without matching settlement"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected %q, got: %v", wantMsg, err)
		}

		// Insert matching settlement row in session_op_settlements
		// settled_revision must match OLD.revision (which is 2)
		_, err = s.db.ExecContext(ctx, `
			INSERT INTO session_op_settlements (
				op_id, table_name, row_id, row_generation, kind, vmid, issued_revision,
				evidence, outcome, settled_revision, settled_at
			) VALUES (
				'op-issuance-2', 'session_runtime_bindings', 'b-spot-2', 'gen-spot-2', 'start', 4041, 2,
				'S0', 'succeeded', 2, '2026-10-05T00:00:00Z'
			)
		`)
		if err != nil {
			t.Fatalf("insert matching settlement: %v", err)
		}

		// Clear issuance: should succeed
		_, err = s.db.ExecContext(ctx, `
			UPDATE session_runtime_bindings SET
				revision = 3,
				pending_op_id = NULL,
				pending_op_kind = NULL,
				pending_op_vmid = NULL,
				pending_op_issued_at = NULL,
				pending_op_issued_revision = NULL
			WHERE id = 'b-spot-2'
		`)
		if err != nil {
			t.Fatalf("clear issuance with matching settlement: %v", err)
		}
	})

	t.Run("foreign_write_quarantine_is_sticky", func(t *testing.T) {
		// Update without advancing revision triggers srb_foreign_mark (pre-17 writer)
		_, err := s.db.ExecContext(ctx, `
			UPDATE session_runtime_bindings SET
				state = 'STOPPED'
			WHERE id = 'b-spot-2'
		`)
		if err != nil {
			t.Fatalf("update triggering foreign_mark: %v", err)
		}

		var fw, rev int
		if err := s.db.QueryRowContext(ctx, "SELECT foreign_write, revision FROM session_runtime_bindings WHERE id = 'b-spot-2'").Scan(&fw, &rev); err != nil {
			t.Fatal(err)
		}
		if fw != 1 {
			t.Fatalf("foreign_write = %d, want 1", fw)
		}

		// Try clearing foreign_write without clearance: fails
		_, err = s.db.ExecContext(ctx, `
			UPDATE session_runtime_bindings SET
				revision = revision + 1,
				foreign_write = 0
			WHERE id = 'b-spot-2'
		`)
		wantMsg := "schema17: quarantine is sticky"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected %q, got: %v", wantMsg, err)
		}

		// Insert quarantine clearance
		_, err = s.db.ExecContext(ctx, `
			INSERT INTO session_quarantine_clearances (
				table_name, row_id, row_generation, cleared_revision, operator, reason, cleared_at
			) VALUES (
				'session_runtime_bindings', 'b-spot-2', '', ?, 'test-operator', 'verified clean', '2026-10-05T00:00:00Z'
			)
		`, rev)
		if err != nil {
			t.Fatalf("insert quarantine clearance: %v", err)
		}

		// Clear foreign_write succeeds with clearance
		_, err = s.db.ExecContext(ctx, `
			UPDATE session_runtime_bindings SET
				revision = revision + 1,
				foreign_write = 0
			WHERE id = 'b-spot-2'
		`)
		if err != nil {
			t.Fatalf("clear foreign_write with clearance: %v", err)
		}

		if err := s.db.QueryRowContext(ctx, "SELECT foreign_write FROM session_runtime_bindings WHERE id = 'b-spot-2'").Scan(&fw); err != nil || fw != 0 {
			t.Fatalf("foreign_write = %d, want 0; err=%v", fw, err)
		}
	})
}

func requireAnyMessage(t *testing.T, err error, msgs ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	for _, msg := range msgs {
		if strings.Contains(err.Error(), msg) {
			return
		}
	}
	t.Fatalf("expected error containing one of %q, got: %v", msgs, err)
}
