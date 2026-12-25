package k3s

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workercontrol"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

type stopPlatform struct {
	input                 store.ExecutionInput
	request               wp.StopRequest
	posts, reads, deletes int
	lost                  bool
	gone                  bool
	podList               string
	replacement           bool
	labels                map[string]string
	cancelState           string
}

func (p *stopPlatform) roundTrip(r *http.Request) (*http.Response, error) {
	reply := func(code int, v any) (*http.Response, error) {
		b, e := json.Marshal(v)
		if e != nil {
			return nil, e
		}
		return ambiguousReply(code, string(b)), nil
	}
	switch {
	case r.Method == http.MethodDelete:
		p.deletes++
		return ambiguousReply(200, `{}`), nil
	case strings.HasSuffix(r.URL.Path, "/v1/stop"):
		p.posts++
		if e := json.NewDecoder(r.Body).Decode(&p.request); e != nil {
			return nil, e
		}
		if p.lost {
			return nil, errors.New("synthetic lost reply")
		}
		return reply(202, wp.StopReceipt{Version: 1, Binding: p.request.Binding, OperationID: p.request.OperationID, PreviousRevision: p.request.PreviousRevision, Revision: p.request.Revision, State: wp.StopStopping})
	case strings.Contains(r.URL.Path, "/v1/cancellations/"):
		p.reads++
		state := p.cancelState
		if state == "" {
			state = wp.StopQuiescent
		}
		rec := wp.StopReceipt{Version: 1, Binding: p.request.Binding, OperationID: p.request.OperationID, PreviousRevision: p.request.PreviousRevision, Revision: p.request.Revision, State: state}
		if state == wp.StopUnknown {
			rec.ErrorCode = "outcome_unknown"
		}
		return reply(200, rec)
	case strings.HasSuffix(r.URL.Path, "/pods"):
		return ambiguousReply(200, p.podList), nil
	case strings.Contains(r.URL.Path, "/jobs/"):
		if p.gone {
			return notFoundFor(r), nil
		}
		uid := p.input.Binding.JobUID
		if p.replacement {
			uid = "replacement-job"
		}
		return reply(200, map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{"name": p.input.JobID, "uid": uid, "labels": p.labels}, "status": map[string]int{"active": 1}})
	case strings.Contains(r.URL.Path, "/pods/"):
		if p.gone {
			return notFoundFor(r), nil
		}
		return reply(200, map[string]any{"kind": "Pod", "apiVersion": "v1", "metadata": map[string]any{"name": p.input.PodName, "uid": p.input.Binding.PodUID, "labels": p.labels, "ownerReferences": []any{map[string]string{"kind": "Job", "name": p.input.JobID, "uid": p.input.Binding.JobUID}}}})
	default:
		return nil, errors.New("unexpected synthetic request")
	}
}

