package k3s

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func frozenTestRoute() modelrouter.ResolvedRoute {
	return modelrouter.ResolvedRoute{Mode: modelrouter.ModeNormal, Generation: 11, Role: modelrouter.RoleWorker, Provider: "openai", Model: "gpt-6.3-astra", WireAPI: modelrouter.WireAPIResponses, ReasoningEffort: "medium", BaseURL: "https://example.invalid/v1", SecretName: "synthetic-gateway", SecretKey: "api-key"}
}

func snapshotOf(route modelrouter.ResolvedRoute) store.AttemptRouteSnapshot {
	return store.AttemptRouteSnapshot{Mode: string(route.Mode), Generation: route.Generation, Role: string(route.Role), Provider: route.Provider, Model: route.Model, WireAPI: string(route.WireAPI), ReasoningEffort: route.ReasoningEffort, BaseURL: route.BaseURL, SecretName: route.SecretName, SecretKey: route.SecretKey}
}

// routeHandles is a handle store that also returns the route frozen with an
// attempt, as the SQLite store does.
type routeHandles struct {
	*fakeHandles
	snapshot *store.AttemptRouteSnapshot
}

func (h routeHandles) GetAttemptRoute(context.Context, string, string) (store.AttemptRouteSnapshot, error) {
	if h.snapshot == nil {
		return store.AttemptRouteSnapshot{}, store.ErrAttemptRouteNotFound
	}
	return *h.snapshot, nil
}

