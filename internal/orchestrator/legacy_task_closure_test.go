package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// After a legacy task closure, the real capacity adapter and executor never
// provision or start anything for the closed task, and the task cannot be
// retried: closing is record-only and final. Covers a C-shaped task (claim
// settled away, no handle left) and an E-shaped one (RELEASED handle).
func TestLegacyTaskClosureIsNeverDispatchedOrRetried(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{store.LegacySettleCapacity, store.LegacySettleExecution} {
		t.Run(kind, func(t *testing.T) {
			db, path, task, attempt := p18Fixture(t)
			ctx := context.Background()
			runtime := &adapterRuntime{}
			ops := &adapterReleaseOps{}
			adapter := NewCapacityAdapterWithConfig(db, capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops})
			raw, err := sql.Open("sqlite", path+"?_pragma=busy_timeout%3d5000")
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := raw.Exec(query, args...); err != nil {
					t.Fatalf("%s: %v", query, err)
				}
			}
			outcome := store.LegacyOutcomeExecutionFailed
			if kind == store.LegacySettleCapacity {
				if _, err := adapter.Create(ctx, ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID}); err != nil {
					t.Fatal(err)
				}
				exec(`UPDATE capacity_nodes SET state='UNKNOWN' WHERE task_id=? AND attempt_id=?`, task.ID, attempt.ID)
				exec(`UPDATE execution_capacity_admissions SET phase='LEGACY' WHERE attempt_id=?`, attempt.ID)
				outcome = store.LegacyOutcomeCapacityAbsent
			} else {
				exec(`INSERT INTO execution_handles(id,attempt_id,executor,external_id,state) VALUES ('execution-legacy',?,'k3s',?,'UNKNOWN')`, attempt.ID, task.ID+"-legacyjob")
			}
			rows, err := db.ListLegacyUnknownRows(ctx)
			if err != nil || len(rows) != 1 {
				t.Fatalf("rows=%+v err=%v", rows, err)
			}
			audit := store.ReconcileAudit{Operator: store.LegacySettlementOperator, Confirmation: "confirmed", EvidenceRef: "sha256:feed"}
			if _, err := db.SettleLegacyUnknown(ctx, store.LegacySettlement{Kind: kind, Expected: rows[0], Outcome: outcome, Nonce: "orchestrator-settlement-0001", Audit: audit}); err != nil {
				t.Fatal(err)
			}
			tasks, err := db.ListLegacyClosableTasks(ctx)
			if err != nil || len(tasks) != 1 || !tasks[0].Closable {
				t.Fatalf("tasks=%+v err=%v", tasks, err)
			}
			if _, err := db.CloseLegacyTask(ctx, store.LegacyTaskClosure{Expected: tasks[0].Task, Nonce: "orchestrator-closure-0001", Audit: audit}); err != nil {
				t.Fatal(err)
			}
			creates, starts, destroys := runtime.createCalls, runtime.startCalls, runtime.destroyCalls
			if _, err := adapter.Create(ctx, ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID}); err == nil {
				t.Fatal("closed task was provisioned")
			}
			effects := &legacyReleaseEffects{}
			if _, err := k3s.New(effects, db).CreateJob(ctx, k3s.JobRequest{TaskID: task.ID, AttemptID: attempt.ID}); err == nil || effects.created != 0 {
				t.Fatalf("job created for a closed task: err=%v creates=%d", err, effects.created)
			}
			if _, _, err := db.RetryTask(ctx, task.ID); !errors.Is(err, store.ErrTaskClosedByLegacySettlement) {
				t.Fatalf("retry of a closed task: %v", err)
			}
			if len(ops.order) != 0 || runtime.createCalls != creates || runtime.startCalls != starts || runtime.destroyCalls != destroys {
				t.Fatalf("platform touched after closure: steps=%v creates=%d starts=%d destroys=%d", ops.order, runtime.createCalls-creates, runtime.startCalls-starts, runtime.destroyCalls-destroys)
			}
			closed, err := db.GetTask(ctx, task.ID)
			if err != nil || closed.State != "CANCELLED" {
				t.Fatalf("task = %+v %v", closed, err)
			}
		})
	}
}
