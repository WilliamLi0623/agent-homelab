package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

// ProjectSessionState returns the Session state for the (binding, epoch) pair, or ok=false for a pair missing from the D30 table
// (an invariant violation). binding==nil means "no binding row". workspaceVolumeNull is S.workspace_volume_id IS NULL.
func ProjectSessionState(binding *string /* B.state or nil */, epochState string, workspaceVolumeNull bool) (state string, ok bool) {
	if !validSessionEpochState(epochState) {
		return "", false
	}

	if binding == nil {
		if epochState == "STARTING" {
			return "PROVISIONING", true
		}
		return "", false
	}

	switch *binding {
	case "ALLOCATING", "CREATING", "STARTING", "RESUMING", "REPLACING":
		switch epochState {
		case "STARTING", "ACTIVE":
			return "PROVISIONING", true
		case "UNKNOWN":
			return "UNKNOWN", true
		default:
			return "", false
		}
	case "READY":
		switch epochState {
		case "STARTING":
			return "READY", true
		case "ACTIVE":
			return "ACTIVE", true
		case "UNKNOWN":
			return "UNKNOWN", true
		default:
			return "", false
		}
	case "STOPPING", "STOPPED":
		switch epochState {
		case "STARTING", "ACTIVE":
			return "STOPPED", true
		case "UNKNOWN":
			return "UNKNOWN", true
		default:
			return "", false
		}
	case "UNKNOWN":
		return "UNKNOWN", true
	case "FAILED":
		if epochState == "FAILED" {
			return "ERROR", true
		}
		return "", false
	case "DELETING":
		return "DELETING", true
	case "DELETED":
		if epochState == "FAILED" {
			if workspaceVolumeNull {
				return "DELETED", true
			}
			return "ERROR", true
		}
		return "", false
	default:
		return "", false
	}
}

func decisionTupleFingerprint(tuple LifecycleTuple) []string {
	// Keep this order stable: SessionEventID length-prefixes every element, and
	// observation recurrence is defined by the entire decision tuple, not time.
	return []string{
		tuple.Session.ID,
		tuple.Session.State,
		strconv.FormatInt(tuple.Session.Revision, 10),
		strconv.FormatBool(tuple.Session.WorkspaceVolumeNull),
		strconv.FormatBool(tuple.Session.ForeignWrite),
		tuple.Epoch.ID,
		strconv.Itoa(tuple.Epoch.Sequence),
		tuple.Epoch.State,
		strconv.FormatInt(tuple.Epoch.Revision, 10),
		tuple.Epoch.ProviderThreadID,
		strconv.FormatBool(tuple.Epoch.ProviderThreadIDNull),
		tuple.Epoch.ThreadModelProvider,
		strconv.FormatBool(tuple.Epoch.ThreadModelProviderNull),
		tuple.Epoch.ThreadModel,
		strconv.FormatBool(tuple.Epoch.ThreadModelNull),
		tuple.Epoch.ThreadEffort,
		strconv.FormatBool(tuple.Epoch.ThreadEffortNull),
		tuple.Epoch.ThreadStartIntentAt,
		strconv.FormatBool(tuple.Epoch.ThreadStartIntentAtNull),
		tuple.Epoch.ThreadStartGeneration,
		strconv.FormatBool(tuple.Epoch.ThreadStartGenerationNull),
		strconv.FormatInt(tuple.Epoch.ThreadStartBindingRevision, 10),
		strconv.FormatBool(tuple.Epoch.ThreadStartBindingRevNull),
		tuple.Epoch.ThreadStartStrayThreadID,
		strconv.FormatBool(tuple.Epoch.ThreadStartStrayIDNull),
		tuple.Epoch.LoginFenceGeneration,
		strconv.FormatBool(tuple.Epoch.LoginFenceGenerationNull),
		strconv.Itoa(tuple.Epoch.LoginFenceVMID),
		strconv.FormatBool(tuple.Epoch.LoginFenceVMIDNull),
		strconv.FormatInt(tuple.Epoch.LoginFenceBindingRevision, 10),
		strconv.FormatBool(tuple.Epoch.LoginFenceBindingRevNull),
		strconv.FormatBool(tuple.Epoch.ForeignWrite),
		strconv.FormatBool(tuple.Epoch.HigherSequenceExists),
		strconv.FormatBool(tuple.HasBinding),
		tuple.Binding.ID,
		tuple.Binding.Generation,
		strconv.Itoa(tuple.Binding.VMID),
		tuple.Binding.State,
		strconv.FormatInt(tuple.Binding.Revision, 10),
		tuple.Binding.PendingOperation,
		tuple.Binding.PendingOpID,
		strconv.FormatBool(tuple.Binding.PendingOpIDNull),
		tuple.Binding.PendingTaskUPID,
		strconv.FormatBool(tuple.Binding.PendingTaskUPIDNull),
		strconv.FormatBool(tuple.Binding.ForeignWrite),
		strconv.FormatInt(tuple.Binding.StoppedRevision, 10),
		strconv.FormatBool(tuple.Binding.StoppedRevisionNull),
		strconv.FormatBool(tuple.HasReplacement),
		tuple.Replacement.RuntimeBindingID,
		tuple.Replacement.TargetGeneration,
		tuple.Replacement.State,
		strconv.FormatInt(tuple.Replacement.Revision, 10),
		tuple.Replacement.Phase,
		tuple.Replacement.PhaseOpID,
		strconv.FormatBool(tuple.Replacement.PhaseOpIDNull),
		strconv.Itoa(tuple.Replacement.TargetVMID),
		strconv.FormatBool(tuple.Replacement.TargetVMIDNull),
		tuple.Replacement.PhaseTaskUPID,
		strconv.FormatBool(tuple.Replacement.PhaseTaskUPIDNull),
		strconv.FormatBool(tuple.Replacement.ForeignWrite),
	}
}

