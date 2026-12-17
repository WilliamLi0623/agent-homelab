package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestLifecycle_ProjectSessionState_FullMatrix(t *testing.T) {
	t.Parallel()
	bindingStates := []string{
		"ALLOCATING", "CREATING", "STARTING", "RESUMING", "REPLACING",
		"READY", "STOPPING", "STOPPED", "UNKNOWN", "FAILED", "DELETING", "DELETED",
	}

	epochStates := []string{
		"STARTING", "ACTIVE", "UNKNOWN", "FAILED", "STOPPED",
		"DRAIN_REQUESTED", "DRAINING", "HANDOFF_GENERATING", "HANDOFF_READY",
	}

	type expectation struct {
		state string
		ok    bool
	}

	expectedResult := func(b *string, e string, wsNull bool) expectation {
		if b == nil {
			if e == "STARTING" {
				return expectation{state: "PROVISIONING", ok: true}
			}
			return expectation{state: "", ok: false}
		}

		switch *b {
		case "ALLOCATING", "CREATING", "STARTING", "RESUMING", "REPLACING":
			switch e {
			case "STARTING", "ACTIVE":
				return expectation{state: "PROVISIONING", ok: true}
			case "UNKNOWN":
				return expectation{state: "UNKNOWN", ok: true}
			default:
				return expectation{state: "", ok: false}
			}
		case "READY":
			switch e {
			case "STARTING":
				return expectation{state: "READY", ok: true}
			case "ACTIVE":
				return expectation{state: "ACTIVE", ok: true}
			case "UNKNOWN":
				return expectation{state: "UNKNOWN", ok: true}
			default:
				return expectation{state: "", ok: false}
			}
		case "STOPPING", "STOPPED":
			switch e {
			case "STARTING", "ACTIVE":
				return expectation{state: "STOPPED", ok: true}
			case "UNKNOWN":
				return expectation{state: "UNKNOWN", ok: true}
			default:
				return expectation{state: "", ok: false}
			}
		case "UNKNOWN":
			return expectation{state: "UNKNOWN", ok: true}
		case "FAILED":
			if e == "FAILED" {
				return expectation{state: "ERROR", ok: true}
			}
			return expectation{state: "", ok: false}
		case "DELETING":
			return expectation{state: "DELETING", ok: true}
		case "DELETED":
			if e == "FAILED" {
				if wsNull {
					return expectation{state: "DELETED", ok: true}
				}
				return expectation{state: "ERROR", ok: true}
			}
			return expectation{state: "", ok: false}
		default:
			return expectation{state: "", ok: false}
		}
	}

	for _, e := range epochStates {
		for _, wsNull := range []bool{true, false} {
			exp := expectedResult(nil, e, wsNull)
			gotState, gotOk := ProjectSessionState(nil, e, wsNull)
			if gotOk != exp.ok || gotState != exp.state {
				t.Errorf("ProjectSessionState(nil, %s, wsNull=%v) = (%q, %v); want (%q, %v)",
					e, wsNull, gotState, gotOk, exp.state, exp.ok)
			}
		}
	}

	for _, b := range bindingStates {
		bVal := b
		for _, e := range epochStates {
			for _, wsNull := range []bool{true, false} {
				exp := expectedResult(&bVal, e, wsNull)
				gotState, gotOk := ProjectSessionState(&bVal, e, wsNull)
				if gotOk != exp.ok || gotState != exp.state {
					t.Errorf("ProjectSessionState(%q, %q, wsNull=%v) = (%q, %v); want (%q, %v)",
						b, e, wsNull, gotState, gotOk, exp.state, exp.ok)
				}
			}
		}
	}

	invalidB := "SOME_INVALID_STATE"
	if _, ok := ProjectSessionState(&invalidB, "STARTING", true); ok {
		t.Errorf("expected ok=false for invalid binding state")
	}
	validB := "READY"
	if _, ok := ProjectSessionState(&validB, "SOME_INVALID_EPOCH", true); ok {
		t.Errorf("expected ok=false for invalid epoch state")
	}
}

var vmidSeq int32 = 4000

func nextVMID() int {
	return int(atomic.AddInt32(&vmidSeq, 1))
}

