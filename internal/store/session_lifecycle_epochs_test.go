package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/sessionadmission"
)

type testEventRow struct {
	ID        string
	EventType string
	EpochID   sql.NullString
}

func readSessionEvents(t *testing.T, s *Store, sessionID string) []testEventRow {
	t.Helper()
	rows, err := s.db.Query(`SELECT id, event_type, epoch_id FROM session_events WHERE session_id = ? ORDER BY rowid ASC`, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var events []testEventRow
	for rows.Next() {
		var ev testEventRow
		if err := rows.Scan(&ev.ID, &ev.EventType, &ev.EpochID); err != nil {
			t.Fatal(err)
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}

func lifecycleEpochFixture(t *testing.T, sessionID string) (*Store, LifecycleTuple) {
	t.Helper()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "lifecycle-epoch.sqlite"))
	createFixture(t, s, sessionID, "READY", "e-"+sessionID, "STARTING", "b-"+sessionID, "READY")
	tuple, err := s.ReadLifecycleTuple(context.Background(), sessionID)
	if err != nil {
		s.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, tuple
}

func recordLifecycleIntent(t *testing.T, s *Store, tuple LifecycleTuple, at time.Time) LifecycleTuple {
	t.Helper()
	got, err := s.RecordLifecycleEpochThreadIntent(context.Background(), SessionEpochThreadIntentInput{
		Expect: tuple,
		Pin:    SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"},
		At:     at,
	})
	if err != nil {
		t.Fatalf("RecordSessionEpochThreadIntent: %v", err)
	}
	if !got.Changed || got.Tuple.Epoch.ThreadStartIntentAt == "" {
		t.Fatalf("intent result=%+v; want durable intent", got)
	}
	return got.Tuple
}

func insertLifecycleReplacement(t *testing.T, s *Store, tuple LifecycleTuple, foreignWrite bool) {
	t.Helper()
	flag := 0
	if foreignWrite {
		flag = 1
	}
	_, err := s.db.Exec(`INSERT INTO session_runtime_replacements (
		runtime_binding_id, session_id, epoch_id, vmid, source_generation, target_generation,
		workspace_volume_id, state, created_at, completed_at, target_vmid, phase,
		target_workspace_volume_id, revision, foreign_write
	) VALUES (?, ?, ?, ?, ?, ?, 'pool:target', 'INTENT', ?, NULL, NULL, 'reserved', NULL, 1, ?)`,
		tuple.Binding.ID, tuple.Session.ID, tuple.Epoch.ID, tuple.Binding.VMID,
		tuple.Binding.Generation, tuple.Binding.Generation+"-next", formatSessionTime(time.Now().UTC()), flag)
	if err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleEpoch_RecordThreadIntentRejectsUnsafeTuple(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*testing.T, *Store, LifecycleTuple)
	}{
		{name: "existing_intent", mutate: func(t *testing.T, s *Store, tuple LifecycleTuple) {
			_, err := s.db.Exec(`UPDATE session_epochs SET thread_start_intent_at='2026-10-06T00:00:00Z', revision=revision+1 WHERE id=?`, tuple.Epoch.ID)
			if err != nil {
				t.Fatal(err)
			}
		}},
		{name: "existing_thread", mutate: func(t *testing.T, s *Store, tuple LifecycleTuple) {
			_, err := s.db.Exec(`UPDATE session_epochs SET provider_thread_id='thread-existing', revision=revision+1 WHERE id=?`, tuple.Epoch.ID)
			if err != nil {
				t.Fatal(err)
			}
		}},
		{name: "empty_thread_is_not_null", mutate: func(t *testing.T, s *Store, tuple LifecycleTuple) {
			_, err := s.db.Exec(`UPDATE session_epochs SET provider_thread_id='', revision=revision+1 WHERE id=?`, tuple.Epoch.ID)
			if err != nil {
				t.Fatal(err)
			}
		}},
		{name: "empty_intent_is_not_null", mutate: func(t *testing.T, s *Store, tuple LifecycleTuple) {
			_, err := s.db.Exec(`UPDATE session_epochs SET thread_start_intent_at='', revision=revision+1 WHERE id=?`, tuple.Epoch.ID)
			if err != nil {
				t.Fatal(err)
			}
		}},
		{name: "existing_stray", mutate: func(t *testing.T, s *Store, tuple LifecycleTuple) {
			_, err := s.db.Exec(`UPDATE session_epochs SET thread_start_stray_thread_id='thread-stray', revision=revision+1 WHERE id=?`, tuple.Epoch.ID)
			if err != nil {
				t.Fatal(err)
			}
		}},
		{name: "session_quarantine", mutate: func(t *testing.T, s *Store, tuple LifecycleTuple) {
			_, err := s.db.Exec(`UPDATE sessions SET foreign_write=1 WHERE id=?`, tuple.Session.ID)
			if err != nil {
				t.Fatal(err)
			}
		}},
		{name: "epoch_quarantine", mutate: func(t *testing.T, s *Store, tuple LifecycleTuple) {
			_, err := s.db.Exec(`UPDATE session_epochs SET foreign_write=1, revision=revision+1 WHERE id=?`, tuple.Epoch.ID)
			if err != nil {
				t.Fatal(err)
			}
		}},
		{name: "binding_quarantine", mutate: func(t *testing.T, s *Store, tuple LifecycleTuple) {
			_, err := s.db.Exec(`UPDATE session_runtime_bindings SET foreign_write=1, revision=revision+1 WHERE id=?`, tuple.Binding.ID)
			if err != nil {
				t.Fatal(err)
			}
		}},
		{name: "replacement_quarantine", mutate: func(t *testing.T, s *Store, tuple LifecycleTuple) { insertLifecycleReplacement(t, s, tuple, true) }},
		{name: "open_replacement", mutate: func(t *testing.T, s *Store, tuple LifecycleTuple) { insertLifecycleReplacement(t, s, tuple, false) }},
		{name: "login_fence", mutate: func(t *testing.T, s *Store, tuple LifecycleTuple) {
			_, err := s.db.Exec(`UPDATE session_epochs SET login_fence_generation=?, login_fence_vmid=?, login_fence_binding_revision=? WHERE id=?`, tuple.Binding.Generation, tuple.Binding.VMID, tuple.Binding.Revision, tuple.Epoch.ID)
			if err != nil {
				t.Fatal(err)
			}
		}},
		{name: "binding_not_ready", mutate: func(t *testing.T, s *Store, tuple LifecycleTuple) {
			_, err := s.db.Exec(`UPDATE session_runtime_bindings SET state='STARTING', revision=revision+1 WHERE id=?`, tuple.Binding.ID)
			if err != nil {
				t.Fatal(err)
			}
		}},
		{name: "binding_operation_open", mutate: func(t *testing.T, s *Store, tuple LifecycleTuple) {
			_, err := s.OpenBindingIssuance(context.Background(), OpenIssuanceInput{BindingID: tuple.Binding.ID, Expect: BindingTuple{ID: tuple.Binding.ID, SessionID: tuple.Session.ID, EpochID: tuple.Epoch.ID, Generation: tuple.Binding.Generation, VMID: tuple.Binding.VMID, State: "READY", Revision: tuple.Binding.Revision}, NewState: "STARTING", NewPendingOperation: "start", Kind: "start"})
			if err != nil {
				t.Fatal(err)
			}
		}},
		{name: "non_starting_epoch", mutate: func(t *testing.T, s *Store, tuple LifecycleTuple) {
			_, err := s.db.Exec(`UPDATE session_epochs SET state='ACTIVE', revision=revision+1 WHERE id=?`, tuple.Epoch.ID)
			if err != nil {
				t.Fatal(err)
			}
		}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, before := lifecycleEpochFixture(t, fmt.Sprintf("s-e1-guard-%d", i))
			tc.mutate(t, s, before)
			current, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
			if err != nil {
				t.Fatal(err)
			}
			result, err := s.RecordLifecycleEpochThreadIntent(context.Background(), SessionEpochThreadIntentInput{
				Expect: current, Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}, At: time.Now().UTC(),
			})
			if !errors.Is(err, ErrLifecycleConflict) || result.Changed {
				t.Fatalf("unsafe E1 admitted: result=%+v err=%v", result, err)
			}
			if countEvents(t, s, current.Session.ID, "epoch.state_changed") != 0 {
				t.Fatal("rejected E1 wrote an epoch event")
			}
		})
	}
	t.Run("missing_binding", func(t *testing.T) {
		s := openMigrated17Store(t, filepath.Join(t.TempDir(), "e1-no-binding.sqlite"))
		defer s.Close()
		createFixture(t, s, "s-e1-no-binding", "PROVISIONING", "e-e1-no-binding", "STARTING", "", "")
		current, err := s.ReadLifecycleTuple(context.Background(), "s-e1-no-binding")
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.RecordLifecycleEpochThreadIntent(context.Background(), SessionEpochThreadIntentInput{
			Expect: current, Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}, At: time.Now().UTC(),
		})
		if !errors.Is(err, ErrLifecycleConflict) || got.Changed {
			t.Fatalf("E1 without a binding admitted: result=%+v err=%v", got, err)
		}
	})
}

func TestLifecycleTuplePreservesNullPresenceForEpochAndIssuanceFields(t *testing.T) {
	s, before := lifecycleEpochFixture(t, "s-null-presence")
	if !before.Epoch.ProviderThreadIDNull || !before.Epoch.ThreadStartIntentAtNull || !before.Epoch.ThreadStartStrayIDNull ||
		!before.Epoch.ThreadStartGenerationNull || !before.Epoch.ThreadStartBindingRevNull ||
		!before.Epoch.LoginFenceGenerationNull || !before.Epoch.LoginFenceVMIDNull || !before.Epoch.LoginFenceBindingRevNull ||
		!before.Binding.PendingOpIDNull || !before.Binding.PendingTaskUPIDNull {
		t.Fatalf("initial SQL NULL fields lost presence: %+v", before)
	}

	if _, err := s.db.Exec(`UPDATE session_epochs SET provider_thread_id='', revision=revision+1 WHERE id=?`, before.Epoch.ID); err != nil {
		t.Fatal(err)
	}
	emptyThread, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if emptyThread.Epoch.ProviderThreadIDNull || emptyThread.Epoch.ProviderThreadID != "" || emptyThread == before {
		t.Fatalf("empty provider thread must differ from SQL NULL: got=%+v before=%+v", emptyThread.Epoch, before.Epoch)
	}
	if _, err := s.db.Exec(`UPDATE session_epochs SET thread_start_intent_at='', revision=revision+1 WHERE id=?`, before.Epoch.ID); err != nil {
		t.Fatal(err)
	}
	emptyIntent, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if emptyIntent.Epoch.ThreadStartIntentAtNull || emptyIntent.Epoch.ThreadStartIntentAt != "" {
		t.Fatalf("empty intent timestamp must differ from SQL NULL: %+v", emptyIntent.Epoch)
	}

	if _, err := s.db.Exec(`UPDATE session_runtime_bindings SET pending_operation='start', pending_op_id='', pending_op_kind='start', pending_op_vmid=vmid, pending_op_issued_at='2026-10-06T00:00:00Z', pending_op_issued_revision=revision+1, pending_task_upid='', revision=revision+1 WHERE id=?`, before.Binding.ID); err != nil {
		t.Fatal(err)
	}
	emptyIssuance, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if emptyIssuance.Binding.PendingOpIDNull || emptyIssuance.Binding.PendingTaskUPIDNull || emptyIssuance.Binding.PendingOpID != "" || emptyIssuance.Binding.PendingTaskUPID != "" {
		t.Fatalf("empty issuance strings must remain distinct from NULL: %+v", emptyIssuance.Binding)
	}

	s2, fenceBefore := lifecycleEpochFixture(t, "s-login-fence-presence")
	if _, err := s2.db.Exec(`UPDATE session_epochs SET login_fence_generation=?, login_fence_vmid=?, login_fence_binding_revision=? WHERE id=?`, fenceBefore.Binding.Generation, fenceBefore.Binding.VMID, fenceBefore.Binding.Revision, fenceBefore.Epoch.ID); err != nil {
		t.Fatal(err)
	}
	fenced, err := s2.ReadLifecycleTuple(context.Background(), fenceBefore.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fenced.Epoch.LoginFenceGenerationNull || fenced.Epoch.LoginFenceVMIDNull || fenced.Epoch.LoginFenceBindingRevNull || fenced.Epoch.LoginFenceGeneration != fenceBefore.Binding.Generation {
		t.Fatalf("recorded login fence fields lost null presence: %+v", fenced.Epoch)
	}
}

func TestLifecycleEpoch_StaleBindingAndReplacementSnapshotsConflict(t *testing.T) {
	for i, change := range []struct {
		name string
		fn   func(*testing.T, *Store, LifecycleTuple)
	}{
		{name: "binding_revision", fn: func(t *testing.T, s *Store, tuple LifecycleTuple) {
			if _, err := s.db.Exec(`UPDATE session_runtime_bindings SET revision=revision+1 WHERE id=?`, tuple.Binding.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "open_replacement", fn: func(t *testing.T, s *Store, tuple LifecycleTuple) { insertLifecycleReplacement(t, s, tuple, false) }},
	} {
		t.Run(change.name, func(t *testing.T) {
			s, before := lifecycleEpochFixture(t, fmt.Sprintf("s-stale-dependency-%d", i))
			intent := recordLifecycleIntent(t, s, before, time.Now().UTC())
			change.fn(t, s, intent)
			got, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
				Expect: intent, Outcome: SessionEpochThreadStartSucceeded, ThreadID: "thread-stale", ExpectedCWD: "/cwd", ReportedCWD: "/cwd",
				Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}, Now: time.Now().UTC(),
			})
			if !errors.Is(err, ErrLifecycleConflict) || got.Changed {
				t.Fatalf("stale dependency admitted E2: result=%+v err=%v", got, err)
			}
			if countEvents(t, s, before.Session.ID, "epoch.state_changed") != 0 || countEvents(t, s, before.Session.ID, "session.state_projected") != 0 {
				t.Fatal("stale dependency wrote events")
			}
		})
	}
}

