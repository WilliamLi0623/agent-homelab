package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/codexsession"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionaccount"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type fakeSessionAccount struct {
	startErr    error
	statusErr   error
	readErr     error
	startCtxErr error
}

func (f *fakeSessionAccount) StartLogin(ctx context.Context, sessionID, epochID string) (sessionaccount.Challenge, error) {
	f.startCtxErr = ctx.Err()
	if f.startErr != nil {
		return sessionaccount.Challenge{}, f.startErr
	}
	return sessionaccount.Challenge{LoginID: "b8675a78-9052-4f83-b76a-8ae4f5f44821", VerificationURL: "https://auth.openai.com/codex/device", UserCode: "WXYZ-1234", ExpiresAt: time.Now().Add(time.Minute)}, nil
}

func (f *fakeSessionAccount) LoginStatus(sessionID, epochID, loginID string) (sessionaccount.LoginStatus, error) {
	if f.statusErr != nil {
		return "", f.statusErr
	}
	return sessionaccount.LoginPending, nil
}

func (f *fakeSessionAccount) ReadAccount(context.Context, string, string) (codexsession.AppServerAccount, error) {
	if f.readErr != nil {
		return codexsession.AppServerAccount{}, f.readErr
	}
	return codexsession.AppServerAccount{Type: "chatgpt", PlanType: "pro"}, nil
}

func (f *fakeSessionAccount) DefaultModel(context.Context, string, string) (codexsession.AppServerModel, error) {
	return codexsession.AppServerModel{Model: "model-a", DefaultReasoningEffort: "medium"}, nil
}

func TestSessionAccountOperatorRequiresOperatorRoutes(t *testing.T) {
	t.Parallel()
	database, err := store.Open(t.TempDir() + "/account.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	server := NewServerWithRoutingStateAndRoutesAndSessionRuntime(database, nil, nil, nil, nil, testRoutingToken, modelrouter.RouteConfig{}, false, nil)
	if err := server.EnableSessionAccountOperator(&fakeSessionAccount{}); err == nil {
		t.Fatal("account routes were enabled without operator routes")
	}
	operator, _ := newSessionOperatorServer(t, &operatorFakeRuntime{})
	if err := operator.EnableSessionAccountOperator(nil); err == nil {
		t.Fatal("account routes were enabled without a service")
	}
}

func TestSessionAccountOperatorLoginRoutes(t *testing.T) {
	server, _ := newSessionOperatorServer(t, &operatorFakeRuntime{})
	account := &fakeSessionAccount{}
	if err := server.EnableSessionAccountOperator(account); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	base := "/internal/v1/session-runtimes/session-a/epoch-a/account"
	if recorder, _ := operatorRequest(t, server, context.Background(), http.MethodPost, base+"/login", "", nil); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated login = %d", recorder.Code)
	}
	// A client that already disconnected must not abort the login start.
	requestCtx, cancel := context.WithCancel(context.Background())
	cancel()
	recorder, body := operatorRequest(t, server, requestCtx, http.MethodPost, base+"/login", testSessionOperatorToken, nil)
	if recorder.Code != http.StatusCreated || body["user_code"] != "WXYZ-1234" || body["login_id"] == "" || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("start login = %d %v", recorder.Code, body)
	}
	if account.startCtxErr != nil {
		t.Fatal("the login was bound to the cancelled HTTP request")
	}
	recorder, body = operatorRequest(t, server, context.Background(), http.MethodGet, base+"/login/b8675a78-9052-4f83-b76a-8ae4f5f44821", testSessionOperatorToken, nil)
	if recorder.Code != http.StatusOK || body["status"] != "PENDING" {
		t.Fatalf("login status = %d %v", recorder.Code, body)
	}
	recorder, body = operatorRequest(t, server, context.Background(), http.MethodGet, base, testSessionOperatorToken, nil)
	if recorder.Code != http.StatusOK || body["logged_in"] != true || body["type"] != "chatgpt" || body["plan_type"] != "pro" {
		t.Fatalf("read account = %d %v", recorder.Code, body)
	}
	recorder, body = operatorRequest(t, server, context.Background(), http.MethodGet, base+"/default-model", testSessionOperatorToken, nil)
	if recorder.Code != http.StatusOK || body["model"] != "model-a" || body["default_reasoning_effort"] != "medium" {
		t.Fatalf("default model = %d %v", recorder.Code, body)
	}
	account.readErr = fmt.Errorf("read guest account: %w", codexsession.ErrAccountNotLoggedIn)
	recorder, body = operatorRequest(t, server, context.Background(), http.MethodGet, base, testSessionOperatorToken, nil)
	if recorder.Code != http.StatusOK || body["logged_in"] != false || body["type"] != nil {
		t.Fatalf("read account before login = %d %v", recorder.Code, body)
	}

	for _, test := range []struct {
		err    error
		status int
		code   string
	}{
		{sessionaccount.ErrLoginInProgress, http.StatusConflict, "login_in_progress"},
		{sessionaccount.ErrRuntimeNotReady, http.StatusConflict, "runtime_not_ready"},
		{errors.New("guest detail secret-guest-text"), http.StatusBadGateway, "guest_unavailable"},
	} {
		account.startErr = test.err
		recorder, body = operatorRequest(t, server, context.Background(), http.MethodPost, base+"/login", testSessionOperatorToken, nil)
		if recorder.Code != test.status || body["error"] != test.code || strings.Contains(recorder.Body.String(), "secret-guest-text") {
			t.Fatalf("start login with %v = %d %s", test.err, recorder.Code, recorder.Body.String())
		}
	}
	account.statusErr = sessionaccount.ErrLoginNotFound
	if recorder, _ = operatorRequest(t, server, context.Background(), http.MethodGet, base+"/login/unknown-login", testSessionOperatorToken, nil); recorder.Code != http.StatusNotFound {
		t.Fatalf("unknown login = %d", recorder.Code)
	}
	if strings.Contains(logs.String(), "WXYZ-1234") {
		t.Fatal("the one-time user code was logged")
	}
}
