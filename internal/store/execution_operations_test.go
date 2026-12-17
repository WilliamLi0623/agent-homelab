package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

func operationFixture(t *testing.T, attemptID string) (*Store, string) {
	t.Helper()
	database := newTestStore(t)
	task, _, err := database.CreateTask(context.Background(), domain.NewTask("task-"+attemptID, "example.invalid/repo", "main", "active operation fixture", "operation-"+attemptID))
	if err != nil {
		t.Fatal(err)
	}
	insertAttempt(t, database, attemptID, task.ID, 1, domain.AttemptCreated)
	return database, task.ID
}

func TestBeginExecutionCreateIsExclusivePerAttempt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, task := operationFixture(t, "attempt-create")
	const callers = 8
	var wg sync.WaitGroup
	created := make(chan bool, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, ok, err := database.BeginExecutionCreate(ctx, task, "attempt-create", "k3s", "job-create")
			if err != nil {
				t.Errorf("BeginExecutionCreate: %v", err)
			}
			created <- ok
		}()
	}
	wg.Wait()
	close(created)
	winners := 0
	for ok := range created {
		if ok {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("creations acquired = %d, want exactly 1", winners)
	}
	handle, err := database.GetExecutionHandle(ctx, "attempt-create")
	if err != nil {
		t.Fatal(err)
	}
	if handle.State != ExecutionHandleUnknown || handle.OperationID == "" || handle.OperationKind != ExecutionOperationCreate || !handle.Unresolved() {
		t.Fatalf("intent row = %+v, want an unresolved CREATE operation", handle)
	}
}

func TestBeginExecutionCreateRefusesAnAttemptThatIsNotTheTasks(t *testing.T) {
	t.Parallel()
	database, _ := operationFixture(t, "attempt-foreign")
	if _, _, err := database.BeginExecutionCreate(context.Background(), "another-task", "attempt-foreign", "k3s", "job"); !errors.Is(err, ErrAttemptNotFound) {
		t.Fatalf("BeginExecutionCreate() = %v, want ErrAttemptNotFound", err)
	}
}

func TestExecutionOperationIsAcquiredOnceAndResolvedByItsIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, task := operationFixture(t, "attempt-op")
	if _, _, err := database.RecordExecutionHandle(ctx, task, "attempt-op", "k3s", "job-op", "RUNNING"); err != nil {
		t.Fatal(err)
	}
	// Wrong observed state, and UNKNOWN as an observed state, acquire nothing.
	if _, err := database.BeginExecutionOperation(ctx, "job-op", ExecutionOperationCancel, "CREATED"); !errors.Is(err, ErrExecutionOperationInFlight) {
		t.Fatalf("acquire from the wrong state = %v, want ErrExecutionOperationInFlight", err)
	}
	if _, err := database.BeginExecutionOperation(ctx, "job-op", ExecutionOperationCancel, ExecutionHandleUnknown); err == nil {
		t.Fatal("acquired an operation from an UNKNOWN observation")
	}
	if _, err := database.BeginExecutionOperation(ctx, "missing-job", ExecutionOperationCancel, "RUNNING"); !errors.Is(err, ErrExecutionHandleNotFound) {
		t.Fatalf("acquire on a missing handle = %v, want ErrExecutionHandleNotFound", err)
	}
	first, err := database.BeginExecutionOperation(ctx, "job-op", ExecutionOperationCancel, "RUNNING")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.BeginExecutionOperation(ctx, "job-op", ExecutionOperationCancel, "RUNNING"); !errors.Is(err, ErrExecutionOperationInFlight) {
		t.Fatalf("second acquire = %v, want ErrExecutionOperationInFlight", err)
	}
	// An observation of the state read before the acquire cannot overwrite it.
	if err := database.UpdateExecutionHandleStateIf(ctx, "job-op", "RUNNING", "SUCCEEDED"); !errors.Is(err, ErrExecutionHandleStale) {
		t.Fatalf("stale observation write = %v, want ErrExecutionHandleStale", err)
	}
	// Nor can a different operation's identity settle it.
	if err := database.ResolveExecutionOperation(ctx, "attempt-op", "operation-of-someone-else", "job-op", "RUNNING"); !errors.Is(err, ErrExecutionHandleStale) {
		t.Fatalf("resolve with a foreign operation identity = %v, want ErrExecutionHandleStale", err)
	}
	if err := database.ResolveExecutionOperation(ctx, "attempt-op", first, "job-op", "RUNNING"); err != nil {
		t.Fatal(err)
	}
	if err := database.ResolveExecutionOperation(ctx, "attempt-op", first, "job-op", "FAILED"); !errors.Is(err, ErrExecutionHandleStale) {
		t.Fatalf("second resolve of the same operation = %v, want ErrExecutionHandleStale", err)
	}
	handle, err := database.GetExecutionHandle(ctx, "attempt-op")
	if err != nil {
		t.Fatal(err)
	}
	if handle.State != "RUNNING" || handle.Unresolved() {
		t.Fatalf("handle after resolution = %+v", handle)
	}
	// A later acquire gets a different identity: the occurrences never alias.
	second, err := database.BeginExecutionOperation(ctx, "job-op", ExecutionOperationCancel, "RUNNING")
	if err != nil || second == first {
		t.Fatalf("second occurrence identity = %q (first %q), err = %v; want a distinct identity", second, first, err)
	}
}

