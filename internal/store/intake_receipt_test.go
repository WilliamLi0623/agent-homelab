package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

func TestIntakeReceiptUsesStoredBindingAndChecksRequest(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()
	want := domain.NewTask("task-a", "owner/repo", "main", "change", "card-a")
	for i := 0; i < 2; i++ {
		in := want
		if i == 1 {
			in.ID = "discarded-id"
		}
		got, created, err := s.CreateTask(ctx, in)
		if err != nil || got != want || created != (i == 0) {
			t.Errorf("intake %d: got=%+v created=%v err=%v", i, got, created, err)
		}
	}
	// A corrupted authoritative task must not be paired with the original hash.
	if _, err := s.db.Exec("UPDATE tasks SET objective = 'different work' WHERE id = ?", want.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateTask(ctx, want); !errors.Is(err, ErrIdempotencyConflict) {
		t.Errorf("contradictory intake accepted: %v", err)
	}
}

func TestIntakeRejectsAmbiguousRequestHash(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()
	first := domain.NewTask("task-a", "owner/repo\x00main", "ref", "change", "card-a")
	second := domain.NewTask("task-b", "owner/repo", "main\x00ref", "change", "card-a")
	if taskRequestHash(first) != taskRequestHash(second) {
		t.Fatal("fixture does not reproduce ambiguous field boundaries")
	}
	if _, _, err := s.CreateTask(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateTask(ctx, second); !errors.Is(err, ErrIdempotencyConflict) {
		t.Errorf("different request accepted: %v", err)
	}
	if got, created, err := s.CreateTask(ctx, first); err != nil || created || got.ID != first.ID {
		t.Fatalf("exact replay refused: %+v %v", got, err)
	}
}

func TestIntakeRejectsSharedTaskBinding(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()
	want := domain.NewTask("task-a", "owner/repo", "main", "change", "card-a")
	if _, _, err := s.CreateTask(ctx, want); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("INSERT INTO task_intake(idempotency_key, task_id, request_hash, created_at) SELECT 'card-b', task_id, request_hash, created_at FROM task_intake WHERE idempotency_key = 'card-a'"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"card-a", "card-b"} {
		want.IdempotencyKey = key
		if _, _, err := s.CreateTask(ctx, want); !errors.Is(err, ErrIdempotencyConflict) {
			t.Errorf("two keys claimed the same task: key=%s err=%v", key, err)
		}
	}
	if _, err := s.db.Exec("DELETE FROM task_intake WHERE idempotency_key = 'card-b'"); err != nil {
		t.Fatal(err)
	}
	want.IdempotencyKey = "card-a"
	if got, created, err := s.CreateTask(ctx, want); err != nil || created || got.ID != want.ID {
		t.Fatalf("unique binding control: %+v %v", got, err)
	}
}

func TestIntakeCreationRejectsOrphanedBinding(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()
	want := domain.NewTask("task-a", "owner/repo", "main", "change", "card-a")
	if _, err := s.db.Exec("INSERT INTO task_intake(idempotency_key, task_id, request_hash, created_at) VALUES('card-b', ?, ?, ?)", want.ID, taskRequestHash(want), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateTask(ctx, want); !errors.Is(err, ErrIdempotencyConflict) {
		t.Errorf("created a task with two intake keys: %v", err)
	}
	if _, err := s.GetTask(ctx, want.ID); !errors.Is(err, ErrTaskNotFound) {
		t.Errorf("refused creation persisted a task: %v", err)
	}
	var events int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM task_events WHERE task_id = ?", want.ID).Scan(&events); err != nil || events != 0 {
		t.Fatalf("refused creation persisted events: count=%d err=%v", events, err)
	}
	if _, err := s.db.Exec("DELETE FROM task_intake WHERE idempotency_key = 'card-b'"); err != nil {
		t.Fatal(err)
	}
	if got, created, err := s.CreateTask(ctx, want); err != nil || !created || got != want {
		t.Fatalf("new binding control: %+v created=%v err=%v", got, created, err)
	}
}

func TestIntakeAndQuotaWritersWaitForConcurrentWriter(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"intake", "quota"} {
		t.Run(operation, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "controller.sqlite")
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			other, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			ctx := context.Background()
			initial := RoutingState{Mode: "normal", Generation: 1, ObservedAt: time.Now().UTC()}
			if err := s.SetRoutingState(ctx, initial); err != nil {
				t.Fatal(err)
			}
			tx, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, "UPDATE routing_state SET generation = 2 WHERE id = 1"); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				if operation == "intake" {
					_, _, err := other.CreateTask(ctx, domain.NewTask("task-a", "owner/repo", "main", "change", "card-a"))
					done <- err
				} else {
					done <- other.SetRoutingState(ctx, RoutingState{Mode: "quota_fallback", Generation: 3, ObservedAt: initial.ObservedAt.Add(time.Second)})
				}
			}()
			var early bool
			select {
			case err := <-done:
				early = true
				t.Errorf("writer returned before lock release: %v", err)
			case <-time.After(300 * time.Millisecond):
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if !early {
				select {
				case err := <-done:
					if err != nil {
						t.Fatalf("writer did not wait: %v", err)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("writer never completed")
				}
			}
			if operation == "intake" {
				got, created, err := other.CreateTask(ctx, domain.NewTask("discarded-id", "owner/repo", "main", "change", "card-a"))
				if err != nil || created || got.ID != "task-a" || got.IdempotencyKey != "card-a" {
					t.Errorf("concurrent intake missing: %+v %v", got, err)
				}
			} else {
				got, err := other.GetRoutingState(ctx)
				if err != nil || got.Generation != 3 || got.Mode != "quota_fallback" {
					t.Errorf("quota update missing: %+v %v", got, err)
				}
			}
		})
	}
}
