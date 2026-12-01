package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/api"
	"github.com/WilliamLi0623/agent-homelab/internal/controllerauth"
	"github.com/WilliamLi0623/agent-homelab/internal/orchestrator"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type remoteIntegrationSender struct{ calls int }

func (s *remoteIntegrationSender) SendMessageForAttempt(context.Context, string, string) error {
	s.calls++
	return nil
}

type remoteIntegrationDispatcher struct{ calls int }

func (s *remoteIntegrationDispatcher) Dispatch(context.Context, orchestrator.Request) (orchestrator.Dispatch, error) {
	s.calls++
	return orchestrator.Dispatch{}, nil
}

func TestRemoteControllerUsesSingleAuthenticatedContinuationLedger(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	token := strings.Repeat("controller-fixture-", 3)
	digest := sha256.Sum256([]byte(token))
	principalPath := filepath.Join(t.TempDir(), "principals.json")
	if err := os.WriteFile(principalPath, []byte(`[{"name":"gateway","token_sha256":"`+hex.EncodeToString(digest[:])+`","scopes":["read","task-write","task-cancel","attempt-write","turn"]}]`), 0600); err != nil {
		t.Fatal(err)
	}
	auth, err := controllerauth.LoadPrincipalsFile(principalPath)
	if err != nil {
		t.Fatal(err)
	}
	sender, dispatcher := &remoteIntegrationSender{}, &remoteIntegrationDispatcher{}
	controller := api.NewServerWithDispatcherCompletionReleaseAndMessageSender(db, dispatcher, nil, nil, sender)
	if err := controller.EnableTaskCancellation(remoteIntegrationCancellation{db}); err != nil {
		t.Fatal(err)
	}
	if err := controller.EnableRequestAuth(auth, nil); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(controller)
	defer upstream.Close()
	client, err := NewRemoteController(upstream.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	server, _ := NewRemoteServer(client)
	call := func(name string, input any) any {
		t.Helper()
		args, _ := json.Marshal(input)
		result, err := server.CallTool(ctx, name, args)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return result
	}
	task := call("submit_task", submitTaskArguments{Repository: "owner/repo", BaseRef: "main", Objective: "change", IdempotencyKey: "create-once"}).(SubmitTaskResult)
	again := call("submit_task", submitTaskArguments{Repository: "owner/repo", BaseRef: "main", Objective: "change", IdempotencyKey: "create-once"}).(SubmitTaskResult)
	if !task.Created || again.Created || task.Task.ID != again.Task.ID {
		t.Fatal("Controller intake identity was not preserved")
	}
	attempt := call("start_attempt", startAttemptArguments{TaskID: task.Task.ID, Profile: "worker"}).(RetryTaskResult)
	in := continueTaskArguments{TaskID: task.Task.ID, AttemptID: attempt.Attempt.ID, Body: "continue", IdempotencyKey: "caller-key"}
	first := call("continue_task", in).(ContinueTaskResult)
	second := call("continue_task", in).(ContinueTaskResult)
	if sender.calls != 1 || first.ID != second.ID || first.IdempotencyKey != "caller-key" || second.State != string(store.ContinuationDelivered) {
		t.Fatalf("duplicate continuation or a second ledger: calls=%d first=%+v second=%+v", sender.calls, first, second)
	}
	if saved, err := db.GetContinuation(ctx, first.ID); err != nil || saved.TaskID != task.Task.ID || saved.AttemptID != attempt.Attempt.ID || saved.IdempotencyKey != "caller-key" {
		t.Fatalf("caller key missing from authoritative ledger: %+v %v", saved, err)
	}
	message := call("send_message", sendMessageArguments{TaskID: task.Task.ID, Body: "note"}).(SendMessageResult)
	if message.Message.TaskID != task.Task.ID || message.Message.CreatedAt == "" {
		t.Fatal("authoritative message metadata lost")
	}
	if got := call("get_task", taskArguments{TaskID: task.Task.ID}).(GetTaskResult); got.Task.ID != task.Task.ID {
		t.Fatal("wrong task")
	}
	if got := call("list_tasks", struct{}{}).(ListTasksResult); len(got.Tasks) != 1 {
		t.Fatal("wrong task list")
	}
	_ = call("get_task_events", taskArguments{TaskID: task.Task.ID})
	cold := call("submit_task", submitTaskArguments{Repository: "owner/repo", BaseRef: "main", Objective: "cancel before execution", IdempotencyKey: "cancel-intake"}).(SubmitTaskResult)
	cancelled := call("cancel_task", taskArguments{TaskID: cold.Task.ID}).(CancelTaskResult)
	if cancelled.Pending || cancelled.Task.State != "CANCELLED" {
		t.Fatalf("cold cancellation was not performed by Controller: %+v", cancelled)
	}
	args, _ := json.Marshal(dispatchTaskArguments{TaskID: task.Task.ID, AttemptID: attempt.Attempt.ID, Prompt: "must not dispatch", ValidationCommand: []string{"git", "diff", "--check"}})
	if _, err := server.CallTool(ctx, "dispatch_task", args); err == nil || dispatcher.calls != 0 {
		t.Fatalf("gateway bypassed Controller scope enforcement: calls=%d err=%v", dispatcher.calls, err)
	}
	wrong, _ := NewRemoteController(upstream.URL, strings.Repeat("wrong-", 8))
	if _, err := wrong.CallTool(ctx, "list_tasks", json.RawMessage(`{}`)); err == nil {
		t.Fatal("wrong Controller credential accepted")
	}
}

type remoteIntegrationCancellation struct{ db *store.Store }

func (c remoteIntegrationCancellation) RequestCancellation(ctx context.Context, task string, in store.CancellationRequest) (store.ExecutionMaintenance, error) {
	return c.db.RequestTaskCancellation(ctx, task, in)
}
