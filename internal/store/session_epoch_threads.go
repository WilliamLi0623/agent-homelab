package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrSessionThreadState means the epoch is not in the state a thread
// transition requires (for example, a thread start intent already exists and
// must be reconciled first).
var ErrSessionThreadState = errors.New("Session epoch thread state conflict")

// SessionThreadPin is the provider/model/effort fixed for an epoch's thread
// when it is created. It never changes within the epoch.
type SessionThreadPin struct {
	ModelProvider string
	Model         string
	Effort        string
}

func (p SessionThreadPin) valid() bool {
	for _, value := range []string{p.ModelProvider, p.Model, p.Effort} {
		if value == "" || len(value) > 128 || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\r\n") {
			return false
		}
	}
	return true
}

// SessionEpochThread is an epoch's thread state.
type SessionEpochThread struct {
	SessionID        string
	EpochID          string
	State            string
	ProviderThreadID string
	Pin              SessionThreadPin
	IntentAt         time.Time
}

func validEpochKey(sessionID, epochID string) bool {
	return sessionID != "" && strings.TrimSpace(sessionID) == sessionID && epochID != "" && strings.TrimSpace(epochID) == epochID
}

func (s *Store) GetSessionEpochThread(ctx context.Context, sessionID, epochID string) (SessionEpochThread, error) {
	if !validEpochKey(sessionID, epochID) {
		return SessionEpochThread{}, fmt.Errorf("%w: session ID and epoch ID are required", ErrSessionInvalid)
	}
	var thread SessionEpochThread
	var providerThread, provider, model, effort, intentAt sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT session_id, id, state, provider_thread_id, thread_model_provider, thread_model, thread_effort, thread_start_intent_at
		FROM session_epochs WHERE session_id = ? AND id = ?`, sessionID, epochID).Scan(&thread.SessionID, &thread.EpochID, &thread.State, &providerThread, &provider, &model, &effort, &intentAt)
	if errors.Is(err, sql.ErrNoRows) {
		return SessionEpochThread{}, ErrSessionNotFound
	}
	if err != nil {
		return SessionEpochThread{}, fmt.Errorf("read Session epoch thread: %w", err)
	}
	thread.ProviderThreadID = providerThread.String
	thread.Pin = SessionThreadPin{ModelProvider: provider.String, Model: model.String, Effort: effort.String}
	if intentAt.Valid {
		if thread.IntentAt, err = parseSessionTime(intentAt.String); err != nil {
			return SessionEpochThread{}, fmt.Errorf("parse Session epoch thread intent: %w", err)
		}
	}
	return thread, nil
}

// RecordSessionEpochThreadIntent durably records, before thread/start is
// sent, that a thread with this pin is about to be created. It only succeeds
// on a STARTING epoch with no thread and no earlier intent; an existing
// intent must be reconciled, never silently replaced.
func (s *Store) RecordSessionEpochThreadIntent(ctx context.Context, sessionID, epochID string, pin SessionThreadPin, at time.Time) error {
	if !validEpochKey(sessionID, epochID) || !pin.valid() || at.IsZero() {
		return fmt.Errorf("%w: session ID, epoch ID, model pin and time are required", ErrSessionInvalid)
	}
	result, err := s.db.ExecContext(ctx, `UPDATE session_epochs SET revision = revision + 1, thread_model_provider = ?, thread_model = ?, thread_effort = ?, thread_start_intent_at = ?
		WHERE session_id = ? AND id = ? AND state = 'STARTING' AND COALESCE(provider_thread_id, '') = '' AND thread_start_intent_at IS NULL
		AND foreign_write = 0 AND EXISTS (SELECT 1 FROM sessions s WHERE s.id = session_epochs.session_id AND s.foreign_write = 0)`,
		pin.ModelProvider, pin.Model, pin.Effort, formatSessionTime(at), sessionID, epochID)
	return s.expectEpochThreadUpdate(ctx, result, err, sessionID, epochID, "record Session epoch thread intent")
}

// ActivateSessionEpochThread binds the epoch's provider thread and moves the
// epoch to ACTIVE in one statement. It requires a recorded intent, accepts a
// STARTING or (after reconciliation) UNKNOWN epoch, and is idempotent for
// the same thread. The partial unique index keeps one ACTIVE epoch per
// Session.
func (s *Store) ActivateSessionEpochThread(ctx context.Context, sessionID, epochID, threadID string) error {
	if !validEpochKey(sessionID, epochID) || threadID == "" || strings.TrimSpace(threadID) != threadID || len(threadID) > 256 || strings.ContainsAny(threadID, "\x00\r\n") {
		return fmt.Errorf("%w: session ID, epoch ID and provider thread ID are required", ErrSessionInvalid)
	}
	result, err := s.db.ExecContext(ctx, `UPDATE session_epochs SET revision = revision + 1, provider_thread_id = ?, state = 'ACTIVE'
		WHERE session_id = ? AND id = ? AND thread_start_intent_at IS NOT NULL
		AND foreign_write = 0 AND EXISTS (SELECT 1 FROM sessions s WHERE s.id = session_epochs.session_id AND s.foreign_write = 0)
		AND ((state IN ('STARTING', 'UNKNOWN') AND COALESCE(provider_thread_id, '') = '') OR (state = 'ACTIVE' AND provider_thread_id = ?))`,
		threadID, sessionID, epochID, threadID)
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return fmt.Errorf("%w: another epoch of this Session is ACTIVE", ErrSessionThreadState)
	}
	return s.expectEpochThreadUpdate(ctx, result, err, sessionID, epochID, "activate Session epoch thread")
}

// MarkSessionEpochThreadUnknown records that thread/start may or may not have
// created a thread. Only observation (thread/list) may resolve it.
func (s *Store) MarkSessionEpochThreadUnknown(ctx context.Context, sessionID, epochID string) error {
	if !validEpochKey(sessionID, epochID) {
		return fmt.Errorf("%w: session ID and epoch ID are required", ErrSessionInvalid)
	}
	result, err := s.db.ExecContext(ctx, `UPDATE session_epochs SET revision = revision + 1, state = 'UNKNOWN'
		WHERE session_id = ? AND id = ? AND state IN ('STARTING', 'UNKNOWN') AND COALESCE(provider_thread_id, '') = '' AND thread_start_intent_at IS NOT NULL`, sessionID, epochID)
	return s.expectEpochThreadUpdate(ctx, result, err, sessionID, epochID, "mark Session epoch thread UNKNOWN")
}

// ClearSessionEpochThreadIntent rejects the legacy tuple-only clearance API.
// IDs cannot prove a definite start refusal or revoked sender. Callers must
// use the full lifecycle E5/E5r transaction with its actual evidence.
func (s *Store) ClearSessionEpochThreadIntent(ctx context.Context, sessionID, epochID string) error {
	if !validEpochKey(sessionID, epochID) {
		return fmt.Errorf("%w: session ID and epoch ID are required", ErrSessionInvalid)
	}
	return fmt.Errorf("%w: tuple-only thread intent clearance has no E5/E5r evidence", ErrSessionThreadState)
}

func (s *Store) expectEpochThreadUpdate(ctx context.Context, result sql.Result, err error, sessionID, epochID, operation string) error {
	if err != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	if updated == 1 {
		return nil
	}
	var quarantined int
	if err := s.db.QueryRowContext(ctx, "SELECT e.foreign_write != 0 OR COALESCE((SELECT s.foreign_write FROM sessions s WHERE s.id = e.session_id), 1) != 0 FROM session_epochs e WHERE e.session_id = ? AND e.id = ?", sessionID, epochID).Scan(&quarantined); errors.Is(err, sql.ErrNoRows) {
		return ErrSessionNotFound
	} else if err != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	if quarantined != 0 {
		return ErrIssuanceQuarantined
	}
	return ErrSessionThreadState
}
