package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

const (
	legacyTasksURL   = "/v1/recovery/legacy-unknown/tasks"
	legacyClosureURL = "/v1/recovery/legacy-unknown/closures"
	legacyCloseNonce = "close-e1-after-s18-0001"
)

// settledLegacyTask gives a fixture task the E-row shape and settles it
// through the settlement route, as S07 does.
func settledLegacyTask(t *testing.T, server *Server, dbPath string) (string, string) {
	t.Helper()
	taskID, attemptID := createTaskAndAttempt(t, server)
	seedLegacyHandle(t, dbPath, attemptID)
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, legacySettlementURL, testTaskRecoveryToken, legacyBody(listLegacyRows(t, server)[0], false)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("settle = %d %s", recorder.Code, recorder.Body.String())
	}
	return taskID, attemptID
}

func listLegacyTasks(t *testing.T, server *Server) []store.LegacyTaskCandidate {
	t.Helper()
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodGet, legacyTasksURL, testTaskRecoveryToken, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("list tasks = %d %s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Tasks []store.LegacyTaskCandidate `json:"tasks"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Tasks
}

func closureBody(row store.LegacyTaskRow, dryRun bool) map[string]any {
	return map[string]any{"expected": row, "nonce": legacyCloseNonce, "confirmation": "owner confirmed close of E1", "evidence_ref": "settlement:" + legacyNonce, "dry_run": dryRun}
}

func taskState(t *testing.T, server *Server, taskID string) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/tasks/"+taskID, nil))
	var body struct {
		Task struct {
			State string `json:"state"`
		} `json:"task"`
	}
	if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &body) != nil {
		t.Fatalf("get task = %d %s", recorder.Code, recorder.Body.String())
	}
	return body.Task.State
}

func TestLegacyTaskClosureRoutesRequireTaskRecoveryOperator(t *testing.T) {
	t.Parallel()
	routes := []struct{ method, url string }{{http.MethodGet, legacyTasksURL}, {http.MethodPost, legacyClosureURL}}
	unconfigured, _, _ := newTaskRecoveryServer(t, "")
	for _, route := range routes {
		recorder := httptest.NewRecorder()
		unconfigured.ServeHTTP(recorder, recoveryRequest(t, route.method, route.url, testTaskRecoveryToken, map[string]any{}))
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s unconfigured = %d", route.method, route.url, recorder.Code)
		}
	}
	server, _, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, _ := settledLegacyTask(t, server, dbPath)
	row := listLegacyTasks(t, server)[0].Task
	for name, header := range map[string]string{"missing": "", "wrong": "Bearer " + testWrongScopeToken, "truncated": "Bearer " + testTaskRecoveryToken[:16], "wrong_scheme": "Token " + testTaskRecoveryToken} {
		for _, route := range routes {
			request := recoveryRequest(t, route.method, route.url, "", closureBody(row, false))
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
	if state := taskState(t, server, taskID); state != "PLANNED" {
		t.Fatalf("unauthorized caller changed the task to %s", state)
	}
}

func TestLegacyTaskClosureAPIDryRunSubmitReadBackAndNoRetry(t *testing.T) {
	t.Parallel()
	server, _, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, _ := settledLegacyTask(t, server, dbPath)
	tasks := listLegacyTasks(t, server)
	if len(tasks) != 1 || tasks[0].Task.TaskID != taskID || !tasks[0].Closable || len(tasks[0].Task.Attempts) != 1 || tasks[0].Task.Attempts[0].Fences[0].Nonce != legacyNonce {
		t.Fatalf("tasks = %+v", tasks)
	}
	post := func(body any) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, legacyClosureURL, testTaskRecoveryToken, body))
		return recorder
	}
	dry := post(closureBody(tasks[0].Task, true))
	var plan struct {
		DryRun bool                        `json:"dry_run"`
		Plan   store.LegacyTaskClosurePlan `json:"plan"`
	}
	if dry.Code != http.StatusOK || json.Unmarshal(dry.Body.Bytes(), &plan) != nil || !plan.DryRun || plan.Plan.Outcome != store.LegacyOutcomeClosedBySettlement || len(plan.Plan.Changes) == 0 {
		t.Fatalf("dry-run = %d %s", dry.Code, dry.Body.String())
	}
	if state := taskState(t, server, taskID); state != "PLANNED" {
		t.Fatalf("dry-run wrote %s", state)
	}
	readBack := func() *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, recoveryRequest(t, http.MethodGet, legacySettlementURL+"/"+legacyCloseNonce, testTaskRecoveryToken, nil))
		return recorder
	}
	if absent := readBack(); absent.Code != http.StatusNotFound {
		t.Fatalf("read-back before submission = %d", absent.Code)
	}
	if submitted := post(closureBody(tasks[0].Task, false)); submitted.Code != http.StatusOK {
		t.Fatalf("submit = %d %s", submitted.Code, submitted.Body.String())
	}
	if state := taskState(t, server, taskID); state != "CANCELLED" {
		t.Fatalf("task = %s", state)
	}
	found := readBack()
	var receipt struct {
		Receipt store.LegacySettlementReceipt `json:"receipt"`
	}
	if found.Code != http.StatusOK || json.Unmarshal(found.Body.Bytes(), &receipt) != nil || receipt.Receipt.Kind != store.LegacyCloseTask || receipt.Receipt.Task == nil || receipt.Receipt.Task.TaskID != taskID ||
		receipt.Receipt.Outcome != store.LegacyOutcomeClosedBySettlement || receipt.Receipt.Operator != store.LegacySettlementOperator {
		t.Fatalf("read-back = %d %s", found.Code, found.Body.String())
	}
	again := post(closureBody(tasks[0].Task, false))
	var refusal map[string]string
	if again.Code != http.StatusConflict || json.Unmarshal(again.Body.Bytes(), &refusal) != nil || refusal["refusal"] != "not_planned" {
		t.Fatalf("resubmission = %d %s", again.Code, again.Body.String())
	}
	retry := httptest.NewRecorder()
	server.ServeHTTP(retry, httptest.NewRequest(http.MethodPost, "/v1/tasks/"+taskID+"/retry", bytes.NewReader(nil)))
	if retry.Code != http.StatusConflict {
		t.Fatalf("retry after closure = %d %s", retry.Code, retry.Body.String())
	}
	if state := taskState(t, server, taskID); state != "CANCELLED" {
		t.Fatalf("task after retry = %s", state)
	}
	if left := listLegacyTasks(t, server); len(left) != 0 {
		t.Fatalf("left = %+v", left)
	}
}

