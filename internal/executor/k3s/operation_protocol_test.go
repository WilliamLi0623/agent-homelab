package k3s

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// protocolFixture is a native SQLite database with one route-frozen attempt
// that owns a RUNNING execution handle for Job "job".
type protocolFixture struct {
	db      *store.Store
	path    string
	task    string
	attempt string
}

func newProtocolFixture(t *testing.T) protocolFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "protocol.sqlite")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	task, _, err := db.CreateTask(ctx, domain.NewTask("protocol", "example.invalid/repo", "main", "protocol", "protocol"))
	if err != nil {
		t.Fatal(err)
	}
	_, attempt, err := db.StartAttemptWithRoute(ctx, task.ID, "worker", snapshotOf(frozenTestRoute()))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.RecordExecutionHandle(ctx, task.ID, attempt.ID, executorName, "job", string(HandleRunning)); err != nil {
		t.Fatal(err)
	}
	return protocolFixture{db: db, path: path, task: task.ID, attempt: attempt.ID}
}

// reopen closes the database and opens it again, as a restarted Controller.
func (f *protocolFixture) reopen(t *testing.T) {
	t.Helper()
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	f.db = db
}

func (f protocolFixture) jobBody(extra map[string]any) string {
	labels := routeLabels(frozenTestRoute())
	labels["task_id"] = f.task
	labels["attempt_id"] = f.attempt
	labels["executor"] = executorName
	metadata := map[string]any{"name": "job", "uid": "original-uid", "labels": labels}
	for key, value := range extra {
		metadata[key] = value
	}
	encoded, _ := json.Marshal(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": metadata, "status": map[string]int{"active": 1}})
	return string(encoded)
}

func (f protocolFixture) handle(t *testing.T) store.ExecutionHandle {
	t.Helper()
	handle, err := f.db.GetExecutionHandle(context.Background(), f.attempt)
	if err != nil {
		t.Fatal(err)
	}
	return handle
}

func TestStaleObservationCannotEraseAnUnknownMutation(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	observed := make(chan struct{})
	release := make(chan struct{})
	var gets, deletes atomic.Int32
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			if gets.Add(1) == 1 {
				close(observed)
				select {
				case <-release:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			}
			return ambiguousReply(200, f.jobBody(nil)), nil
		}
		deletes.Add(1)
		return ambiguousReply(500, `{}`), nil
	})
	e := New(runtime, f.db)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := e.Observe(ctx, f.attempt); done <- err }()
	select {
	case <-observed:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := e.Cancel(ctx, "job"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("first Cancel() = %v, want ErrUnknown", err)
	}
	close(release)
	observeErr := <-done
	second := e.Cancel(ctx, "job")
	if state := f.handle(t).State; state != string(HandleUnknown) || !errors.Is(second, ErrUnknownUnresolved) || deletes.Load() != 1 {
		t.Fatalf("after the stale observation: state=%s observe=%v second Cancel=%v DELETE submissions=%d; want UNKNOWN, refused, 1", state, observeErr, second, deletes.Load())
	}
}

// gatedHandles makes callers of GetExecutionHandleByExternalID meet before
// either continues, so both decide from the same durable state.
type gatedHandles struct {
	*store.Store
	arrived sync.WaitGroup
}

func (g *gatedHandles) GetExecutionHandleByExternalID(ctx context.Context, id string) (store.ExecutionHandle, error) {
	handle, err := g.Store.GetExecutionHandleByExternalID(ctx, id)
	g.arrived.Done()
	g.arrived.Wait()
	return handle, err
}