func TestLifecycleEpoch_RecordThreadIntentDurable(t *testing.T) {
	s, before := lifecycleEpochFixture(t, "s-e1")
	now := time.Date(2026, 10, 6, 12, 34, 56, 0, time.UTC)
	got, err := s.RecordLifecycleEpochThreadIntent(context.Background(), SessionEpochThreadIntentInput{
		Expect: before,
		Pin:    SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"},
		At:     now,
	})
	if err != nil {
		t.Fatalf("record intent: %v", err)
	}
	if !got.Changed || got.Tuple.Epoch.Revision != before.Epoch.Revision+1 || got.Tuple.Binding.Generation != before.Binding.Generation || got.Tuple.Binding.Revision != before.Binding.Revision {
		t.Fatalf("intent tuple/result=%+v; want epoch revision +1 and captured binding tuple", got)
	}
	var provider, model, effort, at, generation string
	var bindingRevision int64
	if err := s.db.QueryRow(`SELECT thread_model_provider, thread_model, thread_effort, thread_start_intent_at, thread_start_generation, thread_start_binding_revision FROM session_epochs WHERE id = ?`, before.Epoch.ID).Scan(&provider, &model, &effort, &at, &generation, &bindingRevision); err != nil {
		t.Fatal(err)
	}
	if provider != "openai" || model != "gpt-test" || effort != "high" || at != formatSessionTime(now) || generation != before.Binding.Generation || bindingRevision != before.Binding.Revision {
		t.Fatalf("persisted intent=(%q,%q,%q,%q,%q,%d)", provider, model, effort, at, generation, bindingRevision)
	}
	if countEvents(t, s, before.Session.ID, "epoch.state_changed") != 0 {
		t.Fatal("STARTING-to-STARTING E1 must not emit an epoch state event")
	}
	if again, err := s.RecordLifecycleEpochThreadIntent(context.Background(), SessionEpochThreadIntentInput{Expect: got.Tuple, Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}, At: now.Add(time.Second)}); !errors.Is(err, ErrLifecycleConflict) || again.Changed {
		t.Fatalf("repeat E1 must refuse rather than authorize another send: result=%+v err=%v", again, err)
	}
}

func TestLifecycleEpoch_ActivateExactResponseProjectsAtomically(t *testing.T) {
	s, before := lifecycleEpochFixture(t, "s-e2")
	intent := recordLifecycleIntent(t, s, before, time.Now().UTC())
	got, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
		Expect: intent, Outcome: SessionEpochThreadStartSucceeded,
		ThreadID: "thread-exact", ExpectedCWD: "C:/workspace/exact", ReportedCWD: "C:/workspace/exact",
		Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}, Now: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("resolve exact thread start: %v", err)
	}
	if !got.Changed || got.Stray || got.Tuple.Epoch.State != "ACTIVE" || got.Tuple.Epoch.ProviderThreadID != "thread-exact" || got.Tuple.Session.State != "ACTIVE" {
		t.Fatalf("E2 result=%+v; want ACTIVE epoch and Session", got)
	}
	if countEvents(t, s, before.Session.ID, "epoch.state_changed") != 1 || countEvents(t, s, before.Session.ID, "session.state_projected") != 1 {
		t.Fatal("E2 must atomically add one epoch and one Session transition event")
	}
	if repeat, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
		Expect: got.Tuple, Outcome: SessionEpochThreadStartSucceeded,
		ThreadID: "thread-exact", ExpectedCWD: "C:/workspace/exact", ReportedCWD: "C:/workspace/exact",
		Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}, Now: time.Now().UTC(),
	}); err != nil || repeat.Changed {
		t.Fatalf("repeat exact E2 must be an explicit no-op: result=%+v err=%v", repeat, err)
	}
}

func TestLifecycleEpoch_ExactResponseFailsClosedOnQuarantineOrReplacement(t *testing.T) {
	for i, change := range []struct {
		name string
		fn   func(*testing.T, *Store, LifecycleTuple)
	}{
		{name: "session_quarantine", fn: func(t *testing.T, s *Store, tuple LifecycleTuple) {
			if _, err := s.db.Exec(`UPDATE sessions SET foreign_write=1 WHERE id=?`, tuple.Session.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "epoch_quarantine", fn: func(t *testing.T, s *Store, tuple LifecycleTuple) {
			if _, err := s.db.Exec(`UPDATE session_epochs SET foreign_write=1, revision=revision+1 WHERE id=?`, tuple.Epoch.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "binding_quarantine", fn: func(t *testing.T, s *Store, tuple LifecycleTuple) {
			if _, err := s.db.Exec(`UPDATE session_runtime_bindings SET foreign_write=1, revision=revision+1 WHERE id=?`, tuple.Binding.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "replacement_open", fn: func(t *testing.T, s *Store, tuple LifecycleTuple) { insertLifecycleReplacement(t, s, tuple, false) }},
		{name: "replacement_quarantine", fn: func(t *testing.T, s *Store, tuple LifecycleTuple) { insertLifecycleReplacement(t, s, tuple, true) }},
	} {
		t.Run(change.name, func(t *testing.T) {
			s, before := lifecycleEpochFixture(t, fmt.Sprintf("s-e2-guard-%d", i))
			intent := recordLifecycleIntent(t, s, before, time.Now().UTC())
			change.fn(t, s, intent)
			current, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
				Expect: current, Outcome: SessionEpochThreadStartSucceeded, ThreadID: "thread-guard", ExpectedCWD: "/cwd", ReportedCWD: "/cwd",
				Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}, Now: time.Now().UTC(),
			})
			if !errors.Is(err, ErrLifecycleConflict) || got.Changed {
				t.Fatalf("E2 admitted quarantined/replacing tuple: result=%+v err=%v", got, err)
			}
			if countEvents(t, s, before.Session.ID, "epoch.state_changed") != 0 || countEvents(t, s, before.Session.ID, "session.state_projected") != 0 {
				t.Fatal("rejected E2 wrote events")
			}
		})
	}
}

func TestLifecycleEpoch_ActivationRejectsNullIntentBindingRevision(t *testing.T) {
	s, before := lifecycleEpochFixture(t, "s-e2-null-intent-revision")
	intent := recordLifecycleIntent(t, s, before, time.Now().UTC())
	if _, err := s.db.Exec(`UPDATE session_epochs SET thread_start_binding_revision=NULL, revision=revision+1 WHERE id=?`, before.Epoch.ID); err != nil {
		t.Fatal(err)
	}
	current, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Epoch.ThreadStartGenerationNull || current.Epoch.ThreadModelProviderNull || current.Epoch.ThreadModelNull || current.Epoch.ThreadEffortNull || !current.Epoch.ThreadStartBindingRevNull {
		t.Fatalf("test must preserve intent generation and pin while nulling its binding revision: %+v", current.Epoch)
	}
	got, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
		Expect: current, Outcome: SessionEpochThreadStartSucceeded, ThreadID: "thread-no-rev", ExpectedCWD: "/cwd", ReportedCWD: "/cwd",
		Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}, Now: time.Now().UTC(),
	})
	if !errors.Is(err, ErrLifecycleConflict) || got.Changed {
		t.Fatalf("E2 admitted a NULL thread_start_binding_revision: result=%+v err=%v (intent was %+v)", got, err, intent.Epoch)
	}
	if countEvents(t, s, before.Session.ID, "epoch.state_changed") != 0 || countEvents(t, s, before.Session.ID, "session.state_projected") != 0 {
		t.Fatal("rejected E2 wrote events")
	}
}

func TestLifecycleEpoch_LoginFenceTriggerBlocksIntentBeforeStartup(t *testing.T) {
	s, before := lifecycleEpochFixture(t, "s-fenced-intent-impossible")
	if _, err := s.db.Exec(`UPDATE session_epochs SET login_fence_generation=?, login_fence_vmid=?, login_fence_binding_revision=? WHERE id=?`, before.Binding.Generation, before.Binding.VMID, before.Binding.Revision, before.Epoch.ID); err != nil {
		t.Fatal(err)
	}
	_, err := s.db.Exec(`UPDATE session_epochs SET thread_model_provider='openai', thread_model='gpt-test', thread_effort='high', thread_start_intent_at='2026-10-06T00:00:00Z', thread_start_generation=?, thread_start_binding_revision=?, revision=revision+1 WHERE id=?`, before.Binding.Generation, before.Binding.Revision, before.Epoch.ID)
	if err == nil || !strings.Contains(err.Error(), "schema17: no thread intent, thread or activation while a login fence is set") {
		t.Fatalf("expected schema17 se_login_fence_pins to reject fenced legacy intent, got %v", err)
	}
	current, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !current.Epoch.ThreadStartIntentAtNull || current.Epoch.LoginFenceGenerationNull {
		t.Fatalf("failed intent write did not preserve fenced/no-intent row: %+v", current.Epoch)
	}
}

