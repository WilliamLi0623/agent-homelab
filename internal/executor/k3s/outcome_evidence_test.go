package k3s

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

// deliveryWorker is the worker of one attempt whose first turn succeeded. post
// answers a message POST, by default with a lost reply; operation answers the
// later read of that operation.
type deliveryWorker struct {
	*stopPlatform
	posts, reads int
	message      wp.TurnRequest
	post         func(*http.Request) (*http.Response, error)
	operation    func(wp.TurnRequest) (*http.Response, error)
}

func (w *deliveryWorker) roundTrip(r *http.Request) (*http.Response, error) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/v1/messages"):
		w.posts++
		if err := json.NewDecoder(r.Body).Decode(&w.message); err != nil {
			return nil, err
		}
		return w.post(r)
	case strings.Contains(r.URL.Path, "/v1/operations/"):
		w.reads++
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/"+w.message.OperationID) {
			return nil, errors.New("unexpected operation read")
		}
		return w.operation(w.message)
	}
	return w.stopPlatform.roundTrip(r)
}

func turnReceipt(request wp.TurnRequest, state string) wp.TurnReceipt {
	receipt := wp.TurnReceipt{Version: wp.Version, Binding: request.Binding, OperationID: request.OperationID, Revision: request.Revision, State: state}
	if state == wp.Succeeded {
		zero := 0
		receipt.ThreadID, receipt.CommitSHA, receipt.ValidationExitCode = "thread-one", strings.Repeat("d", 40), &zero
	}
	return receipt
}

func receiptReply(receipt wp.TurnReceipt) (*http.Response, error) {
	raw, err := json.Marshal(receipt)
	return ambiguousReply(200, string(raw)), err
}

func newDeliveryWorker(t *testing.T) (*Executor, *store.Store, store.ExecutionInput, *deliveryWorker) {
	t.Helper()
	c, db, _, platform := stopFixture(t, true)
	turn, _, err := db.BeginInitialTurn(context.Background(), platform.input.Spec.TaskID, platform.input.Spec.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.SettleExecutionTurn(context.Background(), turnReceipt(turn.Request, wp.Succeeded)); err != nil {
		t.Fatal(err)
	}
	w := &deliveryWorker{stopPlatform: platform, post: func(*http.Request) (*http.Response, error) { return nil, errors.New("synthetic lost reply") }}
	w.operation = func(request wp.TurnRequest) (*http.Response, error) {
		return receiptReply(turnReceipt(request, wp.Running))
	}
	c.runtime.config.HTTPClient.Transport = roundTripFunc(w.roundTrip)
	e, err := NewControlled(c.runtime, db, c)
	if err != nil {
		t.Fatal(err)
	}
	return e, db, platform.input, w
}

// The worker answers a message only when its whole turn has ended, so a turn
// longer than the request bound loses the reply of an accepted message.
func TestMessageOutlastingTheRequestIsDeliveredByReadback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		prepare func(*testing.T, *store.Store, *deliveryWorker) context.Context
		turn    string
	}{
		"turn-longer-than-the-request": {func(_ *testing.T, _ *store.Store, w *deliveryWorker) context.Context {
			w.post = func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() }
			return ctx
		}, wp.Running},
		"finished-before-the-readback": {func(_ *testing.T, _ *store.Store, w *deliveryWorker) context.Context {
			w.operation = func(request wp.TurnRequest) (*http.Response, error) {
				return receiptReply(turnReceipt(request, wp.Succeeded))
			}
			return ctx
		}, wp.Succeeded},
		"caller-gone": {func(_ *testing.T, _ *store.Store, w *deliveryWorker) context.Context {
			caller, cancel := context.WithCancel(ctx)
			w.post = func(*http.Request) (*http.Response, error) { cancel(); return nil, caller.Err() }
			return caller
		}, wp.Running},
		// The observation loop settles the same turn while this call reads it.
		"settled-by-the-observer": {func(t *testing.T, db *store.Store, w *deliveryWorker) context.Context {
			w.operation = func(request wp.TurnRequest) (*http.Response, error) {
				if err := db.SettleExecutionTurn(ctx, turnReceipt(request, wp.Succeeded)); err != nil {
					t.Error(err)
				}
				return receiptReply(turnReceipt(request, wp.Running))
			}
			return ctx
		}, wp.Succeeded},
		// The same, but the read itself yields no receipt.
		"settled-by-the-observer-and-unreadable": {func(t *testing.T, db *store.Store, w *deliveryWorker) context.Context {
			w.operation = func(request wp.TurnRequest) (*http.Response, error) {
				if err := db.SettleExecutionTurn(ctx, turnReceipt(request, wp.Succeeded)); err != nil {
					t.Error(err)
				}
				return nil, errors.New("synthetic failed read")
			}
			return ctx
		}, wp.Succeeded},
		"settled-by-the-observer-and-not-found": {func(t *testing.T, db *store.Store, w *deliveryWorker) context.Context {
			w.operation = func(request wp.TurnRequest) (*http.Response, error) {
				if err := db.SettleExecutionTurn(ctx, turnReceipt(request, wp.Succeeded)); err != nil {
					t.Error(err)
				}
				return ambiguousReply(404, `{"error":"operation not found"}`), nil
			}
			return ctx
		}, wp.Succeeded},
		// A reply arrived, but it is no receipt of this operation.
		"foreign-reply": {func(_ *testing.T, _ *store.Store, w *deliveryWorker) context.Context {
			w.post = func(*http.Request) (*http.Response, error) {
				request := w.message
				request.OperationID = "turn-foreign"
				return receiptReply(turnReceipt(request, wp.Succeeded))
			}
			return ctx
		}, wp.Running},
		"malformed-reply": {func(_ *testing.T, _ *store.Store, w *deliveryWorker) context.Context {
			w.post = func(*http.Request) (*http.Response, error) { return ambiguousReply(200, `{`), nil }
			return ctx
		}, wp.Running},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, db, in, w := newDeliveryWorker(t)
			caller := tc.prepare(t, db, w)
			for range 2 {
				got, _, err := db.DeliverContinuation(caller, in.Spec.TaskID, in.Spec.AttemptID, "key", "continue", e.SendMessageForAttempt)
				if caller.Err() != nil {
					got, err = db.GetContinuation(ctx, got.ID)
					caller = ctx
				}
				if err != nil || got.State != store.ContinuationDelivered || got.ErrorSummary != "" {
					t.Fatalf("continuation = %+v, %v; want DELIVERED", got, err)
				}
			}
			turn, err := db.GetExecutionTurn(ctx, in.Spec.TaskID, in.Spec.AttemptID, 2)
			if err != nil || turn.State != tc.turn || w.posts != 1 || w.reads != 1 {
				t.Fatalf("turn=%+v err=%v POSTs=%d reads=%d; want %s, 1 and 1", turn, err, w.posts, w.reads, tc.turn)
			}
		})
	}
}

