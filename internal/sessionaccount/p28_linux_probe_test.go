package sessionaccount

// P28-T2 residual Linux feasibility regressions: account reads refused
// while a login is pending, login retry after a failed child open (failed
// open must release admission, not poison the epoch), and a fresh login
// after a completed one.

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/codexsession"
)

func TestP28ReadAccountRefusedWhileLoginPending(t *testing.T) {
	service, _, server := newTestService(t, "READY")
	if _, err := service.StartLogin(context.Background(), "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, service, LoginPending)
	if _, err := service.ReadAccount(context.Background(), "session-a", "epoch-a"); !errors.Is(err, ErrLoginInProgress) {
		t.Fatalf("ReadAccount() during pending login = %v; want ErrLoginInProgress", err)
	}
	if _, err := service.DefaultModel(context.Background(), "session-a", "epoch-a"); !errors.Is(err, ErrLoginInProgress) {
		t.Fatalf("DefaultModel() during pending login = %v; want ErrLoginInProgress", err)
	}
	server.completed <- true
	waitStatus(t, service, LoginSucceeded)
	if _, err := service.ReadAccount(context.Background(), "session-a", "epoch-a"); err != nil {
		t.Fatalf("ReadAccount() after completed login = %v; want nil", err)
	}
}

func TestP28LoginRetryAllowedAfterFailedOpen(t *testing.T) {
	service, _, server := newTestService(t, "READY")
	var opens atomic.Int32
	failOnce := true
	service.open = func(ctx context.Context, _ codexsession.SSHAppServerConfig) (AppServer, error) {
		opens.Add(1)
		if failOnce {
			failOnce = false
			return nil, errors.New("guest child would not start")
		}
		server.ctx = ctx
		return server, nil
	}
	if _, err := service.StartLogin(context.Background(), "session-a", "epoch-a"); err == nil {
		t.Fatal("StartLogin() hid the failed child open")
	}
	challenge, err := service.StartLogin(context.Background(), "session-a", "epoch-a")
	if err != nil || challenge.LoginID != testLoginID {
		t.Fatalf("retry StartLogin() = %+v, %v; failed open must release admission", challenge, err)
	}
	server.completed <- true
	waitStatus(t, service, LoginSucceeded)
	if opens.Load() != 2 {
		t.Fatalf("opens=%d; want exactly the failed open plus the retry", opens.Load())
	}
}

func TestP28SecondLoginAfterCompletionStartsFresh(t *testing.T) {
	service, _, server := newTestService(t, "READY")
	if _, err := service.StartLogin(context.Background(), "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	server.completed <- true
	waitStatus(t, service, LoginSucceeded)
	challenge, err := service.StartLogin(context.Background(), "session-a", "epoch-a")
	if err != nil || challenge.LoginID != testLoginID {
		t.Fatalf("second StartLogin() = %+v, %v; a completed login must not block a fresh one", challenge, err)
	}
	waitStatus(t, service, LoginPending)
	server.completed <- true
	waitStatus(t, service, LoginSucceeded)
}
