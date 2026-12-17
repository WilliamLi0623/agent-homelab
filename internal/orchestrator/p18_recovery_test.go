package orchestrator

import (
	"context"
	"errors"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func p18Reopen(t *testing.T, database *store.Store, path string) *store.Store {
	t.Helper()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	return reopened
}

func p18RealBroker(database *store.Store, proxmox *adapterRuntime, kubernetes *p18Runtime) *Broker {
	adapter := NewCapacityAdapter(database, capacity.NewManager(proxmox, capacity.VMIDRange{Min: 3000, Max: 3899}), 3900)
	return New(adapter, k3s.New(kubernetes, database))
}

// P18 cell C14a, restart between capacity CREATION and Job submit: the worker
// was created and the claim is complete, the Job was never submitted. After
// restart a dispatch completes the submission without a second Proxmox create.
// The earlier checkpoint (restart right after the durable reservation, before
// any worker create) is C14b, TestP18RestartAfterReservationBeforeWorkerCreate...
func TestP18RestartBetweenCapacityIntentAndJobSubmitCompletesWithoutSecondCreate(t *testing.T) {
	t.Parallel()
	database, path, task, attempt := p18Fixture(t)
	proxmox := &adapterRuntime{}
	adapter := NewCapacityAdapter(database, capacity.NewManager(proxmox, capacity.VMIDRange{Min: 3000, Max: 3899}), 3900)
	before, err := adapter.Create(context.Background(), ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID})
	if err != nil {
		t.Fatal(err)
	}
	// The Controller process dies here: the claim exists, no Job was submitted.
	database = p18Reopen(t, database, path)
	kubernetes := &p18Runtime{}
	dispatch, err := p18RealBroker(database, proxmox, kubernetes).Dispatch(context.Background(), p18Request(task, attempt))
	if err != nil {
		t.Fatalf("Dispatch() after restart = %v", err)
	}
	if proxmox.createCalls != 1 || kubernetes.created != 1 {
		t.Fatalf("proxmox creates=%d job creates=%d, want 1 and 1", proxmox.createCalls, kubernetes.created)
	}
	if dispatch.Claim.VMID != before.VMID || dispatch.Claim.Generation != before.Generation {
		t.Fatalf("claim identity changed across restart: before=%+v after=%+v", before, dispatch.Claim)
	}
}

// P18 cell (c) restart after submit: both side effects are durable. A
// re-dispatch after restart reuses them and submits nothing.
func TestP18RestartAfterSubmitReusesClaimAndJobWithoutResubmitting(t *testing.T) {
	t.Parallel()
	database, path, task, attempt := p18Fixture(t)
	proxmox := &adapterRuntime{}
	kubernetes := &p18Runtime{}
	first, err := p18RealBroker(database, proxmox, kubernetes).Dispatch(context.Background(), p18Request(task, attempt))
	if err != nil {
		t.Fatal(err)
	}
	database = p18Reopen(t, database, path)
	second, err := p18RealBroker(database, proxmox, kubernetes).Dispatch(context.Background(), p18Request(task, attempt))
	if err != nil {
		t.Fatalf("Dispatch() after restart = %v", err)
	}
	if proxmox.createCalls != 1 || kubernetes.created != 1 || first.Job.ID != second.Job.ID || first.Claim.VMID != second.Claim.VMID {
		t.Fatalf("proxmox creates=%d job creates=%d first=%+v second=%+v; want no resubmission", proxmox.createCalls, kubernetes.created, first, second)
	}
}

