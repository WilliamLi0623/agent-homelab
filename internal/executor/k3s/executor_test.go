package k3s

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type fakeRuntime struct {
	created   []JobRequest
	jobs      map[string]Job
	results   map[string]Result
	createErr error
	sendErr   error
	messages  []string
	cancelled []string
}

func (f *fakeRuntime) CreateJob(_ context.Context, r JobRequest) (Job, error) {
	f.created = append(f.created, r)
	if f.createErr != nil {
		return Job{}, f.createErr
	}
	if f.jobs == nil {
		f.jobs = map[string]Job{}
	}
	j := Job{ID: "job-1", TaskID: r.TaskID, AttemptID: r.AttemptID, State: JobRunning}
	f.jobs[j.ID] = j
	return j, nil
}
func (f *fakeRuntime) Observe(_ context.Context, id, taskID, attemptID string) (Job, error) {
	return f.jobs[id], nil
}
func (f *fakeRuntime) SendMessage(_ context.Context, id, taskID, attemptID, msg string) error {
	f.messages = append(f.messages, id+":"+msg)
	return f.sendErr
}
func (f *fakeRuntime) Cancel(_ context.Context, id, taskID, attemptID string) error {
	f.cancelled = append(f.cancelled, id)
	j := f.jobs[id]
	j.State = JobCancelled
	f.jobs[id] = j
	return nil
}
func (f *fakeRuntime) CollectResult(_ context.Context, id, taskID, attemptID string) (Result, error) {
	return f.results[id], nil
}

// fakeHandles is an in-memory ledger with the conditional semantics of the
// SQLite store: handles are keyed by attempt.
type fakeHandles struct {
	handles map[string]store.ExecutionHandle
	seq     int
}

func (f *fakeHandles) GetExecutionHandleByExternalID(_ context.Context, id string) (store.ExecutionHandle, error) {
	for _, h := range f.handles {
		if h.ExternalID == id {
			return h, nil
		}
	}
	return store.ExecutionHandle{}, store.ErrExecutionHandleNotFound
}
func (f *fakeHandles) GetExecutionHandle(_ context.Context, id string) (store.ExecutionHandle, error) {
	h, ok := f.handles[id]
	if !ok {
		return store.ExecutionHandle{}, store.ErrExecutionHandleNotFound
	}
	return h, nil
}
func (f *fakeHandles) RecordExecutionHandle(_ context.Context, taskID, attempt, executor, external, state string) (store.ExecutionHandle, bool, error) {
	if f.handles == nil {
		f.handles = map[string]store.ExecutionHandle{}
	}
	if h, ok := f.handles[attempt]; ok {
		return h, false, nil
	}
	h := store.ExecutionHandle{TaskID: taskID, AttemptID: attempt, Executor: executor, ExternalID: external, State: state}
	f.handles[attempt] = h
	return h, true, nil
}
func (f *fakeHandles) nextOperation() string {
	f.seq++
	return fmt.Sprintf("operation-%d", f.seq)
}
func (f *fakeHandles) BeginExecutionCreate(_ context.Context, taskID, attempt, executor, external string) (store.ExecutionHandle, bool, error) {
	if f.handles == nil {
		f.handles = map[string]store.ExecutionHandle{}
	}
	if h, ok := f.handles[attempt]; ok {
		return h, false, nil
	}
	h := store.ExecutionHandle{TaskID: taskID, AttemptID: attempt, Executor: executor, ExternalID: external, State: store.ExecutionHandleUnknown, OperationID: f.nextOperation(), OperationKind: store.ExecutionOperationCreate}
	f.handles[attempt] = h
	return h, true, nil
}
func (f *fakeHandles) BeginExecutionOperation(_ context.Context, external, kind, expected string) (string, error) {
	for id, h := range f.handles {
		if h.ExternalID != external {
			continue
		}
		if h.State != expected || h.OperationID != "" || expected == store.ExecutionHandleUnknown {
			return "", store.ErrExecutionOperationInFlight
		}
		h.State, h.OperationID, h.OperationKind = store.ExecutionHandleUnknown, f.nextOperation(), kind
		f.handles[id] = h
		return h.OperationID, nil
	}
	return "", store.ErrExecutionHandleNotFound
}
func (f *fakeHandles) BindExecutionOperationTarget(_ context.Context, attempt, operation, external string) error {
	h, ok := f.handles[attempt]
	if !ok || h.OperationID == "" || h.OperationID != operation {
		return store.ErrExecutionHandleStale
	}
	h.ExternalID = external
	f.handles[attempt] = h
	return nil
}
func (f *fakeHandles) ResolveExecutionOperation(_ context.Context, attempt, operation, external, state string) error {
	h, ok := f.handles[attempt]
	if !ok || h.OperationID == "" || h.OperationID != operation {
		return store.ErrExecutionHandleStale
	}
	h.ExternalID, h.State, h.OperationID, h.OperationKind = external, state, "", ""
	f.handles[attempt] = h
	return nil
}
func (f *fakeHandles) AbandonExecutionCreate(_ context.Context, attempt, operation string) error {
	h, ok := f.handles[attempt]
	if !ok || h.OperationID == "" || h.OperationID != operation || h.OperationKind != store.ExecutionOperationCreate {
		return store.ErrExecutionHandleStale
	}
	delete(f.handles, attempt)
	return nil
}
func (f *fakeHandles) UpdateExecutionHandleStateIf(_ context.Context, external, expected, state string) error {
	for id, h := range f.handles {
		if h.ExternalID != external {
			continue
		}
		if h.State != expected || h.OperationID != "" {
			return store.ErrExecutionHandleStale
		}
		h.State = state
		f.handles[id] = h
		return nil
	}
	return store.ErrExecutionHandleNotFound
}

