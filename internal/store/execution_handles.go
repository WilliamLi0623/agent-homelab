package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrExecutionHandleNotFound = errors.New("execution handle not found")
	ErrExecutionHandleConflict = errors.New("execution handle conflict")
	// ErrExecutionOperationInFlight reports that another operation already
	// holds the handle, or that the handle is UNKNOWN: nothing is submitted.
	ErrExecutionOperationInFlight = errors.New("execution handle has an unresolved operation")
	// ErrExecutionHandleStale reports a write that was conditional on a state
	// or an operation identity the handle no longer has.
	ErrExecutionHandleStale = errors.New("execution handle is no longer in the state it was observed in")
)

// ErrExecutionReleased reports that the attempt's capacity release completed:
// the execution is over and nothing may be created, submitted or observed for
// it again. It also matches ErrExecutionHandleNotFound, so a continuation
// addressed to it is rejected, not left unknown.
var ErrExecutionReleased = fmt.Errorf("execution is released: %w", ErrExecutionHandleNotFound)

// Operation kinds recorded on an execution handle while an external operation
// is unresolved. The kind says which effect settles it.
const (
	ExecutionOperationCreate  = "CREATE"
	ExecutionOperationCancel  = "CANCEL"
	ExecutionOperationMessage = "MESSAGE"
	ExecutionOperationObserve = "OBSERVE"
	// ExecutionOperationRelease is the admission a capacity release holds on
	// the attempt's execution handle for the lifetime of the release.
	ExecutionOperationRelease = "RELEASE"
)

// ExecutionHandleUnknown is the state of a handle with an unresolved operation.
const ExecutionHandleUnknown = "UNKNOWN"

// ExecutionHandleReleased is the state of a handle whose capacity release
// completed: the execution is over and nothing may be submitted for it.
const ExecutionHandleReleased = "RELEASED"

type ExecutionHandle struct {
	ID         string
	TaskID     string
	AttemptID  string
	Executor   string
	ExternalID string
	State      string
	CreatedAt  time.Time
	// OperationID and OperationKind identify the external operation that is
	// in flight or unresolved on this handle; both are empty otherwise.
	OperationID   string
	OperationKind string
}

// Unresolved reports whether the handle may not be mutated or trusted: an
// operation holds it, or its state is UNKNOWN.
func (h ExecutionHandle) Unresolved() bool {
	return h.OperationID != "" || h.State == ExecutionHandleUnknown
}

func (s *Store) RecordExecutionHandle(ctx context.Context, taskID, attemptID, executor, externalID, state string) (ExecutionHandle, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ExecutionHandle{}, false, fmt.Errorf("begin execution handle: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM task_attempts WHERE id = ? AND task_id = ?", attemptID, taskID).Scan(&exists); err == sql.ErrNoRows {
		return ExecutionHandle{}, false, ErrAttemptNotFound
	} else if err != nil {
		return ExecutionHandle{}, false, fmt.Errorf("check attempt for execution handle: %w", err)
	}
	var existing ExecutionHandle
	err = tx.QueryRowContext(ctx, "SELECT h.id, a.task_id, h.attempt_id, h.executor, h.external_id, h.state, h.op_id, h.op_kind FROM execution_handles h JOIN task_attempts a ON a.id = h.attempt_id WHERE h.attempt_id = ? ORDER BY h.id LIMIT 1", attemptID).Scan(&existing.ID, &existing.TaskID, &existing.AttemptID, &existing.Executor, &existing.ExternalID, &existing.State, &existing.OperationID, &existing.OperationKind)
	if err == nil {
		if existing.Executor != executor || existing.ExternalID != externalID {
			return ExecutionHandle{}, false, ErrExecutionHandleConflict
		}
		return existing, false, nil
	}
	if err != sql.ErrNoRows {
		return ExecutionHandle{}, false, fmt.Errorf("load execution handle: %w", err)
	}
	now := time.Now().UTC()
	handle := ExecutionHandle{ID: newStoreID("execution"), TaskID: taskID, AttemptID: attemptID, Executor: executor, ExternalID: externalID, State: state, CreatedAt: now}
	if _, err := tx.ExecContext(ctx, "INSERT INTO execution_handles(id,attempt_id,executor,external_id,state) VALUES (?,?,?,?,?)", handle.ID, handle.AttemptID, handle.Executor, handle.ExternalID, handle.State); err != nil {
		return ExecutionHandle{}, false, fmt.Errorf("insert execution handle: %w", err)
	}
	if err := commitTx(ctx, tx); err != nil {
		return ExecutionHandle{}, false, fmt.Errorf("commit execution handle: %w", err)
	}
	return handle, true, nil
}

