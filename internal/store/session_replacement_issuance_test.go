package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// createTestReplacement sets up a session, epoch, binding on sourceGen (VMID sourceVMID),
// and a replacement row targeting targetGen (VMID targetVMID) with revision = 1, foreign_write = 0.
func createTestReplacement(t *testing.T, s *Store, bindingID string, sourceVMID, targetVMID int, sourceGen, targetGen string, optPhase ...string) (BindingTuple, ReplacementTuple) {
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
	) VALUES (?, ?, ?, ?, ?, 'STOPPED', '', ?, ?, 1, 0)`,
		bindingID, sessionID, epochID, sourceVMID, sourceGen, formattedNow, formattedNow,
	)
	if err != nil {
		t.Fatalf("insert test binding: %v", err)
	}

	if _, err := s.db.ExecContext(ctx, `UPDATE session_epochs SET runtime_binding_id = ? WHERE id = ? AND session_id = ?`, bindingID, epochID, sessionID); err != nil {
		t.Fatalf("link epoch to runtime binding: %v", err)
	}

	var targetVMIDVal any = targetVMID
	phase := "target_reserved"
	if len(optPhase) > 0 && optPhase[0] != "" {
		phase = optPhase[0]
	} else if targetVMID == 0 {
		targetVMIDVal = nil
		phase = "reserved"
	}

	_, err = s.db.ExecContext(ctx, `INSERT INTO session_runtime_replacements (
		runtime_binding_id, session_id, epoch_id, vmid, source_generation, target_generation,
		workspace_volume_id, state, created_at, completed_at, target_vmid, phase,
		target_workspace_volume_id, revision, foreign_write
	) VALUES (?, ?, ?, ?, ?, ?, 'pool:ws-1', 'INTENT', ?, NULL, ?, ?, NULL, 1, 0)`,
		bindingID, sessionID, epochID, sourceVMID, sourceGen, targetGen, formattedNow, targetVMIDVal, phase,
	)
	if err != nil {
		t.Fatalf("insert test replacement: %v", err)
	}

	bTuple, err := s.ReadBindingTuple(ctx, bindingID)
	if err != nil {
		t.Fatalf("ReadBindingTuple: %v", err)
	}

	rTuple, err := s.ReadReplacementTuple(ctx, bindingID, targetGen)
	if err != nil {
		t.Fatalf("ReadReplacementTuple: %v", err)
	}

	return bTuple, rTuple
}

// 1. open: open clone on an INTENT row in target_reserved, revision+1, phase = clone_requested,
// issuance fields set, issued revision = new revision. Also verify DB row matches.
func TestReplacementIssuance_Open(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_open_rep.sqlite"))
	defer s.Close()
	ctx := context.Background()

	_, initialTuple := createTestReplacement(t, s, "b-open-rep", 4001, 4002, "g1", "g2")
	now := time.Now().UTC()

	in := OpenReplacementIssuanceInput{
		Expect:     initialTuple,
		NewPhase:   "clone_requested",
		Kind:       "clone",
		TargetVMID: 4002,
		Now:        now,
	}

	openedTuple, err := s.OpenReplacementIssuance(ctx, in)
	if err != nil {
		t.Fatalf("OpenReplacementIssuance failed: %v", err)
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
	if openedTuple.OpTargetVMID != 4002 {
		t.Errorf("OpTargetVMID = %d, want 4002", openedTuple.OpTargetVMID)
	}
	if openedTuple.Phase != "clone_requested" {
		t.Errorf("Phase = %q, want clone_requested", openedTuple.Phase)
	}
	if openedTuple.State != "INTENT" {
		t.Errorf("State = %q, want INTENT", openedTuple.State)
	}

	// Verify persistence in database
	dbTuple, err := s.ReadReplacementTuple(ctx, "b-open-rep", "g2")
	if err != nil {
		t.Fatalf("ReadReplacementTuple failed: %v", err)
	}
	if dbTuple != openedTuple {
		t.Errorf("persisted tuple = %+v, want %+v", dbTuple, openedTuple)
	}
}

// 2. stale expectation: stale revision, phase, state, target_vmid, or already open issuance gives
// ErrIssuanceConflict and writes nothing (compare row before and after).
func TestReplacementIssuance_ConflictStaleExpectAndOpenIssuance(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_conflict_rep.sqlite"))
	defer s.Close()
	ctx := context.Background()

	_, tuple := createTestReplacement(t, s, "b-conf-rep", 4003, 4004, "g1", "g2")
	now := time.Now().UTC()

	assertNoChange := func(t *testing.T, label string) {
		t.Helper()
		current, err := s.ReadReplacementTuple(ctx, "b-conf-rep", "g2")
		if err != nil {
			t.Fatalf("[%s] ReadReplacementTuple: %v", label, err)
		}
		if current != tuple {
			t.Fatalf("[%s] replacement row modified on conflict: got %+v, want %+v", label, current, tuple)
		}
	}

	// Stale revision
	t.Run("stale_revision", func(t *testing.T) {
		staleExpect := tuple
		staleExpect.Revision = tuple.Revision + 10
		_, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     staleExpect,
			NewPhase:   "clone_requested",
			Kind:       "clone",
			TargetVMID: 4004,
			Now:        now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict, got %v", err)
		}
		assertNoChange(t, "stale_revision")
	})

	// Stale phase
	t.Run("stale_phase", func(t *testing.T) {
		staleExpect := tuple
		staleExpect.Phase = "move_requested"
		_, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     staleExpect,
			NewPhase:   "move_requested",
			Kind:       "move",
			TargetVMID: 4004,
			Now:        now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict, got %v", err)
		}
		assertNoChange(t, "stale_phase")
	})

	// Stale state
	t.Run("stale_state", func(t *testing.T) {
		staleExpect := tuple
		staleExpect.State = "COMPLETE"
		_, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     staleExpect,
			NewPhase:   "clone_requested",
			Kind:       "clone",
			TargetVMID: 4004,
			Now:        now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict, got %v", err)
		}
		assertNoChange(t, "stale_state")
	})

	// Stale TargetVMID
	t.Run("stale_target_vmid", func(t *testing.T) {
		staleExpect := tuple
		staleExpect.TargetVMID = 4099
		_, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     staleExpect,
			NewPhase:   "clone_requested",
			Kind:       "clone",
			TargetVMID: 4099,
			Now:        now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict, got %v", err)
		}
		assertNoChange(t, "stale_target_vmid")
	})

	// Already open issuance
	t.Run("already_open_issuance", func(t *testing.T) {
		openTuple, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     tuple,
			NewPhase:   "clone_requested",
			Kind:       "clone",
			TargetVMID: 4004,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("initial open failed: %v", err)
		}

		// Try to open again while open
		_, err = s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     openTuple,
			NewPhase:   "move_requested",
			Kind:       "move",
			TargetVMID: 4004,
			Now:        now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict on open issuance, got %v", err)
		}

		after, err := s.ReadReplacementTuple(ctx, "b-conf-rep", "g2")
		if err != nil {
			t.Fatalf("ReadReplacementTuple: %v", err)
		}
		if after != openTuple {
			t.Fatalf("replacement row modified on second open: got %+v, want %+v", after, openTuple)
		}
	})
}

// 3. RecordReplacementTaskUPID sets UPID once; a second record, or wrong op ID, conflicts. Row unchanged.
func TestReplacementIssuance_RecordUPID(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_record_upid_rep.sqlite"))
	defer s.Close()
	ctx := context.Background()

	_, tuple := createTestReplacement(t, s, "b-upid-rep", 4005, 4006, "g1", "g2")
	now := time.Now().UTC()

	openTuple, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     tuple,
		NewPhase:   "clone_requested",
		Kind:       "clone",
		TargetVMID: 4006,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("OpenReplacementIssuance: %v", err)
	}

	upid := "UPID:pve-node:0001:0002:clone:4006:root@pam:"

	// First record succeeds
	recTuple, err := s.RecordReplacementTaskUPID(ctx, "b-upid-rep", "g2", openTuple.OpID, upid, now)
	if err != nil {
		t.Fatalf("RecordReplacementTaskUPID failed: %v", err)
	}
	if recTuple.TaskUPID != upid {
		t.Errorf("TaskUPID = %q, want %q", recTuple.TaskUPID, upid)
	}
	if recTuple.Revision != openTuple.Revision+1 {
		t.Errorf("Revision = %d, want %d", recTuple.Revision, openTuple.Revision+1)
	}

	// Verify persistence in database
	dbTuple, err := s.ReadReplacementTuple(ctx, "b-upid-rep", "g2")
	if err != nil {
		t.Fatalf("ReadReplacementTuple: %v", err)
	}
	if dbTuple != recTuple {
		t.Fatalf("persisted tuple = %+v, want %+v", dbTuple, recTuple)
	}

	// Second record conflicts
	_, err = s.RecordReplacementTaskUPID(ctx, "b-upid-rep", "g2", openTuple.OpID, "UPID:pve-node:0009:clone:4006:root@pam:", now)
	if !errors.Is(err, ErrIssuanceConflict) {
		t.Fatalf("expected ErrIssuanceConflict on second record, got %v", err)
	}

	// Wrong op ID conflicts
	_, err = s.RecordReplacementTaskUPID(ctx, "b-upid-rep", "g2", "wrong-op-id", "UPID:pve-node:0008:clone:4006:root@pam:", now)
	if !errors.Is(err, ErrIssuanceConflict) {
		t.Fatalf("expected ErrIssuanceConflict on wrong op id, got %v", err)
	}

	// Replacement row remains unchanged
	after, err := s.ReadReplacementTuple(ctx, "b-upid-rep", "g2")
	if err != nil {
		t.Fatalf("ReadReplacementTuple: %v", err)
	}
	if after != recTuple {
		t.Fatalf("replacement row changed after conflicting records: got %+v, want %+v", after, recTuple)
	}
}

// 4. S1 and S0 settlement:
//   - S1 settlement: ledger row has issued revision, target VMID, kind, UPID, outcome,
//     settled_revision = pre-settlement revision (OLD.revision); row has no issuance fields afterwards.
//   - S0 settlement with succeeded and with rejected.
//   - Invalid evidence combinations give ErrIssuanceInvalid before any SQL.
func TestReplacementIssuance_SettleS1AndS0(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_settle_s1_s0_rep.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()

	// Invalid combinations before any SQL runs
	t.Run("invalid_combinations_before_sql", func(t *testing.T) {
		dummyExpect := ReplacementTuple{RuntimeBindingID: "dummy", TargetGeneration: "g2"}

		// S1 without UPID
		_, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   dummyExpect,
			OpID:     "op-dummy",
			Evidence: Evidence{Kind: "S1", UPID: "", Outcome: "succeeded"},
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Errorf("S1 without UPID: expected ErrIssuanceInvalid, got %v", err)
		}

		// S0 with failed
		_, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   dummyExpect,
			OpID:     "op-dummy",
			Evidence: Evidence{Kind: "S0", UPID: "", Outcome: "failed"},
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Errorf("S0 with failed: expected ErrIssuanceInvalid, got %v", err)
		}

		// S0 with UPID
		_, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   dummyExpect,
			OpID:     "op-dummy",
			Evidence: Evidence{Kind: "S0", UPID: "some-upid", Outcome: "succeeded"},
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Errorf("S0 with UPID: expected ErrIssuanceInvalid, got %v", err)
		}
	})

	// S1 settlement
	t.Run("s1_settlement", func(t *testing.T) {
		_, tuple := createTestReplacement(t, s, "b-s1-rep", 4007, 4008, "g1", "g2")
		openTuple, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     tuple,
			NewPhase:   "clone_requested",
			Kind:       "clone",
			TargetVMID: 4008,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("OpenReplacementIssuance: %v", err)
		}

		upid := "UPID:pve-node:101:102:clone:4008:root@pam:"
		recTuple, err := s.RecordReplacementTaskUPID(ctx, "b-s1-rep", "g2", openTuple.OpID, upid, now)
		if err != nil {
			t.Fatalf("RecordReplacementTaskUPID: %v", err)
		}

		settledTuple, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   recTuple,
			OpID:     openTuple.OpID,
			Evidence: Evidence{Kind: "S1", UPID: upid, Node: "pve-node", Outcome: "succeeded"},
			NewPhase: "clone_requested",
			Complete: replacementComplete(false),
			Now:      now,
		})
		if err != nil {
			t.Fatalf("SettleReplacementIssuance failed: %v", err)
		}

		if settledTuple.OpID != "" || settledTuple.OpKind != "" || settledTuple.TaskUPID != "" || settledTuple.OpTargetVMID != 0 || settledTuple.OpIssuedRevision != 0 {
			t.Errorf("settled replacement still has issuance fields: %+v", settledTuple)
		}
		if settledTuple.Revision != recTuple.Revision+1 {
			t.Errorf("settled revision = %d, want %d", settledTuple.Revision, recTuple.Revision+1)
		}
		if settledTuple.Phase != "clone_requested" {
			t.Errorf("settled phase = %q, want clone_requested", settledTuple.Phase)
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
		if rowTableName != "session_runtime_replacements" {
			t.Errorf("ledger table_name = %q, want session_runtime_replacements", rowTableName)
		}
		if rowID != "b-s1-rep" || rowGen != "g2" {
			t.Errorf("ledger row_id=%q row_gen=%q, want b-s1-rep / g2", rowID, rowGen)
		}
		if rowVMID != 4008 || rowKind != "clone" {
			t.Errorf("ledger vmid=%d kind=%q, want 4008 / clone", rowVMID, rowKind)
		}
		if rowUPID != upid || rowOutcome != "succeeded" {
			t.Errorf("ledger upid=%q outcome=%q, want %q / succeeded", rowUPID, rowOutcome, upid)
		}
		if rowSettledRev != recTuple.Revision {
			t.Errorf("ledger settled_revision = %d, want %d (OLD.revision)", rowSettledRev, recTuple.Revision)
		}
	})

	// S0 settlement with succeeded
	t.Run("s0_succeeded", func(t *testing.T) {
		_, tuple := createTestReplacement(t, s, "b-s0-succ-rep", 4009, 4010, "g1", "g2", "move_requested")
		openTuple, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     tuple,
			NewPhase:   "move_requested",
			Kind:       "move",
			TargetVMID: 4010,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("OpenReplacementIssuance: %v", err)
		}

		settledTuple, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openTuple,
			OpID:     openTuple.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "destroy_requested",
			Complete: replacementComplete(false),
			Now:      now,
		})
		if err != nil {
			t.Fatalf("SettleReplacementIssuance S0 succeeded failed: %v", err)
		}

		if settledTuple.Phase != "destroy_requested" {
			t.Errorf("phase = %q, want destroy_requested", settledTuple.Phase)
		}

		var count int
		err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ? AND evidence = 'S0' AND outcome = 'succeeded' AND upid IS NULL", openTuple.OpID).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("session_op_settlements S0 count = %d, err = %v", count, err)
		}
	})

	// S0 settlement with rejected
	t.Run("s0_rejected", func(t *testing.T) {
		_, tuple := createTestReplacement(t, s, "b-s0-rej-rep", 4011, 4012, "g1", "g2", "move_requested")
		openTuple, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     tuple,
			NewPhase:   "move_requested",
			Kind:       "move",
			TargetVMID: 4012,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("OpenReplacementIssuance: %v", err)
		}

		settledTuple, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openTuple,
			OpID:     openTuple.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "rejected"},
			NewPhase: "move_requested",
			Complete: replacementComplete(false),
			Now:      now,
		})
		if err != nil {
			t.Fatalf("SettleReplacementIssuance S0 rejected failed: %v", err)
		}

		if settledTuple.Phase != "move_requested" {
			t.Errorf("phase = %q, want move_requested", settledTuple.Phase)
		}

		var count int
		err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ? AND evidence = 'S0' AND outcome = 'rejected' AND upid IS NULL", openTuple.OpID).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("session_op_settlements S0 rejected count = %d, err = %v", count, err)
		}
	})
}

// 5. UPID consumed once across binding and replacement issuances: the ledger UNIQUE is shared.
func TestReplacementIssuance_UniqueUPIDAcrossBindingAndReplacement(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_shared_upid_rep.sqlite"))
	defer s.Close()
	ctx := context.Background()

	bTuple, rTuple := createTestReplacement(t, s, "b-shared-upid", 4013, 4014, "g1", "g2")
	now := time.Now().UTC()

	// 1. Open binding issuance, record UPID, settle binding
	_, err := s.db.ExecContext(ctx, `UPDATE session_runtime_bindings SET state = 'ALLOCATING', pending_operation = 'allocate', revision = revision + 1 WHERE id = 'b-shared-upid'`)
	if err != nil {
		t.Fatalf("update binding: %v", err)
	}
	bTuple, err = s.ReadBindingTuple(ctx, "b-shared-upid")
	if err != nil {
		t.Fatalf("read binding: %v", err)
	}

	bOpen, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
		BindingID:           "b-shared-upid",
		Expect:              bTuple,
		NewState:            "CREATING",
		NewPendingOperation: "create",
		Kind:                "clone",
		Now:                 now,
	})
	if err != nil {
		t.Fatalf("OpenBindingIssuance: %v", err)
	}

	sharedUPID := "UPID:pve-node:500:501:clone:4013:root@pam:"
	bRec, err := s.RecordBindingTaskUPID(ctx, "b-shared-upid", bOpen.OpID, sharedUPID, now)
	if err != nil {
		t.Fatalf("RecordBindingTaskUPID: %v", err)
	}

	_, err = s.SettleBindingIssuance(ctx, SettleInput{
		BindingID:           "b-shared-upid",
		OpID:                bOpen.OpID,
		Expect:              bRec,
		Evidence:            Evidence{Kind: "S1", UPID: sharedUPID, Outcome: "succeeded"},
		NewState:            "CREATING",
		NewPendingOperation: "create",
		KeepTail:            false,
		Now:                 now,
	})
	if err != nil {
		t.Fatalf("SettleBindingIssuance: %v", err)
	}

	// 2. Open replacement issuance and record the SAME UPID
	rOpen, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     rTuple,
		NewPhase:   "clone_requested",
		Kind:       "clone",
		TargetVMID: 4014,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("OpenReplacementIssuance: %v", err)
	}

	rRec, err := s.RecordReplacementTaskUPID(ctx, "b-shared-upid", "g2", rOpen.OpID, sharedUPID, now)
	if err != nil {
		t.Fatalf("RecordReplacementTaskUPID: %v", err)
	}

	// 3. Attempt to settle replacement issuance with sharedUPID: must fail due to shared ledger UNIQUE
	_, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect:   rRec,
		OpID:     rOpen.OpID,
		Evidence: Evidence{Kind: "S1", UPID: sharedUPID, Outcome: "succeeded"},
		NewPhase: "clone_requested",
		Complete: replacementComplete(false),
		Now:      now,
	})
	if err == nil {
		t.Fatalf("expected duplicate UPID settlement on replacement to fail, got nil")
	}
	wantMsg := "schema17: settled issuance or task cannot be replaced"
	if !strings.Contains(err.Error(), wantMsg) && !strings.Contains(err.Error(), "UNIQUE constraint failed") {
		t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
	}

	// Replacement row remains unchanged
	after, err := s.ReadReplacementTuple(ctx, "b-shared-upid", "g2")
	if err != nil {
		t.Fatalf("ReadReplacementTuple: %v", err)
	}
	if after != rRec {
		t.Fatalf("replacement row modified after failed duplicate UPID settlement: got %+v, want %+v", after, rRec)
	}
}

// 6. handoff atomicity: force the second UPDATE to fail and show first issuance is still open and ledger has no row.
func TestReplacementIssuance_HandoffAndAtomicity(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_handoff_rep.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()

	t.Run("handoff_success", func(t *testing.T) {
		_, tuple := createTestReplacement(t, s, "b-ho-ok", 4015, 4016, "g1", "g2", "move_requested")
		openTuple, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     tuple,
			NewPhase:   "move_requested",
			Kind:       "move",
			TargetVMID: 4016,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("OpenReplacementIssuance: %v", err)
		}

		upid := "UPID:node:201:202:move:4016:root@pam:"
		recTuple, err := s.RecordReplacementTaskUPID(ctx, "b-ho-ok", "g2", openTuple.OpID, upid, now)
		if err != nil {
			t.Fatalf("RecordReplacementTaskUPID: %v", err)
		}

		handoffTuple, err := s.HandoffReplacementIssuance(ctx, HandoffReplacementInput{
			Settle: SettleReplacementInput{
				Expect:   recTuple,
				OpID:     openTuple.OpID,
				Evidence: Evidence{Kind: "S1", UPID: upid, Outcome: "succeeded"},
				NewPhase: "move_requested",
				Now:      now,
			},
			Next: OpenReplacementIssuanceInput{
				Kind:       "attach",
				NewPhase:   "move_requested",
				TargetVMID: 4016,
				Now:        now,
			},
		})
		if err != nil {
			t.Fatalf("HandoffReplacementIssuance failed: %v", err)
		}

		if handoffTuple.OpKind != "attach" {
			t.Errorf("handoff OpKind = %q, want attach", handoffTuple.OpKind)
		}
		if handoffTuple.Revision != recTuple.Revision+2 {
			t.Errorf("handoff Revision = %d, want %d", handoffTuple.Revision, recTuple.Revision+2)
		}
		if handoffTuple.OpIssuedRevision != handoffTuple.Revision {
			t.Errorf("handoff OpIssuedRevision = %d, want %d", handoffTuple.OpIssuedRevision, handoffTuple.Revision)
		}

		var count int
		err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ? AND kind = 'move' AND outcome = 'succeeded'", openTuple.OpID).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("session_op_settlements move count = %d, err = %v", count, err)
		}
	})

	t.Run("handoff_atomic_failure_rolls_back", func(t *testing.T) {
		_, tuple := createTestReplacement(t, s, "b-ho-fail", 4017, 4018, "g1", "g2", "move_requested")

		// Unresolved network checkpoint on source generation causes database trigger srr_destroy_net_hold to refuse destroy
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO session_bootstrap_checkpoints (runtime_binding_id, generation, stage, status, evidence_sha256)
			VALUES ('b-ho-fail', 'g1', 'network_enabled', 'INTENT', '')
		`)
		if err != nil {
			t.Fatalf("insert checkpoint: %v", err)
		}

		openTuple, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     tuple,
			NewPhase:   "move_requested",
			Kind:       "move",
			TargetVMID: 4018,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("OpenReplacementIssuance: %v", err)
		}

		upid := "UPID:node:301:302:move:4018:root@pam:"
		recTuple, err := s.RecordReplacementTaskUPID(ctx, "b-ho-fail", "g2", openTuple.OpID, upid, now)
		if err != nil {
			t.Fatalf("RecordReplacementTaskUPID: %v", err)
		}

		// Next kind is destroy with phase destroy_requested, which database trigger srr_destroy_net_hold refuses
		_, err = s.HandoffReplacementIssuance(ctx, HandoffReplacementInput{
			Settle: SettleReplacementInput{
				Expect:   recTuple,
				OpID:     openTuple.OpID,
				Evidence: Evidence{Kind: "S1", UPID: upid, Outcome: "succeeded"},
				NewPhase: "destroy_requested",
				Now:      now,
			},
			Next: OpenReplacementIssuanceInput{
				Kind:       "destroy",
				NewPhase:   "destroy_requested",
				TargetVMID: 4017,
				Now:        now,
			},
		})
		wantMsg := "schema17: destroy is held while the network release is unresolved"
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
		}

		// First issuance is still open
		after, err := s.ReadReplacementTuple(ctx, "b-ho-fail", "g2")
		if err != nil {
			t.Fatalf("ReadReplacementTuple: %v", err)
		}
		if after != recTuple {
			t.Fatalf("replacement row changed after rolled back handoff: got %+v, want %+v", after, recTuple)
		}

		// Ledger has no row
		var count int
		err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ?", openTuple.OpID).Scan(&count)
		if err != nil || count != 0 {
			t.Fatalf("session_op_settlements count = %d, want 0", count)
		}
	})

	t.Run("handoff_rejects_invalid_next_input_before_any_write", func(t *testing.T) {
		_, tuple := createTestReplacement(t, s, "b-ho-inv", 4019, 4020, "g1", "g2")
		openTuple, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     tuple,
			NewPhase:   "clone_requested",
			Kind:       "clone",
			TargetVMID: 4020,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("OpenReplacementIssuance: %v", err)
		}

		upid := "UPID:node:401:402:clone:4020:root@pam:"
		recTuple, err := s.RecordReplacementTaskUPID(ctx, "b-ho-inv", "g2", openTuple.OpID, upid, now)
		if err != nil {
			t.Fatalf("RecordReplacementTaskUPID: %v", err)
		}

		// Invalid next kind
		_, err = s.HandoffReplacementIssuance(ctx, HandoffReplacementInput{
			Settle: SettleReplacementInput{
				Expect:   recTuple,
				OpID:     openTuple.OpID,
				Evidence: Evidence{Kind: "S1", UPID: upid, Outcome: "succeeded"},
				NewPhase: "move_requested",
				Now:      now,
			},
			Next: OpenReplacementIssuanceInput{
				Kind:       "bogus-kind",
				NewPhase:   "move_requested",
				TargetVMID: 4020,
				Now:        now,
			},
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid for bogus kind, got %v", err)
		}

		after, err := s.ReadReplacementTuple(ctx, "b-ho-inv", "g2")
		if err != nil {
			t.Fatalf("ReadReplacementTuple: %v", err)
		}
		if after != recTuple {
			t.Fatalf("replacement row modified: got %+v, want %+v", after, recTuple)
		}
	})
}

