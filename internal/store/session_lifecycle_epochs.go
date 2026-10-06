package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type SessionEpochThreadIntentInput struct {
	Expect LifecycleTuple
	Pin    SessionThreadPin
	At     time.Time
}

type SessionEpochThreadStartOutcome string

const (
	SessionEpochThreadStartAmbiguous SessionEpochThreadStartOutcome = "ambiguous"
	SessionEpochThreadStartSucceeded SessionEpochThreadStartOutcome = "succeeded"
)

type SessionEpochThreadStartInput struct {
	Expect      LifecycleTuple
	Outcome     SessionEpochThreadStartOutcome
	ThreadID    string
	ExpectedCWD string
	ReportedCWD string
	Pin         SessionThreadPin
	Now         time.Time
}

type SessionEpochThreadTransitionResult struct {
	Tuple      LifecycleTuple
	Changed    bool
	Stray      bool
	Projection ProjectSessionResult
}

func (s *Store) RecordLifecycleEpochThreadIntent(ctx context.Context, in SessionEpochThreadIntentInput) (result SessionEpochThreadTransitionResult, err error) {
	if in.Expect.Session.ID == "" || !in.Pin.valid() || in.At.IsZero() {
		return result, fmt.Errorf("%w: complete expected tuple, valid pin and intent time are required", ErrSessionInvalid)
	}
	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return result, fmt.Errorf("begin E1 thread intent: %w", err)
	}
	defer func() { _ = finish(false) }()

	current, err := readLifecycleTupleConn(ctx, conn, in.Expect.Session.ID)
	if err != nil {
		return result, err
	}
	if current != in.Expect || !canRecordThreadIntent(current) {
		return result, ErrLifecycleConflict
	}
	res, err := conn.ExecContext(ctx, `UPDATE session_epochs SET
		thread_model_provider = ?, thread_model = ?, thread_effort = ?,
		thread_start_intent_at = ?, thread_start_generation = ?, thread_start_binding_revision = ?,
		revision = revision + 1
		WHERE session_id = ? AND id = ? AND revision = ? AND state = 'STARTING'
		  AND thread_start_intent_at IS NULL AND provider_thread_id IS NULL
		  AND thread_start_stray_thread_id IS NULL AND login_fence_generation IS NULL`,
		in.Pin.ModelProvider, in.Pin.Model, in.Pin.Effort, formatSessionTime(in.At),
		current.Binding.Generation, current.Binding.Revision,
		current.Session.ID, current.Epoch.ID, current.Epoch.Revision,
	)
	if err != nil {
		return result, fmt.Errorf("write E1 thread intent: %w", err)
	}
	if err := requireOneLifecycleRow(res); err != nil {
		return result, err
	}
	updated, err := readLifecycleTupleConn(ctx, conn, in.Expect.Session.ID)
	if err != nil {
		return result, err
	}
	if err := finish(true); err != nil {
		return result, fmt.Errorf("commit E1 thread intent: %w", err)
	}
	return SessionEpochThreadTransitionResult{Tuple: updated, Changed: true}, nil
}

