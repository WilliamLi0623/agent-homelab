package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

var ErrAttemptNotFound = errors.New("attempt not found")
var ErrAttemptRequiresReconciliation = errors.New("attempt outcome requires reconciliation")
var ErrAttemptStillActive = errors.New("attempt is still active")

// ErrReconcileAuditInvalid marks a persisted settlement receipt that is
// incomplete, malformed, or contradicts the durable state it describes. Readers
// fail closed on it; it never carries stored values.
var ErrReconcileAuditInvalid = errors.New("persisted reconciliation audit is invalid")

// ErrReconcileAuditRequired refuses a settlement whose audit the reader would
// reject; nothing is written.
var ErrReconcileAuditRequired = errors.New("reconciliation audit requires operator, confirmation and evidence reference")

// ReconcileAudit attributes a recovery settlement: which operator confirmed
// it and which evidence reference backs it. It is recorded in the same
// transaction as the settlement.
type ReconcileAudit struct {
	Operator     string
	Confirmation string
	EvidenceRef  string
}

// ReconcileUnknownAttempt persists a verified terminal result for an attempt
// that was previously UNKNOWN. It intentionally cannot resume an attempt.
func (s *Store) ReconcileUnknownAttempt(ctx context.Context, taskID, attemptID string, outcome domain.AttemptState, audit ReconcileAudit) (domain.Attempt, error) {
	// Refuse, before any state change, an audit that GetAttemptReconcileAudit
	// would reject: a settled UNKNOWN must leave a readable receipt.
	for _, value := range []string{audit.Operator, audit.Confirmation, audit.EvidenceRef} {
		if strings.TrimSpace(value) == "" {
			return domain.Attempt{}, ErrReconcileAuditRequired
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Attempt{}, fmt.Errorf("begin attempt reconciliation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	attempt, err := getAttempt(ctx, tx, taskID, attemptID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Attempt{}, ErrAttemptNotFound
	}
	if err != nil {
		return domain.Attempt{}, err
	}
	if err := attempt.ReconcileTo(outcome); err != nil {
		return domain.Attempt{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, "UPDATE task_attempts SET state = ? WHERE id = ?", attempt.State, attempt.ID); err != nil {
		return domain.Attempt{}, fmt.Errorf("persist attempt reconciliation: %w", err)
	}
	payload, err := json.Marshal(map[string]string{"task_id": taskID, "attempt_id": attempt.ID, "outcome": string(attempt.State), "operator": audit.Operator, "confirmation": audit.Confirmation, "evidence_ref": audit.EvidenceRef})
	if err != nil {
		return domain.Attempt{}, fmt.Errorf("encode attempt reconciliation audit: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO task_events(id, task_id, attempt_id, event_type, payload_json, created_at) VALUES (?, ?, ?, ?, ?, ?)", newStoreID("event"), taskID, attempt.ID, "attempt.reconciled", string(payload), now); err != nil {
		return domain.Attempt{}, fmt.Errorf("record attempt reconciliation: %w", err)
	}
	if err := commitTx(ctx, tx); err != nil {
		return domain.Attempt{}, fmt.Errorf("commit attempt reconciliation: %w", err)
	}
	return attempt, nil
}

// GetAttemptReconcileAudit returns the latest settlement audit (by durable
// append order, not timestamp text) for one exact
// attempt, or false when that attempt was never reconciled. Audits are
// always read back bound to their own task and attempt.
func (s *Store) GetAttemptReconcileAudit(ctx context.Context, taskID, attemptID string) (map[string]string, bool, error) {
	var id, payload, createdAt string
	err := s.db.QueryRowContext(ctx, `SELECT id, payload_json, created_at FROM task_events WHERE task_id = ? AND attempt_id = ? AND event_type = 'attempt.reconciled' ORDER BY rowid DESC LIMIT 1`, taskID, attemptID).Scan(&id, &payload, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read attempt reconciliation audit: %w", err)
	}
	var audit map[string]string
	if err := json.Unmarshal([]byte(payload), &audit); err != nil {
		return nil, false, fmt.Errorf("decode attempt reconciliation audit: %w", err)
	}
	if audit["task_id"] != taskID || audit["attempt_id"] != attemptID {
		return nil, false, fmt.Errorf("%w: attempt reconciliation audit targets another attempt", ErrReconcileAuditInvalid)
	}
	if err := validateAuditEvent(id, createdAt); err != nil {
		return nil, false, err
	}
	for _, key := range []string{"operator", "confirmation", "evidence_ref"} {
		if strings.TrimSpace(audit[key]) == "" {
			return nil, false, fmt.Errorf("%w: attempt reconciliation audit misses %s", ErrReconcileAuditInvalid, key)
		}
	}
	// The recorded outcome must be the exact terminal state the settlement
	// left the durable attempt in; terminal attempts never move again.
	attempt, err := getAttempt(ctx, s.db, taskID, attemptID)
	if err != nil {
		return nil, false, fmt.Errorf("%w: attempt reconciliation audit has no readable attempt", ErrReconcileAuditInvalid)
	}
	outcome := domain.AttemptState(audit["outcome"])
	if !reconciledOutcome(outcome) || outcome != attempt.State {
		return nil, false, fmt.Errorf("%w: attempt reconciliation audit outcome contradicts the attempt", ErrReconcileAuditInvalid)
	}
	audit["event_id"] = id
	audit["created_at"] = createdAt
	return audit, true, nil
}

func getAttempt(ctx context.Context, queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, taskID, attemptID string) (domain.Attempt, error) {
	var attempt domain.Attempt
	var state string
	err := queryer.QueryRowContext(ctx, "SELECT id, task_id, attempt_number, model_profile, state FROM task_attempts WHERE task_id = ? AND id = ?", taskID, attemptID).Scan(&attempt.ID, &attempt.TaskID, &attempt.Number, &attempt.ModelProfile, &state)
	if err != nil {
		return domain.Attempt{}, err
	}
	attempt.State = domain.AttemptState(state)
	return attempt, nil
}

// validateAuditEvent checks the event identity and time of a persisted
// settlement receipt before it is exposed.
func validateAuditEvent(id, createdAt string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("%w: event identity is empty", ErrReconcileAuditInvalid)
	}
	if _, err := time.Parse(time.RFC3339Nano, createdAt); err != nil {
		return fmt.Errorf("%w: event time is not a timestamp", ErrReconcileAuditInvalid)
	}
	return nil
}

func reconciledOutcome(state domain.AttemptState) bool {
	switch state {
	case domain.AttemptProviderFailed, domain.AttemptExecutionFailed, domain.AttemptValidationFailed, domain.AttemptCompleted, domain.AttemptCancelled:
		return true
	}
	return false
}
