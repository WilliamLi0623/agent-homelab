package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

// Regression tests for the independent internal/store audit (AUDIT-STORE,
// findings 1-10). Each test fails on the audited base for the auditor's reason
// and carries a positive control.

func auditStorePath(t *testing.T, db *Store) string {
	t.Helper()
	var seq int
	var name, path string
	if err := db.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	return path
}

func auditReopen(t *testing.T, db *Store) *Store {
	t.Helper()
	path := auditStorePath(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	return reopened
}

// Finding 1 (P1): every effect-acquisition path refuses an attempt whose
// latest state is UNKNOWN, after a restart, while active controls succeed.
func TestAuditFixUnknownAttemptFencesFreshExecution(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	key := strings.Repeat("e", 64)
	pin := func(t *testing.T, db *Store, s workerprotocol.Spec) {
		t.Helper()
		if _, _, err := db.PinExecutionInput(ctx, s, "initial", "key-1", key); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(t *testing.T, db *Store, s workerprotocol.Spec) {
		t.Helper()
		if _, _, err := db.ClaimCapacity(ctx, CapacityClaimRequest{TaskID: s.TaskID, AttemptID: s.AttemptID, Generation: "gen", Priority: 1}); err != nil {
			t.Fatal(err)
		}
	}
	settledInitial := func(t *testing.T, db *Store, s workerprotocol.Spec) {
		t.Helper()
		one := startProtocol(t, db, s)
		if err := db.SettleExecutionTurn(ctx, successReceipt(one)); err != nil {
			t.Fatal(err)
		}
	}
	cells := []struct {
		name    string
		prepare func(*testing.T, *Store, workerprotocol.Spec)
		act     func(*Store, workerprotocol.Spec) error
	}{
		{"preflight", nil, func(db *Store, s workerprotocol.Spec) error {
			return db.CheckExecutionAdmission(ctx, s.TaskID, s.AttemptID)
		}},
		{"pin_input", nil, func(db *Store, s workerprotocol.Spec) error {
			_, _, err := db.PinExecutionInput(ctx, s, "initial", "key-1", key)
			return err
		}},
		{"capacity_claim", pin, func(db *Store, s workerprotocol.Spec) error {
			_, _, err := db.ClaimCapacity(ctx, CapacityClaimRequest{TaskID: s.TaskID, AttemptID: s.AttemptID, Generation: "gen", Priority: 1})
			return err
		}},
		{"capacity_clone", func(t *testing.T, db *Store, s workerprotocol.Spec) { pin(t, db, s); claim(t, db, s) }, func(db *Store, s workerprotocol.Spec) error {
			return db.BeginCapacityMutation(ctx, s.TaskID, s.AttemptID, "CLONE")
		}},
		{"create", pin, func(db *Store, s workerprotocol.Spec) error {
			_, _, err := db.BeginExecutionCreate(ctx, s.TaskID, s.AttemptID, "k3s", "job-unknown")
			return err
		}},
		{"initial_turn", func(t *testing.T, db *Store, s workerprotocol.Spec) {
			pin(t, db, s)
			if _, _, err := db.RecordExecutionHandle(ctx, s.TaskID, s.AttemptID, "k3s", "job-name", "CREATED"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.PinExecutionTarget(ctx, s.TaskID, s.AttemptID, "job-name", "job-uid", "pod-name", "pod-uid"); err != nil {
				t.Fatal(err)
			}
		}, func(db *Store, s workerprotocol.Spec) error {
			_, _, err := db.BeginInitialTurn(ctx, s.TaskID, s.AttemptID)
			return err
		}},
		{"subsequent_turn", settledInitial, func(db *Store, s workerprotocol.Spec) error {
			_, err := db.BeginExecutionTurn(ctx, s.TaskID, s.AttemptID, 1, "follow-up")
			return err
		}},
		{"seal", settledInitial, func(db *Store, s workerprotocol.Spec) error {
			_, _, err := db.BeginExecutionSeal(ctx, s.TaskID, s.AttemptID, 1)
			return err
		}},
	}
	for _, cell := range cells {
		for _, unknown := range []bool{false, true} {
			name := cell.name + "/active_control"
			if unknown {
				name = cell.name + "/unknown"
			}
			t.Run(name, func(t *testing.T) {
				db, s := protocolFixture(t)
				if cell.prepare != nil {
					cell.prepare(t, db, s)
				}
				if unknown {
					if _, err := db.db.Exec(`UPDATE task_attempts SET state='UNKNOWN' WHERE id=?`, s.AttemptID); err != nil {
						t.Fatal(err)
					}
				}
				db = auditReopen(t, db)
				err := cell.act(db, s)
				if !unknown {
					if err != nil {
						t.Fatalf("active control refused: %v", err)
					}
					return
				}
				if !errors.Is(err, ErrAttemptRequiresReconciliation) {
					t.Fatalf("UNKNOWN attempt admitted to fresh execution: err=%v", err)
				}
			})
		}
	}
}

// Finding 1: settlement of evidence for an operation that was already issued
// stays available while the attempt is UNKNOWN (evidence-only recovery).
func TestAuditFixUnknownAttemptKeepsEvidenceSettlement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, s := protocolFixture(t)
	one := startProtocol(t, db, s)
	if _, err := db.db.Exec(`UPDATE task_attempts SET state='UNKNOWN' WHERE id=?`, s.AttemptID); err != nil {
		t.Fatal(err)
	}
	db = auditReopen(t, db)
	if err := db.SettleExecutionTurn(ctx, successReceipt(one)); err != nil {
		t.Fatalf("evidence settlement refused for UNKNOWN attempt: %v", err)
	}
	if _, _, err := db.BeginExecutionSeal(ctx, s.TaskID, s.AttemptID, 1); !errors.Is(err, ErrAttemptRequiresReconciliation) {
		t.Fatalf("seal admitted after evidence settlement: %v", err)
	}
}

// Finding 1: an existing capacity claim is read back unchanged for an UNKNOWN
// attempt (it acquires nothing), while every clone/start stays fenced.
func TestAuditFixUnknownAttemptReadsBackExistingClaimOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, s := protocolFixture(t)
	if _, _, err := db.PinExecutionInput(ctx, s, "initial", "key-1", strings.Repeat("e", 64)); err != nil {
		t.Fatal(err)
	}
	request := CapacityClaimRequest{TaskID: s.TaskID, AttemptID: s.AttemptID, Generation: "gen", Priority: 1}
	first, created, err := db.ClaimCapacity(ctx, request)
	if err != nil || !created {
		t.Fatal(created, err)
	}
	if _, err := db.db.Exec(`UPDATE task_attempts SET state='UNKNOWN' WHERE id=?`, s.AttemptID); err != nil {
		t.Fatal(err)
	}
	db = auditReopen(t, db)
	again, created, err := db.ClaimCapacity(ctx, request)
	if err != nil || created || again.VMID != first.VMID {
		t.Fatalf("existing claim readback = %+v created=%v err=%v", again, created, err)
	}
	if err := db.BeginCapacityMutation(ctx, s.TaskID, s.AttemptID, "CLONE"); !errors.Is(err, ErrAttemptRequiresReconciliation) {
		t.Fatalf("clone admitted for UNKNOWN attempt: %v", err)
	}
}

// auditSettledStartTail drives a latest-schema binding through clone, config
// and a successful start settled with KeepTail (STARTING/start + tail).
func auditSettledStartTail(t *testing.T, s *Store) BindingTuple {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	cur := createTestBinding(t, s, "binding-tail", 4001, "generation-1")
	clone, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: cur.ID, Expect: cur, NewState: "CREATING", NewPendingOperation: "create", Kind: "clone", TaskExpectation: fixtureTaskExpectation(cur, "clone", 3900), Now: now})
	if err != nil {
		t.Fatal(err)
	}
	upid := fixtureTaskUPID("clone", cur.VMID, 3900)
	if clone, err = s.RecordBindingTaskUPID(ctx, cur.ID, clone.OpID, upid, now); err != nil {
		t.Fatal(err)
	}
	if cur, err = s.SettleBindingIssuance(ctx, SettleInput{BindingID: cur.ID, OpID: clone.OpID, Expect: clone, Evidence: fixtureTaskEvidence(t, clone, "clone", upid), NewState: "CREATING", NewPendingOperation: "create", Now: now}); err != nil {
		t.Fatal(err)
	}
	config, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: cur.ID, Expect: cur, NewState: "CREATING", NewPendingOperation: "create", Kind: "config", TaskExpectation: fixtureTaskExpectation(cur, "config", 3900), Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if cur, err = s.SettleBindingIssuance(ctx, SettleInput{BindingID: cur.ID, OpID: config.OpID, Expect: config, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewState: "STARTING", NewPendingOperation: "start", Now: now}); err != nil {
		t.Fatal(err)
	}
	start, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: cur.ID, Expect: cur, NewState: "STARTING", NewPendingOperation: "start", Kind: "start", TaskExpectation: fixtureTaskExpectation(cur, "start", 3900), Now: now})
	if err != nil {
		t.Fatal(err)
	}
	upid = fixtureTaskUPID("start", cur.VMID, 3900)
	if start, err = s.RecordBindingTaskUPID(ctx, cur.ID, start.OpID, upid, now); err != nil {
		t.Fatal(err)
	}
	tail, err := s.SettleBindingIssuance(ctx, SettleInput{BindingID: cur.ID, OpID: start.OpID, Expect: start, Evidence: fixtureTaskEvidence(t, start, "start", upid), NewState: "STARTING", NewPendingOperation: "start", KeepTail: true, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	return tail
}

func auditStartTailUnknown(t *testing.T) (*Store, BindingTuple) {
	t.Helper()
	s := newTestStore(t)
	tail := auditSettledStartTail(t, s)
	if err := s.PrepareSessionStartup(context.Background(), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	s = auditReopen(t, s)
	current, err := s.ReadBindingTuple(context.Background(), tail.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.State != "UNKNOWN" || current.PendingOperation != "start" || current.OpID != "" || current.TailOpID != tail.TailOpID {
		t.Fatalf("fixture is not UNKNOWN/start with a retained tail: %+v", current)
	}
	return s, current
}

// Finding 2 (P1): no new issuance may discard a settled start tail. Only the
// manager's separately validated stop over that start tail is admitted.
func TestAuditFixOpenCannotDiscardSettledTail(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, kind := range []string{"start", "config", "clone", "destroy"} {
		t.Run(kind, func(t *testing.T) {
			s, current := auditStartTailUnknown(t)
			pending := map[string]string{"start": "start", "config": "create", "clone": "create", "destroy": "delete"}[kind]
			if _, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: current.ID, Expect: current, Kind: kind, NewState: "UNKNOWN", NewPendingOperation: pending, TaskExpectation: fixtureTaskExpectation(current, kind, 3900), Now: time.Now().UTC()}); err == nil {
				t.Fatalf("%s opened over a settled start tail", kind)
			}
			after, err := s.ReadBindingTuple(ctx, current.ID)
			if err != nil || after != current {
				t.Fatalf("refused open changed the tuple: %+v -> %+v (%v)", current, after, err)
			}
			if err := s.ValidateBindingTail(ctx, after); err != nil {
				t.Fatalf("tail no longer validates: %v", err)
			}
		})
	}
	t.Run("stop_control", func(t *testing.T) {
		s, current := auditStartTailUnknown(t)
		opened, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: current.ID, Expect: current, Kind: "stop", NewState: "UNKNOWN", NewPendingOperation: "stop", TaskExpectation: fixtureTaskExpectation(current, "stop", 3900), Now: time.Now().UTC()})
		if err != nil || opened.OpKind != "stop" {
			t.Fatalf("validated stop over a settled start tail refused: %+v %v", opened, err)
		}
	})
	t.Run("forged_expect_tail", func(t *testing.T) {
		s, current := auditStartTailUnknown(t)
		forged := current
		forged.TailOpID = ""
		if _, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: current.ID, Expect: forged, Kind: "stop", NewState: "UNKNOWN", NewPendingOperation: "stop", TaskExpectation: fixtureTaskExpectation(current, "stop", 3900), Now: time.Now().UTC()}); !errors.Is(err, ErrIssuanceConflict) {
			t.Fatalf("issuance accepted a tuple without the current tail: %v", err)
		}
	})
}

