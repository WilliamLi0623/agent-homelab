package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// replacementIssuanceAfterReadHook is a package-level test hook called in OpenReplacementIssuance
// after reading the decision tuple and before updating the replacement row.
var replacementIssuanceAfterReadHook func()

// ReplacementTuple is the decision tuple of one replacement row, read in one statement.
type ReplacementTuple struct {
	RuntimeBindingID, SessionID, EpochID, SourceGeneration, TargetGeneration, State, Phase string
	TargetWorkspaceVolumeID                                                                string
	VMID, TargetVMID                                                                       int // vmid = source VMID, target_vmid may be 0 when NULL
	Revision                                                                               int64
	ForeignWrite                                                                           bool
	OpID, OpKind, TaskUPID                                                                 string // phase issuance, empty when none open
	OpTargetVMID                                                                           int
	OpIssuedRevision                                                                       int64
}

const selectReplacementTupleSQL = `SELECT runtime_binding_id, session_id, epoch_id, source_generation, target_generation,
       state, COALESCE(phase, ''), vmid, COALESCE(target_vmid, 0), COALESCE(target_workspace_volume_id, ''),
       revision, foreign_write,
       COALESCE(phase_op_id, ''), COALESCE(phase_op_kind, ''), COALESCE(phase_task_upid, ''),
       COALESCE(phase_target_vmid, 0), COALESCE(phase_op_issued_revision, 0)
FROM session_runtime_replacements
WHERE runtime_binding_id = ? AND target_generation = ?`

func scanReplacementTuple(scanner interface{ Scan(dest ...any) error }) (ReplacementTuple, error) {
	var tuple ReplacementTuple
	var foreignWrite int
	err := scanner.Scan(
		&tuple.RuntimeBindingID,
		&tuple.SessionID,
		&tuple.EpochID,
		&tuple.SourceGeneration,
		&tuple.TargetGeneration,
		&tuple.State,
		&tuple.Phase,
		&tuple.VMID,
		&tuple.TargetVMID,
		&tuple.TargetWorkspaceVolumeID,
		&tuple.Revision,
		&foreignWrite,
		&tuple.OpID,
		&tuple.OpKind,
		&tuple.TaskUPID,
		&tuple.OpTargetVMID,
		&tuple.OpIssuedRevision,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ReplacementTuple{}, ErrSessionRuntimeReplacementNotFound
	}
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("scan replacement tuple: %w", err)
	}
	tuple.ForeignWrite = foreignWrite != 0
	return tuple, nil
}

// ReadReplacementTuple reads the decision tuple of one replacement row in one statement.
func (s *Store) ReadReplacementTuple(ctx context.Context, bindingID, targetGeneration string) (ReplacementTuple, error) {
	if strings.TrimSpace(bindingID) == "" || strings.TrimSpace(targetGeneration) == "" {
		return ReplacementTuple{}, fmt.Errorf("%w: binding ID and target generation are required", ErrIssuanceInvalid)
	}
	row := s.db.QueryRowContext(ctx, selectReplacementTupleSQL, bindingID, targetGeneration)
	return scanReplacementTuple(row)
}

func readReplacementTupleConn(ctx context.Context, conn *sql.Conn, bindingID, targetGeneration string) (ReplacementTuple, error) {
	row := conn.QueryRowContext(ctx, selectReplacementTupleSQL, bindingID, targetGeneration)
	return scanReplacementTuple(row)
}

func validReplacementOpKind(kind string) bool {
	switch kind {
	case "clone", "config", "move", "attach", "destroy":
		return true
	default:
		return false
	}
}

func validReplacementRequestPhase(phase string) bool {
	switch phase {
	case ReplacementCloneRequested, ReplacementMoveRequested, ReplacementDestroyRequested:
		return true
	default:
		return false
	}
}

// ReplacementPhaseChainEntry defines the issuance chain and valid phase transitions for a request phase.
type ReplacementPhaseChainEntry struct {
	Phase        string
	Chain        []string // issuance chain (in order)
	FirstKind    string   // first kind of the chain
	AdvanceKinds []string // kinds whose SUCCEEDED outcome may advance from this phase
	NextPhase    string   // next request phase, or "" when final
}

// replacementPhaseChains maps request phases to their chain specifications.
var replacementPhaseChains = map[string]ReplacementPhaseChainEntry{
	ReplacementCloneRequested: {
		Phase:        ReplacementCloneRequested,
		Chain:        []string{"clone", "config"},
		FirstKind:    "clone",
		AdvanceKinds: []string{"config"},
		NextPhase:    ReplacementMoveRequested,
	},
	ReplacementMoveRequested: {
		Phase:        ReplacementMoveRequested,
		Chain:        []string{"move", "attach"},
		FirstKind:    "move",
		AdvanceKinds: []string{"move", "attach"},
		NextPhase:    ReplacementDestroyRequested,
	},
	ReplacementDestroyRequested: {
		Phase:        ReplacementDestroyRequested,
		Chain:        []string{"destroy"},
		FirstKind:    "destroy",
		AdvanceKinds: []string{"destroy"},
		NextPhase:    "",
	},
}

func chainFirstKind(phase string) string {
	if entry, ok := replacementPhaseChains[phase]; ok {
		return entry.FirstKind
	}
	return ""
}

func isChainFirstKind(phase, kind string) bool {
	first := chainFirstKind(phase)
	return first != "" && first == kind
}

func chainPrecedingKind(phase, kind string) (string, bool) {
	entry, ok := replacementPhaseChains[phase]
	if !ok {
		return "", false
	}
	for i, k := range entry.Chain {
		if k == kind {
			if i == 0 {
				return "", true
			}
			return entry.Chain[i-1], true
		}
	}
	return "", false
}

func kindInPhase(phase, kind string) bool {
	entry, ok := replacementPhaseChains[phase]
	if !ok {
		return false
	}
	for _, k := range entry.Chain {
		if k == kind {
			return true
		}
	}
	return false
}

func kindMayAdvancePhase(phase, kind string) bool {
	entry, ok := replacementPhaseChains[phase]
	if !ok {
		return false
	}
	for _, k := range entry.AdvanceKinds {
		if k == kind {
			return true
		}
	}
	return false
}

func validChainNextPhase(fromPhase, toPhase string) bool {
	switch fromPhase {
	case ReplacementReserved, ReplacementTargetReserved:
		return toPhase == ReplacementCloneRequested
	case ReplacementCloneRequested:
		return toPhase == ReplacementMoveRequested
	case ReplacementMoveRequested:
		return toPhase == ReplacementDestroyRequested
	default:
		return false
	}
}

func validChainHandoff(settledPhase, settledKind, nextPhase, nextKind string) bool {
	if settledPhase == nextPhase {
		switch settledPhase {
		case ReplacementCloneRequested:
			return settledKind == "clone" && nextKind == "config"
		case ReplacementMoveRequested:
			return settledKind == "move" && nextKind == "attach"
		default:
			return false
		}
	}
	if !validChainNextPhase(settledPhase, nextPhase) {
		return false
	}
	if !kindMayAdvancePhase(settledPhase, settledKind) {
		return false
	}
	return nextKind == chainFirstKind(nextPhase)
}

