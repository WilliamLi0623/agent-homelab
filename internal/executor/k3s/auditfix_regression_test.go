package k3s

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// notFoundStatus is the body the Kubernetes API sends with a 404 for a named
// resource: a v1 Status naming the resource (plural), its group and the name.
func notFoundStatus(resource, group, name string) string {
	details := map[string]any{"name": name, "kind": resource}
	if group != "" {
		details["group"] = group
	}
	return mustJSONValue(map[string]any{"kind": "Status", "apiVersion": "v1", "metadata": map[string]any{}, "status": "Failure", "message": "not found", "reason": "NotFound", "details": details, "code": 404})
}

// notFoundFor answers r with the 404 Status for the object its path names.
func notFoundFor(r *http.Request) *http.Response {
	return ambiguousReply(404, notFoundBodyFor(r.URL.Path))
}

func notFoundBodyFor(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 2 {
		return `{}`
	}
	group := ""
	if strings.HasPrefix(path, "/apis/batch/") {
		group = "batch"
	}
	return notFoundStatus(parts[len(parts)-2], group, parts[len(parts)-1])
}

func writeNotFound(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, notFoundBodyFor(r.URL.Path))
}

// ---- Finding 1 / 7: drain exemption and node assignment need proof -------

func drainPodItem(nodeName, metadataExtra string) string {
	spec := ``
	if nodeName != "-" {
		spec = `,"spec":{"nodeName":"` + nodeName + `"}`
	}
	return `{"metadata":{"namespace":"default","name":"work","uid":"work-uid"` + metadataExtra + `}` + spec + `,"status":{"phase":"Running"}}`
}

const (
	dsControllerRef  = `{"apiVersion":"apps/v1","kind":"DaemonSet","name":"agent","uid":"ds-uid","controller":true}`
	jobControllerRef = `{"apiVersion":"batch/v1","kind":"Job","name":"work","uid":"job-uid","controller":true}`
)

func owners(refs ...string) string { return `,"ownerReferences":[` + strings.Join(refs, ",") + `]` }

