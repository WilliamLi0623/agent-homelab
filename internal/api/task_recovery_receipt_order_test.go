package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// The latest settlement receipt is the last one durably appended, not the one
// with the largest created_at text: RFC3339Nano trims trailing zeros, so text
// order is not time order, and a wall clock can step backwards.

var receiptTimestampOrders = map[string][2]string{
	"ordinary_increasing": {"2026-10-10T00:00:00.5Z", "2026-10-10T00:00:01.5Z"},
	"mixed_precision":     {"2026-10-10T00:00:00Z", "2026-10-10T00:00:00.001Z"},
	"mixed_precision_ns":  {"2026-10-10T00:00:05Z", "2026-10-10T00:00:05.1Z"},
	"clock_rollback":      {"2026-10-10T00:00:01Z", "2026-10-10T00:00:00Z"},
	"clock_rollback_days": {"2026-10-11T00:00:00.123456789Z", "2026-10-10T00:00:00Z"},
	"equal_timestamps":    {"2026-10-10T00:00:00Z", "2026-10-10T00:00:00Z"},
}

// twoReleaseSettlements settles one VERIFY_IDENTITY claim twice through the
// real HTTP handler (UNKNOWN -> PENDING, a new UNKNOWN occurrence, again) and
// returns both event ids in append order.
func twoReleaseSettlements(t *testing.T) (*Server, *store.Store, string, string, string, []string) {
	t.Helper()
	server, database, path := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	createReleaseFixtureAtStep(t, database, taskID, attemptID, store.ReleaseStepVerifyIdentity)
	for _, nonce := range []string{"first-occurrence", "second-occurrence"} {
		body := releaseBodyFor(t, database, taskID, attemptID, nonce, nil)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/release/reconcile", testTaskRecoveryToken, body))
		if response.Code != http.StatusOK {
			t.Fatalf("settle %s status = %d, body = %s", nonce, response.Code, response.Body.String())
		}
		if nonce == "first-occurrence" {
			if err := database.UpdateReleaseProgress(context.Background(), taskID, attemptID, store.ReleaseStepVerifyIdentity, store.ReleaseStateUnknown, "new ambiguous verification"); err != nil {
				t.Fatal(err)
			}
		}
	}
	raw := openRawFixture(t, path)
	rows, err := raw.Query(`SELECT id FROM task_events WHERE event_type = 'release.reconciled' ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != 2 {
		t.Fatalf("receipt count = %d", len(ids))
	}
	return server, database, path, taskID, attemptID, ids
}

func TestLatestReleaseReceiptFollowsSettlementOrder(t *testing.T) {
	t.Parallel()
	for name, times := range receiptTimestampOrders {
		t.Run(name, func(t *testing.T) {
			server, _, path, taskID, attemptID, ids := twoReleaseSettlements(t)
			// Rewriting the event clock of an immutable receipt is fault
			// injection: only this fixture removes the receipt guards.
			raw := openCorruptibleRawFixture(t, path)
			// Fixture SQL models only the event clock; both settlements,
			// receipts, nonces and markers were written by the real handler.
			for i, id := range ids {
				if _, err := raw.Exec(`UPDATE task_events SET created_at = ? WHERE id = ?`, times[i], id); err != nil {
					t.Fatal(err)
				}
			}
			before := durableSnapshot(t, raw)
			read := authedObserveRecoveryHTTP(t, server, taskID, attemptID)
			if read.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", read.Code, read.Body.String())
			}
			var got recoveryObservationResponse
			if err := json.Unmarshal(read.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			receipt := got.Release.Receipt
			if receipt["nonce"] != "second-occurrence" || receipt["event_id"] != ids[1] {
				t.Fatalf("returned the older settlement: nonce=%q event=%q want second-occurrence/%s", receipt["nonce"], receipt["event_id"], ids[1])
			}
			var secondMarker string
			if err := raw.QueryRow(`SELECT json_extract(payload_json, '$.expected_updated_at') FROM task_events WHERE id = ?`, ids[1]).Scan(&secondMarker); err != nil {
				t.Fatal(err)
			}
			if receipt["expected_updated_at"] != secondMarker {
				t.Fatalf("occurrence marker = %q, want %q", receipt["expected_updated_at"], secondMarker)
			}
			if durableSnapshot(t, raw) != before {
				t.Fatal("readback mutated durable state")
			}
		})
	}
}

// The same answer after SQLite close/reopen and Server reconstruction.
func TestLatestReleaseReceiptSurvivesRestartWithRolledBackClock(t *testing.T) {
	t.Parallel()
	_, database, path, taskID, attemptID, ids := twoReleaseSettlements(t)
	raw := openCorruptibleRawFixture(t, path)
	for i, id := range ids {
		if _, err := raw.Exec(`UPDATE task_events SET created_at = ? WHERE id = ?`, receiptTimestampOrders["clock_rollback"][i], id); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	restarted := NewServerWithDispatcherCompletionAndRelease(reopened, nil, nil, &fakeReleaseReconciler{store: reopened})
	if err := restarted.EnableTaskRecoveryOperator(testTaskRecoveryToken); err != nil {
		t.Fatal(err)
	}
	read := authedObserveRecoveryHTTP(t, restarted, taskID, attemptID)
	var got recoveryObservationResponse
	if err := json.Unmarshal(read.Body.Bytes(), &got); err != nil || read.Code != http.StatusOK {
		t.Fatalf("status = %d, err = %v, body = %s", read.Code, err, read.Body.String())
	}
	if got.Release.Receipt["nonce"] != "second-occurrence" || got.Release.Receipt["event_id"] != ids[1] {
		t.Fatalf("receipt = %v", got.Release.Receipt)
	}
}

// Attempts settle once, so a second attempt.reconciled row only exists as a
// fixture; the reader must still pick the last appended one.
func TestLatestAttemptReceiptFollowsAppendOrder(t *testing.T) {
	t.Parallel()
	for name, times := range receiptTimestampOrders {
		t.Run(name, func(t *testing.T) {
			server, taskID, attemptID, raw := settleAttemptFixture(t, "EXECUTION_FAILED")
			var firstID, payload string
			if err := raw.QueryRow(`SELECT id, payload_json FROM task_events WHERE event_type = 'attempt.reconciled'`).Scan(&firstID, &payload); err != nil {
				t.Fatal(err)
			}
			audit := map[string]any{}
			if err := json.Unmarshal([]byte(payload), &audit); err != nil {
				t.Fatal(err)
			}
			audit["evidence_ref"] = "second-evidence"
			encoded, _ := json.Marshal(audit)
			insertSecondAttemptReceipt(t, raw, taskID, attemptID, string(encoded))
			var secondID string
			if err := raw.QueryRow(`SELECT id FROM task_events WHERE event_type = 'attempt.reconciled' ORDER BY rowid DESC LIMIT 1`).Scan(&secondID); err != nil || secondID == firstID {
				t.Fatalf("fixture second receipt: %v %q", err, secondID)
			}
			for i, id := range []string{firstID, secondID} {
				if _, err := raw.Exec(`UPDATE task_events SET created_at = ? WHERE id = ?`, times[i], id); err != nil {
					t.Fatal(err)
				}
			}
			read := authedObserveRecoveryHTTP(t, server, taskID, attemptID)
			var got recoveryObservationResponse
			if err := json.Unmarshal(read.Body.Bytes(), &got); err != nil || read.Code != http.StatusOK {
				t.Fatalf("status = %d, err = %v, body = %s", read.Code, err, read.Body.String())
			}
			if got.AttemptAudit["event_id"] != secondID || got.AttemptAudit["evidence_ref"] != "second-evidence" {
				t.Fatalf("returned the older attempt receipt: %v", got.AttemptAudit)
			}
		})
	}
}

func insertSecondAttemptReceipt(t *testing.T, raw *sql.DB, taskID, attemptID, payload string) {
	t.Helper()
	if _, err := raw.Exec(`INSERT INTO task_events(id, task_id, attempt_id, event_type, payload_json, created_at) VALUES ('aaaa-fixture-second-receipt', ?, ?, 'attempt.reconciled', ?, '2026-10-10T00:00:00Z')`, taskID, attemptID, payload); err != nil {
		t.Fatal(err)
	}
}