// lostCreateRuntime submits the Job with the labels the runtime built, lets
// tamper rewrite them as the cluster-side object, and loses the reply.
func lostCreateRuntime(t *testing.T, tamper func(labels map[string]string)) (*KubernetesRuntime, *int) {
	t.Helper()
	posts := 0
	var labels map[string]string
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost {
			posts++
			var body struct {
				Metadata struct {
					Labels map[string]string `json:"labels"`
				} `json:"metadata"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			labels = body.Metadata.Labels
			if tamper != nil {
				tamper(labels)
			}
			return nil, io.ErrUnexpectedEOF
		}
		if posts == 0 {
			return notFoundFor(r), nil
		}
		body, err := json.Marshal(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{"name": jobName("task", "attempt"), "uid": "uid", "labels": labels}, "status": map[string]int{"active": 1}})
		if err != nil {
			t.Fatal(err)
		}
		return ambiguousReply(200, string(body)), nil
	})}
	return newArchivedRouteRuntime(KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "codex", Token: "synthetic", WorkerImage: "worker", ServiceAccount: "worker", HTTPClient: client}), &posts
}

func TestReconcileAcceptsAJobCarryingTheFrozenRoute(t *testing.T) {
	t.Parallel()
	route := frozenTestRoute()
	snapshot := snapshotOf(route)
	runtime, posts := lostCreateRuntime(t, nil)
	handles := &fakeHandles{}
	e := New(runtime, routeHandles{handles, &snapshot})
	if _, err := e.CreateJob(context.Background(), JobRequest{TaskID: "task", AttemptID: "attempt", Route: &route}); !errors.Is(err, ErrUnknown) {
		t.Fatalf("CreateJob() error = %v, want ErrUnknown", err)
	}
	job, err := e.Reconcile(context.Background(), "attempt")
	if err != nil || job.State != JobRunning {
		t.Fatalf("Reconcile() = (%+v, %v), want RUNNING", job, err)
	}
	if *posts != 1 {
		t.Fatalf("POST submissions = %d, want 1", *posts)
	}
}

func TestReconcileRejectsAJobWhoseFrozenRouteDiffers(t *testing.T) {
	t.Parallel()
	cases := map[string]func(labels map[string]string){
		"fingerprint": func(l map[string]string) { l["codex-route-fingerprint"] = "foreign-route" },
		"generation":  func(l map[string]string) { l["codex-route-generation"] = "12" },
		"model":       func(l map[string]string) { l["codex-route-model"] = "another-model" },
		"mode":        func(l map[string]string) { l["codex-route-mode"] = string(modelrouter.ModeQuotaFallback) },
		"missing": func(l map[string]string) {
			for _, key := range []string{"codex-route-mode", "codex-route-generation", "codex-route-model", "codex-route-fingerprint"} {
				delete(l, key)
			}
		},
	}
	for name, tamper := range cases {
		t.Run(name, func(t *testing.T) {
			route := frozenTestRoute()
			snapshot := snapshotOf(route)
			runtime, posts := lostCreateRuntime(t, tamper)
			handles := &fakeHandles{}
			e := New(runtime, routeHandles{handles, &snapshot})
			if _, err := e.CreateJob(context.Background(), JobRequest{TaskID: "task", AttemptID: "attempt", Route: &route}); !errors.Is(err, ErrUnknown) {
				t.Fatalf("CreateJob() error = %v, want ErrUnknown", err)
			}
			job, err := e.Reconcile(context.Background(), "attempt")
			if err == nil {
				t.Fatalf("Reconcile() adopted a Job with a different frozen route: %+v", job)
			}
			if state := handles.handles["attempt"].State; state != string(HandleUnknown) {
				t.Fatalf("handle state = %s, want UNKNOWN to be kept", state)
			}
			if *posts != 1 {
				t.Fatalf("POST submissions = %d, want 1", *posts)
			}
		})
	}
}

func TestReconcileRejectsARouteJobWhenTheAttemptFrozeNone(t *testing.T) {
	t.Parallel()
	route := frozenTestRoute()
	runtime, _ := lostCreateRuntime(t, nil)
	handles := &fakeHandles{}
	e := New(runtime, routeHandles{handles, nil})
	if _, err := e.CreateJob(context.Background(), JobRequest{TaskID: "task", AttemptID: "attempt", Route: &route}); !errors.Is(err, ErrUnknown) {
		t.Fatalf("CreateJob() error = %v, want ErrUnknown", err)
	}
	if job, err := e.Reconcile(context.Background(), "attempt"); err == nil {
		t.Fatalf("Reconcile() adopted a route-labelled Job for an attempt with no frozen route: %+v", job)
	}
	if state := handles.handles["attempt"].State; state != string(HandleUnknown) {
		t.Fatalf("handle state = %s, want UNKNOWN to be kept", state)
	}
}

// Without a durable route source the executor still compares against the route
// of the request it submitted, and never accepts what it cannot verify.
func TestReconcileComparesTheSubmittedRouteWhenNoDurableRouteSourceExists(t *testing.T) {
	t.Parallel()
	route := frozenTestRoute()
	runtime, _ := lostCreateRuntime(t, func(l map[string]string) { l["codex-route-fingerprint"] = "foreign-route" })
	handles := &fakeHandles{}
	e := New(runtime, handles)
	if _, err := e.CreateJob(context.Background(), JobRequest{TaskID: "task", AttemptID: "attempt", Route: &route}); !errors.Is(err, ErrUnknown) {
		t.Fatalf("CreateJob() error = %v, want ErrUnknown", err)
	}
	if job, err := e.Reconcile(context.Background(), "attempt"); err == nil {
		t.Fatalf("Reconcile() adopted a foreign frozen route: %+v", job)
	}
	if state := handles.handles["attempt"].State; state != string(HandleUnknown) {
		t.Fatalf("handle state = %s, want UNKNOWN to be kept", state)
	}
}

func TestReconcileFailsClosedForARouteJobFromAnotherProcessWithoutARouteSource(t *testing.T) {
	t.Parallel()
	route := frozenTestRoute()
	runtime, _ := lostCreateRuntime(t, nil)
	handles := &fakeHandles{}
	if _, err := New(runtime, handles).CreateJob(context.Background(), JobRequest{TaskID: "task", AttemptID: "attempt", Route: &route}); !errors.Is(err, ErrUnknown) {
		t.Fatalf("CreateJob() error = %v, want ErrUnknown", err)
	}
	// A restarted executor has neither the memo nor a durable route source.
	if job, err := New(runtime, handles).Reconcile(context.Background(), "attempt"); err == nil {
		t.Fatalf("Reconcile() accepted a Job whose route it cannot verify: %+v", job)
	}
}