func TestAuditDrainExemptionRequiresAttributableProof(t *testing.T) {
	t.Parallel()
	patchList := []string{"PATCH /api/v1/nodes/node", "GET /api/v1/pods"}
	for _, tc := range []struct {
		name       string
		controlled bool
		item       string
		wantErr    error
		want       []string
	}{
		// Auditor's scenario: Job controller plus a non-controller DaemonSet reference.
		{"controlled/job-controller-plus-daemonset-reference", true, drainPodItem("node", owners(jobControllerRef, `{"apiVersion":"apps/v1","kind":"DaemonSet","name":"agent","uid":"ds-uid"}`)), ErrWorkerControl, patchList},
		{"controlled/daemonset-not-controller", true, drainPodItem("node", owners(`{"apiVersion":"apps/v1","kind":"DaemonSet","name":"agent","uid":"ds-uid","controller":false}`)), ErrWorkerControl, patchList},
		{"controlled/daemonset-foreign-group", true, drainPodItem("node", owners(`{"apiVersion":"extensions/v1beta1","kind":"DaemonSet","name":"agent","uid":"ds-uid","controller":true}`)), ErrWorkerControl, patchList},
		{"controlled/daemonset-version-omitted", true, drainPodItem("node", owners(`{"kind":"DaemonSet","name":"agent","uid":"ds-uid","controller":true}`)), ErrWorkerControl, patchList},
		{"controlled/daemonset-without-uid", true, drainPodItem("node", owners(`{"apiVersion":"apps/v1","kind":"DaemonSet","name":"agent","controller":true}`)), ErrWorkerControl, patchList},
		{"controlled/two-controllers", true, drainPodItem("node", owners(dsControllerRef, jobControllerRef)), ErrUnknown, patchList},
		{"controlled/mirror-annotation-with-job-controller", true, drainPodItem("node", mirrorPod+owners(jobControllerRef)), ErrWorkerControl, patchList},
		{"controlled/mirror-owned-by-another-node", true, drainPodItem("node", mirrorPod+owners(`{"apiVersion":"v1","kind":"Node","name":"other","uid":"node-uid","controller":true}`)), ErrWorkerControl, patchList},
		{"controlled/daemonset-on-another-node", true, drainPodItem("other", owners(dsControllerRef)), ErrUnknown, patchList},
		{"controlled/daemonset-node-omitted", true, drainPodItem("-", owners(dsControllerRef)), ErrUnknown, patchList},
		// Finding 7: the legacy runtime must not delete a Pod assigned elsewhere.
		{"legacy/ordinary-on-another-node", false, drainPodItem("other", ""), ErrUnknown, patchList},
		{"legacy/ordinary-node-omitted", false, drainPodItem("-", ""), ErrUnknown, patchList},
		{"legacy/job-controller-plus-daemonset-reference", false, drainPodItem("node", owners(jobControllerRef, `{"apiVersion":"apps/v1","kind":"DaemonSet","name":"agent","uid":"ds-uid"}`)), nil, append(append([]string{}, patchList...), "DELETE /api/v1/namespaces/default/pods/work", "GET /api/v1/pods")},
		// Positive controls.
		{"controlled/daemonset-controller", true, drainPodItem("node", owners(dsControllerRef)), nil, patchList},
		{"controlled/mirror-owned-by-this-node", true, drainPodItem("node", mirrorPod+owners(`{"apiVersion":"v1","kind":"Node","name":"node","uid":"node-uid","controller":true}`)), nil, patchList},
		{"controlled/mirror-without-owner", true, drainPodItem("node", mirrorPod), nil, patchList},
		{"legacy/ordinary-on-this-node", false, drainPodItem("node", ""), nil, append(append([]string{}, patchList...), "DELETE /api/v1/namespaces/default/pods/work", "GET /api/v1/pods")},
		{"legacy/daemonset-controller", false, drainPodItem("node", owners(dsControllerRef)), nil, patchList},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime, calls := drainItemRuntime(t, tc.controlled, tc.item)
			err := runtime.Drain(context.Background(), "node")
			if tc.wantErr == nil && err != nil || tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("Drain() = %v, want %v", err, tc.wantErr)
			}
			if !reflect.DeepEqual(*calls, tc.want) {
				t.Errorf("calls=%v want=%v", *calls, tc.want)
			}
		})
	}
}

// ---- Finding 2: mutation receipts must carry the requested API version ----

