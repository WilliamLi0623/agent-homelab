-- BEGIN R5-A1 LITERAL AMENDMENT SET
ALTER TABLE session_runtime_bindings ADD COLUMN tail_op_id TEXT;
ALTER TABLE session_epochs ADD COLUMN login_fence_generation TEXT;
ALTER TABLE session_epochs ADD COLUMN login_fence_vmid INTEGER;
ALTER TABLE session_epochs ADD COLUMN login_fence_binding_revision INTEGER;
CREATE TABLE session_login_fence_clearances (
  epoch_id TEXT NOT NULL, generation TEXT NOT NULL, vmid INTEGER NOT NULL,
  binding_revision INTEGER NOT NULL, cleared_epoch_revision INTEGER NOT NULL,
  reason TEXT NOT NULL CHECK (reason IN ('clean_end', 'fenced_stop', 'operator')),
  actor TEXT NOT NULL, cleared_at TEXT NOT NULL,
  PRIMARY KEY (epoch_id, generation, vmid, binding_revision, cleared_epoch_revision));
CREATE TRIGGER slfc_insert_only_update BEFORE UPDATE ON session_login_fence_clearances
  BEGIN SELECT RAISE(ABORT, 'schema17: login fence clearances are insert-only'); END;
CREATE TRIGGER slfc_insert_only_delete BEFORE DELETE ON session_login_fence_clearances
  BEGIN SELECT RAISE(ABORT, 'schema17: login fence clearances are insert-only'); END;
-- C1: a replaced generation leaves create only through exactly linked evidence
DROP TRIGGER srb_create_needs_config;
CREATE TRIGGER srb_create_needs_config BEFORE UPDATE ON session_runtime_bindings
  WHEN NEW.revision <> OLD.revision AND OLD.pending_operation = 'create'
   AND NEW.pending_operation <> 'create' AND NEW.state <> 'FAILED'
   AND NOT (OLD.pending_op_kind IS 'config' AND NEW.pending_op_id IS NULL
        AND EXISTS (SELECT 1 FROM session_op_settlements s
                    WHERE s.op_id = OLD.pending_op_id AND s.outcome = 'succeeded'))
   AND NOT (OLD.pending_op_id IS NULL AND NEW.pending_op_id IS NULL
        AND OLD.foreign_write = 0
        AND OLD.state IN ('CREATING', 'UNKNOWN') AND NEW.state = 'STARTING' AND NEW.pending_operation = 'start'
        AND NEW.generation IS OLD.generation AND NEW.vmid IS OLD.vmid
        AND NOT EXISTS (SELECT 1 FROM session_op_settlements b
                        WHERE b.table_name = 'session_runtime_bindings' AND b.row_id = OLD.id
                          AND b.row_generation = OLD.generation)
        AND EXISTS (SELECT 1 FROM session_runtime_replacements r
                    JOIN session_op_settlements s
                      ON s.table_name = 'session_runtime_replacements'
                     AND s.row_id = r.runtime_binding_id AND s.row_generation = r.target_generation
                    WHERE r.runtime_binding_id = OLD.id AND r.target_generation = OLD.generation
                      AND r.state = 'COMPLETE' AND r.foreign_write = 0 AND r.phase_op_id IS NULL
                      AND r.target_vmid = OLD.vmid
                      AND s.kind = 'config' AND s.outcome = 'succeeded' AND s.vmid = OLD.vmid))
  BEGIN SELECT RAISE(ABORT, 'schema17: create completes only through a settled config'); END;
-- C3: settled-tail lineage marker
CREATE TRIGGER srb_tail_insert_none BEFORE INSERT ON session_runtime_bindings
  WHEN NEW.tail_op_id IS NOT NULL
  BEGIN SELECT RAISE(ABORT, 'schema17: a tail marker is never inserted'); END;
CREATE TRIGGER srb_tail_origin BEFORE UPDATE ON session_runtime_bindings
  WHEN NEW.tail_op_id IS NOT NULL AND NEW.tail_op_id IS NOT OLD.tail_op_id
   AND NOT (OLD.pending_op_id IS NOT NULL AND NEW.pending_op_id IS NULL AND NEW.tail_op_id = OLD.pending_op_id)
  BEGIN SELECT RAISE(ABORT, 'schema17: a tail marker names only the issuance this write settles'); END;