func checkReplacementIssuanceChain(ctx context.Context, conn *sql.Conn, bindingID, targetGen, currentPhase, newPhase, kind string) error {
	entry, ok := replacementPhaseChains[newPhase]
	if !ok {
		return fmt.Errorf("%w: invalid request phase %q", ErrIssuanceInvalid, newPhase)
	}
	if !kindInPhase(newPhase, kind) {
		return fmt.Errorf("%w: kind %q not allowed in phase %q", ErrIssuanceInvalid, kind, newPhase)
	}

	rows, err := conn.QueryContext(ctx, `SELECT kind FROM session_op_settlements
		WHERE table_name = 'session_runtime_replacements'
		  AND row_id = ?
		  AND row_generation = ?
		  AND outcome = 'succeeded'`, bindingID, targetGen)
	if err != nil {
		return fmt.Errorf("query succeeded settlements: %w", err)
	}
	defer rows.Close()

	succeeded := make(map[string]bool)
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return fmt.Errorf("scan succeeded settlement kind: %w", err)
		}
		succeeded[k] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate succeeded settlements: %w", err)
	}

	// Rule 1: A kind that has already succeeded cannot be opened again.
	if succeeded[kind] {
		return fmt.Errorf("%w: kind %q has already succeeded for replacement %s/%s", ErrIssuanceInvalid, kind, bindingID, targetGen)
	}

	// Entering a new phase:
	if currentPhase != newPhase {
		if kind != entry.FirstKind {
			return fmt.Errorf("%w: first issuance entering phase %q must be %q, got %q", ErrIssuanceInvalid, newPhase, entry.FirstKind, kind)
		}
		if prevEntry, isPrevReq := replacementPhaseChains[currentPhase]; isPrevReq {
			if !validChainNextPhase(currentPhase, newPhase) {
				return fmt.Errorf("%w: cannot transition from phase %q to %q", ErrIssuanceInvalid, currentPhase, newPhase)
			}
			var prevAdvanced bool
			for _, advKind := range prevEntry.AdvanceKinds {
				if succeeded[advKind] {
					prevAdvanced = true
					break
				}
			}
			if !prevAdvanced {
				return fmt.Errorf("%w: preceding phase %q has no succeeded issuance authorizing transition to %q", ErrIssuanceInvalid, currentPhase, newPhase)
			}
		} else {
			if !validChainNextPhase(currentPhase, newPhase) {
				return fmt.Errorf("%w: cannot transition from non-request phase %q to %q", ErrIssuanceInvalid, currentPhase, newPhase)
			}
		}
		return nil
	}

	// Same phase:
	precKind, precOk := chainPrecedingKind(newPhase, kind)
	if !precOk {
		return fmt.Errorf("%w: kind %q invalid in phase %q", ErrIssuanceInvalid, kind, newPhase)
	}
	if precKind != "" {
		if !succeeded[precKind] {
			return fmt.Errorf("%w: kind %q in phase %q requires succeeded preceding kind %q", ErrIssuanceInvalid, kind, newPhase, precKind)
		}
	}
	return nil
}

// OpenReplacementIssuanceInput provides the input required to open an operation issuance on a replacement row.
type OpenReplacementIssuanceInput struct {
	Expect     ReplacementTuple // compared inside the transaction (key, state INTENT, phase, revision, foreign_write false, no open issuance)
	NewPhase   string           // a request phase: clone_requested | move_requested | destroy_requested (never moves backwards)
	Kind       string           // clone | config | move | attach | destroy
	TargetVMID int              // optional assertion: if non-zero and different from the derived request VMID, ErrIssuanceInvalid is returned
	Now        time.Time
}

// OpenReplacementIssuance writes the phase and issuance record in ONE UPDATE inside a
// BEGIN IMMEDIATE transaction that re-reads the tuple and compares it with Expect (any difference: ErrIssuanceConflict, no
// write). It returns the new tuple (revision = old + 1, phase_op_issued_revision = new revision); the tuple carries the op id.
// Neither OpenReplacementIssuance nor HandoffReplacementIssuance ever writes target_vmid (it is left as read).
// The request VMID (phase_target_vmid) is derived strictly from the operation kind:
// for "destroy", phase_target_vmid is set to the source guest VMID (Expect.VMID);
// for "clone", "config", "move", "attach", phase_target_vmid is derived from the replacement's target_vmid (Expect.TargetVMID),
// which must already be non-zero (otherwise ErrIssuanceInvalid).
// The TargetVMID input field acts solely as an optional caller assertion: if non-zero and different from the derived value,
// ErrIssuanceInvalid is returned.
func (s *Store) OpenReplacementIssuance(ctx context.Context, in OpenReplacementIssuanceInput) (ReplacementTuple, error) {
	if strings.TrimSpace(in.Expect.RuntimeBindingID) == "" || strings.TrimSpace(in.Expect.TargetGeneration) == "" {
		return ReplacementTuple{}, fmt.Errorf("%w: runtime binding ID and target generation are required", ErrIssuanceInvalid)
	}
	if in.Expect.OpID != "" {
		return ReplacementTuple{}, ErrIssuanceConflict
	}
	if !validReplacementRequestPhase(in.NewPhase) {
		return ReplacementTuple{}, fmt.Errorf("%w: invalid new request phase %q", ErrIssuanceInvalid, in.NewPhase)
	}
	if !validReplacementOpKind(in.Kind) {
		return ReplacementTuple{}, fmt.Errorf("%w: invalid kind %q", ErrIssuanceInvalid, in.Kind)
	}
	if !kindInPhase(in.NewPhase, in.Kind) {
		return ReplacementTuple{}, fmt.Errorf("%w: kind %q not allowed in phase %q", ErrIssuanceInvalid, in.Kind, in.NewPhase)
	}
	if replacementPhaseRank(in.NewPhase) < replacementPhaseRank(in.Expect.Phase) {
		return ReplacementTuple{}, fmt.Errorf("%w: new phase %q cannot move backwards from %q", ErrIssuanceInvalid, in.NewPhase, in.Expect.Phase)
	}
	if in.Expect.Phase != in.NewPhase {
		if !isChainFirstKind(in.NewPhase, in.Kind) {
			return ReplacementTuple{}, fmt.Errorf("%w: first issuance entering phase %q must be %q, got %q", ErrIssuanceInvalid, in.NewPhase, chainFirstKind(in.NewPhase), in.Kind)
		}
		if !validChainNextPhase(in.Expect.Phase, in.NewPhase) {
			return ReplacementTuple{}, fmt.Errorf("%w: invalid phase transition from %q to %q", ErrIssuanceInvalid, in.Expect.Phase, in.NewPhase)
		}
	}
	var phaseTargetVMID int
	switch in.Kind {
	case "destroy":
		if in.Expect.VMID <= 0 {
			return ReplacementTuple{}, fmt.Errorf("%w: source VMID is required on destroy expect", ErrIssuanceInvalid)
		}
		phaseTargetVMID = in.Expect.VMID
	case "clone", "config", "move", "attach":
		if in.Expect.TargetVMID <= 0 {
			return ReplacementTuple{}, fmt.Errorf("%w: replacement target VMID is required for %s", ErrIssuanceInvalid, in.Kind)
		}
		phaseTargetVMID = in.Expect.TargetVMID
	default:
		return ReplacementTuple{}, fmt.Errorf("%w: invalid kind %q", ErrIssuanceInvalid, in.Kind)
	}
	if in.TargetVMID != 0 && in.TargetVMID != phaseTargetVMID {
		return ReplacementTuple{}, fmt.Errorf("%w: target VMID assertion %d does not match derived %s VMID %d", ErrIssuanceInvalid, in.TargetVMID, in.Kind, phaseTargetVMID)
	}
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}

	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("begin open replacement issuance: %w", err)
	}
	defer finish(false)

	current, err := readReplacementTupleConn(ctx, conn, in.Expect.RuntimeBindingID, in.Expect.TargetGeneration)
	if err != nil {
		if errors.Is(err, ErrSessionRuntimeReplacementNotFound) {
			return ReplacementTuple{}, ErrIssuanceConflict
		}
		return ReplacementTuple{}, fmt.Errorf("read replacement tuple: %w", err)
	}

	if hook := replacementIssuanceAfterReadHook; hook != nil {
		hook()
	}

	if current.ForeignWrite {
		return ReplacementTuple{}, ErrIssuanceQuarantined
	}

	if current.RuntimeBindingID != in.Expect.RuntimeBindingID ||
		current.TargetGeneration != in.Expect.TargetGeneration ||
		current.SourceGeneration != in.Expect.SourceGeneration ||
		current.SessionID != in.Expect.SessionID ||
		current.EpochID != in.Expect.EpochID ||
		current.VMID != in.Expect.VMID ||
		current.TargetVMID != in.Expect.TargetVMID ||
		current.TargetWorkspaceVolumeID != in.Expect.TargetWorkspaceVolumeID ||
		current.State != in.Expect.State ||
		current.Phase != in.Expect.Phase ||
		current.Revision != in.Expect.Revision ||
		current.State != "INTENT" ||
		current.OpID != "" ||
		in.Expect.OpID != "" ||
		in.Expect.ForeignWrite {
		return ReplacementTuple{}, ErrIssuanceConflict
	}

	if replacementPhaseRank(in.NewPhase) < replacementPhaseRank(current.Phase) {
		return ReplacementTuple{}, ErrIssuanceConflict
	}

	if err := checkReplacementIssuanceChain(ctx, conn, current.RuntimeBindingID, current.TargetGeneration, current.Phase, in.NewPhase, in.Kind); err != nil {
		return ReplacementTuple{}, err
	}

	opID := newOperationID()
	newRevision := current.Revision + 1

	result, err := conn.ExecContext(ctx, `UPDATE session_runtime_replacements SET
		phase = ?,
		phase_op_id = ?,
		phase_op_kind = ?,
		phase_target_vmid = ?,
		phase_op_issued_at = ?,
		phase_op_issued_revision = ?,
		phase_task_upid = NULL,
		revision = ?
		WHERE runtime_binding_id = ? AND target_generation = ? AND revision = ? AND phase_op_id IS NULL AND foreign_write = 0 AND state = 'INTENT'`,
		in.NewPhase,
		opID,
		in.Kind,
		phaseTargetVMID,
		formatSessionTime(in.Now),
		newRevision,
		newRevision,
		current.RuntimeBindingID,
		current.TargetGeneration,
		current.Revision,
	)
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("update open replacement issuance: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("read open replacement issuance rows affected: %w", err)
	}
	if rows != 1 {
		return ReplacementTuple{}, ErrIssuanceConflict
	}

	if err := finish(true); err != nil {
		return ReplacementTuple{}, fmt.Errorf("commit open replacement issuance: %w", err)
	}

	return ReplacementTuple{
		RuntimeBindingID: current.RuntimeBindingID,
		SessionID:        current.SessionID,
		EpochID:          current.EpochID,
		SourceGeneration: current.SourceGeneration,
		TargetGeneration: current.TargetGeneration,
		State:            current.State,
		Phase:            in.NewPhase,
		VMID:             current.VMID,
		TargetVMID:       current.TargetVMID,
		Revision:         newRevision,
		ForeignWrite:     false,
		OpID:             opID,
		OpKind:           in.Kind,
		TaskUPID:         "",
		OpTargetVMID:     phaseTargetVMID,
		OpIssuedRevision: newRevision,
	}, nil
}

