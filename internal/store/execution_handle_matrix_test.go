package store

import (
	"context"
	"os"
	"sort"
	"strings"
	"testing"
)

// handleSeed is one durable shape of an attempt's execution handle.
type handleSeed struct {
	name     string
	none     bool
	executor string
	external string
	state    string
	opID     string
	opKind   string
}

func handleSeeds() []handleSeed {
	const ex = "k3s"
	seeds := []handleSeed{{name: "none", none: true}}
	for _, state := range []string{"CREATED", "RUNNING", "SUCCEEDED", "FAILED", "CANCELLED"} {
		seeds = append(seeds, handleSeed{name: state, executor: ex, external: "job-x", state: state})
	}
	for _, kind := range []string{ExecutionOperationCreate, ExecutionOperationCancel, ExecutionOperationMessage, ExecutionOperationObserve, ExecutionOperationRelease} {
		seeds = append(seeds, handleSeed{name: "UNKNOWN/" + kind, executor: ex, external: "job-x", state: ExecutionHandleUnknown, opID: "op-seed", opKind: kind})
	}
	seeds = append(seeds,
		handleSeed{name: "UNKNOWN/legacy", executor: ex, external: "job-x", state: ExecutionHandleUnknown},
		handleSeed{name: "RELEASED", executor: ex, external: "job-x", state: ExecutionHandleReleased},
		handleSeed{name: "RELEASED/placeholder", executor: "release", external: "release:attempt-m", state: ExecutionHandleReleased},
	)
	return seeds
}

// storeOperations are the store entry points through which a caller acquires,
// writes or releases an execution handle. Each returns whether it was admitted.
var storeOperations = []string{"create", "message", "cancel", "observe", "release", "state_write"}

func runStoreOperation(ctx context.Context, s *Store, task, attempt string, seed handleSeed, operation string) bool {
	switch operation {
	case "create":
		_, created, err := s.BeginExecutionCreate(ctx, task, attempt, "k3s", "job-new")
		return err == nil && created
	case "message", "cancel", "observe":
		kind := map[string]string{"message": ExecutionOperationMessage, "cancel": ExecutionOperationCancel, "observe": ExecutionOperationObserve}[operation]
		external := seed.external
		if seed.none {
			external = "job-x"
		}
		_, err := s.BeginExecutionOperation(ctx, external, kind, seed.state)
		return err == nil
	case "release":
		admission, err := s.BeginExecutionRelease(ctx, task, attempt)
		return err == nil && admission.Held
	case "state_write":
		external := seed.external
		if seed.none {
			external = "job-x"
		}
		target := "SUCCEEDED"
		if seed.state == "SUCCEEDED" {
			target = "FAILED"
		}
		return s.UpdateExecutionHandleStateIf(ctx, external, seed.state, target) == nil
	}
	panic("unknown operation " + operation)
}

// allowedByStore is the exact set of (state, operation) pairs the store must
// admit. Everything else must be refused. RELEASED is terminal: the execution
// is over and nothing may be submitted for the attempt again.
func allowedByStore(seed handleSeed, operation string) bool {
	resolved := map[string]bool{"CREATED": true, "RUNNING": true, "SUCCEEDED": true, "FAILED": true, "CANCELLED": true}[seed.name]
	switch operation {
	case "create":
		return seed.none
	case "message", "cancel", "observe", "state_write":
		return resolved
	case "release":
		// A resolved handle is acquired; an attempt with no handle gets a
		// placeholder; a handle already held by a release is adopted.
		return seed.none || resolved || seed.name == "UNKNOWN/"+ExecutionOperationRelease
	}
	return false
}

