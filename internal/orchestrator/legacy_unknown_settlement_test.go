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

// After a record-only legacy settlement, the real capacity adapter and
// executor must not act on the platform for that attempt: the orphaned
// release is complete (no step is re-run), and the released claim is gone.
func TestLegacySettlementIsNeverReDrivenByTheReleaseLoop(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{store.LegacySettleRelease, store.LegacySettleCapacity} {
		t.Run(kind, func(t *testing.T) {
			db, path, task, attempt := p18Fixture(t)
			ctx := context.Background()
			runtime := &adapterRuntime{}
			ops := &adapterReleaseOps{}
			adapter := NewCapacityAdapterWithConfig(db, capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops})
			claim, err := adapter.Create(ctx, ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID})
			if err != nil {
				t.Fatal(err)
			}
			if claim.KubeNode == "" {
				claim.KubeNode = "legacy-node"
			}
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
			var expected store.LegacyUnknownRow
			outcome := store.LegacyOutcomeReleaseObserved
			if kind == store.LegacySettleRelease {
				// The legacy shape: a release stalled UNKNOWN at VERIFY_STOPPED
				// before admissions existed, then its claim was removed by hand.
				if _, _, err := db.EnsureReleaseProgress(ctx, store.ReleaseProgressRequest{TaskID: task.ID, AttemptID: attempt.ID, VMID: claim.VMID, Generation: claim.Generation, KubeNode: claim.KubeNode}); err != nil {
					t.Fatal(err)
				}
				if err := db.UpdateReleaseProgress(ctx, task.ID, attempt.ID, store.ReleaseStepVerifyStopped, store.ReleaseStateUnknown, "worker VMID is not stopped"); err != nil {
					t.Fatal(err)
				}
				exec(`DELETE FROM capacity_nodes WHERE task_id=? AND attempt_id=?`, task.ID, attempt.ID)
				exec(`DELETE FROM execution_capacity_admissions WHERE attempt_id=?`, attempt.ID)
			} else {
				// The legacy shape: an UNKNOWN claim with the LEGACY admission.
				exec(`UPDATE capacity_nodes SET state='UNKNOWN' WHERE task_id=? AND attempt_id=?`, task.ID, attempt.ID)
				exec(`UPDATE execution_capacity_admissions SET phase='LEGACY' WHERE attempt_id=?`, attempt.ID)
				outcome = store.LegacyOutcomeCapacityAbsent
			}
			rows, err := db.ListLegacyUnknownRows(ctx)
			if err != nil || len(rows) != 1 {
				t.Fatalf("rows=%+v err=%v", rows, err)
			}
			expected = rows[0]
			creates, starts, destroys := runtime.createCalls, runtime.startCalls, runtime.destroyCalls
			if _, err := db.SettleLegacyUnknown(ctx, store.LegacySettlement{Kind: kind, Expected: expected, Outcome: outcome, Nonce: "orchestrator-settlement-0001",
				Audit: store.ReconcileAudit{Operator: store.LegacySettlementOperator, Confirmation: "confirmed", EvidenceRef: "sha256:feed"}}); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				err := adapter.Release(ctx, claim)
				if kind == store.LegacySettleRelease && err != nil {
					t.Fatalf("release after settlement: %v", err)
				}
				if kind == store.LegacySettleCapacity && !errors.Is(err, ErrCapacityReleaseUnsafe) {
					t.Fatalf("release of a settled claim: %v", err)
				}
			}
			if len(ops.order) != 0 || runtime.createCalls != creates || runtime.startCalls != starts || runtime.destroyCalls != destroys {
				t.Fatalf("platform touched after settlement: steps=%v creates=%d starts=%d destroys=%d", ops.order, runtime.createCalls-creates, runtime.startCalls-starts, runtime.destroyCalls-destroys)
			}
			if _, err := db.GetCapacityClaim(ctx, task.ID, attempt.ID); !errors.Is(err, store.ErrCapacityClaimNotFound) {
				t.Fatalf("claim after settlement: %v", err)
			}
			if kind != store.LegacySettleRelease {
				return
			}
			progress, err := db.GetReleaseProgress(ctx, task.ID, attempt.ID)
			if err != nil || progress.Step != store.ReleaseStepDone || progress.State != store.ReleaseStateCompleted {
				t.Fatalf("progress = %+v %v", progress, err)
			}
			effects := &legacyReleaseEffects{}
			if _, err := k3s.New(effects, db).CreateJob(ctx, k3s.JobRequest{TaskID: task.ID, AttemptID: attempt.ID}); !errors.Is(err, store.ErrExecutionReleased) || effects.created != 0 {
				t.Fatalf("create after settled release: err=%v creates=%d", err, effects.created)
			}
		})
	}
}
