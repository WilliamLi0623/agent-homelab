package sessionaccount

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/codexsession"
)

type failedCloseServer struct{ *fakeAppServer }

func (f failedCloseServer) Close(context.Context) error { return errors.New("child was not reaped") }

func TestFailedLoginCleanupKeepsAdmissionUntilRestart(t *testing.T) {
	service, _, guest := newTestService(t, "READY")
	var opens atomic.Int32
	service.open = func(ctx context.Context, _ codexsession.SSHAppServerConfig) (AppServer, error) {
		opens.Add(1)
		return failedCloseServer{guest}, nil
	}
	if _, err := service.StartLogin(context.Background(), "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	guest.completed <- true
	waitStatus(t, service, LoginSucceeded)
	if _, err := service.StartLogin(context.Background(), "session-a", "epoch-a"); err == nil {
		t.Fatal("failed cleanup admitted second login")
	}
	if opens.Load() != 1 {
		t.Fatalf("opens=%d want 1", opens.Load())
	}
	if _, err := service.ReadAccount(context.Background(), "session-a", "epoch-a"); err == nil {
		t.Fatal("failed cleanup admitted account read")
	}
}

func TestFailedAccountReadCleanupRetainsSharedAdmission(t *testing.T) {
	service, _, guest := newTestService(t, "READY")
	var opens atomic.Int32
	service.open = func(context.Context, codexsession.SSHAppServerConfig) (AppServer, error) {
		opens.Add(1)
		return failedCloseServer{guest}, nil
	}
	if _, err := service.ReadAccount(context.Background(), "session-a", "epoch-a"); err == nil {
		t.Fatal("read close error hidden")
	}
	if _, err := service.StartLogin(context.Background(), "session-a", "epoch-a"); err == nil {
		t.Fatal("failed read cleanup admitted login")
	}
	if opens.Load() != 1 {
		t.Fatalf("opens=%d", opens.Load())
	}
}
