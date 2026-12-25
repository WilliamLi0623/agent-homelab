package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

var ErrCancellationConflict = errors.New("cancellation identity conflicts or explicit attempt is required")
var ErrCancellationRequested = errors.New("execution cancellation or terminal maintenance is pending")

type CancellationRequest struct {
	ExpectedAttemptID string `json:"expected_attempt_id,omitempty"`
	IdempotencyKey    string `json:"idempotency_key,omitempty"`
}
type ExecutionMaintenance struct {
	AbsenceBinding        *wp.Binding     `json:"-"`
	ID                    string          `json:"id"`
	TaskID                string          `json:"task_id"`
	AttemptID             string          `json:"attempt_id,omitempty"`
	RequestKey            string          `json:"-"`
	Outcome               string          `json:"outcome"`
	State                 string          `json:"state"`
	CleanupState          string          `json:"cleanup_state"`
	PreviousRevision      int64           `json:"-"`
	Revision              int64           `json:"-"`
	Binding               wp.Binding      `json:"-"`
	OriginalOperationID   string          `json:"-"`
	OriginalOperationKind string          `json:"-"`
	StopRequest           *wp.StopRequest `json:"-"`
	StopReceipt           *wp.StopReceipt `json:"-"`
	TerminalRecorded      bool            `json:"-"`
}

const maintenanceColumns = `id,task_id,attempt_id,request_key,outcome,state,cleanup_state,previous_revision,revision,binding_json,original_op_id,original_op_kind,stop_request_json,stop_receipt_json,absence_binding_json,terminal_recorded`

func readMaintenance(ctx context.Context, q protocolQuery, clause string, args ...any) (ExecutionMaintenance, error) {
	var m ExecutionMaintenance
	var binding, request, receipt, absence string
	var terminal int
	err := q.QueryRowContext(ctx, `SELECT `+maintenanceColumns+` FROM execution_maintenance WHERE `+clause, args...).Scan(&m.ID, &m.TaskID, &m.AttemptID, &m.RequestKey, &m.Outcome, &m.State, &m.CleanupState, &m.PreviousRevision, &m.Revision, &binding, &m.OriginalOperationID, &m.OriginalOperationKind, &request, &receipt, &absence, &terminal)
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrExecutionProtocolNotFound
	}
	if err != nil {
		return m, err
	}
	m.TerminalRecorded = terminal == 1
	if binding != "" {
		if wp.DecodeCanonical([]byte(binding), &m.Binding) != nil ||
			m.Binding.TaskID != m.TaskID || m.Binding.AttemptID != m.AttemptID ||
			!wp.ValidID(m.Binding.TaskID) || !wp.ValidID(m.Binding.AttemptID) ||
			!wp.ValidDigest(m.Binding.SpecSHA256) || !wp.ValidID(m.Binding.KeyID) ||
			(m.Binding.JobUID != "" && !wp.ValidID(m.Binding.JobUID)) ||
			(m.Binding.PodUID != "" && !wp.ValidID(m.Binding.PodUID)) {
			return ExecutionMaintenance{}, ErrExecutionProtocol
		}
	}
	if request != "" {
		m.StopRequest = &wp.StopRequest{}
		if wp.DecodeCanonical([]byte(request), m.StopRequest) != nil || m.StopRequest.Validate() != nil ||
			m.StopRequest.OperationID != m.ID || m.StopRequest.PreviousRevision != m.PreviousRevision ||
			m.StopRequest.Revision != m.Revision || m.StopRequest.Binding != m.Binding {
			return ExecutionMaintenance{}, ErrExecutionProtocol
		}
	}
	if receipt != "" {
		m.StopReceipt = &wp.StopReceipt{}
		if m.StopRequest == nil || wp.DecodeCanonical([]byte(receipt), m.StopReceipt) != nil || m.StopReceipt.ValidateFor(*m.StopRequest) != nil || m.StopReceipt.State != wp.StopQuiescent {
			return ExecutionMaintenance{}, ErrExecutionProtocol
		}
	}
	if absence != "" {
		m.AbsenceBinding = &wp.Binding{}
		if wp.DecodeCanonical([]byte(absence), m.AbsenceBinding) != nil || m.AbsenceBinding.Validate() != nil || !maintenanceBindingExtends(m.Binding, *m.AbsenceBinding) {
			return ExecutionMaintenance{}, ErrExecutionProtocol
		}
	}
	// Bind persisted evidence to the authoritative cancellation fence, including
	// on replay. A valid envelope for some other operation is not our proof.
	if m.StopRequest != nil || m.AbsenceBinding != nil {
		in, err := readExecutionInput(ctx, q, m.TaskID, m.AttemptID)
		if err != nil || !in.CancelRequested || in.CancellationID != m.ID || in.Revision != m.Revision ||
			(m.StopRequest != nil && m.StopRequest.Binding != in.Binding) ||
			(m.AbsenceBinding != nil && *m.AbsenceBinding != in.Binding) {
			return ExecutionMaintenance{}, ErrExecutionProtocol
		}
	}
	return m, nil
}