func (s *Store) ResolveSessionEpochThreadStart(ctx context.Context, in SessionEpochThreadStartInput) (result SessionEpochThreadTransitionResult, err error) {
	if in.Expect.Session.ID == "" || (in.Outcome != SessionEpochThreadStartAmbiguous && in.Outcome != SessionEpochThreadStartSucceeded) {
		return result, fmt.Errorf("%w: expected tuple and explicit thread-start outcome are required", ErrSessionInvalid)
	}
	if in.Outcome == SessionEpochThreadStartSucceeded {
		if !validProviderThreadID(in.ThreadID) || in.ExpectedCWD == "" {
			return result, fmt.Errorf("%w: successful thread-start result requires thread ID and expected CWD", ErrSessionInvalid)
		}
	} else if in.ThreadID != "" || in.ReportedCWD != "" || in.Pin != (SessionThreadPin{}) {
		return result, fmt.Errorf("%w: ambiguous result cannot carry successful thread data", ErrSessionInvalid)
	}
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}
	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return result, fmt.Errorf("begin thread-start resolution: %w", err)
	}
	defer func() { _ = finish(false) }()

	current, err := readLifecycleTupleConn(ctx, conn, in.Expect.Session.ID)
	if err != nil {
		return result, err
	}
	if current != in.Expect {
		return result, ErrLifecycleConflict
	}

	if in.Outcome == SessionEpochThreadStartAmbiguous && isRepeatedAmbiguous(current) {
		if err := finish(true); err != nil {
			return result, fmt.Errorf("commit repeated E3: %w", err)
		}
		return SessionEpochThreadTransitionResult{Tuple: current}, nil
	}
	if in.Outcome == SessionEpochThreadStartSucceeded && isRepeatedStray(current, in.ThreadID) {
		if err := finish(true); err != nil {
			return result, fmt.Errorf("commit repeated E3s: %w", err)
		}
		return SessionEpochThreadTransitionResult{Tuple: current, Stray: true}, nil
	}
	if in.Outcome == SessionEpochThreadStartSucceeded && isRepeatedActivation(current, in) {
		if err := finish(true); err != nil {
			return result, fmt.Errorf("commit repeated E2: %w", err)
		}
		return SessionEpochThreadTransitionResult{Tuple: current, Projection: ProjectSessionResult{State: current.Session.State}}, nil
	}
	if !canResolveThreadStart(current) {
		return result, ErrLifecycleConflict
	}

	newState := "UNKNOWN"
	setStray := in.Outcome == SessionEpochThreadStartSucceeded && !threadResponseMatches(current, in)
	if in.Outcome == SessionEpochThreadStartSucceeded && !setStray {
		if !canActivateThread(current) {
			return result, ErrLifecycleConflict
		}
		newState = "ACTIVE"
	}
	var res sql.Result
	if newState == "ACTIVE" {
		res, err = conn.ExecContext(ctx, `UPDATE session_epochs SET provider_thread_id = ?, state = 'ACTIVE', revision = revision + 1
			WHERE session_id = ? AND id = ? AND revision = ? AND state = 'STARTING'
			  AND thread_start_intent_at IS NOT NULL AND provider_thread_id IS NULL
			  AND thread_start_stray_thread_id IS NULL AND login_fence_generation IS NULL`,
			in.ThreadID, current.Session.ID, current.Epoch.ID, current.Epoch.Revision)
	} else if setStray {
		res, err = conn.ExecContext(ctx, `UPDATE session_epochs SET thread_start_stray_thread_id = ?, state = 'UNKNOWN', revision = revision + 1
			WHERE session_id = ? AND id = ? AND revision = ? AND state = 'STARTING'
			  AND thread_start_intent_at IS NOT NULL AND provider_thread_id IS NULL
			  AND thread_start_stray_thread_id IS NULL AND login_fence_generation IS NULL`,
			in.ThreadID, current.Session.ID, current.Epoch.ID, current.Epoch.Revision)
	} else {
		res, err = conn.ExecContext(ctx, `UPDATE session_epochs SET state = 'UNKNOWN', revision = revision + 1
			WHERE session_id = ? AND id = ? AND revision = ? AND state = 'STARTING'
			  AND thread_start_intent_at IS NOT NULL AND provider_thread_id IS NULL
			  AND thread_start_stray_thread_id IS NULL AND login_fence_generation IS NULL`,
			current.Session.ID, current.Epoch.ID, current.Epoch.Revision)
	}
	if err != nil {
		return result, fmt.Errorf("write epoch thread-start resolution: %w", err)
	}
	if err := requireOneLifecycleRow(res); err != nil {
		return result, err
	}
	if err := insertEpochStateChangedTx(ctx, conn, current, newState, in.Now); err != nil {
		return result, err
	}
	updated, err := readLifecycleTupleConn(ctx, conn, in.Expect.Session.ID)
	if err != nil {
		return result, err
	}
	projection, err := projectSessionTx(ctx, conn, updated, in.Now)
	if err != nil {
		return result, err
	}
	projectedTuple, err := readLifecycleTupleConn(ctx, conn, in.Expect.Session.ID)
	if err != nil {
		return result, err
	}
	if err := finish(true); err != nil {
		return result, fmt.Errorf("commit epoch thread-start resolution: %w", err)
	}
	return SessionEpochThreadTransitionResult{Tuple: projectedTuple, Changed: true, Stray: setStray, Projection: projection}, nil
}

func canRecordThreadIntent(tuple LifecycleTuple) bool {
	return tuple.Epoch.State == "STARTING" && !tuple.Epoch.HigherSequenceExists && tuple.HasBinding &&
		tuple.Binding.State == "READY" && tuple.Binding.PendingOperation == "" &&
		tuple.Binding.PendingOpIDNull && tuple.Binding.PendingTaskUPIDNull &&
		tuple.Epoch.ThreadStartIntentAtNull && tuple.Epoch.ProviderThreadIDNull && tuple.Epoch.ThreadStartStrayIDNull &&
		tuple.Epoch.ThreadStartGenerationNull && tuple.Epoch.ThreadStartBindingRevNull &&
		tuple.Epoch.ThreadModelProviderNull && tuple.Epoch.ThreadModelNull && tuple.Epoch.ThreadEffortNull &&
		loginFenceAbsent(tuple.Epoch) && !tuple.HasReplacement && !tupleQuarantined(tuple)
}