// helper to insert a complete session + epoch + optional binding fixture
func createFixture(t *testing.T, s *Store, sessionID, sessionState string, epochID, epochState string, bindingID, bindingState string) {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	formattedNow := formatSessionTime(now)

	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (
		id, title, state, preferred_backend, created_at, updated_at, revision, foreign_write, workspace_volume_id
	) VALUES (?, 'Title', ?, 'codex-a', ?, ?, 1, 0, NULL)`,
		sessionID, sessionState, formattedNow, formattedNow,
	)
	if err != nil {
		t.Fatalf("insert session: %v", err)
	}

	_, err = s.db.ExecContext(ctx, `INSERT INTO session_epochs (
		id, session_id, sequence, backend, identity_id, state, started_at,
		revision, foreign_write, runtime_binding_id
	) VALUES (?, ?, 1, 'codex-a', 'id-a', ?, ?, 1, 0, NULL)`,
		epochID, sessionID, epochState, formattedNow,
	)
	if err != nil {
		t.Fatalf("insert epoch: %v", err)
	}

	if bindingID != "" {
		vmid := nextVMID()
		_, err = s.db.ExecContext(ctx, `INSERT INTO session_runtime_bindings (
			id, session_id, epoch_id, vmid, generation, state, pending_operation,
			created_at, updated_at, revision, foreign_write
		) VALUES (?, ?, ?, ?, 'gen-1', ?, '', ?, ?, 1, 0)`,
			bindingID, sessionID, epochID, vmid, bindingState, formattedNow, formattedNow,
		)
		if err != nil {
			t.Fatalf("insert binding: %v", err)
		}
		_, err = s.db.ExecContext(ctx, `UPDATE session_epochs SET runtime_binding_id = ? WHERE id = ?`, bindingID, epochID)
		if err != nil {
			t.Fatalf("link epoch: %v", err)
		}
	}
}

func countEvents(t *testing.T, s *Store, sessionID, eventType string) int {
	t.Helper()
	var count int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM session_events WHERE session_id = ? AND event_type = ?`, sessionID, eventType).Scan(&count)
	if err != nil {
		t.Fatalf("countEvents: %v", err)
	}
	return count
}

func TestLifecycle_ProjectSession_L1(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_l1.sqlite"))
	defer s.Close()

	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)

	// L1-a: stale PROVISIONING with binding READY and epoch STARTING -> Session READY, 1 event;
	// second pass writes nothing and inserts nothing (L6-a)
	{
		sessionID := "s-l1a"
		epochID := "e-l1a"
		bindingID := "b-l1a"
		createFixture(t, s, sessionID, "PROVISIONING", epochID, "STARTING", bindingID, "READY")

		tuple, err := s.ReadLifecycleTuple(ctx, sessionID)
		if err != nil {
			t.Fatalf("ReadLifecycleTuple L1-a: %v", err)
		}

		res1, err := s.ProjectSession(ctx, tuple, now)
		if err != nil {
			t.Fatalf("ProjectSession L1-a pass 1: %v", err)
		}
		if !res1.Changed || res1.InvariantViolation || res1.State != "READY" {
			t.Fatalf("unexpected res1: %+v", res1)
		}

		// Verify session in DB
		var sessState string
		var sessRev int64
		err = s.db.QueryRow(`SELECT state, revision FROM sessions WHERE id = ?`, sessionID).Scan(&sessState, &sessRev)
		if err != nil {
			t.Fatalf("query session: %v", err)
		}
		if sessState != "READY" || sessRev != 2 {
			t.Fatalf("session after projection: state=%q rev=%d; want READY, 2", sessState, sessRev)
		}

		if c := countEvents(t, s, sessionID, "session.state_projected"); c != 1 {
			t.Fatalf("expected 1 session.state_projected event, got %d", c)
		}

		// Second pass (L6-a): re-read fresh tuple
		tuple2, err := s.ReadLifecycleTuple(ctx, sessionID)
		if err != nil {
			t.Fatalf("ReadLifecycleTuple L1-a pass 2: %v", err)
		}
		res2, err := s.ProjectSession(ctx, tuple2, now)
		if err != nil {
			t.Fatalf("ProjectSession L1-a pass 2: %v", err)
		}
		if res2.Changed || res2.InvariantViolation || res2.State != "READY" {
			t.Fatalf("unexpected res2: %+v", res2)
		}
		if c := countEvents(t, s, sessionID, "session.state_projected"); c != 1 {
			t.Fatalf("expected event count to remain 1 after second pass, got %d", c)
		}
		err = s.db.QueryRow(`SELECT state, revision FROM sessions WHERE id = ?`, sessionID).Scan(&sessState, &sessRev)
		if err != nil {
			t.Fatalf("query session: %v", err)
		}
		if sessRev != 2 {
			t.Fatalf("expected session revision to remain 2, got %d", sessRev)
		}
	}

	// L1-b: binding CREATING -> state stays PROVISIONING, no write
	{
		sessionID := "s-l1b"
		epochID := "e-l1b"
		bindingID := "b-l1b"
		createFixture(t, s, sessionID, "PROVISIONING", epochID, "STARTING", bindingID, "CREATING")

		tuple, err := s.ReadLifecycleTuple(ctx, sessionID)
		if err != nil {
			t.Fatalf("ReadLifecycleTuple L1-b: %v", err)
		}

		res, err := s.ProjectSession(ctx, tuple, now)
		if err != nil {
			t.Fatalf("ProjectSession L1-b: %v", err)
		}
		if res.Changed || res.InvariantViolation || res.State != "PROVISIONING" {
			t.Fatalf("unexpected res L1-b: %+v", res)
		}
		if c := countEvents(t, s, sessionID, "session.state_projected"); c != 0 {
			t.Fatalf("expected 0 events for L1-b, got %d", c)
		}
		var sessRev int64
		_ = s.db.QueryRow(`SELECT revision FROM sessions WHERE id = ?`, sessionID).Scan(&sessRev)
		if sessRev != 1 {
			t.Fatalf("expected session revision 1, got %d", sessRev)
		}
	}

	// L1-d: no binding row, epoch STARTING -> PROVISIONING (stays), no write
	{
		sessionID := "s-l1d"
		epochID := "e-l1d"
		createFixture(t, s, sessionID, "PROVISIONING", epochID, "STARTING", "", "")

		tuple, err := s.ReadLifecycleTuple(ctx, sessionID)
		if err != nil {
			t.Fatalf("ReadLifecycleTuple L1-d: %v", err)
		}

		res, err := s.ProjectSession(ctx, tuple, now)
		if err != nil {
			t.Fatalf("ProjectSession L1-d: %v", err)
		}
		if res.Changed || res.InvariantViolation || res.State != "PROVISIONING" {
			t.Fatalf("unexpected res L1-d: %+v", res)
		}
		if c := countEvents(t, s, sessionID, "session.state_projected"); c != 0 {
			t.Fatalf("expected 0 events for L1-d, got %d", c)
		}
		var sessRev int64
		_ = s.db.QueryRow(`SELECT revision FROM sessions WHERE id = ?`, sessionID).Scan(&sessRev)
		if sessRev != 1 {
			t.Fatalf("expected session revision 1, got %d", sessRev)
		}
	}
}

