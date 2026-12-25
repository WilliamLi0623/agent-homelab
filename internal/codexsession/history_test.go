package codexsession

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestVisibleHistoryItemAllowsOnlyUserTextAndVisibleAssistantPhases(t *testing.T) {
	input := []json.RawMessage{
		json.RawMessage(`{"id":"u1","type":"userMessage","content":[{"type":"text","text":"hello"},{"type":"image","url":"https://example.invalid/image"}]}`),
		json.RawMessage(`{"id":"a1","type":"agentMessage","phase":"commentary","text":"working"}`),
		json.RawMessage(`{"id":"a2","type":"agentMessage","phase":"final_answer","text":"done"}`),
		json.RawMessage(`{"id":"a3","type":"agentMessage","text":"legacy visible text"}`),
		json.RawMessage(`{"id":"a5","type":"agentMessage","phase":"partial_answer","text":"first part"}`),
		json.RawMessage(`{"id":"r1","type":"reasoning","text":"private reasoning"}`),
		json.RawMessage(`{"id":"t1","type":"functionCallOutput","output":"tool output"}`),
		json.RawMessage(`{"id":"a4","type":"agentMessage","phase":"analysis","text":"not a visible phase"}`),
	}

	var got []HistoryMessage
	for _, item := range input {
		message, ok := visibleHistoryItem(item)
		if ok {
			got = append(got, message)
		}
	}
	want := []HistoryMessage{
		{ID: "u1", Role: "user", Text: "hello"},
		{ID: "a1", Role: "assistant", Text: "working"},
		{ID: "a2", Role: "assistant", Text: "done"},
		{ID: "a3", Role: "assistant", Text: "legacy visible text"},
		{ID: "a5", Role: "assistant", Text: "first part"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("visible history = %#v, want %#v", got, want)
	}
}

func TestVisibleHistoryItemRejectsMalformedAndMissingIDs(t *testing.T) {
	for _, raw := range []json.RawMessage{
		json.RawMessage(`not json`),
		json.RawMessage(`{"type":"agentMessage","text":"missing id"}`),
		json.RawMessage(`{"id":"u2","type":"userMessage","content":[{"type":"image"}]}`),
	} {
		if message, ok := visibleHistoryItem(raw); ok {
			t.Errorf("visibleHistoryItem(%s) = %#v, true; want rejected", raw, message)
		}
	}
}

func TestFitHistoryMessageDoesNotReturnAnEmptyPartialRune(t *testing.T) {
	message := HistoryMessage{ID: "unicode", Role: "assistant", Text: "€"}
	got, ok := fitHistoryMessage(message, 1)
	if ok || got.Text != "" {
		t.Fatalf("fitHistoryMessage = (%+v, %v), want no message when a full rune cannot fit", got, ok)
	}
}

func TestSessionManagerHistoryLoadsRecentTurnsChronologically(t *testing.T) {
	client, serverConn := newFakeAppServerClient(t)
	manager := &SessionManager{client: client, sessions: map[string]*ManagedSession{"thread-1": {}}}
	serverDone := make(chan error, 1)
	go func() {
		initializeFakeAppServer(t, serverConn)
		turns := readAppServerRequest(t, serverConn)
		if turns.Method != "thread/turns/list" || turns.Params["threadId"] != "thread-1" || turns.Params["limit"] != float64(maxHistoryTurns) {
			serverDone <- errorsForTest("history did not request a bounded turn page")
			return
		}
		writeAppServerResponse(t, serverConn, turns.ID, map[string]any{
			"data": []any{map[string]any{"id": "turn-new"}, map[string]any{"id": "turn-old"}}, "nextCursor": "older-turns",
		})
		wrongItemDirection := false
		for _, turnID := range []string{"turn-new", "turn-old"} {
			items := readAppServerRequest(t, serverConn)
			if items.Method != "thread/items/list" || items.Params["turnId"] != turnID || items.Params["limit"] != float64(maxHistoryItemsPage) {
				serverDone <- errorsForTest("history item request did not preserve turn and page bounds")
				writeAppServerResponse(t, serverConn, items.ID, map[string]any{"data": []any{}})
				return
			}
			if items.Params["sortDirection"] != "desc" {
				wrongItemDirection = true
			}
			data := []any{
				map[string]any{"id": "tool-" + turnID, "type": "functionCallOutput", "output": "must not be exposed"},
				map[string]any{"id": "assistant-" + turnID, "type": "agentMessage", "phase": "final_answer", "text": "answer " + turnID},
				map[string]any{"id": "reason-" + turnID, "type": "reasoning", "text": "must not be exposed"},
				map[string]any{"id": "user-" + turnID, "type": "userMessage", "content": []any{map[string]any{"type": "text", "text": "question " + turnID}}},
			}
			writeAppServerResponse(t, serverConn, items.ID, map[string]any{"data": data})
		}
		if wrongItemDirection {
			serverDone <- errorsForTest("history item request did not select the latest bounded items")
			return
		}
		serverDone <- nil
	}()

	history, err := manager.History(testAppServerContext(t), "thread-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
	want := []HistoryMessage{
		{ID: "user-turn-old", Role: "user", Text: "question turn-old"},
		{ID: "assistant-turn-old", Role: "assistant", Text: "answer turn-old"},
		{ID: "user-turn-new", Role: "user", Text: "question turn-new"},
		{ID: "assistant-turn-new", Role: "assistant", Text: "answer turn-new"},
	}
	if !reflect.DeepEqual(history.Messages, want) || !history.Truncated {
		t.Fatalf("history=%+v, want messages=%+v and truncated=true", history, want)
	}
}

func TestSessionManagerHistoryRejectsUnregisteredThread(t *testing.T) {
	client, _ := newFakeAppServerClient(t)
	manager := &SessionManager{client: client, sessions: map[string]*ManagedSession{}}
	if _, err := manager.History(context.Background(), "foreign-thread"); err == nil {
		t.Fatal("history for an unregistered thread succeeded")
	}
}

// historyOfItems reads the history of a session with one turn, for which the App
// Server answers thread/items/list with the given page.
func historyOfItems(t *testing.T, page json.RawMessage) (SessionHistory, error) {
	t.Helper()
	client, serverConn := newFakeAppServerClient(t)
	manager := &SessionManager{client: client, sessions: map[string]*ManagedSession{"thread-1": {}}}
	go func() {
		initializeFakeAppServer(t, serverConn)
		turns := readAppServerRequest(t, serverConn)
		writeAppServerResponse(t, serverConn, turns.ID, map[string]any{"data": []any{map[string]any{"id": "turn-1"}}})
		items := readAppServerRequest(t, serverConn)
		writeAppServerResponse(t, serverConn, items.ID, page)
	}()
	return manager.History(testAppServerContext(t), "thread-1")
}

// The fixture was captured from codex-cli 0.180.0 over `app-server --listen
// stdio://` with a temporary CODEX_HOME and a loopback provider; identifiers are
// replaced. Each entry holds its item under "item". The flat form has the item's
// fields in the entry itself.
func TestSessionManagerHistoryReadsWrappedAndFlatItems(t *testing.T) {
	wrapped, err := os.ReadFile("testdata/thread_items_codex_0.180.0.json")
	if err != nil {
		t.Fatal(err)
	}
	conversation := []HistoryMessage{
		{ID: "user_1", Role: "user", Text: "hello"},
		{ID: "msg_1", Role: "assistant", Text: "Working on it."},
		{ID: "msg_2", Role: "assistant", Text: "All done."},
	}
	for _, test := range []struct {
		name, page string
		want       []HistoryMessage
	}{
		{"wrapped", string(wrapped), conversation},
		{"flat", `{"data":[
			{"id":"msg_2","type":"agentMessage","phase":"final_answer","text":"All done."},
			{"id":"msg_1","type":"agentMessage","phase":"commentary","text":"Working on it."},
			{"id":"user_1","type":"userMessage","content":[{"type":"text","text":"hello"}]}]}`, conversation},
		{"entries without a visible message are left out", `{"data":[
			{"turnId":"turn-1","item":{"id":"r1","type":"reasoning","text":"private"}},
			{"turnId":"turn-1","item":null},
			{"turnId":"turn-1","item":"text"},
			{"turnId":"turn-1","item":{"type":"agentMessage","text":"no id"}},
			{"turnId":"turn-1","item":{"id":"msg_1","type":"agentMessage","text":"Working on it."}}]}`, conversation[1:2]},
		{"only items that are not shown", `{"data":[{"turnId":"turn-1","item":{"id":"r1","type":"reasoning","text":"private"}}]}`, []HistoryMessage{}},
		{"no items", `{"data":[]}`, []HistoryMessage{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			history, err := historyOfItems(t, json.RawMessage(test.page))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(history.Messages, test.want) {
				t.Fatalf("messages=%+v, want %+v", history.Messages, test.want)
			}
		})
	}
}

// A page in a form this client does not know must not look like an empty
// conversation, which a user would read as "the message was not sent".
func TestSessionManagerHistoryReportsAPageWithoutAnyKnownItem(t *testing.T) {
	history, err := historyOfItems(t, json.RawMessage(`{"data":[{"turnId":"turn-1","entry":{"id":"msg_1","type":"agentMessage","text":"hi"}}]}`))
	if err == nil {
		t.Fatalf("history=%+v, want an error", history)
	}
}

// toolTurn is a saved turn with a user message, the given number of tool calls
// and an answer, newest item first as the App Server returns it.
func toolTurn(turnID string, tools int) []any {
	items := []any{map[string]any{"id": "answer-" + turnID, "type": "agentMessage", "phase": "final_answer", "text": "answer " + turnID}}
	for index := range tools {
		items = append(items, map[string]any{"id": fmt.Sprintf("tool-%s-%d", turnID, index), "type": "commandExecution"})
	}
	return append(items, map[string]any{"id": "user-" + turnID, "type": "userMessage", "content": []any{map[string]any{"type": "text", "text": "question " + turnID}}})
}

// serve runs the fake App Server and reports when it has given its answers. A
// request after that gets none, so it ends with its context.
func serve(serverConn net.Conn, answers func()) <-chan struct{} {
	served := make(chan struct{})
	go func() {
		func() {
			defer close(served)
			answers()
		}()
		_ = serverConn.SetReadDeadline(time.Time{})
		_, _ = io.Copy(io.Discard, serverConn)
	}()
	return served
}

// servePagedItems answers thread/items/list from the saved turns for the
// given number of reads, with the offset of the next item as the cursor.
func servePagedItems(t *testing.T, serverConn net.Conn, turnIDs []string, turns map[string][]any, reads int) {
	initializeFakeAppServer(t, serverConn)
	request := readAppServerRequest(t, serverConn)
	data := make([]any, 0, len(turnIDs))
	for _, turnID := range turnIDs {
		data = append(data, map[string]any{"id": turnID})
	}
	writeAppServerResponse(t, serverConn, request.ID, map[string]any{"data": data})
	for range reads {
		request := readAppServerRequest(t, serverConn)
		items := turns[request.Params["turnId"].(string)]
		start := 0
		if cursor, ok := request.Params["cursor"].(string); ok {
			start, _ = strconv.Atoi(cursor)
		}
		end := min(start+int(request.Params["limit"].(float64)), len(items))
		var next any
		if end < len(items) {
			next = strconv.Itoa(end)
		}
		page := make([]any, 0, end-start)
		for _, item := range items[start:end] {
			page = append(page, map[string]any{"turnId": request.Params["turnId"], "item": item})
		}
		writeAppServerResponse(t, serverConn, request.ID, map[string]any{"data": page, "nextCursor": next})
	}
}

func TestSessionManagerHistoryReadsEveryItemPageOfATurn(t *testing.T) {
	both := []HistoryMessage{
		{ID: "user-old", Role: "user", Text: "question old"},
		{ID: "answer-old", Role: "assistant", Text: "answer old"},
		{ID: "user-new", Role: "user", Text: "question new"},
		{ID: "answer-new", Role: "assistant", Text: "answer new"},
	}
	for _, test := range []struct {
		name      string
		newTools  int
		oldTools  int
		reads     int
		want      []HistoryMessage
		truncated bool
	}{
		{"a turn longer than a page", 2*maxHistoryItemsPage + 5, 1, 4, both, false},
		{"all allowed pages", (maxHistoryItemPages-1)*maxHistoryItemsPage - 2, 1, maxHistoryItemPages, both, false},
		// The excerpt ends where the pages do: no older turn follows a gap.
		{"the newest turn takes all pages", maxHistoryItemPages * maxHistoryItemsPage, 1, maxHistoryItemPages, both[3:], true},
		{"no page is left for the older turn", maxHistoryItemPages*maxHistoryItemsPage - 2, 1, maxHistoryItemPages, both[2:], true},
		{"the older turn is cut", 1, maxHistoryItemPages * maxHistoryItemsPage, maxHistoryItemPages, both[1:], true},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, serverConn := newFakeAppServerClient(t)
			manager := &SessionManager{client: client, sessions: map[string]*ManagedSession{"thread-1": {}}}
			served := serve(serverConn, func() {
				servePagedItems(t, serverConn, []string{"new", "old"}, map[string][]any{
					"new": toolTurn("new", test.newTools), "old": toolTurn("old", test.oldTools),
				}, test.reads)
			})
			history, err := manager.History(testAppServerContext(t), "thread-1")
			if err != nil {
				t.Fatal(err)
			}
			<-served
			if !reflect.DeepEqual(history.Messages, test.want) || history.Truncated != test.truncated {
				t.Fatalf("history=%+v, want messages=%+v and truncated=%v", history, test.want, test.truncated)
			}
		})
	}
}

func TestSessionManagerHistoryRejectsARepeatedItemCursor(t *testing.T) {
	client, serverConn := newFakeAppServerClient(t)
	manager := &SessionManager{client: client, sessions: map[string]*ManagedSession{"thread-1": {}}}
	served := serve(serverConn, func() {
		initializeFakeAppServer(t, serverConn)
		turns := readAppServerRequest(t, serverConn)
		writeAppServerResponse(t, serverConn, turns.ID, map[string]any{"data": []any{map[string]any{"id": "turn-1"}}})
		for range 2 {
			items := readAppServerRequest(t, serverConn)
			writeAppServerResponse(t, serverConn, items.ID, map[string]any{"data": toolTurn("turn-1", 0), "nextCursor": "same"})
		}
	})
	history, err := manager.History(testAppServerContext(t), "thread-1")
	<-served
	if err == nil || !strings.Contains(err.Error(), "repeated a pagination cursor") {
		t.Fatalf("history=%+v, err=%v, want an error for a repeated cursor", history, err)
	}
}
