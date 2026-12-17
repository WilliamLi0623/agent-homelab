package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

const (
	legacyListURL       = "/v1/recovery/legacy-unknown"
	legacySettlementURL = "/v1/recovery/legacy-unknown/settlements"
	legacyNonce         = "settle-e1-step-s07-0001"
)

// seedLegacyHandle gives a fixture attempt the shape of a legacy row: a bare
// UNKNOWN execution handle without an operation identity (test-only SQL).
func seedLegacyHandle(t *testing.T, dbPath, attemptID string) string {
	t.Helper()
	fixture, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout%3d5000")
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	id := "execution-legacy-" + attemptID
	if _, err := fixture.Exec(`INSERT INTO execution_handles(id,attempt_id,executor,external_id,state) VALUES (?,?,'k3s',?,'UNKNOWN')`, id, attemptID, "job-"+attemptID); err != nil {
		t.Fatal(err)
	}
	return id
}

func handleState(t *testing.T, dbPath, id string) string {
	t.Helper()
	fixture, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout%3d5000")
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	var state string
	if err := fixture.QueryRow(`SELECT state FROM execution_handles WHERE id=?`, id).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func listLegacyRows(t *testing.T, server *Server) []store.LegacyUnknownRow {
	t.Helper()
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodGet, legacyListURL, testTaskRecoveryToken, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("list status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Rows []store.LegacyUnknownRow `json:"rows"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Rows
}

func legacyBody(row store.LegacyUnknownRow, dryRun bool) map[string]any {
	return map[string]any{"kind": row.Kind, "expected": row, "outcome": store.LegacyOutcomeExecutionFailed, "nonce": legacyNonce,
		"confirmation": "owner confirmed S07", "evidence_ref": "sha256:0123456789abcdef", "dry_run": dryRun}
}

func TestLegacySettlementRoutesRequireTaskRecoveryOperator(t *testing.T) {
	t.Parallel()
	body := map[string]any{"kind": store.LegacySettleExecution}
	routes := []struct{ method, url string }{{http.MethodGet, legacyListURL}, {http.MethodPost, legacySettlementURL}, {http.MethodGet, legacySettlementURL + "/" + legacyNonce}}
	unconfigured, _, _ := newTaskRecoveryServer(t, "")
	for _, route := range routes {
		recorder := httptest.NewRecorder()
		unconfigured.ServeHTTP(recorder, recoveryRequest(t, route.method, route.url, testTaskRecoveryToken, body))
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s unconfigured = %d", route.method, route.url, recorder.Code)
		}
	}
	server, _, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	_, attemptID := createTaskAndAttempt(t, server)
	id := seedLegacyHandle(t, dbPath, attemptID)
	row := listLegacyRows(t, server)[0]
	for name, header := range map[string]string{"missing": "", "wrong": "Bearer " + testWrongScopeToken, "truncated": "Bearer " + testTaskRecoveryToken[:16], "wrong_scheme": "Token " + testTaskRecoveryToken} {
		for _, route := range routes {
			request := recoveryRequest(t, route.method, route.url, "", legacyBody(row, false))
			if header != "" {
				request.Header.Set("Authorization", header)
			}
			recorder := httptest.NewRecorder()
			server.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("%s %s %s = %d", name, route.method, route.url, recorder.Code)
			}
		}
	}
	if state := handleState(t, dbPath, id); state != "UNKNOWN" {
		t.Fatalf("unauthorized caller changed the handle to %s", state)
	}
}

