package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func newThreadTestEpochs(t *testing.T) (*Store, context.Context, time.Time) {
	t.Helper()
	ctx := context.Background()
	store := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	if err := store.CreateSession(ctx, Session{ID: "session-1", Title: "Repo work", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateSession(ctx, Session{ID: "session-2", Title: "Repo work 2", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateSessionEpoch(ctx, SessionEpoch{ID: "epoch-1", SessionID: "session-1", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "STARTING", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateSessionEpoch(ctx, SessionEpoch{ID: "epoch-2", SessionID: "session-2", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "STARTING", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	return store, ctx, now
}

var testPin = SessionThreadPin{ModelProvider: "openai", Model: "model-a", Effort: "medium"}

func TestSessionEpochThreadActivatesOnlyAfterIntent(t *testing.T) {
	store, ctx, now := newThreadTestEpochs(t)
	if err := store.ActivateSessionEpochThread(ctx, "session-1", "epoch-1", "thread-a"); !errors.Is(err, ErrSessionThreadState) {
		t.Fatalf("activate without intent = %v", err)
	}
	if err := store.RecordSessionEpochThreadIntent(ctx, "session-1", "epoch-1", testPin, now); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordSessionEpochThreadIntent(ctx, "session-1", "epoch-1", testPin, now); !errors.Is(err, ErrSessionThreadState) {
		t.Fatalf("second intent = %v; an existing intent must be reconciled", err)
	}
	if err := store.ActivateSessionEpochThread(ctx, "session-1", "epoch-1", "thread-a"); err != nil {
		t.Fatal(err)
	}
	if err := store.ActivateSessionEpochThread(ctx, "session-1", "epoch-1", "thread-a"); err != nil {
		t.Fatalf("idempotent activate: %v", err)
	}
	if err := store.ActivateSessionEpochThread(ctx, "session-1", "epoch-1", "thread-b"); !errors.Is(err, ErrSessionThreadState) {
		t.Fatalf("rebind = %v", err)
	}
	thread, err := store.GetSessionEpochThread(ctx, "session-1", "epoch-1")
	if err != nil || thread.State != "ACTIVE" || thread.ProviderThreadID != "thread-a" || thread.Pin != testPin || !thread.IntentAt.Equal(now) {
		t.Fatalf("thread = %+v, %v", thread, err)
	}
	if err := store.ClearSessionEpochThreadIntent(ctx, "session-1", "epoch-1"); !errors.Is(err, ErrSessionThreadState) {
		t.Fatalf("clear a bound thread = %v", err)
	}
	if _, err := store.db.ExecContext(ctx, "UPDATE session_epochs SET thread_model = 'other' WHERE id = 'epoch-1'"); err == nil {
		t.Fatal("the model pin of a bound thread changed")
	}

	// A second nonterminal epoch of the same Session cannot be created.
	if err := store.CreateSessionEpoch(ctx, SessionEpoch{ID: "epoch-1b", SessionID: "session-1", Sequence: 2, Backend: "codex-a", IdentityID: "identity-a", State: "STARTING", StartedAt: now}); err == nil {
		t.Fatal("second nonterminal epoch on same session was allowed, want error")
	}
	if _, err := store.GetSessionEpochThread(ctx, "session-1", "missing"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("missing epoch = %v", err)
	}
}

func TestSessionEpochThreadUnknownIsReconciledNotReplaced(t *testing.T) {
	store, ctx, now := newThreadTestEpochs(t)
	if err := store.MarkSessionEpochThreadUnknown(ctx, "session-1", "epoch-1"); !errors.Is(err, ErrSessionThreadState) {
		t.Fatalf("UNKNOWN without intent = %v", err)
	}
	if err := store.RecordSessionEpochThreadIntent(ctx, "session-1", "epoch-1", testPin, now); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSessionEpochThreadUnknown(ctx, "session-1", "epoch-1"); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordSessionEpochThreadIntent(ctx, "session-1", "epoch-1", testPin, now); !errors.Is(err, ErrSessionThreadState) {
		t.Fatalf("new intent over UNKNOWN = %v", err)
	}
	// Observation found nothing: the intent may be cleared and retried.
	if err := store.ClearSessionEpochThreadIntent(ctx, "session-1", "epoch-1"); err != nil {
		t.Fatal(err)
	}
	thread, err := store.GetSessionEpochThread(ctx, "session-1", "epoch-1")
	if err != nil || thread.State != "STARTING" || thread.Pin != (SessionThreadPin{}) || !thread.IntentAt.IsZero() {
		t.Fatalf("cleared thread = %+v, %v", thread, err)
	}
	// Observation found the thread: UNKNOWN activates it.
	if err := store.RecordSessionEpochThreadIntent(ctx, "session-1", "epoch-1", testPin, now); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSessionEpochThreadUnknown(ctx, "session-1", "epoch-1"); err != nil {
		t.Fatal(err)
	}
	if err := store.ActivateSessionEpochThread(ctx, "session-1", "epoch-1", "thread-a"); err != nil {
		t.Fatalf("activate after UNKNOWN: %v", err)
	}
	for _, bad := range []SessionThreadPin{{}, {ModelProvider: "openai", Model: "m"}, {ModelProvider: " openai", Model: "m", Effort: "low"}} {
		if err := store.RecordSessionEpochThreadIntent(ctx, "session-2", "epoch-2", bad, now); !errors.Is(err, ErrSessionInvalid) {
			t.Fatalf("pin %+v = %v", bad, err)
		}
	}
}
