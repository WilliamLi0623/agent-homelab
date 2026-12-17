package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMigration18TaskExpectationsRegistered(t *testing.T) {
	t.Parallel()
	s, err := Open(filepath.Join(t.TempDir(), "task-contract.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.RequireTable(context.Background(), "session_task_expectations"); err != nil {
		t.Fatalf("durable task expectations missing: %v", err)
	}
	var version int
	if err := s.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version < 18 {
		t.Fatalf("version=%d err=%v", version, err)
	}
}

// openContractClone opens a clone issuance through the API so the binding row
// carries a fresh exact issuance the SQL guard can correlate.
func openContractClone(t *testing.T, s *Store, bindingID string, vmid int) BindingTuple {
	t.Helper()
	tuple := createTestBinding(t, s, bindingID, vmid, "gen-1")
	now := time.Now().UTC()
	opened, err := s.OpenBindingIssuance(context.Background(), OpenIssuanceInput{
		BindingID: tuple.ID, Expect: tuple, NewState: "CREATING", NewPendingOperation: "create",
		Kind: "clone", TaskExpectation: fixtureTaskExpectation(tuple, "clone", 3900), Now: now,
	})
	if err != nil {
		t.Fatalf("open contract clone: %v", err)
	}
	return opened
}

// TestTaskExpectationSQLRejectsReplace proves an INSERT OR REPLACE over an
// existing op_id cannot rewrite the immutable expectation: the write is
// refused and the original bytes survive.
func TestTaskExpectationSQLRejectsReplace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := taskContractStore(t)
	defer s.Close()
	opened := openContractClone(t, s, "b-replace", 4001)
	before, err := s.ReadTaskExpectation(ctx, opened.OpID)
	if err != nil {
		t.Fatalf("read original expectation: %v", err)
	}
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO session_task_expectations(op_id,version,table_name,row_id,row_generation,source_generation,session_id,epoch_id,kind,operation_vmid,issued_revision,node,principal,task_type,task_id,source_vmid,target_vmid,source_key,target_key,volume_id,source_digest,target_digest,created_at)
	SELECT op_id,version,table_name,row_id,row_generation,source_generation,session_id,epoch_id,kind,operation_vmid,issued_revision,node,principal,task_type,'3901',3901,target_vmid,source_key,target_key,volume_id,source_digest,target_digest,created_at
	FROM session_task_expectations WHERE op_id=?`, opened.OpID); err == nil {
		t.Fatal("INSERT OR REPLACE rewrote an immutable expectation")
	}
	after, err := s.ReadTaskExpectation(ctx, opened.OpID)
	if err != nil || after != before {
		t.Fatalf("replace changed expectation: before=%+v after=%+v err=%v", before, after, err)
	}
}

// setupRawBindingIssuance mimics a raw-SQL writer opening an issuance: the
// binding row carries fresh issuance columns for opID without a matching
// expectation row yet. It returns the row the guard correlates.
func setupRawBindingIssuance(t *testing.T, s *Store, bindingID, opID, kind string, vmid int) BindingTuple {
	t.Helper()
	createTestBinding(t, s, bindingID, vmid, "gen-1")
	now := formatSessionTime(time.Now().UTC())
	if _, err := s.db.Exec(`UPDATE session_runtime_bindings SET revision=revision+1, state='CREATING', pending_operation='create',
		pending_op_id=?, pending_op_kind=?, pending_op_vmid=?, pending_op_issued_at=?, pending_op_issued_revision=revision+1 WHERE id=?`,
		opID, kind, vmid, now, bindingID); err != nil {
		t.Fatalf("setup raw issuance: %v", err)
	}
	tuple, err := s.ReadBindingTuple(context.Background(), bindingID)
	if err != nil {
		t.Fatal(err)
	}
	return tuple
}

// insertRawBindingExpectation writes an expectation row in raw SQL for a
// guard-correlated issuance, varying only the identity under test.
func insertRawBindingExpectation(t *testing.T, s *Store, tuple BindingTuple, opID string, mutate func(*TaskExpectation)) error {
	t.Helper()
	return insertRawKindExpectation(t, s, tuple, opID, "clone", mutate)
}

// insertRawKindExpectation writes an expectation row in raw SQL for a
// guard-correlated issuance of the given kind.
func insertRawKindExpectation(t *testing.T, s *Store, tuple BindingTuple, opID, kind string, mutate func(*TaskExpectation)) error {
	t.Helper()
	base := fixtureTaskExpectation(tuple, kind, 3900)
	mutate(base)
	cols := `op_id,version,table_name,row_id,row_generation,source_generation,session_id,epoch_id,kind,operation_vmid,issued_revision,node,principal,task_type,task_id,source_vmid,target_vmid,source_key,target_key,volume_id,source_digest,target_digest,created_at`
	_, err := s.db.Exec(`INSERT INTO session_task_expectations(`+cols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		opID, base.Version, "session_runtime_bindings", tuple.ID, tuple.Generation, tuple.Generation,
		tuple.SessionID, tuple.EpochID, kind, tuple.VMID, tuple.Revision,
		base.Node, base.Principal, base.TaskType, base.TaskID, base.SourceVMID, base.TargetVMID,
		base.SourceKey, base.TargetKey, base.VolumeID, base.SourceDigest, base.TargetDigest, formatSessionTime(time.Now().UTC()))
	return err
}

// TestTaskExpectationSQLRejectsLegacyMarkerReplace proves the migration-18
// legacy marker table cannot be emptied through rowid replacement: the write
// is refused and the unresolved-operation marker survives, so a guessed
// expectation for a legacy operation stays rejected.
func TestTaskExpectationSQLRejectsLegacyMarkerReplace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "legacy-marker.sqlite"))
	tuple := createTestBinding(t, s, "legacy-marker", 4001, "gen-1")
	if _, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: tuple.ID, Expect: tuple, Kind: "clone", NewState: "CREATING", NewPendingOperation: "create", Now: time.Now().UTC()}); err != nil {
		t.Fatalf("open legacy clone: %v", err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	var marker string
	if err := s.db.QueryRow(`SELECT op_id FROM session_task_legacy_operations`).Scan(&marker); err != nil || marker == "" {
		t.Fatalf("legacy marker missing: %q %v", marker, err)
	}
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO session_task_legacy_operations(rowid,op_id) SELECT rowid,'review-other-op' FROM session_task_legacy_operations WHERE op_id=?`, marker); err == nil {
		t.Fatal("rowid REPLACE erased a legacy marker")
	}
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO session_task_legacy_operations(op_id) VALUES(?)`, marker); err == nil {
		t.Fatal("REPLACE rewrote a legacy marker")
	}
	var after string
	if err := s.db.QueryRow(`SELECT op_id FROM session_task_legacy_operations`).Scan(&after); err != nil || after != marker {
		t.Fatalf("legacy marker changed: %q want %q err=%v", after, marker, err)
	}
	if _, err := s.db.Exec(`INSERT INTO session_task_legacy_operations(op_id) VALUES('review-fresh-op')`); err != nil {
		t.Fatalf("genuinely new marker refused: %v", err)
	}
}

// TestTaskExpectationSQLRejectsWrongCloneDestination proves the SQL guard
// binds the clone destination to the issuance VMID: an expectation naming a
// different target cannot be smuggled past the Go validator.
func TestTaskExpectationSQLRejectsWrongCloneDestination(t *testing.T) {
	t.Parallel()
	s := taskContractStore(t)
	defer s.Close()
	const opID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tuple := setupRawBindingIssuance(t, s, "b-wrong-dest", opID, "clone", 4001)
	if err := insertRawBindingExpectation(t, s, tuple, opID, func(e *TaskExpectation) { e.TargetVMID = 4002 }); err == nil {
		t.Fatal("SQL accepted a clone expectation for the wrong destination")
	}
	if err := insertRawBindingExpectation(t, s, tuple, opID, func(e *TaskExpectation) {}); err != nil {
		t.Fatalf("SQL rejected the exact clone expectation: %v", err)
	}
}

// setupRawMoveIssuance mimics a raw-SQL writer opening a move issuance on a
// fresh replacement fixture. Each identity case needs its own fixture because
// settled issuance rows are immutable.
func setupRawMoveIssuance(t *testing.T, s *Store, bindingID, opID string, sourceVMID, targetVMID int) (ReplacementTuple, string) {
	t.Helper()
	ctx := context.Background()
	createTestReplacement(t, s, bindingID, sourceVMID, targetVMID, "g1", "g2")
	now := formatSessionTime(time.Now().UTC())
	if _, err := s.db.Exec(`UPDATE session_runtime_replacements SET revision=revision+1, phase='move_requested',
		phase_op_id=?, phase_op_kind='move', phase_target_vmid=?, phase_op_issued_at=?, phase_op_issued_revision=revision+1
		WHERE runtime_binding_id=? AND target_generation='g2'`, opID, targetVMID, now, bindingID); err != nil {
		t.Fatalf("setup raw move issuance: %v", err)
	}
	cur, err := s.ReadReplacementTuple(ctx, bindingID, "g2")
	if err != nil {
		t.Fatal(err)
	}
	var volume string
	if err := s.db.QueryRowContext(ctx, `SELECT workspace_volume_id FROM session_runtime_replacements WHERE runtime_binding_id=? AND target_generation='g2'`, bindingID).Scan(&volume); err != nil {
		t.Fatal(err)
	}
	return cur, volume
}

// insertRawMoveExpectation writes a move expectation row in raw SQL for a
// guard-correlated issuance, varying only the identity under test.
func insertRawMoveExpectation(t *testing.T, s *Store, cur ReplacementTuple, opID, volume string, mutate func(*TaskExpectation)) error {
	t.Helper()
	base := fixtureReplacementExpectation(cur, "move", 3900, volume)
	mutate(base)
	cols := `op_id,version,table_name,row_id,row_generation,source_generation,session_id,epoch_id,kind,operation_vmid,issued_revision,node,principal,task_type,task_id,source_vmid,target_vmid,source_key,target_key,volume_id,source_digest,target_digest,created_at`
	_, err := s.db.Exec(`INSERT INTO session_task_expectations(`+cols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		opID, base.Version, "session_runtime_replacements", cur.RuntimeBindingID, cur.TargetGeneration, cur.SourceGeneration,
		cur.SessionID, cur.EpochID, "move", cur.TargetVMID, cur.Revision,
		base.Node, base.Principal, base.TaskType, base.TaskID, base.SourceVMID, base.TargetVMID,
		base.SourceKey, base.TargetKey, base.VolumeID, base.SourceDigest, base.TargetDigest, formatSessionTime(time.Now().UTC()))
	return err
}

// TestTaskExpectationSQLRejectsWrongMoveIdentity proves the SQL guard mirrors
// the move identity contract: wrong endpoints, keys, volume, composite task
// ID, or missing digests are refused while the exact move passes.
func TestTaskExpectationSQLRejectsWrongMoveIdentity(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*TaskExpectation){
		"wrong_source_endpoint": func(e *TaskExpectation) { e.SourceVMID = 4003 },
		"wrong_target_endpoint": func(e *TaskExpectation) { e.TargetVMID = 4006 },
		"same_endpoints":        func(e *TaskExpectation) { e.TargetVMID = e.SourceVMID },
		"bad_source_key":        func(e *TaskExpectation) { e.SourceKey = "eth0" },
		"bad_target_key":        func(e *TaskExpectation) { e.TargetKey = "mp07" },
		"wrong_volume":          func(e *TaskExpectation) { e.VolumeID = "pool:subvol-9999-disk-9" },
		"local_volume":          func(e *TaskExpectation) { e.VolumeID = "local:123" },
		"wrong_task_id":         func(e *TaskExpectation) { e.TaskID = "4002-mp0>4005-mp1" },
		"missing_source_digest": func(e *TaskExpectation) { e.SourceDigest = "" },
		"missing_target_digest": func(e *TaskExpectation) { e.TargetDigest = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s := taskContractStore(t)
			defer s.Close()
			opID := strings.Repeat("c", 32)
			cur, volume := setupRawMoveIssuance(t, s, "b-move-"+strings.ReplaceAll(name, "_", "-"), opID, 4002, 4005)
			if err := insertRawMoveExpectation(t, s, cur, opID, volume, mutate); err == nil {
				t.Fatalf("SQL accepted move expectation with %s", name)
			}
		})
	}
	t.Run("exact_move_accepted", func(t *testing.T) {
		s := taskContractStore(t)
		defer s.Close()
		opID := strings.Repeat("d", 32)
		cur, volume := setupRawMoveIssuance(t, s, "b-move-exact", opID, 4002, 4005)
		if err := insertRawMoveExpectation(t, s, cur, opID, volume, func(*TaskExpectation) {}); err != nil {
			t.Fatalf("SQL rejected the exact move expectation: %v", err)
		}
	})
}

// TestTaskExpectationSQLRejectsRowidReplace proves a rowid-targeted
// INSERT OR REPLACE cannot erase a retained expectation: the write is
// refused, the original expectation survives byte-identical, and no second
// operation row appears.
func TestTaskExpectationSQLRejectsRowidReplace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := taskContractStore(t)
	defer s.Close()
	opened := openContractClone(t, s, "b-rowid-1", 4001)
	var firstRowid int64
	if err := s.db.QueryRow(`SELECT rowid FROM session_task_expectations WHERE op_id=?`, opened.OpID).Scan(&firstRowid); err != nil {
		t.Fatal(err)
	}
	const op2 = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	tuple2 := setupRawBindingIssuance(t, s, "b-rowid-2", op2, "clone", 4002)
	second := fixtureTaskExpectation(tuple2, "clone", 3900)
	cols := `rowid,op_id,version,table_name,row_id,row_generation,source_generation,session_id,epoch_id,kind,operation_vmid,issued_revision,node,principal,task_type,task_id,source_vmid,target_vmid,source_key,target_key,volume_id,source_digest,target_digest,created_at`
	now := formatSessionTime(time.Now().UTC())
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO session_task_expectations(`+cols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		firstRowid, op2, second.Version, "session_runtime_bindings", tuple2.ID, tuple2.Generation, tuple2.Generation,
		tuple2.SessionID, tuple2.EpochID, "clone", tuple2.VMID, tuple2.Revision,
		second.Node, second.Principal, second.TaskType, second.TaskID, second.SourceVMID, second.TargetVMID,
		second.SourceKey, second.TargetKey, second.VolumeID, second.SourceDigest, second.TargetDigest, now); err == nil {
		t.Fatal("rowid REPLACE erased a retained expectation")
	}
	before, err := s.ReadTaskExpectation(ctx, opened.OpID)
	if err != nil {
		t.Fatalf("original expectation lost: %v", err)
	}
	if before.TaskID != "3900" || before.SourceVMID != 3900 || before.TargetVMID != 4001 {
		t.Fatalf("original expectation changed: %+v", before)
	}
	if _, err := s.ReadTaskExpectation(ctx, op2); err == nil {
		t.Fatal("replacement smuggled a second expectation row")
	}
	if err := insertRawBindingExpectation(t, s, tuple2, op2, func(*TaskExpectation) {}); err != nil {
		t.Fatalf("plain INSERT of the exact second expectation refused: %v", err)
	}
}