// RecordReplacementTaskUPID stores the UPID of the open replacement phase issuance (one UPDATE, revision + 1),
// CAS on the op id and an empty UPID.
func (s *Store) RecordReplacementTaskUPID(ctx context.Context, bindingID, targetGeneration, opID, upid string, now time.Time) (ReplacementTuple, error) {
	if strings.TrimSpace(bindingID) == "" || strings.TrimSpace(targetGeneration) == "" || strings.TrimSpace(opID) == "" || strings.TrimSpace(upid) == "" {
		return ReplacementTuple{}, fmt.Errorf("%w: binding ID, target generation, op ID, and UPID are required", ErrIssuanceInvalid)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("begin record replacement task upid: %w", err)
	}
	defer finish(false)

	current, err := readReplacementTupleConn(ctx, conn, bindingID, targetGeneration)
	if err != nil {
		if errors.Is(err, ErrSessionRuntimeReplacementNotFound) {
			return ReplacementTuple{}, ErrIssuanceConflict
		}
		return ReplacementTuple{}, fmt.Errorf("read replacement tuple: %w", err)
	}

	if current.ForeignWrite {
		return ReplacementTuple{}, ErrIssuanceQuarantined
	}

	if current.OpID != opID || current.TaskUPID != "" {
		return ReplacementTuple{}, ErrIssuanceConflict
	}

	newRevision := current.Revision + 1
	result, err := conn.ExecContext(ctx, `UPDATE session_runtime_replacements SET
		phase_task_upid = ?,
		revision = ?
		WHERE runtime_binding_id = ? AND target_generation = ? AND phase_op_id = ? AND phase_task_upid IS NULL AND revision = ? AND foreign_write = 0`,
		upid,
		newRevision,
		bindingID,
		targetGeneration,
		opID,
		current.Revision,
	)
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("update record replacement task upid: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("read record replacement task upid rows affected: %w", err)
	}
	if rows != 1 {
		return ReplacementTuple{}, ErrIssuanceConflict
	}

	if err := finish(true); err != nil {
		return ReplacementTuple{}, fmt.Errorf("commit record replacement task upid: %w", err)
	}

	current.TaskUPID = upid
	current.Revision = newRevision
	return current, nil
}

// SettleReplacementInput provides parameters to settle an open operation issuance on a replacement row.
type SettleReplacementInput struct {
	Expect                  ReplacementTuple
	OpID                    string
	Evidence                Evidence // reuse T3a's Evidence
	NewPhase                string   // the phase written with the settlement; see resolveReplacementSettlement for what is derived, required or refused
	TargetWorkspaceVolumeID string   // optional moved volume, accepted only when move/attach settles into destroy_requested
	Complete                *bool    // nil derives the value; true or false is an explicit assertion that must agree with the derived value
	Now                     time.Time
}

func validateReplacementSettlementWorkspace(kind, outcome, phase, targetWorkspace string) error {
	if targetWorkspace == "" {
		return nil
	}
	if outcome != "succeeded" || (kind != "move" && kind != "attach") || phase != ReplacementDestroyRequested {
		return fmt.Errorf("%w: target workspace volume is only valid for a successful move or attach entering %s", ErrIssuanceInvalid, ReplacementDestroyRequested)
	}
	if strings.TrimSpace(targetWorkspace) != targetWorkspace || !strings.HasPrefix(targetWorkspace, "pool:") || len(strings.TrimPrefix(targetWorkspace, "pool:")) == 0 {
		return fmt.Errorf("%w: target workspace volume must be a pool volume", ErrIssuanceInvalid)
	}
	return nil
}

