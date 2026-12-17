package k3s

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProductionReadsRejectForeignFrozenRoute(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"observe", "collect"} {
		for _, variant := range []string{"valid", "foreign", "missing"} {
			t.Run(method+"/"+variant, func(t *testing.T) {
				f := newProtocolFixture(t)
				labels := routeLabels(frozenTestRoute())
				labels["task_id"] = f.task
				labels["attempt_id"] = f.attempt
				labels["executor"] = executorName
				if variant == "foreign" {
					labels[routeLabelPrefix+"fingerprint"] = "foreign-fingerprint"
				}
				if variant == "missing" {
					delete(labels, routeLabelPrefix+"fingerprint")
				}
				job := mustJSONValue(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{"name": "job", "uid": "original-uid", "labels": labels}, "status": map[string]int{"succeeded": 1}})
				var resultReads atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet {
						t.Errorf("unexpected mutation %s", r.Method)
						w.WriteHeader(500)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					switch {
					case strings.HasSuffix(r.URL.Path, "/result"):
						resultReads.Add(1)
						w.Write([]byte(`{"thread_id":"thread","events":["done"],"commit_sha":"0123456789abcdef0123456789abcdef01234567"}`))
					case strings.HasSuffix(r.URL.Path, "/pods"):
						w.Write([]byte(podListBody(f)))
					default:
						w.Write([]byte(job))
					}
				}))
				defer server.Close()
				f.reopen(t)
				before := f.handle(t)
				runtime := NewProductionKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "codex", Token: "synthetic", WorkerImage: "worker", ServiceAccount: "worker", HTTPClient: server.Client()})
				executor := New(runtime, f.db)
				var err error
				if method == "observe" {
					_, err = executor.Observe(context.Background(), f.attempt)
				} else {
					_, err = executor.CollectResult(context.Background(), "job")
				}
				f.reopen(t)
				after := f.handle(t)
				if variant == "valid" {
					if err != nil {
						t.Fatal(err)
					}
					if after.State != string(HandleSucceeded) {
						t.Fatalf("matching route state = %s", after.State)
					}
					wantReads := int32(0)
					if method == "collect" {
						wantReads = 1
					}
					if resultReads.Load() != wantReads {
						t.Fatalf("matching route reads = %d, want %d", resultReads.Load(), wantReads)
					}
					return
				}
				if err == nil || after != before || resultReads.Load() != 0 {
					t.Fatalf("foreign route accepted: method=%s variant=%s err=%v handle=%s -> %s resultReads=%d", method, variant, err, before.State, after.State, resultReads.Load())
				}
			})
		}
	}
}