func TestOverlappingMutationsAcquireTheHandleExclusively(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var deletes atomic.Int32
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return ambiguousReply(200, f.jobBody(nil)), nil
		}
		deletes.Add(1)
		entered <- struct{}{}
		<-release
		return ambiguousReply(200, statusSuccess("job", "original-uid")), nil
	})
	handles := &gatedHandles{Store: f.db}
	handles.arrived.Add(2)
	e := New(runtime, handles)
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { results <- e.Cancel(context.Background(), "job") }()
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no Cancel reached the DELETE")
	}
	var got []error
	// The other caller is refused, or is admitted and submits as well.
	select {
	case err := <-results:
		got = append(got, err)
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the second Cancel neither failed nor submitted")
	}
	close(release)
	for len(got) < 2 {
		select {
		case err := <-results:
			got = append(got, err)
		case <-time.After(5 * time.Second):
			t.Fatal("Cancel calls did not finish")
		}
	}
	if deletes.Load() != 1 {
		t.Fatalf("DELETE submissions = %d from two overlapping Cancel calls, want exactly one owner (%v)", deletes.Load(), got)
	}
	refused := 0
	for _, err := range got {
		if errors.Is(err, ErrUnknownUnresolved) {
			refused++
		}
	}
	if refused != 1 {
		t.Fatalf("results = %v, want exactly one refusal with ErrUnknownUnresolved", got)
	}
}

func TestCollectResultCannotEraseAnUnknownMutation(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	reading := make(chan struct{})
	release := make(chan struct{})
	var deletes atomic.Int32
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodDelete:
			deletes.Add(1)
			return ambiguousReply(500, `{}`), nil
		case strings.Contains(r.URL.Path, "/proxy/v1/result"):
			close(reading)
			<-release
			return ambiguousReply(200, `{"thread_id":"thread","events":[{}],"commit_sha":"`+strings.Repeat("a", 40)+`"}`), nil
		case strings.Contains(r.URL.Path, "/pods"):
			return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod","uid":"pod-uid","labels":{"task_id":"`+f.task+`","attempt_id":"`+f.attempt+`","executor":"k3s"},"ownerReferences":[{"kind":"Job","name":"job","uid":"original-uid"}]}}]}`), nil
		default:
			return ambiguousReply(200, f.jobBody(nil)), nil
		}
	})
	e := New(runtime, f.db)
	done := make(chan error, 1)
	go func() { _, err := e.CollectResult(context.Background(), "job"); done <- err }()
	select {
	case <-reading:
	case <-time.After(5 * time.Second):
		t.Fatal("CollectResult never read the result")
	}
	// The collection holds an OBSERVE admission while it reads (audit
	// finding 6): a mutation is not admitted and nothing is submitted.
	if err := e.Cancel(context.Background(), "job"); !errors.Is(err, ErrUnknownUnresolved) || deletes.Load() != 0 {
		t.Fatalf("Cancel() during collection = %v with %d DELETEs, want ErrUnknownUnresolved and none", err, deletes.Load())
	}
	close(release)
	collectErr := <-done
	// After the collection settled, the cancellation is admitted once; its
	// unknown outcome is not erased and not replayed.
	if err := e.Cancel(context.Background(), "job"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("Cancel() = %v, want ErrUnknown", err)
	}
	second := e.Cancel(context.Background(), "job")
	if state := f.handle(t).State; state != string(HandleUnknown) || !errors.Is(second, ErrUnknownUnresolved) || deletes.Load() != 1 {
		t.Fatalf("after the stale collection: state=%s collect=%v second Cancel=%v DELETE submissions=%d; want UNKNOWN, refused, 1", state, collectErr, second, deletes.Load())
	}
}

