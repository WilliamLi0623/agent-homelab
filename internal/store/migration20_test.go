package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// migration20Triggers are the guards migration 20 adds, in statement order.
var migration20Triggers = []string{
	"eh_released_immutable_update", "eh_released_immutable_delete", "eh_released_insert_guard",
	"rrc_immutable_update", "rrc_immutable_delete", "rrc_insert_guard",
	"te_release_receipt_immutable_update", "te_release_receipt_immutable_delete", "te_release_receipt_insert_guard",
}

// buildSchema19Database applies the real migrations up to and including 19 to
// a raw database, as a deployed Controller left it.
func buildSchema19Database(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := openRawSQLite(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	for _, migration := range schemaMigrations {
		if migration.Version > 19 {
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
	return db
}

func triggerNames(t *testing.T, db interface {
	Query(string, ...any) (*sql.Rows, error)
}) map[string]bool {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='trigger'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	names := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names[name] = true
	}
	return names
}

const (
	insertConfirmation = `INSERT INTO release_recovery_confirmations(task_id, attempt_id, step, nonce, operator, confirmation, evidence_ref, resolution, consumed_at) VALUES ('t', 'a', 'STOP', ?, 'op', 'confirm', 'evidence', 'effect_observed', '2026-10-10T00:00:00Z')`
	insertReceipt      = `INSERT INTO task_events(id, task_id, attempt_id, event_type, payload_json, created_at) VALUES (?, 't', 'a', 'release.reconciled', '{}', '2026-10-10T00:00:00Z')`
	insertOtherEvent   = `INSERT INTO task_events(id, task_id, attempt_id, event_type, payload_json, created_at) VALUES (?, 't', 'a', 'task.note', '{}', '2026-10-10T00:00:00Z')`
)

func TestMigration20RegisteredWithItsGuards(t *testing.T) {
	t.Parallel()
	s, err := Open(filepath.Join(t.TempDir(), "guards.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var applied int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 20`).Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("migration 20 recorded = %d, err = %v", applied, err)
	}
	names := triggerNames(t, s.db)
	for _, want := range migration20Triggers {
		if !names[want] {
			t.Fatalf("guard trigger %s missing", want)
		}
	}
}

func TestMigration20UpgradesARealSchema19DatabaseAndKeepsItsRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "upgrade-19.sqlite")
	raw := buildSchema19Database(t, path)
	for _, statement := range []struct {
		query string
		arg   string
	}{{insertConfirmation, "legacy-nonce"}, {insertReceipt, "legacy-receipt"}, {insertOtherEvent, "legacy-note"}} {
		if _, err := raw.Exec(statement.query, statement.arg); err != nil {
			t.Fatal(err)
		}
	}
	// An execution handle written by a binary that has no operation columns.
	if _, err := raw.Exec(`INSERT INTO execution_handles(id, attempt_id, executor, external_id, state) VALUES ('legacy-handle', 'legacy-attempt', 'k3s', 'legacy-job', 'RUNNING')`); err != nil {
		t.Fatal(err)
	}
	if names := triggerNames(t, raw); names["rrc_immutable_update"] {
		t.Fatal("a schema-19 database already has the migration 20 guards")
	}
	_ = raw.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("upgrade to 20: %v", err)
	}
	defer s.Close()
	var confirmations, receipts int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM release_recovery_confirmations WHERE nonce = 'legacy-nonce' AND operator = 'op'`).Scan(&confirmations); err != nil || confirmations != 1 {
		t.Fatalf("legacy confirmation rows after upgrade = %d, err = %v", confirmations, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM task_events WHERE id = 'legacy-receipt' AND event_type = 'release.reconciled'`).Scan(&receipts); err != nil || receipts != 1 {
		t.Fatalf("legacy receipt rows after upgrade = %d, err = %v", receipts, err)
	}
	// The pre-existing handle is unchanged, carries no operation, and can
	// acquire one through the conditional writers.
	var handleState, handleOperation, handleKind string
	if err := s.db.QueryRow(`SELECT state, op_id, op_kind FROM execution_handles WHERE id = 'legacy-handle'`).Scan(&handleState, &handleOperation, &handleKind); err != nil || handleState != "RUNNING" || handleOperation != "" || handleKind != "" {
		t.Fatalf("legacy handle after upgrade = %q/%q/%q, err = %v", handleState, handleOperation, handleKind, err)
	}
	if operation, err := s.BeginExecutionOperation(ctx, "legacy-job", ExecutionOperationCancel, "RUNNING"); err != nil || operation == "" {
		t.Fatalf("operation on a legacy handle = %q, err = %v", operation, err)
	}
	// The pre-existing rows are covered by the guards.
	if _, err := s.db.Exec(`DELETE FROM release_recovery_confirmations WHERE nonce = 'legacy-nonce'`); err == nil {
		t.Fatal("a consumed confirmation that predates the migration can still be deleted")
	}
	if _, err := s.db.Exec(`DELETE FROM task_events WHERE id = 'legacy-receipt'`); err == nil {
		t.Fatal("a settlement receipt that predates the migration can still be deleted")
	}
	// An ordinary event cannot be updated onto a legacy receipt's key or
	// rowid, which would replace the receipt without any DELETE trigger.
	for _, statement := range []string{
		`UPDATE OR REPLACE task_events SET id = 'legacy-receipt' WHERE id = 'legacy-note'`,
		`UPDATE OR REPLACE task_events SET rowid = (SELECT rowid FROM task_events WHERE id = 'legacy-receipt') WHERE id = 'legacy-note'`,
	} {
		if _, err := s.db.Exec(statement); err == nil {
			t.Fatalf("a legacy receipt can be replaced by updating an ordinary event: %s", statement)
		}
	}
	var receiptPayload string
	if err := s.db.QueryRow(`SELECT payload_json FROM task_events WHERE id = 'legacy-receipt' AND event_type = 'release.reconciled'`).Scan(&receiptPayload); err != nil || receiptPayload != "{}" {
		t.Fatalf("legacy receipt after refused replacement: payload=%q err=%v", receiptPayload, err)
	}
	// Other events remain ordinary, mutable rows, including their key.
	if _, err := s.db.Exec(`UPDATE task_events SET payload_json = '{"x":1}' WHERE id = 'legacy-note'`); err != nil {
		t.Fatalf("non-receipt event became immutable: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE task_events SET id = 'legacy-note-renamed' WHERE id = 'legacy-note'`); err != nil {
		t.Fatalf("non-receipt event key became immutable: %v", err)
	}
	// The legitimate writer path still settles and consumes a nonce.
	if _, _, err := s.EnsureReleaseProgress(ctx, ReleaseProgressRequest{TaskID: "t", AttemptID: "a", VMID: 3000, Generation: "gen", KubeNode: "node"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateReleaseProgress(ctx, "t", "a", ReleaseStepStop, ReleaseStateUnknown, "unknown"); err != nil {
		t.Fatal(err)
	}
	progress, err := s.GetReleaseProgress(ctx, "t", "a")
	if err != nil {
		t.Fatal(err)
	}
	audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "observed", EvidenceRef: "evidence-1"}
	if err := s.ReconcileReleaseObservation(ctx, "t", "a", 3000, "gen", "node", ReleaseStepStop, ReleaseResolutionObserved, "fresh-nonce", progress.UpdatedAt, audit, "stop observed"); err != nil {
		t.Fatalf("legitimate settlement after upgrade: %v", err)
	}
	if _, found, err := s.GetReleaseReconcileAudit(ctx, "t", "a"); err != nil || !found {
		t.Fatalf("settlement receipt after upgrade: found=%v err=%v", found, err)
	}
}

func TestMigration20FailsAtomicallyOnAConflictingObject(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "conflict-19.sqlite")
	raw := buildSchema19Database(t, path)
	if _, err := raw.Exec(insertConfirmation, "kept-nonce"); err != nil {
		t.Fatal(err)
	}
	// The last guard's name is taken, so every earlier statement of the
	// migration has already run when it fails.
	if _, err := raw.Exec(`CREATE TRIGGER te_release_receipt_insert_guard BEFORE INSERT ON release_progress BEGIN SELECT 1; END`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	if _, err := Open(path); err == nil {
		t.Fatal("migration 20 succeeded over a conflicting object")
	}
	check, err := openRawSQLite(t, path)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	var version int
	if err := check.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 19 {
		t.Fatalf("failed migration left version %d, err = %v", version, err)
	}
	names := triggerNames(t, check)
	for _, name := range migration20Triggers[:len(migration20Triggers)-1] {
		if names[name] {
			t.Fatalf("failed migration left trigger %s behind", name)
		}
	}
	for _, column := range []string{"op_id", "op_kind"} {
		var present int
		if err := check.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('execution_handles') WHERE name = ?`, column).Scan(&present); err != nil || present != 0 {
			t.Fatalf("failed migration left column %s behind (count %d, err %v)", column, present, err)
		}
	}
	var guardTable string
	if err := check.QueryRow(`SELECT tbl_name FROM sqlite_master WHERE type='trigger' AND name='te_release_receipt_insert_guard'`).Scan(&guardTable); err != nil || guardTable != "release_progress" {
		t.Fatalf("the pre-existing object was altered: table=%q err=%v", guardTable, err)
	}
	var kept int
	if err := check.QueryRow(`SELECT COUNT(*) FROM release_recovery_confirmations WHERE nonce = 'kept-nonce'`).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("failed migration changed the ledger: rows = %d, err = %v", kept, err)
	}
}

func TestMigration20RefusesRawMutationOfConsumedRecoveryRows(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		statement string
	}{
		{"confirmation_update", `UPDATE release_recovery_confirmations SET operator = 'other' WHERE nonce = 'nonce'`},
		{"confirmation_delete", `DELETE FROM release_recovery_confirmations WHERE nonce = 'nonce'`},
		{"confirmation_replace_by_nonce", `INSERT OR REPLACE INTO release_recovery_confirmations(task_id, attempt_id, step, nonce, operator, confirmation, evidence_ref, resolution, consumed_at) VALUES ('t', 'a', 'STOP', 'nonce', 'other', 'c', 'e', 'effect_observed', '2026-10-11T00:00:00Z')`},
		{"confirmation_replace_by_rowid", `INSERT OR REPLACE INTO release_recovery_confirmations(rowid, task_id, attempt_id, step, nonce, operator, confirmation, evidence_ref, resolution, consumed_at) SELECT rowid, task_id, attempt_id, step, 'other-nonce', operator, confirmation, evidence_ref, resolution, consumed_at FROM release_recovery_confirmations WHERE nonce = 'nonce'`},
		{"confirmation_upsert", `INSERT INTO release_recovery_confirmations(task_id, attempt_id, step, nonce, operator, confirmation, evidence_ref, resolution, consumed_at) VALUES ('t', 'a', 'STOP', 'nonce', 'other', 'c', 'e', 'effect_observed', '2026-10-11T00:00:00Z') ON CONFLICT(nonce) DO UPDATE SET operator = 'other'`},
		{"confirmation_ignore", `INSERT OR IGNORE INTO release_recovery_confirmations(task_id, attempt_id, step, nonce, operator, confirmation, evidence_ref, resolution, consumed_at) VALUES ('t', 'a', 'STOP', 'nonce', 'other', 'c', 'e', 'effect_observed', '2026-10-11T00:00:00Z')`},
		{"receipt_update", `UPDATE task_events SET payload_json = '{"forged":true}' WHERE id = 'receipt'`},
		{"receipt_retype", `UPDATE task_events SET event_type = 'task.note' WHERE id = 'receipt'`},
		{"receipt_delete", `DELETE FROM task_events WHERE id = 'receipt'`},
		{"receipt_replace_by_id", `INSERT OR REPLACE INTO task_events(id, task_id, attempt_id, event_type, payload_json, created_at) VALUES ('receipt', 't', 'a', 'release.reconciled', '{"forged":true}', '2026-10-11T00:00:00Z')`},
		{"receipt_replace_by_rowid", `INSERT OR REPLACE INTO task_events(rowid, id, task_id, attempt_id, event_type, payload_json, created_at) SELECT rowid, 'other-id', task_id, attempt_id, event_type, '{"forged":true}', created_at FROM task_events WHERE id = 'receipt'`},
		{"receipt_upsert", `INSERT INTO task_events(id, task_id, attempt_id, event_type, payload_json, created_at) VALUES ('receipt', 't', 'a', 'release.reconciled', '{"forged":true}', '2026-10-11T00:00:00Z') ON CONFLICT(id) DO UPDATE SET payload_json = '{"forged":true}'`},
		{"receipt_replaced_by_updating_an_ordinary_id", `UPDATE OR REPLACE task_events SET id = 'receipt' WHERE id = 'ordinary'`},
		{"receipt_replaced_by_updating_an_ordinary_rowid", `UPDATE OR REPLACE task_events SET rowid = (SELECT rowid FROM task_events WHERE id = 'receipt') WHERE id = 'ordinary'`},
		{"receipt_overwritten_by_updating_an_ordinary_id", `UPDATE task_events SET id = 'receipt' WHERE id = 'ordinary'`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			if _, err := s.db.Exec(insertConfirmation, "nonce"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(insertReceipt, "receipt"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(insertOtherEvent, "ordinary"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(tc.statement); err == nil {
				t.Fatalf("raw statement was accepted: %s", tc.statement)
			}
			var operator, payload, eventType string
			if err := s.db.QueryRow(`SELECT operator FROM release_recovery_confirmations WHERE nonce = 'nonce'`).Scan(&operator); err != nil || operator != "op" {
				t.Fatalf("consumed confirmation after refused write: operator=%q err=%v", operator, err)
			}
			if err := s.db.QueryRow(`SELECT payload_json, event_type FROM task_events WHERE id = 'receipt'`).Scan(&payload, &eventType); err != nil || payload != "{}" || eventType != "release.reconciled" {
				t.Fatalf("receipt after refused write: payload=%q type=%q err=%v", payload, eventType, err)
			}
			var rows int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM release_recovery_confirmations`).Scan(&rows); err != nil || rows != 1 {
				t.Fatalf("ledger rows after refused write = %d, err = %v", rows, err)
			}
			var receipts int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM task_events WHERE event_type = 'release.reconciled'`).Scan(&receipts); err != nil || receipts != 1 {
				t.Fatalf("settlement receipts after refused write = %d, err = %v", receipts, err)
			}
		})
	}
}

func TestMigration20AllowsOrdinaryAppendsAndKeepsNonceSingleUse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestStore(t)
	for _, statement := range []struct{ query, arg string }{{insertConfirmation, "n-1"}, {insertConfirmation, "n-2"}, {insertReceipt, "r-1"}, {insertReceipt, "r-2"}, {insertOtherEvent, "e-1"}} {
		if _, err := s.db.Exec(statement.query, statement.arg); err != nil {
			t.Fatalf("ordinary append refused: %v", err)
		}
	}
	// A raw delete of a consumed nonce is refused, so the nonce cannot settle a
	// second UNKNOWN occurrence.
	if _, _, err := s.EnsureReleaseProgress(ctx, ReleaseProgressRequest{TaskID: "t2", AttemptID: "a2", VMID: 3000, Generation: "gen", KubeNode: "node"}); err != nil {
		t.Fatal(err)
	}
	audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "observed", EvidenceRef: "evidence-1"}
	for occurrence := 0; occurrence < 2; occurrence++ {
		if err := s.UpdateReleaseProgress(ctx, "t2", "a2", ReleaseStepVerifyStopped, ReleaseStateUnknown, "unknown"); err != nil {
			t.Fatal(err)
		}
		progress, err := s.GetReleaseProgress(ctx, "t2", "a2")
		if err != nil {
			t.Fatal(err)
		}
		err = s.ReconcileReleaseObservation(ctx, "t2", "a2", 3000, "gen", "node", ReleaseStepVerifyStopped, ReleaseResolutionAbsent, "single-use", progress.UpdatedAt, audit, "absent")
		if occurrence == 0 {
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`DELETE FROM release_recovery_confirmations WHERE nonce = 'single-use'`); err == nil {
				t.Fatal("consumed nonce could be deleted")
			}
			continue
		}
		if err == nil {
			t.Fatal("a consumed nonce settled a second UNKNOWN occurrence")
		}
	}
	if !strings.Contains(strings.Join(sortedKeys(triggerNames(t, s.db)), ","), "rrc_insert_guard") {
		t.Fatal("guards are not installed")
	}
}

func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	return keys
}

// A handle that was UNKNOWN before the upgrade has no operation identity and
// therefore no evidence of whether a cancellation or a delivery was lost. It
// must stay unresolved: no writer of the conditional API reopens it.
func TestMigration20LegacyUnknownHandlesStayUnresolved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy-unknown-19.sqlite")
	raw := buildSchema19Database(t, path)
	for number, row := range []struct{ attempt, external string }{{"attempt-lost-cancel", "job-lost-cancel"}, {"attempt-lost-delivery", "job-lost-delivery"}} {
		if _, err := raw.Exec(`INSERT INTO task_attempts(id, task_id, attempt_number, model_profile, state, created_at) VALUES (?, 'task-legacy', ?, 'worker', 'RUNNING', '2026-10-09T00:00:00Z')`, row.attempt, number+1); err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Exec(`INSERT INTO execution_handles(id, attempt_id, executor, external_id, state) VALUES (?, ?, 'k3s', ?, 'UNKNOWN')`, "handle-"+row.attempt, row.attempt, row.external); err != nil {
			t.Fatal(err)
		}
	}
	_ = raw.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatalf("upgrade to 20: %v", err)
	}
	defer s.Close()
	for _, external := range []string{"job-lost-cancel", "job-lost-delivery"} {
		handle, err := s.GetExecutionHandleByExternalID(ctx, external)
		if err != nil {
			t.Fatal(err)
		}
		if handle.State != ExecutionHandleUnknown || handle.OperationID != "" || handle.OperationKind != "" || !handle.Unresolved() {
			t.Fatalf("upgraded handle %s = %+v, want the UNKNOWN state kept, no operation, unresolved", external, handle)
		}
		if _, err := s.BeginExecutionOperation(ctx, external, ExecutionOperationCancel, ExecutionHandleUnknown); err == nil {
			t.Fatalf("an operation was acquired on the legacy UNKNOWN handle %s", external)
		}
		if err := s.UpdateExecutionHandleStateIf(ctx, external, ExecutionHandleUnknown, "RUNNING"); !errors.Is(err, ErrExecutionHandleConflict) {
			t.Fatalf("reopening the legacy UNKNOWN handle %s = %v, want ErrExecutionHandleConflict", external, err)
		}
		if err := s.ResolveExecutionOperation(ctx, handle.AttemptID, "", external, "RUNNING"); err == nil {
			t.Fatalf("resolved the legacy UNKNOWN handle %s without an operation identity", external)
		}
		if err := s.UpdateExecutionHandleStateIf(ctx, external, "RUNNING", ExecutionHandleUnknown); !errors.Is(err, ErrExecutionHandleConflict) {
			t.Fatalf("writing a bare UNKNOWN = %v, want ErrExecutionHandleConflict", err)
		}
	}
}
