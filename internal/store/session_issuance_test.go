package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// createTestBinding creates a session and epoch using the existing store methods,
// then inserts the binding with revision = 1 and foreign_write = 0.
// Schema 17 triggers treat an INSERT with revision = 0 as coming from a pre-17 writer
// (srb_foreign_insert sets foreign_write = 1), which would quarantine the binding.
func createTestBinding(t *testing.T, s *Store, bindingID string, vmid int, generation string) BindingTuple {
	t.Helper()
	ctx := context.Background()
	sessionID := "s-" + bindingID
	epochID := "e-" + bindingID
	now := time.Now().UTC()

	if err := s.CreateSession(ctx, Session{
		ID:               sessionID,
		Title:            "Test Session",
		State:            "READY",
		PreferredBackend: "codex-a",
		CreatedAt:        now,
		UpdatedAt:        now,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if err := s.CreateSessionEpoch(ctx, SessionEpoch{
		ID:         epochID,
		SessionID:  sessionID,
		Sequence:   1,
		Backend:    "codex-a",
		IdentityID: "identity-a",
		State:      "STARTING",
		StartedAt:  now,
	}); err != nil {
		t.Fatalf("CreateSessionEpoch: %v", err)
	}

	formattedNow := formatSessionTime(now)
	_, err := s.db.ExecContext(ctx, `INSERT INTO session_runtime_bindings (
		id, session_id, epoch_id, vmid, generation, state, pending_operation,
		created_at, updated_at, revision, foreign_write
	) VALUES (?, ?, ?, ?, ?, 'ALLOCATING', 'allocate', ?, ?, 1, 0)`,
		bindingID, sessionID, epochID, vmid, generation, formattedNow, formattedNow,
	)
	if err != nil {
		t.Fatalf("insert test binding: %v", err)
	}

	if _, err := s.db.ExecContext(ctx, `UPDATE session_epochs SET runtime_binding_id = ? WHERE id = ? AND session_id = ?`, bindingID, epochID, sessionID); err != nil {
		t.Fatalf("link epoch to runtime binding: %v", err)
	}

	tuple, err := s.ReadBindingTuple(ctx, bindingID)
	if err != nil {
		t.Fatalf("ReadBindingTuple after create: %v", err)
	}
	return tuple
}

func settleCloneForConfig(t *testing.T, s *Store, tuple BindingTuple, now time.Time) BindingTuple {
	t.Helper()
	ctx := context.Background()
	opened, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
		BindingID: tuple.ID, Expect: tuple, NewState: "CREATING", NewPendingOperation: "create", Kind: "clone", Now: now,
	})
	if err != nil {
		t.Fatalf("open clone before config: %v", err)
	}
	upid := fmt.Sprintf("UPID:node:1:1:1:clone:%d:root@pam:", tuple.VMID)
	opened, err = s.RecordBindingTaskUPID(ctx, tuple.ID, opened.OpID, upid, now)
	if err != nil {
		t.Fatalf("record clone UPID before config: %v", err)
	}
	settled, err := s.SettleBindingIssuance(ctx, SettleInput{
		BindingID: tuple.ID, OpID: opened.OpID, Expect: opened,
		Evidence: Evidence{Kind: "S1", UPID: upid, Outcome: "succeeded"},
		NewState: "UNKNOWN", NewPendingOperation: "create", Now: now,
	})
	if err != nil {
		t.Fatalf("settle clone before config: %v", err)
	}
	return settled
}

// 1. open clone on an ALLOCATING to CREATING binding: revision +1, issuance fields set, issued revision = new revision.
func TestIssuance_OpenClone(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_open_clone.sqlite"))
	defer s.Close()
	ctx := context.Background()

	initialTuple := createTestBinding(t, s, "b-clone", 4001, "gen-1")
	now := time.Now().UTC()

	in := OpenIssuanceInput{
		BindingID:           "b-clone",
		Expect:              initialTuple,
		NewState:            "CREATING",
		NewPendingOperation: "create",
		Kind:                "clone",
		Now:                 now,
	}

	openedTuple, err := s.OpenBindingIssuance(ctx, in)
	if err != nil {
		t.Fatalf("OpenBindingIssuance failed: %v", err)
	}

	if openedTuple.Revision != initialTuple.Revision+1 {
		t.Errorf("Revision = %d, want %d", openedTuple.Revision, initialTuple.Revision+1)
	}
	if openedTuple.OpIssuedRevision != openedTuple.Revision {
		t.Errorf("OpIssuedRevision = %d, want %d", openedTuple.OpIssuedRevision, openedTuple.Revision)
	}
	if openedTuple.OpID == "" {
		t.Errorf("OpID is empty, want 128-bit hex string")
	}
	if openedTuple.OpKind != "clone" {
		t.Errorf("OpKind = %q, want clone", openedTuple.OpKind)
	}
	if openedTuple.OpVMID != 4001 {
		t.Errorf("OpVMID = %d, want 4001", openedTuple.OpVMID)
	}
	if openedTuple.State != "CREATING" {
		t.Errorf("State = %q, want CREATING", openedTuple.State)
	}
	if openedTuple.PendingOperation != "create" {
		t.Errorf("PendingOperation = %q, want create", openedTuple.PendingOperation)
	}

	// Verify persistence in database
	dbTuple, err := s.ReadBindingTuple(ctx, "b-clone")
	if err != nil {
		t.Fatalf("ReadBindingTuple failed: %v", err)
	}
	if dbTuple != openedTuple {
		t.Errorf("persisted tuple = %+v, want %+v", dbTuple, openedTuple)
	}
}

// 2. a stale Expect (revision, state, generation, VMID) or an already open issuance gives ErrIssuanceConflict and writes nothing
// (compare the row before and after).
func TestIssuance_ConflictStaleExpectAndOpenIssuance(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_conflict.sqlite"))
	defer s.Close()
	ctx := context.Background()

	tuple := createTestBinding(t, s, "b-conflict", 4002, "gen-2")
	now := time.Now().UTC()

	assertNoChange := func(t *testing.T, label string) {
		t.Helper()
		current, err := s.ReadBindingTuple(ctx, "b-conflict")
		if err != nil {
			t.Fatalf("[%s] ReadBindingTuple: %v", label, err)
		}
		if current != tuple {
			t.Fatalf("[%s] binding row modified on conflict: got %+v, want %+v", label, current, tuple)
		}
	}

	// Stale revision
	t.Run("stale_revision", func(t *testing.T) {
		staleExpect := tuple
		staleExpect.Revision = tuple.Revision + 10
		_, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-conflict",
			Expect:              staleExpect,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "clone",
			Now:                 now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict, got %v", err)
		}
		assertNoChange(t, "stale_revision")
	})

	// Stale state
	t.Run("stale_state", func(t *testing.T) {
		staleExpect := tuple
		staleExpect.State = "READY"
		_, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-conflict",
			Expect:              staleExpect,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "clone",
			Now:                 now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict, got %v", err)
		}
		assertNoChange(t, "stale_state")
	})

	// Stale generation
	t.Run("stale_generation", func(t *testing.T) {
		staleExpect := tuple
		staleExpect.Generation = "gen-other"
		_, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-conflict",
			Expect:              staleExpect,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "clone",
			Now:                 now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict, got %v", err)
		}
		assertNoChange(t, "stale_generation")
	})

	// Stale VMID
	t.Run("stale_vmid", func(t *testing.T) {
		staleExpect := tuple
		staleExpect.VMID = 4099
		_, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-conflict",
			Expect:              staleExpect,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "clone",
			Now:                 now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict, got %v", err)
		}
		assertNoChange(t, "stale_vmid")
	})

	// Already open issuance
	t.Run("already_open_issuance", func(t *testing.T) {
		openTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-conflict",
			Expect:              tuple,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "clone",
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("initial open failed: %v", err)
		}

		// Try to open again while open
		_, err = s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-conflict",
			Expect:              openTuple,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "config",
			Now:                 now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict on open issuance, got %v", err)
		}

		// Row before second open == row after second open
		after, err := s.ReadBindingTuple(ctx, "b-conflict")
		if err != nil {
			t.Fatalf("ReadBindingTuple: %v", err)
		}
		if after != openTuple {
			t.Fatalf("binding row modified on second open: got %+v, want %+v", after, openTuple)
		}
	})
}

