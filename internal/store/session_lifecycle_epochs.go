package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/sessionadmission"
)

type SessionEpochThreadIntentInput struct {
	Expect LifecycleTuple
	Pin    SessionThreadPin
	At     time.Time
}

type SessionEpochThreadStartOutcome string

const (
	SessionEpochThreadStartAmbiguous     SessionEpochThreadStartOutcome = "ambiguous"
	SessionEpochThreadStartSucceeded     SessionEpochThreadStartOutcome = "succeeded"
	SessionEpochThreadStartDefiniteError SessionEpochThreadStartOutcome = "definite_error"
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

type ObservedSessionThread struct {
	ID  string
	CWD string
	Pin SessionThreadPin
}

// SessionEpochThreadObservationInput carries the result of one completed list
// bound to Expect, which must be captured before the external observation starts.
// Complete is false by default: an absent or partial result authorizes no writes.
type SessionEpochThreadObservationInput struct {
	Complete         bool
	ListError        string
	Expect           LifecycleTuple
	Threads          []ObservedSessionThread
	ExpectedCWD      string
	SenderRevocation sessionadmission.SenderRevocationProof
	Now              time.Time
}

type SessionEpochThreadObservationResult struct {
	Tuple        LifecycleTuple
	Changed      bool
	Stray        bool
	Ambiguous    bool
	Unfenced     bool
	EventID      string
	EventEmitted bool
	Projection   ProjectSessionResult
}

func (s *Store) ReconcileSessionEpochThreadObservation(ctx context.Context, in SessionEpochThreadObservationInput) (result SessionEpochThreadObservationResult, err error) {
	if !in.Complete || in.ListError != "" {
		return result, fmt.Errorf("%w: a successful complete thread observation is required", ErrSessionInvalid)
	}
	if in.Expect.Session.ID == "" || in.ExpectedCWD == "" {
		return result, fmt.Errorf("%w: complete expected tuple and expected CWD are required", ErrSessionInvalid)
	}
	for _, t := range in.Threads {
		if !validProviderThreadID(t.ID) {
			return result, fmt.Errorf("%w: invalid observed thread ID %q", ErrSessionInvalid, t.ID)
		}
	}
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}

	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return result, fmt.Errorf("begin epoch observation reconciliation: %w", err)
	}
	defer func() { _ = finish(false) }()

	current, err := readLifecycleTupleConn(ctx, conn, in.Expect.Session.ID)
	if err != nil {
		return result, err
	}
	if current != in.Expect {
		return result, ErrLifecycleConflict
	}

	// Repeated E4 activation idempotency
	if current.Epoch.State == "ACTIVE" {
		if len(in.Threads) == 1 && in.Threads[0].ID == current.Epoch.ProviderThreadID &&
			!current.Epoch.ProviderThreadIDNull && loginFenceAbsent(current.Epoch) &&
			canActivateThread(current) &&
			threadObservationMatches(current, in.Threads[0], in.ExpectedCWD) {
			if err := finish(true); err != nil {
				return result, fmt.Errorf("commit repeated E4: %w", err)
			}
			return SessionEpochThreadObservationResult{
				Tuple:      current,
				Projection: ProjectSessionResult{State: current.Session.State},
			}, nil
		}
		return result, ErrLifecycleConflict
	}

	// Base guard for observation: epoch must be UNKNOWN, intent set, no login fence, no higher sequence
	if current.Epoch.State != "UNKNOWN" ||
		current.Epoch.ThreadStartIntentAtNull || current.Epoch.ThreadStartIntentAt == "" ||
		!loginFenceAbsent(current.Epoch) || current.Epoch.HigherSequenceExists {
		return result, ErrLifecycleConflict
	}

	// Pre-existing stray check: if thread_start_stray_thread_id is already set,
	// no state write in any case, whatever the list returns (including zero:
	// a stray thread that the list does not show is a list defect or a deletion,
	// never proof of absence); event epoch.thread_stray (deduplicated).
	if !current.Epoch.ThreadStartStrayIDNull && current.Epoch.ThreadStartStrayThreadID != "" {
		eventID := SessionEventID("epoch.thread_stray", current.Session.ID, current.Epoch.ID,
			append(decisionTupleFingerprint(current), current.Epoch.ThreadStartStrayThreadID)...)
		payload, err := json.Marshal(struct {
			StrayThreadID string `json:"stray_thread_id"`
			ObservedCount int    `json:"observed_count"`
		}{
			StrayThreadID: current.Epoch.ThreadStartStrayThreadID,
			ObservedCount: len(in.Threads),
		})
		if err != nil {
			return result, fmt.Errorf("marshal stray event payload: %w", err)
		}
		inserted, err := insertSessionEventTx(ctx, conn, eventID, current.Session.ID, &current.Epoch.ID, "epoch.thread_stray", string(payload), in.Now)
		if err != nil {
			return result, fmt.Errorf("insert stray event: %w", err)
		}
		if err := finish(true); err != nil {
			return result, fmt.Errorf("commit pre-existing stray observation: %w", err)
		}
		return SessionEpochThreadObservationResult{
			Tuple:        current,
			Stray:        true,
			EventID:      eventID,
			EventEmitted: inserted,
		}, nil
	}

	// Count every returned thread; do not filter beforehand.
	switch len(in.Threads) {
	case 0:
		ownedStop, err := s.ownedStopForE5(ctx, conn, current)
		if err != nil {
			return result, err
		}
		// Only genuine process-local Stop provenance can enable E5. Public
		// tuple-only proof construction remains invalid.
		if ownedStop != nil || in.SenderRevocation.Valid() {
			if ownedStop == nil && !canReconcileFencedZeroThread(current, in.SenderRevocation) {
				return result, ErrLifecycleConflict
			}
			res, err := conn.ExecContext(ctx, `UPDATE session_epochs SET
				state = 'STARTING',
				thread_model_provider = NULL,
				thread_model = NULL,
				thread_effort = NULL,
				thread_start_intent_at = NULL,
				thread_start_generation = NULL,
				thread_start_binding_revision = NULL,
				revision = revision + 1
				WHERE session_id = ? AND id = ? AND revision = ? AND state = 'UNKNOWN'
				  AND thread_start_intent_at IS NOT NULL AND provider_thread_id IS NULL
				  AND thread_start_stray_thread_id IS NULL AND login_fence_generation IS NULL`,
				current.Session.ID, current.Epoch.ID, current.Epoch.Revision)
			if err != nil {
				return result, fmt.Errorf("write epoch thread-start fenced clearance: %w", err)
			}
			if err := requireOneLifecycleRow(res); err != nil {
				return result, err
			}
			if err := insertEpochStateChangedTx(ctx, conn, current, "STARTING", in.Now); err != nil {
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
				return result, fmt.Errorf("commit epoch thread-start fenced clearance: %w", err)
			}
			s.forgetOwnedStop(ownedStop)
			return SessionEpochThreadObservationResult{
				Tuple:      projectedTuple,
				Changed:    true,
				Projection: projection,
			}, nil
		}

		// 0 threads without stop fence/revocation proof -> no state write; event epoch.thread_start_unfenced (deduplicated)
		eventID := SessionEventID("epoch.thread_start_unfenced", current.Session.ID, current.Epoch.ID,
			append(decisionTupleFingerprint(current), "zero_threads")...)
		payload, err := json.Marshal(struct {
			Reason        string `json:"reason"`
			ObservedCount int    `json:"observed_count"`
		}{
			Reason:        "awaiting_stop_fence",
			ObservedCount: 0,
		})
		if err != nil {
			return result, fmt.Errorf("marshal unfenced event payload: %w", err)
		}
		inserted, err := insertSessionEventTx(ctx, conn, eventID, current.Session.ID, &current.Epoch.ID, "epoch.thread_start_unfenced", string(payload), in.Now)
		if err != nil {
			return result, fmt.Errorf("insert unfenced event: %w", err)
		}
		if err := finish(true); err != nil {
			return result, fmt.Errorf("commit unfenced observation: %w", err)
		}
		return SessionEpochThreadObservationResult{
			Tuple:        current,
			Unfenced:     true,
			EventID:      eventID,
			EventEmitted: inserted,
		}, nil

	case 1:
		cand := in.Threads[0]
		matches := threadObservationMatches(current, cand, in.ExpectedCWD)
		if matches {
			// Candidate passes CWD and Pin checks -> E4 activation
			if !canActivateThread(current) {
				return result, ErrLifecycleConflict
			}
			res, err := conn.ExecContext(ctx, `UPDATE session_epochs SET provider_thread_id = ?, state = 'ACTIVE', revision = revision + 1
				WHERE session_id = ? AND id = ? AND revision = ? AND state = 'UNKNOWN'
				  AND thread_start_intent_at IS NOT NULL AND provider_thread_id IS NULL
				  AND thread_start_stray_thread_id IS NULL AND login_fence_generation IS NULL`,
				cand.ID, current.Session.ID, current.Epoch.ID, current.Epoch.Revision)
			if err != nil {
				return result, fmt.Errorf("write E4 epoch activation: %w", err)
			}
			if err := requireOneLifecycleRow(res); err != nil {
				return result, err
			}
			if err := insertEpochStateChangedTx(ctx, conn, current, "ACTIVE", in.Now); err != nil {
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
				return result, fmt.Errorf("commit E4 epoch activation: %w", err)
			}
			return SessionEpochThreadObservationResult{
				Tuple:      projectedTuple,
				Changed:    true,
				Projection: projection,
			}, nil
		}

		// Candidate fails CWD or pin check -> treated as stray: E3s-equivalent write
		res, err := conn.ExecContext(ctx, `UPDATE session_epochs SET thread_start_stray_thread_id = ?, revision = revision + 1
			WHERE session_id = ? AND id = ? AND revision = ? AND state = 'UNKNOWN'
			  AND thread_start_intent_at IS NOT NULL AND provider_thread_id IS NULL
			  AND thread_start_stray_thread_id IS NULL AND login_fence_generation IS NULL`,
			cand.ID, current.Session.ID, current.Epoch.ID, current.Epoch.Revision)
		if err != nil {
			return result, fmt.Errorf("write observation stray: %w", err)
		}
		if err := requireOneLifecycleRow(res); err != nil {
			return result, err
		}
		updated, err := readLifecycleTupleConn(ctx, conn, in.Expect.Session.ID)
		if err != nil {
			return result, err
		}
		eventID := SessionEventID("epoch.thread_stray", updated.Session.ID, updated.Epoch.ID,
			append(decisionTupleFingerprint(updated), cand.ID)...)
		payload, err := json.Marshal(struct {
			StrayThreadID string `json:"stray_thread_id"`
			ObservedCount int    `json:"observed_count"`
		}{
			StrayThreadID: cand.ID,
			ObservedCount: 1,
		})
		if err != nil {
			return result, fmt.Errorf("marshal stray event payload: %w", err)
		}
		inserted, err := insertSessionEventTx(ctx, conn, eventID, updated.Session.ID, &updated.Epoch.ID, "epoch.thread_stray", string(payload), in.Now)
		if err != nil {
			return result, fmt.Errorf("insert stray event: %w", err)
		}
		if err := finish(true); err != nil {
			return result, fmt.Errorf("commit observation stray: %w", err)
		}
		return SessionEpochThreadObservationResult{
			Tuple:        updated,
			Changed:      true,
			Stray:        true,
			EventID:      eventID,
			EventEmitted: inserted,
		}, nil

	default:
		// 2 or more threads -> epoch stays UNKNOWN, event epoch.thread_ambiguous (deduplicated)
		sortedIDs := make([]string, len(in.Threads))
		for i, t := range in.Threads {
			sortedIDs[i] = t.ID
		}
		sort.Strings(sortedIDs)
		eventID := SessionEventID("epoch.thread_ambiguous", current.Session.ID, current.Epoch.ID,
			append(decisionTupleFingerprint(current), sortedIDs...)...)
		payload, err := json.Marshal(struct {
			ThreadIDs     []string `json:"thread_ids"`
			ObservedCount int      `json:"observed_count"`
		}{
			ThreadIDs:     sortedIDs,
			ObservedCount: len(sortedIDs),
		})
		if err != nil {
			return result, fmt.Errorf("marshal ambiguous event payload: %w", err)
		}
		inserted, err := insertSessionEventTx(ctx, conn, eventID, current.Session.ID, &current.Epoch.ID, "epoch.thread_ambiguous", string(payload), in.Now)
		if err != nil {
			return result, fmt.Errorf("insert ambiguous event: %w", err)
		}
		if err := finish(true); err != nil {
			return result, fmt.Errorf("commit ambiguous observation: %w", err)
		}
		return SessionEpochThreadObservationResult{
			Tuple:        current,
			Ambiguous:    true,
			EventID:      eventID,
			EventEmitted: inserted,
		}, nil
	}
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
	if in.Expect.Session.ID == "" || (in.Outcome != SessionEpochThreadStartAmbiguous &&
		in.Outcome != SessionEpochThreadStartSucceeded &&
		in.Outcome != SessionEpochThreadStartDefiniteError) {
		return result, fmt.Errorf("%w: expected tuple and explicit thread-start outcome are required", ErrSessionInvalid)
	}
	if in.Outcome == SessionEpochThreadStartSucceeded {
		if !validProviderThreadID(in.ThreadID) || in.ExpectedCWD == "" {
			return result, fmt.Errorf("%w: successful thread-start result requires thread ID and expected CWD", ErrSessionInvalid)
		}
	} else if in.Outcome == SessionEpochThreadStartAmbiguous && (in.ThreadID != "" || in.ReportedCWD != "" || in.Pin != (SessionThreadPin{})) {
		return result, fmt.Errorf("%w: ambiguous result cannot carry successful thread data", ErrSessionInvalid)
	} else if in.Outcome == SessionEpochThreadStartDefiniteError && (in.ThreadID != "" || in.ReportedCWD != "" || in.Pin != (SessionThreadPin{})) {
		return result, fmt.Errorf("%w: definite error result cannot carry thread data", ErrSessionInvalid)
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

	if in.Outcome == SessionEpochThreadStartDefiniteError {
		res, err := conn.ExecContext(ctx, `UPDATE session_epochs SET
			thread_model_provider = NULL,
			thread_model = NULL,
			thread_effort = NULL,
			thread_start_intent_at = NULL,
			thread_start_generation = NULL,
			thread_start_binding_revision = NULL,
			revision = revision + 1
			WHERE session_id = ? AND id = ? AND revision = ? AND state = 'STARTING'
			  AND thread_start_intent_at IS NOT NULL AND provider_thread_id IS NULL
			  AND thread_start_stray_thread_id IS NULL AND login_fence_generation IS NULL`,
			current.Session.ID, current.Epoch.ID, current.Epoch.Revision)
		if err != nil {
			return result, fmt.Errorf("write epoch thread-start definite error: %w", err)
		}
		if err := requireOneLifecycleRow(res); err != nil {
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
			return result, fmt.Errorf("commit epoch thread-start definite error: %w", err)
		}
		return SessionEpochThreadTransitionResult{Tuple: projectedTuple, Changed: true, Projection: projection}, nil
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

func canReconcileFencedZeroThread(tuple LifecycleTuple, proof sessionadmission.SenderRevocationProof) bool {
	return canReconcileFencedZeroThreadTuple(tuple) &&
		proof.Matches(tuple.Session.ID, tuple.Epoch.ID, tuple.Binding.ID, tuple.Binding.StoppedRevision)
}

func canReconcileFencedZeroThreadTuple(tuple LifecycleTuple) bool {
	return tuple.Epoch.State == "UNKNOWN" &&
		!tuple.Epoch.HigherSequenceExists &&
		!tuple.Epoch.ThreadStartIntentAtNull && tuple.Epoch.ThreadStartIntentAt != "" &&
		tuple.Epoch.ProviderThreadIDNull &&
		tuple.Epoch.ThreadStartStrayIDNull &&
		loginFenceAbsent(tuple.Epoch) &&
		tuple.HasBinding &&
		tuple.Binding.State == "READY" &&
		tuple.Binding.PendingOperation == "" &&
		tuple.Binding.PendingOpIDNull &&
		tuple.Binding.PendingTaskUPIDNull &&
		!tupleQuarantined(tuple) &&
		!tuple.HasReplacement &&
		tuple.Binding.Generation == tuple.Epoch.ThreadStartGeneration &&
		!tuple.Epoch.ThreadStartGenerationNull && tuple.Epoch.ThreadStartGeneration != "" &&
		!tuple.Binding.StoppedRevisionNull &&
		!tuple.Epoch.ThreadStartBindingRevNull &&
		tuple.Binding.StoppedRevision > tuple.Epoch.ThreadStartBindingRevision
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

func threadObservationMatches(tuple LifecycleTuple, thread ObservedSessionThread, expectedCWD string) bool {
	return thread.CWD == expectedCWD && expectedCWD != "" &&
		thread.Pin.ModelProvider != "" && thread.Pin.Model != "" && thread.Pin.Effort != "" &&
		!tuple.Epoch.ThreadModelProviderNull && !tuple.Epoch.ThreadModelNull && !tuple.Epoch.ThreadEffortNull &&
		thread.Pin.ModelProvider == tuple.Epoch.ThreadModelProvider &&
		thread.Pin.Model == tuple.Epoch.ThreadModel &&
		thread.Pin.Effort == tuple.Epoch.ThreadEffort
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

type SessionEpochTerminalBindingInput struct {
	Expect LifecycleTuple
	Now    time.Time
}

func (s *Store) ReconcileSessionEpochTerminalBinding(ctx context.Context, in SessionEpochTerminalBindingInput) (result SessionEpochThreadTransitionResult, err error) {
	if in.Expect.Session.ID == "" {
		return result, fmt.Errorf("%w: complete expected tuple is required", ErrSessionInvalid)
	}
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}

	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return result, fmt.Errorf("begin epoch terminal binding reconciliation: %w", err)
	}
	defer func() { _ = finish(false) }()

	current, err := readLifecycleTupleConn(ctx, conn, in.Expect.Session.ID)
	if err != nil {
		return result, err
	}
	if current != in.Expect {
		return result, ErrLifecycleConflict
	}

	// Repeated E6 idempotency: if epoch is already FAILED and binding is terminal, return unchanged
	if current.Epoch.State == "FAILED" {
		if current.HasBinding && (current.Binding.State == "FAILED" || current.Binding.State == "DELETED") &&
			!current.Epoch.HigherSequenceExists {
			if err := finish(true); err != nil {
				return result, fmt.Errorf("commit repeated E6: %w", err)
			}
			return SessionEpochThreadTransitionResult{
				Tuple:      current,
				Projection: ProjectSessionResult{State: current.Session.State},
			}, nil
		}
		return result, ErrLifecycleConflict
	}

	// Base guard for E6:
	// - Epoch must be non-terminal: STARTING, UNKNOWN, ACTIVE
	// - No higher sequence exists: !current.Epoch.HigherSequenceExists
	// - Binding must exist and its state must be FAILED or DELETED
	if !current.HasBinding || (current.Binding.State != "FAILED" && current.Binding.State != "DELETED") ||
		current.Epoch.HigherSequenceExists ||
		(current.Epoch.State != "STARTING" && current.Epoch.State != "UNKNOWN" && current.Epoch.State != "ACTIVE") {
		return result, ErrLifecycleConflict
	}

	res, err := conn.ExecContext(ctx, `UPDATE session_epochs SET
		state = 'FAILED',
		ended_at = ?,
		revision = revision + 1
		WHERE session_id = ? AND id = ? AND revision = ?
		  AND state IN ('STARTING', 'UNKNOWN', 'ACTIVE')`,
		formatSessionTime(in.Now), current.Session.ID, current.Epoch.ID, current.Epoch.Revision)
	if err != nil {
		return result, fmt.Errorf("write epoch terminal binding failure: %w", err)
	}
	if err := requireOneLifecycleRow(res); err != nil {
		return result, err
	}

	if err := insertEpochStateChangedTx(ctx, conn, current, "FAILED", in.Now); err != nil {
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
		return result, fmt.Errorf("commit epoch terminal binding failure: %w", err)
	}

	return SessionEpochThreadTransitionResult{
		Tuple:      projectedTuple,
		Changed:    true,
		Projection: projection,
	}, nil
}

type SessionEpochStartupConversionInput struct {
	Expect LifecycleTuple
	Now    time.Time
}

func (s *Store) ConvertSessionEpochStartupIntent(ctx context.Context, in SessionEpochStartupConversionInput) (result SessionEpochThreadTransitionResult, err error) {
	if in.Expect.Session.ID == "" {
		return result, fmt.Errorf("%w: complete expected tuple is required", ErrSessionInvalid)
	}
	return s.ResolveSessionEpochThreadStart(ctx, SessionEpochThreadStartInput{
		Expect:  in.Expect,
		Outcome: SessionEpochThreadStartAmbiguous,
		Now:     in.Now,
	})
}

func (s *Store) ConvertAllStartupSessionEpochs(ctx context.Context, now time.Time) (results []SessionEpochThreadTransitionResult, err error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT e.session_id
		FROM session_epochs e
		JOIN (
			SELECT session_id, MAX(sequence) AS max_seq
			FROM session_epochs
			GROUP BY session_id
		) tip ON e.session_id = tip.session_id AND e.sequence = tip.max_seq
		WHERE e.state = 'STARTING'
		  AND e.thread_start_intent_at IS NOT NULL
		  AND e.provider_thread_id IS NULL
		  AND e.thread_start_stray_thread_id IS NULL
		  AND e.login_fence_generation IS NULL
		ORDER BY e.session_id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query startup unresolved epochs: %w", err)
	}
	defer rows.Close()

	var sessionIDs []string
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			return nil, fmt.Errorf("scan startup unresolved epoch session_id: %w", err)
		}
		sessionIDs = append(sessionIDs, sid)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate startup unresolved epochs: %w", err)
	}

	for _, sid := range sessionIDs {
		tuple, err := s.ReadLifecycleTuple(ctx, sid)
		if err != nil {
			if errors.Is(err, ErrSessionNotFound) || errors.Is(err, ErrLifecycleNoEpoch) {
				continue
			}
			return nil, err
		}
		res, err := s.ConvertSessionEpochStartupIntent(ctx, SessionEpochStartupConversionInput{
			Expect: tuple,
			Now:    now,
		})
		if err != nil {
			if errors.Is(err, ErrLifecycleConflict) {
				// Concurrently modified or already resolved
				continue
			}
			return nil, fmt.Errorf("convert startup session %q: %w", sid, err)
		}
		results = append(results, res)
	}
	return results, nil
}