func TestRunningJobDoesNotSettleAnUnknownCancel(t *testing.T) {
	t.Parallel()
	for name, deleting := range map[string]bool{"job_still_running": false, "deletion_pending": true} {
		t.Run(name, func(t *testing.T) {
			f := newProtocolFixture(t)
			var deletes int
			runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet {
					if deleting && deletes > 0 {
						return ambiguousReply(200, f.jobBody(map[string]any{"deletionTimestamp": "2026-10-10T09:00:00Z"})), nil
					}
					return ambiguousReply(200, f.jobBody(nil)), nil
				}
				deletes++
				return ambiguousReply(500, `{}`), nil
			})
			ctx := context.Background()
			if err := New(runtime, f.db).Cancel(ctx, "job"); !errors.Is(err, ErrUnknown) {
				t.Fatalf("Cancel() = %v, want ErrUnknown", err)
			}
			f.reopen(t)
			e := New(runtime, f.db)
			_, reconcileErr := e.Reconcile(ctx, f.attempt)
			second := e.Cancel(ctx, "job")
			if state := f.handle(t).State; state != string(HandleUnknown) || deletes != 1 || !errors.Is(second, ErrUnknownUnresolved) {
				t.Fatalf("reconcile=%v state=%s second Cancel=%v DELETE submissions=%d; want UNKNOWN, refused, 1", reconcileErr, state, second, deletes)
			}
		})
	}
}

func TestAbsentJobSettlesAnUnknownCancelByObservation(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	var deletes int
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			if deletes > 0 {
				return notFoundFor(r), nil
			}
			return ambiguousReply(200, f.jobBody(nil)), nil
		}
		deletes++
		return ambiguousReply(500, `{}`), nil
	})
	ctx := context.Background()
	if err := New(runtime, f.db).Cancel(ctx, "job"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("Cancel() = %v, want ErrUnknown", err)
	}
	f.reopen(t)
	e := New(runtime, f.db)
	if _, err := e.Reconcile(ctx, f.attempt); err != nil {
		t.Fatalf("Reconcile() = %v, want the observed removal to settle the cancellation", err)
	}
	handle := f.handle(t)
	if handle.State != string(HandleCancelled) {
		t.Fatalf("handle state after the Job was observed gone = %s, want CANCELLED", handle.State)
	}
	if deletes != 1 {
		t.Fatalf("DELETE submissions = %d, want 1", deletes)
	}
}

func TestUnknownCreateIsDurableBeforeSubmission(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	ctx := context.Background()
	task, _, err := f.db.CreateTask(ctx, domain.NewTask("create", "example.invalid/repo", "main", "create", "create"))
	if err != nil {
		t.Fatal(err)
	}
	route := frozenTestRoute()
	_, attempt, err := f.db.StartAttemptWithRoute(ctx, task.ID, "worker", snapshotOf(route))
	if err != nil {
		t.Fatal(err)
	}
	var posts int
	durableAtSubmission := false
	runtime := newArchivedRouteRuntime(KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "codex", Token: "synthetic", WorkerImage: "worker", ServiceAccount: "worker", HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return notFoundFor(r), nil
		}
		posts++
		handle, err := f.db.GetExecutionHandle(ctx, attempt.ID)
		durableAtSubmission = err == nil && handle.State == string(HandleUnknown)
		return nil, errors.New("synthetic accepted POST with a lost reply")
	})}})
	request := JobRequest{TaskID: task.ID, AttemptID: attempt.ID, Route: &route}
	if _, err := New(runtime, f.db).CreateJob(ctx, request); !errors.Is(err, ErrUnknown) {
		t.Fatalf("CreateJob() = %v, want ErrUnknown", err)
	}
	if !durableAtSubmission {
		t.Fatal("no durable UNKNOWN intent existed when the Job POST was submitted")
	}
	// A restarted Controller finds no Job at the name (it may have run and
	// been removed). That is not permission to create it again.
	f.reopen(t)
	if _, err := New(runtime, f.db).CreateJob(ctx, request); !errors.Is(err, ErrUnknownUnresolved) {
		t.Fatalf("CreateJob() after restart = %v, want ErrUnknownUnresolved", err)
	}
	if posts != 1 {
		t.Fatalf("POST submissions = %d, want 1", posts)
	}
}

