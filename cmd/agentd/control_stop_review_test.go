//go:build linux

package main

import (
	"context"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type reviewBlockingDownload struct {
	h       http.Header
	entered chan struct{}
	release chan struct{}
}

func (w *reviewBlockingDownload) Header() http.Header { return w.h }
func (w *reviewBlockingDownload) WriteHeader(int)     {}
func (w *reviewBlockingDownload) Write(b []byte) (int, error) {
	close(w.entered)
	<-w.release
	return len(b), nil
}
func TestReviewStopMustWaitForAlreadyAdmittedBundle(t *testing.T) {
	f := verifiedFixture(t)
	f.server.cfg.stopTimeout = 40 * time.Millisecond
	data := []byte("retained bundle")
	digest := wp.Hash(data)
	if e := f.server.store.Create("bundle-"+digest+".bundle", data); e != nil {
		t.Fatal(e)
	}
	f.server.sealed = &wp.SealedResult{Artifact: wp.Artifact{SHA256: digest, Size: int64(len(data))}}
	r := httptest.NewRequest("GET", "/v1/bundle/"+digest, nil)
	if e := f.signer.AuthorizeRequest(r, f.cfg.identity); e != nil {
		t.Fatal(e)
	}
	r.Header.Set(headerPodUID, f.cfg.podUID)
	r.Header.Set(headerJobUID, f.request.Binding.JobUID)
	w := &reviewBlockingDownload{h: make(http.Header), entered: make(chan struct{}), release: make(chan struct{})}
	finished := make(chan struct{})
	go func() { f.server.ServeHTTP(w, r); close(finished) }()
	select {
	case <-w.entered:
	case <-time.After(time.Second):
		t.Fatal("download did not enter")
	}
	defer func() { close(w.release); <-finished }()
	q := stopFor(f, 0)
	f.call(t, "POST", "/v1/stop", q, nil)
	got := waitStop(t, f, q)
	if got.State == wp.StopQuiescent {
		t.Fatal("QUIESCENT returned while admitted bundle export remains blocked in Write")
	}
}
func TestReviewStopMustRejectConflictingPendingReceipt(t *testing.T) {
	f := verifiedFixture(t)
	q := stopFor(f, 0)
	f.call(t, "POST", "/v1/stop", q, nil)
	if got := waitStop(t, f, q); got.State != wp.StopQuiescent {
		t.Fatal(got.State)
	}
	if e := f.server.store.Create("cancel.receipt.pending", []byte("conflicting pending receipt")); e != nil {
		t.Fatal(e)
	}
	if e := f.server.Close(); e != nil {
		t.Fatal(e)
	}
	opened, e := newControlServer(context.Background(), f.cfg)
	if e == nil {
		_ = opened.Close()
		t.Fatal("conflicting cancel.receipt.pending accepted alongside QUIESCENT receipt")
	}
}