func TestLifecycle_ProjectSession_L2c(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_l2c.sqlite"))
	defer s.Close()

	// Same frozen time for every call
	frozenNow := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)

	sessionID := "s-l2c"
	epochID := "e-l2c"
	bindingID := "b-l2c"
	createFixture(t, s, sessionID, "PROVISIONING", epochID, "STARTING", bindingID, "READY")

	var eventIDs []string

	// Step 1: B READY -> Session moves to READY
	t1, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		t.Fatalf("read t1: %v", err)
	}
	r1, err := s.ProjectSession(ctx, t1, frozenNow)
	if err != nil || !r1.Changed || r1.State != "READY" {
		t.Fatalf("step 1 failed: r1=%+v err=%v", r1, err)
	}

	// Capture event 1 ID
	var id1 string
	_ = s.db.QueryRow(`SELECT id FROM session_events WHERE session_id = ? ORDER BY rowid DESC LIMIT 1`, sessionID).Scan(&id1)
	eventIDs = append(eventIDs, id1)

	// Step 2: B moved to STOPPED (revision bumped) -> Session moves to STOPPED
	_, err = s.db.ExecContext(ctx, `UPDATE session_runtime_bindings SET state = 'STOPPED', revision = revision + 1 WHERE id = ?`, bindingID)
	if err != nil {
		t.Fatalf("update binding to STOPPED: %v", err)
	}
	t2, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		t.Fatalf("read t2: %v", err)
	}
	r2, err := s.ProjectSession(ctx, t2, frozenNow)
	if err != nil || !r2.Changed || r2.State != "STOPPED" {
		t.Fatalf("step 2 failed: r2=%+v err=%v", r2, err)
	}
	var id2 string
	_ = s.db.QueryRow(`SELECT id FROM session_events WHERE session_id = ? ORDER BY rowid DESC LIMIT 1`, sessionID).Scan(&id2)
	eventIDs = append(eventIDs, id2)

	// Step 3: B moved to READY (revision bumped) -> Session moves to READY
	_, err = s.db.ExecContext(ctx, `UPDATE session_runtime_bindings SET state = 'READY', revision = revision + 1 WHERE id = ?`, bindingID)
	if err != nil {
		t.Fatalf("update binding to READY: %v", err)
	}
	t3, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		t.Fatalf("read t3: %v", err)
	}
	r3, err := s.ProjectSession(ctx, t3, frozenNow)
	if err != nil || !r3.Changed || r3.State != "READY" {
		t.Fatalf("step 3 failed: r3=%+v err=%v", r3, err)
	}
	var id3 string
	_ = s.db.QueryRow(`SELECT id FROM session_events WHERE session_id = ? ORDER BY rowid DESC LIMIT 1`, sessionID).Scan(&id3)
	eventIDs = append(eventIDs, id3)

	// Step 4: B moved to STOPPED (revision bumped) -> Session moves to STOPPED
	_, err = s.db.ExecContext(ctx, `UPDATE session_runtime_bindings SET state = 'STOPPED', revision = revision + 1 WHERE id = ?`, bindingID)
	if err != nil {
		t.Fatalf("update binding to STOPPED: %v", err)
	}
	t4, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		t.Fatalf("read t4: %v", err)
	}
	r4, err := s.ProjectSession(ctx, t4, frozenNow)
	if err != nil || !r4.Changed || r4.State != "STOPPED" {
		t.Fatalf("step 4 failed: r4=%+v err=%v", r4, err)
	}
	var id4 string
	_ = s.db.QueryRow(`SELECT id FROM session_events WHERE session_id = ? ORDER BY rowid DESC LIMIT 1`, sessionID).Scan(&id4)
	eventIDs = append(eventIDs, id4)

	// Verify four distinct event IDs
	seen := make(map[string]bool)
	for i, id := range eventIDs {
		if seen[id] {
			t.Fatalf("duplicate event ID at step %d: %s", i+1, id)
		}
		seen[id] = true
	}
	if len(eventIDs) != 4 {
		t.Fatalf("expected 4 event IDs, got %d", len(eventIDs))
	}

	// Retry of old CAS with old expect tuple is suppressed (returns ErrLifecycleConflict and inserts nothing)
	eventsBefore := countEvents(t, s, sessionID, "session.state_projected")
	_, errOld := s.ProjectSession(ctx, t1, frozenNow)
	if !errors.Is(errOld, ErrLifecycleConflict) {
		t.Fatalf("expected ErrLifecycleConflict on old tuple retry, got %v", errOld)
	}
	eventsAfter := countEvents(t, s, sessionID, "session.state_projected")
	if eventsBefore != eventsAfter {
		t.Fatalf("expected no new events inserted on conflict, before=%d after=%d", eventsBefore, eventsAfter)
	}
}