func invariantEventFingerprint(tuple LifecycleTuple, bindingState, epochState string) []string {
	return append(decisionTupleFingerprint(tuple), bindingState, epochState)
}

// ProjectSessionResult is the outcome of a ProjectSession CAS operation.
type ProjectSessionResult struct {
	Changed            bool
	InvariantViolation bool
	State              string
}

// ProjectSession executes one session projection CAS in a single BEGIN IMMEDIATE transaction.
// It re-reads the decision tuple, validates match against expect, preserves quarantine,
// computes the projection, updates sessions and writes deduplicated session_events.
func (s *Store) ProjectSession(ctx context.Context, expect LifecycleTuple, now time.Time) (ProjectSessionResult, error) {
	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return ProjectSessionResult{}, err
	}
	defer func() {
		_ = finish(false)
	}()

	current, err := readLifecycleTupleConn(ctx, conn, expect.Session.ID)
	if err != nil {
		return ProjectSessionResult{}, err
	}

	if current != expect {
		return ProjectSessionResult{}, ErrLifecycleConflict
	}

	result, err := projectSessionTx(ctx, conn, current, now)
	if err != nil {
		return ProjectSessionResult{}, err
	}
	if err := finish(true); err != nil {
		return ProjectSessionResult{}, fmt.Errorf("commit project session: %w", err)
	}
	return result, nil
}

// projectSessionTx applies one projection on the caller's connection and transaction.
// It neither begins nor commits; epoch transitions use it to keep epoch, Session,
// and event writes atomic.
func projectSessionTx(ctx context.Context, conn *sql.Conn, current LifecycleTuple, now time.Time) (ProjectSessionResult, error) {
	quarantined := current.Session.ForeignWrite || current.Epoch.ForeignWrite ||
		(current.HasBinding && current.Binding.ForeignWrite) ||
		(current.HasReplacement && current.Replacement.ForeignWrite)

	var bindingState *string
	if current.HasBinding {
		bs := current.Binding.State
		bindingState = &bs
	}
	projectedState, ok := ProjectSessionState(bindingState, current.Epoch.State, current.Session.WorkspaceVolumeNull)
	if quarantined && current.HasBinding && current.Binding.PendingOperation != "" {
		projectedState, ok = "UNKNOWN", true
	}

	if !ok {
		bStateStr := ""
		if bindingState != nil {
			bStateStr = *bindingState
		}
		eventID := SessionEventID("session.invariant_violation", current.Session.ID, current.Epoch.ID, invariantEventFingerprint(current, bStateStr, current.Epoch.State)...)
		payloadJSON, err := json.Marshal(struct {
			PriorState    string `json:"prior_state"`
			PriorRevision int64  `json:"prior_revision"`
			BindingState  string `json:"binding_state"`
			EpochState    string `json:"epoch_state"`
		}{
			PriorState:    current.Session.State,
			PriorRevision: current.Session.Revision,
			BindingState:  bStateStr,
			EpochState:    current.Epoch.State,
		})
		if err != nil {
			return ProjectSessionResult{}, fmt.Errorf("marshal invariant violation payload: %w", err)
		}
		if _, err := insertSessionEventTx(ctx, conn, eventID, current.Session.ID, &current.Epoch.ID, "session.invariant_violation", string(payloadJSON), now); err != nil {
			return ProjectSessionResult{}, fmt.Errorf("insert invariant violation event: %w", err)
		}
		return ProjectSessionResult{InvariantViolation: true, State: current.Session.State}, nil
	}

	if projectedState == current.Session.State {
		return ProjectSessionResult{State: current.Session.State}, nil
	}
	if !validSessionState(projectedState) {
		return ProjectSessionResult{}, fmt.Errorf("invalid projected state: %q", projectedState)
	}
	res, err := conn.ExecContext(ctx,
		`UPDATE sessions SET state = ?, updated_at = ?, revision = revision + 1 WHERE id = ? AND revision = ?`,
		projectedState, formatSessionTime(now), current.Session.ID, current.Session.Revision,
	)
	if err != nil {
		return ProjectSessionResult{}, fmt.Errorf("update session state: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return ProjectSessionResult{}, fmt.Errorf("rows affected: %w", err)
	}
	if rows != 1 {
		return ProjectSessionResult{}, ErrLifecycleConflict
	}
	eventID := SessionEventID(
		"session.state_projected", current.Session.ID, current.Epoch.ID, current.Session.ID,
		strconv.FormatInt(current.Session.Revision, 10), current.Session.State, projectedState,
	)
	payloadJSON, err := json.Marshal(struct {
		PriorState    string `json:"prior_state"`
		NewState      string `json:"new_state"`
		PriorRevision int64  `json:"prior_revision"`
	}{current.Session.State, projectedState, current.Session.Revision})
	if err != nil {
		return ProjectSessionResult{}, fmt.Errorf("marshal state projected payload: %w", err)
	}
	if _, err := insertSessionEventTx(ctx, conn, eventID, current.Session.ID, &current.Epoch.ID, "session.state_projected", string(payloadJSON), now); err != nil {
		return ProjectSessionResult{}, fmt.Errorf("insert state projected event: %w", err)
	}
	return ProjectSessionResult{Changed: true, State: projectedState}, nil
}
