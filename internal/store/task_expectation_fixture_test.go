package store

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
)

// fixtureUPIDSeq issues ledger-unique pid segments for fixture task
// identifiers. The schema-17 settlement ledger refuses any UPID that already
// settled, so every fixture issuance in one database records its own task
// instance; only the pid segment varies, never task type, ID, principal or
// node.
var fixtureUPIDSeq atomic.Uint64

// fixtureTaskUPID renders the recorded task identifier matching a fixture
// expectation: clone addresses the source template, other workers address
// the operation VMID.
func fixtureTaskUPID(kind string, vmid, templateVMID int) string {
	taskID := vmid
	worker := kind
	switch kind {
	case "clone":
		worker, taskID = "vzclone", templateVMID
	case "start":
		worker = "vzstart"
	case "stop":
		worker = "vzstop"
	case "destroy":
		worker = "vzdestroy"
	}
	return fmt.Sprintf("UPID:node:%X:1:1:%s:%d:root@pam!unit:", fixtureUPIDSeq.Add(1), worker, taskID)
}

// fixtureTaskExpectation builds a contract-valid expectation for a binding
// issuance fixture. Clone tasks are issued against the source template, so
// the task ID is the template VMID; all other workers address the operation
// VMID. Config/attach are synchronous and carry no task identity.
func fixtureTaskExpectation(tuple BindingTuple, kind string, templateVMID int) *TaskExpectation {
	tuple.OpKind = kind
	expected := &TaskExpectation{Version: 1, SessionID: tuple.SessionID, EpochID: tuple.EpochID, Generation: tuple.Generation, Node: "node", Principal: "root@pam!unit", SourceVMID: tuple.VMID, TargetVMID: tuple.VMID}
	switch kind {
	case "clone":
		expected.SourceVMID = templateVMID
		expected.TaskType = "vzclone"
		expected.TaskID = fmt.Sprint(templateVMID)
	case "start":
		expected.TaskType = "vzstart"
		expected.TaskID = fmt.Sprint(tuple.VMID)
	case "stop":
		expected.TaskType = "vzstop"
		expected.TaskID = fmt.Sprint(tuple.VMID)
	case "destroy":
		expected.TaskType = "vzdestroy"
		expected.TaskID = fmt.Sprint(tuple.VMID)
	}
	return expected
}

// hasTaskExpectationSchemaConn reports whether the store carries the
// migration-18 task-expectation schema. Schema-17-pinned fixtures must not
// attach expectations; full-schema fixtures must.
func hasTaskExpectationSchemaConn(ctx context.Context, s *Store) (bool, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	return hasTaskExpectationSchema(ctx, conn)
}

// fixtureStopExpectation returns the exact stop contract for full-schema
// stores and nil for schema-17-pinned stores.
func fixtureStopExpectation(t *testing.T, s *Store, binding BindingTuple) *TaskExpectation {
	t.Helper()
	active, err := hasTaskExpectationSchemaConn(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if !active {
		return nil
	}
	return fixtureTaskExpectation(binding, "stop", 3900)
}

// fixtureStopEvidence returns S1 stop evidence matching the store schema:
// contract-checked evidence on full-schema stores, the historical record on
// schema-17-pinned stores.
func fixtureStopEvidence(t *testing.T, s *Store, op BindingTuple) (string, Evidence) {
	t.Helper()
	active, err := hasTaskExpectationSchemaConn(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if !active {
		upid := fmt.Sprintf("UPID:node:1:1:1:stop:%d:root@pam:", op.VMID)
		return upid, Evidence{Kind: "S1", UPID: upid, Outcome: "succeeded"}
	}
	upid := fixtureTaskUPID("stop", op.VMID, 3900)
	return upid, fixtureTaskEvidence(t, op, "stop", upid)
}

// fixtureTaskEvidence builds S1 settlement evidence matching a fixture
// expectation. Config/attach fixtures settle S0 and must not call this.
func fixtureTaskEvidence(t *testing.T, tuple BindingTuple, kind string, upid string) Evidence {
	t.Helper()
	expected := fixtureTaskExpectation(tuple, kind, 3900)
	evidence, err := TaskEvidence(*expected, upid, "node", expected.TaskType, expected.TaskID, expected.Principal, "stopped", "OK")
	if err != nil {
		t.Fatalf("fixture task evidence: %v", err)
	}
	return evidence
}

// fixtureReplacementExpectation builds a contract-valid expectation for a
// replacement issuance fixture. The move volume is the replacement row's
// workspace_volume_id; callers pass it explicitly because the tuple does
// not carry it.
func fixtureReplacementExpectation(tuple ReplacementTuple, kind string, templateVMID int, moveVolume ...string) *TaskExpectation {
	expected := &TaskExpectation{Version: 1, SessionID: tuple.SessionID, EpochID: tuple.EpochID, Generation: tuple.TargetGeneration, Node: "node", Principal: "root@pam!unit"}
	switch kind {
	case "clone":
		expected.SourceVMID, expected.TargetVMID = templateVMID, tuple.TargetVMID
		expected.TaskType, expected.TaskID = "vzclone", fmt.Sprint(templateVMID)
	case "config", "attach":
		expected.SourceVMID, expected.TargetVMID = tuple.TargetVMID, tuple.TargetVMID
	case "move":
		expected.SourceVMID, expected.TargetVMID = tuple.VMID, tuple.TargetVMID
		expected.SourceKey, expected.TargetKey = "mp0", "mp0"
		if len(moveVolume) > 0 && moveVolume[0] != "" {
			expected.VolumeID = moveVolume[0]
		} else if tuple.TargetWorkspaceVolumeID != "" {
			expected.VolumeID = tuple.TargetWorkspaceVolumeID
		}
		expected.SourceDigest, expected.TargetDigest = "source-fixture-digest", "target-fixture-digest"
		expected.TaskType = "move_volume"
		expected.TaskID = fmt.Sprintf("%d-mp0>%d-mp0", expected.SourceVMID, expected.TargetVMID)
	case "destroy":
		expected.SourceVMID, expected.TargetVMID = tuple.VMID, tuple.VMID
		expected.TaskType, expected.TaskID = "vzdestroy", fmt.Sprint(tuple.VMID)
	}
	return expected
}

// fixtureReplacementEvidence builds S1 settlement evidence matching a fixture
// replacement expectation.
func fixtureReplacementEvidence(t *testing.T, tuple ReplacementTuple, kind string, upid string, moveVolume ...string) Evidence {
	t.Helper()
	expected := fixtureReplacementExpectation(tuple, kind, 3900, moveVolume...)
	evidence, err := TaskEvidence(*expected, upid, "node", expected.TaskType, expected.TaskID, expected.Principal, "stopped", "OK")
	if err != nil {
		t.Fatalf("fixture replacement evidence: %v", err)
	}
	return evidence
}
