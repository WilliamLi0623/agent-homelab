package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func taskContractStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "expectations.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func cloneTaskExpectation(tuple BindingTuple) TaskExpectation {
	return TaskExpectation{Version: 1, SessionID: tuple.SessionID, EpochID: tuple.EpochID, Generation: tuple.Generation, Node: "pve-node", Principal: "fixture@pve!unit", TaskType: "vzclone", TaskID: "3900", SourceVMID: 3900, TargetVMID: tuple.VMID}
}

func TestTaskExpectationOpenRollsBackInvalidOrMissingContract(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"missing", "owner", "generation", "source", "target", "worker", "id", "secret", "irrelevant_move_fields"} {
		t.Run(field, func(t *testing.T) {
			s := taskContractStore(t)
			ctx := context.Background()
			tuple := createTestBinding(t, s, "binding-contract", 4001, "gen-1")
			expected := cloneTaskExpectation(tuple)
			switch field {
			case "owner":
				expected.EpochID = "other"
			case "generation":
				expected.Generation = "gen-2"
			case "source":
				expected.SourceVMID = 4001
			case "target":
				expected.TargetVMID = 4002
			case "worker":
				expected.TaskType = "vzstop"
			case "id":
				expected.TaskID = "4001"
			case "secret":
				expected.Principal = "fixture@pve!unit=" + "fixture-secret"
			case "irrelevant_move_fields":
				expected.SourceKey = "unused0"
			}
			input := OpenIssuanceInput{BindingID: tuple.ID, Expect: tuple, Kind: "clone", NewState: "CREATING", NewPendingOperation: "create", TaskExpectation: &expected}
			if field == "missing" {
				input.TaskExpectation = nil
			}
			if _, err := s.OpenBindingIssuance(ctx, input); err == nil {
				t.Fatal("invalid expectation opened issuance")
			}
			after, err := s.ReadBindingTuple(ctx, tuple.ID)
			if err != nil || after != tuple {
				t.Fatalf("open did not roll back: %+v %v", after, err)
			}
			var count int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM session_task_expectations`).Scan(&count); err != nil || count != 0 {
				t.Fatalf("expectation leaked: %d %v", count, err)
			}
		})
	}
}

func TestTaskExpectationExactRecordAndAtomicHandoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := taskContractStore(t)
	tuple := createTestBinding(t, s, "binding-record", 4001, "gen-1")
	expected := cloneTaskExpectation(tuple)
	opened, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: tuple.ID, Expect: tuple, Kind: "clone", NewState: "CREATING", NewPendingOperation: "create", TaskExpectation: &expected})
	if err != nil {
		t.Fatal(err)
	}
	const upid = "UPID:pve-node:001:002:003:vzclone:3900:fixture@pve!unit:"
	opened, err = s.RecordBindingTaskUPID(ctx, tuple.ID, opened.OpID, upid, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := TaskEvidence(expected, upid, "pve-node", "vzclone", "3900", "fixture@pve!unit", "stopped", "OK")
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"type", "id", "principal", "node", "status", "exit", "outcome"} {
		bad := evidence
		switch field {
		case "type":
			bad.TaskType = "vzstop"
		case "id":
			bad.TaskID = "4001"
		case "principal":
			bad.TaskPrincipal = "fixture@pve!rotated"
		case "node":
			bad.Node = "other-node"
		case "status":
			bad.TaskStatus = "running"
		case "exit":
			bad.TaskExitStatus = ""
		case "outcome":
			bad.Outcome = "failed"
		}
		_, err := s.SettleBindingIssuance(ctx, SettleInput{BindingID: tuple.ID, OpID: opened.OpID, Expect: opened, Evidence: bad, NewState: "UNKNOWN", NewPendingOperation: "create"})
		if err == nil {
			t.Fatalf("%s mismatch settled", field)
		}
		after, err := s.ReadBindingTuple(ctx, tuple.ID)
		if err != nil || after != opened {
			t.Fatalf("%s lost issuance: %+v %v", field, after, err)
		}
	}
	next := expected
	next.SourceVMID = 4001
	next.TaskType, next.TaskID = "", ""
	next.Generation = "gen-wrong"
	input := HandoffInput{Settle: SettleInput{BindingID: tuple.ID, OpID: opened.OpID, Expect: opened, Evidence: evidence, NewState: "UNKNOWN", NewPendingOperation: "create"}, Next: OpenIssuanceInput{BindingID: tuple.ID, Kind: "config", NewState: "UNKNOWN", NewPendingOperation: "create", TaskExpectation: &next}}
	if _, err := s.HandoffBindingIssuance(ctx, input); err == nil {
		t.Fatal("invalid next expectation accepted")
	}
	after, err := s.ReadBindingTuple(ctx, tuple.ID)
	if err != nil || after != opened {
		t.Fatalf("failed handoff did not roll back: %+v %v", after, err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM session_op_settlements`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed handoff left settlement: %d %v", count, err)
	}
	next.Generation = tuple.Generation
	config, err := s.HandoffBindingIssuance(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := s.ReadTaskExpectation(ctx, config.OpID)
	if err != nil || saved != next {
		t.Fatalf("atomic config expectation=%+v %v", saved, err)
	}
	var worker, id, principal, status, exit string
	if err := s.db.QueryRow(`SELECT task_type,task_id,task_principal,task_status,task_exit_status FROM session_op_settlements WHERE op_id=?`, opened.OpID).Scan(&worker, &id, &principal, &status, &exit); err != nil || worker != "vzclone" || id != "3900" || principal != expected.Principal || status != "stopped" || exit != "OK" {
		t.Fatalf("task record not retained: %v", err)
	}
	for _, query := range []string{`UPDATE session_task_expectations SET task_id='4001' WHERE op_id=?`, `DELETE FROM session_task_expectations WHERE op_id=?`} {
		if _, err := s.db.Exec(query, opened.OpID); err == nil {
			t.Fatal("immutable expectation changed")
		}
	}
}

func TestTaskExpectationUpgradeDoesNotGuessLegacyOperation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "legacy.sqlite"))
	defer s.Close()
	tuple := createTestBinding(t, s, "legacy-binding", 4001, "gen-1")
	opened, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: tuple.ID, Expect: tuple, Kind: "clone", NewState: "CREATING", NewPendingOperation: "create"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadTaskExpectation(ctx, opened.OpID); !errors.Is(err, ErrTaskExpectationMissing) {
		t.Fatalf("legacy expectation guessed: %v", err)
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	expected := cloneTaskExpectation(opened)
	err = writeTaskExpectation(ctx, conn, bindingTaskOperation(opened), &expected, time.Now())
	conn.Close()
	if err == nil {
		t.Fatal("legacy operation accepted a guessed expectation")
	}
	_, err = s.SettleBindingIssuance(ctx, SettleInput{BindingID: tuple.ID, OpID: opened.OpID, Expect: opened, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewState: "UNKNOWN", NewPendingOperation: "create"})
	if !errors.Is(err, ErrTaskExpectationMissing) {
		t.Fatalf("legacy operation settled: %v", err)
	}
	after, err := s.ReadBindingTuple(ctx, tuple.ID)
	if err != nil || after != opened {
		t.Fatalf("upgrade changed legacy issuance: %+v %v", after, err)
	}
}

