package sessionaccount

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/codexsession"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

const testLoginID = "b8675a78-9052-4f83-b76a-8ae4f5f44821"

type fakeBindings struct{ binding store.SessionRuntimeBinding }

func (f *fakeBindings) BeginSessionLogin(context.Context, string, string) (func(context.Context) error, error) {
	return func(context.Context) error { return nil }, nil
}
func (f *fakeBindings) GuardSessionAccountAccess(context.Context, string, string) error { return nil }

func (f *fakeBindings) GetSessionRuntimeBinding(_ context.Context, sessionID, epochID string) (store.SessionRuntimeBinding, error) {
	if sessionID != f.binding.SessionID || epochID != f.binding.EpochID {
		return store.SessionRuntimeBinding{}, store.ErrSessionRuntimeBindingNotFound
	}
	return f.binding, nil
}

type fakeResolver struct{ calls int }

func (f *fakeResolver) Resolve(_ context.Context, binding store.SessionRuntimeBinding) (codexsession.SSHAppServerConfig, error) {
	f.calls++
	if binding.State != "READY" {
		return codexsession.SSHAppServerConfig{}, errors.New("not ready")
	}
	return codexsession.SSHAppServerConfig{Address: "192.0.2.40"}, nil
}

type fakeAppServer struct {
	mu        sync.Mutex
	completed chan bool
	ctx       context.Context
	cancelled bool
	closed    bool
	account   codexsession.AppServerAccount
}

func (f *fakeAppServer) StartDeviceCodeLogin(context.Context) (codexsession.DeviceCodeChallenge, error) {
	return codexsession.DeviceCodeChallenge{LoginID: testLoginID, VerificationURL: "https://auth.openai.com/codex/device", UserCode: "ABCD-EFGH"}, nil
}

func (f *fakeAppServer) WaitDeviceCodeLogin(ctx context.Context, loginID string) (bool, error) {
	select {
	case success := <-f.completed:
		return success, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (f *fakeAppServer) CancelDeviceCodeLogin(context.Context, string) (bool, error) {
	f.mu.Lock()
	f.cancelled = true
	f.mu.Unlock()
	return true, nil
}

func (f *fakeAppServer) ReadAccount(context.Context) (codexsession.AppServerAccount, error) {
	return f.account, nil
}

func (f *fakeAppServer) DefaultModel(context.Context) (codexsession.AppServerModel, error) {
	return codexsession.AppServerModel{Model: "model-a", IsDefault: true}, nil
}

func (f *fakeAppServer) Close(context.Context) error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func (f *fakeAppServer) state() (bool, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cancelled, f.closed
}

func newTestService(t *testing.T, state string) (*Service, *fakeResolver, *fakeAppServer) {
	t.Helper()
	bindings := &fakeBindings{binding: store.SessionRuntimeBinding{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1", VMID: 4002, State: state}}
	resolver := &fakeResolver{}
	server := &fakeAppServer{completed: make(chan bool, 1), account: codexsession.AppServerAccount{Type: "chatgpt", PlanType: "pro"}}
	service, err := NewService(bindings, resolver, func(ctx context.Context, _ codexsession.SSHAppServerConfig) (AppServer, error) {
		server.ctx = ctx
		return server, nil
	}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return service, resolver, server
}

func waitStatus(t *testing.T, service *Service, want LoginStatus) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		status, err := service.LoginStatus("session-a", "epoch-a", testLoginID)
		if err == nil && status == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	status, err := service.LoginStatus("session-a", "epoch-a", testLoginID)
	t.Fatalf("login status = %s, %v; want %s", status, err, want)
}

func TestStartLoginKeepsTheGuestAppServerUntilCompletion(t *testing.T) {
	service, _, server := newTestService(t, "READY")
	requestCtx, cancelRequest := context.WithCancel(context.Background())
	challenge, err := service.StartLogin(requestCtx, "session-a", "epoch-a")
	cancelRequest()
	if err != nil || challenge.LoginID != testLoginID || challenge.UserCode != "ABCD-EFGH" || challenge.ExpiresAt.IsZero() {
		t.Fatalf("StartLogin() = %+v, %v", challenge, err)
	}
	if server.ctx.Err() != nil {
		t.Fatal("the guest App Server was bound to the HTTP request context")
	}
	waitStatus(t, service, LoginPending)
	if _, err := service.StartLogin(context.Background(), "session-a", "epoch-a"); !errors.Is(err, ErrLoginInProgress) {
		t.Fatalf("second StartLogin() = %v; want ErrLoginInProgress", err)
	}
	server.completed <- true
	waitStatus(t, service, LoginSucceeded)
	if _, closed := server.state(); !closed {
		t.Fatal("the guest App Server stayed open after the login completed")
	}
	account, err := service.ReadAccount(context.Background(), "session-a", "epoch-a")
	if err != nil || account.Type != "chatgpt" || account.PlanType != "pro" {
		t.Fatalf("ReadAccount() = %+v, %v", account, err)
	}
	if model, err := service.DefaultModel(context.Background(), "session-a", "epoch-a"); err != nil || model.Model != "model-a" {
		t.Fatalf("DefaultModel() = %+v, %v", model, err)
	}
}

func TestStartLoginReportsFailureAndExpiry(t *testing.T) {
	service, _, server := newTestService(t, "READY")
	if _, err := service.StartLogin(context.Background(), "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	server.completed <- false
	waitStatus(t, service, LoginFailed)

	service, _, server = newTestService(t, "READY")
	service.timeout = 20 * time.Millisecond
	if _, err := service.StartLogin(context.Background(), "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, service, LoginExpired)
	if cancelled, closed := server.state(); !cancelled || !closed {
		t.Fatalf("expired login cancelled=%t closed=%t; want both", cancelled, closed)
	}
}

func TestStartLoginRequiresAReadyRuntime(t *testing.T) {
	service, resolver, _ := newTestService(t, "STARTING")
	if _, err := service.StartLogin(context.Background(), "session-a", "epoch-a"); err == nil {
		t.Fatal("StartLogin() reached a runtime that is not READY")
	}
	if _, err := service.StartLogin(context.Background(), "session-a", "other-epoch"); !errors.Is(err, store.ErrSessionRuntimeBindingNotFound) {
		t.Fatalf("unknown epoch = %v", err)
	}
	if resolver.calls > 1 {
		t.Fatalf("resolver calls = %d", resolver.calls)
	}
	if _, err := service.LoginStatus("session-a", "epoch-a", testLoginID); !errors.Is(err, ErrLoginNotFound) {
		t.Fatalf("status of unknown login = %v; want ErrLoginNotFound", err)
	}
}
