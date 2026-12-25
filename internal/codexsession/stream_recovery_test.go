package codexsession

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/codexrouting"
)

func newStreamTestManager(t *testing.T) (*SessionManager, *ManagedSession) {
	t.Helper()
	client, _ := newFakeAppServerClient(t)
	manager, err := NewSessionManager(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	thread := AppServerThread{ID: "thread-1", ModelProvider: "openai", Model: "gpt-6.3-astra", ReasoningEffort: stringPointer("medium"), ThreadSource: stringPointer(sessionUIServiceName)}
	session, err := manager.RegisterThread(thread, RoutePin{Mode: "normal", Provider: "openai", Model: "gpt-6.3-astra", Effort: "medium"})
	if err != nil {
		t.Fatal(err)
	}
	return manager, session
}

func deltaEvent(turnID, itemID, text string) Event {
	return Event{Method: "item/agentMessage/delta", Params: json.RawMessage(fmt.Sprintf(`{"threadId":"thread-1","turnId":%q,"itemId":%q,"delta":%q}`, turnID, itemID, text))}
}

func turnEvent(method, turnID string) Event {
	return Event{Method: method, Params: json.RawMessage(fmt.Sprintf(`{"threadId":"thread-1","turn":{"id":%q,"status":"completed"}}`, turnID))}
}

func commandApproval(id, turnID string) ServerRequest {
	return ServerRequest{ID: json.RawMessage(id), Method: "item/commandExecution/requestApproval", Params: json.RawMessage(fmt.Sprintf(`{"threadId":"thread-1","turnId":%q,"itemId":"item-%s","command":"git status","availableDecisions":["accept","cancel"]}`, turnID, id))}
}

// queuedNotices empties the queue and names each notice the way the page sees it.
func queuedNotices(session *ManagedSession) []string {
	var names []string
	for len(session.Notices) > 0 {
		visible, ok := publicSessionNotice("thread-1", <-session.Notices)
		if !ok {
			continue
		}
		name := fmt.Sprint(visible["type"])
		switch name {
		case "assistant_delta":
			name += " " + visible["item_id"].(string)
		case "turn/started", "turn/completed", "approval":
			name += " " + visible["turn_id"].(string)
		}
		names = append(names, name)
	}
	return names
}

func wantNotices(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Fatalf("notices=%q, want %q", got, want)
	}
}

func TestSessionManagerUnreadStreamKeepsTurnEndsAndApprovals(t *testing.T) {
	manager, session := newStreamTestManager(t)
	session.activeTurnID = "turn-1"
	manager.forwardEvent(turnEvent("turn/started", "turn-1"))
	for range sessionNoticeBuffer {
		manager.forwardEvent(deltaEvent("turn-1", "item-1", "x"))
	}
	manager.forwardRequest(commandApproval("1", "turn-1"))
	for range 3 * sessionNoticeBuffer {
		manager.forwardEvent(deltaEvent("turn-1", "item-1", "x"))
	}
	// A message that lost text is not continued with a hole in it; a later one is
	// shown whole.
	manager.forwardEvent(deltaEvent("turn-1", "item-2", "whole"))
	manager.forwardEvent(turnEvent("turn/completed", "turn-1"))
	wantNotices(t, queuedNotices(session), "stream_error", "turn/started turn-1", "approval turn-1", "assistant_delta item-2", "turn/completed turn-1")

	manager.forwardEvent(turnEvent("turn/started", "turn-2"))
	manager.forwardEvent(deltaEvent("turn-2", "item-3", "next"))
	manager.forwardEvent(turnEvent("turn/completed", "turn-2"))
	wantNotices(t, queuedNotices(session), "turn/started turn-2", "assistant_delta item-3", "turn/completed turn-2")
}

func TestSessionManagerUnreadStreamKeepsTheNewestTurnEvents(t *testing.T) {
	manager, session := newStreamTestManager(t)
	for i := range 2 * sessionNoticeBuffer {
		manager.forwardEvent(turnEvent("turn/completed", fmt.Sprintf("turn-%d", i)))
	}
	names := queuedNotices(session)
	if len(names) > sessionNoticeBuffer || names[0] != "stream_error" || names[len(names)-1] != fmt.Sprintf("turn/completed turn-%d", 2*sessionNoticeBuffer-1) {
		t.Fatalf("notices=%q", names)
	}
}

func streamHTTPHandler(t *testing.T, manager *SessionManager) (http.Handler, *http.Cookie) {
	t.Helper()
	handler, err := NewSessionHTTPHandler(SessionHTTPConfig{ListenAddress: "127.0.0.1:8765", Origin: "http://127.0.0.1:8765", Token: strings.Repeat("z", 32), MaxSSE: 2},
		&testRouteCoordinator{decision: codexrouting.RouteDecision{}}, manager)
	if err != nil {
		t.Fatal(err)
	}
	return handler, localUICookie(t, handler)
}

