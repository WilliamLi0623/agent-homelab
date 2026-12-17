package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// A persisted occurrence marker (release_progress.updated_at) must satisfy the
// same timestamp contract as the receipt reader before it is exposed to the
// operator or accepted into a settlement; otherwise a settlement could commit
// a receipt the readback then refuses.

const releaseProgressFailure = `{"error":"load release progress failed"}`

var malformedMarkers = map[string]string{
	"garbage":       "not-a-time",
	"date_only":     "2026-10-09",
	"blank":         "   ",
	"empty":         "",
	"bad_calendar":  "2026-13-45T25:61:61Z",
	"no_zone":       "2026-10-09T03:00:00",
	"padded":        " 2026-10-09T03:00:00Z",
	"unix_seconds":  "1791514800",
	"trailing_text": "2026-10-09T03:00:00Zjunk",
}

func markerFixture(t *testing.T, marker string) (*Server, *store.Store, string, string, string) {
	t.Helper()
	server, database, path := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	createReleaseFixtureFor(t, database, taskID, attemptID)
	raw := openRawFixture(t, path)
	if _, err := raw.Exec(`UPDATE release_progress SET updated_at = ? WHERE task_id = ? AND attempt_id = ?`, marker, taskID, attemptID); err != nil {
		t.Fatal(err)
	}
	return server, database, path, taskID, attemptID
}

func TestMalformedOccurrenceMarkerIsNotObservable(t *testing.T) {
	t.Parallel()
	for name, marker := range malformedMarkers {
		t.Run(name, func(t *testing.T) {
			server, _, path, taskID, attemptID := markerFixture(t, marker)
			raw := openRawFixture(t, path)
			before := durableSnapshot(t, raw)
			read := authedObserveRecoveryHTTP(t, server, taskID, attemptID)
			assertSanitizedFailure(t, read, releaseProgressFailure, marker)
			if durableSnapshot(t, raw) != before {
				t.Fatal("observation mutated durable state or audit")
			}
		})
	}
}

