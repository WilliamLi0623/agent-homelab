-- BEGIN R5-A2 LITERAL AMENDMENT SET
-- C6: a VMID whose network release may still be in flight is held in an append-only log
CREATE TABLE session_net_holds (
  runtime_binding_id TEXT NOT NULL, generation TEXT NOT NULL, seq INTEGER NOT NULL CHECK (seq >= 1),
  vmid INTEGER NOT NULL CHECK (vmid BETWEEN 4000 AND 4999), created_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (runtime_binding_id, generation, seq)) WITHOUT ROWID;
CREATE TABLE session_net_hold_releases (
  runtime_binding_id TEXT NOT NULL, generation TEXT NOT NULL, seq INTEGER NOT NULL, released_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (runtime_binding_id, generation, seq)) WITHOUT ROWID;
-- backfill of holds that predate schema 17 (runs once, before the triggers below)
INSERT INTO session_net_holds (runtime_binding_id, generation, seq, vmid)
  SELECT b.id, b.generation, 1, b.vmid FROM session_runtime_bindings b
    JOIN session_bootstrap_checkpoints c ON c.runtime_binding_id = b.id AND c.generation = b.generation
   WHERE c.stage = 'network_enabled' AND c.status <> 'COMPLETE' AND b.vmid IS NOT NULL
  UNION SELECT h.runtime_binding_id, h.generation, 1, h.vmid FROM session_runtime_binding_history h
    JOIN session_bootstrap_checkpoints c ON c.runtime_binding_id = h.runtime_binding_id AND c.generation = h.generation
   WHERE c.stage = 'network_enabled' AND c.status <> 'COMPLETE'
  UNION SELECT r.runtime_binding_id, r.source_generation, 1, r.vmid FROM session_runtime_replacements r
    JOIN session_bootstrap_checkpoints c ON c.runtime_binding_id = r.runtime_binding_id AND c.generation = r.source_generation
   WHERE c.stage = 'network_enabled' AND c.status <> 'COMPLETE'
  UNION SELECT r.runtime_binding_id, r.target_generation, 1, r.target_vmid FROM session_runtime_replacements r
    JOIN session_bootstrap_checkpoints c ON c.runtime_binding_id = r.runtime_binding_id AND c.generation = r.target_generation
   WHERE c.stage = 'network_enabled' AND c.status <> 'COMPLETE' AND r.target_vmid IS NOT NULL;
-- preflight: an unresolved network checkpoint that no mapping could turn into a hold aborts the migration (an operator resolves it first)
CREATE TEMP TABLE session_net_hold_backfill_check (unmapped INTEGER NOT NULL CHECK (unmapped = 0));
INSERT INTO session_net_hold_backfill_check
  SELECT count(*) FROM session_bootstrap_checkpoints c
   WHERE c.stage = 'network_enabled' AND c.status <> 'COMPLETE'
     AND NOT EXISTS (SELECT 1 FROM session_net_holds h WHERE h.runtime_binding_id = c.runtime_binding_id AND h.generation = c.generation);
DROP TABLE session_net_hold_backfill_check;
CREATE VIEW session_vmid_net_holds AS
  SELECT h.vmid AS vmid, h.runtime_binding_id AS runtime_binding_id, h.generation AS generation, h.seq AS seq
    FROM session_net_holds h
   WHERE NOT EXISTS (SELECT 1 FROM session_net_hold_releases r
                      WHERE r.runtime_binding_id = h.runtime_binding_id AND r.generation = h.generation AND r.seq = h.seq);
CREATE TRIGGER snh_no_replace_insert BEFORE INSERT ON session_net_holds
  WHEN EXISTS (SELECT 1 FROM session_net_holds h WHERE h.runtime_binding_id = NEW.runtime_binding_id
                AND h.generation = NEW.generation AND h.seq = NEW.seq)
  BEGIN SELECT RAISE(ABORT, 'schema17: a hold is written once, never replaced'); END;
