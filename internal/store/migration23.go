package store

// Cancellation and terminal cleanup share the Controller database. Request
// identity and quiescence proof are retained across restart and explicit retry.
var migration23Statements = []string{
	`CREATE TABLE execution_maintenance (
 id TEXT PRIMARY KEY,task_id TEXT NOT NULL,attempt_id TEXT NOT NULL DEFAULT '',request_key TEXT NOT NULL,
 outcome TEXT NOT NULL,state TEXT NOT NULL,cleanup_state TEXT NOT NULL DEFAULT 'PENDING',
 previous_revision INTEGER NOT NULL DEFAULT 0,revision INTEGER NOT NULL DEFAULT 0,
 binding_json TEXT NOT NULL DEFAULT '',original_op_id TEXT NOT NULL DEFAULT '',original_op_kind TEXT NOT NULL DEFAULT '',
 stop_request_json TEXT NOT NULL DEFAULT '',stop_receipt_json TEXT NOT NULL DEFAULT '',absence_binding_json TEXT NOT NULL DEFAULT '',terminal_recorded INTEGER NOT NULL DEFAULT 0,
 UNIQUE(task_id,request_key),UNIQUE(task_id,attempt_id))`,
	`CREATE TABLE execution_capacity_admissions (task_id TEXT NOT NULL,attempt_id TEXT PRIMARY KEY,phase TEXT NOT NULL)`,
	`INSERT INTO execution_capacity_admissions(task_id,attempt_id,phase) SELECT task_id,attempt_id,'LEGACY' FROM capacity_nodes WHERE task_id IS NOT NULL AND attempt_id IS NOT NULL`,
	`CREATE TRIGGER execution_maintenance_identity BEFORE UPDATE ON execution_maintenance WHEN
 NEW.rowid IS NOT OLD.rowid OR NEW.id IS NOT OLD.id OR NEW.task_id IS NOT OLD.task_id OR NEW.attempt_id IS NOT OLD.attempt_id OR NEW.request_key IS NOT OLD.request_key OR NEW.outcome IS NOT OLD.outcome
 OR NEW.previous_revision IS NOT OLD.previous_revision OR NEW.revision IS NOT OLD.revision
 OR NEW.original_op_id IS NOT OLD.original_op_id OR NEW.original_op_kind IS NOT OLD.original_op_kind
 OR (OLD.stop_request_json!='' AND NEW.stop_request_json IS NOT OLD.stop_request_json)
 OR (OLD.stop_receipt_json!='' AND NEW.stop_receipt_json IS NOT OLD.stop_receipt_json)
 OR (OLD.absence_binding_json!='' AND NEW.absence_binding_json IS NOT OLD.absence_binding_json)
 OR (OLD.terminal_recorded=1 AND NEW.terminal_recorded!=1)
 OR (OLD.cleanup_state='DONE' AND NEW.cleanup_state!='DONE')
 BEGIN SELECT RAISE(ABORT,'maintenance identity and evidence are immutable'); END`,
	`CREATE TRIGGER execution_maintenance_no_delete BEFORE DELETE ON execution_maintenance BEGIN SELECT RAISE(ABORT,'maintenance receipt retained'); END`,
	`CREATE TRIGGER execution_maintenance_binding BEFORE UPDATE OF binding_json ON execution_maintenance WHEN NEW.binding_json IS NOT OLD.binding_json AND (
 OLD.stop_request_json!='' OR OLD.stop_receipt_json!='' OR OLD.absence_binding_json!=''
 OR (OLD.binding_json!='' AND CASE WHEN json_valid(OLD.binding_json) AND json_valid(NEW.binding_json) THEN
 json_extract(NEW.binding_json,'$.task_id') IS NOT json_extract(OLD.binding_json,'$.task_id')
 OR json_extract(NEW.binding_json,'$.attempt_id') IS NOT json_extract(OLD.binding_json,'$.attempt_id')
 OR json_extract(NEW.binding_json,'$.spec_sha256') IS NOT json_extract(OLD.binding_json,'$.spec_sha256')
 OR json_extract(NEW.binding_json,'$.key_id') IS NOT json_extract(OLD.binding_json,'$.key_id')
 OR (COALESCE(json_extract(OLD.binding_json,'$.job_uid'),'')!='' AND json_extract(NEW.binding_json,'$.job_uid') IS NOT json_extract(OLD.binding_json,'$.job_uid'))
 OR (COALESCE(json_extract(OLD.binding_json,'$.pod_uid'),'')!='' AND json_extract(NEW.binding_json,'$.pod_uid') IS NOT json_extract(OLD.binding_json,'$.pod_uid'))
 ELSE 1 END))
 BEGIN SELECT RAISE(ABORT,'maintenance worker binding is immutable'); END`,
	`CREATE TRIGGER execution_maintenance_no_replace BEFORE INSERT ON execution_maintenance WHEN EXISTS(SELECT 1 FROM execution_maintenance WHERE id=NEW.id OR (task_id=NEW.task_id AND (request_key=NEW.request_key OR attempt_id=NEW.attempt_id)) OR rowid=NEW.rowid) BEGIN SELECT RAISE(ABORT,'maintenance receipt cannot be replaced'); END`,
}