func TestLifecycleEpoch_PinOrCWDMismatchBecomesPermanentStray(t *testing.T) {
	cases := []struct {
		name string
		cwd  string
		pin  SessionThreadPin
	}{
		{name: "cwd", cwd: "C:/workspace/other", pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}},
		{name: "missing_cwd", cwd: "", pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}},
		{name: "provider", cwd: "C:/workspace/exact", pin: SessionThreadPin{ModelProvider: "other", Model: "gpt-test", Effort: "high"}},
		{name: "missing_provider", cwd: "C:/workspace/exact", pin: SessionThreadPin{ModelProvider: "", Model: "gpt-test", Effort: "high"}},
		{name: "model", cwd: "C:/workspace/exact", pin: SessionThreadPin{ModelProvider: "openai", Model: "other", Effort: "high"}},
		{name: "missing_model", cwd: "C:/workspace/exact", pin: SessionThreadPin{ModelProvider: "openai", Model: "", Effort: "high"}},
		{name: "missing_effort", cwd: "C:/workspace/exact", pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: ""}},
		{name: "different_effort", cwd: "C:/workspace/exact", pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "low"}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, before := lifecycleEpochFixture(t, fmt.Sprintf("s-e3s-%d", i))
			intent := recordLifecycleIntent(t, s, before, time.Now().UTC())
			got, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
				Expect: intent, Outcome: SessionEpochThreadStartSucceeded,
				ThreadID: "thread-stray", ExpectedCWD: "C:/workspace/exact", ReportedCWD: tc.cwd, Pin: tc.pin, Now: time.Now().UTC(),
			})
			if err != nil {
				t.Fatalf("resolve mismatched success: %v", err)
			}
			if !got.Changed || !got.Stray || got.Tuple.Epoch.State != "UNKNOWN" || got.Tuple.Epoch.ThreadStartStrayThreadID != "thread-stray" || got.Tuple.Session.State != "UNKNOWN" {
				t.Fatalf("E3s result=%+v; want UNKNOWN with permanent stray", got)
			}
			if again, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
				Expect: got.Tuple, Outcome: SessionEpochThreadStartSucceeded,
				ThreadID: "thread-stray", ExpectedCWD: "C:/workspace/exact", ReportedCWD: tc.cwd, Pin: tc.pin, Now: time.Now().UTC(),
			}); err != nil || again.Changed || !again.Stray {
				t.Fatalf("same E3s observation must be no-op and retain stray: result=%+v err=%v", again, err)
			}
			if different, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
				Expect: got.Tuple, Outcome: SessionEpochThreadStartSucceeded,
				ThreadID: "thread-different", ExpectedCWD: "C:/workspace/exact", ReportedCWD: tc.cwd, Pin: tc.pin, Now: time.Now().UTC(),
			}); !errors.Is(err, ErrLifecycleConflict) || different.Changed {
				t.Fatalf("existing stray must be permanent: result=%+v err=%v", different, err)
			}
			if countEvents(t, s, before.Session.ID, "epoch.state_changed") != 1 {
				t.Fatal("repeated/different E3s attempt inserted another state event")
			}
		})
	}
}

func TestLifecycleEpoch_SuccessWithoutThreadIDIsRejected(t *testing.T) {
	s, before := lifecycleEpochFixture(t, "s-e2-no-thread")
	intent := recordLifecycleIntent(t, s, before, time.Now().UTC())
	got, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
		Expect: intent, Outcome: SessionEpochThreadStartSucceeded, ExpectedCWD: "/cwd", ReportedCWD: "/cwd",
		Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}, Now: time.Now().UTC(),
	})
	if !errors.Is(err, ErrSessionInvalid) || got.Changed {
		t.Fatalf("success without a thread ID must not activate: result=%+v err=%v", got, err)
	}
	if countEvents(t, s, before.Session.ID, "epoch.state_changed") != 0 || countEvents(t, s, before.Session.ID, "session.state_projected") != 0 {
		t.Fatal("invalid success wrote events")
	}
}

func TestLifecycleEpoch_AmbiguousProjectsUnknownAndRetainsQuarantine(t *testing.T) {
	s, before := lifecycleEpochFixture(t, "s-e3")
	intent := recordLifecycleIntent(t, s, before, time.Now().UTC())
	if _, err := s.db.Exec(`UPDATE sessions SET foreign_write=1 WHERE id=?`, before.Session.ID); err != nil {
		t.Fatal(err)
	}
	intent, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
		Expect: intent, Outcome: SessionEpochThreadStartAmbiguous, Now: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("ambiguous E3 under quarantine: %v", err)
	}
	if !got.Changed || got.Tuple.Epoch.State != "UNKNOWN" || got.Tuple.Session.State != "UNKNOWN" || !got.Tuple.Session.ForeignWrite ||
		got.Tuple.Epoch.ThreadStartIntentAtNull || got.Tuple.Epoch.ThreadModelProvider != "openai" || got.Tuple.Epoch.ThreadEffort != "high" {
		t.Fatalf("E3 result=%+v; want UNKNOWN while preserving quarantine", got)
	}
	if again, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{Expect: got.Tuple, Outcome: SessionEpochThreadStartAmbiguous, Now: time.Now().UTC()}); err != nil || again.Changed {
		t.Fatalf("repeat E3 must be an explicit no-op: result=%+v err=%v", again, err)
	}
	if countEvents(t, s, before.Session.ID, "epoch.state_changed") != 1 {
		t.Fatal("repeated E3 inserted another state event")
	}
}

func TestLifecycleEpoch_SuccessMismatchUnderQuarantineRecordsStray(t *testing.T) {
	s, before := lifecycleEpochFixture(t, "s-e3s-quarantine")
	intent := recordLifecycleIntent(t, s, before, time.Now().UTC())
	if _, err := s.db.Exec(`UPDATE session_epochs SET foreign_write=1, revision=revision+1 WHERE id=?`, before.Epoch.ID); err != nil {
		t.Fatal(err)
	}
	intent, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
		Expect: intent, Outcome: SessionEpochThreadStartSucceeded, ThreadID: "thread-stray", ExpectedCWD: "/expected", ReportedCWD: "/different",
		Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}, Now: time.Now().UTC(),
	})
	if err != nil || !got.Changed || !got.Stray || !got.Tuple.Epoch.ForeignWrite || got.Tuple.Epoch.ThreadStartStrayThreadID != "thread-stray" || got.Tuple.Session.State != "UNKNOWN" {
		t.Fatalf("quarantined E3s should preserve quarantine and record stray: result=%+v err=%v", got, err)
	}
}

func TestLifecycleEpoch_StaleTupleAndProjectionFailureRollback(t *testing.T) {
	t.Run("stale_session_revision", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-epoch-stale")
		intent := recordLifecycleIntent(t, s, before, time.Now().UTC())
		if _, err := s.db.Exec(`UPDATE sessions SET revision=revision+1 WHERE id=?`, before.Session.ID); err != nil {
			t.Fatal(err)
		}
		if got, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
			Expect: intent, Outcome: SessionEpochThreadStartSucceeded, ThreadID: "thread", ExpectedCWD: "/cwd", ReportedCWD: "/cwd",
			Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}, Now: time.Now().UTC(),
		}); !errors.Is(err, ErrLifecycleConflict) || got.Changed {
			t.Fatalf("stale tuple must conflict with no write: result=%+v err=%v", got, err)
		}
		if countEvents(t, s, before.Session.ID, "epoch.state_changed") != 0 {
			t.Fatal("stale tuple inserted an epoch event")
		}
	})
	t.Run("session_event_failure_rolls_back_everything", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-epoch-rollback")
		intent := recordLifecycleIntent(t, s, before, time.Now().UTC())
		if _, err := s.db.Exec(`CREATE TRIGGER fail_session_projection BEFORE INSERT ON session_events WHEN NEW.event_type='session.state_projected' BEGIN SELECT RAISE(ABORT, 'forced projection failure'); END`); err != nil {
			t.Fatal(err)
		}
		_, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
			Expect: intent, Outcome: SessionEpochThreadStartSucceeded, ThreadID: "thread", ExpectedCWD: "/cwd", ReportedCWD: "/cwd",
			Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}, Now: time.Now().UTC(),
		})
		if err == nil {
			t.Fatal("expected Session projection event failure")
		}
		after, readErr := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if after.Epoch != intent.Epoch || after.Session != intent.Session || countEvents(t, s, before.Session.ID, "epoch.state_changed") != 0 || countEvents(t, s, before.Session.ID, "session.state_projected") != 0 {
			t.Fatalf("failed projection did not roll back atomically: after=%+v intent=%+v", after, intent)
		}
	})
}

func TestLifecycleEpoch_E2AndE3ConcurrentSnapshotsHaveOneWinner(t *testing.T) {
	for i := 0; i < 4; i++ {
		t.Run(fmt.Sprintf("round_%d", i), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "epoch-race.sqlite")
			s1 := openMigrated17Store(t, path)
			defer s1.Close()
			createFixture(t, s1, "s-epoch-race", "READY", "e-epoch-race", "STARTING", "b-epoch-race", "READY")
			before, err := s1.ReadLifecycleTuple(context.Background(), "s-epoch-race")
			if err != nil {
				t.Fatal(err)
			}
			recordLifecycleIntent(t, s1, before, time.Now().UTC())
			s2, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s2.Close()
			ready := make(chan struct{}, 2)
			release := make(chan struct{})
			type outcome struct {
				result SessionEpochThreadTransitionResult
				err    error
			}
			results := make(chan outcome, 2)
			var wg sync.WaitGroup
			wg.Add(2)
			for idx, store := range []*Store{s1, s2} {
				go func(idx int, store *Store) {
					defer wg.Done()
					snapshot, snapshotErr := store.ReadLifecycleTuple(context.Background(), "s-epoch-race")
					ready <- struct{}{}
					<-release
					if snapshotErr != nil {
						results <- outcome{err: snapshotErr}
						return
					}
					in := SessionEpochThreadStartInput{Expect: snapshot, Now: time.Now().UTC()}
					if idx == 0 {
						in.Outcome = SessionEpochThreadStartSucceeded
						in.ThreadID, in.ExpectedCWD, in.ReportedCWD = "thread-race", "/cwd", "/cwd"
						in.Pin = SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}
					} else {
						in.Outcome = SessionEpochThreadStartAmbiguous
					}
					result, err := store.ResolveSessionEpochThreadStart(context.Background(), in)
					results <- outcome{result: result, err: err}
				}(idx, store)
			}
			<-ready
			<-ready
			close(release)
			wg.Wait()
			close(results)
			winners, conflicts := 0, 0
			for outcome := range results {
				if outcome.err == nil && outcome.result.Changed {
					winners++
				} else if errors.Is(outcome.err, ErrLifecycleConflict) && !outcome.result.Changed {
					conflicts++
				} else {
					t.Fatalf("unexpected race outcome: %+v", outcome)
				}
			}
			if winners != 1 || conflicts != 1 || countEvents(t, s1, "s-epoch-race", "epoch.state_changed") != 1 {
				t.Fatalf("race winners=%d conflicts=%d epoch_events=%d", winners, conflicts, countEvents(t, s1, "s-epoch-race", "epoch.state_changed"))
			}
		})
	}
}

func lifecycleEpochUnknownWithIntentFixture(t *testing.T, sessionID string) (*Store, LifecycleTuple) {
	t.Helper()
	s, before := lifecycleEpochFixture(t, sessionID)
	intent := recordLifecycleIntent(t, s, before, time.Now().UTC())
	unknownResult, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
		Expect:  intent,
		Outcome: SessionEpochThreadStartAmbiguous,
		Now:     time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("ResolveSessionEpochThreadStart ambiguous: %v", err)
	}
	if !unknownResult.Changed || unknownResult.Tuple.Epoch.State != "UNKNOWN" {
		t.Fatalf("setup UNKNOWN epoch failed: %+v", unknownResult)
	}
	return s, unknownResult.Tuple
}

func TestLifecycleEpoch_ObservationReconciliationE4Success(t *testing.T) {
	s, tuple := lifecycleEpochUnknownWithIntentFixture(t, "s-obs-e4-ok")
	in := SessionEpochThreadObservationInput{
		Expect:      tuple,
		ExpectedCWD: "/workspace/project",
		Threads: []ObservedSessionThread{
			{ID: "thread-obs-1", CWD: "/workspace/project", Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}},
		},
		Now: time.Now().UTC(),
	}
	got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), in)
	if err != nil {
		t.Fatalf("ReconcileSessionEpochThreadObservation: %v", err)
	}
	if !got.Changed || got.Tuple.Epoch.State != "ACTIVE" || got.Tuple.Epoch.ProviderThreadID != "thread-obs-1" {
		t.Fatalf("unexpected E4 result: %+v", got)
	}
	if got.Tuple.Session.State != "ACTIVE" {
		t.Fatalf("expected Session state ACTIVE, got %s", got.Tuple.Session.State)
	}
	if countEvents(t, s, tuple.Session.ID, "epoch.state_changed") != 2 {
		t.Fatalf("expected 2 epoch.state_changed events (E3, E4), got %d", countEvents(t, s, tuple.Session.ID, "epoch.state_changed"))
	}
	if countEvents(t, s, tuple.Session.ID, "session.state_projected") != 2 {
		t.Fatalf("expected 2 session.state_projected events (E3, E4), got %d", countEvents(t, s, tuple.Session.ID, "session.state_projected"))
	}

	// Idempotent repeat of exact observation
	again, err := s.ReconcileSessionEpochThreadObservation(context.Background(), SessionEpochThreadObservationInput{
		Expect:      got.Tuple,
		ExpectedCWD: in.ExpectedCWD,
		Threads:     in.Threads,
		Now:         in.Now,
	})
	if err != nil {
		t.Fatalf("repeat observation failed: %v", err)
	}
	if again.Changed {
		t.Fatalf("repeat observation changed state: %+v", again)
	}
}

