-- BEGIN R5 LITERAL SCHEMA-17 ISSUANCE SET
-- bindings: version, quarantine flag, stop fence, issuance record (R3-1, R3-3, R4-2, R5-2)
ALTER TABLE session_runtime_bindings ADD COLUMN revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE session_runtime_bindings ADD COLUMN foreign_write INTEGER NOT NULL DEFAULT 0;
ALTER TABLE session_runtime_bindings ADD COLUMN stopped_at TEXT;               -- most recent entry into STOPPED; never cleared
ALTER TABLE session_runtime_bindings ADD COLUMN stopped_revision INTEGER;      -- binding revision of that entry; never cleared
ALTER TABLE session_runtime_bindings ADD COLUMN pending_op_id TEXT;
ALTER TABLE session_runtime_bindings ADD COLUMN pending_op_kind TEXT;
ALTER TABLE session_runtime_bindings ADD COLUMN pending_op_vmid INTEGER;
ALTER TABLE session_runtime_bindings ADD COLUMN pending_op_issued_at TEXT;
ALTER TABLE session_runtime_bindings ADD COLUMN pending_op_issued_revision INTEGER;
ALTER TABLE session_runtime_bindings ADD COLUMN pending_task_upid TEXT;
-- replacement rows, keyed by (runtime_binding_id, target_generation); the table has no id column
ALTER TABLE session_runtime_replacements ADD COLUMN revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE session_runtime_replacements ADD COLUMN foreign_write INTEGER NOT NULL DEFAULT 0;
ALTER TABLE session_runtime_replacements ADD COLUMN phase_op_id TEXT;
ALTER TABLE session_runtime_replacements ADD COLUMN phase_op_kind TEXT;
ALTER TABLE session_runtime_replacements ADD COLUMN phase_target_vmid INTEGER;
ALTER TABLE session_runtime_replacements ADD COLUMN phase_op_issued_at TEXT;
ALTER TABLE session_runtime_replacements ADD COLUMN phase_op_issued_revision INTEGER;
ALTER TABLE session_runtime_replacements ADD COLUMN phase_task_upid TEXT;
-- settlement ledger (R5-2; replaces session_settled_tasks): one row per settled issuance, insert-only
CREATE TABLE session_op_settlements (
  op_id TEXT PRIMARY KEY,
  table_name TEXT NOT NULL CHECK (table_name IN ('session_runtime_bindings', 'session_runtime_replacements')),
  row_id TEXT NOT NULL, row_generation TEXT NOT NULL,
  kind TEXT NOT NULL, vmid INTEGER NOT NULL, issued_revision INTEGER NOT NULL,
  evidence TEXT NOT NULL CHECK (evidence IN ('S0', 'S1')),
  upid TEXT UNIQUE, node TEXT,
  outcome TEXT NOT NULL,
  settled_revision INTEGER NOT NULL, settled_at TEXT NOT NULL,
  CHECK ((evidence = 'S1') = (upid IS NOT NULL)),
  CHECK ((evidence = 'S0' AND outcome IN ('succeeded', 'rejected'))
      OR (evidence = 'S1' AND outcome IN ('succeeded', 'failed'))));
CREATE TRIGGER sos_insert_only_update BEFORE UPDATE ON session_op_settlements
  BEGIN SELECT RAISE(ABORT, 'schema17: settlement ledger is insert-only'); END;
CREATE TRIGGER sos_insert_only_delete BEFORE DELETE ON session_op_settlements
  BEGIN SELECT RAISE(ABORT, 'schema17: settlement ledger is insert-only'); END;
-- A replacing INSERT deletes the conflicting ledger row without running the
-- DELETE trigger (recursive_triggers OFF), silently consuming a settled UPID
-- twice. Refuse any insert whose op_id or non-NULL UPID already exists, before
-- the replace-delete can run. The REPLACE itself then aborts; the store-level
-- rule is unchanged: settlement code uses ordinary INSERT only.
CREATE TRIGGER sos_insert_conflict_refused BEFORE INSERT ON session_op_settlements
  WHEN EXISTS (SELECT 1 FROM session_op_settlements s
        WHERE s.op_id = NEW.op_id
           OR (NEW.upid IS NOT NULL AND s.upid = NEW.upid))
  BEGIN SELECT RAISE(ABORT, 'schema17: settled issuance or task cannot be replaced'); END;