// Maintenance may capture identity before Job/Pod readback pins arrive. Only
// those missing pins may be completed; every established component is sticky.
func maintenanceBindingExtends(old, next wp.Binding) bool {
	return old.TaskID == next.TaskID && old.AttemptID == next.AttemptID &&
		old.SpecSHA256 == next.SpecSHA256 && old.KeyID == next.KeyID &&
		(old.JobUID == "" || old.JobUID == next.JobUID) &&
		(old.PodUID == "" || old.PodUID == next.PodUID)
}
func (s *Store) GetExecutionMaintenance(ctx context.Context, task, attempt string) (ExecutionMaintenance, error) {
	return readMaintenance(ctx, s.db, "task_id=? AND attempt_id=?", task, attempt)
}
func (s *Store) GetCancellation(ctx context.Context, id string) (ExecutionMaintenance, error) {
	return readMaintenance(ctx, s.db, "id=?", id)
}

// checkExecutionAdmission is called inside the transaction that acquires an
// external effect. Legacy test fixtures without task rows remain explicit seams.
func checkExecutionAdmission(ctx context.Context, q protocolQuery, task, attempt string) error {
	if err := checkExecutionEvidence(ctx, q, task, attempt); err != nil {
		return err
	}
	return checkAttemptNotUnknown(ctx, q, task, attempt)
}

// checkExecutionEvidence is the fence shared by fresh admission and by the
// settlement of an operation that was already issued.
func checkExecutionEvidence(ctx context.Context, q protocolQuery, task, attempt string) error {
	var denied int
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id=? AND state IN ('SUCCEEDED','FAILED','BLOCKED','CANCELLED')) OR EXISTS(SELECT 1 FROM execution_maintenance WHERE task_id=? AND attempt_id=?) OR EXISTS(SELECT 1 FROM execution_inputs WHERE task_id=? AND attempt_id=? AND cancel_requested=1) OR EXISTS(SELECT 1 FROM task_attempts a JOIN task_attempts later ON later.task_id=a.task_id AND later.attempt_number>a.attempt_number WHERE a.id=? AND a.task_id=?)`, task, task, attempt, task, attempt, attempt, task).Scan(&denied)
	if err != nil {
		return err
	}
	if denied != 0 {
		return ErrCancellationRequested
	}
	return nil
}

// An UNKNOWN attempt has an operation of unknown outcome. It acquires no new
// external effect until it is explicitly reconciled; settlement of
// already-issued operations uses checkExecutionEvidence instead.
func checkAttemptNotUnknown(ctx context.Context, q protocolQuery, task, attempt string) error {
	var unknown int
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_attempts WHERE id=? AND task_id=? AND state='UNKNOWN')`, attempt, task).Scan(&unknown); err != nil {
		return err
	}
	if unknown != 0 {
		return ErrAttemptRequiresReconciliation
	}
	return nil
}

