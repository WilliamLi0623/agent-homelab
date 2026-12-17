package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// legacyWork is every durable effect that would mean new work: tasks,
// attempts per task and pending execution specs.
type legacyWork struct {
	Tasks    int
	Attempts map[string]int
	Specs    int
}

func legacyWorkSnapshot(t *testing.T, database *store.Store) legacyWork {
	t.Helper()
	ctx := context.Background()
	tasks, err := database.ListTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snap := legacyWork{Tasks: len(tasks), Attempts: map[string]int{}}
	for _, task := range tasks {
		attempts, err := database.ListAttempts(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		snap.Attempts[task.ID] = len(attempts)
	}
	specs, err := database.ListPendingAttemptExecutionSpecs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snap.Specs = len(specs)
	return snap
}

func postLegacy(t *testing.T, server *Server, url string, body any) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, body))
	return recorder
}

func getLegacy(t *testing.T, server *Server, url string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodGet, url, testTaskRecoveryToken, nil))
	return recorder
}

// TestIntakePausedKeepsLegacyUnknownSettlementAndClosureRoutes runs the whole
// runbook sequence (list, dry-run, submit, read-back for a settlement and then
// for the task closure) on a paused Controller. Every route answers as on an
// open Controller and none of them creates a task, an attempt or an execution
// spec; work-creating routes stay refused afterwards.
func TestIntakePausedKeepsLegacyUnknownSettlementAndClosureRoutes(t *testing.T) {
	t.Parallel()
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	handle := seedLegacyHandle(t, dbPath, attemptID)
	server.PauseIntake()
	if !server.IntakePaused() {
		t.Fatal("intake not paused")
	}
	before := legacyWorkSnapshot(t, database)

	rows := listLegacyRows(t, server)
	if len(rows) != 1 || rows[0].RowID != handle {
		t.Fatalf("paused list = %+v", rows)
	}
	if dry := postLegacy(t, server, legacySettlementURL, legacyBody(rows[0], true)); dry.Code != http.StatusOK || !strings.Contains(dry.Body.String(), `"dry_run":true`) {
		t.Fatalf("paused settlement dry-run = %d %s", dry.Code, dry.Body.String())
	}
	if state := handleState(t, dbPath, handle); state != "UNKNOWN" {
		t.Fatalf("paused dry-run wrote %s", state)
	}
	if absent := getLegacy(t, server, legacySettlementURL+"/"+legacyNonce); absent.Code != http.StatusNotFound {
		t.Fatalf("paused read-back before submit = %d %s", absent.Code, absent.Body.String())
	}
	if submitted := postLegacy(t, server, legacySettlementURL, legacyBody(rows[0], false)); submitted.Code != http.StatusOK {
		t.Fatalf("paused settlement submit = %d %s", submitted.Code, submitted.Body.String())
	}
	if found := getLegacy(t, server, legacySettlementURL+"/"+legacyNonce); found.Code != http.StatusOK || !strings.Contains(found.Body.String(), `"receipt"`) {
		t.Fatalf("paused settlement read-back = %d %s", found.Code, found.Body.String())
	}
	if state := handleState(t, dbPath, handle); state != store.ExecutionHandleReleased {
		t.Fatalf("paused settlement handle = %s", state)
	}

	tasks := listLegacyTasks(t, server)
	if len(tasks) != 1 || tasks[0].Task.TaskID != taskID || !tasks[0].Closable {
		t.Fatalf("paused task list = %+v", tasks)
	}
	if dry := postLegacy(t, server, legacyClosureURL, closureBody(tasks[0].Task, true)); dry.Code != http.StatusOK || !strings.Contains(dry.Body.String(), `"dry_run":true`) {
		t.Fatalf("paused closure dry-run = %d %s", dry.Code, dry.Body.String())
	}
	if state := taskState(t, server, taskID); state != "PLANNED" {
		t.Fatalf("paused closure dry-run wrote %s", state)
	}
	if absent := getLegacy(t, server, legacySettlementURL+"/"+legacyCloseNonce); absent.Code != http.StatusNotFound {
		t.Fatalf("paused closure read-back before submit = %d", absent.Code)
	}
	if submitted := postLegacy(t, server, legacyClosureURL, closureBody(tasks[0].Task, false)); submitted.Code != http.StatusOK {
		t.Fatalf("paused closure submit = %d %s", submitted.Code, submitted.Body.String())
	}
	if found := getLegacy(t, server, legacySettlementURL+"/"+legacyCloseNonce); found.Code != http.StatusOK || !strings.Contains(found.Body.String(), store.LegacyCloseTask) {
		t.Fatalf("paused closure read-back = %d %s", found.Code, found.Body.String())
	}
	if state := taskState(t, server, taskID); state != "CANCELLED" {
		t.Fatalf("paused closure task = %s", state)
	}

	if after := legacyWorkSnapshot(t, database); !reflect.DeepEqual(after, before) {
		t.Fatalf("legacy routes created work while paused\nbefore=%+v\nafter=%+v", before, after)
	}
	for _, request := range []struct{ path, body string }{
		{"/v1/tasks", `{"repository":"owner/repository","base_ref":"main","objective":"new","idempotency_key":"after-legacy"}`},
		{"/v1/tasks/" + taskID + "/retry", `{}`},
	} {
		if recorder := serve(server, "POST", request.path, request.body, ""); recorder.Code != http.StatusServiceUnavailable || recorder.Body.String() != intakePausedBody {
			t.Fatalf("POST %s after legacy routes while paused = %d %s", request.path, recorder.Code, recorder.Body.String())
		}
	}
}

