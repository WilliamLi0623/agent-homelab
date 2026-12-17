package k3s

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// k8sMalformedReplies are the replies a mutating Kubernetes client method must
// treat as unproven. name and uid are the identity the request was bound to.
func k8sMalformedReplies(name, uid string) map[string]string {
	return map[string]string{
		"empty":            "",
		"null":             "null",
		"wrong_type":       `{"metadata":"` + name + `"}`,
		"wrong_type_array": `[]`,
		"missing_identity": `{}`,
		"foreign_identity": `{"metadata":{"name":"someone-else","uid":"foreign-uid"},"kind":"Status","status":"Success","details":{"name":"someone-else","uid":"foreign-uid"}}`,
		"duplicate_keys":   `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"` + name + `","name":"someone-else","uid":"` + uid + `"}}`,
		"oversized":        `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"` + name + `","uid":"` + uid + `","annotations":{"pad":"` + strings.Repeat("A", 3<<20) + `"}}}`,
		"truncated":        `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"` + name + `","uid":"`,
	}
}

func statusSuccess(name, uid string) string {
	return mustJSONValue(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success", "details": map[string]any{"name": name, "uid": uid}})
}

func mustJSONValue(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func TestFrozenRouteIsCheckedBeforeCancel(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	var deletes atomic.Int32
	labels := routeLabels(frozenTestRoute())
	labels[routeLabelPrefix+"fingerprint"] = "foreign-fingerprint"
	labels["task_id"], labels["attempt_id"], labels["executor"] = f.task, f.attempt, executorName
	body := mustJSONValue(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{"name": "job", "uid": "replacement-uid", "labels": labels}, "status": map[string]int{"active": 1}})
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodDelete {
			deletes.Add(1)
			return ambiguousReply(200, statusSuccess("job", "replacement-uid")), nil
		}
		return ambiguousReply(200, body), nil
	})
	err := New(runtime, f.db).Cancel(context.Background(), "job")
	if err == nil || deletes.Load() != 0 {
		t.Fatalf("a Job carrying a foreign route was mutated: Cancel=%v DELETEs=%d; want a refusal before any submission", err, deletes.Load())
	}
}

func TestFrozenRouteIsCheckedBeforeDelivery(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	var posts atomic.Int32
	labels := routeLabels(frozenTestRoute())
	labels[routeLabelPrefix+"fingerprint"] = "foreign-fingerprint"
	labels["task_id"], labels["attempt_id"], labels["executor"] = f.task, f.attempt, executorName
	body := mustJSONValue(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{"name": "job", "uid": "original-uid", "labels": labels}, "status": map[string]int{"active": 1}})
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodPost:
			posts.Add(1)
			return ambiguousReply(200, `{"thread_id":"t","events":[]}`), nil
		case strings.Contains(r.URL.Path, "/pods"):
			return ambiguousReply(200, podListBody(f)), nil
		}
		return ambiguousReply(200, body), nil
	})
	if err := New(runtime, f.db).SendMessageForAttempt(context.Background(), f.attempt, "continue"); err == nil || posts.Load() != 0 {
		t.Fatalf("a message reached a Job with a foreign route: err=%v POSTs=%d", err, posts.Load())
	}
}

func TestWorkerEventsMustBeAStringArray(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		events string
		valid  bool
	}{
		"object": {`{}`, false}, "boolean": {`false`, false}, "number": {`0`, false}, "string": {`"done"`, false},
		"array_of_objects": {`[{}]`, false}, "array_of_numbers": {`[1,2]`, false}, "null": {`null`, false},
		"strings": {`["turn/started","turn/completed"]`, true}, "empty_array": {`[]`, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newProtocolFixture(t)
			posts := 0
			runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.Method == http.MethodPost:
					posts++
					return ambiguousReply(200, `{"thread_id":"thread","events":`+tc.events+`}`), nil
				case strings.Contains(r.URL.Path, "/pods"):
					return ambiguousReply(200, podListBody(f)), nil
				}
				return ambiguousReply(200, f.jobBody(nil)), nil
			})
			first := New(runtime, f.db).SendMessageForAttempt(context.Background(), f.attempt, "continue")
			f.reopen(t)
			second := New(runtime, f.db).SendMessageForAttempt(context.Background(), f.attempt, "continue")
			handle := f.handle(t)
			if tc.valid {
				if first != nil || second != nil || handle.Unresolved() || posts != 2 {
					t.Fatalf("a valid acknowledgment was refused: first=%v second=%v handle=%+v POSTs=%d", first, second, handle, posts)
				}
				return
			}
			if !errors.Is(first, store.ErrContinuationDeliveryUnknown) || second == nil || !handle.Unresolved() || posts != 1 {
				t.Fatalf("a malformed acknowledgment released the fence: first=%v second=%v handle=%s/%s POSTs=%d; want unresolved and one POST across a restart", first, second, handle.State, handle.OperationKind, posts)
			}
		})
	}
}

