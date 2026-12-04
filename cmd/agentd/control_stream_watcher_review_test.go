//go:build linux

package main

import (
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type reviewDeadlineLifetimeWriter struct {
	h                              http.Header
	watcherEntered, releaseWatcher chan struct{}
}

func (w *reviewDeadlineLifetimeWriter) Header() http.Header { return w.h }
func (w *reviewDeadlineLifetimeWriter) WriteHeader(int)     {}
func (w *reviewDeadlineLifetimeWriter) Write(b []byte) (int, error) {
	<-w.watcherEntered
	return len(b), nil
}
func (w *reviewDeadlineLifetimeWriter) SetWriteDeadline(d time.Time) error {
	if !d.IsZero() && time.Until(d) < time.Second {
		close(w.watcherEntered)
		<-w.releaseWatcher
	}
	return nil
}
func TestReviewBundleMustJoinDeadlineWatcherBeforeHandlerReturns(t *testing.T) {
	f := verifiedFixture(t)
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
	w := &reviewDeadlineLifetimeWriter{h: make(http.Header), watcherEntered: make(chan struct{}), releaseWatcher: make(chan struct{})}
	finished := make(chan struct{})
	go func() { f.server.ServeHTTP(w, r); close(finished) }()
	// Equivalent to the work-context cancellation performed by runStop.
	f.server.cancelWork()
	select {
	case <-w.watcherEntered:
	case <-time.After(time.Second):
		t.Fatal("watcher did not enter")
	}
	select {
	case <-finished:
		t.Error("ServeHTTP returned while deadline watcher still uses ResponseController")
	case <-time.After(40 * time.Millisecond):
	}
	close(w.releaseWatcher)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("handler did not finish")
	}
}