func (s *Store) GetExecutionHandle(ctx context.Context, attemptID string) (ExecutionHandle, error) {
	return s.getExecutionHandle(ctx, "WHERE attempt_id = ?", attemptID)
}

func (s *Store) GetExecutionHandleByExternalID(ctx context.Context, externalID string) (ExecutionHandle, error) {
	// Resolve in one read snapshot. External IDs are unique only per executor.
	rows, err := s.db.QueryContext(ctx, `SELECT h.id, a.task_id, h.attempt_id, h.executor, h.external_id, h.state, h.op_id, h.op_kind FROM execution_handles h JOIN task_attempts a ON a.id=h.attempt_id WHERE external_id=? LIMIT 2`, externalID)
	if err != nil {
		return ExecutionHandle{}, err
	}
	defer rows.Close()
	var handle ExecutionHandle
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return ExecutionHandle{}, err
		}
		return ExecutionHandle{}, ErrExecutionHandleNotFound
	}
	if err := rows.Scan(&handle.ID, &handle.TaskID, &handle.AttemptID, &handle.Executor, &handle.ExternalID, &handle.State, &handle.OperationID, &handle.OperationKind); err != nil {
		return ExecutionHandle{}, err
	}
	if rows.Next() {
		return ExecutionHandle{}, ErrExecutionHandleConflict
	}
	return handle, rows.Err()
}

func (s *Store) getExecutionHandle(ctx context.Context, clause, value string) (ExecutionHandle, error) {
	var handle ExecutionHandle
	err := s.db.QueryRowContext(ctx, "SELECT h.id, a.task_id, h.attempt_id, h.executor, h.external_id, h.state, h.op_id, h.op_kind FROM execution_handles h JOIN task_attempts a ON a.id = h.attempt_id "+clause+" ORDER BY h.id LIMIT 1", value).Scan(&handle.ID, &handle.TaskID, &handle.AttemptID, &handle.Executor, &handle.ExternalID, &handle.State, &handle.OperationID, &handle.OperationKind)
	if err == sql.ErrNoRows {
		return ExecutionHandle{}, ErrExecutionHandleNotFound
	}
	if err != nil {
		return ExecutionHandle{}, fmt.Errorf("load execution handle: %w", err)
	}
	return handle, nil
}