// 7. phase never moves backwards (database refuses / Go code refuses).
func TestReplacementIssuance_PhaseNeverMovesBackwards(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_phase_backward_rep.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()

	_, tuple := createTestReplacement(t, s, "b-back-rep", 4021, 4022, "g1", "g2", "clone_requested")

	// Advance through clone then config to reach move_requested
	openClone, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     tuple,
		NewPhase:   "clone_requested",
		Kind:       "clone",
		TargetVMID: 4022,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("OpenReplacementIssuance clone: %v", err)
	}

	settledClone, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect:   openClone,
		OpID:     openClone.OpID,
		Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
		NewPhase: "clone_requested",
		Now:      now,
	})
	if err != nil {
		t.Fatalf("SettleReplacementIssuance clone: %v", err)
	}

	openConfig, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     settledClone,
		NewPhase:   "clone_requested",
		Kind:       "config",
		TargetVMID: 4022,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("OpenReplacementIssuance config: %v", err)
	}

	settledTuple, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect:   openConfig,
		OpID:     openConfig.OpID,
		Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
		NewPhase: "move_requested",
		Now:      now,
	})
	if err != nil {
		t.Fatalf("SettleReplacementIssuance config: %v", err)
	}

	// Try to open next issuance moving backwards to clone_requested
	_, err = s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     settledTuple,
		NewPhase:   "clone_requested",
		Kind:       "clone",
		TargetVMID: 4022,
		Now:        now,
	})
	if !errors.Is(err, ErrIssuanceInvalid) {
		t.Fatalf("expected ErrIssuanceInvalid or ErrIssuanceConflict for backwards phase, got %v", err)
	}

	after, err := s.ReadReplacementTuple(ctx, "b-back-rep", "g2")
	if err != nil {
		t.Fatalf("ReadReplacementTuple: %v", err)
	}
	if after != settledTuple {
		t.Fatalf("replacement row modified after invalid backwards phase: got %+v, want %+v", after, settledTuple)
	}

	// Database trigger srr_phase_needs_settlement also refuses moving phase without a settled request
	_, err = s.db.ExecContext(ctx, `UPDATE session_runtime_replacements SET phase = 'clone_requested', revision = revision + 1
		WHERE runtime_binding_id = 'b-back-rep' AND target_generation = 'g2'`)
	if err == nil || !strings.Contains(err.Error(), "schema17: replacement phase advances only through a settled request") {
		t.Fatalf("expected database trigger to refuse phase change, got %v", err)
	}

	after, err = s.ReadReplacementTuple(ctx, "b-back-rep", "g2")
	if err != nil {
		t.Fatalf("ReadReplacementTuple: %v", err)
	}
	if after != settledTuple {
		t.Fatalf("replacement row modified after invalid backwards phase: got %+v, want %+v", after, settledTuple)
	}
}

// 8. Complete only after a succeeded final issuance (database refuses completing from an open or failed one:
// replacement phase advances only through a settled request).
func TestReplacementIssuance_CompleteOnlyAfterSucceededFinalIssuance(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_complete_final_rep.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()

	_, tuple := createTestReplacement(t, s, "b-comp-final", 4023, 4024, "g1", "g2", "destroy_requested")

	openTuple, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     tuple,
		NewPhase:   "destroy_requested",
		Kind:       "destroy",
		TargetVMID: 4023,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("OpenReplacementIssuance: %v", err)
	}

	upid := "UPID:node:501:502:destroy:4023:root@pam:"
	recTuple, err := s.RecordReplacementTaskUPID(ctx, "b-comp-final", "g2", openTuple.OpID, upid, now)
	if err != nil {
		t.Fatalf("RecordReplacementTaskUPID: %v", err)
	}

	// Case A: settling as failed with Complete: replacementComplete(true) is refused upfront
	_, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect:   recTuple,
		OpID:     openTuple.OpID,
		Evidence: Evidence{Kind: "S1", UPID: upid, Outcome: "failed"},
		NewPhase: "destroy_requested",
		Complete: replacementComplete(true),
		Now:      now,
	})
	if !errors.Is(err, ErrIssuanceInvalid) {
		t.Fatalf("expected ErrIssuanceInvalid on complete with failed outcome, got: %v", err)
	}

	after, err := s.ReadReplacementTuple(ctx, "b-comp-final", "g2")
	if err != nil {
		t.Fatalf("ReadReplacementTuple: %v", err)
	}
	if after != recTuple {
		t.Fatalf("replacement row changed after refused completion: got %+v, want %+v", after, recTuple)
	}

	// Completing directly while issuance is open is refused by the database trigger
	wantMsg := "schema17: replacement phase advances only through a settled request"
	_, err = s.db.ExecContext(ctx, `UPDATE session_runtime_replacements SET state = 'COMPLETE', revision = revision + 1
		WHERE runtime_binding_id = 'b-comp-final' AND target_generation = 'g2'`)
	if err == nil || !strings.Contains(err.Error(), wantMsg) {
		t.Fatalf("expected error containing %q on open completion, got: %v", wantMsg, err)
	}

	after, err = s.ReadReplacementTuple(ctx, "b-comp-final", "g2")
	if err != nil {
		t.Fatalf("ReadReplacementTuple: %v", err)
	}
	if after != recTuple {
		t.Fatalf("replacement row changed after refused direct completion: got %+v, want %+v", after, recTuple)
	}

	// Case B: settling as succeeded with Complete: replacementComplete(true) succeeds!
	settledTuple, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect:   recTuple,
		OpID:     openTuple.OpID,
		Evidence: Evidence{Kind: "S1", UPID: upid, Outcome: "succeeded"},
		NewPhase: "destroy_requested",
		Complete: replacementComplete(true),
		Now:      now,
	})
	if err != nil {
		t.Fatalf("SettleReplacementIssuance succeeded completion failed: %v", err)
	}

	if settledTuple.State != "COMPLETE" {
		t.Errorf("State = %q, want COMPLETE", settledTuple.State)
	}
	if settledTuple.OpID != "" {
		t.Errorf("OpID = %q, want empty", settledTuple.OpID)
	}

	dbTuple, err := s.ReadReplacementTuple(ctx, "b-comp-final", "g2")
	if err != nil {
		t.Fatalf("ReadReplacementTuple: %v", err)
	}
	if dbTuple.State != "COMPLETE" {
		t.Errorf("db state = %q, want COMPLETE", dbTuple.State)
	}
}

// 8b. Complete: replacementComplete(true) is accepted only when settling the final destroy issuance of destroy_requested phase
// with succeeded outcome. Settling on clone_requested or move_requested with Complete: replacementComplete(true) returns
// ErrIssuanceInvalid, leaving the row and the ledger unchanged.
func TestReplacementIssuance_CompleteRefusedOnNonFinalIssuance(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_comp_non_final.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()

	_, initial := createTestReplacement(t, s, "b-comp-non-final", 4035, 4036, "g1", "g2")

	// 1. Try Complete: replacementComplete(true) on clone_requested
	openClone, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     initial,
		NewPhase:   "clone_requested",
		Kind:       "clone",
		TargetVMID: 4036,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("OpenReplacementIssuance clone: %v", err)
	}
	cloneUPID := "UPID:node:10:clone:4036:root@pam:"
	recClone, err := s.RecordReplacementTaskUPID(ctx, "b-comp-non-final", "g2", openClone.OpID, cloneUPID, now)
	if err != nil {
		t.Fatalf("RecordReplacementTaskUPID: %v", err)
	}

	_, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect:   recClone,
		OpID:     openClone.OpID,
		Evidence: Evidence{Kind: "S1", UPID: cloneUPID, Outcome: "succeeded"},
		NewPhase: "clone_requested",
		Complete: replacementComplete(true),
		Now:      now,
	})
	if !errors.Is(err, ErrIssuanceInvalid) {
		t.Fatalf("expected ErrIssuanceInvalid for Complete: replacementComplete(true) on clone_requested, got: %v", err)
	}

	// Verify row and ledger are unchanged
	afterClone, err := s.ReadReplacementTuple(ctx, "b-comp-non-final", "g2")
	if err != nil {
		t.Fatalf("ReadReplacementTuple: %v", err)
	}
	if afterClone != recClone {
		t.Fatalf("row changed after refused complete on clone: got %+v, want %+v", afterClone, recClone)
	}
	var count int
	err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ?", openClone.OpID).Scan(&count)
	if err != nil || count != 0 {
		t.Fatalf("session_op_settlements count = %d, want 0", count)
	}

	// Settle clone properly without Complete
	settledClone, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect:   recClone,
		OpID:     openClone.OpID,
		Evidence: Evidence{Kind: "S1", UPID: cloneUPID, Outcome: "succeeded"},
		NewPhase: "clone_requested",
		Complete: replacementComplete(false),
		Now:      now,
	})
	if err != nil {
		t.Fatalf("settle clone without complete failed: %v", err)
	}

	openConfig, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     settledClone,
		NewPhase:   "clone_requested",
		Kind:       "config",
		TargetVMID: 4036,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("open config: %v", err)
	}

	settledConfig, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect:   openConfig,
		OpID:     openConfig.OpID,
		Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
		NewPhase: "move_requested",
		Complete: replacementComplete(false),
		Now:      now,
	})
	if err != nil {
		t.Fatalf("settle config: %v", err)
	}

	// 2. Try Complete: replacementComplete(true) on move_requested
	openMove, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     settledConfig,
		NewPhase:   "move_requested",
		Kind:       "move",
		TargetVMID: 4036,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("OpenReplacementIssuance move: %v", err)
	}
	moveUPID := "UPID:node:20:move:4036:root@pam:"
	recMove, err := s.RecordReplacementTaskUPID(ctx, "b-comp-non-final", "g2", openMove.OpID, moveUPID, now)
	if err != nil {
		t.Fatalf("RecordReplacementTaskUPID move: %v", err)
	}

	_, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect:   recMove,
		OpID:     openMove.OpID,
		Evidence: Evidence{Kind: "S1", UPID: moveUPID, Outcome: "succeeded"},
		NewPhase: "move_requested",
		Complete: replacementComplete(true),
		Now:      now,
	})
	if !errors.Is(err, ErrIssuanceInvalid) {
		t.Fatalf("expected ErrIssuanceInvalid for Complete: replacementComplete(true) on move_requested, got: %v", err)
	}

	// Verify row and ledger are unchanged
	afterMove, err := s.ReadReplacementTuple(ctx, "b-comp-non-final", "g2")
	if err != nil {
		t.Fatalf("ReadReplacementTuple: %v", err)
	}
	if afterMove != recMove {
		t.Fatalf("row changed after refused complete on move: got %+v, want %+v", afterMove, recMove)
	}
	err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ?", openMove.OpID).Scan(&count)
	if err != nil || count != 0 {
		t.Fatalf("session_op_settlements count for move = %d, want 0", count)
	}
}

