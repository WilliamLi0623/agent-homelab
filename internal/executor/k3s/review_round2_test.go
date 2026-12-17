package k3s

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// A message to a Job whose worker Pod is not listed yet is refused by the
// runtime before any message POST. That proven non-submission settles exactly
// its own MESSAGE operation: the handle is usable again, across a restart,
// and a later message is delivered once. Synthetic transport and SQLite.
func TestMessageBeforeWorkerPodIsListedIsARefusalNotAnUnknownDelivery(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	var ready atomic.Bool
	var posts atomic.Int32
	runtime := productionRuntime(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs/job"):
			return ambiguousReply(200, f.jobBody(nil)), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods"):
			if !ready.Load() {
				return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[]}`), nil
			}
			pod, _ := json.Marshal(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": []any{map[string]any{"metadata": map[string]any{"name": "pod", "uid": "pod-uid", "labels": map[string]string{"task_id": f.task, "attempt_id": f.attempt, "executor": executorName}, "ownerReferences": []any{map[string]string{"kind": "Job", "name": "job", "uid": "original-uid"}}}}}})
			return ambiguousReply(200, string(pod)), nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/proxy/v1/messages"):
			posts.Add(1)
			return ambiguousReply(200, `{"thread_id":"thread","events":["delivered"]}`), nil
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		return ambiguousReply(500, `{}`), nil
	})
	ctx := context.Background()
	first := New(runtime, f.db).SendMessage(ctx, "job", "hello")
	handle := f.handle(t)
	if first == nil || errors.Is(first, ErrUnknown) || !errors.Is(first, ErrWorkerNotReady) || handle.Unresolved() || handle.State != string(HandleRunning) || posts.Load() != 0 {
		t.Fatalf("pre-submission refusal stranded the handle: err=%v handle=%s/%s/%q POSTs=%d", first, handle.State, handle.OperationKind, handle.OperationID, posts.Load())
	}
	f.reopen(t)
	ready.Store(true)
	if err := New(runtime, f.db).SendMessage(ctx, "job", "hello"); err != nil || posts.Load() != 1 {
		t.Fatalf("message after readiness: err=%v POSTs=%d", err, posts.Load())
	}
	if after := f.handle(t); after.Unresolved() || after.State != string(HandleRunning) {
		t.Fatalf("delivered message left handle %s/%s", after.State, after.OperationKind)
	}
}

// A creation the runtime refuses during local validation never reaches the
// cluster: its CREATE intent is cleared instead of left UNKNOWN, and a later
// valid creation submits exactly once.
func TestCreateRefusedByLocalValidationClearsItsIntent(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	request := f.createFixture(t)
	var requests, posts atomic.Int32
	runtime := productionRuntime(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		if r.Method == http.MethodGet {
			return notFoundFor(r), nil
		}
		posts.Add(1)
		var manifest struct {
			Metadata struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
		}
		_ = json.NewDecoder(r.Body).Decode(&manifest)
		body, _ := json.Marshal(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{"name": manifest.Metadata.Name, "uid": "created-uid", "labels": manifest.Metadata.Labels}})
		return ambiguousReply(201, string(body)), nil
	})
	ctx := context.Background()
	invalid := request
	invalid.WorkspacePath = "/elsewhere"
	_, first := New(runtime, f.db).CreateJob(ctx, invalid)
	if first == nil || errors.Is(first, ErrUnknown) || requests.Load() != 0 {
		t.Fatalf("local validation failure: err=%v requests=%d", first, requests.Load())
	}
	if handle, err := f.db.GetExecutionHandle(ctx, request.AttemptID); !errors.Is(err, store.ErrExecutionHandleNotFound) {
		t.Fatalf("refused creation left intent %+v err=%v", handle, err)
	}
	f.reopen(t)
	if _, err := New(runtime, f.db).CreateJob(ctx, request); err != nil || posts.Load() != 1 {
		t.Fatalf("valid creation after refusal: err=%v POSTs=%d", err, posts.Load())
	}
}

// A DELETE reply is attributable only when it is a Status or the object of
// the kind that was deleted. A syntactically valid object of another kind
// that echoes the name and UID does not establish the deletion.
func TestJobDeleteReplyOfAnotherKindIsNotAnAcknowledgment(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"Pod", "Node", "Job"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtocolFixture(t)
			var deletes atomic.Int32
			runtime := productionRuntime(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodDelete {
					deletes.Add(1)
					return ambiguousReply(200, `{"kind":"`+kind+`","apiVersion":"`+kindAPIVersion(kind)+`","metadata":{"name":"job","uid":"original-uid"}}`), nil
				}
				return ambiguousReply(200, f.jobBody(nil)), nil
			})
			ctx := context.Background()
			first := New(runtime, f.db).Cancel(ctx, "job")
			if kind == "Job" {
				if first != nil || f.handle(t).Unresolved() || deletes.Load() != 1 {
					t.Fatalf("Job deletion receipt control: err=%v DELETEs=%d", first, deletes.Load())
				}
				return
			}
			before := f.handle(t)
			f.reopen(t)
			second := New(runtime, f.db).Cancel(ctx, "job")
			after := f.handle(t)
			if !errors.Is(first, ErrUnknown) || !errors.Is(second, ErrUnknownUnresolved) || !before.Unresolved() || before.OperationKind != store.ExecutionOperationCancel || after != before || deletes.Load() != 1 {
				t.Fatalf("%s reply cleared the Job CANCEL: first=%v second=%v handle=%s/%s DELETEs=%d", kind, first, second, after.State, after.OperationKind, deletes.Load())
			}
		})
	}
}

func TestPodAndNodeDeleteRepliesMustNameTheirKind(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"Job", "Node", "Pod"} {
		t.Run("pod_reply_"+kind, func(t *testing.T) {
			var deletes atomic.Int32
			runtime := NewKubernetesRuntime(KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "default", Token: "synthetic", WorkerImage: "worker", ServiceAccount: "sa", DrainTimeout: 200 * time.Millisecond, DrainPollInterval: time.Millisecond, HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.Method == http.MethodPatch:
					return ambiguousReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"codex-node"},"spec":{"unschedulable":true}}`), nil
				case r.Method == http.MethodGet:
					if kind == "Pod" && deletes.Load() > 0 {
						return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[]}`), nil
					}
					return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"namespace":"default","name":"work","uid":"work-uid"},"spec":{"nodeName":"codex-node"},"status":{"phase":"Running"}}]}`), nil
				case r.Method == http.MethodDelete:
					deletes.Add(1)
					return ambiguousReply(200, `{"kind":"`+kind+`","apiVersion":"`+kindAPIVersion(kind)+`","metadata":{"name":"work","uid":"work-uid"}}`), nil
				}
				return ambiguousReply(500, `{}`), nil
			})}})
			err := runtime.Drain(context.Background(), "codex-node")
			if kind == "Pod" {
				if err != nil || deletes.Load() != 1 {
					t.Fatalf("Pod deletion receipt control: err=%v DELETEs=%d", err, deletes.Load())
				}
				return
			}
			if !errors.Is(err, ErrUnknown) || deletes.Load() != 1 {
				t.Fatalf("%s reply accepted as a Pod deletion: err=%v DELETEs=%d", kind, err, deletes.Load())
			}
		})
		t.Run("node_reply_"+kind, func(t *testing.T) {
			runtime := NewKubernetesRuntime(KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "default", Token: "synthetic", WorkerImage: "worker", ServiceAccount: "sa", HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return ambiguousReply(200, `{"kind":"`+kind+`","apiVersion":"`+kindAPIVersion(kind)+`","metadata":{"name":"codex-node"}}`), nil
			})}})
			err := runtime.RemoveNode(context.Background(), "codex-node")
			if kind == "Node" {
				if err != nil {
					t.Fatalf("Node deletion receipt control: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrUnknown) {
				t.Fatalf("foreign kind accepted as a Node deletion: %v", err)
			}
		})
	}
}

