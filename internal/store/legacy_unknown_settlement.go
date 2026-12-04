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
)

// Legacy UNKNOWN settlement is the operator's record-only reconciliation of
// rows that older Controller builds left UNKNOWN without any recorded
// operation identity, so that no automatic path can ever settle them: an
// execution handle with state UNKNOWN and no op_id/op_kind, an UNKNOWN
// capacity claim, and an UNKNOWN release-progress row whose capacity claim is
// gone. The operator settles one exact row at a time on present-state
// evidence gathered outside the Controller.
//
// Every operation is record-only. It makes no platform call, submits no step,
// changes no task or attempt state and never reopens a release step: it only
// records, in one transaction, the settled outcome the operator observed,
// consumes a single-use nonce in the immutable confirmation ledger
// (release_recovery_confirmations, migration 19/20) and appends an audit
// event carrying the operator's evidence reference and a digest of the row
// as it was. The transaction first re-reads the exact row and compares its
// full identity and every current value with what the operator observed
// (the dry-run's "expected" row); any difference refuses and writes nothing.
//
// A lost reply is settled by GetLegacySettlement (read back by nonce), never
// by resubmitting: a consumed nonce is refused.
const (
	// LegacySettleExecution fences a bare UNKNOWN execution handle terminal
	// (RELEASED) after the operator observed that its execution is over.
	LegacySettleExecution = "LEGACY_EXECUTION"
	// LegacySettleCapacity releases an UNKNOWN capacity claim whose worker
	// was observed absent, with its migration-23 LEGACY admission.
	LegacySettleCapacity = "LEGACY_CAPACITY"
	// LegacySettleRelease records an UNKNOWN release whose claim is gone as
	// complete by observation (DONE/COMPLETED) and fences the attempt.
	LegacySettleRelease = "ORPHANED_RELEASE"
)

// Observed outcomes. Each kind accepts only its own outcomes.
const (
	LegacyOutcomeExecutionFailed = "execution_failed_observed"
	LegacyOutcomeExecutionAbsent = "execution_absent_observed"
	LegacyOutcomeCancelObserved  = "cancel_effect_observed"
	LegacyOutcomeCapacityAbsent  = "capacity_absent_observed"
	LegacyOutcomeReleaseObserved = "release_complete_observed"
)

// LegacySettlementOperator is the audit identity of the task-recovery
// operator credential, shared with the existing recovery routes.
const LegacySettlementOperator = "task-recovery-operator"

var (
	// ErrLegacySettlementInvalid: malformed request (kind, outcome, nonce,
	// audit fields). Nothing was read or written.
	ErrLegacySettlementInvalid = errors.New("legacy settlement request is invalid")
	// ErrLegacySettlementNotFound: no row of any settleable kind has this id.
	ErrLegacySettlementNotFound = errors.New("legacy settlement row not found")
	// ErrLegacySettlementKind: the id names a row of another kind.
	ErrLegacySettlementKind = errors.New("legacy settlement row is of another kind")
	// ErrLegacySettlementIdentity: the row's identity (task, attempt,
	// executor, external id, VMID, generation, node) is not the expected one.
	ErrLegacySettlementIdentity = errors.New("legacy settlement row has another identity")
	// ErrLegacySettlementNotUnknown: the row is not UNKNOWN, or it carries an
	// operation identity that its own recovery path settles.
	ErrLegacySettlementNotUnknown = errors.New("legacy settlement row is not a legacy UNKNOWN row")
	// ErrLegacySettlementChanged: a current value differs from the observed
	// one (the row or its context changed since the dry-run).
	ErrLegacySettlementChanged = errors.New("legacy settlement row changed since it was observed")
	// ErrLegacySettlementNonceUsed: the nonce was already consumed.
	ErrLegacySettlementNonceUsed = errors.New("legacy settlement nonce was already consumed")
	// ErrLegacySettlementBlocked: another record still owns the row's outcome
	// (an unsettled release, a remaining claim, a maintenance record, ...).
	ErrLegacySettlementBlocked = errors.New("legacy settlement row is not settleable yet")
)