CREATE TRIGGER snh_names_mapping_insert BEFORE INSERT ON session_net_holds
  WHEN EXISTS (SELECT 1 FROM session_net_holds h WHERE h.runtime_binding_id = NEW.runtime_binding_id
                AND h.generation = NEW.generation AND h.vmid <> NEW.vmid)
    OR EXISTS (SELECT 1 FROM session_runtime_bindings b WHERE b.id = NEW.runtime_binding_id AND b.generation = NEW.generation AND b.vmid IS NOT NEW.vmid)
    OR EXISTS (SELECT 1 FROM session_runtime_binding_history y WHERE y.runtime_binding_id = NEW.runtime_binding_id AND y.generation = NEW.generation AND y.vmid <> NEW.vmid)
    OR EXISTS (SELECT 1 FROM session_runtime_replacements r WHERE r.runtime_binding_id = NEW.runtime_binding_id
                AND ((r.source_generation = NEW.generation AND r.vmid <> NEW.vmid)
                  OR (r.target_generation = NEW.generation AND r.target_vmid IS NOT NULL AND r.target_vmid <> NEW.vmid)))
    OR NOT (EXISTS (SELECT 1 FROM session_runtime_bindings b WHERE b.id = NEW.runtime_binding_id AND b.generation = NEW.generation AND b.vmid = NEW.vmid)
         OR EXISTS (SELECT 1 FROM session_runtime_binding_history y WHERE y.runtime_binding_id = NEW.runtime_binding_id AND y.generation = NEW.generation AND y.vmid = NEW.vmid)
         OR EXISTS (SELECT 1 FROM session_runtime_replacements r WHERE r.runtime_binding_id = NEW.runtime_binding_id
                     AND ((r.source_generation = NEW.generation AND r.vmid = NEW.vmid) OR (r.target_generation = NEW.generation AND r.target_vmid = NEW.vmid))))
  BEGIN SELECT RAISE(ABORT, 'schema17: a hold names an existing binding, history or replacement mapping'); END;
CREATE TRIGGER snh_immutable_update BEFORE UPDATE ON session_net_holds
  BEGIN SELECT RAISE(ABORT, 'schema17: holds are append-only'); END;
CREATE TRIGGER snh_immutable_delete BEFORE DELETE ON session_net_holds
  BEGIN SELECT RAISE(ABORT, 'schema17: holds are append-only'); END;
CREATE TRIGGER snhr_needs_complete BEFORE INSERT ON session_net_hold_releases
  WHEN NOT EXISTS (SELECT 1 FROM session_net_holds h
                    JOIN session_bootstrap_checkpoints c ON c.runtime_binding_id = h.runtime_binding_id AND c.generation = h.generation
                   WHERE h.runtime_binding_id = NEW.runtime_binding_id AND h.generation = NEW.generation AND h.seq = NEW.seq
                     AND c.stage = 'network_enabled' AND c.status = 'COMPLETE')
  BEGIN SELECT RAISE(ABORT, 'schema17: a hold is released only by a COMPLETE network checkpoint'); END;
CREATE TRIGGER snhr_no_replace_insert BEFORE INSERT ON session_net_hold_releases
  WHEN EXISTS (SELECT 1 FROM session_net_hold_releases r WHERE r.runtime_binding_id = NEW.runtime_binding_id
                AND r.generation = NEW.generation AND r.seq = NEW.seq)
  BEGIN SELECT RAISE(ABORT, 'schema17: a release is written once, never replaced'); END;
CREATE TRIGGER snhr_immutable_update BEFORE UPDATE ON session_net_hold_releases
  BEGIN SELECT RAISE(ABORT, 'schema17: hold releases are append-only'); END;
CREATE TRIGGER snhr_immutable_delete BEFORE DELETE ON session_net_hold_releases
  BEGIN SELECT RAISE(ABORT, 'schema17: hold releases are append-only'); END;
CREATE TRIGGER snc_hold_needs_binding_insert BEFORE INSERT ON session_bootstrap_checkpoints
  WHEN NEW.stage = 'network_enabled' AND NEW.status <> 'COMPLETE'
   AND NOT EXISTS (SELECT 1 FROM session_runtime_bindings b
                    WHERE b.id = NEW.runtime_binding_id AND b.generation = NEW.generation AND b.vmid IS NOT NULL)
  BEGIN SELECT RAISE(ABORT, 'schema17: a network checkpoint needs its binding generation and VMID'); END;
CREATE TRIGGER snc_hold_needs_binding_update BEFORE UPDATE ON session_bootstrap_checkpoints
  WHEN NEW.stage = 'network_enabled' AND NEW.status <> 'COMPLETE'
   AND NOT (OLD.stage = 'network_enabled' AND OLD.runtime_binding_id IS NEW.runtime_binding_id AND OLD.generation IS NEW.generation)
   AND NOT EXISTS (SELECT 1 FROM session_runtime_bindings b
                    WHERE b.id = NEW.runtime_binding_id AND b.generation = NEW.generation AND b.vmid IS NOT NULL)
  BEGIN SELECT RAISE(ABORT, 'schema17: a network checkpoint needs its binding generation and VMID'); END;
