package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionruntime"
)

func allAuthRoutes(t *testing.T) *Server {
	t.Helper()
	s := NewServerWithRoutingStateAndRoutesAndSessionRuntime(nil, nil, nil, nil, nil, strings.Repeat("r", 43), modelrouter.RouteConfig{}, false, &sessionruntime.Manager{})
	if err := s.EnableSessionRuntimeOperator(strings.Repeat("s", 43)); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableSessionAccountOperator(&fakeSessionAccount{}); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableSessionThreadOperator(&fakeSessionThread{}); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableTaskRecoveryOperator(strings.Repeat("t", 43)); err != nil {
		t.Fatal(err)
	}
	return s
}
func TestAuthRouteTableGolden(t *testing.T) {
	t.Parallel()
	want := []Route{
		{"GET /v1/health", authPublic, ""}, {"GET /v1/ready", authPublic, ""}, {"GET /v1/status", authPrincipal, "read"},
		{"POST /v1/tasks", authPrincipal, "task-write"}, {"GET /v1/tasks", authPrincipal, "read"}, {"GET /v1/tasks/by-idempotency-key", authPrincipal, "read"}, {"GET /v1/tasks/{id}", authPrincipal, "read"},
		{"GET /v1/tasks/{id}/attempts", authPrincipal, "read"}, {"GET /v1/tasks/{id}/attempts/{attemptID}/diff", authPrincipal, "read"}, {"POST /v1/tasks/{id}/messages", authPrincipal, "task-write"}, {"POST /v1/tasks/{id}/turns", authPrincipal, "turn"},
		{"GET /v1/tasks/{id}/messages", authPrincipal, "read"}, {"GET /v1/tasks/{id}/events", authPrincipal, "read"}, {"GET /v1/tasks/{id}/events/stream", authPrincipal, "read"},
		{"POST /v1/tasks/{id}/cancel", authPrincipal, "task-cancel"}, {"POST /v1/tasks/{id}/cancellations", authPrincipal, "task-cancel"}, {"POST /v1/tasks/{id}/attempts", authPrincipal, "attempt-write"}, {"POST /v1/tasks/{id}/dispatch", authPrincipal, "dispatch"},
		{"POST /v1/tasks/{id}/attempts/{attemptID}/complete", authPrincipal, "complete"}, {"POST /v1/tasks/{id}/retry", authPrincipal, "attempt-write"},
		{"POST /v1/tasks/{id}/attempts/{attemptID}/reconcile", authTaskRecovery, ""}, {"POST /v1/tasks/{id}/attempts/{attemptID}/release/reconcile", authTaskRecovery, ""}, {"GET /v1/tasks/{id}/attempts/{attemptID}/recovery", authTaskRecovery, ""},
		{"GET /v1/recovery/legacy-unknown", authTaskRecovery, ""}, {"POST /v1/recovery/legacy-unknown/settlements", authTaskRecovery, ""}, {"GET /v1/recovery/legacy-unknown/settlements/{nonce}", authTaskRecovery, ""},
		{"GET /v1/recovery/legacy-unknown/tasks", authTaskRecovery, ""}, {"POST /v1/recovery/legacy-unknown/closures", authTaskRecovery, ""},
		{"POST /internal/v1/routing-state", authRoutingState, ""},
		{"POST /internal/v1/session-runtimes", authSessionOperator, ""}, {"GET /internal/v1/session-runtimes/{session}/{epoch}", authSessionOperator, ""},
		{"POST /internal/v1/session-runtimes/{session}/{epoch}/stop", authSessionOperator, ""}, {"POST /internal/v1/session-runtimes/{session}/{epoch}/resume", authSessionOperator, ""},
		{"POST /internal/v1/session-runtimes/{session}/{epoch}/delete", authSessionOperator, ""}, {"POST /internal/v1/session-runtimes/{session}/{epoch}/reconcile", authSessionOperator, ""},
		{"POST /internal/v1/session-runtimes/{session}/{epoch}/replace", authSessionOperator, ""},
		{"POST /internal/v1/session-runtimes/{session}/{epoch}/account/login", authSessionOperator, ""}, {"GET /internal/v1/session-runtimes/{session}/{epoch}/account/login/{login}", authSessionOperator, ""},
		{"GET /internal/v1/session-runtimes/{session}/{epoch}/account", authSessionOperator, ""}, {"GET /internal/v1/session-runtimes/{session}/{epoch}/account/default-model", authSessionOperator, ""},
		{"POST /internal/v1/session-runtimes/{session}/{epoch}/thread", authSessionOperator, ""}, {"POST /internal/v1/session-runtimes/{session}/{epoch}/thread/reconcile", authSessionOperator, ""},
		{"GET /internal/v1/session-runtimes/{session}/{epoch}/thread", authSessionOperator, ""},
	}
	s := allAuthRoutes(t)
	got := s.Routes()
	sort.Slice(got, func(i, j int) bool { return got[i].Pattern < got[j].Pattern })
	sort.Slice(want, func(i, j int) bool { return want[i].Pattern < want[j].Pattern })
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("route table changed\ngot=%v\nwant=%v", got, want)
	}
	snapshot := s.Routes()
	snapshot[0].Scope = "changed"
	if s.Routes()[0].Scope == "changed" {
		t.Fatal("Routes exposed mutable metadata")
	}
}
func TestAuthRouteRegistrationCannotBypassClassification(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || file == "routes.go" {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok && (selector.Sel.Name == "Handle" || selector.Sel.Name == "HandleFunc" || selector.Sel.Name == "NewServeMux") {
					t.Errorf("unclassified mux construction/registration outside routes.go: %s", file)
				}
			}
			return true
		})
	}
}
func TestAuthNewRouteRequiresExplicitClassification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		class authClass
		scope string
	}{{"", ""}, {"unknown", ""}, {authPrincipal, ""}, {authPrincipal, "*"}, {authPublic, "read"}, {authTaskRecovery, "read"}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("invalid route accepted")
				}
			}()
			NewServer(nil).route("POST /new-route", tc.class, tc.scope, func(http.ResponseWriter, *http.Request) { t.Fatal("invalid route served") })
		}()
	}
	s := NewServer(nil)
	token := strings.Repeat("a", 43)
	if err := s.EnableRequestAuth(requestAuthFixture(t, token, "read"), nil); err != nil {
		t.Fatal(err)
	}
	s.route("POST /new-route", authPrincipal, "task-write", func(http.ResponseWriter, *http.Request) { t.Fatal("new route bypassed auth") })
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("POST", "/new-route", nil))
	if w.Code != 401 {
		t.Fatalf("new route=%d", w.Code)
	}
}