// LegacyUnknownRow is the full observed identity and current values of one
// settleable row. Fields that do not belong to Kind are empty. A submission
// carries the row exactly as a listing or dry-run returned it.
type LegacyUnknownRow struct {
	Kind         string `json:"kind"`
	RowID        string `json:"row_id"`
	TaskID       string `json:"task_id"`
	AttemptID    string `json:"attempt_id"`
	TaskState    string `json:"task_state"`
	AttemptState string `json:"attempt_state"`
	State        string `json:"state"`
	// LEGACY_EXECUTION
	Executor      string `json:"executor,omitempty"`
	ExternalID    string `json:"external_id,omitempty"`
	OperationID   string `json:"op_id,omitempty"`
	OperationKind string `json:"op_kind,omitempty"`
	// LEGACY_CAPACITY and ORPHANED_RELEASE
	VMID       int    `json:"vmid,omitempty"`
	Generation string `json:"generation,omitempty"`
	// LEGACY_CAPACITY
	Priority       int    `json:"priority,omitempty"`
	CreatedAt      string `json:"created_at,omitempty"`
	AdmissionPhase string `json:"admission_phase,omitempty"`
	// ORPHANED_RELEASE
	KubeNode     string `json:"kube_node,omitempty"`
	Step         string `json:"step,omitempty"`
	ErrorSummary string `json:"error_summary,omitempty"`
	UpdatedAt    string `json:"updated_at,omitempty"`
}

// LegacySettlement is one operator submission (or dry-run).
type LegacySettlement struct {
	Kind     string
	Expected LegacyUnknownRow
	Outcome  string
	Nonce    string
	Audit    ReconcileAudit
}

// LegacySettlementPlan is what a settlement would change, computed under the
// same checks as the write.
type LegacySettlementPlan struct {
	Kind         string           `json:"kind"`
	Outcome      string           `json:"outcome"`
	Nonce        string           `json:"nonce"`
	Before       LegacyUnknownRow `json:"before"`
	BeforeSHA256 string           `json:"before_sha256"`
	Changes      []string         `json:"changes"`
}

// LegacySettlementReceipt is the durable record of a consumed nonce.
type LegacySettlementReceipt struct {
	Nonce        string            `json:"nonce"`
	Kind         string            `json:"kind"`
	TaskID       string            `json:"task_id"`
	AttemptID    string            `json:"attempt_id"`
	Outcome      string            `json:"outcome"`
	Operator     string            `json:"operator"`
	Confirmation string            `json:"confirmation"`
	EvidenceRef  string            `json:"evidence_ref"`
	ConsumedAt   string            `json:"consumed_at"`
	EventID      string            `json:"event_id,omitempty"`
	EventType    string            `json:"event_type,omitempty"`
	Before       *LegacyUnknownRow `json:"before,omitempty"`
	// Task is the closed task as it was, for a LEGACY_TASK_CLOSE receipt.
	Task         *LegacyTaskRow `json:"task,omitempty"`
	BeforeSHA256 string         `json:"before_sha256,omitempty"`
	Changes      []string       `json:"changes,omitempty"`
	// Foreign is true when the nonce was consumed by another recovery
	// path (a release-step reconciliation); only the ledger row is shown.
	Foreign bool `json:"foreign,omitempty"`
}

var legacyOutcomes = map[string]map[string]bool{
	LegacySettleExecution: {LegacyOutcomeExecutionFailed: true, LegacyOutcomeExecutionAbsent: true, LegacyOutcomeCancelObserved: true},
	LegacySettleCapacity:  {LegacyOutcomeCapacityAbsent: true},
	LegacySettleRelease:   {LegacyOutcomeReleaseObserved: true},
}

var legacyEventTypes = map[string]string{
	LegacySettleExecution: "execution.legacy_settled",
	LegacySettleCapacity:  "capacity.legacy_settled",
	LegacySettleRelease:   "release.legacy_settled",
	LegacyCloseTask:       "task.legacy_closed",
}

func validLegacyNonce(nonce string) bool {
	if len(nonce) < 16 || len(nonce) > 128 {
		return false
	}
	for _, r := range nonce {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' || r == ':') {
			return false
		}
	}
	return true
}

func validateLegacySettlement(in LegacySettlement) error {
	outcomes, ok := legacyOutcomes[in.Kind]
	if !ok || !outcomes[in.Outcome] || strings.TrimSpace(in.Expected.RowID) == "" {
		return ErrLegacySettlementInvalid
	}
	if !validLegacyNonce(in.Nonce) {
		return ErrLegacySettlementInvalid
	}
	confirmation, evidence := strings.TrimSpace(in.Audit.Confirmation), strings.TrimSpace(in.Audit.EvidenceRef)
	if strings.TrimSpace(in.Audit.Operator) == "" || confirmation == "" || evidence == "" || len(confirmation) > 1024 || len(evidence) > 1024 {
		return ErrLegacySettlementInvalid
	}
	if in.Expected.Kind != in.Kind {
		return ErrLegacySettlementKind
	}
	return nil
}

