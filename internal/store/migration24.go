package store

import "strings"

// Migration 24 closes replacement-SQL bypasses of durable fences.
//
// A REPLACE conflict resolution (INSERT OR REPLACE, REPLACE, UPDATE OR
// REPLACE, or a table-level ON CONFLICT REPLACE) deletes the conflicting row
// without running DELETE triggers while recursive_triggers is OFF, which is the
// default of any independent connection. The older Session guards check only
// the source row of an UPDATE or the logical key of an INSERT, so such a write
// could drop an unresolved issuance, a login fence, quarantine, or completed
// bootstrap evidence. These BEFORE triggers refuse any write that would make a
// protected row conflict, by unique key or by rowid, before the conflict
// resolution can run. An ordinary conflicting write fails anyway, so no
// application write changes behavior; identity guards keep the "UNIQUE
// constraint failed" prefix that existing conflict mappers recognize. The triggers are additive: no row is
// rewritten or deleted, and a database already at version 23 receives them.
//
// The task event log becomes append-only so that its rowid is a durable,
// monotonic append order for event cursors (finding 7): no delete, no rowid
// move, no replacement, and no explicit rowid at or below the current maximum.
var migration24Statements = []string{
	// Session runtime bindings: identity, epoch, live VMID and rowid.
	`CREATE TRIGGER srb_no_replace_insert BEFORE INSERT ON session_runtime_bindings
 WHEN EXISTS (SELECT 1 FROM session_runtime_bindings b WHERE b.id = NEW.id OR b.epoch_id = NEW.epoch_id OR b.rowid = NEW.rowid
   OR (NEW.vmid IS NOT NULL AND NEW.state != 'DELETED' AND b.vmid = NEW.vmid AND b.state != 'DELETED'))
 BEGIN SELECT RAISE(ABORT, 'UNIQUE constraint failed: schema24: a Session runtime binding is never replaced'); END`,
	`CREATE TRIGGER srb_no_replace_update BEFORE UPDATE ON session_runtime_bindings
 WHEN NEW.rowid IS NOT OLD.rowid
   OR EXISTS (SELECT 1 FROM session_runtime_bindings b WHERE b.rowid <> OLD.rowid AND (b.id = NEW.id OR b.epoch_id = NEW.epoch_id
     OR (NEW.vmid IS NOT NULL AND NEW.state != 'DELETED' AND b.vmid = NEW.vmid AND b.state != 'DELETED')))
 BEGIN SELECT RAISE(ABORT, 'UNIQUE constraint failed: schema24: a Session runtime binding is never replaced'); END`,
	`CREATE TRIGGER srb_fenced_no_delete BEFORE DELETE ON session_runtime_bindings
 WHEN OLD.tail_op_id IS NOT NULL OR OLD.foreign_write <> 0
 BEGIN SELECT RAISE(ABORT, 'schema24: a settled tail or quarantine cannot be deleted'); END`,
	// Replacement rows: primary key, source generation, the one pending intent,
	// the reserved target VMID and rowid.
	`CREATE TRIGGER srr_no_replace_insert BEFORE INSERT ON session_runtime_replacements
 WHEN EXISTS (SELECT 1 FROM session_runtime_replacements r WHERE r.rowid = NEW.rowid
   OR (r.runtime_binding_id = NEW.runtime_binding_id AND (r.target_generation = NEW.target_generation OR r.source_generation = NEW.source_generation
     OR (r.state = 'INTENT' AND NEW.state = 'INTENT')))
   OR (NEW.state = 'INTENT' AND NEW.target_vmid IS NOT NULL AND r.state = 'INTENT' AND r.target_vmid = NEW.target_vmid))
 BEGIN SELECT RAISE(ABORT, 'UNIQUE constraint failed: schema24: a Session runtime replacement is never replaced'); END`,
	`CREATE TRIGGER srr_no_replace_update BEFORE UPDATE ON session_runtime_replacements
 WHEN NEW.rowid IS NOT OLD.rowid
   OR EXISTS (SELECT 1 FROM session_runtime_replacements r WHERE r.rowid <> OLD.rowid AND (
     (r.runtime_binding_id = NEW.runtime_binding_id AND (r.target_generation = NEW.target_generation OR r.source_generation = NEW.source_generation
       OR (r.state = 'INTENT' AND NEW.state = 'INTENT')))
     OR (NEW.state = 'INTENT' AND NEW.target_vmid IS NOT NULL AND r.state = 'INTENT' AND r.target_vmid = NEW.target_vmid)))
 BEGIN SELECT RAISE(ABORT, 'UNIQUE constraint failed: schema24: a Session runtime replacement is never replaced'); END`,
	// Epochs: identity, sequence, the active and nonterminal singletons, rowid.
	`CREATE TRIGGER se_no_replace_insert BEFORE INSERT ON session_epochs
 WHEN EXISTS (SELECT 1 FROM session_epochs e WHERE e.id = NEW.id OR e.rowid = NEW.rowid
   OR (e.session_id = NEW.session_id AND (e.sequence = NEW.sequence
     OR (e.state = 'ACTIVE' AND NEW.state = 'ACTIVE')
     OR (e.state NOT IN ('FAILED', 'STOPPED') AND NEW.state NOT IN ('FAILED', 'STOPPED')))))
 BEGIN SELECT RAISE(ABORT, 'UNIQUE constraint failed: schema24: a Session epoch is never replaced'); END`,
	`CREATE TRIGGER se_no_replace_update BEFORE UPDATE ON session_epochs
 WHEN NEW.rowid IS NOT OLD.rowid
   OR EXISTS (SELECT 1 FROM session_epochs e WHERE e.rowid <> OLD.rowid AND (e.id = NEW.id
     OR (e.session_id = NEW.session_id AND (e.sequence = NEW.sequence
       OR (e.state = 'ACTIVE' AND NEW.state = 'ACTIVE')
       OR (e.state NOT IN ('FAILED', 'STOPPED') AND NEW.state NOT IN ('FAILED', 'STOPPED'))))))
 BEGIN SELECT RAISE(ABORT, 'UNIQUE constraint failed: schema24: a Session epoch is never replaced'); END`,
	`CREATE TRIGGER se_fenced_no_delete BEFORE DELETE ON session_epochs
 WHEN OLD.login_fence_generation IS NOT NULL OR OLD.foreign_write <> 0
 BEGIN SELECT RAISE(ABORT, 'schema24: a login fence or quarantine cannot be deleted'); END`,
	// Sessions: identity and rowid (quarantine and workspace record).
	`CREATE TRIGGER sessions_no_replace_insert BEFORE INSERT ON sessions
 WHEN EXISTS (SELECT 1 FROM sessions s WHERE s.id = NEW.id OR s.rowid = NEW.rowid)
 BEGIN SELECT RAISE(ABORT, 'UNIQUE constraint failed: schema24: a Session is never replaced'); END`,
	`CREATE TRIGGER sessions_no_replace_update BEFORE UPDATE ON sessions
 WHEN NEW.rowid IS NOT OLD.rowid OR EXISTS (SELECT 1 FROM sessions s WHERE s.rowid <> OLD.rowid AND s.id = NEW.id)
 BEGIN SELECT RAISE(ABORT, 'UNIQUE constraint failed: schema24: a Session is never replaced'); END`,
	// Bootstrap checkpoints: UNKNOWN and COMPLETE rows are fences/evidence.
	// The existing guards cover their logical key on INSERT and the source row
	// of an UPDATE; these add rowid collisions and UPDATE relocation onto them.
	`CREATE TRIGGER sbc_no_replace_insert BEFORE INSERT ON session_bootstrap_checkpoints
 WHEN EXISTS (SELECT 1 FROM session_bootstrap_checkpoints c WHERE c.status IN ('UNKNOWN', 'COMPLETE')
   AND (c.rowid = NEW.rowid OR (c.runtime_binding_id = NEW.runtime_binding_id AND c.generation = NEW.generation AND c.stage = NEW.stage)))
 BEGIN SELECT RAISE(ABORT, 'schema24: an unresolved or completed bootstrap checkpoint is never replaced'); END`,
	`CREATE TRIGGER sbc_no_replace_update BEFORE UPDATE ON session_bootstrap_checkpoints
 WHEN (OLD.status = 'UNKNOWN' AND NEW.rowid IS NOT OLD.rowid)
   OR EXISTS (SELECT 1 FROM session_bootstrap_checkpoints c WHERE c.rowid <> OLD.rowid AND c.status IN ('UNKNOWN', 'COMPLETE')
     AND (c.rowid = NEW.rowid OR (c.runtime_binding_id = NEW.runtime_binding_id AND c.generation = NEW.generation AND c.stage = NEW.stage)))
 BEGIN SELECT RAISE(ABORT, 'schema24: an unresolved or completed bootstrap checkpoint is never replaced'); END`,
	`CREATE TRIGGER sbc_unknown_no_delete BEFORE DELETE ON session_bootstrap_checkpoints
 WHEN OLD.status = 'UNKNOWN'
 BEGIN SELECT RAISE(ABORT, 'schema24: an unresolved bootstrap checkpoint cannot be deleted'); END`,
	// The settlement ledger already refuses op_id/UPID collisions; add rowid.
	`CREATE TRIGGER sos_no_replace_rowid BEFORE INSERT ON session_op_settlements
 WHEN EXISTS (SELECT 1 FROM session_op_settlements s WHERE s.rowid = NEW.rowid)
 BEGIN SELECT RAISE(ABORT, 'schema17: settled issuance or task cannot be replaced'); END`,
	// Archived generations are immutable; refuse replacement by id.
	`CREATE TRIGGER srbh_no_replace_insert BEFORE INSERT ON session_runtime_binding_history
 WHEN EXISTS (SELECT 1 FROM session_runtime_binding_history h WHERE h.id = NEW.id)
 BEGIN SELECT RAISE(ABORT, 'schema24: archived runtime generations are never replaced'); END`,
	// Task events: durable append order.
	`CREATE TRIGGER te_append_only_delete BEFORE DELETE ON task_events
 BEGIN SELECT RAISE(ABORT, 'schema24: the task event log is append-only'); END`,
	`CREATE TRIGGER te_append_order_update BEFORE UPDATE ON task_events
 WHEN NEW.rowid IS NOT OLD.rowid OR EXISTS (SELECT 1 FROM task_events e WHERE e.rowid <> OLD.rowid AND e.id = NEW.id)
 BEGIN SELECT RAISE(ABORT, 'schema24: the task event log is append-only'); END`,
	`CREATE TRIGGER te_append_order_insert BEFORE INSERT ON task_events
 WHEN EXISTS (SELECT 1 FROM task_events e WHERE e.id = NEW.id OR e.rowid = NEW.rowid)
   OR (NEW.rowid <> -1 AND NEW.rowid <= COALESCE((SELECT max(rowid) FROM task_events), 0))
 BEGIN SELECT RAISE(ABORT, 'schema24: the task event log is append-only'); END`,
}

// migration24Table names the table a migration-24 trigger guards, so a legacy
// fixture chain without that table skips it, like migration 20.
func migration24Table(statement string) string {
	_, rest, found := strings.Cut(statement, " ON ")
	if !found {
		return ""
	}
	table, _, _ := strings.Cut(strings.TrimSpace(rest), "\n")
	return strings.TrimSpace(table)
}