func TestLifecycle_ProjectSession_L6e_InvariantViolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_l6e.sqlite"))
	defer s.Close()

	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	sessionID := "s-l6e"
	epochID := "e-l6e"
	bindingID := "b-l6e"

	// B READY with E FAILED -> missing from D30 table -> invariant violation
	createFixture(t, s, sessionID, "READY", epochID, "FAILED", bindingID, "READY")

	tuple1, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		t.Fatalf("read tuple1: %v", err)
	}

	// Pass 1
	res1, err := s.ProjectSession(ctx, tuple1, now)
	if err != nil {
		t.Fatalf("pass 1 error: %v", err)
	}
	if res1.Changed || !res1.InvariantViolation || res1.State != "READY" {
		t.Fatalf("unexpected res1: %+v", res1)
	}

	// Check state in DB unchanged
	var sessState string
	var sessRev int64
	_ = s.db.QueryRow(`SELECT state, revision FROM sessions WHERE id = ?`, sessionID).Scan(&sessState, &sessRev)
	if sessState != "READY" || sessRev != 1 {
		t.Fatalf("expected session state READY rev 1, got %s rev %d", sessState, sessRev)
	}

	if c := countEvents(t, s, sessionID, "session.invariant_violation"); c != 1 {
		t.Fatalf("expected 1 invariant violation event, got %d", c)
	}

	// Pass 2: identical re-run
	tuple2, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		t.Fatalf("read tuple2: %v", err)
	}
	res2, err := s.ProjectSession(ctx, tuple2, now)
	if err != nil {
		t.Fatalf("pass 2 error: %v", err)
	}
	if res2.Changed || !res2.InvariantViolation || res2.State != "READY" {
		t.Fatalf("unexpected res2: %+v", res2)
	}

	// Exactly ONE invariant violation event in total after two passes
	if c := countEvents(t, s, sessionID, "session.invariant_violation"); c != 1 {
		t.Fatalf("expected exactly 1 invariant violation event after two passes, got %d", c)
	}
}

func TestReview5_InvariantEventTracksDecisionTuple(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "review5-invariant-tuple.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	createFixture(t, s, "s-event", "READY", "e-event", "FAILED", "b-event", "READY")
	before, err := s.ReadLifecycleTuple(ctx, "s-event")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProjectSession(ctx, before, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE session_runtime_bindings SET revision=revision+1 WHERE id='b-event'"); err != nil {
		t.Fatal(err)
	}
	after, err := s.ReadLifecycleTuple(ctx, "s-event")
	if err != nil {
		t.Fatal(err)
	}
	if after == before {
		t.Fatal("probe did not change tuple")
	}
	if _, err := s.ProjectSession(ctx, after, now); err != nil {
		t.Fatal(err)
	}
	if n := countEvents(t, s, "s-event", "session.invariant_violation"); n != 2 {
		t.Fatalf("changed binding revision must yield new invariant event, got %d want 2", n)
	}
	if _, err := s.ProjectSession(ctx, after, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := countEvents(t, s, "s-event", "session.invariant_violation"); n != 2 {
		t.Fatalf("unchanged tuple at new time must deduplicate, got %d want 2", n)
	}
}

func TestReview5_QuarantinePermitsOrdinaryProjection(t *testing.T) {
	t.Parallel()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "review5-quarantine.sqlite"))
	defer s.Close()
	ctx := context.Background()
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	createFixture(t, s, "s-quarantine", "PROVISIONING", "e-quarantine", "STARTING", "b-quarantine", "READY")
	if _, err := s.db.Exec("UPDATE sessions SET foreign_write=1, revision=revision+1 WHERE id='s-quarantine'"); err != nil {
		t.Fatal(err)
	}
	tuple, err := s.ReadLifecycleTuple(ctx, "s-quarantine")
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.ProjectSession(ctx, tuple, now)
	if err != nil {
		t.Fatalf("ordinary projection of quarantined tuple: %v", err)
	}
	if !result.Changed || result.State != "READY" {
		t.Fatalf("expected READY projection, got %+v", result)
	}
	var flag int
	if err := s.db.QueryRow("SELECT foreign_write FROM sessions WHERE id='s-quarantine'").Scan(&flag); err != nil || flag != 1 {
		t.Fatalf("quarantine lost: flag=%d err=%v", flag, err)
	}
}

