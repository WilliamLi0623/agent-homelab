package sessionthread

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/codexsession"
	"github.com/WilliamLi0623/codex-homelab/internal/sessionadmission"
	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

var testPin = store.SessionThreadPin{ModelProvider: "openai", Model: "model-a", Effort: "medium"}

type fakeResolver struct{}

func (fakeResolver) Resolve(context.Context, store.SessionRuntimeBinding) (codexsession.SSHAppServerConfig, error) {
	return codexsession.SSHAppServerConfig{Address: "192.0.2.40"}, nil
}

type fakeGuest struct {
	notLoggedIn bool
	startErr    error
	created     []codexsession.AppServerThread
	starts      int
	lastOptions codexsession.ThreadStartOptions
	closed      int
	closeErr    error
	onList      func()
}

func (g *fakeGuest) ReadAccount(context.Context) (codexsession.AppServerAccount, error) {
	if g.notLoggedIn {
		return codexsession.AppServerAccount{}, codexsession.ErrAccountNotLoggedIn
	}
	return codexsession.AppServerAccount{Type: "chatgpt", PlanType: "plus"}, nil
}

func (g *fakeGuest) StartThread(_ context.Context, options codexsession.ThreadStartOptions) (codexsession.AppServerThread, error) {
	g.starts++
	g.lastOptions = options
	source := codexsession.SessionThreadSource
	effort := options.Effort
	thread := codexsession.AppServerThread{ID: "thread-" + string(rune('a'+len(g.created))), CWD: options.CWD, ModelProvider: options.ModelProvider, Model: options.Model, ReasoningEffort: &effort, ThreadSource: &source, CreatedAt: time.Now().Unix()}
	g.created = append(g.created, thread)
	if g.startErr != nil {
		return codexsession.AppServerThread{}, g.startErr
	}
	return thread, nil
}

func (g *fakeGuest) ListThreads(context.Context, int, string) (codexsession.ThreadPage, error) {
	if g.onList != nil {
		g.onList()
	}
	return codexsession.ThreadPage{Threads: g.created}, nil
}

func (g *fakeGuest) ResumeThread(_ context.Context, id string) (codexsession.AppServerThread, error) {
	for _, thread := range g.created {
		if thread.ID == id {
			return thread, nil
		}
	}
	return codexsession.AppServerThread{}, errors.New("no such thread")
}

func (g *fakeGuest) Close(context.Context) error { g.closed++; return g.closeErr }

func TestFailedThreadCleanupRetainsSharedAdmission(t *testing.T) {
	service, _, guest := newTestService(t)
	guest.closeErr = errors.New("sender was not reaped")
	if _, err := service.StartThread(context.Background(), "session-a", "epoch-a"); err == nil {
		t.Fatal("close error hidden")
	}
	if _, err := service.VerifyThread(context.Background(), "session-a", "epoch-a"); !errors.Is(err, sessionadmission.ErrBusy) {
		t.Fatalf("failed cleanup admitted resume: %v", err)
	}
	if guest.closed != 1 {
		t.Fatal("failed cleanup opened another child")
	}
}