// Finding 3 (P1): quarantine of the binding, its Session or its epoch fences
// bootstrap admission and advancement.
func TestAuditFixBootstrapQuarantineAdmission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	evidence := SessionBootstrapEvidence{SHA256: strings.Repeat("a", 64)}
	for _, target := range []string{"control", "binding", "session", "epoch"} {
		t.Run(target, func(t *testing.T) {
			s := newTestStore(t)
			b := createTestBinding(t, s, "binding-q", 4011, "gen-q")
			quarantine := map[string]string{
				"binding": `UPDATE session_runtime_bindings SET foreign_write=1,revision=revision+1 WHERE id=?`,
				"session": `UPDATE sessions SET foreign_write=1,revision=revision+1 WHERE id=(SELECT session_id FROM session_runtime_bindings WHERE id=?)`,
				"epoch":   `UPDATE session_epochs SET foreign_write=1,revision=revision+1 WHERE id=(SELECT epoch_id FROM session_runtime_bindings WHERE id=?)`,
			}
			if q := quarantine[target]; q != "" {
				if _, err := s.db.Exec(q, b.ID); err != nil {
					t.Fatal(err)
				}
			}
			cp, claimed, err := s.BeginSessionBootstrapStage(ctx, b.ID, b.Generation, SessionBootstrapIsolation)
			if target == "control" {
				if err != nil || !claimed || cp.Status != SessionBootstrapIntent {
					t.Fatalf("control claim refused: %+v %v %v", cp, claimed, err)
				}
				if err := s.CompleteSessionBootstrapStage(ctx, b.ID, b.Generation, SessionBootstrapIsolation, SessionBootstrapIntent, evidence); err != nil {
					t.Fatalf("control completion refused: %v", err)
				}
				return
			}
			if err == nil || claimed {
				t.Fatalf("quarantined %s granted a fresh bootstrap stage: claimed=%v err=%v", target, claimed, err)
			}
			if _, err := s.GetSessionBootstrapStage(ctx, b.ID, b.Generation, SessionBootstrapIsolation); !errors.Is(err, ErrSessionBootstrapNotFound) {
				t.Fatalf("refused claim left a checkpoint: %v", err)
			}
		})
	}
	t.Run("completion_after_quarantine", func(t *testing.T) {
		s := newTestStore(t)
		b := createTestBinding(t, s, "binding-qc", 4012, "gen-qc")
		if _, _, err := s.BeginSessionBootstrapStage(ctx, b.ID, b.Generation, SessionBootstrapIsolation); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE sessions SET foreign_write=1,revision=revision+1 WHERE id=?`, b.SessionID); err != nil {
			t.Fatal(err)
		}
		if err := s.CompleteSessionBootstrapStage(ctx, b.ID, b.Generation, SessionBootstrapIsolation, SessionBootstrapIntent, evidence); err == nil {
			t.Fatal("quarantined Session advanced a bootstrap stage")
		}
		if err := s.MarkSessionBootstrapStageUnknown(ctx, b.ID, b.Generation, SessionBootstrapIsolation, SessionBootstrapIntent); err != nil {
			t.Fatalf("fail-closed UNKNOWN record refused: %v", err)
		}
	})
}

// Finding 3: replacement cutover refuses a quarantined owning Session or epoch.
func TestAuditFixCutoverRefusesQuarantinedSessionOrEpoch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, target := range []string{"session", "epoch"} {
		t.Run(target, func(t *testing.T) {
			s := newStoppedReplacementStore(t, filepath.Join(t.TempDir(), "replacement.sqlite"))
			t.Cleanup(func() { _ = s.Close() })
			if err := s.BeginSessionRuntimeReplacement(ctx, replacementIntent("gen-1", "gen-2")); err != nil {
				t.Fatal(err)
			}
			issueReplacementThroughDestroyRequest(t, s, "binding-1", "gen-2", 4005, "pool:subvol-4005-disk-0")
			settleReplacementDestroy(t, s, "binding-1", "gen-2")
			q := map[string]string{"session": `UPDATE sessions SET foreign_write=1,revision=revision+1 WHERE id='session-1'`, "epoch": `UPDATE session_epochs SET foreign_write=1,revision=revision+1 WHERE id='epoch-1'`}[target]
			if _, err := s.db.Exec(q); err != nil {
				t.Fatal(err)
			}
			if err := s.CompleteSessionRuntimeReplacement(ctx, "binding-1", "gen-1", "gen-2", time.Now().UTC()); !errors.Is(err, ErrIssuanceQuarantined) {
				t.Fatalf("cutover of a quarantined %s = %v; want quarantine refusal", target, err)
			}
			var workspace string
			if err := s.db.QueryRow(`SELECT workspace_volume_id FROM sessions WHERE id='session-1'`).Scan(&workspace); err != nil || workspace != "pool:subvol-4002-disk-1" {
				t.Fatalf("quarantined Session workspace moved: %q %v", workspace, err)
			}
			binding, err := s.ReadBindingTuple(ctx, "binding-1")
			if err != nil || binding.Generation != "gen-1" {
				t.Fatalf("binding cut over: %+v %v", binding, err)
			}
		})
	}
}

// Finding 3: the retained legacy epoch-thread methods respect quarantine.
func TestAuditFixLegacyThreadQuarantineAdmission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pin := SessionThreadPin{ModelProvider: "provider", Model: "model", Effort: "high"}
	for _, target := range []string{"control", "session", "epoch"} {
		t.Run(target, func(t *testing.T) {
			s := newTestStore(t)
			b := createTestBinding(t, s, "binding-th", 4013, "gen-th")
			if err := s.RecordSessionEpochThreadIntent(ctx, b.SessionID, b.EpochID, pin, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			q := map[string]string{"session": `UPDATE sessions SET foreign_write=1,revision=revision+1 WHERE id=?`, "epoch": `UPDATE session_epochs SET foreign_write=1,revision=revision+1 WHERE id=?`}[target]
			if q != "" {
				arg := b.SessionID
				if target == "epoch" {
					arg = b.EpochID
				}
				if _, err := s.db.Exec(q, arg); err != nil {
					t.Fatal(err)
				}
			}
			err := s.ActivateSessionEpochThread(ctx, b.SessionID, b.EpochID, "thread-1")
			if target == "control" {
				if err != nil {
					t.Fatalf("control activation refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("quarantined %s activated its epoch thread", target)
			}
			thread, err := s.GetSessionEpochThread(ctx, b.SessionID, b.EpochID)
			if err != nil || thread.State == "ACTIVE" || thread.ProviderThreadID != "" {
				t.Fatalf("quarantined epoch advanced: %+v %v", thread, err)
			}
		})
	}
	t.Run("intent_on_quarantined_epoch", func(t *testing.T) {
		s := newTestStore(t)
		b := createTestBinding(t, s, "binding-ti", 4014, "gen-ti")
		if _, err := s.db.Exec(`UPDATE session_epochs SET foreign_write=1,revision=revision+1 WHERE id=?`, b.EpochID); err != nil {
			t.Fatal(err)
		}
		if err := s.RecordSessionEpochThreadIntent(ctx, b.SessionID, b.EpochID, pin, time.Now().UTC()); err == nil {
			t.Fatal("quarantined epoch accepted a fresh thread intent")
		}
	})
}

// Finding 4 (P1): replacement SQL cannot drop durable Session fences, with
// recursive triggers off (the default of an independent writer) and on.
func TestAuditFixReplacementSQLCannotDropSessionFences(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	type fixture struct {
		setup     func(*testing.T, *Store)
		statement string
		check     func(*testing.T, *Store)
	}
	openIssuance := func(t *testing.T, s *Store) {
		b := createTestBinding(t, s, "binding-r", 4020, "gen-r")
		if _, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: b.ID, Expect: b, NewState: "CREATING", NewPendingOperation: "create", Kind: "clone", TaskExpectation: fixtureTaskExpectation(b, "clone", 3900), Now: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	bindingOpen := func(t *testing.T, s *Store) {
		var op sql.NullString
		if err := s.db.QueryRow(`SELECT pending_op_id FROM session_runtime_bindings WHERE id='binding-r'`).Scan(&op); err != nil || !op.Valid {
			t.Fatalf("unresolved issuance lost: %v %v", op, err)
		}
	}
	replacementOpen := func(t *testing.T, s *Store) {
		if err := s.BeginSessionRuntimeReplacement(ctx, replacementIntent("gen-1", "gen-2")); err != nil {
			t.Fatal(err)
		}
		cur := issueReplacementThroughDestroyRequest(t, s, "binding-1", "gen-2", 4005, "pool:subvol-4005-disk-0")
		if _, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{Expect: cur, NewPhase: ReplacementDestroyRequested, Kind: "destroy", TaskExpectation: fixtureReplacementExpectation(cur, "destroy", 3900)}); err != nil {
			t.Fatal(err)
		}
	}
	replacementCheck := func(t *testing.T, s *Store) {
		var op sql.NullString
		if err := s.db.QueryRow(`SELECT phase_op_id FROM session_runtime_replacements WHERE runtime_binding_id='binding-1' AND target_generation='gen-2'`).Scan(&op); err != nil || !op.Valid {
			t.Fatalf("unresolved replacement issuance lost: %v %v", op, err)
		}
	}
	loginFence := func(t *testing.T, s *Store) {
		if _, err := s.db.Exec(`
			INSERT INTO sessions (id, title, state, preferred_backend, revision, foreign_write, created_at, updated_at)
			VALUES ('s-lf', 'Fence', 'READY', 'codex-a', 1, 0, '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z');
			INSERT INTO session_epochs (id, session_id, sequence, backend, identity_id, state, revision, foreign_write, started_at)
			VALUES ('e-lf', 's-lf', 1, 'codex-a', 'id-1', 'STARTING', 1, 0, '2026-10-05T00:00:00Z');
			INSERT INTO session_runtime_bindings (id, session_id, epoch_id, vmid, generation, state, pending_operation, revision, foreign_write, created_at, updated_at)
			VALUES ('b-lf', 's-lf', 'e-lf', 4030, 'gen-lf', 'READY', '', 1, 0, '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z');
			UPDATE session_epochs SET login_fence_generation='gen-lf', login_fence_vmid=4030, login_fence_binding_revision=1, revision=revision+1 WHERE id='e-lf';`); err != nil {
			t.Fatal(err)
		}
	}
	loginCheck := func(t *testing.T, s *Store) {
		var gen sql.NullString
		if err := s.db.QueryRow(`SELECT login_fence_generation FROM session_epochs WHERE id='e-lf'`).Scan(&gen); err != nil || gen.String != "gen-lf" {
			t.Fatalf("login fence lost: %v %v", gen, err)
		}
	}
	checkpoints := func(t *testing.T, s *Store) {
		b := createTestBinding(t, s, "binding-cp", 4040, "gen-cp")
		if _, _, err := s.BeginSessionBootstrapStage(ctx, b.ID, b.Generation, SessionBootstrapIsolation); err != nil {
			t.Fatal(err)
		}
		if err := s.CompleteSessionBootstrapStage(ctx, b.ID, b.Generation, SessionBootstrapIsolation, SessionBootstrapIntent, SessionBootstrapEvidence{SHA256: strings.Repeat("a", 64)}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.BeginSessionBootstrapStage(ctx, b.ID, b.Generation, SessionBootstrapGuestIdentity); err != nil {
			t.Fatal(err)
		}
	}
	checkpointCheck := func(t *testing.T, s *Store) {
		var status, digest string
		if err := s.db.QueryRow(`SELECT status, evidence_sha256 FROM session_bootstrap_checkpoints WHERE runtime_binding_id='binding-cp' AND generation='gen-cp' AND stage='isolation'`).Scan(&status, &digest); err != nil || status != "COMPLETE" || digest != strings.Repeat("a", 64) {
			t.Fatalf("completed evidence lost: %q %q %v", status, digest, err)
		}
		var rows int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM session_bootstrap_checkpoints WHERE runtime_binding_id='binding-cp'`).Scan(&rows); err != nil || rows != 2 {
			t.Fatalf("checkpoint rows = %d %v", rows, err)
		}
	}
	cases := map[string]fixture{
		"binding_replace": {openIssuance, `INSERT OR REPLACE INTO session_runtime_bindings (id, session_id, epoch_id, vmid, generation, state, pending_operation, revision, foreign_write, created_at, updated_at)
			SELECT id, session_id, epoch_id, vmid, generation, 'ALLOCATING', 'allocate', revision + 1, 0, created_at, updated_at FROM session_runtime_bindings WHERE id='binding-r'`, bindingOpen},
		"binding_replace_by_epoch": {openIssuance, `INSERT OR REPLACE INTO session_runtime_bindings (id, session_id, epoch_id, vmid, generation, state, pending_operation, revision, foreign_write, created_at, updated_at)
			SELECT 'binding-forged', session_id, epoch_id, NULL, generation, 'ALLOCATING', 'allocate', 1, 0, created_at, updated_at FROM session_runtime_bindings WHERE id='binding-r'`, bindingOpen},
		"binding_replace_by_rowid": {openIssuance, `INSERT OR REPLACE INTO session_runtime_bindings (rowid, id, session_id, epoch_id, vmid, generation, state, pending_operation, revision, foreign_write, created_at, updated_at)
			SELECT rowid, 'binding-forged', session_id, epoch_id, NULL, generation, 'ALLOCATING', 'allocate', 1, 0, created_at, updated_at FROM session_runtime_bindings WHERE id='binding-r'`, bindingOpen},
		"replacement_replace": {replacementOpen, `INSERT OR REPLACE INTO session_runtime_replacements (runtime_binding_id, session_id, epoch_id, vmid, source_generation, target_generation, workspace_volume_id, state, created_at, completed_at, revision, foreign_write)
			SELECT runtime_binding_id, session_id, epoch_id, vmid, source_generation, target_generation, workspace_volume_id, 'INTENT', created_at, NULL, revision + 1, 0 FROM session_runtime_replacements WHERE runtime_binding_id='binding-1' AND target_generation='gen-2'`, replacementCheck},
		"login_fence_replace": {loginFence, `INSERT OR REPLACE INTO session_epochs (id, session_id, sequence, backend, identity_id, state, revision, foreign_write, started_at)
			VALUES ('e-lf', 's-lf', 1, 'codex-a', 'id-1', 'STARTING', 9, 0, '2026-10-05T00:00:00Z')`, loginCheck},
		"checkpoint_insert_rowid": {checkpoints, `INSERT OR REPLACE INTO session_bootstrap_checkpoints (rowid, runtime_binding_id, generation, stage, status, evidence_sha256)
			SELECT rowid, runtime_binding_id, generation, 'host_pin', 'INTENT', '' FROM session_bootstrap_checkpoints WHERE runtime_binding_id='binding-cp' AND stage='isolation'`, checkpointCheck},
		"checkpoint_update_key":   {checkpoints, `UPDATE OR REPLACE session_bootstrap_checkpoints SET stage='isolation' WHERE runtime_binding_id='binding-cp' AND stage='guest_identity'`, checkpointCheck},
		"checkpoint_update_rowid": {checkpoints, `UPDATE OR REPLACE session_bootstrap_checkpoints SET rowid=(SELECT rowid FROM session_bootstrap_checkpoints WHERE runtime_binding_id='binding-cp' AND stage='isolation') WHERE runtime_binding_id='binding-cp' AND stage='guest_identity'`, checkpointCheck},
	}
	for name, c := range cases {
		for _, recursive := range []int{0, 1} {
			t.Run(name+map[int]string{0: "/recursive_off", 1: "/recursive_on"}[recursive], func(t *testing.T) {
				var s *Store
				if strings.HasPrefix(name, "replacement") {
					s = newStoppedReplacementStore(t, filepath.Join(t.TempDir(), "replace.sqlite"))
					t.Cleanup(func() { _ = s.Close() })
				} else {
					s = newTestStore(t)
				}
				c.setup(t, s)
				path := auditStorePath(t, s)
				raw, err := sql.Open("sqlite", path+"?_pragma=busy_timeout%3d5000")
				if err != nil {
					t.Fatal(err)
				}
				defer raw.Close()
				raw.SetMaxOpenConns(1)
				if _, err := raw.Exec(`PRAGMA recursive_triggers=` + map[int]string{0: "OFF", 1: "ON"}[recursive]); err != nil {
					t.Fatal(err)
				}
				if _, err := raw.Exec(c.statement); err == nil {
					t.Errorf("replacement statement accepted")
				}
				_ = raw.Close()
				s = auditReopen(t, s)
				c.check(t, s)
			})
		}
	}
	t.Run("ordinary_writes_control", func(t *testing.T) {
		s := newTestStore(t)
		checkpoints(t, s)
		openIssuance(t, s)
		if err := s.CompleteSessionBootstrapStage(ctx, "binding-cp", "gen-cp", SessionBootstrapGuestIdentity, SessionBootstrapIntent, SessionBootstrapEvidence{SHA256: strings.Repeat("b", 64)}); err != nil {
			t.Fatalf("ordinary completion refused: %v", err)
		}
		if _, err := s.ReserveSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-dup", SessionID: "s-binding-cp", EpochID: "e-binding-cp", VMID: 4020, Generation: "g", State: "ALLOCATING", CreatedAt: time.Now(), UpdatedAt: time.Now()}); !errors.Is(err, ErrSessionRuntimeVMIDReserved) {
			t.Fatalf("reserved VMID reservation = %v; want ErrSessionRuntimeVMIDReserved", err)
		}
	})
}

