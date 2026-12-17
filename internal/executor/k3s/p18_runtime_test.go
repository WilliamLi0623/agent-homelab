package k3s

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func p18RuntimeConfig(server *httptest.Server, client *http.Client) KubernetesConfig {
	return KubernetesConfig{BaseURL: server.URL, Namespace: "default", Token: "secret", WorkerImage: "worker:latest", ServiceAccount: "sa", Model: "openai-primary", WireAPI: "responses", OpenAIBaseURL: "https://cch.example/v1", ModelSecretName: "codex-model-gateway", ModelSecretKey: "api-key", QueueName: "default", CPURequest: "500m", MemoryRequest: "512Mi", CPULimit: "1", MemoryLimit: "1Gi", HTTPClient: client}
}

// P18 cell (c) lost response after a successful side effect: the API server
// creates the Job but the response never reaches the Controller. The runtime
// reports UNKNOWN (never "failed"), and a later attempt to create the same
// attempt's Job finds the existing Job by its deterministic name instead of
// POSTing a second one.
func TestP18CreateJobLostResponseIsUnknownAndRetryDoesNotPostAgain(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	var created atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if !created.Load() {
				writeNotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"` + jobName("task-1", "attempt-1") + `","uid":"accepted-uid","labels":{"task_id":"task-1","attempt_id":"attempt-1","executor":"k3s","kueue.x-k8s.io/queue-name":"default"}}}`))
			return
		}
		posts.Add(1)
		created.Store(true) // the side effect happened ...
		time.Sleep(300 * time.Millisecond)
		w.WriteHeader(http.StatusCreated) // ... but the answer arrives too late.
	}))
	defer server.Close()
	request := JobRequest{TaskID: "task-1", AttemptID: "attempt-1", Prompt: "hello"}

	impatient := NewKubernetesRuntime(p18RuntimeConfig(server, &http.Client{Timeout: 50 * time.Millisecond}))
	if _, err := impatient.CreateJob(context.Background(), request); !errors.Is(err, ErrUnknown) {
		t.Fatalf("CreateJob() with a lost response = %v, want ErrUnknown", err)
	}
	patient := NewKubernetesRuntime(p18RuntimeConfig(server, server.Client()))
	job, err := patient.CreateJob(context.Background(), request)
	if err != nil {
		t.Fatalf("CreateJob() retry = %v", err)
	}
	if posts.Load() != 1 || job.ID == "" {
		t.Fatalf("POSTs = %d job=%+v; the retry must reuse the Job the first call created", posts.Load(), job)
	}
}

// P18 cell (d) worker outcome mapping: the Kubernetes Job counters map to one
// state, success wins over failure, and the runtime has no way to report
// CANCELLED (a cancelled Job is deleted and later observes as not found, which
// is UNKNOWN; see TestKubernetesRuntimeObserveNotFoundIsUnknown).
func TestP18JobStateMapsKubernetesCounters(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		active, succeeded, failed int
		want                      JobState
	}{
		{0, 0, 0, JobPending},
		{1, 0, 0, JobRunning},
		{0, 1, 0, JobSucceeded},
		{0, 0, 1, JobFailed},
		{1, 0, 1, JobFailed},
		{0, 1, 1, JobSucceeded},
	} {
		if got := jobState(tc.active, tc.succeeded, tc.failed); got != tc.want {
			t.Fatalf("jobState(%d,%d,%d) = %s, want %s", tc.active, tc.succeeded, tc.failed, got, tc.want)
		}
	}
}

// failFirstCreateSettlement loses the outcome write after a Job is accepted.
// The preceding CREATE intent is in native SQLite and survives process loss.
type failFirstCreateSettlement struct {
	*store.Store
	failed bool
}

func (f *failFirstCreateSettlement) ResolveExecutionOperation(ctx context.Context, attemptID, operationID, externalID, state string) error {
	if !f.failed {
		f.failed = true
		return errors.New("controller died before the accepted Job outcome was recorded")
	}
	return f.Store.ResolveExecutionOperation(ctx, attemptID, operationID, externalID, state)
}

// P18 cell (c): lost persistence after submit retains CREATE across reopen.
// A dispatch cannot replay it; only an attributable observation can settle it.
func TestP18CrashBetweenJobCreateAndHandleRecordAdoptsExistingJob(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	request := f.createFixture(t)
	var posts atomic.Int32
	var mu sync.Mutex
	var accepted []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet {
			if accepted == nil {
				writeNotFound(w, r)
				return
			}
			_, _ = w.Write(accepted)
			return
		}
		if r.Method != http.MethodPost {
			t.Errorf("unexpected mutation %s", r.Method)
			w.WriteHeader(500)
			return
		}
		posts.Add(1)
		var manifest struct {
			Metadata map[string]any `json:"metadata"`
		}
		if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		manifest.Metadata["uid"] = "accepted-uid"
		accepted, _ = json.Marshal(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": manifest.Metadata, "status": map[string]int{"active": 1}})
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(accepted)
	}))
	defer server.Close()
	runtime := NewKubernetesRuntime(p18RuntimeConfig(server, server.Client()))
	handles := &failFirstCreateSettlement{Store: f.db}
	if _, err := New(runtime, handles).CreateJob(context.Background(), request); !errors.Is(err, ErrUnknown) || !handles.failed || posts.Load() != 1 {
		t.Fatalf("lost accepted outcome: err=%v failure entered=%t POSTs=%d", err, handles.failed, posts.Load())
	}
	before, err := f.db.GetExecutionHandle(context.Background(), request.AttemptID)
	if err != nil || !before.Unresolved() || before.OperationKind != store.ExecutionOperationCreate {
		t.Fatalf("CREATE intent=%+v err=%v", before, err)
	}
	f.reopen(t)
	restarted := New(runtime, f.db)
	if _, err := restarted.CreateJob(context.Background(), request); !errors.Is(err, ErrUnknownUnresolved) {
		t.Fatalf("restart create=%v, want unresolved", err)
	}
	after, err := f.db.GetExecutionHandle(context.Background(), request.AttemptID)
	if err != nil || after != before || posts.Load() != 1 {
		t.Fatalf("restart replayed or changed CREATE: before=%+v after=%+v err=%v POSTs=%d", before, after, err, posts.Load())
	}
	job, err := restarted.Reconcile(context.Background(), request.AttemptID)
	if err != nil {
		t.Fatalf("observe accepted Job after reopen=%v", err)
	}
	handle, err := f.db.GetExecutionHandle(context.Background(), request.AttemptID)
	if err != nil || handle.Unresolved() || handle.ExternalID != job.ID {
		t.Fatalf("handle=%+v err=%v job=%+v; observed Job must settle CREATE", handle, err, job)
	}
	if _, err := restarted.CreateJob(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if posts.Load() != 1 {
		t.Fatalf("POSTs=%d, want one accepted creation", posts.Load())
	}
}
