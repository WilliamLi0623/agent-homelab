package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// Only actual external-effect steps (CORDON, DRAIN, REMOVE_NODE, STOP,
// DESTROY) settle on an observed effect, and only VERIFY_* steps reopen on an
// absent one. NONE and DONE are bookkeeping markers, not observable effects:
// settling DONE would let the adapter delete the claim without releasing.

func TestBookkeepingMarkersCannotBeSettledOverHTTP(t *testing.T) {
	t.Parallel()
	for _, step := range []string{store.ReleaseStepNone, store.ReleaseStepDone} {
		for _, resolution := range []string{store.ReleaseResolutionObserved, store.ReleaseResolutionAbsent} {
			t.Run(step+"/"+resolution, func(t *testing.T) {
				server, database, path := newTaskRecoveryServer(t, testTaskRecoveryToken)
				taskID, attemptID := createTaskAndAttempt(t, server)
				createReleaseFixtureAtStep(t, database, taskID, attemptID, step)
				raw := openRawFixture(t, path)
				body := releaseBodyFor(t, database, taskID, attemptID, "bookkeeping-"+step+resolution, func(b map[string]any) { b["resolution"] = resolution })
				before := durableSnapshot(t, raw)
				recorder := httptest.NewRecorder()
				server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/release/reconcile", testTaskRecoveryToken, body))
				if recorder.Code < 400 {
					t.Fatalf("bookkeeping marker settled: %d %s", recorder.Code, recorder.Body.String())
				}
				if durableSnapshot(t, raw) != before {
					t.Fatal("rejected settlement mutated progress, nonce ledger or audit")
				}
				claim, err := database.GetCapacityClaim(context.Background(), taskID, attemptID)
				if err != nil || claim.State != store.CapacityClaimed {
					t.Fatalf("claim = %+v, %v; want untouched", claim, err)
				}
			})
		}
	}
}

func TestBookkeepingMarkersCannotBeSettledInStore(t *testing.T) {
	t.Parallel()
	audit := store.ReconcileAudit{Operator: "task-recovery-operator", Confirmation: testRecoveryConfirm, EvidenceRef: testRecoveryEvidence}
	for _, step := range []string{store.ReleaseStepNone, store.ReleaseStepDone} {
		for _, resolution := range []string{store.ReleaseResolutionObserved, store.ReleaseResolutionAbsent} {
			t.Run(step+"/"+resolution, func(t *testing.T) {
				server, database, path := newTaskRecoveryServer(t, testTaskRecoveryToken)
				taskID, attemptID := createTaskAndAttempt(t, server)
				createReleaseFixtureAtStep(t, database, taskID, attemptID, step)
				progress, err := database.GetReleaseProgress(context.Background(), taskID, attemptID)
				if err != nil {
					t.Fatal(err)
				}
				raw := openRawFixture(t, path)
				before := durableSnapshot(t, raw)
				err = database.ReconcileReleaseObservation(context.Background(), taskID, attemptID, 3010, "gen-release", "codex-3010", step, resolution, "store-bookkeeping-"+resolution, progress.UpdatedAt, audit, "observed")
				if !errors.Is(err, store.ErrReleaseProgressReconcile) {
					t.Fatalf("err = %v; want ErrReleaseProgressReconcile", err)
				}
				if durableSnapshot(t, raw) != before {
					t.Fatal("rejected settlement mutated progress, nonce ledger or audit")
				}
			})
		}
	}
}

// Every legitimate external-effect step still settles over HTTP and reads
// back with its receipt; verification steps reopen on an absent observation.
func TestEveryEffectStepSettlesAndReadsBack(t *testing.T) {
	t.Parallel()
	cases := []struct{ step, resolution, state string }{
		{store.ReleaseStepCordon, "effect_observed", store.ReleaseStateCompleted},
		{store.ReleaseStepDrain, "effect_observed", store.ReleaseStateCompleted},
		{store.ReleaseStepRemoveNode, "effect_observed", store.ReleaseStateCompleted},
		{store.ReleaseStepStop, "effect_observed", store.ReleaseStateCompleted},
		{store.ReleaseStepDestroy, "effect_observed", store.ReleaseStateCompleted},
		{store.ReleaseStepVerifyNodeRemoved, "effect_absent", store.ReleaseStatePending},
		{store.ReleaseStepVerifyIdentity, "effect_absent", store.ReleaseStatePending},
		{store.ReleaseStepVerifyStopped, "effect_absent", store.ReleaseStatePending},
	}
	for _, tc := range cases {
		t.Run(tc.step, func(t *testing.T) {
			server, _, taskID, attemptID, raw := settleReleaseFixture(t, tc.step, tc.resolution, "every-step-"+tc.step)
			before := durableSnapshot(t, raw)
			read := authedObserveRecoveryHTTP(t, server, taskID, attemptID)
			if read.Code != http.StatusOK {
				t.Fatalf("readback status = %d, body = %s", read.Code, read.Body.String())
			}
			var seen recoveryObservationResponse
			if err := json.Unmarshal(read.Body.Bytes(), &seen); err != nil {
				t.Fatal(err)
			}
			if seen.Release.State != tc.state || seen.Release.Receipt["step"] != tc.step || seen.Release.Receipt["state"] != tc.state {
				t.Fatalf("release = %+v", seen.Release)
			}
			if durableSnapshot(t, raw) != before {
				t.Fatal("readback mutated durable state")
			}
		})
	}
}