func seedHandle(t *testing.T, s *Store, attempt string, seed handleSeed) {
	t.Helper()
	if seed.none {
		return
	}
	if _, err := s.db.Exec(`INSERT INTO execution_handles(id, attempt_id, executor, external_id, state, op_id, op_kind) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"handle-seed", attempt, seed.executor, seed.external, seed.state, seed.opID, seed.opKind); err != nil {
		t.Fatalf("seed %s: %v", seed.name, err)
	}
}

// TestExecutionHandleAdmissionMatrix tries every (handle state, operation)
// pair through the store and asserts the allowed set exactly. When
// EXECUTION_HANDLE_MATRIX_OUT names a file the observed matrix is written there
// as a Markdown table, which is how the audit's matrix is generated.
func TestExecutionHandleAdmissionMatrix(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seeds := handleSeeds()
	observed := map[string]map[string]bool{}
	for _, seed := range seeds {
		observed[seed.name] = map[string]bool{}
		for _, operation := range storeOperations {
			t.Run(seed.name+"/"+operation, func(t *testing.T) {
				s, task := operationFixture(t, "attempt-m")
				seedHandle(t, s, "attempt-m", seed)
				got := runStoreOperation(ctx, s, task, "attempt-m", seed, operation)
				observed[seed.name][operation] = got
				if want := allowedByStore(seed, operation); got != want {
					t.Errorf("%s on %s: admitted=%t, want %t", operation, seed.name, got, want)
				}
			})
		}
	}
	if out := os.Getenv("EXECUTION_HANDLE_MATRIX_OUT"); out != "" {
		var b strings.Builder
		b.WriteString("| Handle state | " + strings.Join(storeOperations, " | ") + " |\n")
		b.WriteString("| --- |" + strings.Repeat(" --- |", len(storeOperations)) + "\n")
		names := make([]string, 0, len(seeds))
		for _, seed := range seeds {
			names = append(names, seed.name)
		}
		for _, name := range names {
			row := []string{"`" + name + "`"}
			for _, operation := range storeOperations {
				cell := "refused"
				if observed[name][operation] {
					cell = "ADMITTED"
				}
				row = append(row, cell)
			}
			b.WriteString("| " + strings.Join(row, " | ") + " |\n")
		}
		if err := os.WriteFile(out, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestReleasedExecutionHandleIsImmutableToEveryWriter feeds a RELEASED handle
// raw writes. The database itself, not only the Go callers, must refuse every
// one, because a released execution may never be reopened, deleted or replaced.
func TestReleasedExecutionHandleIsImmutableToEveryWriter(t *testing.T) {
	t.Parallel()
	statements := map[string]string{
		"update_state":               `UPDATE execution_handles SET state = 'RUNNING' WHERE attempt_id = 'attempt-m'`,
		"update_operation":           `UPDATE execution_handles SET op_id = 'op-x', op_kind = 'MESSAGE' WHERE attempt_id = 'attempt-m'`,
		"update_external":            `UPDATE execution_handles SET external_id = 'job-other' WHERE attempt_id = 'attempt-m'`,
		"delete":                     `DELETE FROM execution_handles WHERE attempt_id = 'attempt-m'`,
		"insert_same_attempt":        `INSERT INTO execution_handles(id, attempt_id, executor, external_id, state) VALUES ('second', 'attempt-m', 'k3s', 'job-second', 'CREATED')`,
		"insert_or_replace_id":       `INSERT OR REPLACE INTO execution_handles(id, attempt_id, executor, external_id, state) VALUES ('handle-seed', 'attempt-other', 'k3s', 'job-other', 'RUNNING')`,
		"insert_or_replace_external": `INSERT OR REPLACE INTO execution_handles(id, attempt_id, executor, external_id, state) VALUES ('other', 'attempt-other', 'k3s', 'job-x', 'RUNNING')`,
		"insert_or_replace_rowid":    `INSERT OR REPLACE INTO execution_handles(rowid, id, attempt_id, executor, external_id, state) SELECT rowid, 'other', 'attempt-other', 'k3s', 'job-y', 'RUNNING' FROM execution_handles WHERE id = 'handle-seed'`,
		"upsert":                     `INSERT INTO execution_handles(id, attempt_id, executor, external_id, state) VALUES ('other', 'attempt-other', 'k3s', 'job-x', 'RUNNING') ON CONFLICT(executor, external_id) DO UPDATE SET state = 'RUNNING'`,
		"update_or_replace_onto_it":  `UPDATE OR REPLACE execution_handles SET id = 'handle-seed' WHERE id = 'live'`,
		"move_another_row_in":        `UPDATE execution_handles SET attempt_id = 'attempt-m' WHERE id = 'live'`,
	}
	names := make([]string, 0, len(statements))
	for name := range statements {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			s, _ := operationFixture(t, "attempt-m")
			seedHandle(t, s, "attempt-m", handleSeed{name: "RELEASED", executor: "k3s", external: "job-x", state: ExecutionHandleReleased})
			insertAttempt(t, s, "attempt-other", "task-attempt-m", 2, "CREATED")
			if _, err := s.db.Exec(`INSERT INTO execution_handles(id, attempt_id, executor, external_id, state) VALUES ('live', 'attempt-other', 'k3s', 'job-live', 'RUNNING')`); err != nil {
				t.Fatalf("a live handle of another attempt: %v", err)
			}
			if _, err := s.db.Exec(statements[name]); err == nil {
				t.Fatalf("a raw write was accepted against a RELEASED handle: %s", statements[name])
			}
			var state, executor, external, operation string
			if err := s.db.QueryRow(`SELECT state, executor, external_id, op_id FROM execution_handles WHERE id = 'handle-seed'`).Scan(&state, &executor, &external, &operation); err != nil {
				t.Fatalf("the RELEASED row did not survive: %v", err)
			}
			if state != ExecutionHandleReleased || executor != "k3s" || external != "job-x" || operation != "" {
				t.Fatalf("RELEASED row after a refused write = %s/%s/%s/%q", state, executor, external, operation)
			}
		})
	}
	t.Run("a_live_handle_stays_ordinary", func(t *testing.T) {
		s, _ := operationFixture(t, "attempt-m")
		seedHandle(t, s, "attempt-m", handleSeed{name: "RUNNING", executor: "k3s", external: "job-x", state: "RUNNING"})
		if _, err := s.db.Exec(`UPDATE execution_handles SET state = 'SUCCEEDED' WHERE attempt_id = 'attempt-m'`); err != nil {
			t.Fatalf("an ordinary state change was refused: %v", err)
		}
	})
}