// P18 cell (c) restart while the Job create is UNKNOWN: the UNKNOWN handle is
// durable, so after restart the create is neither replayed nor resolved by
// guessing, and the observation loop reports it instead of advancing.
func TestP18RestartWithUnknownCreateNeverReplaysAndObservationReportsUnknown(t *testing.T) {
	t.Parallel()
	database, path, task, attempt := p18Fixture(t)
	proxmox := &adapterRuntime{}
	kubernetes := &p18Runtime{createErr: k3s.ErrUnknown}
	if _, err := p18RealBroker(database, proxmox, kubernetes).Dispatch(context.Background(), p18Request(task, attempt)); !errors.Is(err, k3s.ErrUnknown) {
		t.Fatalf("first Dispatch() = %v, want ErrUnknown", err)
	}
	database = p18Reopen(t, database, path)
	// A repeated dispatch after the restart must fail against the durable
	// UNKNOWN handle instead of resubmitting or returning a usable Job.
	if dispatch, err := p18RealBroker(database, proxmox, kubernetes).Dispatch(context.Background(), p18Request(task, attempt)); err == nil {
		t.Fatalf("Dispatch() after restart succeeded with %+v while the create is UNKNOWN", dispatch)
	}
	p18Spec(t, database, task, attempt)
	executor := k3s.New(kubernetes, database)
	loop := NewObservationLoop(database, NewLegacyResultConsumer(database, executor, &releaseCapacity{}))
	report, err := loop.RunOnce(context.Background())
	if err != nil || report.Unknown != 1 || report.Completed != 0 {
		t.Fatalf("report=%+v err=%v; want one UNKNOWN and no completion", report, err)
	}
	if kubernetes.created != 1 || kubernetes.observes != 0 {
		t.Fatalf("job creates=%d observes=%d; UNKNOWN must not be replayed or probed through the unresolved handle", kubernetes.created, kubernetes.observes)
	}
	got, err := database.GetAttempt(context.Background(), task.ID, attempt.ID)
	if err != nil || got.State == domain.AttemptCompleted {
		t.Fatalf("attempt=%+v err=%v; UNKNOWN must never become success", got, err)
	}
}

// P18 cell (d) executor loss: the runtime can no longer find the Job and
// answers UNKNOWN. The handle turns UNKNOWN, completion is refused, the runtime
// is not asked again, capacity is not released, and no result is collected.
func TestP18ExecutorLossBecomesUnknownWithoutReplayCompletionOrRelease(t *testing.T) {
	t.Parallel()
	database, _, task, attempt := p18Fixture(t)
	ctx := context.Background()
	kubernetes := &p18Runtime{}
	releaser := &releaseCapacity{}
	if _, err := New(&fakeCapacity{}, k3s.New(kubernetes, database)).Dispatch(ctx, p18Request(task, attempt)); err != nil {
		t.Fatal(err)
	}
	p18Spec(t, database, task, attempt)
	if _, _, err := database.ClaimCapacity(ctx, store.CapacityClaimRequest{TaskID: task.ID, AttemptID: attempt.ID, Generation: "gen-p18", Priority: 1}); err != nil {
		t.Fatal(err)
	}
	kubernetes.observeErr = k3s.ErrUnknown
	loop := NewObservationLoop(database, NewLegacyResultConsumer(database, k3s.New(kubernetes, database), releaser))
	for pass := 0; pass < 3; pass++ {
		report, err := loop.RunOnce(ctx)
		if err != nil || report.Unknown != 1 || report.Completed != 0 {
			t.Fatalf("pass %d report=%+v err=%v; want one UNKNOWN, no completion", pass, report, err)
		}
	}
	if kubernetes.observes != 1 {
		t.Fatalf("runtime observes = %d, want 1: the UNKNOWN handle must stop further probing", kubernetes.observes)
	}
	if kubernetes.collects != 0 {
		t.Fatalf("runtime result collections = %d, want 0: an UNKNOWN execution must never be collected", kubernetes.collects)
	}
	handle, err := database.GetExecutionHandle(ctx, attempt.ID)
	if err != nil || handle.State != string(k3s.HandleUnknown) {
		t.Fatalf("handle=%+v err=%v, want UNKNOWN", handle, err)
	}
	if releaser.calls != 0 {
		t.Fatalf("capacity release calls = %d, want 0 for an UNKNOWN execution", releaser.calls)
	}
	if _, err := database.GetValidationResult(ctx, "completion-"+attempt.ID); !errors.Is(err, store.ErrValidationResultNotFound) {
		t.Fatalf("completion lookup = %v; UNKNOWN must not record a completion", err)
	}
}