// BeginExecutionCreate durably records, before a creation is submitted, that
// it is about to be: a handle for the attempt in state UNKNOWN that carries a
// fresh CREATE operation identity. It is the exclusive acquire of the creation:
// created is false, and nothing may be submitted, when the attempt already has
// a handle, whatever its state. A lost reply, a crashed process or a failed
// later write therefore leaves an unresolved handle, never an absent one.
func (s *Store) BeginExecutionCreate(ctx context.Context, taskID, attemptID, executor, externalID string) (ExecutionHandle, bool, error) {
	tx, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return ExecutionHandle{}, false, fmt.Errorf("begin execution create intent: %w", err)
	}
	defer finish(false)
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM task_attempts WHERE id = ? AND task_id = ?", attemptID, taskID).Scan(&exists); err == sql.ErrNoRows {
		return ExecutionHandle{}, false, ErrAttemptNotFound
	} else if err != nil {
		return ExecutionHandle{}, false, fmt.Errorf("check attempt for execution create intent: %w", err)
	}
	var existing ExecutionHandle
	err = tx.QueryRowContext(ctx, "SELECT h.id, a.task_id, h.attempt_id, h.executor, h.external_id, h.state, h.op_id, h.op_kind FROM execution_handles h JOIN task_attempts a ON a.id = h.attempt_id WHERE h.attempt_id = ? ORDER BY h.id LIMIT 1", attemptID).Scan(&existing.ID, &existing.TaskID, &existing.AttemptID, &existing.Executor, &existing.ExternalID, &existing.State, &existing.OperationID, &existing.OperationKind)
	if err != nil && err != sql.ErrNoRows {
		return ExecutionHandle{}, false, fmt.Errorf("load execution handle: %w", err)
	}
	hasHandle := err == nil
	completed, releaseErr := completedExecutionRelease(ctx, tx, taskID, attemptID)
	if releaseErr != nil {
		return ExecutionHandle{}, false, releaseErr
	}
	// Older releases may have completed before execution admission existed.
	// Their durable completion already fences a new creation, even before a
	// later release readback installs the permanent RELEASED handle.
	if completed && (!hasHandle || existing.State != ExecutionHandleReleased) {
		return ExecutionHandle{}, false, ErrExecutionReleased
	}
	if hasHandle {
		return existing, false, nil
	}
	if err := checkExecutionAdmission(ctx, tx, taskID, attemptID); err != nil {
		return ExecutionHandle{}, false, err
	}
	// Only NONE/PENDING establishes that no release step was submitted.
	// Releases recorded before migration 20
	// never held the execution admission, so their unfinished progress is
	// itself the fence: nothing is created under it.
	if unfinished, err := unfinishedExecutionRelease(ctx, tx, taskID, attemptID); err != nil {
		return ExecutionHandle{}, false, err
	} else if unfinished {
		return ExecutionHandle{}, false, ErrExecutionOperationInFlight
	}
	handle := ExecutionHandle{ID: newStoreID("execution"), TaskID: taskID, AttemptID: attemptID, Executor: executor, ExternalID: externalID, State: ExecutionHandleUnknown, OperationID: newStoreID("operation"), OperationKind: ExecutionOperationCreate}
	if _, err := tx.ExecContext(ctx, "INSERT INTO execution_handles(id,attempt_id,executor,external_id,state,op_id,op_kind) VALUES (?,?,?,?,?,?,?)", handle.ID, handle.AttemptID, handle.Executor, handle.ExternalID, handle.State, handle.OperationID, handle.OperationKind); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique constraint failed") {
			// A concurrent caller acquired the creation first.
			_ = finish(false)
			if winner, readErr := s.getExecutionHandle(ctx, "WHERE attempt_id = ?", attemptID); readErr == nil {
				return winner, false, nil
			}
		}
		return ExecutionHandle{}, false, fmt.Errorf("insert execution create intent: %w", err)
	}
	if err := finish(true); err != nil {
		return ExecutionHandle{}, false, fmt.Errorf("commit execution create intent: %w", err)
	}
	return handle, true, nil
}

