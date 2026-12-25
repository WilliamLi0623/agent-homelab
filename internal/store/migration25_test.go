package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// preHardeningMigration23Statements is migration 23 exactly as released before
// commit 52a2847 edited it in place (git show ac54a8a:internal/store/migration23.go,
// identical to the revival build 08b2030). A database that recorded version 23
// from this text never received the hardened guards, because the migrator
// skips recorded versions. Do not edit: it is the reconstructed legacy shape.
var preHardeningMigration23Statements = []string{
	`CREATE TABLE execution_maintenance (
 id TEXT PRIMARY KEY,task_id TEXT NOT NULL,attempt_id TEXT NOT NULL DEFAULT '',request_key TEXT NOT NULL,
 outcome TEXT NOT NULL,state TEXT NOT NULL,cleanup_state TEXT NOT NULL DEFAULT 'PENDING',
 previous_revision INTEGER NOT NULL DEFAULT 0,revision INTEGER NOT NULL DEFAULT 0,
 binding_json TEXT NOT NULL DEFAULT '',original_op_id TEXT NOT NULL DEFAULT '',original_op_kind TEXT NOT NULL DEFAULT '',
 stop_request_json TEXT NOT NULL DEFAULT '',stop_receipt_json TEXT NOT NULL DEFAULT '',absence_binding_json TEXT NOT NULL DEFAULT '',terminal_recorded INTEGER NOT NULL DEFAULT 0,
 UNIQUE(task_id,request_key),UNIQUE(task_id,attempt_id))`,
	`CREATE TABLE execution_capacity_admissions (task_id TEXT NOT NULL,attempt_id TEXT PRIMARY KEY,phase TEXT NOT NULL)`,
	`INSERT INTO execution_capacity_admissions(task_id,attempt_id,phase) SELECT task_id,attempt_id,'LEGACY' FROM capacity_nodes WHERE task_id IS NOT NULL AND attempt_id IS NOT NULL`,
	`CREATE TRIGGER execution_maintenance_identity BEFORE UPDATE ON execution_maintenance WHEN
 NEW.id IS NOT OLD.id OR NEW.task_id IS NOT OLD.task_id OR NEW.attempt_id IS NOT OLD.attempt_id OR NEW.request_key IS NOT OLD.request_key OR NEW.outcome IS NOT OLD.outcome
 OR NEW.previous_revision IS NOT OLD.previous_revision OR NEW.revision IS NOT OLD.revision
 OR NEW.original_op_id IS NOT OLD.original_op_id OR NEW.original_op_kind IS NOT OLD.original_op_kind
 OR (OLD.stop_request_json!='' AND NEW.stop_request_json IS NOT OLD.stop_request_json)
 OR (OLD.stop_receipt_json!='' AND NEW.stop_receipt_json IS NOT OLD.stop_receipt_json)
 OR (OLD.absence_binding_json!='' AND NEW.absence_binding_json IS NOT OLD.absence_binding_json)
 OR (OLD.terminal_recorded=1 AND NEW.terminal_recorded!=1)
 OR (OLD.cleanup_state='DONE' AND NEW.cleanup_state!='DONE')
 BEGIN SELECT RAISE(ABORT,'maintenance identity and evidence are immutable'); END`,
	`CREATE TRIGGER execution_maintenance_no_delete BEFORE DELETE ON execution_maintenance BEGIN SELECT RAISE(ABORT,'maintenance receipt retained'); END`,
	`CREATE TRIGGER execution_maintenance_no_replace BEFORE INSERT ON execution_maintenance WHEN EXISTS(SELECT 1 FROM execution_maintenance WHERE id=NEW.id OR (task_id=NEW.task_id AND (request_key=NEW.request_key OR attempt_id=NEW.attempt_id)) OR rowid=NEW.rowid) BEGIN SELECT RAISE(ABORT,'maintenance receipt cannot be replaced'); END`,
}

