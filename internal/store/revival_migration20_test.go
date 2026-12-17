package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
)

func revivalRows(t *testing.T, db *sql.DB, query string) string {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var all [][]any
	for rows.Next() {
		values := make([]any, len(cols))
		dest := make([]any, len(cols))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		all = append(all, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// Synthetic shape/counts only: this never opens a deployment database. Upgrade
// must preserve every identity, occurrence and already consumed nonce and must
// not infer what operation the old UNKNOWN rows represented.
func TestRevivalMigration23PreservesTenFiveThreeLegacyUnknownRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy19.sqlite")
	raw := buildSchema19Database(t, path)
	for i := 0; i < 10; i++ {
		attempt := fmt.Sprintf("legacy-attempt-%d", i)
		if _, err := raw.Exec(`INSERT INTO task_attempts(id,task_id,attempt_number,model_profile,state,created_at) VALUES (?, 'legacy-task', ?, 'worker', 'RUNNING', '2026-10-09T00:00:00Z')`, attempt, i+1); err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Exec(`INSERT INTO execution_handles(id,attempt_id,executor,external_id,state) VALUES (?,?,'k3s',?,'UNKNOWN')`, fmt.Sprintf("legacy-handle-%d", i), attempt, fmt.Sprintf("legacy-job-%d", i)); err != nil {
			t.Fatal(err)
		}
		if i < 5 {
			if _, err := raw.Exec(`INSERT INTO capacity_nodes(id,vmid,generation,task_id,attempt_id,state,created_at,priority) VALUES (?,?,?,'legacy-task',?,'UNKNOWN','2026-10-09T00:00:00Z',1)`, fmt.Sprintf("legacy-claim-%d", i), 3000+i, fmt.Sprintf("legacy-generation-%d", i), attempt); err != nil {
				t.Fatal(err)
			}
		}
		if i < 3 {
			if _, err := raw.Exec(`INSERT INTO release_progress(id,task_id,attempt_id,vmid,generation,kube_node,step,state,error_summary,updated_at) VALUES (?,'legacy-task',?,?,?,?, 'STOP','UNKNOWN','lost prior reply',?)`, fmt.Sprintf("legacy-release-%d", i), attempt, 3000+i, fmt.Sprintf("legacy-generation-%d", i), fmt.Sprintf("legacy-node-%d", i), fmt.Sprintf("2026-10-09T00:00:0%dZ", i)); err != nil {
				t.Fatal(err)
			}
			if _, err := raw.Exec(`INSERT INTO release_recovery_confirmations(task_id,attempt_id,step,nonce,operator,confirmation,evidence_ref,resolution,consumed_at) VALUES ('legacy-task',?,'STOP',?,'operator','observed','synthetic-evidence','effect_observed','2026-10-08T00:00:00Z')`, attempt, fmt.Sprintf("consumed-nonce-%d", i)); err != nil {
				t.Fatal(err)
			}
		}
	}
	queries := []string{`SELECT id,attempt_id,executor,external_id,state FROM execution_handles ORDER BY id`, `SELECT id,vmid,generation,task_id,attempt_id,state,created_at,priority FROM capacity_nodes ORDER BY id`, `SELECT * FROM release_progress ORDER BY id`, `SELECT * FROM release_recovery_confirmations ORDER BY nonce`}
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
	var latest int
	if err := db.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&latest); err != nil || latest != schemaMigrations[len(schemaMigrations)-1].Version {
		t.Fatalf("migration boundary latest=%d err=%v", latest, err)
	}
	var reserved int
	if err := db.db.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version=21`).Scan(&reserved); err != nil || reserved != 0 {
		t.Fatal("reserved migration21 applied", err)
	}
	for i := 0; i < 10; i++ {
		attempt := fmt.Sprintf("legacy-attempt-%d", i)
		external := fmt.Sprintf("legacy-job-%d", i)
		h, err := db.GetExecutionHandle(ctx, attempt)
		if err != nil {
			t.Fatal(err)
		}
		if h.OperationID != "" || h.OperationKind != "" || !h.Unresolved() {
			t.Fatal("migration guessed a legacy operation")
		}
		if _, created, err := db.BeginExecutionCreate(ctx, "legacy-task", attempt, "k3s", external); err != nil || created {
			t.Fatalf("legacy create admission: created=%v err=%v", created, err)
		}
		if _, err := db.BeginExecutionOperation(ctx, external, ExecutionOperationCancel, h.State); err == nil {
			t.Fatal("cancel acquired legacy UNKNOWN")
		}
		if _, err := db.BeginExecutionRelease(ctx, "legacy-task", attempt); err == nil {
			t.Fatal("release acquired legacy UNKNOWN")
		}
		if err := db.ResolveExecutionOperation(ctx, attempt, "", external, "RUNNING"); err == nil {
			t.Fatal("legacy UNKNOWN settled without operation identity")
		}
		if i < 3 {
			p, err := db.GetReleaseProgress(ctx, "legacy-task", attempt)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.AdvanceReleaseProgress(ctx, "legacy-task", attempt, p.Occurrence(), ReleaseStepDone, ReleaseStateCompleted, ""); err == nil {
				t.Fatal("old UNKNOWN release was skipped")
			}
			if _, err := db.db.Exec(`UPDATE release_recovery_confirmations SET evidence_ref='changed' WHERE nonce=?`, fmt.Sprintf("consumed-nonce-%d", i)); err == nil {
				t.Fatal("consumed nonce became mutable")
			}
		}
	}
	for i, q := range queries {
		if got := revivalRows(t, db.db, q); got != before[i] {
			t.Fatalf("migration or refused operation changed legacy table %d", i)
		}
	}
}
