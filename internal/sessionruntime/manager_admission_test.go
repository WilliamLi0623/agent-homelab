package sessionruntime

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/codexsession"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionaccount"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionadmission"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionthread"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type admissionResolver struct{}

func TestDeleteRejectsUnresolvedNetworkBeforeDestroy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManagerAtWithEpochState(t, filepath.Join(t.TempDir(), "network-held.sqlite"), runtime, "STARTING")
	binding := createReadyRuntime(t, manager)
	for _, stage := range []store.SessionBootstrapStage{store.SessionBootstrapIsolation, store.SessionBootstrapGuestIdentity, store.SessionBootstrapHostPin, store.SessionBootstrapImageBackup, store.SessionBootstrapImageSanitized} {
		if _, _, err := db.BeginSessionBootstrapStage(ctx, binding.ID, binding.Generation, stage); err != nil {
			t.Fatal(err)
		}
		if err := db.CompleteSessionBootstrapStage(ctx, binding.ID, binding.Generation, stage, store.SessionBootstrapIntent, store.SessionBootstrapEvidence{SHA256: bootstrapTestSHA256}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := db.BeginSessionBootstrapStage(ctx, binding.ID, binding.Generation, store.SessionBootstrapNetworkEnabled); err != nil {
		t.Fatal(err)
	}
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	before := len(runtime.mutationCalls)
	if err := manager.Delete(ctx, "session-a", "epoch-a", true); !errors.Is(err, store.ErrSessionBootstrapConflict) {
		t.Fatalf("unresolved network deletion needs a conflict result: %v", err)
	}
	if len(runtime.mutationCalls) != before {
		t.Fatal("unresolved network sent destroy before rejection")
	}
}

func (admissionResolver) Resolve(context.Context, store.SessionRuntimeBinding) (codexsession.SSHAppServerConfig, error) {
	return codexsession.SSHAppServerConfig{}, nil
}

type admissionLoginServer struct {
	done     chan struct{}
	closeErr error
}

func (s admissionLoginServer) StartDeviceCodeLogin(context.Context) (codexsession.DeviceCodeChallenge, error) {
	return codexsession.DeviceCodeChallenge{LoginID: "login-test"}, nil
}
func (s admissionLoginServer) WaitDeviceCodeLogin(ctx context.Context, _ string) (bool, error) {
	select {
	case <-s.done:
		return true, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}
func (s admissionLoginServer) CancelDeviceCodeLogin(context.Context, string) (bool, error) {
	return true, nil
}
func (s admissionLoginServer) ReadAccount(context.Context) (codexsession.AppServerAccount, error) {
	return codexsession.AppServerAccount{}, nil
}
func (s admissionLoginServer) DefaultModel(context.Context) (codexsession.AppServerModel, error) {
	return codexsession.AppServerModel{}, nil
}
func (s admissionLoginServer) Close(context.Context) error { return s.closeErr }

type uncertainReapedLogin struct{ admissionLoginServer }

func (s uncertainReapedLogin) WaitDeviceCodeLogin(ctx context.Context, _ string) (bool, error) {
	select {
	case <-s.done:
		return false, errors.New("login outcome lost")
	case <-ctx.Done():
		return false, ctx.Err()
	}
}
func (s uncertainReapedLogin) CancelDeviceCodeLogin(context.Context, string) (bool, error) {
	return false, errors.New("cancel response lost")
}

func TestReapedUncertainLoginClearsOnlyAfterFreshSettledStop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManagerAtWithEpochState(t, filepath.Join(t.TempDir(), "fenced-stop.sqlite"), runtime, "STARTING")
	createReadyRuntime(t, manager)
	guest := uncertainReapedLogin{admissionLoginServer{done: make(chan struct{})}}
	account, err := sessionaccount.NewService(db, admissionResolver{}, func(context.Context, codexsession.SSHAppServerConfig) (sessionaccount.AppServer, error) {
		return guest, nil
	}, time.Minute, manager.admission)
	if err != nil {
		t.Fatal(err)
	}
	challenge, err := account.StartLogin(ctx, "session-a", "epoch-a")
	if err != nil {
		t.Fatal(err)
	}
	close(guest.done)
	deadline := time.Now().Add(2 * time.Second)
	for {
		status, err := account.LoginStatus("session-a", "epoch-a", challenge.LoginID)
		if err != nil {
			t.Fatal(err)
		}
		if status != sessionaccount.LoginPending {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("login cleanup did not finish")
		}
		time.Sleep(time.Millisecond)
	}
	if err := db.GuardSessionAccountAccess(ctx, "session-a", "epoch-a"); !errors.Is(err, store.ErrSessionLoginFenced) {
		t.Fatalf("uncertain login lost fence before Stop: %v", err)
	}
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	tuple, err := db.ReadLifecycleTuple(ctx, "session-a")
	if err != nil || !tuple.Epoch.LoginFenceGenerationNull || tuple.Binding.State != "STOPPED" {
		t.Fatalf("reaped sender plus settled Stop retained fence: %+v %v", tuple, err)
	}
}

func TestSharedAdmissionBlocksAllServicesThroughDetachedLoginCleanup(t *testing.T) {
	t.Parallel()
	for _, closeFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "clean", true: "failed_close"}[closeFails], func(t *testing.T) {
			ctx := context.Background()
			runtime := &fakeRuntime{available: true}
			db, manager := setupManagerAtWithEpochState(t, filepath.Join(t.TempDir(), "admission.sqlite"), runtime, "STARTING")
			createReadyRuntime(t, manager)
			guest := admissionLoginServer{done: make(chan struct{})}
			if closeFails {
				guest.closeErr = errors.New("child still exists")
			}
			var opens atomic.Int32
			opener := func(context.Context, codexsession.SSHAppServerConfig) (sessionaccount.AppServer, error) {
				opens.Add(1)
				return guest, nil
			}
			account, err := sessionaccount.NewService(db, admissionResolver{}, opener, time.Minute, manager.admission)
			if err != nil {
				t.Fatal(err)
			}
			thread, err := sessionthread.NewService(db, admissionResolver{}, func(context.Context, codexsession.SSHAppServerConfig) (sessionthread.AppServer, error) {
				t.Fatal("busy admission opened thread child")
				return nil, nil
			}, store.SessionThreadPin{ModelProvider: "openai", Model: "model-a", Effort: "medium"}, manager.admission)
			if err != nil {
				t.Fatal(err)
			}
			challenge, err := account.StartLogin(ctx, "session-a", "epoch-a")
			if err != nil {
				t.Fatal(err)
			}
			assertBusy := func() {
				if err := manager.Stop(ctx, "session-a", "epoch-a"); !errors.Is(err, sessionadmission.ErrBusy) {
					t.Fatalf("Stop=%v", err)
				}
				if _, err := thread.StartThread(ctx, "session-a", "epoch-a"); !errors.Is(err, sessionadmission.ErrBusy) {
					t.Fatalf("thread=%v", err)
				}
				if _, err := account.ReadAccount(ctx, "session-a", "epoch-a"); !errors.Is(err, sessionadmission.ErrBusy) {
					t.Fatalf("read=%v", err)
				}
			}
			assertBusy()
			close(guest.done)
			deadline := time.Now().Add(2 * time.Second)
			for {
				status, _ := account.LoginStatus("session-a", "epoch-a", challenge.LoginID)
				if status != sessionaccount.LoginPending {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("login did not finish")
				}
				time.Sleep(time.Millisecond)
			}
			if closeFails {
				assertBusy()
				restarted, err := sessionaccount.NewService(db, admissionResolver{}, opener, time.Minute, sessionadmission.NewRegistry())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := restarted.ReadAccount(ctx, "session-a", "epoch-a"); !errors.Is(err, store.ErrSessionLoginFenced) {
					t.Fatalf("restart fence=%v", err)
				}
				if opens.Load() != 1 {
					t.Fatalf("opens=%d", opens.Load())
				}
			} else {
				if _, err := thread.StartThread(ctx, "session-a", "epoch-a"); !errors.Is(err, store.ErrSessionThreadIdentityUnverified) {
					t.Fatalf("unverified identity admitted thread: %v", err)
				}
				if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
					t.Fatal(err)
				}
				tuple, _ := db.ReadLifecycleTuple(ctx, "session-a")
				if !tuple.Epoch.LoginFenceGenerationNull {
					t.Fatal("clean login retained durable fence")
				}
			}
		})
	}
}

func TestLoginFenceBlocksReplacementBeforeAnySuccessorMutation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManagerAtWithEpochState(t, filepath.Join(t.TempDir(), "login-held.sqlite"), runtime, "STARTING")
	createReadyRuntime(t, manager)
	if _, err := db.BeginSessionLogin(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	before := len(runtime.mutationCalls)
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, store.ErrSessionLoginFenced) {
		t.Fatalf("replacement admitted with login fence: %v", err)
	}
	if len(runtime.mutationCalls) != before {
		t.Fatal("fenced replacement sent a mutation")
	}
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	before = len(runtime.mutationCalls)
	if err := manager.Delete(ctx, "session-a", "epoch-a", true); !errors.Is(err, store.ErrSessionLoginFenced) {
		t.Fatalf("delete admitted with login fence: %v", err)
	}
	if len(runtime.mutationCalls) != before {
		t.Fatal("fenced delete sent a mutation")
	}
}
