package sessionthread

// P28-T2 restart follow-up: cross-service integration across a REAL SQLite
// close/reopen with a NEW Service and admission registry.
//
// Fixture limitations (explicit): the guest App Server stays an in-memory
// fake (p28CountingGuest); only the SQLite DB is really closed and
// reopened while the Service and admission registry are reconstructed.
// readyStore bypasses GetSessionRuntimeBinding as well as
// GuardSessionThreadAccess/RequireSessionThreadIdentity; the durable
// lifecycle/thread operations use real SQLite, but guest-binding lookup
// remains mocked. Guard plumbing is covered separately here by an
// explicitly labeled deny-store fixture. Fake readyStore/JWT/account
// values remain non-evidence for trusted identity, revocation, or A/B
// isolation.

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/codexsession"
	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

type p28RestartHarness struct {
	path  string
	db    *store.Store
	guest *p28CountingGuest
	opens int
}

func newP28RestartHarness(t *testing.T) *p28RestartHarness {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "restart.sqlite")
	database, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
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
	stamp := now.Format(time.RFC3339Nano)
	if _, err := fixture.ExecContext(ctx, `INSERT INTO session_runtime_bindings(id,session_id,epoch_id,vmid,generation,state,pending_operation,created_at,updated_at,revision,foreign_write) VALUES('binding-a','session-a','epoch-a',4002,'g1','READY','',?,?,1,0)`, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.ExecContext(ctx, `UPDATE session_epochs SET runtime_binding_id='binding-a',revision=revision+1 WHERE id='epoch-a'`); err != nil {
		t.Fatal(err)
	}
	if err := fixture.Close(); err != nil {
		t.Fatal(err)
	}
	harness := &p28RestartHarness{path: path, db: database, guest: &p28CountingGuest{}}
	t.Cleanup(func() { _ = harness.db.Close() })
	return harness
}

func (h *p28RestartHarness) opener() Opener {
	return func(context.Context, codexsession.SSHAppServerConfig) (AppServer, error) {
		h.opens++
		return h.guest, nil
	}
}