// TestLegacyRoutesUseTheStrictRequestDecoder pins the gateway-audit body rules
// on both legacy POST routes: a runbook-shaped body is accepted; trailing
// data, a case-folded or duplicate name, a top-level null, an unknown nested
// field and a non-object are refused with 400; an oversized body with 413.
// None of the refusals changes the row.
func TestLegacyRoutesUseTheStrictRequestDecoder(t *testing.T) {
	t.Parallel()
	server, _, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	_, attemptID := createTaskAndAttempt(t, server)
	handle := seedLegacyHandle(t, dbPath, attemptID)
	row := listLegacyRows(t, server)[0]
	encode := func(body map[string]any) string {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	valid := encode(legacyBody(row, true))
	rowJSON, _ := json.Marshal(row)
	nested := strings.Replace(valid, string(rowJSON), strings.TrimSuffix(string(rowJSON), "}")+`,"extra":1}`, 1)
	if nested == valid {
		t.Fatal("nested fixture not built")
	}
	cases := map[string]struct {
		body string
		code int
	}{
		"trailing-object":  {valid + " {}", http.StatusBadRequest},
		"trailing-garbage": {valid + " x", http.StatusBadRequest},
		"case-folded":      {strings.Replace(valid, `"dry_run"`, `"Dry_Run"`, 1), http.StatusBadRequest},
		"duplicate":        {strings.Replace(valid, `"dry_run":true`, `"dry_run":true,"dry_run":false`, 1), http.StatusBadRequest},
		"null-nonce":       {strings.Replace(valid, `"nonce":"`+legacyNonce+`"`, `"nonce":null`, 1), http.StatusBadRequest},
		"null-dry-run":     {strings.Replace(valid, `"dry_run":true`, `"dry_run":null`, 1), http.StatusBadRequest},
		"nested-unknown":   {nested, http.StatusBadRequest},
		"array":            {"[" + valid + "]", http.StatusBadRequest},
		"empty":            {"", http.StatusBadRequest},
		"oversized":        {strings.TrimSuffix(valid, "}") + `,"pad":"` + strings.Repeat("a", legacyRequestLimit) + `"}`, http.StatusRequestEntityTooLarge},
	}
	for _, url := range []string{legacySettlementURL, legacyClosureURL} {
		for name, c := range cases {
			if recorder := postLegacy(t, server, url, c.body); recorder.Code != c.code {
				t.Fatalf("%s %s = %d %s, want %d", url, name, recorder.Code, recorder.Body.String(), c.code)
			}
		}
	}
	if state := handleState(t, dbPath, handle); state != "UNKNOWN" {
		t.Fatalf("refused bodies changed the handle to %s", state)
	}
	// The runbook's step.json shape (exact names, dry_run stated) still works.
	if recorder := postLegacy(t, server, legacySettlementURL, valid); recorder.Code != http.StatusOK {
		t.Fatalf("runbook-shaped dry-run = %d %s", recorder.Code, recorder.Body.String())
	}
}