CREATE TRIGGER snc_hold_open_insert AFTER INSERT ON session_bootstrap_checkpoints
  WHEN NEW.stage = 'network_enabled' AND NEW.status <> 'COMPLETE'
  BEGIN
    INSERT INTO session_net_holds (runtime_binding_id, generation, seq, vmid)
      SELECT b.id, b.generation,
             COALESCE((SELECT max(h.seq) FROM session_net_holds h WHERE h.runtime_binding_id = b.id AND h.generation = b.generation), 0) + 1,
             b.vmid
        FROM session_runtime_bindings b
       WHERE b.id = NEW.runtime_binding_id AND b.generation = NEW.generation
         AND NOT EXISTS (SELECT 1 FROM session_vmid_net_holds v WHERE v.runtime_binding_id = b.id AND v.generation = b.generation);
  END;
CREATE TRIGGER snc_hold_open_update AFTER UPDATE ON session_bootstrap_checkpoints
  WHEN NEW.stage = 'network_enabled' AND NEW.status <> 'COMPLETE'
   AND NOT EXISTS (SELECT 1 FROM session_vmid_net_holds v
                    WHERE v.runtime_binding_id = NEW.runtime_binding_id AND v.generation = NEW.generation)
  BEGIN
    INSERT INTO session_net_holds (runtime_binding_id, generation, seq, vmid)
      SELECT b.id, b.generation,
             COALESCE((SELECT max(h.seq) FROM session_net_holds h WHERE h.runtime_binding_id = b.id AND h.generation = b.generation), 0) + 1,
             b.vmid
        FROM session_runtime_bindings b
       WHERE b.id = NEW.runtime_binding_id AND b.generation = NEW.generation
         AND NOT EXISTS (SELECT 1 FROM session_vmid_net_holds v WHERE v.runtime_binding_id = b.id AND v.generation = b.generation);
  END;
CREATE TRIGGER snc_complete_never_reopens BEFORE UPDATE ON session_bootstrap_checkpoints
  WHEN OLD.stage = 'network_enabled' AND OLD.status = 'COMPLETE' AND NEW.status <> 'COMPLETE'
  BEGIN SELECT RAISE(ABORT, 'schema17: a COMPLETE network checkpoint is never reopened'); END;
CREATE TRIGGER snc_hold_release AFTER UPDATE ON session_bootstrap_checkpoints
  WHEN OLD.stage = 'network_enabled' AND OLD.status <> 'COMPLETE' AND NEW.stage = 'network_enabled' AND NEW.status = 'COMPLETE'
   AND NEW.runtime_binding_id IS OLD.runtime_binding_id AND NEW.generation IS OLD.generation
  BEGIN
    INSERT INTO session_net_hold_releases (runtime_binding_id, generation, seq)
      SELECT h.runtime_binding_id, h.generation, h.seq FROM session_net_holds h
       WHERE h.runtime_binding_id = NEW.runtime_binding_id AND h.generation = NEW.generation
         AND NOT EXISTS (SELECT 1 FROM session_net_hold_releases r
                          WHERE r.runtime_binding_id = h.runtime_binding_id AND r.generation = h.generation AND r.seq = h.seq);
  END;
CREATE TRIGGER srb_release_net_hold BEFORE UPDATE ON session_runtime_bindings
  WHEN ((NEW.state = 'DELETED' AND OLD.state IS NOT 'DELETED')
        OR NEW.id IS NOT OLD.id OR NEW.generation IS NOT OLD.generation OR NEW.vmid IS NOT OLD.vmid)
   AND EXISTS (SELECT 1 FROM session_vmid_net_holds h WHERE h.runtime_binding_id = OLD.id AND h.generation IS OLD.generation)
  BEGIN SELECT RAISE(ABORT, 'schema17: the VMID is held while the network release is unresolved'); END;
CREATE TRIGGER srb_delete_net_hold BEFORE DELETE ON session_runtime_bindings
  WHEN EXISTS (SELECT 1 FROM session_vmid_net_holds h WHERE h.runtime_binding_id = OLD.id AND h.generation IS OLD.generation)
  BEGIN SELECT RAISE(ABORT, 'schema17: the VMID is held while the network release is unresolved'); END;
CREATE TRIGGER srb_reserve_net_hold_insert BEFORE INSERT ON session_runtime_bindings
  WHEN NEW.vmid IS NOT NULL AND NEW.vmid IN (SELECT vmid FROM session_vmid_net_holds)
  BEGIN SELECT RAISE(ABORT, 'schema17: a held VMID cannot be reserved'); END;
