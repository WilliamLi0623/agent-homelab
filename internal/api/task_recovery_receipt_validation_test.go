package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// These tests corrupt one persisted recovery receipt field at a time with raw
// SQL on a fixture database and then read it through the protected HTTP
// observation route. Each case reaches only the reader under test: attempt
// cases never create a release receipt and release cases never settle the
// attempt, so an unrelated reader error cannot satisfy a negative assertion.

const (
	attemptAuditFailure = `{"error":"load attempt audit failed"}`
	releaseAuditFailure = `{"error":"load release audit failed"}`
)

// durableSnapshot dumps every table a read must never touch, as raw text, so
// malformed values are compared byte for byte.
func durableSnapshot(t *testing.T, raw *sql.DB) string {
	t.Helper()
	var out strings.Builder
	for _, query := range []string{
		`SELECT id || '|' || task_id || '|' || COALESCE(attempt_id,'') || '|' || event_type || '|' || payload_json || '|' || created_at FROM task_events ORDER BY rowid`,
		`SELECT id || '|' || task_id || '|' || state FROM task_attempts ORDER BY rowid`,
		`SELECT id || '|' || task_id || '|' || attempt_id || '|' || vmid || '|' || generation || '|' || kube_node || '|' || step || '|' || state || '|' || error_summary || '|' || updated_at FROM release_progress ORDER BY rowid`,
		`SELECT task_id || '|' || attempt_id || '|' || step || '|' || nonce || '|' || operator || '|' || confirmation || '|' || evidence_ref || '|' || resolution || '|' || consumed_at FROM release_recovery_confirmations ORDER BY rowid`,
	} {
		rows, err := raw.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			out.WriteString(line + "\n")
		}
		rows.Close()
		out.WriteString("--\n")
	}
	return out.String()
}

