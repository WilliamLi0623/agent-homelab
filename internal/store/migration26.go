package store

const migration26Version = 26

// Migration 26 adds durable per-principal task ownership in task_ownership so
// HTTP and MCP callers can enforce tenant/principal isolation and read back
// idempotency bindings without mutating legacy columns of the tasks table.
var migration26Statements = []string{
	"CREATE TABLE IF NOT EXISTS task_ownership (task_id TEXT PRIMARY KEY, owner_principal TEXT NOT NULL DEFAULT '')",
	"CREATE INDEX IF NOT EXISTS idx_task_ownership_principal ON task_ownership(owner_principal)",
}