func newTestService(t *testing.T) (*Service, *store.Store, *fakeGuest) {
	t.Helper()
	ctx := context.Background()
	path := t.TempDir() + "/thread.sqlite"
	database, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	now := time.Now().UTC()
	if err := database.CreateSession(ctx, store.Session{ID: "session-a", Title: "work", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateSessionEpoch(ctx, store.SessionEpoch{ID: "epoch-a", SessionID: "session-a", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "STARTING", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	fixture, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	stamp := now.Format(time.RFC3339Nano)
	if _, err := fixture.ExecContext(ctx, `INSERT INTO session_runtime_bindings(id,session_id,epoch_id,vmid,generation,state,pending_operation,created_at,updated_at,revision,foreign_write) VALUES('binding-a','session-a','epoch-a',4002,'g1','READY','',?,?,1,0)`, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.ExecContext(ctx, `UPDATE session_epochs SET runtime_binding_id='binding-a',revision=revision+1 WHERE id='epoch-a'`); err != nil {
		t.Fatal(err)
	}
	guest := &fakeGuest{}
	service, err := NewService(readyStore{database}, fakeResolver{}, func(context.Context, codexsession.SSHAppServerConfig) (AppServer, error) { return guest, nil }, testPin)
	if err != nil {
		t.Fatal(err)
	}
	return service, database, guest
}

func TestThreadObservationRefusesEpochSupersededDuringList(t *testing.T) {
	ctx := context.Background()
	service, database, guest := newTestService(t)
	guest.startErr = errors.New("lost start response")
	guest.onList = func() {
		guest.onList = nil
		if err := database.CreateSessionEpoch(ctx, store.SessionEpoch{ID: "epoch-next", SessionID: "session-a", Sequence: 2, Backend: "codex-a", IdentityID: "identity-a", State: "STOPPED", StartedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := service.StartThread(ctx, "session-a", "epoch-a"); err == nil {
		t.Fatal("stale list activated superseded epoch")
	}
	stored, err := database.GetSessionEpochThread(ctx, "session-a", "epoch-a")
	if err != nil || stored.State != "UNKNOWN" || stored.ProviderThreadID != "" {
		t.Fatalf("stale list changed epoch: %+v %v", stored, err)
	}
}

type definiteRefusalGuest struct{ *fakeGuest }

func (g definiteRefusalGuest) StartThread(_ context.Context, options codexsession.ThreadStartOptions) (codexsession.AppServerThread, error) {
	g.starts++
	g.lastOptions = options
	return codexsession.AppServerThread{}, &codexsession.ProtocolRPCError{Method: "thread/start", Code: -32602}
}

func TestDefiniteThreadStartRPCRefusalClearsOnlyItsIntent(t *testing.T) {
	ctx := context.Background()
	service, database, guest := newTestService(t)
	service.open = func(context.Context, codexsession.SSHAppServerConfig) (AppServer, error) {
		return definiteRefusalGuest{guest}, nil
	}
	var refusal *codexsession.ProtocolRPCError
	if _, err := service.StartThread(ctx, "session-a", "epoch-a"); !errors.As(err, &refusal) {
		t.Fatalf("definite RPC refusal hidden: %v", err)
	}
	stored, err := database.GetSessionEpochThread(ctx, "session-a", "epoch-a")
	if err != nil || stored.State != "STARTING" || !stored.IntentAt.IsZero() || stored.ProviderThreadID != "" || stored.Pin != (store.SessionThreadPin{}) || guest.starts != 1 {
		t.Fatalf("definite refusal kept intent or replayed: %+v %v starts=%d", stored, err, guest.starts)
	}
}

// readyStore reports a READY binding without running the runtime manager.
type readyStore struct{ *store.Store }

func (readyStore) GuardSessionThreadAccess(context.Context, string, string) error     { return nil }
func (readyStore) RequireSessionThreadIdentity(context.Context, string, string) error { return nil }

func (readyStore) GetSessionRuntimeBinding(_ context.Context, sessionID, epochID string) (store.SessionRuntimeBinding, error) {
	return store.SessionRuntimeBinding{ID: "binding-a", SessionID: sessionID, EpochID: epochID, Generation: "g1", VMID: 4002, State: "READY"}, nil
}

func TestStartThreadBindsOnceAndActivatesTheEpoch(t *testing.T) {
	service, database, guest := newTestService(t)
	ctx := context.Background()
	thread, err := service.StartThread(ctx, "session-a", "epoch-a")
	if err != nil || thread.ThreadID != "thread-a" || thread.State != "ACTIVE" || thread.Pin != testPin {
		t.Fatalf("StartThread() = %+v, %v", thread, err)
	}
	if guest.lastOptions.CWD != WorkspaceDir || guest.lastOptions.Config["sandbox_mode"] != "danger-full-access" || guest.lastOptions.Config["approval_policy"] != "never" {
		t.Fatalf("thread options = %+v", guest.lastOptions)
	}
	again, err := service.StartThread(ctx, "session-a", "epoch-a")
	if err != nil || again.ThreadID != "thread-a" || guest.starts != 1 {
		t.Fatalf("repeat StartThread() = %+v, %v (starts=%d)", again, err, guest.starts)
	}
	if verified, err := service.VerifyThread(ctx, "session-a", "epoch-a"); err != nil || verified.ThreadID != "thread-a" {
		t.Fatalf("VerifyThread() = %+v, %v", verified, err)
	}
	stored, _ := database.GetSessionEpochThread(ctx, "session-a", "epoch-a")
	if stored.State != "ACTIVE" || stored.ProviderThreadID != "thread-a" {
		t.Fatalf("stored = %+v", stored)
	}
	if guest.closed == 0 {
		t.Fatal("the guest App Server was not closed")
	}
}

func TestStartThreadRequiresALoggedInGuest(t *testing.T) {
	service, database, guest := newTestService(t)
	guest.notLoggedIn = true
	if _, err := service.StartThread(context.Background(), "session-a", "epoch-a"); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("StartThread() = %v; want ErrNotLoggedIn", err)
	}
	stored, _ := database.GetSessionEpochThread(context.Background(), "session-a", "epoch-a")
	if !stored.IntentAt.IsZero() || guest.starts != 0 {
		t.Fatalf("an intent was recorded for a logged-out guest: %+v", stored)
	}
}

func TestLostThreadStartResponseIsReconciledByObservation(t *testing.T) {
	service, database, guest := newTestService(t)
	guest.startErr = errors.New("connection lost")
	thread, err := service.StartThread(context.Background(), "session-a", "epoch-a")
	if err != nil || thread.ThreadID != "thread-a" || thread.State != "ACTIVE" {
		t.Fatalf("StartThread() after lost response = %+v, %v", thread, err)
	}
	if guest.starts != 1 {
		t.Fatalf("thread/start sent %d times; an ambiguous start must never be replayed", guest.starts)
	}
	_ = database
}

func TestAmbiguousObservationStaysUnknown(t *testing.T) {
	service, database, guest := newTestService(t)
	ctx := context.Background()
	source := codexsession.SessionThreadSource
	guest.created = []codexsession.AppServerThread{{ID: "stray", CWD: WorkspaceDir, ModelProvider: "openai", Model: "model-a", ThreadSource: &source, CreatedAt: time.Now().Unix()}}
	guest.startErr = errors.New("connection lost")
	if _, err := service.StartThread(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrThreadUnknown) {
		t.Fatalf("StartThread() = %v; want ErrThreadUnknown", err)
	}
	stored, _ := database.GetSessionEpochThread(ctx, "session-a", "epoch-a")
	if stored.State != "UNKNOWN" || stored.ProviderThreadID != "" {
		t.Fatalf("stored = %+v; want UNKNOWN and unbound", stored)
	}
	if _, err := service.StartThread(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrThreadUnknown) || guest.starts != 1 {
		t.Fatalf("retry = %v (starts=%d); must reconcile, not start again", err, guest.starts)
	}
	// Zero observed threads cannot clear an ambiguous intent without E5's
	// genuinely revoked sender and settled Stop fence.
	guest.created = nil
	if thread, err := service.Reconcile(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrThreadUnknown) {
		t.Fatalf("Reconcile() with no thread = %+v, %v", thread, err)
	}
	stored, _ = database.GetSessionEpochThread(ctx, "session-a", "epoch-a")
	if stored.State != "UNKNOWN" || stored.IntentAt.IsZero() || guest.starts != 1 {
		t.Fatalf("unfenced zero observation lost intent: %+v starts=%d", stored, guest.starts)
	}
}

func TestObservationCountsUnmatchedOldThreadAsAmbiguous(t *testing.T) {
	service, database, guest := newTestService(t)
	guest.created = []codexsession.AppServerThread{{ID: "older-other-pin", CWD: "/different", CreatedAt: 1}}
	guest.startErr = errors.New("lost response")
	if _, err := service.StartThread(context.Background(), "session-a", "epoch-a"); !errors.Is(err, ErrThreadUnknown) {
		t.Fatalf("filtered extra thread authorized binding: %v", err)
	}
	stored, err := database.GetSessionEpochThread(context.Background(), "session-a", "epoch-a")
	if err != nil || stored.State != "UNKNOWN" || stored.ProviderThreadID != "" || stored.IntentAt.IsZero() || guest.starts != 1 {
		t.Fatalf("ambiguous all-thread observation=%+v %v starts=%d", stored, err, guest.starts)
	}
}

type wrongEffortGuest struct{ *fakeGuest }

func (g wrongEffortGuest) StartThread(ctx context.Context, options codexsession.ThreadStartOptions) (codexsession.AppServerThread, error) {
	thread, err := g.fakeGuest.StartThread(ctx, options)
	wrong := "unexpected-effort"
	thread.ReasoningEffort = &wrong
	return thread, err
}

func TestSuccessfulStartRejectsWrongEffortBeforeBinding(t *testing.T) {
	service, database, guest := newTestService(t)
	service.open = func(context.Context, codexsession.SSHAppServerConfig) (AppServer, error) {
		return wrongEffortGuest{guest}, nil
	}
	if _, err := service.StartThread(context.Background(), "session-a", "epoch-a"); !errors.Is(err, ErrThreadUnknown) {
		t.Fatalf("wrong pin bound: %v", err)
	}
	stored, err := database.GetSessionEpochThread(context.Background(), "session-a", "epoch-a")
	if err != nil || stored.State != "UNKNOWN" || stored.ProviderThreadID != "" || stored.IntentAt.IsZero() {
		t.Fatalf("mismatched start=%+v %v", stored, err)
	}
}
