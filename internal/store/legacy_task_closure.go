package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

// Legacy task closure is the record-only step that follows the legacy UNKNOWN
// settlement (S01-S18 of the settlement sheet). A legacy task whose every
// attempt is terminally fenced by a completed legacy settlement can never
// run again, yet it stays PLANNED: the normal cancellation path refuses an
// attempt whose handle is RELEASED (rejectAdmittedCleanup), and a task left
// PLANNED tells every reader that work is still pending.
//
// The closure records the only true outcome: the task was never executed and
// is closed because its legacy rows were settled. It reuses the existing
// terminal state CANCELLED (the domain allows PLANNED -> CANCELLED and
// CREATED -> CANCELLED, and CANCELLED is what the normal cancellation records
// for never-executed work); the reason is recorded explicitly as the outcome
// closed_by_legacy_settlement in the immutable confirmation ledger and in a
// task.legacy_closed audit event that names the settlement nonces that fenced
// each attempt. A task closed this way is never retried (RetryTask refuses it
// by its ledger row) and, being terminal, never admitted for dispatch,
// capacity, execution or cancellation again.
//
// Same discipline as the settlement: dry-run first; one writer transaction
// that re-reads the task's full identity, its state (PLANNED), every attempt
// and its fences (looked up in the ledger and validated against their audit
// events) and every dry-run value; a single-use nonce in the shared ledger
// with read-back by nonce (GetLegacySettlement); no platform call; no work is
// created.
const (
	// LegacyCloseTask is the ledger step and receipt kind of a closure.
	LegacyCloseTask = "LEGACY_TASK_CLOSE"
	// LegacyOutcomeClosedBySettlement is the recorded outcome.
	LegacyOutcomeClosedBySettlement = "closed_by_legacy_settlement"
)

var (
	// ErrLegacyCloseNotPlanned: the task is not PLANNED (already terminal,
	// or in a state an execution path owns).
	ErrLegacyCloseNotPlanned = errors.New("legacy task is not PLANNED")
	// ErrLegacyCloseNotFenced: an attempt is not terminally fenced by a
	// completed legacy settlement (no valid settlement receipt, or a live
	// claim, admission, handle, release, maintenance or execution record).
	ErrLegacyCloseNotFenced = errors.New("legacy task has an attempt that is not fenced by a completed legacy settlement")
	// ErrLegacyCloseFenceMismatch: the settlements that fence an attempt are
	// not the ones the operator observed (another nonce, or another set).
	ErrLegacyCloseFenceMismatch = errors.New("legacy task fences differ from the observed settlements")
	// ErrTaskClosedByLegacySettlement: a retry of a task closed by legacy
	// settlement; such a task is final.
	ErrTaskClosedByLegacySettlement = errors.New("task was closed by legacy settlement and cannot be retried")
)

// LegacyTaskFence is one completed legacy settlement of an attempt, as its
// ledger row and validated audit event record it.
type LegacyTaskFence struct {
	Nonce      string `json:"nonce"`
	Kind       string `json:"kind"`
	RowID      string `json:"row_id"`
	Outcome    string `json:"outcome"`
	EventID    string `json:"event_id"`
	ConsumedAt string `json:"consumed_at"`
}

// LegacyTaskAttempt is one attempt of a legacy task with its fences.
type LegacyTaskAttempt struct {
	AttemptID    string            `json:"attempt_id"`
	Number       int               `json:"attempt_number"`
	ModelProfile string            `json:"model_profile"`
	State        string            `json:"state"`
	CreatedAt    string            `json:"created_at"`
	Fences       []LegacyTaskFence `json:"fences"`
}

// LegacyTaskRow is the full observed identity and current values of a legacy
// task. A closure carries it exactly as the listing or dry-run returned it.
type LegacyTaskRow struct {
	TaskID         string              `json:"task_id"`
	RepositoryID   string              `json:"repository_id"`
	BaseRef        string              `json:"base_ref"`
	Objective      string              `json:"objective"`
	ExecutionClass string              `json:"execution_class"`
	State          string              `json:"state"`
	CreatedAt      string              `json:"created_at"`
	Attempts       []LegacyTaskAttempt `json:"attempts"`
}