func canResolveThreadStart(tuple LifecycleTuple) bool {
	return tuple.Epoch.State == "STARTING" && !tuple.Epoch.ThreadStartIntentAtNull && tuple.Epoch.ThreadStartIntentAt != "" &&
		tuple.Epoch.ProviderThreadIDNull && tuple.Epoch.ThreadStartStrayIDNull && loginFenceAbsent(tuple.Epoch)
}

func canActivateThread(tuple LifecycleTuple) bool {
	return tuple.HasBinding && tuple.Binding.State == "READY" && tuple.Binding.PendingOperation == "" &&
		tuple.Binding.PendingOpIDNull && tuple.Binding.PendingTaskUPIDNull && !tuple.HasReplacement &&
		!tupleQuarantined(tuple) && tuple.Binding.Generation == tuple.Epoch.ThreadStartGeneration &&
		!tuple.Epoch.ThreadStartGenerationNull && tuple.Epoch.ThreadStartGeneration != "" &&
		!tuple.Epoch.ThreadStartBindingRevNull
}

func tupleQuarantined(tuple LifecycleTuple) bool {
	return tuple.Session.ForeignWrite || tuple.Epoch.ForeignWrite ||
		(tuple.HasBinding && tuple.Binding.ForeignWrite) ||
		(tuple.HasReplacement && tuple.Replacement.ForeignWrite)
}

func loginFenceAbsent(epoch LifecycleEpoch) bool {
	return epoch.LoginFenceGenerationNull && epoch.LoginFenceVMIDNull && epoch.LoginFenceBindingRevNull
}

func threadResponseMatches(tuple LifecycleTuple, in SessionEpochThreadStartInput) bool {
	return in.ReportedCWD == in.ExpectedCWD && in.Pin.ModelProvider != "" && in.Pin.Model != "" && in.Pin.Effort != "" &&
		!tuple.Epoch.ThreadModelProviderNull && !tuple.Epoch.ThreadModelNull && !tuple.Epoch.ThreadEffortNull &&
		in.Pin.ModelProvider == tuple.Epoch.ThreadModelProvider && in.Pin.Model == tuple.Epoch.ThreadModel && in.Pin.Effort == tuple.Epoch.ThreadEffort
}

func isRepeatedAmbiguous(tuple LifecycleTuple) bool {
	return tuple.Epoch.State == "UNKNOWN" && !tuple.Epoch.ThreadStartIntentAtNull && tuple.Epoch.ThreadStartIntentAt != "" &&
		tuple.Epoch.ProviderThreadIDNull && tuple.Epoch.ThreadStartStrayIDNull && loginFenceAbsent(tuple.Epoch)
}

func isRepeatedStray(tuple LifecycleTuple, threadID string) bool {
	return tuple.Epoch.State == "UNKNOWN" && !tuple.Epoch.ThreadStartStrayIDNull && tuple.Epoch.ThreadStartStrayThreadID == threadID && loginFenceAbsent(tuple.Epoch)
}

func isRepeatedActivation(tuple LifecycleTuple, in SessionEpochThreadStartInput) bool {
	return tuple.Epoch.State == "ACTIVE" && !tuple.Epoch.ProviderThreadIDNull && tuple.Epoch.ProviderThreadID == in.ThreadID &&
		loginFenceAbsent(tuple.Epoch) && canActivateThread(tuple) && threadResponseMatches(tuple, in)
}

func validProviderThreadID(id string) bool {
	return id != "" && len(id) <= 256 && strings.TrimSpace(id) == id && !strings.ContainsAny(id, "\x00\r\n")
}

func requireOneLifecycleRow(result sql.Result) error {
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read lifecycle affected rows: %w", err)
	}
	if rows != 1 {
		return ErrLifecycleConflict
	}
	return nil
}

func insertEpochStateChangedTx(ctx context.Context, conn *sql.Conn, prior LifecycleTuple, nextState string, now time.Time) error {
	eventID := SessionEventID("epoch.state_changed", prior.Session.ID, prior.Epoch.ID,
		prior.Epoch.ID, strconv.FormatInt(prior.Epoch.Revision, 10), prior.Epoch.State, nextState)
	payload, err := json.Marshal(struct {
		PriorState    string `json:"prior_state"`
		NewState      string `json:"new_state"`
		PriorRevision int64  `json:"prior_revision"`
	}{prior.Epoch.State, nextState, prior.Epoch.Revision})
	if err != nil {
		return fmt.Errorf("marshal epoch state event: %w", err)
	}
	if _, err := insertSessionEventTx(ctx, conn, eventID, prior.Session.ID, &prior.Epoch.ID, "epoch.state_changed", string(payload), now); err != nil {
		return fmt.Errorf("insert epoch state event: %w", err)
	}
	return nil
}
