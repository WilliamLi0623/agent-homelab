package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionruntime"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// A cancellation receipt is proof for this request only when it carries the
// caller's idempotency key: task/attempt equality alone cannot attribute it.
func TestCancellationReceiptBindsCallerKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		state    string
		terminal bool
		status   int
	}{
		{"requested", "REQUESTED", false, http.StatusAccepted},
		{"settled", "SETTLED", true, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t)
			id := createTestTask(t, s)
			spy := &apiCancellationSpy{}
			if err := s.EnableTaskCancellation(spy); err != nil {
				t.Fatal(err)
			}
			for _, foreign := range []string{"", "other-key"} {
				spy.result = store.ExecutionMaintenance{ID: "cancel-1", TaskID: id, RequestKey: foreign, Outcome: "CANCELLED", State: tc.state, CleanupState: "PENDING", TerminalRecorded: tc.terminal}
				code, body := cancellationCall(t, s, id, "cancellations", `{"idempotency_key":"caller-key"}`)
				if code != http.StatusServiceUnavailable || body["cancellation"] != nil {
					t.Fatalf("receipt with request key %q accepted: %d %v", foreign, code, body)
				}
			}
			spy.result = store.ExecutionMaintenance{ID: "cancel-1", TaskID: id, RequestKey: "caller-key", Outcome: "CANCELLED", State: tc.state, CleanupState: "PENDING", TerminalRecorded: tc.terminal}
			code, body := cancellationCall(t, s, id, "cancellations", `{"idempotency_key":"caller-key"}`)
			var receipt struct {
				IdempotencyKey string `json:"idempotency_key"`
			}
			if code != tc.status || json.Unmarshal(body["cancellation"], &receipt) != nil || receipt.IdempotencyKey != "caller-key" {
				t.Fatalf("matching receipt = %d %s, want %d with the caller key", code, body["cancellation"], tc.status)
			}
			// Without a caller key the receipt names the key the Controller
			// recorded; nothing is synthesized from the request.
			spy.result.RequestKey = "compat-attempt"
			code, body = cancellationCall(t, s, id, "cancellations", `{}`)
			if code != tc.status || json.Unmarshal(body["cancellation"], &receipt) != nil || receipt.IdempotencyKey != "compat-attempt" {
				t.Fatalf("keyless receipt = %d %s", code, body["cancellation"])
			}
		})
	}
}

// End to end with the real store: the replayed receipt carries the key.
func TestCancellationReceiptCarriesStoredKey(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	id := createTestTask(t, s)
	if err := s.EnableTaskCancellation(apiCancellationStore{s.store}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		code, body := cancellationCall(t, s, id, "cancellations", `{"idempotency_key":"cold-key"}`)
		if code != http.StatusOK || !strings.Contains(string(body["cancellation"]), `"idempotency_key":"cold-key"`) {
			t.Fatalf("receipt %d = %d %s", i, code, body["cancellation"])
		}
	}
}

func stoppedOperatorRuntime(t *testing.T) (*Server, *operatorFakeRuntime, string) {
	t.Helper()
	runtime := &operatorFakeRuntime{}
	server, _ := newSessionOperatorServer(t, runtime)
	ctx := context.Background()
	if recorder, body := operatorRequest(t, server, ctx, http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, createRuntimeBody()); recorder.Code != http.StatusOK {
		t.Fatalf("create = %d %v", recorder.Code, body)
	}
	base := "/internal/v1/session-runtimes/session-a/epoch-a"
	if recorder, _ := operatorRequest(t, server, ctx, http.MethodPost, base+"/stop", testSessionOperatorToken, nil); recorder.Code != http.StatusOK {
		t.Fatalf("stop = %d", recorder.Code)
	}
	return server, runtime, base
}