// The second flag of idle leaves the Pod unpinned.
func stopFixture(t *testing.T, idle ...bool) (*WorkerCoordinator, *store.Store, store.ExecutionMaintenance, *stopPlatform) {
	t.Helper()
	ctx := context.Background()
	db, e := store.Open(filepath.Join(t.TempDir(), "cancel.sqlite"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	task, _, e := db.CreateTask(ctx, domain.NewTask("cancel-task", "example.invalid/repo", "main", "work", "cancel-fixture"))
	if e != nil {
		t.Fatal(e)
	}
	route := frozenTestRoute()
	_, attempt, e := db.StartAttemptWithRoute(ctx, task.ID, "worker", snapshotOf(route))
	if e != nil {
		t.Fatal(e)
	}
	routeJSON, _ := json.Marshal(route)
	spec := wp.Spec{Version: 1, TaskID: task.ID, AttemptID: attempt.ID, Repository: task.Repository, RepositoryIdentity: "sha256:" + strings.Repeat("a", 64), RequestedRef: "main", CanonicalRef: "refs/heads/main", BaseCommit: strings.Repeat("b", 40), ObjectFormat: "sha1", Branch: wp.ExpectedBranch(task.ID, attempt.ID), ValidationCommand: []string{"true"}, InitialPromptSHA256: wp.Hash([]byte("initial")), RouteSHA256: wp.Hash(routeJSON)}
	if _, _, e = db.EnsureAttemptExecutionSpec(ctx, store.AttemptExecutionSpec{TaskID: task.ID, AttemptID: attempt.ID, Branch: spec.Branch, ValidationCommand: spec.ValidationCommand}); e != nil {
		t.Fatal(e)
	}
	signer, e := workercontrol.NewSigner("cancel-key", []byte(strings.Repeat("k", 32)))
	if e != nil {
		t.Fatal(e)
	}
	digest, _ := spec.Digest()
	verifier, e := signer.Verifier(workercontrol.Identity{TaskID: task.ID, AttemptID: attempt.ID, SpecSHA256: digest, KeyID: "cancel-key"})
	if e != nil {
		t.Fatal(e)
	}
	if _, _, e = db.PinExecutionInput(ctx, spec, "initial", "cancel-key", verifier); e != nil {
		t.Fatal(e)
	}
	if _, _, e = db.RecordExecutionHandle(ctx, task.ID, attempt.ID, "k3s", "job", "RUNNING"); e != nil {
		t.Fatal(e)
	}
	in, e := db.PinExecutionJob(ctx, task.ID, attempt.ID, "job", "original-job")
	if e == nil && (len(idle) < 2 || !idle[1]) {
		in, e = db.PinExecutionTarget(ctx, task.ID, attempt.ID, "job", "original-job", "pod", "original-pod")
	}
	if e != nil {
		t.Fatal(e)
	}
	var m store.ExecutionMaintenance
	if len(idle) == 0 || !idle[0] {
		if _, _, e = db.BeginInitialTurn(ctx, task.ID, attempt.ID); e != nil {
			t.Fatal(e)
		}
		m, e = db.RequestTaskCancellation(ctx, task.ID, store.CancellationRequest{ExpectedAttemptID: attempt.ID, IdempotencyKey: "cancel-request"})
		if e != nil {
			t.Fatal(e)
		}
	}
	labels := routeLabels(route)
	labels["task_id"] = task.ID
	labels["attempt_id"] = attempt.ID
	labels["executor"] = "k3s"
	labels[controlSpecLabel] = controlDigestLabel(digest)
	platform := &stopPlatform{input: in, labels: labels, podList: `{"kind":"PodList","apiVersion":"v1","items":[]}`}
	runtime := NewKubernetesRuntime(KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "worker", WorkerImage: "worker", ServiceAccount: "worker", Token: "synthetic", HTTPClient: &http.Client{Transport: roundTripFunc(platform.roundTrip)}})
	return &WorkerCoordinator{runtime: runtime, database: db, signer: signer, keyID: "cancel-key"}, db, m, platform
}

func TestCancellationLostStopReplyRestartsWithReadOnlyProof(t *testing.T) {
	t.Parallel()
	c, db, m, p := stopFixture(t)
	p.lost = true
	ctx := context.Background()
	if err := c.ReconcileMaintenance(ctx, m); !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
	after, e := db.GetCancellation(ctx, m.ID)
	if e != nil || after.State != "UNKNOWN" || p.posts != 1 {
		t.Fatal(after, e, p.posts)
	}
	restarted := &WorkerCoordinator{runtime: c.runtime, database: db, signer: c.signer, keyID: c.keyID}
	if err := restarted.ReconcileMaintenance(ctx, after); err != nil {
		t.Fatal(err)
	}
	settled, e := db.GetCancellation(ctx, m.ID)
	if e != nil || settled.State != "SETTLED" || p.posts != 1 || p.reads != 1 {
		t.Fatal(settled, e, p.posts, p.reads)
	}
}
func TestCancellationRequiresCompleteOriginalObjectAbsence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, list        string
		replacement, want bool
	}{
		{"foreign-namespace", `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"other","uid":"other-uid","namespace":"neighbor"}}]}`, false, false},
		{"same-namespace", `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"other","uid":"other-uid","namespace":"worker"}}]}`, false, true},
		{"omitted-namespace", `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"other","uid":"other-uid"}}]}`, false, true},
		{"gone", `{"kind":"PodList","apiVersion":"v1","items":[]}`, false, true},
		{"partial-list", `{"kind":"PodList","apiVersion":"v1","metadata":{"continue":"more"},"items":[]}`, false, false},
		{"missing-list", `{"kind":"PodList","apiVersion":"v1"}`, false, false},
		{"untyped-missing-list", `{}`, false, false},
		{"malformed-owner", `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"other","uid":"other-uid","ownerReferences":[{"kind":"Job"}]}}]}`, false, false},
		{"owned-pod-with-changed-labels", `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"other-pod","uid":"other-uid","ownerReferences":[{"kind":"Job","name":"job","uid":"original-job"}]}}]}`, false, false},
		{"replacement-job", `{"kind":"PodList","apiVersion":"v1","items":[]}`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, db, m, p := stopFixture(t)
			p.gone = !tc.replacement
			p.replacement = tc.replacement
			p.podList = tc.list
			var calls []string
			c.runtime.config.HTTPClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls = append(calls, req.Method+" "+req.URL.Path)
				return p.roundTrip(req)
			})
			err := c.ReconcileMaintenance(context.Background(), m)
			after, e := db.GetCancellation(context.Background(), m.ID)
			if e != nil {
				t.Fatal(e)
			}
			if (err == nil) != tc.want || (after.State == "SETTLED") != tc.want || p.posts != 0 {
				t.Fatalf("err=%v state=%s posts=%d", err, after.State, p.posts)
			}
			// The first Job read is the platform-terminal proof; this Job did not fail.
			want := []string{"GET /apis/batch/v1/namespaces/worker/jobs/job", "GET /apis/batch/v1/namespaces/worker/jobs/job"}
			if !tc.replacement {
				want = append(want, "GET /api/v1/namespaces/worker/pods")
			}
			if tc.want {
				want = append(want, "GET /api/v1/namespaces/worker/pods/pod")
			}
			if !reflect.DeepEqual(calls, want) {
				t.Fatalf("platform calls=%v, want %v", calls, want)
			}
		})
	}
}

