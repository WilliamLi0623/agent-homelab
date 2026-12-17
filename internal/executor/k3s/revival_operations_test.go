package k3s

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// revivalRuntime exposes the external effect boundaries without real HTTP or a
// cluster. It is shared by independent executor/Store instances.
type revivalRuntime struct {
	creates        atomic.Int32
	cancels        atomic.Int32
	createEntered  chan struct{}
	createRelease  chan struct{}
	observeEntered chan struct{}
	observeRelease chan struct{}
	unknownCreate  bool
}

func (r *revivalRuntime) JobName(task, attempt string) string { return "job-" + attempt }
func (r *revivalRuntime) CreateJob(_ context.Context, req JobRequest) (Job, error) {
	n := r.creates.Add(1)
	if n == 1 && r.createEntered != nil {
		close(r.createEntered)
		<-r.createRelease
	}
	if r.unknownCreate {
		return Job{}, ErrUnknown
	}
	return Job{ID: r.JobName(req.TaskID, req.AttemptID), TaskID: req.TaskID, AttemptID: req.AttemptID, State: JobRunning}, nil
}
func (r *revivalRuntime) Observe(_ context.Context, id, task, attempt string) (Job, error) {
	if r.observeEntered != nil {
		close(r.observeEntered)
		<-r.observeRelease
	}
	return Job{ID: id, TaskID: task, AttemptID: attempt, State: JobRunning}, nil
}
func (r *revivalRuntime) SendMessage(context.Context, string, string, string, string) error {
	return nil
}
func (r *revivalRuntime) Cancel(context.Context, string, string, string) error {
	r.cancels.Add(1)
	return ErrUnknown
}
func (r *revivalRuntime) CollectResult(context.Context, string, string, string) (Result, error) {
	return Result{}, nil
}
func revivalFixture(t *testing.T) (string, *store.Store, JobRequest) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "operations.sqlite")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	task, _, err := db.CreateTask(context.Background(), domain.NewTask("revival-task", "example.invalid/repo", "main", "operation test", "revival-key"))
	if err != nil {
		t.Fatal(err)
	}
	_, attempt, err := db.StartAttempt(context.Background(), task.ID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	return path, db, JobRequest{TaskID: task.ID, AttemptID: attempt.ID}
}
func TestRevivalTwoStoresAdmitOnlyOneCreateEffect(t *testing.T) {
	t.Parallel()
	path, one, req := revivalFixture(t)
	two, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer two.Close()
	r := &revivalRuntime{createEntered: make(chan struct{}), createRelease: make(chan struct{})}
	done := make(chan error, 1)
	go func() { _, err := New(r, one).CreateJob(context.Background(), req); done <- err }()
	select {
	case <-r.createEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("first create never reached effect")
	}
	_, second := New(r, two).CreateJob(context.Background(), req)
	close(r.createRelease)
	first := <-done
	if first != nil || !errors.Is(second, ErrUnknownUnresolved) || r.creates.Load() != 1 {
		t.Fatalf("first=%v second=%v create effects=%d; want one durable owner", first, second, r.creates.Load())
	}
}

// Override both old and new checkpoint seams so this regression runs before
// and after the port; the runtime effect has already happened when either fails.
type revivalFailedCheckpoint struct{ *store.Store }

