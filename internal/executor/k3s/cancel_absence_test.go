package k3s

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func TestCancelMalformedReplyCannotMasqueradeAsNotFound(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"cancel-reply", "reconcile-read", "actual-404-control"} {
		t.Run(phase, func(t *testing.T) {
			f := newProtocolFixture(t)
			var deletes atomic.Int32
			var badRead atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodDelete {
					deletes.Add(1)
					if phase == "cancel-reply" {
						w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Success","details":{"name":"job","uid":"original-uid"},"HTTP 404":0,"HTTP 404":1}`))
						return
					}
					w.WriteHeader(500)
					w.Write([]byte(`{}`))
					return
				}
				if badRead.Load() {
					if phase == "actual-404-control" {
						writeNotFound(w, r)
						return
					}
					w.Write([]byte(`{"HTTP 404":0,"HTTP 404":1}`))
					return
				}
				w.Write([]byte(f.jobBody(nil)))
			}))
			defer server.Close()
			runtime := NewProductionKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "codex", Token: "synthetic", WorkerImage: "worker", ServiceAccount: "worker", HTTPClient: server.Client()})
			executor := New(runtime, f.db)
			ctx := context.Background()
			first := executor.Cancel(ctx, "job")
			before := f.handle(t)
			if !errors.Is(first, ErrUnknown) || !before.Unresolved() || before.OperationKind != store.ExecutionOperationCancel || before.OperationID == "" {
				t.Fatalf("uncertain DELETE must retain its CANCEL identity: first=%v handle=%+v", first, before)
			}
			if phase == "cancel-reply" {
				f.reopen(t)
				second := New(runtime, f.db).Cancel(ctx, "job")
				after := f.handle(t)
				if !errors.Is(first, ErrUnknown) || !before.Unresolved() || before.OperationKind != store.ExecutionOperationCancel || !errors.Is(second, ErrUnknownUnresolved) || after != before || deletes.Load() != 1 {
					t.Fatalf("unproven reply cleared CANCEL and allowed replay: first=%v second=%v before=%s/%s after=%s/%s DELETEs=%d", first, second, before.State, before.OperationKind, after.State, after.OperationKind, deletes.Load())
				}
				return
			}
			f.reopen(t)
			badRead.Store(true)
			_, err := New(runtime, f.db).Reconcile(ctx, f.attempt)
			f.reopen(t)
			after := f.handle(t)
			if phase == "actual-404-control" {
				if err != nil || after.Unresolved() || after.State != string(HandleCancelled) || deletes.Load() != 1 {
					t.Fatalf("genuine absence control failed: err=%v state=%s/%s DELETEs=%d", err, after.State, after.OperationKind, deletes.Load())
				}
				return
			}
			badRead.Store(false)
			second := New(runtime, f.db).Cancel(ctx, "job")
			if err == nil || after != before || !errors.Is(second, ErrUnknownUnresolved) || deletes.Load() != 1 {
				t.Fatalf("malformed HTTP200 settled CANCEL without absence: reconcile=%v second=%v before=%s/%s after=%s/%s DELETEs=%d", err, second, before.State, before.OperationKind, after.State, after.OperationKind, deletes.Load())
			}
		})
	}
}