func TestReview5_QuarantinedPendingBindingProjectsUnknown(t *testing.T) {
	t.Parallel()
	for _, quarantinedRow := range []string{"session", "epoch", "binding", "replacement"} {
		t.Run(quarantinedRow, func(t *testing.T) {
			s := openMigrated17Store(t, filepath.Join(t.TempDir(), "review5-quarantine-pending.sqlite"))
			defer s.Close()
			ctx := context.Background()
			now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
			createFixture(t, s, "s-q-pending", "READY", "e-q-pending", "FAILED", "b-q-pending", "READY")
			binding, err := s.ReadBindingTuple(ctx, "b-q-pending")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: binding.ID, Expect: binding, NewState: "CREATING", NewPendingOperation: "create", Kind: "clone", Now: now}); err != nil {
				t.Fatalf("open binding operation: %v", err)
			}
			var stmt string
			switch quarantinedRow {
			case "session":
				stmt = "UPDATE sessions SET foreign_write=1, revision=revision+1 WHERE id='s-q-pending'"
			case "epoch":
				stmt = "UPDATE session_epochs SET foreign_write=1, revision=revision+1 WHERE id='e-q-pending'"
			case "binding":
				stmt = "UPDATE session_runtime_bindings SET foreign_write=1, revision=revision+1 WHERE id='b-q-pending'"
			case "replacement":
				var vmid int
				if err := s.db.QueryRow("SELECT vmid FROM session_runtime_bindings WHERE id='b-q-pending'").Scan(&vmid); err != nil {
					t.Fatal(err)
				}
				if _, err := s.db.ExecContext(ctx, `INSERT INTO session_runtime_replacements (
					runtime_binding_id, session_id, epoch_id, vmid, source_generation, target_generation,
					workspace_volume_id, state, created_at, target_vmid, phase, revision, foreign_write
				) VALUES ('b-q-pending','s-q-pending','e-q-pending',?,'gen-1','gen-2','pool:ws-1','INTENT',?, ?, 'reserved',1,0)`, vmid, formatSessionTime(now), nextVMID()); err != nil {
					t.Fatalf("insert replacement: %v", err)
				}
				stmt = "UPDATE session_runtime_replacements SET foreign_write=1, revision=revision+1 WHERE runtime_binding_id='b-q-pending' AND target_generation='gen-2'"
			}
			if _, err := s.db.ExecContext(ctx, stmt); err != nil {
				t.Fatalf("mark %s quarantined: %v", quarantinedRow, err)
			}
			tuple, err := s.ReadLifecycleTuple(ctx, "s-q-pending")
			if err != nil {
				t.Fatal(err)
			}
			result, err := s.ProjectSession(ctx, tuple, now)
			if err != nil {
				t.Fatalf("project quarantined pending binding: %v", err)
			}
			if !result.Changed || result.State != "UNKNOWN" {
				t.Fatalf("pending quarantined tuple must project UNKNOWN, got %+v", result)
			}
			var flag int
			switch quarantinedRow {
			case "session":
				err = s.db.QueryRow("SELECT foreign_write FROM sessions WHERE id='s-q-pending'").Scan(&flag)
			case "epoch":
				err = s.db.QueryRow("SELECT foreign_write FROM session_epochs WHERE id='e-q-pending'").Scan(&flag)
			case "binding":
				err = s.db.QueryRow("SELECT foreign_write FROM session_runtime_bindings WHERE id='b-q-pending'").Scan(&flag)
			case "replacement":
				err = s.db.QueryRow("SELECT foreign_write FROM session_runtime_replacements WHERE runtime_binding_id='b-q-pending' AND target_generation='gen-2'").Scan(&flag)
			}
			if err != nil || flag != 1 {
				t.Fatalf("%s quarantine lost: flag=%d err=%v", quarantinedRow, flag, err)
			}
		})
	}
}