// 8c. For kind destroy, the guest being destroyed is the source guest (Expect.VMID).
// OpenReplacementIssuance sets phase_target_vmid to Expect.VMID; a mismatched TargetVMID is rejected
// with ErrIssuanceInvalid. The settled destroy ledger row carries the source VMID.
func TestReplacementIssuance_DestroySourceVMID(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_destroy_source_vmid.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()

	_, initial := createTestReplacement(t, s, "b-dest-src", 4081, 4082, "g1", "g2", "move_requested")

	// Advance to destroy_requested
	openMove, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     initial,
		NewPhase:   "move_requested",
		Kind:       "move",
		TargetVMID: 4082,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("open move: %v", err)
	}
	settledMove, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect:   openMove,
		OpID:     openMove.OpID,
		Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
		NewPhase: "destroy_requested",
		Now:      now,
	})
	if err != nil {
		t.Fatalf("settle move: %v", err)
	}

	// 1. Mismatch TargetVMID (target VMID 4082 != source VMID 4081) is rejected
	_, err = s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     settledMove,
		NewPhase:   "destroy_requested",
		Kind:       "destroy",
		TargetVMID: 4082,
		Now:        now,
	})
	if !errors.Is(err, ErrIssuanceInvalid) {
		t.Fatalf("expected ErrIssuanceInvalid on mismatched TargetVMID for destroy, got: %v", err)
	}
	afterMismatch, err := s.ReadReplacementTuple(ctx, "b-dest-src", "g2")
	if err != nil {
		t.Fatalf("ReadReplacementTuple: %v", err)
	}
	if afterMismatch != settledMove {
		t.Fatalf("row modified after refused destroy open: got %+v, want %+v", afterMismatch, settledMove)
	}

	// 2. Open destroy WITHOUT TargetVMID (0): defaults to source VMID 4081
	openDestNoVMID, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:   settledMove,
		NewPhase: "destroy_requested",
		Kind:     "destroy",
		Now:      now,
	})
	if err != nil {
		t.Fatalf("OpenReplacementIssuance destroy without TargetVMID: %v", err)
	}
	if openDestNoVMID.OpTargetVMID != 4081 {
		t.Errorf("OpTargetVMID = %d, want 4081 (source VMID)", openDestNoVMID.OpTargetVMID)
	}
	if openDestNoVMID.TargetVMID != 4082 {
		t.Errorf("TargetVMID = %d, want 4082 (target VMID)", openDestNoVMID.TargetVMID)
	}
	dbDest, err := s.ReadReplacementTuple(ctx, "b-dest-src", "g2")
	if err != nil {
		t.Fatalf("ReadReplacementTuple: %v", err)
	}
	if dbDest != openDestNoVMID {
		t.Fatalf("persisted tuple = %+v, want %+v", dbDest, openDestNoVMID)
	}

	// 3. Settle destroy and verify ledger row carries source VMID 4081
	destUPID := "UPID:node:30:destroy:4081:root@pam:"
	recDest, err := s.RecordReplacementTaskUPID(ctx, "b-dest-src", "g2", openDestNoVMID.OpID, destUPID, now)
	if err != nil {
		t.Fatalf("RecordReplacementTaskUPID: %v", err)
	}

	settledDest, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect:   recDest,
		OpID:     openDestNoVMID.OpID,
		Evidence: Evidence{Kind: "S1", UPID: destUPID, Outcome: "succeeded"},
		NewPhase: "destroy_requested",
		Complete: replacementComplete(true),
		Now:      now,
	})
	if err != nil {
		t.Fatalf("SettleReplacementIssuance destroy: %v", err)
	}
	if settledDest.State != "COMPLETE" {
		t.Errorf("State = %q, want COMPLETE", settledDest.State)
	}

	var ledgerVMID int
	var ledgerKind string
	err = s.db.QueryRowContext(ctx, "SELECT vmid, kind FROM session_op_settlements WHERE op_id = ?", openDestNoVMID.OpID).Scan(&ledgerVMID, &ledgerKind)
	if err != nil {
		t.Fatalf("query settlement: %v", err)
	}
	if ledgerVMID != 4081 {
		t.Errorf("ledger vmid = %d, want 4081 (source VMID)", ledgerVMID)
	}
	if ledgerKind != "destroy" {
		t.Errorf("ledger kind = %q, want destroy", ledgerKind)
	}

	// 4. Open destroy WITH matching TargetVMID (4083 on new row): succeeds
	_, initial2 := createTestReplacement(t, s, "b-dest-src2", 4083, 4084, "g1", "g2", "destroy_requested")
	openDestWithVMID, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     initial2,
		NewPhase:   "destroy_requested",
		Kind:       "destroy",
		TargetVMID: 4083,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("OpenReplacementIssuance with matching TargetVMID: %v", err)
	}
	if openDestWithVMID.OpTargetVMID != 4083 {
		t.Errorf("OpTargetVMID = %d, want 4083", openDestWithVMID.OpTargetVMID)
	}
	if openDestWithVMID.TargetVMID != 4084 {
		t.Errorf("TargetVMID = %d, want 4084", openDestWithVMID.TargetVMID)
	}
}

// 9. quarantine: a quarantined replacement (foreign_write = 1, set through a pre-17 style write)
// returns ErrIssuanceQuarantined on open.
func TestReplacementIssuance_Quarantine(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_quarantine_rep.sqlite"))
	defer s.Close()
	ctx := context.Background()

	_, tuple := createTestReplacement(t, s, "b-quar-rep", 4025, 4026, "g1", "g2")
	if tuple.ForeignWrite {
		t.Fatalf("expected initial ForeignWrite = false, got true")
	}

	// Pre-17 write: UPDATE without advancing revision triggers srr_foreign_mark
	_, err := s.db.ExecContext(ctx, "UPDATE session_runtime_replacements SET target_workspace_volume_id = 'pool:ws-quar' WHERE runtime_binding_id = 'b-quar-rep' AND target_generation = 'g2'")
	if err != nil {
		t.Fatalf("pre-17 update: %v", err)
	}

	quarTuple, err := s.ReadReplacementTuple(ctx, "b-quar-rep", "g2")
	if err != nil {
		t.Fatalf("ReadReplacementTuple: %v", err)
	}
	if !quarTuple.ForeignWrite {
		t.Fatalf("expected ForeignWrite = true, got false")
	}

	// Try to open issuance
	_, err = s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     tuple,
		NewPhase:   "clone_requested",
		Kind:       "clone",
		TargetVMID: 4026,
		Now:        time.Now().UTC(),
	})
	if !errors.Is(err, ErrIssuanceQuarantined) {
		t.Fatalf("expected ErrIssuanceQuarantined with pre-quarantine expect, got: %v", err)
	}

	_, err = s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     quarTuple,
		NewPhase:   "clone_requested",
		Kind:       "clone",
		TargetVMID: 4026,
		Now:        time.Now().UTC(),
	})
	if !errors.Is(err, ErrIssuanceQuarantined) {
		t.Fatalf("expected ErrIssuanceQuarantined with quarantined expect, got: %v", err)
	}
}

// 10. concurrency (write lock up front): two goroutines try to open issuance with same Expect;
// exactly one succeeds. And write lock taken upfront test.
func TestReplacementIssuance_ConcurrencyAndWriteLockUpFront(t *testing.T) {
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_conc_rep.sqlite"))
	defer s.Close()
	s.db.SetMaxOpenConns(10)
	s.db.SetMaxIdleConns(10)
	ctx := context.Background()

	t.Run("race_same_expect", func(t *testing.T) {
		_, tuple := createTestReplacement(t, s, "b-conc-rep", 4027, 4028, "g1", "g2")
		now := time.Now().UTC()

		var wg sync.WaitGroup
		startBarrier := make(chan struct{})
		errs := make([]error, 2)
		tuples := make([]ReplacementTuple, 2)

		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-startBarrier
				in := OpenReplacementIssuanceInput{
					Expect:     tuple,
					NewPhase:   "clone_requested",
					Kind:       "clone",
					TargetVMID: 4028,
					Now:        now,
				}
				tuples[idx], errs[idx] = s.OpenReplacementIssuance(ctx, in)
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
	})

	t.Run("write_lock_taken_up_front", func(t *testing.T) {
		_, initial1 := createTestReplacement(t, s, "b-lock-rep1", 4029, 4030, "g1", "g2")
		_, initial2 := createTestReplacement(t, s, "b-lock-rep2", 4031, 4032, "g1", "g2")

		readDone := make(chan struct{})
		unblockWrite := make(chan struct{})

		var hookOnce sync.Once
		replacementIssuanceAfterReadHook = func() {
			hookOnce.Do(func() {
				close(readDone)
				<-unblockWrite
			})
		}
		defer func() {
			replacementIssuanceAfterReadHook = nil
		}()

		var (
			tuple1 ReplacementTuple
			err1   error
			wg1    sync.WaitGroup
		)
		wg1.Add(1)
		go func() {
			defer wg1.Done()
			tuple1, err1 = s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
				Expect:     initial1,
				NewPhase:   "clone_requested",
				Kind:       "clone",
				TargetVMID: 4030,
				Now:        time.Now().UTC(),
			})
		}()

		select {
		case <-readDone:
		case <-time.After(5 * time.Second):
			t.Fatalf("goroutine 1 timed out before reaching hook")
		}

		done2 := make(chan struct{})
		var (
			tuple2 ReplacementTuple
			err2   error
		)
		go func() {
			defer close(done2)
			tuple2, err2 = s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
				Expect:     initial2,
				NewPhase:   "clone_requested",
				Kind:       "clone",
				TargetVMID: 4032,
				Now:        time.Now().UTC(),
			})
		}()

		time.Sleep(50 * time.Millisecond)
		select {
		case <-done2:
			t.Fatalf("goroutine 2 completed while goroutine 1 held transaction; expected it to wait")
		default:
		}

		close(unblockWrite)
		wg1.Wait()

		select {
		case <-done2:
		case <-time.After(5 * time.Second):
			t.Fatalf("goroutine 2 timed out waiting for write lock")
		}

		if err1 != nil {
			t.Fatalf("goroutine 1 failed: %v", err1)
		}
		if err2 != nil {
			t.Fatalf("goroutine 2 failed: %v", err2)
		}
		if tuple1.Revision != initial1.Revision+1 || tuple2.Revision != initial2.Revision+1 {
			t.Errorf("tuples not updated correctly: t1=%+v, t2=%+v", tuple1, tuple2)
		}
	})
}

