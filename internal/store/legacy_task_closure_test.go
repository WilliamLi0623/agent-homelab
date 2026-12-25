package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

// The 13 legacy PLANNED tasks of the settlement sheet: E1-E7 and R1 (attempt
// fenced by a RELEASED handle) and C1-C5 (claim and LEGACY admission removed).
var sheetPlannedTasks = []string{"E1", "E2", "E3", "E4", "E5", "E6", "E7", "R1", "C1", "C2", "C3", "C4", "C5"}

// settleSheet runs S01-S18 exactly as the sheet-order test does.
func settleSheet(t *testing.T, s *Store, ids legacySheetIDs, skip ...string) {
	t.Helper()
	skipped := map[string]bool{}
	for _, name := range skip {
		skipped[name] = true
	}
	for _, name := range sheetOrder {
		if skipped[name] {
			continue
		}
		if _, err := s.SettleLegacyUnknown(context.Background(), legacyRequest(legacyRow(t, s, ids[name]), sheetOutcomes[name], nonceFor(name))); err != nil {
			t.Fatalf("%s settle: %v", name, err)
		}
	}
}

func legacyTask(t *testing.T, s *Store, taskID string) LegacyTaskRow {
	t.Helper()
	candidates, err := s.ListLegacyClosableTasks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range candidates {
		if candidate.Task.TaskID == taskID {
			return candidate.Task
		}
	}
	t.Fatalf("task %s is not listed", taskID)
	return LegacyTaskRow{}
}

// readTaskRow reads any task's row, listed or not (test seam for refusals).
func readTaskRow(t *testing.T, s *Store, taskID string) LegacyTaskRow {
	t.Helper()
	row, err := readLegacyTaskRow(context.Background(), s.db, taskID)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func closeRequest(row LegacyTaskRow, nonce string) LegacyTaskClosure {
	return LegacyTaskClosure{Expected: row, Nonce: nonce,
		Audit: ReconcileAudit{Operator: LegacySettlementOperator, Confirmation: "owner confirmed close", EvidenceRef: "sha256:" + strings.Repeat("cd", 32)}}
}

func closeNonce(name string) string { return "close-" + strings.ToLower(name) + "-0123456789" }

func taskAndAttemptStates(t *testing.T, s *Store, task string) (string, []string) {
	t.Helper()
	var state string
	if err := s.db.QueryRow(`SELECT state FROM tasks WHERE id=?`, task).Scan(&state); err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Query(`SELECT state FROM task_attempts WHERE task_id=? ORDER BY attempt_number`, task)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var attempts []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			t.Fatal(err)
		}
		attempts = append(attempts, a)
	}
	return state, attempts
}

