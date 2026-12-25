package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const completionEventsSQL = `SELECT count(*),COALESCE(sum(CASE WHEN task_id=? AND payload_json=? THEN 1 ELSE 0 END),0) FROM task_events WHERE attempt_id=? AND event_type='attempt.completed'`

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
	// The attempt binding exists independently of validation metadata. Inspect
	// every row under the same writer lock, including malformed foreign-task
	// rows; the schema does not make attempt_id unique in git_refs.
	var refs, matchingRefs int
	if err = c.QueryRowContext(ctx, `SELECT count(*),COALESCE(sum(CASE WHEN task_id=? AND branch=? AND commit_sha=? AND remote_state='LOCAL' THEN 1 ELSE 0 END),0) FROM git_refs WHERE attempt_id=?`, task, branch, commit, attempt).Scan(&refs, &matchingRefs); err != nil {
		return CompletionRecord{}, ErrExecutionProtocol
	}
	if refs > 1 || refs != matchingRefs {
		return CompletionRecord{}, ErrCompletionConflict
	}
	payload, _ := json.Marshal(map[string]string{"summary": "validation passed and independent Git custody recorded", "state": "PASSED", "branch": branch, "commit_sha": commit, "custody_ref": reference})
	var events, matchingEvents int
	if err = c.QueryRowContext(ctx, completionEventsSQL, task, string(payload), attempt).Scan(&events, &matchingEvents); err != nil {
		return CompletionRecord{}, ErrExecutionProtocol
	}
	var oldAttempt, command, validation, ref string
	err = c.QueryRowContext(ctx, `SELECT attempt_id,command,state,COALESCE(output_ref,'') FROM validation_results WHERE id=?`, record.ID).Scan(&oldAttempt, &command, &validation, &ref)
	if err == nil {
		if oldAttempt == attempt && command == record.Command && validation == "PASSED" && ref == reference && refs == 1 && events == 1 && matchingEvents == 1 {
			return record, nil
		}
		return CompletionRecord{}, ErrCompletionConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return CompletionRecord{}, ErrExecutionProtocol
	}
	// Partial records are not evidence that this atomic transaction completed.
	if events != 0 {
		return CompletionRecord{}, ErrCompletionConflict
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err = c.ExecContext(ctx, `INSERT INTO validation_results(id,attempt_id,command,state,output_ref,created_at) VALUES(?,?,?,'PASSED',?,?)`, record.ID, attempt, record.Command, reference, now); err != nil {
		return CompletionRecord{}, ErrExecutionProtocol
	}
	if refs == 0 {
		if _, err = c.ExecContext(ctx, `INSERT INTO git_refs(id,task_id,attempt_id,branch,commit_sha,remote_state) VALUES(?,?,?,?,?,'LOCAL')`, newStoreID("git-ref"), task, attempt, branch, commit); err != nil {
			return CompletionRecord{}, ErrExecutionProtocol
		}
	}
	if _, err = c.ExecContext(ctx, `INSERT INTO task_events(id,task_id,attempt_id,event_type,payload_json,created_at) VALUES(?,?,?,'attempt.completed',?,?)`, newStoreID("event"), task, attempt, string(payload), now); err != nil {
		return CompletionRecord{}, ErrExecutionProtocol
	}
	if err = finish(true); err != nil {
		return CompletionRecord{}, err
	}
	return record, nil
}
