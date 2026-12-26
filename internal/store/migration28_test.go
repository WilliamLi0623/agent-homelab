package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func queryPlan(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return plan
}

// TestHotQueriesSeekByTaskOrAttempt pins the plans of queries that run on every
// observation pass, event-stream poll or completion while they hold the only
// database connection: none may read rows of other tasks or attempts, whose
// number grows with the retained history.
func TestHotQueriesSeekByTaskOrAttempt(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	for _, tc := range []struct {
		name, query, want string
		args              []any
	}{
		{"pending specs", pendingExecutionSpecsSQL, "SEARCH h USING INDEX execution_handles_attempt (attempt_id=?)", nil},
		{"protocol handle", protocolHandleSQL, "SEARCH execution_handles USING INDEX execution_handles_attempt (attempt_id=?)", []any{"a"}},
		{"events", taskEventsSQL, "SEARCH task_events USING INDEX task_events_task (task_id=?)", []any{"t"}},
		{"events after cursor", taskEventsAfterSQL, "SEARCH task_events USING INDEX task_events_task (task_id=? AND rowid>?)", []any{"t", 1}},
		{"messages", taskMessagesSQL, "SEARCH task_messages USING INDEX task_messages_task (task_id=?)", []any{"t"}},
		{"completion events", completionEventsSQL, "SEARCH task_events USING INDEX task_events_attempt_type (attempt_id=? AND event_type=?)", []any{"t", "{}", "a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			found := false
			plan := queryPlan(t, s.db, tc.query, tc.args...)
			for _, step := range plan {
				found = found || step == tc.want
				// Two queries sort. The outer rows of the pending-spec query come
				// from attempt_execution_specs, not from the indexed tables. The
				// message index holds created_at before the rowid, so the rows of
				// the one task it finds are sorted into append order.
				if tc.name != "pending specs" && tc.name != "messages" && strings.Contains(step, "TEMP B-TREE") {
					t.Errorf("plan sorts: %q", step)
				}
			}
			if !found {
				t.Errorf("plan = %q, want step %q", plan, tc.want)
			}
		})
	}
}

// TestMigration28SkipsAbsentTables opens a legacy chain that records version 1
// but lacks some of its tables: the missing tables get no index, the present
// one does, and a second open changes nothing.
func TestMigration28SkipsAbsentTables(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "partial.sqlite")
	raw, err := openRawSQLite(t, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY)",
		"INSERT INTO schema_migrations(version) VALUES (1)",
		"CREATE TABLE capacity_nodes (id TEXT PRIMARY KEY, vmid INTEGER NOT NULL UNIQUE, generation TEXT NOT NULL, task_id TEXT, state TEXT NOT NULL, created_at TEXT NOT NULL)",
		"CREATE TABLE task_messages (id TEXT PRIMARY KEY, task_id TEXT NOT NULL, attempt_id TEXT, role TEXT NOT NULL, body TEXT NOT NULL, created_at TEXT NOT NULL)",
	} {
		if _, err := raw.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 2; round++ {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var names string
		err = s.db.QueryRow(`SELECT COALESCE(group_concat(name), '') FROM sqlite_master WHERE type='index' AND name IN ('execution_handles_attempt','task_events_task','task_events_attempt_type','task_messages_task')`).Scan(&names)
		if err != nil || names != "task_messages_task" {
			t.Errorf("round %d indexes = %q, %v; want only task_messages_task", round, names, err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