// corruptEventPayload rewrites one payload field of the single event of the
// given type. A nil value removes the key; any other value replaces it,
// keeping its JSON type so non-string values reach the decoder too.
func corruptEventPayload(t *testing.T, raw *sql.DB, eventType string, changes map[string]any) {
	t.Helper()
	var payload string
	if err := raw.QueryRow(`SELECT payload_json FROM task_events WHERE event_type = ?`, eventType).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	audit := map[string]any{}
	if err := json.Unmarshal([]byte(payload), &audit); err != nil {
		t.Fatal(err)
	}
	for key, value := range changes {
		if value == nil {
			delete(audit, key)
		} else {
			audit[key] = value
		}
	}
	encoded, err := json.Marshal(audit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE task_events SET payload_json = ? WHERE event_type = ?`, string(encoded), eventType); err != nil {
		t.Fatal(err)
	}
}

// dropReleaseRecoveryGuards is test-only fault injection for the read-side
// validation tests. Migration 20 prevents these corrupt writes in normal use;
// removing its guards in a synthetic fixture models older/corrupt storage.
// The store package separately verifies that the production guards reject them.
func dropReleaseRecoveryGuards(t *testing.T, raw *sql.DB) {
	t.Helper()
	for _, name := range []string{
		"rrc_immutable_update", "rrc_immutable_delete", "rrc_insert_guard",
		"te_release_receipt_immutable_update", "te_release_receipt_immutable_delete", "te_release_receipt_insert_guard",
	} {
		if _, err := raw.Exec(`DROP TRIGGER IF EXISTS ` + name); err != nil {
			t.Fatal(err)
		}
	}
}

func openRawFixture(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	raw, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout%3d5000")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	return raw
}

// openCorruptibleRawFixture is openRawFixture for the intentional corruption
// cases only: it also removes the migration-20 receipt guards.
func openCorruptibleRawFixture(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	raw := openRawFixture(t, dbPath)
	dropReleaseRecoveryGuards(t, raw)
	return raw
}

func observeRecoveryHTTP(server *Server, taskID, attemptID string) *httptest.ResponseRecorder {
	read := httptest.NewRecorder()
	server.ServeHTTP(read, httptest.NewRequest(http.MethodGet, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/recovery", nil))
	return read
}

func authedObserveRecoveryHTTP(t *testing.T, server *Server, taskID, attemptID string) *httptest.ResponseRecorder {
	t.Helper()
	read := httptest.NewRecorder()
	server.ServeHTTP(read, recoveryRequest(t, http.MethodGet, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/recovery", testTaskRecoveryToken, nil))
	return read
}

func assertSanitizedFailure(t *testing.T, read *httptest.ResponseRecorder, want string, leak ...string) {
	t.Helper()
	if read.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s; want sanitized 500", read.Code, read.Body.String())
	}
	if strings.TrimSpace(read.Body.String()) != want {
		t.Fatalf("body = %s; want exactly %s", read.Body.String(), want)
	}
	body := strings.ToLower(read.Body.String())
	for _, forbidden := range append([]string{"sql", "payload_json", "json:", "unmarshal", "sqlite"}, leak...) {
		if forbidden != "" && strings.Contains(body, strings.ToLower(forbidden)) {
			t.Fatalf("response leaks %q: %s", forbidden, read.Body.String())
		}
	}
}

func settleAttemptFixture(t *testing.T, outcome string) (*Server, string, string, *sql.DB) {
	t.Helper()
	server, _, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	markAttemptUnknown(t, dbPath, taskID, attemptID)
	settle := httptest.NewRecorder()
	server.ServeHTTP(settle, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/reconcile", testTaskRecoveryToken, echoedReconcileBody(taskID, attemptID, outcome)))
	if settle.Code != http.StatusOK {
		t.Fatalf("fixture attempt settlement status = %d, body = %s", settle.Code, settle.Body.String())
	}
	return server, taskID, attemptID, openRawFixture(t, dbPath)
}

func TestAttemptReceiptLegitimateControls(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"EXECUTION_FAILED", "COMPLETED", "PROVIDER_FAILED", "VALIDATION_FAILED", "CANCELLED"} {
		t.Run(outcome, func(t *testing.T) {
			server, taskID, attemptID, raw := settleAttemptFixture(t, outcome)
			before := durableSnapshot(t, raw)
			read := authedObserveRecoveryHTTP(t, server, taskID, attemptID)
			if read.Code != http.StatusOK {
				t.Fatalf("legitimate receipt rejected: %d %s", read.Code, read.Body.String())
			}
			var seen recoveryObservationResponse
			if err := json.Unmarshal(read.Body.Bytes(), &seen); err != nil {
				t.Fatal(err)
			}
			if seen.AttemptState != outcome || seen.AttemptAudit["outcome"] != outcome || seen.AttemptAudit["event_id"] == "" || seen.AttemptAudit["created_at"] == "" {
				t.Fatalf("receipt = %+v", seen)
			}
			if durableSnapshot(t, raw) != before {
				t.Fatal("observation mutated durable state")
			}
		})
	}
}

func TestAttemptReceiptAbsentIsNotAnError(t *testing.T) {
	t.Parallel()
	server, _, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	markAttemptUnknown(t, dbPath, taskID, attemptID)
	raw := openRawFixture(t, dbPath)
	before := durableSnapshot(t, raw)
	read := authedObserveRecoveryHTTP(t, server, taskID, attemptID)
	if read.Code != http.StatusOK {
		t.Fatalf("no-audit status = %d, body = %s", read.Code, read.Body.String())
	}
	var seen recoveryObservationResponse
	if err := json.Unmarshal(read.Body.Bytes(), &seen); err != nil {
		t.Fatal(err)
	}
	if seen.AttemptState != "UNKNOWN" || seen.AttemptAudit != nil {
		t.Fatalf("response = %+v", seen)
	}
	if durableSnapshot(t, raw) != before {
		t.Fatal("observation mutated durable state")
	}
}

func TestAttemptReceiptInvalidRecordsFailClosed(t *testing.T) {
	t.Parallel()
	type mutation struct {
		payload map[string]any
		event   string // raw SQL assignment on task_events, empty for none
		attempt string // raw state written to task_attempts, empty for none
		leak    string
	}
	cases := map[string]mutation{
		"outcome_contradicts_attempt_state":     {payload: map[string]any{"outcome": "COMPLETED"}},
		"outcome_cancelled_vs_failed":           {payload: map[string]any{"outcome": "CANCELLED"}},
		"outcome_provider_failed_vs_failed":     {payload: map[string]any{"outcome": "PROVIDER_FAILED"}},
		"outcome_unknown_enum":                  {payload: map[string]any{"outcome": "BOGUS-OUTCOME"}, leak: "BOGUS-OUTCOME"},
		"outcome_non_terminal":                  {payload: map[string]any{"outcome": "RUNNING"}},
		"outcome_lowercase":                     {payload: map[string]any{"outcome": "execution_failed"}},
		"outcome_empty":                         {payload: map[string]any{"outcome": ""}},
		"outcome_missing":                       {payload: map[string]any{"outcome": nil}},
		"outcome_non_string":                    {payload: map[string]any{"outcome": 7}},
		"operator_empty":                        {payload: map[string]any{"operator": ""}},
		"operator_blank":                        {payload: map[string]any{"operator": "   "}},
		"operator_missing":                      {payload: map[string]any{"operator": nil}},
		"confirmation_empty":                    {payload: map[string]any{"confirmation": ""}},
		"confirmation_missing":                  {payload: map[string]any{"confirmation": nil}},
		"evidence_ref_blank":                    {payload: map[string]any{"evidence_ref": " \t "}},
		"evidence_ref_missing":                  {payload: map[string]any{"evidence_ref": nil}},
		"task_id_other":                         {payload: map[string]any{"task_id": "other-task"}, leak: "other-task"},
		"task_id_missing":                       {payload: map[string]any{"task_id": nil}},
		"attempt_id_other":                      {payload: map[string]any{"attempt_id": "other-attempt"}, leak: "other-attempt"},
		"attempt_id_missing":                    {payload: map[string]any{"attempt_id": nil}},
		"event_id_empty":                        {event: `id = ''`},
		"event_id_blank":                        {event: `id = '   '`},
		"created_at_invalid":                    {event: `created_at = 'not-a-time'`, leak: "not-a-time"},
		"created_at_date_only":                  {event: `created_at = '2026-10-09'`, leak: "2026-10-09"},
		"created_at_empty":                      {event: `created_at = ''`},
		"attempt_state_moved_to_other_terminal": {attempt: "COMPLETED"},
		"attempt_state_back_to_unknown":         {attempt: "UNKNOWN"},
		"attempt_state_never_settled":           {attempt: "RUNNING"},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			server, taskID, attemptID, raw := settleAttemptFixture(t, "EXECUTION_FAILED")
			if change.payload != nil {
				corruptEventPayload(t, raw, "attempt.reconciled", change.payload)
			}
			if change.event != "" {
				if _, err := raw.Exec(`UPDATE task_events SET ` + change.event + ` WHERE event_type = 'attempt.reconciled'`); err != nil {
					t.Fatal(err)
				}
			}
			if change.attempt != "" {
				if _, err := raw.Exec(`UPDATE task_attempts SET state = ? WHERE id = ?`, change.attempt, attemptID); err != nil {
					t.Fatal(err)
				}
			}
			before := durableSnapshot(t, raw)
			read := authedObserveRecoveryHTTP(t, server, taskID, attemptID)
			assertSanitizedFailure(t, read, attemptAuditFailure, change.leak)
			if durableSnapshot(t, raw) != before {
				t.Fatal("failed observation mutated durable state or audit")
			}
		})
	}
}

// settleReleaseFixture creates a release fixture UNKNOWN at step, settles it
// through the authorized HTTP route and returns the raw handle.
func settleReleaseFixture(t *testing.T, step, resolution, nonce string) (*Server, *store.Store, string, string, *sql.DB) {
	t.Helper()
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	createReleaseFixtureAtStep(t, database, taskID, attemptID, step)
	body := releaseBodyFor(t, database, taskID, attemptID, nonce, func(b map[string]any) { b["resolution"] = resolution })
	settle := httptest.NewRecorder()
	server.ServeHTTP(settle, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/release/reconcile", testTaskRecoveryToken, body))
	if settle.Code != http.StatusOK {
		t.Fatalf("fixture release settlement status = %d, body = %s", settle.Code, settle.Body.String())
	}
	return server, database, taskID, attemptID, openRawFixture(t, dbPath)
}

func TestReleaseReceiptLegitimateControls(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ step, resolution, state string }{
		"effect_step_observed":       {store.ReleaseStepCordon, "effect_observed", store.ReleaseStateCompleted},
		"destroy_step_observed":      {store.ReleaseStepDestroy, "effect_observed", store.ReleaseStateCompleted},
		"verify_step_absent_reopens": {store.ReleaseStepVerifyStopped, "effect_absent", store.ReleaseStatePending},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server, _, taskID, attemptID, raw := settleReleaseFixture(t, tc.step, tc.resolution, "legit-nonce-"+name)
			before := durableSnapshot(t, raw)
			read := authedObserveRecoveryHTTP(t, server, taskID, attemptID)
			if read.Code != http.StatusOK {
				t.Fatalf("legitimate receipt rejected: %d %s", read.Code, read.Body.String())
			}
			var seen recoveryObservationResponse
			if err := json.Unmarshal(read.Body.Bytes(), &seen); err != nil {
				t.Fatal(err)
			}
			receipt := seen.Release.Receipt
			if receipt["step"] != tc.step || receipt["expected_step"] != tc.step || receipt["resolution"] != tc.resolution || receipt["state"] != tc.state || receipt["event_id"] == "" || receipt["created_at"] == "" {
				t.Fatalf("receipt = %v", receipt)
			}
			if durableSnapshot(t, raw) != before {
				t.Fatal("observation mutated durable state")
			}
		})
	}
}

// Later legitimate progress changes the progress row's step, state and marker
// away from the historical receipt; the receipt must stay readable.
func TestReleaseReceiptStaysReadableAfterLaterProgress(t *testing.T) {
	t.Parallel()
	server, database, taskID, attemptID, raw := settleReleaseFixture(t, store.ReleaseStepCordon, "effect_observed", "later-progress-nonce")
	ctx := context.Background()
	for _, step := range []string{store.ReleaseStepDrain, store.ReleaseStepDone} {
		if err := database.UpdateReleaseProgress(ctx, taskID, attemptID, step, store.ReleaseStateCompleted, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.DeleteCapacityClaimIfState(ctx, taskID, attemptID, 3010, store.CapacityClaimed); err != nil {
		t.Fatal(err)
	}
	before := durableSnapshot(t, raw)
	read := authedObserveRecoveryHTTP(t, server, taskID, attemptID)
	if read.Code != http.StatusOK {
		t.Fatalf("receipt unreadable after later progress: %d %s", read.Code, read.Body.String())
	}
	var seen recoveryObservationResponse
	if err := json.Unmarshal(read.Body.Bytes(), &seen); err != nil {
		t.Fatal(err)
	}
	if seen.Release.Step != store.ReleaseStepDone || seen.Release.Receipt["step"] != store.ReleaseStepCordon || seen.Release.Receipt["nonce"] != "later-progress-nonce" {
		t.Fatalf("release = %+v", seen.Release)
	}
	if durableSnapshot(t, raw) != before {
		t.Fatal("observation mutated durable state")
	}
}

func TestReleaseReceiptAbsentIsNotAnError(t *testing.T) {
	t.Parallel()
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	createReleaseFixtureFor(t, database, taskID, attemptID)
	raw := openRawFixture(t, dbPath)
	before := durableSnapshot(t, raw)
	read := authedObserveRecoveryHTTP(t, server, taskID, attemptID)
	if read.Code != http.StatusOK {
		t.Fatalf("no-audit status = %d, body = %s", read.Code, read.Body.String())
	}
	var seen recoveryObservationResponse
	if err := json.Unmarshal(read.Body.Bytes(), &seen); err != nil {
		t.Fatal(err)
	}
	if seen.Release == nil || seen.Release.Receipt != nil {
		t.Fatalf("response = %+v", seen)
	}
	if durableSnapshot(t, raw) != before {
		t.Fatal("observation mutated durable state")
	}
}

func TestReleaseReceiptInvalidRecordsFailClosed(t *testing.T) {
	t.Parallel()
	type mutation struct {
		payload map[string]any // applied to a CORDON/effect_observed settlement
		event   string
		verify  bool // use a VERIFY_STOPPED/effect_absent settlement instead
		ledger  string
		leak    string
	}
	cases := map[string]mutation{
		"vmid_non_numeric":           {payload: map[string]any{"vmid": "not-a-vmid"}, leak: "not-a-vmid"},
		"vmid_persistent_session":    {payload: map[string]any{"vmid": "4001"}},
		"vmid_below_worker_range":    {payload: map[string]any{"vmid": "2999"}},
		"vmid_above_worker_range":    {payload: map[string]any{"vmid": "3900"}},
		"vmid_empty":                 {payload: map[string]any{"vmid": ""}},
		"vmid_non_canonical":         {payload: map[string]any{"vmid": "03010"}},
		"vmid_signed":                {payload: map[string]any{"vmid": "+3010"}},
		"vmid_fractional":            {payload: map[string]any{"vmid": "3010.5"}},
		"vmid_other_valid_worker":    {payload: map[string]any{"vmid": "3011"}},
		"vmid_missing":               {payload: map[string]any{"vmid": nil}},
		"vmid_json_number":           {payload: map[string]any{"vmid": 3010}},
		"generation_blank":           {payload: map[string]any{"generation": "  "}},
		"generation_missing":         {payload: map[string]any{"generation": nil}},
		"generation_other":           {payload: map[string]any{"generation": "gen-other"}, leak: "gen-other"},
		"kube_node_blank":            {payload: map[string]any{"kube_node": ""}},
		"kube_node_missing":          {payload: map[string]any{"kube_node": nil}},
		"kube_node_other":            {payload: map[string]any{"kube_node": "node-other"}, leak: "node-other"},
		"claim_task_id_other":        {payload: map[string]any{"claim_task_id": "other-task"}, leak: "other-task"},
		"claim_task_id_missing":      {payload: map[string]any{"claim_task_id": nil}},
		"attempt_id_other":           {payload: map[string]any{"attempt_id": "other-attempt"}, leak: "other-attempt"},
		"attempt_id_missing":         {payload: map[string]any{"attempt_id": nil}},
		"step_unknown":               {payload: map[string]any{"step": "BOGUS", "expected_step": "BOGUS"}, leak: "BOGUS"},
		"step_empty":                 {payload: map[string]any{"step": "", "expected_step": ""}},
		"step_missing":               {payload: map[string]any{"step": nil}},
		"step_lowercase":             {payload: map[string]any{"step": "cordon", "expected_step": "cordon"}},
		"step_done_bookkeeping":      {payload: map[string]any{"step": "DONE", "expected_step": "DONE"}, ledger: `step = 'DONE'`},
		"step_sentinel_none":         {payload: map[string]any{"step": "NONE", "expected_step": "NONE"}},
		"expected_step_mismatch":     {payload: map[string]any{"expected_step": "DESTROY"}},
		"expected_step_unknown":      {payload: map[string]any{"expected_step": "BOGUS"}, leak: "BOGUS"},
		"expected_step_empty":        {payload: map[string]any{"expected_step": ""}},
		"expected_step_missing":      {payload: map[string]any{"expected_step": nil}},
		"expected_updated_at_bad":    {payload: map[string]any{"expected_updated_at": "not-a-time"}, leak: "not-a-time"},
		"expected_updated_at_date":   {payload: map[string]any{"expected_updated_at": "2026-10-09"}},
		"expected_updated_at_empty":  {payload: map[string]any{"expected_updated_at": ""}},
		"expected_updated_at_absent": {payload: map[string]any{"expected_updated_at": nil}},
		"state_empty":                {payload: map[string]any{"state": ""}},
		"state_unknown_value":        {payload: map[string]any{"state": "UNKNOWN"}},
		"state_running":              {payload: map[string]any{"state": "RUNNING"}},
		"state_bogus":                {payload: map[string]any{"state": "DONE"}},
		"state_missing":              {payload: map[string]any{"state": nil}},
		"resolution_empty":           {payload: map[string]any{"resolution": ""}},
		"resolution_bogus":           {payload: map[string]any{"resolution": "assumed"}},
		"resolution_missing":         {payload: map[string]any{"resolution": nil}},
		"effect_absent_completed":    {payload: map[string]any{"resolution": "effect_absent"}},
		"effect_observed_pending":    {payload: map[string]any{"state": "PENDING"}},
		"verify_asserted_completed":  {payload: map[string]any{"step": "VERIFY_STOPPED", "expected_step": "VERIFY_STOPPED"}},
		"verify_observed_pending":    {verify: true, payload: map[string]any{"resolution": "effect_observed"}},
		"verify_absent_completed":    {verify: true, payload: map[string]any{"state": "COMPLETED"}},
		"effect_step_as_verify":      {verify: true, payload: map[string]any{"step": "DESTROY", "expected_step": "DESTROY"}},
		"nonce_empty":                {payload: map[string]any{"nonce": ""}},
		"nonce_missing":              {payload: map[string]any{"nonce": nil}},
		"nonce_not_in_ledger":        {payload: map[string]any{"nonce": "unledgered-nonce"}, leak: "unledgered-nonce"},
		"proof_blank":                {payload: map[string]any{"proof": "  "}},
		"proof_missing":              {payload: map[string]any{"proof": nil}},
		"operator_empty":             {payload: map[string]any{"operator": ""}},
		"operator_other":             {payload: map[string]any{"operator": "someone-else"}, leak: "someone-else"},
		"confirmation_missing":       {payload: map[string]any{"confirmation": nil}},
		"confirmation_other":         {payload: map[string]any{"confirmation": "different confirmation"}},
		"evidence_ref_blank":         {payload: map[string]any{"evidence_ref": "\t"}},
		"evidence_ref_other":         {payload: map[string]any{"evidence_ref": "different evidence"}},
		"ledger_step_differs":        {ledger: `step = 'DRAIN'`},
		"ledger_resolution_differs":  {ledger: `resolution = 'effect_absent'`},
		"ledger_attempt_differs":     {ledger: `attempt_id = 'other-attempt'`},
		"ledger_row_missing":         {ledger: `DELETE`},
		"event_id_empty":             {event: `id = ''`},
		"event_id_blank":             {event: `id = '  '`},
		"created_at_invalid":         {event: `created_at = 'not-a-time'`, leak: "not-a-time"},
		"created_at_date_only":       {event: `created_at = '2026-10-09'`},
		"created_at_empty":           {event: `created_at = ''`},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			step, resolution := store.ReleaseStepCordon, "effect_observed"
			if change.verify {
				step, resolution = store.ReleaseStepVerifyStopped, "effect_absent"
			}
			server, _, taskID, attemptID, raw := settleReleaseFixture(t, step, resolution, "invalid-case-nonce")
			dropReleaseRecoveryGuards(t, raw)
			if change.payload != nil {
				corruptEventPayload(t, raw, "release.reconciled", change.payload)
			}
			if change.event != "" {
				if _, err := raw.Exec(`UPDATE task_events SET ` + change.event + ` WHERE event_type = 'release.reconciled'`); err != nil {
					t.Fatal(err)
				}
			}
			switch {
			case change.ledger == "DELETE":
				if _, err := raw.Exec(`DELETE FROM release_recovery_confirmations`); err != nil {
					t.Fatal(err)
				}
			case change.ledger != "":
				if _, err := raw.Exec(`UPDATE release_recovery_confirmations SET ` + change.ledger); err != nil {
					t.Fatal(err)
				}
			}
			before := durableSnapshot(t, raw)
			read := authedObserveRecoveryHTTP(t, server, taskID, attemptID)
			assertSanitizedFailure(t, read, releaseAuditFailure, change.leak)
			if durableSnapshot(t, raw) != before {
				t.Fatal("failed observation mutated durable state or audit")
			}
		})
	}
}

// An unauthenticated or wrong-scope reader never reaches receipt data, even
// when a receipt is malformed.
func TestInvalidReceiptNeverReachesUnauthorizedReader(t *testing.T) {
	t.Parallel()
	server, _, taskID, attemptID, raw := settleReleaseFixture(t, store.ReleaseStepCordon, "effect_observed", "unauthorized-nonce")
	dropReleaseRecoveryGuards(t, raw)
	corruptEventPayload(t, raw, "release.reconciled", map[string]any{"vmid": "not-a-vmid"})
	read := observeRecoveryHTTP(server, taskID, attemptID)
	if read.Code != http.StatusUnauthorized && read.Code != http.StatusForbidden && read.Code != http.StatusNotFound {
		t.Fatalf("unauthenticated status = %d, body = %s", read.Code, read.Body.String())
	}
	if strings.Contains(read.Body.String(), "not-a-vmid") {
		t.Fatalf("unauthenticated response exposes receipt data: %s", read.Body.String())
	}
}