// legacyEventID derives the audit event identity from the nonce, so the
// receipt of a nonce can be found without scanning and can exist only once.
func legacyEventID(nonce string) string {
	sum := sha256.Sum256([]byte(nonce))
	return "legacy-settlement-" + hex.EncodeToString(sum[:16])
}

func legacyRowDigest(row LegacyUnknownRow) (string, string) {
	body, _ := json.Marshal(row)
	sum := sha256.Sum256(body)
	return string(body), hex.EncodeToString(sum[:])
}

type legacyQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

const (
	legacyExecutionSelect = `SELECT h.id, h.attempt_id, h.executor, h.external_id, h.state, h.op_id, h.op_kind, COALESCE(a.task_id,''), COALESCE(a.state,''), COALESCE(t.state,'')
 FROM execution_handles h LEFT JOIN task_attempts a ON a.id=h.attempt_id LEFT JOIN tasks t ON t.id=a.task_id`
	legacyCapacitySelect = `SELECT n.id, COALESCE(n.task_id,''), COALESCE(n.attempt_id,''), n.vmid, n.generation, n.priority, n.state, n.created_at,
 COALESCE((SELECT phase FROM execution_capacity_admissions x WHERE x.attempt_id=n.attempt_id AND x.task_id=n.task_id),''), COALESCE(a.state,''), COALESCE(t.state,'')
 FROM capacity_nodes n LEFT JOIN task_attempts a ON a.id=n.attempt_id AND a.task_id=n.task_id LEFT JOIN tasks t ON t.id=n.task_id`
	legacyReleaseSelect = `SELECT r.id, r.task_id, r.attempt_id, r.vmid, r.generation, r.kube_node, r.step, r.state, r.error_summary, r.updated_at, COALESCE(a.state,''), COALESCE(t.state,'')
 FROM release_progress r LEFT JOIN task_attempts a ON a.id=r.attempt_id AND a.task_id=r.task_id LEFT JOIN tasks t ON t.id=r.task_id`
)

func scanLegacyExecution(scanner interface{ Scan(...any) error }) (LegacyUnknownRow, error) {
	row := LegacyUnknownRow{Kind: LegacySettleExecution}
	err := scanner.Scan(&row.RowID, &row.AttemptID, &row.Executor, &row.ExternalID, &row.State, &row.OperationID, &row.OperationKind, &row.TaskID, &row.AttemptState, &row.TaskState)
	return row, err
}

func scanLegacyCapacity(scanner interface{ Scan(...any) error }) (LegacyUnknownRow, error) {
	row := LegacyUnknownRow{Kind: LegacySettleCapacity}
	err := scanner.Scan(&row.RowID, &row.TaskID, &row.AttemptID, &row.VMID, &row.Generation, &row.Priority, &row.State, &row.CreatedAt, &row.AdmissionPhase, &row.AttemptState, &row.TaskState)
	return row, err
}

func scanLegacyRelease(scanner interface{ Scan(...any) error }) (LegacyUnknownRow, error) {
	row := LegacyUnknownRow{Kind: LegacySettleRelease}
	err := scanner.Scan(&row.RowID, &row.TaskID, &row.AttemptID, &row.VMID, &row.Generation, &row.KubeNode, &row.Step, &row.State, &row.ErrorSummary, &row.UpdatedAt, &row.AttemptState, &row.TaskState)
	return row, err
}

// readLegacyRow reads the row with this id from the kind's table. A row of
// another kind with the same id is reported as a kind mismatch.
func readLegacyRow(ctx context.Context, q legacyQuery, kind, id string) (LegacyUnknownRow, error) {
	readers := []struct {
		kind  string
		query string
		scan  func(interface{ Scan(...any) error }) (LegacyUnknownRow, error)
	}{
		{LegacySettleExecution, legacyExecutionSelect + ` WHERE h.id=?`, scanLegacyExecution},
		{LegacySettleCapacity, legacyCapacitySelect + ` WHERE n.id=?`, scanLegacyCapacity},
		{LegacySettleRelease, legacyReleaseSelect + ` WHERE r.id=?`, scanLegacyRelease},
	}
	foreign := false
	for _, reader := range readers {
		row, err := reader.scan(q.QueryRowContext(ctx, reader.query, id))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return LegacyUnknownRow{}, fmt.Errorf("read legacy settlement row: %w", err)
		}
		if reader.kind == kind {
			return row, nil
		}
		foreign = true
	}
	if foreign {
		return LegacyUnknownRow{}, ErrLegacySettlementKind
	}
	return LegacyUnknownRow{}, ErrLegacySettlementNotFound
}