func (s *Store) RequestTaskCancellation(ctx context.Context, task string, in CancellationRequest) (ExecutionMaintenance, error) {
	if !wp.ValidID(task) || (in.ExpectedAttemptID != "" && !wp.ValidID(in.ExpectedAttemptID)) || (in.IdempotencyKey != "" && !wp.ValidID(in.IdempotencyKey)) {
		return ExecutionMaintenance{}, ErrCancellationConflict
	}
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return ExecutionMaintenance{}, err
	}
	defer finish(false)
	if in.IdempotencyKey != "" {
		old, e := readMaintenance(ctx, c, "task_id=? AND request_key=?", task, in.IdempotencyKey)
		if e == nil {
			if old.Outcome != "CANCELLED" {
				return old, ErrCancellationConflict
			}
			if in.ExpectedAttemptID != "" && in.ExpectedAttemptID != old.AttemptID {
				return old, ErrCancellationConflict
			}
			return old, nil
		}
		if !errors.Is(e, ErrExecutionProtocolNotFound) {
			return old, e
		}
	}
	t, err := getTask(ctx, c, task)
	if errors.Is(err, sql.ErrNoRows) {
		return ExecutionMaintenance{}, ErrTaskNotFound
	}
	if err != nil {
		return ExecutionMaintenance{}, err
	}
	var attempt string
	var number int
	err = c.QueryRowContext(ctx, `SELECT id,attempt_number FROM task_attempts WHERE task_id=? ORDER BY attempt_number DESC LIMIT 1`, task).Scan(&attempt, &number)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ExecutionMaintenance{}, err
	}
	if in.ExpectedAttemptID != "" && in.ExpectedAttemptID != attempt {
		return ExecutionMaintenance{}, ErrCancellationConflict
	}
	if in.ExpectedAttemptID == "" {
		var priorTarget int
		if err = c.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM execution_maintenance WHERE task_id=? AND attempt_id<>? AND outcome='CANCELLED')`, task, attempt).Scan(&priorTarget); err != nil {
			return ExecutionMaintenance{}, err
		}
		if number > 1 || priorTarget != 0 {
			return ExecutionMaintenance{}, ErrCancellationConflict
		}
	}
	old, e := readMaintenance(ctx, c, "task_id=? AND attempt_id=?", task, attempt)
	if e == nil {
		if old.Outcome != "CANCELLED" {
			return old, ErrCancellationConflict
		}
		if in.IdempotencyKey != "" && old.RequestKey != in.IdempotencyKey {
			return old, ErrCancellationConflict
		}
		return old, nil
	}
	if !errors.Is(e, ErrExecutionProtocolNotFound) {
		return old, e
	}
	if t.State == domain.TaskSucceeded || t.State == domain.TaskFailed || t.State == domain.TaskBlocked || t.State == domain.TaskCancelled {
		return ExecutionMaintenance{}, ErrCancellationConflict
	}
	key := in.IdempotencyKey
	if key == "" {
		key = "compat-" + attempt
		if attempt == "" {
			key = "compat-cold"
		}
	}
	m := ExecutionMaintenance{ID: newStoreID("cancel"), TaskID: task, AttemptID: attempt, RequestKey: key, Outcome: "CANCELLED", State: "REQUESTED", CleanupState: "PENDING"}
	if err = s.insertMaintenance(ctx, c, &m); err != nil {
		return m, err
	}

	requested, _ := json.Marshal(map[string]string{"cancellation_id": m.ID, "attempt_id": m.AttemptID})
	if _, err = c.ExecContext(ctx, `INSERT INTO task_events(id,task_id,attempt_id,event_type,payload_json,created_at) VALUES(?,?,?,'task.cancellation_requested',?,?)`, m.ID+"-requested", task, attempt, string(requested), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return m, err
	}
	var effects int
	if err = c.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM execution_handles WHERE attempt_id=?) + (SELECT count(*) FROM capacity_nodes WHERE task_id=? AND attempt_id=?) + (SELECT count(*) FROM execution_capacity_admissions WHERE attempt_id=?)`, attempt, task, attempt, attempt).Scan(&effects); err != nil {
		return m, err
	}
	if effects == 0 {
		if err = settleMaintenanceTerminal(ctx, c, &m, true); err != nil {
			return m, err
		}
		m.CleanupState = "DONE"
		if _, err = c.ExecContext(ctx, `UPDATE execution_maintenance SET cleanup_state='DONE' WHERE id=?`, m.ID); err != nil {
			return m, err
		}
	}
	if err = finish(true); err != nil {
		return m, err
	}
	return m, nil
}

