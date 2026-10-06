package store

import (
	"context"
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

// ProjectSessionResult is the outcome of a ProjectSession CAS operation.
type ProjectSessionResult struct {
	Changed            bool
	InvariantViolation bool
	State              string
}

// ProjectSession executes one session projection CAS in a single BEGIN IMMEDIATE transaction.
// It re-reads the decision tuple, validates match against expect, checks quarantine,
// computes ProjectSessionState, updates sessions and writes deduplicated session_events.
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

	if current.Session.ForeignWrite || current.Epoch.ForeignWrite ||
		(current.HasBinding && current.Binding.ForeignWrite) ||
		(current.HasReplacement && current.Replacement.ForeignWrite) {
		return ProjectSessionResult{}, ErrIssuanceQuarantined
	}

	var bindingState *string
	if current.HasBinding {
		bs := current.Binding.State
		bindingState = &bs
	}
	projectedState, ok := ProjectSessionState(bindingState, current.Epoch.State, current.Session.WorkspaceVolumeNull)

	if !ok {
		bStateStr := ""
		if bindingState != nil {
			bStateStr = *bindingState
		}
		eventID := SessionEventID(
			"session.invariant_violation",
			current.Session.ID,
			current.Epoch.ID,
			bStateStr,
			current.Epoch.State,
			strconv.FormatInt(current.Session.Revision, 10),
		)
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
		if err := finish(true); err != nil {
			return ProjectSessionResult{}, fmt.Errorf("commit invariant violation: %w", err)
		}
		return ProjectSessionResult{
			Changed:            false,
			InvariantViolation: true,
			State:              current.Session.State,
		}, nil
	}

	if projectedState == current.Session.State {
		if err := finish(true); err != nil {
			return ProjectSessionResult{}, fmt.Errorf("commit: %w", err)
		}
		return ProjectSessionResult{
			Changed:            false,
			InvariantViolation: false,
			State:              current.Session.State,
		}, nil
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
		"session.state_projected",
		current.Session.ID,
		current.Epoch.ID,
		current.Session.ID,
		strconv.FormatInt(current.Session.Revision, 10),
		current.Session.State,
		projectedState,
	)
	payloadJSON, err := json.Marshal(struct {
		PriorState    string `json:"prior_state"`
		NewState      string `json:"new_state"`
		PriorRevision int64  `json:"prior_revision"`
	}{
		PriorState:    current.Session.State,
		NewState:      projectedState,
		PriorRevision: current.Session.Revision,
	})
	if err != nil {
		return ProjectSessionResult{}, fmt.Errorf("marshal state projected payload: %w", err)
	}
	if _, err := insertSessionEventTx(ctx, conn, eventID, current.Session.ID, &current.Epoch.ID, "session.state_projected", string(payloadJSON), now); err != nil {
		return ProjectSessionResult{}, fmt.Errorf("insert state projected event: %w", err)
	}
	if err := finish(true); err != nil {
		return ProjectSessionResult{}, fmt.Errorf("commit project session: %w", err)
	}
	return ProjectSessionResult{
		Changed:            true,
		InvariantViolation: false,
		State:              projectedState,
	}, nil
}
