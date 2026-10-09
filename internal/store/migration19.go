package store

// Migration 19 adds the consumed-confirmation ledger for task recovery.
// A break-glass confirmation carries a client-generated nonce that is
// consumed transactionally with the settlement it authorizes: an identical
// replay after a new UNKNOWN occurrence is refused instead of reopening
// the step again. The table is write-once; no UPDATE or DELETE path exists.
var migration19Statements = []string{
	`CREATE TABLE release_recovery_confirmations (
  task_id TEXT NOT NULL, attempt_id TEXT NOT NULL, step TEXT NOT NULL,
  nonce TEXT NOT NULL PRIMARY KEY, operator TEXT NOT NULL,
  confirmation TEXT NOT NULL, evidence_ref TEXT NOT NULL,
  resolution TEXT NOT NULL, consumed_at TEXT NOT NULL)`,
}
