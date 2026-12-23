package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrGitRefConflict = errors.New("git ref conflict")
var ErrGitRefNotFound = errors.New("git ref not found")

type GitRef struct {
	ID             string
	TaskID         string
	AttemptID      string
	Branch         string
	CommitSHA      string
	RemoteState    string
	PullRequestURL string
}

// RecordGitRef records a ref for an owned attempt. Ref records are append-only:
// repeating the same binding is idempotent, while changing it is a conflict.
func (s *Store) RecordGitRef(ctx context.Context, taskID, attemptID, branch, commitSHA, remoteState string) (GitRef, bool, error) {
	if len(commitSHA) != 40 {
		return GitRef{}, false, fmt.Errorf("commit SHA must be exactly 40 hexadecimal characters")
	}
	if _, err := hex.DecodeString(commitSHA); err != nil {
		return GitRef{}, false, fmt.Errorf("commit SHA must be exactly 40 hexadecimal characters: %w", err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return GitRef{}, false, fmt.Errorf("begin git ref: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := getAttempt(ctx, tx, taskID, attemptID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return GitRef{}, false, ErrAttemptNotFound
		}
		return GitRef{}, false, fmt.Errorf("check git ref attempt: %w", err)
	}

	var existing GitRef
	err = tx.QueryRowContext(ctx, "SELECT id, task_id, attempt_id, branch, commit_sha, remote_state FROM git_refs WHERE task_id = ? AND attempt_id = ?", taskID, attemptID).
		Scan(&existing.ID, &existing.TaskID, &existing.AttemptID, &existing.Branch, &existing.CommitSHA, &existing.RemoteState)
	if err == nil {
		if existing.Branch != branch || existing.CommitSHA != commitSHA || existing.RemoteState != remoteState {
			return GitRef{}, false, ErrGitRefConflict
		}
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return GitRef{}, false, fmt.Errorf("load git ref: %w", err)
	}

	ref := GitRef{ID: newStoreID("git-ref"), TaskID: taskID, AttemptID: attemptID, Branch: branch, CommitSHA: commitSHA, RemoteState: remoteState}
	if _, err := tx.ExecContext(ctx, "INSERT INTO git_refs(id, task_id, attempt_id, branch, commit_sha, remote_state) VALUES (?, ?, ?, ?, ?, ?)", ref.ID, ref.TaskID, ref.AttemptID, ref.Branch, ref.CommitSHA, ref.RemoteState); err != nil {
		return GitRef{}, false, fmt.Errorf("insert git ref: %w", err)
	}
	if err := commitTx(ctx, tx); err != nil {
		return GitRef{}, false, fmt.Errorf("commit git ref: %w", err)
	}
	return ref, true, nil
}

// RecordGitPublication records an operator-confirmed remote_state and pull
// request URL for an existing custody-sealed git_refs row after verifying
// branch and commit_sha match.
func (s *Store) RecordGitPublication(ctx context.Context, taskID, attemptID, branch, commitSHA, remoteState, pullRequestURL string) (GitRef, error) {
	if strings.TrimSpace(remoteState) == "" {
		return GitRef{}, errors.New("remote_state is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return GitRef{}, fmt.Errorf("begin git publication: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var existing GitRef
	err = tx.QueryRowContext(ctx, "SELECT id, task_id, attempt_id, branch, commit_sha, remote_state FROM git_refs WHERE task_id = ? AND attempt_id = ?", taskID, attemptID).
		Scan(&existing.ID, &existing.TaskID, &existing.AttemptID, &existing.Branch, &existing.CommitSHA, &existing.RemoteState)
	if errors.Is(err, sql.ErrNoRows) {
		return GitRef{}, ErrGitRefNotFound
	}
	if err != nil {
		return GitRef{}, fmt.Errorf("load git ref for publication: %w", err)
	}
	if existing.Branch != branch || existing.CommitSHA != commitSHA {
		return GitRef{}, ErrGitRefConflict
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `INSERT INTO git_publications(task_id, attempt_id, branch, commit_sha, remote_state, pull_request_url, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(task_id, attempt_id) DO UPDATE SET remote_state = excluded.remote_state, pull_request_url = excluded.pull_request_url, updated_at = excluded.updated_at`,
		taskID, attemptID, branch, commitSHA, remoteState, pullRequestURL, now); err != nil {
		return GitRef{}, fmt.Errorf("upsert git publication: %w", err)
	}
	if err := commitTx(ctx, tx); err != nil {
		return GitRef{}, fmt.Errorf("commit git publication: %w", err)
	}
	existing.RemoteState = remoteState
	existing.PullRequestURL = pullRequestURL
	return existing, nil
}

func (s *Store) GetGitRef(ctx context.Context, taskID, attemptID string) (GitRef, error) {
	var ref GitRef
	err := s.db.QueryRowContext(ctx, `SELECT r.id, r.task_id, r.attempt_id, r.branch, r.commit_sha, COALESCE(p.remote_state, r.remote_state), COALESCE(p.pull_request_url, '')
		FROM git_refs r LEFT JOIN git_publications p ON p.task_id = r.task_id AND p.attempt_id = r.attempt_id
		WHERE r.task_id = ? AND r.attempt_id = ?`, taskID, attemptID).
		Scan(&ref.ID, &ref.TaskID, &ref.AttemptID, &ref.Branch, &ref.CommitSHA, &ref.RemoteState, &ref.PullRequestURL)
	if errors.Is(err, sql.ErrNoRows) {
		return GitRef{}, ErrGitRefNotFound
	}
	if err != nil {
		return GitRef{}, fmt.Errorf("load git ref: %w", err)
	}
	return ref, nil
}
