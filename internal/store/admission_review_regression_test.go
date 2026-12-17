package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestReviewCapacityRefusalRetiresReservationAtomically(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"RESERVED", "CLONE", "CLONED", "START", "READY", "LEGACY"} {
		t.Run(phase, func(t *testing.T) {
			ctx := context.Background()
			db, spec := protocolFixture(t)
			claim, _, err := db.ClaimCapacity(ctx, CapacityClaimRequest{TaskID: spec.TaskID, AttemptID: spec.AttemptID, Generation: "generation", Priority: 1})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.db.Exec(`UPDATE execution_capacity_admissions SET phase=? WHERE attempt_id=?`, phase, spec.AttemptID); err != nil {
				t.Fatal(err)
			}
			// Restack adaptation (CTL-PR11 review fix): only a RESERVED
			// admission is retired with a bare claim deletion; CLONE needs the
			// durable REFUSED record of RefuseCapacityClaim and is retained here.
			if phase == "RESERVED" {
				if _, err := db.db.Exec(`CREATE TRIGGER review_refuse_admission_delete BEFORE DELETE ON execution_capacity_admissions BEGIN SELECT RAISE(ABORT,'injected retirement failure'); END`); err != nil {
					t.Fatal(err)
				}
				if err := db.DeleteCapacityClaimIfState(ctx, spec.TaskID, spec.AttemptID, claim.VMID, CapacityClaimed); err == nil {
					t.Error("claim deletion did not include admission retirement")
				}
				if got, err := db.GetCapacityClaim(ctx, spec.TaskID, spec.AttemptID); err != nil || got != claim {
					t.Error("partial retirement lost claim", err)
				}
				if _, err := db.db.Exec(`DROP TRIGGER review_refuse_admission_delete`); err != nil {
					t.Fatal(err)
				}
			}
			// Wrong state/target must not retire evidence.
			if err := db.DeleteCapacityClaimIfState(ctx, spec.TaskID, spec.AttemptID, claim.VMID+1, CapacityClaimed); !errors.Is(err, ErrCapacityClaimConflict) {
				t.Fatal(err)
			}
			if got, err := db.CapacityAdmissionPhase(ctx, spec.TaskID, spec.AttemptID); err != nil || got != phase {
				t.Fatal("wrong-target deletion changed admission", err)
			}
			if err := db.DeleteCapacityClaimIfState(ctx, spec.TaskID, spec.AttemptID, claim.VMID, CapacityClaimed); err != nil {
				t.Fatal(err)
			}
			db = reopenMaintenanceStore(t, db)
			got, err := db.CapacityAdmissionPhase(ctx, spec.TaskID, spec.AttemptID)
			if phase == "RESERVED" {
				if !errors.Is(err, ErrExecutionProtocolNotFound) {
					t.Errorf("refused admission survives: %s %v", got, err)
				}
				if _, created, err := db.ClaimCapacity(ctx, CapacityClaimRequest{TaskID: spec.TaskID, AttemptID: spec.AttemptID, Generation: "generation", Priority: 1}); err != nil || !created {
					t.Error("refused target cannot be retried", err)
				}
			} else if err != nil || got != phase {
				t.Error("unresolved or completed evidence removed", err)
			}
		})
	}
}

func TestReviewAdmissionsWaitForConcurrentWriter(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"create", "release", "capacity", "finalize"} {
		for _, fence := range []bool{true, false} {
			name := "control"
			if fence {
				name = "fenced"
			}
			t.Run(action+"/"+name, func(t *testing.T) {
				ctx := context.Background()
				db, spec := protocolFixture(t)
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
				conn, finish, err := other.beginImmediate(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer finish(false)
				if fence {
					if _, err := conn.ExecContext(ctx, `INSERT INTO execution_maintenance(id,task_id,attempt_id,request_key,outcome,state) VALUES('concurrent-cancel',?,?,'concurrent-key','CANCELLED','REQUESTED')`, spec.TaskID, spec.AttemptID); err != nil {
						t.Fatal(err)
					}
				} else if _, err := conn.ExecContext(ctx, `UPDATE tasks SET objective=objective WHERE id=?`, spec.TaskID); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() {
					var e error
					switch action {
					case "create":
						_, _, e = db.BeginExecutionCreate(ctx, spec.TaskID, spec.AttemptID, "k3s", "review-job")
					case "release":
						_, e = db.BeginExecutionRelease(ctx, spec.TaskID, spec.AttemptID)
					case "capacity":
						_, _, e = db.ClaimCapacity(ctx, CapacityClaimRequest{TaskID: spec.TaskID, AttemptID: spec.AttemptID, Generation: "generation", Priority: 1})
					case "finalize":
						e = db.FinalizeAttemptSuccess(ctx, spec.TaskID, spec.AttemptID)
					}
					done <- e
				}()
				select {
				case err := <-done:
					t.Errorf("admission returned before writer released: %v", err)
					if err := finish(true); err != nil {
						t.Fatal(err)
					}
					return
				case <-time.After(200 * time.Millisecond):
				}
				if err := finish(true); err != nil {
					t.Fatal(err)
				}
				err = <-done
				if fence && !errors.Is(err, ErrCancellationRequested) {
					t.Errorf("writer fence not honored: %v", err)
				}
				if !fence && err != nil {
					t.Errorf("waiting control refused: %v", err)
				}
			})
		}
	}
}