func TestLifecycleEpoch_ObservationReconciliationE4PinOrCWDMismatchBecomesStray(t *testing.T) {
	cases := []struct {
		name string
		cand ObservedSessionThread
	}{
		{name: "different_cwd", cand: ObservedSessionThread{ID: "thread-stray", CWD: "/wrong/cwd", Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}}},
		{name: "missing_cwd", cand: ObservedSessionThread{ID: "thread-stray", CWD: "", Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}}},
		{name: "different_provider", cand: ObservedSessionThread{ID: "thread-stray", CWD: "/workspace/project", Pin: SessionThreadPin{ModelProvider: "anthropic", Model: "gpt-test", Effort: "high"}}},
		{name: "different_model", cand: ObservedSessionThread{ID: "thread-stray", CWD: "/workspace/project", Pin: SessionThreadPin{ModelProvider: "openai", Model: "other", Effort: "high"}}},
		{name: "different_effort", cand: ObservedSessionThread{ID: "thread-stray", CWD: "/workspace/project", Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "low"}}},
		{name: "missing_effort", cand: ObservedSessionThread{ID: "thread-stray", CWD: "/workspace/project", Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: ""}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, tuple := lifecycleEpochUnknownWithIntentFixture(t, "s-obs-stray-"+tc.name)
			in := SessionEpochThreadObservationInput{
				Expect:      tuple,
				ExpectedCWD: "/workspace/project",
				Threads:     []ObservedSessionThread{tc.cand},
				Now:         time.Now().UTC(),
			}
			got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), in)
			if err != nil {
				t.Fatalf("ReconcileSessionEpochThreadObservation: %v", err)
			}
			if !got.Changed || !got.Stray || got.Tuple.Epoch.State != "UNKNOWN" || got.Tuple.Epoch.ThreadStartStrayThreadID != tc.cand.ID {
				t.Fatalf("expected stray recorded in UNKNOWN epoch: %+v", got)
			}
			if countEvents(t, s, tuple.Session.ID, "epoch.thread_stray") != 1 {
				t.Fatalf("expected 1 epoch.thread_stray event, got %d", countEvents(t, s, tuple.Session.ID, "epoch.thread_stray"))
			}

			// Repeat pass preserves stray and DO NOTHING on event conflict
			again, err := s.ReconcileSessionEpochThreadObservation(context.Background(), SessionEpochThreadObservationInput{
				Expect:      got.Tuple,
				ExpectedCWD: in.ExpectedCWD,
				Threads:     in.Threads,
				Now:         in.Now,
			})
			if err != nil {
				t.Fatalf("repeat stray observation failed: %v", err)
			}
			if again.Changed || !again.Stray {
				t.Fatalf("expected no-op repeat stray: %+v", again)
			}
			if countEvents(t, s, tuple.Session.ID, "epoch.thread_stray") != 1 {
				t.Fatalf("expected deduplicated 1 epoch.thread_stray event, got %d", countEvents(t, s, tuple.Session.ID, "epoch.thread_stray"))
			}
		})
	}
}

func TestLifecycleEpoch_ObservationPreExistingStrayNeverWritesState(t *testing.T) {
	s, before := lifecycleEpochFixture(t, "s-obs-pre-stray")
	intent := recordLifecycleIntent(t, s, before, time.Now().UTC())
	// Record stray via E3s (from STARTING with intent)
	strayResult, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
		Expect:      intent,
		Outcome:     SessionEpochThreadStartSucceeded,
		ThreadID:    "thread-orig-stray",
		ExpectedCWD: "/cwd",
		ReportedCWD: "/wrong",
		Pin:         SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"},
		Now:         time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("setup stray via E3s failed: %v", err)
	}

	// Now observe 0 threads: stray must remain permanent, no state write
	in := SessionEpochThreadObservationInput{
		Expect:      strayResult.Tuple,
		ExpectedCWD: "/cwd",
		Threads:     []ObservedSessionThread{},
		Now:         time.Now().UTC(),
	}
	got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), in)
	if err != nil {
		t.Fatalf("observation over pre-existing stray failed: %v", err)
	}
	if got.Changed || !got.Stray || got.Tuple.Epoch.ThreadStartStrayThreadID != "thread-orig-stray" {
		t.Fatalf("pre-existing stray must never write state: %+v", got)
	}
	if countEvents(t, s, before.Session.ID, "epoch.thread_stray") != 1 {
		t.Fatalf("expected 1 epoch.thread_stray event, got %d", countEvents(t, s, before.Session.ID, "epoch.thread_stray"))
	}
}

func TestLifecycleEpoch_ObservationZeroThreadsUnfencedEvent(t *testing.T) {
	s, tuple := lifecycleEpochUnknownWithIntentFixture(t, "s-obs-unfenced")
	in := SessionEpochThreadObservationInput{
		Expect:      tuple,
		ExpectedCWD: "/cwd",
		Threads:     []ObservedSessionThread{},
		Now:         time.Now().UTC(),
	}
	got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), in)
	if err != nil {
		t.Fatalf("observation with 0 threads failed: %v", err)
	}
	if got.Changed || !got.Unfenced || !got.EventEmitted {
		t.Fatalf("expected unfenced event with no state change: %+v", got)
	}
	if got.Tuple.Epoch.Revision != tuple.Epoch.Revision {
		t.Fatalf("revision changed on unfenced observation: %d vs %d", got.Tuple.Epoch.Revision, tuple.Epoch.Revision)
	}
	if countEvents(t, s, tuple.Session.ID, "epoch.thread_start_unfenced") != 1 {
		t.Fatalf("expected 1 epoch.thread_start_unfenced event, got %d", countEvents(t, s, tuple.Session.ID, "epoch.thread_start_unfenced"))
	}

	// Repeated pass over unchanged tuple does NOT insert duplicate event
	again, err := s.ReconcileSessionEpochThreadObservation(context.Background(), in)
	if err != nil {
		t.Fatalf("repeat unfenced observation failed: %v", err)
	}
	if again.EventEmitted {
		t.Fatalf("expected deduplicated event, got EventEmitted=true")
	}
	if countEvents(t, s, tuple.Session.ID, "epoch.thread_start_unfenced") != 1 {
		t.Fatalf("expected still 1 event, got %d", countEvents(t, s, tuple.Session.ID, "epoch.thread_start_unfenced"))
	}
}

func TestLifecycleEpoch_ObservationAmbiguousMultipleThreads(t *testing.T) {
	s, tuple := lifecycleEpochUnknownWithIntentFixture(t, "s-obs-ambig")
	in := SessionEpochThreadObservationInput{
		Expect:      tuple,
		ExpectedCWD: "/cwd",
		Threads: []ObservedSessionThread{
			{ID: "thread-beta", CWD: "/cwd", Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}},
			{ID: "thread-alpha", CWD: "/cwd", Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}},
		},
		Now: time.Now().UTC(),
	}
	got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), in)
	if err != nil {
		t.Fatalf("observation with 2 threads failed: %v", err)
	}
	if got.Changed || !got.Ambiguous || !got.EventEmitted {
		t.Fatalf("expected ambiguous event with no state change: %+v", got)
	}
	if got.Tuple.Epoch.Revision != tuple.Epoch.Revision {
		t.Fatalf("revision changed on ambiguous observation: %d vs %d", got.Tuple.Epoch.Revision, tuple.Epoch.Revision)
	}
	if countEvents(t, s, tuple.Session.ID, "epoch.thread_ambiguous") != 1 {
		t.Fatalf("expected 1 epoch.thread_ambiguous event, got %d", countEvents(t, s, tuple.Session.ID, "epoch.thread_ambiguous"))
	}

	// Repeated pass over unchanged tuple is deduplicated
	again, err := s.ReconcileSessionEpochThreadObservation(context.Background(), in)
	if err != nil {
		t.Fatalf("repeat ambiguous observation failed: %v", err)
	}
	if again.EventEmitted {
		t.Fatalf("expected deduplicated event, got EventEmitted=true")
	}
	if countEvents(t, s, tuple.Session.ID, "epoch.thread_ambiguous") != 1 {
		t.Fatalf("expected still 1 event, got %d", countEvents(t, s, tuple.Session.ID, "epoch.thread_ambiguous"))
	}
}

func TestLifecycleEpoch_ObservationReconciliationRejectsUnsafeOrStaleTuple(t *testing.T) {
	t.Run("stale_session_revision", func(t *testing.T) {
		s, tuple := lifecycleEpochUnknownWithIntentFixture(t, "s-obs-stale-sess")
		_, err := s.db.Exec(`UPDATE sessions SET revision = revision + 1 WHERE id = ?`, tuple.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		in := SessionEpochThreadObservationInput{
			Expect:      tuple,
			ExpectedCWD: "/cwd",
			Threads:     []ObservedSessionThread{{ID: "t-1", CWD: "/cwd", Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}}},
		}
		got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), in)
		if !errors.Is(err, ErrLifecycleConflict) || got.Changed {
			t.Fatalf("stale session revision must conflict: got=%+v err=%v", got, err)
		}
	})

	t.Run("binding_quarantine", func(t *testing.T) {
		s, tuple := lifecycleEpochUnknownWithIntentFixture(t, "s-obs-quarantine")
		_, err := s.db.Exec(`UPDATE session_runtime_bindings SET foreign_write = 1 WHERE id = ?`, tuple.Binding.ID)
		if err != nil {
			t.Fatal(err)
		}
		fresh, err := s.ReadLifecycleTuple(context.Background(), tuple.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		in := SessionEpochThreadObservationInput{
			Expect:      fresh,
			ExpectedCWD: "/cwd",
			Threads:     []ObservedSessionThread{{ID: "t-1", CWD: "/cwd", Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}}},
		}
		got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), in)
		if !errors.Is(err, ErrLifecycleConflict) || got.Changed {
			t.Fatalf("quarantined binding must conflict on E4: got=%+v err=%v", got, err)
		}
	})

	t.Run("binding_not_ready", func(t *testing.T) {
		s, tuple := lifecycleEpochUnknownWithIntentFixture(t, "s-obs-not-ready")
		_, err := s.db.Exec(`UPDATE session_runtime_bindings SET state = 'STOPPED', revision = revision + 1 WHERE id = ?`, tuple.Binding.ID)
		if err != nil {
			t.Fatal(err)
		}
		fresh, err := s.ReadLifecycleTuple(context.Background(), tuple.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		in := SessionEpochThreadObservationInput{
			Expect:      fresh,
			ExpectedCWD: "/cwd",
			Threads:     []ObservedSessionThread{{ID: "t-1", CWD: "/cwd", Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}}},
		}
		got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), in)
		if !errors.Is(err, ErrLifecycleConflict) || got.Changed {
			t.Fatalf("non-READY binding must conflict on E4: got=%+v err=%v", got, err)
		}
	})
}

