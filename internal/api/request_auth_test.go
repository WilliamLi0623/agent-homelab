package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/controllerauth"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionruntime"
)

func requestAuthFixture(t *testing.T, token string, scopes ...string) *controllerauth.Authenticator {
	t.Helper()
	digest := sha256.Sum256([]byte(token))
	body, err := json.Marshal([]any{map[string]any{"name": "test-caller", "token_sha256": hex.EncodeToString(digest[:]), "scopes": scopes}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "principals.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	auth, err := controllerauth.LoadPrincipalsFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return auth
}

type authUnreadBody struct{ t *testing.T }

func (b authUnreadBody) Read([]byte) (int, error) {
	b.t.Fatal("refused request body was read")
	return 0, nil
}
func (b authUnreadBody) Close() error { return nil }

func TestRequestAuthRejectsBeforeDependencies(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("a", 43)
	s := NewServer(nil)
	if err := s.EnableRequestAuth(requestAuthFixture(t, token, "read"), nil); err != nil {
		t.Fatal(err)
	}
	for _, route := range s.Routes() {
		if route.Class != authPrincipal {
			continue
		}
		t.Run(route.Pattern, func(t *testing.T) {
			parts := strings.SplitN(route.Pattern, " ", 2)
			path := strings.NewReplacer("{id}", "task", "{attemptID}", "attempt").Replace(parts[1])
			for _, headers := range [][]string{nil, {"Basic " + token}, {"Bearer " + token, "Bearer " + token}, {"Bearer " + strings.Repeat("z", 43)}, {"Bearer \u3000"}} {
				r := httptest.NewRequest(parts[0], path+"?access_token="+token, nil)
				r.Body = authUnreadBody{t}
				r.Header.Set("Expect", "100-continue")
				for _, h := range headers {
					r.Header.Add("Authorization", h)
				}
				w := httptest.NewRecorder()
				s.ServeHTTP(w, r)
				if w.Code != 401 || w.Body.String() != "{\"error\":\"unauthorized\"}\n" || w.Header().Get("WWW-Authenticate") != "Bearer" || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("refusal %d %s", w.Code, w.Body.String())
				}
			}
		})
	}
	for _, tc := range []struct {
		method, path string
		code         int
	}{{"GET", "/v1/health", 200}, {"GET", "/v1/ready", 503}, {"HEAD", "/v1/tasks", 401}, {"GET", "/missing", 404}, {"DELETE", "/v1/tasks", 405}, {"GET", "/v1//tasks", 307}} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.code {
			t.Fatalf("%s %s: %d", tc.method, tc.path, w.Code)
		}
	}
}

func TestRequestAuthSevenScopeMatrix(t *testing.T) {
	t.Parallel()
	routes := NewServer(nil).Routes()
	for _, scope := range []string{"read", "task-write", "task-cancel", "attempt-write", "turn", "dispatch", "complete"} {
		s := &Server{mux: newRouteMux()}
		token := strings.Repeat(scope+"-", 32)
		if err := s.EnableRequestAuth(requestAuthFixture(t, token, scope), nil); err != nil {
			t.Fatal(err)
		}
		calls := 0
		for _, route := range routes {
			if route.Class != authPrincipal {
				continue
			}
			s.route(route.Pattern, route.Class, route.Scope, func(w http.ResponseWriter, r *http.Request) {
				calls++
				if _, ok := w.(http.Flusher); !ok {
					t.Fatal("lost Flusher")
				}
				w.WriteHeader(204)
			})
		}
		for _, route := range s.Routes() {
			parts := strings.SplitN(route.Pattern, " ", 2)
			path := strings.NewReplacer("{id}", "task", "{attemptID}", "attempt").Replace(parts[1])
			r := httptest.NewRequest(parts[0], path, nil)
			r.Header.Set("Authorization", "Bearer "+token)
			r.Body = authUnreadBody{t}
			w := httptest.NewRecorder()
			before := calls
			s.ServeHTTP(w, r)
			if route.Scope == scope {
				if w.Code != 204 || calls != before+1 {
					t.Fatalf("%s blocked %s", scope, route.Pattern)
				}
			} else if w.Code != 403 || calls != before || w.Body.String() != "{\"error\":\"forbidden\"}\n" {
				t.Fatalf("%s authorized %s", scope, route.Pattern)
			}
		}
	}
}