func (s *Store) insertMaintenance(ctx context.Context, c *sql.Conn, m *ExecutionMaintenance) error {
	if err := rejectAdmittedCleanup(ctx, c, m.TaskID, m.AttemptID); err != nil {
		return err
	}
	input, err := readExecutionInput(ctx, c, m.TaskID, m.AttemptID)
	if err == nil {
		if input.CancelRequested || input.Revision > wp.MaxTurnRevision {
			return ErrCancellationConflict
		}
		m.Binding = input.Binding
		m.PreviousRevision = input.Revision
		m.Revision = input.Revision + 1
		if _, err = c.ExecContext(ctx, `UPDATE execution_inputs SET cancel_requested=1,cancellation_id=?,revision=revision+1 WHERE task_id=? AND attempt_id=? AND revision=? AND cancel_requested=0`, m.ID, m.TaskID, m.AttemptID, input.Revision); err != nil {
			return err
		}
	} else if !errors.Is(err, ErrExecutionProtocolNotFound) {
		return err
	}
	h, err := protocolHandle(ctx, c, m.AttemptID)
	if err == nil {
		m.OriginalOperationID = h.OperationID
		m.OriginalOperationKind = h.OperationKind
	}
	binding := ""
	if m.Binding.TaskID != "" {
		b, _ := json.Marshal(m.Binding)
		binding = string(b)
	}
	_, err = c.ExecContext(ctx, `INSERT INTO execution_maintenance(id,task_id,attempt_id,request_key,outcome,state,cleanup_state,previous_revision,revision,binding_json,original_op_id,original_op_kind) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, m.ID, m.TaskID, m.AttemptID, m.RequestKey, m.Outcome, m.State, m.CleanupState, m.PreviousRevision, m.Revision, binding, m.OriginalOperationID, m.OriginalOperationKind)
	return err
}

func settleMaintenanceTerminal(ctx context.Context, c *sql.Conn, m *ExecutionMaintenance, quiescent bool) error {
	if m.TerminalRecorded {
		return nil
	}
	if m.Outcome == "CANCELLED" && !quiescent {
		return ErrExecutionProtocolConflict
	}
	t, err := getTask(ctx, c, m.TaskID)
	if err != nil {
		return err
	}
	target := domain.TaskFailed
	if m.Outcome == "CANCELLED" {
		target = domain.TaskCancelled
	}
	if m.AttemptID != "" {
		a, err := getAttempt(ctx, c, m.TaskID, m.AttemptID)
		if err != nil {
			return err
		}
		if a.State == domain.AttemptUnknown {
			proof, err := readMaintenance(ctx, c, "id=?", m.ID)
			if err != nil {
				return err
			}
			if proof.StopReceipt == nil && proof.AbsenceBinding == nil {
				_, failed, err := readPlatformTerminal(ctx, c, m.TaskID, m.AttemptID)
				if err != nil {
					return err
				}
				if !failed {
					return ErrAttemptRequiresReconciliation
				}
			}
		}
		if a.State == domain.AttemptCompleted || a.State == domain.AttemptCancelled || a.State == domain.AttemptProviderFailed || a.State == domain.AttemptExecutionFailed || a.State == domain.AttemptValidationFailed {
			if string(a.State) != m.Outcome {
				return ErrCancellationConflict
			}
		} else {
			if _, err = c.ExecContext(ctx, `UPDATE task_attempts SET state=? WHERE id=? AND task_id=?`, m.Outcome, m.AttemptID, m.TaskID); err != nil {
				return err
			}
		}
		var newer int
		if err = c.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_attempts WHERE task_id=? AND attempt_number>?)`, m.TaskID, a.Number).Scan(&newer); err != nil {
			return err
		}
		if newer == 0 {
			if t.State != target {
				if err = t.TransitionTo(target); err != nil {
					return err
				}
				if _, err = c.ExecContext(ctx, `UPDATE tasks SET state=? WHERE id=?`, target, m.TaskID); err != nil {
					return err
				}
			}
		}
	} else {
		if err = t.TransitionTo(target); err != nil {
			return err
		}
		if _, err = c.ExecContext(ctx, `UPDATE tasks SET state=? WHERE id=?`, target, m.TaskID); err != nil {
			return err
		}
	}
	event := "task.failed"
	if m.Outcome == "CANCELLED" {
		event = "task.cancelled"
	}
	payload, _ := json.Marshal(map[string]string{"maintenance_id": m.ID, "attempt_id": m.AttemptID})
	if _, err = c.ExecContext(ctx, `INSERT INTO task_events(id,task_id,attempt_id,event_type,payload_json,created_at) VALUES(?,?,?,?,?,?)`, m.ID+"-terminal", m.TaskID, m.AttemptID, event, string(payload), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	m.TerminalRecorded = true
	if quiescent {
		m.State = "SETTLED"
	}
	_, err = c.ExecContext(ctx, `UPDATE execution_maintenance SET terminal_recorded=1,state=? WHERE id=?`, m.State, m.ID)
	return err
}

