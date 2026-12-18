package store

const migration27Version = 27

// Migration 27 records operator-confirmed remote publication status and PR
// URLs in a standalone table keyed by (task_id, attempt_id) so legacy partial
// fixtures remain compatible and git_refs remains unchanged.
var migration27Statements = []string{
	"CREATE TABLE IF NOT EXISTS git_publications (task_id TEXT NOT NULL, attempt_id TEXT NOT NULL, branch TEXT NOT NULL, commit_sha TEXT NOT NULL, remote_state TEXT NOT NULL, pull_request_url TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL, PRIMARY KEY(task_id, attempt_id))",
}
