package codexsession

import (
	"context"
	"testing"
)

func TestSessionThreadObservationDoesNotFilterSourceKinds(t *testing.T) {
	client, serverConn := newFakeAppServerClient(t)
	observer, ok := any(client).(interface {
		ListSessionThreads(context.Context, int, string) (ThreadPage, error)
	})
	if !ok {
		t.Fatal("missing unfiltered Session observation API")
	}
	filtered := make(chan bool, 1)
	go func() {
		initializeFakeAppServer(t, serverConn)
		request := readAppServerRequest(t, serverConn)
		_, hasSourceFilter := request.Params["sourceKinds"]
		filtered <- hasSourceFilter || request.Method != "thread/list" || request.Params["cursor"] != "page-a"
		writeAppServerResponse(t, serverConn, request.ID, map[string]any{
			"data":       []any{map[string]any{"id": "app-server-thread"}, map[string]any{"id": "other-source-thread"}},
			"nextCursor": "page-b",
		})
	}()
	page, err := observer.ListSessionThreads(testAppServerContext(t), 100, "page-a")
	if err != nil {
		t.Fatal(err)
	}
	if <-filtered || len(page.Threads) != 2 || page.NextCursor != "page-b" {
		t.Fatalf("Session observation filtered or dropped a cursor: %+v", page)
	}
}