// 3. RecordBindingTaskUPID sets the UPID once; a second record, or a wrong op id, conflicts.
func TestIssuance_RecordBindingTaskUPID(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_record_upid.sqlite"))
	defer s.Close()
	ctx := context.Background()

	tuple := createTestBinding(t, s, "b-upid", 4003, "gen-3")
	now := time.Now().UTC()

	openTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
		BindingID:           "b-upid",
		Expect:              tuple,
		NewState:            "CREATING",
		NewPendingOperation: "create",
		Kind:                "clone",
		Now:                 now,
	})
	if err != nil {
		t.Fatalf("OpenBindingIssuance: %v", err)
	}

	upid := "UPID:pve-node:00001234:00005678:6789abcd:clone:4003:root@pam:"

	// First record succeeds
	recTuple, err := s.RecordBindingTaskUPID(ctx, "b-upid", openTuple.OpID, upid, now)
	if err != nil {
		t.Fatalf("RecordBindingTaskUPID failed: %v", err)
	}
	if recTuple.TaskUPID != upid {
		t.Errorf("TaskUPID = %q, want %q", recTuple.TaskUPID, upid)
	}
	if recTuple.Revision != openTuple.Revision+1 {
		t.Errorf("Revision = %d, want %d", recTuple.Revision, openTuple.Revision+1)
	}

	// Verify persistence in database
	dbTuple, err := s.ReadBindingTuple(ctx, "b-upid")
	if err != nil {
		t.Fatalf("ReadBindingTuple: %v", err)
	}
	if dbTuple != recTuple {
		t.Fatalf("persisted tuple = %+v, want %+v", dbTuple, recTuple)
	}

	// Second record conflicts
	_, err = s.RecordBindingTaskUPID(ctx, "b-upid", openTuple.OpID, "UPID:pve-node:00009999:clone:4003:root@pam:", now)
	if !errors.Is(err, ErrIssuanceConflict) {
		t.Fatalf("expected ErrIssuanceConflict on second record, got %v", err)
	}

	// Wrong op ID conflicts
	_, err = s.RecordBindingTaskUPID(ctx, "b-upid", "wrong-op-id", "UPID:pve-node:00008888:clone:4003:root@pam:", now)
	if !errors.Is(err, ErrIssuanceConflict) {
		t.Fatalf("expected ErrIssuanceConflict on wrong op id, got %v", err)
	}

	// Binding remains unchanged
	after, err := s.ReadBindingTuple(ctx, "b-upid")
	if err != nil {
		t.Fatalf("ReadBindingTuple: %v", err)
	}
	if after != recTuple {
		t.Fatalf("binding changed after conflicting records: got %+v, want %+v", after, recTuple)
	}
}

// 4. S1 settlement: the ledger row has the issued revision, VMID, kind, UPID, outcome and settled_revision = revision before the
// settling UPDATE (OLD.revision, as required by trigger srb_issuance_settled); the binding has no issuance fields afterwards;
// the same UPID cannot settle a second issuance (second open + settle with that UPID fails with the ledger's message, binding unchanged).
func TestIssuance_SettleS1AndUniqueUPID(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_settle_s1.sqlite"))
	defer s.Close()
	ctx := context.Background()

	tuple := createTestBinding(t, s, "b-settle-s1", 4004, "gen-4")
	now := time.Now().UTC()

	openTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
		BindingID:           "b-settle-s1",
		Expect:              tuple,
		NewState:            "CREATING",
		NewPendingOperation: "create",
		Kind:                "clone",
		Now:                 now,
	})
	if err != nil {
		t.Fatalf("OpenBindingIssuance: %v", err)
	}

	upid := "UPID:pve-node:00000001:00000002:clone:4004:root@pam:"
	recTuple, err := s.RecordBindingTaskUPID(ctx, "b-settle-s1", openTuple.OpID, upid, now)
	if err != nil {
		t.Fatalf("RecordBindingTaskUPID: %v", err)
	}

	settleIn := SettleInput{
		BindingID:           "b-settle-s1",
		OpID:                openTuple.OpID,
		Expect:              recTuple,
		Evidence:            Evidence{Kind: "S1", UPID: upid, Node: "pve-node", Outcome: "succeeded"},
		NewState:            "CREATING",
		NewPendingOperation: "create",
		KeepTail:            false,
		Now:                 now,
	}

	settledTuple, err := s.SettleBindingIssuance(ctx, settleIn)
	if err != nil {
		t.Fatalf("SettleBindingIssuance failed: %v", err)
	}

	// Binding has no issuance fields afterwards
	if settledTuple.OpID != "" || settledTuple.OpKind != "" || settledTuple.TaskUPID != "" || settledTuple.OpVMID != 0 || settledTuple.OpIssuedRevision != 0 {
		t.Errorf("settled binding still has issuance fields: %+v", settledTuple)
	}
	if settledTuple.Revision != recTuple.Revision+1 {
		t.Errorf("settled revision = %d, want %d", settledTuple.Revision, recTuple.Revision+1)
	}

	// Verify ledger row
	var rowOpID, rowTableName, rowID, rowGen, rowKind, rowEvidence, rowUPID, rowNode, rowOutcome string
	var rowVMID int
	var rowIssuedRev, rowSettledRev int64
	err = s.db.QueryRowContext(ctx, `SELECT op_id, table_name, row_id, row_generation, kind, vmid, issued_revision, evidence, upid, node, outcome, settled_revision
		FROM session_op_settlements WHERE op_id = ?`, openTuple.OpID).Scan(
		&rowOpID, &rowTableName, &rowID, &rowGen, &rowKind, &rowVMID, &rowIssuedRev, &rowEvidence, &rowUPID, &rowNode, &rowOutcome, &rowSettledRev,
	)
	if err != nil {
		t.Fatalf("query session_op_settlements: %v", err)
	}

	if rowIssuedRev != openTuple.OpIssuedRevision {
		t.Errorf("ledger issued_revision = %d, want %d", rowIssuedRev, openTuple.OpIssuedRevision)
	}
	if rowVMID != 4004 {
		t.Errorf("ledger vmid = %d, want 4004", rowVMID)
	}
	if rowKind != "clone" {
		t.Errorf("ledger kind = %q, want clone", rowKind)
	}
	if rowUPID != upid {
		t.Errorf("ledger upid = %q, want %q", rowUPID, upid)
	}
	if rowOutcome != "succeeded" {
		t.Errorf("ledger outcome = %q, want succeeded", rowOutcome)
	}
	if rowSettledRev != recTuple.Revision {
		t.Errorf("ledger settled_revision = %d, want %d", rowSettledRev, recTuple.Revision)
	}

	// Now try second issuance with the SAME UPID: second open + settle with that UPID fails with the ledger's message, binding unchanged
	openTuple2, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
		BindingID:           "b-settle-s1",
		Expect:              settledTuple,
		NewState:            "CREATING",
		NewPendingOperation: "create",
		Kind:                "config",
		Now:                 now,
	})
	if err != nil {
		t.Fatalf("OpenBindingIssuance 2: %v", err)
	}

	recTuple2, err := s.RecordBindingTaskUPID(ctx, "b-settle-s1", openTuple2.OpID, upid, now)
	if err != nil {
		t.Fatalf("RecordBindingTaskUPID 2: %v", err)
	}

	// Settle with same UPID must fail with ledger's message
	_, err = s.SettleBindingIssuance(ctx, SettleInput{
		BindingID:           "b-settle-s1",
		OpID:                openTuple2.OpID,
		Expect:              recTuple2,
		Evidence:            Evidence{Kind: "S1", UPID: upid, Outcome: "succeeded"},
		NewState:            "CREATING",
		NewPendingOperation: "create",
		KeepTail:            false,
		Now:                 now,
	})
	wantMsg := "schema17: settled issuance or task cannot be replaced"
	if err == nil || !strings.Contains(err.Error(), wantMsg) {
		t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
	}

	// Binding remains unchanged
	after, err := s.ReadBindingTuple(ctx, "b-settle-s1")
	if err != nil {
		t.Fatalf("ReadBindingTuple: %v", err)
	}
	if after != recTuple2 {
		t.Fatalf("binding changed after duplicate UPID settlement: got %+v, want %+v", after, recTuple2)
	}
}

