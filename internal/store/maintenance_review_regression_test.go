package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

func reopenMaintenanceStore(t *testing.T, db *Store) *Store {
	t.Helper()
	var seq int
	var name, path string
	if err := db.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = next.Close() })
	return next
}

func TestReviewColdMaintenanceCannotReconcileUnknownAttempt(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"cancel", "preparation_failure"} {
		for _, state := range []domain.AttemptState{domain.AttemptUnknown, domain.AttemptCreated} {
			t.Run(action+"/"+string(state), func(t *testing.T) {
				ctx := context.Background()
				db, spec := protocolFixture(t)
				// Restack adaptation (CTL-PR11 review fix): a preparation
				// failure names the exact pinned binding it refers to, so
				// that case pins the input (revision 0, no effects) first.
				var binding wp.Binding
				if action == "preparation_failure" {
					in, _, err := db.PinExecutionInput(ctx, spec, "initial", "key-1", strings.Repeat("e", 64))
					if err != nil {
						t.Fatal(err)
					}
					binding = in.Binding
				}
				if _, err := db.db.Exec(`UPDATE task_attempts SET state=? WHERE id=?`, state, spec.AttemptID); err != nil {
					t.Fatal(err)
				}
				db = reopenMaintenanceStore(t, db)
				if state == domain.AttemptUnknown {
					if _, _, err := db.RetryTask(ctx, spec.TaskID); !errors.Is(err, ErrAttemptRequiresReconciliation) {
						t.Fatal("fixture did not fence retry", err)
					}
				}
				var err error
				if action == "cancel" {
					_, err = db.RequestTaskCancellation(ctx, spec.TaskID, CancellationRequest{IdempotencyKey: "review-cancel"})
				} else {
					err = db.RecordPreparationFailure(ctx, binding)
				}
				if state == domain.AttemptUnknown && !errors.Is(err, ErrAttemptRequiresReconciliation) {
					t.Errorf("cold maintenance bypassed UNKNOWN: %v", err)
				} else if state == domain.AttemptCreated && err != nil {
					t.Fatal("cold control refused", err)
				}
				db = reopenMaintenanceStore(t, db)
				a, err := db.GetAttempt(ctx, spec.TaskID, spec.AttemptID)
				if err != nil {
					t.Fatal(err)
				}
				if state == domain.AttemptUnknown {
					if a.State != state {
						t.Errorf("UNKNOWN rewritten as %s", a.State)
					}
					if _, _, err := db.RetryTask(ctx, spec.TaskID); !errors.Is(err, ErrAttemptRequiresReconciliation) {
						t.Errorf("retry escaped reconciliation: %v", err)
					}
					if _, err := db.GetExecutionMaintenance(ctx, spec.TaskID, spec.AttemptID); !errors.Is(err, ErrExecutionProtocolNotFound) {
						t.Errorf("refusal retained a partial maintenance row: %v", err)
					}
				} else if _, _, err := db.RetryTask(ctx, spec.TaskID); err != nil {
					t.Fatal("settled control cannot retry", err)
				}
			})
		}
	}
}