func TestAbandonExecutionCreateActsOnlyOnItsOwnCreateIntent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, task := operationFixture(t, "attempt-abandon")
	handle, _, err := database.BeginExecutionCreate(ctx, task, "attempt-abandon", "k3s", "job-abandon")
	if err != nil {
		t.Fatal(err)
	}
	if err := database.AbandonExecutionCreate(ctx, "attempt-abandon", "another-operation"); !errors.Is(err, ErrExecutionHandleStale) {
		t.Fatalf("abandon with a foreign identity = %v, want ErrExecutionHandleStale", err)
	}
	if err := database.AbandonExecutionCreate(ctx, "attempt-abandon", handle.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.GetExecutionHandle(ctx, "attempt-abandon"); !errors.Is(err, ErrExecutionHandleNotFound) {
		t.Fatalf("handle after abandoning its create intent = %v, want not found", err)
	}
	// A cancel intent is not a create intent and is never abandoned.
	if _, _, err := database.RecordExecutionHandle(ctx, task, "attempt-abandon", "k3s", "job-abandon", "RUNNING"); err != nil {
		t.Fatal(err)
	}
	cancel, err := database.BeginExecutionOperation(ctx, "job-abandon", ExecutionOperationCancel, "RUNNING")
	if err != nil {
		t.Fatal(err)
	}
	if err := database.AbandonExecutionCreate(ctx, "attempt-abandon", cancel); !errors.Is(err, ErrExecutionHandleStale) {
		t.Fatalf("abandon of a cancel intent = %v, want ErrExecutionHandleStale", err)
	}
}

func TestBindExecutionOperationTargetKeepsTheOperationUnresolved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, task := operationFixture(t, "attempt-bind")
	handle, _, err := database.BeginExecutionCreate(ctx, task, "attempt-bind", "k3s", "unknown:attempt-bind")
	if err != nil {
		t.Fatal(err)
	}
	if err := database.BindExecutionOperationTarget(ctx, "attempt-bind", handle.OperationID, "job-learned"); err != nil {
		t.Fatal(err)
	}
	loaded, err := database.GetExecutionHandle(ctx, "attempt-bind")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ExternalID != "job-learned" || loaded.OperationID != handle.OperationID || !loaded.Unresolved() {
		t.Fatalf("handle after binding = %+v, want the learned identity on the same unresolved operation", loaded)
	}
}

