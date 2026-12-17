package k3s

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func ambiguousReply(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func ambiguousRuntime(rt roundTripFunc) *KubernetesRuntime {
	return NewKubernetesRuntime(KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "codex", Token: "synthetic", WorkerImage: "worker", ServiceAccount: "worker", HTTPClient: &http.Client{Transport: rt}})
}

const ambiguousJobBody = `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"job","uid":"uid","labels":{"task_id":"task","attempt_id":"attempt","executor":"k3s"}}}`

func runningHandle() *fakeHandles {
	return &fakeHandles{handles: map[string]store.ExecutionHandle{"attempt": {TaskID: "task", AttemptID: "attempt", Executor: "k3s", ExternalID: "job", State: string(HandleRunning)}}}
}

func TestCancelAmbiguousServerErrorFencesHandleAndIsNotReplayed(t *testing.T) {
	t.Parallel()
	deletes := 0
	handles := runningHandle()
	e := New(ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return ambiguousReply(200, ambiguousJobBody), nil
		}
		deletes++
		return ambiguousReply(500, `{}`), nil
	}), withoutFrozenRoute{handles})
	first := e.Cancel(context.Background(), "job")
	second := e.Cancel(context.Background(), "job")
	if !errors.Is(first, ErrUnknown) {
		t.Fatalf("first Cancel() error = %v, want ErrUnknown", first)
	}
	if !errors.Is(second, ErrUnknownUnresolved) {
		t.Fatalf("second Cancel() error = %v, want ErrUnknownUnresolved", second)
	}
	if deletes != 1 || handles.handles["attempt"].State != string(HandleUnknown) {
		t.Fatalf("DELETE submissions = %d, handle state = %s; want 1 and UNKNOWN", deletes, handles.handles["attempt"].State)
	}
}

func TestCancelDefinitiveRejectionDoesNotFenceHandle(t *testing.T) {
	t.Parallel()
	handles := runningHandle()
	e := New(ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return ambiguousReply(200, ambiguousJobBody), nil
		}
		return ambiguousReply(403, `{}`), nil
	}), withoutFrozenRoute{handles})
	err := e.Cancel(context.Background(), "job")
	if err == nil || errors.Is(err, ErrUnknown) {
		t.Fatalf("Cancel() error = %v, want a definitive non-UNKNOWN rejection", err)
	}
	if state := handles.handles["attempt"].State; state != string(HandleRunning) {
		t.Fatalf("handle state after a definitive rejection = %s, want RUNNING", state)
	}
}

func TestCreateJobMalformedSuccessBodyFencesAttemptAndIsNotReplayed(t *testing.T) {
	t.Parallel()
	posts := 0
	handles := &fakeHandles{}
	e := New(ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return notFoundFor(r), nil
		}
		posts++
		return ambiguousReply(201, `{"metadata":`), nil
	}), withoutFrozenRoute{handles})
	request := JobRequest{TaskID: "task", AttemptID: "attempt"}
	_, first := e.CreateJob(context.Background(), request)
	_, second := e.CreateJob(context.Background(), request)
	if !errors.Is(first, ErrUnknown) {
		t.Fatalf("first CreateJob() error = %v, want ErrUnknown", first)
	}
	if !errors.Is(second, ErrUnknownUnresolved) {
		t.Fatalf("second CreateJob() error = %v, want ErrUnknownUnresolved", second)
	}
	if posts != 1 || len(handles.handles) != 1 {
		t.Fatalf("POST submissions = %d, handles = %d; want 1 and 1", posts, len(handles.handles))
	}
}

// ctxHandles refuses writes made under a cancelled context, as the SQLite
// store does.
type ctxHandles struct{ *fakeHandles }

func (h ctxHandles) BeginExecutionOperation(ctx context.Context, external, kind, expected string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return h.fakeHandles.BeginExecutionOperation(ctx, external, kind, expected)
}

func (h ctxHandles) ResolveExecutionOperation(ctx context.Context, attempt, operation, external, state string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return h.fakeHandles.ResolveExecutionOperation(ctx, attempt, operation, external, state)
}

func TestCancelFencesHandleEvenWhenCallerContextIsCancelled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	deletes := 0
	handles := runningHandle()
	e := New(ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return ambiguousReply(200, ambiguousJobBody), nil
		}
		deletes++
		cancel()
		return nil, context.Canceled
	}), withoutFrozenRoute{ctxHandles{handles}})
	if err := e.Cancel(ctx, "job"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("Cancel() error = %v, want ErrUnknown", err)
	}
	if err := e.Cancel(context.Background(), "job"); !errors.Is(err, ErrUnknownUnresolved) {
		t.Fatalf("second Cancel() error = %v, want ErrUnknownUnresolved", err)
	}
	if deletes != 1 {
		t.Fatalf("DELETE submissions = %d, want 1", deletes)
	}
}
