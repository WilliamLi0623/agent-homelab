package codexsession

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"reflect"
	"testing"
	"time"
)

// Captured from codex-cli 0.180.0 over `app-server --listen stdio://` in a new
// process, with a temporary CODEX_HOME and loopback providers; identifiers, the
// directory and one provider name are replaced. Three things in it matter:
//   - a thread that this client started is recorded with the source "vscode", and
//     sourceKinds ["appServer"] returns none of them;
//   - thread/list reports threadSource null for every thread, and only thread/read
//     and thread/resume return the marker;
//   - without modelProviders only the threads of the configured default provider are
//     listed; an empty list returned those of both.
//
// The second thread was started without a threadSource.
type capturedRecovery struct {
	List struct {
		Data []map[string]any `json:"data"`
	} `json:"list"`
	ThreadSourceOnRead map[string]*string `json:"threadSourceOnRead"`
}

func loadCapturedRecovery(t *testing.T) capturedRecovery {
	t.Helper()
	raw, err := os.ReadFile("testdata/thread_recovery_codex_0.180.0.json")
	if err != nil {
		t.Fatal(err)
	}
	var captured capturedRecovery
	if err := json.Unmarshal(raw, &captured); err != nil {
		t.Fatal(err)
	}
	return captured
}

// recordedAppServer answers as the captured App Server did: thread/list applies
// the source and provider filters and hides the marker, thread/read shows it.
type recordedAppServer struct {
	threads []map[string]any
	marker  map[string]*string
	methods []string
}

func (s *recordedAppServer) serve(t *testing.T, conn net.Conn) {
	go func() {
		initializeFakeAppServer(t, conn)
		_ = conn.SetReadDeadline(time.Time{})
		lines := bufio.NewScanner(conn)
		for lines.Scan() {
			var request appServerRequest
			if json.Unmarshal(lines.Bytes(), &request) != nil {
				return
			}
			id, _ := request.Params["threadId"].(string)
			s.methods = append(s.methods, request.Method+" "+id)
			switch request.Method {
			case "thread/list":
				data := []any{}
				for _, thread := range s.threads {
					if matchesFilter(request.Params["sourceKinds"], thread["source"], "vscode") && matchesFilter(request.Params["modelProviders"], thread["modelProvider"], "openai") {
						data = append(data, thread)
					}
				}
				writeAppServerResponse(t, conn, request.ID, map[string]any{"data": data, "nextCursor": nil})
			case "thread/read", "thread/resume":
				for _, thread := range s.threads {
					if thread["id"] != id {
						continue
					}
					full := map[string]any{}
					for key, value := range thread {
						full[key] = value
					}
					if marker := s.marker[id]; marker != nil {
						full["threadSource"] = *marker
					}
					writeAppServerResponse(t, conn, request.ID, map[string]any{"thread": full, "modelProvider": full["modelProvider"], "model": full["model"], "reasoningEffort": full["reasoningEffort"], "approvalPolicy": "on-request"})
				}
			}
		}
	}()
}

// matchesFilter treats an absent filter as the server does, as its default value,
// and an empty provider list as all providers.
func matchesFilter(filter, value any, absent string) bool {
	values, given := filter.([]any)
	if !given {
		return value == absent
	}
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return len(values) == 0
}

func TestRecoverListedThreadsFindsThreadsAsTheAppServerRecordsThem(t *testing.T) {
	captured := loadCapturedRecovery(t)
	client, serverConn := newFakeAppServerClient(t)
	manager, err := NewSessionManager(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	server := &recordedAppServer{threads: captured.List.Data, marker: captured.ThreadSourceOnRead}
	server.serve(t, serverConn)
	sessions, err := manager.RecoverListedThreads(testAppServerContext(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Thread.ID != "0199c1de-7a00-7000-8000-000000000012" || sessions[0].Pin.Mode != "quota_fallback" || sessions[0].Pin.CreatedAt.Unix() != 1798204889 {
		t.Fatalf("recovered sessions=%+v, want the one thread with this client's marker", sessions)
	}
}

// Neither a thread of another client nor one with a route this version does not
// know may be claimed, cost a request, or keep the others from being recovered.
func TestRecoverListedThreadsLeavesOtherThreadsAlone(t *testing.T) {
	thread := func(id, originator, model string) map[string]any {
		return map[string]any{"id": id, "originator": originator, "source": "vscode", "threadSource": nil, "modelProvider": "openai", "model": model, "reasoningEffort": "medium"}
	}
	marker := stringPointer(sessionUIServiceName)
	server := &recordedAppServer{
		threads: []map[string]any{thread("desktop", "Codex Desktop", "gpt-6.3-astra"), thread("old-route", sessionUIServiceName, "gpt-6-luna"), thread("own", sessionUIServiceName, "gpt-6.3-astra")},
		marker:  map[string]*string{"old-route": marker, "own": marker},
	}
	client, serverConn := newFakeAppServerClient(t)
	manager, err := NewSessionManager(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	server.serve(t, serverConn)
	sessions, err := manager.RecoverListedThreads(testAppServerContext(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Thread.ID != "own" {
		t.Fatalf("recovered sessions=%+v", sessions)
	}
	if want := []string{"thread/list ", "thread/read own", "thread/resume own"}; !reflect.DeepEqual(server.methods, want) {
		t.Fatalf("requests=%q, want %q", server.methods, want)
	}
}

// An App Server that lists no model or effort does not hide this client's threads.
func TestMayBeRecoveredKeepsAThreadWithoutListedRoute(t *testing.T) {
	if !mayBeRecovered(AppServerThread{ID: "own", ModelProvider: "openai"}) {
		t.Fatal("a thread whose route was not reported was left out")
	}
}

func TestReadThreadRejectsAnotherThread(t *testing.T) {
	client, serverConn := newFakeAppServerClient(t)
	go func() {
		initializeFakeAppServer(t, serverConn)
		request := readAppServerRequest(t, serverConn)
		writeAppServerResponse(t, serverConn, request.ID, map[string]any{"thread": map[string]any{"id": "other", "threadSource": sessionUIServiceName}})
	}()
	if thread, err := client.ReadThread(testAppServerContext(t), "own"); err == nil {
		t.Fatalf("thread=%+v, want an error", thread)
	}
}
