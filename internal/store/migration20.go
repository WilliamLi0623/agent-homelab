package store

// Migration 20 makes the consumed-confirmation records of release recovery
// append-only at the database, for every writer, and gives execution handles
// the identity of their unresolved operation.
//
// Why: migration 19 declared release_recovery_confirmations write-once, but
// the guarantee only held for the Go code paths. Raw SQL (an older binary, a
// maintenance session, a foreign tool) could UPDATE or DELETE a consumed
// row, or INSERT OR REPLACE over it, after which the same single-use nonce
// settled another UNKNOWN occurrence: a release mutation could be reopened
// by replaying a confirmation that had already been consumed. The settlement
// receipt that carries the same confirmation (a task_events row of type
// release.reconciled) had the same hole, which let the audit trail be
// rewritten or removed.
//
// What: BEFORE UPDATE and BEFORE DELETE triggers abort on the ledger and on
// release.reconciled receipt rows, and a BEFORE INSERT guard aborts an insert
// whose key (nonce, or id for receipts) or explicit rowid already names such a
// row. SQLite runs a replacing statement's implicit delete without the DELETE
// trigger (recursive_triggers is OFF), so the insert guard is what stops
// INSERT OR REPLACE and UPSERT, and the UPDATE guard also refuses an UPDATE
// (of an ordinary event, whose OLD row is not a receipt) whose new id or
// rowid names a receipt, which UPDATE OR REPLACE would otherwise resolve by
// silently deleting the receipt. Rows of any other event type stay ordinary
// mutable rows, and the Go writers only ever append, so they are unaffected.
//
// The same migration also gives an execution handle the identity of the
// external operation that is unresolved on it (op_id, op_kind), because the
// handle's state alone cannot say WHICH operation an UNKNOWN belongs to or
// make a later write refuse to act on a stale observation of it:
//
//   - op_id is a fresh random identity written, in one conditional UPDATE or
//     INSERT, before the operation is submitted. Of several callers that
//     decided from the same handle exactly one acquires it; the others get no
//     row and submit nothing.
//   - op_kind (CREATE, CANCEL, MESSAGE, OBSERVE) lets recovery settle the
//     operation only by the effect that belongs to it, never by an unrelated
//     observation such as the Job merely still existing.
//   - Every observation and outcome write is conditional on the exact state
//     and, while an operation is open, on op_id, so a stale snapshot cannot
//     erase the fence.
//
// A RELEASED handle is terminal. When a capacity release completes, the
// attempt's handle becomes RELEASED (an attempt that never had a Job gets a
// placeholder row for it): the execution is over, and nothing may be created,
// submitted or observed for it again. Go callers refuse it, but the guarantee
// has to hold for every writer, so BEFORE UPDATE, BEFORE DELETE and BEFORE
// INSERT guards on execution_handles abort any write that would change,
// remove, replace or add a row for an attempt that has a RELEASED row,
// including INSERT OR REPLACE, UPSERT and UPDATE OR REPLACE onto its keys (the
// implicit delete of a replacement does not fire a DELETE trigger).
//
// Both columns default to the empty string, so existing rows are unchanged and
// every pre-existing writer keeps working; they are written only through the
// conditional store methods.
//
// Additive and atomic: migration 19, migration 18 and the pinned schema-17
// SQL are untouched; every statement runs inside the migration transaction,
// so a conflicting object fails the whole migration and leaves version 19
// with its rows intact. Existing rows are protected from the moment the
// triggers exist; none is rewritten or removed.
var migration20Statements = []string{
	`ALTER TABLE execution_handles ADD COLUMN op_id TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE execution_handles ADD COLUMN op_kind TEXT NOT NULL DEFAULT ''`,
	`CREATE TRIGGER eh_released_immutable_update BEFORE UPDATE ON execution_handles WHEN OLD.state='RELEASED'
 OR EXISTS(SELECT 1 FROM execution_handles WHERE state='RELEASED' AND rowid<>OLD.rowid AND (attempt_id=NEW.attempt_id OR id=NEW.id OR (executor=NEW.executor AND external_id=NEW.external_id) OR rowid=NEW.rowid))
 BEGIN SELECT RAISE(ABORT,'a released execution handle is terminal'); END`,
	`CREATE TRIGGER eh_released_immutable_delete BEFORE DELETE ON execution_handles WHEN OLD.state='RELEASED'
 BEGIN SELECT RAISE(ABORT,'a released execution handle is terminal'); END`,
	`CREATE TRIGGER eh_released_insert_guard BEFORE INSERT ON execution_handles WHEN
 EXISTS(SELECT 1 FROM execution_handles WHERE state='RELEASED' AND (attempt_id=NEW.attempt_id OR id=NEW.id OR (executor=NEW.executor AND external_id=NEW.external_id) OR rowid=NEW.rowid))
 BEGIN SELECT RAISE(ABORT,'a released execution handle is terminal'); END`,
	`CREATE TRIGGER rrc_immutable_update BEFORE UPDATE ON release_recovery_confirmations
 BEGIN SELECT RAISE(ABORT,'release recovery confirmation is immutable'); END`,
	`CREATE TRIGGER rrc_immutable_delete BEFORE DELETE ON release_recovery_confirmations
 BEGIN SELECT RAISE(ABORT,'release recovery confirmation is immutable'); END`,
	`CREATE TRIGGER rrc_insert_guard BEFORE INSERT ON release_recovery_confirmations WHEN
 EXISTS(SELECT 1 FROM release_recovery_confirmations WHERE nonce=NEW.nonce)
 OR EXISTS(SELECT 1 FROM release_recovery_confirmations WHERE rowid=NEW.rowid)
 BEGIN SELECT RAISE(ABORT,'release recovery confirmation is immutable'); END`,
	`CREATE TRIGGER te_release_receipt_immutable_update BEFORE UPDATE ON task_events WHEN OLD.event_type='release.reconciled'
 OR EXISTS(SELECT 1 FROM task_events WHERE event_type='release.reconciled' AND rowid<>OLD.rowid AND (id=NEW.id OR rowid=NEW.rowid))
 BEGIN SELECT RAISE(ABORT,'release settlement receipt is immutable'); END`,
	`CREATE TRIGGER te_release_receipt_immutable_delete BEFORE DELETE ON task_events WHEN OLD.event_type='release.reconciled'
 BEGIN SELECT RAISE(ABORT,'release settlement receipt is immutable'); END`,
	`CREATE TRIGGER te_release_receipt_insert_guard BEFORE INSERT ON task_events WHEN
 EXISTS(SELECT 1 FROM task_events WHERE event_type='release.reconciled' AND id=NEW.id)
 OR EXISTS(SELECT 1 FROM task_events WHERE event_type='release.reconciled' AND rowid=NEW.rowid)
 BEGIN SELECT RAISE(ABORT,'release settlement receipt is immutable'); END`,
}