// withoutFrozenRoute makes a fake ledger report, as the SQLite store does for
// an attempt that was created without a route, that no route was frozen.
type withoutFrozenRoute struct{ HandleStore }

func (withoutFrozenRoute) GetAttemptRoute(context.Context, string, string) (store.AttemptRouteSnapshot, error) {
	return store.AttemptRouteSnapshot{}, store.ErrAttemptRouteNotFound
}

func TestCreateJobIsIdempotentPerAttempt(t *testing.T) {
	t.Parallel()
	r := &fakeRuntime{}
	e := New(r, &fakeHandles{})
	req := JobRequest{TaskID: "task-1", AttemptID: "attempt-1", Prompt: "run tests"}
	one, err := e.CreateJob(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	two, err := e.CreateJob(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if one.ID != two.ID || len(r.created) != 1 {
		t.Fatalf("one=%+v two=%+v creates=%d", one, two, len(r.created))
	}
}
func TestExecutorDelegatesMessageCancellationAndResult(t *testing.T) {
	t.Parallel()
	r := &fakeRuntime{results: map[string]Result{"job-1": {Output: "ok", CommitSHA: "abc123"}}}
	e := New(r, &fakeHandles{})
	j, err := e.CreateJob(context.Background(), JobRequest{TaskID: "task-1", AttemptID: "attempt-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err = e.SendMessage(context.Background(), j.ID, "follow up"); err != nil {
		t.Fatal(err)
	}
	got, err := e.CollectResult(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.CommitSHA != "abc123" {
		t.Fatalf("result=%+v", got)
	}
	if err = e.Cancel(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	if len(r.messages) != 1 || len(r.cancelled) != 1 {
		t.Fatalf("messages=%v cancelled=%v", r.messages, r.cancelled)
	}
}
func TestUnknownCreateCannotReplayAndCanReconcile(t *testing.T) {
	t.Parallel()
	r := &fakeRuntime{createErr: ErrUnknown}
	h := &fakeHandles{}
	e := New(r, h)
	req := JobRequest{TaskID: "task-1", AttemptID: "attempt-1"}
	if _, err := e.CreateJob(context.Background(), req); !errors.Is(err, ErrUnknown) {
		t.Fatalf("create=%v", err)
	}
	if _, err := e.CreateJob(context.Background(), req); !errors.Is(err, ErrUnknownUnresolved) {
		t.Fatalf("replay=%v", err)
	}
	// The identity the runtime later learns is bound to the same unresolved
	// creation; nothing else about the handle changes.
	if err := h.BindExecutionOperationTarget(context.Background(), req.AttemptID, h.handles[req.AttemptID].OperationID, "job-1"); err != nil {
		t.Fatal(err)
	}
	r.createErr = nil
	r.jobs = map[string]Job{"job-1": {ID: "job-1", TaskID: req.TaskID, AttemptID: req.AttemptID, State: JobRunning}}
	j, err := e.Reconcile(context.Background(), req.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if j.State != JobRunning {
		t.Fatalf("job=%+v", j)
	}
}

func TestObserveRejectsRuntimeIdentityMismatch(t *testing.T) {
	t.Parallel()
	r := &fakeRuntime{jobs: map[string]Job{"job-1": {ID: "job-1", TaskID: "another-task", AttemptID: "attempt-1", State: JobRunning}}}
	h := &fakeHandles{handles: map[string]store.ExecutionHandle{"attempt-1": {TaskID: "task-1", AttemptID: "attempt-1", ExternalID: "job-1", State: string(HandleRunning)}}}
	e := New(r, h)
	if _, err := e.Observe(context.Background(), "attempt-1"); err == nil {
		t.Fatal("Observe accepted a runtime Job with a different task identity")
	}
}
func TestUnknownMutationIsRejected(t *testing.T) {
	t.Parallel()
	h := &fakeHandles{handles: map[string]store.ExecutionHandle{"attempt-1": {AttemptID: "attempt-1", ExternalID: "job-1", State: string(HandleUnknown)}}}
	e := New(&fakeRuntime{}, h)
	if err := e.SendMessage(context.Background(), "job-1", "retry"); !errors.Is(err, ErrUnknownUnresolved) {
		t.Fatalf("err=%v", err)
	}
}

func TestSendMessageForAttemptUsesExecutionHandle(t *testing.T) {
	t.Parallel()
	r := &fakeRuntime{}
	e := New(r, &fakeHandles{})
	if _, err := e.CreateJob(context.Background(), JobRequest{TaskID: "task-1", AttemptID: "attempt-1"}); err != nil {
		t.Fatal(err)
	}
	if err := e.SendMessageForAttempt(context.Background(), "attempt-1", "continue"); err != nil {
		t.Fatalf("SendMessageForAttempt() error = %v", err)
	}
	if len(r.messages) != 1 || r.messages[0] != "job-1:continue" {
		t.Fatalf("messages = %v, want one message for job-1", r.messages)
	}
}

func TestSendMessageForAttemptDoesNotReplayUnknownDelivery(t *testing.T) {
	t.Parallel()
	r := &fakeRuntime{sendErr: ErrUnknown}
	e := New(r, &fakeHandles{})
	if _, err := e.CreateJob(context.Background(), JobRequest{TaskID: "task-1", AttemptID: "attempt-1"}); err != nil {
		t.Fatal(err)
	}
	if err := e.SendMessageForAttempt(context.Background(), "attempt-1", "continue"); !errors.Is(err, store.ErrContinuationDeliveryUnknown) {
		t.Fatalf("SendMessageForAttempt() error = %v, want unknown delivery", err)
	}
	if err := e.SendMessageForAttempt(context.Background(), "attempt-1", "continue"); !errors.Is(err, store.ErrContinuationDeliveryUnknown) {
		t.Fatalf("replayed SendMessageForAttempt() error = %v, want unknown delivery", err)
	}
	if len(r.messages) != 1 {
		t.Fatalf("messages = %v, want one attempted delivery", r.messages)
	}
}
