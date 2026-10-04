package codexsession

import "testing"

func TestAppServerClientDefaultModelFollowsPages(t *testing.T) {
	client, serverConn := newFakeAppServerClient(t)
	serverDone := make(chan error, 1)
	go func() {
		initializeFakeAppServer(t, serverConn)
		first := readAppServerRequest(t, serverConn)
		if first.Method != "model/list" {
			serverDone <- errorsForTest("expected model/list")
			return
		}
		writeAppServerResponse(t, serverConn, first.ID, map[string]any{
			"data":       []any{map[string]any{"id": "other", "model": "other", "isDefault": false}},
			"nextCursor": "page-2",
		})
		second := readAppServerRequest(t, serverConn)
		if second.Params["cursor"] != "page-2" {
			serverDone <- errorsForTest("second model/list did not send the cursor")
			return
		}
		writeAppServerResponse(t, serverConn, second.ID, map[string]any{
			"data": []any{map[string]any{"id": "model-a", "model": "model-a", "isDefault": true, "defaultReasoningEffort": "medium",
				"supportedReasoningEfforts": []any{map[string]any{"reasoningEffort": "low"}, map[string]any{"reasoningEffort": "medium"}}}},
			"nextCursor": nil,
		})
		serverDone <- nil
	}()

	model, err := client.DefaultModel(testAppServerContext(t))
	if err != nil || model.Model != "model-a" || model.DefaultReasoningEffort != "medium" || len(model.SupportedReasoningEfforts) != 2 {
		t.Fatalf("DefaultModel() = %+v, %v", model, err)
	}
	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
}
