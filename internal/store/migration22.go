package store

// Version 21 is reserved for the historical Session lane and is not applied.
// R4 adds independent immutable execution pins and permanent turn/seal identity.
var migration22Statements = []string{
	`CREATE TABLE execution_inputs (
 task_id TEXT NOT NULL REFERENCES tasks(id), attempt_id TEXT PRIMARY KEY REFERENCES task_attempts(id),
 spec_json TEXT NOT NULL, spec_sha256 TEXT NOT NULL, key_id TEXT NOT NULL, verifier_sha256 TEXT NOT NULL, initial_prompt TEXT NOT NULL,
 job_id TEXT NOT NULL DEFAULT '', job_uid TEXT NOT NULL DEFAULT '', pod_name TEXT NOT NULL DEFAULT '', pod_uid TEXT NOT NULL DEFAULT '',
 revision INTEGER NOT NULL DEFAULT 0 CHECK(revision BETWEEN 0 AND 2147483647),
 seal_id TEXT NOT NULL DEFAULT '', seal_state TEXT NOT NULL DEFAULT 'OPEN' CHECK(seal_state IN ('OPEN','SUBMITTING','SEALED','CUSTODY_READY')),
 cancel_requested INTEGER NOT NULL DEFAULT 0 CHECK(cancel_requested IN (0,1)), cancellation_id TEXT NOT NULL DEFAULT '',
 custody_ref TEXT NOT NULL DEFAULT '', sealed_json TEXT NOT NULL DEFAULT '')`,
	`CREATE TABLE execution_turns (
 task_id TEXT NOT NULL REFERENCES tasks(id),attempt_id TEXT NOT NULL REFERENCES execution_inputs(attempt_id),
 revision INTEGER NOT NULL CHECK(revision BETWEEN 1 AND 2147483647),operation_id TEXT NOT NULL UNIQUE,
 request_json TEXT NOT NULL,request_sha256 TEXT NOT NULL,state TEXT NOT NULL CHECK(state IN ('SUBMITTING','WAITING','RUNNING','SUCCEEDED','FAILED','CANCELLED','UNKNOWN')),
 receipt_json TEXT NOT NULL DEFAULT '', PRIMARY KEY(attempt_id,revision))`,
	`CREATE TRIGGER execution_input_identity_update BEFORE UPDATE ON execution_inputs WHEN
 NEW.rowid IS NOT OLD.rowid OR NEW.task_id IS NOT OLD.task_id OR NEW.attempt_id IS NOT OLD.attempt_id OR NEW.spec_json IS NOT OLD.spec_json OR NEW.spec_sha256 IS NOT OLD.spec_sha256 OR NEW.key_id IS NOT OLD.key_id OR NEW.verifier_sha256 IS NOT OLD.verifier_sha256 OR NEW.initial_prompt IS NOT OLD.initial_prompt
 OR (OLD.job_uid!='' AND (NEW.job_uid IS NOT OLD.job_uid OR NEW.job_id IS NOT OLD.job_id))
 OR (OLD.pod_uid!='' AND (NEW.pod_uid IS NOT OLD.pod_uid OR NEW.pod_name IS NOT OLD.pod_name))
 OR NEW.revision<OLD.revision OR NEW.revision>OLD.revision+1
 OR (OLD.cancel_requested=1 AND (NEW.cancel_requested!=1 OR NEW.cancellation_id IS NOT OLD.cancellation_id OR NEW.revision!=OLD.revision))
 OR (OLD.seal_id!='' AND (NEW.seal_id IS NOT OLD.seal_id OR NEW.seal_state='OPEN'))
 OR (OLD.sealed_json!='' AND NEW.sealed_json IS NOT OLD.sealed_json)
 OR (OLD.custody_ref!='' AND NEW.custody_ref IS NOT OLD.custody_ref)
 BEGIN SELECT RAISE(ABORT,'execution pin or fence is immutable'); END`,
	`CREATE TRIGGER execution_input_no_delete BEFORE DELETE ON execution_inputs BEGIN SELECT RAISE(ABORT,'execution pin retained'); END`,
	`CREATE TRIGGER execution_input_no_replace BEFORE INSERT ON execution_inputs WHEN EXISTS(SELECT 1 FROM execution_inputs WHERE attempt_id=NEW.attempt_id OR rowid=NEW.rowid) BEGIN SELECT RAISE(ABORT,'execution pin cannot be replaced'); END`,
	`CREATE TRIGGER execution_turn_identity_update BEFORE UPDATE ON execution_turns WHEN NEW.rowid IS NOT OLD.rowid OR NEW.task_id IS NOT OLD.task_id OR NEW.attempt_id IS NOT OLD.attempt_id OR NEW.revision IS NOT OLD.revision OR NEW.operation_id IS NOT OLD.operation_id OR NEW.request_json IS NOT OLD.request_json OR NEW.request_sha256 IS NOT OLD.request_sha256 OR (OLD.state IN ('SUCCEEDED','FAILED','CANCELLED') AND (NEW.state IS NOT OLD.state OR NEW.receipt_json IS NOT OLD.receipt_json)) BEGIN SELECT RAISE(ABORT,'execution turn identity or terminal receipt is immutable'); END`,
	`CREATE TRIGGER execution_turn_no_delete BEFORE DELETE ON execution_turns BEGIN SELECT RAISE(ABORT,'execution turn retained'); END`,
	`CREATE TRIGGER execution_turn_no_replace BEFORE INSERT ON execution_turns WHEN EXISTS(SELECT 1 FROM execution_turns WHERE operation_id=NEW.operation_id OR (attempt_id=NEW.attempt_id AND revision=NEW.revision) OR rowid=NEW.rowid) BEGIN SELECT RAISE(ABORT,'execution turn cannot be replaced'); END`,
}