// Initial adoption of an existing Job and the CREATE acknowledgment use the
// same complete route projection as every later operation: an extra route
// label is a mismatch, and the creation stays unresolved.
func TestInitialJobEvidenceRejectsAnExtraRouteLabel(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"existing", "create_reply"} {
		t.Run(phase, func(t *testing.T) {
			f := newProtocolFixture(t)
			request := f.createFixture(t)
			var posts atomic.Int32
			runtime := productionRuntime(func(r *http.Request) (*http.Response, error) {
				labels := routeLabels(*request.Route)
				labels["task_id"], labels["attempt_id"], labels["executor"] = request.TaskID, request.AttemptID, executorName
				labels[routeLabelPrefix+"extra"] = "foreign"
				name := jobName(request.TaskID, request.AttemptID)
				body, _ := json.Marshal(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{"name": name, "uid": "uid-1", "labels": labels}, "status": map[string]int{"active": 1}})
				if r.Method == http.MethodGet {
					if phase == "existing" {
						return ambiguousReply(200, string(body)), nil
					}
					return notFoundFor(r), nil
				}
				posts.Add(1)
				return ambiguousReply(201, string(body)), nil
			})
			_, err := New(runtime, f.db).CreateJob(context.Background(), request)
			handle, handleErr := f.db.GetExecutionHandle(context.Background(), request.AttemptID)
			wantPosts := int32(0)
			if phase == "create_reply" {
				wantPosts = 1
			}
			if !errors.Is(err, ErrUnknown) || handleErr != nil || !handle.Unresolved() || handle.OperationKind != store.ExecutionOperationCreate || posts.Load() != wantPosts {
				t.Fatalf("extra route label accepted as creation evidence: err=%v handle=%s/%s POSTs=%d", err, handle.State, handle.OperationKind, posts.Load())
			}
		})
	}
}
