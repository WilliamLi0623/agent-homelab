package codexsession

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

func TestSessionManagerPinsThreadAndFansOutEventsAndApprovals(t *testing.T) {
	client, serverConn := newFakeAppServerClient(t)
	manager, err := NewSessionManager(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)

	thread := AppServerThread{
		ID: "thread-1", ModelProvider: "openai", Model: "gpt-6.3-astra",
		ReasoningEffort: stringPointer("medium"), ThreadSource: stringPointer(sessionUIServiceName),
	}
	pin := RoutePin{Mode: "normal", Provider: "openai", Model: "gpt-6.3-astra", Effort: "medium", Generation: 7}
	session, err := manager.RegisterThread(thread, pin)
	if err != nil {
		t.Fatal(err)
	}
	if got := manager.Get("thread-1"); got == nil || got.Pin.Provider != pin.Provider || got.Pin.Model != pin.Model || got.Pin.Effort != pin.Effort || got.Pin.Generation != pin.Generation || got.Pin.CreatedAt.IsZero() {
		t.Fatalf("stored session pin=%+v", got)
	}

	if _, err := serverConn.Write([]byte(`{"method":"item/agentMessage/delta","params":{"threadId":"thread-1","delta":"hello"}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case notice := <-session.Notices:
		if notice.Event == nil || notice.Event.Method != "item/agentMessage/delta" {
			t.Fatalf("event notice=%+v", notice)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for session event")
	}

	if _, err := serverConn.Write([]byte(`{"id":"approval-1","method":"item/commandExecution/requestApproval","params":{"threadId":"thread-1","turnId":"turn-1","itemId":"item-1","command":"git status","cwd":"C:/repo","availableDecisions":["accept","decline","cancel","acceptForSession"]}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	var approval ApprovalRequest
	select {
	case notice := <-session.Notices:
		if notice.Approval == nil {
			t.Fatalf("approval notice=%+v", notice)
		}
		approval = *notice.Approval
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for approval")
	}
	if approval.Command != "git status" || approval.CWD != "C:/repo" || len(approval.Decisions) != 3 {
		t.Fatalf("sanitized approval=%+v", approval)
	}

	responseLineCh := make(chan []byte, 1)
	responseErrCh := make(chan error, 1)
	go func() {
		_ = serverConn.SetReadDeadline(time.Now().Add(time.Second))
		line, err := bufio.NewReader(serverConn).ReadBytes('\n')
		if err != nil {
			responseErrCh <- err
			return
		}
		responseLineCh <- line
	}()
	if err := manager.RespondApproval(context.Background(), approval, "accept"); err != nil {
		t.Fatal(err)
	}
	var responseLine []byte
	select {
	case responseLine = <-responseLineCh:
	case err := <-responseErrCh:
		t.Fatal(err)
	case <-time.After(time.Second):
		t.Fatal("timed out reading approval response")
	}
	var response struct {
		ID     string            `json:"id"`
		Result map[string]string `json:"result"`
	}
	if err := json.Unmarshal(responseLine, &response); err != nil {
		t.Fatal(err)
	}
	if response.ID != "approval-1" || response.Result["decision"] != "accept" {
		t.Fatalf("approval response=%s", responseLine)
	}
	if err := manager.RespondApproval(context.Background(), approval, "accept"); err == nil {
		t.Fatal("a completed approval callback must never be submitted twice")
	}
}

func TestSessionManagerRejectsThreadWithoutSessionMarkerOrMismatchedRoute(t *testing.T) {
	client, _ := newFakeAppServerClient(t)
	manager, err := NewSessionManager(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	pin := RoutePin{Mode: "normal", Provider: "openai", Model: "gpt-6.3-astra", Effort: "medium"}
	thread := AppServerThread{ID: "other", ModelProvider: "openai", Model: "gpt-6.3-astra", ReasoningEffort: stringPointer("medium")}
	if _, err := manager.RegisterThread(thread, pin); err == nil {
		t.Fatal("thread without local UI marker must not be claimed")
	}
	thread.ThreadSource = stringPointer(sessionUIServiceName)
	thread.Model = "gpt-6-sol"
	if _, err := manager.RegisterThread(thread, pin); err == nil {
		t.Fatal("route mismatch must not be accepted")
	}
}

func TestSessionManagerExplicitlyRejectsUnsupportedPermissionApproval(t *testing.T) {
	client, serverConn := newFakeAppServerClient(t)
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
	responseLineCh := make(chan []byte, 1)
	go func() {
		line, _ := bufio.NewReader(serverConn).ReadBytes('\n')
		responseLineCh <- line
	}()
	if _, err := serverConn.Write([]byte(`{"id":91,"method":"item/permissions/requestApproval","params":{"threadId":"thread-1","turnId":"turn-1","itemId":"item-1","additionalPermissions":{"network":{"enabled":true}}}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case line := <-responseLineCh:
		var response struct {
			ID    int `json:"id"`
			Error struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(line, &response); err != nil {
			t.Fatal(err)
		}
		if response.ID != 91 || response.Error.Code == 0 {
			t.Fatalf("unsupported approval response=%s", line)
		}
	case <-time.After(time.Second):
		t.Fatal("unsupported permission request was neither answered nor rejected")
	}
	select {
	case notice := <-session.Notices:
		if notice.Supported || notice.Error == "" || notice.Approval == nil {
			t.Fatalf("unsupported request notice=%+v", notice)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for unsupported approval notice")
	}
}

func TestSessionManagerCreateTurnApprovalResumeSecondTurnKeepsRoutePinned(t *testing.T) {
	client, serverConn := newFakeAppServerClient(t)
	manager, err := NewSessionManager(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	serverDone := make(chan error, 1)
	go func() {
		initializeFakeAppServer(t, serverConn)
		start := readAppServerRequest(t, serverConn)
		if start.Method != "thread/start" || start.Params["modelProvider"] != "openai" || start.Params["model"] != "gpt-6.3-astra" {
			serverDone <- errorsForTest("initial route was not pinned")
			return
		}
		thread := map[string]any{"id": "thread-1", "modelProvider": "openai", "model": "gpt-6.3-astra", "reasoningEffort": "medium", "threadSource": sessionUIServiceName}
		writeAppServerResponse(t, serverConn, start.ID, map[string]any{"thread": thread, "modelProvider": "openai", "model": "gpt-6.3-astra", "reasoningEffort": "medium", "approvalPolicy": "on-request"})
		firstTurn := readAppServerRequest(t, serverConn)
		if firstTurn.Method != "turn/start" || firstTurn.Params["threadId"] != "thread-1" {
			serverDone <- errorsForTest("first turn was not associated with the new thread")
			return
		}
		writeAppServerResponse(t, serverConn, firstTurn.ID, map[string]any{"turn": map[string]any{"id": "turn-1"}})
		if _, err := serverConn.Write([]byte(`{"id":8,"method":"item/commandExecution/requestApproval","params":{"threadId":"thread-1","turnId":"turn-1","itemId":"item-1","command":"go test ./...","availableDecisions":["accept","decline"]}}` + "\n")); err != nil {
			serverDone <- err
			return
		}
		approvalResponse := readApprovalWireResponse(t, serverConn)
		if approvalResponse.ID != 8 || approvalResponse.Result["decision"] != "accept" {
			serverDone <- errorsForTest("first turn approval was not returned")
			return
		}
		if _, err := serverConn.Write([]byte(`{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"completed"}}}` + "\n")); err != nil {
			serverDone <- err
			return
		}
		resume := readAppServerRequest(t, serverConn)
		if resume.Method != "thread/resume" || resume.Params["threadId"] != "thread-1" {
			serverDone <- errorsForTest("resume did not target the pinned thread")
			return
		}
		for _, key := range []string{"modelProvider", "model", "config"} {
			if _, exists := resume.Params[key]; exists {
				serverDone <- errorsForTest("resume attempted to change the provider route")
				return
			}
		}
		writeAppServerResponse(t, serverConn, resume.ID, map[string]any{
			"thread":        map[string]any{"id": "thread-1", "modelProvider": "openai", "model": "gpt-6.3-astra", "reasoningEffort": "medium", "threadSource": sessionUIServiceName},
			"modelProvider": "openai", "model": "gpt-6.3-astra", "reasoningEffort": "medium", "approvalPolicy": "on-request",
		})
		secondTurn := readAppServerRequest(t, serverConn)
		if secondTurn.Method != "turn/start" || secondTurn.Params["threadId"] != "thread-1" {
			serverDone <- errorsForTest("second turn changed threads")
			return
		}
		writeAppServerResponse(t, serverConn, secondTurn.ID, map[string]any{"turn": map[string]any{"id": "turn-2"}})
		interrupt := readAppServerRequest(t, serverConn)
		if interrupt.Method != "turn/interrupt" || interrupt.Params["threadId"] != "thread-1" || interrupt.Params["turnId"] != "turn-2" {
			serverDone <- errorsForTest("interrupt did not target the active turn")
			return
		}
		writeAppServerResponse(t, serverConn, interrupt.ID, map[string]any{})
		serverDone <- nil
	}()

	ctx := testAppServerContext(t)
	pin := RoutePin{Mode: "normal", Provider: "openai", Model: "gpt-6.3-astra", Effort: "medium", Generation: 4}
	session, err := manager.CreateThread(ctx, ThreadStartOptions{CWD: "C:/repo", ModelProvider: pin.Provider, Model: pin.Model, Effort: pin.Effort}, pin)
	if err != nil {
		t.Fatal(err)
	}
	firstTurn, err := manager.StartTurn(ctx, session.Thread.ID, "run a test")
	if err != nil || firstTurn.ID != "turn-1" {
		t.Fatalf("first turn=%+v err=%v", firstTurn, err)
	}
	var approval ApprovalRequest
	select {
	case notice := <-session.Notices:
		if notice.Approval == nil || !notice.Supported {
			t.Fatalf("approval notice=%+v", notice)
		}
		approval = *notice.Approval
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for first-turn approval")
	}
	if err := manager.RespondApproval(ctx, approval, "accept"); err != nil {
		t.Fatal(err)
	}
	// forwardEvent clears the active turn before it publishes the notice, so
	// reading turn-1's completion here proves the StartTurn fence is released.
	select {
	case notice := <-session.Notices:
		if notice.Event == nil || notice.Event.Method != "turn/completed" {
			t.Fatalf("completion notice=%+v", notice)
		}
	case <-time.After(time.Second):
		t.Fatal("first-turn completion was not dispatched")
	}
	resumed, err := manager.ResumeThread(ctx, session.Thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Pin != session.Pin {
		t.Fatalf("resume changed route pin: before=%+v after=%+v", session.Pin, resumed.Pin)
	}
	secondTurn, err := manager.StartTurn(ctx, resumed.Thread.ID, "continue")
	if err != nil || secondTurn.ID != "turn-2" {
		t.Fatalf("second turn=%+v err=%v", secondTurn, err)
	}
	if err := manager.InterruptTurn(ctx, resumed.Thread.ID, secondTurn.ID); err != nil {
		t.Fatal(err)
	}
	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
}

func TestSessionManagerRecoversRoutePinsFromMarkedAppServerHistory(t *testing.T) {
	client, serverConn := newFakeAppServerClient(t)
	manager, err := NewSessionManager(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	go func() {
		initializeFakeAppServer(t, serverConn)
		request := readAppServerRequest(t, serverConn)
		if request.Method != "thread/list" {
			return
		}
		writeAppServerResponse(t, serverConn, request.ID, map[string]any{"data": []any{
			map[string]any{"id": "fallback-thread", "modelProvider": "osc", "model": "muse-spark-1.3-contributor", "reasoningEffort": "xhigh", "threadSource": sessionUIServiceName, "createdAt": int64(1790000000)},
			map[string]any{"id": "unrelated", "modelProvider": "openai", "model": "gpt-6.3-astra", "reasoningEffort": "medium", "threadSource": "interactive"},
		}, "nextCursor": ""})
		resume := readAppServerRequest(t, serverConn)
		if resume.Method != "thread/resume" || resume.Params["threadId"] != "fallback-thread" {
			return
		}
		writeAppServerResponse(t, serverConn, resume.ID, map[string]any{
			"thread":        map[string]any{"id": "fallback-thread", "modelProvider": "osc", "model": "muse-spark-1.3-contributor", "reasoningEffort": "xhigh", "threadSource": sessionUIServiceName},
			"modelProvider": "osc", "model": "muse-spark-1.3-contributor", "reasoningEffort": "xhigh", "approvalPolicy": "on-request",
		})
	}()
	sessions, err := manager.RecoverListedThreads(testAppServerContext(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Thread.ID != "fallback-thread" || sessions[0].Pin.Mode != "quota_fallback" || sessions[0].Pin.Generation != 0 {
		t.Fatalf("recovered sessions=%+v", sessions)
	}
}

func TestRoutePinFromThreadRejectsUnrecognizedProviderTuple(t *testing.T) {
	thread := AppServerThread{ID: "unknown", ModelProvider: "custom", Model: "arbitrary", ReasoningEffort: stringPointer("high"), ThreadSource: stringPointer(sessionUIServiceName)}
	if _, err := RoutePinFromThread(thread); err == nil {
		t.Fatal("unknown provider/model/effort tuple must not be guessed after restart")
	}
}

func TestSessionManagerRejectsOverlappingTurnsUntilCompletionEvent(t *testing.T) {
	client, serverConn := newFakeAppServerClient(t)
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
	serverDone := make(chan error, 1)
	go func() {
		initializeFakeAppServer(t, serverConn)
		first := readAppServerRequest(t, serverConn)
		if first.Method != "turn/start" {
			serverDone <- unexpectedMethodError(first.Method)
			return
		}
		writeAppServerResponse(t, serverConn, first.ID, map[string]any{"turn": map[string]any{"id": "turn-1"}})
		second := readAppServerRequest(t, serverConn)
		if second.Method != "turn/start" {
			serverDone <- unexpectedMethodError(second.Method)
			return
		}
		writeAppServerResponse(t, serverConn, second.ID, map[string]any{"turn": map[string]any{"id": "turn-2"}})
		serverDone <- nil
	}()
	ctx := testAppServerContext(t)
	if _, err := manager.StartTurn(ctx, "thread-1", "first"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.StartTurn(ctx, "thread-1", "overlap"); err == nil {
		t.Fatal("overlapping turn was allowed")
	}
	if _, err := serverConn.Write([]byte(`{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"completed"}}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case notice := <-session.Notices:
		if notice.Event == nil || notice.Event.Method != "turn/completed" {
			t.Fatalf("completion notice=%+v", notice)
		}
	case <-time.After(time.Second):
		t.Fatal("turn completion was not dispatched")
	}
	turn, err := manager.StartTurn(ctx, "thread-1", "second")
	if err != nil || turn.ID != "turn-2" {
		t.Fatalf("second turn=%+v err=%v", turn, err)
	}
	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
}

func TestSessionManagerSurfacesUnexpectedAppServerDisconnectWithoutDroppingSession(t *testing.T) {
	for _, test := range []struct {
		name      string
		fillQueue bool
		trigger   func(*testing.T, net.Conn)
	}{
		{name: "EOF", trigger: func(t *testing.T, conn net.Conn) { t.Helper(); _ = conn.Close() }},
		{name: "malformed JSON stream", fillQueue: true, trigger: func(t *testing.T, conn net.Conn) {
			t.Helper()
			if _, err := conn.Write([]byte("{malformed\n")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, serverConn := newFakeAppServerClient(t)
			manager, err := NewSessionManager(client)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(manager.Close)

			thread := AppServerThread{
				ID: "thread-1", ModelProvider: "openai", Model: "gpt-6.3-astra",
				ReasoningEffort: stringPointer("medium"), ThreadSource: stringPointer(sessionUIServiceName),
			}
			session, err := manager.RegisterThread(thread, RoutePin{Mode: "normal", Provider: "openai", Model: "gpt-6.3-astra", Effort: "medium"})
			if err != nil {
				t.Fatal(err)
			}
			session.activeTurnID = "turn-1"
			if test.fillQueue {
				for range cap(session.Notices) {
					session.Notices <- SessionNotice{Event: &Event{Method: "item/agentMessage/delta"}}
				}
				if got, capacity := len(session.Notices), cap(session.Notices); got != capacity {
					t.Fatalf("failed to fill the session notice queue: len=%d cap=%d", got, capacity)
				}
			}
			test.trigger(t, serverConn)
			select {
			case <-manager.done:
			case <-time.After(time.Second):
				t.Fatal("session manager did not observe App Server termination")
			}

			deadline := time.After(time.Second)
			foundError := false
			for !foundError {
				select {
				case notice, open := <-session.Notices:
					if !open {
						t.Fatal("session notice stream closed without a disconnect error")
					}
					// The full queue first says that it lost text.
					if notice.Error != "" && notice.Error != skippedTextNotice {
						foundError = true
						if strings.Contains(notice.Error, "secret") || strings.Contains(notice.Error, "prompt") {
							t.Fatalf("disconnect notice contains sensitive diagnostics: %q", notice.Error)
						}
					}
				case <-deadline:
					t.Fatal("unexpected App Server disconnect was not surfaced")
				}
			}
			if manager.Get(thread.ID) != session {
				t.Fatal("session was dropped after an ambiguous App Server disconnect")
			}
			if session.activeTurnID != "turn-1" {
				t.Fatalf("ambiguous turn was incorrectly marked complete: active=%q", session.activeTurnID)
			}
			select {
			case _, open := <-session.Notices:
				if open {
					t.Fatal("session notice stream remained open after App Server disconnect")
				}
			case <-time.After(time.Second):
				t.Fatal("session notice stream was not closed after disconnect")
			}
		})
	}
}

func TestSessionManagerDropsUnknownEventsBeforeManagedSessionQueue(t *testing.T) {
	client, serverConn := newFakeAppServerClient(t)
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
	for i := 0; i < sessionNoticeBuffer; i++ {
		if _, err := fmt.Fprintf(serverConn, "{\"method\":\"experimental/unknown\",\"params\":{\"threadId\":\"thread-1\",\"sequence\":%d}}\n", i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := serverConn.Write([]byte(`{"method":"item/agentMessage/delta","params":{"threadId":"thread-1","turnId":"turn-1","itemId":"item-1","delta":"hello"}}` + "\n")); err != nil {
		t.Fatal(err)
	}

	select {
	case notice := <-session.Notices:
		if notice.Event == nil || notice.Event.Method != "item/agentMessage/delta" {
			t.Fatalf("valid delta notice=%+v", notice)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for valid delta after unknown events")
	}
}

func TestSessionManagerQueueOverflowReservesTerminalErrorNotice(t *testing.T) {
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
	for range cap(session.Notices) {
		session.Notices <- SessionNotice{Event: &Event{Method: "item/agentMessage/delta"}}
	}
	manager.closeSessionsWithError("disconnected")
	foundError := false
	for len(session.Notices) > 0 {
		notice := <-session.Notices
		if notice.Error == "disconnected" {
			foundError = true
		}
	}
	if !foundError {
		t.Fatal("queue overflow silently discarded its terminal failure notice")
	}
}

func readApprovalWireResponse(t *testing.T, conn net.Conn) struct {
	ID     int               `json:"id"`
	Result map[string]string `json:"result"`
} {
	t.Helper()
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		ID     int               `json:"id"`
		Result map[string]string `json:"result"`
	}
	if err := json.Unmarshal(line, &response); err != nil {
		t.Fatal(err)
	}
	return response
}

func stringPointer(value string) *string { return &value }

// A client that declares experimentalApi may be sent messages it does not know.
// Unknown requests are refused, unknown notifications never reach the page, and
// the session goes on to answer an ordinary approval.
func TestSessionManagerOutlivesUnknownExperimentalMessages(t *testing.T) {
	client, serverConn := newFakeAppServerClient(t)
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
	send := func(message string) {
		t.Helper()
		_ = serverConn.SetWriteDeadline(time.Now().Add(time.Second))
		if _, err := serverConn.Write([]byte(message + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	next := func() SessionNotice {
		t.Helper()
		select {
		case notice, ok := <-session.Notices:
			if !ok {
				t.Fatal("session stream ended")
			}
			return notice
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for a session notice")
		}
		return SessionNotice{}
	}

	send(`{"method":"experimental/connection/changed","params":{"value":1}}`)
	send(`{"method":"experimental/connection/list","params":[1,2]}`)
	send(`{"method":"experimental/connection/bare"}`)
	send(`{"method":"experimental/thread/changed","params":{"threadId":"thread-1","value":1}}`)

	for _, request := range []struct {
		message string
		notice  bool
	}{
		{`{"id":1,"method":"experimental/request","params":{"threadId":"thread-1","turnId":"turn-1","itemId":"item-1","availableDecisions":["accept"]}}`, true},
		{`{"id":2,"method":"experimental/request","params":{"threadId":"thread-1","reason":{"text":"other shape"}}}`, true},
		{`{"id":3,"method":"experimental/request","params":{"value":1}}`, false},
		{`{"id":4,"method":"experimental/request"}`, false},
		{`{"id":5,"method":"item/commandExecution/requestApproval","params":{"threadId":"thread-1","turnId":"turn-1","itemId":"item-1","command":"mkdir probe","availableDecisions":["accept","cancel"],"additionalPermissions":{"network":{"enabled":true},"fileSystem":null}}}`, true},
	} {
		send(request.message)
		_ = serverConn.SetReadDeadline(time.Now().Add(time.Second))
		line, err := bufio.NewReader(serverConn).ReadBytes('\n')
		if err != nil {
			t.Fatalf("request %s was not refused: %v", request.message, err)
		}
		var response struct {
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(line, &response); err != nil {
			t.Fatal(err)
		}
		if response.Error == nil || response.Error.Code == 0 || response.Result != nil {
			t.Fatalf("request %s was answered with %s", request.message, line)
		}
		if request.notice {
			if notice := next(); notice.Approval == nil || notice.Supported || notice.Error == "" {
				t.Fatalf("refused request notice=%+v", notice)
			}
		}
	}

	send(`{"id":6,"method":"item/commandExecution/requestApproval","params":{"threadId":"thread-1","turnId":"turn-1","itemId":"item-2","command":"git status","availableDecisions":["accept","cancel"]}}`)
	notice := next()
	if notice.Approval == nil || !notice.Supported {
		t.Fatalf("approval after unknown messages=%+v", notice)
	}
	answered := make(chan error, 1)
	go func() {
		answered <- manager.RespondApprovalID(testAppServerContext(t), "thread-1", notice.Approval.PublicID, "decline")
	}()
	if response := readApprovalWireResponse(t, serverConn); response.ID != 6 || response.Result["decision"] != "decline" {
		t.Fatalf("approval response=%+v", response)
	}
	if err := <-answered; err != nil {
		t.Fatal(err)
	}
}
