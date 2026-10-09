package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	ReleaseStepNone              = "NONE"
	ReleaseStepCordon            = "CORDON"
	ReleaseStepDrain             = "DRAIN"
	ReleaseStepRemoveNode        = "REMOVE_NODE"
	ReleaseStepVerifyNodeRemoved = "VERIFY_NODE_REMOVED"
	ReleaseStepVerifyIdentity    = "VERIFY_IDENTITY"
	ReleaseStepStop              = "STOP"
	ReleaseStepVerifyStopped     = "VERIFY_STOPPED"
	ReleaseStepDestroy           = "DESTROY"
	ReleaseStepDone              = "DONE"
	ReleaseStatePending          = "PENDING"
	ReleaseStateRunning          = "RUNNING"
	ReleaseStateUnknown          = "UNKNOWN"
	ReleaseStateCompleted        = "COMPLETED"
)

var (
	ErrReleaseProgressConflict  = errors.New("release progress conflicts with existing identity")
	ErrReleaseProgressInvalid   = errors.New("release progress is invalid")
	ErrReleaseProgressNotFound  = errors.New("release progress not found")
	ErrReleaseProgressRegress   = errors.New("release progress cannot move backwards")
	ErrReleaseProgressReconcile = errors.New("release progress cannot be reconciled")
)

type ReleaseProgressRequest struct {
	TaskID, AttemptID    string
	VMID                 int
	Generation, KubeNode string
}
type ReleaseProgress struct {
	ID, TaskID, AttemptID                                      string
	VMID                                                       int
	Generation, KubeNode, Step, State, ErrorSummary, UpdatedAt string
}

var releaseStepOrder = map[string]int{
	ReleaseStepNone: 0, ReleaseStepCordon: 1, ReleaseStepDrain: 2,
	ReleaseStepRemoveNode: 3, ReleaseStepVerifyNodeRemoved: 4,
	ReleaseStepVerifyIdentity: 5, ReleaseStepStop: 6,
	ReleaseStepVerifyStopped: 7, ReleaseStepDestroy: 8, ReleaseStepDone: 9,
}

