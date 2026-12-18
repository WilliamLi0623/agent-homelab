package store

import (
	"context"
	"errors"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

func TestMigration26OwnerPrincipalAndIdempotencyLookup(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()

	var version int
	if err := s.db.QueryRowContext(ctx, "SELECT MAX(version) FROM schema_migrations").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < migration26Version {
		t.Fatalf("schema version = %d, want >= %d", version, migration26Version)
	}

	taskA := domain.NewTask("own-a", "owner/repo", "main", "goal", "key-shared")
	taskA.OwnerPrincipal = "hermes"
	created, wasCreated, err := s.CreateTask(ctx, taskA)
	if err != nil || !wasCreated || created.OwnerPrincipal != "hermes" {
		t.Fatalf("CreateTask() = (%+v, %v, %v)", created, wasCreated, err)
	}

	// Same principal and fields stays idempotent.
	taskDup := domain.NewTask("own-a-dup", "owner/repo", "main", "goal", "key-shared")
	taskDup.OwnerPrincipal = "hermes"
	gotDup, wasCreated, err := s.CreateTask(ctx, taskDup)
	if err != nil || wasCreated || gotDup.ID != created.ID {
		t.Fatalf("idempotent duplicate = (%+v, %v, %v)", gotDup, wasCreated, err)
	}

	// Different principal with the same idempotency key and fields must conflict.
	taskOther := domain.NewTask("own-b", "owner/repo", "main", "goal", "key-shared")
	taskOther.OwnerPrincipal = "other"
	if _, _, err := s.CreateTask(ctx, taskOther); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("cross-principal duplicate error = %v, want ErrIdempotencyConflict", err)
	}

	lookedUp, err := s.GetTaskByIdempotencyKey(ctx, "key-shared")
	if err != nil {
		t.Fatalf("GetTaskByIdempotencyKey() error = %v", err)
	}
	if lookedUp.ID != created.ID || lookedUp.OwnerPrincipal != "hermes" || lookedUp.IdempotencyKey != "key-shared" {
		t.Fatalf("lookedUp = %+v", lookedUp)
	}

	if _, err := s.GetTaskByIdempotencyKey(ctx, "missing-key"); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("missing key error = %v, want ErrTaskNotFound", err)
	}
}
