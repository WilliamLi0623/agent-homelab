package k3s

import (
	"context"
	"errors"
	"fmt"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestConflictRequiresTransportStatus(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"", "HTTP 409"} {
		for _, code := range []int{200, 307, 403, 404, 409, 500} {
			t.Run(fmt.Sprintf("%d/%s", code, text), func(t *testing.T) {
				err := (&KubernetesRuntime{}).statusError(code, []byte(text), "")
				if isConflict(err) != (code == http.StatusConflict) {
					t.Fatalf("status %d: %v", code, err)
				}
			})
		}
		for _, err := range []error{errors.New(text), fmt.Errorf("%w: %s", ErrUnknown, text)} {
			if isConflict(err) {
				t.Errorf("text proved conflict: %v", err)
			}
		}
	}
}

func TestUntypedRuntimeErrorCannotClearIntent(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"", "HTTP 403", "HTTP 404", "HTTP 409"} {
		t.Run("create/"+text, func(t *testing.T) {
			f := newProtocolFixture(t)
			request := f.createFixture(t)
			runtime := &fakeRuntime{createErr: errors.New(text)}
			_, first := New(runtime, f.db).CreateJob(context.Background(), request)
			before, err := f.db.GetExecutionHandle(context.Background(), request.AttemptID)
			if !errors.Is(first, ErrUnknown) || err != nil || !before.Unresolved() {
				t.Fatalf("untyped creation error cleared intent: %v %+v %v", first, before, err)
			}
			f.reopen(t)
			_, second := New(runtime, f.db).CreateJob(context.Background(), request)
			after, _ := f.db.GetExecutionHandle(context.Background(), request.AttemptID)
			if !errors.Is(second, ErrUnknownUnresolved) || after != before {
				t.Fatalf("reopen lost creation fence: %v %+v", second, after)
			}
		})
		t.Run("mutation/"+text, func(t *testing.T) {
			f := newProtocolFixture(t)
			calls := 0
			operation := func(store.ExecutionHandle, map[string]string) error { calls++; return errors.New(text) }
			first := New(nil, f.db).mutate(context.Background(), "job", store.ExecutionOperationCancel, operation)
			before := f.handle(t)
			if !errors.Is(first, ErrUnknown) || !before.Unresolved() {
				t.Fatalf("untyped mutation error cleared intent: %v %+v", first, before)
			}
			f.reopen(t)
			second := New(nil, f.db).mutate(context.Background(), "job", store.ExecutionOperationCancel, operation)
			if !errors.Is(second, ErrUnknownUnresolved) || f.handle(t) != before || calls != 1 {
				t.Fatalf("replayed untyped mutation: %v calls=%d", second, calls)
			}
		})
	}
}

func TestTypedStatusAloneAuthorizesIntentClearance(t *testing.T) {
	t.Parallel()
	for _, code := range []int{307, 403, 404, 409, 500, 503} {
		for _, body := range []string{"", "HTTP 403 HTTP 404 HTTP 409"} {
			t.Run(fmt.Sprintf("%d/%s", code, body), func(t *testing.T) {
				err := (&KubernetesRuntime{}).statusError(code, []byte(body), "")
				refused := code >= 400 && code < 500
				// A 404 whose body is not the API server's NotFound Status for a
				// named object is a refusal, never absence evidence.
				if definitiveRefusal(err) != refused || isNotFound(err) || httpStatus(err) != code {
					t.Fatalf("incorrect typed conversion: %v", err)
				}
				if definitiveRefusal(fmt.Errorf("%w: %w", ErrUnknown, err)) {
					t.Fatal("UNKNOWN must dominate status")
				}
				f := newProtocolFixture(t)
				got := New(nil, f.db).mutate(context.Background(), "job", store.ExecutionOperationCancel, func(store.ExecutionHandle, map[string]string) error { return err })
				before := f.handle(t)
				if refused {
					if before.Unresolved() || got != err {
						t.Fatalf("refusal control: got=%v handle=%+v", got, before)
					}
				} else if !before.Unresolved() || !errors.Is(got, ErrUnknown) {
					t.Fatalf("unproven status cleared intent: %v %+v", got, before)
				}
			})
		}
	}
}

func TestDrainUnprovenReplyCannotMasqueradeAsConflict(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"", `{"HTTP 409":0,"HTTP 409":1}`} {
		t.Run(body, func(t *testing.T) {
			state := &drainServer{deleteStatus: 200, listed: `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"work","namespace":"default","uid":"work-uid-1"},"spec":{"nodeName":"codex-node"},"status":{"phase":"Running"}}]}`}
			handler := state.handler(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					state.deletes.Add(1)
					state.gone.Store(true)
					fmt.Fprint(w, body)
					return
				}
				handler.ServeHTTP(w, r)
			}))
			defer server.Close()
			err := drainRuntime(server).Drain(context.Background(), "codex-node")
			if !errors.Is(err, ErrUnknown) || state.deletes.Load() != 1 {
				t.Fatalf("unproven DELETE acknowledged as conflict: %v deletes=%d", err, state.deletes.Load())
			}
		})
	}
}