func TestAuditMutationReceiptsRequireAPIVersion(t *testing.T) {
	t.Parallel()
	type receiptCase struct {
		name  string
		reply string
		ok    bool
	}
	run := func(t *testing.T, cases []receiptCase, mutation string, call func(*KubernetesRuntime) error, get func(*http.Request) *http.Response) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var mutations int
				runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodGet {
						return get(r), nil
					}
					if r.Method != mutation {
						t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					}
					mutations++
					return ambiguousReply(200, tc.reply), nil
				})
				runtime.config.DrainPollInterval = time.Millisecond
				runtime.config.DrainTimeout = time.Second
				err := call(runtime)
				if tc.ok && err != nil || !tc.ok && !errors.Is(err, ErrUnknown) {
					t.Fatalf("err=%v ok=%v", err, tc.ok)
				}
				if mutations != 1 {
					t.Fatalf("mutation submissions = %d, want exactly 1", mutations)
				}
			})
		}
	}
	noGet := func(r *http.Request) *http.Response {
		t.Errorf("unexpected GET %s", r.URL.Path)
		return ambiguousReply(500, `{}`)
	}
	t.Run("cordon", func(t *testing.T) {
		run(t, []receiptCase{
			{"foreign-version", `{"kind":"Node","apiVersion":"apps/v1","metadata":{"name":"node"},"spec":{"unschedulable":true}}`, false},
			{"version-omitted", `{"kind":"Node","metadata":{"name":"node"},"spec":{"unschedulable":true}}`, false},
			{"v1-control", `{"kind":"Node","apiVersion":"v1","metadata":{"name":"node"},"spec":{"unschedulable":true}}`, true},
		}, http.MethodPatch, func(r *KubernetesRuntime) error { return r.Cordon(context.Background(), "node") }, noGet)
	})
	t.Run("job-delete", func(t *testing.T) {
		job := func(*http.Request) *http.Response { return ambiguousReply(200, ambiguousJobBody) }
		run(t, []receiptCase{
			{"job-object-core-version", `{"kind":"Job","apiVersion":"v1","metadata":{"name":"job","uid":"uid"}}`, false},
			{"job-object-version-omitted", `{"kind":"Job","metadata":{"name":"job","uid":"uid"}}`, false},
			{"status-foreign-version", `{"kind":"Status","apiVersion":"batch/v1","status":"Success","details":{"name":"job","uid":"uid"}}`, false},
			{"status-version-omitted", `{"kind":"Status","status":"Success","details":{"name":"job","uid":"uid"}}`, false},
			{"job-object-control", `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"job","uid":"uid"}}`, true},
			{"status-control", `{"kind":"Status","apiVersion":"v1","status":"Success","details":{"name":"job","uid":"uid"}}`, true},
		}, http.MethodDelete, func(r *KubernetesRuntime) error { return r.Cancel(context.Background(), "job", "task", "attempt") }, job)
	})
	t.Run("node-delete", func(t *testing.T) {
		run(t, []receiptCase{
			{"foreign-version", `{"kind":"Node","apiVersion":"v2","metadata":{"name":"node"}}`, false},
			{"version-omitted", `{"kind":"Node","metadata":{"name":"node"}}`, false},
			{"v1-control", `{"kind":"Node","apiVersion":"v1","metadata":{"name":"node"}}`, true},
		}, http.MethodDelete, func(r *KubernetesRuntime) error { return r.RemoveNode(context.Background(), "node") }, noGet)
	})
	t.Run("pod-delete", func(t *testing.T) {
		for _, tc := range []receiptCase{
			{"foreign-version", `{"kind":"Pod","apiVersion":"apps/v1","metadata":{"namespace":"default","name":"work","uid":"work-uid"}}`, false},
			{"version-omitted", `{"kind":"Pod","metadata":{"namespace":"default","name":"work","uid":"work-uid"}}`, false},
			{"v1-control", `{"kind":"Pod","apiVersion":"v1","metadata":{"namespace":"default","name":"work","uid":"work-uid"}}`, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var deletes, lists int
				runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
					switch r.Method {
					case http.MethodPatch:
						return ambiguousReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"node"},"spec":{"unschedulable":true}}`), nil
					case http.MethodDelete:
						deletes++
						return ambiguousReply(200, tc.reply), nil
					}
					lists++
					if lists == 1 {
						return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[`+drainPodItem("node", "")+`]}`), nil
					}
					return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[]}`), nil
				})
				runtime.config.DrainPollInterval = time.Millisecond
				runtime.config.DrainTimeout = time.Second
				err := runtime.Drain(context.Background(), "node")
				if tc.ok && err != nil || !tc.ok && !errors.Is(err, ErrUnknown) {
					t.Fatalf("err=%v ok=%v", err, tc.ok)
				}
				if deletes != 1 {
					t.Fatalf("DELETE submissions = %d, want 1", deletes)
				}
			})
		}
	})
}

// ---- Deferred N3: a 404 is absence only with a matching NotFound Status ----

func TestAuditNotFoundRequiresKubernetesStatusForTheResource(t *testing.T) {
	t.Parallel()
	bodies := map[string]string{
		"empty":              ``,
		"empty-object":       `{}`,
		"plain-text":         `node not found`,
		"another-name":       notFoundStatus("jobs", "batch", "other"),
		"another-resource":   notFoundStatus("pods", "", "job"),
		"group-omitted":      notFoundStatus("jobs", "", "job"),
		"reason-not-found":   strings.Replace(notFoundStatus("jobs", "batch", "job"), `"NotFound"`, `"Gone"`, 1),
		"status-success":     strings.Replace(notFoundStatus("jobs", "batch", "job"), `"Failure"`, `"Success"`, 1),
		"code-mismatch":      strings.Replace(notFoundStatus("jobs", "batch", "job"), `"code":404`, `"code":200`, 1),
		"status-version-v2":  strings.Replace(notFoundStatus("jobs", "batch", "job"), `"apiVersion":"v1"`, `"apiVersion":"v2"`, 1),
		"duplicate-name-key": strings.Replace(notFoundStatus("jobs", "batch", "job"), `"name":"job"`, `"name":"job","name":"other"`, 1),
	}
	for name, body := range bodies {
		t.Run("cancel/"+name, func(t *testing.T) {
			var deletes int
			runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodDelete {
					deletes++
				}
				return ambiguousReply(404, body), nil
			})
			if err := runtime.Cancel(context.Background(), "job", "task", "attempt"); err == nil {
				t.Fatal("an unattributed 404 was accepted as Job absence")
			}
			if deletes != 0 {
				t.Fatalf("DELETE submissions = %d", deletes)
			}
		})
		t.Run("create/"+name, func(t *testing.T) {
			var posts int
			runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost {
					posts++
					return ambiguousReply(500, `{}`), nil
				}
				return ambiguousReply(404, strings.ReplaceAll(body, `"job"`, `"`+jobName("task", "attempt")+`"`)), nil
			})
			if _, err := runtime.CreateJob(context.Background(), JobRequest{TaskID: "task", AttemptID: "attempt", Prompt: "p"}); err == nil {
				t.Fatal("CreateJob succeeded")
			}
			if posts != 0 {
				t.Fatalf("an unattributed 404 authorized %d CREATE submissions", posts)
			}
		})
	}
	t.Run("node", func(t *testing.T) {
		for _, op := range []string{"cordon", "remove", "verify"} {
			t.Run(op+"/unattributed", func(t *testing.T) {
				runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) { return ambiguousReply(404, `{}`), nil })
				runtime.config.DrainPollInterval = time.Millisecond
				runtime.config.DrainTimeout = 20 * time.Millisecond
				if err := nodeOperation(runtime, op); err == nil {
					t.Fatal("an unattributed 404 proved Node absence")
				}
			})
			t.Run(op+"/control", func(t *testing.T) {
				runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) { return notFoundFor(r), nil })
				runtime.config.DrainPollInterval = time.Millisecond
				runtime.config.DrainTimeout = time.Second
				if err := nodeOperation(runtime, op); err != nil {
					t.Fatalf("NotFound Status for the Node: %v", err)
				}
			})
		}
	})
	t.Run("cancel/control", func(t *testing.T) {
		var deletes int
		runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodDelete {
				deletes++
			}
			return notFoundFor(r), nil
		})
		if err := runtime.Cancel(context.Background(), "job", "task", "attempt"); err != nil || deletes != 0 {
			t.Fatalf("NotFound Status for the Job: %v deletes=%d", err, deletes)
		}
	})
}

func nodeOperation(runtime *KubernetesRuntime, op string) error {
	switch op {
	case "cordon":
		return runtime.Cordon(context.Background(), "node")
	case "remove":
		return runtime.RemoveNode(context.Background(), "node")
	default:
		return runtime.VerifyNodeRemoved(context.Background(), "node")
	}
}

// ---- Finding 4: lifecycle and standalone reads are bounded -----------------

// slowTransport answers after delay unless the request context ends first.
func slowTransport(delay time.Duration, answer func(*http.Request) *http.Response) roundTripFunc {
	return func(r *http.Request) (*http.Response, error) {
		select {
		case <-time.After(delay):
			return answer(r), nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
}

func TestAuditLifecycleDeadlineBoundsRequests(t *testing.T) {
	t.Parallel()
	answer := func(r *http.Request) *http.Response {
		switch {
		case r.Method == http.MethodPatch:
			return ambiguousReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"node"},"spec":{"unschedulable":true}}`)
		case strings.Contains(r.URL.RawQuery, "Selector"):
			return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[]}`)
		}
		return notFoundFor(r)
	}
	for _, op := range []string{"drain", "cleanup", "verify"} {
		t.Run(op, func(t *testing.T) {
			runtime := ambiguousRuntime(slowTransport(300*time.Millisecond, answer))
			runtime.config.DrainTimeout = 10 * time.Millisecond
			runtime.config.DrainPollInterval = time.Millisecond
			started := time.Now()
			var err error
			switch op {
			case "drain":
				err = runtime.Drain(context.Background(), "node")
			case "cleanup":
				err = runtime.CleanupExecution(context.Background(), "task", "attempt")
			default:
				err = runtime.VerifyNodeRemoved(context.Background(), "node")
			}
			if err == nil {
				t.Fatal("an expired lifecycle operation accepted late success")
			}
			if elapsed := time.Since(started); elapsed > 250*time.Millisecond {
				t.Fatalf("lifecycle operation waited %v past its 10ms budget", elapsed)
			}
		})
	}
	// Positive control: prompt replies inside the budget complete.
	t.Run("prompt-control", func(t *testing.T) {
		runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) { return answer(r), nil })
		runtime.config.DrainTimeout = time.Second
		runtime.config.DrainPollInterval = time.Millisecond
		if err := runtime.Drain(context.Background(), "node"); err != nil {
			t.Fatal(err)
		}
		if err := runtime.CleanupExecution(context.Background(), "task", "attempt"); err != nil {
			t.Fatal(err)
		}
		if err := runtime.VerifyNodeRemoved(context.Background(), "node"); err != nil {
			t.Fatal(err)
		}
	})
}

// A reply that arrives after the request deadline from a transport that
// ignores the context is not success either.
func TestAuditLateReplyAfterDeadlineIsNotSuccess(t *testing.T) {
	t.Parallel()
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
		return notFoundFor(r), nil
	})
	runtime.config.DrainTimeout = 10 * time.Millisecond
	if err := runtime.VerifyNodeRemoved(context.Background(), "node"); err == nil {
		t.Fatal("a reply read after the deadline proved Node removal")
	}
}

func TestAuditInitialObservationHasRequestDeadline(t *testing.T) {
	t.Parallel()
	t.Run("controlled", func(t *testing.T) {
		f := newReviewControl(t)
		var undeadlined []string
		f.inject = func(r *http.Request) (*http.Response, bool) {
			if _, ok := r.Context().Deadline(); !ok {
				undeadlined = append(undeadlined, r.Method+" "+r.URL.Path)
			}
			return nil, false
		}
		if _, err := f.executor.Observe(context.Background(), f.attempt); err != nil {
			t.Fatal(err)
		}
		if len(undeadlined) != 0 {
			t.Fatalf("requests without a deadline: %v", undeadlined)
		}
	})
	t.Run("legacy", func(t *testing.T) {
		var undeadlined []string
		runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
			if _, ok := r.Context().Deadline(); !ok {
				undeadlined = append(undeadlined, r.Method+" "+r.URL.Path)
			}
			if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/jobs/") {
				return ambiguousReply(200, ambiguousJobBody), nil
			}
			return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[]}`), nil
		})
		_, _ = runtime.Observe(context.Background(), "job", "task", "attempt")
		_, _, _ = runtime.Inspect(context.Background(), "job", "task", "attempt")
		_ = runtime.SendMessage(context.Background(), "job", "task", "attempt", "m")
		if len(undeadlined) != 0 {
			t.Fatalf("requests without a deadline: %v", undeadlined)
		}
	})
}

