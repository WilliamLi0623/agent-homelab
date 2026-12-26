package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

var ErrTaskEventCursorNotFound = errors.New("task event cursor not found")

type TaskMessage struct {
	ID        string
	TaskID    string
	Role      string
	Body      string
	CreatedAt time.Time
}

type TaskEvent struct {
	ID        string
	TaskID    string
	Type      string
	Payload   string
	CreatedAt time.Time
}

// AppendAttemptEvent records safe observable execution metadata. The payload is
// deliberately limited to a caller-supplied summary, never raw model output.
func (s *Store) AppendAttemptEvent(ctx context.Context, attemptID, eventType, summary string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin attempt event: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var taskID string
	err = tx.QueryRowContext(ctx, "SELECT task_id FROM task_attempts WHERE id = ?", attemptID).Scan(&taskID)
	if err == sql.ErrNoRows {
		return ErrAttemptNotFound
	}
	if err != nil {
		return fmt.Errorf("load attempt for event: %w", err)
	}
	payload, err := json.Marshal(map[string]string{"summary": summary})
	if err != nil {
		return fmt.Errorf("encode attempt event: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, "INSERT INTO task_events(id, task_id, attempt_id, event_type, payload_json, created_at) VALUES (?, ?, ?, ?, ?, ?)", newStoreID("event"), taskID, attemptID, eventType, string(payload), now); err != nil {
		return fmt.Errorf("insert attempt event: %w", err)
	}
	if err := commitTx(ctx, tx); err != nil {
		return fmt.Errorf("commit attempt event: %w", err)
	}
	return nil
}

func (s *Store) AppendUserMessage(ctx context.Context, taskID, body string) (TaskMessage, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TaskMessage{}, fmt.Errorf("begin message append: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	err = tx.QueryRowContext(ctx, "SELECT 1 FROM tasks WHERE id = ?", taskID).Scan(&exists)
	if err == sql.ErrNoRows {
		return TaskMessage{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskMessage{}, fmt.Errorf("query task for message: %w", err)
	}

	now := time.Now().UTC()
	message := TaskMessage{ID: newStoreID("message"), TaskID: taskID, Role: "user", Body: body, CreatedAt: now}
	if _, err := tx.ExecContext(ctx, "INSERT INTO task_messages(id, task_id, role, body, created_at) VALUES (?, ?, ?, ?, ?)", message.ID, message.TaskID, message.Role, message.Body, message.CreatedAt.Format(time.RFC3339Nano)); err != nil {
		return TaskMessage{}, fmt.Errorf("insert task message: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO task_events(id, task_id, event_type, payload_json, created_at) VALUES (?, ?, ?, ?, ?)", newStoreID("event"), taskID, "task.message_received", "{}", now.Format(time.RFC3339Nano)); err != nil {
		return TaskMessage{}, fmt.Errorf("insert message event: %w", err)
	}
	if err := commitTx(ctx, tx); err != nil {
		return TaskMessage{}, fmt.Errorf("commit message append: %w", err)
	}
	return message, nil
}

// The event stream polls the event queries. Constants let the query-plan tests
// check the exact text the Store runs.
const (
	taskEventsSQL      = "SELECT id, task_id, event_type, payload_json, created_at FROM task_events WHERE task_id = ? ORDER BY rowid"
	taskEventsAfterSQL = "SELECT id, task_id, event_type, payload_json, created_at FROM task_events WHERE task_id = ? AND rowid > ? ORDER BY rowid"
	taskMessagesSQL    = "SELECT id, task_id, role, body, created_at FROM task_messages WHERE task_id = ? ORDER BY rowid"
)

func (s *Store) ListTaskEvents(ctx context.Context, taskID string) ([]TaskEvent, error) {
	return s.ListTaskEventsAfter(ctx, taskID, "")
}

func (s *Store) ListTaskEventsAfter(ctx context.Context, taskID, afterID string) ([]TaskEvent, error) {
	if _, err := s.GetTask(ctx, taskID); err != nil {
		return nil, err
	}
	// Events are ordered and paged by durable append order (rowid), never by
	// timestamp text: RFC3339Nano drops trailing zeroes and clocks can move
	// back, so a timestamp cursor could skip a later append forever. Migration
	// 24 keeps that order append-only (no delete, rowid move or replacement).
	query := taskEventsSQL
	args := []any{taskID}
	if afterID != "" {
		var cursor int64
		err := s.db.QueryRowContext(ctx, "SELECT rowid FROM task_events WHERE task_id = ? AND id = ?", taskID, afterID).Scan(&cursor)
		if err == sql.ErrNoRows {
			return nil, ErrTaskEventCursorNotFound
		}
		if err != nil {
			return nil, fmt.Errorf("load task event cursor: %w", err)
		}
		query = taskEventsAfterSQL
		args = []any{taskID, cursor}
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list task events: %w", err)
	}
	defer rows.Close()

	var events []TaskEvent
	for rows.Next() {
		var event TaskEvent
		var createdAt string
		if err := rows.Scan(&event.ID, &event.TaskID, &event.Type, &event.Payload, &createdAt); err != nil {
			return nil, fmt.Errorf("scan task event: %w", err)
		}
		parsed, err := time.Parse(time.RFC3339Nano, createdAt)
		if err != nil {
			return nil, fmt.Errorf("parse task event timestamp: %w", err)
		}
		event.CreatedAt = parsed
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate task events: %w", err)
	}
	return events, nil
}

func (s *Store) ListTaskMessages(ctx context.Context, taskID string) ([]TaskMessage, error) {
	if _, err := s.GetTask(ctx, taskID); err != nil {
		return nil, err
	}
	// Like events, messages are ordered by append order (rowid), never by
	// timestamp text; no code deletes messages, so a later append always has a
	// larger rowid. The index finds the task's rows and SQLite sorts only those.
	rows, err := s.db.QueryContext(ctx, taskMessagesSQL, taskID)
	if err != nil {
		return nil, fmt.Errorf("list task messages: %w", err)
	}
	defer rows.Close()

	var messages []TaskMessage
	for rows.Next() {
		var message TaskMessage
		var createdAt string
		if err := rows.Scan(&message.ID, &message.TaskID, &message.Role, &message.Body, &createdAt); err != nil {
			return nil, fmt.Errorf("scan task message: %w", err)
		}
		parsed, err := time.Parse(time.RFC3339Nano, createdAt)
		if err != nil {
			return nil, fmt.Errorf("parse task message timestamp: %w", err)
		}
		message.CreatedAt = parsed
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate task messages: %w", err)
	}
	return messages, nil
}

func newStoreID(prefix string) string {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	return prefix + "-" + hex.EncodeToString(bytes)
}