func TestExistingJobCreationRequiresCompleteIdentity(t *testing.T) {
	t.Parallel()
	cases := map[string]func(metadata map[string]any){
		"missing_uid":     func(m map[string]any) { delete(m, "uid") },
		"empty_uid":       func(m map[string]any) { m["uid"] = "" },
		"foreign_name":    func(m map[string]any) { m["name"] = "foreign-job" },
		"missing_name":    func(m map[string]any) { delete(m, "name") },
		"foreign_attempt": func(m map[string]any) { m["labels"].(map[string]string)["attempt_id"] = "someone-else" },
		"foreign_route":   func(m map[string]any) { m["labels"].(map[string]string)[routeLabelPrefix+"fingerprint"] = "foreign" },
		"route_stripped": func(m map[string]any) {
			for key := range m["labels"].(map[string]string) {
				if strings.HasPrefix(key, routeLabelPrefix) {
					delete(m["labels"].(map[string]string), key)
				}
			}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			db, err := store.Open(filepath.Join(t.TempDir(), "create.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			ctx := context.Background()
			task, _, err := db.CreateTask(ctx, domain.NewTask("create", "example.invalid/repo", "main", "create", "create"))
			if err != nil {
				t.Fatal(err)
			}
			route := frozenTestRoute()
			_, attempt, err := db.StartAttemptWithRoute(ctx, task.ID, "worker", snapshotOf(route))
			if err != nil {
				t.Fatal(err)
			}
			labels := routeLabels(route)
			labels["task_id"], labels["attempt_id"], labels["executor"] = task.ID, attempt.ID, executorName
			metadata := map[string]any{"name": jobName(task.ID, attempt.ID), "uid": "original-uid", "labels": labels}
			mutate(metadata)
			body := mustJSONValue(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": metadata, "status": map[string]int{"active": 1}})
			mutations := 0
			runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet {
					mutations++
				}
				return ambiguousReply(200, body), nil
			})
			_, createErr := New(runtime, db).CreateJob(ctx, JobRequest{TaskID: task.ID, AttemptID: attempt.ID, Route: &route})
			handle, readErr := db.GetExecutionHandle(ctx, attempt.ID)
			if !errors.Is(createErr, ErrUnknown) || readErr != nil || !handle.Unresolved() || mutations != 0 {
				t.Fatalf("an unproven existing Job settled CREATE: result=%v handle=%s/%s (%v) mutations=%d; want ErrUnknown, an open CREATE and no submission", createErr, handle.State, handle.OperationKind, readErr, mutations)
			}
		})
	}
}

// TestMalformedReplyTableForJobMethods feeds every mutating Job client method
// the malformed replies of the protocol. Each must leave the operation UNKNOWN
// and a second call must submit nothing.
func TestMalformedReplyTableForJobMethods(t *testing.T) {
	t.Parallel()
	type method struct {
		name     string
		identity [2]string
		call     func(e *Executor, f protocolFixture, request JobRequest) error
		wantKind string
	}
	methods := []method{
		{name: "create_job", identity: [2]string{"NAME", "uid-1"}, wantKind: store.ExecutionOperationCreate,
			call: func(e *Executor, _ protocolFixture, request JobRequest) error {
				_, err := e.CreateJob(context.Background(), request)
				return err
			}},
		{name: "cancel", identity: [2]string{"job", "original-uid"}, wantKind: store.ExecutionOperationCancel,
			call: func(e *Executor, _ protocolFixture, _ JobRequest) error {
				return e.Cancel(context.Background(), "job")
			}},
		{name: "send_message", identity: [2]string{"job", "original-uid"}, wantKind: store.ExecutionOperationMessage,
			call: func(e *Executor, f protocolFixture, _ JobRequest) error {
				return e.SendMessageForAttempt(context.Background(), f.attempt, "continue")
			}},
	}
	for _, m := range methods {
		for name := range k8sMalformedReplies("x", "y") {
			t.Run(m.name+"/"+name, func(t *testing.T) {
				f := newProtocolFixture(t)
				request := f.createFixture(t)
				identity := m.identity
				if identity[0] == "NAME" {
					identity[0] = jobName(request.TaskID, request.AttemptID)
				}
				body := k8sMalformedReplies(identity[0], identity[1])[name]
				mutations := 0
				runtime := productionRuntime(func(r *http.Request) (*http.Response, error) {
					switch {
					case m.name == "create_job" && r.Method == http.MethodPost,
						m.name == "cancel" && r.Method == http.MethodDelete,
						m.name == "send_message" && r.Method == http.MethodPost:
						mutations++
						return ambiguousReply(200, body), nil
					case m.name == "create_job" && r.Method == http.MethodGet:
						return notFoundFor(r), nil
					case strings.Contains(r.URL.Path, "/pods"):
						return ambiguousReply(200, podListBody(f)), nil
					}
					return ambiguousReply(200, f.jobBody(nil)), nil
				})
				e := New(runtime, f.db)
				err := m.call(e, f, request)
				if err == nil {
					t.Fatalf("%s accepted a %s reply", m.name, name)
				}
				if m.name != "send_message" && !errors.Is(err, ErrUnknown) {
					t.Fatalf("%s with a %s reply = %v, want ErrUnknown", m.name, name, err)
				}
				attempt := f.attempt
				if m.name == "create_job" {
					attempt = request.AttemptID
				}
				handle, readErr := f.db.GetExecutionHandle(context.Background(), attempt)
				if readErr != nil || !handle.Unresolved() || handle.OperationKind != m.wantKind {
					t.Fatalf("handle after a %s reply = %+v (%v), want an unresolved %s", name, handle, readErr, m.wantKind)
				}
				_ = m.call(e, f, request)
				if mutations != 1 {
					t.Fatalf("mutating requests = %d, want exactly one and nothing further", mutations)
				}
			})
		}
	}
}