func TestReviewCancellationPreservesUnfinishedLegacyRelease(t *testing.T) {
	t.Parallel()
	for _, step := range []string{ReleaseStepDrain, ReleaseStepStop, ReleaseStepCordon, ReleaseStepNone, "NONE_UNKNOWN"} {
		t.Run(step, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "legacy.sqlite")
			raw := buildSchema19Database(t, path)
			if _, err := raw.Exec(`INSERT INTO tasks(id,repository_id,base_ref,objective,execution_class,state,created_at) VALUES('legacy-task','example.invalid/repo','main','review','dedicated-lxc','RUNNING','2026-12-01T00:00:00Z')`); err != nil {
				t.Fatal(err)
			}
			if _, err := raw.Exec(`INSERT INTO task_attempts(id,task_id,attempt_number,model_profile,state,created_at) VALUES('legacy-attempt','legacy-task',1,'worker','RUNNING','2026-12-01T00:00:00Z')`); err != nil {
				t.Fatal(err)
			}
			if _, err := raw.Exec(`INSERT INTO attempt_execution_specs(id,task_id,attempt_id,branch,validation_command_json,created_at,updated_at) VALUES('legacy-spec','legacy-task','legacy-attempt','refs/heads/review','["true"]','2026-12-01T00:00:00Z','2026-12-01T00:00:00Z')`); err != nil {
				t.Fatal(err)
			}
			releaseStep := step
			if step == "NONE_UNKNOWN" {
				releaseStep = ReleaseStepNone
			}
			state := ReleaseStateUnknown
			if step == ReleaseStepNone {
				state = ReleaseStatePending
			}
			if _, err := raw.Exec(`INSERT INTO release_progress(id,task_id,attempt_id,vmid,generation,kube_node,step,state,error_summary,updated_at) VALUES('legacy-release','legacy-task','legacy-attempt',3001,'generation','node',?,?,'','2026-12-01T00:00:01Z')`, releaseStep, state); err != nil {
				t.Fatal(err)
			}
			before := revivalRows(t, raw, `SELECT * FROM release_progress`)
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			db, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			m, err := db.RequestTaskCancellation(ctx, "legacy-task", CancellationRequest{IdempotencyKey: "legacy-cancel"})
			if step != ReleaseStepNone && !errors.Is(err, ErrCancellationConflict) {
				t.Errorf("unfinished release lost ownership: maintenance=%+v err=%v", m, err)
			} else if step == ReleaseStepNone && (err != nil || m.CleanupState != "DONE") {
				t.Fatal("NONE control was not cold settled", m, err)
			}
			db = reopenMaintenanceStore(t, db)
			if got := revivalRows(t, db.db, `SELECT * FROM release_progress`); got != before {
				t.Fatal("legacy release evidence changed")
			}
			if step != ReleaseStepNone {
				pending, err := db.ListPendingAttemptExecutionSpecs(ctx)
				if err != nil || len(pending) != 1 || pending[0].AttemptID != "legacy-attempt" {
					t.Errorf("legacy release disappeared from recovery: %v %v", pending, err)
				}
			}
		})
	}
}

func TestReviewMaintenanceReceiptSurvivesRowidReplacement(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"delete", "insert_replace", "update_rowid_replace", "update_rowid", "same_rowid"} {
		t.Run(action, func(t *testing.T) {
			ctx := context.Background()
			db, spec := protocolFixture(t)
			first, err := db.RequestTaskCancellation(ctx, spec.TaskID, CancellationRequest{IdempotencyKey: "first"})
			if err != nil {
				t.Fatal(err)
			}
			_, a, err := db.RetryTask(ctx, spec.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			second, err := db.RequestTaskCancellation(ctx, spec.TaskID, CancellationRequest{ExpectedAttemptID: a.ID, IdempotencyKey: "second"})
			if err != nil {
				t.Fatal(err)
			}
			switch action {
			case "delete":
				_, err = db.db.Exec(`DELETE FROM execution_maintenance WHERE id=?`, first.ID)
			case "insert_replace":
				_, err = db.db.Exec(`INSERT OR REPLACE INTO execution_maintenance SELECT * FROM execution_maintenance WHERE id=?`, first.ID)
			case "update_rowid_replace":
				_, err = db.db.Exec(`UPDATE OR REPLACE execution_maintenance SET rowid=(SELECT rowid FROM execution_maintenance WHERE id=?) WHERE id=?`, first.ID, second.ID)
			case "update_rowid":
				_, err = db.db.Exec(`UPDATE execution_maintenance SET rowid=rowid+100 WHERE id=?`, first.ID)
			case "same_rowid":
				_, err = db.db.Exec(`UPDATE execution_maintenance SET rowid=rowid WHERE id=?`, first.ID)
			}
			if action != "same_rowid" && err == nil {
				t.Error("receipt identity mutation accepted")
			} else if action == "same_rowid" && err != nil {
				t.Fatal("identity-preserving control refused", err)
			}
			db = reopenMaintenanceStore(t, db)
			for _, id := range []string{first.ID, second.ID} {
				if got, err := db.GetCancellation(ctx, id); err != nil || got.ID != id || got.CleanupState != "DONE" {
					t.Errorf("permanent receipt lost: %v", err)
				}
			}
		})
	}
}

func stopProof(req wp.StopRequest) wp.StopReceipt {
	return wp.StopReceipt{Version: wp.Version, Binding: req.Binding, OperationID: req.OperationID, PreviousRevision: req.PreviousRevision, Revision: req.Revision, State: wp.StopQuiescent}
}

