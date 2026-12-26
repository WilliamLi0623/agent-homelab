package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

func TestListTaskEventsAfterReturnsOnlyEventsAfterCursor(t *testing.T) {
	t.Parallel()
	database, err := Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	task := domain.NewTask("task-events", "owner/repository", "main", "inspect", "events-request")
	if _, _, err := database.CreateTask(context.Background(), task); err != nil {
		t.Fatalf("CreateTask() error = %v", err)
	}
	if _, err := database.AppendUserMessage(context.Background(), task.ID, "follow up"); err != nil {
		t.Fatalf("AppendUserMessage() error = %v", err)
	}
	all, err := database.ListTaskEvents(context.Background(), task.ID)
	if err != nil || len(all) != 2 {
		t.Fatalf("ListTaskEvents() = %d, %v; want two events", len(all), err)
	}

	after, err := database.ListTaskEventsAfter(context.Background(), task.ID, all[0].ID)
	if err != nil {
		t.Fatalf("ListTaskEventsAfter() error = %v", err)
	}
	if len(after) != 1 || after[0].ID != all[1].ID {
		t.Fatalf("events after cursor = %+v, want only %q", after, all[1].ID)
	}
}

func TestListTaskEventsAfterRejectsUnknownCursor(t *testing.T) {
	t.Parallel()
	database, err := Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	task := domain.NewTask("task-events", "owner/repository", "main", "inspect", "events-request")
	if _, _, err := database.CreateTask(context.Background(), task); err != nil {
		t.Fatalf("CreateTask() error = %v", err)
	}
	_, err = database.ListTaskEventsAfter(context.Background(), task.ID, "event-does-not-exist")
	if !errors.Is(err, ErrTaskEventCursorNotFound) {
		t.Fatalf("ListTaskEventsAfter() error = %v, want ErrTaskEventCursorNotFound", err)
	}
}

// TestListTaskMessagesReturnsAppendOrder appends messages and then gives them
// the timestamps of a clock that moved back and of RFC3339Nano text without
// its trailing zeroes. Neither may change the order they were appended in.
func TestListTaskMessagesReturnsAppendOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, first, second string }{
		{"whole second before its fraction", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00.5Z"},
		{"clock moved back", "2026-01-01T00:00:10Z", "2026-01-01T00:00:05Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := newTestStore(t)
			for _, id := range []string{"task-messages", "task-other"} {
				if _, _, err := database.CreateTask(ctx, domain.NewTask(id, "owner/repository", "main", "inspect", id+"-request")); err != nil {
					t.Fatalf("CreateTask() error = %v", err)
				}
			}
			for _, message := range []struct{ body, createdAt string }{{"first", tc.first}, {"second", tc.second}} {
				if _, err := database.AppendUserMessage(ctx, "task-other", "unrelated"); err != nil {
					t.Fatalf("AppendUserMessage() error = %v", err)
				}
				appended, err := database.AppendUserMessage(ctx, "task-messages", message.body)
				if err != nil {
					t.Fatalf("AppendUserMessage() error = %v", err)
				}
				if _, err := database.db.ExecContext(ctx, "UPDATE task_messages SET created_at = ? WHERE id = ?", message.createdAt, appended.ID); err != nil {
					t.Fatal(err)
				}
			}
			messages, err := database.ListTaskMessages(ctx, "task-messages")
			if err != nil {
				t.Fatalf("ListTaskMessages() error = %v", err)
			}
			if len(messages) != 2 || messages[0].Body != "first" || messages[1].Body != "second" {
				t.Fatalf("messages = %+v, want first then second", messages)
			}
		})
	}
}