func (s *Store) EnsureReleaseProgress(ctx context.Context, request ReleaseProgressRequest) (ReleaseProgress, bool, error) {
	if err := validateReleaseProgressRequest(request); err != nil {
		return ReleaseProgress{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ReleaseProgress{}, false, fmt.Errorf("begin release progress: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	existing, err := scanReleaseProgress(tx.QueryRowContext(ctx, `SELECT id, task_id, attempt_id, vmid, generation, kube_node, step, state, error_summary, updated_at FROM release_progress WHERE task_id = ? AND attempt_id = ?`, request.TaskID, request.AttemptID))
	if err == nil {
		if existing.VMID != request.VMID || existing.Generation != request.Generation || existing.KubeNode != request.KubeNode {
			return ReleaseProgress{}, false, ErrReleaseProgressConflict
		}
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ReleaseProgress{}, false, fmt.Errorf("read release progress: %w", err)
	}
	progress := ReleaseProgress{ID: newStoreID("release"), TaskID: request.TaskID, AttemptID: request.AttemptID, VMID: request.VMID, Generation: request.Generation, KubeNode: request.KubeNode, Step: ReleaseStepNone, State: ReleaseStatePending, UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if _, err := tx.ExecContext(ctx, `INSERT INTO release_progress(id, task_id, attempt_id, vmid, generation, kube_node, step, state, error_summary, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, progress.ID, progress.TaskID, progress.AttemptID, progress.VMID, progress.Generation, progress.KubeNode, progress.Step, progress.State, "", progress.UpdatedAt); err != nil {
		return ReleaseProgress{}, false, fmt.Errorf("insert release progress: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ReleaseProgress{}, false, fmt.Errorf("commit release progress: %w", err)
	}
	return progress, true, nil
}

func (s *Store) GetReleaseProgress(ctx context.Context, taskID, attemptID string) (ReleaseProgress, error) {
	progress, err := scanReleaseProgress(s.db.QueryRowContext(ctx, `SELECT id, task_id, attempt_id, vmid, generation, kube_node, step, state, error_summary, updated_at FROM release_progress WHERE task_id = ? AND attempt_id = ?`, taskID, attemptID))
	if errors.Is(err, sql.ErrNoRows) {
		return ReleaseProgress{}, ErrReleaseProgressNotFound
	}
	if err != nil {
		return ReleaseProgress{}, fmt.Errorf("read release progress: %w", err)
	}
	if err := validateStoredReleaseProgress(progress); err != nil {
		return ReleaseProgress{}, err
	}
	return progress, nil
}

// UpdateReleaseProgress permits idempotent checkpoints, forward-only steps,
// and explicit UNKNOWN. It never infers external progress and never leaves
// UNKNOWN.
func (s *Store) UpdateReleaseProgress(ctx context.Context, taskID, attemptID, step, state, errorSummary string) error {
	if _, ok := releaseStepOrder[step]; !ok || !validReleaseState(state) || len(errorSummary) > 2048 {
		return ErrReleaseProgressInvalid
	}
	current, err := s.GetReleaseProgress(ctx, taskID, attemptID)
	if err != nil {
		return err
	}
	if releaseStepOrder[step] < releaseStepOrder[current.Step] {
		return ErrReleaseProgressRegress
	}
	// An unresolved step is settled only by ReconcileReleaseObservation, which
	// binds an exact observation. A checkpoint can neither complete it nor
	// move past it.
	if current.State == ReleaseStateUnknown && state != ReleaseStateUnknown {
		return ErrReleaseProgressReconcile
	}
	if releaseStepOrder[step] == releaseStepOrder[current.Step] && current.State == ReleaseStateCompleted && state != ReleaseStateCompleted {
		return ErrReleaseProgressRegress
	}
	// The write is conditional on the row that was just validated, so a
	// concurrent settlement cannot be overwritten by a stale checkpoint.
	result, err := s.db.ExecContext(ctx, "UPDATE release_progress SET step = ?, state = ?, error_summary = ?, updated_at = ? WHERE task_id = ? AND attempt_id = ? AND step = ? AND state = ? AND updated_at = ?", step, state, errorSummary, time.Now().UTC().Format(time.RFC3339Nano), taskID, attemptID, current.Step, current.State, current.UpdatedAt)
	if err != nil {
		return fmt.Errorf("update release progress: %w", err)
	}
	if changed, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("update release progress: %w", err)
	} else if changed != 1 {
		return fmt.Errorf("%w: release progress changed while it was being updated", ErrReleaseProgressConflict)
	}
	return nil
}

// Release observation resolutions: the operator asserts the external
// effect was verified present (advance without replay) or verified absent
// (reopen this step for retry). Anything ambiguous refuses recovery.
const (
	ReleaseResolutionObserved = "effect_observed"
	ReleaseResolutionAbsent   = "effect_absent"
)

// ReleaseObservation binds an operator's release confirmation to the exact
// observed step. The proof is an external observation summary; the store
// does not verify it, but it transactionally compares the whole tuple.
type ReleaseObservation struct {
	Proof        string
	ExpectedStep string
	Resolution   string
	Nonce        string
	// ExpectedUpdatedAt binds the confirmation to the exact observed
	// occurrence: the progress row's updated_at when the operator read it.
	// A new UNKNOWN occurrence advances the marker, refusing old observations.
	ExpectedUpdatedAt string
	Audit             ReconcileAudit
}

// ReconcileReleaseObservation records an operator's observation of one exact
// UNKNOWN release step. Verification steps (VERIFY_*) reopen for a trusted
// re-check: their completion is performed, never asserted. Effect steps
// settle only on an observed effect, advancing without replay; an absent or
// ambiguous effect keeps UNKNOWN. Step, state, identity, nonce and audit
// settle atomically in one transaction. It never advances, deletes, or
// skips the release sequence.
func (s *Store) ReconcileReleaseObservation(ctx context.Context, taskID, attemptID string, vmid int, generation, kubeNode, expectedStep, resolution, nonce, expectedUpdatedAt string, audit ReconcileAudit, proof string) error {
	if vmid < 3000 || vmid > 3899 || strings.TrimSpace(generation) == "" || strings.TrimSpace(kubeNode) == "" {
		return ErrReleaseProgressInvalid
	}
	if _, ok := releaseStepOrder[expectedStep]; !ok {
		return ErrReleaseProgressInvalid
	}
	if resolution != ReleaseResolutionObserved && resolution != ReleaseResolutionAbsent {
		return ErrReleaseProgressInvalid
	}
	if strings.TrimSpace(nonce) == "" || len(nonce) > 128 || !validOccurrenceMarker(expectedUpdatedAt) {
		return ErrReleaseProgressInvalid
	}
	if strings.TrimSpace(proof) == "" || len(proof) > 2048 {
		return ErrReleaseProgressReconcile
	}
	summary := "reconciled: " + strings.TrimSpace(proof) + " | resolution=" + resolution + " nonce=" + nonce + " operator=" + audit.Operator + " confirmation=" + strings.TrimSpace(audit.Confirmation) + " evidence_ref=" + strings.TrimSpace(audit.EvidenceRef)
	if len(summary) > 2048 {
		return ErrReleaseProgressReconcile
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin release observation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var step, state string
	var rowVMID int
	var rowGeneration, rowKubeNode, rowUpdatedAt string
	err = tx.QueryRowContext(ctx, `SELECT step, state, vmid, generation, kube_node, updated_at FROM release_progress WHERE task_id = ? AND attempt_id = ?`, taskID, attemptID).Scan(&step, &state, &rowVMID, &rowGeneration, &rowKubeNode, &rowUpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrReleaseProgressNotFound
	}
	if err != nil {
		return fmt.Errorf("read release progress: %w", err)
	}
	if !validOccurrenceMarker(rowUpdatedAt) {
		return ErrReleaseProgressInvalid
	}
	if state != ReleaseStateUnknown || step != expectedStep || rowVMID != vmid || rowGeneration != generation || rowKubeNode != kubeNode || rowUpdatedAt != expectedUpdatedAt {
		return ErrReleaseProgressReconcile
	}
	settled, ok := settledReleaseState(expectedStep, resolution)
	if !ok {
		return ErrReleaseProgressReconcile
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO release_recovery_confirmations(task_id, attempt_id, step, nonce, operator, confirmation, evidence_ref, resolution, consumed_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		taskID, attemptID, step, nonce, audit.Operator, strings.TrimSpace(audit.Confirmation), strings.TrimSpace(audit.EvidenceRef), resolution, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return ErrReleaseProgressReconcile
	}
	if _, err := tx.ExecContext(ctx, `UPDATE release_progress SET state = ?, error_summary = ?, updated_at = ? WHERE task_id = ? AND attempt_id = ?`, settled, summary, time.Now().UTC().Format(time.RFC3339Nano), taskID, attemptID); err != nil {
		return fmt.Errorf("reconcile release observation: %w", err)
	}
	event, err := json.Marshal(map[string]string{"claim_task_id": taskID, "attempt_id": attemptID, "vmid": strconv.Itoa(vmid), "generation": generation, "kube_node": kubeNode, "step": step, "expected_step": expectedStep, "expected_updated_at": rowUpdatedAt, "state": settled, "resolution": resolution, "nonce": nonce, "proof": strings.TrimSpace(proof), "operator": audit.Operator, "confirmation": strings.TrimSpace(audit.Confirmation), "evidence_ref": strings.TrimSpace(audit.EvidenceRef)})
	if err != nil {
		return fmt.Errorf("encode release reconciliation audit: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_events(id, task_id, attempt_id, event_type, payload_json, created_at) VALUES (?, ?, ?, ?, ?, ?)`, newStoreID("event"), taskID, attemptID, "release.reconciled", string(event), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("record release reconciliation: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit release observation: %w", err)
	}
	return nil
}

// GetReleaseReconcileAudit returns the latest settlement audit (by durable
// append order, never by timestamp text, which is not chronological across
// RFC3339Nano precisions or a stepped clock) for one exact task and attempt, or false when that attempt was never reconciled. The
// receipt survives later progression, claim removal, and restart because it
// lives in the append-only event ledger, not the mutable progress row.
func (s *Store) GetReleaseReconcileAudit(ctx context.Context, taskID, attemptID string) (map[string]string, bool, error) {
	var id, payload, createdAt string
	err := s.db.QueryRowContext(ctx, `SELECT id, payload_json, created_at FROM task_events WHERE task_id = ? AND attempt_id = ? AND event_type = 'release.reconciled' ORDER BY rowid DESC LIMIT 1`, taskID, attemptID).Scan(&id, &payload, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read release reconciliation audit: %w", err)
	}
	var audit map[string]string
	if err := json.Unmarshal([]byte(payload), &audit); err != nil {
		return nil, false, fmt.Errorf("decode release reconciliation audit: %w", err)
	}
	if err := s.validateReleaseReconcileAudit(ctx, taskID, attemptID, audit, id, createdAt); err != nil {
		return nil, false, err
	}
	audit["event_id"] = id
	audit["created_at"] = createdAt
	return audit, true, nil
}

// validOccurrenceMarker is the single timestamp contract for a release
// occurrence marker (release_progress.updated_at and a receipt's
// expected_updated_at): a well-formed RFC3339Nano instant, nothing else.
func validOccurrenceMarker(marker string) bool {
	_, err := time.Parse(time.RFC3339Nano, marker)
	return err == nil
}

// settledReleaseState is the one settlement rule shared by the writer and the
// receipt validator: verification steps are re-checked, never asserted, so an
// absent observation reopens them as PENDING; the external-effect steps
// (CORDON, DRAIN, REMOVE_NODE, STOP, DESTROY) settle COMPLETED only on an
// observed effect. Anything else, including NONE and DONE, is not a settlement.
func settledReleaseState(step, resolution string) (string, bool) {
	// NONE and DONE are bookkeeping markers, not external effects: observing
	// one cannot settle anything, and DONE would let the adapter drop the
	// claim without any release operation having run.
	if _, ok := releaseStepOrder[step]; !ok || step == ReleaseStepNone || step == ReleaseStepDone {
		return "", false
	}
	verify := strings.HasPrefix(step, "VERIFY_")
	switch {
	case verify && resolution == ReleaseResolutionAbsent:
		return ReleaseStatePending, true
	case !verify && resolution == ReleaseResolutionObserved:
		return ReleaseStateCompleted, true
	}
	return "", false
}

// validateReleaseReconcileAudit checks a persisted release settlement receipt
// as a record of that settlement: well-formed identity and occurrence marker,
// an internally possible step/resolution/state combination, event identity and
// time, agreement with the immutable release identity and with the
// single-use confirmation ledger row written in the same transaction. It does
// not compare the receipt with the current progress step, state or marker,
// which legitimately move on after the settlement.
func (s *Store) validateReleaseReconcileAudit(ctx context.Context, taskID, attemptID string, audit map[string]string, eventID, createdAt string) error {
	invalid := func(reason string) error {
		return fmt.Errorf("%w: release reconciliation audit %s", ErrReconcileAuditInvalid, reason)
	}
	if audit["claim_task_id"] != taskID || audit["attempt_id"] != attemptID {
		return invalid("targets another attempt")
	}
	if err := validateAuditEvent(eventID, createdAt); err != nil {
		return err
	}
	for _, key := range []string{"vmid", "generation", "kube_node", "step", "expected_step", "expected_updated_at", "state", "resolution", "nonce", "proof", "operator", "confirmation", "evidence_ref"} {
		if strings.TrimSpace(audit[key]) == "" {
			return invalid("misses " + key)
		}
	}
	vmid, err := strconv.Atoi(audit["vmid"])
	if err != nil || strconv.Itoa(vmid) != audit["vmid"] || vmid < 3000 || vmid > 3899 {
		return invalid("names an invalid worker VMID")
	}
	if !validOccurrenceMarker(audit["expected_updated_at"]) {
		return invalid("names an invalid occurrence marker")
	}
	if audit["expected_step"] != audit["step"] {
		return invalid("settles a different step than it observed")
	}
	if settled, ok := settledReleaseState(audit["step"], audit["resolution"]); !ok || settled != audit["state"] {
		return invalid("records an impossible settlement")
	}
	var progressVMID int
	var progressGeneration, progressNode string
	err = s.db.QueryRowContext(ctx, `SELECT vmid, generation, kube_node FROM release_progress WHERE task_id = ? AND attempt_id = ?`, taskID, attemptID).Scan(&progressVMID, &progressGeneration, &progressNode)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("read release progress identity: %w", err)
	case progressVMID != vmid || progressGeneration != audit["generation"] || progressNode != audit["kube_node"]:
		return invalid("names a different release identity")
	}
	var ledgerTask, ledgerAttempt, ledgerStep, ledgerOperator, ledgerConfirmation, ledgerEvidence, ledgerResolution string
	err = s.db.QueryRowContext(ctx, `SELECT task_id, attempt_id, step, operator, confirmation, evidence_ref, resolution FROM release_recovery_confirmations WHERE nonce = ?`, audit["nonce"]).Scan(&ledgerTask, &ledgerAttempt, &ledgerStep, &ledgerOperator, &ledgerConfirmation, &ledgerEvidence, &ledgerResolution)
	if errors.Is(err, sql.ErrNoRows) {
		return invalid("has no consumed confirmation")
	}
	if err != nil {
		return fmt.Errorf("read release confirmation ledger: %w", err)
	}
	if ledgerTask != taskID || ledgerAttempt != attemptID || ledgerStep != audit["step"] || ledgerOperator != audit["operator"] || ledgerConfirmation != audit["confirmation"] || ledgerEvidence != audit["evidence_ref"] || ledgerResolution != audit["resolution"] {
		return invalid("disagrees with its consumed confirmation")
	}
	return nil
}

// ReconcileReleaseProgress is the only way to reopen an UNKNOWN step. The
// proof is an external observation summary; this method does not verify it.
func (s *Store) ReconcileReleaseProgress(ctx context.Context, request ReleaseProgressRequest, proof string) error {
	if err := validateReleaseProgressRequest(request); err != nil || strings.TrimSpace(proof) == "" || len(proof) > 2048 {
		return ErrReleaseProgressReconcile
	}
	current, err := s.GetReleaseProgress(ctx, request.TaskID, request.AttemptID)
	if err != nil {
		return err
	}
	if current.VMID != request.VMID || current.Generation != request.Generation || current.KubeNode != request.KubeNode || current.State != ReleaseStateUnknown {
		return ErrReleaseProgressReconcile
	}
	_, err = s.db.ExecContext(ctx, "UPDATE release_progress SET state = ?, error_summary = ?, updated_at = ? WHERE task_id = ? AND attempt_id = ?", ReleaseStatePending, "reconciled: "+strings.TrimSpace(proof), time.Now().UTC().Format(time.RFC3339Nano), request.TaskID, request.AttemptID)
	if err != nil {
		return fmt.Errorf("reconcile release progress: %w", err)
	}
	return nil
}

func validateReleaseProgressRequest(request ReleaseProgressRequest) error {
	if request.TaskID == "" || request.AttemptID == "" || request.Generation == "" || request.KubeNode == "" || request.VMID < 3000 || request.VMID > 3899 {
		return ErrReleaseProgressInvalid
	}
	return nil
}
func validReleaseState(state string) bool {
	return state == ReleaseStatePending || state == ReleaseStateRunning || state == ReleaseStateUnknown || state == ReleaseStateCompleted
}

// ValidReleaseStep reports whether step names a known release-sequence step.
func ValidReleaseStep(step string) bool {
	_, ok := releaseStepOrder[step]
	return ok
}
func validateStoredReleaseProgress(progress ReleaseProgress) error {
	if progress.ID == "" || progress.TaskID == "" || progress.AttemptID == "" || progress.VMID < 3000 || progress.VMID > 3899 || progress.Generation == "" || progress.KubeNode == "" || !validReleaseState(progress.State) {
		return ErrReleaseProgressInvalid
	}
	if _, ok := releaseStepOrder[progress.Step]; !ok || !validOccurrenceMarker(progress.UpdatedAt) {
		return ErrReleaseProgressInvalid
	}
	return nil
}

type releaseProgressScanner interface{ Scan(...any) error }

func scanReleaseProgress(scanner releaseProgressScanner) (ReleaseProgress, error) {
	var progress ReleaseProgress
	err := scanner.Scan(&progress.ID, &progress.TaskID, &progress.AttemptID, &progress.VMID, &progress.Generation, &progress.KubeNode, &progress.Step, &progress.State, &progress.ErrorSummary, &progress.UpdatedAt)
	return progress, err
}