func TestReviewRefusedAdmissionCleanupPreservesReleaseEvidence(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"absent", ReleaseStepNone, ReleaseStepDone} {
		t.Run(step, func(t *testing.T) {
			ctx := context.Background()
			db, spec := protocolFixture(t)
			claim, _, err := db.ClaimCapacity(ctx, CapacityClaimRequest{TaskID: spec.TaskID, AttemptID: spec.AttemptID, Generation: "generation", Priority: 1})
			if err != nil {
				t.Fatal(err)
			}
			if step != "absent" {
				if _, _, err := db.EnsureReleaseProgress(ctx, ReleaseProgressRequest{TaskID: spec.TaskID, AttemptID: spec.AttemptID, VMID: claim.VMID, Generation: claim.Generation, KubeNode: "node"}); err != nil {
					t.Fatal(err)
				}
				if step == ReleaseStepDone {
					if err := db.UpdateReleaseProgress(ctx, spec.TaskID, spec.AttemptID, ReleaseStepDone, ReleaseStateCompleted, ""); err != nil {
						t.Fatal(err)
					}
				}
				if err := db.DeleteCapacityClaimIfState(ctx, spec.TaskID, spec.AttemptID, claim.VMID, CapacityClaimed); err != nil {
					t.Fatal(err)
				}
			} else {
				// Historical crash after the old separate claim deletion.
				if _, err := db.db.Exec(`DELETE FROM capacity_nodes WHERE id=?`, claim.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.ClearRefusedCapacityAdmission(ctx, spec.TaskID, spec.AttemptID); err != nil {
				t.Fatal(err)
			}
			db = reopenMaintenanceStore(t, db)
			phase, err := db.CapacityAdmissionPhase(ctx, spec.TaskID, spec.AttemptID)
			if step == "absent" {
				if !errors.Is(err, ErrExecutionProtocolNotFound) {
					t.Error("refused orphan not retired", err)
				}
			} else if err != nil || phase != "RESERVED" {
				t.Error("release evidence retired as a refusal", err)
			}
		})
	}
}

func TestReviewUnknownReleaseAtNoneFencesExecution(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"create", "operation"} {
		for _, state := range []string{ReleaseStateUnknown, ReleaseStatePending} {
			t.Run(action+"/"+state, func(t *testing.T) {
				ctx := context.Background()
				db, spec := protocolFixture(t)
				if action == "operation" {
					if _, _, err := db.RecordExecutionHandle(ctx, spec.TaskID, spec.AttemptID, "k3s", "review-job", "RUNNING"); err != nil {
						t.Fatal(err)
					}
				}
				if _, _, err := db.EnsureReleaseProgress(ctx, ReleaseProgressRequest{TaskID: spec.TaskID, AttemptID: spec.AttemptID, VMID: 3001, Generation: "generation", KubeNode: "node"}); err != nil {
					t.Fatal(err)
				}
				if state == ReleaseStateUnknown {
					if err := db.UpdateReleaseProgress(ctx, spec.TaskID, spec.AttemptID, ReleaseStepNone, state, ""); err != nil {
						t.Fatal(err)
					}
				}
				db = reopenMaintenanceStore(t, db)
				var err error
				if action == "create" {
					_, _, err = db.BeginExecutionCreate(ctx, spec.TaskID, spec.AttemptID, "k3s", "review-job")
				} else {
					_, err = db.BeginExecutionOperation(ctx, "review-job", ExecutionOperationMessage, "RUNNING")
				}
				if state == ReleaseStatePending && err != nil {
					t.Fatal("NONE/PENDING control refused", err)
				}
				if state == ReleaseStateUnknown && !errors.Is(err, ErrExecutionOperationInFlight) {
					t.Errorf("NONE/UNKNOWN admitted %s: %v", action, err)
				}
			})
		}
	}
}