func TestMissingRouteSourceAndLabelsMustRemainUnknown(t *testing.T) {
	t.Parallel()
	route := frozenTestRoute()
	runtime, _ := lostCreateRuntime(t, func(labels map[string]string) {
		for key := range labels {
			if strings.HasPrefix(key, routeLabelPrefix) {
				delete(labels, key)
			}
		}
	})
	handles := &fakeHandles{}
	if _, err := New(runtime, handles).CreateJob(context.Background(), JobRequest{TaskID: "task", AttemptID: "attempt", Route: &route}); !errors.Is(err, ErrUnknown) {
		t.Fatalf("CreateJob() = %v, want ErrUnknown", err)
	}
	// A restarted executor has no in-process memo and this store cannot
	// return the frozen route: the stripped Job proves nothing.
	_, err := New(runtime, handles).Reconcile(context.Background(), "attempt")
	if !errors.Is(err, ErrRouteMismatch) || handles.handles["attempt"].State != string(HandleUnknown) {
		t.Fatalf("Reconcile() = %v, state %s; want ErrRouteMismatch and UNKNOWN", err, handles.handles["attempt"].State)
	}
}

// createFixture is a second, route-frozen attempt without a handle.
func (f protocolFixture) createFixture(t *testing.T) JobRequest {
	t.Helper()
	ctx := context.Background()
	task, _, err := f.db.CreateTask(ctx, domain.NewTask("create", "example.invalid/repo", "main", "create", "create"))
	if err != nil {
		t.Fatal(err)
	}
	route := frozenTestRoute()
	_, attempt, err := f.db.StartAttemptWithRoute(ctx, task.ID, "worker", snapshotOf(route))
	if err != nil {
		t.Fatal(err)
	}
	return JobRequest{TaskID: task.ID, AttemptID: attempt.ID, Route: &route}
}

func productionRuntime(rt roundTripFunc) *KubernetesRuntime {
	return newArchivedRouteRuntime(KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "codex", Token: "synthetic", WorkerImage: "worker", ServiceAccount: "worker", HTTPClient: &http.Client{Transport: rt}})
}

type refusingCreateIntent struct{ *store.Store }

func (refusingCreateIntent) BeginExecutionCreate(context.Context, string, string, string, string) (store.ExecutionHandle, bool, error) {
	return store.ExecutionHandle{}, false, errors.New("synthetic ledger failure")
}

func TestCreateIsNotSubmittedWhenItsIntentCannotBePersisted(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	request := f.createFixture(t)
	var posts int
	runtime := productionRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return notFoundFor(r), nil
		}
		posts++
		return createdReply(t, r)
	})
	_, err := New(runtime, refusingCreateIntent{f.db}).CreateJob(context.Background(), request)
	if err == nil || errors.Is(err, ErrUnknown) {
		t.Fatalf("CreateJob() = %v, want a persistence failure that submitted nothing", err)
	}
	if posts != 0 {
		t.Fatalf("POST submissions = %d, want 0 when the intent cannot be persisted", posts)
	}
}

func TestDefinitiveCreateRefusalClearsTheIntentSoALaterCreationCanProceed(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	request := f.createFixture(t)
	var posts int
	runtime := productionRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return notFoundFor(r), nil
		}
		posts++
		if posts == 1 {
			return ambiguousReply(403, `{}`), nil
		}
		return createdReply(t, r)
	})
	e := New(runtime, f.db)
	if _, err := e.CreateJob(context.Background(), request); err == nil || errors.Is(err, ErrUnknown) {
		t.Fatalf("CreateJob() = %v, want a definitive refusal", err)
	}
	if _, err := f.db.GetExecutionHandle(context.Background(), request.AttemptID); !errors.Is(err, store.ErrExecutionHandleNotFound) {
		t.Fatalf("handle after a definitive refusal = %v, want none", err)
	}
	job, err := e.CreateJob(context.Background(), request)
	if err != nil || job.State != JobPending {
		t.Fatalf("CreateJob() after the refusal = (%+v, %v), want a new creation", job, err)
	}
	if handle, err := f.db.GetExecutionHandle(context.Background(), request.AttemptID); err != nil || handle.Unresolved() || handle.State != string(HandleCreated) {
		t.Fatalf("handle after the creation = %+v, %v; want a resolved CREATED handle", handle, err)
	}
}