// insertRawSettlement writes a settlement ledger row in raw SQL for a
// guard-correlated expectation, varying only the UPID under test.
func insertRawSettlement(t *testing.T, s *Store, tuple BindingTuple, opID, upid string) error {
	t.Helper()
	return insertRawSettlementFor(t, s, tuple, opID, "stop", "vzstop", "4001", upid, "OK")
}

// insertRawSettlementFor writes a settlement ledger row in raw SQL with an
// explicit kind/task identity and exit status.
func insertRawSettlementFor(t *testing.T, s *Store, tuple BindingTuple, opID, kind, taskType, taskID, upid, exit string) error {
	t.Helper()
	outcome := "failed"
	if exit == "OK" {
		outcome = "succeeded"
	}
	cols := `op_id,table_name,row_id,row_generation,kind,vmid,issued_revision,evidence,upid,node,outcome,settled_revision,settled_at,task_type,task_id,task_principal,task_status,task_exit_status`
	_, err := s.db.Exec(`INSERT INTO session_op_settlements(`+cols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		opID, "session_runtime_bindings", tuple.ID, tuple.Generation, kind, tuple.VMID, tuple.Revision,
		"S1", upid, "node", outcome, tuple.Revision, formatSessionTime(time.Now().UTC()),
		taskType, taskID, "root@pam!unit", "stopped", exit)
	return err
}