// readStream opens the event stream until all the text was received, and returns it.
func readStream(t *testing.T, handler http.Handler, cookie *http.Cookie, needles ...string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8765/api/sessions/thread-1/events", nil).WithContext(ctx)
	request.Host = "127.0.0.1:8765"
	request.AddCookie(cookie)
	writer := newIntegrationStreamWriter()
	done := make(chan struct{})
	go func() { defer close(done); handler.ServeHTTP(writer, request) }()
	err := writer.waitFor(needles...)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("event stream did not stop")
	}
	if err != nil {
		t.Fatalf("%v: got %q, want %q", err, writer.String(), needles)
	}
	return writer.String()
}

func TestSessionHTTPSSENewStreamGetsRunningTurnAndPendingApproval(t *testing.T) {
	manager, session := newStreamTestManager(t)
	handler, cookie := streamHTTPHandler(t, manager)
	session.activeTurnID = "turn-1"
	manager.forwardEvent(turnEvent("turn/started", "turn-1"))
	manager.forwardRequest(commandApproval("7", "turn-1"))
	id := base64.RawURLEncoding.EncodeToString([]byte("7"))
	needles := []string{`"type":"turn/started"`, `"turn_id":"turn-1"`, `"type":"approval"`, `"id":"` + id + `"`, `"command":"git status"`}
	// Each stream takes the notices with it; the next one still gets the state.
	for range 3 {
		body := readStream(t, handler, cookie, needles...)
		if strings.Count(body, `"type":"approval"`) != 1 || strings.Count(body, `"type":"turn/started"`) != 1 || strings.Index(body, "turn/started") > strings.Index(body, `"type":"approval"`) {
			t.Fatalf("stream=%s", body)
		}
	}
	manager.forwardEvent(turnEvent("turn/completed", "turn-1"))
	if len(manager.approvals) != 0 {
		t.Fatalf("approvals of an ended turn are still pending: %+v", manager.approvals)
	}
	// The end of the turn may be lost with a closing stream as well.
	queuedNotices(session)
	if body := readStream(t, handler, cookie, `"type":"turn/completed"`, `"turn_id":"turn-1"`); strings.Contains(body, `"type":"approval"`) || strings.Contains(body, "turn/started") {
		t.Fatalf("stream after the turn=%s", body)
	}
}

func TestSessionManagerAttachStreamAddsOnlyWhatTheQueueLacks(t *testing.T) {
	manager, session := newStreamTestManager(t)
	session.activeTurnID = "turn-1"
	manager.forwardEvent(turnEvent("turn/started", "turn-1"))
	manager.forwardRequest(commandApproval("1", "turn-1"))
	manager.forwardRequest(commandApproval("2", "turn-1"))
	for range 3 {
		manager.AttachStream("thread-1")
	}
	wantNotices(t, queuedNotices(session), "turn/started turn-1", "approval turn-1", "approval turn-1")

	manager.forwardEvent(deltaEvent("turn-1", "item-9", "later"))
	pending := manager.approvals["1"]
	pending.responding = true
	manager.approvals["1"] = pending
	manager.AttachStream("thread-1")
	wantNotices(t, queuedNotices(session), "turn/started turn-1", "approval turn-1", "assistant_delta item-9")

	manager.closeSessionsWithError("disconnected")
	manager.AttachStream("thread-1")
	if notice := <-session.Notices; notice.Error != "disconnected" {
		t.Fatalf("notice after the disconnect=%+v", notice)
	}
	if _, open := <-session.Notices; open {
		t.Fatal("a closed session offered an approval that nobody can answer")
	}
}

// Requests and events travel in separate queues, so a request can be read after
// the end of its turn. Nobody waits for its answer, and no new stream may show it.
func TestSessionManagerDoesNotKeepAnApprovalOfAnEndedTurn(t *testing.T) {
	manager, session := newStreamTestManager(t)
	session.activeTurnID = "turn-1"
	manager.forwardEvent(turnEvent("turn/completed", "turn-1"))
	manager.forwardRequest(commandApproval("1", "turn-1"))
	manager.AttachStream("thread-1")
	wantNotices(t, queuedNotices(session), "turn/completed turn-1")
}

