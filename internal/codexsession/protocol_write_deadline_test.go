package codexsession

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

// blockedStdinClient returns a client whose App Server never drains stdin: the
// first write blocks until the peer reads or the stream is torn down.
func blockedStdinClient(t *testing.T) (client *ProtocolClient, stdinPeer *io.PipeReader) {
	t.Helper()
	stdinPeer, stdin := io.Pipe()
	stdout, output := io.Pipe()
	client = NewProtocolClient(stdout, stdin)
	t.Cleanup(func() {
		_ = stdinPeer.Close()
		_ = output.Close()
		_ = client.Close()
	})
	return client, stdinPeer
}

func waitCall(t *testing.T, done <-chan error, limit time.Duration, what string) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Fatalf("%s stayed blocked past its deadline", what)
		return nil
	}
}

// Review finding 04-05: Call acquired the write mutex and wrote before it
// reached the select on its context, so an App Server that stops draining
// stdin left the caller, and every later writer, blocked forever.
func TestProtocolClientCallHonorsDeadlineWhileWriterIsBlocked(t *testing.T) {
	client, stdinPeer := blockedStdinClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- client.Call(ctx, "account/login/start", map[string]string{"type": "chatgptDeviceCode"}, nil)
	}()
	err := waitCall(t, done, time.Second, "Call")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Call() error = %v, want the context deadline", err)
	}

	// Pending-call cleanup.
	client.mu.Lock()
	pending := len(client.pending)
	client.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending calls after the interrupted write = %d, want 0", pending)
	}

	// The stream state after an interrupted write is unknown, so it is
	// abandoned: nothing may be written to it again (no replay).
	select {
	case <-client.Done():
	case <-time.After(time.Second):
		t.Fatal("transport was not torn down after the interrupted write")
	}
	if err := client.Call(context.Background(), "thread/start", nil, nil); err == nil {
		t.Fatal("Call() on the abandoned stream succeeded")
	}
	received := make(chan []byte, 1)
	go func() {
		data, _ := io.ReadAll(stdinPeer)
		received <- data
	}()
	select {
	case data := <-received:
		if len(data) != 0 {
			t.Fatalf("peer received %q from an abandoned stream, want nothing", data)
		}
	case <-time.After(time.Second):
		t.Fatal("peer stdin was not closed after the interrupted write")
	}
}

func TestProtocolClientWriteAdmissionHonorsDeadlineBehindBlockedWriter(t *testing.T) {
	client, _ := blockedStdinClient(t)
	first := make(chan error, 1)
	go func() { first <- client.Call(context.Background(), "first", nil, nil) }()
	// Wait until the first call holds the write admission.
	deadline := time.Now().Add(time.Second)
	for {
		client.mu.Lock()
		held := len(client.pending) == 1
		client.mu.Unlock()
		if held {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first call did not start its write")
		}
		time.Sleep(time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	second := make(chan error, 1)
	go func() { second <- client.Call(ctx, "second", nil, nil) }()
	if err := waitCall(t, second, time.Second, "queued Call"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued Call() error = %v, want the context deadline", err)
	}
	// A caller that never wrote must not tear down the stream the first
	// call is still using.
	select {
	case <-client.Done():
		t.Fatal("a call that never reached the transport tore the stream down")
	default:
	}
	select {
	case err := <-first:
		t.Fatalf("first call returned early: %v", err)
	default:
	}
}
