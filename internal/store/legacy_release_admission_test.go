package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

// A schema-19 release that reached a mutating step never held the execution
// admission that migration 20 introduced. Its unresolved step (here DRAIN, an
// earlier Job deletion of unknown outcome) must still fence every fresh
// executor operation after the upgrade, whether the attempt's handle is
// resolved or missing. Nothing is guessed or rewritten: the legacy rows stay
// exactly as they were. Synthetic data only.
func TestUnfinishedLegacyReleaseFencesExecutorAdmissionAfterUpgrade(t *testing.T) {
	t.Parallel()
	type legacyCase struct {
		name, step, state string
		handle            bool
		fenced            bool
	}
	cases := []legacyCase{
		{name: "drain_unknown_resolved_handle", step: ReleaseStepDrain, state: ReleaseStateUnknown, handle: true, fenced: true},
		{name: "drain_running_resolved_handle", step: ReleaseStepDrain, state: ReleaseStateRunning, handle: true, fenced: true},
		{name: "cordon_completed_resolved_handle", step: ReleaseStepCordon, state: ReleaseStateCompleted, handle: true, fenced: true},
		{name: "drain_unknown_missing_handle", step: ReleaseStepDrain, state: ReleaseStateUnknown, handle: false, fenced: true},
		{name: "stop_unknown_missing_handle", step: ReleaseStepStop, state: ReleaseStateUnknown, handle: false, fenced: true},
		// Control: a progress row that never left NONE recorded no submitted
		// step, so it does not fence executor admission.
		{name: "none_pending_resolved_handle", step: ReleaseStepNone, state: ReleaseStatePending, handle: true, fenced: false},
		{name: "none_pending_missing_handle", step: ReleaseStepNone, state: ReleaseStatePending, handle: false, fenced: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "legacy19.sqlite")
			raw := buildSchema19Database(t, path)
			if _, err := raw.Exec(`INSERT INTO task_attempts(id,task_id,attempt_number,model_profile,state,created_at) VALUES ('legacy-attempt','legacy-task',1,'worker','RUNNING','2026-10-09T00:00:00Z')`); err != nil {
				t.Fatal(err)
			}
			if tc.handle {
				if _, err := raw.Exec(`INSERT INTO execution_handles(id,attempt_id,executor,external_id,state) VALUES ('legacy-handle','legacy-attempt','k3s','legacy-job','RUNNING')`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := raw.Exec(`INSERT INTO release_progress(id,task_id,attempt_id,vmid,generation,kube_node,step,state,error_summary,updated_at) VALUES ('legacy-release','legacy-task','legacy-attempt',3001,'legacy-generation','legacy-node',?,?,'',?)`, tc.step, tc.state, "2026-10-09T00:00:01Z"); err != nil {
				t.Fatal(err)
			}
			queries := []string{`SELECT id,attempt_id,executor,external_id,state FROM execution_handles ORDER BY id`, `SELECT * FROM release_progress ORDER BY id`}
			before := make([]string, len(queries))
			for i, q := range queries {
				before[i] = revivalRows(t, raw, q)
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			db, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if tc.handle {
				for _, kind := range []string{ExecutionOperationCancel, ExecutionOperationMessage} {
					op, err := db.BeginExecutionOperation(ctx, "legacy-job", kind, "RUNNING")
					if tc.fenced {
						if !errors.Is(err, ErrExecutionOperationInFlight) || op != "" {
							t.Fatalf("%s admitted under unfinished legacy release %s/%s: op=%q err=%v", kind, tc.step, tc.state, op, err)
						}
						continue
					}
					if err != nil || op == "" {
						t.Fatalf("%s refused without a submitted release step: err=%v", kind, err)
					}
					if err := db.ResolveExecutionOperation(ctx, "legacy-attempt", op, "legacy-job", "RUNNING"); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				handle, created, err := db.BeginExecutionCreate(ctx, "legacy-task", "legacy-attempt", "k3s", "new-job")
				if tc.fenced {
					if !errors.Is(err, ErrExecutionOperationInFlight) || created {
						t.Fatalf("CREATE admitted under unfinished legacy release %s/%s: created=%v handle=%+v err=%v", tc.step, tc.state, created, handle, err)
					}
				} else if err != nil || !created {
					t.Fatalf("CREATE refused without a submitted release step: created=%v err=%v", created, err)
				}
			}
			if !tc.fenced {
				return
			}
			for i, q := range queries {
				if got := revivalRows(t, db.db, q); got != before[i] {
					t.Fatalf("refused admission changed legacy table %d: before=%s after=%s", i, before[i], got)
				}
			}
		})
	}
}

// The schema makes only (executor, external_id) unique. A handle write that
// names an external identity carried by more than one handle must change
// none of them. Synthetic data only.
func TestHandleWritesByAmbiguousExternalIDChangeNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "ambiguous.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i, executor := range []string{"k3s", "other"} {
		attempt := []string{"attempt-a", "attempt-b"}[i]
		if _, err := db.db.Exec(`INSERT INTO task_attempts(id,task_id,attempt_number,model_profile,state,created_at) VALUES (?, 'shared-task', ?, 'worker', 'RUNNING', '2026-10-09T00:00:00Z')`, attempt, i+1); err != nil {
			t.Fatal(err)
		}
		if _, err := db.db.Exec(`INSERT INTO execution_handles(id,attempt_id,executor,external_id,state,op_id,op_kind) VALUES (?,?,?,'shared-job','RUNNING','','')`, "handle-"+attempt, attempt, executor); err != nil {
			t.Fatal(err)
		}
	}
	query := `SELECT id,attempt_id,executor,external_id,state,op_id,op_kind FROM execution_handles ORDER BY id`
	before := revivalRows(t, db.db, query)
	if op, err := db.BeginExecutionOperation(ctx, "shared-job", ExecutionOperationCancel, "RUNNING"); err == nil || op != "" {
		t.Fatalf("ambiguous external identity admitted an operation: op=%q err=%v", op, err)
	}
	if err := db.UpdateExecutionHandleStateIf(ctx, "shared-job", "RUNNING", "SUCCEEDED"); err == nil {
		t.Fatal("ambiguous external identity accepted an observation write")
	}
	if after := revivalRows(t, db.db, query); after != before {
		t.Fatalf("ambiguous handle write changed rows: before=%s after=%s", before, after)
	}
}

