package codexsession

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// recordingWriter stands for the input of the App Server.
type recordingWriter struct {
	lines []string
	err   error
}

func (w *recordingWriter) Write(line []byte) (int, error) {
	w.lines = append(w.lines, string(line))
	if w.err != nil {
		return 0, w.err
	}
	return len(line), nil
}

// endingContext ends when it is asked for the first time, which is after the
// manager has reserved the approval, and runs a step at that moment.
type endingContext struct {
	context.Context
	step  func()
	asked atomic.Bool
}

func (c *endingContext) Err() error {
	if c.asked.CompareAndSwap(false, true) && c.step != nil {
		c.step()
	}
	return context.Canceled
}

func newApprovalRetryManager(t *testing.T, writer *recordingWriter) (*SessionManager, *ManagedSession) {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	client := NewAppServerClient(NewProtocolClient(clientConn, writer))
	manager, err := NewSessionManager(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		manager.Close()
		_ = client.protocol.Close()
		_ = serverConn.Close()
	})
	thread := AppServerThread{ID: "thread-1", ModelProvider: "openai", Model: "gpt-6.3-astra", ReasoningEffort: stringPointer("medium"), ThreadSource: stringPointer(sessionUIServiceName)}
	session, err := manager.RegisterThread(thread, RoutePin{Mode: "normal", Provider: "openai", Model: "gpt-6.3-astra", Effort: "medium"})
	if err != nil {
		t.Fatal(err)
	}
	manager.forwardRequest(commandApproval("7", "turn-1"))
	return manager, session
}

func answerApproval(ctx context.Context, handler http.Handler, cookie *http.Cookie) int {
	body, _ := json.Marshal(map[string]string{"thread_id": "thread-1", "id": base64.RawURLEncoding.EncodeToString([]byte("7")), "decision": "accept"})
	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8765/api/approvals", strings.NewReader(string(body))).WithContext(ctx)
	request.Host = "127.0.0.1:8765"
	request.AddCookie(cookie)
	request.Header.Set("Origin", "http://127.0.0.1:8765")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response.Code
}

func TestSessionManagerKeepsAnApprovalWhoseAnswerWasNeverWritten(t *testing.T) {
	writer := &recordingWriter{}
	manager, session := newApprovalRetryManager(t, writer)
	approvalIDs(session)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	id := base64.RawURLEncoding.EncodeToString([]byte("7"))
	if err := manager.RespondApprovalID(ctx, "thread-1", id, "accept"); !errors.Is(err, context.Canceled) {
		t.Fatalf("answer under an ended context: %v", err)
	}
	if len(writer.lines) != 0 {
		t.Fatalf("an answer was written: %q", writer.lines)
	}
	manager.AttachStream("thread-1")
	if got := approvalIDs(session); got != "thread-1/7" {
		t.Fatalf("approvals that a new stream reports=%q", got)
	}
	if err := manager.RespondApprovalID(context.Background(), "thread-1", id, "accept"); err != nil {
		t.Fatalf("second try: %v", err)
	}
	if err := manager.RespondApprovalID(context.Background(), "thread-1", id, "accept"); err == nil || len(writer.lines) != 1 {
		t.Fatalf("a delivered answer was taken again: err=%v written=%q", err, writer.lines)
	}
}

// A page that reloads ends its request and opens a new stream. That stream leaves
// out an approval with an answer under way, so it must hear of it afterwards.
func TestSessionManagerReportsAReleasedApprovalToTheStreamThatMissedIt(t *testing.T) {
	manager, session := newApprovalRetryManager(t, &recordingWriter{})
	ctx := &endingContext{Context: context.Background(), step: func() { manager.AttachStream("thread-1") }}
	if err := manager.RespondApprovalID(ctx, "thread-1", base64.RawURLEncoding.EncodeToString([]byte("7")), "accept"); err == nil {
		t.Fatal("an answer under an ended context succeeded")
	}
	if got := approvalIDs(session); got != "thread-1/7" {
		t.Fatalf("approvals reported to the open stream=%q", got)
	}
}

func TestSessionManagerDoesNotReviveAnApprovalWhoseTurnEnded(t *testing.T) {
	manager, session := newApprovalRetryManager(t, &recordingWriter{})
	approvalIDs(session)
	ctx := &endingContext{Context: context.Background(), step: func() { manager.forwardEvent(turnEvent("turn/completed", "turn-1")) }}
	if err := manager.RespondApprovalID(ctx, "thread-1", base64.RawURLEncoding.EncodeToString([]byte("7")), "accept"); err == nil {
		t.Fatal("an answer under an ended context succeeded")
	}
	if got := approvalIDs(session); got != "" || len(manager.approvals) != 0 {
		t.Fatalf("approval of an ended turn came back: notices=%q pending=%d", got, len(manager.approvals))
	}
}

// The page takes 409 as settled and removes the card. After any 5xx it keeps the
// card and lets the user repeat the same answer.
func TestSessionHTTPApprovalAnswerThatWasNeverWrittenCanBeRepeated(t *testing.T) {
	writer := &recordingWriter{}
	manager, _ := newApprovalRetryManager(t, writer)
	handler, cookie := streamHTTPHandler(t, manager)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if code := answerApproval(ctx, handler, cookie); code != http.StatusServiceUnavailable {
		t.Fatalf("answer that was not written: status=%d", code)
	}
	if code := answerApproval(context.Background(), handler, cookie); code != http.StatusNoContent || len(writer.lines) != 1 {
		t.Fatalf("second try: status=%d written=%q", code, writer.lines)
	}
}

func TestSessionHTTPApprovalAnswerOfUnknownOutcomeIsNoConflictAndNeverWrittenTwice(t *testing.T) {
	// The error of a write proves nothing, not even one that names a context.
	for _, failure := range []error{errors.New("broken pipe"), context.DeadlineExceeded} {
		writer := &recordingWriter{err: failure}
		manager, _ := newApprovalRetryManager(t, writer)
		handler, cookie := streamHTTPHandler(t, manager)
		if code := answerApproval(context.Background(), handler, cookie); code != http.StatusBadGateway {
			t.Fatalf("%v: status=%d", failure, code)
		}
		if code := answerApproval(context.Background(), handler, cookie); code != http.StatusConflict || len(writer.lines) != 1 {
			t.Fatalf("%v: second try: status=%d written=%q", failure, code, writer.lines)
		}
	}
}
