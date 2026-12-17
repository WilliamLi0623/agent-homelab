package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"strings"
	"testing"
)

func protocolFixture(t *testing.T) (*Store, workerprotocol.Spec) {
	t.Helper()
	db := newTestStore(t)
	ctx := context.Background()
	task := domain.NewTask("task-protocol", "example/repo", "main", "initial", "protocol-idem")
	if _, _, err := db.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	_, a, err := db.StartAttempt(ctx, task.ID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	s := workerprotocol.Spec{Version: 1, TaskID: task.ID, AttemptID: a.ID, Repository: task.Repository, RepositoryIdentity: "sha256:" + strings.Repeat("a", 64), RequestedRef: task.BaseRef, CanonicalRef: "refs/heads/main", BaseCommit: strings.Repeat("b", 40), ObjectFormat: "sha1", Branch: workerprotocol.ExpectedBranch(task.ID, a.ID), ValidationCommand: []string{"true"}, InitialPromptSHA256: workerprotocol.Hash([]byte("initial")), RouteSHA256: strings.Repeat("c", 64)}
	if _, _, err := db.EnsureAttemptExecutionSpec(ctx, AttemptExecutionSpec{TaskID: s.TaskID, AttemptID: s.AttemptID, Branch: s.Branch, ValidationCommand: s.ValidationCommand}); err != nil {
		t.Fatal(err)
	}
	return db, s
}
func startProtocol(t *testing.T, db *Store, s workerprotocol.Spec) ExecutionTurn {
	t.Helper()
	ctx := context.Background()
	if _, _, err := db.PinExecutionInput(ctx, s, "initial", "key-1", strings.Repeat("e", 64)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.RecordExecutionHandle(ctx, s.TaskID, s.AttemptID, "k3s", "job-name", "CREATED"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PinExecutionTarget(ctx, s.TaskID, s.AttemptID, "job-name", "job-uid", "pod-name", "pod-uid"); err != nil {
		t.Fatal(err)
	}
	turn, created, err := db.BeginInitialTurn(ctx, s.TaskID, s.AttemptID)
	if err != nil || !created {
		t.Fatalf("initial=%v created=%v", err, created)
	}
	return turn
}
func successReceipt(turn ExecutionTurn) workerprotocol.TurnReceipt {
	zero := 0
	return workerprotocol.TurnReceipt{Version: 1, Binding: turn.Request.Binding, OperationID: turn.Request.OperationID, Revision: turn.Request.Revision, State: workerprotocol.Succeeded, ThreadID: "thread-1", CommitSHA: strings.Repeat("d", 40), ValidationExitCode: &zero}
}
func TestR4ProtocolPinAndOriginalTargetAreImmutable(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	in, created, err := db.PinExecutionInput(ctx, s, "initial", "key-1", strings.Repeat("e", 64))
	if err != nil || !created || in.Spec.BaseCommit != s.BaseCommit {
		t.Fatal("pin missing", err)
	}
	if _, created, err = db.PinExecutionInput(ctx, s, "initial", "key-1", strings.Repeat("e", 64)); err != nil || created {
		t.Fatal("identical pin not reused", err)
	}
	other := s
	other.BaseCommit = strings.Repeat("e", 40)
	if _, _, err = db.PinExecutionInput(ctx, other, "initial", "key-1", strings.Repeat("e", 64)); err == nil {
		t.Fatal("changed base pin accepted")
	}
	turn := startProtocol(t, db, s)
	if _, err = db.PinExecutionTarget(ctx, s.TaskID, s.AttemptID, "job-name", "job-uid", "other-pod", "other-uid"); err == nil {
		t.Fatal("replacement pod accepted after initial intent")
	}
	replay, created, err := db.BeginInitialTurn(ctx, s.TaskID, s.AttemptID)
	if err != nil || created || replay.Request.OperationID != turn.Request.OperationID {
		t.Fatal("unknown initial start recreated", err)
	}
	h, err := db.GetExecutionHandle(ctx, s.AttemptID)
	if err != nil || h.OperationID != turn.Request.OperationID || h.State != ExecutionHandleUnknown {
		t.Fatal("initial lacks durable external intent", err)
	}
}
func TestR4ProtocolRevisionDefeatsCompletedMessageABA(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	one := startProtocol(t, db, s)
	if err := db.SettleExecutionTurn(ctx, successReceipt(one)); err != nil {
		t.Fatal(err)
	}
	two, err := db.BeginExecutionTurn(ctx, s.TaskID, s.AttemptID, 1, "follow-up")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.SettleExecutionTurn(ctx, successReceipt(two)); err != nil {
		t.Fatal(err)
	}
	if _, _, err = db.BeginExecutionSeal(ctx, s.TaskID, s.AttemptID, 1); err == nil {
		t.Fatal("old successful revision sealed after message ABA")
	}
	seal, created, err := db.BeginExecutionSeal(ctx, s.TaskID, s.AttemptID, 2)
	if err != nil || !created || seal.TurnID != two.Request.OperationID {
		t.Fatal("new revision not sealable", err)
	}
	if _, err = db.BeginExecutionTurn(ctx, s.TaskID, s.AttemptID, 2, "late"); err == nil {
		t.Fatal("message passed sealing fence")
	}
}
func TestR4ProtocolFailureCannotPromoteOldSuccess(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	one := startProtocol(t, db, s)
	if err := db.SettleExecutionTurn(ctx, successReceipt(one)); err != nil {
		t.Fatal(err)
	}
	two, err := db.BeginExecutionTurn(ctx, s.TaskID, s.AttemptID, 1, "fails")
	if err != nil {
		t.Fatal(err)
	}
	failed := workerprotocol.TurnReceipt{Version: 1, Binding: two.Request.Binding, OperationID: two.Request.OperationID, Revision: 2, State: workerprotocol.Failed, ErrorCode: "execution_failed"}
	if err = db.SettleExecutionTurn(ctx, failed); err != nil {
		t.Fatal(err)
	}
	if err = db.SettleExecutionTurn(ctx, successReceipt(one)); err == nil {
		t.Fatal("stale result overwrote current failure")
	}
	if _, _, err = db.BeginExecutionSeal(ctx, s.TaskID, s.AttemptID, 2); err == nil {
		t.Fatal("failed revision sealed as successful")
	}
}
func TestR4ProtocolCancellationInvalidatesSeal(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	one := startProtocol(t, db, s)
	if err := db.SettleExecutionTurn(ctx, successReceipt(one)); err != nil {
		t.Fatal(err)
	}
	seal, _, err := db.BeginExecutionSeal(ctx, s.TaskID, s.AttemptID, 1)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := db.RequestExecutionCancellation(ctx, s.TaskID, s.AttemptID, 1, "cancel-1")
	if err != nil || cancelled.Revision != 2 {
		t.Fatal("cancel has no revision fence", err)
	}
	r := workerprotocol.SealedResult{Version: 1, Binding: seal.Binding, Revision: 1, TurnID: seal.TurnID, SealID: seal.OperationID, State: workerprotocol.Succeeded, ValidationExitCode: 0, ValidationSHA256: s.ValidationDigest(), Artifact: workerprotocol.Artifact{Base: s.BaseCommit, Result: strings.Repeat("d", 40), ObjectFormat: "sha1", Ref: s.Branch, SHA256: strings.Repeat("f", 64), Size: 100}}
	if err = db.SettleExecutionSeal(ctx, r); err == nil {
		t.Fatal("cancelled revision accepted late success")
	}
}
func TestR4ProtocolMigrationAndRawPinFence(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	if _, _, err := db.PinExecutionInput(ctx, s, "initial", "key-1", strings.Repeat("e", 64)); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.db.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version=21`).Scan(&count); err != nil || count != 0 {
		t.Fatal("reserved migration21 was applied", err)
	}
	if err := db.db.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version=22`).Scan(&count); err != nil || count != 1 {
		t.Fatal("migration22 missing", err)
	}
	other := s
	other.BaseCommit = strings.Repeat("e", 40)
	b, _ := json.Marshal(other)
	if _, err := db.db.Exec(`UPDATE execution_inputs SET spec_json=? WHERE attempt_id=?`, string(b), s.AttemptID); err == nil {
		t.Fatal("raw writer changed immutable base")
	}
}

func TestR4ProtocolRejectsUnsendablePromptBeforePin(t *testing.T) {
	t.Parallel()
	for _, prompt := range []string{strings.Repeat("x", workerprotocol.MaxControlBody-512), strings.Repeat("\"", workerprotocol.MaxControlBody/2), "before\x00after"} {
		db, s := protocolFixture(t)
		s.InitialPromptSHA256 = workerprotocol.Hash([]byte(prompt))
		if _, _, err := db.PinExecutionInput(context.Background(), s, prompt, "key-1", strings.Repeat("e", 64)); err == nil {
			t.Error("unencodable initial turn was pinned")
		}
		if _, err := db.GetExecutionInput(context.Background(), s.TaskID, s.AttemptID); !errors.Is(err, ErrExecutionProtocolNotFound) {
			t.Error("rejected prompt left immutable pin", err)
		}
	}
}

func TestFirstPodPinCannotCrossCleanupAdmission(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"idle", ExecutionOperationCancel, ExecutionOperationRelease} {
		t.Run(kind, func(t *testing.T) {
			db, spec := protocolFixture(t)
			ctx := context.Background()
			if _, _, err := db.PinExecutionInput(ctx, spec, "initial", "key-1", strings.Repeat("e", 64)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := db.RecordExecutionHandle(ctx, spec.TaskID, spec.AttemptID, "k3s", "job-name", "RUNNING"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.PinExecutionJob(ctx, spec.TaskID, spec.AttemptID, "job-name", "job-uid"); err != nil {
				t.Fatal(err)
			}
			if kind == ExecutionOperationRelease {
				if _, err := db.BeginExecutionRelease(ctx, spec.TaskID, spec.AttemptID); err != nil {
					t.Fatal(err)
				}
			}
			if kind == ExecutionOperationCancel {
				if _, err := db.BeginExecutionOperation(ctx, "job-name", kind, "RUNNING"); err != nil {
					t.Fatal(err)
				}
			}
			_, err := db.PinExecutionTarget(ctx, spec.TaskID, spec.AttemptID, "job-name", "job-uid", "pod-name", "pod-uid")
			in, readErr := db.GetExecutionInput(ctx, spec.TaskID, spec.AttemptID)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if kind == "idle" {
				if err != nil || in.PodName != "pod-name" {
					t.Fatal("idle pin refused", err)
				}
			} else if err == nil || in.PodName != "" || in.Binding.PodUID != "" {
				t.Error("first target pin crossed cleanup fence")
			}
		})
	}
}