// P18 cell (c) duplicate complete / lost complete response: a second Complete
// after full success collects nothing again and records no second completion
// event; the task stays SUCCEEDED.
func TestP18DuplicateCompleteCollectsOnceAndRecordsOneCompletion(t *testing.T) {
	t.Parallel()
	database, task, attempt := resultConsumerFixture(t)
	ctx := context.Background()
	collector := &resultCollector{result: k3s.Result{CommitSHA: resultTestCommitSHA}}
	consumer := NewLegacyResultConsumer(database, collector, &releaseCapacity{})
	input := CompletionInput{TaskID: task.ID, AttemptID: attempt.ID, Branch: "refs/heads/task-1", ValidationCommand: []string{"go", "test"}}
	first, err := consumer.Complete(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	second, err := consumer.Complete(ctx, input)
	if err != nil {
		t.Fatalf("duplicate Complete() = %v", err)
	}
	if first != second || collector.calls != 1 {
		t.Fatalf("first=%+v second=%+v collector calls=%d; want identical completion and one collection", first, second, collector.calls)
	}
	events, err := database.ListTaskEvents(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	completed := 0
	for _, event := range events {
		if event.Type == "attempt.completed" {
			completed++
		}
	}
	got, err := database.GetTask(ctx, task.ID)
	if err != nil || got.State != domain.TaskSucceeded || completed != 1 {
		t.Fatalf("task=%+v completion events=%d err=%v; want SUCCEEDED and one completion event", got, completed, err)
	}
}

// P18 cell (c) conflicting duplicate complete: a second Complete for the same
// attempt with a different validation command must not overwrite the first.
func TestP18DuplicateCompleteWithDifferentCommandConflicts(t *testing.T) {
	t.Parallel()
	database, task, attempt := resultConsumerFixture(t)
	ctx := context.Background()
	consumer := NewLegacyResultConsumer(database, &resultCollector{result: k3s.Result{CommitSHA: resultTestCommitSHA}}, &releaseCapacity{})
	if _, err := consumer.Complete(ctx, CompletionInput{TaskID: task.ID, AttemptID: attempt.ID, Branch: "refs/heads/task-1", ValidationCommand: []string{"go", "test"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := consumer.Complete(ctx, CompletionInput{TaskID: task.ID, AttemptID: attempt.ID, Branch: "refs/heads/task-1", ValidationCommand: []string{"true"}}); !errors.Is(err, store.ErrCompletionConflict) {
		t.Fatalf("conflicting Complete() = %v, want ErrCompletionConflict", err)
	}
	ref, err := database.GetGitRef(ctx, task.ID, attempt.ID)
	if err != nil || ref.CommitSHA != resultTestCommitSHA {
		t.Fatalf("git ref=%+v err=%v; first completion must stand", ref, err)
	}
}

// P18 cell (d) worker failure: the observed Job is FAILED. The durable attempt
// must stop looking active so the failure is visible and the task can be
// retried onto a fresh attempt (docs/architecture.md: provider failure starts
// a fresh attempt).
//
// KNOWN DEFECT P18-D3: no production code writes PROVIDER_FAILED,
// EXECUTION_FAILED, CANCELLED or UNKNOWN to an attempt. A FAILED Job is only
// counted in the in-memory ObservationReport; the attempt stays CREATED, the
// claim stays held, the loop re-reports it forever and retry returns
// ErrAttemptStillActive.
func TestP18FailedWorkerJobIsRecordedOnTheAttempt(t *testing.T) {
	t.Parallel()
	p18KnownDefect(t, "P18-D3")
	database, _, task, attempt := p18Fixture(t)
	ctx := context.Background()
	kubernetes := &p18Runtime{}
	if _, err := New(&fakeCapacity{}, k3s.New(kubernetes, database)).Dispatch(ctx, p18Request(task, attempt)); err != nil {
		t.Fatal(err)
	}
	p18Spec(t, database, task, attempt)
	kubernetes.observed = k3s.JobFailed
	loop := NewObservationLoop(database, NewLegacyResultConsumer(database, k3s.New(kubernetes, database), &releaseCapacity{}))
	if report, err := loop.RunOnce(ctx); err != nil || report.Failed != 1 {
		t.Fatalf("report=%+v err=%v; want one failed worker", report, err)
	}
	got, err := database.GetAttempt(ctx, task.ID, attempt.ID)
	if err != nil {
		t.Fatal(err)
	}
	switch got.State {
	case domain.AttemptProviderFailed, domain.AttemptExecutionFailed, domain.AttemptUnknown:
	default:
		t.Fatalf("attempt state after a FAILED worker Job = %s, want a recorded failure", got.State)
	}
}

// P18 cell C14b, restart between the durable capacity RESERVATION and the
// worker create: the ledger holds the claim but Proxmox has never been asked to
// create the worker. After restart a dispatch must create the worker before it
// submits a Job to that node; it must never submit a Job to an absent worker.
//
// KNOWN DEFECT P18-D7: a freshly reserved claim is stored in the same state
// (CLAIMED) as a completed one, so CapacityAdapter.claim returns it as done
// ("!created" branch) and Dispatch submits the Job with zero worker creates.
func TestP18RestartAfterReservationBeforeWorkerCreateDoesNotSubmitToAbsentWorker(t *testing.T) {
	t.Parallel()
	p18KnownDefect(t, "P18-D7")
	database, path, task, attempt := p18Fixture(t)
	if _, _, err := database.ClaimCapacity(context.Background(), store.CapacityClaimRequest{TaskID: task.ID, AttemptID: attempt.ID, Generation: deterministicGeneration(task.ID, attempt.ID), Priority: 1}); err != nil {
		t.Fatal(err)
	}
	// The Controller process dies here: reservation durable, no worker created.
	database = p18Reopen(t, database, path)
	proxmox := &adapterRuntime{}
	kubernetes := &p18Runtime{}
	_, err := p18RealBroker(database, proxmox, kubernetes).Dispatch(context.Background(), p18Request(task, attempt))
	// The side effects are checked whatever Dispatch returned: an error after
	// the submission does not undo a Job that already reached the cluster.
	claim, claimErr := database.GetCapacityClaim(context.Background(), task.ID, attempt.ID)
	if kubernetes.created > 0 && proxmox.createCalls == 0 {
		t.Fatalf("Job submitted to a worker that was never created (dispatch err=%v, claim=%+v/%v, proxmox creates=%d, job creates=%d)", err, claim, claimErr, proxmox.createCalls, kubernetes.created)
	}
	if err == nil && proxmox.createCalls != 1 {
		t.Fatalf("dispatch succeeded with proxmox creates=%d, want exactly 1", proxmox.createCalls)
	}
}

// lostHandleRecord fails the accepted CREATE outcome write. The preceding
// native SQLite intent has committed before the runtime submits the Job.
type lostHandleRecord struct {
	*store.Store
	failures int
}

func (f *lostHandleRecord) ResolveExecutionOperation(context.Context, string, string, string, string) error {
	f.failures++
	return errors.New("injected accepted CREATE outcome persistence failure")
}

// P18 cell C15b, Broker level: the cluster accepted the Job but the Controller
// could not persist the execution handle. The Job may be running on the claimed
// worker, so the claim must be kept for reconciliation, not released.
//
// P18-D6 is closed by the durable CREATE intent: the executor reports the lost
// outcome write as ErrUnknown, so the cell runs ungated. Its fault injection
// follows the current durable outcome writer so it still exercises lost
// persistence after acceptance, rather than an unused legacy writer.
func TestP18AcceptedJobWithLostHandleRecordKeepsTheHostingClaim(t *testing.T) {
	t.Parallel()
	database, path, task, attempt := p18Fixture(t)
	runtime := &p18Runtime{}
	capacity := &fakeCapacity{}
	fault := &lostHandleRecord{Store: database}
	broker := New(capacity, k3s.New(runtime, fault))
	if _, err := broker.Dispatch(context.Background(), p18Request(task, attempt)); !errors.Is(err, k3s.ErrUnknown) || runtime.created != 1 || fault.failures != 1 {
		t.Fatalf("setup: Dispatch() err=%v job creates=%d outcome-write failures=%d, want UNKNOWN after exactly one accepted submission and outcome-write failure", err, runtime.created, fault.failures)
	}
	if len(capacity.released) != 0 {
		t.Fatalf("capacity released = %v although the cluster accepted a Job on that claim", capacity.released)
	}
	before, err := database.GetExecutionHandle(context.Background(), attempt.ID)
	if err != nil || !before.Unresolved() || before.OperationKind != store.ExecutionOperationCreate {
		t.Fatalf("lost outcome intent=%+v err=%v", before, err)
	}
	database = p18Reopen(t, database, path)
	if _, err := New(capacity, k3s.New(runtime, database)).Dispatch(context.Background(), p18Request(task, attempt)); !errors.Is(err, k3s.ErrUnknownUnresolved) {
		t.Fatalf("restart dispatch=%v, want unresolved CREATE", err)
	}
	after, err := database.GetExecutionHandle(context.Background(), attempt.ID)
	if err != nil || after != before || runtime.created != 1 || len(capacity.released) != 0 {
		t.Fatalf("restart changed intent or replayed/teardown: before=%+v after=%+v err=%v creates=%d releases=%v", before, after, err, runtime.created, capacity.released)
	}
}