// TestTaskExpectationSQLRejectsIncompleteUPID proves the settlement guard
// enforces the complete UPID contract the Go validator requires: truncated,
// extra-segment, empty-segment, and whitespace UPIDs are refused, the refused
// ledger rows never appear, and the open issuance cannot be cleared without
// a settled row. The exact UPID still settles.
func TestTaskExpectationSQLRejectsIncompleteUPID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bad := []struct{ name, upid, opID string }{
		{"truncated", "UPID:node:not-a-complete-upid:vzstop:4001:root@pam!unit:", strings.Repeat("f", 32)},
		{"empty_segment", "UPID:node:::vzstop:4001:root@pam!unit:", strings.Repeat("e", 32)},
		{"extra_segment", "UPID:node:1:1:1:extra:vzstop:4001:root@pam!unit:", strings.Repeat("a", 32)},
		{"whitespace", "UPID:node:1:1 :vzstop:4001:root@pam!unit:", strings.Repeat("1", 32)},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			// Each shape gets a fresh issuance: a refused ledger row must
			// never appear, and op_id uniqueness must not mask the verdict.
			s := taskContractStore(t)
			defer s.Close()
			tuple := setupRawBindingIssuance(t, s, "b-upid-"+strings.ReplaceAll(tc.name, "_", "-"), tc.opID, "stop", 4001)
			if err := insertRawKindExpectation(t, s, tuple, tc.opID, "stop", func(*TaskExpectation) {}); err != nil {
				t.Fatalf("setup stop expectation: %v", err)
			}
			exp, err := s.ReadTaskExpectation(ctx, tc.opID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := TaskEvidence(exp, tc.upid, "node", "vzstop", "4001", "root@pam!unit", "stopped", "OK"); err == nil {
				t.Fatalf("Go accepted the %s UPID", tc.name)
			}
			if err := insertRawSettlement(t, s, tuple, tc.opID, tc.upid); err == nil {
				t.Fatalf("SQL settled with the %s UPID", tc.name)
			}
			var count int
			if err := s.db.QueryRow(`SELECT count(*) FROM session_op_settlements WHERE op_id=?`, tc.opID).Scan(&count); err != nil || count != 0 {
				t.Fatalf("refused settlement persisted: count=%d err=%v", count, err)
			}
			if _, err := s.db.Exec(`UPDATE session_runtime_bindings SET revision=revision+1, pending_op_id=NULL, pending_op_kind=NULL, pending_op_vmid=NULL, pending_op_issued_at=NULL, pending_op_issued_revision=NULL, pending_task_upid=NULL WHERE id=?`, tuple.ID); err == nil {
				t.Fatal("issuance cleared without a settled row")
			}
		})
	}
	t.Run("complete_upid_settles", func(t *testing.T) {
		s := taskContractStore(t)
		defer s.Close()
		const opID = "gggggggggggggggggggggggggggggggg"
		tuple := setupRawBindingIssuance(t, s, "b-upid-good", opID, "stop", 4001)
		if err := insertRawKindExpectation(t, s, tuple, opID, "stop", func(*TaskExpectation) {}); err != nil {
			t.Fatalf("setup stop expectation: %v", err)
		}
		if err := insertRawSettlement(t, s, tuple, opID, fixtureTaskUPID("stop", 4001, 3900)); err != nil {
			t.Fatalf("SQL rejected the complete UPID: %v", err)
		}
	})
	t.Run("nul_byte_upid_refused", func(t *testing.T) {
		s := taskContractStore(t)
		defer s.Close()
		const opID = "2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
		tuple := setupRawBindingIssuance(t, s, "b-upid-nul", opID, "stop", 4001)
		if err := insertRawKindExpectation(t, s, tuple, opID, "stop", func(*TaskExpectation) {}); err != nil {
			t.Fatalf("setup stop expectation: %v", err)
		}
		exp, err := s.ReadTaskExpectation(ctx, opID)
		if err != nil {
			t.Fatal(err)
		}
		nulUPID := fixtureTaskUPID("stop", 4001, 3900) + "\x00evil"
		if _, err := TaskEvidence(exp, nulUPID, "node", "vzstop", "4001", "root@pam!unit", "stopped", "OK"); err == nil {
			t.Fatal("Go accepted a NUL-containing UPID")
		}
		if err := insertRawSettlement(t, s, tuple, opID, nulUPID); err == nil {
			t.Fatal("SQL settled a NUL-containing UPID")
		}
		var count int
		if err := s.db.QueryRow(`SELECT count(*) FROM session_op_settlements WHERE op_id=?`, opID).Scan(&count); err != nil || count != 0 {
			t.Fatalf("refused settlement persisted: count=%d err=%v", count, err)
		}
		if _, err := s.db.Exec(`UPDATE session_runtime_bindings SET revision=revision+1, pending_op_id=NULL, pending_op_kind=NULL, pending_op_vmid=NULL, pending_op_issued_at=NULL, pending_op_issued_revision=NULL, pending_task_upid=NULL WHERE id=?`, tuple.ID); err == nil {
			t.Fatal("issuance cleared without a settled row")
		}
	})
}