-- R4-2: quarantine is sticky; the only clearance is a matching row here (row_generation '' except for replacement rows)
CREATE TABLE session_quarantine_clearances (
  table_name TEXT NOT NULL, row_id TEXT NOT NULL, row_generation TEXT NOT NULL DEFAULT '',
  cleared_revision INTEGER NOT NULL,
  operator TEXT NOT NULL, reason TEXT NOT NULL, cleared_at TEXT NOT NULL,
  PRIMARY KEY (table_name, row_id, row_generation, cleared_revision));
-- bindings: a writer that does not advance revision is a pre-17 writer
CREATE TRIGGER srb_foreign_open_op BEFORE UPDATE ON session_runtime_bindings
  WHEN NEW.revision = OLD.revision AND OLD.pending_op_id IS NOT NULL
  BEGIN SELECT RAISE(ABORT, 'schema17: open operation; pre-17 writer refused'); END;
CREATE TRIGGER srb_foreign_mark AFTER UPDATE ON session_runtime_bindings
  WHEN NEW.revision = OLD.revision
  BEGIN UPDATE session_runtime_bindings SET revision = OLD.revision + 1, foreign_write = 1 WHERE id = NEW.id; END;
CREATE TRIGGER srb_foreign_insert AFTER INSERT ON session_runtime_bindings
  WHEN NEW.revision = 0
  BEGIN UPDATE session_runtime_bindings SET revision = 1, foreign_write = 1 WHERE id = NEW.id; END;
CREATE TRIGGER srb_quarantine_sticky BEFORE UPDATE ON session_runtime_bindings
  WHEN OLD.foreign_write = 1 AND NEW.foreign_write IS NOT 1
   AND NOT EXISTS (SELECT 1 FROM session_quarantine_clearances c
        WHERE c.table_name = 'session_runtime_bindings' AND c.row_id = OLD.id AND c.row_generation = ''
          AND c.cleared_revision = OLD.revision)
  BEGIN SELECT RAISE(ABORT, 'schema17: quarantine is sticky'); END;
-- bindings: issuance is all-or-none (R5-2)
CREATE TRIGGER srb_issuance_shape_insert BEFORE INSERT ON session_runtime_bindings
  WHEN NOT ((NEW.pending_op_id IS NULL AND NEW.pending_op_kind IS NULL AND NEW.pending_op_vmid IS NULL
             AND NEW.pending_op_issued_at IS NULL AND NEW.pending_op_issued_revision IS NULL
             AND NEW.pending_task_upid IS NULL)
         OR (NEW.pending_op_id IS NOT NULL AND NEW.pending_op_kind IS NOT NULL AND NEW.pending_op_vmid IS NOT NULL
             AND NEW.pending_op_issued_at IS NOT NULL AND NEW.pending_op_issued_revision IS NOT NULL
             AND NEW.pending_operation <> ''))
  BEGIN SELECT RAISE(ABORT, 'schema17: issuance is all-or-none'); END;
CREATE TRIGGER srb_issuance_shape_update BEFORE UPDATE ON session_runtime_bindings
  WHEN NOT ((NEW.pending_op_id IS NULL AND NEW.pending_op_kind IS NULL AND NEW.pending_op_vmid IS NULL
             AND NEW.pending_op_issued_at IS NULL AND NEW.pending_op_issued_revision IS NULL
             AND NEW.pending_task_upid IS NULL)
         OR (NEW.pending_op_id IS NOT NULL AND NEW.pending_op_kind IS NOT NULL AND NEW.pending_op_vmid IS NOT NULL
             AND NEW.pending_op_issued_at IS NOT NULL AND NEW.pending_op_issued_revision IS NOT NULL
             AND NEW.pending_operation <> ''))
  BEGIN SELECT RAISE(ABORT, 'schema17: issuance is all-or-none'); END;
-- bindings: an open issuance and its context are immutable; a recorded UPID is set once
CREATE TRIGGER srb_issuance_immutable BEFORE UPDATE ON session_runtime_bindings
  WHEN OLD.pending_op_id IS NOT NULL AND NEW.pending_op_id IS NOT NULL
   AND (NEW.pending_op_id IS NOT OLD.pending_op_id OR NEW.pending_op_kind IS NOT OLD.pending_op_kind
        OR NEW.pending_op_vmid IS NOT OLD.pending_op_vmid OR NEW.pending_op_issued_at IS NOT OLD.pending_op_issued_at
        OR NEW.pending_op_issued_revision IS NOT OLD.pending_op_issued_revision
        OR NEW.pending_operation IS NOT OLD.pending_operation OR NEW.generation IS NOT OLD.generation
        OR NEW.vmid IS NOT OLD.vmid
        OR (OLD.pending_task_upid IS NOT NULL AND NEW.pending_task_upid IS NOT OLD.pending_task_upid))
  BEGIN SELECT RAISE(ABORT, 'schema17: issuance record is immutable'); END;
