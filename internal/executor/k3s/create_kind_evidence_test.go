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

// createEvidence describes the type identity a synthetic reply carries.
type createEvidence struct {
	kind, apiVersion string
	namespace        string
	omitKind         bool
	accepted         bool
}

var createEvidenceCases = map[string]createEvidence{
	"job_batch_v1":      {kind: "Job", apiVersion: "batch/v1", accepted: true},
	"pod":               {kind: "Pod", apiVersion: "v1"},
	"node":              {kind: "Node", apiVersion: "v1"},
	"job_wrong_group":   {kind: "Job", apiVersion: "v1"},
	"kind_omitted":      {omitKind: true, apiVersion: "batch/v1"},
	"job_no_apiversion": {kind: "Job"},
}

func (e createEvidence) body(request JobRequest) string {
	labels := routeLabels(*request.Route)
	labels["task_id"], labels["attempt_id"], labels["executor"] = request.TaskID, request.AttemptID, executorName
	metadata := map[string]any{"name": jobName(request.TaskID, request.AttemptID), "uid": "uid-1", "labels": labels}
	if e.namespace != "" {
		metadata["namespace"] = e.namespace
	}
	object := map[string]any{"metadata": metadata, "status": map[string]int{"active": 1}}
	if !e.omitKind {
		object["kind"] = e.kind
	}
	if e.apiVersion != "" {
		object["apiVersion"] = e.apiVersion
	}
	encoded, _ := json.Marshal(object)
	return string(encoded)
}

// Positive evidence that settles a CREATE must be a Job of the batch/v1
// group: the direct acknowledgment, the read-back after a lost reply, and an
// existing Job adopted at the deterministic name. A reply of another kind,
// another group or without a kind stays UNKNOWN; nothing is submitted again.
func TestCreateEvidenceMustBeABatchV1Job(t *testing.T) {
	t.Parallel()
	runCreateEvidence(t, createEvidenceCases)
}

// A Job that explicitly names a namespace other than the configured one is
// not evidence about the Job that was requested there. An omitted namespace
// keeps the established behaviour (the request URL names the namespace).
func TestCreateEvidenceMustNotNameAnotherNamespace(t *testing.T) {
	t.Parallel()
	runCreateEvidence(t, map[string]createEvidence{
		"same_namespace":    {kind: "Job", apiVersion: "batch/v1", namespace: "codex", accepted: true},
		"omitted_namespace": {kind: "Job", apiVersion: "batch/v1", accepted: true},
		"other_namespace":   {kind: "Job", apiVersion: "batch/v1", namespace: "neighbor"},
	})
}

func runCreateEvidence(t *testing.T, cases map[string]createEvidence) {
	for _, phase := range []string{"create_reply", "lost_reply_readback", "existing_adoption"} {
		for name, evidence := range cases {
			t.Run(phase+"/"+name, func(t *testing.T) {
				f := newProtocolFixture(t)
				request := f.createFixture(t)
				var posts atomic.Int32
				var readback atomic.Bool
				runtime := productionRuntime(func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodGet {
						if phase == "existing_adoption" || readback.Load() {
							return ambiguousReply(200, evidence.body(request)), nil
						}
						return notFoundFor(r), nil
					}
					posts.Add(1)
					if phase == "lost_reply_readback" {
						return ambiguousReply(500, `{}`), nil
					}
					return ambiguousReply(201, evidence.body(request)), nil
				})
				ctx := context.Background()
				_, err := New(runtime, f.db).CreateJob(ctx, request)
				if phase == "lost_reply_readback" {
					if !errors.Is(err, ErrUnknown) {
						t.Fatalf("setup: lost reply = %v", err)
					}
					f.reopen(t)
					readback.Store(true)
					_, err = New(runtime, f.db).Reconcile(ctx, request.AttemptID)
				}
				handle, handleErr := f.db.GetExecutionHandle(ctx, request.AttemptID)
				wantPosts := int32(1)
				if phase == "existing_adoption" {
					wantPosts = 0
				}
				if handleErr != nil || posts.Load() != wantPosts {
					t.Fatalf("handle read=%v POSTs=%d want %d", handleErr, posts.Load(), wantPosts)
				}
				if evidence.accepted {
					if err != nil || handle.Unresolved() {
						t.Fatalf("batch/v1 Job evidence refused: err=%v handle=%s/%s", err, handle.State, handle.OperationKind)
					}
					return
				}
				if err == nil || !handle.Unresolved() || handle.OperationKind != store.ExecutionOperationCreate {
					t.Fatalf("%s accepted as Job evidence: err=%v handle=%s/%s", name, err, handle.State, handle.OperationKind)
				}
			})
		}
	}
}

