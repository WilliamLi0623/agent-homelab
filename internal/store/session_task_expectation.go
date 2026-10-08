package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

var ErrTaskExpectationMissing = errors.New("task expectation is missing")
var ErrTaskExpectationMismatch = errors.New("task expectation mismatch")

// TaskExpectation contains only public task identity and precise preflight facts.
// Principal is an API-token identifier, never its secret. It is not logged.
type TaskExpectation struct {
	Version                                                    int
	SessionID, EpochID, Generation                             string
	Node, Principal, TaskType, TaskID                          string
	SourceVMID, TargetVMID                                     int
	SourceKey, TargetKey, VolumeID, SourceDigest, TargetDigest string
}

type taskOperation struct {
	ID, Table, RowID, Generation, SourceGeneration, SessionID, EpochID, Kind string
	VMID                                                                     int
	IssuedRevision                                                           int64
	SourceVMID, TargetVMID                                                   int
}

func bindingTaskOperation(t BindingTuple) taskOperation {
	return taskOperation{t.OpID, "session_runtime_bindings", t.ID, t.Generation, t.Generation, t.SessionID, t.EpochID, t.OpKind, t.OpVMID, t.OpIssuedRevision, t.VMID, t.VMID}
}
func replacementTaskOperation(t ReplacementTuple) taskOperation {
	return taskOperation{t.OpID, "session_runtime_replacements", t.RuntimeBindingID, t.TargetGeneration, t.SourceGeneration, t.SessionID, t.EpochID, t.OpKind, t.OpTargetVMID, t.OpIssuedRevision, t.VMID, t.TargetVMID}
}

func hasTaskExpectationSchema(ctx context.Context, conn *sql.Conn) (bool, error) {
	var exists bool
	err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='session_task_expectations')`).Scan(&exists)
	return exists, err
}

func taskKey(key string) bool {
	for _, prefix := range []string{"mp", "unused"} {
		if strings.HasPrefix(key, prefix) {
			n, err := strconv.Atoi(strings.TrimPrefix(key, prefix))
			return err == nil && n >= 0 && n <= 255 && key == prefix+strconv.Itoa(n)
		}
	}
	return false
}

func validateTaskExpectation(op taskOperation, e TaskExpectation) error {
	if e.Version != 1 || e.SessionID != op.SessionID || e.EpochID != op.EpochID || e.Generation != op.Generation || e.Node == "" || e.Principal == "" || !strings.Contains(e.Principal, "!") || strings.ContainsAny(e.Node+e.Principal, "=:\t\r\n /?#") {
		return ErrTaskExpectationMismatch
	}
	// Move-only preflight facts must be empty for every non-move operation,
	// so a clone/start/stop/destroy/config/attach expectation cannot smuggle
	// move fields (or vice versa) past the contract.
	moveFieldsEmpty := e.SourceKey == "" && e.TargetKey == "" && e.VolumeID == "" && e.SourceDigest == "" && e.TargetDigest == ""
	numeric := func(v int) string { return strconv.Itoa(v) }
	switch op.Kind {
	case "clone":
		if !moveFieldsEmpty || e.SourceVMID < 3900 || e.SourceVMID > 3902 || e.TargetVMID != op.VMID || e.TaskType != "vzclone" || e.TaskID != numeric(e.SourceVMID) {
			return ErrTaskExpectationMismatch
		}
	case "start", "stop", "destroy":
		worker := map[string]string{"start": "vzstart", "stop": "vzstop", "destroy": "vzdestroy"}[op.Kind]
		if !moveFieldsEmpty || e.SourceVMID != op.VMID || e.TargetVMID != op.VMID || e.TaskType != worker || e.TaskID != numeric(op.VMID) {
			return ErrTaskExpectationMismatch
		}
	case "config", "attach":
		if !moveFieldsEmpty || e.SourceVMID != op.VMID || e.TargetVMID != op.VMID || e.TaskType != "" || e.TaskID != "" {
			return ErrTaskExpectationMismatch
		}
	case "move":
		if op.Table != "session_runtime_replacements" || e.SourceVMID != op.SourceVMID || e.TargetVMID != op.TargetVMID || e.TargetVMID != op.VMID || e.SourceVMID == e.TargetVMID || !taskKey(e.SourceKey) || !taskKey(e.TargetKey) || !strings.HasPrefix(e.VolumeID, "pool:") || e.SourceDigest == "" || e.TargetDigest == "" || e.TaskType != "move_volume" || e.TaskID != fmt.Sprintf("%d-%s>%d-%s", e.SourceVMID, e.SourceKey, e.TargetVMID, e.TargetKey) {
			return ErrTaskExpectationMismatch
		}
	default:
		return ErrTaskExpectationMismatch
	}
	return nil
}

func writeTaskExpectation(ctx context.Context, conn *sql.Conn, op taskOperation, e *TaskExpectation, now time.Time) error {
	active, err := hasTaskExpectationSchema(ctx, conn)
	if err != nil {
		return err
	}
	if !active {
		if e != nil {
			return ErrTaskExpectationMissing
		}
		return nil
	}
	if e == nil {
		return ErrTaskExpectationMissing
	}
	if err := validateTaskExpectation(op, *e); err != nil {
		return err
	}
	if op.Kind == "move" {
		var volume string
		if err := conn.QueryRowContext(ctx, `SELECT workspace_volume_id FROM session_runtime_replacements WHERE runtime_binding_id=? AND target_generation=?`, op.RowID, op.Generation).Scan(&volume); err != nil {
			return err
		}
		if volume != e.VolumeID {
			return ErrTaskExpectationMismatch
		}
	}
	_, err = conn.ExecContext(ctx, `INSERT INTO session_task_expectations(op_id,version,table_name,row_id,row_generation,source_generation,session_id,epoch_id,kind,operation_vmid,issued_revision,node,principal,task_type,task_id,source_vmid,target_vmid,source_key,target_key,volume_id,source_digest,target_digest,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, op.ID, e.Version, op.Table, op.RowID, op.Generation, op.SourceGeneration, op.SessionID, op.EpochID, op.Kind, op.VMID, op.IssuedRevision, e.Node, e.Principal, e.TaskType, e.TaskID, e.SourceVMID, e.TargetVMID, e.SourceKey, e.TargetKey, e.VolumeID, e.SourceDigest, e.TargetDigest, formatSessionTime(now))
	return err
}