func TestReviewMaintenanceRejectsUnattributedStopEvidence(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"operation", "revision", "task", "attempt", "pod", "matching"} {
		t.Run(field, func(t *testing.T) {
			ctx := context.Background()
			db, spec := protocolFixture(t)
			turn := startProtocol(t, db, spec)
			m, err := db.RequestTaskCancellation(ctx, spec.TaskID, CancellationRequest{IdempotencyKey: "proof"})
			if err != nil {
				t.Fatal(err)
			}
			req := wp.StopRequest{Version: wp.Version, Binding: m.Binding, OperationID: m.ID, PreviousRevision: m.PreviousRevision, Revision: m.Revision}
			switch field {
			case "operation":
				req.OperationID = "foreign-operation"
			case "revision":
				req.PreviousRevision++
				req.Revision++
			case "task":
				req.Binding.TaskID = "foreign-task"
			case "attempt":
				req.Binding.AttemptID = "foreign-attempt"
			case "pod":
				req.Binding.PodUID = "foreign-pod"
			}
			if err := req.Validate(); err != nil {
				t.Fatal("fixture is not individually valid", err)
			}
			raw, _ := json.Marshal(req)
			if _, err := db.db.Exec(`UPDATE execution_maintenance SET stop_request_json=?,state='SUBMITTING' WHERE id=?`, string(raw), m.ID); err != nil {
				t.Fatal(err)
			}
			db = reopenMaintenanceStore(t, db)
			_, readErr := db.GetCancellation(ctx, m.ID)
			_, created, replayErr := db.BeginMaintenanceStop(ctx, m.ID)
			err = db.RecordMaintenanceQuiescence(ctx, m.ID, stopProof(req))
			if field == "matching" {
				if readErr != nil || replayErr != nil || created || err != nil || db.MaintenanceAllowsRelease(ctx, spec.TaskID, spec.AttemptID) != nil {
					t.Fatal("attributed proof control refused", readErr, replayErr, err)
				}
				return
			}
			if readErr == nil || replayErr == nil || created || err == nil {
				t.Errorf("foreign proof accepted: read=%v replay=%v created=%v settle=%v", readErr, replayErr, created, err)
			}
			if db.MaintenanceAllowsRelease(ctx, spec.TaskID, spec.AttemptID) == nil {
				t.Error("foreign proof permits release")
			}
			h, err := db.GetExecutionHandle(ctx, spec.AttemptID)
			if err != nil || h.OperationID != turn.Request.OperationID || !h.Unresolved() {
				t.Error("foreign proof cleared original unresolved operation", err)
			}
		})
	}
}

func TestReviewMaintenanceBindingIsImmutableAfterProof(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"requested", "submitted", "proved"} {
		for _, field := range []string{"task", "attempt", "spec", "key", "job", "pod", "matching"} {
			t.Run(stage+"/"+field, func(t *testing.T) {
				ctx := context.Background()
				db, spec := protocolFixture(t)
				startProtocol(t, db, spec)
				m, err := db.RequestTaskCancellation(ctx, spec.TaskID, CancellationRequest{IdempotencyKey: "binding"})
				if err != nil {
					t.Fatal(err)
				}
				if stage != "requested" {
					req, _, err := db.BeginMaintenanceStop(ctx, m.ID)
					if err != nil {
						t.Fatal(err)
					}
					if stage == "proved" {
						if err := db.RecordMaintenanceQuiescence(ctx, m.ID, stopProof(req)); err != nil {
							t.Fatal(err)
						}
					}
				}
				changed := m.Binding
				switch field {
				case "task":
					changed.TaskID = "foreign-task"
				case "attempt":
					changed.AttemptID = "foreign-attempt"
				case "spec":
					changed.SpecSHA256 = wp.Hash([]byte("foreign-spec"))
				case "key":
					changed.KeyID = "foreign-key"
				case "job":
					changed.JobUID = "foreign-job"
				case "pod":
					changed.PodUID = "foreign-pod"
				}
				raw, _ := json.Marshal(changed)
				_, err = db.db.Exec(`UPDATE execution_maintenance SET binding_json=? WHERE id=?`, string(raw), m.ID)
				if field != "matching" && err == nil {
					t.Error("established binding was rewritten")
				} else if field == "matching" && err != nil {
					t.Fatal("unchanged binding refused", err)
				}
				db = reopenMaintenanceStore(t, db)
				got, err := db.GetCancellation(ctx, m.ID)
				if err != nil || got.Binding != m.Binding {
					t.Error("original maintenance binding lost", err)
				}
			})
		}
	}
}

