package k3s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workercontrol"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

type reviewResolver struct{}

func (reviewResolver) Resolve(_ context.Context, repo, _ string) (repositorysource.Pin, error) {
	return repositorysource.Pin{Repository: repo, RepositoryIdentity: "sha256:" + strings.Repeat("a", 64), CanonicalRef: "refs/heads/main", CommitSHA: strings.Repeat("b", 40), ObjectFormat: "sha1"}, nil
}
func (reviewResolver) ValidatePin(repositorysource.Pin) error { return nil }

type reviewControl struct {
	protocolFixture
	control         *WorkerCoordinator
	executor        *Executor
	runtime         *KubernetesRuntime
	job             map[string]any
	podName, podUID string
	calls           []string
	// inject, when set, may answer a request before the fixture does.
	inject func(*http.Request) (*http.Response, bool)
}

func newReviewControl(t *testing.T) *reviewControl {
	t.Helper()
	base := newProtocolFixture(t)
	req := base.createFixture(t)
	f := &reviewControl{protocolFixture: protocolFixture{db: base.db, path: base.path, task: req.TaskID, attempt: req.AttemptID}, podName: "pod-original", podUID: "pod-uid"}
	cfg := controlTemplateConfig("https://example.invalid")
	cfg.HTTPClient = &http.Client{Transport: roundTripFunc(f.roundTrip)}
	f.runtime = NewProductionKubernetesRuntime(cfg)
	signer, err := workercontrol.NewSigner("key-one", bytes.Repeat([]byte{17}, 32))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err = os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	objects, err := controllercustody.New(root, "/usr/bin/git", uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	f.control, err = NewWorkerCoordinator(f.runtime, f.db, reviewResolver{}, objects, signer, "key-one")
	if err != nil {
		t.Fatal(err)
	}
	req.Repository = "example.invalid/repo"
	req.BaseRef = "main"
	req.Prompt = "initial"
	req.ValidationCommand = []string{"true"}
	req.WorkspacePath = "/workspace/" + req.AttemptID
	req, err = f.control.PrepareJob(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	f.executor, err = NewControlled(f.runtime, f.db, f.control)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.executor.CreateJob(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	return f
}
func (f *reviewControl) roundTrip(r *http.Request) (*http.Response, error) {
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	if f.inject != nil {
		if response, ok := f.inject(r); ok {
			return response, nil
		}
	}
	reply := func(v any) (*http.Response, error) {
		raw, _ := json.Marshal(v)
		return ambiguousReply(200, string(raw)), nil
	}
	if strings.Contains(r.URL.Path, "/proxy/v1/") {
		in, err := f.control.database.GetExecutionInput(r.Context(), f.task, f.attempt)
		if err != nil {
			return nil, err
		}
		if strings.HasSuffix(r.URL.Path, "/healthz") {
			b := in.Binding
			b.PodUID = f.podUID
			return reply(wp.Health{Version: 1, Binding: b, Status: "ok"})
		}
		if strings.HasSuffix(r.URL.Path, "/start") || strings.HasSuffix(r.URL.Path, "/messages") {
			var req wp.TurnRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil {
				return nil, ErrUnknown
			}
			zero := 0
			return reply(wp.TurnReceipt{Version: 1, Binding: req.Binding, OperationID: req.OperationID, Revision: req.Revision, State: wp.Succeeded, ThreadID: "thread-one", CommitSHA: strings.Repeat("d", 40), ValidationExitCode: &zero})
		}
		return ambiguousReply(503, `{}`), nil
	}
	if strings.Contains(r.URL.Path, "/jobs") {
		if r.Method == http.MethodPost {
			if json.NewDecoder(r.Body).Decode(&f.job) != nil {
				return nil, ErrUnknown
			}
			f.job["metadata"].(map[string]any)["uid"] = "job-uid"
		}
		if f.job == nil {
			return notFoundFor(r), nil
		}
		if r.Method == http.MethodDelete {
			return reply(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success", "details": map[string]any{"name": f.job["metadata"].(map[string]any)["name"], "uid": "job-uid"}})
		}
		return reply(f.job)
	}
	if strings.Contains(r.URL.Path, "/pods") {
		meta := f.job["metadata"].(map[string]any)
		pod := map[string]any{"metadata": map[string]any{"name": f.podName, "uid": f.podUID, "labels": meta["labels"], "ownerReferences": []any{map[string]any{"kind": "Job", "name": meta["name"], "uid": "job-uid"}}}}
		if r.URL.RawQuery != "" {
			return reply(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": []any{pod}})
		}
		// Restack adaptation (CTL-PR11/PR13 review fixes): a direct Pod GET
		// and a Pod list carry their core/v1 TypeMeta, as the API sends them.
		pod["kind"], pod["apiVersion"] = "Pod", "v1"
		return reply(pod)
	}
	return notFoundFor(r), nil
}
func (f *reviewControl) reopenControl(t *testing.T) {
	t.Helper()
	f.protocolFixture.reopen(t)
	c := *f.control
	c.database = f.db
	f.control = &c
	var err error
	f.executor, err = NewControlled(f.runtime, f.db, f.control)
	if err != nil {
		t.Fatal(err)
	}
}
func TestPinnedPodBeforeInitialTurnSurvivesColdRestart(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"original", "uid", "name"} {
		t.Run(change, func(t *testing.T) {
			f := newReviewControl(t)
			ctx := context.Background()
			h := f.handle(t)
			if _, err := f.db.PinExecutionTarget(ctx, f.task, f.attempt, h.ExternalID, "job-uid", "pod-original", "pod-uid"); err != nil {
				t.Fatal(err)
			}
			f.reopenControl(t)
			if change == "uid" {
				f.podUID = "replacement-uid"
			}
			if change == "name" {
				f.podName = "replacement-name"
			}
			_, err := f.executor.Observe(ctx, f.attempt)
			in, readErr := f.db.GetExecutionInput(ctx, f.task, f.attempt)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if change != "original" {
				if err == nil || in.Revision != 0 || in.PodName != "pod-original" || in.Binding.PodUID != "pod-uid" {
					t.Error("replacement changed durable execution")
				}
				for _, call := range f.calls {
					if strings.Contains(call, "/proxy/") {
						t.Error("replacement received signed request")
					}
				}
				jobRead := "GET /apis/batch/v1/namespaces/test/jobs/" + h.ExternalID
				// The first Job read is the platform-terminal proof; this Job did not fail.
				want := []string{jobRead, jobRead, "GET /api/v1/namespaces/test/pods/pod-original"}
				if !reflect.DeepEqual(f.calls, want) {
					t.Errorf("calls=%v want=%v", f.calls, want)
				}
			} else if err != nil || in.Revision != 1 {
				t.Fatalf("original control: %v revision=%d", err, in.Revision)
			}
			if change == "original" {
				jobRead := "GET /apis/batch/v1/namespaces/test/jobs/" + h.ExternalID
				podRead := "GET /api/v1/namespaces/test/pods/pod-original"
				// The health read verifies the target; the admitted start repeats
				// no read-only preparation (audit finding 3).
				// The first Job read is the platform-terminal proof; this Job did not fail.
				want := []string{jobRead, jobRead, podRead, jobRead, podRead, "GET /api/v1/namespaces/test/pods/pod-original:8080/proxy/v1/healthz", "POST /api/v1/namespaces/test/pods/pod-original:8080/proxy/v1/start"}
				if !reflect.DeepEqual(f.calls, want) {
					t.Errorf("calls=%v want=%v", f.calls, want)
				}
			}
		})
	}
}

type reviewCancelHandles struct {
	*store.Store
	beforeAdmission func()
}

func (h *reviewCancelHandles) BeginExecutionOperation(ctx context.Context, id, kind, state string) (string, error) {
	if kind == store.ExecutionOperationCancel && h.beforeAdmission != nil {
		fn := h.beforeAdmission
		h.beforeAdmission = nil
		fn()
	}
	return h.Store.BeginExecutionOperation(ctx, id, kind, state)
}
func TestCancelRechecksCustodyAfterConcurrentInitialReceipt(t *testing.T) {
	t.Parallel()
	for _, start := range []bool{false, true} {
		t.Run(map[bool]string{false: "idle-control", true: "concurrent-start"}[start], func(t *testing.T) {
			f := newReviewControl(t)
			ctx := context.Background()
			f.job["status"] = map[string]int{"active": 1}
			if _, err := f.executor.Reconcile(ctx, f.attempt); err != nil {
				t.Fatal(err)
			}
			h := f.handle(t)
			f.calls = nil
			_, _, err := f.db.ClaimCapacity(ctx, store.CapacityClaimRequest{TaskID: f.task, AttemptID: f.attempt, Generation: "sha256:" + strings.Repeat("a", 64), Priority: 1})
			if err != nil {
				t.Fatal(err)
			}
			independent, err := store.Open(f.path)
			if err != nil {
				t.Fatal(err)
			}
			defer independent.Close()
			c := *f.control
			c.database = independent
			other, err := NewControlled(f.runtime, independent, &c)
			if err != nil {
				t.Fatal(err)
			}
			wrapper := &reviewCancelHandles{Store: f.db}
			if start {
				wrapper.beforeAdmission = func() {
					done := make(chan error, 1)
					go func() { _, err := other.Observe(ctx, f.attempt); done <- err }()
					if err := <-done; err != nil {
						t.Fatal(err)
					}
					f.calls = nil
				}
			}
			f.executor.handles = wrapper
			err = f.executor.Cancel(ctx, h.ExternalID)
			after := f.handle(t)
			if start {
				if err == nil {
					t.Error("started worker cancelled without custody")
				}
				if len(f.calls) != 0 {
					t.Errorf("unsafe cancel calls=%v", f.calls)
				}
				if after.Unresolved() {
					t.Error("definitive refusal stranded admission")
				}
				if _, err := f.db.GetCapacityClaim(ctx, f.task, f.attempt); err != nil {
					t.Fatal("claim lost")
				}
				if _, err := other.Observe(ctx, f.attempt); err != nil {
					t.Fatal("refusal stranded observation", err)
				}
			} else {
				if err != nil || after.Unresolved() {
					t.Fatal("idle control refused", err)
				}
				want := []string{"GET /apis/batch/v1/namespaces/test/jobs/" + h.ExternalID, "GET /api/v1/namespaces/test/pods", "DELETE /apis/batch/v1/namespaces/test/jobs/" + h.ExternalID}
				if !reflect.DeepEqual(f.calls, want) {
					t.Errorf("idle calls=%v want=%v", f.calls, want)
				}
			}
		})
	}
}
func TestControlledExternalIDCollisionRefusesMessageAndCollection(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"message", "collect"} {
		for _, collision := range []bool{false, true} {
			t.Run(operation+map[bool]string{false: "/unique", true: "/collision"}[collision], func(t *testing.T) {
				f := newReviewControl(t)
				ctx := context.Background()
				if _, err := f.executor.Observe(ctx, f.attempt); err != nil {
					t.Fatal(err)
				}
				h := f.handle(t)
				if collision {
					task, _, err := f.db.CreateTask(ctx, domain.NewTask("collision", "example.invalid/repo", "main", "collision", "collision"))
					if err != nil {
						t.Fatal(err)
					}
					_, attempt, err := f.db.StartAttempt(ctx, task.ID, "worker")
					if err != nil {
						t.Fatal(err)
					}
					if _, _, err := f.db.RecordExecutionHandle(ctx, task.ID, attempt.ID, "another-executor", h.ExternalID, "RUNNING"); err != nil {
						t.Fatal(err)
					}
				}
				f.calls = nil
				var err error
				if operation == "message" {
					err = f.executor.SendMessage(ctx, h.ExternalID, "followup")
				} else {
					_, err = f.executor.CollectResult(ctx, h.ExternalID)
				}
				in, e := f.db.GetExecutionInput(ctx, f.task, f.attempt)
				if e != nil {
					t.Fatal(e)
				}
				if collision {
					if !errors.Is(err, store.ErrExecutionHandleConflict) || len(f.calls) != 0 || in.Revision != 1 || in.SealID != "" {
						t.Errorf("ambiguous target admitted: err=%v calls=%v revision=%d seal=%t", err, f.calls, in.Revision, in.SealID != "")
					}
				} else {
					if operation == "message" && (err != nil || in.Revision != 2) {
						t.Fatal("unique message refused", err)
					}
					if operation == "collect" && (len(f.calls) == 0 || in.SealID == "") {
						t.Fatal("unique collection did not admit seal", err)
					}
				}
			})
		}
	}
}

func TestCancelReadFailureDoesNotStrandAdmission(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"job-transport", "pod-transport", "pod-list-null"} {
		t.Run(failure, func(t *testing.T) {
			f := newReviewControl(t)
			h := f.handle(t)
			ctx := context.Background()
			f.runtime.config.HTTPClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if (failure == "job-transport" && strings.Contains(r.URL.Path, "/jobs/")) || (failure != "job-transport" && strings.HasSuffix(r.URL.Path, "/pods")) {
					f.calls = append(f.calls, r.Method+" "+r.URL.Path)
					if failure == "pod-list-null" {
						return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":null}`), nil
					}
					return nil, errors.New("synthetic read failure")
				}
				return f.roundTrip(r)
			})
			err := f.executor.Cancel(ctx, h.ExternalID)
			if !errors.Is(err, ErrRejected) || f.handle(t).Unresolved() {
				t.Errorf("read-only failure stranded cancel: %v", err)
			}
			for _, call := range f.calls {
				if strings.HasPrefix(call, "DELETE ") {
					t.Error("read failure submitted DELETE")
				}
			}
		})
	}
}

