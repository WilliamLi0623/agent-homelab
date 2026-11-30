package safehttp

import (
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestNoRedirectPreservesCallerClientAndSettings(t *testing.T) {
	var hits, hookCalls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	injected := &http.Client{Timeout: 7 * time.Second, Transport: transport, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { hookCalls.Add(1); return nil }}
	client := NoRedirect(injected)
	if client == injected || client.Transport != transport || client.Jar != jar || client.Timeout != injected.Timeout {
		t.Fatal("NoRedirect must copy the client and retain transport, jar and timeout")
	}
	response, err := client.Get(origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusTemporaryRedirect || hits.Load() != 0 || hookCalls.Load() != 0 {
		t.Fatalf("status=%d target=%d injected-hook=%d", response.StatusCode, hits.Load(), hookCalls.Load())
	}
	if injected.CheckRedirect(&http.Request{}, nil) != nil || hookCalls.Load() != 1 || injected.Transport != transport || injected.Jar != jar || injected.Timeout != 7*time.Second {
		t.Fatal("the caller's original client or redirect hook was modified")
	}
	if nilClient := NoRedirect(nil); nilClient.CheckRedirect == nil || nilClient.CheckRedirect(&http.Request{}, nil) != http.ErrUseLastResponse {
		t.Fatal("a nil client must still refuse redirects")
	}
}