// CORDON is complete only when the reply is the Node itself, marked
// unschedulable; an object of another kind echoing the name is not evidence.
func TestCordonEvidenceMustBeTheNode(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"Node", "Pod", "Job", ""} {
		t.Run("kind_"+kind, func(t *testing.T) {
			runtime := NewKubernetesRuntime(KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "default", Token: "synthetic", WorkerImage: "worker", ServiceAccount: "sa", DrainTimeout: time.Second, DrainPollInterval: time.Millisecond, HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				object := map[string]any{"metadata": map[string]string{"name": "codex-node"}, "spec": map[string]bool{"unschedulable": true}}
				if kind != "" {
					object["kind"] = kind
					object["apiVersion"] = "v1"
				}
				encoded, _ := json.Marshal(object)
				return ambiguousReply(200, string(encoded)), nil
			})}})
			err := runtime.Cordon(context.Background(), "codex-node")
			if kind == "Node" {
				if err != nil {
					t.Fatalf("Node cordon receipt control: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrUnknown) {
				t.Fatalf("kind %q accepted as CORDON evidence: %v", kind, err)
			}
		})
	}
}

// The worker Pod a message is sent to, and an object returned for a Job
// deletion, must not name another namespace either.
func TestPodAndDeleteEvidenceMustNotNameAnotherNamespace(t *testing.T) {
	t.Parallel()
	for _, namespace := range []string{"codex", "", "neighbor"} {
		t.Run("message_pod_"+namespace, func(t *testing.T) {
			f := newProtocolFixture(t)
			var posts atomic.Int32
			runtime := productionRuntime(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs/job"):
					return ambiguousReply(200, f.jobBody(nil)), nil
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods"):
					metadata := map[string]any{"name": "pod", "uid": "pod-uid", "labels": map[string]string{"task_id": f.task, "attempt_id": f.attempt, "executor": executorName}, "ownerReferences": []any{map[string]string{"kind": "Job", "name": "job", "uid": "original-uid"}}}
					if namespace != "" {
						metadata["namespace"] = namespace
					}
					encoded, _ := json.Marshal(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": []any{map[string]any{"metadata": metadata}}})
					return ambiguousReply(200, string(encoded)), nil
				case r.Method == http.MethodPost:
					posts.Add(1)
					return ambiguousReply(200, `{"thread_id":"thread","events":["delivered"]}`), nil
				}
				return ambiguousReply(500, `{}`), nil
			})
			err := New(runtime, f.db).SendMessage(context.Background(), "job", "hello")
			if namespace == "neighbor" {
				if err == nil || posts.Load() != 0 {
					t.Fatalf("Pod in another namespace addressed: err=%v POSTs=%d", err, posts.Load())
				}
				return
			}
			if err != nil || posts.Load() != 1 {
				t.Fatalf("Pod namespace control: err=%v POSTs=%d", err, posts.Load())
			}
		})
		t.Run("job_delete_"+namespace, func(t *testing.T) {
			f := newProtocolFixture(t)
			var deletes atomic.Int32
			runtime := productionRuntime(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodDelete {
					deletes.Add(1)
					metadata := map[string]any{"name": "job", "uid": "original-uid"}
					if namespace != "" {
						metadata["namespace"] = namespace
					}
					encoded, _ := json.Marshal(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": metadata})
					return ambiguousReply(200, string(encoded)), nil
				}
				return ambiguousReply(200, f.jobBody(nil)), nil
			})
			err := New(runtime, f.db).Cancel(context.Background(), "job")
			handle := f.handle(t)
			if namespace == "neighbor" {
				if !errors.Is(err, ErrUnknown) || !handle.Unresolved() || handle.OperationKind != store.ExecutionOperationCancel || deletes.Load() != 1 {
					t.Fatalf("deletion receipt from another namespace cleared CANCEL: err=%v handle=%s/%s", err, handle.State, handle.OperationKind)
				}
				return
			}
			if err != nil || handle.Unresolved() {
				t.Fatalf("deletion receipt namespace control: err=%v handle=%s/%s", err, handle.State, handle.OperationKind)
			}
		})
	}
}