func (row LegacyTaskRow) fenceNonces() []string {
	var nonces []string
	for _, attempt := range row.Attempts {
		for _, fence := range attempt.Fences {
			nonces = append(nonces, fence.Nonce)
		}
	}
	return nonces
}

// LegacyTaskCandidate is one listed task: a PLANNED task with at least one
// legacy settlement, and whether it can be closed now.
type LegacyTaskCandidate struct {
	Task     LegacyTaskRow `json:"task"`
	Closable bool          `json:"closable"`
	// Refusal is the fixed refusal code when it cannot be closed now.
	Refusal string `json:"refusal,omitempty"`
}

// LegacyTaskClosure is one operator submission (or dry-run).
type LegacyTaskClosure struct {
	Expected LegacyTaskRow
	Nonce    string
	Audit    ReconcileAudit
}

// LegacyTaskClosurePlan is what a closure would change.
type LegacyTaskClosurePlan struct {
	Kind         string        `json:"kind"`
	Outcome      string        `json:"outcome"`
	Nonce        string        `json:"nonce"`
	Before       LegacyTaskRow `json:"before"`
	BeforeSHA256 string        `json:"before_sha256"`
	Changes      []string      `json:"changes"`
}

func legacyTaskDigest(row LegacyTaskRow) (string, string) {
	for i := range row.Attempts {
		if row.Attempts[i].Fences == nil {
			row.Attempts[i].Fences = []LegacyTaskFence{}
		}
	}
	if row.Attempts == nil {
		row.Attempts = []LegacyTaskAttempt{}
	}
	body, _ := json.Marshal(row)
	sum := sha256.Sum256(body)
	return string(body), hex.EncodeToString(sum[:])
}

var legacySettlementKinds = []string{LegacySettleExecution, LegacySettleCapacity, LegacySettleRelease}

// readLegacyTaskRow reads a task, its attempts and, per attempt, every
// completed legacy settlement in the ledger, each validated against its audit
// event. A ledger row whose receipt does not validate is not a fence.
func readLegacyTaskRow(ctx context.Context, q legacyQuery, taskID string) (LegacyTaskRow, error) {
	row := LegacyTaskRow{TaskID: taskID, Attempts: []LegacyTaskAttempt{}}
	err := q.QueryRowContext(ctx, `SELECT repository_id, base_ref, objective, execution_class, state, created_at FROM tasks WHERE id=?`, taskID).
		Scan(&row.RepositoryID, &row.BaseRef, &row.Objective, &row.ExecutionClass, &row.State, &row.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return LegacyTaskRow{}, ErrLegacySettlementNotFound
	}
	if err != nil {
		return LegacyTaskRow{}, fmt.Errorf("read legacy task: %w", err)
	}
	rows, err := q.QueryContext(ctx, `SELECT id, attempt_number, model_profile, state, created_at FROM task_attempts WHERE task_id=? ORDER BY attempt_number, id`, taskID)
	if err != nil {
		return LegacyTaskRow{}, fmt.Errorf("read legacy task attempts: %w", err)
	}
	for rows.Next() {
		attempt := LegacyTaskAttempt{Fences: []LegacyTaskFence{}}
		if err := rows.Scan(&attempt.AttemptID, &attempt.Number, &attempt.ModelProfile, &attempt.State, &attempt.CreatedAt); err != nil {
			rows.Close()
			return LegacyTaskRow{}, fmt.Errorf("scan legacy task attempt: %w", err)
		}
		row.Attempts = append(row.Attempts, attempt)
	}
	if err := rows.Close(); err != nil {
		return LegacyTaskRow{}, err
	}
	if err := rows.Err(); err != nil {
		return LegacyTaskRow{}, err
	}
	for i := range row.Attempts {
		nonces, err := legacyFenceNonces(ctx, q, taskID, row.Attempts[i].AttemptID)
		if err != nil {
			return LegacyTaskRow{}, err
		}
		for _, nonce := range nonces {
			receipt, found, err := readLegacyReceipt(ctx, q, nonce)
			if errors.Is(err, ErrReconcileAuditInvalid) || (err == nil && (!found || receipt.Before == nil)) {
				continue
			}
			if err != nil {
				return LegacyTaskRow{}, err
			}
			row.Attempts[i].Fences = append(row.Attempts[i].Fences, LegacyTaskFence{Nonce: receipt.Nonce, Kind: receipt.Kind, RowID: receipt.Before.RowID, Outcome: receipt.Outcome, EventID: receipt.EventID, ConsumedAt: receipt.ConsumedAt})
		}
	}
	return row, nil
}