func TestBeginExecutionReleaseIsTheExclusiveAdmissionOfTheAttempt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, task := operationFixture(t, "attempt-release")
	if _, _, err := database.RecordExecutionHandle(ctx, task, "attempt-release", "k3s", "job-release", "RUNNING"); err != nil {
		t.Fatal(err)
	}
	first, err := database.BeginExecutionRelease(ctx, task, "attempt-release")
	if err != nil || !first.Held || first.OperationID == "" {
		t.Fatalf("BeginExecutionRelease() = %+v, %v", first, err)
	}
	// Every executor acquire is refused for the lifetime of the release.
	if _, err := database.BeginExecutionOperation(ctx, "job-release", ExecutionOperationCancel, "RUNNING"); !errors.Is(err, ErrExecutionOperationInFlight) {
		t.Fatalf("executor acquire during a release = %v, want ErrExecutionOperationInFlight", err)
	}
	if err := database.UpdateExecutionHandleStateIf(ctx, "job-release", "RUNNING", "SUCCEEDED"); !errors.Is(err, ErrExecutionHandleStale) {
		t.Fatalf("observation write during a release = %v, want ErrExecutionHandleStale", err)
	}
	// A restarted or overlapping release adopts the same admission.
	again, err := database.BeginExecutionRelease(ctx, task, "attempt-release")
	if err != nil || again.OperationID != first.OperationID {
		t.Fatalf("second BeginExecutionRelease() = %+v, %v; want the same admission", again, err)
	}
	handle, err := database.GetExecutionHandle(ctx, "attempt-release")
	if err != nil || handle.OperationKind != ExecutionOperationRelease || !handle.Unresolved() {
		t.Fatalf("handle = %+v, %v", handle, err)
	}
	if err := database.EndExecutionRelease(ctx, task, "attempt-release"); err != nil {
		t.Fatal(err)
	}
	handle, err = database.GetExecutionHandle(ctx, "attempt-release")
	if err != nil || handle.Unresolved() || handle.State != ExecutionHandleReleased {
		t.Fatalf("handle after the release = %+v, %v; want RELEASED", handle, err)
	}
}

func TestBeginExecutionReleaseIsRefusedByAnUnresolvedOperation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, task := operationFixture(t, "attempt-busy")
	if _, _, err := database.RecordExecutionHandle(ctx, task, "attempt-busy", "k3s", "job-busy", "RUNNING"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BeginExecutionOperation(ctx, "job-busy", ExecutionOperationCancel, "RUNNING"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BeginExecutionRelease(ctx, task, "attempt-busy"); !errors.Is(err, ErrExecutionOperationInFlight) {
		t.Fatalf("BeginExecutionRelease() over an unresolved CANCEL = %v, want ErrExecutionOperationInFlight", err)
	}
}

func TestBeginExecutionReleaseExcludesACreationUnderAPlaceholder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, task := operationFixture(t, "attempt-placeholder")
	admission, err := database.BeginExecutionRelease(ctx, task, "attempt-placeholder")
	if err != nil || !admission.Held {
		t.Fatalf("BeginExecutionRelease() = %+v, %v", admission, err)
	}
	if _, created, err := database.BeginExecutionCreate(ctx, task, "attempt-placeholder", "k3s", "job-new"); err != nil || created {
		t.Fatalf("BeginExecutionCreate() under a release = created %t, %v; want it refused", created, err)
	}
	if err := database.EndExecutionRelease(ctx, task, "attempt-placeholder"); err != nil {
		t.Fatal(err)
	}
	// The placeholder is the durable record that the execution is over: it
	// stays, it is RELEASED, and creation for the attempt stays closed.
	handle, err := database.GetExecutionHandle(ctx, "attempt-placeholder")
	if err != nil || handle.State != ExecutionHandleReleased || handle.Unresolved() {
		t.Fatalf("placeholder after the release = %+v, %v; want a retained RELEASED row", handle, err)
	}
	if _, created, err := database.BeginExecutionCreate(ctx, task, "attempt-placeholder", "k3s", "job-new"); err != nil || created {
		t.Fatalf("BeginExecutionCreate() after the release = created %t, %v; want it refused", created, err)
	}
	if _, err := database.BeginExecutionRelease(ctx, task, "attempt-placeholder"); !errors.Is(err, ErrExecutionReleased) {
		t.Fatalf("BeginExecutionRelease() after the release = %v, want ErrExecutionReleased", err)
	}
}