// ListLegacyUnknownRows lists, read-only, every row the tool can address:
// bare UNKNOWN execution handles (no operation identity), UNKNOWN capacity
// claims and UNKNOWN release-progress rows, each with the exact values a
// settlement must echo. Listing does not mean a row is settleable now; the
// dry-run says so.
func (s *Store) ListLegacyUnknownRows(ctx context.Context) ([]LegacyUnknownRow, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin legacy listing: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var out []LegacyUnknownRow
	for _, list := range []struct {
		query string
		scan  func(interface{ Scan(...any) error }) (LegacyUnknownRow, error)
	}{
		{legacyReleaseSelect + ` WHERE r.state='UNKNOWN' ORDER BY r.id`, scanLegacyRelease},
		{legacyExecutionSelect + ` WHERE h.state='UNKNOWN' AND h.op_id='' AND h.op_kind='' ORDER BY h.id`, scanLegacyExecution},
		{legacyCapacitySelect + ` WHERE n.state='UNKNOWN' ORDER BY n.id`, scanLegacyCapacity},
	} {
		rows, err := tx.QueryContext(ctx, list.query)
		if err != nil {
			return nil, fmt.Errorf("list legacy rows: %w", err)
		}
		for rows.Next() {
			row, err := list.scan(rows)
			if err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan legacy row: %w", err)
			}
			out = append(out, row)
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// PlanLegacySettlement is the dry-run: it runs every check of the settlement
// in one read transaction and returns what would change. It writes nothing
// and does not consume the nonce.
func (s *Store) PlanLegacySettlement(ctx context.Context, in LegacySettlement) (LegacySettlementPlan, error) {
	if err := validateLegacySettlement(in); err != nil {
		return LegacySettlementPlan{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return LegacySettlementPlan{}, fmt.Errorf("begin legacy dry-run: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	plan, _, err := checkLegacySettlement(ctx, tx, in)
	return plan, err
}

// legacyFence says how an orphaned release fences its attempt's handle.
type legacyFence struct {
	insertPlaceholder bool
	updateHandleID    string
	updateFromState   string
	updateFromOpID    string
	updateFromOpKind  string
}

func checkLegacySettlement(ctx context.Context, q legacyQuery, in LegacySettlement) (LegacySettlementPlan, legacyFence, error) {
	var fence legacyFence
	current, err := readLegacyRow(ctx, q, in.Kind, in.Expected.RowID)
	if err != nil {
		return LegacySettlementPlan{}, fence, err
	}
	expected := in.Expected
	// Identity: what the row is, independent of its state.
	if current.TaskID != expected.TaskID || current.AttemptID != expected.AttemptID || current.Executor != expected.Executor || current.ExternalID != expected.ExternalID ||
		current.VMID != expected.VMID || current.Generation != expected.Generation || current.KubeNode != expected.KubeNode || current.CreatedAt != expected.CreatedAt {
		return LegacySettlementPlan{}, fence, ErrLegacySettlementIdentity
	}
	if current.TaskID == "" || current.AttemptID == "" || current.AttemptState == "" || current.TaskState == "" {
		// The ledger and the audit bind a task and attempt; a row that
		// names none, or a missing one, cannot be attributed.
		return LegacySettlementPlan{}, fence, ErrLegacySettlementBlocked
	}
	if current.State != "UNKNOWN" || current.OperationID != "" || current.OperationKind != "" {
		return LegacySettlementPlan{}, fence, ErrLegacySettlementNotUnknown
	}
	if current != expected {
		return LegacySettlementPlan{}, fence, ErrLegacySettlementChanged
	}
	var used int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM release_recovery_confirmations WHERE nonce=?`, in.Nonce).Scan(&used); err != nil {
		return LegacySettlementPlan{}, fence, fmt.Errorf("read confirmation ledger: %w", err)
	}
	if used != 0 {
		return LegacySettlementPlan{}, fence, ErrLegacySettlementNonceUsed
	}
	var maintenance int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM execution_maintenance WHERE task_id=? AND attempt_id=?`, current.TaskID, current.AttemptID).Scan(&maintenance); err != nil {
		return LegacySettlementPlan{}, fence, fmt.Errorf("read maintenance: %w", err)
	}
	if maintenance != 0 {
		// A cancellation or failure record owns this attempt's outcome.
		return LegacySettlementPlan{}, fence, ErrLegacySettlementBlocked
	}
	var changes []string
	switch in.Kind {
	case LegacySettleExecution:
		var handles, claims, unfinished int
		if err := q.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM execution_handles WHERE attempt_id=?),
 (SELECT count(*) FROM capacity_nodes WHERE task_id=? AND attempt_id=?),
 (SELECT count(*) FROM release_progress WHERE task_id=? AND attempt_id=? AND NOT (step='DONE' AND state='COMPLETED'))`,
			current.AttemptID, current.TaskID, current.AttemptID, current.TaskID, current.AttemptID).Scan(&handles, &claims, &unfinished); err != nil {
			return LegacySettlementPlan{}, fence, fmt.Errorf("read execution context: %w", err)
		}
		// A remaining claim or an unfinished release would need this
		// handle for its own release admission; settle those first.
		if handles != 1 || claims != 0 || unfinished != 0 {
			return LegacySettlementPlan{}, fence, ErrLegacySettlementBlocked
		}
		changes = append(changes, fmt.Sprintf("execution_handles %s: state UNKNOWN -> RELEASED (terminal fence; nothing may be created, submitted or observed for attempt %s again)", current.RowID, current.AttemptID))
	case LegacySettleCapacity:
		if current.AdmissionPhase != "" && current.AdmissionPhase != "LEGACY" {
			// A current admission phase belongs to a live provisioning
			// flow, which settles it by its own read-back.
			return LegacySettlementPlan{}, fence, ErrLegacySettlementBlocked
		}
		var releases, live int
		if err := q.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM release_progress WHERE task_id=? AND attempt_id=?),
 (SELECT count(*) FROM execution_handles WHERE attempt_id=? AND state<>'RELEASED')`, current.TaskID, current.AttemptID, current.AttemptID).Scan(&releases, &live); err != nil {
			return LegacySettlementPlan{}, fence, fmt.Errorf("read capacity context: %w", err)
		}
		if releases != 0 || live != 0 {
			return LegacySettlementPlan{}, fence, ErrLegacySettlementBlocked
		}
		changes = append(changes, fmt.Sprintf("capacity_nodes %s: delete UNKNOWN claim of VMID %d generation %s (worker observed absent; the VMID becomes allocatable)", current.RowID, current.VMID, current.Generation))
		if current.AdmissionPhase == "LEGACY" {
			changes = append(changes, fmt.Sprintf("execution_capacity_admissions %s: delete LEGACY admission", current.AttemptID))
		}
	case LegacySettleRelease:
		var claims int
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM capacity_nodes WHERE (task_id=? AND attempt_id=?) OR vmid=?`, current.TaskID, current.AttemptID, current.VMID).Scan(&claims); err != nil {
			return LegacySettlementPlan{}, fence, fmt.Errorf("read release claim: %w", err)
		}
		if claims != 0 {
			// With a claim the existing release route and loop own it.
			return LegacySettlementPlan{}, fence, ErrLegacySettlementBlocked
		}
		changes = append(changes, fmt.Sprintf("release_progress %s: %s/UNKNOWN -> DONE/COMPLETED by observation (no release step is reopened or submitted)", current.RowID, current.Step))
		rows, err := q.QueryContext(ctx, `SELECT id, state, op_id, op_kind FROM execution_handles WHERE attempt_id=? ORDER BY id`, current.AttemptID)
		if err != nil {
			return LegacySettlementPlan{}, fence, fmt.Errorf("read release fence: %w", err)
		}
		type handle struct{ id, state, op, kind string }
		var handles []handle
		for rows.Next() {
			var h handle
			if err := rows.Scan(&h.id, &h.state, &h.op, &h.kind); err != nil {
				rows.Close()
				return LegacySettlementPlan{}, fence, err
			}
			handles = append(handles, h)
		}
		if err := rows.Close(); err != nil {
			return LegacySettlementPlan{}, fence, err
		}
		switch {
		case len(handles) == 0:
			fence.insertPlaceholder = true
			changes = append(changes, fmt.Sprintf("execution_handles: insert RELEASED placeholder %s%s (completed-release fence)", releasePlaceholderPrefix, current.AttemptID))
		case len(handles) > 1:
			return LegacySettlementPlan{}, fence, ErrLegacySettlementBlocked
		case handles[0].state == ExecutionHandleReleased:
			changes = append(changes, fmt.Sprintf("execution_handles %s: already RELEASED (unchanged)", handles[0].id))
		case handles[0].state == ExecutionHandleUnknown && handles[0].op == "" && handles[0].kind == "":
			// A bare legacy UNKNOWN handle is never cleared by inference;
			// it is its own LEGACY_EXECUTION step, admissible after this.
			changes = append(changes, fmt.Sprintf("execution_handles %s: unchanged (legacy UNKNOWN; settle it next with %s)", handles[0].id, LegacySettleExecution))
		case handles[0].op == "" && handles[0].kind == "", handles[0].op != "" && handles[0].kind == ExecutionOperationRelease:
			fence.updateHandleID, fence.updateFromState, fence.updateFromOpID, fence.updateFromOpKind = handles[0].id, handles[0].state, handles[0].op, handles[0].kind
			changes = append(changes, fmt.Sprintf("execution_handles %s: state %s -> RELEASED (completed-release fence)", handles[0].id, handles[0].state))
		default:
			// Another operation is unresolved on the attempt.
			return LegacySettlementPlan{}, fence, ErrLegacySettlementBlocked
		}
	}
	changes = append(changes,
		fmt.Sprintf("release_recovery_confirmations: consume nonce %s (operator %s, evidence_ref %s)", in.Nonce, in.Audit.Operator, strings.TrimSpace(in.Audit.EvidenceRef)),
		fmt.Sprintf("task_events %s: append %s", legacyEventID(in.Nonce), legacyEventTypes[in.Kind]))
	_, digest := legacyRowDigest(current)
	return LegacySettlementPlan{Kind: in.Kind, Outcome: in.Outcome, Nonce: in.Nonce, Before: current, BeforeSHA256: digest, Changes: changes}, fence, nil
}

// SettleLegacyUnknown applies one settlement in a single writer transaction:
// it repeats every dry-run check against the row as it is now, then writes the
// record-only change, consumes the nonce and appends the audit event. It makes
// no platform call and never creates work.
func (s *Store) SettleLegacyUnknown(ctx context.Context, in LegacySettlement) (LegacySettlementReceipt, error) {
	if err := validateLegacySettlement(in); err != nil {
		return LegacySettlementReceipt{}, err
	}
	if in.Kind == LegacySettleCapacity {
		// Serialize with the claim allocator, as every claim writer does.
		s.capacityMu.Lock()
		defer s.capacityMu.Unlock()
	}
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return LegacySettlementReceipt{}, fmt.Errorf("begin legacy settlement: %w", err)
	}
	defer finish(false)
	plan, fence, err := checkLegacySettlement(ctx, c, in)
	if err != nil {
		return LegacySettlementReceipt{}, err
	}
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
	before := plan.Before
	switch in.Kind {
	case LegacySettleExecution:
		if err := exactlyOne(c.ExecContext(ctx, `UPDATE execution_handles SET state=? WHERE id=? AND attempt_id=? AND executor=? AND external_id=? AND state='UNKNOWN' AND op_id='' AND op_kind=''`,
			ExecutionHandleReleased, before.RowID, before.AttemptID, before.Executor, before.ExternalID)); err != nil {
			return LegacySettlementReceipt{}, fmt.Errorf("fence legacy execution handle: %w", err)
		}
	case LegacySettleCapacity:
		if err := exactlyOne(c.ExecContext(ctx, `DELETE FROM capacity_nodes WHERE id=? AND task_id=? AND attempt_id=? AND vmid=? AND generation=? AND priority=? AND state='UNKNOWN' AND created_at=?`,
			before.RowID, before.TaskID, before.AttemptID, before.VMID, before.Generation, before.Priority, before.CreatedAt)); err != nil {
			return LegacySettlementReceipt{}, fmt.Errorf("release legacy capacity claim: %w", err)
		}
		if before.AdmissionPhase == "LEGACY" {
			if err := exactlyOne(c.ExecContext(ctx, `DELETE FROM execution_capacity_admissions WHERE task_id=? AND attempt_id=? AND phase='LEGACY'`, before.TaskID, before.AttemptID)); err != nil {
				return LegacySettlementReceipt{}, fmt.Errorf("retire legacy capacity admission: %w", err)
			}
		}
	case LegacySettleRelease:
		marker := time.Now().UTC()
		if previous, err := time.Parse(time.RFC3339Nano, before.UpdatedAt); err == nil && !marker.After(previous) {
			marker = previous.Add(time.Nanosecond)
		}
		summary := "settled by observation: " + LegacyOutcomeReleaseObserved + " from " + before.Step + "/UNKNOWN nonce=" + in.Nonce + " operator=" + in.Audit.Operator + " evidence_ref=" + evidence
		if len(summary) > 2048 {
			summary = summary[:2048]
		}
		if err := exactlyOne(c.ExecContext(ctx, `UPDATE release_progress SET step=?, state=?, error_summary=?, updated_at=? WHERE id=? AND task_id=? AND attempt_id=? AND vmid=? AND generation=? AND kube_node=? AND step=? AND state='UNKNOWN' AND updated_at=?`,
			ReleaseStepDone, ReleaseStateCompleted, summary, marker.Format(time.RFC3339Nano), before.RowID, before.TaskID, before.AttemptID, before.VMID, before.Generation, before.KubeNode, before.Step, before.UpdatedAt)); err != nil {
			return LegacySettlementReceipt{}, fmt.Errorf("record orphaned release complete: %w", err)
		}
		switch {
		case fence.insertPlaceholder:
			if _, err := c.ExecContext(ctx, `INSERT INTO execution_handles(id,attempt_id,executor,external_id,state,op_id,op_kind) VALUES (?,?,?,?,?,'','')`,
				newStoreID("execution"), before.AttemptID, "release", releasePlaceholderPrefix+before.AttemptID, ExecutionHandleReleased); err != nil {
				return LegacySettlementReceipt{}, fmt.Errorf("record completed release fence: %w", err)
			}
		case fence.updateHandleID != "":
			if err := exactlyOne(c.ExecContext(ctx, `UPDATE execution_handles SET state=?, op_id='', op_kind='' WHERE id=? AND attempt_id=? AND state=? AND op_id=? AND op_kind=?`,
				ExecutionHandleReleased, fence.updateHandleID, before.AttemptID, fence.updateFromState, fence.updateFromOpID, fence.updateFromOpKind)); err != nil {
				return LegacySettlementReceipt{}, fmt.Errorf("record completed release fence: %w", err)
			}
		}
	}
	if _, err := c.ExecContext(ctx, `INSERT INTO release_recovery_confirmations(task_id, attempt_id, step, nonce, operator, confirmation, evidence_ref, resolution, consumed_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		before.TaskID, before.AttemptID, in.Kind, in.Nonce, in.Audit.Operator, confirmation, evidence, in.Outcome, now); err != nil {
		return LegacySettlementReceipt{}, ErrLegacySettlementNonceUsed
	}
	beforeJSON, _ := legacyRowDigest(before)
	payload, err := json.Marshal(map[string]string{
		"kind": in.Kind, "row_id": before.RowID, "task_id": before.TaskID, "attempt_id": before.AttemptID, "outcome": in.Outcome,
		"nonce": in.Nonce, "operator": in.Audit.Operator, "confirmation": confirmation, "evidence_ref": evidence,
		"before": beforeJSON, "before_sha256": plan.BeforeSHA256, "changes": strings.Join(plan.Changes, "\n"),
	})
	if err != nil {
		return LegacySettlementReceipt{}, fmt.Errorf("encode legacy settlement audit: %w", err)
	}
	eventID := legacyEventID(in.Nonce)
	if _, err := c.ExecContext(ctx, `INSERT INTO task_events(id, task_id, attempt_id, event_type, payload_json, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		eventID, before.TaskID, before.AttemptID, legacyEventTypes[in.Kind], string(payload), now); err != nil {
		return LegacySettlementReceipt{}, fmt.Errorf("record legacy settlement audit: %w", err)
	}
	if err := finish(true); err != nil {
		return LegacySettlementReceipt{}, fmt.Errorf("commit legacy settlement: %w", err)
	}
	return LegacySettlementReceipt{Nonce: in.Nonce, Kind: in.Kind, TaskID: before.TaskID, AttemptID: before.AttemptID, Outcome: in.Outcome, Operator: in.Audit.Operator,
		Confirmation: confirmation, EvidenceRef: evidence, ConsumedAt: now, EventID: eventID, EventType: legacyEventTypes[in.Kind], Before: &before, BeforeSHA256: plan.BeforeSHA256, Changes: plan.Changes}, nil
}

// GetLegacySettlement reads back, by nonce, whether a submission committed.
// found=false means the nonce was never consumed: the row is then still
// exactly as it was, and the same nonce may be submitted once more. A nonce
// consumed by another recovery path is reported as Foreign. A ledger row
// whose audit event is missing or disagrees is ErrReconcileAuditInvalid.
func (s *Store) GetLegacySettlement(ctx context.Context, nonce string) (LegacySettlementReceipt, bool, error) {
	if strings.TrimSpace(nonce) == "" || len(nonce) > 128 {
		return LegacySettlementReceipt{}, false, ErrLegacySettlementInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return LegacySettlementReceipt{}, false, fmt.Errorf("begin legacy read-back: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return readLegacyReceipt(ctx, tx, nonce)
}

// readLegacyReceipt reads and validates the receipt of one consumed nonce
// inside the caller's transaction (GetLegacySettlement, and the fence check of
// a legacy task closure).
func readLegacyReceipt(ctx context.Context, q legacyQuery, nonce string) (LegacySettlementReceipt, bool, error) {
	var r LegacySettlementReceipt
	err := q.QueryRowContext(ctx, `SELECT nonce, step, task_id, attempt_id, resolution, operator, confirmation, evidence_ref, consumed_at FROM release_recovery_confirmations WHERE nonce=?`, nonce).
		Scan(&r.Nonce, &r.Kind, &r.TaskID, &r.AttemptID, &r.Outcome, &r.Operator, &r.Confirmation, &r.EvidenceRef, &r.ConsumedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return LegacySettlementReceipt{}, false, nil
	}
	if err != nil {
		return LegacySettlementReceipt{}, false, fmt.Errorf("read confirmation ledger: %w", err)
	}
	eventType, ours := legacyEventTypes[r.Kind]
	if !ours {
		r.Foreign = true
		return r, true, nil
	}
	invalid := func(reason string) error {
		return fmt.Errorf("%w: legacy settlement receipt %s", ErrReconcileAuditInvalid, reason)
	}
	var eventTask, eventAttempt, gotType, payload, createdAt string
	r.EventID = legacyEventID(nonce)
	err = q.QueryRowContext(ctx, `SELECT task_id, COALESCE(attempt_id,''), event_type, payload_json, created_at FROM task_events WHERE id=?`, r.EventID).Scan(&eventTask, &eventAttempt, &gotType, &payload, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return LegacySettlementReceipt{}, false, invalid("has no audit event")
	}
	if err != nil {
		return LegacySettlementReceipt{}, false, fmt.Errorf("read legacy settlement audit: %w", err)
	}
	if err := validateAuditEvent(r.EventID, createdAt); err != nil {
		return LegacySettlementReceipt{}, false, err
	}
	var audit map[string]string
	if err := json.Unmarshal([]byte(payload), &audit); err != nil {
		return LegacySettlementReceipt{}, false, invalid("is not decodable")
	}
	if gotType != eventType || eventTask != r.TaskID || eventAttempt != r.AttemptID || audit["kind"] != r.Kind || audit["task_id"] != r.TaskID || audit["attempt_id"] != r.AttemptID ||
		audit["nonce"] != nonce || audit["outcome"] != r.Outcome || audit["operator"] != r.Operator || audit["confirmation"] != r.Confirmation || audit["evidence_ref"] != r.EvidenceRef {
		return LegacySettlementReceipt{}, false, invalid("disagrees with its consumed confirmation")
	}
	if r.Kind == LegacyCloseTask {
		var before LegacyTaskRow
		if err := json.Unmarshal([]byte(audit["before"]), &before); err != nil {
			return LegacySettlementReceipt{}, false, invalid("has no readable task snapshot")
		}
		if _, digest := legacyTaskDigest(before); digest != audit["before_sha256"] || before.TaskID != r.TaskID || before.TaskID != audit["row_id"] || audit["settled_by"] != strings.Join(before.fenceNonces(), ",") {
			return LegacySettlementReceipt{}, false, invalid("task snapshot disagrees with its digest")
		}
		r.EventType, r.Task, r.BeforeSHA256 = gotType, &before, audit["before_sha256"]
	} else {
		var before LegacyUnknownRow
		if err := json.Unmarshal([]byte(audit["before"]), &before); err != nil {
			return LegacySettlementReceipt{}, false, invalid("has no readable row snapshot")
		}
		if _, digest := legacyRowDigest(before); digest != audit["before_sha256"] || before.Kind != r.Kind || before.TaskID != r.TaskID || before.AttemptID != r.AttemptID || before.RowID != audit["row_id"] {
			return LegacySettlementReceipt{}, false, invalid("row snapshot disagrees with its digest")
		}
		r.EventType, r.Before, r.BeforeSHA256 = gotType, &before, audit["before_sha256"]
	}
	if audit["changes"] != "" {
		r.Changes = strings.Split(audit["changes"], "\n")
	}
	return r, true, nil
}