// Finding 5 (P2): a successful destroy tail records SQL NULL and projects DELETED.
func TestAuditFixDeleteTailProjectsDeleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestStore(t)
	now := time.Now().UTC()
	tail := auditSettledStartTail(t, s)
	ready, err := s.FinishBindingTail(ctx, tail, "READY", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionWorkspaceVolume(ctx, ready.SessionID, "pool:subvol-4001-disk-1"); err != nil {
		t.Fatal(err)
	}
	op, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{BindingID: ready.ID, Expect: ready, Kind: "destroy", NewState: "UNKNOWN", NewPendingOperation: "delete", TaskExpectation: fixtureTaskExpectation(ready, "destroy", 3900), Now: now})
	if err != nil {
		t.Fatal(err)
	}
	upid := fixtureTaskUPID("destroy", op.VMID, 3900)
	if op, err = s.RecordBindingTaskUPID(ctx, op.ID, op.OpID, upid, now); err != nil {
		t.Fatal(err)
	}
	tail, err = s.SettleBindingIssuance(ctx, SettleInput{BindingID: op.ID, OpID: op.OpID, Expect: op, Evidence: fixtureTaskEvidence(t, op, "destroy", upid), NewState: "UNKNOWN", NewPendingOperation: "delete", KeepTail: true, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishBindingTail(ctx, tail, "DELETED", now); err != nil {
		t.Fatal(err)
	}
	var workspace sql.NullString
	if err := s.db.QueryRow(`SELECT workspace_volume_id FROM sessions WHERE id=?`, tail.SessionID).Scan(&workspace); err != nil {
		t.Fatal(err)
	}
	deleted := "DELETED"
	state, ok := ProjectSessionState(&deleted, "FAILED", !workspace.Valid)
	if workspace.Valid || !ok || state != "DELETED" {
		t.Fatalf("successful deletion projected state=%q ok=%v workspaceIsNull=%v", state, ok, !workspace.Valid)
	}
}

// Finding 6 (P2): read-then-write writers wait for an independent writer
// instead of failing with SQLITE_BUSY.
func TestAuditFixReadThenWriteWaitsForIndependentWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, s := protocolFixture(t)
	if _, err := db.db.Exec(`UPDATE task_attempts SET state='UNKNOWN' WHERE id=?`, s.AttemptID); err != nil {
		t.Fatal(err)
	}
	path := auditStorePath(t, db)
	ops := []struct {
		name string
		run  func() error
	}{
		{"append_attempt_event", func() error { return db.AppendAttemptEvent(ctx, s.AttemptID, "attempt.note", "n") }},
		{"append_user_message", func() error { _, err := db.AppendUserMessage(ctx, s.TaskID, "hello"); return err }},
		{"git_ref", func() error {
			_, _, err := db.RecordGitRef(ctx, s.TaskID, s.AttemptID, "branch", strings.Repeat("a", 40), "LOCAL")
			return err
		}},
		{"validation_result", func() error {
			_, err := db.RecordValidationResult(ctx, ValidationResult{ID: "v-wait", AttemptID: s.AttemptID, Command: "true", State: "PASSED", CreatedAt: time.Now().UTC()}, "")
			return err
		}},
		{"codex_thread", func() error { _, _, err := db.RecordCodexThread(ctx, s.AttemptID, "thread-wait"); return err }},
		{"execution_handle", func() error {
			_, _, err := db.RecordExecutionHandle(ctx, s.TaskID, s.AttemptID, "k3s", "job-wait", "CREATED")
			return err
		}},
		{"reconcile", func() error {
			_, err := db.ReconcileUnknownAttempt(ctx, s.TaskID, s.AttemptID, domain.AttemptExecutionFailed, ReconcileAudit{Operator: "op", Confirmation: "c", EvidenceRef: "e"})
			return err
		}},
		{"cancel_task", func() error { _, err := db.CancelTask(ctx, s.TaskID); return err }},
	}
	for _, op := range ops {
		t.Run(op.name, func(t *testing.T) {
			raw, err := sql.Open("sqlite", path+"?_pragma=busy_timeout%3d5000")
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			conn, err := raw.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS audit_writer_probe(x)`); err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				time.Sleep(300 * time.Millisecond)
				_, _ = conn.ExecContext(ctx, `COMMIT`)
			}()
			err = op.run()
			wg.Wait()
			if err != nil && strings.Contains(strings.ToLower(err.Error()), "busy") || err != nil && strings.Contains(err.Error(), "locked") {
				t.Fatalf("writer did not wait for the independent writer: %v", err)
			}
			if err != nil {
				t.Fatalf("writer failed after waiting: %v", err)
			}
		})
	}
}

// Finding 6: migration of an older schema waits for an independent writer.
func TestAuditFixMigrationWaitsForWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v16.sqlite")
	old := openV16Store(t, path)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path+"?_pragma=busy_timeout%3d5000")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	conn, err := raw.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS audit_writer_probe(x)`); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		time.Sleep(300 * time.Millisecond)
		_, _ = conn.ExecContext(ctx, `COMMIT`)
		close(done)
	}()
	s, err := Open(path)
	<-done
	if err != nil {
		t.Fatalf("migration did not wait for the writer: %v", err)
	}
	_ = s.Close()
}

// Finding 7 (P2): event cursors follow durable append order, not timestamp text.
func TestAuditFixEventCursorDoesNotLoseLaterAppend(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := map[string][2]string{
		"ordered_control": {"2999-01-02T03:04:05.1Z", "2999-01-02T03:04:06Z"},
		"fraction_prefix": {"2999-01-02T03:04:05.1Z", "2999-01-02T03:04:05.11Z"},
		"whole_second":    {"2999-01-02T03:04:05Z", "2999-01-02T03:04:05.1Z"},
		"clock_rollback":  {"2999-01-02T03:04:05Z", "2999-01-01T00:00:00Z"},
	}
	for name, times := range cases {
		t.Run(name, func(t *testing.T) {
			db := newTestStore(t)
			task := domain.NewTask("task-cursor", "example/repo", "main", "initial", "cursor-idem")
			if _, _, err := db.CreateTask(ctx, task); err != nil {
				t.Fatal(err)
			}
			for i, id := range []string{"cursor", "later"} {
				if _, err := db.db.Exec(`INSERT INTO task_events(id, task_id, event_type, payload_json, created_at) VALUES (?, ?, 'task.note', '{}', ?)`, id, task.ID, times[i]); err != nil {
					t.Fatal(err)
				}
			}
			events, err := db.ListTaskEventsAfter(ctx, task.ID, "cursor")
			if err != nil {
				t.Fatal(err)
			}
			if len(events) != 1 || events[0].ID != "later" {
				t.Fatalf("events after cursor = %+v; want exactly the later append", events)
			}
			all, err := db.ListTaskEvents(ctx, task.ID)
			if err != nil || len(all) != 3 || all[0].ID != task.ID+":received" || all[1].ID != "cursor" || all[2].ID != "later" {
				t.Fatalf("full list is not in append order: %+v %v", all, err)
			}
		})
	}
	t.Run("append_order_is_not_reusable", func(t *testing.T) {
		db := newTestStore(t)
		task := domain.NewTask("task-cursor2", "example/repo", "main", "initial", "cursor-idem2")
		if _, _, err := db.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"a", "b"} {
			if _, err := db.db.Exec(`INSERT INTO task_events(id, task_id, event_type, payload_json, created_at) VALUES (?, ?, 'task.note', '{}', '2026-01-02T03:04:05Z')`, id, task.ID); err != nil {
				t.Fatal(err)
			}
		}
		for _, statement := range []string{
			`DELETE FROM task_events WHERE id='b'`,
			`UPDATE task_events SET rowid=rowid+1000 WHERE id='a'`,
			`INSERT INTO task_events(rowid, id, task_id, event_type, payload_json, created_at) SELECT rowid-1, 'gap', task_id, 'task.note', '{}', created_at FROM task_events WHERE id='a'`,
			`INSERT OR REPLACE INTO task_events(rowid, id, task_id, event_type, payload_json, created_at) SELECT rowid, 'swap', task_id, 'task.note', '{}', created_at FROM task_events WHERE id='a'`,
		} {
			if _, err := db.db.Exec(statement); err == nil {
				t.Errorf("append order was rewritten by %s", statement)
			}
		}
	})
}

