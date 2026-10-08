package store

// Migration 18 is additive. Never change the pinned schema-17 literals.
var migration18Statements = []string{
	`CREATE TABLE session_task_legacy_operations (op_id TEXT PRIMARY KEY)`,
	`INSERT INTO session_task_legacy_operations(op_id)
 SELECT pending_op_id FROM session_runtime_bindings WHERE pending_op_id IS NOT NULL
 UNION SELECT phase_op_id FROM session_runtime_replacements WHERE phase_op_id IS NOT NULL`,
	`CREATE TRIGGER stlo_immutable_update BEFORE UPDATE ON session_task_legacy_operations BEGIN SELECT RAISE(ABORT,'legacy task marker is immutable'); END`,
	`CREATE TRIGGER stlo_immutable_delete BEFORE DELETE ON session_task_legacy_operations BEGIN SELECT RAISE(ABORT,'legacy task marker is immutable'); END`,
	`CREATE TRIGGER stlo_insert_guard BEFORE INSERT ON session_task_legacy_operations WHEN
 EXISTS(SELECT 1 FROM session_task_legacy_operations WHERE op_id=NEW.op_id)
 OR EXISTS(SELECT 1 FROM session_task_legacy_operations WHERE rowid=NEW.rowid)
 BEGIN SELECT RAISE(ABORT,'legacy task marker is immutable'); END`,
	`CREATE TABLE session_task_expectations (
 op_id TEXT PRIMARY KEY, version INTEGER NOT NULL CHECK(version=1),
 table_name TEXT NOT NULL CHECK(table_name IN ('session_runtime_bindings','session_runtime_replacements')),
 row_id TEXT NOT NULL, row_generation TEXT NOT NULL, source_generation TEXT NOT NULL,
 session_id TEXT NOT NULL, epoch_id TEXT NOT NULL, kind TEXT NOT NULL,
 operation_vmid INTEGER NOT NULL CHECK(operation_vmid BETWEEN 4000 AND 4999),
 issued_revision INTEGER NOT NULL CHECK(issued_revision>0),
 node TEXT NOT NULL CHECK(node<>'' AND instr(node,':')=0),
 principal TEXT NOT NULL CHECK(principal<>'' AND instr(principal,'!')>0 AND instr(principal,'=')=0 AND instr(principal,':')=0),
  task_type TEXT NOT NULL, task_id TEXT NOT NULL,
  source_vmid INTEGER NOT NULL, target_vmid INTEGER NOT NULL,
  source_key TEXT NOT NULL, target_key TEXT NOT NULL, volume_id TEXT NOT NULL,
  source_digest TEXT NOT NULL, target_digest TEXT NOT NULL, created_at TEXT NOT NULL,
  CHECK((kind='clone' AND task_type='vzclone' AND task_id=CAST(source_vmid AS TEXT) AND source_vmid BETWEEN 3900 AND 3902 AND target_vmid=operation_vmid AND source_key='' AND target_key='' AND volume_id='' AND source_digest='' AND target_digest='')
   OR (kind IN ('start','stop','destroy') AND ((kind='start' AND task_type='vzstart') OR (kind='stop' AND task_type='vzstop') OR (kind='destroy' AND task_type='vzdestroy')) AND task_id=CAST(operation_vmid AS TEXT) AND source_vmid=operation_vmid AND target_vmid=operation_vmid AND source_key='' AND target_key='' AND volume_id='' AND source_digest='' AND target_digest='')
   OR (kind IN ('config','attach') AND task_type='' AND task_id='' AND source_vmid=operation_vmid AND target_vmid=operation_vmid AND source_key='' AND target_key='' AND volume_id='' AND source_digest='' AND target_digest='')
   OR (kind='move' AND table_name='session_runtime_replacements' AND target_vmid=operation_vmid AND task_type='move_volume' AND source_vmid<>target_vmid AND substr(volume_id,1,5)='pool:' AND source_digest<>'' AND target_digest<>''
   AND task_id=CAST(source_vmid AS TEXT)||'-'||source_key||'>'||CAST(target_vmid AS TEXT)||'-'||target_key
   AND ((substr(source_key,1,2)='mp' AND substr(source_key,3) GLOB '[0-9]*' AND substr(source_key,3) NOT GLOB '*[^0-9]*' AND substr(source_key,3)=CAST(CAST(substr(source_key,3) AS INTEGER) AS TEXT) AND CAST(substr(source_key,3) AS INTEGER) BETWEEN 0 AND 255)
    OR (substr(source_key,1,6)='unused' AND substr(source_key,7) GLOB '[0-9]*' AND substr(source_key,7) NOT GLOB '*[^0-9]*' AND substr(source_key,7)=CAST(CAST(substr(source_key,7) AS INTEGER) AS TEXT) AND CAST(substr(source_key,7) AS INTEGER) BETWEEN 0 AND 255))
   AND ((substr(target_key,1,2)='mp' AND substr(target_key,3) GLOB '[0-9]*' AND substr(target_key,3) NOT GLOB '*[^0-9]*' AND substr(target_key,3)=CAST(CAST(substr(target_key,3) AS INTEGER) AS TEXT) AND CAST(substr(target_key,3) AS INTEGER) BETWEEN 0 AND 255)
    OR (substr(target_key,1,6)='unused' AND substr(target_key,7) GLOB '[0-9]*' AND substr(target_key,7) NOT GLOB '*[^0-9]*' AND substr(target_key,7)=CAST(CAST(substr(target_key,7) AS INTEGER) AS TEXT) AND CAST(substr(target_key,7) AS INTEGER) BETWEEN 0 AND 255)))),
  FOREIGN KEY(session_id,epoch_id) REFERENCES session_epochs(session_id,id))`,
	`CREATE TRIGGER ste_immutable_update BEFORE UPDATE ON session_task_expectations BEGIN SELECT RAISE(ABORT,'task expectation is immutable'); END`,
	`CREATE TRIGGER ste_immutable_delete BEFORE DELETE ON session_task_expectations BEGIN SELECT RAISE(ABORT,'task expectation is immutable'); END`,
	`CREATE TRIGGER ste_insert_guard BEFORE INSERT ON session_task_expectations WHEN
 EXISTS(SELECT 1 FROM session_task_expectations WHERE op_id=NEW.op_id)
 OR EXISTS(SELECT 1 FROM session_task_expectations WHERE rowid=NEW.rowid)
 OR EXISTS(SELECT 1 FROM session_task_legacy_operations WHERE op_id=NEW.op_id)
 OR EXISTS(SELECT 1 FROM session_op_settlements WHERE op_id=NEW.op_id)
 OR NOT (
 (NEW.table_name='session_runtime_bindings' AND EXISTS(SELECT 1 FROM session_runtime_bindings b
 WHERE b.id=NEW.row_id AND b.generation=NEW.row_generation AND b.generation=NEW.source_generation
 AND b.session_id=NEW.session_id AND b.epoch_id=NEW.epoch_id AND b.foreign_write=0
 AND b.pending_op_id=NEW.op_id AND b.pending_op_kind=NEW.kind AND b.pending_op_vmid=NEW.operation_vmid
 AND b.pending_op_issued_revision=NEW.issued_revision AND b.revision=NEW.issued_revision AND b.pending_task_upid IS NULL))
  OR (NEW.table_name='session_runtime_replacements' AND EXISTS(SELECT 1 FROM session_runtime_replacements r
  WHERE r.runtime_binding_id=NEW.row_id AND r.target_generation=NEW.row_generation AND r.source_generation=NEW.source_generation
  AND r.session_id=NEW.session_id AND r.epoch_id=NEW.epoch_id AND r.foreign_write=0 AND r.state='INTENT'
  AND r.phase_op_id=NEW.op_id AND r.phase_op_kind=NEW.kind AND r.phase_target_vmid=NEW.operation_vmid
  AND r.phase_op_issued_revision=NEW.issued_revision AND r.revision=NEW.issued_revision AND r.phase_task_upid IS NULL)))
 OR (NEW.kind='move' AND NEW.table_name='session_runtime_replacements' AND NOT EXISTS(
  SELECT 1 FROM session_runtime_replacements r
  WHERE r.runtime_binding_id=NEW.row_id AND r.target_generation=NEW.row_generation
  AND r.vmid=NEW.source_vmid AND r.target_vmid=NEW.target_vmid AND r.workspace_volume_id=NEW.volume_id))
  BEGIN SELECT RAISE(ABORT,'task expectation requires a fresh exact issuance'); END`,
	`ALTER TABLE session_op_settlements ADD COLUMN task_type TEXT`,
	`ALTER TABLE session_op_settlements ADD COLUMN task_id TEXT`,
	`ALTER TABLE session_op_settlements ADD COLUMN task_principal TEXT`,
	`ALTER TABLE session_op_settlements ADD COLUMN task_status TEXT`,
	`ALTER TABLE session_op_settlements ADD COLUMN task_exit_status TEXT`,
	`CREATE TRIGGER sos_task_expectation_guard BEFORE INSERT ON session_op_settlements WHEN NOT EXISTS (
 SELECT 1 FROM session_task_expectations e WHERE e.op_id=NEW.op_id AND e.version=1
 AND e.table_name=NEW.table_name AND e.row_id=NEW.row_id AND e.row_generation=NEW.row_generation
 AND e.kind=NEW.kind AND e.operation_vmid=NEW.vmid AND e.issued_revision=NEW.issued_revision
 AND ((NEW.evidence='S0' AND NEW.task_type IS NULL AND NEW.task_id IS NULL AND NEW.task_principal IS NULL AND NEW.task_status IS NULL AND NEW.task_exit_status IS NULL
 AND (NEW.outcome='rejected' OR (NEW.outcome='succeeded' AND NEW.kind IN ('config','attach'))))
 OR (NEW.evidence='S1' AND e.task_type<>'' AND e.task_id<>''
 AND NEW.node=e.node AND NEW.task_type=e.task_type AND NEW.task_id=e.task_id AND NEW.task_principal=e.principal
 AND NEW.task_status='stopped' AND trim(NEW.task_exit_status,' '||char(9)||char(10)||char(11)||char(12)||char(13)||char(133)||char(160)||char(5760)||char(8192)||char(8193)||char(8194)||char(8195)||char(8196)||char(8197)||char(8198)||char(8199)||char(8200)||char(8201)||char(8202)||char(8232)||char(8233)||char(8239)||char(8287)||char(12288))<>''
 AND NEW.outcome=CASE WHEN NEW.task_exit_status='OK' THEN 'succeeded' ELSE 'failed' END
 AND substr(NEW.upid,1,length('UPID:'||e.node||':'))='UPID:'||e.node||':'
 AND substr(NEW.upid,-length(':'||e.task_type||':'||e.task_id||':'||e.principal||':'))=':'||e.task_type||':'||e.task_id||':'||e.principal||':'
 AND length(NEW.upid)-length(replace(NEW.upid,':',''))=8
 AND instr(NEW.upid,'::')=0
 AND instr(NEW.upid,' ')=0 AND instr(NEW.upid,'/')=0 AND instr(NEW.upid,'?')=0 AND instr(NEW.upid,'#')=0
 AND instr(NEW.upid,char(9))=0 AND instr(NEW.upid,char(10))=0 AND instr(NEW.upid,char(13))=0
 AND instr(hex(NEW.upid),'00')=0)))
 BEGIN SELECT RAISE(ABORT,'settlement requires its exact task expectation'); END`,
	`CREATE TRIGGER sos_insert_guard BEFORE INSERT ON session_op_settlements WHEN
 EXISTS(SELECT 1 FROM session_op_settlements WHERE op_id=NEW.op_id)
 OR EXISTS(SELECT 1 FROM session_op_settlements WHERE rowid=NEW.rowid)
 BEGIN SELECT RAISE(ABORT,'settlement ledger is insert-only'); END`,
}