// A page takes a turn that starts as the answer to its own message. A start that
// a new stream repeats may belong to another page's message, so it is marked, both
// when an earlier stream took it and when it still waits in the queue.
func TestSessionHTTPSSEMarksTheRepeatedTurnStart(t *testing.T) {
	manager, session := newStreamTestManager(t)
	handler, cookie := streamHTTPHandler(t, manager)
	session.activeTurnID = "turn-1"
	manager.forwardEvent(turnEvent("turn/started", "turn-1"))
	for _, name := range []string{"still queued", "taken by an earlier stream"} {
		body := readStream(t, handler, cookie, `"type":"turn/started"`, "\n\n")
		if strings.Count(body, `"type":"turn/started"`) != 1 || !strings.Contains(body, `"replayed":true`) {
			t.Fatalf("%s: stream=%s", name, body)
		}
	}
	manager.AttachStream("thread-1")
	queuedNotices(session)
	manager.forwardEvent(turnEvent("turn/started", "turn-2"))
	if visible, ok := publicSessionNotice("thread-1", <-session.Notices); !ok || visible["replayed"] != nil {
		t.Fatalf("a turn that starts while the stream is open=%v", visible)
	}
}

// approvalIDs empties the queue and returns the request identifiers in order.
func approvalIDs(session *ManagedSession) string {
	var ids []string
	for len(session.Notices) > 0 {
		if notice := <-session.Notices; notice.Approval != nil {
			ids = append(ids, notice.Approval.ThreadID+"/"+string(notice.Approval.RequestID))
		}
	}
	return strings.Join(ids, " ")
}

func TestSessionManagerAttachStreamRepeatsOnlyItsOwnApprovalsInOrder(t *testing.T) {
	manager, session := newStreamTestManager(t)
	thread := session.Thread
	thread.ID = "thread-2"
	other, err := manager.RegisterThread(thread, session.Pin)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"5", "3", "9", "1", "7"} {
		manager.forwardRequest(commandApproval(id, "turn-1"))
	}
	request := commandApproval("2", "turn-8")
	request.Params = json.RawMessage(strings.Replace(string(request.Params), "thread-1", "thread-2", 1))
	manager.forwardRequest(request)
	approvalIDs(session)
	approvalIDs(other)

	manager.AttachStream("thread-1")
	manager.AttachStream("thread-2")
	if got, want := approvalIDs(session), "thread-1/5 thread-1/3 thread-1/9 thread-1/1 thread-1/7"; got != want {
		t.Fatalf("approvals of the first session=%q, want %q", got, want)
	}
	if got, want := approvalIDs(other), "thread-2/2"; got != want {
		t.Fatalf("approvals of the second session=%q, want %q", got, want)
	}
}

func TestSessionManagerReportsSkippedTextOnceUntilTheTurnEnds(t *testing.T) {
	manager, session := newStreamTestManager(t)
	for _, item := range []string{"item-1", "item-2", "item-3"} {
		for range sessionNoticeBuffer + 1 {
			manager.forwardEvent(deltaEvent("turn-1", item, "x"))
		}
	}
	wantNotices(t, queuedNotices(session), "stream_error")
	manager.forwardEvent(turnEvent("turn/completed", "turn-1"))
	manager.forwardEvent(deltaEvent("turn-2", "item-1", "x"))
	wantNotices(t, queuedNotices(session), "turn/completed turn-1", "assistant_delta item-1")
}

// The end of a turn can be read before the reply that names the turn.
func TestSessionManagerAcceptsATurnAfterOneThatEndedBeforeItsReply(t *testing.T) {
	client, serverConn := newFakeAppServerClient(t)
	manager, err := NewSessionManager(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	thread := AppServerThread{ID: "thread-1", ModelProvider: "openai", Model: "gpt-6.3-astra", ReasoningEffort: stringPointer("medium"), ThreadSource: stringPointer(sessionUIServiceName)}
	if _, err := manager.RegisterThread(thread, RoutePin{Mode: "normal", Provider: "openai", Model: "gpt-6.3-astra", Effort: "medium"}); err != nil {
		t.Fatal(err)
	}
	go func() {
		initializeFakeAppServer(t, serverConn)
		for _, turnID := range []string{"turn-1", "turn-2"} {
			request := readAppServerRequest(t, serverConn)
			manager.forwardEvent(turnEvent("turn/completed", turnID))
			writeAppServerResponse(t, serverConn, request.ID, map[string]any{"turn": map[string]any{"id": turnID}})
		}
	}()
	for _, want := range []string{"turn-1", "turn-2"} {
		if turn, err := manager.StartTurn(testAppServerContext(t), "thread-1", "go"); err != nil || turn.ID != want {
			t.Fatalf("turn=%+v err=%v, want %s", turn, err, want)
		}
	}
}