// Finding 8 (P2): the legacy completion writer rejects a contradictory Git
// binding and reuses exactly one matching binding.
func TestAuditFixLegacyCompletionRejectsConflictingRef(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, s := protocolFixture(t)
	commit := strings.Repeat("a", 40)
	if _, _, err := db.RecordGitRef(ctx, s.TaskID, s.AttemptID, "branch-original", commit, "LOCAL"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordAttemptCompletion(ctx, CompletionRecord{ID: "completion-new", TaskID: s.TaskID, AttemptID: s.AttemptID, Command: "true", ValidationState: "PASSED", Branch: "branch-other", CommitSHA: commit}); !errors.Is(err, ErrCompletionConflict) {
		t.Fatalf("contradictory completion = %v; want ErrCompletionConflict", err)
	}
	var refs int
	if err := db.db.QueryRow(`SELECT COUNT(*) FROM git_refs WHERE attempt_id=?`, s.AttemptID).Scan(&refs); err != nil || refs != 1 {
		t.Fatalf("git refs = %d %v", refs, err)
	}
	record := CompletionRecord{ID: "completion-match", TaskID: s.TaskID, AttemptID: s.AttemptID, Command: "true", ValidationState: "PASSED", Branch: "branch-original", CommitSHA: commit}
	if _, err := db.RecordAttemptCompletion(ctx, record); err != nil {
		t.Fatalf("matching completion refused: %v", err)
	}
	if _, err := db.RecordAttemptCompletion(ctx, record); err != nil {
		t.Fatalf("matching completion replay refused: %v", err)
	}
	if err := db.db.QueryRow(`SELECT COUNT(*) FROM git_refs WHERE attempt_id=?`, s.AttemptID).Scan(&refs); err != nil || refs != 1 {
		t.Fatalf("git refs after matching completion = %d %v", refs, err)
	}
}

// Finding 9 (P2): validation replay compares instants, not representations.
func TestAuditFixValidationReplayUsesInstantEquality(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, created := range map[string]time.Time{
		"utc_control": time.Now().UTC().Truncate(time.Microsecond),
		"monotonic":   time.Now(),
		"offset":      time.Date(2026, 1, 2, 3, 4, 5, 6, time.FixedZone("x", 5*3600)),
	} {
		t.Run(name, func(t *testing.T) {
			db, s := protocolFixture(t)
			result := ValidationResult{ID: "validation-" + name, AttemptID: s.AttemptID, Command: "true", State: "PASSED", CreatedAt: created}
			if _, err := db.RecordValidationResult(ctx, result, ""); err != nil {
				t.Fatal(err)
			}
			if _, err := db.RecordValidationResult(ctx, result, ""); err != nil {
				t.Fatalf("identical replay refused: %v", err)
			}
			changed := result
			changed.CreatedAt = created.Add(time.Second)
			if _, err := db.RecordValidationResult(ctx, changed, ""); !errors.Is(err, ErrValidationResultConflict) {
				t.Fatalf("different instant accepted: %v", err)
			}
		})
	}
}

// Finding 10 (P2): reconciliation refuses an audit its own reader would reject.
func TestAuditFixReconciliationCannotWriteUnreadableReceipt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, audit := range map[string]ReconcileAudit{
		"empty":          {},
		"blank_operator": {Operator: " ", Confirmation: "c", EvidenceRef: "e"},
		"no_evidence":    {Operator: "op", Confirmation: "c"},
	} {
		t.Run(name, func(t *testing.T) {
			db, s := protocolFixture(t)
			if _, err := db.db.Exec(`UPDATE task_attempts SET state='UNKNOWN' WHERE id=?`, s.AttemptID); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ReconcileUnknownAttempt(ctx, s.TaskID, s.AttemptID, domain.AttemptExecutionFailed, audit); !errors.Is(err, ErrReconcileAuditRequired) {
				t.Fatalf("incomplete audit = %v; want ErrReconcileAuditRequired", err)
			}
			attempt, err := db.GetAttempt(ctx, s.TaskID, s.AttemptID)
			if err != nil || attempt.State != domain.AttemptUnknown {
				t.Fatalf("partial settlement: %+v %v", attempt, err)
			}
		})
	}
	t.Run("complete_control", func(t *testing.T) {
		db, s := protocolFixture(t)
		if _, err := db.db.Exec(`UPDATE task_attempts SET state='UNKNOWN' WHERE id=?`, s.AttemptID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ReconcileUnknownAttempt(ctx, s.TaskID, s.AttemptID, domain.AttemptExecutionFailed, ReconcileAudit{Operator: "op", Confirmation: "c", EvidenceRef: "e"}); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := db.GetAttemptReconcileAudit(ctx, s.TaskID, s.AttemptID); err != nil || !ok {
			t.Fatalf("complete receipt unreadable: %v %v", ok, err)
		}
	})
}