// 11. StartReplacedGeneration counterexamples of the A1 review on real tables:
// a. config ledger row for another VMID
// b. config ledger row for another generation
// c. ledger row of kind clone (not config)
// d. config ledger row with outcome failed
// e. replacement that is still INTENT (not COMPLETE)
// f. replacement that is quarantined (foreign_write = 1)
// g. replacement that holds an open issuance
// h. second completion for the same generation (a binding-keyed ledger row exists after the first)
// i. happy path!
func TestReplacementIssuance_StartReplacedGeneration(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_start_rep.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()

	// Setup binding on g1, replacement to g2 (VMID 4042)
	createTestReplacement(t, s, "b-start-rep", 4041, 4042, "g1", "g2")

	// Complete the replacement row in the database
	_, err := s.db.ExecContext(ctx, `UPDATE session_runtime_replacements SET
		state = 'COMPLETE', phase = 'destroy_requested', target_vmid = 4042, revision = revision + 1, completed_at = ?
		WHERE runtime_binding_id = 'b-start-rep' AND target_generation = 'g2'`, formatSessionTime(now))
	if err != nil {
		t.Fatalf("update replacement to COMPLETE: %v", err)
	}

	// Rebind the binding row to g2, VMID 4042, state CREATING, pending_operation create
	_, err = s.db.ExecContext(ctx, `UPDATE session_runtime_bindings SET
		generation = 'g2', vmid = 4042, state = 'CREATING', pending_operation = 'create', revision = revision + 1
		WHERE id = 'b-start-rep'`)
	if err != nil {
		t.Fatalf("rebind binding: %v", err)
	}

	// Insert the valid SUCCEEDED 'config' settlement ledger row for the replacement
	goodConfigOpID := "cfg-good-000000000000000000000001"
	_, err = s.db.ExecContext(ctx, `INSERT INTO session_op_settlements (
		op_id, table_name, row_id, row_generation, kind, vmid, issued_revision,
		evidence, upid, node, outcome, settled_revision, settled_at
	) VALUES (?, 'session_runtime_replacements', 'b-start-rep', 'g2', 'config', 4042, 2,
		'S0', NULL, NULL, 'succeeded', 2, ?)`, goodConfigOpID, formatSessionTime(now))
	if err != nil {
		t.Fatalf("insert good config settlement: %v", err)
	}

	bExpect, err := s.ReadBindingTuple(ctx, "b-start-rep")
	if err != nil {
		t.Fatalf("read bExpect: %v", err)
	}
	rExpect, err := s.ReadReplacementTuple(ctx, "b-start-rep", "g2")
	if err != nil {
		t.Fatalf("read rExpect: %v", err)
	}

	assertBindingUnchanged := func(label string) {
		t.Helper()
		current, err := s.ReadBindingTuple(ctx, "b-start-rep")
		if err != nil {
			t.Fatalf("[%s] ReadBindingTuple: %v", label, err)
		}
		if current != bExpect {
			t.Fatalf("[%s] binding row changed: got %+v, want %+v", label, current, bExpect)
		}
	}

	// a. config ledger row for another VMID
	t.Run("config_ledger_wrong_vmid", func(t *testing.T) {
		wrongVMIDOp := "cfg-wrong-vmid-000000000000000002"
		_, err := s.db.ExecContext(ctx, `INSERT INTO session_op_settlements (
			op_id, table_name, row_id, row_generation, kind, vmid, issued_revision,
			evidence, upid, node, outcome, settled_revision, settled_at
		) VALUES (?, 'session_runtime_replacements', 'b-start-rep', 'g2', 'config', 4099, 2,
			'S0', NULL, NULL, 'succeeded', 2, ?)`, wrongVMIDOp, formatSessionTime(now))
		if err != nil {
			t.Fatalf("insert wrong vmid ledger: %v", err)
		}

		_, err = s.StartReplacedGeneration(ctx, StartReplacedGenerationInput{
			BindingExpect:     bExpect,
			ReplacementExpect: rExpect,
			ConfigOpID:        wrongVMIDOp,
			Now:               now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict for wrong VMID, got %v", err)
		}
		assertBindingUnchanged("config_ledger_wrong_vmid")
	})

	// b. config ledger row for another generation
	t.Run("config_ledger_wrong_generation", func(t *testing.T) {
		wrongGenOp := "cfg-wrong-gen-0000000000000000003"
		_, err := s.db.ExecContext(ctx, `INSERT INTO session_op_settlements (
			op_id, table_name, row_id, row_generation, kind, vmid, issued_revision,
			evidence, upid, node, outcome, settled_revision, settled_at
		) VALUES (?, 'session_runtime_replacements', 'b-start-rep', 'g-other', 'config', 4042, 2,
			'S0', NULL, NULL, 'succeeded', 2, ?)`, wrongGenOp, formatSessionTime(now))
		if err != nil {
			t.Fatalf("insert wrong gen ledger: %v", err)
		}

		_, err = s.StartReplacedGeneration(ctx, StartReplacedGenerationInput{
			BindingExpect:     bExpect,
			ReplacementExpect: rExpect,
			ConfigOpID:        wrongGenOp,
			Now:               now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict for wrong generation, got %v", err)
		}
		assertBindingUnchanged("config_ledger_wrong_generation")
	})

	// c. ledger row of kind clone (not config)
	t.Run("config_ledger_kind_clone", func(t *testing.T) {
		kindCloneOp := "cfg-kind-clone-000000000000000004"
		_, err := s.db.ExecContext(ctx, `INSERT INTO session_op_settlements (
			op_id, table_name, row_id, row_generation, kind, vmid, issued_revision,
			evidence, upid, node, outcome, settled_revision, settled_at
		) VALUES (?, 'session_runtime_replacements', 'b-start-rep', 'g2', 'clone', 4042, 2,
			'S0', NULL, NULL, 'succeeded', 2, ?)`, kindCloneOp, formatSessionTime(now))
		if err != nil {
			t.Fatalf("insert kind clone ledger: %v", err)
		}

		_, err = s.StartReplacedGeneration(ctx, StartReplacedGenerationInput{
			BindingExpect:     bExpect,
			ReplacementExpect: rExpect,
			ConfigOpID:        kindCloneOp,
			Now:               now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict for kind clone, got %v", err)
		}
		assertBindingUnchanged("config_ledger_kind_clone")
	})

	// d. config ledger row with outcome failed
	t.Run("config_ledger_outcome_failed", func(t *testing.T) {
		failedOp := "cfg-failed-0000000000000000000005"
		_, err := s.db.ExecContext(ctx, `INSERT INTO session_op_settlements (
			op_id, table_name, row_id, row_generation, kind, vmid, issued_revision,
			evidence, upid, node, outcome, settled_revision, settled_at
		) VALUES (?, 'session_runtime_replacements', 'b-start-rep', 'g2', 'config', 4042, 2,
			'S1', 'UPID:node:999:cfg:4042:root@pam:', NULL, 'failed', 2, ?)`, failedOp, formatSessionTime(now))
		if err != nil {
			t.Fatalf("insert failed outcome ledger: %v", err)
		}

		_, err = s.StartReplacedGeneration(ctx, StartReplacedGenerationInput{
			BindingExpect:     bExpect,
			ReplacementExpect: rExpect,
			ConfigOpID:        failedOp,
			Now:               now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict for outcome failed, got %v", err)
		}
		assertBindingUnchanged("config_ledger_outcome_failed")
	})

	// e. replacement that is still INTENT (not COMPLETE)
	t.Run("replacement_still_intent", func(t *testing.T) {
		intentExpect := rExpect
		intentExpect.State = "INTENT"
		_, err := s.StartReplacedGeneration(ctx, StartReplacedGenerationInput{
			BindingExpect:     bExpect,
			ReplacementExpect: intentExpect,
			ConfigOpID:        goodConfigOpID,
			Now:               now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict for replacement still INTENT, got %v", err)
		}
		assertBindingUnchanged("replacement_still_intent")

		// Also verify when DB replacement is actually still INTENT
		sIntent := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_start_intent_db.sqlite"))
		defer sIntent.Close()
		createTestReplacement(t, sIntent, "b-intent-db", 4061, 4062, "g1", "g2")
		_, _ = sIntent.db.ExecContext(ctx, `UPDATE session_runtime_bindings SET generation = 'g2', vmid = 4062, state = 'CREATING', pending_operation = 'create', revision = revision + 1 WHERE id = 'b-intent-db'`)
		bI, _ := sIntent.ReadBindingTuple(ctx, "b-intent-db")
		rI, _ := sIntent.ReadReplacementTuple(ctx, "b-intent-db", "g2")
		_, err = sIntent.StartReplacedGeneration(ctx, StartReplacedGenerationInput{
			BindingExpect:     bI,
			ReplacementExpect: rI,
			ConfigOpID:        goodConfigOpID,
			Now:               now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict for DB replacement in INTENT, got %v", err)
		}
	})

	// f. replacement that is quarantined (foreign_write = 1)
	t.Run("replacement_quarantined", func(t *testing.T) {
		// Create a separate store and quarantined replacement
		sQ := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_start_quar.sqlite"))
		defer sQ.Close()
		createTestReplacement(t, sQ, "b-q", 4043, 4044, "g1", "g2")
		// Trigger quarantine
		_, err := sQ.db.ExecContext(ctx, "UPDATE session_runtime_replacements SET target_workspace_volume_id = 'pool:ws-quar' WHERE runtime_binding_id = 'b-q'")
		if err != nil {
			t.Fatalf("quarantine replacement: %v", err)
		}
		rQuar, err := sQ.ReadReplacementTuple(ctx, "b-q", "g2")
		if err != nil || !rQuar.ForeignWrite {
			t.Fatalf("read quarantined tuple failed: %v", err)
		}
		bQ, _ := sQ.ReadBindingTuple(ctx, "b-q")

		_, err = sQ.StartReplacedGeneration(ctx, StartReplacedGenerationInput{
			BindingExpect:     bQ,
			ReplacementExpect: rQuar,
			ConfigOpID:        goodConfigOpID,
			Now:               now,
		})
		if !errors.Is(err, ErrIssuanceQuarantined) && !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceQuarantined or ErrIssuanceConflict, got %v", err)
		}
	})

	// g. replacement that holds an open issuance
	t.Run("replacement_holds_open_issuance", func(t *testing.T) {
		openExpect := rExpect
		openExpect.OpID = "some-open-op"
		_, err := s.StartReplacedGeneration(ctx, StartReplacedGenerationInput{
			BindingExpect:     bExpect,
			ReplacementExpect: openExpect,
			ConfigOpID:        goodConfigOpID,
			Now:               now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict for open issuance on replacement, got %v", err)
		}
		assertBindingUnchanged("replacement_holds_open_issuance")

		// Also verify when DB replacement actually holds an open issuance
		sOpen := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_start_open_op_db.sqlite"))
		defer sOpen.Close()
		createTestReplacement(t, sOpen, "b-open-db", 4071, 4072, "g1", "g2")
		_, _ = sOpen.db.ExecContext(ctx, `UPDATE session_runtime_bindings SET generation = 'g2', vmid = 4072, state = 'CREATING', pending_operation = 'create', revision = revision + 1 WHERE id = 'b-open-db'`)
		bO, _ := sOpen.ReadBindingTuple(ctx, "b-open-db")
		rO, _ := sOpen.ReadReplacementTuple(ctx, "b-open-db", "g2")
		rOOpen, err := sOpen.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     rO,
			NewPhase:   "clone_requested",
			Kind:       "clone",
			TargetVMID: 4072,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("open replacement issuance: %v", err)
		}
		_, err = sOpen.StartReplacedGeneration(ctx, StartReplacedGenerationInput{
			BindingExpect:     bO,
			ReplacementExpect: rOOpen,
			ConfigOpID:        goodConfigOpID,
			Now:               now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict for DB replacement with open op, got %v", err)
		}
	})

	// h. second completion for the same generation (a binding-keyed ledger row exists)
	t.Run("second_completion_same_generation", func(t *testing.T) {
		// Use a separate store so inserting a binding settlement doesn't prevent happy path
		s2 := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_start_second_comp.sqlite"))
		defer s2.Close()
		createTestReplacement(t, s2, "b-s2", 4051, 4052, "g1", "g2")

		_, err := s2.db.ExecContext(ctx, `UPDATE session_runtime_replacements SET
			state = 'COMPLETE', phase = 'destroy_requested', target_vmid = 4052, revision = revision + 1, completed_at = ?
			WHERE runtime_binding_id = 'b-s2' AND target_generation = 'g2'`, formatSessionTime(now))
		if err != nil {
			t.Fatalf("update replacement to COMPLETE: %v", err)
		}

		_, err = s2.db.ExecContext(ctx, `UPDATE session_runtime_bindings SET
			generation = 'g2', vmid = 4052, state = 'CREATING', pending_operation = 'create', revision = revision + 1
			WHERE id = 'b-s2'`)
		if err != nil {
			t.Fatalf("rebind binding: %v", err)
		}

		s2ConfigOpID := "cfg-s2-00000000000000000000000001"
		_, err = s2.db.ExecContext(ctx, `INSERT INTO session_op_settlements (
			op_id, table_name, row_id, row_generation, kind, vmid, issued_revision,
			evidence, upid, node, outcome, settled_revision, settled_at
		) VALUES (?, 'session_runtime_replacements', 'b-s2', 'g2', 'config', 4052, 2,
			'S0', NULL, NULL, 'succeeded', 2, ?)`, s2ConfigOpID, formatSessionTime(now))
		if err != nil {
			t.Fatalf("insert s2 config settlement: %v", err)
		}

		// Insert a binding-keyed ledger row for this generation
		_, err = s2.db.ExecContext(ctx, `INSERT INTO session_op_settlements (
			op_id, table_name, row_id, row_generation, kind, vmid, issued_revision,
			evidence, upid, node, outcome, settled_revision, settled_at
		) VALUES ('b-s2-prior-settle', 'session_runtime_bindings', 'b-s2', 'g2', 'config', 4052, 1,
			'S0', NULL, NULL, 'succeeded', 1, ?)`, formatSessionTime(now))
		if err != nil {
			t.Fatalf("insert binding ledger row: %v", err)
		}

		b2Expect, _ := s2.ReadBindingTuple(ctx, "b-s2")
		r2Expect, _ := s2.ReadReplacementTuple(ctx, "b-s2", "g2")

		_, err = s2.StartReplacedGeneration(ctx, StartReplacedGenerationInput{
			BindingExpect:     b2Expect,
			ReplacementExpect: r2Expect,
			ConfigOpID:        s2ConfigOpID,
			Now:               now,
		})
		if !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("expected ErrIssuanceConflict on second completion with existing binding ledger, got %v", err)
		}
	})

	// i. happy path!
	t.Run("happy_path", func(t *testing.T) {
		startedTuple, err := s.StartReplacedGeneration(ctx, StartReplacedGenerationInput{
			BindingExpect:     bExpect,
			ReplacementExpect: rExpect,
			ConfigOpID:        goodConfigOpID,
			Now:               now,
		})
		if err != nil {
			t.Fatalf("StartReplacedGeneration failed: %v", err)
		}

		if startedTuple.State != "STARTING" {
			t.Errorf("State = %q, want STARTING", startedTuple.State)
		}
		if startedTuple.PendingOperation != "start" {
			t.Errorf("PendingOperation = %q, want start", startedTuple.PendingOperation)
		}
		if startedTuple.OpKind != "start" {
			t.Errorf("OpKind = %q, want start", startedTuple.OpKind)
		}
		if startedTuple.OpID == "" {
			t.Errorf("OpID is empty")
		}
		if startedTuple.Revision != bExpect.Revision+2 {
			t.Errorf("Revision = %d, want %d", startedTuple.Revision, bExpect.Revision+2)
		}
		if startedTuple.OpIssuedRevision != startedTuple.Revision {
			t.Errorf("OpIssuedRevision = %d, want %d", startedTuple.OpIssuedRevision, startedTuple.Revision)
		}
		if startedTuple.VMID != 4042 {
			t.Errorf("VMID = %d, want 4042", startedTuple.VMID)
		}

		// Verify database persistence
		dbTuple, err := s.ReadBindingTuple(ctx, "b-start-rep")
		if err != nil {
			t.Fatalf("ReadBindingTuple: %v", err)
		}
		if dbTuple != startedTuple {
			t.Fatalf("persisted tuple = %+v, want %+v", dbTuple, startedTuple)
		}
	})
}

// TestReplacementIssuance_P1a_ConflationFix tests the 5 P1-a regression scenarios:
// (1) source 4111, target 4112: opening destroy succeeds, phase_target_vmid = 4111 and target_vmid is still 4112 afterwards;
// (2) the full attach-then-destroy handoff succeeds;
// (3) passing TargetVMID: 4112 for destroy is refused with nothing written;
// (4) the ledger row of the settled destroy has VMID 4111;
// (5) opening a clone when target_vmid is not set is refused.
func TestReplacementIssuance_P1a_ConflationFix(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()

	// (1) & (4): source 4111, target 4112: opening destroy succeeds, phase_target_vmid = 4111 and target_vmid is still 4112 afterwards;
	// settling destroy records VMID 4111 in ledger.
	s1 := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_p1a_1_4.sqlite"))
	defer s1.Close()
	var openDestroy ReplacementTuple

	t.Run("open_destroy_derives_source_vmid_preserves_target_vmid", func(t *testing.T) {
		var initial ReplacementTuple
		_, initial = createTestReplacement(t, s1, "b-p1a-1", 4111, 4112, "g1", "g2", "destroy_requested")
		var err error
		openDestroy, err = s1.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:   initial,
			NewPhase: "destroy_requested",
			Kind:     "destroy",
			Now:      now,
		})
		if err != nil {
			t.Fatalf("opening destroy failed: %v", err)
		}
		if openDestroy.OpTargetVMID != 4111 {
			t.Errorf("OpTargetVMID = %d, want 4111 (source VMID)", openDestroy.OpTargetVMID)
		}
		if openDestroy.TargetVMID != 4112 {
			t.Errorf("TargetVMID = %d, want 4112 (durable target VMID)", openDestroy.TargetVMID)
		}
		persisted, err := s1.ReadReplacementTuple(ctx, "b-p1a-1", "g2")
		if err != nil {
			t.Fatalf("ReadReplacementTuple: %v", err)
		}
		if persisted.OpTargetVMID != 4111 {
			t.Errorf("persisted OpTargetVMID = %d, want 4111", persisted.OpTargetVMID)
		}
		if persisted.TargetVMID != 4112 {
			t.Errorf("persisted TargetVMID = %d, want 4112", persisted.TargetVMID)
		}
		var dbTargetVMID, dbPhaseTargetVMID int
		err = s1.db.QueryRowContext(ctx, "SELECT COALESCE(target_vmid, 0), COALESCE(phase_target_vmid, 0) FROM session_runtime_replacements WHERE runtime_binding_id = 'b-p1a-1' AND target_generation = 'g2'").Scan(&dbTargetVMID, &dbPhaseTargetVMID)
		if err != nil {
			t.Fatalf("query db: %v", err)
		}
		if dbTargetVMID != 4112 {
			t.Errorf("db target_vmid = %d, want 4112", dbTargetVMID)
		}
		if dbPhaseTargetVMID != 4111 {
			t.Errorf("db phase_target_vmid = %d, want 4111", dbPhaseTargetVMID)
		}
	})

	// (2) the full attach-then-destroy handoff succeeds
	t.Run("full_attach_then_destroy_handoff_succeeds", func(t *testing.T) {
		s2 := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_p1a_2.sqlite"))
		defer s2.Close()
		_, moveInitial := createTestReplacement(t, s2, "b-p1a-2", 4111, 4112, "g1", "g2", "move_requested")
		openMove, err := s2.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     moveInitial,
			NewPhase:   "move_requested",
			Kind:       "move",
			TargetVMID: 4112,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("open move: %v", err)
		}
		moveUPID := "UPID:node:101:move:4112:root@pam:"
		recMove, err := s2.RecordReplacementTaskUPID(ctx, "b-p1a-2", "g2", openMove.OpID, moveUPID, now)
		if err != nil {
			t.Fatalf("record move upid: %v", err)
		}
		settledMove, err := s2.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   recMove,
			OpID:     openMove.OpID,
			Evidence: Evidence{Kind: "S1", UPID: moveUPID, Outcome: "succeeded"},
			NewPhase: "move_requested",
			Now:      now,
		})
		if err != nil {
			t.Fatalf("settle move: %v", err)
		}

		openAttach, err := s2.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     settledMove,
			NewPhase:   "move_requested",
			Kind:       "attach",
			TargetVMID: 4112,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("open attach: %v", err)
		}
		if openAttach.OpTargetVMID != 4112 || openAttach.TargetVMID != 4112 {
			t.Fatalf("open attach VMIDs: OpTargetVMID=%d, TargetVMID=%d", openAttach.OpTargetVMID, openAttach.TargetVMID)
		}

		handoffTuple, err := s2.HandoffReplacementIssuance(ctx, HandoffReplacementInput{
			Settle: SettleReplacementInput{
				Expect:   openAttach,
				OpID:     openAttach.OpID,
				Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
				NewPhase: "destroy_requested",
				Now:      now,
			},
			Next: OpenReplacementIssuanceInput{
				Kind:     "destroy",
				NewPhase: "destroy_requested",
				Now:      now,
			},
		})
		if err != nil {
			t.Fatalf("full attach-then-destroy handoff failed: %v", err)
		}
		if handoffTuple.OpKind != "destroy" {
			t.Errorf("handoff OpKind = %q, want destroy", handoffTuple.OpKind)
		}
		if handoffTuple.OpTargetVMID != 4111 {
			t.Errorf("handoff OpTargetVMID = %d, want 4111 (source VMID)", handoffTuple.OpTargetVMID)
		}
		if handoffTuple.TargetVMID != 4112 {
			t.Errorf("handoff TargetVMID = %d, want 4112 (durable target VMID)", handoffTuple.TargetVMID)
		}

		var attachLedgerVMID int
		err = s2.db.QueryRowContext(ctx, "SELECT vmid FROM session_op_settlements WHERE op_id = ? AND kind = 'attach'", openAttach.OpID).Scan(&attachLedgerVMID)
		if err != nil {
			t.Fatalf("query attach settlement: %v", err)
		}
		if attachLedgerVMID != 4112 {
			t.Errorf("attach settlement vmid = %d, want 4112", attachLedgerVMID)
		}
	})

	// (3) passing TargetVMID: 4112 for destroy is refused with nothing written
	t.Run("passing_target_vmid_for_destroy_refused", func(t *testing.T) {
		s3 := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_p1a_3.sqlite"))
		defer s3.Close()
		_, initial3 := createTestReplacement(t, s3, "b-p1a-3", 4111, 4112, "g1", "g2", "destroy_requested")
		_, err := s3.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     initial3,
			NewPhase:   "destroy_requested",
			Kind:       "destroy",
			TargetVMID: 4112,
			Now:        now,
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid when passing TargetVMID: 4112 for destroy, got %v", err)
		}
		afterRefused, err := s3.ReadReplacementTuple(ctx, "b-p1a-3", "g2")
		if err != nil {
			t.Fatalf("ReadReplacementTuple: %v", err)
		}
		if afterRefused != initial3 {
			t.Fatalf("row modified after refused destroy open: got %+v, want %+v", afterRefused, initial3)
		}
	})

	// (4) the ledger row of the settled destroy has VMID 4111
	t.Run("settled_destroy_ledger_records_source_vmid", func(t *testing.T) {
		settledDestroy, err := s1.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openDestroy,
			OpID:     openDestroy.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "destroy_requested",
			Complete: replacementComplete(true),
			Now:      now,
		})
		if err != nil {
			t.Fatalf("settle destroy failed: %v", err)
		}
		if settledDestroy.State != "COMPLETE" {
			t.Errorf("settledDestroy state = %q, want COMPLETE", settledDestroy.State)
		}
		var destroyLedgerVMID int
		err = s1.db.QueryRowContext(ctx, "SELECT vmid FROM session_op_settlements WHERE op_id = ? AND kind = 'destroy'", openDestroy.OpID).Scan(&destroyLedgerVMID)
		if err != nil {
			t.Fatalf("query destroy settlement: %v", err)
		}
		if destroyLedgerVMID != 4111 {
			t.Errorf("destroy settlement vmid = %d, want 4111 (source VMID)", destroyLedgerVMID)
		}
	})

	// (5) opening a clone when target_vmid is not set is refused
	t.Run("open_clone_when_target_vmid_not_set_is_refused", func(t *testing.T) {
		s5 := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_p1a_5.sqlite"))
		defer s5.Close()
		_, unsetTarget := createTestReplacement(t, s5, "b-p1a-5", 4111, 0, "g1", "g2")
		if unsetTarget.TargetVMID != 0 {
			t.Fatalf("expected TargetVMID == 0 on unset replacement, got %d", unsetTarget.TargetVMID)
		}
		// Passing TargetVMID: 4112 must be refused
		_, err := s5.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     unsetTarget,
			NewPhase:   "clone_requested",
			Kind:       "clone",
			TargetVMID: 4112,
			Now:        now,
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid when opening clone with unset target_vmid (TargetVMID: 4112), got %v", err)
		}

		// Passing TargetVMID: 0 must also be refused
		_, err = s5.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     unsetTarget,
			NewPhase:   "clone_requested",
			Kind:       "clone",
			TargetVMID: 0,
			Now:        now,
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid when opening clone with unset target_vmid (TargetVMID: 0), got %v", err)
		}

		afterUnset, err := s5.ReadReplacementTuple(ctx, "b-p1a-5", "g2")
		if err != nil {
			t.Fatalf("ReadReplacementTuple: %v", err)
		}
		if afterUnset != unsetTarget {
			t.Fatalf("row modified after refused clone open on unset target: got %+v, want %+v", afterUnset, unsetTarget)
		}
	})
}