// A valid reply is the evidence itself. Reading the operation again could only
// lose it.
func TestMessageReceiptInTheReplyNeedsNoReadback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, db, in, w := newDeliveryWorker(t)
	w.post = func(*http.Request) (*http.Response, error) {
		return receiptReply(turnReceipt(w.message, wp.Succeeded))
	}
	w.operation = func(wp.TurnRequest) (*http.Response, error) { return nil, errors.New("synthetic failed read") }
	got, _, err := db.DeliverContinuation(ctx, in.Spec.TaskID, in.Spec.AttemptID, "key", "continue", e.SendMessageForAttempt)
	if err != nil || got.State != store.ContinuationDelivered || w.posts != 1 || w.reads != 0 {
		t.Fatalf("continuation = %+v, %v with %d POSTs and %d reads; want DELIVERED, 1 and 0", got, err, w.posts, w.reads)
	}
	if turn, err := db.GetExecutionTurn(ctx, in.Spec.TaskID, in.Spec.AttemptID, 2); err != nil || turn.State != wp.Succeeded {
		t.Fatalf("turn=%+v err=%v; want SUCCEEDED", turn, err)
	}
}

// Settling outlives the caller but not without end: a ledger whose only
// connection stays busy must release the call, with the outcome unknown.
func TestMessageSettlementIsBoundedWhenTheLedgerIsStuck(t *testing.T) {
	t.Parallel()
	e, db, in, w := newDeliveryWorker(t)
	pool := (*sql.DB)(reflect.ValueOf(db).Elem().FieldByName("db").UnsafePointer())
	caller, cancel := context.WithCancel(context.Background())
	defer cancel()
	var held *sql.Conn
	w.post = func(*http.Request) (*http.Response, error) {
		var err error
		if held, err = pool.Conn(context.Background()); err != nil {
			t.Error(err)
		}
		cancel()
		return receiptReply(turnReceipt(w.message, wp.Succeeded))
	}
	done := make(chan error, 1)
	go func() { done <- e.SendMessageForAttempt(caller, in.Spec.AttemptID, "continue") }()
	var err error
	bounded := true
	select {
	case err = <-done:
	case <-time.After(fenceTimeout + 20*time.Second):
		bounded = false
	}
	if held != nil {
		held.Close()
	}
	if !bounded {
		<-done
		t.Fatal("SendMessageForAttempt() was still waiting for the ledger after its bound")
	}
	if !errors.Is(err, store.ErrContinuationDeliveryUnknown) || w.posts != 1 {
		t.Fatalf("SendMessageForAttempt() = %v with %d POSTs, want an unknown delivery and 1", err, w.posts)
	}
}