// resolveReplacementSettlement is the single place that decides where a replacement row goes when an issuance settles. The phase
// advances, or the row completes, ONLY in the UPDATE that settles the phase's final issuance as succeeded, so a succeeded
// settlement of a final issuance can never leave the row where it was:
//
//   - clone (succeeded): phase stays clone_requested (config must follow); NewPhase empty or equal to it.
//   - config (succeeded, final of clone_requested): the row moves to move_requested; NewPhase empty derives it, anything else is invalid.
//   - move (succeeded): the caller decides whether an attach follows, so NewPhase is REQUIRED and must be move_requested (an attach
//     issuance is opened next; the caller carries that responsibility) or destroy_requested (no attach needed).
//   - attach (succeeded, final of move_requested): the row moves to destroy_requested; NewPhase empty derives it.
//   - destroy (succeeded, final of destroy_requested): the row completes in the same UPDATE. Complete nil derives true; an explicit
//     false is invalid; NewPhase empty or equal to the current phase.
//   - rejected or failed outcomes: the phase and state stay, the issuance is cleared; Complete true or a phase change is invalid.
//
// Complete true is invalid for every kind except a succeeded destroy.
func resolveReplacementSettlement(phase, kind, outcome, newPhase string, complete *bool) (string, bool, error) {
	if outcome != "succeeded" {
		if newPhase != "" && newPhase != phase {
			return "", false, fmt.Errorf("%w: %s settlement cannot advance phase %q to %q", ErrIssuanceInvalid, outcome, phase, newPhase)
		}
		if complete != nil && *complete {
			return "", false, fmt.Errorf("%w: %s settlement cannot complete the replacement", ErrIssuanceInvalid, outcome)
		}
		return phase, false, nil
	}
	switch {
	case kind == "clone" && phase == ReplacementCloneRequested:
		if newPhase != "" && newPhase != phase {
			return "", false, fmt.Errorf("%w: succeeded clone keeps phase %s, got %q", ErrIssuanceInvalid, phase, newPhase)
		}
		newPhase = phase
	case kind == "config" && phase == ReplacementCloneRequested:
		if newPhase == "" {
			newPhase = ReplacementMoveRequested
		}
		if newPhase != ReplacementMoveRequested {
			return "", false, fmt.Errorf("%w: succeeded final config must move the row to %s, got %q", ErrIssuanceInvalid, ReplacementMoveRequested, newPhase)
		}
	case kind == "move" && phase == ReplacementMoveRequested:
		if newPhase != ReplacementMoveRequested && newPhase != ReplacementDestroyRequested {
			return "", false, fmt.Errorf("%w: succeeded move requires an explicit new phase of %s (attach follows) or %s (no attach), got %q", ErrIssuanceInvalid, ReplacementMoveRequested, ReplacementDestroyRequested, newPhase)
		}
	case kind == "attach" && phase == ReplacementMoveRequested:
		if newPhase == "" {
			newPhase = ReplacementDestroyRequested
		}
		if newPhase != ReplacementDestroyRequested {
			return "", false, fmt.Errorf("%w: succeeded final attach must move the row to %s, got %q", ErrIssuanceInvalid, ReplacementDestroyRequested, newPhase)
		}
	case kind == "destroy" && phase == ReplacementDestroyRequested:
		if newPhase != "" && newPhase != phase {
			return "", false, fmt.Errorf("%w: succeeded destroy keeps phase %s, got %q", ErrIssuanceInvalid, phase, newPhase)
		}
		if complete != nil && !*complete {
			return "", false, fmt.Errorf("%w: a succeeded final destroy must complete the replacement in the same UPDATE", ErrIssuanceInvalid)
		}
		return phase, true, nil
	default:
		return "", false, fmt.Errorf("%w: kind %q cannot be settled in phase %q", ErrIssuanceInvalid, kind, phase)
	}
	if complete != nil && *complete {
		return "", false, fmt.Errorf("%w: only a succeeded final destroy can complete the replacement (got %s in %s)", ErrIssuanceInvalid, kind, phase)
	}
	return newPhase, false, nil
}