func legacyFenceNonces(ctx context.Context, q legacyQuery, task, attempt string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT nonce FROM release_recovery_confirmations WHERE task_id=? AND attempt_id=? AND step IN (?,?,?) ORDER BY consumed_at, nonce`,
		task, attempt, legacySettlementKinds[0], legacySettlementKinds[1], legacySettlementKinds[2])
	if err != nil {
		return nil, fmt.Errorf("read legacy fences: %w", err)
	}
	var nonces []string
	for rows.Next() {
		var nonce string
		if err := rows.Scan(&nonce); err != nil {
			rows.Close()
			return nil, err
		}
		nonces = append(nonces, nonce)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return nonces, rows.Err()
}

// legacyAttemptFenced says whether an attempt is terminally fenced by a
// completed legacy settlement: it has at least one validated settlement, it
// never started (CREATED) or is already terminal, and nothing could still act
// for it: no claim or admission, no handle that is not RELEASED, no release
// that is not DONE/COMPLETED, no maintenance record, no execution pin or turn.
func legacyAttemptFenced(ctx context.Context, q legacyQuery, task string, attempt LegacyTaskAttempt) error {
	if len(attempt.Fences) == 0 {
		return ErrLegacyCloseNotFenced
	}
	state := domain.AttemptState(attempt.State)
	if state != domain.AttemptCreated && !reconciledOutcome(state) {
		return ErrLegacyCloseNotFenced
	}
	var live int
	if err := q.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM capacity_nodes WHERE attempt_id=? OR task_id=? AND attempt_id IS NULL) +
 (SELECT count(*) FROM execution_capacity_admissions WHERE attempt_id=?) +
 (SELECT count(*) FROM execution_handles WHERE attempt_id=? AND state<>'RELEASED') +
 (SELECT count(*) FROM release_progress WHERE attempt_id=? AND NOT (step='DONE' AND state='COMPLETED')) +
 (SELECT count(*) FROM execution_maintenance WHERE task_id=? OR attempt_id=?) +
 (SELECT count(*) FROM execution_inputs WHERE attempt_id=?) +
 (SELECT count(*) FROM execution_turns WHERE attempt_id=?)`,
		attempt.AttemptID, task, attempt.AttemptID, attempt.AttemptID, attempt.AttemptID, task, attempt.AttemptID, attempt.AttemptID, attempt.AttemptID).Scan(&live); err != nil {
		return fmt.Errorf("read legacy attempt fence: %w", err)
	}
	if live != 0 {
		return ErrLegacyCloseNotFenced
	}
	return nil
}

func sameLegacyFences(a, b []LegacyTaskFence) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func validateLegacyTaskClosure(in LegacyTaskClosure) error {
	if strings.TrimSpace(in.Expected.TaskID) == "" || !validLegacyNonce(in.Nonce) {
		return ErrLegacySettlementInvalid
	}
	confirmation, evidence := strings.TrimSpace(in.Audit.Confirmation), strings.TrimSpace(in.Audit.EvidenceRef)
	if strings.TrimSpace(in.Audit.Operator) == "" || confirmation == "" || evidence == "" || len(confirmation) > 1024 || len(evidence) > 1024 {
		return ErrLegacySettlementInvalid
	}
	return nil
}