CREATE TRIGGER srb_reserve_net_hold_update BEFORE UPDATE ON session_runtime_bindings
  WHEN NEW.vmid IS NOT NULL
   AND EXISTS (SELECT 1 FROM session_vmid_net_holds h WHERE h.vmid = NEW.vmid
                AND NOT (h.runtime_binding_id = NEW.id AND h.generation IS NEW.generation))
  BEGIN SELECT RAISE(ABORT, 'schema17: a held VMID cannot be reserved'); END;
CREATE TRIGGER srb_held_vmid_frozen_insert BEFORE INSERT ON session_runtime_bindings
  WHEN EXISTS (SELECT 1 FROM session_net_holds h WHERE h.runtime_binding_id = NEW.id AND h.generation IS NEW.generation AND h.vmid IS NOT NEW.vmid)
  BEGIN SELECT RAISE(ABORT, 'schema17: a held generation keeps its VMID'); END;
CREATE TRIGGER srb_held_vmid_frozen_update BEFORE UPDATE ON session_runtime_bindings
  WHEN EXISTS (SELECT 1 FROM session_net_holds h WHERE h.runtime_binding_id = NEW.id AND h.generation IS NEW.generation AND h.vmid IS NOT NEW.vmid)
  BEGIN SELECT RAISE(ABORT, 'schema17: a held generation keeps its VMID'); END;
CREATE TRIGGER srb_reactivate_net_hold BEFORE UPDATE ON session_runtime_bindings
  WHEN OLD.state = 'DELETED' AND NEW.state IS NOT 'DELETED' AND NEW.vmid IS NOT NULL
   AND NEW.vmid IN (SELECT vmid FROM session_vmid_net_holds)
  BEGIN SELECT RAISE(ABORT, 'schema17: a held VMID cannot be reserved'); END;
CREATE TRIGGER srr_reserve_net_hold_insert BEFORE INSERT ON session_runtime_replacements
  WHEN NEW.target_vmid IS NOT NULL
   AND EXISTS (SELECT 1 FROM session_vmid_net_holds h WHERE h.vmid = NEW.target_vmid
                AND NOT (h.runtime_binding_id = NEW.runtime_binding_id AND h.generation = NEW.target_generation))
  BEGIN SELECT RAISE(ABORT, 'schema17: a held VMID cannot be reserved'); END;
CREATE TRIGGER srr_reserve_net_hold_update BEFORE UPDATE ON session_runtime_replacements
  WHEN NEW.target_vmid IS NOT NULL AND NEW.target_vmid IS NOT OLD.target_vmid
   AND EXISTS (SELECT 1 FROM session_vmid_net_holds h WHERE h.vmid = NEW.target_vmid
                AND NOT (h.runtime_binding_id = NEW.runtime_binding_id AND h.generation = NEW.target_generation))
  BEGIN SELECT RAISE(ABORT, 'schema17: a held VMID cannot be reserved'); END;
-- C8: a login runs only on a STARTING epoch with no intent, thread or stray
DROP TRIGGER se_login_fence_set;
CREATE TRIGGER se_login_fence_set BEFORE UPDATE ON session_epochs
  WHEN OLD.login_fence_generation IS NULL AND NEW.login_fence_generation IS NOT NULL
   AND NOT (NEW.state = 'STARTING' AND NEW.thread_start_intent_at IS NULL
        AND NEW.provider_thread_id IS NULL AND NEW.thread_start_stray_thread_id IS NULL
        AND EXISTS (SELECT 1 FROM session_runtime_bindings b
                    WHERE b.epoch_id = NEW.id AND b.generation = NEW.login_fence_generation
                      AND b.vmid = NEW.login_fence_vmid AND b.revision = NEW.login_fence_binding_revision
                      AND b.state = 'READY' AND b.pending_operation = '' AND b.pending_op_id IS NULL
                      AND b.foreign_write = 0))
  BEGIN SELECT RAISE(ABORT, 'schema17: a login fence is set only against the READY binding tuple of an unpinned STARTING epoch'); END;
CREATE TRIGGER se_login_fence_pins BEFORE UPDATE ON session_epochs
  WHEN NEW.login_fence_generation IS NOT NULL
   AND ((NEW.thread_start_intent_at IS NOT NULL AND OLD.thread_start_intent_at IS NULL)
        OR (NEW.provider_thread_id IS NOT NULL AND OLD.provider_thread_id IS NULL)
        OR (NEW.thread_start_stray_thread_id IS NOT NULL AND OLD.thread_start_stray_thread_id IS NULL)
        OR (NEW.state IN ('ACTIVE', 'UNKNOWN') AND NEW.state IS NOT OLD.state))
  BEGIN SELECT RAISE(ABORT, 'schema17: no thread intent, thread or activation while a login fence is set'); END;
-- END R5-A2 LITERAL AMENDMENT SET
