package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

func TestCancellationIdentityColdRetryAndKeyBinding(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	one, err := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{IdempotencyKey: "request-one"})
	if err != nil || one.State != "SETTLED" || one.CleanupState != "DONE" {
		t.Fatalf("cold=%+v %v", one, err)
	}
	two, err := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{IdempotencyKey: "request-one"})
	if err != nil || two.ID != one.ID {
		t.Fatal("idempotency lost", err)
	}
	_, a, err := db.RetryTask(ctx, s.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{}); !errors.Is(err, ErrCancellationConflict) {
		t.Fatal("unbound retry cancelled", err)
	}
	old, err := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{IdempotencyKey: "request-one"})
	if err != nil || old.AttemptID != s.AttemptID {
		t.Fatal("old key rebound", err)
	}
	if _, err := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{ExpectedAttemptID: a.ID, IdempotencyKey: "request-one"}); !errors.Is(err, ErrCancellationConflict) {
		t.Fatal("key rebound target", err)
	}
	current, err := db.GetTask(ctx, s.TaskID)
	if err != nil || string(current.State) != "PLANNED" {
		t.Fatal("old cancel changed retry", err)
	}
}
func TestCancellationStopIntentAndProofArePermanent(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	turn := startProtocol(t, db, s)
	m, err := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{ExpectedAttemptID: s.AttemptID, IdempotencyKey: "cancel-running"})
	if err != nil || m.State != "REQUESTED" {
		t.Fatal(m, err)
	}
	before, err := db.GetExecutionHandle(ctx, s.AttemptID)
	if err != nil || before.OperationID != turn.Request.OperationID {
		t.Fatal("request cleared original intent", err)
	}
	if err := db.SettleExecutionTurn(ctx, successReceipt(turn)); err == nil {
		t.Fatal("late success crossed cancellation")
	}
	req, created, err := db.BeginMaintenanceStop(ctx, m.ID)
	if err != nil || !created {
		t.Fatal("stop admission", err)
	}
	again, created, err := db.BeginMaintenanceStop(ctx, m.ID)
	if err != nil || created || again != req {
		t.Fatal("stop replay", err)
	}
	if err := db.MarkMaintenanceUnknown(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	receipt := wp.StopReceipt{Version: wp.Version, Binding: req.Binding, OperationID: req.OperationID, PreviousRevision: req.PreviousRevision, Revision: req.Revision, State: wp.StopQuiescent}
	wrong := receipt
	wrong.Binding.PodUID = "replacement"
	if db.RecordMaintenanceQuiescence(ctx, m.ID, wrong) == nil {
		t.Fatal("wrong Pod settled")
	}
	if err := db.RecordMaintenanceQuiescence(ctx, m.ID, receipt); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordMaintenanceQuiescence(ctx, m.ID, receipt); err != nil {
		t.Fatal("proof retry", err)
	}
	h, err := db.GetExecutionHandle(ctx, s.AttemptID)
	if err != nil || h.State != "CANCELLED" || h.OperationID != "" {
		t.Fatal("stop not settled", h, err)
	}
	task, err := db.GetTask(ctx, s.TaskID)
	if err != nil || string(task.State) != "CANCELLED" {
		t.Fatal(task, err)
	}
	if err := db.MaintenanceAllowsRelease(ctx, s.TaskID, s.AttemptID); err != nil {
		t.Fatal("quiescent release gate", err)
	}
}
func TestFailedTurnQueuesTerminalMaintenanceWithoutReusingOldSuccess(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	turn := startProtocol(t, db, s)
	failed := wp.TurnReceipt{Version: wp.Version, Binding: turn.Request.Binding, OperationID: turn.Request.OperationID, Revision: turn.Request.Revision, State: wp.Failed, ErrorCode: "validation_failed"}
	if err := db.SettleExecutionTurn(ctx, failed); err != nil {
		t.Fatal(err)
	}
	m, err := db.QueueFailedTurn(ctx, s.TaskID, s.AttemptID)
	if err != nil || m.Outcome != "VALIDATION_FAILED" || m.State != "REQUESTED" || !m.TerminalRecorded {
		t.Fatal(m, err)
	}
	task, err := db.GetTask(ctx, s.TaskID)
	if err != nil || string(task.State) != "FAILED" {
		t.Fatal(task, err)
	}
	pending, err := db.ListPendingExecutionMaintenance(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatal("failure dropped from recovery", err)
	}
	if db.MaintenanceAllowsRelease(ctx, s.TaskID, s.AttemptID) == nil {
		t.Fatal("failed is not quiescent")
	}
	if db.SettleExecutionTurn(ctx, successReceipt(turn)) == nil {
		t.Fatal("old success replaced failed turn")
	}
}
func TestCancellationFencesPinnedCloneAndInitialTurn(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	if _, _, err := db.PinExecutionInput(ctx, s, "initial", "key-1", strings.Repeat("e", 64)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ClaimCapacity(ctx, CapacityClaimRequest{TaskID: s.TaskID, AttemptID: s.AttemptID, Generation: "gen", Priority: 1}); err != nil {
		t.Fatal(err)
	}
	m, err := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{IdempotencyKey: "cancel-pin"})
	if err != nil {
		t.Fatal(err)
	}
	if db.BeginCapacityMutation(ctx, s.TaskID, s.AttemptID, "CLONE") == nil {
		t.Fatal("clone accepted after pin cancellation")
	}
	if _, _, err := db.BeginInitialTurn(ctx, s.TaskID, s.AttemptID); err == nil {
		t.Fatal("initial start accepted")
	}
	settled, err := db.SettleNeverStarted(ctx, m.ID)
	if err != nil || !settled {
		t.Fatal("local reservation was not cancelled", err)
	}
}