func checkLegacyTaskClosure(ctx context.Context, q legacyQuery, in LegacyTaskClosure) (LegacyTaskClosurePlan, error) {
	current, err := readLegacyTaskRow(ctx, q, in.Expected.TaskID)
	if err != nil {
		return LegacyTaskClosurePlan{}, err
	}
	expected := in.Expected
	// Identity: what the task and its attempts are, independent of state.
	if current.RepositoryID != expected.RepositoryID || current.BaseRef != expected.BaseRef || current.Objective != expected.Objective ||
		current.ExecutionClass != expected.ExecutionClass || current.CreatedAt != expected.CreatedAt || len(current.Attempts) != len(expected.Attempts) {
		return LegacyTaskClosurePlan{}, ErrLegacySettlementIdentity
	}
	for i, attempt := range current.Attempts {
		other := expected.Attempts[i]
		if attempt.AttemptID != other.AttemptID || attempt.Number != other.Number || attempt.ModelProfile != other.ModelProfile || attempt.CreatedAt != other.CreatedAt {
			return LegacyTaskClosurePlan{}, ErrLegacySettlementIdentity
		}
	}
	if current.State != string(domain.TaskPlanned) {
		return LegacyTaskClosurePlan{}, ErrLegacyCloseNotPlanned
	}
	if len(current.Attempts) == 0 {
		return LegacyTaskClosurePlan{}, ErrLegacyCloseNotFenced
	}
	for _, attempt := range current.Attempts {
		if err := legacyAttemptFenced(ctx, q, current.TaskID, attempt); err != nil {
			return LegacyTaskClosurePlan{}, err
		}
	}
	for i, attempt := range current.Attempts {
		if !sameLegacyFences(attempt.Fences, expected.Attempts[i].Fences) {
			return LegacyTaskClosurePlan{}, ErrLegacyCloseFenceMismatch
		}
	}
	_, currentDigest := legacyTaskDigest(current)
	if _, expectedDigest := legacyTaskDigest(expected); currentDigest != expectedDigest {
		return LegacyTaskClosurePlan{}, ErrLegacySettlementChanged
	}
	var used int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM release_recovery_confirmations WHERE nonce=?`, in.Nonce).Scan(&used); err != nil {
		return LegacyTaskClosurePlan{}, fmt.Errorf("read confirmation ledger: %w", err)
	}
	if used != 0 {
		return LegacyTaskClosurePlan{}, ErrLegacySettlementNonceUsed
	}
	var changes []string
	for _, attempt := range current.Attempts {
		var fences []string
		for _, fence := range attempt.Fences {
			fences = append(fences, fence.Kind+" nonce "+fence.Nonce)
		}
		if attempt.State == string(domain.AttemptCreated) {
			changes = append(changes, fmt.Sprintf("task_attempts %s: state CREATED -> CANCELLED (never executed; fenced by %s)", attempt.AttemptID, strings.Join(fences, ", ")))
		} else {
			changes = append(changes, fmt.Sprintf("task_attempts %s: already terminal %s (unchanged; fenced by %s)", attempt.AttemptID, attempt.State, strings.Join(fences, ", ")))
		}
	}
	latest := current.Attempts[len(current.Attempts)-1].AttemptID
	changes = append(changes,
		fmt.Sprintf("tasks %s: state PLANNED -> CANCELLED, outcome %s (never retried or dispatched again)", current.TaskID, LegacyOutcomeClosedBySettlement),
		fmt.Sprintf("release_recovery_confirmations: consume nonce %s (step %s, attempt %s, operator %s, evidence_ref %s)", in.Nonce, LegacyCloseTask, latest, in.Audit.Operator, strings.TrimSpace(in.Audit.EvidenceRef)),
		fmt.Sprintf("task_events %s: append %s", legacyEventID(in.Nonce), legacyEventTypes[LegacyCloseTask]))
	_, digest := legacyTaskDigest(current)
	return LegacyTaskClosurePlan{Kind: LegacyCloseTask, Outcome: LegacyOutcomeClosedBySettlement, Nonce: in.Nonce, Before: current, BeforeSHA256: digest, Changes: changes}, nil
}

// ListLegacyClosableTasks lists, read-only, every PLANNED task that has at
// least one completed legacy settlement, with the exact values a closure must
// echo and whether it can be closed now.
func (s *Store) ListLegacyClosableTasks(ctx context.Context) ([]LegacyTaskCandidate, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin legacy task listing: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT t.id FROM tasks t WHERE t.state=? AND EXISTS(SELECT 1 FROM release_recovery_confirmations c WHERE c.task_id=t.id AND c.step IN (?,?,?)) ORDER BY t.created_at, t.id`,
		string(domain.TaskPlanned), legacySettlementKinds[0], legacySettlementKinds[1], legacySettlementKinds[2])
	if err != nil {
		return nil, fmt.Errorf("list legacy tasks: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []LegacyTaskCandidate{}
	for _, id := range ids {
		row, err := readLegacyTaskRow(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		candidate := LegacyTaskCandidate{Task: row, Closable: true}
		for _, attempt := range row.Attempts {
			if err := legacyAttemptFenced(ctx, tx, row.TaskID, attempt); errors.Is(err, ErrLegacyCloseNotFenced) {
				candidate.Closable, candidate.Refusal = false, "not_fenced"
				break
			} else if err != nil {
				return nil, err
			}
		}
		out = append(out, candidate)
	}
	return out, nil
}

// PlanLegacyTaskClosure is the dry-run: every check of the closure in one
// read transaction. It writes nothing and does not consume the nonce.
func (s *Store) PlanLegacyTaskClosure(ctx context.Context, in LegacyTaskClosure) (LegacyTaskClosurePlan, error) {
	if err := validateLegacyTaskClosure(in); err != nil {
		return LegacyTaskClosurePlan{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return LegacyTaskClosurePlan{}, fmt.Errorf("begin legacy task dry-run: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return checkLegacyTaskClosure(ctx, tx, in)
}

// CloseLegacyTask applies one closure in a single writer transaction: it
// repeats every dry-run check against the task as it is now, records the
// task (and its never-started attempts) CANCELLED, consumes the nonce with
// the outcome closed_by_legacy_settlement and appends the task.legacy_closed
// audit event. It makes no platform call and never creates work.
func (s *Store) CloseLegacyTask(ctx context.Context, in LegacyTaskClosure) (LegacySettlementReceipt, error) {
	if err := validateLegacyTaskClosure(in); err != nil {
		return LegacySettlementReceipt{}, err
	}
	// Serialize with the claim allocator: the fence includes "no claim".
	s.capacityMu.Lock()
	defer s.capacityMu.Unlock()
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return LegacySettlementReceipt{}, fmt.Errorf("begin legacy task closure: %w", err)
	}
	defer finish(false)
	plan, err := checkLegacyTaskClosure(ctx, c, in)
	if err != nil {
		return LegacySettlementReceipt{}, err
	}
	before := plan.Before
	now := time.Now().UTC().Format(time.RFC3339Nano)
	confirmation, evidence := strings.TrimSpace(in.Audit.Confirmation), strings.TrimSpace(in.Audit.EvidenceRef)
	exactlyOne := func(result sql.Result, err error) error {
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return ErrLegacySettlementChanged
		}
		return nil
	}
	for _, attempt := range before.Attempts {
		if attempt.State != string(domain.AttemptCreated) {
			continue
		}
		a := domain.Attempt{ID: attempt.AttemptID, State: domain.AttemptCreated}
		if err := a.TransitionTo(domain.AttemptCancelled); err != nil {
			return LegacySettlementReceipt{}, ErrLegacyCloseNotFenced
		}
		if err := exactlyOne(c.ExecContext(ctx, `UPDATE task_attempts SET state=? WHERE id=? AND task_id=? AND state=?`, string(domain.AttemptCancelled), attempt.AttemptID, before.TaskID, string(domain.AttemptCreated))); err != nil {
			return LegacySettlementReceipt{}, fmt.Errorf("close legacy attempt: %w", err)
		}
	}
	task := domain.Task{ID: before.TaskID, State: domain.TaskPlanned}
	if err := task.TransitionTo(domain.TaskCancelled); err != nil {
		return LegacySettlementReceipt{}, ErrLegacyCloseNotPlanned
	}
	if err := exactlyOne(c.ExecContext(ctx, `UPDATE tasks SET state=? WHERE id=? AND state=?`, string(task.State), before.TaskID, string(domain.TaskPlanned))); err != nil {
		return LegacySettlementReceipt{}, fmt.Errorf("close legacy task: %w", err)
	}
	latest := before.Attempts[len(before.Attempts)-1].AttemptID
	if _, err := c.ExecContext(ctx, `INSERT INTO release_recovery_confirmations(task_id, attempt_id, step, nonce, operator, confirmation, evidence_ref, resolution, consumed_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		before.TaskID, latest, LegacyCloseTask, in.Nonce, in.Audit.Operator, confirmation, evidence, LegacyOutcomeClosedBySettlement, now); err != nil {
		return LegacySettlementReceipt{}, ErrLegacySettlementNonceUsed
	}
	beforeJSON, _ := legacyTaskDigest(before)
	payload, err := json.Marshal(map[string]string{
		"kind": LegacyCloseTask, "row_id": before.TaskID, "task_id": before.TaskID, "attempt_id": latest, "outcome": LegacyOutcomeClosedBySettlement,
		"task_state": string(domain.TaskCancelled), "reason": "closed by legacy settlement", "settled_by": strings.Join(before.fenceNonces(), ","),
		"nonce": in.Nonce, "operator": in.Audit.Operator, "confirmation": confirmation, "evidence_ref": evidence,
		"before": beforeJSON, "before_sha256": plan.BeforeSHA256, "changes": strings.Join(plan.Changes, "\n"),
	})
	if err != nil {
		return LegacySettlementReceipt{}, fmt.Errorf("encode legacy task closure audit: %w", err)
	}
	eventID := legacyEventID(in.Nonce)
	eventType := legacyEventTypes[LegacyCloseTask]
	if _, err := c.ExecContext(ctx, `INSERT INTO task_events(id, task_id, attempt_id, event_type, payload_json, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		eventID, before.TaskID, latest, eventType, string(payload), now); err != nil {
		return LegacySettlementReceipt{}, fmt.Errorf("record legacy task closure audit: %w", err)
	}
	if err := finish(true); err != nil {
		return LegacySettlementReceipt{}, fmt.Errorf("commit legacy task closure: %w", err)
	}
	return LegacySettlementReceipt{Nonce: in.Nonce, Kind: LegacyCloseTask, TaskID: before.TaskID, AttemptID: latest, Outcome: LegacyOutcomeClosedBySettlement, Operator: in.Audit.Operator,
		Confirmation: confirmation, EvidenceRef: evidence, ConsumedAt: now, EventID: eventID, EventType: eventType, Task: &before, BeforeSHA256: plan.BeforeSHA256, Changes: plan.Changes}, nil
}

// closedByLegacySettlement reports whether a task was closed by a legacy
// task closure (its immutable ledger row).
func closedByLegacySettlement(ctx context.Context, q legacyQuery, task string) (bool, error) {
	var closed int
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM release_recovery_confirmations WHERE task_id=? AND step=?)`, task, LegacyCloseTask).Scan(&closed); err != nil {
		return false, fmt.Errorf("read legacy task closure: %w", err)
	}
	return closed != 0, nil
}