type reviewCollisionHandles struct {
	*store.Store
	afterLookup func()
}

func (h *reviewCollisionHandles) GetExecutionHandleByExternalID(ctx context.Context, id string) (store.ExecutionHandle, error) {
	selected, err := h.Store.GetExecutionHandleByExternalID(ctx, id)
	if err == nil && h.afterLookup != nil {
		fn := h.afterLookup
		h.afterLookup = nil
		fn()
	}
	return selected, err
}
func TestControlledAdmissionRechecksConcurrentExternalIDCollision(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"message", "seal"} {
		t.Run(operation, func(t *testing.T) {
			f := newReviewControl(t)
			ctx := context.Background()
			if _, err := f.executor.Observe(ctx, f.attempt); err != nil {
				t.Fatal(err)
			}
			selected := f.handle(t)
			other, err := store.Open(f.path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			task, _, err := other.CreateTask(ctx, domain.NewTask("concurrent-collision", "example.invalid/repo", "main", "collision", "concurrent-collision"))
			if err != nil {
				t.Fatal(err)
			}
			_, attempt, err := other.StartAttempt(ctx, task.ID, "worker")
			if err != nil {
				t.Fatal(err)
			}
			f.executor.handles = &reviewCollisionHandles{Store: f.db, afterLookup: func() {
				if _, _, err := other.RecordExecutionHandle(ctx, task.ID, attempt.ID, "another-executor", selected.ExternalID, "RUNNING"); err != nil {
					t.Fatal(err)
				}
			}}
			f.calls = nil
			if operation == "message" {
				err = f.executor.SendMessage(ctx, selected.ExternalID, "followup")
			} else {
				_, err = f.executor.CollectResult(ctx, selected.ExternalID)
			}
			in, e := f.db.GetExecutionInput(ctx, f.task, f.attempt)
			if e != nil {
				t.Fatal(e)
			}
			// Read-only target verification precedes the admission (audit
			// finding 3); the admission refuses the collision and nothing is sent.
			reads := []string{"GET /apis/batch/v1/namespaces/test/jobs/" + selected.ExternalID, "GET /api/v1/namespaces/test/pods/pod-original"}
			if err == nil || !reflect.DeepEqual(f.calls, reads) || in.Revision != 1 || in.SealID != "" || f.handle(t).Unresolved() {
				t.Errorf("concurrent collision admitted: %v calls=%v revision=%d seal=%t", err, f.calls, in.Revision, in.SealID != "")
			}
		})
	}
}

