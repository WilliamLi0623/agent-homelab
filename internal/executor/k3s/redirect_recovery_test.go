package k3s

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestFreshNativeProductionRedirectRetainsOneCancelIntent(t *testing.T) {
	t.Parallel()
	for _, code := range []int{301, 302, 307, 308} {
		for _, final := range []int{200, 403} {
			t.Run(http.StatusText(code)+"/"+http.StatusText(final), func(t *testing.T) {
				f := newProtocolFixture(t)
				var submits, redirected atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if r.URL.Path == "/redirected" {
						redirected.Add(1)
					}
					if r.Method == http.MethodGet {
						w.Write([]byte(f.jobBody(nil)))
						return
					}
					if r.Method != http.MethodDelete {
						t.Errorf("unexpected method %s", r.Method)
						w.WriteHeader(500)
						return
					}
					submits.Add(1)
					if r.URL.Path != "/redirected" {
						w.Header().Set("Location", "/redirected")
						w.WriteHeader(code)
						w.Write([]byte(`{}`))
						return
					}
					w.WriteHeader(final)
					if final == 200 {
						w.Write([]byte(statusSuccess("job", "original-uid")))
					} else {
						w.Write([]byte(`{}`))
					}
				}))
				defer server.Close()
				config := KubernetesConfig{BaseURL: server.URL, Namespace: "codex", Token: "synthetic", WorkerImage: "worker", ServiceAccount: "worker", HTTPClient: server.Client()}
				first := New(NewProductionKubernetesRuntime(config), f.db).Cancel(context.Background(), "job")
				h := f.handle(t)
				f.reopen(t)
				second := New(NewProductionKubernetesRuntime(config), f.db).Cancel(context.Background(), "job")
				after := f.handle(t)
				if !errors.Is(first, ErrUnknown) || !errors.Is(second, ErrUnknownUnresolved) || submits.Load() != 1 || redirected.Load() != 0 || !h.Unresolved() || h != after {
					t.Fatalf("redirect violated one-submission/unknown fence: first=%v second=%v DELETEs=%d before=%s/%s after=%s/%s", first, second, submits.Load(), h.State, h.OperationKind, after.State, after.OperationKind)
				}
			})
		}
	}
}
