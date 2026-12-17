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

// The fixture reproduces the shape of the 18 legacy UNKNOWN rows of the
// settlement sheet in a database at schema version 23 (synthetic ids only):
// ten bare UNKNOWN execution handles, five UNKNOWN capacity claims with the
// LEGACY admission migration 23 gave them, and three UNKNOWN release rows
// whose claims were removed. The store then opens it through its own
// migration path, as the live Controller would after a redeploy.

type legacySheetIDs map[string]string // sheet name ("E1", "C2", "R1", "E10-release") -> row id

func sheetHex(n int) string { return fmt.Sprintf("%032x", 0x5eed0000+n) }

func buildLegacySheetV23(t *testing.T) (string, legacySheetIDs) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "live23.sqlite")
	raw, err := openRawSQLite(t, path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := raw.Exec(query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY)`)
	apply := func(m schemaMigration) {
		for _, statement := range m.Statements {
			exec(statement)
		}
		exec(`INSERT INTO schema_migrations(version) VALUES (?)`, m.Version)
	}
	var m23 schemaMigration
	for _, m := range schemaMigrations {
		switch {
		case m.Version <= 22:
			apply(m)
		case m.Version == 23:
			m23 = m
		}
	}
	ids := legacySheetIDs{}
	n := 0
	taskAttempt := func(name, taskState, attemptState string) (string, string) {
		n++
		task, attempt := "task-"+sheetHex(n), "attempt-"+sheetHex(n)
		exec(`INSERT INTO tasks(id,repository_id,base_ref,objective,execution_class,state,created_at) VALUES (?,?,?,?,?,?,?)`, task, "owner/repo", "main", "legacy "+name, "standard", taskState, "2026-09-22T00:00:00Z")
		exec(`INSERT INTO task_attempts(id,task_id,attempt_number,model_profile,state,created_at) VALUES (?,?,1,'worker',?,?)`, attempt, task, attemptState, "2026-09-22T00:00:01Z")
		ids[name+"-task"], ids[name+"-attempt"] = task, attempt
		return task, attempt
	}
	jobs := []string{"d852fb05264b1bf3", "0766a2815e21e6b4", "9ef21828d60d8e53", "a1769f318b4bea2e", "ca093ec3ae62e8da", "61b9a5a416ccfb55", "60e00a7669c70e50", "1111111111111111", "2222222222222222", "3333333333333333"}
	release := func(name, task, attempt string, vmid int, step, state, summary, updated string) {
		id := "release-" + sheetHex(100+vmid)
		exec(`INSERT INTO release_progress(id,task_id,attempt_id,vmid,generation,kube_node,step,state,error_summary,updated_at) VALUES (?,?,?,?,?,?,?,?,?,?)`,
			id, task, attempt, vmid, "gen-"+sheetHex(vmid), fmt.Sprintf("codex-worker-%d-%s", vmid, sheetHex(vmid)[:8]), step, state, summary, updated)
		ids[name] = id
	}
	for i, job := range jobs {
		name := fmt.Sprintf("E%d", i+1)
		taskState, attemptState := "PLANNED", "CREATED"
		if i >= 7 {
			taskState, attemptState = "SUCCEEDED", "COMPLETED"
		}
		task, attempt := taskAttempt(name, taskState, attemptState)
		id := "execution-" + sheetHex(200+i)
		exec(`INSERT INTO execution_handles(id,attempt_id,executor,external_id,state) VALUES (?,?,?,?,'UNKNOWN')`, id, attempt, "k3s", task+"-"+job)
		ids[name] = id
		switch name {
		case "E8":
			release("R2", task, attempt, 3018, ReleaseStepVerifyStopped, ReleaseStateUnknown, "worker VMID 3018 is not stopped", "2026-09-22T13:26:58Z")
		case "E9":
			release("R3", task, attempt, 3020, ReleaseStepVerifyStopped, ReleaseStateUnknown, "worker VMID 3020 is not stopped", "2026-09-22T14:05:43Z")
		case "E10":
			release("E10-release", task, attempt, 3021, ReleaseStepDone, ReleaseStateCompleted, "", "2026-09-22T14:37:07Z")
		}
	}
	task, attempt := taskAttempt("R1", "PLANNED", "CREATED")
	release("R1", task, attempt, 3015, ReleaseStepVerifyStopped, ReleaseStateUnknown, "worker VMID 3015 is not stopped", "2026-09-22T12:56:00Z")
	for i, vmid := range []int{3000, 3002, 3011, 3012, 3014} {
		name := fmt.Sprintf("C%d", i+1)
		task, attempt := taskAttempt(name, "PLANNED", "CREATED")
		id := "capacity-claim-" + sheetHex(300+i)
		exec(`INSERT INTO capacity_nodes(id,vmid,generation,task_id,attempt_id,priority,state,created_at) VALUES (?,?,?,?,?,1,'UNKNOWN',?)`, id, vmid, "gen-"+sheetHex(vmid), task, attempt, fmt.Sprintf("2026-09-22T0%d:00:00Z", i))
		ids[name] = id
	}
	apply(m23) // gives each claim its LEGACY admission, as on the live database
	return path, ids
}

func openLegacySheet(t *testing.T) (*Store, string, legacySheetIDs) {
	t.Helper()
	path, ids := buildLegacySheetV23(t)
	s, err := Open(path)
	if err != nil {
		t.Fatalf("migrate v23 database: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, path, ids
}

func legacyRow(t *testing.T, s *Store, id string) LegacyUnknownRow {
	t.Helper()
	rows, err := s.ListLegacyUnknownRows(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.RowID == id {
			return row
		}
	}
	t.Fatalf("row %s is not listed", id)
	return LegacyUnknownRow{}
}

func legacyRequest(row LegacyUnknownRow, outcome, nonce string) LegacySettlement {
	return LegacySettlement{Kind: row.Kind, Expected: row, Outcome: outcome, Nonce: nonce,
		Audit: ReconcileAudit{Operator: LegacySettlementOperator, Confirmation: "owner confirmed step", EvidenceRef: "sha256:" + strings.Repeat("ab", 32)}}
}

func legacySnapshot(t *testing.T, s *Store) string {
	t.Helper()
	var all []string
	for _, table := range []string{"tasks", "task_attempts", "execution_handles", "capacity_nodes", "execution_capacity_admissions", "release_progress", "release_recovery_confirmations", "task_events", "execution_maintenance"} {
		all = append(all, table+"="+revivalRows(t, s.db, "SELECT * FROM "+table+" ORDER BY rowid"))
	}
	return strings.Join(all, "\n")
}

func nonceFor(name string) string { return "settle-" + strings.ToLower(name) + "-0123456789" }

var sheetOutcomes = map[string]string{
	"R1": LegacyOutcomeReleaseObserved, "R2": LegacyOutcomeReleaseObserved, "R3": LegacyOutcomeReleaseObserved,
	"E10": LegacyOutcomeCancelObserved, "E8": LegacyOutcomeCancelObserved, "E9": LegacyOutcomeCancelObserved,
	"E1": LegacyOutcomeExecutionFailed, "E2": LegacyOutcomeExecutionFailed, "E3": LegacyOutcomeExecutionFailed, "E4": LegacyOutcomeExecutionFailed, "E5": LegacyOutcomeExecutionFailed,
	"E6": LegacyOutcomeExecutionAbsent, "E7": LegacyOutcomeExecutionAbsent,
	"C1": LegacyOutcomeCapacityAbsent, "C2": LegacyOutcomeCapacityAbsent, "C3": LegacyOutcomeCapacityAbsent, "C4": LegacyOutcomeCapacityAbsent, "C5": LegacyOutcomeCapacityAbsent,
}

// The sheet's step order S01-S18.
var sheetOrder = []string{"R1", "R2", "R3", "E10", "E8", "E9", "E1", "E2", "E3", "E4", "E5", "E6", "E7", "C2", "C1", "C3", "C4", "C5"}

func TestLegacySettlementSheetOrderSettlesAll18RowsRecordOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, path, ids := openLegacySheet(t)
	var version int
	if err := s.db.QueryRow(`SELECT max(version) FROM schema_migrations`).Scan(&version); err != nil || version != schemaMigrations[len(schemaMigrations)-1].Version {
		t.Fatalf("migrated version=%d err=%v", version, err)
	}
	rows, err := s.ListLegacyUnknownRows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, row := range rows {
		kinds[row.Kind]++
	}
	if len(rows) != 18 || kinds[LegacySettleExecution] != 10 || kinds[LegacySettleCapacity] != 5 || kinds[LegacySettleRelease] != 3 {
		t.Fatalf("listed %d rows by kind %v", len(rows), kinds)
	}
	if c1 := legacyRow(t, s, ids["C1"]); c1.AdmissionPhase != "LEGACY" || c1.VMID != 3000 {
		t.Fatalf("C1 = %+v", c1)
	}
	lifecycle := revivalRows(t, s.db, `SELECT * FROM tasks ORDER BY id`) + revivalRows(t, s.db, `SELECT * FROM task_attempts ORDER BY id`)
	for _, name := range sheetOrder {
		request := legacyRequest(legacyRow(t, s, ids[name]), sheetOutcomes[name], nonceFor(name))
		before := legacySnapshot(t, s)
		plan, err := s.PlanLegacySettlement(ctx, request)
		if err != nil {
			t.Fatalf("%s dry-run: %v", name, err)
		}
		if len(plan.Changes) < 3 || plan.Before != request.Expected || plan.BeforeSHA256 == "" {
			t.Fatalf("%s plan = %+v", name, plan)
		}
		if after := legacySnapshot(t, s); after != before {
			t.Fatalf("%s dry-run wrote", name)
		}
		receipt, err := s.SettleLegacyUnknown(ctx, request)
		if err != nil {
			t.Fatalf("%s settle: %v", name, err)
		}
		read, found, err := s.GetLegacySettlement(ctx, request.Nonce)
		if err != nil || !found || read.EventID != receipt.EventID || read.BeforeSHA256 != plan.BeforeSHA256 || read.Before.RowID != ids[name] || read.Outcome != sheetOutcomes[name] || read.EvidenceRef != request.Audit.EvidenceRef {
			t.Fatalf("%s read-back = %+v found=%v err=%v", name, read, found, err)
		}
	}
	if left, err := s.ListLegacyUnknownRows(ctx); err != nil || len(left) != 0 {
		t.Fatalf("left after S18: %v %v", left, err)
	}
	if now := revivalRows(t, s.db, `SELECT * FROM tasks ORDER BY id`) + revivalRows(t, s.db, `SELECT * FROM task_attempts ORDER BY id`); now != lifecycle {
		t.Fatal("a settlement changed a task or attempt")
	}
	var counts struct{ unknownHandles, released, claims, admissions, unknownReleases, done, ledger, events, placeholders int }
	if err := s.db.QueryRow(`SELECT
 (SELECT count(*) FROM execution_handles WHERE state='UNKNOWN'),
 (SELECT count(*) FROM execution_handles WHERE state='RELEASED'),
 (SELECT count(*) FROM capacity_nodes),
 (SELECT count(*) FROM execution_capacity_admissions),
 (SELECT count(*) FROM release_progress WHERE state='UNKNOWN'),
 (SELECT count(*) FROM release_progress WHERE step='DONE' AND state='COMPLETED'),
 (SELECT count(*) FROM release_recovery_confirmations),
 (SELECT count(*) FROM task_events WHERE event_type LIKE '%.legacy_settled'),
 (SELECT count(*) FROM execution_handles WHERE external_id LIKE 'release:%')`).Scan(&counts.unknownHandles, &counts.released, &counts.claims, &counts.admissions, &counts.unknownReleases, &counts.done, &counts.ledger, &counts.events, &counts.placeholders); err != nil {
		t.Fatal(err)
	}
	if counts.unknownHandles != 0 || counts.released != 11 || counts.claims != 0 || counts.admissions != 0 || counts.unknownReleases != 0 || counts.done != 4 || counts.ledger != 18 || counts.events != 18 || counts.placeholders != 1 {
		t.Fatalf("final counts %+v", counts)
	}
	// Restart: receipts survive and the fences hold; nothing can be created.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for _, name := range sheetOrder {
		if _, found, err := reopened.GetLegacySettlement(ctx, nonceFor(name)); err != nil || !found {
			t.Fatalf("%s receipt after restart: %v %v", name, found, err)
		}
	}
	if handle, created, err := reopened.BeginExecutionCreate(ctx, ids["R1-task"], ids["R1-attempt"], "k3s", "new-job"); created || (err == nil && handle.State != ExecutionHandleReleased) {
		t.Fatalf("create after R1 settlement: created=%v handle=%+v err=%v", created, handle, err)
	}
	if _, _, err := reopened.ClaimCapacity(ctx, CapacityClaimRequest{TaskID: ids["R1-task"], AttemptID: ids["R1-attempt"], Generation: "new", Priority: 1}); err == nil {
		t.Fatal("R1 attempt was provisioned again")
	}
	for _, name := range []string{"E1", "E6", "E8"} {
		if _, err := reopened.BeginExecutionRelease(ctx, ids[name+"-task"], ids[name+"-attempt"]); !errors.Is(err, ErrExecutionReleased) {
			t.Fatalf("%s release admission after settlement: %v", name, err)
		}
		if _, err := reopened.BeginExecutionOperation(ctx, ids[name+"-task"]+"-"+map[string]string{"E1": "d852fb05264b1bf3", "E6": "61b9a5a416ccfb55", "E8": "1111111111111111"}[name], ExecutionOperationCancel, "FAILED"); !errors.Is(err, ErrExecutionReleased) {
			t.Fatalf("%s cancel after settlement: %v", name, err)
		}
	}
	// The database itself keeps the fence (migration 20 triggers).
	if _, err := reopened.db.Exec(`UPDATE execution_handles SET state='UNKNOWN' WHERE id=?`, ids["E1"]); err == nil {
		t.Fatal("a settled handle was reopened")
	}
}

func TestLegacySettlementRefusalsWriteNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	type tc struct {
		name  string
		setup func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement
		want  error
	}
	cases := []tc{
		{"wrong-identity/execution-attempt", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			r := legacyRequest(legacyRow(t, s, ids["E1"]), LegacyOutcomeExecutionFailed, nonceFor("x"))
			r.Expected.AttemptID = ids["E2-attempt"]
			return r
		}, ErrLegacySettlementIdentity},
		{"wrong-identity/execution-external-id", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			r := legacyRequest(legacyRow(t, s, ids["E1"]), LegacyOutcomeExecutionFailed, nonceFor("x"))
			r.Expected.ExternalID += "x"
			return r
		}, ErrLegacySettlementIdentity},
		{"wrong-identity/capacity-vmid", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			r := legacyRequest(legacyRow(t, s, ids["C1"]), LegacyOutcomeCapacityAbsent, nonceFor("x"))
			r.Expected.VMID = 3001
			return r
		}, ErrLegacySettlementIdentity},
		{"wrong-identity/release-generation", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			r := legacyRequest(legacyRow(t, s, ids["R1"]), LegacyOutcomeReleaseObserved, nonceFor("x"))
			r.Expected.Generation = "gen-other"
			return r
		}, ErrLegacySettlementIdentity},
		{"changed-since-dry-run/release-marker", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			r := legacyRequest(legacyRow(t, s, ids["R1"]), LegacyOutcomeReleaseObserved, nonceFor("x"))
			if _, err := s.PlanLegacySettlement(ctx, r); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE release_progress SET updated_at='2026-12-01T00:00:00Z' WHERE id=?`, ids["R1"]); err != nil {
				t.Fatal(err)
			}
			return r
		}, ErrLegacySettlementChanged},
		{"changed-since-dry-run/task-state", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			r := legacyRequest(legacyRow(t, s, ids["E1"]), LegacyOutcomeExecutionFailed, nonceFor("x"))
			if _, err := s.PlanLegacySettlement(ctx, r); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE tasks SET state='CANCELLED' WHERE id=?`, ids["E1-task"]); err != nil {
				t.Fatal(err)
			}
			return r
		}, ErrLegacySettlementChanged},
		{"changed-since-dry-run/capacity-admission", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			r := legacyRequest(legacyRow(t, s, ids["C1"]), LegacyOutcomeCapacityAbsent, nonceFor("x"))
			if _, err := s.PlanLegacySettlement(ctx, r); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`DELETE FROM execution_capacity_admissions WHERE attempt_id=?`, ids["C1-attempt"]); err != nil {
				t.Fatal(err)
			}
			return r
		}, ErrLegacySettlementChanged},
		{"reused-nonce/ledger-of-release-recovery", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			if _, err := s.db.Exec(`INSERT INTO release_recovery_confirmations(task_id,attempt_id,step,nonce,operator,confirmation,evidence_ref,resolution,consumed_at) VALUES ('t','a','STOP',?,'op','c','e','effect_observed','2026-10-01T00:00:00Z')`, nonceFor("x")); err != nil {
				t.Fatal(err)
			}
			return legacyRequest(legacyRow(t, s, ids["E1"]), LegacyOutcomeExecutionFailed, nonceFor("x"))
		}, ErrLegacySettlementNonceUsed},
		{"kind-mismatch/handle-as-capacity", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			r := legacyRequest(legacyRow(t, s, ids["E1"]), LegacyOutcomeCapacityAbsent, nonceFor("x"))
			r.Kind, r.Expected.Kind = LegacySettleCapacity, LegacySettleCapacity
			return r
		}, ErrLegacySettlementKind},
		{"kind-mismatch/request-and-row", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			r := legacyRequest(legacyRow(t, s, ids["R1"]), LegacyOutcomeExecutionFailed, nonceFor("x"))
			r.Kind = LegacySettleExecution
			return r
		}, ErrLegacySettlementKind},
		{"non-unknown/completed-release", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			row := legacyRow(t, s, ids["R2"])
			row.RowID, row.TaskID, row.AttemptID, row.VMID, row.Generation, row.KubeNode, row.Step, row.State, row.ErrorSummary, row.UpdatedAt, row.AttemptState, row.TaskState =
				ids["E10-release"], ids["E10-task"], ids["E10-attempt"], 3021, "gen-"+sheetHex(3021), fmt.Sprintf("codex-worker-3021-%s", sheetHex(3021)[:8]), ReleaseStepDone, ReleaseStateCompleted, "", "2026-09-22T14:37:07Z", "COMPLETED", "SUCCEEDED"
			return legacyRequest(row, LegacyOutcomeReleaseObserved, nonceFor("x"))
		}, ErrLegacySettlementNotUnknown},
		{"non-unknown/handle-with-operation", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			row := legacyRow(t, s, ids["E1"])
			if _, err := s.db.Exec(`UPDATE execution_handles SET op_id='operation-1', op_kind='CREATE' WHERE id=?`, ids["E1"]); err != nil {
				t.Fatal(err)
			}
			row.OperationID, row.OperationKind = "operation-1", "CREATE"
			return legacyRequest(row, LegacyOutcomeExecutionFailed, nonceFor("x"))
		}, ErrLegacySettlementNotUnknown},
		{"non-unknown/claimed-capacity", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			row := legacyRow(t, s, ids["C1"])
			if _, err := s.db.Exec(`UPDATE capacity_nodes SET state='CLAIMED' WHERE id=?`, ids["C1"]); err != nil {
				t.Fatal(err)
			}
			row.State = "CLAIMED"
			return legacyRequest(row, LegacyOutcomeCapacityAbsent, nonceFor("x"))
		}, ErrLegacySettlementNotUnknown},
		{"order/handle-before-its-release", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			return legacyRequest(legacyRow(t, s, ids["E8"]), LegacyOutcomeCancelObserved, nonceFor("x"))
		}, ErrLegacySettlementBlocked},
		{"blocked/release-with-claim", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			if _, err := s.db.Exec(`INSERT INTO capacity_nodes(id,vmid,generation,task_id,attempt_id,priority,state,created_at) VALUES ('claim-r1',3015,'gen-new',?,?,1,'CLAIMED','2026-12-01T00:00:00Z')`, ids["R1-task"], ids["R1-attempt"]); err != nil {
				t.Fatal(err)
			}
			return legacyRequest(legacyRow(t, s, ids["R1"]), LegacyOutcomeReleaseObserved, nonceFor("x"))
		}, ErrLegacySettlementBlocked},
		{"blocked/maintenance-owns-attempt", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			if _, err := s.db.Exec(`INSERT INTO execution_maintenance(id,task_id,attempt_id,request_key,outcome,state) VALUES ('m1',?,?,'k','CANCELLED','SETTLED')`, ids["E1-task"], ids["E1-attempt"]); err != nil {
				t.Fatal(err)
			}
			return legacyRequest(legacyRow(t, s, ids["E1"]), LegacyOutcomeExecutionFailed, nonceFor("x"))
		}, ErrLegacySettlementBlocked},
		{"invalid/outcome-of-another-kind", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			return legacyRequest(legacyRow(t, s, ids["E1"]), LegacyOutcomeCapacityAbsent, nonceFor("x"))
		}, ErrLegacySettlementInvalid},
		{"invalid/short-nonce", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			return legacyRequest(legacyRow(t, s, ids["E1"]), LegacyOutcomeExecutionFailed, "n1")
		}, ErrLegacySettlementInvalid},
		{"invalid/no-evidence", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			r := legacyRequest(legacyRow(t, s, ids["E1"]), LegacyOutcomeExecutionFailed, nonceFor("x"))
			r.Audit.EvidenceRef = " "
			return r
		}, ErrLegacySettlementInvalid},
		{"not-found", func(t *testing.T, s *Store, ids legacySheetIDs) LegacySettlement {
			r := legacyRequest(legacyRow(t, s, ids["E1"]), LegacyOutcomeExecutionFailed, nonceFor("x"))
			r.Expected.RowID = "execution-missing"
			return r
		}, ErrLegacySettlementNotFound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, _, ids := openLegacySheet(t)
			request := c.setup(t, s, ids)
			before := legacySnapshot(t, s)
			if _, err := s.PlanLegacySettlement(ctx, request); !errors.Is(err, c.want) {
				t.Fatalf("dry-run = %v, want %v", err, c.want)
			}
			if _, err := s.SettleLegacyUnknown(ctx, request); !errors.Is(err, c.want) {
				t.Fatalf("settle = %v, want %v", err, c.want)
			}
			if after := legacySnapshot(t, s); after != before {
				t.Fatal("a refused settlement wrote")
			}
		})
	}
}

func TestLegacySettlementReusedNonceAfterCommitIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, ids := openLegacySheet(t)
	if _, err := s.SettleLegacyUnknown(ctx, legacyRequest(legacyRow(t, s, ids["E1"]), LegacyOutcomeExecutionFailed, nonceFor("once"))); err != nil {
		t.Fatal(err)
	}
	before := legacySnapshot(t, s)
	if _, err := s.SettleLegacyUnknown(ctx, legacyRequest(legacyRow(t, s, ids["E2"]), LegacyOutcomeExecutionFailed, nonceFor("once"))); !errors.Is(err, ErrLegacySettlementNonceUsed) {
		t.Fatalf("second row with a consumed nonce: %v", err)
	}
	if after := legacySnapshot(t, s); after != before {
		t.Fatal("refused reuse wrote")
	}
}

func TestLegacySettlementLostReplyIsSettledByReadBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, path, ids := openLegacySheet(t)
	request := legacyRequest(legacyRow(t, s, ids["R1"]), LegacyOutcomeReleaseObserved, nonceFor("lost"))
	if _, err := s.SettleLegacyUnknown(ctx, request); err != nil { // the reply is lost
		t.Fatal(err)
	}
	if err := s.Close(); err != nil { // the operator's side and the Controller restart
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	receipt, found, err := reopened.GetLegacySettlement(ctx, request.Nonce)
	if err != nil || !found || receipt.Kind != LegacySettleRelease || receipt.Before == nil || *receipt.Before != request.Expected {
		t.Fatalf("read-back = %+v found=%v err=%v", receipt, found, err)
	}
	progress, err := reopened.GetReleaseProgress(ctx, ids["R1-task"], ids["R1-attempt"])
	if err != nil || progress.Step != ReleaseStepDone || progress.State != ReleaseStateCompleted {
		t.Fatalf("progress = %+v %v", progress, err)
	}
	before := legacySnapshot(t, reopened)
	if _, err := reopened.SettleLegacyUnknown(ctx, request); !errors.Is(err, ErrLegacySettlementNonceUsed) && !errors.Is(err, ErrLegacySettlementNotUnknown) {
		t.Fatalf("resubmission = %v", err)
	}
	if after := legacySnapshot(t, reopened); after != before {
		t.Fatal("resubmission wrote")
	}
	if _, found, err := reopened.GetLegacySettlement(ctx, nonceFor("never-sent")); err != nil || found {
		t.Fatalf("unconsumed nonce read-back found=%v err=%v", found, err)
	}
}

func TestLegacySettlementFailedCommitLeavesNonceUnconsumed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, ids := openLegacySheet(t)
	request := legacyRequest(legacyRow(t, s, ids["E1"]), LegacyOutcomeExecutionFailed, nonceFor("crash"))
	if _, err := s.db.Exec(`CREATE TRIGGER crash_before_commit BEFORE INSERT ON task_events WHEN NEW.event_type='execution.legacy_settled' BEGIN SELECT RAISE(ABORT,'injected crash'); END`); err != nil {
		t.Fatal(err)
	}
	before := legacySnapshot(t, s)
	if _, err := s.SettleLegacyUnknown(ctx, request); err == nil {
		t.Fatal("settlement committed through an injected failure")
	}
	if _, found, err := s.GetLegacySettlement(ctx, request.Nonce); err != nil || found {
		t.Fatalf("nonce consumed by a rolled-back write: found=%v err=%v", found, err)
	}
	if after := legacySnapshot(t, s); after != before {
		t.Fatal("rolled-back settlement left a write")
	}
	if _, err := s.db.Exec(`DROP TRIGGER crash_before_commit`); err != nil {
		t.Fatal(err)
	}
	// Nonce absent and row unchanged: one new submission with the same nonce.
	if _, err := s.SettleLegacyUnknown(ctx, request); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.GetLegacySettlement(ctx, request.Nonce); err != nil || !found {
		t.Fatalf("read-back found=%v err=%v", found, err)
	}
}

func TestLegacySettlementConcurrentSubmissionsSettleOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, ids := openLegacySheet(t)
	row := legacyRow(t, s, ids["R1"])
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = s.SettleLegacyUnknown(ctx, legacyRequest(row, LegacyOutcomeReleaseObserved, nonceFor(fmt.Sprintf("race-%d", i))))
		}(i)
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrLegacySettlementNotUnknown):
		default:
			t.Fatalf("racing submission: %v", err)
		}
	}
	var ledger int
	if err := s.db.QueryRow(`SELECT count(*) FROM release_recovery_confirmations`).Scan(&ledger); err != nil || ok != 1 || ledger != 1 {
		t.Fatalf("successes=%d ledger=%d err=%v", ok, ledger, err)
	}
}

func holdWriterLock(t *testing.T, path string) (*sql.Conn, func(commit bool)) {
	t.Helper()
	raw, err := openRawSQLite(t, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	conn, err := raw.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	return conn, func(commit bool) {
		statement := "ROLLBACK"
		if commit {
			statement = "COMMIT"
		}
		if _, err := conn.ExecContext(context.Background(), statement); err != nil {
			t.Error(err)
		}
		_ = conn.Close()
	}
}

func TestLegacySettlementWaitsForConcurrentWriterAndRereadsTheRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, changes := range []bool{false, true} {
		t.Run(map[bool]string{false: "writer-leaves-row", true: "writer-changes-row"}[changes], func(t *testing.T) {
			s, path, ids := openLegacySheet(t)
			request := legacyRequest(legacyRow(t, s, ids["R1"]), LegacyOutcomeReleaseObserved, nonceFor("wait"))
			conn, release := holdWriterLock(t, path)
			if changes {
				if _, err := conn.ExecContext(ctx, `UPDATE release_progress SET error_summary='changed by another writer' WHERE id=?`, ids["R1"]); err != nil {
					t.Fatal(err)
				}
			}
			done := make(chan error, 1)
			started := time.Now()
			go func() {
				_, err := s.SettleLegacyUnknown(ctx, request)
				done <- err
			}()
			time.Sleep(300 * time.Millisecond)
			select {
			case err := <-done:
				t.Fatalf("settlement did not wait for the writer: %v", err)
			default:
			}
			release(true)
			err := <-done
			if time.Since(started) < 300*time.Millisecond {
				t.Fatal("settlement finished before the writer")
			}
			if changes && !errors.Is(err, ErrLegacySettlementChanged) {
				t.Fatalf("settle after a concurrent change = %v", err)
			}
			if !changes && err != nil {
				t.Fatalf("settle after an unrelated writer = %v", err)
			}
			_, found, readErr := s.GetLegacySettlement(ctx, request.Nonce)
			if readErr != nil || found == changes {
				t.Fatalf("nonce found=%v err=%v", found, readErr)
			}
		})
	}
}