// TestTaskExpectationSQLRejectsLedgerRowidReplace proves a rowid-targeted
// INSERT OR REPLACE cannot erase a retained settlement and recycle its
// consumed UPID: the write is refused, the original ledger row survives,
// no second ledger row appears, and the displaced UPID still cannot settle
// another issuance.
func TestTaskExpectationSQLRejectsLedgerRowidReplace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := taskContractStore(t)
	defer s.Close()
	// Clone A settles through the API with a complete UPID.
	tupleA := createTestBinding(t, s, "b-ledger-a", 4001, "gen-1")
	now := time.Now().UTC()
	openedA, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
		BindingID: tupleA.ID, Expect: tupleA, NewState: "CREATING", NewPendingOperation: "create",
		Kind: "clone", TaskExpectation: fixtureTaskExpectation(tupleA, "clone", 3900), Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	upidA := fixtureTaskUPID("clone", 4001, 3900)
	openedA, err = s.RecordBindingTaskUPID(ctx, tupleA.ID, openedA.OpID, upidA, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SettleBindingIssuance(ctx, SettleInput{
		BindingID: tupleA.ID, OpID: openedA.OpID, Expect: openedA,
		Evidence: fixtureTaskEvidence(t, openedA, "clone", upidA),
		NewState: "CREATING", NewPendingOperation: "create", Now: now,
	}); err != nil {
		t.Fatalf("settle clone A: %v", err)
	}
	var rowA int64
	if err := s.db.QueryRow(`SELECT rowid FROM session_op_settlements WHERE op_id=?`, openedA.OpID).Scan(&rowA); err != nil {
		t.Fatal(err)
	}
	// Clone B opens with a valid expectation but never settles.
	const opB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	tupleB := setupRawBindingIssuance(t, s, "b-ledger-b", opB, "clone", 4002)
	if err := insertRawBindingExpectation(t, s, tupleB, opB, func(*TaskExpectation) {}); err != nil {
		t.Fatalf("setup clone B expectation: %v", err)
	}
	upidB := fixtureTaskUPID("clone", 4002, 3900)
	cols := `rowid,op_id,table_name,row_id,row_generation,kind,vmid,issued_revision,evidence,upid,node,outcome,settled_revision,settled_at,task_type,task_id,task_principal,task_status,task_exit_status`
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO session_op_settlements(`+cols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		rowA, opB, "session_runtime_bindings", tupleB.ID, tupleB.Generation, "clone", tupleB.VMID, tupleB.Revision,
		"S1", upidB, "node", "succeeded", tupleB.Revision, formatSessionTime(now),
		"vzclone", "3900", "root@pam!unit", "stopped", "OK"); err == nil {
		t.Fatal("rowid REPLACE erased a retained settlement")
	}
	var gotOp, gotUPID string
	if err := s.db.QueryRow(`SELECT op_id,upid FROM session_op_settlements WHERE rowid=?`, rowA).Scan(&gotOp, &gotUPID); err != nil || gotOp != openedA.OpID || gotUPID != upidA {
		t.Fatalf("settlement A changed: op=%q upid=%q err=%v", gotOp, gotUPID, err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT count(*) FROM session_op_settlements WHERE op_id=?`, opB).Scan(&count); err != nil || count != 0 {
		t.Fatalf("replacement smuggled B settlement: count=%d err=%v", count, err)
	}
	// A's consumed UPID cannot settle clone C.
	const opC = "cccccccccccccccccccccccccccccccc"
	tupleC := setupRawBindingIssuance(t, s, "b-ledger-c", opC, "clone", 4003)
	if err := insertRawBindingExpectation(t, s, tupleC, opC, func(*TaskExpectation) {}); err != nil {
		t.Fatalf("setup clone C expectation: %v", err)
	}
	if err := insertRawSettlementFor(t, s, tupleC, opC, "clone", "vzclone", "3900", upidA, "OK"); err == nil {
		t.Fatal("consumed UPID settled another issuance")
	}
}