// SettleReplacementIssuance, in one transaction: re-reads and compares the tuple, INSERTs the ledger row (ordinary INSERT, never
// REPLACE; settled_revision equals the replacement revision BEFORE the settling UPDATE (OLD.revision; the schema trigger
// srr_issuance_settled requires it)), UPDATEs the replacement clearing every phase issuance field and the UPID together with
// the resolved phase (and state COMPLETE if asked), commit. The UPID is consumed at most once (the ledger's UNIQUE).
// When in.Complete is true, the open issuance must be kind "destroy" in phase "destroy_requested" and the evidence outcome must
// be "succeeded", otherwise ErrIssuanceInvalid is returned both upfront and against the re-read tuple without writing to the database.
func (s *Store) SettleReplacementIssuance(ctx context.Context, in SettleReplacementInput) (ReplacementTuple, error) {
	if strings.TrimSpace(in.Expect.RuntimeBindingID) == "" || strings.TrimSpace(in.Expect.TargetGeneration) == "" || strings.TrimSpace(in.OpID) == "" {
		return ReplacementTuple{}, fmt.Errorf("%w: runtime binding ID, target generation, and op ID are required", ErrIssuanceInvalid)
	}
	if in.Evidence.Kind != "S0" && in.Evidence.Kind != "S1" {
		return ReplacementTuple{}, fmt.Errorf("%w: invalid evidence kind %q", ErrIssuanceInvalid, in.Evidence.Kind)
	}
	if in.Evidence.Kind == "S0" {
		if in.Evidence.UPID != "" {
			return ReplacementTuple{}, fmt.Errorf("%w: S0 evidence must have empty UPID", ErrIssuanceInvalid)
		}
		if in.Evidence.Outcome != "succeeded" && in.Evidence.Outcome != "rejected" {
			return ReplacementTuple{}, fmt.Errorf("%w: invalid S0 outcome %q", ErrIssuanceInvalid, in.Evidence.Outcome)
		}
	} else { // S1
		if in.Evidence.UPID == "" {
			return ReplacementTuple{}, fmt.Errorf("%w: S1 evidence requires UPID", ErrIssuanceInvalid)
		}
		if in.Evidence.Outcome != "succeeded" && in.Evidence.Outcome != "failed" {
			return ReplacementTuple{}, fmt.Errorf("%w: invalid S1 outcome %q", ErrIssuanceInvalid, in.Evidence.Outcome)
		}
	}
	newPhase, complete, err := resolveReplacementSettlement(in.Expect.Phase, in.Expect.OpKind, in.Evidence.Outcome, in.NewPhase, in.Complete)
	if err != nil {
		return ReplacementTuple{}, err
	}
	if err := validateReplacementSettlementWorkspace(in.Expect.OpKind, in.Evidence.Outcome, newPhase, in.TargetWorkspaceVolumeID); err != nil {
		return ReplacementTuple{}, err
	}
	if replacementPhaseRank(newPhase) < replacementPhaseRank(in.Expect.Phase) {
		return ReplacementTuple{}, fmt.Errorf("%w: new phase %q cannot move backwards from %q", ErrIssuanceInvalid, newPhase, in.Expect.Phase)
	}
	if newPhase != in.Expect.Phase {
		if !validChainNextPhase(in.Expect.Phase, newPhase) {
			return ReplacementTuple{}, fmt.Errorf("%w: invalid phase advance from %q to %q", ErrIssuanceInvalid, in.Expect.Phase, newPhase)
		}
		if !kindMayAdvancePhase(in.Expect.Phase, in.Expect.OpKind) {
			return ReplacementTuple{}, fmt.Errorf("%w: kind %q cannot advance phase from %q", ErrIssuanceInvalid, in.Expect.OpKind, in.Expect.Phase)
		}
	}
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}

	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("begin settle replacement issuance: %w", err)
	}
	defer finish(false)

	current, err := readReplacementTupleConn(ctx, conn, in.Expect.RuntimeBindingID, in.Expect.TargetGeneration)
	if err != nil {
		if errors.Is(err, ErrSessionRuntimeReplacementNotFound) {
			return ReplacementTuple{}, ErrIssuanceConflict
		}
		return ReplacementTuple{}, fmt.Errorf("read replacement tuple: %w", err)
	}

	if current.ForeignWrite {
		return ReplacementTuple{}, ErrIssuanceQuarantined
	}

	if current.OpID != in.OpID {
		return ReplacementTuple{}, ErrIssuanceConflict
	}

	if _, _, err := resolveReplacementSettlement(current.Phase, current.OpKind, in.Evidence.Outcome, in.NewPhase, in.Complete); err != nil {
		return ReplacementTuple{}, err
	}
	if err := validateReplacementSettlementWorkspace(current.OpKind, in.Evidence.Outcome, newPhase, in.TargetWorkspaceVolumeID); err != nil {
		return ReplacementTuple{}, err
	}

	if current.RuntimeBindingID != in.Expect.RuntimeBindingID ||
		current.TargetGeneration != in.Expect.TargetGeneration ||
		current.SourceGeneration != in.Expect.SourceGeneration ||
		current.SessionID != in.Expect.SessionID ||
		current.EpochID != in.Expect.EpochID ||
		current.VMID != in.Expect.VMID ||
		current.TargetVMID != in.Expect.TargetVMID ||
		current.State != in.Expect.State ||
		current.Phase != in.Expect.Phase ||
		current.Revision != in.Expect.Revision ||
		current.OpID != in.Expect.OpID ||
		current.OpKind != in.Expect.OpKind ||
		current.OpTargetVMID != in.Expect.OpTargetVMID ||
		current.OpIssuedRevision != in.Expect.OpIssuedRevision ||
		current.TaskUPID != in.Expect.TaskUPID ||
		current.ForeignWrite != in.Expect.ForeignWrite {
		return ReplacementTuple{}, ErrIssuanceConflict
	}

	if in.Evidence.Kind == "S1" && current.TaskUPID != in.Evidence.UPID {
		return ReplacementTuple{}, ErrIssuanceConflict
	}

	if newPhase != current.Phase {
		if !validChainNextPhase(current.Phase, newPhase) {
			return ReplacementTuple{}, fmt.Errorf("%w: invalid phase advance from %q to %q", ErrIssuanceInvalid, current.Phase, newPhase)
		}
		if !kindMayAdvancePhase(current.Phase, current.OpKind) {
			return ReplacementTuple{}, fmt.Errorf("%w: kind %q cannot advance phase from %q", ErrIssuanceInvalid, current.OpKind, current.Phase)
		}
	}

	// INSERT ledger row: ordinary INSERT, never REPLACE
	var upidArg, nodeArg any
	if in.Evidence.Kind == "S1" {
		upidArg = in.Evidence.UPID
	}
	if in.Evidence.Node != "" {
		nodeArg = in.Evidence.Node
	}

	_, err = conn.ExecContext(ctx, `INSERT INTO session_op_settlements (
		op_id, table_name, row_id, row_generation,
		kind, vmid, issued_revision,
		evidence, upid, node, outcome,
		settled_revision, settled_at
	) VALUES (?, 'session_runtime_replacements', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.OpID,
		current.RuntimeBindingID,
		current.TargetGeneration,
		current.OpKind,
		current.OpTargetVMID,
		current.OpIssuedRevision,
		in.Evidence.Kind,
		upidArg,
		nodeArg,
		in.Evidence.Outcome,
		current.Revision,
		formatSessionTime(in.Now),
	)
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("insert replacement settlement: %w", err)
	}

	newRevision := current.Revision + 1
	newState := current.State
	if complete {
		newState = "COMPLETE"
	}

	result, err := conn.ExecContext(ctx, `UPDATE session_runtime_replacements SET
		state = ?,
		phase = ?,
		phase_op_id = NULL,
		phase_op_kind = NULL,
		phase_target_vmid = NULL,
		phase_op_issued_at = NULL,
		phase_op_issued_revision = NULL,
		phase_task_upid = NULL,
		target_workspace_volume_id = CASE WHEN ? = '' THEN target_workspace_volume_id ELSE ? END,
		completed_at = CASE WHEN ? = 'COMPLETE' THEN ? ELSE completed_at END,
		revision = ?
		WHERE runtime_binding_id = ? AND target_generation = ? AND revision = ? AND phase_op_id = ? AND foreign_write = 0`,
		newState,
		newPhase,
		in.TargetWorkspaceVolumeID,
		in.TargetWorkspaceVolumeID,
		newState,
		formatSessionTime(in.Now),
		newRevision,
		current.RuntimeBindingID,
		current.TargetGeneration,
		current.Revision,
		in.OpID,
	)
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("update settled replacement: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("read settled replacement rows affected: %w", err)
	}
	if rows != 1 {
		return ReplacementTuple{}, ErrIssuanceConflict
	}

	if err := finish(true); err != nil {
		return ReplacementTuple{}, fmt.Errorf("commit settle replacement issuance: %w", err)
	}

	return ReplacementTuple{
		RuntimeBindingID: current.RuntimeBindingID,
		SessionID:        current.SessionID,
		EpochID:          current.EpochID,
		SourceGeneration: current.SourceGeneration,
		TargetGeneration: current.TargetGeneration,
		State:            newState,
		Phase:            newPhase,
		VMID:             current.VMID,
		TargetVMID:       current.TargetVMID,
		TargetWorkspaceVolumeID: func() string {
			if in.TargetWorkspaceVolumeID != "" {
				return in.TargetWorkspaceVolumeID
			}
			return current.TargetWorkspaceVolumeID
		}(),
		Revision:         newRevision,
		ForeignWrite:     false,
		OpID:             "",
		OpKind:           "",
		TaskUPID:         "",
		OpTargetVMID:     0,
		OpIssuedRevision: 0,
	}, nil
}

// HandoffReplacementInput specifies the parameters to settle one replacement issuance and open the next one atomically.
type HandoffReplacementInput struct {
	Settle SettleReplacementInput
	Next   OpenReplacementIssuanceInput
}

// HandoffReplacementIssuance settles the current replacement issuance and opens the next one in ONE transaction
// (UPDATE 1 clear, UPDATE 2 next issuance), so a crash never leaves an unscheduled gap.
func (s *Store) HandoffReplacementIssuance(ctx context.Context, in HandoffReplacementInput) (ReplacementTuple, error) {
	if strings.TrimSpace(in.Settle.Expect.RuntimeBindingID) == "" || strings.TrimSpace(in.Settle.Expect.TargetGeneration) == "" || strings.TrimSpace(in.Settle.OpID) == "" {
		return ReplacementTuple{}, fmt.Errorf("%w: settle runtime binding ID, target generation, and op ID are required", ErrIssuanceInvalid)
	}
	if in.Next.Expect.RuntimeBindingID == "" {
		in.Next.Expect.RuntimeBindingID = in.Settle.Expect.RuntimeBindingID
	}
	if in.Next.Expect.TargetGeneration == "" {
		in.Next.Expect.TargetGeneration = in.Settle.Expect.TargetGeneration
	}
	if in.Next.Expect.RuntimeBindingID != in.Settle.Expect.RuntimeBindingID || in.Next.Expect.TargetGeneration != in.Settle.Expect.TargetGeneration {
		return ReplacementTuple{}, fmt.Errorf("%w: settle and next replacement target keys must match", ErrIssuanceInvalid)
	}
	if !validReplacementOpKind(in.Next.Kind) {
		return ReplacementTuple{}, fmt.Errorf("%w: invalid next kind %q", ErrIssuanceInvalid, in.Next.Kind)
	}
	if in.Next.NewPhase == "" {
		return ReplacementTuple{}, fmt.Errorf("%w: next phase is required", ErrIssuanceInvalid)
	}
	if !validReplacementRequestPhase(in.Next.NewPhase) {
		return ReplacementTuple{}, fmt.Errorf("%w: invalid next request phase %q", ErrIssuanceInvalid, in.Next.NewPhase)
	}
	if in.Settle.NewPhase == "" {
		in.Settle.NewPhase = in.Next.NewPhase
	}
	if in.Settle.NewPhase != in.Next.NewPhase {
		return ReplacementTuple{}, fmt.Errorf("%w: handoff settle phase %q must match next phase %q", ErrIssuanceInvalid, in.Settle.NewPhase, in.Next.NewPhase)
	}
	if err := validateReplacementSettlementWorkspace(in.Settle.Expect.OpKind, in.Settle.Evidence.Outcome, in.Settle.NewPhase, in.Settle.TargetWorkspaceVolumeID); err != nil {
		return ReplacementTuple{}, err
	}
	if in.Settle.Evidence.Outcome != "succeeded" {
		return ReplacementTuple{}, fmt.Errorf("%w: handoff settlement outcome must be succeeded, got %q", ErrIssuanceInvalid, in.Settle.Evidence.Outcome)
	}
	if !validChainHandoff(in.Settle.Expect.Phase, in.Settle.Expect.OpKind, in.Next.NewPhase, in.Next.Kind) {
		return ReplacementTuple{}, fmt.Errorf("%w: invalid handoff from %s/%s to %s/%s", ErrIssuanceInvalid, in.Settle.Expect.Phase, in.Settle.Expect.OpKind, in.Next.NewPhase, in.Next.Kind)
	}
	if replacementPhaseRank(in.Next.NewPhase) < replacementPhaseRank(in.Settle.NewPhase) {
		return ReplacementTuple{}, fmt.Errorf("%w: next phase %q cannot move backwards from settle phase %q", ErrIssuanceInvalid, in.Next.NewPhase, in.Settle.NewPhase)
	}
	if in.Settle.Complete != nil && *in.Settle.Complete {
		return ReplacementTuple{}, fmt.Errorf("%w: handoff settlement cannot complete replacement", ErrIssuanceInvalid)
	}
	var nextPhaseTargetVMID int
	switch in.Next.Kind {
	case "destroy":
		if in.Settle.Expect.VMID <= 0 {
			return ReplacementTuple{}, fmt.Errorf("%w: source VMID is required on destroy expect", ErrIssuanceInvalid)
		}
		nextPhaseTargetVMID = in.Settle.Expect.VMID
	case "clone", "config", "move", "attach":
		if in.Settle.Expect.TargetVMID <= 0 {
			return ReplacementTuple{}, fmt.Errorf("%w: replacement target VMID is required for next %s", ErrIssuanceInvalid, in.Next.Kind)
		}
		nextPhaseTargetVMID = in.Settle.Expect.TargetVMID
	default:
		return ReplacementTuple{}, fmt.Errorf("%w: invalid next kind %q", ErrIssuanceInvalid, in.Next.Kind)
	}
	if in.Next.TargetVMID != 0 && in.Next.TargetVMID != nextPhaseTargetVMID {
		return ReplacementTuple{}, fmt.Errorf("%w: next target VMID assertion %d does not match derived %s VMID %d", ErrIssuanceInvalid, in.Next.TargetVMID, in.Next.Kind, nextPhaseTargetVMID)
	}
	if in.Settle.Evidence.Kind != "S0" && in.Settle.Evidence.Kind != "S1" {
		return ReplacementTuple{}, fmt.Errorf("%w: invalid evidence kind %q", ErrIssuanceInvalid, in.Settle.Evidence.Kind)
	}
	if in.Settle.Evidence.Kind == "S0" {
		if in.Settle.Evidence.UPID != "" {
			return ReplacementTuple{}, fmt.Errorf("%w: S0 evidence must have empty UPID", ErrIssuanceInvalid)
		}
		if in.Settle.Evidence.Outcome != "succeeded" && in.Settle.Evidence.Outcome != "rejected" {
			return ReplacementTuple{}, fmt.Errorf("%w: invalid S0 outcome %q", ErrIssuanceInvalid, in.Settle.Evidence.Outcome)
		}
	} else { // S1
		if in.Settle.Evidence.UPID == "" {
			return ReplacementTuple{}, fmt.Errorf("%w: S1 evidence requires UPID", ErrIssuanceInvalid)
		}
		if in.Settle.Evidence.Outcome != "succeeded" && in.Settle.Evidence.Outcome != "failed" {
			return ReplacementTuple{}, fmt.Errorf("%w: invalid S1 outcome %q", ErrIssuanceInvalid, in.Settle.Evidence.Outcome)
		}
	}
	if in.Settle.Now.IsZero() {
		in.Settle.Now = time.Now().UTC()
	}
	if in.Next.Now.IsZero() {
		in.Next.Now = in.Settle.Now
	}

	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("begin handoff replacement issuance: %w", err)
	}
	defer finish(false)

	current, err := readReplacementTupleConn(ctx, conn, in.Settle.Expect.RuntimeBindingID, in.Settle.Expect.TargetGeneration)
	if err != nil {
		if errors.Is(err, ErrSessionRuntimeReplacementNotFound) {
			return ReplacementTuple{}, ErrIssuanceConflict
		}
		return ReplacementTuple{}, fmt.Errorf("read replacement tuple: %w", err)
	}

	if current.ForeignWrite {
		return ReplacementTuple{}, ErrIssuanceQuarantined
	}

	if current.OpID != in.Settle.OpID {
		return ReplacementTuple{}, ErrIssuanceConflict
	}

	// Compare with in.Settle.Expect
	if current.RuntimeBindingID != in.Settle.Expect.RuntimeBindingID ||
		current.TargetGeneration != in.Settle.Expect.TargetGeneration ||
		current.SourceGeneration != in.Settle.Expect.SourceGeneration ||
		current.SessionID != in.Settle.Expect.SessionID ||
		current.EpochID != in.Settle.Expect.EpochID ||
		current.VMID != in.Settle.Expect.VMID ||
		current.TargetVMID != in.Settle.Expect.TargetVMID ||
		current.TargetWorkspaceVolumeID != in.Settle.Expect.TargetWorkspaceVolumeID ||
		current.State != in.Settle.Expect.State ||
		current.Phase != in.Settle.Expect.Phase ||
		current.Revision != in.Settle.Expect.Revision ||
		current.OpID != in.Settle.Expect.OpID ||
		current.OpKind != in.Settle.Expect.OpKind ||
		current.OpTargetVMID != in.Settle.Expect.OpTargetVMID ||
		current.OpIssuedRevision != in.Settle.Expect.OpIssuedRevision ||
		current.TaskUPID != in.Settle.Expect.TaskUPID ||
		current.ForeignWrite != in.Settle.Expect.ForeignWrite {
		return ReplacementTuple{}, ErrIssuanceConflict
	}

	if in.Settle.Evidence.Kind == "S1" && current.TaskUPID != in.Settle.Evidence.UPID {
		return ReplacementTuple{}, ErrIssuanceConflict
	}

	if in.Settle.Evidence.Outcome != "succeeded" {
		return ReplacementTuple{}, fmt.Errorf("%w: handoff settlement outcome must be succeeded, got %q", ErrIssuanceInvalid, in.Settle.Evidence.Outcome)
	}
	if !validChainHandoff(current.Phase, current.OpKind, in.Next.NewPhase, in.Next.Kind) {
		return ReplacementTuple{}, fmt.Errorf("%w: invalid handoff from %s/%s to %s/%s", ErrIssuanceInvalid, current.Phase, current.OpKind, in.Next.NewPhase, in.Next.Kind)
	}
	if in.Settle.NewPhase != in.Next.NewPhase {
		return ReplacementTuple{}, fmt.Errorf("%w: handoff settle phase %q must match next phase %q", ErrIssuanceInvalid, in.Settle.NewPhase, in.Next.NewPhase)
	}
	if err := validateReplacementSettlementWorkspace(current.OpKind, in.Settle.Evidence.Outcome, in.Settle.NewPhase, in.Settle.TargetWorkspaceVolumeID); err != nil {
		return ReplacementTuple{}, err
	}

	var nextAlreadySucceeded int
	err = conn.QueryRowContext(ctx, `SELECT 1 FROM session_op_settlements
		WHERE table_name = 'session_runtime_replacements'
		  AND row_id = ?
		  AND row_generation = ?
		  AND kind = ?
		  AND outcome = 'succeeded'
		LIMIT 1`, current.RuntimeBindingID, current.TargetGeneration, in.Next.Kind).Scan(&nextAlreadySucceeded)
	if err == nil {
		return ReplacementTuple{}, fmt.Errorf("%w: handoff next kind %q has already succeeded for replacement %s/%s", ErrIssuanceInvalid, in.Next.Kind, current.RuntimeBindingID, current.TargetGeneration)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return ReplacementTuple{}, fmt.Errorf("check handoff next kind settlement: %w", err)
	}

	// INSERT ledger row
	var upidArg, nodeArg any
	if in.Settle.Evidence.Kind == "S1" {
		upidArg = in.Settle.Evidence.UPID
	}
	if in.Settle.Evidence.Node != "" {
		nodeArg = in.Settle.Evidence.Node
	}

	_, err = conn.ExecContext(ctx, `INSERT INTO session_op_settlements (
		op_id, table_name, row_id, row_generation,
		kind, vmid, issued_revision,
		evidence, upid, node, outcome,
		settled_revision, settled_at
	) VALUES (?, 'session_runtime_replacements', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.Settle.OpID,
		current.RuntimeBindingID,
		current.TargetGeneration,
		current.OpKind,
		current.OpTargetVMID,
		current.OpIssuedRevision,
		in.Settle.Evidence.Kind,
		upidArg,
		nodeArg,
		in.Settle.Evidence.Outcome,
		current.Revision,
		formatSessionTime(in.Settle.Now),
	)
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("insert handoff replacement settlement: %w", err)
	}

	// UPDATE 1: Clear settled issuance
	midRevision := current.Revision + 1
	res1, err := conn.ExecContext(ctx, `UPDATE session_runtime_replacements SET
		phase = ?,
		phase_op_id = NULL,
		phase_op_kind = NULL,
		phase_target_vmid = NULL,
		phase_op_issued_at = NULL,
		phase_op_issued_revision = NULL,
		phase_task_upid = NULL,
		target_workspace_volume_id = CASE WHEN ? = '' THEN target_workspace_volume_id ELSE ? END,
		revision = ?
		WHERE runtime_binding_id = ? AND target_generation = ? AND revision = ? AND phase_op_id = ? AND foreign_write = 0 AND state = 'INTENT'`,
		in.Settle.NewPhase,
		in.Settle.TargetWorkspaceVolumeID,
		in.Settle.TargetWorkspaceVolumeID,
		midRevision,
		in.Settle.Expect.RuntimeBindingID,
		in.Settle.Expect.TargetGeneration,
		current.Revision,
		in.Settle.OpID,
	)
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("handoff update 1 clear replacement issuance: %w", err)
	}
	rows1, err := res1.RowsAffected()
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("handoff update 1 rows affected: %w", err)
	}
	if rows1 != 1 {
		return ReplacementTuple{}, ErrIssuanceConflict
	}

	// UPDATE 2: Open next issuance (never write target_vmid; phase_target_vmid is nextPhaseTargetVMID)
	nextOpID := newOperationID()
	finalRevision := midRevision + 1

	res2, err := conn.ExecContext(ctx, `UPDATE session_runtime_replacements SET
		phase = ?,
		phase_op_id = ?,
		phase_op_kind = ?,
		phase_target_vmid = ?,
		phase_op_issued_at = ?,
		phase_op_issued_revision = ?,
		phase_task_upid = NULL,
		revision = ?
		WHERE runtime_binding_id = ? AND target_generation = ? AND revision = ? AND phase_op_id IS NULL AND foreign_write = 0 AND state = 'INTENT'`,
		in.Next.NewPhase,
		nextOpID,
		in.Next.Kind,
		nextPhaseTargetVMID,
		formatSessionTime(in.Next.Now),
		finalRevision,
		finalRevision,
		in.Next.Expect.RuntimeBindingID,
		in.Next.Expect.TargetGeneration,
		midRevision,
	)
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("handoff update 2 next replacement issuance: %w", err)
	}
	rows2, err := res2.RowsAffected()
	if err != nil {
		return ReplacementTuple{}, fmt.Errorf("handoff update 2 rows affected: %w", err)
	}
	if rows2 != 1 {
		return ReplacementTuple{}, ErrIssuanceConflict
	}

	if err := finish(true); err != nil {
		return ReplacementTuple{}, fmt.Errorf("commit handoff replacement issuance: %w", err)
	}

	return ReplacementTuple{
		RuntimeBindingID: current.RuntimeBindingID,
		SessionID:        current.SessionID,
		EpochID:          current.EpochID,
		SourceGeneration: current.SourceGeneration,
		TargetGeneration: current.TargetGeneration,
		State:            current.State,
		Phase:            in.Next.NewPhase,
		VMID:             current.VMID,
		TargetVMID:       current.TargetVMID,
		TargetWorkspaceVolumeID: func() string {
			if in.Settle.TargetWorkspaceVolumeID != "" {
				return in.Settle.TargetWorkspaceVolumeID
			}
			return current.TargetWorkspaceVolumeID
		}(),
		Revision:         finalRevision,
		ForeignWrite:     false,
		OpID:             nextOpID,
		OpKind:           in.Next.Kind,
		TaskUPID:         "",
		OpTargetVMID:     nextPhaseTargetVMID,
		OpIssuedRevision: finalRevision,
	}, nil
}