// Destruction needs one unambiguous, explicitly typed opt-in.
func TestSessionDeleteRequiresUnambiguousConfirmation(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"discard_workspace":true,"discard_workspace":null}`,
		`{"discard_workspace":false,"Discard_Workspace":true}`,
		`{"discard_workspace":true,"discard_workspace":true}`,
		`{"Discard_Workspace":true}`,
		`{"DISCARD_WORKSPACE":true}`,
		`{"discard_workspace":null}`,
		`{"discard_workspace":"true"}`,
		`{"discard_workspace":1}`,
		`[{"discard_workspace":true}]`,
		`{"discard_workspace":true} {"discard_workspace":true}`,
	} {
		t.Run(body, func(t *testing.T) {
			server, runtime, base := stoppedOperatorRuntime(t)
			recorder, decoded := operatorRequest(t, server, context.Background(), http.MethodPost, base+"/delete", testSessionOperatorToken, body)
			if recorder.Code != http.StatusBadRequest || runtime.count("delete") != 0 {
				t.Fatalf("ambiguous delete = %d %v deletes=%d, want 400 before any effect", recorder.Code, decoded, runtime.count("delete"))
			}
			recorder, decoded = operatorRequest(t, server, context.Background(), http.MethodGet, base, testSessionOperatorToken, nil)
			if recorder.Code != http.StatusOK || runtimeField(t, decoded, "state") != "STOPPED" {
				t.Fatalf("state after refusal = %d %v", recorder.Code, decoded)
			}
		})
	}
	server, runtime, base := stoppedOperatorRuntime(t)
	recorder, decoded := operatorRequest(t, server, context.Background(), http.MethodPost, base+"/delete", testSessionOperatorToken, `{"discard_workspace":true}`)
	if recorder.Code != http.StatusOK || runtimeField(t, decoded, "state") != "DELETED" || runtime.count("delete") != 1 {
		t.Fatalf("explicit delete = %d %v", recorder.Code, decoded)
	}
}

// The operator create body is held to the same exact-name rule.
func TestSessionCreateRejectsCaseVariantFields(t *testing.T) {
	t.Parallel()
	runtime := &operatorFakeRuntime{}
	server, _ := newSessionOperatorServer(t, runtime)
	body := `{"session_id":"session-a","Session_ID":"session-b","epoch_id":"epoch-a","binding_id":"binding-a","generation":"gen-1","title":"t","backend":"codex-a","identity_id":"identity-a"}`
	if recorder, decoded := operatorRequest(t, server, context.Background(), http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, body); recorder.Code != http.StatusBadRequest || runtime.count("clone") != 0 {
		t.Fatalf("case-variant create = %d %v", recorder.Code, decoded)
	}
}

const auditPrivateUpstream = "PRIVATE-UPSTREAM-REPLY-91c2"

type upstreamFailure struct{}

func (upstreamFailure) RoundTrip(request *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusBadGateway, Status: "502 Bad Gateway", Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"message":"` + auditPrivateUpstream + `"}`)), Request: request, ProtoMajor: 1, ProtoMinor: 1}, nil
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// Upstream Session platform reply text reaches neither the caller nor the log.
func TestSessionPlatformErrorDoesNotLeakToLog(t *testing.T) {
	const token = "synthetic-session-credential-api-91c2"
	runtime, err := sessionruntime.NewProxmoxRuntime(sessionruntime.ProxmoxConfig{BaseURL: "https://pve.example.invalid", Node: "pve-node", Token: token, Client: &http.Client{Transport: upstreamFailure{}}})
	if err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(t.TempDir() + "/operator.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	manager, err := sessionruntime.NewManager(database, runtime, sessionruntime.Config{TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32})
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithRoutingStateAndRoutesAndSessionRuntime(database, nil, nil, nil, nil, testRoutingToken, modelrouter.RouteConfig{}, false, manager)
	if err := server.EnableSessionRuntimeOperator(testSessionOperatorToken); err != nil {
		t.Fatal(err)
	}
	captured := &lockedBuffer{}
	previousOutput, previousFlags := log.Writer(), log.Flags()
	log.SetOutput(captured)
	t.Cleanup(func() { log.SetOutput(previousOutput); log.SetFlags(previousFlags) })
	recorder, _ := operatorRequest(t, server, context.Background(), http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, createRuntimeBody())
	if recorder.Code < 400 {
		t.Fatalf("create against a failing platform = %d", recorder.Code)
	}
	logged := captured.String()
	if !strings.Contains(logged, "Session runtime operator create") {
		t.Fatalf("failure was not logged at all: %q", logged)
	}
	for _, surface := range []string{recorder.Body.String(), logged} {
		if strings.Contains(surface, auditPrivateUpstream) || strings.Contains(surface, token) {
			t.Fatalf("upstream text or credential disclosed: %q", surface)
		}
	}
}

func taskCount(t *testing.T, s *Server) int {
	t.Helper()
	tasks, err := s.store.ListTasks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return len(tasks)
}

// Every ordinary mutation consumes exactly one bounded JSON object with exact,
// unique field names before it changes anything.
func TestCreateRejectsTrailingAmbiguousAndOversizedBodiesBeforeMutation(t *testing.T) {
	t.Parallel()
	valid := `{"repository":"owner/repository","base_ref":"main","objective":"Fix","idempotency_key":"k-1"}`
	for name, body := range map[string]string{
		"second document":  valid + ` {"repository":"x"}`,
		"trailing garbage": valid + `]`,
		"padded tail":      valid + strings.Repeat(" ", 1<<20),
		"duplicate key":    `{"repository":"owner/repository","base_ref":"main","objective":"Fix","objective":"Other","idempotency_key":"k-1"}`,
		"case variant":     `{"repository":"owner/repository","base_ref":"main","Objective":"Fix","idempotency_key":"k-1"}`,
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/tasks", strings.NewReader(body)))
			if w.Code < 400 || w.Code >= 500 || taskCount(t, s) != 0 {
				t.Fatalf("status=%d tasks=%d, want 4xx and no task", w.Code, taskCount(t, s))
			}
			if strings.Contains(w.Body.String(), "owner/repository") || strings.Contains(w.Body.String(), "Fix") {
				t.Fatalf("error body echoes request content: %s", w.Body.String())
			}
		})
	}
	s := newTestServer(t)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/tasks", strings.NewReader(valid+"\n")))
	if w.Code != http.StatusCreated || taskCount(t, s) != 1 {
		t.Fatalf("control status=%d", w.Code)
	}
}