func TestLifecycleEpoch_ObservationConcurrentSnapshotsHaveOneWinner(t *testing.T) {
	for i := 0; i < 4; i++ {
		t.Run(fmt.Sprintf("round_%d", i), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "epoch-obs-race.sqlite")
			s1 := openMigrated17Store(t, path)
			defer s1.Close()
			createFixture(t, s1, "s-epoch-obs-race", "READY", "e-epoch-obs-race", "STARTING", "b-epoch-obs-race", "READY")
			before, err := s1.ReadLifecycleTuple(context.Background(), "s-epoch-obs-race")
			if err != nil {
				t.Fatal(err)
			}
			intent := recordLifecycleIntent(t, s1, before, time.Now().UTC())
			_, err = s1.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
				Expect:  intent,
				Outcome: SessionEpochThreadStartAmbiguous,
				Now:     time.Now().UTC(),
			})
			if err != nil {
				t.Fatal(err)
			}

			s2, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s2.Close()

			ready := make(chan struct{}, 2)
			release := make(chan struct{})
			type outcome struct {
				result SessionEpochThreadObservationResult
				err    error
			}
			results := make(chan outcome, 2)
			var wg sync.WaitGroup
			wg.Add(2)

			for idx, store := range []*Store{s1, s2} {
				go func(idx int, store *Store) {
					defer wg.Done()
					snapshot, snapshotErr := store.ReadLifecycleTuple(context.Background(), "s-epoch-obs-race")
					ready <- struct{}{}
					<-release
					if snapshotErr != nil {
						results <- outcome{err: snapshotErr}
						return
					}
					in := SessionEpochThreadObservationInput{
						Expect:      snapshot,
						ExpectedCWD: "/workspace/cwd",
						Now:         time.Now().UTC(),
					}
					if idx == 0 {
						// Store 1 attempts E4 match
						in.Threads = []ObservedSessionThread{
							{ID: "thread-race-obs", CWD: "/workspace/cwd", Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}},
						}
					} else {
						// Store 2 attempts stray mismatch
						in.Threads = []ObservedSessionThread{
							{ID: "thread-race-stray", CWD: "/wrong/cwd", Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}},
						}
					}
					result, err := store.ReconcileSessionEpochThreadObservation(context.Background(), in)
					results <- outcome{result: result, err: err}
				}(idx, store)
			}
			<-ready
			<-ready
			close(release)
			wg.Wait()
			close(results)

			winners, conflicts := 0, 0
			for outcome := range results {
				if outcome.err == nil && outcome.result.Changed {
					winners++
				} else if errors.Is(outcome.err, ErrLifecycleConflict) && !outcome.result.Changed {
					conflicts++
				} else {
					t.Fatalf("unexpected observation race outcome: %+v", outcome)
				}
			}
			if winners != 1 || conflicts != 1 {
				t.Fatalf("race winners=%d conflicts=%d; want exactly 1 winner and 1 conflict", winners, conflicts)
			}
		})
	}
}

func TestLifecycleEpoch_DefiniteJSONRPCErrorClearsIntent(t *testing.T) {
	s, before := lifecycleEpochFixture(t, "s-e5r-ok")
	intent := recordLifecycleIntent(t, s, before, time.Now().UTC())

	got, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
		Expect:  intent,
		Outcome: SessionEpochThreadStartDefiniteError,
		Now:     time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("definite error E5r: %v", err)
	}
	if !got.Changed {
		t.Fatal("expected Changed=true")
	}
	if got.Stray {
		t.Fatal("definite error must not report stray")
	}
	if got.Tuple.Epoch.State != "STARTING" {
		t.Fatalf("epoch state=%q; want STARTING", got.Tuple.Epoch.State)
	}
	if got.Tuple.Session.State != "READY" {
		t.Fatalf("session state=%q; want READY", got.Tuple.Session.State)
	}
	if !got.Tuple.Epoch.ThreadStartIntentAtNull || got.Tuple.Epoch.ThreadStartIntentAt != "" {
		t.Fatalf("expected intent cleared, got %q", got.Tuple.Epoch.ThreadStartIntentAt)
	}
	if !got.Tuple.Epoch.ThreadStartGenerationNull || got.Tuple.Epoch.ThreadStartGeneration != "" {
		t.Fatal("expected thread_start_generation NULL")
	}
	if !got.Tuple.Epoch.ThreadStartBindingRevNull {
		t.Fatal("expected thread_start_binding_revision NULL")
	}
	if !got.Tuple.Epoch.ThreadModelProviderNull || !got.Tuple.Epoch.ThreadModelNull || !got.Tuple.Epoch.ThreadEffortNull {
		t.Fatal("expected pin columns NULL")
	}
	if !got.Tuple.Epoch.ProviderThreadIDNull || !got.Tuple.Epoch.ThreadStartStrayIDNull {
		t.Fatal("expected thread ID and stray columns NULL")
	}
	if got.Tuple.Epoch.Revision != intent.Epoch.Revision+1 {
		t.Fatalf("epoch revision=%d; want %d", got.Tuple.Epoch.Revision, intent.Epoch.Revision+1)
	}
	if got.Tuple.Session.Revision != before.Session.Revision {
		t.Fatalf("session revision=%d; want %d (unchanged)", got.Tuple.Session.Revision, before.Session.Revision)
	}

	// Verify no state change events were emitted
	if countEvents(t, s, before.Session.ID, "epoch.state_changed") != 0 {
		t.Fatal("definite error must not insert epoch.state_changed event")
	}
	if countEvents(t, s, before.Session.ID, "session.state_projected") != 0 {
		t.Fatal("definite error must not insert session.state_projected event")
	}

	// Verify that a new intent CAN be recorded on the same epoch after E5r
	newPin := SessionThreadPin{ModelProvider: "anthropic", Model: "claude-3-5-sonnet", Effort: "low"}
	newIntent, err := s.RecordLifecycleEpochThreadIntent(context.Background(), SessionEpochThreadIntentInput{
		Expect: got.Tuple,
		Pin:    newPin,
		At:     time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("subsequent intent recording after E5r failed: %v", err)
	}
	if !newIntent.Changed || newIntent.Tuple.Epoch.ThreadModelProvider != "anthropic" {
		t.Fatalf("new intent not recorded properly: %+v", newIntent)
	}

	// Verify it can then be activated normally with E2
	active, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
		Expect:      newIntent.Tuple,
		Outcome:     SessionEpochThreadStartSucceeded,
		ThreadID:    "thread-after-e5r",
		ExpectedCWD: "/workspace/cwd",
		ReportedCWD: "/workspace/cwd",
		Pin:         newPin,
		Now:         time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("subsequent activation after E5r failed: %v", err)
	}
	if !active.Changed || active.Tuple.Epoch.State != "ACTIVE" || active.Tuple.Session.State != "ACTIVE" {
		t.Fatalf("epoch activation after E5r failed: %+v", active)
	}
}

func TestLifecycleEpoch_DefiniteErrorRejectsUnsafeOrInvalid(t *testing.T) {
	t.Run("rejects_thread_data", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-e5r-thread-data")
		intent := recordLifecycleIntent(t, s, before, time.Now().UTC())

		// Carrier of thread ID
		_, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
			Expect:   intent,
			Outcome:  SessionEpochThreadStartDefiniteError,
			ThreadID: "thread-illegal",
			Now:      time.Now().UTC(),
		})
		if !errors.Is(err, ErrSessionInvalid) {
			t.Fatalf("err=%v; want ErrSessionInvalid", err)
		}

		// Carrier of reported CWD
		_, err = s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
			Expect:      intent,
			Outcome:     SessionEpochThreadStartDefiniteError,
			ReportedCWD: "/illegal/cwd",
			Now:         time.Now().UTC(),
		})
		if !errors.Is(err, ErrSessionInvalid) {
			t.Fatalf("err=%v; want ErrSessionInvalid", err)
		}

		// Carrier of pin
		_, err = s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
			Expect:  intent,
			Outcome: SessionEpochThreadStartDefiniteError,
			Pin:     SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"},
			Now:     time.Now().UTC(),
		})
		if !errors.Is(err, ErrSessionInvalid) {
			t.Fatalf("err=%v; want ErrSessionInvalid", err)
		}
	})

	t.Run("rejects_empty_session_id", func(t *testing.T) {
		s, _ := lifecycleEpochFixture(t, "s-e5r-empty-id")
		_, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
			Outcome: SessionEpochThreadStartDefiniteError,
			Now:     time.Now().UTC(),
		})
		if !errors.Is(err, ErrSessionInvalid) {
			t.Fatalf("err=%v; want ErrSessionInvalid", err)
		}
	})

	t.Run("rejects_epoch_without_intent", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-e5r-no-intent")
		_, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
			Expect:  before,
			Outcome: SessionEpochThreadStartDefiniteError,
			Now:     time.Now().UTC(),
		})
		if !errors.Is(err, ErrLifecycleConflict) {
			t.Fatalf("err=%v; want ErrLifecycleConflict", err)
		}
	})

	t.Run("rejects_unknown_state", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-e5r-unknown")
		intent := recordLifecycleIntent(t, s, before, time.Now().UTC())
		unknown, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
			Expect:  intent,
			Outcome: SessionEpochThreadStartAmbiguous,
			Now:     time.Now().UTC(),
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
			Expect:  unknown.Tuple,
			Outcome: SessionEpochThreadStartDefiniteError,
			Now:     time.Now().UTC(),
		})
		if !errors.Is(err, ErrLifecycleConflict) {
			t.Fatalf("err=%v; want ErrLifecycleConflict", err)
		}
	})

	t.Run("rejects_active_state", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-e5r-active")
		intent := recordLifecycleIntent(t, s, before, time.Now().UTC())
		active, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
			Expect:      intent,
			Outcome:     SessionEpochThreadStartSucceeded,
			ThreadID:    "thread-active",
			ExpectedCWD: "/workspace/cwd",
			ReportedCWD: "/workspace/cwd",
			Pin:         SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"},
			Now:         time.Now().UTC(),
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
			Expect:  active.Tuple,
			Outcome: SessionEpochThreadStartDefiniteError,
			Now:     time.Now().UTC(),
		})
		if !errors.Is(err, ErrLifecycleConflict) {
			t.Fatalf("err=%v; want ErrLifecycleConflict", err)
		}
	})

	t.Run("rejects_login_fence", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-e5r-login-fence")
		if _, err := s.db.Exec(`UPDATE session_epochs SET login_fence_generation=?, login_fence_vmid=?, login_fence_binding_revision=? WHERE id=?`, before.Binding.Generation, before.Binding.VMID, before.Binding.Revision, before.Epoch.ID); err != nil {
			t.Fatal(err)
		}
		withFence, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
			Expect:  withFence,
			Outcome: SessionEpochThreadStartDefiniteError,
			Now:     time.Now().UTC(),
		})
		if !errors.Is(err, ErrLifecycleConflict) {
			t.Fatalf("err=%v; want ErrLifecycleConflict", err)
		}
	})

	t.Run("rejects_stale_revision", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-e5r-stale")
		intent := recordLifecycleIntent(t, s, before, time.Now().UTC())
		if _, err := s.db.Exec(`UPDATE session_epochs SET revision=revision+1 WHERE id=?`, before.Epoch.ID); err != nil {
			t.Fatal(err)
		}
		_, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
			Expect:  intent,
			Outcome: SessionEpochThreadStartDefiniteError,
			Now:     time.Now().UTC(),
		})
		if !errors.Is(err, ErrLifecycleConflict) {
			t.Fatalf("err=%v; want ErrLifecycleConflict", err)
		}
	})
}

func TestLifecycleEpoch_DefiniteErrorConcurrencyRace(t *testing.T) {
	for i := 0; i < 4; i++ {
		t.Run(fmt.Sprintf("round_%d", i), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "epoch-e5r-race.sqlite")
			s1 := openMigrated17Store(t, path)
			defer s1.Close()
			createFixture(t, s1, "s-epoch-e5r-race", "READY", "e-epoch-e5r-race", "STARTING", "b-epoch-e5r-race", "READY")
			before, err := s1.ReadLifecycleTuple(context.Background(), "s-epoch-e5r-race")
			if err != nil {
				t.Fatal(err)
			}
			recordLifecycleIntent(t, s1, before, time.Now().UTC())

			s2, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s2.Close()

			ready := make(chan struct{}, 2)
			release := make(chan struct{})
			type outcome struct {
				result SessionEpochThreadTransitionResult
				err    error
			}
			results := make(chan outcome, 2)
			var wg sync.WaitGroup
			wg.Add(2)

			for idx, store := range []*Store{s1, s2} {
				go func(idx int, store *Store) {
					defer wg.Done()
					snapshot, snapshotErr := store.ReadLifecycleTuple(context.Background(), "s-epoch-e5r-race")
					ready <- struct{}{}
					<-release
					if snapshotErr != nil {
						results <- outcome{err: snapshotErr}
						return
					}
					var in SessionEpochThreadStartInput
					if idx == 0 {
						in = SessionEpochThreadStartInput{
							Expect:  snapshot,
							Outcome: SessionEpochThreadStartDefiniteError,
							Now:     time.Now().UTC(),
						}
					} else {
						in = SessionEpochThreadStartInput{
							Expect:  snapshot,
							Outcome: SessionEpochThreadStartAmbiguous,
							Now:     time.Now().UTC(),
						}
					}
					result, err := store.ResolveSessionEpochThreadStart(context.Background(), in)
					results <- outcome{result: result, err: err}
				}(idx, store)
			}
			<-ready
			<-ready
			close(release)
			wg.Wait()
			close(results)

			winners, conflicts := 0, 0
			for outcome := range results {
				if outcome.err == nil && outcome.result.Changed {
					winners++
				} else if errors.Is(outcome.err, ErrLifecycleConflict) && !outcome.result.Changed {
					conflicts++
				} else {
					t.Fatalf("unexpected e5r race outcome: %+v", outcome)
				}
			}
			if winners != 1 || conflicts != 1 {
				t.Fatalf("race winners=%d conflicts=%d; want exactly 1 winner and 1 conflict", winners, conflicts)
			}
		})
	}
}