func TestOriginalReleaseCleanupNeverDeletesReplacementJobUID(t *testing.T) {
	t.Parallel()
	for _, replacement := range []bool{false, true} {
		t.Run(map[bool]string{false: "original", true: "replacement"}[replacement], func(t *testing.T) {
			task, attempt := "release-task", "release-attempt"
			id := jobName(task, attempt)
			deletes := 0
			calls := 0
			gone := false
			config := KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "worker", WorkerImage: "worker", ServiceAccount: "worker", Token: "synthetic", HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method == http.MethodDelete {
					deletes++
					var payload struct {
						Preconditions struct {
							UID string `json:"uid"`
						} `json:"preconditions"`
					}
					if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Preconditions.UID != "original-job" {
						t.Error("DELETE not bound to original UID")
					}
					gone = true
					return ambiguousReply(200, `{"kind":"Status","apiVersion":"v1","status":"Success","details":{"name":"`+id+`","uid":"original-job"}}`), nil
				}
				if strings.Contains(r.URL.Path, "/pods") {
					return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[]}`), nil
				}
				if gone {
					return notFoundFor(r), nil
				}
				uid := "original-job"
				if replacement {
					uid = "replacement-job"
				}
				body, _ := json.Marshal(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{"name": id, "uid": uid, "labels": map[string]string{"task_id": task, "attempt_id": attempt, "executor": "k3s"}}})
				return ambiguousReply(200, string(body)), nil
			})}}
			// Restack adaptation (CTL-PR09 review fix): the production runtime
			// cleans up only with the complete durable pin, so the Job-only
			// form is refused before any platform call.
			if err := NewProductionKubernetesRuntime(config).CleanupOriginalExecution(context.Background(), task, attempt, nil, id, "original-job"); !errors.Is(err, ErrWorkerControl) || calls != 0 {
				t.Fatal("production runtime accepted Job-only cleanup", err, calls)
			}
			runtime := NewKubernetesRuntime(config)
			err := runtime.CleanupOriginalExecution(context.Background(), task, attempt, nil, id, "original-job")
			if replacement {
				if err == nil || deletes != 0 {
					t.Fatal("replacement deleted", err, deletes)
				}
			} else if err != nil || deletes != 1 {
				t.Fatal("original cleanup", err, deletes)
			}
		})
	}
}

// The production constructor remains Store-only; this package-private test
// wrapper forces cancellation into the read-gate/acquire window without adding
// an injectable production authorization bypass.
type cancellationAtAcquireHandles struct {
	*store.Store
	task, attempt string
	reads         int
}

func (h *cancellationAtAcquireHandles) GetExecutionHandleByExternalID(ctx context.Context, id string) (store.ExecutionHandle, error) {
	row, err := h.Store.GetExecutionHandleByExternalID(ctx, id)
	h.reads++
	// Restack adaptation (CTL-PR09 review fix): Cancel now reads the handle
	// once and checks the idle gate only after exclusive admission, so the
	// cancellation lands on the single read before acquire.
	if err == nil && h.reads == 1 {
		_, err = h.Store.RequestTaskCancellation(ctx, h.task, store.CancellationRequest{ExpectedAttemptID: h.attempt, IdempotencyKey: "acquire-race"})
	}
	return row, err
}
func TestControlledCancelRechecksMaintenanceAfterAllowedGate(t *testing.T) {
	t.Parallel()
	c, db, _, p := stopFixture(t, true)
	ctx := context.Background()
	if err := c.MayRelease(ctx, p.input.Spec.TaskID, p.input.Spec.AttemptID); err != nil {
		t.Fatal("idle gate fixture not allowed", err)
	}
	actor, err := NewControlled(c.runtime, db, c)
	if err != nil {
		t.Fatal(err)
	}
	handles := &cancellationAtAcquireHandles{Store: db, task: p.input.Spec.TaskID, attempt: p.input.Spec.AttemptID}
	actor.handles = handles
	err = actor.Cancel(ctx, p.input.JobID)
	if !errors.Is(err, store.ErrCancellationRequested) || handles.reads != 1 || p.posts != 0 || p.deletes != 0 {
		t.Fatalf("stale gate crossed acquire: err=%v reads=%d POST=%d DELETE=%d", err, handles.reads, p.posts, p.deletes)
	}
	m, err := db.GetExecutionMaintenance(ctx, p.input.Spec.TaskID, p.input.Spec.AttemptID)
	if err != nil || m.State != "REQUESTED" || m.TerminalRecorded {
		t.Fatal("pending cancellation lost", m, err)
	}
}

// Each probe runs the real coordinator and SQLite settlement path. Calls are
// recorded at the platform boundary, including reads that must precede intent.
func cancellationProbeTransport(c *WorkerCoordinator, p *stopPlatform, calls *[]string, podType string, unavailable *bool) {
	c.runtime.config.HTTPClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		*calls = append(*calls, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods/"+p.input.PodName) && !p.gone {
			if unavailable != nil && *unavailable {
				*unavailable = false
				return ambiguousReply(503, `{}`), nil
			}
			response, err := p.roundTrip(r)
			if err != nil {
				return nil, err
			}
			defer response.Body.Close()
			var pod map[string]any
			if err := json.NewDecoder(response.Body).Decode(&pod); err != nil {
				return nil, err
			}
			pod["kind"], pod["apiVersion"] = "Pod", "v1"
			switch podType {
			case "foreign":
				pod["kind"], pod["apiVersion"] = "Job", "batch/v1"
			case "missing":
				delete(pod, "kind")
			case "wrong-version":
				pod["apiVersion"] = "v2"
			}
			raw, _ := json.Marshal(pod)
			return ambiguousReply(200, string(raw)), nil
		}
		return p.roundTrip(r)
	})
}
func assertCancellationCalls(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("platform calls=%v want=%v", got, want)
	}
}
func TestCancellationReviewRequiresTypedCompletePodList(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		allowed    bool
	}{
		{"empty-control", `{"kind":"PodList","apiVersion":"v1","items":[]}`, true},
		{"zero-remaining-control", `{"kind":"PodList","apiVersion":"v1","metadata":{"remainingItemCount":0},"items":[]}`, true},
		{"untyped-item-control", `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"other","uid":"other","namespace":"worker"}}]}`, true},
		{"typed-item-control", `{"kind":"PodList","apiVersion":"v1","items":[{"kind":"Pod","apiVersion":"v1","metadata":{"name":"other","uid":"other"}}]}`, true},
		{"wrong-kind", `{"kind":"NodeList","apiVersion":"v1","items":[]}`, false},
		{"missing-kind", `{"apiVersion":"v1","items":[]}`, false},
		{"wrong-version", `{"kind":"PodList","apiVersion":"v2","items":[]}`, false},
		{"remaining", `{"kind":"PodList","apiVersion":"v1","metadata":{"remainingItemCount":1},"items":[]}`, false},
		{"negative-remaining", `{"kind":"PodList","apiVersion":"v1","metadata":{"remainingItemCount":-1},"items":[]}`, false},
		{"foreign-namespace", `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"other","uid":"other","namespace":"neighbor"}}]}`, false},
		{"foreign-item-kind", `{"kind":"PodList","apiVersion":"v1","items":[{"kind":"Job","metadata":{"name":"other","uid":"other"}}]}`, false},
		{"foreign-item-version", `{"kind":"PodList","apiVersion":"v1","items":[{"apiVersion":"batch/v1","metadata":{"name":"other","uid":"other"}}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, db, m, p := stopFixture(t)
			p.gone, p.podList = true, tc.body
			var calls []string
			cancellationProbeTransport(c, p, &calls, "", nil)
			err := c.ReconcileMaintenance(context.Background(), m)
			after, readErr := db.GetCancellation(context.Background(), m.ID)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if (err == nil) != tc.allowed || (after.State == "SETTLED") != tc.allowed || after.TerminalRecorded != tc.allowed || (after.AbsenceBinding != nil) != tc.allowed || (c.MayRelease(context.Background(), m.TaskID, m.AttemptID) == nil) != tc.allowed {
				t.Errorf("allowed=%v err=%v state=%s terminal=%v absence=%v", tc.allowed, err, after.State, after.TerminalRecorded, after.AbsenceBinding != nil)
			}
			// The first Job read is the platform-terminal proof; this Job did not fail.
			want := []string{"GET /apis/batch/v1/namespaces/worker/jobs/job", "GET /apis/batch/v1/namespaces/worker/jobs/job", "GET /api/v1/namespaces/worker/pods"}
			if tc.allowed {
				want = append(want, "GET /api/v1/namespaces/worker/pods/pod")
			}
			assertCancellationCalls(t, calls, want)
		})
	}
}
func TestCancellationReviewStopRequiresTypedPod(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"control", "foreign", "missing", "wrong-version"} {
		t.Run(kind, func(t *testing.T) {
			c, db, m, p := stopFixture(t)
			var calls []string
			cancellationProbeTransport(c, p, &calls, kind, nil)
			_ = c.ReconcileMaintenance(context.Background(), m)
			after, err := db.GetCancellation(context.Background(), m.ID)
			if err != nil {
				t.Fatal(err)
			}
			// The first Job read is the platform-terminal proof; this Job did not fail.
			want := []string{"GET /apis/batch/v1/namespaces/worker/jobs/job", "GET /apis/batch/v1/namespaces/worker/jobs/job", "GET /apis/batch/v1/namespaces/worker/jobs/job", "GET /api/v1/namespaces/worker/pods/pod"}
			if kind == "control" {
				want = append(want, "POST "+c.runtime.podProxyPath(p.input.PodName, "stop")[len(c.runtime.config.BaseURL):])
			}
			if kind != "control" && after.StopRequest != nil {
				t.Error("refused Pod consumed stop intent")
			}
			assertCancellationCalls(t, calls, want)
		})
	}
}
func TestCancellationReviewPreflightFailureDoesNotConsumeStop(t *testing.T) {
	t.Parallel()
	c, db, m, p := stopFixture(t)
	var calls []string
	unavailable := true
	cancellationProbeTransport(c, p, &calls, "control", &unavailable)
	if err := c.ReconcileMaintenance(context.Background(), m); err == nil {
		t.Fatal("failed read accepted")
	}
	after, err := db.GetCancellation(context.Background(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.StopRequest != nil || after.State != "REQUESTED" {
		t.Errorf("preflight consumed intent: state=%s intent=%v", after.State, after.StopRequest != nil)
	}
	for i := 0; i < 2; i++ {
		_ = c.ReconcileMaintenance(context.Background(), after)
	}
	after, err = db.GetCancellation(context.Background(), m.ID)
	if err != nil || after.State != "SETTLED" || p.posts != 1 || p.reads != 1 {
		t.Errorf("recovery state=%s POST=%d GET=%d err=%v", after.State, p.posts, p.reads, err)
	}
	// The first Job read is the platform-terminal proof; this Job did not fail.
	base := []string{"GET /apis/batch/v1/namespaces/worker/jobs/job", "GET /apis/batch/v1/namespaces/worker/jobs/job", "GET /apis/batch/v1/namespaces/worker/jobs/job", "GET /api/v1/namespaces/worker/pods/pod"}
	want := append([]string{}, base...)
	want = append(want, base...)
	want = append(want, "POST "+c.runtime.podProxyPath(p.input.PodName, "stop")[len(c.runtime.config.BaseURL):])
	want = append(want, base...)
	want = append(want, "GET "+c.runtime.podProxyPath(p.input.PodName, "cancellations/"+m.ID)[len(c.runtime.config.BaseURL):])
	assertCancellationCalls(t, calls, want)
}

func TestCancellationWorkerUnknownStopMarksMaintenanceUnknown(t *testing.T) {
	t.Parallel()
	c, db, m, p := stopFixture(t)
	var calls []string
	cancellationProbeTransport(c, p, &calls, "control", nil)

	// First pass submits POST /stop -> StopStopping (leaves state=SUBMITTING).
	if err := c.ReconcileMaintenance(context.Background(), m); !errors.Is(err, ErrUnknownUnresolved) {
		t.Fatalf("first pass err = %v, want ErrUnknownUnresolved", err)
	}
	afterPost, err := db.GetCancellation(context.Background(), m.ID)
	if err != nil || afterPost.State != "SUBMITTING" {
		t.Fatalf("after stop POST = (%+v, %v), want SUBMITTING", afterPost, err)
	}

	// Second pass reads GET /v1/cancellations/{id} with State=UNKNOWN -> transitions SUBMITTED -> UNKNOWN.
	p.cancelState = wp.StopUnknown
	if err := c.ReconcileMaintenance(context.Background(), afterPost); !errors.Is(err, ErrUnknown) {
		t.Fatalf("unknown stop read err = %v, want ErrUnknown", err)
	}
	afterUnknown, err := db.GetCancellation(context.Background(), m.ID)
	if err != nil || afterUnknown.State != "UNKNOWN" {
		t.Fatalf("after StopUnknown = (%+v, %v), want UNKNOWN", afterUnknown, err)
	}
}