func TestOtherMutationsRejectTrailingDocumentsBeforeMutation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	id := createTestTask(t, s)
	post := func(path, body string) int {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return w.Code
	}
	if code := post("/v1/tasks/"+id+"/messages", `{"body":"hello"} {"body":"again"}`); code != http.StatusBadRequest {
		t.Fatalf("message with trailing document = %d", code)
	}
	if code := post("/v1/tasks/"+id+"/messages", `{"body":"hello","Body":"other"}`); code != http.StatusBadRequest {
		t.Fatalf("message with case-variant key = %d", code)
	}
	if code := post("/v1/tasks/"+id+"/messages", `{"body":"hello","extra":1}`); code != http.StatusBadRequest {
		t.Fatalf("message with unknown key = %d", code)
	}
	messages, err := s.store.ListTaskMessages(context.Background(), id)
	if err != nil || len(messages) != 0 {
		t.Fatalf("messages after refusals = %d, %v", len(messages), err)
	}
	if code := post("/v1/tasks/"+id+"/attempts", `{} {}`); code != http.StatusBadRequest {
		t.Fatalf("start attempt with trailing document = %d", code)
	}
	if code := post("/v1/tasks/"+id+"/attempts", `{"profile":"worker"}`+strings.Repeat(" ", 1<<20)); code < 400 || code >= 500 {
		t.Fatalf("start attempt with oversized tail = %d", code)
	}
	attempts, err := s.store.ListAttempts(context.Background(), id)
	if err != nil || len(attempts) != 0 {
		t.Fatalf("attempts after refusals = %d, %v", len(attempts), err)
	}
	// Positive controls: a message, and an attempt with an empty body.
	if code := post("/v1/tasks/"+id+"/messages", `{"body":"hello"}`); code != http.StatusCreated {
		t.Fatalf("message control = %d", code)
	}
	if code := post("/v1/tasks/"+id+"/attempts", ``); code != http.StatusCreated {
		t.Fatalf("attempt control = %d", code)
	}
}