func TestTaskExpectationSQLCannotInventWorkerIdentity(t *testing.T) {
	t.Parallel()
	for _, taskID := range []string{"3900", "4001"} {
		t.Run(taskID, func(t *testing.T) {
			s := taskContractStore(t)
			tuple := createTestBinding(t, s, "sql-binding", 4001, "gen-1")
			_, err := s.db.Exec(`UPDATE session_runtime_bindings SET state='CREATING',pending_operation='create',pending_op_id='fixture-op',pending_op_kind='clone',pending_op_vmid=4001,pending_op_issued_at=?,pending_op_issued_revision=2,revision=2 WHERE id=?`, formatSessionTime(time.Now()), tuple.ID)
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.db.Exec(`INSERT INTO session_task_expectations(op_id,version,table_name,row_id,row_generation,source_generation,session_id,epoch_id,kind,operation_vmid,issued_revision,node,principal,task_type,task_id,source_vmid,target_vmid,source_key,target_key,volume_id,source_digest,target_digest,created_at) VALUES('fixture-op',1,'session_runtime_bindings',?,'gen-1','gen-1',?,?,'clone',4001,2,'pve-node','fixture@pve!unit','vzclone',?,3900,4001,'','','','','',?)`, tuple.ID, tuple.SessionID, tuple.EpochID, taskID, formatSessionTime(time.Now()))
			if taskID == "3900" && err != nil {
				t.Fatal(err)
			}
			if taskID == "4001" && err == nil {
				t.Fatal("SQL bypass accepted destination as clone worker ID")
			}
		})
	}
}
