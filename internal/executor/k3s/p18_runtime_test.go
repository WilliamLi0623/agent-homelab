package k3s

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
	var posts atomic.Int32
	var created atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if !created.Load() {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"metadata":{"name":"job","labels":{"task_id":"task-1","attempt_id":"attempt-1","executor":"k3s","kueue.x-k8s.io/queue-name":"default"}}}`))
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

// failFirstRecord simulates the Controller dying after the Job was created and
// before the execution handle was durably recorded.
type failFirstRecord struct {
	*fakeHandles
	failed bool
}

func (f *failFirstRecord) RecordExecutionHandle(ctx context.Context, taskID, attemptID, executor, externalID, state string) (store.ExecutionHandle, bool, error) {
	if !f.failed {
		f.failed = true
		return store.ExecutionHandle{}, false, errors.New("controller died before the handle was recorded")
	}
	return f.fakeHandles.RecordExecutionHandle(ctx, taskID, attemptID, executor, externalID, state)
}

// P18 cell (c) restart between submit and handle record: the Job exists but
// the Controller has no handle for it. The next CreateJob must adopt the
// existing Job through its deterministic name, not POST a second one.
func TestP18CrashBetweenJobCreateAndHandleRecordAdoptsExistingJob(t *testing.T) {
	var posts atomic.Int32
	var created atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			if !created.Load() {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(`{"metadata":{"name":"job","labels":{"task_id":"task-1","attempt_id":"attempt-1","executor":"k3s","kueue.x-k8s.io/queue-name":"default"}}}`))
			return
		}
		posts.Add(1)
		created.Store(true)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"metadata":{"name":"job"}}`))
	}))
	defer server.Close()
	handles := &failFirstRecord{fakeHandles: &fakeHandles{}}
	executor := New(NewKubernetesRuntime(p18RuntimeConfig(server, server.Client())), handles)
	request := JobRequest{TaskID: "task-1", AttemptID: "attempt-1", Prompt: "hello"}
	if _, err := executor.CreateJob(context.Background(), request); err == nil {
		t.Fatal("CreateJob() succeeded although the handle could not be recorded")
	}
	job, err := executor.CreateJob(context.Background(), request)
	if err != nil {
		t.Fatalf("CreateJob() after the crash = %v", err)
	}
	handle, err := handles.GetExecutionHandle(context.Background(), "attempt-1")
	if err != nil || handle.ExternalID != job.ID {
		t.Fatalf("handle=%+v err=%v job=%+v; the adopted Job must be recorded", handle, err, job)
	}
	if posts.Load() != 1 {
		t.Fatalf("POSTs = %d, want 1: the existing Job must be adopted, not recreated", posts.Load())
	}
}