func TestBeginExecutionReleaseHasNothingToCoordinateForAnUnknownAttempt(t *testing.T) {
	t.Parallel()
	database := newTestStore(t)
	admission, err := database.BeginExecutionRelease(context.Background(), "task", "attempt-never-created")
	if err != nil || admission.Held {
		t.Fatalf("BeginExecutionRelease() = %+v, %v; want nothing held", admission, err)
	}
}

func TestReleaseAdmissionAndProgressWaitForConcurrentWriter(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"admission", "progress"} {
		t.Run(kind, func(t *testing.T) {
			db, spec := protocolFixture(t)
			turn := startProtocol(t, db, spec)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := db.SettleExecutionTurn(ctx, successReceipt(turn)); err != nil {
				t.Fatal(err)
			}
			var sequence int
			var databaseName, path string
			if err := db.db.QueryRow("PRAGMA database_list").Scan(&sequence, &databaseName, &path); err != nil {
				t.Fatal(err)
			}
			other, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			tx, finish, err := db.beginImmediate(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer finish(false)
			if _, err = tx.ExecContext(ctx, "UPDATE execution_handles SET state='RUNNING' WHERE attempt_id=?", spec.AttemptID); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				var e error
				if kind == "admission" {
					_, e = other.BeginExecutionRelease(ctx, spec.TaskID, spec.AttemptID)
				} else {
					_, _, e = other.EnsureReleaseProgress(ctx, ReleaseProgressRequest{TaskID: spec.TaskID, AttemptID: spec.AttemptID, VMID: 3000, Generation: "sha256:" + strings.Repeat("a", 64), KubeNode: "worker-test"})
				}
				done <- e
			}()
			select {
			case err := <-done:
				t.Fatalf("did not wait for writer: %v", err)
			case <-time.After(200 * time.Millisecond):
			}
			if err = finish(true); err != nil {
				t.Fatal(err)
			}
			if err = <-done; err != nil {
				t.Fatal("writer wait failed", err)
			}
		})
	}
}

// The admission matrix above deliberately varies handles on an active task.
// Terminal tasks separately refuse fresh external effects, including a FAILED
// task that previously happened to be used as an unrelated row fixture.
func TestTerminalTaskCannotAcquireFreshExecutionOrCapacity(t *testing.T) {
	t.Parallel()
	for _, state := range []domain.TaskState{domain.TaskSucceeded, domain.TaskFailed, domain.TaskBlocked, domain.TaskCancelled} {
		t.Run(string(state), func(t *testing.T) {
			db, task := operationFixture(t, "terminal-attempt")
			if _, err := db.db.Exec(`UPDATE tasks SET state=? WHERE id=?`, state, task); err != nil {
				t.Fatal(err)
			}
			if _, created, err := db.BeginExecutionCreate(context.Background(), task, "terminal-attempt", "k3s", "job"); created || !errors.Is(err, ErrCancellationRequested) {
				t.Fatalf("terminal CREATE admitted: created=%v err=%v", created, err)
			}
			if _, created, err := db.ClaimCapacity(context.Background(), CapacityClaimRequest{TaskID: task, AttemptID: "terminal-attempt", Generation: "generation", Priority: 1}); created || !errors.Is(err, ErrCancellationRequested) {
				t.Fatalf("terminal capacity admitted: created=%v err=%v", created, err)
			}
		})
	}
}
