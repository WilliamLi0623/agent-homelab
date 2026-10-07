package sessionruntime

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestReconcileDestroyClearFailureKeepsRetryableTail(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "delete-tail.sqlite")
	runtime := &fakeRuntime{available: true}
	db, manager := setupManagerAt(t, path, runtime)
	createReadyRuntime(t, manager)
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	runtime.onMutationObserve = func(upid string) (MutationTaskObservation, error) {
		if strings.Contains(upid, ":destroy:") {
			return MutationTaskObservation{}, ErrOutcomeUnknown
		}
		return MutationTaskObservation{UPID: upid, Node: "pve-node", Complete: true, Status: "stopped", ExitStatus: "OK"}, nil
	}
	if err := manager.Delete(ctx, "session-a", "epoch-a", true); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	fixture, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	if _, err := fixture.Exec(`CREATE TRIGGER test_block_workspace_clear BEFORE UPDATE OF workspace_volume_id ON sessions WHEN COALESCE(NEW.workspace_volume_id,'')='' BEGIN SELECT RAISE(ABORT,'test: workspace clear blocked'); END`); err != nil {
		t.Fatal(err)
	}
	runtime.onMutationObserve = nil
	if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); err == nil {
		t.Fatal("workspace clear failure hidden")
	}
	tuple, err := db.ReadBindingTuple(ctx, "binding-a")
	if err != nil || tuple.State != "UNKNOWN" || tuple.PendingOperation != "delete" || tuple.TailOpID == "" || tuple.OpID != "" {
		t.Fatalf("failed atomic cleanup lost retryable tail: %+v %v", tuple, err)
	}
	if _, err := fixture.Exec(`DROP TRIGGER test_block_workspace_clear`); err != nil {
		t.Fatal(err)
	}
	before := len(runtime.mutationCalls)
	got, err := manager.Reconcile(ctx, "session-a", "epoch-a")
	if err != nil || got.State != "DELETED" || len(runtime.mutationCalls) != before {
		t.Fatalf("tail retry=%+v %v", got, err)
	}
	session, err := db.GetSession(ctx, "session-a")
	if err != nil || session.WorkspaceVolumeID != "" {
		t.Fatalf("workspace record=%+v %v", session, err)
	}
	history, err := db.ListSessionRuntimeBindingHistory(ctx, "session-a", "epoch-a")
	if err != nil || len(history) != 1 {
		t.Fatalf("archive not atomic/exactly once: %+v %v", history, err)
	}
}