// When the handle a caller loaded is fenced but another executor's handle
// with the same external ID would qualify, nothing may be admitted on that
// other attempt: ambiguity is rejected before any write. A unique external ID
// is still admitted (control). Synthetic data only.
func TestFencedHandleCannotLendItsExternalIDToAnotherAttempt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "fenced.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows := []struct{ attempt, executor, external, state, op, kind string }{
		{"attempt-a", "k3s", "shared-job", "UNKNOWN", "operation-a", ExecutionOperationMessage},
		{"attempt-b", "other", "shared-job", "RUNNING", "", ""},
		{"attempt-c", "k3s", "unique-job", "RUNNING", "", ""},
	}
	for i, row := range rows {
		if _, err := db.db.Exec(`INSERT INTO task_attempts(id,task_id,attempt_number,model_profile,state,created_at) VALUES (?, 'shared-task', ?, 'worker', 'RUNNING', '2026-10-09T00:00:00Z')`, row.attempt, i+1); err != nil {
			t.Fatal(err)
		}
		if _, err := db.db.Exec(`INSERT INTO execution_handles(id,attempt_id,executor,external_id,state,op_id,op_kind) VALUES (?,?,?,?,?,?,?)`, "handle-"+row.attempt, row.attempt, row.executor, row.external, row.state, row.op, row.kind); err != nil {
			t.Fatal(err)
		}
	}
	query := `SELECT id,attempt_id,executor,external_id,state,op_id,op_kind FROM execution_handles WHERE external_id='shared-job' ORDER BY id`
	before := revivalRows(t, db.db, query)
	if op, err := db.BeginExecutionOperation(ctx, "shared-job", ExecutionOperationCancel, "RUNNING"); err == nil || op != "" {
		t.Fatalf("operation admitted on another attempt's handle: op=%q err=%v", op, err)
	}
	if err := db.UpdateExecutionHandleStateIf(ctx, "shared-job", "RUNNING", "SUCCEEDED"); err == nil {
		t.Fatal("observation written to another attempt's handle")
	}
	if after := revivalRows(t, db.db, query); after != before {
		t.Fatalf("ambiguous write changed rows: before=%s after=%s", before, after)
	}
	op, err := db.BeginExecutionOperation(ctx, "unique-job", ExecutionOperationCancel, "RUNNING")
	if err != nil || op == "" {
		t.Fatalf("unique handle refused: op=%q err=%v", op, err)
	}
	if err := db.ResolveExecutionOperation(ctx, "attempt-c", op, "unique-job", "RUNNING"); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateExecutionHandleStateIf(ctx, "unique-job", "RUNNING", "SUCCEEDED"); err != nil {
		t.Fatalf("unique handle observation refused: %v", err)
	}
}