func TestCancelChecksPinnedPodEvenWhenSelectorHidesReplacement(t *testing.T) {
	t.Parallel()
	for _, replacement := range []bool{false, true} {
		t.Run(map[bool]string{false: "original", true: "hidden-replacement"}[replacement], func(t *testing.T) {
			f := newReviewControl(t)
			ctx := context.Background()
			h := f.handle(t)
			if _, err := f.db.PinExecutionTarget(ctx, f.task, f.attempt, h.ExternalID, "job-uid", "pod-original", "pod-uid"); err != nil {
				t.Fatal(err)
			}
			if replacement {
				f.podUID = "replacement-pod"
				f.runtime.config.HTTPClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if strings.HasSuffix(r.URL.Path, "/pods") {
						f.calls = append(f.calls, r.Method+" "+r.URL.Path)
						return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[]}`), nil
					}
					return f.roundTrip(r)
				})
			}
			err := f.executor.Cancel(ctx, h.ExternalID)
			want := []string{"GET /apis/batch/v1/namespaces/test/jobs/" + h.ExternalID, "GET /api/v1/namespaces/test/pods/pod-original"}
			if replacement {
				if !errors.Is(err, ErrRejected) || f.handle(t).Unresolved() {
					t.Error("replacement cancellation not refused cleanly", err)
				}
			} else {
				if err != nil {
					t.Fatal("original control refused", err)
				}
				want = append(want, "GET /api/v1/namespaces/test/pods", "DELETE /apis/batch/v1/namespaces/test/jobs/"+h.ExternalID)
			}
			if !reflect.DeepEqual(f.calls, want) {
				t.Errorf("calls=%v want=%v", f.calls, want)
			}
		})
	}
}

func TestControlledDrainRefusesUnexpectedOrdinaryPod(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"", "Running", "Succeeded", "Failed"} {
		present := phase != ""
		name := phase
		if !present {
			name = "empty-control"
		}
		t.Run(name, func(t *testing.T) {
			var calls []string
			deleted := false
			cfg := controlTemplateConfig("https://example.invalid")
			cfg.HTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls = append(calls, r.Method+" "+r.URL.Path)
				if r.Method == http.MethodPatch {
					return ambiguousReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"worker-test"},"spec":{"unschedulable":true}}`), nil
				}
				if r.Method == http.MethodDelete {
					deleted = true
					return ambiguousReply(200, `{"kind":"Pod","apiVersion":"v1","metadata":{"namespace":"test","name":"replacement","uid":"replacement-uid"}}`), nil
				}
				if present && !deleted {
					return ambiguousReply(200, strings.Replace(`{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"namespace":"test","name":"replacement","uid":"replacement-uid"},"spec":{"nodeName":"worker-test"},"status":{"phase":"Running"}}]}`, "Running", phase, 1)), nil
				}
				return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[]}`), nil
			})}
			err := NewProductionKubernetesRuntime(cfg).Drain(context.Background(), "worker-test")
			if present {
				if !errors.Is(err, ErrWorkerControl) {
					t.Error("unexpected pod authorized drain", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			want := []string{"PATCH /api/v1/nodes/worker-test", "GET /api/v1/pods"}
			if !reflect.DeepEqual(calls, want) || deleted {
				t.Errorf("calls=%v want=%v", calls, want)
			}
		})
	}
}
