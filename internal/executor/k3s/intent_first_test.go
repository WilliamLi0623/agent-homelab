package k3s

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// refusingStateHandles reads and records handles but cannot persist a state
// change, as when the ledger is unavailable.
type refusingStateHandles struct{ *fakeHandles }

func (refusingStateHandles) BeginExecutionOperation(context.Context, string, string, string) (string, error) {
	return "", errors.New("persistence unavailable")
}

func TestCancelIsNotSubmittedWhenUnresolvedIntentCannotBePersisted(t *testing.T) {
	t.Parallel()
	deletes := 0
	handles := runningHandle()
	e := New(ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return ambiguousReply(200, ambiguousJobBody), nil
		}
		deletes++
		return ambiguousReply(200, statusSuccess("job", "uid")), nil
	}), withoutFrozenRoute{refusingStateHandles{handles}})
	err := e.Cancel(context.Background(), "job")
	if err == nil || errors.Is(err, ErrUnknown) {
		t.Fatalf("Cancel() error = %v, want a persistence failure that submitted nothing", err)
	}
	if deletes != 0 {
		t.Fatalf("DELETE submissions = %d, want 0 when the intent cannot be persisted", deletes)
	}
}

func TestContinuationIsNotSubmittedWhenUnresolvedIntentCannotBePersisted(t *testing.T) {
	t.Parallel()
	runtime := &fakeRuntime{jobs: map[string]Job{}}
	handles := &fakeHandles{handles: map[string]store.ExecutionHandle{"attempt-1": {TaskID: "task-1", AttemptID: "attempt-1", Executor: "k3s", ExternalID: "job-1", State: string(HandleRunning)}}}
	e := New(runtime, withoutFrozenRoute{refusingStateHandles{handles}})
	if err := e.SendMessageForAttempt(context.Background(), "attempt-1", "continue"); err == nil {
		t.Fatal("SendMessageForAttempt() succeeded without a durable intent")
	}
	if len(runtime.messages) != 0 {
		t.Fatalf("messages submitted = %v, want none", runtime.messages)
	}
}

// orderedHandles and orderedRuntime record the relative order of durable
// state writes and external submissions.
type orderedHandles struct {
	*fakeHandles
	log *[]string
}

func (h orderedHandles) BeginExecutionOperation(ctx context.Context, external, kind, expected string) (string, error) {
	*h.log = append(*h.log, "state:"+store.ExecutionHandleUnknown)
	return h.fakeHandles.BeginExecutionOperation(ctx, external, kind, expected)
}

func (h orderedHandles) ResolveExecutionOperation(ctx context.Context, attempt, operation, external, state string) error {
	*h.log = append(*h.log, "state:"+state)
	return h.fakeHandles.ResolveExecutionOperation(ctx, attempt, operation, external, state)
}

type orderedRuntime struct {
	*fakeRuntime
	log *[]string
}

func (r orderedRuntime) Cancel(ctx context.Context, id, taskID, attemptID string) error {
	*r.log = append(*r.log, "submit:cancel")
	return r.fakeRuntime.Cancel(ctx, id, taskID, attemptID)
}

func TestCancelPersistsUnresolvedIntentBeforeSubmissionAndRestoresStateAfterDefinitiveResult(t *testing.T) {
	t.Parallel()
	var log []string
	runtime := orderedRuntime{&fakeRuntime{jobs: map[string]Job{"job-1": {ID: "job-1", TaskID: "task-1", AttemptID: "attempt-1", State: JobRunning}}}, &log}
	handles := &fakeHandles{handles: map[string]store.ExecutionHandle{"attempt-1": {TaskID: "task-1", AttemptID: "attempt-1", Executor: "k3s", ExternalID: "job-1", State: string(HandleRunning)}}}
	e := New(runtime, withoutFrozenRoute{orderedHandles{handles, &log}})
	if err := e.Cancel(context.Background(), "job-1"); err != nil {
		t.Fatal(err)
	}
	want := []string{"state:UNKNOWN", "submit:cancel", "state:RUNNING"}
	if len(log) != len(want) {
		t.Fatalf("order = %v, want %v", log, want)
	}
	for i := range want {
		if log[i] != want[i] {
			t.Fatalf("order = %v, want %v", log, want)
		}
	}
	if state := handles.handles["attempt-1"].State; state != string(HandleRunning) {
		t.Fatalf("handle state after a definitive result = %s, want RUNNING", state)
	}
}