// TestReplacementIssuance_P1b_CompleteRefusal tests the P1-b regression scenarios:
// for each of clone, config, move, attach settled with Complete: replacementComplete(true) the call is refused and the row
// (state INTENT, phase, revision, issuance fields) and the ledger are unchanged;
// destroy with Complete: replacementComplete(true) and outcome succeeded completes the row;
// destroy with outcome failed or rejected plus Complete: replacementComplete(true) is refused.
func TestReplacementIssuance_P1b_CompleteRefusal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()

	kinds := []struct {
		kind     string
		phase    string
		newPhase string
	}{
		{kind: "clone", phase: "clone_requested", newPhase: "clone_requested"},
		{kind: "config", phase: "clone_requested", newPhase: "clone_requested"},
		{kind: "move", phase: "move_requested", newPhase: "move_requested"},
		{kind: "attach", phase: "move_requested", newPhase: "move_requested"},
	}
	for _, tc := range kinds {
		t.Run(tc.kind+"_refuses_complete", func(t *testing.T) {
			s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_p1b_"+tc.kind+".sqlite"))
			defer s.Close()
			bindingID := "b-p1b-" + tc.kind
			var (
				openTuple ReplacementTuple
				err       error
			)
			switch tc.kind {
			case "clone":
				_, initTuple := createTestReplacement(t, s, bindingID, 4121, 4122, "g1", "g2", "clone_requested")
				openTuple, err = s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
					Expect:     initTuple,
					NewPhase:   "clone_requested",
					Kind:       "clone",
					TargetVMID: 4122,
					Now:        now,
				})
				if err != nil {
					t.Fatalf("open clone: %v", err)
				}
			case "config":
				_, initTuple := createTestReplacement(t, s, bindingID, 4121, 4122, "g1", "g2", "clone_requested")
				openClone, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
					Expect:     initTuple,
					NewPhase:   "clone_requested",
					Kind:       "clone",
					TargetVMID: 4122,
					Now:        now,
				})
				if err != nil {
					t.Fatalf("open clone: %v", err)
				}
				settledClone, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
					Expect:   openClone,
					OpID:     openClone.OpID,
					Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
					NewPhase: "clone_requested",
					Now:      now,
				})
				if err != nil {
					t.Fatalf("settle clone: %v", err)
				}
				openTuple, err = s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
					Expect:     settledClone,
					NewPhase:   "clone_requested",
					Kind:       "config",
					TargetVMID: 4122,
					Now:        now,
				})
				if err != nil {
					t.Fatalf("open config: %v", err)
				}
			case "move":
				_, initTuple := createTestReplacement(t, s, bindingID, 4121, 4122, "g1", "g2", "move_requested")
				openTuple, err = s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
					Expect:     initTuple,
					NewPhase:   "move_requested",
					Kind:       "move",
					TargetVMID: 4122,
					Now:        now,
				})
				if err != nil {
					t.Fatalf("open move: %v", err)
				}
			case "attach":
				_, initTuple := createTestReplacement(t, s, bindingID, 4121, 4122, "g1", "g2", "move_requested")
				openMove, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
					Expect:     initTuple,
					NewPhase:   "move_requested",
					Kind:       "move",
					TargetVMID: 4122,
					Now:        now,
				})
				if err != nil {
					t.Fatalf("open move: %v", err)
				}
				settledMove, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
					Expect:   openMove,
					OpID:     openMove.OpID,
					Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
					NewPhase: "move_requested",
					Now:      now,
				})
				if err != nil {
					t.Fatalf("settle move: %v", err)
				}
				openTuple, err = s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
					Expect:     settledMove,
					NewPhase:   "move_requested",
					Kind:       "attach",
					TargetVMID: 4122,
					Now:        now,
				})
				if err != nil {
					t.Fatalf("open attach: %v", err)
				}
			}

			// Settling with Complete: replacementComplete(true) must be refused with ErrIssuanceInvalid
			_, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
				Expect:   openTuple,
				OpID:     openTuple.OpID,
				Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
				NewPhase: tc.newPhase,
				Complete: replacementComplete(true),
				Now:      now,
			})
			if !errors.Is(err, ErrIssuanceInvalid) {
				t.Fatalf("expected ErrIssuanceInvalid when settling %s with Complete: replacementComplete(true), got %v", tc.kind, err)
			}

			// Verify row (state INTENT, phase, revision, issuance fields) and ledger are unchanged
			afterRow, err := s.ReadReplacementTuple(ctx, bindingID, "g2")
			if err != nil {
				t.Fatalf("ReadReplacementTuple: %v", err)
			}
			if afterRow != openTuple {
				t.Fatalf("row changed after refused complete on %s: got %+v, want %+v", tc.kind, afterRow, openTuple)
			}
			var count int
			err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ?", openTuple.OpID).Scan(&count)
			if err != nil || count != 0 {
				t.Fatalf("session_op_settlements count for %s = %d, want 0", tc.kind, count)
			}
		})
	}

	t.Run("destroy_complete_succeeded_completes_row", func(t *testing.T) {
		s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_p1b_dest_succ.sqlite"))
		defer s.Close()
		_, initTuple := createTestReplacement(t, s, "b-p1b-dest-succ", 4121, 4122, "g1", "g2", "destroy_requested")
		openTuple, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:   initTuple,
			NewPhase: "destroy_requested",
			Kind:     "destroy",
			Now:      now,
		})
		if err != nil {
			t.Fatalf("open destroy: %v", err)
		}

		settled, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openTuple,
			OpID:     openTuple.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "destroy_requested",
			Complete: replacementComplete(true),
			Now:      now,
		})
		if err != nil {
			t.Fatalf("settle destroy with succeeded + complete failed: %v", err)
		}
		if settled.State != "COMPLETE" {
			t.Errorf("settled state = %q, want COMPLETE", settled.State)
		}
		after, err := s.ReadReplacementTuple(ctx, "b-p1b-dest-succ", "g2")
		if err != nil {
			t.Fatalf("ReadReplacementTuple: %v", err)
		}
		if after.State != "COMPLETE" {
			t.Errorf("persisted state = %q, want COMPLETE", after.State)
		}
	})

	t.Run("destroy_complete_failed_or_rejected_refused", func(t *testing.T) {
		s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_p1b_dest_fail_rej.sqlite"))
		defer s.Close()
		// S1 failed with Complete: replacementComplete(true) is refused
		_, initFail := createTestReplacement(t, s, "b-p1b-dest-fail", 4121, 4122, "g1", "g2", "destroy_requested")
		openFail, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:   initFail,
			NewPhase: "destroy_requested",
			Kind:     "destroy",
			Now:      now,
		})
		if err != nil {
			t.Fatalf("open destroy for fail: %v", err)
		}
		upid := "UPID:node:99:destroy:4121:root@pam:"
		recFail, err := s.RecordReplacementTaskUPID(ctx, "b-p1b-dest-fail", "g2", openFail.OpID, upid, now)
		if err != nil {
			t.Fatalf("record upid: %v", err)
		}

		_, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   recFail,
			OpID:     openFail.OpID,
			Evidence: Evidence{Kind: "S1", UPID: upid, Outcome: "failed"},
			NewPhase: "destroy_requested",
			Complete: replacementComplete(true),
			Now:      now,
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid when settling destroy failed with Complete: replacementComplete(true), got %v", err)
		}
		afterFail, err := s.ReadReplacementTuple(ctx, "b-p1b-dest-fail", "g2")
		if err != nil {
			t.Fatalf("ReadReplacementTuple: %v", err)
		}
		if afterFail != recFail {
			t.Fatalf("row changed after refused complete on destroy failed: got %+v, want %+v", afterFail, recFail)
		}

		// S0 rejected with Complete: replacementComplete(true) is refused
		_, initRej := createTestReplacement(t, s, "b-p1b-dest-rej", 4123, 4124, "g1", "g2", "destroy_requested")
		openRej, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:   initRej,
			NewPhase: "destroy_requested",
			Kind:     "destroy",
			Now:      now,
		})
		if err != nil {
			t.Fatalf("open destroy for rej: %v", err)
		}
		_, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openRej,
			OpID:     openRej.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "rejected"},
			NewPhase: "destroy_requested",
			Complete: replacementComplete(true),
			Now:      now,
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid when settling destroy rejected with Complete: replacementComplete(true), got %v", err)
		}
		afterRej, err := s.ReadReplacementTuple(ctx, "b-p1b-dest-rej", "g2")
		if err != nil {
			t.Fatalf("ReadReplacementTuple: %v", err)
		}
		if afterRej != openRej {
			t.Fatalf("row changed after refused complete on destroy rejected: got %+v, want %+v", afterRej, openRej)
		}
	})

	t.Run("reread_tuple_non_final_with_complete_refuses_invalid", func(t *testing.T) {
		s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_p1b_reread.sqlite"))
		defer s.Close()
		_, initTuple := createTestReplacement(t, s, "b-p1b-reread", 4125, 4126, "g1", "g2")
		openTuple, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     initTuple,
			NewPhase:   "clone_requested",
			Kind:       "clone",
			TargetVMID: 4126,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("open clone: %v", err)
		}
		// Expect crafted to bypass upfront check by pretending to be destroy_requested/destroy
		spoofedExpect := openTuple
		spoofedExpect.Phase = ReplacementDestroyRequested
		spoofedExpect.OpKind = "destroy"
		_, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   spoofedExpect,
			OpID:     openTuple.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "destroy_requested",
			Complete: replacementComplete(true),
			Now:      now,
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid against reread tuple with Complete: replacementComplete(true) on non-destroy, got %v", err)
		}
	})
}

// -----------------------------------------------------------------------------------------
// Round 5: Phase Chain Enforcement Regression Tests
// -----------------------------------------------------------------------------------------

// TestReplacementIssuance_Chain_P1c_CloneCannotAdvancePhase tests P1-c:
// settling or handing off an open clone cannot advance the phase to move_requested (or open move).
// Both settle-only and handoff must refuse with ErrIssuanceInvalid and leave row and ledger unchanged.
func TestReplacementIssuance_Chain_P1c_CloneCannotAdvancePhase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()

	// Subcase 1: settle-only
	t.Run("settle_clone_with_phase_advance_refused", func(t *testing.T) {
		s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_p1c_settle.sqlite"))
		defer s.Close()

		_, initTuple := createTestReplacement(t, s, "b-p1c-settle", 4131, 4132, "g1", "g2")
		openTuple, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     initTuple,
			NewPhase:   "clone_requested",
			Kind:       "clone",
			TargetVMID: 4132,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("open clone: %v", err)
		}

		// Try settling clone as succeeded with NewPhase: move_requested (skipping config)
		_, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openTuple,
			OpID:     openTuple.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "move_requested",
			Now:      now,
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid when settling clone with NewPhase: move_requested, got %v", err)
		}

		// Assert replacement row (state INTENT, phase clone_requested, revision, open clone issuance fields) unchanged
		afterRow, err := s.ReadReplacementTuple(ctx, "b-p1c-settle", "g2")
		if err != nil {
			t.Fatalf("ReadReplacementTuple: %v", err)
		}
		if afterRow != openTuple {
			t.Fatalf("row modified after refused settle: got %+v, want %+v", afterRow, openTuple)
		}

		// Assert ledger has 0 rows
		var count int
		err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ?", openTuple.OpID).Scan(&count)
		if err != nil || count != 0 {
			t.Fatalf("session_op_settlements count = %d, want 0", count)
		}
	})

	// Subcase 2: handoff
	t.Run("handoff_clone_to_move_refused", func(t *testing.T) {
		s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_p1c_handoff.sqlite"))
		defer s.Close()

		_, initTuple := createTestReplacement(t, s, "b-p1c-handoff", 4133, 4134, "g1", "g2")
		openTuple, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     initTuple,
			NewPhase:   "clone_requested",
			Kind:       "clone",
			TargetVMID: 4134,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("open clone: %v", err)
		}

		// Try handing off clone directly to move in move_requested
		_, err = s.HandoffReplacementIssuance(ctx, HandoffReplacementInput{
			Settle: SettleReplacementInput{
				Expect:   openTuple,
				OpID:     openTuple.OpID,
				Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
				NewPhase: "move_requested",
				Now:      now,
			},
			Next: OpenReplacementIssuanceInput{
				Kind:       "move",
				NewPhase:   "move_requested",
				TargetVMID: 4134,
				Now:        now,
			},
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid when handing off clone to move, got %v", err)
		}

		// Assert replacement row and ledger unchanged
		afterRow, err := s.ReadReplacementTuple(ctx, "b-p1c-handoff", "g2")
		if err != nil {
			t.Fatalf("ReadReplacementTuple: %v", err)
		}
		if afterRow != openTuple {
			t.Fatalf("row modified after refused handoff: got %+v, want %+v", afterRow, openTuple)
		}
		var count int
		err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ?", openTuple.OpID).Scan(&count)
		if err != nil || count != 0 {
			t.Fatalf("session_op_settlements count = %d, want 0", count)
		}
	})
}

// TestReplacementIssuance_Chain_P1d_RejectedCannotAuthorizeNext tests P1-d:
// open clone, settle with S0 rejected, hand off to config in clone_requested is refused.
func TestReplacementIssuance_Chain_P1d_RejectedCannotAuthorizeNext(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_p1d.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()

	_, initTuple := createTestReplacement(t, s, "b-p1d", 4135, 4136, "g1", "g2")
	openTuple, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     initTuple,
		NewPhase:   "clone_requested",
		Kind:       "clone",
		TargetVMID: 4136,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("open clone: %v", err)
	}

	// Hand off rejected clone to config must be refused
	_, err = s.HandoffReplacementIssuance(ctx, HandoffReplacementInput{
		Settle: SettleReplacementInput{
			Expect:   openTuple,
			OpID:     openTuple.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "rejected"},
			NewPhase: "clone_requested",
			Now:      now,
		},
		Next: OpenReplacementIssuanceInput{
			Kind:       "config",
			NewPhase:   "clone_requested",
			TargetVMID: 4136,
			Now:        now,
		},
	})
	if !errors.Is(err, ErrIssuanceInvalid) {
		t.Fatalf("expected ErrIssuanceInvalid when handing off rejected clone to config, got %v", err)
	}

	// Assert replacement row and ledger unchanged
	afterRow, err := s.ReadReplacementTuple(ctx, "b-p1d", "g2")
	if err != nil {
		t.Fatalf("ReadReplacementTuple: %v", err)
	}
	if afterRow != openTuple {
		t.Fatalf("row modified after refused rejected handoff: got %+v, want %+v", afterRow, openTuple)
	}
	var count int
	err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM session_op_settlements WHERE op_id = ?", openTuple.OpID).Scan(&count)
	if err != nil || count != 0 {
		t.Fatalf("session_op_settlements count = %d, want 0", count)
	}
}