type resolveRefusingHandles struct{ *store.Store }

func (resolveRefusingHandles) ResolveExecutionOperation(context.Context, string, string, string, string) error {
	return errors.New("synthetic ledger failure")
}

func TestCreateReportsUnknownWhenTheCreatedJobCannotBeRecorded(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	request := f.createFixture(t)
	var posts int
	runtime := productionRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return notFoundFor(r), nil
		}
		posts++
		return createdReply(t, r)
	})
	_, err := New(runtime, resolveRefusingHandles{f.db}).CreateJob(context.Background(), request)
	if !errors.Is(err, ErrUnknown) || !strings.Contains(err.Error(), "synthetic ledger failure") {
		t.Fatalf("CreateJob() = %v, want ErrUnknown carrying the ledger failure", err)
	}
	if _, err := New(runtime, f.db).CreateJob(context.Background(), request); !errors.Is(err, ErrUnknownUnresolved) {
		t.Fatalf("second CreateJob() = %v, want ErrUnknownUnresolved", err)
	}
	if posts != 1 {
		t.Fatalf("POST submissions = %d, want 1", posts)
	}
}

type gatedCreateHandles struct {
	*store.Store
	arrived sync.WaitGroup
}

func (g *gatedCreateHandles) GetExecutionHandle(ctx context.Context, attemptID string) (store.ExecutionHandle, error) {
	handle, err := g.Store.GetExecutionHandle(ctx, attemptID)
	g.arrived.Done()
	g.arrived.Wait()
	return handle, err
}

func TestOverlappingCreatesFromSeparateControllersSubmitOnce(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	request := f.createFixture(t)
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var posts atomic.Int32
	runtime := productionRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return notFoundFor(r), nil
		}
		posts.Add(1)
		entered <- struct{}{}
		<-release
		return createdReply(t, r)
	})
	handles := &gatedCreateHandles{Store: f.db}
	handles.arrived.Add(2)
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		// Separate executors share no in-process lock.
		e := New(runtime, handles)
		go func() { _, err := e.CreateJob(context.Background(), request); results <- err }()
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no creation reached the POST")
	}
	var got []error
	select {
	case err := <-results:
		got = append(got, err)
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the second creation neither failed nor submitted")
	}
	close(release)
	for len(got) < 2 {
		select {
		case err := <-results:
			got = append(got, err)
		case <-time.After(5 * time.Second):
			t.Fatal("creations did not finish")
		}
	}
	if posts.Load() != 1 {
		t.Fatalf("POST submissions = %d from two overlapping creations, want exactly one owner (%v)", posts.Load(), got)
	}
}

func TestAmbiguousMessageIsNotSettledByTheJobExisting(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	var posts int
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodPost:
			posts++
			return ambiguousReply(500, `{}`), nil
		case strings.Contains(r.URL.Path, "/pods"):
			return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod","uid":"pod-uid","labels":{"task_id":"`+f.task+`","attempt_id":"`+f.attempt+`","executor":"k3s"},"ownerReferences":[{"kind":"Job","name":"job","uid":"original-uid"}]}}]}`), nil
		default:
			return ambiguousReply(200, f.jobBody(nil)), nil
		}
	})
	ctx := context.Background()
	e := New(runtime, f.db)
	if err := e.SendMessageForAttempt(ctx, f.attempt, "continue"); !errors.Is(err, store.ErrContinuationDeliveryUnknown) {
		t.Fatalf("SendMessageForAttempt() = %v, want an unknown delivery", err)
	}
	if _, err := e.Reconcile(ctx, f.attempt); !errors.Is(err, ErrUnknownUnresolved) {
		t.Fatalf("Reconcile() = %v, want ErrUnknownUnresolved: a delivery has no observable effect", err)
	}
	if err := e.SendMessageForAttempt(ctx, f.attempt, "continue"); !errors.Is(err, store.ErrContinuationDeliveryUnknown) {
		t.Fatalf("second SendMessageForAttempt() = %v, want it refused", err)
	}
	if posts != 1 || f.handle(t).State != string(HandleUnknown) {
		t.Fatalf("message POST submissions = %d, state = %s; want 1 and UNKNOWN", posts, f.handle(t).State)
	}
}