func TestCancelLostBetweenSubmissionAndOutcomeIsNotReplayedAfterRestart(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "handles.sqlite")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	task, _, err := db.CreateTask(ctx, domain.NewTask("intent-first", "example.invalid/repo", "main", "probe", "intent-first"))
	if err != nil {
		t.Fatal(err)
	}
	_, attempt, err := db.StartAttempt(ctx, task.ID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.RecordExecutionHandle(ctx, task.ID, attempt.ID, executorName, "job", string(HandleRunning)); err != nil {
		t.Fatal(err)
	}
	jobBody := `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"job","uid":"uid","labels":{"task_id":"` + task.ID + `","attempt_id":"` + attempt.ID + `","executor":"k3s"}},"status":{"active":1}}`
	deletes := 0
	crash := true
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return ambiguousReply(200, jobBody), nil
		}
		deletes++
		if crash {
			crash = false
			panic("simulated process loss after the DELETE was submitted")
		}
		return ambiguousReply(200, statusSuccess("job", "uid")), nil
	})
	func() {
		defer func() {
			if recover() == nil {
				t.Error("expected the simulated crash")
			}
		}()
		_ = New(runtime, db).Cancel(ctx, "job")
	}()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	restarted := New(runtime, db)
	if err := restarted.Cancel(ctx, "job"); !errors.Is(err, ErrUnknownUnresolved) {
		t.Fatalf("Cancel() after restart error = %v, want ErrUnknownUnresolved", err)
	}
	if deletes != 1 {
		t.Fatalf("DELETE submissions = %d, want only the pre-crash one", deletes)
	}
	// The unresolved mutation is not settled by the Job merely existing: a
	// running Job is not the effect of a DELETE, and the next Cancel is still
	// refused.
	if _, err := restarted.Reconcile(ctx, attempt.ID); !errors.Is(err, ErrUnknownUnresolved) {
		t.Fatalf("Reconcile() = %v, want ErrUnknownUnresolved while the Job still runs", err)
	}
	if err := restarted.Cancel(ctx, "job"); !errors.Is(err, ErrUnknownUnresolved) {
		t.Fatalf("Cancel() after Reconcile error = %v, want ErrUnknownUnresolved", err)
	}
	if deletes != 1 {
		t.Fatalf("DELETE submissions after reconcile = %d, want 1", deletes)
	}
}

// restoreFailingHandles persists the unresolved intent but cannot release the
// fence afterwards.
type restoreFailingHandles struct {
	*fakeHandles
}

func (h *restoreFailingHandles) ResolveExecutionOperation(context.Context, string, string, string, string) error {
	return errors.New("persistence unavailable")
}

func TestCancelReportsUnknownWhenTheFenceCannotBeReleasedAfterADefinitiveResult(t *testing.T) {
	t.Parallel()
	deletes := 0
	handles := &restoreFailingHandles{fakeHandles: runningHandle()}
	e := New(ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return ambiguousReply(200, ambiguousJobBody), nil
		}
		deletes++
		return ambiguousReply(200, statusSuccess("job", "uid")), nil
	}), withoutFrozenRoute{handles})
	err := e.Cancel(context.Background(), "job")
	if !errors.Is(err, ErrUnknown) {
		t.Fatalf("Cancel() error = %v, want ErrUnknown with the persistence failure", err)
	}
	if !strings.Contains(err.Error(), "persistence unavailable") {
		t.Fatalf("Cancel() error = %v, want the persistence failure reported", err)
	}
	if state := handles.fakeHandles.handles["attempt"].State; state != string(HandleUnknown) {
		t.Fatalf("handle state = %s, want UNKNOWN", state)
	}
	if err := e.Cancel(context.Background(), "job"); !errors.Is(err, ErrUnknownUnresolved) {
		t.Fatalf("second Cancel() error = %v, want ErrUnknownUnresolved", err)
	}
	if deletes != 1 {
		t.Fatalf("DELETE submissions = %d, want 1", deletes)
	}
}
