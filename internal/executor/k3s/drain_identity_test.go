package k3s

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// drainServer lists one ordinary Pod on the Node until it is deleted. It
// records every Pod DELETE with the UID precondition it carried.
type drainServer struct {
	listed       string
	deleteStatus int
	deletes      atomic.Int32
	uid          atomic.Value
	gone         atomic.Bool
}

func (s *drainServer) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPatch:
			writeCordoned(w, "codex-node")
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/pods":
			if s.gone.Load() {
				_, _ = io.WriteString(w, `{"kind":"PodList","apiVersion":"v1","items":[]}`)
				return
			}
			_, _ = io.WriteString(w, s.listed)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/namespaces/default/pods/work":
			s.deletes.Add(1)
			var options struct {
				Preconditions struct {
					UID string `json:"uid"`
				} `json:"preconditions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&options)
			s.uid.Store(options.Preconditions.UID)
			s.gone.Store(true)
			w.WriteHeader(s.deleteStatus)
			if s.deleteStatus < 300 {
				_, _ = io.WriteString(w, statusSuccess("work", "work-uid-1"))
			}
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			writeNotFound(w, r)
		}
	})
}

func drainRuntime(server *httptest.Server) *KubernetesRuntime {
	return NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "default", Token: "secret", WorkerImage: "worker:latest", ServiceAccount: "sa", HTTPClient: server.Client(), DrainTimeout: time.Second, DrainPollInterval: time.Millisecond})
}

func TestDrainDeletesPodsOnlyWithTheirListedUIDPrecondition(t *testing.T) {
	t.Parallel()
	state := &drainServer{deleteStatus: http.StatusOK, listed: `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"work","namespace":"default","uid":"work-uid-1"},"spec":{"nodeName":"codex-node"},"status":{"phase":"Running"}}]}`}
	server := httptest.NewServer(state.handler(t))
	defer server.Close()
	if err := drainRuntime(server).Drain(context.Background(), "codex-node"); err != nil {
		t.Fatalf("Drain() = %v", err)
	}
	if got, _ := state.uid.Load().(string); state.deletes.Load() != 1 || got != "work-uid-1" {
		t.Fatalf("Pod DELETE submissions = %d with UID precondition %q, want 1 bound to the listed UID", state.deletes.Load(), got)
	}
}

func TestDrainDoesNotFailWhenAListedPodWasReplacedBeforeItsDelete(t *testing.T) {
	t.Parallel()
	// The precondition fails: the Pod at that name is no longer the listed
	// one. It is not deleted, and the next listing decides what remains.
	state := &drainServer{deleteStatus: http.StatusConflict, listed: `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"work","namespace":"default","uid":"work-uid-1"},"spec":{"nodeName":"codex-node"},"status":{"phase":"Running"}}]}`}
	server := httptest.NewServer(state.handler(t))
	defer server.Close()
	if err := drainRuntime(server).Drain(context.Background(), "codex-node"); err != nil {
		t.Fatalf("Drain() = %v, want the replaced Pod left to the next listing", err)
	}
	if state.deletes.Load() != 1 {
		t.Fatalf("Pod DELETE submissions = %d, want 1", state.deletes.Load())
	}
}

func TestDrainRefusesAPodListedWithoutAUID(t *testing.T) {
	t.Parallel()
	state := &drainServer{deleteStatus: http.StatusOK, listed: `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"work","namespace":"default"},"spec":{"nodeName":"codex-node"},"status":{"phase":"Running"}}]}`}
	server := httptest.NewServer(state.handler(t))
	defer server.Close()
	if err := drainRuntime(server).Drain(context.Background(), "codex-node"); err == nil {
		t.Fatal("Drain() accepted a Pod listed without a UID")
	}
	if state.deletes.Load() != 0 {
		t.Fatalf("Pod DELETE submissions = %d, want 0 without a UID to bind to", state.deletes.Load())
	}
}