// ---- Finding 5: Node verification reads are bounded ------------------------

func TestAuditNodeVerificationReadBound(t *testing.T) {
	t.Parallel()
	for _, code := range []int{200, 404} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var consumed atomic.Int64
			var gets int
			runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
				gets++
				if gets > 1 {
					return notFoundFor(r), nil
				}
				body := &countingEvidenceBody{Reader: strings.NewReader(strings.Repeat(" ", maxMutationReplyBytes*3) + `{}`)}
				return &http.Response{StatusCode: code, Body: &countingBodyTracker{body: body, total: &consumed}, Header: make(http.Header)}, nil
			})
			runtime.config.DrainPollInterval = time.Millisecond
			runtime.config.DrainTimeout = time.Second
			err := runtime.VerifyNodeRemoved(context.Background(), "node")
			if err == nil || consumed.Load() > maxMutationReplyBytes+1 {
				t.Fatalf("unbounded Node verification: bytes=%d err=%v gets=%d", consumed.Load(), err, gets)
			}
			if gets != 1 {
				t.Fatalf("oversized evidence was followed by %d more reads", gets-1)
			}
		})
	}
}

type countingBodyTracker struct {
	body  *countingEvidenceBody
	total *atomic.Int64
}

func (c *countingBodyTracker) Read(p []byte) (int, error) {
	n, err := c.body.Read(p)
	c.total.Add(int64(n))
	return n, err
}
func (*countingBodyTracker) Close() error { return nil }