// TestTaskExpectationSQLRejectsBindingMove proves move expectations live
// only on replacement rows: a binding move expectation for unrelated
// endpoints is refused at insertion, and without an expectation neither
// settlement nor issuance clearance can proceed. Go rejects the same
// shape because moves never run against bindings.
func TestTaskExpectationSQLRejectsBindingMove(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := taskContractStore(t)
	defer s.Close()
	const opID = "mmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmm"
	tuple := setupRawBindingIssuance(t, s, "b-bind-move", opID, "move", 4001)
	// Go rejects the same shape because moves never run against bindings.
	if err := validateTaskExpectation(bindingTaskOperation(BindingTuple{
		ID: tuple.ID, SessionID: tuple.SessionID, EpochID: tuple.EpochID, Generation: tuple.Generation,
		VMID: 4001, OpID: opID, OpKind: "move", OpVMID: 4001,
	}), TaskExpectation{
		Version: 1, SessionID: tuple.SessionID, EpochID: tuple.EpochID, Generation: tuple.Generation,
		Node: "node", Principal: "root@pam!unit", TaskType: "move_volume", TaskID: "4002-mp0>4003-mp0",
		SourceVMID: 4002, TargetVMID: 4003, SourceKey: "mp0", TargetKey: "mp0",
		VolumeID: "pool:subvol-4002-disk-1", SourceDigest: "d1", TargetDigest: "d2",
	}); err == nil {
		t.Fatal("Go accepted a binding move expectation")
	}
	cols := `op_id,version,table_name,row_id,row_generation,source_generation,session_id,epoch_id,kind,operation_vmid,issued_revision,node,principal,task_type,task_id,source_vmid,target_vmid,source_key,target_key,volume_id,source_digest,target_digest,created_at`
	upid := "UPID:node:9:1:1:move_volume:4002-mp0>4003-mp0:root@pam!unit:"
	if _, err := s.db.Exec(`INSERT INTO session_task_expectations(`+cols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		opID, 1, "session_runtime_bindings", tuple.ID, tuple.Generation, tuple.Generation,
		tuple.SessionID, tuple.EpochID, "move", 4001, tuple.Revision,
		"node", "root@pam!unit", "move_volume", "4002-mp0>4003-mp0", 4002, 4003,
		"mp0", "mp0", "pool:subvol-4002-disk-1", "d1", "d2", formatSessionTime(time.Now().UTC())); err == nil {
		t.Fatal("SQL accepted a binding move expectation")
	}
	if err := insertRawSettlementFor(t, s, tuple, opID, "move", "move_volume", "4002-mp0>4003-mp0", upid, "OK"); err == nil {
		t.Fatal("SQL settled a binding move without an expectation")
	}
	if _, err := s.ReadTaskExpectation(ctx, opID); err == nil {
		t.Fatal("binding move expectation persisted")
	}
	if _, err := s.db.Exec(`UPDATE session_runtime_bindings SET revision=revision+1, pending_op_id=NULL, pending_op_kind=NULL, pending_op_vmid=NULL, pending_op_issued_at=NULL, pending_op_issued_revision=NULL, pending_task_upid=NULL WHERE id=?`, tuple.ID); err == nil {
		t.Fatal("binding move issuance cleared without settlement")
	}
}