func TestLifecycle_ProjectSession_L6f_StaleDependency(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	formattedNow := formatSessionTime(now)

	// 7 injections:
	// 1. binding -> STOPPING
	// 2. binding pending_operation set
	// 3. epoch intent set
	// 4. epoch -> UNKNOWN
	// 5. workspace_volume_id set to non-NULL
	// 6. higher-sequence epoch inserted
	// 7. replacement row's revision bumped
	cases := []struct {
		name   string
		inject func(ctx context.Context, t *testing.T, s *Store, sessionID, epochID, bindingID string)
	}{
		{
			name: "binding to STOPPING",
			inject: func(ctx context.Context, t *testing.T, s *Store, sessionID, epochID, bindingID string) {
				_, err := s.db.ExecContext(ctx, `UPDATE session_runtime_bindings SET state = 'STOPPING', revision = revision + 1 WHERE id = ?`, bindingID)
				if err != nil {
					t.Fatalf("inject binding STOPPING: %v", err)
				}
			},
		},
		{
			name: "binding pending_operation set",
			inject: func(ctx context.Context, t *testing.T, s *Store, sessionID, epochID, bindingID string) {
				_, err := s.db.ExecContext(ctx, `UPDATE session_runtime_bindings SET
					pending_operation = 'stop',
					pending_op_id = 'op-stale', pending_op_kind = 'stop', pending_op_vmid = 4001,
					pending_op_issued_at = ?, pending_op_issued_revision = 1,
					revision = revision + 1
					WHERE id = ?`, formattedNow, bindingID)
				if err != nil {
					t.Fatalf("inject binding pending_operation: %v", err)
				}
			},
		},
		{
			name: "epoch intent set",
			inject: func(ctx context.Context, t *testing.T, s *Store, sessionID, epochID, bindingID string) {
				_, err := s.db.ExecContext(ctx, `UPDATE session_epochs SET thread_start_intent_at = ?, revision = revision + 1 WHERE id = ?`, formattedNow, epochID)
				if err != nil {
					t.Fatalf("inject epoch intent: %v", err)
				}
			},
		},
		{
			name: "epoch to UNKNOWN",
			inject: func(ctx context.Context, t *testing.T, s *Store, sessionID, epochID, bindingID string) {
				_, err := s.db.ExecContext(ctx, `UPDATE session_epochs SET state = 'UNKNOWN', revision = revision + 1 WHERE id = ?`, epochID)
				if err != nil {
					t.Fatalf("inject epoch UNKNOWN: %v", err)
				}
			},
		},
		{
			name: "workspace_volume_id set to non-NULL",
			inject: func(ctx context.Context, t *testing.T, s *Store, sessionID, epochID, bindingID string) {
				_, err := s.db.ExecContext(ctx, `UPDATE sessions SET workspace_volume_id = 'pool:ws-1', revision = revision + 1 WHERE id = ?`, sessionID)
				if err != nil {
					t.Fatalf("inject workspace volume: %v", err)
				}
			},
		},
		{
			name: "workspace_volume_id non-NULL to NULL",
			inject: func(ctx context.Context, t *testing.T, s *Store, sessionID, epochID, bindingID string) {
				if _, err := s.db.ExecContext(ctx, `UPDATE sessions SET workspace_volume_id = NULL, revision = revision + 1 WHERE id = ?`, sessionID); err != nil {
					t.Fatalf("clear workspace volume: %v", err)
				}
			},
		},
		{
			name: "higher-sequence epoch inserted",
			inject: func(ctx context.Context, t *testing.T, s *Store, sessionID, epochID, bindingID string) {
				// Mark old epoch ended so unique constraint allows new non-terminal epoch, or insert sequence 2
				// Note: session_epochs_one_nonterminal_per_session is on (session_id) WHERE state NOT IN ('FAILED', 'STOPPED').
				// Mark old epoch STOPPED first:
				_, err := s.db.ExecContext(ctx, `UPDATE session_epochs SET state = 'STOPPED' WHERE id = ?`, epochID)
				if err != nil {
					t.Fatalf("stop old epoch: %v", err)
				}
				_, err = s.db.ExecContext(ctx, `INSERT INTO session_epochs (
					id, session_id, sequence, backend, identity_id, state, started_at, revision, foreign_write
				) VALUES ('e-higher', ?, 2, 'codex-a', 'id-a', 'STARTING', ?, 1, 0)`, sessionID, formattedNow)
				if err != nil {
					t.Fatalf("inject higher sequence epoch: %v", err)
				}
			},
		},
		{
			name: "replacement revision bumped",
			inject: func(ctx context.Context, t *testing.T, s *Store, sessionID, epochID, bindingID string) {
				_, err := s.db.ExecContext(ctx, `UPDATE session_runtime_replacements SET revision = revision + 1 WHERE runtime_binding_id = ? AND target_generation = 'gen-2'`, bindingID)
				if err != nil {
					t.Fatalf("inject replacement bump: %v", err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_l6f.sqlite"))
			defer s.Close()

			sessionID := "s-l6f"
			epochID := "e-l6f"
			bindingID := "b-l6f"
			createFixture(t, s, sessionID, "READY", epochID, "STARTING", bindingID, "READY")
			if tc.name == "workspace_volume_id non-NULL to NULL" {
				if _, err := s.db.ExecContext(ctx, `UPDATE sessions SET workspace_volume_id = 'pool:ws-1', revision = revision + 1 WHERE id = ?`, sessionID); err != nil {
					t.Fatal(err)
				}
			}

			// Also add a replacement row in INTENT for the replacement test case
			var bVMID int
			_ = s.db.QueryRow(`SELECT vmid FROM session_runtime_bindings WHERE id = ?`, bindingID).Scan(&bVMID)
			targetVMID := nextVMID()
			_, err := s.db.ExecContext(ctx, `INSERT INTO session_runtime_replacements (
				runtime_binding_id, session_id, epoch_id, vmid, source_generation, target_generation,
				workspace_volume_id, state, created_at, target_vmid, phase, revision, foreign_write
			) VALUES (?, ?, ?, ?, 'gen-1', 'gen-2', 'pool:ws-1', 'INTENT', ?, ?, 'reserved', 1, 0)`,
				bindingID, sessionID, epochID, bVMID, formattedNow, targetVMID,
			)
			if err != nil {
				t.Fatalf("insert replacement: %v", err)
			}

			// Snapshot tuple
			tuple, err := s.ReadLifecycleTuple(ctx, sessionID)
			if err != nil {
				t.Fatalf("read tuple: %v", err)
			}

			// Capture row revisions and event count before injection
			var sRevPre, eRevPre, bRevPre int64
			_ = s.db.QueryRow(`SELECT revision FROM sessions WHERE id = ?`, sessionID).Scan(&sRevPre)
			_ = s.db.QueryRow(`SELECT revision FROM session_epochs WHERE id = ?`, epochID).Scan(&eRevPre)
			_ = s.db.QueryRow(`SELECT revision FROM session_runtime_bindings WHERE id = ?`, bindingID).Scan(&bRevPre)
			eventsPre := countEvents(t, s, sessionID, "session.state_projected") + countEvents(t, s, sessionID, "session.invariant_violation")

			// Inject change
			tc.inject(ctx, t, s, sessionID, epochID, bindingID)

			// ProjectSession with old snapshot tuple: must return ErrLifecycleConflict
			_, errProj := s.ProjectSession(ctx, tuple, now)
			if !errors.Is(errProj, ErrLifecycleConflict) {
				t.Fatalf("expected ErrLifecycleConflict, got %v", errProj)
			}

			// Zero writes from ProjectSession: event count unchanged
			eventsPost := countEvents(t, s, sessionID, "session.state_projected") + countEvents(t, s, sessionID, "session.invariant_violation")
			if eventsPre != eventsPost {
				t.Fatalf("expected event count unchanged, pre=%d post=%d", eventsPre, eventsPost)
			}
		})
	}
}

func TestLifecycle_ProjectSession_Quarantine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_quar.sqlite"))
	defer s.Close()

	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	sessionID := "s-quar"
	epochID := "e-quar"
	bindingID := "b-quar"

	createFixture(t, s, sessionID, "PROVISIONING", epochID, "STARTING", bindingID, "READY")

	// Set foreign_write = 1 on binding
	_, err := s.db.ExecContext(ctx, `UPDATE session_runtime_bindings SET foreign_write = 1 WHERE id = ?`, bindingID)
	if err != nil {
		t.Fatalf("quarantine binding: %v", err)
	}

	tuple, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		t.Fatalf("read tuple: %v", err)
	}

	result, err := s.ProjectSession(ctx, tuple, now)
	if err != nil || !result.Changed || result.State != "READY" {
		t.Fatalf("ordinary quarantined projection result=%+v err=%v; want READY", result, err)
	}
	var foreignWrite int
	if err := s.db.QueryRow(`SELECT foreign_write FROM session_runtime_bindings WHERE id = ?`, bindingID).Scan(&foreignWrite); err != nil || foreignWrite != 1 {
		t.Fatalf("binding quarantine flag=%d err=%v; want retained 1", foreignWrite, err)
	}

	// Verify one state write and its event
	var sessState string
	_ = s.db.QueryRow(`SELECT state FROM sessions WHERE id = ?`, sessionID).Scan(&sessState)
	if sessState != "READY" {
		t.Fatalf("expected state READY, got %s", sessState)
	}
	if c := countEvents(t, s, sessionID, "session.state_projected"); c != 1 {
		t.Fatalf("expected 1 event, got %d", c)
	}
}