-- bindings: an open issuance is cleared only against its settlement row at the current revision, never when quarantined
CREATE TRIGGER srb_issuance_settled BEFORE UPDATE ON session_runtime_bindings
  WHEN OLD.pending_op_id IS NOT NULL AND NEW.pending_op_id IS NULL
   AND (OLD.foreign_write <> 0 OR NOT EXISTS (SELECT 1 FROM session_op_settlements s
        WHERE s.op_id = OLD.pending_op_id AND s.table_name = 'session_runtime_bindings'
          AND s.row_id = OLD.id AND s.row_generation = OLD.generation
          AND s.kind = OLD.pending_op_kind AND s.vmid = OLD.pending_op_vmid
          AND s.issued_revision = OLD.pending_op_issued_revision AND s.settled_revision = OLD.revision
          AND s.upid IS OLD.pending_task_upid))
  BEGIN SELECT RAISE(ABORT, 'schema17: issuance cleared without matching settlement'); END;
CREATE TRIGGER srb_issuance_no_delete BEFORE DELETE ON session_runtime_bindings
  WHEN OLD.pending_op_id IS NOT NULL
  BEGIN SELECT RAISE(ABORT, 'schema17: open issuance cannot be deleted'); END;
-- bindings: create completes only in the write that settles its config as succeeded (R5-3)
CREATE TRIGGER srb_create_needs_config BEFORE UPDATE ON session_runtime_bindings
  WHEN NEW.revision <> OLD.revision AND OLD.pending_operation = 'create'
   AND NEW.pending_operation <> 'create' AND NEW.state <> 'FAILED'
   AND NOT (OLD.pending_op_kind IS 'config' AND NEW.pending_op_id IS NULL
        AND EXISTS (SELECT 1 FROM session_op_settlements s
                    WHERE s.op_id = OLD.pending_op_id AND s.outcome = 'succeeded'))
  BEGIN SELECT RAISE(ABORT, 'schema17: create completes only through a settled config'); END;
-- replacement rows: pre-17 writer detection and sticky quarantine
CREATE TRIGGER srr_foreign_open_op BEFORE UPDATE ON session_runtime_replacements
  WHEN NEW.revision = OLD.revision AND OLD.phase_op_id IS NOT NULL
  BEGIN SELECT RAISE(ABORT, 'schema17: open operation; pre-17 writer refused'); END;
CREATE TRIGGER srr_foreign_mark AFTER UPDATE ON session_runtime_replacements
  WHEN NEW.revision = OLD.revision
  BEGIN UPDATE session_runtime_replacements SET revision = OLD.revision + 1, foreign_write = 1
        WHERE runtime_binding_id = NEW.runtime_binding_id AND target_generation = NEW.target_generation; END;
CREATE TRIGGER srr_foreign_insert AFTER INSERT ON session_runtime_replacements
  WHEN NEW.revision = 0
  BEGIN UPDATE session_runtime_replacements SET revision = 1, foreign_write = 1
        WHERE runtime_binding_id = NEW.runtime_binding_id AND target_generation = NEW.target_generation; END;
CREATE TRIGGER srr_quarantine_sticky BEFORE UPDATE ON session_runtime_replacements
  WHEN OLD.foreign_write = 1 AND NEW.foreign_write IS NOT 1
   AND NOT EXISTS (SELECT 1 FROM session_quarantine_clearances c
        WHERE c.table_name = 'session_runtime_replacements' AND c.row_id = OLD.runtime_binding_id
          AND c.row_generation = OLD.target_generation AND c.cleared_revision = OLD.revision)
  BEGIN SELECT RAISE(ABORT, 'schema17: quarantine is sticky'); END;