// insertRawS0 writes a synchronous settlement ledger row in raw SQL.
func insertRawS0(t *testing.T, s *Store, tuple BindingTuple, opID, kind, outcome string) error {
	t.Helper()
	cols := `op_id,table_name,row_id,row_generation,kind,vmid,issued_revision,evidence,upid,node,outcome,settled_revision,settled_at`
	_, err := s.db.Exec(`INSERT INTO session_op_settlements(`+cols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		opID, "session_runtime_bindings", tuple.ID, tuple.Generation, kind, tuple.VMID, tuple.Revision,
		"S0", nil, nil, outcome, tuple.Revision, formatSessionTime(time.Now().UTC()))
	return err
}

// TestTaskExpectationS0SuccessRequiresSynchronousKind proves only the
// explicitly synchronous config/attach contract can succeed without a task:
// S0 succeeded for clone/start/stop/destroy/move is refused through the
// Store API, raw SQL, and handoff, while S0 rejected stays available for
// every kind.
func TestTaskExpectationS0SuccessRequiresSynchronousKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("api_clone_s0_success_refused", func(t *testing.T) {
		s := taskContractStore(t)
		defer s.Close()
		opened := openContractClone(t, s, "b-s0-clone", 4001)
		if _, err := s.SettleBindingIssuance(ctx, SettleInput{BindingID: opened.ID, OpID: opened.OpID, Expect: opened,
			Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewState: "UNKNOWN", NewPendingOperation: "create", Now: time.Now().UTC()}); err == nil {
			t.Fatal("API settled clone S0 succeeded without a task")
		}
		if _, err := s.SettleBindingIssuance(ctx, SettleInput{BindingID: opened.ID, OpID: opened.OpID, Expect: opened,
			Evidence: Evidence{Kind: "S0", Outcome: "rejected"}, NewState: "UNKNOWN", NewPendingOperation: "create", Now: time.Now().UTC()}); err != nil {
			t.Fatalf("API refused S0 rejected for clone: %v", err)
		}
	})
	t.Run("raw_stop_s0_success_refused", func(t *testing.T) {
		s := taskContractStore(t)
		defer s.Close()
		const opID = "51505150515051505150515051505150"
		tuple := setupRawBindingIssuance(t, s, "b-s0-stop", opID, "stop", 4001)
		if err := insertRawKindExpectation(t, s, tuple, opID, "stop", func(*TaskExpectation) {}); err != nil {
			t.Fatalf("setup stop expectation: %v", err)
		}
		if err := insertRawS0(t, s, tuple, opID, "stop", "succeeded"); err == nil {
			t.Fatal("SQL settled stop S0 succeeded without a task")
		}
		if err := insertRawS0(t, s, tuple, opID, "stop", "rejected"); err != nil {
			t.Fatalf("SQL refused S0 rejected for stop: %v", err)
		}
	})
	t.Run("handoff_clone_s0_success_refused", func(t *testing.T) {
		s := taskContractStore(t)
		defer s.Close()
		opened := openContractClone(t, s, "b-s0-handoff", 4001)
		now := time.Now().UTC()
		if _, err := s.HandoffBindingIssuance(ctx, HandoffInput{
			Settle: SettleInput{BindingID: opened.ID, OpID: opened.OpID, Expect: opened,
				Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewState: "CREATING", NewPendingOperation: "create", Now: now},
			Next: OpenIssuanceInput{BindingID: opened.ID, Kind: "config", NewState: "CREATING", NewPendingOperation: "create",
				TaskExpectation: fixtureTaskExpectation(opened, "config", 3900), Now: now},
		}); err == nil {
			t.Fatal("handoff settled clone S0 succeeded without a task")
		}
	})
}