func TestMalformedReplyTableForNodeLifecycle(t *testing.T) {
	t.Parallel()
	const node = "codex-node"
	nodeReplies := k8sMalformedReplies(node, "node-uid")
	nodeReplies["not_cordoned"] = `{"kind":"Node","apiVersion":"v1","metadata":{"name":"` + node + `"},"spec":{"unschedulable":false}}`
	podList := `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"work-a","namespace":"default","uid":"uid-a"},"spec":{"nodeName":"codex-node"},"status":{"phase":"Running"}},{"metadata":{"name":"work-b","namespace":"default","uid":"uid-b"},"spec":{"nodeName":"codex-node"},"status":{"phase":"Running"}}]}`
	type method struct {
		name  string
		build func(body string, mutations *atomic.Int32) *KubernetesRuntime
		call  func(r *KubernetesRuntime) error
	}
	methods := []method{
		{"cordon", func(body string, mutations *atomic.Int32) *KubernetesRuntime {
			return ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
				mutations.Add(1)
				return ambiguousReply(200, body), nil
			})
		}, func(r *KubernetesRuntime) error { return r.Cordon(context.Background(), node) }},
		{"remove_node", func(body string, mutations *atomic.Int32) *KubernetesRuntime {
			return ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
				mutations.Add(1)
				return ambiguousReply(200, body), nil
			})
		}, func(r *KubernetesRuntime) error { return r.RemoveNode(context.Background(), node) }},
		{"drain_pod_delete", func(body string, mutations *atomic.Int32) *KubernetesRuntime {
			return ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.Method == http.MethodPatch:
					return ambiguousReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"`+node+`"},"spec":{"unschedulable":true}}`), nil
				case r.Method == http.MethodDelete:
					mutations.Add(1)
					return ambiguousReply(200, body), nil
				}
				return ambiguousReply(200, podList), nil
			})
		}, func(r *KubernetesRuntime) error { return r.Drain(context.Background(), node) }},
		{"cleanup_job_delete", func(body string, mutations *atomic.Int32) *KubernetesRuntime {
			return ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodDelete {
					mutations.Add(1)
					return ambiguousReply(200, body), nil
				}
				if strings.Contains(r.URL.Path, "/pods") {
					return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[]}`), nil
				}
				return ambiguousReply(200, `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"`+jobName("task", "attempt")+`","uid":"node-uid","labels":{"task_id":"task","attempt_id":"attempt","executor":"k3s"}}}`), nil
			})
		}, func(r *KubernetesRuntime) error { return r.CleanupExecution(context.Background(), "task", "attempt") }},
	}
	for _, m := range methods {
		for name, body := range nodeReplies {
			if name == "not_cordoned" && m.name != "cordon" {
				continue
			}
			t.Run(m.name+"/"+name, func(t *testing.T) {
				var mutations atomic.Int32
				runtime := m.build(body, &mutations)
				runtime.config.DrainPollInterval = time.Millisecond
				runtime.config.DrainTimeout = 200 * time.Millisecond
				err := m.call(runtime)
				if !errors.Is(err, ErrUnknown) {
					t.Fatalf("%s with a %s reply = %v, want ErrUnknown", m.name, name, err)
				}
				if got := mutations.Load(); got != 1 {
					t.Fatalf("mutating requests = %d, want exactly the one submission before the unproven reply stopped the operation", got)
				}
			})
		}
	}
}
