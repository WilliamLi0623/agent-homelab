package main

import (
	"context"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

const (
	// shutdownGracePeriod bounds how long a stop waits for in-flight requests
	// after the listener closes. Requests still running then (event streams,
	// a stalled exchange) are cut, as a client disconnect would cut them. An
	// accepted dispatch outlives that cut: storeCloseGracePeriod bounds it. One
	// that has not submitted its worker's clone ends when the stop begins.
	shutdownGracePeriod = 30 * time.Second
	// storeCloseGracePeriod bounds waiting for cut requests to return and for
	// the observation loop to end its pass before SQLite closes. Together the
	// two stay below systemd's default 90 s TimeoutStopSec.
	storeCloseGracePeriod = 30 * time.Second
)

type controllerRunOptions struct {
	listen   string
	database string
	// build assembles the handler. stopping ends when the stop begins, before
	// in-flight requests are waited for: nothing may start work after it that
	// could outlive the process.
	build           func(stopping context.Context, databasePath string) (http.Handler, func(), error)
	grace           time.Duration
	storeCloseGrace time.Duration
	ready           func(net.Addr) // test hook: called once the server is serving
}

// runController binds, assembles, serves and, on SIGTERM/SIGINT or when ctx
// ends, stops in this order: end the context given to build, so that a dispatch
// still queued for its worker's clone withdraws; close the listener and wait up
// to grace for in-flight requests (http.Server.Shutdown); cut the remaining connections;
// wait up to storeCloseGrace for their handlers to return; then cancel the
// observation loop through its runtime context, wait for it and close SQLite
// (closeStore). It adds no retry and no new durable step: a request or loop
// pass cut by the stop ends with the same durable record a crash would leave
// (its intent recorded, its outcome settled later by read-back), because the
// store is never closed while a handler still runs. If handlers do not return
// in time the store is left open and the process exits as a crash would.
//
// It returns the process exit code: 0 for a requested stop, 1 for a startup
// or serve failure or a stop that could not close the store.
func runController(parent context.Context, options controllerRunOptions) int {
	// Register before binding so a stop that arrives during startup is not
	// lost to the default (immediate termination) action.
	ctx, stopSignals := signal.NotifyContext(parent, syscall.SIGTERM, os.Interrupt)
	defer stopSignals()

	// Bind before assembly: a port in use or a bad address refuses startup
	// before SQLite, Session startup reconciliation or the observation loop.
	listener, err := net.Listen("tcp", options.listen)
	if err != nil {
		log.Printf("controller cannot listen: %v", err)
		return 1
	}
	log.Printf("controller listening on %s", listener.Addr())
	handler, closeStore, err := options.build(ctx, options.database)
	if err != nil {
		_ = listener.Close()
		log.Printf("controller startup refused: %v", err)
		return 1
	}

	inFlight := &requestTracker{}
	server := &http.Server{Handler: inFlight.wrap(handler), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
	// SSE owns its response lifetime; request headers/body and idle connections
	// remain bounded without a global write deadline cutting an event stream.
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	if options.ready != nil {
		options.ready(listener.Addr())
	}

	code := 0
	select {
	case <-ctx.Done():
		log.Printf("controller stopping: closing the listener and waiting up to %s for in-flight requests", options.grace)
	case err := <-served:
		log.Printf("controller server stopped: %v", err)
		code = 1
	}
	// A second signal now takes the default action. This also ends ctx when the
	// server stopped by itself.
	stopSignals()

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), options.grace)
	err = server.Shutdown(shutdownCtx)
	cancelShutdown()
	if err != nil {
		log.Printf("controller stop: grace period ended with requests in flight; cutting their connections (their outcomes are settled by read-back)")
		_ = server.Close()
	}

	deadline := time.Now().Add(options.storeCloseGrace)
	if !inFlight.waitIdle(time.Until(deadline)) {
		log.Printf("controller stop: requests still running after %s; exiting without closing the store, as a crash would", options.storeCloseGrace)
		return 1
	}
	closed := make(chan struct{})
	go func() { closeStore(); close(closed) }()
	select {
	case <-closed:
		log.Printf("controller stopped")
	case <-time.After(time.Until(deadline)):
		log.Printf("controller stop: store close did not finish within %s; exiting", options.storeCloseGrace)
		return 1
	}
	return code
}

// requestTracker counts handlers still running, including ones whose
// connection http.Server.Close has already cut.
type requestTracker struct {
	mu     sync.Mutex
	active int
	idle   chan struct{}
}

func (t *requestTracker) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.mu.Lock()
		t.active++
		t.mu.Unlock()
		defer func() {
			t.mu.Lock()
			t.active--
			if t.active == 0 && t.idle != nil {
				close(t.idle)
				t.idle = nil
			}
			t.mu.Unlock()
		}()
		next.ServeHTTP(w, r)
	})
}

// waitIdle reports whether no handler is running, waiting up to timeout.
func (t *requestTracker) waitIdle(timeout time.Duration) bool {
	t.mu.Lock()
	if t.active == 0 {
		t.mu.Unlock()
		return true
	}
	if t.idle == nil {
		t.idle = make(chan struct{})
	}
	idle := t.idle
	t.mu.Unlock()
	if timeout <= 0 {
		return false
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-idle:
		return true
	case <-timer.C:
		return false
	}
}