// preHardeningMigration23Digest pins the reconstruction above to the released
// legacy text, so the fixture cannot drift towards the hardened shape.
const preHardeningMigration23Digest = "ce03d77459d06c129a58e65fa4ce82d8fa577873b2f62a74f3348c4d21736a52"

// releasedMigrationDigests pins the SQL text of every released migration.
// Store.migrate skips a version that a database already recorded, so editing a
// released migration never reaches a deployed database (migration 23 was edited
// in place by 52a2847 and the live database kept the weaker guards). Never
// change a pinned value: restore the released text and add a new migration.
var releasedMigrationDigests = map[int]string{
	1:  "eba83b4c51fd705986be473d862d1f2f1659a686b3584565024e8406f8d59272",
	2:  "4d2ea0fb910ad68a64ab05f2e77a8422013c3cdb73b8c6783bad50a867eea820",
	3:  "1c5b5954f02cd495a7f74906d0d6d2a54bd1ce5d94bed503c173f90ae2a8a0f2",
	4:  "32b6eab4ad5b7582b7fb2263401d373921af72f7298679e5b5a0aba0f971510e",
	5:  "d3d8d3a2cba50e0e146633109bf8d88a261683a467a7313f5447901a99250983",
	6:  "26fa61cdca0c41e5f885fca5961f642bec2c0c3f6130dd961abdcea8c76bf1fd",
	7:  "2bb69dbc9510c54f5730569e73748ba1bab768cb038cdb7256ae3aff43a2280e",
	8:  "07ad7f4687f30a88218332bf58c5d87b20efff38cde4d5e7d2c12d665c8283e7",
	9:  "01ca2e5fac7cc818927aa31c209a62be3ff1e67877282653b77fe29b66dce7b4",
	10: "fea62884f823b99393a969b1da37a9c13197b00267eadcfd5f49496cd1202b85",
	11: "5cf8a3af586cee0d5c318c50acf5db4f04cecb185f5f63fe14c3aad95c28510a",
	12: "256885bc818335a999bd29e7a5c7d3134f9ed2d0600d227e6082ce917f0bbf1d",
	13: "79f455be74285cdc2547d0f0d96ab29631b7c88940fc751e9ee56d299618b2ab",
	14: "a57d7cc535f24b373861745d8b1cc3aafbc4d6ecd96ef97d89f40453845febef",
	15: "5c4d26bdea8db650e62a818854a8b0e9d1628f95774bbf83b2c372c83cb66447",
	16: "d311cadc12528e1760cd57395a179549bf426059f4829a2dc2c1649fa0a41152",
	17: "b95290c7deeac327d2424a651bdd099565f7d7943bac43c3948b401d1c7b364f",
	18: "b6cf43be8bcc3d647c37f1aa2abad1d4e6ed4f4717dfd34fa4de958a8dd02c2a",
	19: "7e956b9727be4890bea1e9a4c2b773aad8e81d9b4aab50b7d35a9922c118bce3",
	20: "6a08cb9631e4072ff8de8819d79fb578dcd14c78342366c9f223c249c2bcb69c",
	22: "1e4d6cf1c3d69119a9dfe9506e961f8e04fcf61d387915199a4e17cbe7879754",
	// Migration 23 as hardened in place by 52a2847 (the pre-hardening text is
	// preHardeningMigration23Digest); migration 25 carries the difference.
	23:                 "0e1ce5a0f889ec1704e2aa2468bb6b8e050fd2a8b958d37a6bc09b82449d2938",
	24:                 "fbde1a080dda91c587b8653f63b2995b4ea2e245e3d77a318392d5ea14168ba3",
	migration25Version: "c3d0a509c148fb7854e83655ac0b562d500f196e34c983a716688d52458d5231",
	migration26Version: "1718a2c898bdbc478b44459691b46b760c725e1f141ff1039cbe8bb181867852",
	migration27Version: "21cb275dc698a6bb1f0ad3551bdb129fd4a4bee4121575f00f0e4f5a4e2e59ec",
	migration28Version: "c970b289e1c8361a7ab34bd17970c2625fd0282b346177e5d7cd2a69b733b0bd",
}

