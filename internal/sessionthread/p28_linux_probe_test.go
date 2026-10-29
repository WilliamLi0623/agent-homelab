package sessionthread

// P28-T2 residual Linux feasibility regressions: VerifyThread rejects a
// resumed thread whose model pin no longer matches, repeated observation
// of an UNKNOWN epoch binds exactly once without replaying thread/start,
// and Reconcile without a recorded intent is refused.

import (
	"context"
	"errors"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/codexsession"
)

func TestP28VerifyThreadRejectsPinMismatch(t *testing.T) {
	service, database, guest := newTestService(t)
	ctx := context.Background()
	if _, err := service.StartThread(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	if len(guest.created) != 1 {
		t.Fatalf("created=%d; want the single bound thread", len(guest.created))
	}
	mismatched := guest.created[0]
	mismatched.Model = "model-b"
	guest.created[0] = mismatched
	if _, err := service.VerifyThread(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrThreadUnknown) {
		t.Fatalf("VerifyThread() with mismatched pin = %v; want ErrThreadUnknown", err)
	}
	stored, err := database.GetSessionEpochThread(ctx, "session-a", "epoch-a")
	if err != nil || stored.State != "ACTIVE" || stored.ProviderThreadID != "thread-a" || stored.Pin != testPin {
		t.Fatalf("failed verify changed the binding: %+v %v", stored, err)
	}
}

// TestP28BoundThreadReadsAreIdempotentWithoutReplay documents the ACTIVE
// fast path: once an epoch is bound, repeated StartThread/Reconcile calls
// return the bound thread without another observation or thread/start.
// (Renamed per review: this scenario never stays UNKNOWN.)
func TestP28BoundThreadReadsAreIdempotentWithoutReplay(t *testing.T) {
	service, _, guest := newTestService(t)
	ctx := context.Background()
	guest.startErr = errors.New("connection lost")
	first, err := service.StartThread(ctx, "session-a", "epoch-a")
	if err != nil || first.ThreadID != "thread-a" || first.State != "ACTIVE" {
		t.Fatalf("StartThread() after lost response = %+v, %v", first, err)
	}
	// The ambiguous start was resolved by observation; repeated
	// observation must return the bound thread without a second start.
	reconciled, err := service.Reconcile(ctx, "session-a", "epoch-a")
	if err != nil || reconciled.ThreadID != "thread-a" {
		t.Fatalf("Reconcile() = %+v, %v; want the bound thread", reconciled, err)
	}
	again, err := service.StartThread(ctx, "session-a", "epoch-a")
	if err != nil || again.ThreadID != "thread-a" {
		t.Fatalf("repeat StartThread() = %+v, %v; want the bound thread", again, err)
	}
	if guest.starts != 1 {
		t.Fatalf("thread/start sent %d times; observation must never replay the sender", guest.starts)
	}
}

func TestP28ReconcileWithoutIntentRefusesEpochState(t *testing.T) {
	service, database, _ := newTestService(t)
	ctx := context.Background()
	if _, err := service.Reconcile(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrEpochState) {
		t.Fatalf("Reconcile() without intent = %v; want ErrEpochState", err)
	}
	stored, err := database.GetSessionEpochThread(ctx, "session-a", "epoch-a")
	if err != nil || !stored.IntentAt.IsZero() || stored.ProviderThreadID != "" {
		t.Fatalf("refused reconcile changed the epoch: %+v %v", stored, err)
	}
}

// p28CountingGuest is an owned observation fixture: thread/start always
// reports a lost response after creating a server-side thread, while
// thread/list hides that thread until reveal is set. Every list call is
// counted so repeated UNKNOWN observations are proven, not assumed.
type p28CountingGuest struct {
	startErr error
	reveal   bool
	starts   int
	lists    int
	closed   int
	server   []codexsession.AppServerThread
}

func (g *p28CountingGuest) ReadAccount(context.Context) (codexsession.AppServerAccount, error) {
	return codexsession.AppServerAccount{Type: "chatgpt", PlanType: "plus"}, nil
}

func (g *p28CountingGuest) StartThread(_ context.Context, options codexsession.ThreadStartOptions) (codexsession.AppServerThread, error) {
	g.starts++
	effort := options.Effort
	created := codexsession.AppServerThread{
		ID: "p28-thread-a", CWD: options.CWD,
		ModelProvider: options.ModelProvider, Model: options.Model,
		ReasoningEffort: &effort,
	}
	g.server = append(g.server, created)
	if g.startErr != nil {
		return codexsession.AppServerThread{}, g.startErr
	}
	return created, nil
}

func (g *p28CountingGuest) ListThreads(context.Context, int, string) (codexsession.ThreadPage, error) {
	g.lists++
	if !g.reveal {
		return codexsession.ThreadPage{}, nil
	}
	return codexsession.ThreadPage{Threads: append([]codexsession.AppServerThread(nil), g.server...)}, nil
}

func (g *p28CountingGuest) ResumeThread(_ context.Context, id string) (codexsession.AppServerThread, error) {
	for _, thread := range g.server {
		if thread.ID == id {
			return thread, nil
		}
	}
	return codexsession.AppServerThread{}, errors.New("no such thread")
}

func (g *p28CountingGuest) Close(context.Context) error { g.closed++; return nil }

func TestP28RepeatedUnknownObservationsKeepIntentWithoutReplay(t *testing.T) {
	service, database, _ := newTestService(t)
	ctx := context.Background()
	guest := &p28CountingGuest{startErr: errors.New("connection lost")}
	service.open = func(context.Context, codexsession.SSHAppServerConfig) (AppServer, error) {
		return guest, nil
	}
	assertUnknown := func(step string, wantLists int) {
		t.Helper()
		stored, err := database.GetSessionEpochThread(ctx, "session-a", "epoch-a")
		if err != nil || stored.State != "UNKNOWN" || stored.ProviderThreadID != "" ||
			stored.IntentAt.IsZero() || stored.Pin != testPin {
			t.Fatalf("%s: stored = %+v, %v; want UNKNOWN with recorded intent pin, no binding", step, stored, err)
		}
		if guest.starts != 1 || guest.lists != wantLists {
			t.Fatalf("%s: starts=%d lists=%d; want exactly one start and %d lists", step, guest.starts, guest.lists, wantLists)
		}
	}
	if _, err := service.StartThread(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrThreadUnknown) {
		t.Fatalf("first StartThread() = %v; want ErrThreadUnknown", err)
	}
	assertUnknown("lost start", 1)
	// Repeated calls must re-observe, never replay thread/start.
	if _, err := service.StartThread(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrThreadUnknown) {
		t.Fatalf("second StartThread() = %v; want ErrThreadUnknown", err)
	}
	assertUnknown("repeat start", 2)
	if _, err := service.Reconcile(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrThreadUnknown) {
		t.Fatalf("Reconcile() = %v; want ErrThreadUnknown", err)
	}
	assertUnknown("reconcile", 3)
	// Revealing the one created thread binds it with no new start.
	guest.reveal = true
	bound, err := service.Reconcile(ctx, "session-a", "epoch-a")
	if err != nil || bound.ThreadID != "p28-thread-a" || bound.State != "ACTIVE" || bound.Pin != testPin {
		t.Fatalf("Reconcile() after reveal = %+v, %v", bound, err)
	}
	if guest.starts != 1 || guest.lists != 4 {
		t.Fatalf("starts=%d lists=%d; binding must reuse the single ambiguous start", guest.starts, guest.lists)
	}
}