// StartReplacedGenerationInput provides parameters to link and complete a replaced generation into STARTING.
type StartReplacedGenerationInput struct {
	BindingExpect     BindingTuple     // state CREATING or UNKNOWN, pending_operation 'create', no issuance, foreign_write false
	ReplacementExpect ReplacementTuple // COMPLETE, no open issuance, foreign_write false, target generation == binding generation, target VMID == binding VMID
	ConfigOpID        string           // op id of the SUCCEEDED 'config' ledger row of the replacement for (binding, target generation, target VMID)
	Now               time.Time
}

// StartReplacedGeneration, in ONE BEGIN IMMEDIATE transaction, re-reads and compares the binding tuple, the replacement
// tuple and the ledger row (table 'session_runtime_replacements', row id = binding id, generation = target generation, kind
// 'config', outcome 'succeeded', vmid = binding VMID, and that no binding-keyed ledger row exists for that generation), then
// UPDATE 1: binding to STARTING with pending_operation 'start' (identity unchanged, revision+1), UPDATE 2: opens the 'start'
// issuance (kind start) as in OpenBindingIssuance. Returns the binding tuple. Any difference: ErrIssuanceConflict, no write.
func (s *Store) StartReplacedGeneration(ctx context.Context, in StartReplacedGenerationInput) (BindingTuple, error) {
	if strings.TrimSpace(in.BindingExpect.ID) == "" || strings.TrimSpace(in.ReplacementExpect.RuntimeBindingID) == "" || strings.TrimSpace(in.ConfigOpID) == "" {
		return BindingTuple{}, fmt.Errorf("%w: binding ID, replacement ID, and config op ID are required", ErrIssuanceInvalid)
	}
	if in.BindingExpect.ID != in.ReplacementExpect.RuntimeBindingID {
		return BindingTuple{}, fmt.Errorf("%w: binding ID and replacement binding ID must match", ErrIssuanceInvalid)
	}
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}

	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return BindingTuple{}, fmt.Errorf("begin start replaced generation: %w", err)
	}
	defer finish(false)

	binding, err := readBindingTupleConn(ctx, conn, in.BindingExpect.ID)
	if err != nil {
		if errors.Is(err, ErrSessionRuntimeBindingNotFound) {
			return BindingTuple{}, ErrIssuanceConflict
		}
		return BindingTuple{}, fmt.Errorf("read binding tuple: %w", err)
	}

	replacement, err := readReplacementTupleConn(ctx, conn, in.ReplacementExpect.RuntimeBindingID, in.ReplacementExpect.TargetGeneration)
	if err != nil {
		if errors.Is(err, ErrSessionRuntimeReplacementNotFound) {
			return BindingTuple{}, ErrIssuanceConflict
		}
		return BindingTuple{}, fmt.Errorf("read replacement tuple: %w", err)
	}

	if binding.ForeignWrite || replacement.ForeignWrite {
		return BindingTuple{}, ErrIssuanceQuarantined
	}

	// Compare binding against in.BindingExpect
	if binding.ID != in.BindingExpect.ID ||
		binding.SessionID != in.BindingExpect.SessionID ||
		binding.EpochID != in.BindingExpect.EpochID ||
		binding.Generation != in.BindingExpect.Generation ||
		binding.VMID != in.BindingExpect.VMID ||
		binding.State != in.BindingExpect.State ||
		binding.PendingOperation != in.BindingExpect.PendingOperation ||
		binding.Revision != in.BindingExpect.Revision ||
		binding.OpID != "" ||
		in.BindingExpect.OpID != "" ||
		in.BindingExpect.ForeignWrite {
		return BindingTuple{}, ErrIssuanceConflict
	}
	if (binding.State != "CREATING" && binding.State != "UNKNOWN") ||
		binding.PendingOperation != "create" ||
		binding.ForeignWrite {
		return BindingTuple{}, ErrIssuanceConflict
	}

	// Compare replacement against in.ReplacementExpect
	if replacement.RuntimeBindingID != in.ReplacementExpect.RuntimeBindingID ||
		replacement.TargetGeneration != in.ReplacementExpect.TargetGeneration ||
		replacement.SourceGeneration != in.ReplacementExpect.SourceGeneration ||
		replacement.SessionID != in.ReplacementExpect.SessionID ||
		replacement.EpochID != in.ReplacementExpect.EpochID ||
		replacement.VMID != in.ReplacementExpect.VMID ||
		replacement.TargetVMID != in.ReplacementExpect.TargetVMID ||
		replacement.State != in.ReplacementExpect.State ||
		replacement.Phase != in.ReplacementExpect.Phase ||
		replacement.Revision != in.ReplacementExpect.Revision ||
		replacement.OpID != "" ||
		in.ReplacementExpect.OpID != "" ||
		in.ReplacementExpect.ForeignWrite {
		return BindingTuple{}, ErrIssuanceConflict
	}
	if replacement.State != "COMPLETE" ||
		replacement.ForeignWrite ||
		replacement.TargetGeneration != binding.Generation ||
		replacement.TargetVMID != binding.VMID {
		return BindingTuple{}, ErrIssuanceConflict
	}

	// Re-read and compare the config settlement ledger row
	var ledgerOpID, ledgerTable, ledgerRowID, ledgerGen, ledgerKind, ledgerOutcome string
	var ledgerVMID int
	err = conn.QueryRowContext(ctx, `SELECT op_id, table_name, row_id, row_generation, kind, vmid, outcome
		FROM session_op_settlements WHERE op_id = ?`, in.ConfigOpID).Scan(
		&ledgerOpID, &ledgerTable, &ledgerRowID, &ledgerGen, &ledgerKind, &ledgerVMID, &ledgerOutcome,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return BindingTuple{}, ErrIssuanceConflict
		}
		return BindingTuple{}, fmt.Errorf("read config settlement ledger: %w", err)
	}

	if ledgerTable != "session_runtime_replacements" ||
		ledgerRowID != binding.ID ||
		ledgerGen != binding.Generation ||
		ledgerKind != "config" ||
		ledgerOutcome != "succeeded" ||
		ledgerVMID != binding.VMID {
		return BindingTuple{}, ErrIssuanceConflict
	}

	// Verify that no binding-keyed ledger row exists for that generation
	var bCount int
	err = conn.QueryRowContext(ctx, `SELECT 1 FROM session_op_settlements
		WHERE table_name = 'session_runtime_bindings' AND row_id = ? AND row_generation = ? LIMIT 1`,
		binding.ID, binding.Generation).Scan(&bCount)
	if err == nil {
		return BindingTuple{}, ErrIssuanceConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return BindingTuple{}, fmt.Errorf("check binding settlement existence: %w", err)
	}

	// UPDATE 1: binding to STARTING with pending_operation 'start' (identity unchanged, revision+1)
	midRevision := binding.Revision + 1
	res1, err := conn.ExecContext(ctx, `UPDATE session_runtime_bindings SET
		state = 'STARTING',
		pending_operation = 'start',
		revision = ?,
		updated_at = ?
		WHERE id = ? AND revision = ? AND pending_op_id IS NULL AND foreign_write = 0
		  AND state IN ('CREATING', 'UNKNOWN') AND pending_operation = 'create'
		  AND generation = ? AND vmid = ?`,
		midRevision,
		formatSessionTime(in.Now),
		binding.ID,
		binding.Revision,
		binding.Generation,
		binding.VMID,
	)
	if err != nil {
		return BindingTuple{}, fmt.Errorf("start replaced generation update 1: %w", err)
	}
	rows1, err := res1.RowsAffected()
	if err != nil {
		return BindingTuple{}, fmt.Errorf("start replaced generation update 1 rows affected: %w", err)
	}
	if rows1 != 1 {
		return BindingTuple{}, ErrIssuanceConflict
	}

	// UPDATE 2: opens the 'start' issuance (kind start) as in OpenBindingIssuance
	startOpID := newOperationID()
	finalRevision := midRevision + 1
	res2, err := conn.ExecContext(ctx, `UPDATE session_runtime_bindings SET
		state = 'STARTING',
		pending_operation = 'start',
		pending_op_id = ?,
		pending_op_kind = 'start',
		pending_op_vmid = ?,
		pending_op_issued_at = ?,
		pending_op_issued_revision = ?,
		pending_task_upid = NULL,
		tail_op_id = NULL,
		revision = ?,
		updated_at = ?
		WHERE id = ? AND revision = ? AND pending_op_id IS NULL AND foreign_write = 0`,
		startOpID,
		binding.VMID,
		formatSessionTime(in.Now),
		finalRevision,
		finalRevision,
		formatSessionTime(in.Now),
		binding.ID,
		midRevision,
	)
	if err != nil {
		return BindingTuple{}, fmt.Errorf("start replaced generation update 2: %w", err)
	}
	rows2, err := res2.RowsAffected()
	if err != nil {
		return BindingTuple{}, fmt.Errorf("start replaced generation update 2 rows affected: %w", err)
	}
	if rows2 != 1 {
		return BindingTuple{}, ErrIssuanceConflict
	}

	if err := finish(true); err != nil {
		return BindingTuple{}, fmt.Errorf("commit start replaced generation: %w", err)
	}

	return BindingTuple{
		ID:               binding.ID,
		SessionID:        binding.SessionID,
		EpochID:          binding.EpochID,
		Generation:       binding.Generation,
		State:            "STARTING",
		PendingOperation: "start",
		VMID:             binding.VMID,
		Revision:         finalRevision,
		ForeignWrite:     false,
		OpID:             startOpID,
		OpKind:           "start",
		TaskUPID:         "",
		OpVMID:           binding.VMID,
		OpIssuedRevision: finalRevision,
		TailOpID:         "",
	}, nil
}