func migrationTextDigest(statements []string) string {
	h := sha256.New()
	for _, statement := range statements {
		h.Write([]byte(statement))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func TestReleasedMigrationTextIsPinned(t *testing.T) {
	seen := map[int]bool{}
	previous := 0
	for _, migration := range schemaMigrations {
		if migration.Version <= previous {
			t.Fatalf("migration %d follows %d: versions must strictly increase", migration.Version, previous)
		}
		previous = migration.Version
		seen[migration.Version] = true
		got := migrationTextDigest(migration.Statements)
		want, ok := releasedMigrationDigests[migration.Version]
		if !ok {
			t.Errorf("migration %d has no pinned text digest; pin it as %q in releasedMigrationDigests", migration.Version, got)
			continue
		}
		if got != want {
			t.Errorf("released migration %d text changed (digest %s, pinned %s): a database that already recorded version %d never runs it again, so the edit would silently not reach deployed databases. Restore the released text and add a new migration instead.", migration.Version, got, want, migration.Version)
		}
	}
	for version := range releasedMigrationDigests {
		if !seen[version] {
			t.Errorf("pinned migration %d is missing from schemaMigrations: released migrations are never removed or renumbered", version)
		}
	}
	if got := migrationTextDigest(preHardeningMigration23Statements); got != preHardeningMigration23Digest {
		t.Errorf("pre-hardening migration 23 reconstruction changed: digest %s, want %s", got, preHardeningMigration23Digest)
	}
}

// buildLegacyMigrationDatabase applies the real migrations up to and including
// through, with the pre-hardening migration 23 text, as a Controller built
// before 52a2847 left its database (the live shape: versions 1-20, 22, 23).
// seed runs after migration 22, before migration 23 copies capacity claims.
func buildLegacyMigrationDatabase(t *testing.T, path string, through int, seed func(*sql.DB)) *sql.DB {
	t.Helper()
	db, err := openRawSQLite(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	seeded := false
	for _, migration := range schemaMigrations {
		if migration.Version > through {
			break
		}
		if migration.Version == 23 && seed != nil {
			seed(db)
			seeded = true
		}
		statements := migration.Statements
		if migration.Version == 23 {
			statements = preHardeningMigration23Statements
		}
		for _, statement := range statements {
			if _, err := db.Exec(statement); err != nil {
				t.Fatalf("apply migration %d: %v", migration.Version, err)
			}
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version) VALUES (?)`, migration.Version); err != nil {
			t.Fatal(err)
		}
	}
	if seed != nil && !seeded {
		seed(db)
	}
	return db
}

const (
	legacyBindingProved  = `{"task_id":"legacy-task-1","attempt_id":"legacy-attempt-1","spec_sha256":"spec-1","key_id":"key-1","job_uid":"job-1","pod_uid":"pod-1"}`
	legacyBindingPending = `{"task_id":"legacy-task-2","attempt_id":"legacy-attempt-2","spec_sha256":"spec-2","key_id":"key-2","job_uid":"","pod_uid":""}`
)

func seedLegacyExecutionRows(t *testing.T) func(*sql.DB) {
	return func(db *sql.DB) {
		t.Helper()
		for _, statement := range []string{
			`INSERT INTO tasks(id,repository_id,base_ref,objective,execution_class,state,created_at) VALUES('legacy-task-1','example.invalid/repo','main','legacy','dedicated-lxc','CANCELLED','2026-11-10T00:00:00Z')`,
			`INSERT INTO tasks(id,repository_id,base_ref,objective,execution_class,state,created_at) VALUES('legacy-task-2','example.invalid/repo','main','legacy','dedicated-lxc','RUNNING','2026-11-10T00:00:00Z')`,
			`INSERT INTO tasks(id,repository_id,base_ref,objective,execution_class,state,created_at) VALUES('legacy-task-3','example.invalid/repo','main','legacy','dedicated-lxc','CANCELLED','2026-11-10T00:00:00Z')`,
			`INSERT INTO task_attempts(id,task_id,attempt_number,model_profile,state,created_at) VALUES('legacy-attempt-1','legacy-task-1',1,'worker','CANCELLED','2026-11-10T00:00:00Z')`,
			`INSERT INTO task_attempts(id,task_id,attempt_number,model_profile,state,created_at) VALUES('legacy-attempt-2','legacy-task-2',1,'worker','RUNNING','2026-11-10T00:00:00Z')`,
			`INSERT INTO task_attempts(id,task_id,attempt_number,model_profile,state,created_at) VALUES('legacy-attempt-3','legacy-task-3',1,'worker','CANCELLED','2026-11-10T00:00:00Z')`,
			`INSERT INTO capacity_nodes(id,vmid,generation,task_id,attempt_id,priority,state,created_at) VALUES('legacy-claim-2',3002,'gen-2','legacy-task-2','legacy-attempt-2',1,'CLAIMED','2026-11-10T00:00:00Z')`,
			`INSERT INTO capacity_nodes(id,vmid,generation,task_id,attempt_id,priority,state,created_at) VALUES('legacy-claim-3',3003,'gen-3','legacy-task-3','legacy-attempt-3',1,'CLAIMED','2026-11-10T00:00:00Z')`,
		} {
			if _, err := db.Exec(statement); err != nil {
				t.Fatalf("seed legacy row: %v", err)
			}
		}
	}
}

func insertLegacyMaintenanceRows(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO execution_maintenance(id,task_id,attempt_id,request_key,outcome,state,cleanup_state,previous_revision,revision,binding_json,original_op_id,original_op_kind,stop_request_json,stop_receipt_json,absence_binding_json,terminal_recorded)
 VALUES('legacy-m1','legacy-task-1','legacy-attempt-1','key-1','CANCELLED','SETTLED','DONE',1,2,?,'op-1','turn','{"operation_id":"legacy-m1"}','{"state":"QUIESCENT"}','',1)`, legacyBindingProved); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO execution_maintenance(id,task_id,attempt_id,request_key,outcome,state,cleanup_state,binding_json)
 VALUES('legacy-m2','legacy-task-2','legacy-attempt-2','key-2','CANCELLED','REQUESTED','PENDING',?)`, legacyBindingPending); err != nil {
		t.Fatal(err)
	}
}

// buildLiveShapeDatabase is the live Controller shape: migration 23 recorded
// from the pre-hardening text, with legacy tasks, claims, admissions and
// maintenance receipts.
func buildLiveShapeDatabase(t *testing.T, path string) *sql.DB {
	t.Helper()
	db := buildLegacyMigrationDatabase(t, path, 23, seedLegacyExecutionRows(t))
	insertLegacyMaintenanceRows(t, db)
	return db
}

const legacyRowsQuery = `SELECT 'm',rowid,* FROM execution_maintenance ORDER BY rowid`

var legacyEvidenceQueries = []string{
	legacyRowsQuery,
	`SELECT 'a',rowid,* FROM execution_capacity_admissions ORDER BY rowid`,
	`SELECT 't',rowid,* FROM tasks ORDER BY rowid`,
	`SELECT 'ta',rowid,* FROM task_attempts ORDER BY rowid`,
	`SELECT 'c',rowid,* FROM capacity_nodes ORDER BY rowid`,
}

func legacyEvidence(t *testing.T, db *sql.DB) string {
	t.Helper()
	return evidenceRows(t, db, legacyEvidenceQueries)
}

func evidenceRows(t *testing.T, db *sql.DB, queries []string) string {
	t.Helper()
	var all []string
	for _, query := range queries {
		all = append(all, revivalRows(t, db, query))
	}
	return strings.Join(all, "\n")
}

// schemaSnapshot returns every schema object with whitespace-normalised SQL.
func schemaSnapshot(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query(`SELECT type,name,tbl_name,sql FROM sqlite_master ORDER BY type,name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var kind, name, table string
		var text sql.NullString
		if err := rows.Scan(&kind, &name, &table, &text); err != nil {
			t.Fatal(err)
		}
		out = append(out, kind+"|"+name+"|"+table+"|"+strings.Join(strings.Fields(text.String), " "))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, "\n")
}

func triggerSQL(t *testing.T, db *sql.DB, name string) (string, bool) {
	t.Helper()
	var text string
	err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='trigger' AND name=?`, name).Scan(&text)
	if err == sql.ErrNoRows {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return text, true
}

func requirePreHardeningGuards(t *testing.T, db *sql.DB) {
	t.Helper()
	identity, ok := triggerSQL(t, db, "execution_maintenance_identity")
	if !ok || strings.Contains(identity, "NEW.rowid IS NOT OLD.rowid") {
		t.Fatal("fixture is not the pre-hardening migration 23 shape: identity guard", ok)
	}
	if _, ok := triggerSQL(t, db, "execution_maintenance_binding"); ok {
		t.Fatal("fixture is not the pre-hardening migration 23 shape: binding guard exists")
	}
}

func openFreshSnapshot(t *testing.T) string {
	t.Helper()
	fresh, err := Open(filepath.Join(t.TempDir(), "fresh.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	return schemaSnapshot(t, fresh.db)
}

func bindingWith(t *testing.T, raw string, field, value string) string {
	t.Helper()
	var binding map[string]any
	if err := json.Unmarshal([]byte(raw), &binding); err != nil {
		t.Fatal(err)
	}
	binding[field] = value
	out, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

type maintenanceGuardCase struct {
	name    string
	query   string
	args    []any
	allowed bool // a legitimate write that must still succeed after the upgrade
}

func maintenanceGuardCases(t *testing.T) []maintenanceGuardCase {
	return []maintenanceGuardCase{
		{name: "update_rowid", query: `UPDATE execution_maintenance SET rowid=rowid+100 WHERE id='legacy-m1'`},
		{name: "update_rowid_replace", query: `UPDATE OR REPLACE execution_maintenance SET rowid=(SELECT rowid FROM execution_maintenance WHERE id='legacy-m1') WHERE id='legacy-m2'`},
		{name: "binding_after_proof", query: `UPDATE execution_maintenance SET binding_json=? WHERE id='legacy-m1'`, args: []any{bindingWith(t, legacyBindingProved, "pod_uid", "foreign-pod")}},
		{name: "binding_after_proof_completed_pin", query: `UPDATE execution_maintenance SET binding_json=? WHERE id='legacy-m1'`, args: []any{bindingWith(t, legacyBindingProved, "job_uid", "foreign-job")}},
		{name: "binding_foreign_task", query: `UPDATE execution_maintenance SET binding_json=? WHERE id='legacy-m2'`, args: []any{bindingWith(t, legacyBindingPending, "task_id", "foreign-task")}},
		{name: "binding_foreign_attempt", query: `UPDATE execution_maintenance SET binding_json=? WHERE id='legacy-m2'`, args: []any{bindingWith(t, legacyBindingPending, "attempt_id", "foreign-attempt")}},
		{name: "binding_foreign_spec", query: `UPDATE execution_maintenance SET binding_json=? WHERE id='legacy-m2'`, args: []any{bindingWith(t, legacyBindingPending, "spec_sha256", "foreign-spec")}},
		{name: "binding_foreign_key", query: `UPDATE execution_maintenance SET binding_json=? WHERE id='legacy-m2'`, args: []any{bindingWith(t, legacyBindingPending, "key_id", "foreign-key")}},
		{name: "binding_unreadable", query: `UPDATE execution_maintenance SET binding_json='{' WHERE id='legacy-m2'`},
		{name: "binding_cleared", query: `UPDATE execution_maintenance SET binding_json='' WHERE id='legacy-m2'`},
		{name: "same_rowid", query: `UPDATE execution_maintenance SET rowid=rowid WHERE id='legacy-m1'`, allowed: true},
		{name: "unchanged_binding_after_proof", query: `UPDATE execution_maintenance SET binding_json=? WHERE id='legacy-m1'`, args: []any{legacyBindingProved}, allowed: true},
		{name: "binding_completes_missing_pins", query: `UPDATE execution_maintenance SET binding_json=? WHERE id='legacy-m2'`, args: []any{bindingWith(t, bindingWith(t, legacyBindingPending, "job_uid", "job-2"), "pod_uid", "pod-2")}, allowed: true},
	}
}

// TestMigration25PreHardeningShapeIsBypassable is the negative control: on the
// shape the live database holds, every refused case below is accepted.
func TestMigration25PreHardeningShapeIsBypassable(t *testing.T) {
	t.Parallel()
	for _, tc := range maintenanceGuardCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			raw := buildLiveShapeDatabase(t, filepath.Join(t.TempDir(), "live-shape.sqlite"))
			defer raw.Close()
			requirePreHardeningGuards(t, raw)
			if _, err := raw.Exec(tc.query, tc.args...); err != nil {
				t.Fatalf("pre-hardening guards refused %s: %v", tc.name, err)
			}
			if tc.name == "update_rowid_replace" {
				var n int
				if err := raw.QueryRow(`SELECT count(*) FROM execution_maintenance WHERE id='legacy-m1'`).Scan(&n); err != nil || n != 0 {
					t.Fatalf("expected the legacy bypass to drop the receipt silently: n=%d err=%v", n, err)
				}
			}
		})
	}
}

func TestMigration25InstallsHardenedGuardsOnPreHardeningDatabase(t *testing.T) {
	t.Parallel()
	for _, tc := range maintenanceGuardCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "live-shape.sqlite")
			raw := buildLiveShapeDatabase(t, path)
			requirePreHardeningGuards(t, raw)
			before := legacyEvidence(t, raw)
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			db, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if got := legacyEvidence(t, db.db); got != before {
				t.Fatalf("upgrade changed legacy rows:\nbefore %s\nafter  %s", before, got)
			}
			identity, _ := triggerSQL(t, db.db, "execution_maintenance_identity")
			if !strings.Contains(identity, "NEW.rowid IS NOT OLD.rowid") {
				t.Fatal("identity guard still lacks the rowid clause")
			}
			if _, ok := triggerSQL(t, db.db, "execution_maintenance_binding"); !ok {
				t.Fatal("binding guard missing after upgrade")
			}
			_, err = db.db.Exec(tc.query, tc.args...)
			if tc.allowed {
				if err != nil {
					t.Fatalf("legitimate write refused after upgrade: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("hardened guard did not refuse the bypass")
			}
			if got := legacyEvidence(t, db.db); got != before {
				t.Fatal("refused bypass changed evidence")
			}
		})
	}
}

func TestMigration25SchemaMatchesFreshDatabase(t *testing.T) {
	t.Parallel()
	want := openFreshSnapshot(t)
	for _, shape := range []string{"pre_hardening_23_with_rows", "pre_hardening_23_empty", "at_22", "head_reopen", "head_replay"} {
		t.Run(shape, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "shape.sqlite")
			var raw *sql.DB
			switch shape {
			case "pre_hardening_23_with_rows":
				raw = buildLiveShapeDatabase(t, path)
			case "pre_hardening_23_empty":
				raw = buildLegacyMigrationDatabase(t, path, 23, nil)
			case "at_22":
				raw = buildLegacyMigrationDatabase(t, path, 22, seedLegacyExecutionRows(t))
			case "head_reopen", "head_replay":
				head, err := Open(path)
				if err != nil {
					t.Fatal(err)
				}
				if shape == "head_replay" {
					// A database already holding the hardened guards runs the
					// upgrade again: it must replace them with the same text.
					if _, err := head.db.Exec(`DELETE FROM schema_migrations WHERE version=?`, migration25Version); err != nil {
						t.Fatal(err)
					}
				}
				if err := head.Close(); err != nil {
					t.Fatal(err)
				}
			}
			// At 22 the maintenance tables do not exist yet and migration 23
			// legitimately copies claims into admissions; compare the rest.
			queries := legacyEvidenceQueries
			if shape == "at_22" {
				queries = legacyEvidenceQueries[2:]
			}
			var before string
			if raw != nil {
				before = evidenceRows(t, raw, queries)
				if err := raw.Close(); err != nil {
					t.Fatal(err)
				}
			}
			for round := 0; round < 2; round++ {
				db, err := Open(path)
				if err != nil {
					t.Fatal(err)
				}
				if got := schemaSnapshot(t, db.db); got != want {
					t.Errorf("round %d schema differs from a fresh database:\ngot  %s\nwant %s", round, got, want)
				}
				if raw != nil {
					if got := evidenceRows(t, db.db, queries); got != before {
						t.Errorf("round %d changed legacy rows", round)
					}
				}
				var recorded, expected int
				if err := db.db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&recorded); err != nil {
					t.Fatal(err)
				}
				expected = len(schemaMigrations)
				if recorded != expected {
					t.Errorf("round %d recorded %d migrations, want %d", round, recorded, expected)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// TestMigration25LegacyWritePathsAfterUpgrade drives the store write paths that
// exist only for legacy rows (RetainLegacyTerminalMaintenance) on an upgraded
// live-shape database; the remaining paths run through the reused suites in
// TestMigration25MaintenanceWritePathsAfterUpgrade.
func TestMigration25LegacyWritePathsAfterUpgrade(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "live-shape.sqlite")
	raw := buildLiveShapeDatabase(t, path)
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := 0; i < 2; i++ {
		if err := db.RetainLegacyTerminalMaintenance(ctx); err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
	}
	m, err := db.GetExecutionMaintenance(ctx, "legacy-task-3", "legacy-attempt-3")
	if err != nil || m.ID != "legacy-maintenance-legacy-attempt-3" || m.State != "UNKNOWN" || m.CleanupState != "PENDING" {
		t.Fatalf("legacy terminal maintenance not retained: %+v %v", m, err)
	}
	var n int
	if err := db.db.QueryRow(`SELECT count(*) FROM execution_maintenance`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("maintenance rows=%d err=%v, want the two legacy receipts plus one retained row", n, err)
	}
	if _, err := db.db.Exec(`DELETE FROM execution_maintenance WHERE id='legacy-maintenance-legacy-attempt-3'`); err == nil {
		t.Fatal("retained legacy maintenance deleted")
	}
}

// legacyMigration23Fixture makes newTestStore start from a database that
// recorded the pre-hardening migration 23 (and is then upgraded by Open). Only
// TestMigration25MaintenanceWritePathsAfterUpgrade sets it; this package's
// tests never call t.Parallel, so the switch cannot leak into another test.
var legacyMigration23Fixture bool

func prepareLegacyMigration23Fixture(t *testing.T, path string) {
	t.Helper()
	raw := buildLegacyMigrationDatabase(t, path, 23, nil)
	requirePreHardeningGuards(t, raw)
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestMigration25MaintenanceWritePathsAfterUpgrade reruns the suites that
// exercise every application write to execution_maintenance on a database
// upgraded from the pre-hardening migration 23:
//
//   - insert a receipt (RequestTaskCancellation, QueueFailedTurn,
//     RecordPreparationFailure) and cold-settle it (cleanup_state DONE)
//   - settleMaintenanceTerminal (terminal_recorded, state)
//   - BeginMaintenanceStop (stop request and completed binding)
//   - MarkMaintenanceUnknown, RecordMaintenanceQuiescence, SettleNeverStarted
//   - RecordMaintenanceAbsence (absence proof and completed binding)
//   - CompleteMaintenanceCleanup
//
// plus the capacity admission and cleanup paths that read the receipts.
func TestMigration25MaintenanceWritePathsAfterUpgrade(t *testing.T) {
	legacyMigration23Fixture = true
	defer func() { legacyMigration23Fixture = false }()
	suites := []struct {
		name string
		run  func(*testing.T)
	}{
		{"CancellationIdentityColdRetryAndKeyBinding", TestCancellationIdentityColdRetryAndKeyBinding},
		{"CancellationStopIntentAndProofArePermanent", TestCancellationStopIntentAndProofArePermanent},
		{"FailedTurnQueuesTerminalMaintenance", TestFailedTurnQueuesTerminalMaintenanceWithoutReusingOldSuccess},
		{"CancellationFencesPinnedCloneAndInitialTurn", TestCancellationFencesPinnedCloneAndInitialTurn},
		{"CancellationVersusCloneAdmissionAcrossTwoStores", TestCancellationVersusCloneAdmissionAcrossTwoStores},
		{"CancellationTransactionRollsBack", TestCancellationTransactionRollsBackAllStateOnEventFailure},
		{"CancellationAtLastExecutableRevisionStillFences", TestCancellationAtLastExecutableRevisionStillFences},
		{"MaintenanceReviewCleanupRequiresValidatedDone", TestMaintenanceReviewCleanupRequiresValidatedDone},
		{"PreparationReviewChecksIdentityUnderWriter", TestPreparationReviewChecksIdentityUnderWriter},
		{"PreparationReviewWaitsForConcurrentRevisionWriter", TestPreparationReviewWaitsForConcurrentRevisionWriter},
		{"CancellationReviewOrphanAdmission", TestCancellationReviewOrphanAdmissionCannotProveNeverStarted},
		{"ReviewColdMaintenanceCannotReconcileUnknownAttempt", TestReviewColdMaintenanceCannotReconcileUnknownAttempt},
		{"ReviewMaintenanceReceiptSurvivesRowidReplacement", TestReviewMaintenanceReceiptSurvivesRowidReplacement},
		{"ReviewMaintenanceRejectsUnattributedStopEvidence", TestReviewMaintenanceRejectsUnattributedStopEvidence},
		{"ReviewMaintenanceBindingIsImmutableAfterProof", TestReviewMaintenanceBindingIsImmutableAfterProof},
		{"ReviewMaintenanceCompletesOnlyMissingPins", TestReviewMaintenanceCompletesOnlyMissingPins},
		{"ReviewUnknownMaintenanceNeedsAttributedReadback", TestReviewUnknownMaintenanceNeedsAttributedReadback},
		{"CancelledTaskCannotAcquireCapacity", TestCancelledTaskCannotAcquireCapacityOrCreateIntent},
		{"ReviewerCancellationFenceMustBlockFreshCleanupAcquire", TestReviewerCancellationFenceMustBlockFreshCleanupAcquire},
		{"CleanupAcquireWinsBeforeNewCancellation", TestCleanupAcquireWinsBeforeNewCancellationWithoutChangingItsOwner},
		{"CancellationAndCleanupRaceAcrossIndependentStores", TestCancellationAndCleanupRaceAcrossIndependentStoresHasOneWinner},
		{"SettledCancellationProofStillAllowsCleanupAcquire", TestSettledCancellationProofStillAllowsCleanupAcquire},
		{"ReviewCapacityRefusalRetiresReservationAtomically", TestReviewCapacityRefusalRetiresReservationAtomically},
		{"ReviewRefusedAdmissionCleanupPreservesReleaseEvidence", TestReviewRefusedAdmissionCleanupPreservesReleaseEvidence},
		{"ReviewUnknownReleaseAtNoneFencesExecution", TestReviewUnknownReleaseAtNoneFencesExecution},
	}
	for _, suite := range suites {
		t.Run(suite.name, suite.run)
	}
}