CREATE TRIGGER srb_tail_match BEFORE UPDATE ON session_runtime_bindings
  WHEN NEW.tail_op_id IS NOT NULL
   AND NOT (NEW.pending_operation <> '' AND NEW.pending_op_id IS NULL
        AND EXISTS (SELECT 1 FROM session_op_settlements s
                    WHERE s.op_id = NEW.tail_op_id AND s.table_name = 'session_runtime_bindings'
                      AND s.row_id = NEW.id AND s.row_generation = NEW.generation
                      AND s.vmid = NEW.vmid AND s.outcome = 'succeeded'
                      AND s.settled_revision < NEW.revision))
  BEGIN SELECT RAISE(ABORT, 'schema17: a tail marker needs the settled ledger row of the current tuple'); END;
CREATE TRIGGER srb_tail_frozen BEFORE UPDATE ON session_runtime_bindings
  WHEN OLD.tail_op_id IS NOT NULL AND NEW.tail_op_id IS NOT NULL
   AND (NEW.tail_op_id IS NOT OLD.tail_op_id OR NEW.pending_operation IS NOT OLD.pending_operation
        OR NEW.generation IS NOT OLD.generation OR NEW.vmid IS NOT OLD.vmid)
  BEGIN SELECT RAISE(ABORT, 'schema17: a tail marker and its tuple are immutable'); END;
-- settled_tail(op), the recovery predicate (a query, shown here so the probe runs the same text):
-- SELECT 1 FROM session_runtime_bindings b JOIN session_op_settlements s ON s.op_id = b.tail_op_id
--  WHERE b.id = ?1 AND b.pending_operation = ?2 AND b.pending_op_id IS NULL AND b.foreign_write = 0
--    AND s.table_name = 'session_runtime_bindings' AND s.row_id = b.id AND s.row_generation = b.generation
--    AND s.vmid = b.vmid AND s.outcome = 'succeeded'
--    AND s.kind = CASE b.pending_operation WHEN 'start' THEN 'start' WHEN 'stop' THEN 'stop' WHEN 'delete' THEN 'destroy' END
-- C6: a destroy is held while the network release of that guest may still be in flight
CREATE TRIGGER srb_destroy_net_hold BEFORE UPDATE ON session_runtime_bindings
  WHEN OLD.pending_op_id IS NULL AND NEW.pending_op_id IS NOT NULL AND NEW.pending_op_kind = 'destroy'
   AND EXISTS (SELECT 1 FROM session_bootstrap_checkpoints c
               WHERE c.runtime_binding_id = NEW.id AND c.generation = NEW.generation
                 AND c.stage = 'network_enabled' AND c.status <> 'COMPLETE')
  BEGIN SELECT RAISE(ABORT, 'schema17: destroy is held while the network release is unresolved'); END;
CREATE TRIGGER srr_destroy_net_hold BEFORE UPDATE ON session_runtime_replacements
  WHEN OLD.phase_op_id IS NULL AND NEW.phase_op_id IS NOT NULL AND NEW.phase_op_kind = 'destroy'
   AND EXISTS (SELECT 1 FROM session_bootstrap_checkpoints c
               WHERE c.runtime_binding_id = NEW.runtime_binding_id AND c.generation = NEW.source_generation
                 AND c.stage = 'network_enabled' AND c.status <> 'COMPLETE')
  BEGIN SELECT RAISE(ABORT, 'schema17: destroy is held while the network release is unresolved'); END;
-- C8: durable, tuple-exact login fence
CREATE TRIGGER se_login_fence_shape_insert BEFORE INSERT ON session_epochs
  WHEN NOT (NEW.login_fence_generation IS NULL AND NEW.login_fence_vmid IS NULL AND NEW.login_fence_binding_revision IS NULL)
  BEGIN SELECT RAISE(ABORT, 'schema17: a login fence is never inserted'); END;
