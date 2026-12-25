package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// shutdownFixture runs runController in-process on a loopback port with the
// real (archival-test) assembly, plus two test routes: /test/slow blocks until
// released and /test/stream holds an event-stream-like response open until
// its request context ends.
type shutdownFixture struct {
	addr          string
	exit          chan int
	slowStarted   chan struct{}
	releaseSlow   chan struct{}
	streamStarted chan struct{}
	storeClosed   atomic.Bool
	slowReturned  atomic.Bool
	closedAfter   atomic.Bool // the store closed only after /test/slow returned
}

func startShutdownFixture(t *testing.T, ctx context.Context, grace time.Duration) *shutdownFixture {
	t.Helper()
	setControllerEnvironment(t)
	f := &shutdownFixture{exit: make(chan int, 1), slowStarted: make(chan struct{}), releaseSlow: make(chan struct{}), streamStarted: make(chan struct{})}
	var startOnce, streamOnce sync.Once
	build := func(_ context.Context, database string) (http.Handler, func(), error) {
		handler, closeStore, err := newTestHandlerFromEnvironment(t, database)
		if err != nil {
			return nil, nil, err
		}
		mux := http.NewServeMux()
		mux.Handle("/", handler)
		mux.HandleFunc("/test/slow", func(w http.ResponseWriter, r *http.Request) {
			startOnce.Do(func() { close(f.slowStarted) })
			<-f.releaseSlow
			_, _ = io.WriteString(w, "finished")
			f.slowReturned.Store(true)
		})
		mux.HandleFunc("/test/stream", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			streamOnce.Do(func() { close(f.streamStarted) })
			<-r.Context().Done()
		})
		return mux, func() {
			f.closedAfter.Store(f.slowReturned.Load())
			closeStore()
			f.storeClosed.Store(true)
		}, nil
	}
	ready := make(chan string, 1)
	go func() {
		f.exit <- runController(ctx, controllerRunOptions{
			listen:          "127.0.0.1:0",
			database:        filepath.Join(t.TempDir(), "controller.sqlite"),
			build:           build,
			grace:           grace,
			storeCloseGrace: 10 * time.Second,
			ready:           func(addr net.Addr) { ready <- addr.String() },
		})
	}()
	select {
	case f.addr = <-ready:
	case code := <-f.exit:
		t.Fatalf("controller exited before serving: %d", code)
	case <-time.After(30 * time.Second):
		t.Fatal("controller did not start")
	}
	return f
}

func (f *shutdownFixture) waitExit(t *testing.T, within time.Duration) int {
	t.Helper()
	select {
	case code := <-f.exit:
		return code
	case <-time.After(within):
		t.Fatalf("controller did not exit within %s", within)
		return -1
	}
}

func TestControllerShutdownLetsInFlightRequestFinishThenClosesStore(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	f := startShutdownFixture(t, ctx, 20*time.Second)
	type result struct {
		body string
		err  error
	}
	response := make(chan result, 1)
	go func() {
		resp, err := http.Get("http://" + f.addr + "/test/slow")
		if err != nil {
			response <- result{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		response <- result{string(body), err}
	}()
	<-f.slowStarted
	stop() // the signal path: runController's context ends

	// New connections are refused while the in-flight request still runs.
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", f.addr, 200*time.Millisecond)
		if err != nil {
			break
		}
		conn.Close()
		if time.Now().After(deadline) {
			t.Fatal("listener still accepting after shutdown began")
		}
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case code := <-f.exit:
		t.Fatalf("controller exited (%d) while a request was in flight within the grace period", code)
	case <-time.After(300 * time.Millisecond):
	}
	if f.storeClosed.Load() {
		t.Fatal("store closed under an in-flight request")
	}
	close(f.releaseSlow)
	got := <-response
	if got.err != nil || got.body != "finished" {
		t.Fatalf("in-flight request = %q, %v; want it to finish", got.body, got.err)
	}
	if code := f.waitExit(t, 15*time.Second); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if !f.storeClosed.Load() || !f.closedAfter.Load() {
		t.Fatalf("store closed=%v after request=%v", f.storeClosed.Load(), f.closedAfter.Load())
	}
}

func TestControllerShutdownCutsLongLivedStreamAfterGrace(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	const grace = 300 * time.Millisecond
	f := startShutdownFixture(t, ctx, grace)
	resp, err := http.Get("http://" + f.addr + "/test/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	<-f.streamStarted
	began := time.Now()
	stop()
	if code := f.waitExit(t, grace+10*time.Second); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if elapsed := time.Since(began); elapsed > grace+5*time.Second {
		t.Fatalf("stream held shutdown for %s (grace %s)", elapsed, grace)
	}
	if !f.storeClosed.Load() {
		t.Fatal("store not closed after the stream was cut")
	}
	// The cut stream ends (error or EOF) instead of hanging the client.
	_, _ = io.ReadAll(resp.Body)
}

// The context given to the assembly ends when the stop begins, while in-flight
// requests are still waited for, so a queued dispatch among them can withdraw.
func TestControllerStopEndsAssemblyContextBeforeWaitingForRequests(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	started, ready, exit := make(chan struct{}), make(chan string, 1), make(chan int, 1)
	var early atomic.Bool
	go func() {
		exit <- runController(ctx, controllerRunOptions{
			listen: "127.0.0.1:0",
			build: func(stopping context.Context, _ string) (http.Handler, func(), error) {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					early.Store(stopping.Err() != nil)
					close(started)
					select {
					case <-stopping.Done():
						_, _ = io.WriteString(w, "withdrawn")
					case <-r.Context().Done():
					}
				}), func() {}, nil
			},
			grace:           10 * time.Second,
			storeCloseGrace: 10 * time.Second,
			ready:           func(addr net.Addr) { ready <- addr.String() },
		})
	}()
	body := make(chan string, 1)
	addr := <-ready
	go func() {
		resp, err := http.Get("http://" + addr + "/")
		if err != nil {
			body <- err.Error()
			return
		}
		defer resp.Body.Close()
		got, _ := io.ReadAll(resp.Body)
		body <- string(got)
	}()
	<-started
	stop()
	if got := <-body; got != "withdrawn" || early.Load() {
		t.Fatalf("in-flight request = %q, context ended before the stop = %v", got, early.Load())
	}
	if code := <-exit; code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
}

