package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// RecordVerifiedCompletion runs only after independent filesystem verification.
// The caller supplies a content locator, never a path or a peer assertion. This
// transaction binds it to the exact permanent revision and immutable seal.
func (s *Store) RecordVerifiedCompletion(ctx context.Context, task, attempt, branch string, argv []string, commit, reference string) (CompletionRecord, error) {
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return CompletionRecord{}, err
	}
	defer finish(false)
	in, err := readExecutionInput(ctx, c, task, attempt)
	if err != nil {
		return CompletionRecord{}, err
	}
	if in.CancelRequested || in.SealState != "CUSTODY_READY" || in.Sealed == nil || in.Sealed.Revision != in.Revision || in.Spec.Branch != branch || !ProtocolCommandMatches(in.Spec.ValidationCommand, argv) || in.Sealed.Artifact.Result != commit || in.CustodyReference == "" || in.CustodyReference != reference {
		return CompletionRecord{}, ErrExecutionProtocolConflict
	}
	var state string
	if c.QueryRowContext(ctx, `SELECT state FROM tasks WHERE id=?`, task).Scan(&state) != nil {
		return CompletionRecord{}, ErrExecutionProtocol
	}
	if state == "CANCELLED" || state == "FAILED" || state == "BLOCKED" {
		return CompletionRecord{}, ErrExecutionProtocolConflict
	}
	record := CompletionRecord{ID: "completion-" + attempt, TaskID: task, AttemptID: attempt, Command: protocolDisplayCommand(argv), ValidationState: "PASSED", Branch: branch, CommitSHA: commit}
	var oldAttempt, command, validation, ref, oldBranch, oldCommit string
	err = c.QueryRowContext(ctx, `SELECT v.attempt_id,v.command,v.state,COALESCE(v.output_ref,''),g.branch,g.commit_sha FROM validation_results v LEFT JOIN git_refs g ON g.task_id=? AND g.attempt_id=v.attempt_id WHERE v.id=?`, task, record.ID).Scan(&oldAttempt, &command, &validation, &ref, &oldBranch, &oldCommit)
	if err == nil {
		if oldAttempt == attempt && command == record.Command && validation == "PASSED" && ref == reference && oldBranch == branch && oldCommit == commit {
			return record, nil
		}
		return CompletionRecord{}, ErrCompletionConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return CompletionRecord{}, ErrExecutionProtocol
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err = c.ExecContext(ctx, `INSERT INTO validation_results(id,attempt_id,command,state,output_ref,created_at) VALUES(?,?,?,'PASSED',?,?)`, record.ID, attempt, record.Command, reference, now); err != nil {
		return CompletionRecord{}, ErrExecutionProtocol
	}
	if _, err = c.ExecContext(ctx, `INSERT INTO git_refs(id,task_id,attempt_id,branch,commit_sha,remote_state) VALUES(?,?,?,?,?,'LOCAL')`, newStoreID("git-ref"), task, attempt, branch, commit); err != nil {
		return CompletionRecord{}, ErrExecutionProtocol
	}
	payload, _ := json.Marshal(map[string]string{"summary": "validation passed and independent Git custody recorded", "state": "PASSED", "branch": branch, "commit_sha": commit, "custody_ref": reference})
	if _, err = c.ExecContext(ctx, `INSERT INTO task_events(id,task_id,attempt_id,event_type,payload_json,created_at) VALUES(?,?,?,'attempt.completed',?,?)`, newStoreID("event"), task, attempt, string(payload), now); err != nil {
		return CompletionRecord{}, ErrExecutionProtocol
	}
	if err = finish(true); err != nil {
		return CompletionRecord{}, err
	}
	return record, nil
}