// 5. S0 settlement with succeeded and with rejected; invalid combinations (S1 without UPID, S0 with failed, S0 with a UPID)
// give ErrIssuanceInvalid before any SQL runs.
func TestIssuance_SettleS0AndInvalidCombinations(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_settle_s0.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()

	// Invalid combinations before any SQL runs
	t.Run("invalid_combinations_before_sql", func(t *testing.T) {
		dummyExpect := BindingTuple{ID: "dummy"}

		// S1 without UPID
		_, err := s.SettleBindingIssuance(ctx, SettleInput{
			BindingID: "dummy",
			OpID:      "op-dummy",
			Expect:    dummyExpect,
			Evidence:  Evidence{Kind: "S1", UPID: "", Outcome: "succeeded"},
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Errorf("S1 without UPID: expected ErrIssuanceInvalid, got %v", err)
		}

		// S0 with failed
		_, err = s.SettleBindingIssuance(ctx, SettleInput{
			BindingID: "dummy",
			OpID:      "op-dummy",
			Expect:    dummyExpect,
			Evidence:  Evidence{Kind: "S0", UPID: "", Outcome: "failed"},
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Errorf("S0 with failed: expected ErrIssuanceInvalid, got %v", err)
		}

		// S0 with a UPID
		_, err = s.SettleBindingIssuance(ctx, SettleInput{
			BindingID: "dummy",
			OpID:      "op-dummy",
			Expect:    dummyExpect,
			Evidence:  Evidence{Kind: "S0", UPID: "some-upid", Outcome: "succeeded"},
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Errorf("S0 with UPID: expected ErrIssuanceInvalid, got %v", err)
		}
	})

	// S0 settlement with succeeded
	t.Run("s0_succeeded", func(t *testing.T) {
		tuple := createTestBinding(t, s, "b-s0-succ", 4005, "gen-s0-succ")
		tuple = settleCloneForConfig(t, s, tuple, now)
		openTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-s0-succ",
			Expect:              tuple,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "config",
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("OpenBindingIssuance: %v", err)
		}

		settledTuple, err := s.SettleBindingIssuance(ctx, SettleInput{
			BindingID:           "b-s0-succ",
			OpID:                openTuple.OpID,
			Expect:              openTuple,
			Evidence:            Evidence{Kind: "S0", Outcome: "succeeded"},
			NewState:            "STARTING",
			NewPendingOperation: "start",
			KeepTail:            false,
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("SettleBindingIssuance S0 succeeded failed: %v", err)
		}

		if settledTuple.State != "STARTING" || settledTuple.PendingOperation != "start" {
			t.Errorf("settled state=%q pending=%q, want STARTING / start", settledTuple.State, settledTuple.PendingOperation)
		}

		var count int
		err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ? AND evidence = 'S0' AND outcome = 'succeeded' AND upid IS NULL", openTuple.OpID).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("session_op_settlements S0 count = %d, err = %v", count, err)
		}
	})

	// S0 settlement with rejected
	t.Run("s0_rejected", func(t *testing.T) {
		tuple := createTestBinding(t, s, "b-s0-rej", 4006, "gen-s0-rej")
		tuple = settleCloneForConfig(t, s, tuple, now)
		openTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-s0-rej",
			Expect:              tuple,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "config",
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("OpenBindingIssuance: %v", err)
		}

		settledTuple, err := s.SettleBindingIssuance(ctx, SettleInput{
			BindingID:           "b-s0-rej",
			OpID:                openTuple.OpID,
			Expect:              openTuple,
			Evidence:            Evidence{Kind: "S0", Outcome: "rejected"},
			NewState:            "FAILED",
			NewPendingOperation: "",
			KeepTail:            false,
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("SettleBindingIssuance S0 rejected failed: %v", err)
		}

		if settledTuple.State != "FAILED" || settledTuple.PendingOperation != "" {
			t.Errorf("settled state=%q pending=%q, want FAILED / empty", settledTuple.State, settledTuple.PendingOperation)
		}

		var count int
		err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ? AND evidence = 'S0' AND outcome = 'rejected' AND upid IS NULL", openTuple.OpID).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("session_op_settlements S0 rejected count = %d, err = %v", count, err)
		}
	})
}

// 6. HandoffBindingIssuance for create: clone settled (S1) and config issuance opened in one transaction; force the second
// UPDATE to fail (for example an invalid kind in Next that the database refuses) and show the first issuance is still open and
// the ledger has no row (atomicity).
func TestIssuance_HandoffAndAtomicity(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_handoff.sqlite"))
	defer s.Close()
	ctx := context.Background()

	t.Run("handoff_success", func(t *testing.T) {
		tuple := createTestBinding(t, s, "b-handoff-ok", 4007, "gen-handoff-ok")
		now := time.Now().UTC()

		openTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-handoff-ok",
			Expect:              tuple,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "clone",
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("OpenBindingIssuance: %v", err)
		}

		upid := "UPID:node:10:10:10:clone:4007:root@pam:"
		recTuple, err := s.RecordBindingTaskUPID(ctx, "b-handoff-ok", openTuple.OpID, upid, now)
		if err != nil {
			t.Fatalf("RecordBindingTaskUPID: %v", err)
		}

		handoffTuple, err := s.HandoffBindingIssuance(ctx, HandoffInput{
			Settle: SettleInput{
				BindingID:           "b-handoff-ok",
				OpID:                openTuple.OpID,
				Expect:              recTuple,
				Evidence:            Evidence{Kind: "S1", UPID: upid, Outcome: "succeeded"},
				NewState:            "CREATING",
				NewPendingOperation: "create",
				KeepTail:            false,
				Now:                 now,
			},
			Next: OpenIssuanceInput{
				BindingID:           "b-handoff-ok",
				NewState:            "CREATING",
				NewPendingOperation: "create",
				Kind:                "config",
				Now:                 now,
			},
		})
		if err != nil {
			t.Fatalf("HandoffBindingIssuance failed: %v", err)
		}

		if handoffTuple.OpKind != "config" {
			t.Errorf("handoff OpKind = %q, want config", handoffTuple.OpKind)
		}
		if handoffTuple.Revision != recTuple.Revision+2 {
			t.Errorf("handoff Revision = %d, want %d", handoffTuple.Revision, recTuple.Revision+2)
		}
		if handoffTuple.OpIssuedRevision != handoffTuple.Revision {
			t.Errorf("handoff OpIssuedRevision = %d, want %d", handoffTuple.OpIssuedRevision, handoffTuple.Revision)
		}

		var count int
		err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ? AND kind = 'clone' AND outcome = 'succeeded'", openTuple.OpID).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("session_op_settlements clone count = %d, err = %v", count, err)
		}
	})

	t.Run("handoff_atomic_failure_rolls_back", func(t *testing.T) {
		tuple := createTestBinding(t, s, "b-handoff-fail", 4008, "gen-handoff-fail")
		now := time.Now().UTC()

		// Unresolved network checkpoint causes database trigger srb_destroy_net_hold to refuse destroy
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO session_bootstrap_checkpoints (runtime_binding_id, generation, stage, status, evidence_sha256)
			VALUES ('b-handoff-fail', 'gen-handoff-fail', 'network_enabled', 'INTENT', '')
		`)
		if err != nil {
			t.Fatalf("insert checkpoint: %v", err)
		}

		openTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-handoff-fail",
			Expect:              tuple,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "clone",
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("OpenBindingIssuance: %v", err)
		}

		upid := "UPID:node:11:11:11:clone:4008:root@pam:"
		recTuple, err := s.RecordBindingTaskUPID(ctx, "b-handoff-fail", openTuple.OpID, upid, now)
		if err != nil {
			t.Fatalf("RecordBindingTaskUPID: %v", err)
		}

		// Next kind is destroy, which database refuses due to unresolved network release
		_, err = s.HandoffBindingIssuance(ctx, HandoffInput{
			Settle: SettleInput{
				BindingID:           "b-handoff-fail",
				OpID:                openTuple.OpID,
				Expect:              recTuple,
				Evidence:            Evidence{Kind: "S1", UPID: upid, Outcome: "succeeded"},
				NewState:            "CREATING",
				NewPendingOperation: "create",
				KeepTail:            false,
				Now:                 now,
			},
			Next: OpenIssuanceInput{
				BindingID:           "b-handoff-fail",
				NewState:            "CREATING",
				NewPendingOperation: "create",
				Kind:                "destroy",
				Now:                 now,
			},
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected chain admission to reject destroy after succeeded clone, got: %v", err)
		}

		// First issuance is still open
		after, err := s.ReadBindingTuple(ctx, "b-handoff-fail")
		if err != nil {
			t.Fatalf("ReadBindingTuple: %v", err)
		}
		if after != recTuple {
			t.Fatalf("binding changed after rolled back handoff: got %+v, want %+v", after, recTuple)
		}

		// Ledger has no row
		var count int
		err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ?", openTuple.OpID).Scan(&count)
		if err != nil || count != 0 {
			t.Fatalf("session_op_settlements count = %d, want 0", count)
		}
	})
}

// 6b. HandoffBindingIssuance validates next input upfront: invalid kind and empty pending operation
// return ErrIssuanceInvalid before any transaction starts, leaving the binding row and ledger unchanged.
func TestIssuance_HandoffRejectsInvalidNextInputBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_handoff_invalid.sqlite"))
	defer s.Close()
	ctx := context.Background()

	tuple := createTestBinding(t, s, "b-handoff-inv", 4009, "gen-handoff-inv")
	now := time.Now().UTC()

	openTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
		BindingID:           "b-handoff-inv",
		Expect:              tuple,
		NewState:            "CREATING",
		NewPendingOperation: "create",
		Kind:                "clone",
		Now:                 now,
	})
	if err != nil {
		t.Fatalf("OpenBindingIssuance: %v", err)
	}

	upid := "UPID:node:12:12:12:clone:4009:root@pam:"
	recTuple, err := s.RecordBindingTaskUPID(ctx, "b-handoff-inv", openTuple.OpID, upid, now)
	if err != nil {
		t.Fatalf("RecordBindingTaskUPID: %v", err)
	}

	assertUnchanged := func(label string) {
		t.Helper()
		after, err := s.ReadBindingTuple(ctx, "b-handoff-inv")
		if err != nil {
			t.Fatalf("[%s] ReadBindingTuple: %v", label, err)
		}
		if after != recTuple {
			t.Fatalf("[%s] binding row changed: got %+v, want %+v", label, after, recTuple)
		}
		var count int
		err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ?", openTuple.OpID).Scan(&count)
		if err != nil || count != 0 {
			t.Fatalf("[%s] session_op_settlements count = %d, want 0", label, count)
		}
	}

	// 1. Invalid next kind
	t.Run("invalid_next_kind", func(t *testing.T) {
		_, err := s.HandoffBindingIssuance(ctx, HandoffInput{
			Settle: SettleInput{
				BindingID:           "b-handoff-inv",
				OpID:                openTuple.OpID,
				Expect:              recTuple,
				Evidence:            Evidence{Kind: "S1", UPID: upid, Outcome: "succeeded"},
				NewState:            "CREATING",
				NewPendingOperation: "create",
				KeepTail:            false,
				Now:                 now,
			},
			Next: OpenIssuanceInput{
				BindingID:           "b-handoff-inv",
				NewState:            "CREATING",
				NewPendingOperation: "create",
				Kind:                "bogus-kind",
				Now:                 now,
			},
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid for bogus kind, got %v", err)
		}
		assertUnchanged("invalid_next_kind")
	})

	// 2. Empty next pending operation
	t.Run("empty_next_pending_operation", func(t *testing.T) {
		_, err := s.HandoffBindingIssuance(ctx, HandoffInput{
			Settle: SettleInput{
				BindingID:           "b-handoff-inv",
				OpID:                openTuple.OpID,
				Expect:              recTuple,
				Evidence:            Evidence{Kind: "S1", UPID: upid, Outcome: "succeeded"},
				NewState:            "CREATING",
				NewPendingOperation: "create",
				KeepTail:            false,
				Now:                 now,
			},
			Next: OpenIssuanceInput{
				BindingID:           "b-handoff-inv",
				NewState:            "CREATING",
				NewPendingOperation: "",
				Kind:                "config",
				Now:                 now,
			},
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid for empty pending operation, got %v", err)
		}
		assertUnchanged("empty_next_pending_operation")
	})
}

// 7. the create completion rule: settling config as succeeded and moving to STARTING with pending_operation='start' works
// only when the settled kind is config; moving to STARTING after settling clone is refused by the database
// (create completes only through a settled config).
func TestIssuance_CreateCompletionRule(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_create_complete.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()

	t.Run("settling_clone_cannot_move_to_starting", func(t *testing.T) {
		tuple := createTestBinding(t, s, "b-comp-clone", 4011, "gen-comp-clone")

		openTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-comp-clone",
			Expect:              tuple,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "clone",
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("OpenBindingIssuance: %v", err)
		}

		upid := "UPID:node:20:20:20:clone:4011:root@pam:"
		recTuple, err := s.RecordBindingTaskUPID(ctx, "b-comp-clone", openTuple.OpID, upid, now)
		if err != nil {
			t.Fatalf("RecordBindingTaskUPID: %v", err)
		}

		// Moving to STARTING after settling clone must be refused by the database
		_, err = s.SettleBindingIssuance(ctx, SettleInput{
			BindingID:           "b-comp-clone",
			OpID:                openTuple.OpID,
			Expect:              recTuple,
			Evidence:            Evidence{Kind: "S1", UPID: upid, Outcome: "succeeded"},
			NewState:            "STARTING",
			NewPendingOperation: "start",
			KeepTail:            false,
			Now:                 now,
		})
		wantMsg := "schema17: create completes only through a settled config"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected %q, got: %v", wantMsg, err)
		}

		after, err := s.ReadBindingTuple(ctx, "b-comp-clone")
		if err != nil {
			t.Fatalf("ReadBindingTuple: %v", err)
		}
		if after != recTuple {
			t.Fatalf("binding changed after rejected settle: got %+v, want %+v", after, recTuple)
		}
	})

	t.Run("settling_config_moves_to_starting", func(t *testing.T) {
		tuple := createTestBinding(t, s, "b-comp-cfg", 4012, "gen-comp-cfg")
		tuple = settleCloneForConfig(t, s, tuple, now)

		openTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-comp-cfg",
			Expect:              tuple,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "config",
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("OpenBindingIssuance: %v", err)
		}

		// Settling config as succeeded and moving to STARTING works
		settledTuple, err := s.SettleBindingIssuance(ctx, SettleInput{
			BindingID:           "b-comp-cfg",
			OpID:                openTuple.OpID,
			Expect:              openTuple,
			Evidence:            Evidence{Kind: "S0", Outcome: "succeeded"},
			NewState:            "STARTING",
			NewPendingOperation: "start",
			KeepTail:            false,
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("SettleBindingIssuance: %v", err)
		}

		if settledTuple.State != "STARTING" || settledTuple.PendingOperation != "start" {
			t.Errorf("got state=%q pending=%q, want STARTING / start", settledTuple.State, settledTuple.PendingOperation)
		}
	})
}

// 8. a quarantined binding (foreign_write = 1, set through a pre-17 style write) returns ErrIssuanceQuarantined on open.
func TestIssuance_QuarantinedBinding(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_quarantine.sqlite"))
	defer s.Close()
	ctx := context.Background()

	tuple := createTestBinding(t, s, "b-quar", 4013, "gen-quar")
	if tuple.ForeignWrite {
		t.Fatalf("expected initial ForeignWrite = false, got true")
	}

	// Pre-17 write: UPDATE without advancing revision triggers srb_foreign_mark
	_, err := s.db.ExecContext(ctx, "UPDATE session_runtime_bindings SET state = 'ALLOCATING' WHERE id = 'b-quar'")
	if err != nil {
		t.Fatalf("pre-17 update: %v", err)
	}

	quarTuple, err := s.ReadBindingTuple(ctx, "b-quar")
	if err != nil {
		t.Fatalf("ReadBindingTuple: %v", err)
	}
	if !quarTuple.ForeignWrite {
		t.Fatalf("expected ForeignWrite = true, got false")
	}
	if quarTuple.Revision != tuple.Revision+1 {
		t.Fatalf("expected revision %d after foreign mark, got %d", tuple.Revision+1, quarTuple.Revision)
	}

	// Try to open issuance with pre-quarantine Expect (where ForeignWrite=false)
	_, err = s.OpenBindingIssuance(ctx, OpenIssuanceInput{
		BindingID:           "b-quar",
		Expect:              tuple,
		NewState:            "CREATING",
		NewPendingOperation: "create",
		Kind:                "clone",
		Now:                 time.Now().UTC(),
	})
	if !errors.Is(err, ErrIssuanceQuarantined) {
		t.Fatalf("expected ErrIssuanceQuarantined with pre-quarantine expect, got: %v", err)
	}

	// Try to open issuance with quarTuple
	_, err = s.OpenBindingIssuance(ctx, OpenIssuanceInput{
		BindingID:           "b-quar",
		Expect:              quarTuple,
		NewState:            "CREATING",
		NewPendingOperation: "create",
		Kind:                "clone",
		Now:                 time.Now().UTC(),
	})
	if !errors.Is(err, ErrIssuanceQuarantined) {
		t.Fatalf("expected ErrIssuanceQuarantined with quarantined expect, got: %v", err)
	}
}

// 9. concurrency: two goroutines try to open an issuance with the same Expect; exactly one succeeds.
func TestIssuance_Concurrency(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_concurrency.sqlite"))
	defer s.Close()
	ctx := context.Background()

	tuple := createTestBinding(t, s, "b-conc", 4014, "gen-conc")
	now := time.Now().UTC()

	var wg sync.WaitGroup
	startBarrier := make(chan struct{})

	errs := make([]error, 2)
	tuples := make([]BindingTuple, 2)

	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startBarrier
			in := OpenIssuanceInput{
				BindingID:           "b-conc",
				Expect:              tuple,
				NewState:            "CREATING",
				NewPendingOperation: "create",
				Kind:                "clone",
				Now:                 now,
			}
			tuples[idx], errs[idx] = s.OpenBindingIssuance(ctx, in)
		}(i)
	}

	close(startBarrier)
	wg.Wait()

	successCount := 0
	conflictCount := 0
	for i, err := range errs {
		if err == nil {
			successCount++
			if tuples[i].Revision != tuple.Revision+1 || tuples[i].OpID == "" {
				t.Errorf("unexpected success tuple: %+v", tuples[i])
			}
		} else if errors.Is(err, ErrIssuanceConflict) {
			conflictCount++
		} else {
			t.Errorf("unexpected error: %v", err)
		}
	}

	if successCount != 1 || conflictCount != 1 {
		t.Fatalf("concurrency result: %d successes, %d conflicts; want 1 success, 1 conflict", successCount, conflictCount)
	}
}

// 10. replay: running the sequence twice with the same op-id generator output cannot reuse an op id (ledger primary key).
func TestIssuance_ReplayCannotReuseOpID(t *testing.T) {
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_replay.sqlite"))
	defer s.Close()
	ctx := context.Background()

	fixedOpID := "deadbeefcafebabe0123456789abcdef"
	origOpIDGen := newOperationID
	defer func() { newOperationID = origOpIDGen }()
	newOperationID = func() string { return fixedOpID }

	initialTuple := createTestBinding(t, s, "b-replay", 4015, "gen-replay")
	now := time.Now().UTC()

	// Sequence 1: Open, record UPID, settle
	in1 := OpenIssuanceInput{
		BindingID:           "b-replay",
		Expect:              initialTuple,
		NewState:            "CREATING",
		NewPendingOperation: "create",
		Kind:                "clone",
		Now:                 now,
	}
	openTuple1, err := s.OpenBindingIssuance(ctx, in1)
	if err != nil {
		t.Fatalf("OpenBindingIssuance 1: %v", err)
	}
	if openTuple1.OpID != fixedOpID {
		t.Fatalf("got OpID %q, want %q", openTuple1.OpID, fixedOpID)
	}

	upid1 := "UPID:node:1:1:1:clone:4015:root@pam:"
	recTuple1, err := s.RecordBindingTaskUPID(ctx, "b-replay", fixedOpID, upid1, now)
	if err != nil {
		t.Fatalf("RecordBindingTaskUPID 1: %v", err)
	}

	settleIn1 := SettleInput{
		BindingID:           "b-replay",
		OpID:                fixedOpID,
		Expect:              recTuple1,
		Evidence:            Evidence{Kind: "S1", UPID: upid1, Outcome: "succeeded"},
		NewState:            "CREATING",
		NewPendingOperation: "create",
		KeepTail:            false,
		Now:                 now,
	}
	settledTuple1, err := s.SettleBindingIssuance(ctx, settleIn1)
	if err != nil {
		t.Fatalf("SettleBindingIssuance 1: %v", err)
	}

	// Sequence 2: Try to open again with same fixed OpID (different UPID so UPID conflict doesn't mask op_id conflict)
	in2 := OpenIssuanceInput{
		BindingID:           "b-replay",
		Expect:              settledTuple1,
		NewState:            "CREATING",
		NewPendingOperation: "create",
		Kind:                "config",
		Now:                 now.Add(time.Second),
	}
	openTuple2, err := s.OpenBindingIssuance(ctx, in2)
	if err != nil {
		t.Fatalf("OpenBindingIssuance 2: %v", err)
	}
	if openTuple2.OpID != fixedOpID {
		t.Fatalf("got OpID %q, want %q", openTuple2.OpID, fixedOpID)
	}

	upid2 := "UPID:node:2:2:2:config:4015:root@pam:"
	recTuple2, err := s.RecordBindingTaskUPID(ctx, "b-replay", fixedOpID, upid2, now.Add(time.Second))
	if err != nil {
		t.Fatalf("RecordBindingTaskUPID 2: %v", err)
	}

	settleIn2 := SettleInput{
		BindingID:           "b-replay",
		OpID:                fixedOpID,
		Expect:              recTuple2,
		Evidence:            Evidence{Kind: "S1", UPID: upid2, Outcome: "succeeded"},
		NewState:            "STARTING",
		NewPendingOperation: "start",
		KeepTail:            false,
		Now:                 now.Add(time.Second),
	}
	_, err = s.SettleBindingIssuance(ctx, settleIn2)
	if err == nil {
		t.Fatalf("expected duplicate op_id settlement to fail, got nil")
	}
	wantMsg := "schema17: settled issuance or task cannot be replaced"
	if !strings.Contains(err.Error(), wantMsg) && !strings.Contains(err.Error(), "UNIQUE constraint failed") {
		t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
	}

	// Binding must remain unchanged (still open issuance 2)
	after, err := s.ReadBindingTuple(ctx, "b-replay")
	if err != nil {
		t.Fatalf("ReadBindingTuple: %v", err)
	}
	if after != recTuple2 {
		t.Fatalf("binding changed after rejected duplicate op_id settlement: got %+v, want %+v", after, recTuple2)
	}
}

// 11. Write lock taken up front: while one goroutine holds an open issuance transaction
// between its read and its write, a second OpenBindingIssuance on another binding waits and succeeds.
func TestIssuance_WriteLockTakenUpFront(t *testing.T) {
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_write_lock_upfront.sqlite"))
	defer s.Close()
	s.db.SetMaxOpenConns(10)
	s.db.SetMaxIdleConns(10)
	ctx := context.Background()

	initial1 := createTestBinding(t, s, "b-lock-1", 4021, "gen-1")
	initial2 := createTestBinding(t, s, "b-lock-2", 4022, "gen-1")

	readDone := make(chan struct{})
	unblockWrite := make(chan struct{})

	var hookOnce sync.Once
	issuanceAfterReadHook = func() {
		hookOnce.Do(func() {
			close(readDone)
			<-unblockWrite
		})
	}
	defer func() {
		issuanceAfterReadHook = nil
	}()

	var (
		tuple1 BindingTuple
		err1   error
		wg1    sync.WaitGroup
	)
	wg1.Add(1)
	go func() {
		defer wg1.Done()
		tuple1, err1 = s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-lock-1",
			Expect:              initial1,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "clone",
			Now:                 time.Now().UTC(),
		})
	}()

	// Wait for goroutine 1 to acquire the write lock and read the tuple.
	select {
	case <-readDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("goroutine 1 timed out before reaching hook")
	}

	// Goroutine 2 attempts OpenBindingIssuance on another binding.
	// Because Goroutine 1 holds BEGIN IMMEDIATE, Goroutine 2 must wait for the lock.
	done2 := make(chan struct{})
	var (
		tuple2 BindingTuple
		err2   error
	)
	go func() {
		defer close(done2)
		tuple2, err2 = s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-lock-2",
			Expect:              initial2,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "clone",
			Now:                 time.Now().UTC(),
		})
	}()

	// Ensure goroutine 2 has had time to start and blocked on BEGIN IMMEDIATE.
	time.Sleep(50 * time.Millisecond)
	select {
	case <-done2:
		t.Fatalf("goroutine 2 completed while goroutine 1 held transaction; expected it to wait")
	default:
	}

	// Unblock goroutine 1's write.
	close(unblockWrite)
	wg1.Wait()

	// Wait for goroutine 2 to complete.
	select {
	case <-done2:
	case <-time.After(5 * time.Second):
		t.Fatalf("goroutine 2 timed out waiting for write lock")
	}

	if err1 != nil {
		t.Fatalf("goroutine 1 OpenBindingIssuance failed: %v", err1)
	}
	if err2 != nil {
		t.Fatalf("goroutine 2 OpenBindingIssuance failed: %v", err2)
	}

	if tuple1.Revision != initial1.Revision+1 || tuple1.OpID == "" {
		t.Errorf("unexpected tuple1: %+v", tuple1)
	}
	if tuple2.Revision != initial2.Revision+1 || tuple2.OpID == "" {
		t.Errorf("unexpected tuple2: %+v", tuple2)
	}
}

// 12. 16 concurrent writers on distinct bindings all succeed;
// 16 concurrent writers on one shared binding with same Expect: exactly one succeeds, 15 get ErrIssuanceConflict.
func TestIssuance_ManyConcurrentWritersNoBusyErrors(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "test_many_concurrent_writers.sqlite")
	s := openMigrated17Store(t, path)
	defer func() { _ = s.Close() }()
	// SQLite does not queue writers, so on a slow disk one of them can lose every
	// try for the usual 5 s. The wait is long here because the test is about
	// writers that fail without waiting, as a lock upgrade does.
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout%3d60000&_pragma=foreign_keys%3d1")
	if err != nil {
		t.Fatal(err)
	}
	s.db = db
	s.db.SetMaxOpenConns(20)
	s.db.SetMaxIdleConns(20)
	ctx := context.Background()

	const count = 16

	t.Run("DistinctBindings", func(t *testing.T) {
		var (
			initials [count]BindingTuple
			tuples   [count]BindingTuple
			errs     [count]error
			wg       sync.WaitGroup
		)
		for i := 0; i < count; i++ {
			initials[i] = createTestBinding(t, s, fmt.Sprintf("b-distinct-%d", i), 4100+i, "gen-1")
		}

		startGate := make(chan struct{})
		wg.Add(count)
		for i := 0; i < count; i++ {
			idx := i
			go func() {
				defer wg.Done()
				<-startGate
				tuples[idx], errs[idx] = s.OpenBindingIssuance(ctx, OpenIssuanceInput{
					BindingID:           initials[idx].ID,
					Expect:              initials[idx],
					NewState:            "CREATING",
					NewPendingOperation: "create",
					Kind:                "clone",
					Now:                 time.Now().UTC(),
				})
			}()
		}

		close(startGate)
		wg.Wait()

		for i := 0; i < count; i++ {
			if errs[i] != nil {
				t.Errorf("writer %d failed: %v", i, errs[i])
			}
			if tuples[i].Revision != initials[i].Revision+1 {
				t.Errorf("writer %d revision = %d, want %d", i, tuples[i].Revision, initials[i].Revision+1)
			}
			if tuples[i].OpID == "" {
				t.Errorf("writer %d OpID is empty", i)
			}
		}
	})

	t.Run("SharedBinding", func(t *testing.T) {
		shared := createTestBinding(t, s, "b-shared-race", 4200, "gen-1")
		var (
			tuples [count]BindingTuple
			errs   [count]error
			wg     sync.WaitGroup
		)

		startGate := make(chan struct{})
		wg.Add(count)
		for i := 0; i < count; i++ {
			idx := i
			go func() {
				defer wg.Done()
				<-startGate
				tuples[idx], errs[idx] = s.OpenBindingIssuance(ctx, OpenIssuanceInput{
					BindingID:           shared.ID,
					Expect:              shared,
					NewState:            "CREATING",
					NewPendingOperation: "create",
					Kind:                "clone",
					Now:                 time.Now().UTC(),
				})
			}()
		}

		close(startGate)
		wg.Wait()

		successCount := 0
		conflictCount := 0
		for i := 0; i < count; i++ {
			if errs[i] == nil {
				successCount++
				if tuples[i].Revision != shared.Revision+1 {
					t.Errorf("winner revision = %d, want %d", tuples[i].Revision, shared.Revision+1)
				}
				if tuples[i].OpID == "" {
					t.Errorf("winner OpID is empty")
				}
			} else if errors.Is(errs[i], ErrIssuanceConflict) {
				conflictCount++
			} else {
				t.Errorf("writer %d failed with unexpected error (wanted ErrIssuanceConflict): %v", i, errs[i])
			}
			if errs[i] != nil && (strings.Contains(strings.ToLower(errs[i].Error()), "busy") || strings.Contains(strings.ToLower(errs[i].Error()), "locked")) {
				t.Errorf("writer %d failed with busy/locked error: %v", i, errs[i])
			}
		}

		if successCount != 1 {
			t.Errorf("successCount = %d, want 1", successCount)
		}
		if conflictCount != count-1 {
			t.Errorf("conflictCount = %d, want %d", conflictCount, count-1)
		}

		finalTuple, err := s.ReadBindingTuple(ctx, shared.ID)
		if err != nil {
			t.Fatalf("ReadBindingTuple after shared race: %v", err)
		}
		if finalTuple.Revision != shared.Revision+1 {
			t.Errorf("final revision = %d, want %d", finalTuple.Revision, shared.Revision+1)
		}
		if finalTuple.OpID == "" {
			t.Errorf("final OpID is empty")
		}
	})
}

// TestReview4BindingCloneReplay verifies:
//  1. clone replay: open clone -> settle succeeded (S1) -> open clone again for the same binding+generation must fail;
//     then open config must succeed (the permitted continuation).
//  3. failed (not rejected) clone remains retryable: settle clone S1/failed -> open clone again must succeed.
func TestReview4BindingCloneReplay(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_clone_replay.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()

	t.Run("succeeded_clone_blocks_replay_allows_config", func(t *testing.T) {
		initialTuple := createTestBinding(t, s, "b-clone-replay", 4301, "gen-1")
		openTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-clone-replay",
			Expect:              initialTuple,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "clone",
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("OpenBindingIssuance clone: %v", err)
		}

		upid := "UPID:pve-node:00010001:00020002:00030003:clone:4301:root@pam:"
		recTuple, err := s.RecordBindingTaskUPID(ctx, "b-clone-replay", openTuple.OpID, upid, now)
		if err != nil {
			t.Fatalf("RecordBindingTaskUPID: %v", err)
		}

		settledTuple, err := s.SettleBindingIssuance(ctx, SettleInput{
			BindingID:           "b-clone-replay",
			OpID:                openTuple.OpID,
			Expect:              recTuple,
			Evidence:            Evidence{Kind: "S1", UPID: upid, Outcome: "succeeded"},
			NewState:            "UNKNOWN",
			NewPendingOperation: "create",
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("SettleBindingIssuance clone succeeded: %v", err)
		}

		// Replay clone for same binding and generation must fail
		_, err = s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-clone-replay",
			Expect:              settledTuple,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "clone",
			Now:                 now,
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("replaying succeeded clone: expected ErrIssuanceInvalid, got %v", err)
		}

		// Verify database row is unchanged
		dbTuple, err := s.ReadBindingTuple(ctx, "b-clone-replay")
		if err != nil {
			t.Fatalf("ReadBindingTuple: %v", err)
		}
		if dbTuple != settledTuple {
			t.Fatalf("binding changed after forbidden clone replay: got %+v, want %+v", dbTuple, settledTuple)
		}

		// Permitted continuation: opening config must succeed
		openCfgTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-clone-replay",
			Expect:              settledTuple,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "config",
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("opening config continuation failed: %v", err)
		}
		if openCfgTuple.OpKind != "config" {
			t.Errorf("OpKind = %q, want config", openCfgTuple.OpKind)
		}
		if openCfgTuple.Revision != settledTuple.Revision+1 {
			t.Errorf("Revision = %d, want %d", openCfgTuple.Revision, settledTuple.Revision+1)
		}
	})

	t.Run("failed_clone_remains_retryable", func(t *testing.T) {
		initialTuple := createTestBinding(t, s, "b-clone-fail-retry", 4302, "gen-1")
		openTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-clone-fail-retry",
			Expect:              initialTuple,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "clone",
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("OpenBindingIssuance clone: %v", err)
		}

		upid := "UPID:pve-node:00010002:00020003:00030004:clone:4302:root@pam:"
		recTuple, err := s.RecordBindingTaskUPID(ctx, "b-clone-fail-retry", openTuple.OpID, upid, now)
		if err != nil {
			t.Fatalf("RecordBindingTaskUPID: %v", err)
		}

		settledTuple, err := s.SettleBindingIssuance(ctx, SettleInput{
			BindingID:           "b-clone-fail-retry",
			OpID:                openTuple.OpID,
			Expect:              recTuple,
			Evidence:            Evidence{Kind: "S1", UPID: upid, Outcome: "failed"},
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("SettleBindingIssuance clone failed: %v", err)
		}

		// Retrying clone on failed outcome must succeed
		retryTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-clone-fail-retry",
			Expect:              settledTuple,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "clone",
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("retrying clone after failure failed: %v", err)
		}
		if retryTuple.OpKind != "clone" {
			t.Errorf("OpKind = %q, want clone", retryTuple.OpKind)
		}
		if retryTuple.Revision != settledTuple.Revision+1 {
			t.Errorf("Revision = %d, want %d", retryTuple.Revision, settledTuple.Revision+1)
		}
	})
}

// TestReview4BindingConfigRejected verifies:
//  2. rejected config: settle config as S0/rejected while requesting NewState CREATING (or any non-FAILED state) must
//     fail with no write and no ledger row; settling with NewState FAILED succeeds.
func TestReview4BindingConfigRejected(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_cfg_rejected.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()

	initialTuple := createTestBinding(t, s, "b-cfg-rej", 4303, "gen-1")
	initialTuple = settleCloneForConfig(t, s, initialTuple, now)
	openTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
		BindingID:           "b-cfg-rej",
		Expect:              initialTuple,
		NewState:            "CREATING",
		NewPendingOperation: "create",
		Kind:                "config",
		Now:                 now,
	})
	if err != nil {
		t.Fatalf("OpenBindingIssuance config: %v", err)
	}

	// 1. Settling config as S0/rejected while requesting NewState CREATING must fail
	_, err = s.SettleBindingIssuance(ctx, SettleInput{
		BindingID:           "b-cfg-rej",
		OpID:                openTuple.OpID,
		Expect:              openTuple,
		Evidence:            Evidence{Kind: "S0", Outcome: "rejected"},
		NewState:            "CREATING",
		NewPendingOperation: "create",
		Now:                 now,
	})
	if !errors.Is(err, ErrIssuanceInvalid) {
		t.Fatalf("settling rejected config with CREATING: expected ErrIssuanceInvalid, got %v", err)
	}

	// Verify no write to binding
	dbTuple, err := s.ReadBindingTuple(ctx, "b-cfg-rej")
	if err != nil {
		t.Fatalf("ReadBindingTuple: %v", err)
	}
	if dbTuple != openTuple {
		t.Fatalf("binding changed after invalid rejected settlement: got %+v, want %+v", dbTuple, openTuple)
	}

	// Verify no ledger row was written
	var count int
	err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ?", openTuple.OpID).Scan(&count)
	if err != nil || count != 0 {
		t.Fatalf("ledger row count = %d, want 0", count)
	}

	// 2. Settling config as S0/rejected with NewState FAILED succeeds
	settledTuple, err := s.SettleBindingIssuance(ctx, SettleInput{
		BindingID:           "b-cfg-rej",
		OpID:                openTuple.OpID,
		Expect:              openTuple,
		Evidence:            Evidence{Kind: "S0", Outcome: "rejected"},
		NewState:            "FAILED",
		NewPendingOperation: "",
		Now:                 now,
	})
	if err != nil {
		t.Fatalf("settling rejected config with FAILED failed: %v", err)
	}
	if settledTuple.State != "FAILED" || settledTuple.PendingOperation != "" {
		t.Errorf("settled tuple = state %q pending %q, want FAILED / empty", settledTuple.State, settledTuple.PendingOperation)
	}

	// Verify ledger row was written
	err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ? AND outcome = 'rejected'", openTuple.OpID).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("ledger row count = %d, want 1", count)
	}
}

// TestReview4ConfigRetryAfterRejection verifies:
// After settling config as rejected (S0), open config and open clone for the same binding+generation must fail.
func TestReview4ConfigRetryAfterRejection(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_cfg_retry_rej.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()

	initialTuple := createTestBinding(t, s, "b-retry-rej", 4304, "gen-1")
	initialTuple = settleCloneForConfig(t, s, initialTuple, now)
	openTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
		BindingID:           "b-retry-rej",
		Expect:              initialTuple,
		NewState:            "CREATING",
		NewPendingOperation: "create",
		Kind:                "config",
		Now:                 now,
	})
	if err != nil {
		t.Fatalf("OpenBindingIssuance config: %v", err)
	}

	settledTuple, err := s.SettleBindingIssuance(ctx, SettleInput{
		BindingID:           "b-retry-rej",
		OpID:                openTuple.OpID,
		Expect:              openTuple,
		Evidence:            Evidence{Kind: "S0", Outcome: "rejected"},
		NewState:            "FAILED",
		NewPendingOperation: "",
		Now:                 now,
	})
	if err != nil {
		t.Fatalf("settle config rejected: %v", err)
	}

	// Opening config again must fail
	_, err = s.OpenBindingIssuance(ctx, OpenIssuanceInput{
		BindingID:           "b-retry-rej",
		Expect:              settledTuple,
		NewState:            "CREATING",
		NewPendingOperation: "create",
		Kind:                "config",
		Now:                 now,
	})
	if !errors.Is(err, ErrIssuanceInvalid) {
		t.Fatalf("opening config after rejection: expected ErrIssuanceInvalid, got %v", err)
	}

	// Opening clone must also fail
	_, err = s.OpenBindingIssuance(ctx, OpenIssuanceInput{
		BindingID:           "b-retry-rej",
		Expect:              settledTuple,
		NewState:            "CREATING",
		NewPendingOperation: "create",
		Kind:                "clone",
		Now:                 now,
	})
	if !errors.Is(err, ErrIssuanceInvalid) {
		t.Fatalf("opening clone after rejection: expected ErrIssuanceInvalid, got %v", err)
	}

	// Verify database row remains unchanged in FAILED state
	dbTuple, err := s.ReadBindingTuple(ctx, "b-retry-rej")
	if err != nil {
		t.Fatalf("ReadBindingTuple: %v", err)
	}
	if dbTuple != settledTuple {
		t.Fatalf("binding changed after rejected retry attempts: got %+v, want %+v", dbTuple, settledTuple)
	}
}

// TestReview4HandoffConfigRejected verifies:
// 4. Handoff path: handoff whose settle is config/S0-rejected must resolve to FAILED and must not open the next issuance.
func TestReview4HandoffConfigRejected(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_handoff_cfg_rej.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()

	t.Run("handoff_config_rejected_resolves_to_failed_without_next_issuance", func(t *testing.T) {
		initialTuple := createTestBinding(t, s, "b-handoff-rej-ok", 4305, "gen-1")
		initialTuple = settleCloneForConfig(t, s, initialTuple, now)
		openTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-handoff-rej-ok",
			Expect:              initialTuple,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "config",
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("OpenBindingIssuance config: %v", err)
		}

		handoffTuple, err := s.HandoffBindingIssuance(ctx, HandoffInput{
			Settle: SettleInput{
				BindingID:           "b-handoff-rej-ok",
				OpID:                openTuple.OpID,
				Expect:              openTuple,
				Evidence:            Evidence{Kind: "S0", Outcome: "rejected"},
				NewState:            "FAILED",
				NewPendingOperation: "",
				Now:                 now,
			},
			Next: OpenIssuanceInput{
				BindingID:           "b-handoff-rej-ok",
				NewState:            "STARTING",
				NewPendingOperation: "start",
				Kind:                "start",
				Now:                 now,
			},
		})
		if err != nil {
			t.Fatalf("HandoffBindingIssuance config rejected failed: %v", err)
		}

		if handoffTuple.State != "FAILED" || handoffTuple.PendingOperation != "" {
			t.Errorf("handoffTuple state = %q pending = %q, want FAILED / empty", handoffTuple.State, handoffTuple.PendingOperation)
		}
		if handoffTuple.OpID != "" {
			t.Errorf("handoffTuple OpID = %q, want empty (next issuance must not be opened)", handoffTuple.OpID)
		}

		dbTuple, err := s.ReadBindingTuple(ctx, "b-handoff-rej-ok")
		if err != nil {
			t.Fatalf("ReadBindingTuple: %v", err)
		}
		if dbTuple != handoffTuple {
			t.Fatalf("persisted tuple = %+v, want %+v", dbTuple, handoffTuple)
		}

		var count int
		err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ? AND outcome = 'rejected'", openTuple.OpID).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("ledger row count = %d, want 1", count)
		}
	})

	t.Run("handoff_config_rejected_with_non_failed_state_refused_before_write", func(t *testing.T) {
		initialTuple := createTestBinding(t, s, "b-handoff-rej-bad", 4306, "gen-1")
		initialTuple = settleCloneForConfig(t, s, initialTuple, now)
		openTuple, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID:           "b-handoff-rej-bad",
			Expect:              initialTuple,
			NewState:            "CREATING",
			NewPendingOperation: "create",
			Kind:                "config",
			Now:                 now,
		})
		if err != nil {
			t.Fatalf("OpenBindingIssuance config: %v", err)
		}

		_, err = s.HandoffBindingIssuance(ctx, HandoffInput{
			Settle: SettleInput{
				BindingID:           "b-handoff-rej-bad",
				OpID:                openTuple.OpID,
				Expect:              openTuple,
				Evidence:            Evidence{Kind: "S0", Outcome: "rejected"},
				NewState:            "CREATING",
				NewPendingOperation: "create",
				Now:                 now,
			},
			Next: OpenIssuanceInput{
				BindingID:           "b-handoff-rej-bad",
				NewState:            "STARTING",
				NewPendingOperation: "start",
				Kind:                "start",
				Now:                 now,
			},
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid for non-FAILED state in handoff rejected config, got %v", err)
		}

		dbTuple, err := s.ReadBindingTuple(ctx, "b-handoff-rej-bad")
		if err != nil {
			t.Fatalf("ReadBindingTuple: %v", err)
		}
		if dbTuple != openTuple {
			t.Fatalf("binding changed after invalid handoff: got %+v, want %+v", dbTuple, openTuple)
		}

		var count int
		err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ?", openTuple.OpID).Scan(&count)
		if err != nil || count != 0 {
			t.Fatalf("ledger row count = %d, want 0", count)
		}
	})
}

func TestReview5_ConfigRequiresSucceededClone(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "review5-config-no-clone.sqlite"))
	defer s.Close()
	ctx := context.Background()
	before := createTestBinding(t, s, "b-no-clone", 4391, "gen-1")
	got, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: before.ID, Expect: before, NewState: "CREATING", NewPendingOperation: "create", Kind: "config"})
	if !errors.Is(err, ErrIssuanceInvalid) {
		t.Fatalf("config without succeeded clone admitted: kind=%q revision=%d err=%v", got.OpKind, got.Revision, err)
	}
	after, err := s.ReadBindingTuple(ctx, before.ID)
	if err != nil || after != before {
		t.Fatalf("rejected open mutated tuple: after=%+v err=%v", after, err)
	}
}

func TestReview5_ReplacementConfigLedgerBlocksReplay(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"succeeded", "failed", "rejected"} {
		t.Run(outcome, func(t *testing.T) {
			s := openMigrated17Store(t, filepath.Join(t.TempDir(), "replacement-config.sqlite"))
			defer s.Close()
			ctx := context.Background()
			now := time.Now().UTC()
			binding := settleCloneForConfig(t, s, createTestBinding(t, s, "b-replacement-config", 4398, "gen-1"), now)
			evidence := "S0"
			var upid any
			if outcome == "failed" {
				evidence, upid = "S1", "UPID:node:99:99:99:config:4398:root@pam:"
			}
			if _, err := s.db.ExecContext(ctx, `INSERT INTO session_op_settlements
				(op_id, table_name, row_id, row_generation, kind, vmid, issued_revision, evidence, upid, outcome, settled_revision, settled_at)
				VALUES ('replacement-config', 'session_runtime_replacements', ?, ?, 'config', ?, 1, ?, ?, ?, 1, ?)`,
				binding.ID, binding.Generation, binding.VMID, evidence, upid, outcome, formatSessionTime(now)); err != nil {
				t.Fatal(err)
			}
			if _, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: binding.ID, Expect: binding, Kind: "config", NewState: "CREATING", NewPendingOperation: "create", Now: now}); !errors.Is(err, ErrIssuanceInvalid) {
				t.Fatalf("replacement config outcome %s must block replay: %v", outcome, err)
			}
			after, err := s.ReadBindingTuple(ctx, binding.ID)
			if err != nil || after != binding {
				t.Fatalf("rejected replay changed binding: %+v, %v", after, err)
			}
		})
	}
}

func TestReview5_HandoffEnforcesChainAndRollsBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, outcome, next string }{
		{"succeeded_clone_cannot_replay_clone", "succeeded", "clone"},
		{"failed_clone_cannot_open_config", "failed", "config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openMigrated17Store(t, filepath.Join(t.TempDir(), "review5-handoff.sqlite"))
			defer s.Close()
			ctx := context.Background()
			before := createTestBinding(t, s, "b-chain", 4392, "gen-1")
			opened, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: before.ID, Expect: before, NewState: "CREATING", NewPendingOperation: "create", Kind: "clone"})
			if err != nil {
				t.Fatal(err)
			}
			const upid = "UPID:node:20:20:20:clone:4392:root@pam:"
			opened, err = s.RecordBindingTaskUPID(ctx, before.ID, opened.OpID, upid, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.HandoffBindingIssuance(ctx, HandoffInput{
				Settle: SettleInput{BindingID: before.ID, OpID: opened.OpID, Expect: opened, Evidence: Evidence{Kind: "S1", UPID: upid, Outcome: tc.outcome}, NewState: "CREATING", NewPendingOperation: "create"},
				Next:   OpenIssuanceInput{BindingID: before.ID, Kind: tc.next, NewState: "CREATING", NewPendingOperation: "create"},
			})
			if !errors.Is(err, ErrIssuanceInvalid) {
				t.Fatalf("illegal handoff admitted: outcome=%s next=%s gotKind=%s err=%v", tc.outcome, tc.next, got.OpKind, err)
			}
			after, err := s.ReadBindingTuple(ctx, before.ID)
			if err != nil || after != opened {
				t.Fatalf("rejected handoff changed tuple: after=%+v err=%v", after, err)
			}
			var n int
			if err := s.db.QueryRow("SELECT count(*) FROM session_op_settlements WHERE op_id=?", opened.OpID).Scan(&n); err != nil || n != 0 {
				t.Fatalf("rejected handoff settlement count=%d err=%v", n, err)
			}
		})
	}
}

func TestReview5_ConfigFailedLedgerCannotBeReissued(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "review5-config-failed.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now()
	b := createTestBinding(t, s, "b-config-failed", 4393, "gen-1")
	clone, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: b.ID, Expect: b, NewState: "CREATING", NewPendingOperation: "create", Kind: "clone", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	const cloneUPID = "UPID:node:21:21:21:clone:4393:root@pam:"
	clone, err = s.RecordBindingTaskUPID(ctx, b.ID, clone.OpID, cloneUPID, now)
	if err != nil {
		t.Fatal(err)
	}
	config, err := s.HandoffBindingIssuance(ctx, HandoffInput{
		Settle: SettleInput{BindingID: b.ID, OpID: clone.OpID, Expect: clone, Evidence: Evidence{Kind: "S1", UPID: cloneUPID, Outcome: "succeeded"}, NewState: "CREATING", NewPendingOperation: "create", Now: now},
		Next:   OpenIssuanceInput{BindingID: b.ID, Kind: "config", NewState: "CREATING", NewPendingOperation: "create", Now: now},
	})
	if err != nil {
		t.Fatal(err)
	}
	const configUPID = "UPID:node:22:22:22:config:4393:root@pam:"
	config, err = s.RecordBindingTaskUPID(ctx, b.ID, config.OpID, configUPID, now)
	if err != nil {
		t.Fatal(err)
	}
	settled, err := s.SettleBindingIssuance(ctx, SettleInput{BindingID: b.ID, OpID: config.OpID, Expect: config, Evidence: Evidence{Kind: "S1", UPID: configUPID, Outcome: "failed"}, NewState: "UNKNOWN", NewPendingOperation: "create", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: b.ID, Expect: settled, Kind: "config", NewState: "CREATING", NewPendingOperation: "create", Now: now})
	if !errors.Is(err, ErrIssuanceInvalid) {
		t.Fatalf("config with prior failed ledger row reissued: gotKind=%s err=%v", got.OpKind, err)
	}
}

func TestReview5_SucceededConfigCanHandoffToStart(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "review5-config-to-start.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()
	binding := createTestBinding(t, s, "b-config-to-start", 4395, "gen-1")
	binding = settleCloneForConfig(t, s, binding, now)
	config, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: binding.ID, Expect: binding, NewState: "CREATING", NewPendingOperation: "create", Kind: "config", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.HandoffBindingIssuance(ctx, HandoffInput{
		Settle: SettleInput{BindingID: binding.ID, OpID: config.OpID, Expect: config, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewState: "STARTING", NewPendingOperation: "start", Now: now},
		Next:   OpenIssuanceInput{BindingID: binding.ID, Kind: "start", NewState: "STARTING", NewPendingOperation: "start", Now: now},
	})
	if err != nil {
		t.Fatalf("succeeded config to start handoff: %v", err)
	}
	if got.OpKind != "start" || got.State != "STARTING" || got.PendingOperation != "start" {
		t.Fatalf("handoff tuple=%+v; want open start in STARTING", got)
	}
}

func TestReview5_CompletedCreateAllowsStopAndDestroy(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"stop", "destroy"} {
		t.Run(kind, func(t *testing.T) {
			s := openMigrated17Store(t, filepath.Join(t.TempDir(), "review5-completed-create-"+kind+".sqlite"))
			defer s.Close()
			ctx := context.Background()
			now := time.Now().UTC()
			binding := createTestBinding(t, s, "b-completed-create-"+kind, 4396, "gen-1")
			binding = settleCloneForConfig(t, s, binding, now)
			config, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: binding.ID, Expect: binding, NewState: "CREATING", NewPendingOperation: "create", Kind: "config", Now: now})
			if err != nil {
				t.Fatal(err)
			}
			started, err := s.HandoffBindingIssuance(ctx, HandoffInput{
				Settle: SettleInput{BindingID: binding.ID, OpID: config.OpID, Expect: config, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewState: "STARTING", NewPendingOperation: "start", Now: now},
				Next:   OpenIssuanceInput{BindingID: binding.ID, Kind: "start", NewState: "STARTING", NewPendingOperation: "start", Now: now},
			})
			if err != nil {
				t.Fatal(err)
			}
			settled, err := s.SettleBindingIssuance(ctx, SettleInput{BindingID: binding.ID, OpID: started.OpID, Expect: started, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewState: "READY", Now: now})
			if err != nil {
				t.Fatal(err)
			}
			newState, pending := "STOPPING", "stop"
			if kind == "destroy" {
				newState, pending = "DELETING", "delete"
			}
			got, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: binding.ID, Expect: settled, Kind: kind, NewState: newState, NewPendingOperation: pending, Now: now})
			if err != nil {
				t.Fatalf("open %s after completed create: %v", kind, err)
			}
			if got.OpKind != kind || got.PendingOperation != pending || got.State != newState {
				t.Fatalf("opened tuple=%+v; want %s issuance", got, kind)
			}
		})
	}
}

func TestReview5_RejectedConfigAllowsFailedCleanup(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "review5-rejected-config-cleanup.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()
	binding := createTestBinding(t, s, "b-rejected-config-cleanup", 4397, "gen-1")
	binding = settleCloneForConfig(t, s, binding, now)
	config, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: binding.ID, Expect: binding, NewState: "CREATING", NewPendingOperation: "create", Kind: "config", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	failed, err := s.SettleBindingIssuance(ctx, SettleInput{BindingID: binding.ID, OpID: config.OpID, Expect: config, Evidence: Evidence{Kind: "S0", Outcome: "rejected"}, NewState: "FAILED", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: binding.ID, Expect: failed, Kind: "destroy", NewState: "DELETING", NewPendingOperation: "delete", Now: now})
	if err != nil {
		t.Fatalf("open cleanup after rejected config: %v", err)
	}
	if got.OpKind != "destroy" || got.State != "DELETING" || got.PendingOperation != "delete" {
		t.Fatalf("cleanup tuple=%+v; want destroy issuance in DELETING", got)
	}
}

func TestReview5_ReplacementCloneProofRequiresCompleteLinkedRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state  string
		foreignWrite bool
		mismatchVMID bool
		ledgerOnly   bool
		wantAdmit    bool
	}{
		{name: "complete_exact_link", state: "COMPLETE", wantAdmit: true},
		{name: "intent_does_not_prove_clone", state: "INTENT"},
		{name: "quarantined_complete_does_not_prove_clone", state: "COMPLETE", foreignWrite: true},
		{name: "mismatched_target_vmid_does_not_prove_clone", state: "COMPLETE", mismatchVMID: true},
		{name: "replacement_ledger_without_complete_row_does_not_prove_clone", ledgerOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openMigrated17Store(t, filepath.Join(t.TempDir(), "review5-replacement-proof.sqlite"))
			defer s.Close()
			ctx := context.Background()
			now := time.Now().UTC()
			binding := createTestBinding(t, s, "b-replacement-proof", 4394, "gen-target")
			if !tc.ledgerOnly {
				targetVMID := binding.VMID
				if tc.mismatchVMID {
					targetVMID++
				}
				var completedAt any
				if tc.state == "COMPLETE" {
					completedAt = formatSessionTime(now)
				}
				_, err := s.db.ExecContext(ctx, `INSERT INTO session_runtime_replacements (
					runtime_binding_id, session_id, epoch_id, vmid, source_generation, target_generation,
					workspace_volume_id, state, created_at, completed_at, target_vmid, phase,
					target_workspace_volume_id, revision, foreign_write
				) VALUES (?, ?, ?, ?, 'gen-source', 'gen-target', 'pool:ws-source', ?, ?, ?, ?, 'destroy_requested', 'pool:ws-target', 1, ?)`,
					binding.ID, binding.SessionID, binding.EpochID, binding.VMID, tc.state,
					formatSessionTime(now), completedAt, targetVMID, boolInt(tc.foreignWrite))
				if err != nil {
					t.Fatalf("insert replacement fixture: %v", err)
				}
			} else {
				_, err := s.db.ExecContext(ctx, `INSERT INTO session_op_settlements (
					op_id, table_name, row_id, row_generation, kind, vmid, issued_revision,
					evidence, upid, outcome, settled_revision, settled_at
				) VALUES ('replacement-clone-only', 'session_runtime_replacements', ?, ?, 'clone', ?, 1, 'S0', NULL, 'succeeded', 1, ?)`,
					binding.ID, binding.Generation, binding.VMID, formatSessionTime(now))
				if err != nil {
					t.Fatalf("insert replacement-only clone ledger: %v", err)
				}
			}
			got, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: binding.ID, Expect: binding, NewState: "CREATING", NewPendingOperation: "create", Kind: "config", Now: now})
			if tc.wantAdmit {
				if err != nil || got.OpKind != "config" {
					t.Fatalf("exact COMPLETE replacement proof rejected: got=%+v err=%v", got, err)
				}
			} else if !errors.Is(err, ErrIssuanceInvalid) {
				t.Fatalf("invalid replacement proof admitted: got=%+v err=%v", got, err)
			}
		})
	}
}