func TestLostMessageReplyWithoutWorkerRecordStaysUnknown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, operation := range map[string]func(wp.TurnRequest) (*http.Response, error){
		"not-recorded": func(wp.TurnRequest) (*http.Response, error) {
			return ambiguousReply(404, `{"error":"operation not found"}`), nil
		},
		"unreadable": func(wp.TurnRequest) (*http.Response, error) { return nil, errors.New("synthetic failed read") },
		"foreign-operation": func(request wp.TurnRequest) (*http.Response, error) {
			request.OperationID = "turn-foreign"
			return receiptReply(turnReceipt(request, wp.Running))
		},
		"foreign-revision": func(request wp.TurnRequest) (*http.Response, error) {
			request.Revision--
			return receiptReply(turnReceipt(request, wp.Succeeded))
		},
		"worker-unknown": func(request wp.TurnRequest) (*http.Response, error) {
			receipt := turnReceipt(request, wp.Unknown)
			receipt.ErrorCode = "outcome_unknown"
			return receiptReply(receipt)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, db, in, w := newDeliveryWorker(t)
			w.operation = operation
			for range 2 {
				got, _, _ := db.DeliverContinuation(ctx, in.Spec.TaskID, in.Spec.AttemptID, "key", "continue", e.SendMessageForAttempt)
				if got.State != store.ContinuationUnknown {
					t.Fatalf("continuation = %+v, want UNKNOWN", got)
				}
			}
			h, err := db.GetExecutionHandle(ctx, in.Spec.AttemptID)
			if err != nil || !h.Unresolved() || w.posts != 1 {
				t.Fatalf("handle=%+v err=%v POSTs=%d; want an unresolved handle and 1", h, err, w.posts)
			}
		})
	}
}

// Nothing is submitted before the existence read of a creation has answered,
// so its failure clears the create intent instead of stranding the attempt.
func TestFailedExistenceReadBeforeCreateIsNotAnUnknownCreate(t *testing.T) {
	t.Parallel()
	for name, failure := range map[string]func() (*http.Response, error){
		"transport":    func() (*http.Response, error) { return nil, errors.New("synthetic connection reset") },
		"server-error": func() (*http.Response, error) { return ambiguousReply(500, `{}`), nil },
		"redirect":     func() (*http.Response, error) { return ambiguousReply(302, `{}`), nil },
		"malformed":    func() (*http.Response, error) { return ambiguousReply(200, `{`), nil },
		"forbidden":    func() (*http.Response, error) { return ambiguousReply(403, `{}`), nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := newProtocolFixture(t)
			request := f.createFixture(t)
			failing, posts := true, 0
			e := New(productionRuntime(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost {
					posts++
					return createdReply(t, r)
				}
				if failing {
					return failure()
				}
				return notFoundFor(r), nil
			}), f.db)
			_, err := e.CreateJob(ctx, request)
			if !errors.Is(err, ErrRejected) || errors.Is(err, ErrUnknown) || posts != 0 {
				t.Fatalf("CreateJob() = %v with %d POSTs, want ErrRejected without ErrUnknown and 0", err, posts)
			}
			if h, err := f.db.GetExecutionHandle(ctx, request.AttemptID); !errors.Is(err, store.ErrExecutionHandleNotFound) {
				t.Fatalf("handle = %+v, %v; want the create intent cleared", h, err)
			}
			failing = false
			if _, err = e.CreateJob(ctx, request); err != nil || posts != 1 {
				t.Fatalf("CreateJob() after the read recovered = %v with %d POSTs, want 1", err, posts)
			}
		})
	}
}

func TestCancellationAbsenceReadsALargeNamespace(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		size    int
		settled bool
	}{
		"at-the-list-bound":    {maxPodListReplyBytes, true},
		"above-the-list-bound": {maxPodListReplyBytes + 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			c, db, m, p := stopFixture(t)
			p.gone = true
			p.podList += strings.Repeat(" ", tc.size-len(p.podList))
			err := c.ReconcileMaintenance(context.Background(), m)
			after, readErr := db.GetCancellation(context.Background(), m.ID)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if (err == nil) != tc.settled || (after.State == "SETTLED") != tc.settled || p.posts != 0 {
				t.Fatalf("ReconcileMaintenance() = %v, state=%s stop POSTs=%d; want settled=%v and 0", err, after.State, p.posts, tc.settled)
			}
		})
	}
}
