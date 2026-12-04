package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/workerartifact"
	"github.com/WilliamLi0623/agent-homelab/internal/workercontrol"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

func stopFor(f *controlFixture, previous int64) wp.StopRequest {
	return wp.StopRequest{Version: wp.Version, Binding: f.request.Binding, OperationID: "cancel-one", PreviousRevision: previous, Revision: previous + 1}
}
func readStop(t *testing.T, f *controlFixture, req wp.StopRequest) wp.StopReceipt {
	t.Helper()
	w := f.call(t, http.MethodGet, "/v1/cancellations/"+req.OperationID, nil, nil)
	var r wp.StopReceipt
	if w.Code != 200 && w.Code != 202 {
		t.Fatalf("stop read status=%d", w.Code)
	}
	if wp.DecodeCanonical(w.Body.Bytes(), &r) != nil || r.ValidateFor(req) != nil {
		t.Fatal("invalid stop receipt")
	}
	return r
}
func waitStop(t *testing.T, f *controlFixture, req wp.StopRequest) wp.StopReceipt {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		r := readStop(t, f, req)
		if r.State != wp.StopStopping {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatal("stop never finished")
		}
		time.Sleep(time.Millisecond)
	}
}
func TestStopBeforeDelayedInitialStartPermanentlyFencesStart(t *testing.T) {
	f := newControlFixture(t)
	q := stopFor(f, 0)
	w := f.call(t, http.MethodPost, "/v1/stop", q, nil)
	if w.Code != 200 && w.Code != 202 {
		t.Fatalf("stop status=%d", w.Code)
	}
	if got := f.call(t, http.MethodPost, "/v1/start", f.request, nil); got.Code != 409 {
		t.Fatalf("late initial start accepted: %d", got.Code)
	}
	if f.setups.Load() != 0 {
		t.Fatal("late start created a backend")
	}
	_ = waitStop(t, f, q)
}
func TestStopDoesNotClaimCloseAloneProvesQuiescence(t *testing.T) {
	f := newControlFixture(t)
	if w := f.call(t, http.MethodPost, "/v1/start", f.request, nil); w.Code != 200 {
		t.Fatal(w.Code)
	}
	q := stopFor(f, 1)
	w := f.call(t, http.MethodPost, "/v1/stop", q, nil)
	if w.Code != 200 && w.Code != 202 {
		t.Fatalf("stop status=%d", w.Code)
	}
	if r := waitStop(t, f, q); r.State != wp.StopUnknown {
		t.Fatalf("unverified fake backend Close authorized %s", r.State)
	}
}