func TestReviewMaintenanceCompletesOnlyMissingPins(t *testing.T) {
	t.Parallel()
	for _, proof := range []string{"stop", "absence"} {
		t.Run(proof, func(t *testing.T) {
			ctx := context.Background()
			db, spec := protocolFixture(t)
			if _, _, err := db.PinExecutionInput(ctx, spec, "initial", "key", strings.Repeat("e", 64)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := db.RecordExecutionHandle(ctx, spec.TaskID, spec.AttemptID, "k3s", "job-name", "CREATED"); err != nil {
				t.Fatal(err)
			}
			m, err := db.RequestTaskCancellation(ctx, spec.TaskID, CancellationRequest{IdempotencyKey: "missing-pins"})
			if err != nil {
				t.Fatal(err)
			}
			if m.Binding.JobUID != "" || m.Binding.PodUID != "" {
				t.Fatal("fixture already pinned")
			}
			in, err := db.PinExecutionTarget(ctx, spec.TaskID, spec.AttemptID, "job-name", "job-uid", "pod-name", "pod-uid")
			if err != nil {
				t.Fatal(err)
			}
			if proof == "stop" {
				req, created, err := db.BeginMaintenanceStop(ctx, m.ID)
				if err != nil || !created {
					t.Fatal("missing pins did not complete", err)
				}
				err = db.RecordMaintenanceQuiescence(ctx, m.ID, stopProof(req))
				if err != nil {
					t.Fatal(err)
				}
			} else if err := db.RecordMaintenanceAbsence(ctx, m.ID, in.Binding); err != nil {
				t.Fatal(err)
			}
			db = reopenMaintenanceStore(t, db)
			if err := db.MaintenanceAllowsRelease(ctx, spec.TaskID, spec.AttemptID); err != nil {
				t.Fatal("completed pins do not allow cleanup", err)
			}
			m, err = db.GetCancellation(ctx, m.ID)
			if err != nil || m.Binding != in.Binding {
				t.Error("proof did not freeze completed binding", err)
			}
			changed := in.Binding
			changed.PodUID = "replacement-pod"
			raw, _ := json.Marshal(changed)
			if _, err := db.db.Exec(`UPDATE execution_maintenance SET binding_json=? WHERE id=?`, string(raw), m.ID); err == nil {
				t.Error("proof allowed replacement binding")
			}
		})
	}
}

func TestReviewUnknownMaintenanceNeedsAttributedReadback(t *testing.T) {
	t.Parallel()
	for _, proof := range []string{"never_started", "stop", "absence"} {
		t.Run(proof, func(t *testing.T) {
			ctx := context.Background()
			db, spec := protocolFixture(t)
			if _, _, err := db.PinExecutionInput(ctx, spec, "initial", "key", strings.Repeat("e", 64)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := db.RecordExecutionHandle(ctx, spec.TaskID, spec.AttemptID, "k3s", "job-name", "CREATED"); err != nil {
				t.Fatal(err)
			}
			in, err := db.PinExecutionTarget(ctx, spec.TaskID, spec.AttemptID, "job-name", "job-uid", "pod-name", "pod-uid")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.db.Exec(`UPDATE task_attempts SET state='UNKNOWN' WHERE id=?`, spec.AttemptID); err != nil {
				t.Fatal(err)
			}
			m, err := db.RequestTaskCancellation(ctx, spec.TaskID, CancellationRequest{IdempotencyKey: "unknown-proof"})
			if err != nil {
				t.Fatal(err)
			}
			switch proof {
			case "never_started":
				settled, err := db.SettleNeverStarted(ctx, m.ID)
				if settled || !errors.Is(err, ErrAttemptRequiresReconciliation) {
					t.Errorf("ledger absence settled UNKNOWN: %v %v", settled, err)
				}
			case "stop":
				req, _, err := db.BeginMaintenanceStop(ctx, m.ID)
				if err != nil {
					t.Fatal(err)
				}
				if err := db.RecordMaintenanceQuiescence(ctx, m.ID, stopProof(req)); err != nil {
					t.Fatal(err)
				}
			case "absence":
				if err := db.RecordMaintenanceAbsence(ctx, m.ID, in.Binding); err != nil {
					t.Fatal(err)
				}
			}
			db = reopenMaintenanceStore(t, db)
			want := domain.AttemptCancelled
			if proof == "never_started" {
				want = domain.AttemptUnknown
			}
			if a, err := db.GetAttempt(ctx, spec.TaskID, spec.AttemptID); err != nil || a.State != want {
				t.Errorf("attempt=%s want=%s err=%v", a.State, want, err)
			}
		})
	}
}
