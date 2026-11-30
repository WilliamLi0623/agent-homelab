package k3s

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// createEvidence describes the type identity a synthetic reply carries.
type createEvidence struct {
	kind, apiVersion string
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
	object := map[string]any{"metadata": map[string]any{"name": jobName(request.TaskID, request.AttemptID), "uid": "uid-1", "labels": labels}, "status": map[string]int{"active": 1}}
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
	for _, phase := range []string{"create_reply", "lost_reply_readback", "existing_adoption"} {
		for name, evidence := range createEvidenceCases {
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
						return ambiguousReply(404, `{}`), nil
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
	for _, kind := range []string{"Node", "Pod", "Job", ""} {
		t.Run("kind_"+kind, func(t *testing.T) {
			runtime := NewKubernetesRuntime(KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "default", Token: "synthetic", WorkerImage: "worker", ServiceAccount: "sa", DrainTimeout: time.Second, DrainPollInterval: time.Millisecond, HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				object := map[string]any{"metadata": map[string]string{"name": "codex-node"}, "spec": map[string]bool{"unschedulable": true}}
				if kind != "" {
					object["kind"] = kind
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
