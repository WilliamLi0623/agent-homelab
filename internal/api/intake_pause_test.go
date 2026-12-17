package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionaccount"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionthread"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

const intakePausedBody = "{\"error\":\"intake_paused\"}\n"

// intakeFixture is a Controller with every task-side route configured and a
// task in each state the work-creating routes need.
type intakeFixture struct {
	server     *Server
	db         *store.Store
	dispatcher *fakeDispatcher
	sender     *fakeAttemptMessageSender
	completer  *fakeCompleter
	// running has a CREATED attempt for dispatch, turns and messages.
	running, runningAttempt string
	// fresh has no attempt; cancelled can be retried.
	fresh, cancelled string
}

func newIntakeFixture(t *testing.T) *intakeFixture {
	t.Helper()
	ctx := context.Background()
	database, err := store.Open(filepath.Join(t.TempDir(), "intake.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	f := &intakeFixture{db: database, dispatcher: &fakeDispatcher{}, sender: &fakeAttemptMessageSender{}, completer: &fakeCompleter{}}
	create := func(id string) string {
		task, _, err := database.CreateTask(ctx, domain.NewTask(id, "owner/repository", "main", "objective "+id, "fixture-"+id))
		if err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	f.running = create("task-intake-running")
	_, attempt, err := database.StartAttempt(ctx, f.running, "worker")
	if err != nil {
		t.Fatal(err)
	}
	f.runningAttempt = attempt.ID
	f.fresh = create("task-intake-fresh")
	f.cancelled = create("task-intake-cancelled")
	if _, err := database.CancelTask(ctx, f.cancelled); err != nil {
		t.Fatal(err)
	}
	f.server = f.newServer(t)
	return f
}

// newServer builds another Controller front end over the same store, as a
// restarted or second process would see it.
func (f *intakeFixture) newServer(t *testing.T) *Server {
	t.Helper()
	server := NewServerWithRoutingStateToken(f.db, f.dispatcher, f.completer, &fakeReleaseReconciler{store: f.db}, f.sender, testRoutingToken)
	if err := server.EnableTaskCancellation(apiCancellationStore{f.db}); err != nil {
		t.Fatal(err)
	}
	if err := server.EnableTaskRecoveryOperator(testTaskRecoveryToken); err != nil {
		t.Fatal(err)
	}
	return server
}

type intakeRequest struct {
	name, method, path, body string
	// created is the status a normal (not paused) Controller returns.
	created int
}

func (f *intakeFixture) workCreatingRequests() []intakeRequest {
	return []intakeRequest{
		{"submit task", "POST", "/v1/tasks", `{"repository":"owner/repository","base_ref":"main","objective":"new work","idempotency_key":"paused-key"}`, http.StatusCreated},
		{"append message", "POST", "/v1/tasks/" + f.running + "/messages", `{"body":"hello"}`, http.StatusCreated},
		{"start attempt", "POST", "/v1/tasks/" + f.fresh + "/attempts", `{}`, http.StatusCreated},
		{"dispatch", "POST", "/v1/tasks/" + f.running + "/dispatch", `{"attempt_id":"` + f.runningAttempt + `","prompt":"run","validation_command":["true"]}`, http.StatusAccepted},
		{"retry", "POST", "/v1/tasks/" + f.cancelled + "/retry", `{}`, http.StatusCreated},
		{"continue turn", "POST", "/v1/tasks/" + f.running + "/turns", `{"attempt_id":"` + f.runningAttempt + `","body":"continue","idempotency_key":"turn-key"}`, http.StatusAccepted},
	}
}

func serve(server *Server, method, path, body, token string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, request)
	return recorder
}

// intakeSnapshot is every durable effect a work-creating route could have.
type intakeSnapshot struct {
	Tasks    int
	Attempts map[string]int
	Messages int
	Events   map[string]int
	Specs    int
}

func (f *intakeFixture) snapshot(t *testing.T) intakeSnapshot {
	t.Helper()
	ctx := context.Background()
	tasks, err := f.db.ListTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snap := intakeSnapshot{Tasks: len(tasks), Attempts: map[string]int{}, Events: map[string]int{}}
	for _, task := range tasks {
		attempts, err := f.db.ListAttempts(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		snap.Attempts[task.ID] = len(attempts)
		events, err := f.db.ListTaskEvents(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		snap.Events[task.ID] = len(events)
	}
	messages, err := f.db.ListTaskMessages(ctx, f.running)
	if err != nil {
		t.Fatal(err)
	}
	snap.Messages = len(messages)
	specs, err := f.db.ListPendingAttemptExecutionSpecs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snap.Specs = len(specs)
	return snap
}

func TestIntakeOpenAcceptsEveryWorkCreatingRoute(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	before := f.snapshot(t)
	for _, request := range f.workCreatingRequests() {
		recorder := serve(f.server, request.method, request.path, request.body, "")
		if recorder.Code != request.created {
			t.Fatalf("%s: status=%d body=%s, want %d", request.name, recorder.Code, recorder.Body.String(), request.created)
		}
	}
	after := f.snapshot(t)
	if after.Tasks != before.Tasks+1 || after.Messages <= before.Messages || after.Specs != before.Specs+1 || after.Attempts[f.fresh] != 1 || after.Attempts[f.cancelled] != 1 {
		t.Fatalf("open intake effects before=%+v after=%+v", before, after)
	}
	if len(f.dispatcher.requests) != 1 || len(f.sender.calls) != 1 {
		t.Fatalf("open intake dispatched=%d delivered=%d, want 1/1", len(f.dispatcher.requests), len(f.sender.calls))
	}
	if f.server.IntakePaused() {
		t.Fatal("intake paused without configuration")
	}
}

func TestIntakePausedRefusesEveryWorkCreatingRouteWithoutState(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	f.server.PauseIntake()
	before := f.snapshot(t)
	for _, request := range f.workCreatingRequests() {
		recorder := serve(f.server, request.method, request.path, request.body, "")
		if recorder.Code != http.StatusServiceUnavailable || recorder.Body.String() != intakePausedBody {
			t.Fatalf("%s: status=%d body=%q, want 503 %q", request.name, recorder.Code, recorder.Body.String(), intakePausedBody)
		}
		if recorder.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: refusal is cacheable", request.name)
		}
	}
	if after := f.snapshot(t); !reflect.DeepEqual(after, before) {
		t.Fatalf("paused intake wrote state\nbefore=%+v\nafter=%+v", before, after)
	}
	if len(f.dispatcher.requests) != 0 || len(f.sender.calls) != 0 {
		t.Fatalf("paused intake dispatched=%d delivered=%d", len(f.dispatcher.requests), len(f.sender.calls))
	}
	if _, err := f.db.GetAttemptExecutionSpec(context.Background(), f.running, f.runningAttempt); !errors.Is(err, store.ErrExecutionSpecNotFound) {
		t.Fatalf("paused dispatch recorded an execution spec: %v", err)
	}

	// No idempotency record was consumed: an open Controller on the same
	// store treats the same keys as new requests, not as replays/conflicts.
	open := f.newServer(t)
	changed := serve(open, "POST", "/v1/tasks", `{"repository":"owner/repository","base_ref":"main","objective":"different work","idempotency_key":"paused-key"}`, "")
	if changed.Code != http.StatusCreated {
		t.Fatalf("paused submission consumed its idempotency key: %d %s", changed.Code, changed.Body.String())
	}
	turn := serve(open, "POST", "/v1/tasks/"+f.running+"/turns", `{"attempt_id":"`+f.runningAttempt+`","body":"other body","idempotency_key":"turn-key"}`, "")
	var continuation continuationResponse
	if turn.Code != http.StatusAccepted || json.Unmarshal(turn.Body.Bytes(), &continuation) != nil || continuation.State != store.ContinuationDelivered || len(f.sender.calls) != 1 {
		t.Fatalf("paused turn consumed its idempotency key: %d %s calls=%v", turn.Code, turn.Body.String(), f.sender.calls)
	}
}

func TestIntakePausedKeepsReadCancellationCompletionAndRecoveryRoutes(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	f.server.PauseIntake()
	for _, path := range []string{"/v1/tasks", "/v1/tasks/" + f.running, "/v1/tasks/" + f.running + "/attempts", "/v1/tasks/" + f.running + "/messages", "/v1/tasks/" + f.running + "/events"} {
		if recorder := serve(f.server, "GET", path, "", ""); recorder.Code != http.StatusOK {
			t.Fatalf("GET %s while paused = %d", path, recorder.Code)
		}
	}
	health := serve(f.server, "GET", "/v1/health", "", "")
	if health.Code != http.StatusOK || health.Body.String() != "{\"intake\":\"paused\",\"status\":\"ok\"}\n" {
		t.Fatalf("health while paused = %d %s", health.Code, health.Body.String())
	}
	var status statusResponse
	if recorder := serve(f.server, "GET", "/v1/status", "", ""); recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &status) != nil || !status.IntakePaused || status.Controller != "ok" {
		t.Fatalf("status while paused = %d %s", recorder.Code, recorder.Body.String())
	}

	// Cancellation keeps working (it reduces exposure).
	if recorder := serve(f.server, "POST", "/v1/tasks/"+f.fresh+"/cancellations", `{"idempotency_key":"paused-cancel"}`, ""); recorder.Code != http.StatusOK && recorder.Code != http.StatusAccepted {
		t.Fatalf("cancellation while paused = %d %s", recorder.Code, recorder.Body.String())
	}
	if task, err := f.db.GetTask(context.Background(), f.fresh); err != nil || task.State != domain.TaskCancelled {
		t.Fatalf("cancelled task while paused = %+v %v", task, err)
	}

	// Completion collects existing work and releases its capacity.
	f.completer.record = store.CompletionRecord{ID: "completion-paused", TaskID: f.running, AttemptID: f.runningAttempt}
	if recorder := serve(f.server, "POST", "/v1/tasks/"+f.running+"/attempts/"+f.runningAttempt+"/complete", `{"validation_command":["true"]}`, ""); recorder.Code != http.StatusOK || f.completer.input.AttemptID != f.runningAttempt {
		t.Fatalf("completion while paused = %d %s", recorder.Code, recorder.Body.String())
	}

	// Routing-state publication only affects future attempts, which are refused.
	routing, _ := json.Marshal(map[string]any{"mode": "normal", "observed_at": time.Now().UTC().Format(time.RFC3339Nano), "generation": 7})
	if recorder := serve(f.server, "POST", "/internal/v1/routing-state", string(routing), testRoutingToken); recorder.Code != http.StatusOK {
		t.Fatalf("routing state while paused = %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestIntakePausedKeepsLegacySettlementRoutes(t *testing.T) {
	t.Parallel()
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	markAttemptUnknown(t, dbPath, taskID, attemptID)
	releaseTask, releaseAttempt := createKeyedTaskAndAttempt(t, server, "request-paused-release")
	createReleaseFixtureFor(t, database, releaseTask, releaseAttempt)
	server.PauseIntake()

	observe := httptest.NewRecorder()
	server.ServeHTTP(observe, recoveryRequest(t, http.MethodGet, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/recovery", testTaskRecoveryToken, nil))
	if observe.Code != http.StatusOK || !strings.Contains(observe.Body.String(), `"attempt_state":"UNKNOWN"`) {
		t.Fatalf("recovery observation while paused = %d %s", observe.Code, observe.Body.String())
	}
	settle := httptest.NewRecorder()
	server.ServeHTTP(settle, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/reconcile", testTaskRecoveryToken, echoedReconcileBody(taskID, attemptID, "EXECUTION_FAILED")))
	if settle.Code != http.StatusOK {
		t.Fatalf("attempt settlement while paused = %d %s", settle.Code, settle.Body.String())
	}
	if attempt, err := database.GetAttempt(context.Background(), taskID, attemptID); err != nil || attempt.State != domain.AttemptExecutionFailed {
		t.Fatalf("settled attempt while paused = %+v %v", attempt, err)
	}
	release := httptest.NewRecorder()
	body := releaseBodyFor(t, database, releaseTask, releaseAttempt, "paused-nonce", func(b map[string]any) { b["resolution"] = "effect_observed" })
	server.ServeHTTP(release, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+releaseTask+"/attempts/"+releaseAttempt+"/release/reconcile", testTaskRecoveryToken, body))
	if release.Code != http.StatusOK {
		t.Fatalf("release settlement while paused = %d %s", release.Code, release.Body.String())
	}
	// Settling UNKNOWN does not reopen work: a retry is still refused.
	if retry := serve(server, "POST", "/v1/tasks/"+taskID+"/retry", `{}`, ""); retry.Code != http.StatusServiceUnavailable || retry.Body.String() != intakePausedBody {
		t.Fatalf("retry after settlement while paused = %d %s", retry.Code, retry.Body.String())
	}
}

func TestIntakePauseChecksAuthenticationFirst(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	token := strings.Repeat("b", 43)
	if err := f.server.EnableRequestAuth(requestAuthFixture(t, token, "read"), nil); err != nil {
		t.Fatal(err)
	}
	f.server.PauseIntake()
	if recorder := serve(f.server, "POST", "/v1/tasks", `{}`, ""); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated paused submission = %d, want 401", recorder.Code)
	}
	if recorder := serve(f.server, "POST", "/v1/tasks", `{}`, token); recorder.Code != http.StatusForbidden {
		t.Fatalf("read-only principal paused submission = %d, want 403", recorder.Code)
	}
	if recorder := serve(f.server, "GET", "/v1/health", "", ""); recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"intake":"paused"`) {
		t.Fatalf("public health while paused = %d %s", recorder.Code, recorder.Body.String())
	}
}

// TestIntakeRouteClassificationIsExact pins which routes the pause gates. A
// new mutating route must be classified here: gated (it creates or starts
// work) or deliberately left open (it observes, settles, cancels or
// releases).
func TestIntakeRouteClassificationIsExact(t *testing.T) {
	t.Parallel()
	gated := []string{
		"POST /v1/tasks",
		"POST /v1/tasks/{id}/messages",
		"POST /v1/tasks/{id}/turns",
		"POST /v1/tasks/{id}/attempts",
		"POST /v1/tasks/{id}/dispatch",
		"POST /v1/tasks/{id}/retry",
		"POST /internal/v1/session-runtimes",
		"POST /internal/v1/session-runtimes/{session}/{epoch}/resume",
		"POST /internal/v1/session-runtimes/{session}/{epoch}/replace",
		"POST /internal/v1/session-runtimes/{session}/{epoch}/account/login",
		"POST /internal/v1/session-runtimes/{session}/{epoch}/thread",
	}
	open := map[string]bool{
		"POST /v1/tasks/{id}/cancel":                                            true,
		"POST /v1/tasks/{id}/cancellations":                                     true,
		"POST /v1/tasks/{id}/attempts/{attemptID}/complete":                     true,
		"POST /v1/tasks/{id}/attempts/{attemptID}/reconcile":                    true,
		"POST /v1/tasks/{id}/attempts/{attemptID}/release/reconcile":            true,
		"POST /internal/v1/routing-state":                                       true,
		"POST /internal/v1/session-runtimes/{session}/{epoch}/stop":             true,
		"POST /internal/v1/session-runtimes/{session}/{epoch}/delete":           true,
		"POST /internal/v1/session-runtimes/{session}/{epoch}/reconcile":        true,
		"POST /internal/v1/session-runtimes/{session}/{epoch}/thread/reconcile": true,
		// Legacy UNKNOWN settlement and closure record settlement of existing
		// rows and create no work (their GET list/read-back routes are open
		// as read-only routes).
		"POST /v1/recovery/legacy-unknown/settlements": true,
		"POST /v1/recovery/legacy-unknown/closures":    true,
	}
	s := allAuthRoutes(t)
	got := s.IntakeRoutes()
	sort.Strings(got)
	sort.Strings(gated)
	if !reflect.DeepEqual(got, gated) {
		t.Fatalf("intake routes\ngot=%v\nwant=%v", got, gated)
	}
	isGated := map[string]bool{}
	for _, pattern := range gated {
		isGated[pattern] = true
	}
	for _, route := range s.Routes() {
		if strings.HasPrefix(route.Pattern, "GET ") {
			if isGated[route.Pattern] {
				t.Errorf("read-only route gated: %s", route.Pattern)
			}
			continue
		}
		if isGated[route.Pattern] == open[route.Pattern] {
			t.Errorf("mutating route %s is not classified exactly once (gated=%v open=%v)", route.Pattern, isGated[route.Pattern], open[route.Pattern])
		}
	}
	registered := map[string]bool{}
	for _, route := range s.Routes() {
		registered[route.Pattern] = true
	}
	for _, pattern := range []string{
		"GET /v1/recovery/legacy-unknown",
		"POST /v1/recovery/legacy-unknown/settlements",
		"GET /v1/recovery/legacy-unknown/settlements/{nonce}",
		"GET /v1/recovery/legacy-unknown/tasks",
		"POST /v1/recovery/legacy-unknown/closures",
	} {
		if !registered[pattern] || isGated[pattern] {
			t.Errorf("legacy settlement route %s registered=%v gated=%v, want registered and open", pattern, registered[pattern], isGated[pattern])
		}
	}
	snapshot := s.IntakeRoutes()
	snapshot[0] = "changed"
	if s.IntakeRoutes()[0] == "changed" {
		t.Fatal("IntakeRoutes exposed mutable state")
	}
}

func TestIntakeRouteRequiresAuthenticatedClass(t *testing.T) {
	t.Parallel()
	for _, class := range []authClass{authPublic, authRoutingState, authTaskRecovery} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("intake route accepted class %q", class)
				}
			}()
			NewServer(nil).intakeRoute("POST /new-intake", class, "", func(http.ResponseWriter, *http.Request) {})
		}()
	}
}

type countingSessionThread struct {
	fakeSessionThread
	starts int
}

func (c *countingSessionThread) StartThread(ctx context.Context, sessionID, epochID string) (sessionthread.Thread, error) {
	c.starts++
	return c.fakeSessionThread.StartThread(ctx, sessionID, epochID)
}

type countingSessionAccount struct {
	fakeSessionAccount
	logins int
}

func (c *countingSessionAccount) StartLogin(ctx context.Context, sessionID, epochID string) (sessionaccount.Challenge, error) {
	c.logins++
	return c.fakeSessionAccount.StartLogin(ctx, sessionID, epochID)
}

func TestIntakePausedRefusesSessionProvisioningWithoutEffect(t *testing.T) {
	t.Parallel()
	runtime := &operatorFakeRuntime{}
	server, database := newSessionOperatorServer(t, runtime)
	thread := &countingSessionThread{}
	account := &countingSessionAccount{}
	if err := server.EnableSessionAccountOperator(account); err != nil {
		t.Fatal(err)
	}
	if err := server.EnableSessionThreadOperator(thread); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// An existing runtime, stopped before the pause.
	existing := createRuntimeBody()
	existing["session_id"], existing["epoch_id"], existing["binding_id"] = "session-old", "epoch-old", "binding-old"
	if recorder, _ := operatorRequest(t, server, ctx, http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, existing); recorder.Code != http.StatusOK {
		t.Fatalf("pre-pause create = %d", recorder.Code)
	}
	oldBase := "/internal/v1/session-runtimes/session-old/epoch-old"
	if recorder, _ := operatorRequest(t, server, ctx, http.MethodPost, oldBase+"/stop", testSessionOperatorToken, nil); recorder.Code != http.StatusOK {
		t.Fatalf("pre-pause stop = %d", recorder.Code)
	}
	server.PauseIntake()
	callsBefore := append([]string(nil), runtime.calls...)

	// An unauthenticated caller is still refused by authentication first.
	if recorder, _ := operatorRequest(t, server, ctx, http.MethodPost, "/internal/v1/session-runtimes", "", createRuntimeBody()); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated paused create = %d, want 401", recorder.Code)
	}
	for _, request := range []struct {
		path string
		body any
	}{
		{"/internal/v1/session-runtimes", createRuntimeBody()},
		{oldBase + "/resume", nil},
		{oldBase + "/replace", map[string]string{"generation": "gen-2"}},
		{oldBase + "/account/login", nil},
		{oldBase + "/thread", nil},
	} {
		recorder, _ := operatorRequest(t, server, ctx, http.MethodPost, request.path, testSessionOperatorToken, request.body)
		if recorder.Code != http.StatusServiceUnavailable || recorder.Body.String() != intakePausedBody {
			t.Fatalf("paused %s = %d %q", request.path, recorder.Code, recorder.Body.String())
		}
	}
	if !reflect.DeepEqual(runtime.calls, callsBefore) || thread.starts != 0 || account.logins != 0 {
		t.Fatalf("paused Session routes reached a backend: calls %v -> %v, thread starts=%d logins=%d", callsBefore, runtime.calls, thread.starts, account.logins)
	}
	if _, err := database.GetSession(ctx, "session-a"); !errors.Is(err, store.ErrSessionNotFound) {
		t.Fatalf("paused create persisted a Session: %v", err)
	}
	recorder, body := operatorRequest(t, server, ctx, http.MethodGet, oldBase, testSessionOperatorToken, nil)
	if recorder.Code != http.StatusOK || runtimeField(t, body, "state") != "STOPPED" || runtimeField(t, body, "generation") != "gen-1" {
		t.Fatalf("paused resume/replace changed the runtime: %d %v", recorder.Code, body)
	}
}

func TestIntakePausedKeepsSessionTeardownAndObservation(t *testing.T) {
	t.Parallel()
	runtime := &operatorFakeRuntime{}
	server, _ := newSessionOperatorServer(t, runtime)
	thread := &countingSessionThread{}
	account := &countingSessionAccount{}
	if err := server.EnableSessionAccountOperator(account); err != nil {
		t.Fatal(err)
	}
	if err := server.EnableSessionThreadOperator(thread); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if recorder, _ := operatorRequest(t, server, ctx, http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, createRuntimeBody()); recorder.Code != http.StatusOK {
		t.Fatalf("pre-pause create = %d", recorder.Code)
	}
	server.PauseIntake()
	base := "/internal/v1/session-runtimes/session-a/epoch-a"
	for _, step := range []struct {
		method, path string
		body         any
		want         int
	}{
		{http.MethodGet, base, nil, http.StatusOK},
		{http.MethodGet, base + "/account", nil, http.StatusOK},
		{http.MethodGet, base + "/thread", nil, http.StatusOK},
		{http.MethodPost, base + "/thread/reconcile", nil, http.StatusOK},
		// Nothing is pending, so read-only reconcile answers 409 as it would
		// when open; it is not refused as intake.
		{http.MethodPost, base + "/reconcile", nil, http.StatusConflict},
		{http.MethodPost, base + "/stop", nil, http.StatusOK},
		{http.MethodPost, base + "/delete", map[string]bool{"discard_workspace": true}, http.StatusOK},
	} {
		recorder, _ := operatorRequest(t, server, ctx, step.method, step.path, testSessionOperatorToken, step.body)
		if recorder.Code != step.want {
			t.Fatalf("paused %s %s = %d %s", step.method, step.path, recorder.Code, recorder.Body.String())
		}
	}
	recorder, body := operatorRequest(t, server, ctx, http.MethodGet, base, testSessionOperatorToken, nil)
	if recorder.Code != http.StatusOK || runtimeField(t, body, "state") != "DELETED" {
		t.Fatalf("teardown while paused = %d %v", recorder.Code, body)
	}
	if runtime.count("clone") != 1 || thread.starts != 0 || account.logins != 0 {
		t.Fatalf("teardown while paused started work: clones=%d starts=%d logins=%d", runtime.count("clone"), thread.starts, account.logins)
	}
}