// TestReplacementIssuance_Chain_LaterKindRequiresPrecedingSucceeded tests:
// - opening config without a succeeded clone is refused;
// - after a succeeded clone, opening config is accepted;
// - opening a second config after a succeeded config is refused;
// - attach without a succeeded move is refused.
func TestReplacementIssuance_Chain_LaterKindRequiresPrecedingSucceeded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()

	t.Run("config_without_succeeded_clone_refused", func(t *testing.T) {
		s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_conf_no_clone.sqlite"))
		defer s.Close()

		_, initTuple := createTestReplacement(t, s, "b-conf-no-clone", 4137, 4138, "g1", "g2", "clone_requested")
		_, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     initTuple,
			NewPhase:   "clone_requested",
			Kind:       "config",
			TargetVMID: 4138,
			Now:        now,
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid when opening config without succeeded clone, got %v", err)
		}
		afterRow, err := s.ReadReplacementTuple(ctx, "b-conf-no-clone", "g2")
		if err != nil {
			t.Fatalf("ReadReplacementTuple: %v", err)
		}
		if afterRow != initTuple {
			t.Fatalf("row modified after refused config open: got %+v, want %+v", afterRow, initTuple)
		}
	})

	t.Run("config_after_succeeded_clone_accepted_second_config_refused", func(t *testing.T) {
		s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_conf_after_clone.sqlite"))
		defer s.Close()

		_, initTuple := createTestReplacement(t, s, "b-conf-ok", 4139, 4140, "g1", "g2")
		openClone, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     initTuple,
			NewPhase:   "clone_requested",
			Kind:       "clone",
			TargetVMID: 4140,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("open clone: %v", err)
		}
		settledClone, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openClone,
			OpID:     openClone.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "clone_requested",
			Now:      now,
		})
		if err != nil {
			t.Fatalf("settle clone: %v", err)
		}

		// Opening config after succeeded clone must succeed
		openConfig, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     settledClone,
			NewPhase:   "clone_requested",
			Kind:       "config",
			TargetVMID: 4140,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("open config after succeeded clone failed: %v", err)
		}
		if openConfig.OpKind != "config" {
			t.Errorf("OpKind = %q, want config", openConfig.OpKind)
		}

		// Settle config as succeeded
		settledConfig, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openConfig,
			OpID:     openConfig.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			Now:      now,
		})
		if err != nil {
			t.Fatalf("settle config: %v", err)
		}
		if settledConfig.Phase != "move_requested" || settledConfig.State != "INTENT" {
			t.Fatalf("succeeded final config must move the row to move_requested, got %s/%s", settledConfig.State, settledConfig.Phase)
		}

		// Opening a second config after a succeeded config must be refused
		_, err = s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     settledConfig,
			NewPhase:   "clone_requested",
			Kind:       "config",
			TargetVMID: 4140,
			Now:        now,
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid when opening second config, got %v", err)
		}
	})

	t.Run("attach_without_succeeded_move_refused", func(t *testing.T) {
		s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_att_no_move.sqlite"))
		defer s.Close()

		_, initTuple := createTestReplacement(t, s, "b-att-no-move", 4141, 4142, "g1", "g2", "move_requested")
		_, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     initTuple,
			NewPhase:   "move_requested",
			Kind:       "attach",
			TargetVMID: 4142,
			Now:        now,
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid when opening attach without succeeded move, got %v", err)
		}
		afterRow, err := s.ReadReplacementTuple(ctx, "b-att-no-move", "g2")
		if err != nil {
			t.Fatalf("ReadReplacementTuple: %v", err)
		}
		if afterRow != initTuple {
			t.Fatalf("row modified after refused attach open: got %+v, want %+v", afterRow, initTuple)
		}
	})
}

// TestReplacementIssuance_Chain_FullHappyChain tests the full happy chain through the API:
// clone, config (settle alone, then phase advance with move_requested opened as the first issuance of next phase),
// move, attach, destroy with Complete: replacementComplete(true).
// Also tests the chain where no attach is needed (move succeeded advances to destroy_requested).
func TestReplacementIssuance_Chain_FullHappyChain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()

	// Subcase 1: with attach
	t.Run("full_chain_with_attach", func(t *testing.T) {
		s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_happy_attach.sqlite"))
		defer s.Close()

		bindingID := "b-happy-att"
		sourceVMID := 4151
		targetVMID := 4152
		_, initTuple := createTestReplacement(t, s, bindingID, sourceVMID, targetVMID, "g1", "g2")

		// 1. Open clone in clone_requested
		openClone, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     initTuple,
			NewPhase:   "clone_requested",
			Kind:       "clone",
			TargetVMID: targetVMID,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("open clone: %v", err)
		}
		cloneUPID := "UPID:node:101:clone:4152:root@pam:"
		recClone, err := s.RecordReplacementTaskUPID(ctx, bindingID, "g2", openClone.OpID, cloneUPID, now)
		if err != nil {
			t.Fatalf("record clone upid: %v", err)
		}

		// 2. Settle clone alone (phase clone_requested)
		settledClone, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   recClone,
			OpID:     openClone.OpID,
			Evidence: Evidence{Kind: "S1", UPID: cloneUPID, Outcome: "succeeded"},
			NewPhase: "clone_requested",
			Now:      now,
		})
		if err != nil {
			t.Fatalf("settle clone: %v", err)
		}

		// 3. Open config in clone_requested
		openConfig, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     settledClone,
			NewPhase:   "clone_requested",
			Kind:       "config",
			TargetVMID: targetVMID,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("open config: %v", err)
		}

		// 4. Settle config alone with phase advance to move_requested
		settledConfig, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openConfig,
			OpID:     openConfig.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "move_requested",
			Now:      now,
		})
		if err != nil {
			t.Fatalf("settle config: %v", err)
		}

		// 5. Open move as first issuance of next phase (move_requested)
		openMove, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     settledConfig,
			NewPhase:   "move_requested",
			Kind:       "move",
			TargetVMID: targetVMID,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("open move advancing phase: %v", err)
		}
		moveUPID := "UPID:node:102:move:4152:root@pam:"
		recMove, err := s.RecordReplacementTaskUPID(ctx, bindingID, "g2", openMove.OpID, moveUPID, now)
		if err != nil {
			t.Fatalf("record move upid: %v", err)
		}

		// 6. Settle move alone (phase move_requested)
		settledMove, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   recMove,
			OpID:     openMove.OpID,
			Evidence: Evidence{Kind: "S1", UPID: moveUPID, Outcome: "succeeded"},
			NewPhase: "move_requested",
			Now:      now,
		})
		if err != nil {
			t.Fatalf("settle move: %v", err)
		}

		// 7. Open attach in move_requested
		openAttach, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     settledMove,
			NewPhase:   "move_requested",
			Kind:       "attach",
			TargetVMID: targetVMID,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("open attach: %v", err)
		}

		// 8. Settle attach advancing to destroy_requested
		settledAttach, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openAttach,
			OpID:     openAttach.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "destroy_requested",
			Now:      now,
		})
		if err != nil {
			t.Fatalf("settle attach advancing phase: %v", err)
		}

		// 9. Open destroy in destroy_requested
		openDestroy, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:   settledAttach,
			NewPhase: "destroy_requested",
			Kind:     "destroy",
			Now:      now,
		})
		if err != nil {
			t.Fatalf("open destroy: %v", err)
		}
		destUPID := "UPID:node:103:destroy:4151:root@pam:"
		recDestroy, err := s.RecordReplacementTaskUPID(ctx, bindingID, "g2", openDestroy.OpID, destUPID, now)
		if err != nil {
			t.Fatalf("record destroy upid: %v", err)
		}

		// 10. Settle destroy with Complete: replacementComplete(true)
		settledDestroy, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   recDestroy,
			OpID:     openDestroy.OpID,
			Evidence: Evidence{Kind: "S1", UPID: destUPID, Outcome: "succeeded"},
			NewPhase: "destroy_requested",
			Complete: replacementComplete(true),
			Now:      now,
		})
		if err != nil {
			t.Fatalf("settle destroy with Complete: %v", err)
		}
		if settledDestroy.State != "COMPLETE" {
			t.Errorf("final state = %q, want COMPLETE", settledDestroy.State)
		}

		// Assert all ledger rows
		rows, err := s.db.QueryContext(ctx, `SELECT kind, vmid, evidence, outcome FROM session_op_settlements
			WHERE table_name = 'session_runtime_replacements' AND row_id = ? AND row_generation = 'g2'
			ORDER BY rowid ASC`, bindingID)
		if err != nil {
			t.Fatalf("query ledger rows: %v", err)
		}
		defer rows.Close()

		type ledgerEntry struct {
			kind, evidence, outcome string
			vmid                    int
		}
		var entries []ledgerEntry
		for rows.Next() {
			var e ledgerEntry
			if err := rows.Scan(&e.kind, &e.vmid, &e.evidence, &e.outcome); err != nil {
				t.Fatalf("scan ledger entry: %v", err)
			}
			entries = append(entries, e)
		}
		if len(entries) != 5 {
			t.Fatalf("expected 5 ledger entries, got %d: %+v", len(entries), entries)
		}
		expectedEntries := []ledgerEntry{
			{kind: "clone", vmid: targetVMID, evidence: "S1", outcome: "succeeded"},
			{kind: "config", vmid: targetVMID, evidence: "S0", outcome: "succeeded"},
			{kind: "move", vmid: targetVMID, evidence: "S1", outcome: "succeeded"},
			{kind: "attach", vmid: targetVMID, evidence: "S0", outcome: "succeeded"},
			{kind: "destroy", vmid: sourceVMID, evidence: "S1", outcome: "succeeded"},
		}
		for i, exp := range expectedEntries {
			if entries[i] != exp {
				t.Errorf("entry %d = %+v, want %+v", i, entries[i], exp)
			}
		}

		// Final row persistence verification
		finalRow, err := s.ReadReplacementTuple(ctx, bindingID, "g2")
		if err != nil {
			t.Fatalf("ReadReplacementTuple: %v", err)
		}
		if finalRow.State != "COMPLETE" {
			t.Errorf("persisted state = %q, want COMPLETE", finalRow.State)
		}
	})

	// Subcase 2: where no attach is needed (move succeeded advances to destroy_requested)
	t.Run("full_chain_without_attach", func(t *testing.T) {
		s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_happy_no_attach.sqlite"))
		defer s.Close()

		bindingID := "b-happy-no-att"
		sourceVMID := 4153
		targetVMID := 4154
		_, initTuple := createTestReplacement(t, s, bindingID, sourceVMID, targetVMID, "g1", "g2")

		// 1. Open clone
		openClone, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     initTuple,
			NewPhase:   "clone_requested",
			Kind:       "clone",
			TargetVMID: targetVMID,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("open clone: %v", err)
		}
		// Settle clone alone
		settledClone, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openClone,
			OpID:     openClone.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "clone_requested",
			Now:      now,
		})
		if err != nil {
			t.Fatalf("settle clone: %v", err)
		}

		// 2. Open config, settle config advancing to move_requested
		openConfig, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     settledClone,
			NewPhase:   "clone_requested",
			Kind:       "config",
			TargetVMID: targetVMID,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("open config: %v", err)
		}
		settledConfig, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openConfig,
			OpID:     openConfig.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "move_requested",
			Now:      now,
		})
		if err != nil {
			t.Fatalf("settle config advancing to move_requested: %v", err)
		}

		// 3. Open move in move_requested
		openMove, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:     settledConfig,
			NewPhase:   "move_requested",
			Kind:       "move",
			TargetVMID: targetVMID,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("open move: %v", err)
		}

		// 4. Settle move directly advancing to destroy_requested (no attach needed!)
		settledMove, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openMove,
			OpID:     openMove.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "destroy_requested",
			Now:      now,
		})
		if err != nil {
			t.Fatalf("settle move advancing to destroy_requested: %v", err)
		}

		// 5. Open destroy in destroy_requested
		openDestroy, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:   settledMove,
			NewPhase: "destroy_requested",
			Kind:     "destroy",
			Now:      now,
		})
		if err != nil {
			t.Fatalf("open destroy: %v", err)
		}

		// 6. Settle destroy with Complete: replacementComplete(true)
		settledDestroy, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openDestroy,
			OpID:     openDestroy.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "destroy_requested",
			Complete: replacementComplete(true),
			Now:      now,
		})
		if err != nil {
			t.Fatalf("settle destroy: %v", err)
		}
		if settledDestroy.State != "COMPLETE" {
			t.Errorf("state = %q, want COMPLETE", settledDestroy.State)
		}
	})
}

// TestReplacementIssuance_Chain_RetryRejectedMove tests:
// a rejected move followed by SettleReplacementIssuance alone (phase unchanged) is allowed,
// and a retry opens move again only through the rule 1 check (the preceding kind for move is none,
// so it is the first kind: allowed when no succeeded move row exists yet).
func TestReplacementIssuance_Chain_RetryRejectedMove(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_retry_move.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()

	bindingID := "b-retry-mv"
	sourceVMID := 4161
	targetVMID := 4162
	_, initTuple := createTestReplacement(t, s, bindingID, sourceVMID, targetVMID, "g1", "g2", "move_requested")

	// 1. Open move
	openMove, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     initTuple,
		NewPhase:   "move_requested",
		Kind:       "move",
		TargetVMID: targetVMID,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("open move: %v", err)
	}

	// 2. Settle move as rejected with phase unchanged
	settledRejected, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect:   openMove,
		OpID:     openMove.OpID,
		Evidence: Evidence{Kind: "S0", Outcome: "rejected"},
		NewPhase: "move_requested",
		Now:      now,
	})
	if err != nil {
		t.Fatalf("settle rejected move: %v", err)
	}
	if settledRejected.Phase != "move_requested" {
		t.Errorf("Phase = %q, want move_requested", settledRejected.Phase)
	}
	if settledRejected.OpID != "" {
		t.Errorf("OpID = %q, want empty", settledRejected.OpID)
	}

	// 3. Retry opens move again through rule 1 (preceding kind is none, no succeeded move exists)
	retryMove, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect:     settledRejected,
		NewPhase:   "move_requested",
		Kind:       "move",
		TargetVMID: targetVMID,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("retry open move failed: %v", err)
	}
	if retryMove.OpKind != "move" {
		t.Errorf("retry OpKind = %q, want move", retryMove.OpKind)
	}
}