// ---- Finding 3: read-only preparation failure consumes no admission -------

func failFirstPlatformRead(armed *bool) func(*http.Request) (*http.Response, bool) {
	return func(r *http.Request) (*http.Response, bool) {
		if *armed && r.Method == http.MethodGet && !strings.Contains(r.URL.Path, "/proxy/") {
			*armed = false
			return ambiguousReply(503, `{}`), true
		}
		return nil, false
	}
}

func countCalls(calls []string, suffix string) int {
	n := 0
	for _, call := range calls {
		if strings.HasSuffix(call, suffix) {
			n++
		}
	}
	return n
}

func TestAuditControlPreflightDoesNotConsumeUnsubmittedIntent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("initial-turn", func(t *testing.T) {
		f := newReviewControl(t)
		armed := false
		base := failFirstPlatformRead(&armed)
		f.inject = func(r *http.Request) (*http.Response, bool) {
			if strings.HasSuffix(r.URL.Path, "/healthz") {
				armed = true
			}
			return base(r)
		}
		_, _ = f.executor.Observe(ctx, f.attempt)
		armed = false
		f.reopenControl(t)
		_, _ = f.executor.Observe(ctx, f.attempt)
		_, _ = f.executor.Observe(ctx, f.attempt)
		in, err := f.db.GetExecutionInput(ctx, f.task, f.attempt)
		if err != nil {
			t.Fatal(err)
		}
		turn, err := f.db.GetExecutionTurn(ctx, f.task, f.attempt, 1)
		if err != nil || in.Revision != 1 || turn.Receipt == nil || countCalls(f.calls, "/proxy/v1/start") != 1 {
			t.Fatalf("revision=%d turn=%+v err=%v start POSTs=%d calls=%v", in.Revision, turn, err, countCalls(f.calls, "/proxy/v1/start"), f.calls)
		}
	})
	t.Run("continuation", func(t *testing.T) {
		f := newReviewControl(t)
		if _, err := f.executor.Observe(ctx, f.attempt); err != nil {
			t.Fatal(err)
		}
		armed := true
		f.inject = failFirstPlatformRead(&armed)
		first := f.executor.SendMessageForAttempt(ctx, f.attempt, "next")
		in, err := f.db.GetExecutionInput(ctx, f.task, f.attempt)
		if err != nil {
			t.Fatal(err)
		}
		if first == nil || in.Revision != 1 || countCalls(f.calls, "/proxy/v1/messages") != 0 {
			t.Fatalf("failed preparation: err=%v revision=%d calls=%v", first, in.Revision, f.calls)
		}
		if h := f.handle(t); h.Unresolved() {
			t.Fatalf("failed preparation left the handle unresolved: %+v", h)
		}
		f.reopenControl(t)
		if err := f.executor.SendMessageForAttempt(ctx, f.attempt, "next"); err != nil {
			t.Fatal(err)
		}
		in, _ = f.db.GetExecutionInput(ctx, f.task, f.attempt)
		turn, err := f.db.GetExecutionTurn(ctx, f.task, f.attempt, 2)
		if err != nil || in.Revision != 2 || turn.Receipt == nil || countCalls(f.calls, "/proxy/v1/messages") != 1 {
			t.Fatalf("revision=%d turn=%+v err=%v calls=%v", in.Revision, turn, err, f.calls)
		}
	})
	t.Run("seal", func(t *testing.T) {
		f := newReviewControl(t)
		if _, err := f.executor.Observe(ctx, f.attempt); err != nil {
			t.Fatal(err)
		}
		armed := true
		f.inject = failFirstPlatformRead(&armed)
		h := f.handle(t)
		if _, err := f.executor.CollectResult(ctx, h.ExternalID); err == nil {
			t.Fatal("collection succeeded through a failed preparation read")
		}
		in, err := f.db.GetExecutionInput(ctx, f.task, f.attempt)
		if err != nil {
			t.Fatal(err)
		}
		if in.SealID != "" || countCalls(f.calls, "/proxy/v1/seal") != 0 {
			t.Fatalf("failed preparation allocated seal %q, calls=%v", in.SealID, f.calls)
		}
		f.reopenControl(t)
		// The fixture's worker answers the seal with 503: the one admitted
		// submission is sent and its outcome stays unknown, not replayed.
		_, _ = f.executor.CollectResult(ctx, h.ExternalID)
		_, _ = f.executor.CollectResult(ctx, h.ExternalID)
		if got := countCalls(f.calls, "/proxy/v1/seal"); got != 1 {
			t.Fatalf("seal POSTs = %d, want exactly 1; calls=%v", got, f.calls)
		}
	})
}