func (s *Store) ListPendingExecutionMaintenance(ctx context.Context) ([]ExecutionMaintenance, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM execution_maintenance WHERE cleanup_state!='DONE' ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	out := make([]ExecutionMaintenance, 0, len(ids))
	for _, id := range ids {
		m, e := s.GetCancellation(ctx, id)
		if e != nil {
			return nil, e
		}
		out = append(out, m)
	}
	return out, nil
}
func (s *Store) CompleteMaintenanceCleanup(ctx context.Context, id string) error {
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	m, err := readMaintenance(ctx, c, "id=?", id)
	if err != nil {
		return err
	}
	if m.State != "SETTLED" || !m.TerminalRecorded {
		return ErrExecutionProtocolConflict
	}
	var claims int
	if err = c.QueryRowContext(ctx, `SELECT count(*) FROM capacity_nodes WHERE task_id=? AND attempt_id=?`, m.TaskID, m.AttemptID).Scan(&claims); err != nil {
		return err
	}
	if claims != 0 {
		return ErrExecutionProtocolConflict
	}
	var h ExecutionHandle
	err = c.QueryRowContext(ctx, `SELECT id,state,op_id,op_kind FROM execution_handles WHERE attempt_id=?`, m.AttemptID).Scan(&h.ID, &h.State, &h.OperationID, &h.OperationKind)
	if err == nil && h.State == ExecutionHandleUnknown && h.OperationKind == ExecutionOperationRelease && h.OperationID != "" {
		// finishRelease deletes the claim before settling its admission. Only a
		// validated DONE record and the maintenance proof allow that local tail.
		completed, e := completedExecutionRelease(ctx, c, m.TaskID, m.AttemptID)
		if e != nil {
			return e
		}
		if !completed {
			return ErrExecutionProtocolConflict
		}
		if e = maintenanceAllowsReleaseQuery(ctx, c, m.TaskID, m.AttemptID); e != nil {
			return e
		}
		if _, e = c.ExecContext(ctx, `UPDATE execution_handles SET state='RELEASED',op_id='',op_kind='' WHERE id=? AND op_id=? AND op_kind='RELEASE'`, h.ID, h.OperationID); e != nil {
			return e
		}
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	result, err := c.ExecContext(ctx, `UPDATE execution_maintenance SET cleanup_state='DONE' WHERE id=? AND terminal_recorded=1 AND state='SETTLED' AND NOT EXISTS(SELECT 1 FROM capacity_nodes c WHERE c.task_id=execution_maintenance.task_id AND c.attempt_id=execution_maintenance.attempt_id) AND NOT EXISTS(SELECT 1 FROM execution_handles h WHERE h.attempt_id=execution_maintenance.attempt_id AND h.state!='RELEASED')`, id)
	if err != nil {
		return err
	}
	n, _ := result.RowsAffected()
	if n != 1 {
		return ErrExecutionProtocolConflict
	}
	return finish(true)
}

func maintenanceError(err error) error { return fmt.Errorf("execution maintenance: %w", err) }

// CheckExecutionAdmission is an optional early HTTP refusal. Every mutation
// still repeats this predicate inside its own durable admission transaction.
func (s *Store) CheckExecutionAdmission(ctx context.Context, task, attempt string) error {
	return checkExecutionAdmission(ctx, s.db, task, attempt)
}
