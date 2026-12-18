package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/orchestrator"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// principalAuthenticator maps a bearer token to a fixed principal.
type principalAuthenticator map[string]*Principal

func (a principalAuthenticator) AuthenticatePrincipal(request *http.Request) (*Principal, error) {
	token := strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer ")
	if principal, ok := a[token]; ok {
		return principal, nil
	}
	return nil, ErrUnauthorized
}

func (a principalAuthenticator) Authenticate(request *http.Request) error {
	_, err := a.AuthenticatePrincipal(request)
	return err
}

type spyController struct{ dispatches, messages int }

func (s *spyController) Dispatch(context.Context, orchestrator.Request) (orchestrator.Dispatch, error) {
	s.dispatches++
	return orchestrator.Dispatch{}, nil
}

func (s *spyController) SendMessageForAttempt(context.Context, string, string) error {
	s.messages++
	return nil
}

func callAs(t *testing.T, transport *Transport, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(body))
	request.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	transport.ServeHTTP(recorder, request)
	return recorder
}

func auditTransport(server *Server, auth Authenticator) (*Transport, *bytes.Buffer) {
	var buffer bytes.Buffer
	transport := NewTransport(server, auth)
	transport.Audit = log.New(&buffer, "", 0)
	return transport, &buffer
}

var allToolNames = []string{"submit_task", "start_attempt", "get_task", "get_task_by_idempotency_key", "list_tasks", "list_task_attempts", "send_message", "continue_task", "cancel_task", "retry_task", "get_task_events", "dispatch_task"}

func toolCallBody(name string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":{"task_id":"task-secret-objective"}}}`
}

func TestToolsListFilteredToPrincipalAllowlist(t *testing.T) {
	auth := principalAuthenticator{
		"hermes-token": NewPrincipal("hermes", []string{"list_tasks", "get_task", "retry_task"}),
		"admin-token":  DefaultPrincipal(),
	}
	transport, _ := auditTransport(NewServer(nil), auth)

	response := callAs(t, transport, "hermes-token", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	var body rpcResponse
	decodeJSON(t, response, &body)
	var result toolsListResult
	if err := json.Unmarshal(body.Result, &result); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, tool := range result.Tools {
		got = append(got, tool.Name)
	}
	// Server table order is preserved: get_task, list_tasks, retry_task.
	if strings.Join(got, ",") != "get_task,list_tasks,retry_task" {
		t.Fatalf("hermes tools = %v", got)
	}

	response = callAs(t, transport, "admin-token", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	decodeJSON(t, response, &body)
	if err := json.Unmarshal(body.Result, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Tools) != len(allToolNames) {
		t.Fatalf("default principal sees %d tools, want %d", len(result.Tools), len(allToolNames))
	}
}

func TestDeniedToolCallHasNoSideEffect(t *testing.T) {
	spy := &spyController{}
	// A nil store panics on any use, so a denied call that reaches tool code fails loudly.
	server := NewServerWithDispatcherAndMessageSender(nil, spy, spy)
	auth := principalAuthenticator{"hermes-token": NewPrincipal("hermes", []string{"get_task"})}
	transport, _ := auditTransport(server, auth)

	for _, name := range append(append([]string{}, allToolNames...), "not_a_tool", "GET_TASK", " get_task") {
		if name == "get_task" {
			continue
		}
		response := callAs(t, transport, "hermes-token", toolCallBody(name))
		var body rpcResponse
		decodeJSON(t, response, &body)
		if body.Error == nil {
			t.Fatalf("%q: denied call returned %s, want JSON-RPC error", name, response.Body.String())
		}
		if body.Result != nil {
			t.Fatalf("%q: denied call carried a result", name)
		}
	}
	if spy.dispatches != 0 || spy.messages != 0 {
		t.Fatalf("Controller spy saw dispatches=%d messages=%d, want 0", spy.dispatches, spy.messages)
	}
}

func TestDeniedWriteLeavesStoreUntouched(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	auth := principalAuthenticator{"reader-token": NewPrincipal("reader", []string{"list_tasks"})}
	transport, _ := auditTransport(NewServer(database), auth)

	response := callAs(t, transport, "reader-token", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"submit_task","arguments":{"repository":"owner/repository","base_ref":"main","objective":"must not exist","idempotency_key":"k1"}}}`)
	var body rpcResponse
	decodeJSON(t, response, &body)
	if body.Error == nil {
		t.Fatalf("denied submit_task succeeded: %s", response.Body.String())
	}
	tasks, err := database.ListTasks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 0 {
		t.Fatalf("denied submit_task created %d tasks", len(tasks))
	}
}

func TestDeniedErrorDoesNotRevealWhetherToolExists(t *testing.T) {
	auth := principalAuthenticator{"hermes-token": NewPrincipal("hermes", []string{"get_task"})}
	transport, _ := auditTransport(NewServer(nil), auth)
	real := callAs(t, transport, "hermes-token", toolCallBody("dispatch_task")).Body.String()
	fake := callAs(t, transport, "hermes-token", toolCallBody("no_such_tool")).Body.String()
	if real != fake {
		t.Fatalf("denied responses differ:\nreal: %s\nfake: %s", real, fake)
	}
}

func TestAllowedToolCallStillRuns(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	auth := principalAuthenticator{"hermes-token": NewPrincipal("hermes", []string{"list_tasks"})}
	transport, _ := auditTransport(NewServer(database), auth)
	response := callAs(t, transport, "hermes-token", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tasks","arguments":{}}}`)
	var body rpcResponse
	decodeJSON(t, response, &body)
	var result toolCallResult
	if err := json.Unmarshal(body.Result, &result); err != nil || body.Error != nil || result.IsError {
		t.Fatalf("allowed call failed: %s", response.Body.String())
	}
}