// TestReplacementIssuance_Chain_HelperTable is a table-driven unit test of the chain helpers.
func TestReplacementIssuance_Chain_HelperTable(t *testing.T) {
	t.Parallel()
	// 1. replacementPhaseChains definitions
	t.Run("chain_table_entries", func(t *testing.T) {
		// clone_requested
		entry, ok := replacementPhaseChains[ReplacementCloneRequested]
		if !ok {
			t.Fatalf("missing clone_requested in replacementPhaseChains")
		}
		if entry.FirstKind != "clone" {
			t.Errorf("clone_requested FirstKind = %q, want clone", entry.FirstKind)
		}
		if len(entry.Chain) != 2 || entry.Chain[0] != "clone" || entry.Chain[1] != "config" {
			t.Errorf("clone_requested Chain = %v, want [clone config]", entry.Chain)
		}
		if len(entry.AdvanceKinds) != 1 || entry.AdvanceKinds[0] != "config" {
			t.Errorf("clone_requested AdvanceKinds = %v, want [config]", entry.AdvanceKinds)
		}
		if entry.NextPhase != ReplacementMoveRequested {
			t.Errorf("clone_requested NextPhase = %q, want %q", entry.NextPhase, ReplacementMoveRequested)
		}

		// move_requested
		entry, ok = replacementPhaseChains[ReplacementMoveRequested]
		if !ok {
			t.Fatalf("missing move_requested in replacementPhaseChains")
		}
		if entry.FirstKind != "move" {
			t.Errorf("move_requested FirstKind = %q, want move", entry.FirstKind)
		}
		if len(entry.Chain) != 2 || entry.Chain[0] != "move" || entry.Chain[1] != "attach" {
			t.Errorf("move_requested Chain = %v, want [move attach]", entry.Chain)
		}
		if len(entry.AdvanceKinds) != 2 || entry.AdvanceKinds[0] != "move" || entry.AdvanceKinds[1] != "attach" {
			t.Errorf("move_requested AdvanceKinds = %v, want [move attach]", entry.AdvanceKinds)
		}
		if entry.NextPhase != ReplacementDestroyRequested {
			t.Errorf("move_requested NextPhase = %q, want %q", entry.NextPhase, ReplacementDestroyRequested)
		}

		// destroy_requested
		entry, ok = replacementPhaseChains[ReplacementDestroyRequested]
		if !ok {
			t.Fatalf("missing destroy_requested in replacementPhaseChains")
		}
		if entry.FirstKind != "destroy" {
			t.Errorf("destroy_requested FirstKind = %q, want destroy", entry.FirstKind)
		}
		if len(entry.Chain) != 1 || entry.Chain[0] != "destroy" {
			t.Errorf("destroy_requested Chain = %v, want [destroy]", entry.Chain)
		}
		if len(entry.AdvanceKinds) != 1 || entry.AdvanceKinds[0] != "destroy" {
			t.Errorf("destroy_requested AdvanceKinds = %v, want [destroy]", entry.AdvanceKinds)
		}
		if entry.NextPhase != "" {
			t.Errorf("destroy_requested NextPhase = %q, want empty", entry.NextPhase)
		}

		// reserved and target_reserved are not request phases
		if _, ok := replacementPhaseChains[ReplacementReserved]; ok {
			t.Errorf("reserved should not be in replacementPhaseChains")
		}
		if _, ok := replacementPhaseChains[ReplacementTargetReserved]; ok {
			t.Errorf("target_reserved should not be in replacementPhaseChains")
		}
	})

	// 2. chainFirstKind / isChainFirstKind
	t.Run("chainFirstKind", func(t *testing.T) {
		tests := []struct {
			phase    string
			wantKind string
		}{
			{ReplacementCloneRequested, "clone"},
			{ReplacementMoveRequested, "move"},
			{ReplacementDestroyRequested, "destroy"},
			{ReplacementReserved, ""},
			{ReplacementTargetReserved, ""},
			{"bogus_phase", ""},
		}
		for _, tc := range tests {
			got := chainFirstKind(tc.phase)
			if got != tc.wantKind {
				t.Errorf("chainFirstKind(%q) = %q, want %q", tc.phase, got, tc.wantKind)
			}
			isFirst := isChainFirstKind(tc.phase, tc.wantKind)
			wantIsFirst := tc.wantKind != ""
			if isFirst != wantIsFirst {
				t.Errorf("isChainFirstKind(%q, %q) = %v, want %v", tc.phase, tc.wantKind, isFirst, wantIsFirst)
			}
		}
	})

	// 3. chainPrecedingKind
	t.Run("chainPrecedingKind", func(t *testing.T) {
		tests := []struct {
			phase    string
			kind     string
			wantPrec string
			wantOk   bool
		}{
			{ReplacementCloneRequested, "clone", "", true},
			{ReplacementCloneRequested, "config", "clone", true},
			{ReplacementCloneRequested, "move", "", false},
			{ReplacementMoveRequested, "move", "", true},
			{ReplacementMoveRequested, "attach", "move", true},
			{ReplacementMoveRequested, "clone", "", false},
			{ReplacementDestroyRequested, "destroy", "", true},
			{ReplacementDestroyRequested, "clone", "", false},
			{ReplacementTargetReserved, "clone", "", false},
			{"unknown", "clone", "", false},
		}
		for _, tc := range tests {
			prec, ok := chainPrecedingKind(tc.phase, tc.kind)
			if ok != tc.wantOk || prec != tc.wantPrec {
				t.Errorf("chainPrecedingKind(%q, %q) = (%q, %v), want (%q, %v)", tc.phase, tc.kind, prec, ok, tc.wantPrec, tc.wantOk)
			}
		}
	})

	// 4. kindMayAdvancePhase
	t.Run("kindMayAdvancePhase", func(t *testing.T) {
		tests := []struct {
			phase       string
			kind        string
			wantAdvance bool
		}{
			{ReplacementCloneRequested, "clone", false}, // P1-c: clone cannot advance phase
			{ReplacementCloneRequested, "config", true},
			{ReplacementMoveRequested, "move", true},   // advance when no attach needed
			{ReplacementMoveRequested, "attach", true}, // advance after attach
			{ReplacementDestroyRequested, "destroy", true},
			{ReplacementDestroyRequested, "clone", false},
			{ReplacementTargetReserved, "clone", false},
		}
		for _, tc := range tests {
			got := kindMayAdvancePhase(tc.phase, tc.kind)
			if got != tc.wantAdvance {
				t.Errorf("kindMayAdvancePhase(%q, %q) = %v, want %v", tc.phase, tc.kind, got, tc.wantAdvance)
			}
		}
	})

	// 5. validChainNextPhase
	t.Run("validChainNextPhase", func(t *testing.T) {
		tests := []struct {
			from, to string
			want     bool
		}{
			{ReplacementReserved, ReplacementCloneRequested, true},
			{ReplacementTargetReserved, ReplacementCloneRequested, true},
			{ReplacementCloneRequested, ReplacementMoveRequested, true},
			{ReplacementMoveRequested, ReplacementDestroyRequested, true},
			// Invalid transitions:
			{ReplacementReserved, ReplacementMoveRequested, false},
			{ReplacementTargetReserved, ReplacementDestroyRequested, false},
			{ReplacementCloneRequested, ReplacementDestroyRequested, false},
			{ReplacementMoveRequested, ReplacementCloneRequested, false},
			{ReplacementDestroyRequested, ReplacementCloneRequested, false},
			{ReplacementCloneRequested, ReplacementCloneRequested, false},
			{"unknown", ReplacementCloneRequested, false},
		}
		for _, tc := range tests {
			got := validChainNextPhase(tc.from, tc.to)
			if got != tc.want {
				t.Errorf("validChainNextPhase(%q, %q) = %v, want %v", tc.from, tc.to, got, tc.want)
			}
		}
	})

	// 6. validChainHandoff
	t.Run("validChainHandoff", func(t *testing.T) {
		tests := []struct {
			sPhase, sKind string
			nPhase, nKind string
			want          bool
		}{
			// Same phase handoff:
			{ReplacementCloneRequested, "clone", ReplacementCloneRequested, "config", true},
			{ReplacementMoveRequested, "move", ReplacementMoveRequested, "attach", true},
			// Same phase invalid:
			{ReplacementCloneRequested, "clone", ReplacementCloneRequested, "clone", false},
			{ReplacementCloneRequested, "config", ReplacementCloneRequested, "config", false},
			{ReplacementMoveRequested, "move", ReplacementMoveRequested, "move", false},
			{ReplacementMoveRequested, "attach", ReplacementMoveRequested, "attach", false},
			{ReplacementDestroyRequested, "destroy", ReplacementDestroyRequested, "destroy", false},

			// Next phase handoff:
			{ReplacementCloneRequested, "config", ReplacementMoveRequested, "move", true},
			{ReplacementMoveRequested, "move", ReplacementDestroyRequested, "destroy", true},
			{ReplacementMoveRequested, "attach", ReplacementDestroyRequested, "destroy", true},
			// Next phase invalid (P1-c: clone cannot hand off to move in move_requested):
			{ReplacementCloneRequested, "clone", ReplacementMoveRequested, "move", false},
			{ReplacementCloneRequested, "clone", ReplacementMoveRequested, "attach", false},
			{ReplacementCloneRequested, "config", ReplacementMoveRequested, "attach", false},
			{ReplacementMoveRequested, "move", ReplacementDestroyRequested, "clone", false},
			{ReplacementDestroyRequested, "destroy", "complete", "destroy", false},
		}
		for _, tc := range tests {
			got := validChainHandoff(tc.sPhase, tc.sKind, tc.nPhase, tc.nKind)
			if got != tc.want {
				t.Errorf("validChainHandoff(%s/%s -> %s/%s) = %v, want %v", tc.sPhase, tc.sKind, tc.nPhase, tc.nKind, got, tc.want)
			}
		}
	})
}

// Tests for WP-01B-T3b round 6: final settlement must advance phase or complete row (no stranding).

func TestReplacementIssuance_FinalSettlement_StrandedSequences(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Sequence 1 (codex-b finding 1):
	// Settle final config of clone_requested as succeeded with NewPhase omitted.
	// Must DERIVE move_requested, moving the row to (phase: move_requested, state: INTENT).
	t.Run("config_omitted_newphase_derives_advance", func(t *testing.T) {
		s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_strand_1.sqlite"))
		_, initTuple := createTestReplacement(t, s, "b-strand-config", 4201, 4202, "g1", "g2", "clone_requested")

		openedClone, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:   initTuple,
			NewPhase: "clone_requested",
			Kind:     "clone",
		})
		if err != nil {
			t.Fatalf("open clone: %v", err)
		}
		settledClone, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openedClone,
			OpID:     openedClone.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "clone_requested",
		})
		if err != nil {
			t.Fatalf("settle clone: %v", err)
		}

		openedConfig, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:   settledClone,
			NewPhase: "clone_requested",
			Kind:     "config",
		})
		if err != nil {
			t.Fatalf("open config: %v", err)
		}

		// Settle config with NewPhase omitted (empty string)
		settledConfig, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openedConfig,
			OpID:     openedConfig.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			// NewPhase omitted: must derive move_requested!
		})
		if err != nil {
			t.Fatalf("settle config with omitted NewPhase: %v", err)
		}

		if settledConfig.Phase != "move_requested" {
			t.Errorf("settled config Phase = %q, want move_requested (derived)", settledConfig.Phase)
		}
		if settledConfig.State != "INTENT" {
			t.Errorf("settled config State = %q, want INTENT", settledConfig.State)
		}
		if settledConfig.OpID != "" {
			t.Errorf("settled config OpID = %q, want empty", settledConfig.OpID)
		}

		rTuple, err := s.ReadReplacementTuple(ctx, "b-strand-config", "g2")
		if err != nil {
			t.Fatalf("read replacement tuple: %v", err)
		}
		if rTuple.Phase != "move_requested" || rTuple.State != "INTENT" || rTuple.OpID != "" {
			t.Errorf("read tuple = (%s, %s, op=%q), want (move_requested, INTENT, empty op)", rTuple.Phase, rTuple.State, rTuple.OpID)
		}

		// Verify next issuance (move) can now be opened as first issuance of move_requested
		openedMove, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:   settledConfig,
			NewPhase: "move_requested",
			Kind:     "move",
		})
		if err != nil {
			t.Fatalf("open move after derived advance: %v", err)
		}
		if openedMove.Phase != "move_requested" || openedMove.OpKind != "move" {
			t.Errorf("opened move = (%s, %s), want (move_requested, move)", openedMove.Phase, openedMove.OpKind)
		}
	})

	// 2. Settle config with explicit NewPhase: "clone_requested" (trying to stay in clone_requested)
	// Must be REFUSED with ErrIssuanceInvalid, leaving row and ledger unchanged.
	t.Run("config_same_phase_refused", func(t *testing.T) {
		s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_strand_2.sqlite"))
		_, initTuple := createTestReplacement(t, s, "b-strand-cfg-same", 4203, 4204, "g1", "g2", "clone_requested")

		openedClone, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:   initTuple,
			NewPhase: "clone_requested",
			Kind:     "clone",
		})
		if err != nil {
			t.Fatalf("open clone: %v", err)
		}
		settledClone, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openedClone,
			OpID:     openedClone.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "clone_requested",
		})
		if err != nil {
			t.Fatalf("settle clone: %v", err)
		}

		openedConfig, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:   settledClone,
			NewPhase: "clone_requested",
			Kind:     "config",
		})
		if err != nil {
			t.Fatalf("open config: %v", err)
		}

		// Try settling config with NewPhase: "clone_requested"
		_, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openedConfig,
			OpID:     openedConfig.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "clone_requested",
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid when settling config with clone_requested, got %v", err)
		}

		// Assert replacement row unchanged
		rTuple, err := s.ReadReplacementTuple(ctx, "b-strand-cfg-same", "g2")
		if err != nil {
			t.Fatalf("read replacement: %v", err)
		}
		if rTuple.Phase != "clone_requested" || rTuple.OpID != openedConfig.OpID || rTuple.Revision != openedConfig.Revision {
			t.Errorf("tuple modified after refused settle: got %+v", rTuple)
		}

		var ledgerCount int
		err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_op_settlements WHERE table_name = 'session_runtime_replacements' AND row_id = 'b-strand-cfg-same' AND row_generation = 'g2' AND kind = 'config'`).Scan(&ledgerCount)
		if err != nil {
			t.Fatalf("query ledger: %v", err)
		}
		if ledgerCount != 0 {
			t.Errorf("ledger has %d config rows, want 0", ledgerCount)
		}
	})

	// 3. Sequence 2 (codex-b finding 2):
	// Settle final destroy of destroy_requested as succeeded with Complete=false.
	// Must be REFUSED with ErrIssuanceInvalid, leaving row and ledger unchanged.
	t.Run("destroy_complete_false_refused", func(t *testing.T) {
		s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_strand_3.sqlite"))
		_, initTuple := createTestReplacement(t, s, "b-strand-destroy", 4205, 4206, "g1", "g2", "destroy_requested")

		openedDestroy, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect:   initTuple,
			NewPhase: "destroy_requested",
			Kind:     "destroy",
		})
		if err != nil {
			t.Fatalf("open destroy: %v", err)
		}

		// Settle destroy with Complete: replacementComplete(false)
		_, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openedDestroy,
			OpID:     openedDestroy.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			Complete: replacementComplete(false),
		})
		if !errors.Is(err, ErrIssuanceInvalid) {
			t.Fatalf("expected ErrIssuanceInvalid when settling destroy with Complete: replacementComplete(false), got %v", err)
		}

		// Assert row is unchanged
		rTuple, err := s.ReadReplacementTuple(ctx, "b-strand-destroy", "g2")
		if err != nil {
			t.Fatalf("read replacement tuple: %v", err)
		}
		if rTuple.State != "INTENT" || rTuple.Phase != "destroy_requested" || rTuple.OpID != openedDestroy.OpID || rTuple.Revision != openedDestroy.Revision {
			t.Errorf("tuple modified after refused destroy settle: got %+v, want %+v", rTuple, openedDestroy)
		}

		var ledgerCount int
		err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_op_settlements WHERE table_name = 'session_runtime_replacements' AND row_id = 'b-strand-destroy' AND row_generation = 'g2' AND op_id = ?`, openedDestroy.OpID).Scan(&ledgerCount)
		if err != nil {
			t.Fatalf("query ledger: %v", err)
		}
		if ledgerCount != 0 {
			t.Errorf("ledger count = %d, want 0", ledgerCount)
		}

		// Settle destroy with Complete: replacementComplete(true) now succeeds and completes the row
		settledDestroy, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect:   openedDestroy,
			OpID:     openedDestroy.OpID,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			Complete: replacementComplete(true),
		})
		if err != nil {
			t.Fatalf("settle destroy with Complete: replacementComplete(true): %v", err)
		}
		if settledDestroy.State != "COMPLETE" {
			t.Errorf("settled destroy State = %q, want COMPLETE", settledDestroy.State)
		}
		if settledDestroy.Phase != "destroy_requested" {
			t.Errorf("settled destroy Phase = %q, want destroy_requested", settledDestroy.Phase)
		}
		if settledDestroy.OpID != "" {
			t.Errorf("settled destroy OpID = %q, want empty", settledDestroy.OpID)
		}
	})
}