-- replacement rows: phase issuance is all-or-none and only in an INTENT row in a request phase
CREATE TRIGGER srr_issuance_shape_insert BEFORE INSERT ON session_runtime_replacements
  WHEN NOT ((NEW.phase_op_id IS NULL AND NEW.phase_op_kind IS NULL AND NEW.phase_target_vmid IS NULL
             AND NEW.phase_op_issued_at IS NULL AND NEW.phase_op_issued_revision IS NULL
             AND NEW.phase_task_upid IS NULL)
         OR (NEW.phase_op_id IS NOT NULL AND NEW.phase_op_kind IS NOT NULL AND NEW.phase_target_vmid IS NOT NULL
             AND NEW.phase_op_issued_at IS NOT NULL AND NEW.phase_op_issued_revision IS NOT NULL
             AND NEW.state = 'INTENT' AND NEW.phase IN ('clone_requested', 'move_requested', 'destroy_requested')))
  BEGIN SELECT RAISE(ABORT, 'schema17: issuance is all-or-none'); END;
CREATE TRIGGER srr_issuance_shape_update BEFORE UPDATE ON session_runtime_replacements
  WHEN NOT ((NEW.phase_op_id IS NULL AND NEW.phase_op_kind IS NULL AND NEW.phase_target_vmid IS NULL
             AND NEW.phase_op_issued_at IS NULL AND NEW.phase_op_issued_revision IS NULL
             AND NEW.phase_task_upid IS NULL)
         OR (NEW.phase_op_id IS NOT NULL AND NEW.phase_op_kind IS NOT NULL AND NEW.phase_target_vmid IS NOT NULL
             AND NEW.phase_op_issued_at IS NOT NULL AND NEW.phase_op_issued_revision IS NOT NULL
             AND NEW.state = 'INTENT' AND NEW.phase IN ('clone_requested', 'move_requested', 'destroy_requested')))
  BEGIN SELECT RAISE(ABORT, 'schema17: issuance is all-or-none'); END;
CREATE TRIGGER srr_issuance_immutable BEFORE UPDATE ON session_runtime_replacements
  WHEN OLD.phase_op_id IS NOT NULL AND NEW.phase_op_id IS NOT NULL
   AND (NEW.phase_op_id IS NOT OLD.phase_op_id OR NEW.phase_op_kind IS NOT OLD.phase_op_kind
        OR NEW.phase_target_vmid IS NOT OLD.phase_target_vmid OR NEW.phase_op_issued_at IS NOT OLD.phase_op_issued_at
        OR NEW.phase_op_issued_revision IS NOT OLD.phase_op_issued_revision
        OR NEW.phase IS NOT OLD.phase OR NEW.state IS NOT OLD.state
        OR (OLD.phase_task_upid IS NOT NULL AND NEW.phase_task_upid IS NOT OLD.phase_task_upid))
  BEGIN SELECT RAISE(ABORT, 'schema17: issuance record is immutable'); END;
CREATE TRIGGER srr_issuance_settled BEFORE UPDATE ON session_runtime_replacements
  WHEN OLD.phase_op_id IS NOT NULL AND NEW.phase_op_id IS NULL
   AND (OLD.foreign_write <> 0 OR NOT EXISTS (SELECT 1 FROM session_op_settlements s
        WHERE s.op_id = OLD.phase_op_id AND s.table_name = 'session_runtime_replacements'
          AND s.row_id = OLD.runtime_binding_id AND s.row_generation = OLD.target_generation
          AND s.kind = OLD.phase_op_kind AND s.vmid = OLD.phase_target_vmid
          AND s.issued_revision = OLD.phase_op_issued_revision AND s.settled_revision = OLD.revision
          AND s.upid IS OLD.phase_task_upid))
  BEGIN SELECT RAISE(ABORT, 'schema17: issuance cleared without matching settlement'); END;
-- replacement rows: leaving a request phase, or completing, needs an issuance settled as succeeded in the same write (R5-3)
CREATE TRIGGER srr_phase_needs_settlement BEFORE UPDATE ON session_runtime_replacements
  WHEN NEW.revision <> OLD.revision
   AND OLD.phase IN ('clone_requested', 'move_requested', 'destroy_requested')
   AND (NEW.phase IS NOT OLD.phase OR NEW.state IS NOT OLD.state)
   AND NOT (OLD.phase_op_id IS NOT NULL AND NEW.phase_op_id IS NULL
        AND EXISTS (SELECT 1 FROM session_op_settlements s
                    WHERE s.op_id = OLD.phase_op_id AND s.outcome = 'succeeded'))
  BEGIN SELECT RAISE(ABORT, 'schema17: replacement phase advances only through a settled request'); END;
-- END R5 LITERAL SCHEMA-17 ISSUANCE SET