func (revivalFailedCheckpoint) RecordExecutionHandle(context.Context, string, string, string, string, string) (store.ExecutionHandle, bool, error) {
	return store.ExecutionHandle{}, false, errors.New("synthetic checkpoint refusal")
}
func (revivalFailedCheckpoint) ResolveExecutionOperation(context.Context, string, string, string, string) error {
	return errors.New("synthetic checkpoint refusal")
}
func TestRevivalEffectCheckpointFailureCannotReplayAfterRestart(t *testing.T) {
	t.Parallel()
	path, db, req := revivalFixture(t)
	r := &revivalRuntime{}
	_, first := New(r, revivalFailedCheckpoint{db}).CreateJob(context.Background(), req)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	_, second := New(r, reopened).CreateJob(context.Background(), req)
	if !errors.Is(first, ErrUnknown) || !errors.Is(second, ErrUnknownUnresolved) || r.creates.Load() != 1 {
		t.Fatalf("first=%v restart=%v effects=%d", first, second, r.creates.Load())
	}
}
func TestRevivalStaleObservationCannotClearNewCancelIntent(t *testing.T) {
	t.Parallel()
	_, db, req := revivalFixture(t)
	id := "job-" + req.AttemptID
	if _, _, err := db.RecordExecutionHandle(context.Background(), req.TaskID, req.AttemptID, "k3s", id, string(HandleRunning)); err != nil {
		t.Fatal(err)
	}
	r := &revivalRuntime{observeEntered: make(chan struct{}), observeRelease: make(chan struct{})}
	e := New(r, db)
	done := make(chan error, 1)
	go func() { _, err := e.Observe(context.Background(), req.AttemptID); done <- err }()
	select {
	case <-r.observeEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("observation never started")
	}
	first := e.Cancel(context.Background(), id)
	close(r.observeRelease)
	observation := <-done
	second := New(r, db).Cancel(context.Background(), id)
	handle, err := db.GetExecutionHandle(context.Background(), req.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(first, ErrUnknown) || !errors.Is(second, ErrUnknownUnresolved) || handle.State != string(HandleUnknown) || r.cancels.Load() != 1 {
		t.Fatalf("first=%v old observation=%v second=%v state=%s cancels=%d", first, observation, second, handle.State, r.cancels.Load())
	}
}
func TestRevivalLegacyUnknownCannotBeGuessedFromJobExistence(t *testing.T) {
	t.Parallel()
	path, db, req := revivalFixture(t)
	id := "job-" + req.AttemptID
	if _, _, err := db.RecordExecutionHandle(context.Background(), req.TaskID, req.AttemptID, "k3s", id, string(HandleUnknown)); err != nil {
		t.Fatal(err)
	}
	before, err := db.GetExecutionHandle(context.Background(), req.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	r := &revivalRuntime{}
	_, reconcile := New(r, reopened).Reconcile(context.Background(), req.AttemptID)
	_, create := New(r, reopened).CreateJob(context.Background(), req)
	after, err := reopened.GetExecutionHandle(context.Background(), req.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if reconcile == nil || !errors.Is(create, ErrUnknownUnresolved) || before != after || r.creates.Load() != 0 {
		t.Fatalf("legacy UNKNOWN guessed: reconcile=%v create=%v state=%s effects=%d", reconcile, create, after.State, r.creates.Load())
	}
}

// Unlike the historical two-executor test, each contender owns an independent
// SQLite connection and both first observe no handle before either acquires it.
type revivalCreateBarrier struct {
	*store.Store
	arrived chan struct{}
	proceed <-chan struct{}
}

func (b revivalCreateBarrier) GetExecutionHandle(ctx context.Context, id string) (store.ExecutionHandle, error) {
	h, err := b.Store.GetExecutionHandle(ctx, id)
	b.arrived <- struct{}{}
	<-b.proceed
	return h, err
}
func TestRevivalTwoStoresSimultaneousCreateCAS(t *testing.T) {
	t.Parallel()
	path, one, req := revivalFixture(t)
	two, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer two.Close()
	arrived := make(chan struct{}, 2)
	proceed := make(chan struct{})
	results := make(chan error, 2)
	runtime := &revivalRuntime{}
	for _, db := range []*store.Store{one, two} {
		go func(db *store.Store) {
			_, err := New(runtime, revivalCreateBarrier{db, arrived, proceed}).CreateJob(context.Background(), req)
			results <- err
		}(db)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
			t.Fatal("contender did not reach read barrier")
		}
	}
	close(proceed)
	successes := 0
	for i := 0; i < 2; i++ {
		select {
		case err := <-results:
			if err == nil {
				successes++
			}
		case <-time.After(10 * time.Second):
			t.Fatal("contender did not finish")
		}
	}
	// A loser may report SQLite's write-lock conflict, or observe the winner;
	// neither response authorizes another external submission.
	if runtime.creates.Load() != 1 || successes == 0 {
		t.Fatalf("effects=%d successes=%d", runtime.creates.Load(), successes)
	}
	handle, err := one.GetExecutionHandle(context.Background(), req.AttemptID)
	if err != nil || handle.Unresolved() {
		t.Fatalf("winner not durably recorded: %v", err)
	}
	if _, err := New(runtime, two).CreateJob(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if runtime.creates.Load() != 1 {
		t.Fatal("loser retry repeated completed creation")
	}
}