// BeginExecutionOperation durably records, before an external operation on an
// existing handle is submitted, that it is about to be. It is conditional on
// the handle still being in expectedState with no operation open, so of
// several callers that read the same handle exactly one acquires it; the
// others get ErrExecutionOperationInFlight and must submit nothing. It returns
// the operation identity every later write about this operation must present.
func (s *Store) BeginExecutionOperation(ctx context.Context, externalID, kind, expectedState string) (string, error) {
	if expectedState == ExecutionHandleReleased {
		return "", ErrExecutionReleased
	}
	if externalID == "" || kind == "" || expectedState == "" || expectedState == ExecutionHandleUnknown {
		return "", ErrExecutionHandleConflict
	}
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return "", err
	}
	defer finish(false)
	// The external ID is unique only per executor. Inside this immediate
	// transaction (it holds the write lock, so nothing changes between this
	// read and the write below) it must name exactly one handle: otherwise
	// nothing is checked or written.
	var handles int
	var attempt string
	if err = c.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MIN(attempt_id), '') FROM execution_handles WHERE external_id=?`, externalID).Scan(&handles, &attempt); err != nil {
		return "", err
	}
	if handles == 0 {
		return "", ErrExecutionHandleNotFound
	}
	if handles > 1 {
		return "", ErrExecutionHandleConflict
	}
	if err = checkCleanupAcquire(ctx, c, attempt, kind); err != nil {
		return "", err
	}
	operationID := newStoreID("operation")
	// The guarded write acquires only when the external ID names exactly one
	// handle, and any release progress except NONE/PENDING fences it: a completed one
	// permanently, an unfinished one (for example a legacy DRAIN of unknown
	// outcome that never held the admission) until it is reconciled.
	result, err := c.ExecContext(ctx, `UPDATE execution_handles SET state = ?, op_id = ?, op_kind = ?
 WHERE external_id = ? AND state = ? AND op_id = ''
 AND (SELECT COUNT(*) FROM execution_handles same WHERE same.external_id = execution_handles.external_id) = 1
 AND NOT EXISTS (
   SELECT 1 FROM release_progress p JOIN task_attempts a ON a.id = execution_handles.attempt_id
   WHERE p.task_id = a.task_id AND p.attempt_id = a.id AND NOT(p.step = ? AND p.state = ?)
 )`, ExecutionHandleUnknown, operationID, kind, externalID, expectedState, ReleaseStepNone, ReleaseStatePending)
	if err != nil {
		return "", fmt.Errorf("record execution operation intent: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return "", fmt.Errorf("count execution operation intent: %w", err)
	}
	if changed == 1 {
		if err = finish(true); err != nil {
			return "", err
		}
		return operationID, nil
	}
	if err = finish(false); err != nil {
		return "", err
	}
	handle, readErr := s.GetExecutionHandleByExternalID(ctx, externalID)
	if errors.Is(readErr, ErrExecutionHandleNotFound) {
		return "", ErrExecutionHandleNotFound
	}
	if readErr != nil {
		return "", readErr
	}
	completed, releaseErr := completedExecutionRelease(ctx, s.db, handle.TaskID, handle.AttemptID)
	if releaseErr != nil {
		return "", releaseErr
	}
	if handle.State == ExecutionHandleReleased || completed {
		return "", ErrExecutionReleased
	}
	return "", ErrExecutionOperationInFlight
}

type executionReleaseQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// externalIDAmbiguous reports an external identity that names more than one
// handle. The schema makes it unique only per executor; the guarded writes
// above never change such a handle, and this read only classifies the refusal.
func (s *Store) externalIDAmbiguous(ctx context.Context, externalID string) (bool, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM execution_handles WHERE external_id = ?", externalID).Scan(&count); err != nil {
		return false, fmt.Errorf("count execution handles: %w", err)
	}
	return count > 1, nil
}

// unfinishedExecutionRelease preserves uncertain or malformed release evidence.
// Only NONE/PENDING proves no submission, and DONE/COMPLETED proves completion.
func unfinishedExecutionRelease(ctx context.Context, query executionReleaseQueryer, taskID, attemptID string) (bool, error) {
	var unfinished int
	if err := query.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM release_progress WHERE task_id = ? AND attempt_id = ? AND NOT (step = ? AND state = ?) AND NOT (step = ? AND state = ?))`, taskID, attemptID, ReleaseStepNone, ReleaseStatePending, ReleaseStepDone, ReleaseStateCompleted).Scan(&unfinished); err != nil {
		return false, fmt.Errorf("read execution release fence: %w", err)
	}
	return unfinished != 0, nil
}

func completedExecutionRelease(ctx context.Context, query executionReleaseQueryer, taskID, attemptID string) (bool, error) {
	progress, err := scanReleaseProgress(query.QueryRowContext(ctx, `SELECT id, task_id, attempt_id, vmid, generation, kube_node, step, state, error_summary, updated_at
 FROM release_progress WHERE task_id = ? AND attempt_id = ?`, taskID, attemptID))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read execution release fence: %w", err)
	}
	if err := validateStoredReleaseProgress(progress); err != nil {
		return false, err
	}
	return progress.Step == ReleaseStepDone && progress.State == ReleaseStateCompleted, nil
}