// The assembly hands that context to the dispatcher: a stopping Controller
// refuses a dispatch without asking Proxmox for anything.
func TestStoppingControllerDispatchReachesNoProxmox(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the environment assembly's owned-file checks require Linux")
	}
	for _, stopped := range []bool{false, true} {
		var requests atomic.Int32
		proxmox := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(proxmox.Close)
		setControllerEnvironment(t)
		t.Setenv("PROXMOX_BASE_URL", proxmox.URL)
		fixedWorkerEnvironment(t)
		token := writerPrincipal(t, "attempt-write", "dispatch")
		stopping, stop := context.WithCancel(context.Background())
		t.Cleanup(stop)
		assembly := legacyControllerTestAssembly()
		assembly.stopping = stopping
		handler, closeStore, err := newHandlerFromEnvironmentWithLock(filepath.Join(t.TempDir(), "controller.sqlite"), func(string) error { return nil }, assembly)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(closeStore)
		post := func(path, body string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			return w
		}
		var created struct{ Task struct{ ID string } }
		if w := submitTask(handler, token); w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &created) != nil || created.Task.ID == "" {
			t.Fatalf("create task = %d %s", w.Code, w.Body.String())
		}
		var started struct{ Attempt struct{ ID string } }
		if w := post("/v1/tasks/"+created.Task.ID+"/attempts", `{"profile":"worker"}`); w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &started) != nil {
			t.Fatalf("start attempt = %d %s", w.Code, w.Body.String())
		}
		if stopped {
			stop()
		}
		if w := post("/v1/tasks/"+created.Task.ID+"/dispatch", `{"attempt_id":"`+started.Attempt.ID+`","prompt":"work","validation_command":["true"]}`); w.Code != http.StatusConflict {
			t.Fatalf("dispatch = %d %s", w.Code, w.Body.String())
		}
		if got := requests.Load(); (got == 0) != stopped {
			t.Fatalf("stopped=%v: Proxmox requests = %d", stopped, got)
		}
	}
}

// F6: the listener is bound before the assembly runs (SQLite, Session
// startup, observation loop); a bind failure assembles nothing.
func TestControllerBindFailureAssemblesNothing(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	built := false
	logs := captureLog(t)
	code := runController(context.Background(), controllerRunOptions{
		listen:   occupied.Addr().String(),
		database: filepath.Join(t.TempDir(), "controller.sqlite"),
		build: func(context.Context, string) (http.Handler, func(), error) {
			built = true
			return nil, nil, errors.New("must not build")
		},
		grace:           time.Second,
		storeCloseGrace: time.Second,
	})
	if code == 0 || built {
		t.Fatalf("bind failure: exit=%d built=%v", code, built)
	}
	if strings.Contains(logs.String(), "controller listening") {
		t.Fatalf("listening logged without a bound socket: %s", logs.String())
	}
}

func TestControllerLogsListeningAfterBindAndBeforeAssembly(t *testing.T) {
	logs := captureLog(t)
	var sawListening bool
	code := runController(context.Background(), controllerRunOptions{
		listen:   "127.0.0.1:0",
		database: filepath.Join(t.TempDir(), "controller.sqlite"),
		build: func(context.Context, string) (http.Handler, func(), error) {
			sawListening = strings.Contains(logs.String(), "controller listening on 127.0.0.1:")
			return nil, nil, errors.New("assembly refused")
		},
		grace:           time.Second,
		storeCloseGrace: time.Second,
	})
	if code == 0 || !sawListening {
		t.Fatalf("exit=%d listening-before-assembly=%v; logs=%s", code, sawListening, logs.String())
	}
}