func TestLifecycleEpoch_ObservationFencedZeroThreadClearsIntent(t *testing.T) {
	s, before := lifecycleEpochUnknownWithIntentFixture(t, "s-e5-fenced-ok")
	// Epoch is UNKNOWN with intent. ThreadStartBindingRevision is 1.
	stoppedRev := before.Epoch.ThreadStartBindingRevision + 1
	// Set stopped_revision on binding to simulate a completed Stop
	if _, err := s.db.Exec(`UPDATE session_runtime_bindings SET stopped_revision = ?, revision = revision + 1 WHERE id = ?`, stoppedRev, before.Binding.ID); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
	if err != nil {
		t.Fatal(err)
	}

	proof, err := sessionadmission.NewSenderRevocationProof(
		sessionadmission.SenderRevocationSameProcessSlot,
		fresh.Session.ID,
		fresh.Epoch.ID,
		fresh.Binding.ID,
		stoppedRev,
	)
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), SessionEpochThreadObservationInput{
		Expect:           fresh,
		Threads:          nil, // zero threads
		ExpectedCWD:      "/cwd",
		SenderRevocation: proof,
		Now:              time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("fenced zero thread E5 failed: %v", err)
	}
	if !got.Changed {
		t.Fatal("expected Changed=true on E5")
	}
	if got.Unfenced {
		t.Fatal("expected Unfenced=false on fenced clearance")
	}
	if got.Stray || got.Ambiguous {
		t.Fatal("expected Stray and Ambiguous to be false")
	}
	if got.Tuple.Epoch.State != "STARTING" {
		t.Fatalf("epoch state=%q; want STARTING", got.Tuple.Epoch.State)
	}
	if got.Tuple.Session.State != "READY" {
		t.Fatalf("session state=%q; want READY", got.Tuple.Session.State)
	}
	if !got.Tuple.Epoch.ThreadStartIntentAtNull || got.Tuple.Epoch.ThreadStartIntentAt != "" {
		t.Fatalf("expected intent cleared, got %q", got.Tuple.Epoch.ThreadStartIntentAt)
	}
	if !got.Tuple.Epoch.ThreadStartGenerationNull || got.Tuple.Epoch.ThreadStartGeneration != "" {
		t.Fatal("expected thread_start_generation NULL")
	}
	if !got.Tuple.Epoch.ThreadStartBindingRevNull {
		t.Fatal("expected thread_start_binding_revision NULL")
	}
	if !got.Tuple.Epoch.ThreadModelProviderNull || !got.Tuple.Epoch.ThreadModelNull || !got.Tuple.Epoch.ThreadEffortNull {
		t.Fatal("expected pin columns NULL")
	}
	if got.Tuple.Epoch.Revision != fresh.Epoch.Revision+1 {
		t.Fatalf("epoch revision=%d; want %d", got.Tuple.Epoch.Revision, fresh.Epoch.Revision+1)
	}

	// Verify events: epoch state changed to STARTING, session state projected to READY
	if countEvents(t, s, before.Session.ID, "epoch.state_changed") != 2 {
		t.Fatalf("epoch.state_changed count=%d; want 2 (E3 then E5)", countEvents(t, s, before.Session.ID, "epoch.state_changed"))
	}
	if countEvents(t, s, before.Session.ID, "session.state_projected") != 2 {
		t.Fatalf("session.state_projected count=%d; want 2 (UNKNOWN then READY)", countEvents(t, s, before.Session.ID, "session.state_projected"))
	}

	// Verify that a new intent can be recorded on the epoch
	newPin := SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}
	newIntent, err := s.RecordLifecycleEpochThreadIntent(context.Background(), SessionEpochThreadIntentInput{
		Expect: got.Tuple,
		Pin:    newPin,
		At:     time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("new intent record failed: %v", err)
	}
	if !newIntent.Changed || newIntent.Tuple.Epoch.State != "STARTING" {
		t.Fatalf("unexpected new intent: %+v", newIntent)
	}

	// Verify it can be activated with E2
	active, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
		Expect:      newIntent.Tuple,
		Outcome:     SessionEpochThreadStartSucceeded,
		ThreadID:    "thread-fenced-e5",
		ExpectedCWD: "/cwd",
		ReportedCWD: "/cwd",
		Pin:         newPin,
		Now:         time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("new activation failed: %v", err)
	}
	if !active.Changed || active.Tuple.Epoch.State != "ACTIVE" || active.Tuple.Session.State != "ACTIVE" {
		t.Fatalf("unexpected activation after E5: %+v", active)
	}
}