func TestReplacementIssuance_FinalSettlement_TableDriven(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	type testCase struct {
		name      string
		kind      string
		phase     string
		outcome   string
		newPhase  string
		complete  bool
		wantPhase string
		wantState string
		wantErr   bool
	}

	tests := []testCase{
		// clone in clone_requested
		{
			name: "clone_succeeded_newphase_omitted", kind: "clone", phase: "clone_requested",
			outcome: "succeeded", newPhase: "", complete: false,
			wantPhase: "clone_requested", wantState: "INTENT", wantErr: false,
		},
		{
			name: "clone_succeeded_newphase_same", kind: "clone", phase: "clone_requested",
			outcome: "succeeded", newPhase: "clone_requested", complete: false,
			wantPhase: "clone_requested", wantState: "INTENT", wantErr: false,
		},
		{
			name: "clone_succeeded_newphase_advance_refused", kind: "clone", phase: "clone_requested",
			outcome: "succeeded", newPhase: "move_requested", complete: false,
			wantErr: true,
		},
		{
			name: "clone_succeeded_complete_refused", kind: "clone", phase: "clone_requested",
			outcome: "succeeded", newPhase: "clone_requested", complete: true,
			wantErr: true,
		},
		{
			name: "clone_rejected_same_phase_accepted", kind: "clone", phase: "clone_requested",
			outcome: "rejected", newPhase: "", complete: false,
			wantPhase: "clone_requested", wantState: "INTENT", wantErr: false,
		},
		{
			name: "clone_rejected_advance_refused", kind: "clone", phase: "clone_requested",
			outcome: "rejected", newPhase: "move_requested", complete: false,
			wantErr: true,
		},

		// config in clone_requested
		{
			name: "config_succeeded_newphase_omitted_derives_move", kind: "config", phase: "clone_requested",
			outcome: "succeeded", newPhase: "", complete: false,
			wantPhase: "move_requested", wantState: "INTENT", wantErr: false,
		},
		{
			name: "config_succeeded_newphase_move_accepted", kind: "config", phase: "clone_requested",
			outcome: "succeeded", newPhase: "move_requested", complete: false,
			wantPhase: "move_requested", wantState: "INTENT", wantErr: false,
		},
		{
			name: "config_succeeded_newphase_same_refused", kind: "config", phase: "clone_requested",
			outcome: "succeeded", newPhase: "clone_requested", complete: false,
			wantErr: true,
		},
		{
			name: "config_succeeded_complete_refused", kind: "config", phase: "clone_requested",
			outcome: "succeeded", newPhase: "move_requested", complete: true,
			wantErr: true,
		},
		{
			name: "config_rejected_same_phase_accepted", kind: "config", phase: "clone_requested",
			outcome: "rejected", newPhase: "", complete: false,
			wantPhase: "clone_requested", wantState: "INTENT", wantErr: false,
		},
		{
			name: "config_rejected_advance_refused", kind: "config", phase: "clone_requested",
			outcome: "rejected", newPhase: "move_requested", complete: false,
			wantErr: true,
		},

		// move in move_requested
		{
			name: "move_succeeded_newphase_omitted_refused", kind: "move", phase: "move_requested",
			outcome: "succeeded", newPhase: "", complete: false,
			wantErr: true, // caller must be explicit!
		},
		{
			name: "move_succeeded_newphase_same_accepted", kind: "move", phase: "move_requested",
			outcome: "succeeded", newPhase: "move_requested", complete: false,
			wantPhase: "move_requested", wantState: "INTENT", wantErr: false,
		},
		{
			name: "move_succeeded_newphase_destroy_accepted", kind: "move", phase: "move_requested",
			outcome: "succeeded", newPhase: "destroy_requested", complete: false,
			wantPhase: "destroy_requested", wantState: "INTENT", wantErr: false,
		},
		{
			name: "move_succeeded_newphase_backwards_refused", kind: "move", phase: "move_requested",
			outcome: "succeeded", newPhase: "clone_requested", complete: false,
			wantErr: true,
		},
		{
			name: "move_succeeded_complete_refused", kind: "move", phase: "move_requested",
			outcome: "succeeded", newPhase: "destroy_requested", complete: true,
			wantErr: true,
		},
		{
			name: "move_rejected_same_phase_accepted", kind: "move", phase: "move_requested",
			outcome: "rejected", newPhase: "", complete: false,
			wantPhase: "move_requested", wantState: "INTENT", wantErr: false,
		},
		{
			name: "move_rejected_advance_refused", kind: "move", phase: "move_requested",
			outcome: "rejected", newPhase: "destroy_requested", complete: false,
			wantErr: true,
		},

		// attach in move_requested
		{
			name: "attach_succeeded_newphase_omitted_derives_destroy", kind: "attach", phase: "move_requested",
			outcome: "succeeded", newPhase: "", complete: false,
			wantPhase: "destroy_requested", wantState: "INTENT", wantErr: false,
		},
		{
			name: "attach_succeeded_newphase_destroy_accepted", kind: "attach", phase: "move_requested",
			outcome: "succeeded", newPhase: "destroy_requested", complete: false,
			wantPhase: "destroy_requested", wantState: "INTENT", wantErr: false,
		},
		{
			name: "attach_succeeded_newphase_same_refused", kind: "attach", phase: "move_requested",
			outcome: "succeeded", newPhase: "move_requested", complete: false,
			wantErr: true,
		},
		{
			name: "attach_succeeded_complete_refused", kind: "attach", phase: "move_requested",
			outcome: "succeeded", newPhase: "destroy_requested", complete: true,
			wantErr: true,
		},
		{
			name: "attach_rejected_same_phase_accepted", kind: "attach", phase: "move_requested",
			outcome: "rejected", newPhase: "", complete: false,
			wantPhase: "move_requested", wantState: "INTENT", wantErr: false,
		},
		{
			name: "attach_rejected_advance_refused", kind: "attach", phase: "move_requested",
			outcome: "rejected", newPhase: "destroy_requested", complete: false,
			wantErr: true,
		},

		// destroy in destroy_requested
		{
			name: "destroy_succeeded_complete_false_refused", kind: "destroy", phase: "destroy_requested",
			outcome: "succeeded", newPhase: "", complete: false,
			wantErr: true,
		},
		{
			name: "destroy_succeeded_complete_true_accepted", kind: "destroy", phase: "destroy_requested",
			outcome: "succeeded", newPhase: "", complete: true,
			wantPhase: "destroy_requested", wantState: "COMPLETE", wantErr: false,
		},
		{
			name: "destroy_succeeded_complete_true_explicit_phase_accepted", kind: "destroy", phase: "destroy_requested",
			outcome: "succeeded", newPhase: "destroy_requested", complete: true,
			wantPhase: "destroy_requested", wantState: "COMPLETE", wantErr: false,
		},
		{
			name: "destroy_succeeded_complete_true_wrong_phase_refused", kind: "destroy", phase: "destroy_requested",
			outcome: "succeeded", newPhase: "move_requested", complete: true,
			wantErr: true,
		},
		{
			name: "destroy_rejected_complete_false_accepted", kind: "destroy", phase: "destroy_requested",
			outcome: "rejected", newPhase: "", complete: false,
			wantPhase: "destroy_requested", wantState: "INTENT", wantErr: false,
		},
		{
			name: "destroy_rejected_complete_true_refused", kind: "destroy", phase: "destroy_requested",
			outcome: "rejected", newPhase: "", complete: true,
			wantErr: true,
		},
	}

	for _, step := range []struct{ kind, phase, next string }{
		{"clone", "clone_requested", "move_requested"},
		{"config", "clone_requested", "move_requested"},
		{"move", "move_requested", "destroy_requested"},
		{"attach", "move_requested", "destroy_requested"},
		{"destroy", "destroy_requested", "move_requested"},
	} {
		tests = append(tests,
			testCase{name: step.kind + "_failed_stays", kind: step.kind, phase: step.phase, outcome: "failed", wantPhase: step.phase, wantState: "INTENT"},
			testCase{name: step.kind + "_failed_advance_refused", kind: step.kind, phase: step.phase, outcome: "failed", newPhase: step.next, wantErr: true},
			testCase{name: step.kind + "_failed_complete_refused", kind: step.kind, phase: step.phase, outcome: "failed", complete: true, wantErr: true},
			testCase{name: step.kind + "_rejected_complete_refused", kind: step.kind, phase: step.phase, outcome: "rejected", complete: true, wantErr: true},
		)
	}

	for idx, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := openMigrated17Store(t, filepath.Join(t.TempDir(), fmt.Sprintf("test_tbl_%d.sqlite", idx)))
			bindingID := fmt.Sprintf("b-tbl-%d", idx)
			_, initTuple := createTestReplacement(t, s, bindingID, 4300+idx*2, 4301+idx*2, "g1", "g2", tc.phase)

			// Helper to set up prerequisites so opening tc.kind is allowed
			var curTuple = initTuple
			switch tc.kind {
			case "config":
				cOpen, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
					Expect: curTuple, NewPhase: "clone_requested", Kind: "clone",
				})
				if err != nil {
					t.Fatalf("setup open clone: %v", err)
				}
				curTuple, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
					Expect: cOpen, OpID: cOpen.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewPhase: "clone_requested",
				})
				if err != nil {
					t.Fatalf("setup settle clone: %v", err)
				}
			case "attach":
				mOpen, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
					Expect: curTuple, NewPhase: "move_requested", Kind: "move",
				})
				if err != nil {
					t.Fatalf("setup open move: %v", err)
				}
				curTuple, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
					Expect: mOpen, OpID: mOpen.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewPhase: "move_requested",
				})
				if err != nil {
					t.Fatalf("setup settle move: %v", err)
				}
			}

			opened, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
				Expect:   curTuple,
				NewPhase: tc.phase,
				Kind:     tc.kind,
			})
			if err != nil {
				t.Fatalf("open %s in %s: %v", tc.kind, tc.phase, err)
			}

			evidence := Evidence{Kind: "S0", Outcome: tc.outcome}
			if tc.outcome == "failed" {
				opened, err = s.RecordReplacementTaskUPID(ctx, bindingID, "g2", opened.OpID, "UPID:failed-table", time.Now().UTC())
				if err != nil {
					t.Fatal(err)
				}
				evidence.Kind, evidence.UPID = "S1", opened.TaskUPID
			}
			var ledgerBefore int
			if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM session_op_settlements").Scan(&ledgerBefore); err != nil {
				t.Fatal(err)
			}
			settled, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
				Expect:   opened,
				OpID:     opened.OpID,
				Evidence: evidence,
				NewPhase: tc.newPhase,
				Complete: replacementComplete(tc.complete),
			})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (settled tuple: %+v)", settled)
				}
				if !errors.Is(err, ErrIssuanceInvalid) {
					t.Fatalf("expected ErrIssuanceInvalid, got %v", err)
				}
				actual, readErr := s.ReadReplacementTuple(ctx, bindingID, "g2")
				if readErr != nil || actual != opened {
					t.Fatalf("refused call changed row: %v, %+v", readErr, actual)
				}
				var ledgerAfter int
				if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM session_op_settlements").Scan(&ledgerAfter); err != nil {
					t.Fatal(err)
				}
				if ledgerAfter != ledgerBefore {
					t.Fatal("refused call changed ledger")
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				actual, readErr := s.ReadReplacementTuple(ctx, bindingID, "g2")
				if readErr != nil || actual != settled || actual.OpID != "" {
					t.Fatalf("settlement not persisted: %v, %+v", readErr, actual)
				}
				if settled.Phase != tc.wantPhase {
					t.Errorf("settled Phase = %q, want %q", settled.Phase, tc.wantPhase)
				}
				if settled.State != tc.wantState {
					t.Errorf("settled State = %q, want %q", settled.State, tc.wantState)
				}
			}
		})
	}
}

func TestReplacementIssuance_FinalSettlement_FullHappyChain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("full_chain_with_attach", func(t *testing.T) {
		s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_happy_final_1.sqlite"))
		_, initTuple := createTestReplacement(t, s, "b-happy-final-1", 4401, 4402, "g1", "g2", "clone_requested")

		// 1. clone (stays in clone_requested)
		op1, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect: initTuple, NewPhase: "clone_requested", Kind: "clone",
		})
		if err != nil {
			t.Fatalf("open clone: %v", err)
		}
		set1, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect: op1, OpID: op1.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			// NewPhase omitted: stays clone_requested
		})
		if err != nil {
			t.Fatalf("settle clone: %v", err)
		}
		if set1.Phase != "clone_requested" || set1.State != "INTENT" {
			t.Fatalf("after clone: phase=%s state=%s", set1.Phase, set1.State)
		}

		// 2. config (NewPhase omitted: must derive move_requested)
		op2, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect: set1, NewPhase: "clone_requested", Kind: "config",
		})
		if err != nil {
			t.Fatalf("open config: %v", err)
		}
		set2, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect: op2, OpID: op2.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			// NewPhase omitted: must derive move_requested!
		})
		if err != nil {
			t.Fatalf("settle config: %v", err)
		}
		if set2.Phase != "move_requested" || set2.State != "INTENT" {
			t.Fatalf("after config: phase=%s state=%s, want move_requested/INTENT", set2.Phase, set2.State)
		}

		// 3. move (explicit NewPhase: move_requested, attach follows)
		op3, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect: set2, NewPhase: "move_requested", Kind: "move",
		})
		if err != nil {
			t.Fatalf("open move: %v", err)
		}
		set3, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect: op3, OpID: op3.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "move_requested", // explicit
		})
		if err != nil {
			t.Fatalf("settle move: %v", err)
		}
		if set3.Phase != "move_requested" || set3.State != "INTENT" {
			t.Fatalf("after move: phase=%s state=%s", set3.Phase, set3.State)
		}

		// 4. attach (NewPhase omitted: must derive destroy_requested)
		op4, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect: set3, NewPhase: "move_requested", Kind: "attach",
		})
		if err != nil {
			t.Fatalf("open attach: %v", err)
		}
		set4, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect: op4, OpID: op4.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			// NewPhase omitted: must derive destroy_requested!
		})
		if err != nil {
			t.Fatalf("settle attach: %v", err)
		}
		if set4.Phase != "destroy_requested" || set4.State != "INTENT" {
			t.Fatalf("after attach: phase=%s state=%s, want destroy_requested/INTENT", set4.Phase, set4.State)
		}

		// 5. destroy (Complete: replacementComplete(true))
		op5, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect: set4, NewPhase: "destroy_requested", Kind: "destroy",
		})
		if err != nil {
			t.Fatalf("open destroy: %v", err)
		}
		set5, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect: op5, OpID: op5.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			Complete: replacementComplete(true),
		})
		if err != nil {
			t.Fatalf("settle destroy: %v", err)
		}
		if set5.State != "COMPLETE" || set5.Phase != "destroy_requested" {
			t.Fatalf("after destroy: phase=%s state=%s, want COMPLETE", set5.Phase, set5.State)
		}
	})

	t.Run("full_chain_without_attach", func(t *testing.T) {
		s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_happy_final_2.sqlite"))
		_, initTuple := createTestReplacement(t, s, "b-happy-final-2", 4411, 4412, "g1", "g2", "clone_requested")

		// 1. clone
		op1, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect: initTuple, NewPhase: "clone_requested", Kind: "clone",
		})
		if err != nil {
			t.Fatalf("open clone: %v", err)
		}
		set1, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect: op1, OpID: op1.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
		})
		if err != nil {
			t.Fatalf("settle clone: %v", err)
		}

		// 2. config (NewPhase omitted: derives move_requested)
		op2, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect: set1, NewPhase: "clone_requested", Kind: "config",
		})
		if err != nil {
			t.Fatalf("open config: %v", err)
		}
		set2, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect: op2, OpID: op2.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
		})
		if err != nil {
			t.Fatalf("settle config: %v", err)
		}
		if set2.Phase != "move_requested" {
			t.Fatalf("after config: phase=%s, want move_requested", set2.Phase)
		}

		// 3. move (explicit NewPhase: destroy_requested, skipping attach)
		op3, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect: set2, NewPhase: "move_requested", Kind: "move",
		})
		if err != nil {
			t.Fatalf("open move: %v", err)
		}
		set3, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect: op3, OpID: op3.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			NewPhase: "destroy_requested", // advance directly
		})
		if err != nil {
			t.Fatalf("settle move: %v", err)
		}
		if set3.Phase != "destroy_requested" {
			t.Fatalf("after move: phase=%s, want destroy_requested", set3.Phase)
		}

		// 4. destroy (Complete: replacementComplete(true))
		op4, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
			Expect: set3, NewPhase: "destroy_requested", Kind: "destroy",
		})
		if err != nil {
			t.Fatalf("open destroy: %v", err)
		}
		set4, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect: op4, OpID: op4.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
			Complete: replacementComplete(true),
		})
		if err != nil {
			t.Fatalf("settle destroy: %v", err)
		}
		if set4.State != "COMPLETE" {
			t.Fatalf("after destroy: state=%s, want COMPLETE", set4.State)
		}
	})
}

// TestReplacementIssuance_FinalSettlement_ExhaustiveWalk verifies the invariant:
// "no open issuance and the last ledger row succeeded and final implies the row advanced or completed"
func TestReplacementIssuance_FinalSettlement_ExhaustiveWalk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "walk.sqlite"))

	// We test valid sequences across each phase in replacementPhaseChains.
	// For each phase and its final kind: settling as succeeded MUST result in the phase
	// advancing or state becoming COMPLETE.
	walkScenarios := []struct {
		name       string
		phase      string
		kind       string
		isFinal    bool
		inputPhase string
		complete   bool
		wantNextPh string
		wantComp   bool
	}{
		{
			name:  "clone_in_clone_requested_not_final",
			phase: "clone_requested", kind: "clone", isFinal: false,
			inputPhase: "", complete: false,
			wantNextPh: "clone_requested", wantComp: false,
		},
		{
			name:  "config_in_clone_requested_is_final",
			phase: "clone_requested", kind: "config", isFinal: true,
			inputPhase: "", complete: false,
			wantNextPh: "move_requested", wantComp: false,
		},
		{
			name:  "move_in_move_requested_when_attach_follows",
			phase: "move_requested", kind: "move", isFinal: false,
			inputPhase: "move_requested", complete: false,
			wantNextPh: "move_requested", wantComp: false,
		},
		{
			name:  "move_in_move_requested_when_skipping_attach",
			phase: "move_requested", kind: "move", isFinal: true,
			inputPhase: "destroy_requested", complete: false,
			wantNextPh: "destroy_requested", wantComp: false,
		},
		{
			name:  "attach_in_move_requested_is_final",
			phase: "move_requested", kind: "attach", isFinal: true,
			inputPhase: "", complete: false,
			wantNextPh: "destroy_requested", wantComp: false,
		},
		{
			name:  "destroy_in_destroy_requested_is_final",
			phase: "destroy_requested", kind: "destroy", isFinal: true,
			inputPhase: "", complete: true,
			wantNextPh: "destroy_requested", wantComp: true,
		},
	}

	for idx, sc := range walkScenarios {
		t.Run(sc.name, func(t *testing.T) {
			bID := fmt.Sprintf("b-walk-%d", idx)
			_, initTuple := createTestReplacement(t, s, bID, 4500+idx*2, 4501+idx*2, "g1", "g2", sc.phase)

			var curTuple = initTuple
			switch sc.kind {
			case "config":
				cOp, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
					Expect: curTuple, NewPhase: "clone_requested", Kind: "clone",
				})
				if err != nil {
					t.Fatalf("open clone: %v", err)
				}
				curTuple, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
					Expect: cOp, OpID: cOp.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewPhase: "clone_requested",
				})
				if err != nil {
					t.Fatalf("settle clone: %v", err)
				}
			case "attach":
				mOp, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
					Expect: curTuple, NewPhase: "move_requested", Kind: "move",
				})
				if err != nil {
					t.Fatalf("open move: %v", err)
				}
				curTuple, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
					Expect: mOp, OpID: mOp.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewPhase: "move_requested",
				})
				if err != nil {
					t.Fatalf("settle move: %v", err)
				}
			}

			opened, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
				Expect:   curTuple,
				NewPhase: sc.phase,
				Kind:     sc.kind,
			})
			if err != nil {
				t.Fatalf("open %s: %v", sc.kind, err)
			}

			settled, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
				Expect:   opened,
				OpID:     opened.OpID,
				Evidence: Evidence{Kind: "S0", Outcome: "succeeded"},
				NewPhase: sc.inputPhase,
				Complete: replacementComplete(sc.complete),
			})
			if err != nil {
				t.Fatalf("settle %s: %v", sc.kind, err)
			}

			// Invariant check:
			// "no open issuance and the last ledger row succeeded and final implies the row advanced or completed"
			if settled.OpID != "" {
				t.Fatalf("issuance not cleared: OpID = %q", settled.OpID)
			}

			if sc.isFinal {
				if sc.wantComp {
					if settled.State != "COMPLETE" {
						t.Errorf("invariant violated: final %s succeeded but state is %q, want COMPLETE", sc.kind, settled.State)
					}
				} else {
					if settled.Phase == sc.phase {
						t.Errorf("invariant violated: final %s succeeded but phase remained %q, did not advance", sc.kind, settled.Phase)
					}
					if settled.Phase != sc.wantNextPh {
						t.Errorf("phase = %q, want %q", settled.Phase, sc.wantNextPh)
					}
				}
			} else {
				if settled.Phase != sc.phase {
					t.Errorf("non-final %s advanced phase unexpectedly to %q", sc.kind, settled.Phase)
				}
			}
		})
	}
}

func replacementComplete(value bool) *bool { return &value }