func TestLifecycle_ProjectSession_Concurrency_L6b(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "test_conc.sqlite")
	s1 := openMigrated17Store(t, dbPath)
	defer s1.Close()
	s2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open s2: %v", err)
	}
	defer s2.Close()

	ctx := context.Background()
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)

	// 10 rounds of concurrent projection
	for round := 1; round <= 10; round++ {
		sessionID := fmt.Sprintf("s-conc-%d", round)
		epochID := fmt.Sprintf("e-conc-%d", round)
		bindingID := fmt.Sprintf("b-conc-%d", round)

		createFixture(t, s1, sessionID, "PROVISIONING", epochID, "STARTING", bindingID, "READY")

		ready := make(chan struct{}, 2)
		release := make(chan struct{})

		type raceResult struct {
			res ProjectSessionResult
			err error
		}
		res1Ch := make(chan raceResult, 1)
		res2Ch := make(chan raceResult, 1)

		go func() {
			t1, err := s1.ReadLifecycleTuple(ctx, sessionID)
			if err != nil {
				res1Ch <- raceResult{err: err}
				return
			}
			ready <- struct{}{}
			<-release
			r, err := s1.ProjectSession(ctx, t1, now)
			res1Ch <- raceResult{res: r, err: err}
		}()

		go func() {
			t2, err := s2.ReadLifecycleTuple(ctx, sessionID)
			if err != nil {
				res2Ch <- raceResult{err: err}
				return
			}
			ready <- struct{}{}
			<-release
			r, err := s2.ProjectSession(ctx, t2, now)
			res2Ch <- raceResult{res: r, err: err}
		}()

		// Release only after both snapshots have been read.
		<-ready
		<-ready
		close(release)

		r1 := <-res1Ch
		r2 := <-res2Ch

		// Exactly one winner per transition
		winners := 0
		if r1.err == nil && r1.res.Changed {
			winners++
		}
		if r2.err == nil && r2.res.Changed {
			winners++
		}

		if winners != 1 {
			t.Fatalf("round %d: expected exactly 1 winner with Changed=true, got %d (r1: %+v, %v; r2: %+v, %v)",
				round, winners, r1.res, r1.err, r2.res, r2.err)
		}

		// The loser must see ErrLifecycleConflict (or Changed=false if it read after the winner)
		var loser raceResult
		if r1.err == nil && r1.res.Changed {
			loser = r2
		} else {
			loser = r1
		}
		if loser.err != nil {
			if !errors.Is(loser.err, ErrLifecycleConflict) {
				t.Fatalf("round %d: loser unexpected error = %v, want ErrLifecycleConflict", round, loser.err)
			}
		} else if loser.res.Changed {
			t.Fatalf("round %d: loser reported Changed=true", round)
		}

		// Exactly 1 event per transition
		if c := countEvents(t, s1, sessionID, "session.state_projected"); c != 1 {
			t.Fatalf("round %d: expected exactly 1 event, got %d", round, c)
		}
	}
}