func TestRequestAuthSpecialTokenIsolation(t *testing.T) {
	t.Parallel()
	principalToken := strings.Repeat("p", 43)
	s := allAuthRoutes(t)
	if err := s.EnableRequestAuth(requestAuthFixture(t, principalToken, "read", "task-write", "task-cancel", "attempt-write", "turn", "dispatch", "complete"), nil); err != nil {
		t.Fatal(err)
	}
	for _, route := range s.Routes() {
		parts := strings.SplitN(route.Pattern, " ", 2)
		path := strings.NewReplacer("{id}", "task", "{attemptID}", "attempt", "{session}", "session", "{epoch}", "epoch", "{login}", "login").Replace(parts[1])
		tokens := []string{principalToken}
		if route.Class == authPublic {
			continue
		}
		if route.Class == authPrincipal {
			tokens = []string{s.routingStateToken, s.sessionOperatorToken, s.taskOperatorToken}
		}
		for _, token := range tokens {
			r := httptest.NewRequest(parts[0], path, nil)
			r.Body = authUnreadBody{t}
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != 401 {
				t.Fatalf("token crossed into %s: %d", route.Pattern, w.Code)
			}
		}
	}
}
func TestRequestAuthSpecialCollisionBothEnableOrders(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("a", 43)
	for _, class := range []string{"session", "recovery", "routing"} {
		for _, principalFirst := range []bool{false, true} {
			t.Run(class+map[bool]string{true: "-principal-first", false: "-special-first"}[principalFirst], func(t *testing.T) {
				// Routing-state is constructor-only, so no enable-after-auth route exists.
				if class == "routing" && principalFirst {
					return
				}
				routing := ""
				if class == "routing" {
					routing = token
				}
				s := NewServerWithRoutingStateAndRoutesAndSessionRuntime(nil, nil, nil, nil, nil, routing, modelrouter.RouteConfig{}, false, &sessionruntime.Manager{})
				auth := requestAuthFixture(t, token, "read")
				enableSpecial := func() error {
					if class == "session" {
						return s.EnableSessionRuntimeOperator(token)
					}
					if class == "recovery" {
						return s.EnableTaskRecoveryOperator(token)
					}
					return nil
				}
				if principalFirst {
					if err := s.EnableRequestAuth(auth, nil); err != nil {
						t.Fatal(err)
					}
					if err := enableSpecial(); err == nil {
						t.Fatal("special reused principal")
					}
					if s.taskOperatorToken != "" || s.sessionOperatorToken != "" {
						t.Fatal("failed enable changed state")
					}
				} else {
					if err := enableSpecial(); err != nil {
						t.Fatal(err)
					}
					if err := s.EnableRequestAuth(auth, nil); err == nil {
						t.Fatal("principal reused special")
					}
					if s.requestAuth != nil {
						t.Fatal("failed enable changed state")
					}
				}
			})
		}
	}
	s := NewServer(nil)
	if err := s.EnableRequestAuth(nil, nil); err == nil {
		t.Fatal("nil auth accepted")
	}
	if err := s.EnableRequestAuth(requestAuthFixture(t, token, "read"), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableRequestAuth(requestAuthFixture(t, strings.Repeat("b", 43), "read"), nil); err == nil {
		t.Fatal("second auth enable accepted")
	}
}

func TestRequestAuthDeniedRequestsLeaveStoreAndDependenciesUntouched(t *testing.T) {
	t.Parallel()
	database, taskID, attemptID := continuationFixture(t)
	dispatcher := &fakeDispatcher{}
	completer := &fakeCompleter{}
	releaser := &fakeReleaseReconciler{}
	sender := &fakeAttemptMessageSender{}
	s := NewServerWithDispatcherCompletionReleaseAndMessageSender(database, dispatcher, completer, releaser, sender)
	token := strings.Repeat("a", 43)
	if err := s.EnableRequestAuth(requestAuthFixture(t, token, "read"), nil); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		tasks, e := database.ListTasks(context.Background())
		if e != nil {
			t.Fatal(e)
		}
		attempts, e := database.ListAttempts(context.Background(), taskID)
		if e != nil {
			t.Fatal(e)
		}
		events, e := database.ListTaskEvents(context.Background(), taskID)
		if e != nil {
			t.Fatal(e)
		}
		messages, e := database.ListTaskMessages(context.Background(), taskID)
		if e != nil {
			t.Fatal(e)
		}
		b, e := json.Marshal([]any{tasks, attempts, events, messages})
		if e != nil {
			t.Fatal(e)
		}
		return string(b)
	}
	before := snapshot()
	for _, route := range s.Routes() {
		if route.Class != authPrincipal {
			continue
		}
		parts := strings.SplitN(route.Pattern, " ", 2)
		path := strings.NewReplacer("{id}", taskID, "{attemptID}", attemptID).Replace(parts[1])
		for _, authenticated := range []bool{false, true} {
			if authenticated && route.Scope == "read" {
				continue
			}
			r := httptest.NewRequest(parts[0], path, nil)
			r.Body = authUnreadBody{t}
			if authenticated {
				r.Header.Set("Authorization", "Bearer "+token)
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			want := 401
			if authenticated {
				want = 403
			}
			if w.Code != want {
				t.Fatalf("%s: %d", route.Pattern, w.Code)
			}
		}
	}
	if snapshot() != before {
		t.Fatal("denied request mutated durable state")
	}
	if len(dispatcher.requests) != 0 || completer.input.TaskID != "" || releaser.claim.TaskID != "" || len(sender.calls) != 0 {
		t.Fatal("denied request called a dependency")
	}
}

func TestRequestAuthAuditRedactionAndRateLimit(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("a", 43)
	var logs bytes.Buffer
	s := &Server{mux: newRouteMux()}
	if err := s.EnableRequestAuth(requestAuthFixture(t, token, "read"), log.New(&logs, "", 0)); err != nil {
		t.Fatal(err)
	}
	s.route("GET /v1/tasks/{id}", authPrincipal, "read", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	request := func(credential string) {
		r := httptest.NewRequest("GET", "/v1/tasks/private-task-id?secret=private-query", nil)
		r.Header.Set("Authorization", "Bearer "+credential)
		r.Header.Set("X-Forwarded-For", "private-forwarded-host")
		r.RemoteAddr = "192.0.2.10:1234"
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
	}
	request(token)
	for i := 0; i < 25; i++ {
		request(strings.Repeat("z", 43))
	}
	if lines := strings.Count(logs.String(), "\n"); lines != 21 {
		t.Fatalf("denied audit rate limit lines=%d", lines)
	}
	s.authAudit.window = time.Now().Add(-2 * time.Second)
	request(token)
	out := logs.String()
	if !strings.Contains(out, "principal=test-caller") || !strings.Contains(out, `route="GET /v1/tasks/{id}"`) || !strings.Contains(out, "suppressed=5") {
		t.Fatal("missing safe audit metadata")
	}
	for _, secret := range []string{token, "private-task-id", "private-query", "private-forwarded-host"} {
		if strings.Contains(out, secret) {
			t.Fatal("audit exposed request content")
		}
	}
}

func TestRequestAuthHEADAndStreamWriterPreserved(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("a", 43)
	s := &Server{mux: newRouteMux()}
	if err := s.EnableRequestAuth(requestAuthFixture(t, token, "read"), nil); err != nil {
		t.Fatal(err)
	}
	called := false
	s.route("GET /v1/tasks/{id}/events/stream", authPrincipal, "read", func(w http.ResponseWriter, r *http.Request) {
		called = true
		if r.Method != "HEAD" {
			t.Fatal("method rewritten")
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("Flusher lost")
		}
		w.WriteHeader(204)
		flusher.Flush()
	})
	r := httptest.NewRequest("HEAD", "/v1/tasks/task/events/stream", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 204 || !called || !w.Flushed {
		t.Fatal("authenticated HEAD did not preserve handler/writer")
	}
}