func TestLegacyTaskClosureClosesAllThirteenSheetTasks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, path, ids := openLegacySheet(t)
	settleSheet(t, s, ids)
	candidates, err := s.ListLegacyClosableTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != len(sheetPlannedTasks) {
		t.Fatalf("listed %d tasks: %+v", len(candidates), candidates)
	}
	for _, candidate := range candidates {
		if !candidate.Closable || candidate.Refusal != "" {
			t.Fatalf("candidate not closable: %+v", candidate)
		}
	}
	// E8, E9, E10 are SUCCEEDED and are not candidates.
	for _, candidate := range candidates {
		for _, done := range []string{"E8", "E9", "E10"} {
			if candidate.Task.TaskID == ids[done+"-task"] {
				t.Fatalf("terminal task %s listed", done)
			}
		}
	}
	doneTasks := `SELECT * FROM tasks WHERE id IN ('` + ids["E8-task"] + `','` + ids["E9-task"] + `','` + ids["E10-task"] + `') ORDER BY id`
	untouched := revivalRows(t, s.db, doneTasks)
	for _, name := range sheetPlannedTasks {
		row := legacyTask(t, s, ids[name+"-task"])
		if len(row.Attempts) != 1 || len(row.Attempts[0].Fences) == 0 || row.Attempts[0].Fences[0].Nonce != nonceFor(name) {
			t.Fatalf("%s row = %+v", name, row)
		}
		request := closeRequest(row, closeNonce(name))
		before := legacySnapshot(t, s)
		plan, err := s.PlanLegacyTaskClosure(ctx, request)
		if err != nil {
			t.Fatalf("%s dry-run: %v", name, err)
		}
		if plan.Kind != LegacyCloseTask || plan.Outcome != LegacyOutcomeClosedBySettlement || plan.BeforeSHA256 == "" || len(plan.Changes) < 4 {
			t.Fatalf("%s plan = %+v", name, plan)
		}
		if after := legacySnapshot(t, s); after != before {
			t.Fatalf("%s dry-run wrote", name)
		}
		receipt, err := s.CloseLegacyTask(ctx, request)
		if err != nil {
			t.Fatalf("%s close: %v", name, err)
		}
		if receipt.Kind != LegacyCloseTask || receipt.Outcome != LegacyOutcomeClosedBySettlement || receipt.EventType != "task.legacy_closed" || receipt.Task == nil || receipt.Task.TaskID != ids[name+"-task"] {
			t.Fatalf("%s receipt = %+v", name, receipt)
		}
		read, found, err := s.GetLegacySettlement(ctx, request.Nonce)
		if err != nil || !found || read.EventID != receipt.EventID || read.Task == nil || read.BeforeSHA256 != plan.BeforeSHA256 || read.EvidenceRef != request.Audit.EvidenceRef || read.Outcome != LegacyOutcomeClosedBySettlement {
			t.Fatalf("%s read-back = %+v found=%v err=%v", name, read, found, err)
		}
		state, attempts := taskAndAttemptStates(t, s, ids[name+"-task"])
		if state != string(domain.TaskCancelled) || len(attempts) != 1 || attempts[0] != string(domain.AttemptCancelled) {
			t.Fatalf("%s states = %s %v", name, state, attempts)
		}
		var payload string
		if err := s.db.QueryRow(`SELECT payload_json FROM task_events WHERE id=? AND event_type='task.legacy_closed'`, receipt.EventID).Scan(&payload); err != nil {
			t.Fatal(err)
		}
		var audit map[string]string
		if err := json.Unmarshal([]byte(payload), &audit); err != nil || audit["outcome"] != LegacyOutcomeClosedBySettlement || audit["settled_by"] != nonceFor(name) || audit["evidence_ref"] != request.Audit.EvidenceRef || audit["task_state"] != "CANCELLED" {
			t.Fatalf("%s audit = %s", name, payload)
		}
		var resolution, step string
		if err := s.db.QueryRow(`SELECT resolution, step FROM release_recovery_confirmations WHERE nonce=?`, request.Nonce).Scan(&resolution, &step); err != nil || resolution != LegacyOutcomeClosedBySettlement || step != LegacyCloseTask {
			t.Fatalf("%s ledger = %s %s %v", name, resolution, step, err)
		}
	}
	if left, err := s.ListLegacyClosableTasks(ctx); err != nil || len(left) != 0 {
		t.Fatalf("left = %+v %v", left, err)
	}
	if now := revivalRows(t, s.db, doneTasks); now != untouched {
		t.Fatal("a closure touched a task outside its own")
	}
	var claims, admissions, unknown int
	if err := s.db.QueryRow(`SELECT (SELECT count(*) FROM capacity_nodes), (SELECT count(*) FROM execution_capacity_admissions), (SELECT count(*) FROM execution_handles WHERE state<>'RELEASED')`).Scan(&claims, &admissions, &unknown); err != nil || claims+admissions+unknown != 0 {
		t.Fatalf("a closure created work: claims=%d admissions=%d live handles=%d err=%v", claims, admissions, unknown, err)
	}
	// Restart: receipts survive; closed tasks are never retried or dispatched.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for _, name := range sheetPlannedTasks {
		if _, found, err := reopened.GetLegacySettlement(ctx, closeNonce(name)); err != nil || !found {
			t.Fatalf("%s closure receipt after restart: %v %v", name, found, err)
		}
		task, attempt := ids[name+"-task"], ids[name+"-attempt"]
		if _, _, err := reopened.RetryTask(ctx, task); !errors.Is(err, ErrTaskClosedByLegacySettlement) {
			t.Fatalf("%s retry after closure: %v", name, err)
		}
		if _, _, err := reopened.RetryTaskWithRoute(ctx, task, "worker", AttemptRouteSnapshot{Mode: "normal", Generation: 1, Role: "worker", Provider: "p", Model: "m", WireAPI: "responses", ReasoningEffort: "high", BaseURL: "https://example.invalid/v1", SecretName: "worker-route", SecretKey: "api-key"}); !errors.Is(err, ErrTaskClosedByLegacySettlement) {
			t.Fatalf("%s retry with route after closure: %v", name, err)
		}
		if err := reopened.CheckExecutionAdmission(ctx, task, attempt); err == nil {
			t.Fatalf("%s dispatch admission after closure", name)
		}
		if _, _, err := reopened.ClaimCapacity(ctx, CapacityClaimRequest{TaskID: task, AttemptID: attempt, Generation: "new", Priority: 1}); err == nil {
			t.Fatalf("%s provisioned after closure", name)
		}
		if handle, created, err := reopened.BeginExecutionCreate(ctx, task, attempt, "k3s", "new-job-"+strings.ToLower(name)); created || (err == nil && handle.State != ExecutionHandleReleased) {
			t.Fatalf("%s execution created after closure: created=%v handle=%+v err=%v", name, created, handle, err)
		}
		if _, err := reopened.RequestTaskCancellation(ctx, task, CancellationRequest{}); err == nil {
			t.Fatalf("%s cancellation request after closure", name)
		}
	}
	var attemptsTotal int
	if err := reopened.db.QueryRow(`SELECT count(*) FROM task_attempts`).Scan(&attemptsTotal); err != nil || attemptsTotal != 16 {
		t.Fatalf("attempts after closure = %d %v", attemptsTotal, err)
	}
}

func TestLegacyTaskClosureRefusalsWriteNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	type tc struct {
		name   string
		settle bool
		setup  func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure
		want   error
	}
	cases := []tc{
		{"not-planned/state-changed-after-listing", true, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			r := closeRequest(legacyTask(t, s, ids["E1-task"]), closeNonce("x"))
			if _, err := s.db.Exec(`UPDATE tasks SET state='FAILED' WHERE id=?`, ids["E1-task"]); err != nil {
				t.Fatal(err)
			}
			return r
		}, ErrLegacyCloseNotPlanned},
		{"not-planned/succeeded-task", true, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			return closeRequest(readTaskRow(t, s, ids["E8-task"]), closeNonce("x"))
		}, ErrLegacyCloseNotPlanned},
		{"not-fenced/no-settlement", false, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			return closeRequest(readTaskRow(t, s, ids["E1-task"]), closeNonce("x"))
		}, ErrLegacyCloseNotFenced},
		{"not-fenced/capacity-unsettled", true, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			// R1 settled, its own S01 fence; C1 left unsettled.
			return closeRequest(readTaskRow(t, s, ids["C1-task"]), closeNonce("x"))
		}, ErrLegacyCloseNotFenced},
		{"not-fenced/claim-after-settlement", true, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			r := closeRequest(legacyTask(t, s, ids["C2-task"]), closeNonce("x"))
			if _, err := s.db.Exec(`INSERT INTO capacity_nodes(id,vmid,generation,task_id,attempt_id,priority,state,created_at) VALUES ('claim-c2',3002,'gen-new',?,?,1,'CLAIMED','2026-12-01T00:00:00Z')`, ids["C2-task"], ids["C2-attempt"]); err != nil {
				t.Fatal(err)
			}
			return r
		}, ErrLegacyCloseNotFenced},
		{"not-fenced/second-unsettled-attempt", true, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			if _, err := s.db.Exec(`INSERT INTO task_attempts(id,task_id,attempt_number,model_profile,state,created_at) VALUES ('attempt-second',?,2,'worker','CREATED','2026-12-01T00:00:00Z')`, ids["E2-task"]); err != nil {
				t.Fatal(err)
			}
			return closeRequest(readTaskRow(t, s, ids["E2-task"]), closeNonce("x"))
		}, ErrLegacyCloseNotFenced},
		{"not-fenced/maintenance", true, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			if _, err := s.db.Exec(`INSERT INTO execution_maintenance(id,task_id,attempt_id,request_key,outcome,state) VALUES ('m1',?,?,'k','CANCELLED','REQUESTED')`, ids["E3-task"], ids["E3-attempt"]); err != nil {
				t.Fatal(err)
			}
			return closeRequest(readTaskRow(t, s, ids["E3-task"]), closeNonce("x"))
		}, ErrLegacyCloseNotFenced},
		{"not-fenced/attempt-started", true, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			if _, err := s.db.Exec(`UPDATE task_attempts SET state='STARTING' WHERE id=?`, ids["E4-attempt"]); err != nil {
				t.Fatal(err)
			}
			return closeRequest(readTaskRow(t, s, ids["E4-task"]), closeNonce("x"))
		}, ErrLegacyCloseNotFenced},
		{"fence-mismatch/settled-by-another-nonce", true, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			row := legacyTask(t, s, ids["E5-task"])
			row.Attempts[0].Fences[0].Nonce = nonceFor("E6")
			return closeRequest(row, closeNonce("x"))
		}, ErrLegacyCloseFenceMismatch},
		{"fence-mismatch/fence-dropped", true, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			row := legacyTask(t, s, ids["E5-task"])
			row.Attempts[0].Fences = nil
			return closeRequest(row, closeNonce("x"))
		}, ErrLegacyCloseFenceMismatch},
		{"wrong-identity/objective", true, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			row := legacyTask(t, s, ids["E6-task"])
			row.Objective += " (edited)"
			return closeRequest(row, closeNonce("x"))
		}, ErrLegacySettlementIdentity},
		{"wrong-identity/attempt", true, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			row := legacyTask(t, s, ids["E6-task"])
			row.Attempts[0].AttemptID = ids["E7-attempt"]
			return closeRequest(row, closeNonce("x"))
		}, ErrLegacySettlementIdentity},
		{"changed-since-dry-run/attempt-state", true, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			r := closeRequest(legacyTask(t, s, ids["E7-task"]), closeNonce("x"))
			if _, err := s.PlanLegacyTaskClosure(ctx, r); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE task_attempts SET state='CANCELLED' WHERE id=?`, ids["E7-attempt"]); err != nil {
				t.Fatal(err)
			}
			return r
		}, ErrLegacySettlementChanged},
		{"reused-nonce/consumed-by-settlement", true, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			return closeRequest(legacyTask(t, s, ids["R1-task"]), nonceFor("E1"))
		}, ErrLegacySettlementNonceUsed},
		{"invalid/short-nonce", true, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			return closeRequest(legacyTask(t, s, ids["R1-task"]), "n1")
		}, ErrLegacySettlementInvalid},
		{"invalid/no-evidence", true, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			r := closeRequest(legacyTask(t, s, ids["R1-task"]), closeNonce("x"))
			r.Audit.EvidenceRef = " "
			return r
		}, ErrLegacySettlementInvalid},
		{"not-found", true, func(t *testing.T, s *Store, ids legacySheetIDs) LegacyTaskClosure {
			row := legacyTask(t, s, ids["R1-task"])
			row.TaskID = "task-missing"
			return closeRequest(row, closeNonce("x"))
		}, ErrLegacySettlementNotFound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, _, ids := openLegacySheet(t)
			if c.settle {
				settleSheet(t, s, ids, "C1")
			} else {
				settleSheet(t, s, ids, sheetOrder...)
			}
			request := c.setup(t, s, ids)
			before := legacySnapshot(t, s)
			if _, err := s.PlanLegacyTaskClosure(ctx, request); !errors.Is(err, c.want) {
				t.Fatalf("dry-run = %v, want %v", err, c.want)
			}
			if _, err := s.CloseLegacyTask(ctx, request); !errors.Is(err, c.want) {
				t.Fatalf("close = %v, want %v", err, c.want)
			}
			if after := legacySnapshot(t, s); after != before {
				t.Fatal("a refused closure wrote")
			}
		})
	}
}

func TestLegacyTaskClosureListingMarksUnfencedTasks(t *testing.T) {
	t.Parallel()
	s, _, ids := openLegacySheet(t)
	settleSheet(t, s, ids)
	if _, err := s.db.Exec(`INSERT INTO capacity_nodes(id,vmid,generation,task_id,attempt_id,priority,state,created_at) VALUES ('claim-c3',3011,'gen-new',?,?,1,'CLAIMED','2026-12-01T00:00:00Z')`, ids["C3-task"], ids["C3-attempt"]); err != nil {
		t.Fatal(err)
	}
	candidates, err := s.ListLegacyClosableTasks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range candidates {
		want := candidate.Task.TaskID != ids["C3-task"]
		if candidate.Closable != want || (!want && candidate.Refusal != "not_fenced") {
			t.Fatalf("candidate %+v", candidate)
		}
	}
}

func TestLegacyTaskClosureReusedNonceAfterCommitIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, ids := openLegacySheet(t)
	settleSheet(t, s, ids)
	if _, err := s.CloseLegacyTask(ctx, closeRequest(legacyTask(t, s, ids["E1-task"]), closeNonce("once"))); err != nil {
		t.Fatal(err)
	}
	before := legacySnapshot(t, s)
	if _, err := s.CloseLegacyTask(ctx, closeRequest(legacyTask(t, s, ids["E2-task"]), closeNonce("once"))); !errors.Is(err, ErrLegacySettlementNonceUsed) {
		t.Fatalf("second task with a consumed nonce: %v", err)
	}
	if after := legacySnapshot(t, s); after != before {
		t.Fatal("refused reuse wrote")
	}
}

func TestLegacyTaskClosureLostReplyIsSettledByReadBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, path, ids := openLegacySheet(t)
	settleSheet(t, s, ids)
	request := closeRequest(legacyTask(t, s, ids["C4-task"]), closeNonce("lost"))
	if _, err := s.CloseLegacyTask(ctx, request); err != nil { // the reply is lost
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	receipt, found, err := reopened.GetLegacySettlement(ctx, request.Nonce)
	if err != nil || !found || receipt.Kind != LegacyCloseTask || receipt.Task == nil || receipt.Task.TaskID != ids["C4-task"] || receipt.Task.State != "PLANNED" {
		t.Fatalf("read-back = %+v found=%v err=%v", receipt, found, err)
	}
	before := legacySnapshot(t, reopened)
	if _, err := reopened.CloseLegacyTask(ctx, request); !errors.Is(err, ErrLegacyCloseNotPlanned) && !errors.Is(err, ErrLegacySettlementNonceUsed) {
		t.Fatalf("resubmission = %v", err)
	}
	if after := legacySnapshot(t, reopened); after != before {
		t.Fatal("resubmission wrote")
	}
	if _, found, err := reopened.GetLegacySettlement(ctx, closeNonce("never-sent")); err != nil || found {
		t.Fatalf("unconsumed nonce read-back found=%v err=%v", found, err)
	}
}

func TestLegacyTaskClosureFailedCommitLeavesNonceUnconsumed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, ids := openLegacySheet(t)
	settleSheet(t, s, ids)
	request := closeRequest(legacyTask(t, s, ids["R1-task"]), closeNonce("crash"))
	if _, err := s.db.Exec(`CREATE TRIGGER crash_before_commit BEFORE INSERT ON task_events WHEN NEW.event_type='task.legacy_closed' BEGIN SELECT RAISE(ABORT,'injected crash'); END`); err != nil {
		t.Fatal(err)
	}
	before := legacySnapshot(t, s)
	if _, err := s.CloseLegacyTask(ctx, request); err == nil {
		t.Fatal("closure committed through an injected failure")
	}
	if _, found, err := s.GetLegacySettlement(ctx, request.Nonce); err != nil || found {
		t.Fatalf("nonce consumed by a rolled-back write: found=%v err=%v", found, err)
	}
	if after := legacySnapshot(t, s); after != before {
		t.Fatal("rolled-back closure left a write")
	}
	if _, err := s.db.Exec(`DROP TRIGGER crash_before_commit`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CloseLegacyTask(ctx, request); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyTaskClosureConcurrentSubmissionsCloseOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, ids := openLegacySheet(t)
	settleSheet(t, s, ids)
	row := legacyTask(t, s, ids["E3-task"])
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = s.CloseLegacyTask(ctx, closeRequest(row, closeNonce(fmt.Sprintf("race-%d", i))))
		}(i)
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrLegacyCloseNotPlanned):
		default:
			t.Fatalf("racing closure: %v", err)
		}
	}
	var ledger, events int
	if err := s.db.QueryRow(`SELECT (SELECT count(*) FROM release_recovery_confirmations WHERE step=?), (SELECT count(*) FROM task_events WHERE event_type='task.legacy_closed')`, LegacyCloseTask).Scan(&ledger, &events); err != nil || ok != 1 || ledger != 1 || events != 1 {
		t.Fatalf("successes=%d ledger=%d events=%d err=%v", ok, ledger, events, err)
	}
}