// BindExecutionOperationTarget records the external identity an unresolved
// operation turned out to concern. The operation stays unresolved.
func (s *Store) BindExecutionOperationTarget(ctx context.Context, attemptID, operationID, externalID string) error {
	if attemptID == "" || operationID == "" || externalID == "" {
		return ErrExecutionHandleConflict
	}
	result, err := s.db.ExecContext(ctx, "UPDATE execution_handles SET external_id = ? WHERE attempt_id = ? AND op_id = ?", externalID, attemptID, operationID)
	if err != nil {
		return fmt.Errorf("bind execution operation target: %w", err)
	}
	if changed, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("count execution operation target: %w", err)
	} else if changed != 1 {
		return ErrExecutionHandleStale
	}
	return nil
}

// ResolveExecutionOperation settles the exact operation identified by
// operationID: the definitive outcome of the operation itself, or an
// observation of its effect. It writes the resulting state (and the external
// identity, which a creation learns) and clears the operation in one
// conditional UPDATE; it changes nothing when the handle no longer carries
// that operation.
func (s *Store) ResolveExecutionOperation(ctx context.Context, attemptID, operationID, externalID, state string) error {
	if attemptID == "" || operationID == "" || externalID == "" || state == "" || state == ExecutionHandleUnknown || state == ExecutionHandleReleased {
		return ErrExecutionHandleConflict
	}
	result, err := s.db.ExecContext(ctx, "UPDATE execution_handles SET external_id = ?, state = ?, op_id = '', op_kind = '' WHERE attempt_id = ? AND op_id = ?", externalID, state, attemptID, operationID)
	if err != nil {
		return fmt.Errorf("resolve execution operation: %w", err)
	}
	if changed, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("count execution operation resolution: %w", err)
	} else if changed != 1 {
		return ErrExecutionHandleStale
	}
	return nil
}

// AbandonExecutionCreate removes the intent of a creation that was
// definitively not applied, so the attempt has no handle again. It acts only
// on the handle that still carries that creation's operation identity.
func (s *Store) AbandonExecutionCreate(ctx context.Context, attemptID, operationID string) error {
	if attemptID == "" || operationID == "" {
		return ErrExecutionHandleConflict
	}
	result, err := s.db.ExecContext(ctx, "DELETE FROM execution_handles WHERE attempt_id = ? AND op_id = ? AND op_kind = ?", attemptID, operationID, ExecutionOperationCreate)
	if err != nil {
		return fmt.Errorf("abandon execution create intent: %w", err)
	}
	if changed, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("count abandoned execution create intent: %w", err)
	} else if changed != 1 {
		return ErrExecutionHandleStale
	}
	return nil
}

// UpdateExecutionHandleStateIf records an observation. It is conditional on
// the handle still being in expectedState with no operation open: a snapshot
// taken before a mutation recorded its intent cannot overwrite it.
func (s *Store) UpdateExecutionHandleStateIf(ctx context.Context, externalID, expectedState, state string) error {
	// UNKNOWN is entered and left only through an operation identity: a bare
	// UNKNOWN has no evidence that could settle it, and rewriting one would
	// reopen a mutation whose outcome nobody observed.
	if expectedState == ExecutionHandleReleased {
		return ErrExecutionReleased
	}
	if externalID == "" || expectedState == "" || state == "" || expectedState == ExecutionHandleUnknown || state == ExecutionHandleUnknown || state == ExecutionHandleReleased {
		return ErrExecutionHandleConflict
	}
	result, err := s.db.ExecContext(ctx, `UPDATE execution_handles SET state = ? WHERE external_id = ? AND state = ? AND op_id = ''
 AND (SELECT COUNT(*) FROM execution_handles same WHERE same.external_id = execution_handles.external_id) = 1`, state, externalID, expectedState)
	if err != nil {
		return fmt.Errorf("update execution handle: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count execution handle update: %w", err)
	}
	if count == 1 {
		return nil
	}
	if ambiguous, err := s.externalIDAmbiguous(ctx, externalID); err != nil {
		return err
	} else if ambiguous {
		return ErrExecutionHandleConflict
	}
	if count == 0 {
		if _, readErr := s.GetExecutionHandleByExternalID(ctx, externalID); errors.Is(readErr, ErrExecutionHandleNotFound) {
			return ErrExecutionHandleNotFound
		}
		return ErrExecutionHandleStale
	}
	return nil
}

