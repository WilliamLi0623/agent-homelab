package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

var ErrIdempotencyConflict = errors.New("idempotency key belongs to a different request")

var ErrTaskNotFound = errors.New("task not found")

func (s *Store) CreateTask(ctx context.Context, task domain.Task) (domain.Task, bool, error) {
	requestHash := taskRequestHash(task)
	// Acquire the writer before reading the intake record so a concurrent
	// submission waits for the authoritative binding instead of upgrading a
	// stale read transaction with SQLITE_BUSY.
	tx, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return domain.Task{}, false, fmt.Errorf("begin task creation: %w", err)
	}
	defer func() { _ = finish(false) }()

	var existingKey, existingID, existingHash string
	err = tx.QueryRowContext(ctx, "SELECT idempotency_key, task_id, request_hash FROM task_intake WHERE idempotency_key = ?", task.IdempotencyKey).Scan(&existingKey, &existingID, &existingHash)
	if err == nil {
		if existingHash != requestHash {
			return domain.Task{}, false, ErrIdempotencyConflict
		}
		existing, err := getTask(ctx, tx, existingID)
		if err != nil {
			return domain.Task{}, false, err
		}
		// Compare fields as well as the historical hash: its delimiter encoding
		// alone cannot distinguish arbitrary strings containing NUL bytes.
		if existing.Repository != task.Repository || existing.BaseRef != task.BaseRef || existing.Objective != task.Objective || existing.ExecutionClass != task.ExecutionClass || existing.OwnerPrincipal != task.OwnerPrincipal {
			return domain.Task{}, false, ErrIdempotencyConflict
		}
		var bindings int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_intake WHERE task_id = ?", existingID).Scan(&bindings); err != nil {
			return domain.Task{}, false, fmt.Errorf("check task intake binding: %w", err)
		}
		if bindings != 1 {
			return domain.Task{}, false, ErrIdempotencyConflict
		}
		existing.IdempotencyKey = existingKey
		return existing, false, nil
	}
	if err != sql.ErrNoRows {
		return domain.Task{}, false, fmt.Errorf("query idempotency key: %w", err)
	}
	// task_intake has no foreign key. An orphaned intake must
	// not acquire a second caller's newly created task with the same ID.
	var bindings int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_intake WHERE task_id = ?", task.ID).Scan(&bindings); err != nil {
		return domain.Task{}, false, fmt.Errorf("check new task intake binding: %w", err)
	}
	if bindings != 0 {
		return domain.Task{}, false, ErrIdempotencyConflict
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO repositories(id, remote_url, created_at) VALUES (?, ?, ?)", task.Repository, task.Repository, now); err != nil {
		return domain.Task{}, false, fmt.Errorf("create repository: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO tasks(id, repository_id, base_ref, objective, execution_class, state, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)", task.ID, task.Repository, task.BaseRef, task.Objective, task.ExecutionClass, task.State, now); err != nil {
		return domain.Task{}, false, fmt.Errorf("create task: %w", err)
	}
	if task.OwnerPrincipal != "" {
		if _, err := tx.ExecContext(ctx, "INSERT INTO task_ownership(task_id, owner_principal) VALUES (?, ?)", task.ID, task.OwnerPrincipal); err != nil {
			return domain.Task{}, false, fmt.Errorf("record task ownership: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO task_intake(idempotency_key, task_id, request_hash, created_at) VALUES (?, ?, ?, ?)", task.IdempotencyKey, task.ID, requestHash, now); err != nil {
		return domain.Task{}, false, fmt.Errorf("record task intake: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO task_events(id, task_id, event_type, payload_json, created_at) VALUES (?, ?, ?, ?, ?)", task.ID+":received", task.ID, "task.received", "{}", now); err != nil {
		return domain.Task{}, false, fmt.Errorf("record task event: %w", err)
	}
	if err := finish(true); err != nil {
		return domain.Task{}, false, fmt.Errorf("commit task creation: %w", err)
	}
	return task, true, nil
}

func (s *Store) GetTask(ctx context.Context, id string) (domain.Task, error) {
	task, err := getTask(ctx, s.db, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Task{}, ErrTaskNotFound
	}
	return task, err
}

func (s *Store) GetTaskByIdempotencyKey(ctx context.Context, idempotencyKey string) (domain.Task, error) {
	if idempotencyKey == "" {
		return domain.Task{}, ErrTaskNotFound
	}
	var taskID string
	err := s.db.QueryRowContext(ctx, "SELECT task_id FROM task_intake WHERE idempotency_key = ?", idempotencyKey).Scan(&taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Task{}, ErrTaskNotFound
	}
	if err != nil {
		return domain.Task{}, fmt.Errorf("lookup task intake by idempotency key: %w", err)
	}
	task, err := getTask(ctx, s.db, taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Task{}, ErrTaskNotFound
	}
	if err != nil {
		return domain.Task{}, err
	}
	task.IdempotencyKey = idempotencyKey
	return task, nil
}

func (s *Store) ListTasks(ctx context.Context) ([]domain.Task, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT t.id, t.repository_id, t.base_ref, t.objective, t.execution_class, t.state, COALESCE(o.owner_principal, '') FROM tasks t LEFT JOIN task_ownership o ON o.task_id = t.id ORDER BY t.created_at, t.id")
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	defer rows.Close()

	var tasks []domain.Task
	for rows.Next() {
		var task domain.Task
		var executionClass, state string
		if err := rows.Scan(&task.ID, &task.Repository, &task.BaseRef, &task.Objective, &executionClass, &state, &task.OwnerPrincipal); err != nil {
			return nil, fmt.Errorf("scan task: %w", err)
		}
		task.ExecutionClass = domain.ExecutionClass(executionClass)
		task.State = domain.TaskState(state)
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate tasks: %w", err)
	}
	return tasks, nil
}

// TaskMetadata holds durable creation timestamp and intake idempotency key for
// read-only task projections without altering domain.Task struct equality.
type TaskMetadata struct {
	CreatedAt      string
	IdempotencyKey string
}

func (s *Store) GetTaskMetadata(ctx context.Context, id string) (TaskMetadata, error) {
	var meta TaskMetadata
	err := s.db.QueryRowContext(ctx, "SELECT t.created_at, COALESCE(i.idempotency_key, '') FROM tasks t LEFT JOIN task_intake i ON i.task_id = t.id WHERE t.id = ?", id).Scan(&meta.CreatedAt, &meta.IdempotencyKey)
	if errors.Is(err, sql.ErrNoRows) {
		return TaskMetadata{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskMetadata{}, fmt.Errorf("load task metadata: %w", err)
	}
	return meta, nil
}

func (s *Store) ListTaskMetadata(ctx context.Context) (map[string]TaskMetadata, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT t.id, t.created_at, COALESCE(i.idempotency_key, '') FROM tasks t LEFT JOIN task_intake i ON i.task_id = t.id")
	if err != nil {
		return nil, fmt.Errorf("list task metadata: %w", err)
	}
	defer rows.Close()
	result := make(map[string]TaskMetadata)
	for rows.Next() {
		var id string
		var meta TaskMetadata
		if err := rows.Scan(&id, &meta.CreatedAt, &meta.IdempotencyKey); err != nil {
			return nil, fmt.Errorf("scan task metadata: %w", err)
		}
		result[id] = meta
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate task metadata: %w", err)
	}
	return result, nil
}

func (s *Store) CancelTask(ctx context.Context, id string) (domain.Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Task{}, fmt.Errorf("begin task cancellation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	task, err := getTask(ctx, tx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Task{}, ErrTaskNotFound
	}
	if err != nil {
		return domain.Task{}, err
	}
	if task.State == domain.TaskCancelled {
		return task, nil
	}
	if err := task.TransitionTo(domain.TaskCancelled); err != nil {
		return domain.Task{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state = ? WHERE id = ?", task.State, task.ID); err != nil {
		return domain.Task{}, fmt.Errorf("persist task cancellation: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO task_events(id, task_id, event_type, payload_json, created_at) VALUES (?, ?, ?, ?, ?)", newStoreID("event"), task.ID, "task.cancelled", "{}", now); err != nil {
		return domain.Task{}, fmt.Errorf("record task cancellation: %w", err)
	}
	if err := commitTx(ctx, tx); err != nil {
		return domain.Task{}, fmt.Errorf("commit task cancellation: %w", err)
	}
	return task, nil
}

func (s *Store) RetryTask(ctx context.Context, id string) (domain.Task, domain.Attempt, error) {
	return s.retryTask(ctx, id, "worker", nil)
}

// RetryTaskWithRoute creates a retry and its route snapshot atomically. The
// route is validated before the transaction begins and cannot be changed
// after the attempt is committed. role is the requested worker tier, recorded
// as the attempt's profile exactly as StartAttemptWithRoute records it.
func (s *Store) RetryTaskWithRoute(ctx context.Context, id, role string, route AttemptRouteSnapshot) (domain.Task, domain.Attempt, error) {
	if err := validateRequestedRole(role, route); err != nil {
		return domain.Task{}, domain.Attempt{}, err
	}
	return s.retryTask(ctx, id, role, &route)
}

func (s *Store) retryTask(ctx context.Context, id, modelProfile string, route *AttemptRouteSnapshot) (domain.Task, domain.Attempt, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Task{}, domain.Attempt{}, fmt.Errorf("begin task retry: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	task, err := getTask(ctx, tx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Task{}, domain.Attempt{}, ErrTaskNotFound
	}
	if err != nil {
		return domain.Task{}, domain.Attempt{}, err
	}
	// A task closed by legacy settlement is final: it was never executed and
	// its legacy rows were settled by observation; no new attempt is created.
	if closed, err := closedByLegacySettlement(ctx, tx, task.ID); err != nil {
		return domain.Task{}, domain.Attempt{}, err
	} else if closed {
		return domain.Task{}, domain.Attempt{}, ErrTaskClosedByLegacySettlement
	}
	var latestState string
	err = tx.QueryRowContext(ctx, "SELECT state FROM task_attempts WHERE task_id = ? ORDER BY attempt_number DESC LIMIT 1", task.ID).Scan(&latestState)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.Task{}, domain.Attempt{}, fmt.Errorf("find latest attempt state: %w", err)
	}
	if err == nil {
		state := domain.AttemptState(latestState)
		if state == domain.AttemptUnknown {
			return domain.Task{}, domain.Attempt{}, ErrAttemptRequiresReconciliation
		}
		if !isRetryableAttemptState(state) {
			return domain.Task{}, domain.Attempt{}, ErrAttemptStillActive
		}
	}
	if err := task.Retry(); err != nil {
		return domain.Task{}, domain.Attempt{}, err
	}

	var latestNumber int
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(attempt_number), 0) FROM task_attempts WHERE task_id = ?", task.ID).Scan(&latestNumber); err != nil {
		return domain.Task{}, domain.Attempt{}, fmt.Errorf("find attempt number: %w", err)
	}
	attempt := domain.NewAttempt(newStoreID("attempt"), task.ID, latestNumber+1, modelProfile)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state = ? WHERE id = ?", task.State, task.ID); err != nil {
		return domain.Task{}, domain.Attempt{}, fmt.Errorf("persist retry task state: %w", err)
	}
	const insertAttempt = `INSERT INTO task_attempts(
		id, task_id, attempt_number, model_profile, state, created_at,
		route_mode, route_generation, route_role, route_provider, route_model,
		route_wire_api, route_reasoning_effort, route_base_url, route_secret_name, route_secret_key
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	var routeMode, routeRole, routeProvider, routeModel, routeWire, routeEffort, routeBaseURL, routeSecretName, routeSecretKey any
	var routeGeneration any
	if route != nil {
		routeMode, routeGeneration, routeRole, routeProvider, routeModel = route.Mode, route.Generation, route.Role, route.Provider, route.Model
		routeWire, routeEffort, routeBaseURL, routeSecretName, routeSecretKey = route.WireAPI, route.ReasoningEffort, route.BaseURL, route.SecretName, route.SecretKey
	}
	if _, err := tx.ExecContext(ctx, insertAttempt, attempt.ID, attempt.TaskID, attempt.Number, attempt.ModelProfile, attempt.State, now, routeMode, routeGeneration, routeRole, routeProvider, routeModel, routeWire, routeEffort, routeBaseURL, routeSecretName, routeSecretKey); err != nil {
		return domain.Task{}, domain.Attempt{}, fmt.Errorf("create retry attempt: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO task_events(id, task_id, attempt_id, event_type, payload_json, created_at) VALUES (?, ?, ?, ?, ?, ?)", newStoreID("event"), task.ID, attempt.ID, "task.retry_requested", "{}", now); err != nil {
		return domain.Task{}, domain.Attempt{}, fmt.Errorf("record task retry: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO task_events(id, task_id, attempt_id, event_type, payload_json, created_at) VALUES (?, ?, ?, ?, ?, ?)", newStoreID("event"), task.ID, attempt.ID, "attempt.created", "{}", now); err != nil {
		return domain.Task{}, domain.Attempt{}, fmt.Errorf("record attempt creation: %w", err)
	}
	if err := commitTx(ctx, tx); err != nil {
		return domain.Task{}, domain.Attempt{}, fmt.Errorf("commit task retry: %w", err)
	}
	return task, attempt, nil
}

func isRetryableAttemptState(state domain.AttemptState) bool {
	return state == domain.AttemptProviderFailed ||
		state == domain.AttemptExecutionFailed ||
		state == domain.AttemptValidationFailed ||
		state == domain.AttemptCompleted ||
		state == domain.AttemptCancelled
}

func getTask(ctx context.Context, queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (domain.Task, error) {
	var task domain.Task
	var executionClass string
	var state string
	err := queryer.QueryRowContext(ctx, "SELECT t.id, t.repository_id, t.base_ref, t.objective, t.execution_class, t.state, COALESCE(o.owner_principal, '') FROM tasks t LEFT JOIN task_ownership o ON o.task_id = t.id WHERE t.id = ?", id).Scan(&task.ID, &task.Repository, &task.BaseRef, &task.Objective, &executionClass, &state, &task.OwnerPrincipal)
	if err != nil {
		return domain.Task{}, fmt.Errorf("load task %q: %w", id, err)
	}
	task.ExecutionClass = domain.ExecutionClass(executionClass)
	task.State = domain.TaskState(state)
	return task, nil
}

func taskRequestHash(task domain.Task) string {
	payload := task.Repository + "\x00" + task.BaseRef + "\x00" + task.Objective + "\x00" + string(task.ExecutionClass)
	digest := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(digest[:])
}