func TestLegacyTaskClosureAPIRefusals(t *testing.T) {
	t.Parallel()
	server, _, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, _ := settledLegacyTask(t, server, dbPath)
	row := listLegacyTasks(t, server)[0].Task
	changed := row
	changed.Attempts = append([]store.LegacyTaskAttempt(nil), row.Attempts...)
	changed.Attempts[0].State = "CANCELLED"
	mismatch := row
	mismatch.Attempts = []store.LegacyTaskAttempt{row.Attempts[0]}
	mismatch.Attempts[0].Fences = []store.LegacyTaskFence{row.Attempts[0].Fences[0]}
	mismatch.Attempts[0].Fences[0].Nonce = "settle-other-row-000001"
	foreign := row
	foreign.TaskID = "task-missing"
	edited := row
	edited.Objective = "another objective"
	unknownField := closureBody(row, false)
	unknownField["extra"] = true
	noDryRun := closureBody(row, false)
	delete(noDryRun, "dry_run")
	noEvidence := closureBody(row, false)
	noEvidence["evidence_ref"] = " "
	usedNonce := closureBody(row, false)
	usedNonce["nonce"] = legacyNonce
	for name, c := range map[string]struct {
		body    any
		code    int
		refusal string
	}{
		"changed":        {closureBody(changed, false), http.StatusConflict, "row_changed"},
		"fence-mismatch": {closureBody(mismatch, false), http.StatusConflict, "fence_mismatch"},
		"wrong-identity": {closureBody(edited, false), http.StatusConflict, "wrong_identity"},
		"not-found":      {closureBody(foreign, false), http.StatusNotFound, "not_found"},
		"nonce-used":     {usedNonce, http.StatusConflict, "nonce_used"},
		"unknown-field":  {unknownField, http.StatusBadRequest, ""},
		"no-dry-run":     {noDryRun, http.StatusBadRequest, ""},
		"no-evidence":    {noEvidence, http.StatusBadRequest, ""},
		"two-objects":    {`{"nonce":"x"} {}`, http.StatusBadRequest, ""},
	} {
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, legacyClosureURL, testTaskRecoveryToken, c.body))
		var body map[string]string
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		if recorder.Code != c.code || body["refusal"] != c.refusal {
			t.Fatalf("%s = %d %s", name, recorder.Code, recorder.Body.String())
		}
	}
	if state := taskState(t, server, taskID); state != "PLANNED" {
		t.Fatalf("refusals changed the task to %s", state)
	}
	// A live claim on the settled attempt: refused as not fenced.
	fixture, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout%3d5000")
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	if _, err := fixture.Exec(`INSERT INTO capacity_nodes(id,vmid,generation,task_id,attempt_id,priority,state,created_at) VALUES ('claim-live',3001,'gen-new',?,?,1,'CLAIMED','2026-12-01T00:00:00Z')`, taskID, row.Attempts[0].AttemptID); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, legacyClosureURL, testTaskRecoveryToken, closureBody(row, true)))
	var body map[string]string
	_ = json.Unmarshal(recorder.Body.Bytes(), &body)
	if recorder.Code != http.StatusConflict || body["refusal"] != "not_fenced" {
		t.Fatalf("unfenced = %d %s", recorder.Code, recorder.Body.String())
	}
	if state := taskState(t, server, taskID); state != "PLANNED" {
		t.Fatalf("unfenced refusal changed the task to %s", state)
	}
}