// ExecutionAdmission is the exclusive admission a capacity release holds on an
// attempt's execution handle. Held is false when there is nothing to
// coordinate: the attempt does not exist, so no executor operation can.
type ExecutionAdmission struct {
	OperationID string
	Held        bool
}

const releasePlaceholderPrefix = "release:"

// BeginExecutionRelease takes, before any release step may submit, the one
// exclusive admission on the attempt's execution handle, durably, in the same
// row an executor operation acquires. While it is held every executor
// operation (CREATE, CANCEL, MESSAGE, observation) is refused at its own
// acquire, across processes and restarts; it is released only by
// EndExecutionRelease when the release has completed.
//
// A handle already held by a RELEASE is adopted: a release is single per
// attempt (its progress row is), and a restarted or overlapping caller
// continues under the same admission. A handle with any other unresolved
// operation is refused with ErrExecutionOperationInFlight: the operation must
// be settled by observing its own effect first. An attempt that has no handle
// yet gets a placeholder, so that a creation cannot start under a release.
func (s *Store) BeginExecutionRelease(ctx context.Context, taskID, attemptID string) (ExecutionAdmission, error) {
	return s.beginExecutionRelease(ctx, taskID, attemptID, nil)
}

// BeginExecutionReleaseAtRevision binds the custody/idle proof to the revision
// checked before admission. The writer lock serializes this comparison with
// initial and subsequent turns; a stale proof creates no admission.
func (s *Store) BeginExecutionReleaseAtRevision(ctx context.Context, taskID, attemptID string, revision int64) (ExecutionAdmission, error) {
	if revision < 0 {
		return ExecutionAdmission{}, ErrExecutionProtocolConflict
	}
	return s.beginExecutionRelease(ctx, taskID, attemptID, &revision)
}

func (s *Store) beginExecutionRelease(ctx context.Context, taskID, attemptID string, revision *int64) (ExecutionAdmission, error) {
	tx, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return ExecutionAdmission{}, fmt.Errorf("begin execution release admission: %w", err)
	}
	defer finish(false)
	if revision != nil {
		in, err := readExecutionInput(ctx, tx, taskID, attemptID)
		if err != nil {
			return ExecutionAdmission{}, err
		}
		if in.Revision != *revision {
			return ExecutionAdmission{}, ErrExecutionProtocolConflict
		}
	}
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM task_attempts WHERE id = ? AND task_id = ?", attemptID, taskID).Scan(&exists); err == sql.ErrNoRows {
		return ExecutionAdmission{}, nil
	} else if err != nil {
		return ExecutionAdmission{}, fmt.Errorf("check attempt for release admission: %w", err)
	}
	if err := checkCleanupAcquire(ctx, tx, attemptID, ExecutionOperationRelease); err != nil {
		return ExecutionAdmission{}, err
	}
	var id, externalID, state, operationID, kind string
	err = tx.QueryRowContext(ctx, "SELECT id, external_id, state, op_id, op_kind FROM execution_handles WHERE attempt_id = ? ORDER BY id LIMIT 1", attemptID).Scan(&id, &externalID, &state, &operationID, &kind)
	switch {
	case err == sql.ErrNoRows:
		operationID = newStoreID("operation")
		if _, err := tx.ExecContext(ctx, "INSERT INTO execution_handles(id,attempt_id,executor,external_id,state,op_id,op_kind) VALUES (?,?,?,?,?,?,?)", newStoreID("execution"), attemptID, "release", releasePlaceholderPrefix+attemptID, ExecutionHandleUnknown, operationID, ExecutionOperationRelease); err != nil {
			return ExecutionAdmission{}, fmt.Errorf("insert release admission: %w", err)
		}
	case err != nil:
		return ExecutionAdmission{}, fmt.Errorf("load execution handle: %w", err)
	case state == ExecutionHandleReleased:
		return ExecutionAdmission{}, ErrExecutionReleased
	case kind == ExecutionOperationRelease && operationID != "":
		// Adopt: this release already holds the handle.
	case operationID != "" || state == ExecutionHandleUnknown:
		return ExecutionAdmission{}, ErrExecutionOperationInFlight
	default:
		operationID = newStoreID("operation")
		result, err := tx.ExecContext(ctx, "UPDATE execution_handles SET state = ?, op_id = ?, op_kind = ? WHERE id = ? AND state = ? AND op_id = ''", ExecutionHandleUnknown, operationID, ExecutionOperationRelease, id, state)
		if err != nil {
			return ExecutionAdmission{}, fmt.Errorf("record release admission: %w", err)
		}
		if changed, err := result.RowsAffected(); err != nil || changed != 1 {
			return ExecutionAdmission{}, ErrExecutionOperationInFlight
		}
	}
	if err := finish(true); err != nil {
		return ExecutionAdmission{}, fmt.Errorf("commit release admission: %w", err)
	}
	return ExecutionAdmission{OperationID: operationID, Held: true}, nil
}