func TestLifecycle_ProjectSession_ConcurrentInvariantObservations_L6b(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "test_concurrent_invariant.sqlite")
	s1 := openMigrated17Store(t, dbPath)
	defer s1.Close()
	s2, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	ctx := context.Background()
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	createFixture(t, s1, "s-concurrent-invariant", "READY", "e-concurrent-invariant", "FAILED", "b-concurrent-invariant", "READY")
	ready := make(chan struct{}, 2)
	release := make(chan struct{})
	type result struct {
		projection ProjectSessionResult
		err        error
	}
	results := make(chan result, 2)
	for _, store := range []*Store{s1, s2} {
		go func(store *Store) {
			tuple, err := store.ReadLifecycleTuple(ctx, "s-concurrent-invariant")
			if err != nil {
				results <- result{err: err}
				return
			}
			ready <- struct{}{}
			<-release
			projection, err := store.ProjectSession(ctx, tuple, now)
			results <- result{projection: projection, err: err}
		}(store)
	}
	<-ready
	<-ready
	close(release) // both decision snapshots were captured before either writer ran
	for i := 0; i < 2; i++ {
		got := <-results
		if got.err != nil {
			t.Fatalf("concurrent invariant projection: %v", got.err)
		}
		if got.projection.Changed || !got.projection.InvariantViolation {
			t.Fatalf("unexpected result: %+v", got.projection)
		}
	}
	if n := countEvents(t, s1, "s-concurrent-invariant", "session.invariant_violation"); n != 1 {
		t.Fatalf("identical concurrent observations must deduplicate to one event, got %d", n)
	}
}

func TestLifecycle_ProjectSession_NeverChangesOtherRevisions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_norevs.sqlite"))
	defer s.Close()

	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	formattedNow := formatSessionTime(now)
	sessionID := "s-norevs"
	epochID := "e-norevs"
	bindingID := "b-norevs"

	createFixture(t, s, sessionID, "PROVISIONING", epochID, "STARTING", bindingID, "READY")

	// Add replacement row
	var bVMID int
	_ = s.db.QueryRow(`SELECT vmid FROM session_runtime_bindings WHERE id = ?`, bindingID).Scan(&bVMID)
	targetVMID := nextVMID()
	_, err := s.db.ExecContext(ctx, `INSERT INTO session_runtime_replacements (
		runtime_binding_id, session_id, epoch_id, vmid, source_generation, target_generation,
		workspace_volume_id, state, created_at, target_vmid, phase, revision, foreign_write
	) VALUES (?, ?, ?, ?, 'gen-1', 'gen-2', 'pool:ws-1', 'INTENT', ?, ?, 'reserved', 1, 0)`,
		bindingID, sessionID, epochID, bVMID, formattedNow, targetVMID,
	)
	if err != nil {
		t.Fatalf("insert replacement: %v", err)
	}

	tuple, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		t.Fatalf("read tuple: %v", err)
	}

	// Capture pre revisions
	var eRevPre, bRevPre, rRevPre int64
	_ = s.db.QueryRow(`SELECT revision FROM session_epochs WHERE id = ?`, epochID).Scan(&eRevPre)
	_ = s.db.QueryRow(`SELECT revision FROM session_runtime_bindings WHERE id = ?`, bindingID).Scan(&bRevPre)
	_ = s.db.QueryRow(`SELECT revision FROM session_runtime_replacements WHERE runtime_binding_id = ? AND target_generation = 'gen-2'`, bindingID).Scan(&rRevPre)

	res, err := s.ProjectSession(ctx, tuple, now)
	if err != nil || !res.Changed {
		t.Fatalf("project session failed: res=%+v err=%v", res, err)
	}

	// Capture post revisions
	var eRevPost, bRevPost, rRevPost int64
	_ = s.db.QueryRow(`SELECT revision FROM session_epochs WHERE id = ?`, epochID).Scan(&eRevPost)
	_ = s.db.QueryRow(`SELECT revision FROM session_runtime_bindings WHERE id = ?`, bindingID).Scan(&bRevPost)
	_ = s.db.QueryRow(`SELECT revision FROM session_runtime_replacements WHERE runtime_binding_id = ? AND target_generation = 'gen-2'`, bindingID).Scan(&rRevPost)

	if eRevPre != eRevPost {
		t.Fatalf("epoch revision changed: pre=%d post=%d", eRevPre, eRevPost)
	}
	if bRevPre != bRevPost {
		t.Fatalf("binding revision changed: pre=%d post=%d", bRevPre, bRevPost)
	}
	if rRevPre != rRevPost {
		t.Fatalf("replacement revision changed: pre=%d post=%d", rRevPre, rRevPost)
	}
}