// ---- Finding 6: a completed continuation invalidates an older result ------

func TestAuditCompletedContinuationInvalidatesOlderResult(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	reading := make(chan struct{})
	release := make(chan struct{})
	var messages atomic.Int32
	var once atomic.Bool
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(r.URL.Path, "/proxy/v1/result"):
			if once.CompareAndSwap(false, true) {
				close(reading)
				<-release
			}
			return ambiguousReply(200, `{"thread_id":"thread","events":["old"],"commit_sha":"`+strings.Repeat("a", 40)+`"}`), nil
		case strings.Contains(r.URL.Path, "/proxy/v1/messages"):
			messages.Add(1)
			return ambiguousReply(200, `{"thread_id":"thread","events":["new"]}`), nil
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
	sendErr := e.SendMessageForAttempt(context.Background(), f.attempt, "continue")
	close(release)
	collectErr := <-done
	f.reopen(t)
	state := f.handle(t).State
	if messages.Load() != 0 && (collectErr == nil || state == string(HandleSucceeded)) {
		t.Fatalf("older result accepted after a newer completed continuation: collect=%v send=%v state=%s", collectErr, sendErr, state)
	}
	// Positive control: with no concurrent continuation the collection settles
	// and a later continuation is admitted normally.
	if messages.Load() == 0 {
		if collectErr != nil || state != string(HandleSucceeded) {
			t.Fatalf("collection without a concurrent continuation: %v state=%s", collectErr, state)
		}
		if sendErr == nil {
			t.Fatal("a continuation was reported delivered without a POST")
		}
	}
}

func TestAuditCollectionRestoresAdmissionOnDefinitiveFailure(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(r.URL.Path, "/proxy/v1/result"):
			return ambiguousReply(200, `{"thread_id":"thread","events":["x"]}`), nil
		case strings.Contains(r.URL.Path, "/pods"):
			return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod","uid":"pod-uid","labels":{"task_id":"`+f.task+`","attempt_id":"`+f.attempt+`","executor":"k3s"},"ownerReferences":[{"kind":"Job","name":"job","uid":"original-uid"}]}}]}`), nil
		default:
			return ambiguousReply(200, f.jobBody(nil)), nil
		}
	})
	e := New(runtime, f.db)
	if _, err := e.CollectResult(context.Background(), "job"); !errors.Is(err, ErrResultProtocol) {
		t.Fatalf("CollectResult() = %v, want ErrResultProtocol", err)
	}
	if h := f.handle(t); h.Unresolved() || h.State != string(HandleRunning) {
		t.Fatalf("handle after a definitive collection failure = %+v, want RUNNING without operation", h)
	}
}
