package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

func failedSetupAttempt(t *testing.T, detail string) (*store.Store, string, string) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	task, _, err := db.CreateTask(ctx, domain.NewTask("task-setup", "example/repo", "main", "initial", "setup-idem"))
	if err != nil {
		t.Fatal(err)
	}
	_, a, err := db.StartAttempt(ctx, task.ID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	s := wp.Spec{Version: 1, TaskID: task.ID, AttemptID: a.ID, Repository: task.Repository, RepositoryIdentity: "sha256:" + strings.Repeat("a", 64), RequestedRef: task.BaseRef, CanonicalRef: "refs/heads/main", BaseCommit: strings.Repeat("b", 40), ObjectFormat: "sha1", Branch: wp.ExpectedBranch(task.ID, a.ID), ValidationCommand: []string{"true"}, InitialPromptSHA256: wp.Hash([]byte("initial")), RouteSHA256: strings.Repeat("c", 64)}
	if _, _, err = db.EnsureAttemptExecutionSpec(ctx, store.AttemptExecutionSpec{TaskID: s.TaskID, AttemptID: s.AttemptID, Branch: s.Branch, ValidationCommand: s.ValidationCommand}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = db.PinExecutionInput(ctx, s, "initial", "key-1", strings.Repeat("e", 64)); err != nil {
		t.Fatal(err)
	}
	if _, _, err = db.RecordExecutionHandle(ctx, s.TaskID, s.AttemptID, "k3s", "job-name", "CREATED"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.PinExecutionTarget(ctx, s.TaskID, s.AttemptID, "job-name", "job-uid", "pod-name", "pod-uid"); err != nil {
		t.Fatal(err)
	}
	turn, _, err := db.BeginInitialTurn(ctx, s.TaskID, s.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.SettleExecutionTurn(ctx, wp.TurnReceipt{Version: 1, Binding: turn.Request.Binding, OperationID: turn.Request.OperationID, Revision: 1, State: wp.Failed, ErrorCode: "setup_failed", ErrorDetail: detail}); err != nil {
		t.Fatal(err)
	}
	return db, task.ID, a.ID
}

func TestListAttemptsExposesSetupFailureDetail(t *testing.T) {
	t.Parallel()
	for _, detail := range []string{"source.budget/tool_unsupported:git", ""} {
		db, taskID, attemptID := failedSetupAttempt(t, detail)
		server := NewServer(db)
		listed := httptest.NewRecorder()
		server.ServeHTTP(listed, httptest.NewRequest(http.MethodGet, "/v1/tasks/"+taskID+"/attempts", nil))
		if listed.Code != http.StatusOK {
			t.Fatalf("status = %d body = %s", listed.Code, listed.Body.String())
		}
		var response listAttemptsResponse
		if err := json.Unmarshal(listed.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if len(response.Attempts) != 1 || response.Attempts[0].ID != attemptID || response.Attempts[0].FailureCode != "setup_failed" || response.Attempts[0].FailureDetail != detail {
			t.Fatalf("attempts = %+v", response.Attempts)
		}
		if detail == "" && strings.Contains(listed.Body.String(), "failure_detail") {
			t.Fatal("empty detail serialized")
		}
	}
}