// EndExecutionRelease settles the release's admission once the release has
// completed: the handle becomes RELEASED, terminally (a placeholder row is kept
// as that record). A legacy DONE/COMPLETED record also permits installing this
// fence for an absent or resolved handle. An unresolved non-RELEASE operation
// is never cleared by inference from that historical completion.
func (s *Store) EndExecutionRelease(ctx context.Context, taskID, attemptID string) error {
	tx, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return fmt.Errorf("begin execution release settlement: %w", err)
	}
	defer finish(false)
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM task_attempts WHERE id = ? AND task_id = ?", attemptID, taskID).Scan(&exists); err == sql.ErrNoRows {
		// No executor can act without this attempt. If it is ever introduced,
		// completed progress is still checked at execution admission.
		return nil
	} else if err != nil {
		return fmt.Errorf("check attempt for release settlement: %w", err)
	}
	completed, err := completedExecutionRelease(ctx, tx, taskID, attemptID)
	if err != nil {
		return err
	}
	var id, externalID, state, operationID, kind string
	err = tx.QueryRowContext(ctx, "SELECT id, external_id, state, op_id, op_kind FROM execution_handles WHERE attempt_id = ? ORDER BY id LIMIT 1", attemptID).Scan(&id, &externalID, &state, &operationID, &kind)
	if err == sql.ErrNoRows {
		if !completed {
			return nil
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO execution_handles(id,attempt_id,executor,external_id,state,op_id,op_kind) VALUES (?,?,?,?,?,'','')", newStoreID("execution"), attemptID, "release", releasePlaceholderPrefix+attemptID, ExecutionHandleReleased); err != nil {
			return fmt.Errorf("record legacy completed release fence: %w", err)
		}
		if err := finish(true); err != nil {
			return fmt.Errorf("commit legacy completed release fence: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("load execution handle: %w", err)
	}
	if state == ExecutionHandleReleased {
		return nil
	}
	if kind != ExecutionOperationRelease || operationID == "" {
		if !completed {
			return nil
		}
		if operationID != "" || kind != "" || state == ExecutionHandleUnknown {
			return ErrExecutionOperationInFlight
		}
	}
	// The row stays, placeholder or not: it is the durable record that the
	// attempt's execution is over, and the database refuses to change,
	// remove or replace it.
	result, err := tx.ExecContext(ctx, "UPDATE execution_handles SET state = ?, op_id = '', op_kind = '' WHERE id = ? AND state = ? AND op_id = ? AND op_kind = ?", ExecutionHandleReleased, id, state, operationID, kind)
	if err != nil {
		return fmt.Errorf("settle release admission: %w", err)
	}
	if changed, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("count release admission settlement: %w", err)
	} else if changed != 1 {
		return ErrExecutionHandleStale
	}
	if err := finish(true); err != nil {
		return fmt.Errorf("commit release settlement: %w", err)
	}
	return nil
}