func verifiedFixture(t *testing.T) *controlFixture {
	t.Helper()
	f := newControlFixture(t)
	// Deterministic fake backends contain no OS processes. Production never uses
	// this injected witness: its guard and actual descendants are tested below.
	f.server.cfg.quiesce = func(ctx context.Context, done <-chan struct{}) error {
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.cfg.quiesce = f.server.cfg.quiesce
	return f
}
func TestStopIdleAndSuccessfulWorkerPersistQuiescentReceipt(t *testing.T) {
	for _, started := range []bool{false, true} {
		t.Run(fmt.Sprint(started), func(t *testing.T) {
			f := verifiedFixture(t)
			previous := int64(0)
			if started {
				_ = receipt(t, f.call(t, "POST", "/v1/start", f.request, nil))
				previous = 1
			}
			q := stopFor(f, previous)
			w := f.call(t, "POST", "/v1/stop", q, nil)
			if w.Code != 202 {
				t.Fatalf("first stop=%d", w.Code)
			}
			first := waitStop(t, f, q)
			if first.State != wp.StopQuiescent {
				t.Fatalf("normal worker stop=%s", first.State)
			}
			if w = f.call(t, "POST", "/v1/stop", q, nil); w.Code != 200 {
				t.Fatal("same operation did not read its receipt")
			}
			changed := q
			changed.OperationID = "cancel-other"
			if w = f.call(t, "POST", "/v1/stop", changed, nil); w.Code != 409 {
				t.Fatal("different cancellation admitted")
			}
			if e := f.server.Close(); e != nil {
				t.Fatal(e)
			}
			var probes atomic.Int32
			f.cfg.quiesce = func(context.Context, <-chan struct{}) error { probes.Add(1); return nil }
			restarted, e := newControlServer(context.Background(), f.cfg)
			if e != nil {
				t.Fatal(e)
			}
			f.server = restarted
			t.Cleanup(func() { _ = restarted.Close() })
			if got := readStop(t, f, q); got != first {
				t.Fatal("restart changed receipt")
			}
			if probes.Load() != 0 {
				t.Fatal("restart repeated stop effect")
			}
			if w = f.call(t, "POST", "/v1/start", f.request, nil); w.Code != 409 {
				t.Fatal("restart reopened initial start")
			}
		})
	}
}
func TestStopWaitsForSetupAndRejectsItsLateSuccess(t *testing.T) {
	f := verifiedFixture(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan *httptest.ResponseRecorder, 1)
	f.server.cfg.factory = func(ctx context.Context, _ wp.TurnRequest) (controlBackend, error) {
		close(entered)
		<-release
		return f.backend, nil
	}
	go func() { done <- f.call(t, "POST", "/v1/start", f.request, nil) }()
	<-entered
	q := stopFor(f, 1)
	f.call(t, "POST", "/v1/stop", q, nil)
	if got := readStop(t, f, q); got.State != wp.StopStopping {
		t.Fatalf("setup still active but stop=%s", got.State)
	}
	close(release)
	r := receipt(t, <-done)
	if r.State != wp.Cancelled || r.CommitSHA != "" {
		t.Fatal("late setup/run success escaped cancellation fence")
	}
	if got := waitStop(t, f, q); got.State != wp.StopQuiescent {
		t.Fatal(got.State)
	}
}
func TestStopDuringSealWaitsForExporterAndFencesLateSeal(t *testing.T) {
	f := verifiedFixture(t)
	_ = receipt(t, f.call(t, "POST", "/v1/start", f.request, nil))
	entered := make(chan struct{})
	release := make(chan struct{})
	f.server.cfg.export = func(ctx context.Context, a wp.Artifact) (wp.Artifact, error) {
		close(entered)
		<-release
		return a, nil
	}
	seal := wp.SealRequest{Version: 1, Binding: f.request.Binding, Revision: 1, TurnID: f.request.OperationID, OperationID: "seal-one"}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.call(t, "POST", "/v1/seal", seal, nil) }()
	<-entered
	q := stopFor(f, 1)
	f.call(t, "POST", "/v1/stop", q, nil)
	if got := readStop(t, f, q); got.State != wp.StopStopping {
		t.Fatal("active exporter called quiescent")
	}
	close(release)
	if w := <-done; w.Code != 409 {
		t.Fatalf("late seal status=%d", w.Code)
	}
	if got := waitStop(t, f, q); got.State != wp.StopQuiescent {
		t.Fatal(got.State)
	}
	if _, e := f.server.store.Read("seal.receipt", wp.MaxMetadata); !errors.Is(e, workerartifact.ErrMissing) {
		t.Fatal("cancelled export persisted success")
	}
}
func TestStopReceiptFailureAndRestartNeverRepeatStop(t *testing.T) {
	f := verifiedFixture(t)
	var probes atomic.Int32
	f.server.cfg.quiesce = func(ctx context.Context, done <-chan struct{}) error { probes.Add(1); <-done; return nil }
	if e := os.WriteFile(filepath.Join(f.cfg.root, "cancel.receipt.pending"), []byte("reserved"), 0600); e != nil {
		t.Fatal(e)
	}
	q := stopFor(f, 0)
	f.call(t, "POST", "/v1/stop", q, nil)
	if got := waitStop(t, f, q); got.State != wp.StopUnknown {
		t.Fatal("receipt persistence failure returned success")
	}
	if e := f.server.Close(); e != nil {
		t.Fatal(e)
	}
	f.cfg.quiesce = f.server.cfg.quiesce
	restarted, e := newControlServer(context.Background(), f.cfg)
	if e != nil {
		t.Fatal(e)
	}
	f.server = restarted
	t.Cleanup(func() { _ = restarted.Close() })
	if got := readStop(t, f, q); got.State != wp.StopUnknown {
		t.Fatal(got.State)
	}
	f.call(t, "POST", "/v1/stop", q, nil)
	if probes.Load() != 1 {
		t.Fatal("unknown stop repeated")
	}
}
func TestStopAuthenticationAndInvalidIdentityPrecedeEffects(t *testing.T) {
	f := verifiedFixture(t)
	var probes atomic.Int32
	f.server.cfg.quiesce = func(context.Context, <-chan struct{}) error { probes.Add(1); return nil }
	q := stopFor(f, 0)
	for _, path := range []string{"/v1/stop", "/v1/cancellations/cancel-one"} {
		w := f.call(t, "POST", path, q, func(r *http.Request) { r.Header.Del(workercontrol.HeaderAuthorization); r.Body = unreadableBody{} })
		if w.Code != 401 {
			t.Fatal(w.Code)
		}
	}
	bad := q
	bad.Binding.PodUID = "wrong-pod"
	if w := f.call(t, "POST", "/v1/stop", bad, nil); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if probes.Load() != 0 {
		t.Fatal("refused stop reached process boundary")
	}
	names, e := f.server.store.Names()
	if e != nil || len(names) != 0 {
		t.Fatal("refused stop wrote journal")
	}
}

func TestStopRecoveryRejectsOrphanedReceiptIntent(t *testing.T) {
	f := newControlFixture(t)
	if e := os.WriteFile(filepath.Join(f.cfg.root, "cancel.receipt.pending"), []byte("partial"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := f.server.Close(); e != nil {
		t.Fatal(e)
	}
	reopened, e := newControlServer(context.Background(), f.cfg)
	if e == nil {
		_ = reopened.Close()
		t.Fatal("orphan stop receipt opened a fresh execution server")
	}
}
func TestStopIntentFailureDoesNotInterruptOrClaimSuccess(t *testing.T) {
	f := verifiedFixture(t)
	var probes atomic.Int32
	f.server.cfg.quiesce = func(context.Context, <-chan struct{}) error { probes.Add(1); return nil }
	if e := os.WriteFile(filepath.Join(f.cfg.root, "cancel.intent.pending"), []byte("partial"), 0600); e != nil {
		t.Fatal(e)
	}
	q := stopFor(f, 0)
	if w := f.call(t, "POST", "/v1/stop", q, nil); w.Code != 503 {
		t.Fatalf("intent failure=%d", w.Code)
	}
	if probes.Load() != 0 || f.server.workCtx.Err() != nil {
		t.Fatal("failed durable intent performed cancellation")
	}
	if got := readStop(t, f, q); got.State != wp.StopUnknown {
		t.Fatal("failed durable intent claimed success")
	}
	if w := f.call(t, "POST", "/v1/start", f.request, nil); w.Code != 409 {
		t.Fatal("partial intent reopened work")
	}
}