CREATE TRIGGER se_login_fence_shape_update BEFORE UPDATE ON session_epochs
  WHEN NOT ((NEW.login_fence_generation IS NULL AND NEW.login_fence_vmid IS NULL AND NEW.login_fence_binding_revision IS NULL)
         OR (NEW.login_fence_generation IS NOT NULL AND NEW.login_fence_vmid IS NOT NULL
             AND NEW.login_fence_binding_revision IS NOT NULL))
  BEGIN SELECT RAISE(ABORT, 'schema17: login fence is all-or-none'); END;
CREATE TRIGGER se_login_fence_set BEFORE UPDATE ON session_epochs
  WHEN OLD.login_fence_generation IS NULL AND NEW.login_fence_generation IS NOT NULL
   AND NOT (NEW.state IN ('STARTING', 'ACTIVE')
        AND EXISTS (SELECT 1 FROM session_runtime_bindings b
                    WHERE b.epoch_id = NEW.id AND b.generation = NEW.login_fence_generation
                      AND b.vmid = NEW.login_fence_vmid AND b.revision = NEW.login_fence_binding_revision
                      AND b.state = 'READY' AND b.pending_operation = '' AND b.pending_op_id IS NULL
                      AND b.foreign_write = 0))
  BEGIN SELECT RAISE(ABORT, 'schema17: a login fence is set only against the READY binding tuple'); END;
CREATE TRIGGER se_login_fence_frozen BEFORE UPDATE ON session_epochs
  WHEN OLD.login_fence_generation IS NOT NULL AND NEW.login_fence_generation IS NOT NULL
   AND (NEW.login_fence_generation IS NOT OLD.login_fence_generation
        OR NEW.login_fence_vmid IS NOT OLD.login_fence_vmid
        OR NEW.login_fence_binding_revision IS NOT OLD.login_fence_binding_revision)
  BEGIN SELECT RAISE(ABORT, 'schema17: a login fence is immutable'); END;
CREATE TRIGGER se_login_fence_clear BEFORE UPDATE ON session_epochs
  WHEN OLD.login_fence_generation IS NOT NULL AND NEW.login_fence_generation IS NULL
   AND NOT EXISTS (SELECT 1 FROM session_login_fence_clearances c
        WHERE c.epoch_id = OLD.id AND c.generation = OLD.login_fence_generation
          AND c.vmid = OLD.login_fence_vmid AND c.binding_revision = OLD.login_fence_binding_revision
          AND c.cleared_epoch_revision = OLD.revision
          AND (c.reason = 'operator'
            OR (c.reason = 'clean_end'
                AND EXISTS (SELECT 1 FROM session_runtime_bindings b
                            WHERE b.epoch_id = OLD.id AND b.generation = c.generation AND b.vmid = c.vmid
                              AND b.foreign_write = 0))
            OR (c.reason = 'fenced_stop'
                AND EXISTS (SELECT 1 FROM session_runtime_bindings b
                            WHERE b.epoch_id = OLD.id AND b.generation = c.generation AND b.vmid = c.vmid
                              AND b.state = 'STOPPED' AND b.pending_operation = '' AND b.pending_op_id IS NULL
                              AND b.foreign_write = 0 AND b.stopped_revision > c.binding_revision))))
  BEGIN SELECT RAISE(ABORT, 'schema17: a login fence clears only with a matching clearance'); END;
CREATE TRIGGER srb_destroy_login_hold BEFORE UPDATE ON session_runtime_bindings
  WHEN OLD.pending_op_id IS NULL AND NEW.pending_op_id IS NOT NULL AND NEW.pending_op_kind = 'destroy'
   AND EXISTS (SELECT 1 FROM session_epochs e
               WHERE e.id = NEW.epoch_id AND e.login_fence_generation = NEW.generation)
  BEGIN SELECT RAISE(ABORT, 'schema17: destroy is held while a login fence is set'); END;
CREATE TRIGGER srr_destroy_login_hold BEFORE UPDATE ON session_runtime_replacements
  WHEN OLD.phase_op_id IS NULL AND NEW.phase_op_id IS NOT NULL AND NEW.phase_op_kind = 'destroy'
   AND EXISTS (SELECT 1 FROM session_epochs e
               WHERE e.id = NEW.epoch_id AND e.login_fence_generation = NEW.source_generation)
  BEGIN SELECT RAISE(ABORT, 'schema17: destroy is held while a login fence is set'); END;
-- END R5-A1 LITERAL AMENDMENT SET