func TestCancellationVersusCloneAdmissionAcrossTwoStores(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	if _, _, err := db.PinExecutionInput(ctx, s, "initial", "key", strings.Repeat("e", 64)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ClaimCapacity(ctx, CapacityClaimRequest{TaskID: s.TaskID, AttemptID: s.AttemptID, Generation: "gen", Priority: 1}); err != nil {
		t.Fatal(err)
	}
	var seq int
	var name, path string
	if err := db.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	other, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	begin := make(chan struct{})
	clone := make(chan error, 1)
	cancel := make(chan error, 1)
	go func() { <-begin; clone <- db.BeginCapacityMutation(ctx, s.TaskID, s.AttemptID, "CLONE") }()
	go func() {
		<-begin
		_, e := other.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{IdempotencyKey: "racing-cancel"})
		cancel <- e
	}()
	close(begin)
	ce, qe := <-clone, <-cancel
	if qe != nil {
		t.Fatal(qe)
	}
	phase, err := db.CapacityAdmissionPhase(ctx, s.TaskID, s.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if ce == nil && phase != "CLONE" {
		t.Fatal("lost clone intent", phase)
	}
	if ce != nil && (!errors.Is(ce, ErrCancellationRequested) || phase != "RESERVED") {
		t.Fatal("unexpected loser", ce, phase)
	}
	if db.BeginCapacityMutation(ctx, s.TaskID, s.AttemptID, "START") == nil {
		t.Fatal("start admitted after cancellation")
	}
}
func TestCancellationTransactionRollsBackAllStateOnEventFailure(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	if _, _, err := db.PinExecutionInput(ctx, s, "initial", "key", strings.Repeat("e", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec(`CREATE TRIGGER reject_cancel_event BEFORE INSERT ON task_events WHEN NEW.event_type='task.cancelled' BEGIN SELECT RAISE(ABORT,'test transaction failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{IdempotencyKey: "rollback-cancel"}); err == nil {
		t.Fatal("fault not reached")
	}
	in, err := db.GetExecutionInput(ctx, s.TaskID, s.AttemptID)
	if err != nil || in.CancelRequested || in.Revision != 0 {
		t.Fatal("partial cancellation input", in, err)
	}
	if _, err := db.GetExecutionMaintenance(ctx, s.TaskID, s.AttemptID); !errors.Is(err, ErrExecutionProtocolNotFound) {
		t.Fatal("partial maintenance row", err)
	}
	task, _ := db.GetTask(ctx, s.TaskID)
	attempt, _ := db.GetAttempt(ctx, s.TaskID, s.AttemptID)
	if string(task.State) != "PLANNED" || string(attempt.State) != "CREATED" {
		t.Fatal("partial terminal rows", task, attempt)
	}
}
func TestLegacyClaimedWithoutAdmissionIsNeverColdCancelled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy22.sqlite")
	raw := buildSchema19Database(t, path)
	for _, m := range schemaMigrations {
		if m.Version <= 19 || m.Version > 22 {
			continue
		}
		for _, statement := range m.Statements {
			if _, err := raw.Exec(statement); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := raw.Exec(`INSERT INTO schema_migrations(version) VALUES(?)`, m.Version); err != nil {
			t.Fatal(err)
		}
	}
	spec := wp.Spec{Version: 1, TaskID: "legacy-task", AttemptID: "legacy-attempt", Repository: "example.invalid/repo", RepositoryIdentity: "sha256:" + strings.Repeat("a", 64), RequestedRef: "main", CanonicalRef: "refs/heads/main", BaseCommit: strings.Repeat("b", 40), ObjectFormat: "sha1", Branch: wp.ExpectedBranch("legacy-task", "legacy-attempt"), ValidationCommand: []string{"true"}, InitialPromptSHA256: wp.Hash([]byte("initial")), RouteSHA256: strings.Repeat("c", 64)}
	body, _ := json.Marshal(spec)
	digest, _ := spec.Digest()
	statements := []string{`INSERT INTO tasks(id,repository_id,base_ref,objective,execution_class,state,created_at) VALUES('legacy-task','example.invalid/repo','main','legacy','dedicated-lxc','PLANNED','2026-10-09T00:00:00Z')`, `INSERT INTO task_attempts(id,task_id,attempt_number,model_profile,state,created_at) VALUES('legacy-attempt','legacy-task',1,'worker','CREATED','2026-10-09T00:00:00Z')`, `INSERT INTO capacity_nodes(id,vmid,generation,task_id,attempt_id,priority,state,created_at) VALUES('legacy-claim',3001,'original-gen','legacy-task','legacy-attempt',1,'CLAIMED','2026-10-09T00:00:00Z')`}
	for _, q := range statements {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec(`INSERT INTO execution_inputs(task_id,attempt_id,spec_json,spec_sha256,key_id,verifier_sha256,initial_prompt) VALUES('legacy-task','legacy-attempt',?,?,'key',?,'initial')`, string(body), digest, strings.Repeat("d", 64)); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	phase, err := db.CapacityAdmissionPhase(ctx, spec.TaskID, spec.AttemptID)
	if err != nil || phase != "LEGACY" {
		t.Fatal(phase, err)
	}
	before, err := db.GetCapacityClaim(ctx, spec.TaskID, spec.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	m, err := db.RequestTaskCancellation(ctx, spec.TaskID, CancellationRequest{ExpectedAttemptID: spec.AttemptID, IdempotencyKey: "legacy-cancel"})
	if err != nil {
		t.Fatal(err)
	}
	if yes, err := db.SettleNeverStarted(ctx, m.ID); err != nil || yes {
		t.Fatal("old provisioned VM declared cold", yes, err)
	}
	after, err := db.GetCapacityClaim(ctx, spec.TaskID, spec.AttemptID)
	if err != nil || after != before {
		t.Fatal("legacy claim changed", after, err)
	}
}

func TestCancellationAtLastExecutableRevisionStillFences(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	turn := startProtocol(t, db, s)
	// Advance only the permanent ledger counter through the allowed monotone
	// transitions; cancellation does not need thousands of live model calls.
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for revision := int64(2); revision <= wp.MaxTurnRevision; revision++ {
		if _, err := tx.Exec(`UPDATE execution_inputs SET revision=? WHERE attempt_id=?`, revision, s.AttemptID); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	m, err := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{ExpectedAttemptID: s.AttemptID, IdempotencyKey: "cancel-limit"})
	if err != nil {
		t.Fatalf("max revision cancellation refused: %v", err)
	}
	if m.PreviousRevision != wp.MaxTurnRevision || m.Revision != wp.MaxTurnRevision+1 {
		t.Fatal("wrong permanent cancellation fence", m.Revision)
	}
	h, err := db.GetExecutionHandle(ctx, s.AttemptID)
	if err != nil || h.OperationID != turn.Request.OperationID {
		t.Fatal("request cleared pending operation", err)
	}
}

func TestMaintenanceReviewCleanupRequiresValidatedDone(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"missing", "unfinished", "malformed", "valid"} {
		t.Run(mode, func(t *testing.T) {
			db, s := protocolFixture(t)
			ctx := context.Background()
			startProtocol(t, db, s)
			m, err := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{IdempotencyKey: "review-cleanup"})
			if err != nil {
				t.Fatal(err)
			}
			q, _, err := db.BeginMaintenanceStop(ctx, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err = db.RecordMaintenanceQuiescence(ctx, m.ID, wp.StopReceipt{Version: 1, Binding: q.Binding, OperationID: q.OperationID, PreviousRevision: q.PreviousRevision, Revision: q.Revision, State: wp.StopQuiescent}); err != nil {
				t.Fatal(err)
			}
			if _, err = db.BeginExecutionRelease(ctx, s.TaskID, s.AttemptID); err != nil {
				t.Fatal(err)
			}
			if mode != "missing" {
				_, _, err = db.EnsureReleaseProgress(ctx, ReleaseProgressRequest{TaskID: s.TaskID, AttemptID: s.AttemptID, VMID: 3000, Generation: "review", KubeNode: "review-node"})
				if err != nil {
					t.Fatal(err)
				}
				if mode != "unfinished" {
					if _, err = db.db.Exec(`UPDATE release_progress SET step='DONE',state='COMPLETED' WHERE task_id=? AND attempt_id=?`, s.TaskID, s.AttemptID); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "malformed" {
					if _, err = db.db.Exec(`UPDATE release_progress SET updated_at='' WHERE task_id=? AND attempt_id=?`, s.TaskID, s.AttemptID); err != nil {
						t.Fatal(err)
					}
				}
			}
			err = db.CompleteMaintenanceCleanup(ctx, m.ID)
			if (err == nil) != (mode == "valid") {
				t.Fatalf("cleanup mode=%s err=%v", mode, err)
			}
			h, err := db.GetExecutionHandle(ctx, s.AttemptID)
			if err != nil {
				t.Fatal(err)
			}
			if (h.State == ExecutionHandleReleased) != (mode == "valid") {
				t.Fatal("unproven release settled", h.State)
			}
		})
	}
}
func TestPreparationReviewChecksIdentityUnderWriter(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	in, _, err := db.PinExecutionInput(ctx, s, "initial", "key", strings.Repeat("e", 64))
	if err != nil {
		t.Fatal(err)
	}
	wrong := in.Binding
	wrong.SpecSHA256 = strings.Repeat("0", 64)
	if err = db.RecordPreparationFailure(ctx, wrong); !errors.Is(err, ErrExecutionProtocolConflict) {
		t.Fatal(err)
	}
	after, err := db.GetExecutionInput(ctx, s.TaskID, s.AttemptID)
	if err != nil || after.CancelRequested {
		t.Fatal("wrong identity changed input", err)
	}
	if err = db.RecordPreparationFailure(ctx, in.Binding); err != nil {
		t.Fatal("matching preparation refused", err)
	}
}

func TestPreparationReviewWaitsForConcurrentRevisionWriter(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	in, _, err := db.PinExecutionInput(ctx, s, "initial", "key", strings.Repeat("e", 64))
	if err != nil {
		t.Fatal(err)
	}
	var sequence int
	var name, path string
	if err = db.db.QueryRow(`PRAGMA database_list`).Scan(&sequence, &name, &path); err != nil {
		t.Fatal(err)
	}
	raw, err := openRawSQLite(t, path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	tx, err := raw.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`UPDATE execution_inputs SET revision=revision+1 WHERE task_id=? AND attempt_id=?`, s.TaskID, s.AttemptID); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	result := make(chan error, 1)
	go func() { close(started); result <- db.RecordPreparationFailure(ctx, in.Binding) }()
	<-started
	select {
	case err := <-result:
		t.Fatalf("writer did not wait: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = <-result; !errors.Is(err, ErrExecutionProtocolConflict) {
		t.Fatal("new revision not refused after writer", err)
	}
	if _, err = db.GetExecutionMaintenance(ctx, s.TaskID, s.AttemptID); !errors.Is(err, ErrExecutionProtocolNotFound) {
		t.Fatal("concurrent revision terminalized", err)
	}
}

func TestCancellationReviewOrphanAdmissionCannotProveNeverStarted(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"RESERVED", "CLONE", "CLONED", "START", "READY", "LEGACY", "REFUSED", "malformed", "absent"} {
		t.Run(phase, func(t *testing.T) {
			db, s := protocolFixture(t)
			ctx := context.Background()
			if _, _, err := db.PinExecutionInput(ctx, s, "initial", "key", strings.Repeat("e", 64)); err != nil {
				t.Fatal(err)
			}
			claim, _, err := db.ClaimCapacity(ctx, CapacityClaimRequest{TaskID: s.TaskID, AttemptID: s.AttemptID, Generation: "review", Priority: 1})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.db.Exec(`UPDATE execution_capacity_admissions SET phase=? WHERE task_id=? AND attempt_id=?`, phase, s.TaskID, s.AttemptID); err != nil {
				t.Fatal(err)
			}
			if err = db.DeleteCapacityClaimIfState(ctx, s.TaskID, s.AttemptID, claim.VMID, CapacityClaimed); err != nil {
				t.Fatal(err)
			}
			if phase == "absent" {
				if _, err = db.db.Exec(`DELETE FROM execution_capacity_admissions WHERE task_id=? AND attempt_id=?`, s.TaskID, s.AttemptID); err != nil {
					t.Fatal(err)
				}
			}
			m, err := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{IdempotencyKey: "orphan-review"})
			if err != nil {
				t.Fatal(err)
			}
			settled, err := db.SettleNeverStarted(ctx, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := phase == "RESERVED" || phase == "absent"
			if settled != want {
				t.Errorf("orphan %s settled=%v", phase, settled)
			}
			err = db.CompleteMaintenanceCleanup(ctx, m.ID)
			if (err == nil) != want {
				t.Errorf("orphan %s cleanup err=%v", phase, err)
			}
			after, err := db.GetCancellation(ctx, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.TerminalRecorded != want || (after.CleanupState == "DONE") != want {
				t.Errorf("unproven terminal/cleanup: state=%s terminal=%v cleanup=%s", after.State, after.TerminalRecorded, after.CleanupState)
			}
			got, err := db.CapacityAdmissionPhase(ctx, s.TaskID, s.AttemptID)
			if want {
				if !errors.Is(err, ErrExecutionProtocolNotFound) {
					t.Error("local orphan retained", got, err)
				}
			} else if err != nil || got != phase {
				t.Error("unresolved admission changed", got, err)
			}
		})
	}
}