func TestAmbiguousObservationIsSettledByObservingTheSameJobAgain(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	var gets int
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		gets++
		if gets == 1 {
			return notFoundFor(r), nil
		}
		return ambiguousReply(200, f.jobBody(nil)), nil
	})
	ctx := context.Background()
	e := New(runtime, f.db)
	if _, err := e.Observe(ctx, f.attempt); !errors.Is(err, ErrUnknown) {
		t.Fatalf("Observe() = %v, want ErrUnknown", err)
	}
	handle := f.handle(t)
	if handle.State != string(HandleUnknown) || handle.OperationKind != store.ExecutionOperationObserve || handle.OperationID == "" {
		t.Fatalf("handle after an ambiguous observation = %+v, want an unresolved OBSERVE operation", handle)
	}
	job, err := e.Reconcile(ctx, f.attempt)
	if err != nil || job.State != JobRunning {
		t.Fatalf("Reconcile() = (%+v, %v), want the Job observed RUNNING", job, err)
	}
	if handle := f.handle(t); handle.Unresolved() || handle.State != string(HandleRunning) {
		t.Fatalf("handle after reconciliation = %+v, want a resolved RUNNING handle", handle)
	}
}

// learnedIdentityRuntime has no deterministic name: the Job identity is only
// reported with the unknown outcome.
type learnedIdentityRuntime struct {
	*fakeRuntime
	observed []string
}

func (r *learnedIdentityRuntime) CreateJob(context.Context, JobRequest) (Job, error) {
	return Job{ID: "learned-job", State: JobUnknown}, ErrUnknown
}

func (r *learnedIdentityRuntime) Observe(_ context.Context, id, taskID, attemptID string) (Job, error) {
	r.observed = append(r.observed, id)
	return Job{ID: id, TaskID: taskID, AttemptID: attemptID, State: JobRunning}, nil
}

func TestUnknownCreateBindsTheIdentityTheRuntimeLearned(t *testing.T) {
	t.Parallel()
	runtime := &learnedIdentityRuntime{fakeRuntime: &fakeRuntime{jobs: map[string]Job{}}}
	handles := &fakeHandles{}
	e := New(runtime, handles)
	if _, err := e.CreateJob(context.Background(), JobRequest{TaskID: "task", AttemptID: "attempt"}); !errors.Is(err, ErrUnknown) {
		t.Fatalf("CreateJob() = %v, want ErrUnknown", err)
	}
	handle := handles.handles["attempt"]
	if handle.ExternalID != "learned-job" || !handle.Unresolved() || handle.OperationKind != store.ExecutionOperationCreate {
		t.Fatalf("handle = %+v, want the learned identity on the unresolved CREATE", handle)
	}
	// No route source exists for this fake store, but the executor submitted
	// the request itself and remembers its (absent) route.
	job, err := e.Reconcile(context.Background(), "attempt")
	if err != nil || job.State != JobRunning || len(runtime.observed) != 1 || runtime.observed[0] != "learned-job" {
		t.Fatalf("Reconcile() = (%+v, %v), observed %v; want the learned Job observed once", job, err, runtime.observed)
	}
}

// createdReply answers a Job creation as the API server does: with the created
// object, identified by its name, a UID and the submitted labels.
func createdReply(t *testing.T, r *http.Request) (*http.Response, error) {
	t.Helper()
	var submitted map[string]any
	if err := json.NewDecoder(r.Body).Decode(&submitted); err != nil {
		t.Errorf("decode the submitted Job: %v", err)
	}
	metadata, _ := submitted["metadata"].(map[string]any)
	return ambiguousReply(201, mustJSON(t, map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{"name": metadata["name"], "uid": "created-uid", "labels": metadata["labels"]}})), nil
}