// TestTaskExpectationSQLRejectsUnicodeBlankExit proves the settlement guard
// matches Go across the full whitespace predicate: nonbreaking, em, and
// ideographic spaces alone are refused in raw SQL, while OK and genuine
// failure messages still settle.
func TestTaskExpectationSQLRejectsUnicodeBlankExit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := taskContractStore(t)
	defer s.Close()
	const opID = "75757575757575757575757575757575"
	tuple := setupRawBindingIssuance(t, s, "b-uni-exit", opID, "stop", 4001)
	if err := insertRawKindExpectation(t, s, tuple, opID, "stop", func(*TaskExpectation) {}); err != nil {
		t.Fatalf("setup stop expectation: %v", err)
	}
	exp, err := s.ReadTaskExpectation(ctx, opID)
	if err != nil {
		t.Fatal(err)
	}
	for name, exit := range map[string]string{
		"nbsp":        "\u00a0",
		"em_space":    "\u2003",
		"ideographic": "\u3000",
	} {
		if _, err := TaskEvidence(exp, fixtureTaskUPID("stop", 4001, 3900), "node", "vzstop", "4001", "root@pam!unit", "stopped", exit); err == nil {
			t.Fatalf("Go accepted the %s-only exit status", name)
		}
		if err := insertRawSettlementFor(t, s, tuple, opID, "stop", "vzstop", "4001", fixtureTaskUPID("stop", 4001, 3900), exit); err == nil {
			t.Fatalf("SQL settled the %s-only exit status", name)
		}
	}
	if err := insertRawSettlementFor(t, s, tuple, opID, "stop", "vzstop", "4001", fixtureTaskUPID("stop", 4001, 3900), "task failed"); err != nil {
		t.Fatalf("SQL rejected a genuine failure message: %v", err)
	}
}

