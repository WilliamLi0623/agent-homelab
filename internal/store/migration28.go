package store

const migration28Version = 28

// Migration 28 indexes the retained history tables by the task or attempt that
// their queries filter on. Released handles and all events are never deleted,
// so without these indexes each observation pass, event-stream poll and
// completion check read the whole history on the only database connection.
// SQLite appends the rowid to every index entry, so task_events_task also
// serves the append-order cursor. Only plans change: no row is touched and no
// index is UNIQUE.
var migration28Statements = []string{
	"CREATE INDEX IF NOT EXISTS execution_handles_attempt ON execution_handles(attempt_id)",
	"CREATE INDEX IF NOT EXISTS task_events_task ON task_events(task_id)",
	"CREATE INDEX IF NOT EXISTS task_events_attempt_type ON task_events(attempt_id, event_type)",
	"CREATE INDEX IF NOT EXISTS task_messages_task ON task_messages(task_id, created_at, id)",
}

// migration28Tables names the table each statement indexes, so a legacy
// fixture chain without that table skips it, like migrations 20 and 24.
var migration28Tables = map[string]string{
	migration28Statements[0]: "execution_handles",
	migration28Statements[1]: "task_events",
	migration28Statements[2]: "task_events",
	migration28Statements[3]: "task_messages",
}
