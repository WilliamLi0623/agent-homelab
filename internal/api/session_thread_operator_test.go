package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/sessionthread"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type fakeSessionThread struct {
	err      error
	ctxErr   error
	verified int
}

func (f *fakeSessionThread) result(ctx context.Context) (sessionthread.Thread, error) {
	f.ctxErr = ctx.Err()
	if f.err != nil {
		return sessionthread.Thread{}, f.err
	}
	return sessionthread.Thread{ThreadID: "thread-a", State: "ACTIVE", Pin: store.SessionThreadPin{ModelProvider: "openai", Model: "model-a", Effort: "medium"}}, nil
}

func (f *fakeSessionThread) StartThread(ctx context.Context, _, _ string) (sessionthread.Thread, error) {
	return f.result(ctx)
}

func (f *fakeSessionThread) Reconcile(ctx context.Context, _, _ string) (sessionthread.Thread, error) {
	return f.result(ctx)
}

func (f *fakeSessionThread) VerifyThread(ctx context.Context, _, _ string) (sessionthread.Thread, error) {
	f.verified++
	return f.result(ctx)
}

func TestSessionThreadOperatorRoutes(t *testing.T) {
	t.Parallel()
	server, _ := newSessionOperatorServer(t, &operatorFakeRuntime{})
	if err := server.EnableSessionThreadOperator(nil); err == nil {
		t.Fatal("thread routes were enabled without a service")
	}
	thread := &fakeSessionThread{}
	if err := server.EnableSessionThreadOperator(thread); err != nil {
		t.Fatal(err)
	}
	base := "/internal/v1/session-runtimes/session-a/epoch-a/thread"
	if recorder, _ := operatorRequest(t, server, context.Background(), http.MethodPost, base, "", nil); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d", recorder.Code)
	}
	// A client that already disconnected must not cancel the thread start.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	recorder, body := operatorRequest(t, server, cancelled, http.MethodPost, base, testSessionOperatorToken, nil)
	if recorder.Code != http.StatusOK || body["thread_id"] != "thread-a" || body["epoch_state"] != "ACTIVE" || body["model"] != "model-a" || thread.ctxErr != nil {
		t.Fatalf("start = %d %v (ctx %v)", recorder.Code, body, thread.ctxErr)
	}
	if recorder, _ = operatorRequest(t, server, context.Background(), http.MethodGet, base, testSessionOperatorToken, nil); recorder.Code != http.StatusOK || thread.verified != 1 {
		t.Fatalf("verify = %d", recorder.Code)
	}
	if recorder, _ = operatorRequest(t, server, context.Background(), http.MethodPost, base+"/reconcile", testSessionOperatorToken, nil); recorder.Code != http.StatusOK {
		t.Fatalf("reconcile = %d", recorder.Code)
	}
	for _, test := range []struct {
		err    error
		status int
		code   string
	}{
		{sessionthread.ErrThreadUnknown, http.StatusAccepted, "outcome_unknown"},
		{sessionthread.ErrNotLoggedIn, http.StatusConflict, "not_logged_in"},
		{store.ErrSessionThreadState, http.StatusConflict, "epoch_state_conflict"},
		{store.ErrSessionNotFound, http.StatusNotFound, "not_found"},
		{errors.New("guest secret-detail"), http.StatusBadGateway, "guest_unavailable"},
	} {
		thread.err = test.err
		recorder, body = operatorRequest(t, server, context.Background(), http.MethodPost, base, testSessionOperatorToken, nil)
		if recorder.Code != test.status || body["error"] != test.code || strings.Contains(recorder.Body.String(), "secret-detail") {
			t.Fatalf("%v = %d %s", test.err, recorder.Code, recorder.Body.String())
		}
	}
}