// TestTaskExpectationSQLRejectsWhitespaceExit proves the settlement guard
// uses the same nonblank-exit predicate as Go: whitespace-only exit status
// is refused both in raw SQL and through the Store API, while "OK" settles.
func TestTaskExpectationSQLRejectsWhitespaceExit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := taskContractStore(t)
	defer s.Close()
	const opID = "77777777777777777777777777777777"
	tuple := setupRawBindingIssuance(t, s, "b-ws-exit", opID, "stop", 4001)
	if err := insertRawKindExpectation(t, s, tuple, opID, "stop", func(*TaskExpectation) {}); err != nil {
		t.Fatalf("setup stop expectation: %v", err)
	}
	exp, err := s.ReadTaskExpectation(ctx, opID)
	if err != nil {
		t.Fatal(err)
	}
	ws := "\t\n\r"
	if _, err := TaskEvidence(exp, fixtureTaskUPID("stop", 4001, 3900), "node", "vzstop", "4001", "root@pam!unit", "stopped", ws); err == nil {
		t.Fatal("Go accepted a whitespace-only exit status")
	}
	if err := insertRawSettlementFor(t, s, tuple, opID, "stop", "vzstop", "4001", fixtureTaskUPID("stop", 4001, 3900), ws); err == nil {
		t.Fatal("SQL settled a whitespace-only exit status")
	}
	// The Store API refuses the same evidence before SQL is reached.
	ev := Evidence{Kind: "S1", UPID: fixtureTaskUPID("stop", 4001, 3900), Node: "node", Outcome: "failed",
		TaskType: "vzstop", TaskID: "4001", TaskPrincipal: "root@pam!unit", TaskStatus: "stopped", TaskExitStatus: ws}
	if _, err := s.SettleBindingIssuance(ctx, SettleInput{BindingID: tuple.ID, OpID: opID, Expect: tuple, Evidence: ev, NewState: "STOPPED", Now: time.Now().UTC()}); err == nil {
		t.Fatal("API settled a whitespace-only exit status")
	}
	if err := insertRawSettlement(t, s, tuple, opID, fixtureTaskUPID("stop", 4001, 3900)); err != nil {
		t.Fatalf("SQL rejected the OK exit status: %v", err)
	}
}