func TestLifecycleEpoch_ObservationFencedZeroThreadRejectsUnsafeOrInvalid(t *testing.T) {
	t.Run("unfenced_when_no_stop_fence", func(t *testing.T) {
		s, before := lifecycleEpochUnknownWithIntentFixture(t, "s-e5-no-fence")
		// binding.stopped_revision is NULL (or not greater than intent revision)
		proof, err := sessionadmission.NewSenderRevocationProof(
			sessionadmission.SenderRevocationSameProcessSlot,
			before.Session.ID, before.Epoch.ID, before.Binding.ID, 999,
		)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), SessionEpochThreadObservationInput{
			Expect:           before,
			Threads:          nil,
			ExpectedCWD:      "/cwd",
			SenderRevocation: proof,
			Now:              time.Now().UTC(),
		})
		if !errors.Is(err, ErrLifecycleConflict) {
			t.Fatalf("err=%v; want ErrLifecycleConflict when proof claims stopped revision missing in DB", err)
		}
		if got.Changed {
			t.Fatal("must not change state without stop fence")
		}
	})

	t.Run("unfenced_when_no_revocation_proof", func(t *testing.T) {
		s, before := lifecycleEpochUnknownWithIntentFixture(t, "s-e5-no-proof")
		stoppedRev := before.Epoch.ThreadStartBindingRevision + 1
		if _, err := s.db.Exec(`UPDATE session_runtime_bindings SET stopped_revision = ?, revision = revision + 1 WHERE id = ?`, stoppedRev, before.Binding.ID); err != nil {
			t.Fatal(err)
		}
		fresh, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}

		// Zero-value revocation proof (valid=false)
		got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), SessionEpochThreadObservationInput{
			Expect:      fresh,
			Threads:     nil,
			ExpectedCWD: "/cwd",
			Now:         time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("observation without proof should succeed as unfenced: %v", err)
		}
		if got.Changed || !got.Unfenced || got.Tuple.Epoch.State != "UNKNOWN" {
			t.Fatalf("want unchanged UNKNOWN with Unfenced=true: got=%+v", got)
		}
	})

	t.Run("conflicts_when_proof_mismatched_stopped_revision", func(t *testing.T) {
		s, before := lifecycleEpochUnknownWithIntentFixture(t, "s-e5-mismatched-rev")
		stoppedRev := before.Epoch.ThreadStartBindingRevision + 1
		if _, err := s.db.Exec(`UPDATE session_runtime_bindings SET stopped_revision = ?, revision = revision + 1 WHERE id = ?`, stoppedRev, before.Binding.ID); err != nil {
			t.Fatal(err)
		}
		fresh, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		// Proof specifies stopped revision 999 != DB stopped_revision
		proof, err := sessionadmission.NewSenderRevocationProof(
			sessionadmission.SenderRevocationSameProcessSlot,
			fresh.Session.ID, fresh.Epoch.ID, fresh.Binding.ID, 999,
		)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), SessionEpochThreadObservationInput{
			Expect:           fresh,
			Threads:          nil,
			ExpectedCWD:      "/cwd",
			SenderRevocation: proof,
			Now:              time.Now().UTC(),
		})
		if !errors.Is(err, ErrLifecycleConflict) {
			t.Fatalf("err=%v; want ErrLifecycleConflict on mismatched stopped revision", err)
		}
		if got.Changed {
			t.Fatal("must not change state")
		}
	})

	t.Run("conflicts_when_binding_not_ready", func(t *testing.T) {
		s, before := lifecycleEpochUnknownWithIntentFixture(t, "s-e5-binding-not-ready")
		stoppedRev := before.Epoch.ThreadStartBindingRevision + 1
		if _, err := s.db.Exec(`UPDATE session_runtime_bindings SET state = 'STOPPED', stopped_revision = ?, revision = revision + 1 WHERE id = ?`, stoppedRev, before.Binding.ID); err != nil {
			t.Fatal(err)
		}
		fresh, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		proof, err := sessionadmission.NewSenderRevocationProof(
			sessionadmission.SenderRevocationSameProcessSlot,
			fresh.Session.ID, fresh.Epoch.ID, fresh.Binding.ID, stoppedRev,
		)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), SessionEpochThreadObservationInput{
			Expect:           fresh,
			Threads:          nil,
			ExpectedCWD:      "/cwd",
			SenderRevocation: proof,
			Now:              time.Now().UTC(),
		})
		if !errors.Is(err, ErrLifecycleConflict) {
			t.Fatalf("err=%v; want ErrLifecycleConflict on non-READY binding", err)
		}
		if got.Changed {
			t.Fatal("must not change state")
		}
	})

	t.Run("conflicts_when_generation_mismatched", func(t *testing.T) {
		s, before := lifecycleEpochUnknownWithIntentFixture(t, "s-e5-gen-mismatch")
		stoppedRev := before.Epoch.ThreadStartBindingRevision + 1
		if _, err := s.db.Exec(`UPDATE session_runtime_bindings SET generation = 'gen-different', stopped_revision = ?, revision = revision + 1 WHERE id = ?`, stoppedRev, before.Binding.ID); err != nil {
			t.Fatal(err)
		}
		fresh, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		proof, err := sessionadmission.NewSenderRevocationProof(
			sessionadmission.SenderRevocationSameProcessSlot,
			fresh.Session.ID, fresh.Epoch.ID, fresh.Binding.ID, stoppedRev,
		)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), SessionEpochThreadObservationInput{
			Expect:           fresh,
			Threads:          nil,
			ExpectedCWD:      "/cwd",
			SenderRevocation: proof,
			Now:              time.Now().UTC(),
		})
		if !errors.Is(err, ErrLifecycleConflict) {
			t.Fatalf("err=%v; want ErrLifecycleConflict on generation mismatch", err)
		}
		if got.Changed {
			t.Fatal("must not change state")
		}
	})

	t.Run("conflicts_when_quarantined", func(t *testing.T) {
		s, before := lifecycleEpochUnknownWithIntentFixture(t, "s-e5-quarantine")
		stoppedRev := before.Epoch.ThreadStartBindingRevision + 1
		if _, err := s.db.Exec(`UPDATE session_runtime_bindings SET stopped_revision = ?, revision = revision + 1 WHERE id = ?`, stoppedRev, before.Binding.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE sessions SET foreign_write = 1 WHERE id = ?`, before.Session.ID); err != nil {
			t.Fatal(err)
		}
		fresh, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		proof, err := sessionadmission.NewSenderRevocationProof(
			sessionadmission.SenderRevocationSameProcessSlot,
			fresh.Session.ID, fresh.Epoch.ID, fresh.Binding.ID, stoppedRev,
		)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), SessionEpochThreadObservationInput{
			Expect:           fresh,
			Threads:          nil,
			ExpectedCWD:      "/cwd",
			SenderRevocation: proof,
			Now:              time.Now().UTC(),
		})
		if !errors.Is(err, ErrLifecycleConflict) {
			t.Fatalf("err=%v; want ErrLifecycleConflict when quarantined", err)
		}
		if got.Changed {
			t.Fatal("must not change state")
		}
	})
}

func TestLifecycleEpoch_ObservationFencedConcurrencyRace(t *testing.T) {
	for i := 0; i < 4; i++ {
		t.Run(fmt.Sprintf("round_%d", i), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "epoch-e5-race.sqlite")
			s1 := openMigrated17Store(t, path)
			defer s1.Close()
			createFixture(t, s1, "s-epoch-e5-race", "READY", "e-epoch-e5-race", "STARTING", "b-epoch-e5-race", "READY")
			before, err := s1.ReadLifecycleTuple(context.Background(), "s-epoch-e5-race")
			if err != nil {
				t.Fatal(err)
			}
			intent := recordLifecycleIntent(t, s1, before, time.Now().UTC())
			unknown, err := s1.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
				Expect:  intent,
				Outcome: SessionEpochThreadStartAmbiguous,
				Now:     time.Now().UTC(),
			})
			if err != nil {
				t.Fatal(err)
			}
			stoppedRev := intent.Epoch.ThreadStartBindingRevision + 1
			if _, err := s1.db.Exec(`UPDATE session_runtime_bindings SET stopped_revision = ?, revision = revision + 1 WHERE id = ?`, stoppedRev, intent.Binding.ID); err != nil {
				t.Fatal(err)
			}

			s2, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s2.Close()

			proof, err := sessionadmission.NewSenderRevocationProof(
				sessionadmission.SenderRevocationSameProcessSlot,
				unknown.Tuple.Session.ID, unknown.Tuple.Epoch.ID, unknown.Tuple.Binding.ID, stoppedRev,
			)
			if err != nil {
				t.Fatal(err)
			}

			ready := make(chan struct{}, 2)
			release := make(chan struct{})
			type outcome struct {
				result SessionEpochThreadObservationResult
				err    error
			}
			results := make(chan outcome, 2)
			var wg sync.WaitGroup
			wg.Add(2)

			for idx, store := range []*Store{s1, s2} {
				go func(idx int, store *Store) {
					defer wg.Done()
					snapshot, snapshotErr := store.ReadLifecycleTuple(context.Background(), "s-epoch-e5-race")
					ready <- struct{}{}
					<-release
					if snapshotErr != nil {
						results <- outcome{err: snapshotErr}
						return
					}
					var in SessionEpochThreadObservationInput
					if idx == 0 {
						// Store 1 attempts fenced E5
						in = SessionEpochThreadObservationInput{
							Expect:           snapshot,
							Threads:          nil,
							ExpectedCWD:      "/cwd",
							SenderRevocation: proof,
							Now:              time.Now().UTC(),
						}
					} else {
						// Store 2 attempts E4 match
						in = SessionEpochThreadObservationInput{
							Expect:      snapshot,
							Threads:     []ObservedSessionThread{{ID: "thread-e4-cand", CWD: "/cwd", Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}}},
							ExpectedCWD: "/cwd",
							Now:         time.Now().UTC(),
						}
					}
					result, err := store.ReconcileSessionEpochThreadObservation(context.Background(), in)
					results <- outcome{result: result, err: err}
				}(idx, store)
			}
			<-ready
			<-ready
			close(release)
			wg.Wait()
			close(results)

			winners, conflicts := 0, 0
			for outcome := range results {
				if outcome.err == nil && outcome.result.Changed {
					winners++
				} else if errors.Is(outcome.err, ErrLifecycleConflict) && !outcome.result.Changed {
					conflicts++
				} else {
					t.Fatalf("unexpected e5 race outcome: %+v", outcome)
				}
			}
			if winners != 1 || conflicts != 1 {
				t.Fatalf("race winners=%d conflicts=%d; want exactly 1 winner and 1 conflict", winners, conflicts)
			}
		})
	}
}

func TestLifecycleEpoch_TerminalBinding_E6(t *testing.T) {
	t.Run("failed_binding_projects_error", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-e6-failed")
		_, err := s.db.Exec(`UPDATE session_runtime_bindings SET state='FAILED', revision=revision+1 WHERE id=?`, before.Binding.ID)
		if err != nil {
			t.Fatal(err)
		}
		expect, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}

		fixedTime := time.Date(2026, 10, 7, 18, 0, 0, 0, time.UTC)
		res, err := s.ReconcileSessionEpochTerminalBinding(context.Background(), SessionEpochTerminalBindingInput{
			Expect: expect,
			Now:    fixedTime,
		})
		if err != nil {
			t.Fatalf("ReconcileSessionEpochTerminalBinding: %v", err)
		}
		if !res.Changed {
			t.Fatal("expected Changed=true")
		}
		if res.Tuple.Epoch.State != "FAILED" {
			t.Fatalf("epoch state = %q; want FAILED", res.Tuple.Epoch.State)
		}
		if res.Tuple.Epoch.Revision != expect.Epoch.Revision+1 {
			t.Fatalf("epoch revision = %d; want %d", res.Tuple.Epoch.Revision, expect.Epoch.Revision+1)
		}
		if !res.Projection.Changed || res.Projection.State != "ERROR" {
			t.Fatalf("projection = %+v; want Changed=true, State=ERROR", res.Projection)
		}
		if res.Tuple.Session.State != "ERROR" {
			t.Fatalf("session state = %q; want ERROR", res.Tuple.Session.State)
		}

		// Verify ended_at in database
		var endedAt sql.NullString
		err = s.db.QueryRow(`SELECT ended_at FROM session_epochs WHERE id=?`, expect.Epoch.ID).Scan(&endedAt)
		if err != nil {
			t.Fatal(err)
		}
		if !endedAt.Valid || endedAt.String != formatSessionTime(fixedTime) {
			t.Fatalf("ended_at = %v; want %s", endedAt, formatSessionTime(fixedTime))
		}

		// Verify exactly 2 events: epoch.state_changed and session.state_projected
		events := readSessionEvents(t, s, before.Session.ID)
		if len(events) != 2 {
			t.Fatalf("got %d events; want exactly 2: %+v", len(events), events)
		}
		if events[0].EventType != "epoch.state_changed" || events[1].EventType != "session.state_projected" {
			t.Fatalf("event types = [%s, %s]; want [epoch.state_changed, session.state_projected]", events[0].EventType, events[1].EventType)
		}
	})

	t.Run("deleted_binding_workspace_null_projects_deleted", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-e6-del-null")
		// ensure workspace_volume_id is null
		_, err := s.db.Exec(`UPDATE sessions SET workspace_volume_id=NULL WHERE id=?`, before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.db.Exec(`UPDATE session_runtime_bindings SET state='DELETED', revision=revision+1 WHERE id=?`, before.Binding.ID)
		if err != nil {
			t.Fatal(err)
		}
		expect, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !expect.Session.WorkspaceVolumeNull {
			t.Fatal("expected workspace_volume_id IS NULL")
		}

		fixedTime := time.Date(2026, 10, 7, 18, 5, 0, 0, time.UTC)
		res, err := s.ReconcileSessionEpochTerminalBinding(context.Background(), SessionEpochTerminalBindingInput{
			Expect: expect,
			Now:    fixedTime,
		})
		if err != nil {
			t.Fatalf("ReconcileSessionEpochTerminalBinding: %v", err)
		}
		if res.Tuple.Epoch.State != "FAILED" {
			t.Fatalf("epoch state = %q; want FAILED", res.Tuple.Epoch.State)
		}
		if res.Projection.State != "DELETED" || res.Tuple.Session.State != "DELETED" {
			t.Fatalf("projected state = %q; want DELETED", res.Projection.State)
		}

		var endedAt sql.NullString
		err = s.db.QueryRow(`SELECT ended_at FROM session_epochs WHERE id=?`, expect.Epoch.ID).Scan(&endedAt)
		if err != nil {
			t.Fatal(err)
		}
		if !endedAt.Valid || endedAt.String != formatSessionTime(fixedTime) {
			t.Fatalf("ended_at = %v; want %s", endedAt, formatSessionTime(fixedTime))
		}
	})

	t.Run("deleted_binding_workspace_present_projects_error", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-e6-del-ws")
		// ensure workspace_volume_id is present
		_, err := s.db.Exec(`UPDATE sessions SET workspace_volume_id='pool:vol-1' WHERE id=?`, before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.db.Exec(`UPDATE session_runtime_bindings SET state='DELETED', revision=revision+1 WHERE id=?`, before.Binding.ID)
		if err != nil {
			t.Fatal(err)
		}
		expect, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		if expect.Session.WorkspaceVolumeNull {
			t.Fatal("expected workspace_volume_id NOT NULL")
		}

		res, err := s.ReconcileSessionEpochTerminalBinding(context.Background(), SessionEpochTerminalBindingInput{
			Expect: expect,
			Now:    time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("ReconcileSessionEpochTerminalBinding: %v", err)
		}
		if res.Tuple.Epoch.State != "FAILED" {
			t.Fatalf("epoch state = %q; want FAILED", res.Tuple.Epoch.State)
		}
		if res.Projection.State != "ERROR" || res.Tuple.Session.State != "ERROR" {
			t.Fatalf("projected state = %q; want ERROR", res.Projection.State)
		}
	})

	t.Run("active_epoch_preserves_thread_and_pin", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-e6-active")
		withIntent := recordLifecycleIntent(t, s, before, time.Now().UTC())
		act, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
			Expect:      withIntent,
			Outcome:     SessionEpochThreadStartSucceeded,
			ThreadID:    "thread-active-e6",
			ExpectedCWD: "/workspace",
			ReportedCWD: "/workspace",
			Pin:         SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"},
			Now:         time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("activate: %v", err)
		}
		if act.Tuple.Epoch.State != "ACTIVE" {
			t.Fatalf("epoch state = %q; want ACTIVE", act.Tuple.Epoch.State)
		}

		// Binding transitions to FAILED
		_, err = s.db.Exec(`UPDATE session_runtime_bindings SET state='FAILED', revision=revision+1 WHERE id=?`, act.Tuple.Binding.ID)
		if err != nil {
			t.Fatal(err)
		}
		expect, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}

		res, err := s.ReconcileSessionEpochTerminalBinding(context.Background(), SessionEpochTerminalBindingInput{
			Expect: expect,
			Now:    time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("ReconcileSessionEpochTerminalBinding: %v", err)
		}
		if res.Tuple.Epoch.State != "FAILED" {
			t.Fatalf("epoch state = %q; want FAILED", res.Tuple.Epoch.State)
		}
		if res.Tuple.Epoch.ProviderThreadID != "thread-active-e6" {
			t.Fatalf("provider_thread_id = %q; want preserved thread-active-e6", res.Tuple.Epoch.ProviderThreadID)
		}
		if res.Tuple.Epoch.ThreadModelProvider != "openai" || res.Tuple.Epoch.ThreadModel != "gpt-test" {
			t.Fatalf("pin not preserved: %+v", res.Tuple.Epoch)
		}
		if res.Tuple.Session.State != "ERROR" {
			t.Fatalf("session state = %q; want ERROR", res.Tuple.Session.State)
		}
	})

	t.Run("unknown_epoch_transitions_to_failed", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-e6-unknown")
		withIntent := recordLifecycleIntent(t, s, before, time.Now().UTC())
		amb, err := s.ResolveSessionEpochThreadStart(context.Background(), SessionEpochThreadStartInput{
			Expect:  withIntent,
			Outcome: SessionEpochThreadStartAmbiguous,
			Now:     time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("resolve ambiguous: %v", err)
		}
		if amb.Tuple.Epoch.State != "UNKNOWN" {
			t.Fatalf("epoch state = %q; want UNKNOWN", amb.Tuple.Epoch.State)
		}

		// Binding transitions to FAILED
		_, err = s.db.Exec(`UPDATE session_runtime_bindings SET state='FAILED', revision=revision+1 WHERE id=?`, amb.Tuple.Binding.ID)
		if err != nil {
			t.Fatal(err)
		}
		expect, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}

		res, err := s.ReconcileSessionEpochTerminalBinding(context.Background(), SessionEpochTerminalBindingInput{
			Expect: expect,
			Now:    time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("ReconcileSessionEpochTerminalBinding: %v", err)
		}
		if res.Tuple.Epoch.State != "FAILED" {
			t.Fatalf("epoch state = %q; want FAILED", res.Tuple.Epoch.State)
		}
		if res.Tuple.Session.State != "ERROR" {
			t.Fatalf("session state = %q; want ERROR", res.Tuple.Session.State)
		}
	})
}

func TestLifecycleEpoch_TerminalBinding_RejectsUnsafeOrInvalid(t *testing.T) {
	// 1. Non-terminal binding states
	for _, bState := range []string{"READY", "STOPPED", "CREATING", "STARTING", "UNKNOWN", "ALLOCATING"} {
		t.Run("non_terminal_binding_"+bState, func(t *testing.T) {
			s, before := lifecycleEpochFixture(t, "s-e6-guard-b-"+bState)
			if bState != "READY" {
				_, err := s.db.Exec(`UPDATE session_runtime_bindings SET state=?, revision=revision+1 WHERE id=?`, bState, before.Binding.ID)
				if err != nil {
					t.Fatal(err)
				}
			}
			tuple, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.ReconcileSessionEpochTerminalBinding(context.Background(), SessionEpochTerminalBindingInput{
				Expect: tuple,
				Now:    time.Now().UTC(),
			})
			if !errors.Is(err, ErrLifecycleConflict) {
				t.Fatalf("err = %v; want ErrLifecycleConflict for binding in %s", err, bState)
			}
		})
	}

	// 2. Epoch already STOPPED
	t.Run("epoch_already_stopped", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-e6-guard-stopped")
		_, err := s.db.Exec(`UPDATE session_epochs SET state='STOPPED', revision=revision+1 WHERE id=?`, before.Epoch.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.db.Exec(`UPDATE session_runtime_bindings SET state='FAILED', revision=revision+1 WHERE id=?`, before.Binding.ID)
		if err != nil {
			t.Fatal(err)
		}
		tuple, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.ReconcileSessionEpochTerminalBinding(context.Background(), SessionEpochTerminalBindingInput{
			Expect: tuple,
			Now:    time.Now().UTC(),
		})
		if !errors.Is(err, ErrLifecycleConflict) {
			t.Fatalf("err = %v; want ErrLifecycleConflict for STOPPED epoch", err)
		}
	})

	// 3. Epoch already FAILED (idempotent)
	t.Run("epoch_already_failed_idempotent", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-e6-guard-failed-idempotent")
		_, err := s.db.Exec(`UPDATE session_runtime_bindings SET state='FAILED', revision=revision+1 WHERE id=?`, before.Binding.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.db.Exec(`UPDATE session_epochs SET state='FAILED', ended_at='2026-10-07T18:00:00Z', revision=revision+1 WHERE id=?`, before.Epoch.ID)
		if err != nil {
			t.Fatal(err)
		}
		tuple, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		res, err := s.ReconcileSessionEpochTerminalBinding(context.Background(), SessionEpochTerminalBindingInput{
			Expect: tuple,
			Now:    time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("unexpected err for repeated FAILED: %v", err)
		}
		if res.Changed {
			t.Fatal("expected Changed=false for already FAILED epoch")
		}
	})

	// 4. Login fence present -> E6 SUCCEEDS per spec line 904
	t.Run("login_fence_present_permits_e6", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-e6-guard-fence")
		_, err := s.db.Exec(`UPDATE session_epochs SET login_fence_generation=?, login_fence_vmid=?, login_fence_binding_revision=? WHERE id=?`,
			before.Binding.Generation, before.Binding.VMID, before.Binding.Revision, before.Epoch.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.db.Exec(`UPDATE session_runtime_bindings SET state='FAILED', revision=revision+1 WHERE id=?`, before.Binding.ID)
		if err != nil {
			t.Fatal(err)
		}
		tuple, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		res, err := s.ReconcileSessionEpochTerminalBinding(context.Background(), SessionEpochTerminalBindingInput{
			Expect: tuple,
			Now:    time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("ReconcileSessionEpochTerminalBinding with fence: %v", err)
		}
		if res.Tuple.Epoch.State != "FAILED" {
			t.Fatalf("epoch state = %q; want FAILED", res.Tuple.Epoch.State)
		}
	})

	// 5. Epoch quarantined -> E6 SUCCEEDS per spec line 1099
	t.Run("quarantined_permits_e6", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-e6-guard-quarantine")
		_, err := s.db.Exec(`UPDATE session_epochs SET foreign_write=1, revision=revision+1 WHERE id=?`, before.Epoch.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.db.Exec(`UPDATE session_runtime_bindings SET state='FAILED', revision=revision+1 WHERE id=?`, before.Binding.ID)
		if err != nil {
			t.Fatal(err)
		}
		tuple, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		res, err := s.ReconcileSessionEpochTerminalBinding(context.Background(), SessionEpochTerminalBindingInput{
			Expect: tuple,
			Now:    time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("ReconcileSessionEpochTerminalBinding with quarantine: %v", err)
		}
		if res.Tuple.Epoch.State != "FAILED" {
			t.Fatalf("epoch state = %q; want FAILED", res.Tuple.Epoch.State)
		}
	})

	// 6. Tuple mismatch -> ErrLifecycleConflict
	t.Run("tuple_mismatch", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-e6-guard-mismatch")
		_, err := s.db.Exec(`UPDATE session_runtime_bindings SET state='FAILED', revision=revision+1 WHERE id=?`, before.Binding.ID)
		if err != nil {
			t.Fatal(err)
		}
		// Expect carries stale revision
		_, err = s.ReconcileSessionEpochTerminalBinding(context.Background(), SessionEpochTerminalBindingInput{
			Expect: before,
			Now:    time.Now().UTC(),
		})
		if !errors.Is(err, ErrLifecycleConflict) {
			t.Fatalf("err = %v; want ErrLifecycleConflict on stale expect tuple", err)
		}
	})
}

func TestLifecycleEpoch_TerminalBinding_ConcurrencyRace(t *testing.T) {
	for round := 0; round < 3; round++ {
		t.Run(fmt.Sprintf("round_%d", round), func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "e6-race.sqlite")
			s1 := openMigrated17Store(t, dbPath)
			defer s1.Close()
			sessionID := fmt.Sprintf("s-e6-race-%d", round)
			createFixture(t, s1, sessionID, "READY", "e-"+sessionID, "STARTING", "b-"+sessionID, "READY")
			_, err := s1.db.Exec(`UPDATE session_runtime_bindings SET state='FAILED', revision=revision+1 WHERE session_id=?`, sessionID)
			if err != nil {
				t.Fatal(err)
			}

			s2, err := Open(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer s2.Close()

			snap1, err := s1.ReadLifecycleTuple(context.Background(), sessionID)
			if err != nil {
				t.Fatal(err)
			}

			type outcome struct {
				result SessionEpochThreadTransitionResult
				err    error
			}
			results := make(chan outcome, 2)
			ready := make(chan struct{}, 2)
			release := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(2)

			for _, store := range []*Store{s1, s2} {
				go func(store *Store) {
					defer wg.Done()
					ready <- struct{}{}
					<-release
					res, err := store.ReconcileSessionEpochTerminalBinding(context.Background(), SessionEpochTerminalBindingInput{
						Expect: snap1,
						Now:    time.Now().UTC(),
					})
					results <- outcome{result: res, err: err}
				}(store)
			}
			<-ready
			<-ready
			close(release)
			wg.Wait()
			close(results)

			winners, conflicts := 0, 0
			for out := range results {
				if out.err == nil && out.result.Changed {
					winners++
				} else if errors.Is(out.err, ErrLifecycleConflict) && !out.result.Changed {
					conflicts++
				} else {
					t.Fatalf("unexpected outcome: %+v", out)
				}
			}
			if winners != 1 || conflicts != 1 {
				t.Fatalf("winners=%d conflicts=%d; want 1 winner and 1 conflict", winners, conflicts)
			}
		})
	}
}

func TestLifecycleEpoch_StartupConversion(t *testing.T) {
	t.Run("convert_single_startup_intent", func(t *testing.T) {
		s, before := lifecycleEpochFixture(t, "s-startup-single")
		withIntent := recordLifecycleIntent(t, s, before, time.Now().UTC())

		fixedTime := time.Date(2026, 10, 7, 18, 10, 0, 0, time.UTC)
		res, err := s.ConvertSessionEpochStartupIntent(context.Background(), SessionEpochStartupConversionInput{
			Expect: withIntent,
			Now:    fixedTime,
		})
		if err != nil {
			t.Fatalf("ConvertSessionEpochStartupIntent: %v", err)
		}
		if !res.Changed {
			t.Fatal("expected Changed=true")
		}
		if res.Tuple.Epoch.State != "UNKNOWN" {
			t.Fatalf("epoch state = %q; want UNKNOWN", res.Tuple.Epoch.State)
		}
		if res.Tuple.Session.State != "UNKNOWN" || !res.Projection.Changed || res.Projection.State != "UNKNOWN" {
			t.Fatalf("projection = %+v; want UNKNOWN", res.Projection)
		}

		// Idempotent: second call with updated tuple returns unchanged
		repeat, err := s.ConvertSessionEpochStartupIntent(context.Background(), SessionEpochStartupConversionInput{
			Expect: res.Tuple,
			Now:    fixedTime,
		})
		if err != nil {
			t.Fatalf("repeat ConvertSessionEpochStartupIntent: %v", err)
		}
		if repeat.Changed {
			t.Fatal("expected Changed=false for repeat startup conversion")
		}
		if repeat.Tuple.Epoch.State != "UNKNOWN" {
			t.Fatalf("epoch state = %q; want UNKNOWN", repeat.Tuple.Epoch.State)
		}
	})

	t.Run("convert_all_startup_epochs", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "startup-all.sqlite")
		s := openMigrated17Store(t, dbPath)
		defer s.Close()

		// 3 sessions:
		// 1: STARTING with intent
		createFixture(t, s, "s-start-1", "READY", "e-start-1", "STARTING", "b-start-1", "READY")
		t1, _ := s.ReadLifecycleTuple(context.Background(), "s-start-1")
		recordLifecycleIntent(t, s, t1, time.Now().UTC())

		// 2: STARTING with intent
		createFixture(t, s, "s-start-2", "READY", "e-start-2", "STARTING", "b-start-2", "READY")
		t2, _ := s.ReadLifecycleTuple(context.Background(), "s-start-2")
		recordLifecycleIntent(t, s, t2, time.Now().UTC())

		// 3: STARTING without intent
		createFixture(t, s, "s-start-3", "READY", "e-start-3", "STARTING", "b-start-3", "READY")

		// First conversion pass
		results, err := s.ConvertAllStartupSessionEpochs(context.Background(), time.Now().UTC())
		if err != nil {
			t.Fatalf("ConvertAllStartupSessionEpochs: %v", err)
		}
		if len(results) != 2 {
			t.Fatalf("got %d conversions; want exactly 2", len(results))
		}

		// Verify sessions 1 and 2 are UNKNOWN
		post1, err := s.ReadLifecycleTuple(context.Background(), "s-start-1")
		if err != nil || post1.Epoch.State != "UNKNOWN" || post1.Session.State != "UNKNOWN" {
			t.Fatalf("session 1 = %+v; want UNKNOWN", post1)
		}
		post2, err := s.ReadLifecycleTuple(context.Background(), "s-start-2")
		if err != nil || post2.Epoch.State != "UNKNOWN" || post2.Session.State != "UNKNOWN" {
			t.Fatalf("session 2 = %+v; want UNKNOWN", post2)
		}

		// Verify session 3 is still STARTING
		post3, err := s.ReadLifecycleTuple(context.Background(), "s-start-3")
		if err != nil || post3.Epoch.State != "STARTING" || post3.Session.State != "READY" {
			t.Fatalf("session 3 = %+v; want STARTING/READY", post3)
		}

		// Second conversion pass: exactly 0 converted (idempotent across restarts)
		secondResults, err := s.ConvertAllStartupSessionEpochs(context.Background(), time.Now().UTC())
		if err != nil {
			t.Fatalf("second ConvertAllStartupSessionEpochs: %v", err)
		}
		if len(secondResults) != 0 {
			t.Fatalf("second pass got %d conversions; want 0", len(secondResults))
		}
	})
}
