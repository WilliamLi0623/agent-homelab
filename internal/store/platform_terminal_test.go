package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

const platformTerminalTables = `execution_inputs execution_turns execution_maintenance execution_handles tasks task_attempts task_events release_progress`

// platformTerminalLedger is every row a platform-terminal record could change.
func platformTerminalLedger(t *testing.T, db *Store) string {
	t.Helper()
	var all []string
	for _, table := range strings.Fields(platformTerminalTables) {
		all = append(all, table+"\n"+revivalRows(t, db.db, `SELECT * FROM `+table+` ORDER BY rowid`))
	}
	return strings.Join(all, "\n")
}

func platformTerminalInput(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
	t.Helper()
	in, err := db.GetExecutionInput(context.Background(), s.TaskID, s.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// pinnedProtocol leaves an attempt with a pinned Job and no Pod and no turn.
func pinnedProtocol(t *testing.T, db *Store, s wp.Spec) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := db.PinExecutionInput(ctx, s, "initial", "key-1", strings.Repeat("e", 64)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.RecordExecutionHandle(ctx, s.TaskID, s.AttemptID, "k3s", "job-name", "FAILED"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PinExecutionJob(ctx, s.TaskID, s.AttemptID, "job-name", "job-uid"); err != nil {
		t.Fatal(err)
	}
}

func succeededProtocol(t *testing.T, db *Store, s wp.Spec) ExecutionTurn {
	t.Helper()
	turn := startProtocol(t, db, s)
	if err := db.SettleExecutionTurn(context.Background(), successReceipt(turn)); err != nil {
		t.Fatal(err)
	}
	return turn
}

func sealingProtocol(t *testing.T, db *Store, s wp.Spec) wp.SealedResult {
	t.Helper()
	succeededProtocol(t, db, s)
	seal, _, err := db.BeginExecutionSeal(context.Background(), s.TaskID, s.AttemptID, 1)
	if err != nil {
		t.Fatal(err)
	}
	return wp.SealedResult{Version: 1, Binding: seal.Binding, Revision: 1, TurnID: seal.TurnID, SealID: seal.OperationID, State: wp.Succeeded, ValidationExitCode: 0, ValidationSHA256: s.ValidationDigest(), Artifact: wp.Artifact{Base: s.BaseCommit, Result: strings.Repeat("d", 40), ObjectFormat: "sha1", Ref: s.Branch, SHA256: strings.Repeat("f", 64), Size: 100}}
}

func sealedProtocol(t *testing.T, db *Store, s wp.Spec) wp.SealedResult {
	t.Helper()
	sealed := sealingProtocol(t, db, s)
	if err := db.SettleExecutionSeal(context.Background(), sealed); err != nil {
		t.Fatal(err)
	}
	return sealed
}

func custodyReference(s wp.Spec, sealed wp.SealedResult) string {
	digest, _ := s.Digest()
	raw, _ := json.Marshal(controllercustody.Receipt{Version: 1, SpecSHA256: digest, Revision: sealed.Revision, Sealed: sealed})
	sum := sha256.Sum256(raw)
	return "lc-" + hex.EncodeToString(sum[:])
}

func platformTerminalMarkers(t *testing.T, db *Store) int {
	t.Helper()
	var n int
	if err := db.db.QueryRow(`SELECT count(*) FROM task_events WHERE event_type='execution.platform_terminal'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// An uncancelled attempt whose Job failed on the platform is a terminal
// execution failure in every state its worker can no longer leave, including a
// succeeded turn whose result was never retained.
func TestPlatformTerminalFailsUnsettledAttempt(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*testing.T, *Store, wp.Spec){
		"no-turn":            func(t *testing.T, db *Store, s wp.Spec) { pinnedProtocol(t, db, s) },
		"unresolved-message": func(t *testing.T, db *Store, s wp.Spec) { startProtocol(t, db, s) },
		"unsealed-success":   func(t *testing.T, db *Store, s wp.Spec) { succeededProtocol(t, db, s) },
		"unresolved-seal":    func(t *testing.T, db *Store, s wp.Spec) { sealingProtocol(t, db, s) },
		"sealed-no-custody":  func(t *testing.T, db *Store, s wp.Spec) { sealedProtocol(t, db, s) },
		"observe-pending": func(t *testing.T, db *Store, s wp.Spec) {
			pinnedProtocol(t, db, s)
			if _, err := db.BeginExecutionOperation(context.Background(), "job-name", ExecutionOperationObserve, "FAILED"); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			db, s := protocolFixture(t)
			prepare(t, db, s)
			before := platformTerminalInput(t, db, s)
			turns := revivalRows(t, db.db, `SELECT * FROM execution_turns ORDER BY rowid`)
			m, marked, err := db.RecordPlatformTerminal(ctx, before, "DeadlineExceeded")
			if err != nil || !marked || m.Outcome != "EXECUTION_FAILED" || m.State != "SETTLED" || !m.TerminalRecorded || m.CleanupState != "PENDING" || m.RequestKey != "platform-terminal-"+s.AttemptID {
				t.Fatalf("maintenance=%+v marked=%v err=%v", m, marked, err)
			}
			task, err := db.GetTask(ctx, s.TaskID)
			if err != nil || task.State != domain.TaskFailed {
				t.Fatalf("task=%s err=%v", task.State, err)
			}
			attempt, err := db.GetAttempt(ctx, s.TaskID, s.AttemptID)
			if err != nil || attempt.State != domain.AttemptExecutionFailed {
				t.Fatalf("attempt=%s err=%v", attempt.State, err)
			}
			h, err := db.GetExecutionHandle(ctx, s.AttemptID)
			if err != nil || h.State != "FAILED" || h.OperationID != "" || h.OperationKind != "" {
				t.Fatalf("handle=%+v err=%v", h, err)
			}
			after := platformTerminalInput(t, db, s)
			if !after.CancelRequested || after.CancellationID != m.ID || after.Revision != before.Revision+1 || after.CustodyReference != "" || after.SealID != before.SealID {
				t.Fatalf("input=%+v", after)
			}
			if got := revivalRows(t, db.db, `SELECT * FROM execution_turns ORDER BY rowid`); got != turns {
				t.Fatal("turn evidence was rewritten")
			}
			got, err := db.GetCancellation(ctx, m.ID)
			if err != nil || got.StopRequest != nil || got.StopReceipt != nil || got.AbsenceBinding != nil {
				t.Fatalf("invented worker evidence: %+v err=%v", got, err)
			}
			if err := db.MaintenanceAllowsRelease(ctx, s.TaskID, s.AttemptID); err != nil {
				t.Fatal("release refused", err)
			}
			pending, err := db.ListPendingExecutionMaintenance(ctx)
			if err != nil || len(pending) != 1 {
				t.Fatal("cleanup is not selectable", pending, err)
			}
			if specs, err := db.ListPendingAttemptExecutionSpecs(ctx); err != nil || len(specs) != 0 {
				t.Fatal("failed attempt is still observed", specs, err)
			}
			if platformTerminalMarkers(t, db) != 1 {
				t.Fatal("marker missing")
			}
			// The loop records the failure it is told about: it finds this one.
			if queued, err := db.QueueFailedTurn(ctx, s.TaskID, s.AttemptID); err != nil || queued.ID != m.ID {
				t.Fatal("second failure record", queued, err)
			}
		})
	}
}

func cancelProtocol(t *testing.T, db *Store, s wp.Spec) ExecutionMaintenance {
	t.Helper()
	m, err := db.RequestTaskCancellation(context.Background(), s.TaskID, CancellationRequest{ExpectedAttemptID: s.AttemptID, IdempotencyKey: "cancel-platform"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// Maintenance that waits for a worker that cannot answer settles with its own
// recorded outcome.
func TestPlatformTerminalSettlesWaitingMaintenance(t *testing.T) {
	t.Parallel()
	submit := func(t *testing.T, db *Store, m ExecutionMaintenance) {
		if _, _, err := db.BeginMaintenanceStop(context.Background(), m.ID); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		prepare func(*testing.T, *Store, wp.Spec)
		outcome string
	}{
		"cancel-requested": {func(t *testing.T, db *Store, s wp.Spec) { startProtocol(t, db, s); cancelProtocol(t, db, s) }, "CANCELLED"},
		"cancel-no-pod":    {func(t *testing.T, db *Store, s wp.Spec) { pinnedProtocol(t, db, s); cancelProtocol(t, db, s) }, "CANCELLED"},
		"cancel-submitting": {func(t *testing.T, db *Store, s wp.Spec) {
			startProtocol(t, db, s)
			submit(t, db, cancelProtocol(t, db, s))
		}, "CANCELLED"},
		"cancel-unknown": {func(t *testing.T, db *Store, s wp.Spec) {
			startProtocol(t, db, s)
			m := cancelProtocol(t, db, s)
			submit(t, db, m)
			if err := db.MarkMaintenanceUnknown(context.Background(), m.ID); err != nil {
				t.Fatal(err)
			}
		}, "CANCELLED"},
		"unknown-attempt": {func(t *testing.T, db *Store, s wp.Spec) {
			startProtocol(t, db, s)
			cancelProtocol(t, db, s)
			if _, err := db.db.Exec(`UPDATE task_attempts SET state='UNKNOWN' WHERE id=?`, s.AttemptID); err != nil {
				t.Fatal(err)
			}
		}, "CANCELLED"},
		"failed-turn": {func(t *testing.T, db *Store, s wp.Spec) {
			turn := startProtocol(t, db, s)
			if err := db.SettleExecutionTurn(context.Background(), wp.TurnReceipt{Version: wp.Version, Binding: turn.Request.Binding, OperationID: turn.Request.OperationID, Revision: 1, State: wp.Failed, ErrorCode: "validation_failed"}); err != nil {
				t.Fatal(err)
			}
			if _, err := db.QueueFailedTurn(context.Background(), s.TaskID, s.AttemptID); err != nil {
				t.Fatal(err)
			}
		}, "VALIDATION_FAILED"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			db, s := protocolFixture(t)
			tc.prepare(t, db, s)
			before, err := db.GetExecutionMaintenance(ctx, s.TaskID, s.AttemptID)
			if err != nil {
				t.Fatal(err)
			}
			m, marked, err := db.RecordPlatformTerminal(ctx, platformTerminalInput(t, db, s), "BackoffLimitExceeded")
			if err != nil || !marked || m.ID != before.ID || m.Outcome != tc.outcome || m.State != "SETTLED" {
				t.Fatalf("maintenance=%+v marked=%v err=%v", m, marked, err)
			}
			got, err := db.GetCancellation(ctx, m.ID)
			if err != nil || got.State != "SETTLED" || !got.TerminalRecorded || got.StopReceipt != nil || got.AbsenceBinding != nil || (got.StopRequest == nil) != (before.StopRequest == nil) {
				t.Fatalf("stored=%+v err=%v", got, err)
			}
			attempt, err := db.GetAttempt(ctx, s.TaskID, s.AttemptID)
			if err != nil || string(attempt.State) != tc.outcome {
				t.Fatalf("attempt=%s err=%v", attempt.State, err)
			}
			want := "FAILED"
			if tc.outcome == "CANCELLED" {
				want = "CANCELLED"
			}
			h, err := db.GetExecutionHandle(ctx, s.AttemptID)
			if err != nil || h.State != want || h.OperationID != "" {
				t.Fatalf("handle=%+v err=%v", h, err)
			}
			task, err := db.GetTask(ctx, s.TaskID)
			if err != nil || string(task.State) != want {
				t.Fatalf("task=%s err=%v", task.State, err)
			}
			if err := db.MaintenanceAllowsRelease(ctx, s.TaskID, s.AttemptID); err != nil {
				t.Fatal("release refused", err)
			}
		})
	}
}

func TestPlatformTerminalIsDurableAndIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, s := protocolFixture(t)
	startProtocol(t, db, s)
	observed := platformTerminalInput(t, db, s)
	first, marked, err := db.RecordPlatformTerminal(ctx, observed, "not an identifier")
	if err != nil || !marked {
		t.Fatal(marked, err)
	}
	var payload string
	if err := db.db.QueryRow(`SELECT payload_json FROM task_events WHERE id=?`, "platform-terminal-"+s.AttemptID).Scan(&payload); err != nil || strings.Contains(payload, "identifier") {
		t.Fatal("upstream text was recorded", payload, err)
	}
	db = reopenMaintenanceStore(t, db)
	if err := db.MaintenanceAllowsRelease(ctx, s.TaskID, s.AttemptID); err != nil {
		t.Fatal("proof lost at restart", err)
	}
	replay := func(when string, in ExecutionInput) {
		t.Helper()
		before := platformTerminalLedger(t, db)
		again, marked, err := db.RecordPlatformTerminal(ctx, in, "DeadlineExceeded")
		if err != nil || !marked || again.ID != first.ID {
			t.Fatalf("%s: replay=%+v marked=%v err=%v", when, again, marked, err)
		}
		if platformTerminalLedger(t, db) != before {
			t.Fatalf("%s: replay wrote", when)
		}
	}
	replay("stale input", observed)
	replay("current input", platformTerminalInput(t, db, s))
	foreign := observed
	foreign.Binding.JobUID = "another-job"
	if _, marked, err := db.RecordPlatformTerminal(ctx, foreign, ""); marked || !errors.Is(err, ErrExecutionProtocolConflict) {
		t.Fatal("another Job UID accepted", marked, err)
	}
	if _, err := db.BeginExecutionRelease(ctx, s.TaskID, s.AttemptID); err != nil {
		t.Fatal(err)
	}
	replay("during release", observed)
	if err := db.EndExecutionRelease(ctx, s.TaskID, s.AttemptID); err != nil {
		t.Fatal(err)
	}
	replay("after release", observed)
	if platformTerminalMarkers(t, db) != 1 {
		t.Fatal("marker duplicated")
	}
	if err := db.CompleteMaintenanceCleanup(ctx, first.ID); err != nil {
		t.Fatal("cleanup not completed", err)
	}
}

// A record settled by another proof is left alone and is not reported marked.
func TestPlatformTerminalLeavesOtherSettlement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, s := protocolFixture(t)
	startProtocol(t, db, s)
	m := cancelProtocol(t, db, s)
	in := platformTerminalInput(t, db, s)
	if err := db.RecordMaintenanceAbsence(ctx, m.ID, in.Binding); err != nil {
		t.Fatal(err)
	}
	before := platformTerminalLedger(t, db)
	if _, marked, err := db.RecordPlatformTerminal(ctx, in, ""); marked || err != nil {
		t.Fatal(marked, err)
	}
	if platformTerminalLedger(t, db) != before {
		t.Fatal("settled maintenance was rewritten")
	}
}

func TestPlatformTerminalRefusalsWriteNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exec := func(t *testing.T, db *Store, query string, args ...any) {
		t.Helper()
		if _, err := db.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	operation := func(kind string) func(*testing.T, *Store, wp.Spec) ExecutionInput {
		return func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			pinnedProtocol(t, db, s)
			exec(t, db, `UPDATE execution_handles SET state='UNKNOWN',op_id='operation-1',op_kind=? WHERE attempt_id=?`, kind, s.AttemptID)
			return platformTerminalInput(t, db, s)
		}
	}
	// waiting leaves a cancellation that waits for a started worker and then
	// changes a row as only a raw writer could.
	waiting := func(change string) func(*testing.T, *Store, wp.Spec) ExecutionInput {
		return func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			startProtocol(t, db, s)
			cancelProtocol(t, db, s)
			for _, trigger := range []string{"execution_input_identity_update", "execution_maintenance_identity"} {
				exec(t, db, `DROP TRIGGER `+trigger)
			}
			exec(t, db, change)
			return platformTerminalInput(t, db, s)
		}
	}
	waitingOperation := func(kind string) func(*testing.T, *Store, wp.Spec) ExecutionInput {
		return waiting(`UPDATE execution_handles SET op_kind='` + kind + `'; UPDATE execution_maintenance SET original_op_kind='` + kind + `'`)
	}
	started := func(change string) func(*testing.T, *Store, wp.Spec) ExecutionInput {
		return func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			startProtocol(t, db, s)
			exec(t, db, `DROP TRIGGER execution_input_identity_update`)
			exec(t, db, change)
			return platformTerminalInput(t, db, s)
		}
	}
	for name, tc := range map[string]struct {
		prepare func(*testing.T, *Store, wp.Spec) ExecutionInput
		want    error
	}{
		"waiting-create-op":            {waitingOperation(ExecutionOperationCreate), ErrExecutionProtocolConflict},
		"waiting-cancel-op":            {waitingOperation(ExecutionOperationCancel), ErrExecutionProtocolConflict},
		"waiting-release-op":           {waitingOperation(ExecutionOperationRelease), ErrExecutionProtocolConflict},
		"waiting-foreign-op":           {waiting(`UPDATE execution_handles SET op_id='operation-1'`), ErrExecutionProtocolConflict},
		"waiting-foreign-kind":         {waiting(`UPDATE execution_handles SET op_kind='SEAL'`), ErrExecutionProtocolConflict},
		"waiting-not-cancelled":        {waiting(`UPDATE execution_inputs SET cancel_requested=0`), ErrExecutionProtocolConflict},
		"waiting-foreign-cancellation": {waiting(`UPDATE execution_inputs SET cancellation_id='another'`), ErrExecutionProtocolConflict},
		"waiting-foreign-revision":     {waiting(`UPDATE execution_inputs SET revision=revision+1`), ErrExecutionProtocolConflict},
		"job-id-without-uid":           {started(`UPDATE execution_inputs SET job_uid=''`), ErrExecutionProtocolConflict},
		"job-uid-without-id":           {started(`UPDATE execution_inputs SET job_id=''; UPDATE execution_handles SET external_id=''`), ErrExecutionProtocolConflict},
		"completed-attempt":            {started(`UPDATE task_attempts SET state='COMPLETED'`), ErrExecutionProtocolConflict},
		"foreign-job-id": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			startProtocol(t, db, s)
			in := platformTerminalInput(t, db, s)
			in.JobID = "another-job"
			return in
		}, ErrExecutionProtocolConflict},
		"create-op":       {operation(ExecutionOperationCreate), ErrExecutionProtocolConflict},
		"cancel-op":       {operation(ExecutionOperationCancel), ErrExecutionProtocolConflict},
		"release-op":      {operation(ExecutionOperationRelease), ErrExecutionProtocolConflict},
		"foreign-message": {operation(ExecutionOperationMessage), ErrExecutionProtocolConflict},
		"foreign-seal":    {operation(ExecutionOperationSeal), ErrExecutionProtocolConflict},
		"released": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			pinnedProtocol(t, db, s)
			exec(t, db, `UPDATE execution_handles SET state='RELEASED' WHERE attempt_id=?`, s.AttemptID)
			return platformTerminalInput(t, db, s)
		}, ErrExecutionProtocolConflict},
		"foreign-handle": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			pinnedProtocol(t, db, s)
			exec(t, db, `UPDATE execution_handles SET external_id='another-job' WHERE attempt_id=?`, s.AttemptID)
			return platformTerminalInput(t, db, s)
		}, ErrExecutionProtocolConflict},
		"release-progress": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			pinnedProtocol(t, db, s)
			if _, _, err := db.EnsureReleaseProgress(ctx, ReleaseProgressRequest{TaskID: s.TaskID, AttemptID: s.AttemptID, VMID: 3001, Generation: "gen", KubeNode: "node"}); err != nil {
				t.Fatal(err)
			}
			if err := db.UpdateReleaseProgress(ctx, s.TaskID, s.AttemptID, ReleaseStepDrain, ReleaseStateRunning, ""); err != nil {
				t.Fatal(err)
			}
			return platformTerminalInput(t, db, s)
		}, ErrCancellationConflict},
		"custody": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			sealed := sealedProtocol(t, db, s)
			if err := db.RecordExecutionCustody(ctx, sealed, custodyReference(s, sealed)); err != nil {
				t.Fatal(err)
			}
			return platformTerminalInput(t, db, s)
		}, ErrExecutionProtocolConflict},
		"completion": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			succeededProtocol(t, db, s)
			if _, err := db.RecordAttemptCompletion(ctx, CompletionRecord{ID: "completion-" + s.AttemptID, TaskID: s.TaskID, AttemptID: s.AttemptID, Command: "true", ValidationState: "PASSED", Branch: s.Branch, CommitSHA: strings.Repeat("d", 40)}); err != nil {
				t.Fatal(err)
			}
			return platformTerminalInput(t, db, s)
		}, ErrExecutionProtocolConflict},
		"seal-began-after-proof": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			succeededProtocol(t, db, s)
			in := platformTerminalInput(t, db, s)
			if _, _, err := db.BeginExecutionSeal(ctx, s.TaskID, s.AttemptID, 1); err != nil {
				t.Fatal(err)
			}
			return in
		}, ErrExecutionProtocolConflict},
		"seal-settled-after-proof": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			sealed := sealingProtocol(t, db, s)
			in := platformTerminalInput(t, db, s)
			if err := db.SettleExecutionSeal(ctx, sealed); err != nil {
				t.Fatal(err)
			}
			return in
		}, ErrExecutionProtocolConflict},
		"revision-moved-after-proof": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			succeededProtocol(t, db, s)
			in := platformTerminalInput(t, db, s)
			if _, err := db.BeginExecutionTurn(ctx, s.TaskID, s.AttemptID, 1, "next"); err != nil {
				t.Fatal(err)
			}
			return in
		}, ErrExecutionProtocolConflict},
		"failed-receipt": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			turn := startProtocol(t, db, s)
			if err := db.SettleExecutionTurn(ctx, wp.TurnReceipt{Version: wp.Version, Binding: turn.Request.Binding, OperationID: turn.Request.OperationID, Revision: 1, State: wp.Failed, ErrorCode: "validation_failed"}); err != nil {
				t.Fatal(err)
			}
			return platformTerminalInput(t, db, s)
		}, ErrExecutionProtocolConflict},
		"unknown-attempt": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			startProtocol(t, db, s)
			exec(t, db, `UPDATE task_attempts SET state='UNKNOWN' WHERE id=?`, s.AttemptID)
			return platformTerminalInput(t, db, s)
		}, ErrAttemptRequiresReconciliation},
		"terminal-attempt": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			startProtocol(t, db, s)
			exec(t, db, `UPDATE task_attempts SET state='PROVIDER_FAILED' WHERE id=?`, s.AttemptID)
			return platformTerminalInput(t, db, s)
		}, ErrExecutionProtocolConflict},
		"bare-cancellation": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			startProtocol(t, db, s)
			if _, err := db.RequestExecutionCancellation(ctx, s.TaskID, s.AttemptID, 1, "cancel-1"); err != nil {
				t.Fatal(err)
			}
			return platformTerminalInput(t, db, s)
		}, ErrExecutionProtocolConflict},
		"foreign-maintenance-binding": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			pinnedProtocol(t, db, s)
			m := cancelProtocol(t, db, s)
			exec(t, db, `DROP TRIGGER execution_maintenance_binding`)
			exec(t, db, `UPDATE execution_maintenance SET binding_json=replace(binding_json,'"job-uid"','"another-uid"') WHERE id=?`, m.ID)
			return platformTerminalInput(t, db, s)
		}, ErrExecutionProtocolConflict},
		"no-job-uid": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			in, _, err := db.PinExecutionInput(ctx, s, "initial", "key-1", strings.Repeat("e", 64))
			if err != nil {
				t.Fatal(err)
			}
			return in
		}, ErrExecutionProtocolConflict},
		"foreign-job-uid": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			startProtocol(t, db, s)
			in := platformTerminalInput(t, db, s)
			in.Binding.JobUID = "another-uid"
			return in
		}, ErrExecutionProtocolConflict},
		"foreign-spec": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			startProtocol(t, db, s)
			in := platformTerminalInput(t, db, s)
			in.Binding.SpecSHA256 = strings.Repeat("9", 64)
			return in
		}, ErrExecutionProtocolConflict},
		"event-insert-fails": {func(t *testing.T, db *Store, s wp.Spec) ExecutionInput {
			startProtocol(t, db, s)
			exec(t, db, `CREATE TRIGGER reject_terminal BEFORE INSERT ON task_events WHEN NEW.event_type='task.failed' BEGIN SELECT RAISE(ABORT,'synthetic'); END`)
			return platformTerminalInput(t, db, s)
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			db, s := protocolFixture(t)
			in := tc.prepare(t, db, s)
			before := platformTerminalLedger(t, db)
			_, marked, err := db.RecordPlatformTerminal(ctx, in, "DeadlineExceeded")
			if err == nil || marked || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Errorf("marked=%v err=%v want=%v", marked, err, tc.want)
			}
			if platformTerminalLedger(t, db) != before {
				t.Error("refusal wrote")
			}
		})
	}
}

// The payload can be edited by a raw writer, so every use checks it again, also
// against the rows it binds. ?1 is the marker's id.
func TestForgedPlatformTerminalMarkerAllowsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, change := range map[string]string{
		"job-uid":         `UPDATE task_events SET payload_json=replace(payload_json,'"job-uid"','"another"') WHERE id=?`,
		"job-id":          `UPDATE task_events SET payload_json=replace(payload_json,'"job-name"','"another"') WHERE id=?`,
		"handle":          `UPDATE task_events SET payload_json=json_set(payload_json,'$.handle_id','another') WHERE id=?`,
		"spec":            `UPDATE task_events SET payload_json=json_set(payload_json,'$.spec_sha256','another') WHERE id=?`,
		"attempt":         `UPDATE task_events SET payload_json=json_set(payload_json,'$.attempt_id','another') WHERE id=?`,
		"extra":           `UPDATE task_events SET payload_json=json_set(payload_json,'$.extra','x') WHERE id=?`,
		"type":            `UPDATE task_events SET event_type='task.note' WHERE id=?`,
		"event-task":      `UPDATE task_events SET task_id='another' WHERE id=?`,
		"empty":           `UPDATE task_events SET payload_json='' WHERE id=?`,
		"event-attempt":   `UPDATE task_events SET attempt_id='another' WHERE id=?`,
		"external-handle": `UPDATE execution_handles SET external_id='another' WHERE 'platform-terminal-'||attempt_id=?`,
		"no-job-id": `UPDATE execution_inputs SET job_id='' WHERE 'platform-terminal-'||attempt_id=?1;
			UPDATE execution_handles SET external_id='' WHERE 'platform-terminal-'||attempt_id=?1;
			UPDATE task_events SET payload_json=json_set(payload_json,'$.job_id','') WHERE id=?1`,
		"no-job-uid": `UPDATE execution_inputs SET job_uid='' WHERE 'platform-terminal-'||attempt_id=?1;
			UPDATE task_events SET payload_json=json_set(payload_json,'$.job_uid','') WHERE id=?1`,
	} {
		t.Run(name, func(t *testing.T) {
			db, s := protocolFixture(t)
			startProtocol(t, db, s)
			in := platformTerminalInput(t, db, s)
			if _, marked, err := db.RecordPlatformTerminal(ctx, in, "DeadlineExceeded"); err != nil || !marked {
				t.Fatal(marked, err)
			}
			if _, err := db.db.Exec(`DROP TRIGGER execution_input_identity_update`); err != nil {
				t.Fatal(err)
			}
			for _, statement := range strings.Split(change, ";") {
				if _, err := db.db.Exec(statement, "platform-terminal-"+s.AttemptID); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.MaintenanceAllowsRelease(ctx, s.TaskID, s.AttemptID); err == nil {
				t.Error("release allowed")
			}
			if _, err := db.BeginExecutionRelease(ctx, s.TaskID, s.AttemptID); err == nil {
				t.Error("release admitted")
			}
			if _, marked, err := db.RecordPlatformTerminal(ctx, in, "DeadlineExceeded"); err == nil || marked {
				t.Error("forged marker replayed", marked, err)
			}
		})
	}
	// An invalid marker is no proof for an attempt of unknown outcome either.
	t.Run("unknown-attempt", func(t *testing.T) {
		db, s := protocolFixture(t)
		pinnedProtocol(t, db, s)
		m := cancelProtocol(t, db, s)
		if _, err := db.db.Exec(`UPDATE task_attempts SET state='UNKNOWN' WHERE id=?`, s.AttemptID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.db.Exec(`INSERT INTO task_events(id,task_id,attempt_id,event_type,payload_json,created_at) VALUES(?,?,?,'execution.platform_terminal','{}','2026-12-24T00:00:00Z')`, "platform-terminal-"+s.AttemptID, s.TaskID, s.AttemptID); err != nil {
			t.Fatal(err)
		}
		if settled, err := db.SettleNeverStarted(ctx, m.ID); settled || !errors.Is(err, ErrAttemptRequiresReconciliation) {
			t.Fatal("unknown attempt settled", settled, err)
		}
	})
	// A marker alone settles nothing: the maintenance record is still needed.
	db, s := protocolFixture(t)
	startProtocol(t, db, s)
	m := cancelProtocol(t, db, s)
	h, err := db.GetExecutionHandle(ctx, s.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	in := platformTerminalInput(t, db, s)
	payload, _ := json.Marshal(struct {
		AttemptID  string `json:"attempt_id"`
		HandleID   string `json:"handle_id"`
		JobID      string `json:"job_id"`
		JobUID     string `json:"job_uid"`
		SpecSHA256 string `json:"spec_sha256"`
		Reason     string `json:"reason"`
	}{s.AttemptID, h.ID, in.JobID, in.Binding.JobUID, in.Binding.SpecSHA256, ""})
	if _, err := db.db.Exec(`INSERT INTO task_events(id,task_id,attempt_id,event_type,payload_json,created_at) VALUES(?,?,?,'execution.platform_terminal',?,'2026-12-24T00:00:00Z')`, "platform-terminal-"+s.AttemptID, s.TaskID, s.AttemptID, string(payload)); err != nil {
		t.Fatal(err)
	}
	if db.MaintenanceAllowsRelease(ctx, s.TaskID, s.AttemptID) == nil {
		t.Error("unsettled maintenance released")
	}
	if _, marked, err := db.RecordPlatformTerminal(ctx, in, ""); err == nil || marked {
		t.Error("marker without its ledger effects accepted", marked, err)
	}
	if got, err := db.GetCancellation(ctx, m.ID); err != nil || got.State != "REQUESTED" {
		t.Error("maintenance changed", got.State, err)
	}
}

// The revision fence of the record refuses everything the lost worker, or a
// caller that still holds an older view, could write later.
func TestPlatformTerminalFencesLateEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	record := func(t *testing.T, db *Store, s wp.Spec) {
		t.Helper()
		if _, marked, err := db.RecordPlatformTerminal(ctx, platformTerminalInput(t, db, s), ""); err != nil || !marked {
			t.Fatal(marked, err)
		}
	}
	t.Run("turn", func(t *testing.T) {
		db, s := protocolFixture(t)
		turn := startProtocol(t, db, s)
		record(t, db, s)
		if db.SettleExecutionTurn(ctx, successReceipt(turn)) == nil {
			t.Fatal("late receipt accepted")
		}
		if _, err := db.BeginExecutionTurn(ctx, s.TaskID, s.AttemptID, 2, "next"); err == nil {
			t.Fatal("new turn admitted")
		}
	})
	t.Run("seal", func(t *testing.T) {
		db, s := protocolFixture(t)
		sealed := sealingProtocol(t, db, s)
		record(t, db, s)
		if db.SettleExecutionSeal(ctx, sealed) == nil {
			t.Fatal("late seal accepted")
		}
	})
	t.Run("custody", func(t *testing.T) {
		db, s := protocolFixture(t)
		sealed := sealedProtocol(t, db, s)
		record(t, db, s)
		if db.RecordExecutionCustody(ctx, sealed, custodyReference(s, sealed)) == nil {
			t.Fatal("late custody accepted")
		}
	})
	t.Run("cancel", func(t *testing.T) {
		db, s := protocolFixture(t)
		startProtocol(t, db, s)
		record(t, db, s)
		if _, err := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{ExpectedAttemptID: s.AttemptID}); !errors.Is(err, ErrCancellationConflict) {
			t.Fatal("late cancellation", err)
		}
		task, next, err := db.RetryTask(ctx, s.TaskID)
		if err != nil || next.ID == s.AttemptID {
			t.Fatal("explicit retry refused", task, err)
		}
	})
	t.Run("pod-pinned-after-marker", func(t *testing.T) {
		db, s := protocolFixture(t)
		pinnedProtocol(t, db, s)
		record(t, db, s)
		if _, err := db.db.Exec(`UPDATE execution_inputs SET pod_name='pod-name',pod_uid='pod-uid' WHERE attempt_id=?`, s.AttemptID); err != nil {
			t.Fatal(err)
		}
		if err := db.MaintenanceAllowsRelease(ctx, s.TaskID, s.AttemptID); err != nil {
			t.Fatal("concurrent Pod pin blocked release", err)
		}
	})
}