// The confirmation is built from the persisted row exactly as an operator
// would copy it; the HTTP settlement must not commit it.
func TestMalformedOccurrenceMarkerCannotBeSettledOverHTTP(t *testing.T) {
	t.Parallel()
	for name, marker := range malformedMarkers {
		t.Run(name, func(t *testing.T) {
			server, database, path, taskID, attemptID := markerFixture(t, marker)
			raw := openRawFixture(t, path)
			before := durableSnapshot(t, raw)
			body := map[string]any{"vmid": 3010, "generation": "gen-release", "kube_node": "codex-3010", "expected_step": store.ReleaseStepCordon, "expected_updated_at": marker, "resolution": "effect_observed", "nonce": "malformed-marker-http-" + name, "proof": "observed effect", "confirmation": testRecoveryConfirm, "evidence_ref": testRecoveryEvidence}
			settled := httptest.NewRecorder()
			server.ServeHTTP(settled, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/release/reconcile", testTaskRecoveryToken, body))
			if settled.Code < 400 {
				t.Fatalf("settlement accepted malformed marker: %d %s", settled.Code, settled.Body.String())
			}
			if low := strings.ToLower(settled.Body.String()); strings.Contains(low, "sql") || (marker != "" && strings.Contains(settled.Body.String(), marker) && strings.TrimSpace(marker) != "") {
				t.Fatalf("response leaks stored value: %s", settled.Body.String())
			}
			if durableSnapshot(t, raw) != before {
				t.Fatal("rejected settlement consumed the nonce or mutated state/audit")
			}
			progress, err := database.GetReleaseProgress(context.Background(), taskID, attemptID)
			if err == nil && progress.State != store.ReleaseStateUnknown {
				t.Fatalf("progress settled: %+v", progress)
			}
		})
	}
}

// The store enforces the contract itself, so a caller that bypasses the HTTP
// pre-read (the orchestrator adapter) cannot commit an unreadable receipt.
func TestMalformedOccurrenceMarkerCannotBeSettledInStore(t *testing.T) {
	t.Parallel()
	audit := store.ReconcileAudit{Operator: "task-recovery-operator", Confirmation: testRecoveryConfirm, EvidenceRef: testRecoveryEvidence}
	for name, marker := range malformedMarkers {
		t.Run("row_"+name, func(t *testing.T) {
			_, database, path, taskID, attemptID := markerFixture(t, marker)
			raw := openRawFixture(t, path)
			before := durableSnapshot(t, raw)
			err := database.ReconcileReleaseObservation(context.Background(), taskID, attemptID, 3010, "gen-release", "codex-3010", store.ReleaseStepCordon, store.ReleaseResolutionObserved, "store-row-"+name, marker, audit, "observed effect")
			if err == nil {
				t.Fatal("store settled a row with a malformed occurrence marker")
			}
			if !errors.Is(err, store.ErrReleaseProgressInvalid) {
				t.Fatalf("err = %v; want ErrReleaseProgressInvalid", err)
			}
			if durableSnapshot(t, raw) != before {
				t.Fatal("rejected settlement mutated state, nonce ledger or audit")
			}
		})
	}
	for name, marker := range malformedMarkers {
		t.Run("request_"+name, func(t *testing.T) {
			server, database, path := newTaskRecoveryServer(t, testTaskRecoveryToken)
			taskID, attemptID := createTaskAndAttempt(t, server)
			createReleaseFixtureFor(t, database, taskID, attemptID)
			raw := openRawFixture(t, path)
			before := durableSnapshot(t, raw)
			err := database.ReconcileReleaseObservation(context.Background(), taskID, attemptID, 3010, "gen-release", "codex-3010", store.ReleaseStepCordon, store.ReleaseResolutionObserved, "store-request-"+name, marker, audit, "observed effect")
			if !errors.Is(err, store.ErrReleaseProgressInvalid) {
				t.Fatalf("err = %v; want ErrReleaseProgressInvalid", err)
			}
			if durableSnapshot(t, raw) != before {
				t.Fatal("rejected settlement mutated state, nonce ledger or audit")
			}
		})
	}
}

// Valid markers keep exact equality, stale fencing and single-use nonces.
func TestValidOccurrenceMarkerObservationSettlementReadbackControl(t *testing.T) {
	t.Parallel()
	server, database, path := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	createReleaseFixtureFor(t, database, taskID, attemptID)
	raw := openRawFixture(t, path)
	observed := authedObserveRecoveryHTTP(t, server, taskID, attemptID)
	if observed.Code != http.StatusOK {
		t.Fatalf("observation status = %d, body = %s", observed.Code, observed.Body.String())
	}
	var seen recoveryObservationResponse
	if err := json.Unmarshal(observed.Body.Bytes(), &seen); err != nil {
		t.Fatal(err)
	}
	p := seen.Release
	post := func(nonce, marker string) *httptest.ResponseRecorder {
		body := map[string]any{"vmid": p.VMID, "generation": p.Generation, "kube_node": p.KubeNode, "expected_step": p.Step, "expected_updated_at": marker, "resolution": "effect_observed", "nonce": nonce, "proof": "observed effect", "confirmation": testRecoveryConfirm, "evidence_ref": testRecoveryEvidence}
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/release/reconcile", testTaskRecoveryToken, body))
		return recorder
	}
	// A valid but different marker is a stale occurrence, still fenced.
	stale := post("control-stale", "2020-01-01T00:00:00Z")
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale marker status = %d, body = %s", stale.Code, stale.Body.String())
	}
	if ok := post("control-nonce", p.UpdatedAt); ok.Code != http.StatusOK {
		t.Fatalf("settlement status = %d, body = %s", ok.Code, ok.Body.String())
	}
	read := authedObserveRecoveryHTTP(t, server, taskID, attemptID)
	if read.Code != http.StatusOK {
		t.Fatalf("readback status = %d, body = %s", read.Code, read.Body.String())
	}
	var got recoveryObservationResponse
	if err := json.Unmarshal(read.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Release.Receipt["expected_updated_at"] != p.UpdatedAt || got.Release.Receipt["nonce"] != "control-nonce" || got.Release.State != store.ReleaseStateCompleted {
		t.Fatalf("release = %+v", got.Release)
	}
	// The consumed nonce cannot settle again.
	before := durableSnapshot(t, raw)
	if again := post("control-nonce", p.UpdatedAt); again.Code < 400 {
		t.Fatalf("replayed nonce accepted: %d", again.Code)
	}
	if durableSnapshot(t, raw) != before {
		t.Fatal("replay mutated durable state")
	}
}