func TestLegacySettlementAPIDryRunSubmitAndReadBack(t *testing.T) {
	t.Parallel()
	server, _, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	_, attemptID := createTaskAndAttempt(t, server)
	id := seedLegacyHandle(t, dbPath, attemptID)
	rows := listLegacyRows(t, server)
	if len(rows) != 1 || rows[0].RowID != id || rows[0].Kind != store.LegacySettleExecution {
		t.Fatalf("rows = %+v", rows)
	}
	post := func(body any) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, legacySettlementURL, testTaskRecoveryToken, body))
		return recorder
	}
	dry := post(legacyBody(rows[0], true))
	var plan struct {
		DryRun bool                       `json:"dry_run"`
		Plan   store.LegacySettlementPlan `json:"plan"`
	}
	if dry.Code != http.StatusOK || json.Unmarshal(dry.Body.Bytes(), &plan) != nil || !plan.DryRun || len(plan.Plan.Changes) == 0 {
		t.Fatalf("dry-run = %d %s", dry.Code, dry.Body.String())
	}
	if state := handleState(t, dbPath, id); state != "UNKNOWN" {
		t.Fatalf("dry-run wrote %s", state)
	}
	readBack := func() *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, recoveryRequest(t, http.MethodGet, legacySettlementURL+"/"+legacyNonce, testTaskRecoveryToken, nil))
		return recorder
	}
	if absent := readBack(); absent.Code != http.StatusNotFound {
		t.Fatalf("read-back before submission = %d", absent.Code)
	}
	submitted := post(legacyBody(rows[0], false))
	if submitted.Code != http.StatusOK {
		t.Fatalf("submit = %d %s", submitted.Code, submitted.Body.String())
	}
	if state := handleState(t, dbPath, id); state != store.ExecutionHandleReleased {
		t.Fatalf("handle = %s", state)
	}
	found := readBack()
	var receipt struct {
		Receipt store.LegacySettlementReceipt `json:"receipt"`
	}
	if found.Code != http.StatusOK || json.Unmarshal(found.Body.Bytes(), &receipt) != nil || receipt.Receipt.Before == nil || receipt.Receipt.Before.RowID != id || receipt.Receipt.Operator != store.LegacySettlementOperator || receipt.Receipt.EvidenceRef != "sha256:0123456789abcdef" {
		t.Fatalf("read-back = %d %s", found.Code, found.Body.String())
	}
	again := post(legacyBody(rows[0], false))
	if again.Code != http.StatusConflict {
		t.Fatalf("resubmission = %d %s", again.Code, again.Body.String())
	}
}

func TestLegacySettlementAPIRefusals(t *testing.T) {
	t.Parallel()
	server, _, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	_, attemptID := createTaskAndAttempt(t, server)
	id := seedLegacyHandle(t, dbPath, attemptID)
	row := listLegacyRows(t, server)[0]
	changed := row
	changed.TaskState = "CANCELLED"
	foreign := row
	foreign.RowID = "execution-missing"
	wrongKind := legacyBody(row, false)
	wrongKind["kind"], wrongKind["outcome"] = store.LegacySettleCapacity, store.LegacyOutcomeCapacityAbsent
	unknownField := legacyBody(row, false)
	unknownField["extra"] = true
	noDryRun := legacyBody(row, false)
	delete(noDryRun, "dry_run")
	noEvidence := legacyBody(row, false)
	noEvidence["evidence_ref"] = " "
	for name, c := range map[string]struct {
		body    any
		code    int
		refusal string
	}{
		"changed":       {legacyBody(changed, false), http.StatusConflict, "row_changed"},
		"kind-mismatch": {wrongKind, http.StatusConflict, "kind_mismatch"},
		"not-found":     {legacyBody(foreign, false), http.StatusNotFound, "not_found"},
		"unknown-field": {unknownField, http.StatusBadRequest, ""},
		"no-dry-run":    {noDryRun, http.StatusBadRequest, ""},
		"no-evidence":   {noEvidence, http.StatusBadRequest, ""},
		"two-objects":   {`{"kind":"LEGACY_EXECUTION"} {}`, http.StatusBadRequest, ""},
	} {
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, legacySettlementURL, testTaskRecoveryToken, c.body))
		var body map[string]string
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		if recorder.Code != c.code || body["refusal"] != c.refusal {
			t.Fatalf("%s = %d %s", name, recorder.Code, recorder.Body.String())
		}
	}
	if state := handleState(t, dbPath, id); state != "UNKNOWN" {
		t.Fatalf("refusals changed the handle to %s", state)
	}
}