func readTaskExpectationConn(ctx context.Context, conn *sql.Conn, opID string) (TaskExpectation, error) {
	var e TaskExpectation
	err := conn.QueryRowContext(ctx, `SELECT version,session_id,epoch_id,row_generation,node,principal,task_type,task_id,source_vmid,target_vmid,source_key,target_key,volume_id,source_digest,target_digest FROM session_task_expectations WHERE op_id=?`, opID).Scan(&e.Version, &e.SessionID, &e.EpochID, &e.Generation, &e.Node, &e.Principal, &e.TaskType, &e.TaskID, &e.SourceVMID, &e.TargetVMID, &e.SourceKey, &e.TargetKey, &e.VolumeID, &e.SourceDigest, &e.TargetDigest)
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrTaskExpectationMissing
	}
	return e, err
}

func (s *Store) ReadTaskExpectation(ctx context.Context, opID string) (TaskExpectation, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return TaskExpectation{}, err
	}
	defer conn.Close()
	return readTaskExpectationConn(ctx, conn, opID)
}

// TaskEvidence matches a complete record to immutable expectation, not current configuration.
func TaskEvidence(e TaskExpectation, upid, node, worker, id, principal, status, exit string) (Evidence, error) {
	parts := strings.Split(upid, ":")
	if e.Version != 1 || e.TaskType == "" || e.TaskID == "" || len(parts) != 9 || parts[0] != "UPID" || parts[8] != "" || parts[2] == "" || parts[3] == "" || parts[4] == "" || node != e.Node || parts[1] != e.Node || worker != e.TaskType || parts[5] != worker || id != e.TaskID || parts[6] != id || principal != e.Principal || parts[7] != principal || strings.ContainsAny(upid, " \t\r\n/?#") {
		return Evidence{}, ErrTaskExpectationMismatch
	}
	if status != "stopped" || strings.TrimSpace(exit) == "" {
		return Evidence{}, ErrTaskExpectationMissing
	}
	outcome := "failed"
	if exit == "OK" {
		outcome = "succeeded"
	}
	return Evidence{Kind: "S1", UPID: upid, Node: node, Outcome: outcome, TaskType: worker, TaskID: id, TaskPrincipal: principal, TaskStatus: status, TaskExitStatus: exit}, nil
}

func insertTaskSettlement(ctx context.Context, conn *sql.Conn, op taskOperation, ev Evidence, revision int64, now time.Time) error {
	active, err := hasTaskExpectationSchema(ctx, conn)
	if err != nil {
		return err
	}
	var upid, node any
	if ev.UPID != "" {
		upid = ev.UPID
	}
	if ev.Node != "" {
		node = ev.Node
	}
	columns := `op_id,table_name,row_id,row_generation,kind,vmid,issued_revision,evidence,upid,node,outcome,settled_revision,settled_at`
	args := []any{op.ID, op.Table, op.RowID, op.Generation, op.Kind, op.VMID, op.IssuedRevision, ev.Kind, upid, node, ev.Outcome, revision, formatSessionTime(now)}
	placeholders := "?,?,?,?,?,?,?,?,?,?,?,?,?"
	if active {
		expected, err := readTaskExpectationConn(ctx, conn, op.ID)
		if err != nil {
			return err
		}
		if err := validateTaskExpectation(op, expected); err != nil {
			return err
		}
		var worker, id, principal, status, exit any
		if ev.Kind == "S1" {
			checked, err := TaskEvidence(expected, ev.UPID, ev.Node, ev.TaskType, ev.TaskID, ev.TaskPrincipal, ev.TaskStatus, ev.TaskExitStatus)
			if err != nil {
				return err
			}
			if checked.Outcome != ev.Outcome {
				return ErrTaskExpectationMismatch
			}
			worker, id, principal, status, exit = ev.TaskType, ev.TaskID, ev.TaskPrincipal, ev.TaskStatus, ev.TaskExitStatus
		}
		if ev.Kind == "S0" && ev.Outcome == "succeeded" && op.Kind != "config" && op.Kind != "attach" {
			return ErrTaskExpectationMismatch
		}
		columns += ",task_type,task_id,task_principal,task_status,task_exit_status"
		placeholders += ",?,?,?,?,?"
		args = append(args, worker, id, principal, status, exit)
	}
	_, err = conn.ExecContext(ctx, "INSERT INTO session_op_settlements ("+columns+") VALUES ("+placeholders+")", args...)
	return err
}