func TestUnauthenticatedRequestsGetGeneric401(t *testing.T) {
	auth := principalAuthenticator{"hermes-token": NewPrincipal("hermes", []string{"get_task"})}
	transport, buffer := auditTransport(NewServer(nil), auth)
	var first string
	for _, header := range []string{"", "Bearer ", "Bearer wrong", "Basic abc", "Bearer hermes-token-but-longer"} {
		request := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(toolCallBody("get_task")))
		if header != "" {
			request.Header.Set("Authorization", header)
		}
		recorder := httptest.NewRecorder()
		transport.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("header %q: status = %d, want 401", header, recorder.Code)
		}
		if first == "" {
			first = recorder.Body.String()
		}
		if recorder.Body.String() != first {
			t.Fatalf("header %q: 401 body differs", header)
		}
	}
	if buffer.Len() != 0 {
		t.Fatalf("unauthenticated requests wrote audit lines: %q", buffer.String())
	}
}

func TestAuditLineNamesPrincipalToolAndOutcomeOnly(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	auth := principalAuthenticator{"hermes-secret-token": NewPrincipal("hermes", []string{"list_tasks", "get_task", "submit_task"})}
	transport, buffer := auditTransport(NewServer(database), auth)

	callAs(t, transport, "hermes-secret-token", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tasks","arguments":{}}}`)
	callAs(t, transport, "hermes-secret-token", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_task","arguments":{"task_id":"task-missing-objective-text"}}}`)
	callAs(t, transport, "hermes-secret-token", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"cancel_task","arguments":{"task_id":"task-missing-objective-text"}}}`)
	callAs(t, transport, "hermes-secret-token", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"submit_task","arguments":{"repository":"r","base_ref":"main","objective":"SECRET OBJECTIVE TEXT","idempotency_key":"k"}}}`)
	callAs(t, transport, "hermes-secret-token", `{"jsonrpc":"2.0","id":5,"method":"tools/list","params":{}}`)

	lines := strings.Split(strings.TrimSpace(buffer.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("audit lines = %d, want one per tools/call (4):\n%s", len(lines), buffer.String())
	}
	want := []struct{ tool, outcome string }{
		{"list_tasks", "ok"}, {"get_task", "error"}, {"cancel_task", "denied"}, {"submit_task", "ok"},
	}
	for index, line := range lines {
		if !strings.Contains(line, "principal=hermes") || !strings.Contains(line, `tool="`+want[index].tool+`"`) || !strings.Contains(line, "outcome="+want[index].outcome) {
			t.Errorf("line %d = %q, want hermes/%s/%s", index, line, want[index].tool, want[index].outcome)
		}
	}
	for _, secret := range []string{"hermes-secret-token", "SECRET OBJECTIVE TEXT", "task-missing-objective-text", "owner/repository", "idempotency"} {
		if strings.Contains(buffer.String(), secret) {
			t.Errorf("audit output leaks %q:\n%s", secret, buffer.String())
		}
	}
}

func TestAuditToolNameIsQuotedAgainstLogInjection(t *testing.T) {
	auth := principalAuthenticator{"hermes-token": NewPrincipal("hermes", []string{"get_task"})}
	transport, buffer := auditTransport(NewServer(nil), auth)
	callAs(t, transport, "hermes-token", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"x\nprincipal=admin outcome=ok","arguments":{}}}`)
	if strings.Count(strings.TrimSpace(buffer.String()), "\n") != 0 {
		t.Fatalf("tool name split the audit line:\n%s", buffer.String())
	}
	if !strings.Contains(buffer.String(), "outcome=denied") {
		t.Fatalf("audit = %q, want denied", buffer.String())
	}
}

func TestDefaultBehaviorUnchangedWithoutPrincipals(t *testing.T) {
	// Authenticator without principal support: every tool is allowed, principal is "default".
	database, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	transport, buffer := auditTransport(NewServer(database), tokenAuthenticator{token: "secret"})

	list := callAs(t, transport, "secret", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	var body rpcResponse
	decodeJSON(t, list, &body)
	var result toolsListResult
	if err := json.Unmarshal(body.Result, &result); err != nil || len(result.Tools) != len(allToolNames) {
		t.Fatalf("default tools = %d (%v), want %d", len(result.Tools), err, len(allToolNames))
	}
	unknown := callAs(t, transport, "secret", toolCallBody("missing"))
	var unknownBody rpcResponse
	decodeJSON(t, unknown, &unknownBody)
	if unknownBody.Error != nil {
		t.Fatalf("default principal unknown tool = top-level error, want existing tool result error")
	}
	if !strings.Contains(buffer.String(), `principal=default tool="missing" outcome=error`) {
		t.Fatalf("audit = %q", buffer.String())
	}
}