func (h *p28RestartHarness) newService(t *testing.T, backend Store) *Service {
	t.Helper()
	service, err := NewService(backend, fakeResolver{}, h.opener(), testPin)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

// reopen really closes the SQLite DB and rebuilds the Service with a fresh
// default admission registry around the reopened store.
func (h *p28RestartHarness) reopen(t *testing.T, backend func(*store.Store) Store) *Service {
	t.Helper()
	if err := h.db.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(h.path)
	if err != nil {
		t.Fatal(err)
	}
	h.db = database
	return h.newService(t, backend(database))
}

func (h *p28RestartHarness) stored(t *testing.T) store.SessionEpochThread {
	t.Helper()
	thread, err := h.db.GetSessionEpochThread(context.Background(), "session-a", "epoch-a")
	if err != nil {
		t.Fatal(err)
	}
	return thread
}

func TestP28UnknownIntentSurvivesRestartWithoutReplay(t *testing.T) {
	harness := newP28RestartHarness(t)
	ctx := context.Background()
	harness.guest.startErr = errors.New("connection lost")
	service := harness.newService(t, readyStore{harness.db})
	if _, err := service.StartThread(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrThreadUnknown) {
		t.Fatalf("first StartThread() = %v; want ErrThreadUnknown", err)
	}
	if harness.guest.starts != 1 || harness.opens != 1 || harness.guest.lists != 1 {
		t.Fatalf("starts=%d opens=%d lists=%d; want 1/1/1", harness.guest.starts, harness.opens, harness.guest.lists)
	}

	// Capture the original persisted intent BEFORE close/reopen: every
	// later check must match this exact instant, pin and binding — a
	// timestamp rewritten during reopen must fail, not pass.
	original := harness.stored(t)
	if original.State != "UNKNOWN" || original.ProviderThreadID != "" || original.IntentAt.IsZero() || original.Pin != testPin {
		t.Fatalf("pre-restart stored = %+v; want UNKNOWN with intent/pin, no binding", original)
	}
	service = harness.reopen(t, func(db *store.Store) Store { return readyStore{db} })
	assertSameIntent := func(step string, wantLists int) {
		t.Helper()
		stored := harness.stored(t)
		if stored.SessionID != original.SessionID || stored.EpochID != original.EpochID ||
			stored.State != "UNKNOWN" || stored.ProviderThreadID != "" ||
			stored.Pin != testPin || !stored.IntentAt.Equal(original.IntentAt) {
			t.Fatalf("%s: stored = %+v; want the SAME persisted intent as %+v", step, stored, original)
		}
		if harness.guest.starts != 1 || harness.opens != wantLists || harness.guest.lists != wantLists {
			t.Fatalf("%s: starts=%d opens=%d lists=%d; restart must only observe, never replay",
				step, harness.guest.starts, harness.opens, harness.guest.lists)
		}
	}
	if _, err := service.StartThread(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrThreadUnknown) {
		t.Fatalf("post-restart StartThread() = %v; want ErrThreadUnknown", err)
	}
	assertSameIntent("post-restart start", 2)
	if _, err := service.Reconcile(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrThreadUnknown) {
		t.Fatalf("post-restart Reconcile() = %v; want ErrThreadUnknown", err)
	}
	assertSameIntent("post-restart reconcile", 3)

	harness.guest.reveal = true
	bound, err := service.Reconcile(ctx, "session-a", "epoch-a")
	if err != nil || bound.ThreadID != "p28-thread-a" || bound.State != "ACTIVE" || bound.Pin != testPin {
		t.Fatalf("Reconcile() after reveal = %+v, %v", bound, err)
	}
	if harness.guest.starts != 1 || harness.guest.lists != 4 {
		t.Fatalf("starts=%d lists=%d; binding must reuse the single pre-restart start", harness.guest.starts, harness.guest.lists)
	}
	final := harness.stored(t)
	if final.State != "ACTIVE" || final.ProviderThreadID != "p28-thread-a" || final.Pin != testPin || !final.IntentAt.Equal(original.IntentAt) {
		t.Fatalf("final persisted binding = %+v; want ACTIVE on the original intent", final)
	}
	if again, err := service.StartThread(ctx, "session-a", "epoch-a"); err != nil || again.ThreadID != "p28-thread-a" || harness.guest.starts != 1 {
		t.Fatalf("repeat StartThread() = %+v, %v (starts=%d)", again, err, harness.guest.starts)
	}
}

func TestP28ActiveBindingSurvivesRestartAndVerify(t *testing.T) {
	harness := newP28RestartHarness(t)
	ctx := context.Background()
	service := harness.newService(t, readyStore{harness.db})
	first, err := service.StartThread(ctx, "session-a", "epoch-a")
	if err != nil || first.ThreadID != "p28-thread-a" || first.State != "ACTIVE" {
		t.Fatalf("StartThread() = %+v, %v", first, err)
	}

	service = harness.reopen(t, func(db *store.Store) Store { return readyStore{db} })
	again, err := service.StartThread(ctx, "session-a", "epoch-a")
	if err != nil || again.ThreadID != "p28-thread-a" || again.Pin != testPin {
		t.Fatalf("post-restart StartThread() = %+v, %v", again, err)
	}
	verified, err := service.VerifyThread(ctx, "session-a", "epoch-a")
	if err != nil || verified.ThreadID != "p28-thread-a" || verified.Pin != testPin {
		t.Fatalf("post-restart VerifyThread() = %+v, %v", verified, err)
	}
	if harness.guest.starts != 1 {
		t.Fatalf("starts=%d; reconstruction must not start another thread", harness.guest.starts)
	}
	mismatched := harness.guest.server[0]
	mismatched.Model = "model-b"
	harness.guest.server[0] = mismatched
	if _, err := service.VerifyThread(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrThreadUnknown) {
		t.Fatalf("VerifyThread() with mismatched pin = %v; want ErrThreadUnknown", err)
	}
	stored := harness.stored(t)
	if stored.State != "ACTIVE" || stored.ProviderThreadID != "p28-thread-a" || stored.Pin != testPin {
		t.Fatalf("failed verify rewrote the persisted binding: %+v", stored)
	}
}

// p28DenyStore is an explicitly labeled guard-denial fixture: it delegates
// every Store call to real SQLite except the two admission guards, which
// fail with sentinel errors. It tests guard plumbing only.
type p28DenyStore struct {
	*store.Store
	accessErr   error
	identityErr error
}

func (d *p28DenyStore) GuardSessionThreadAccess(context.Context, string, string) error {
	return d.accessErr
}

func (d *p28DenyStore) RequireSessionThreadIdentity(context.Context, string, string) error {
	return d.identityErr
}

func TestP28ReconstructedServiceDeniesGuardedAccess(t *testing.T) {
	accessDenied := errors.New("p28 denied session thread access")
	identityDenied := errors.New("p28 denied session thread identity")
	for _, test := range []struct {
		name        string
		accessErr   error
		identityErr error
	}{
		{name: "access denied", accessErr: accessDenied},
		{name: "identity denied", identityErr: identityDenied},
	} {
		t.Run(test.name, func(t *testing.T) {
			harness := newP28RestartHarness(t)
			ctx := context.Background()
			// Real close/reopen first: the deny-store wraps the REOPENED
			// store and the Service/registry are reconstructed around it.
			service := harness.reopen(t, func(db *store.Store) Store {
				return &p28DenyStore{Store: db, accessErr: test.accessErr, identityErr: test.identityErr}
			})
			want := test.accessErr
			if want == nil {
				want = test.identityErr
			}
			denied := func(step string, call func() error) {
				t.Helper()
				before := harness.stored(t)
				if err := call(); !errors.Is(err, want) {
					t.Fatalf("%s = %v; want %v", step, err, want)
				}
				// Compare the COMPLETE persisted snapshot: no field —
				// state, pin, intent or binding — may change unnoticed.
				if after := harness.stored(t); !reflect.DeepEqual(after, before) {
					t.Fatalf("%s changed persisted state:\nbefore = %+v\nafter  = %+v", step, before, after)
				}
			}
			denied("StartThread()", func() error {
				_, err := service.StartThread(ctx, "session-a", "epoch-a")
				return err
			})
			denied("Reconcile()", func() error {
				_, err := service.Reconcile(ctx, "session-a", "epoch-a")
				return err
			})
			denied("VerifyThread()", func() error {
				_, err := service.VerifyThread(ctx, "session-a", "epoch-a")
				return err
			})
			if harness.opens != 0 || harness.guest.starts != 0 || harness.guest.lists != 0 {
				t.Fatalf("opens=%d starts=%d lists=%d; denial must precede any child open or guest RPC",
					harness.opens, harness.guest.starts, harness.guest.lists)
			}
		})
	}
}
