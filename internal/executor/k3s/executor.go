package k3s

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

const executorName = "k3s"
const unknownExternalPrefix = "unknown:"

// fenceTimeout bounds persisting an UNKNOWN fence after an operation was
// submitted. The fence must not depend on the caller's context: a cancelled
// context is itself a common cause of an unknown outcome.
const fenceTimeout = 10 * time.Second

func fenceContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), fenceTimeout)
}

var (
	ErrRejected          = errors.New("K3s operation definitively rejected before application")
	ErrUnknown           = errors.New("external K3s operation outcome is unknown")
	ErrUnknownUnresolved = errors.New("K3s execution handle is UNKNOWN and must be reconciled")
)

type JobState string

const (
	JobPending   JobState = "PENDING"
	JobRunning   JobState = "RUNNING"
	JobSucceeded JobState = "SUCCEEDED"
	JobFailed    JobState = "FAILED"
	JobCancelled JobState = "CANCELLED"
	JobUnknown   JobState = "UNKNOWN"
)

type HandleState string

const (
	HandleCreated   HandleState = "CREATED"
	HandleRunning   HandleState = "RUNNING"
	HandleSucceeded HandleState = "SUCCEEDED"
	HandleFailed    HandleState = "FAILED"
	HandleCancelled HandleState = "CANCELLED"
	HandleUnknown   HandleState = "UNKNOWN"
)

type JobRequest struct {
	CreationOperationID string
	Protocol            *ProtocolLaunch
	TaskID              string
	AttemptID           string
	ModelProfile        string
	NodeName            string
	Prompt              string
	Repository          string
	BaseRef             string
	WorkspacePath       string
	ValidationCommand   []string
	Route               *modelrouter.ResolvedRoute
}
type Job struct {
	CreationOperationID string
	SpecLabel           string
	UID                 string
	ID                  string
	TaskID              string
	AttemptID           string
	State               JobState
	// RouteLabels are the frozen-route labels an observed Job carries, nil
	// when it carries none.
	RouteLabels map[string]string
}
type Result struct {
	CustodyReference string
	Output           string
	CommitSHA        string
}

type Runtime interface {
	CreateJob(context.Context, JobRequest) (Job, error)
	Observe(context.Context, string, string, string) (Job, error)
	SendMessage(context.Context, string, string, string, string) error
	Cancel(context.Context, string, string, string) error
	CollectResult(context.Context, string, string, string) (Result, error)
}

// HandleStore is the durable ledger of external operations on execution
// handles. Every method that changes a handle is conditional on the exact
// state or operation identity the caller observed, so a stale snapshot never
// overwrites the record of a newer operation.
type HandleStore interface {
	GetExecutionHandle(context.Context, string) (store.ExecutionHandle, error)
	GetExecutionHandleByExternalID(context.Context, string) (store.ExecutionHandle, error)
	// BeginExecutionCreate records the intent of a creation, before it is
	// submitted; created is false when the attempt already has a handle.
	BeginExecutionCreate(ctx context.Context, taskID, attemptID, executor, externalID string) (store.ExecutionHandle, bool, error)
	// BeginExecutionOperation records the intent of an operation on a handle
	// observed in expectedState and returns its identity.
	BeginExecutionOperation(ctx context.Context, externalID, kind, expectedState string) (string, error)
	BindExecutionOperationTarget(ctx context.Context, attemptID, operationID, externalID string) error
	ResolveExecutionOperation(ctx context.Context, attemptID, operationID, externalID, state string) error
	AbandonExecutionCreate(ctx context.Context, attemptID, operationID string) error
	UpdateExecutionHandleStateIf(ctx context.Context, externalID, expectedState, state string) error
}

// JobNamer is implemented by runtimes whose Job identity is a pure function of
// the attempt. The identity is then known, and durable, before the Job is
// created, so a restarted Controller can observe it.
type JobNamer interface {
	JobName(taskID, attemptID string) string
}

// RouteBoundRuntime is implemented by runtimes that bind a mutation to the
// observation it is made from: the Job they delete or message must carry
// exactly the attempt's frozen route labels. The executor uses it for every
// mutation, with the route taken from a trusted source.
type RouteBoundRuntime interface {
	CancelBound(ctx context.Context, id, taskID, attemptID string, route map[string]string) error
	SendMessageBound(ctx context.Context, id, taskID, attemptID, message string, route map[string]string) error
}

// RouteBoundResultRuntime checks the trusted route in the same Job observation
// that selects the worker endpoint, before reading any result.
type RouteBoundResultRuntime interface {
	CollectResultBound(ctx context.Context, id, taskID, attemptID string, route map[string]string) (Result, error)
}

// Inspector observes a Job without folding "absent" into UNKNOWN. Absence is
// the observable effect of a cancellation.
type Inspector interface {
	Inspect(ctx context.Context, id, taskID, attemptID string) (job Job, found bool, err error)
}

// AttemptRouteReader is implemented by handle stores that persist the route
// frozen with an attempt (the SQLite store does).
type AttemptRouteReader interface {
	GetAttemptRoute(ctx context.Context, taskID, attemptID string) (store.AttemptRouteSnapshot, error)
}

// ErrRouteMismatch reports an observed execution that does not carry the
// attempt's frozen route.
var ErrRouteMismatch = errors.New("Kubernetes execution does not carry the attempt's frozen route")

type Executor struct {
	control *WorkerCoordinator
	runtime Runtime
	handles HandleStore
	mu      sync.Mutex
	// submitted remembers the route of the requests this process created, a
	// fallback comparison source when the handle store cannot return it.
	submitted map[string]*modelrouter.ResolvedRoute
}

type lifecycleStore interface {
	AdvanceAttemptLifecycle(context.Context, string, string, domain.TaskState, domain.AttemptState) error
}

func (e *Executor) advanceLifecycle(ctx context.Context, taskID, attemptID string, targetTask domain.TaskState, targetAttempt domain.AttemptState) {
	if ls, ok := e.handles.(lifecycleStore); ok {
		_ = ls.AdvanceAttemptLifecycle(ctx, taskID, attemptID, targetTask, targetAttempt)
		return
	}
	if e.control != nil {
		e.control.advanceLifecycle(ctx, taskID, attemptID, targetTask, targetAttempt)
	}
}

func New(runtime Runtime, handles HandleStore) *Executor {
	return &Executor{runtime: runtime, handles: handles}
}

func NewControlled(runtime *KubernetesRuntime, database *store.Store, control *WorkerCoordinator) (*Executor, error) {
	if runtime == nil || database == nil || control == nil || control.runtime != runtime || control.database != database {
		return nil, ErrWorkerControl
	}
	e := New(runtime, database)
	e.control = control
	return e, nil
}

func (e *Executor) CreateJob(ctx context.Context, request JobRequest) (Job, error) {
	if request.AttemptID == "" || request.TaskID == "" {
		return Job{}, fmt.Errorf("task and attempt IDs are required")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if existing, err := e.handles.GetExecutionHandle(ctx, request.AttemptID); err == nil {
		if released(existing) {
			return Job{}, store.ErrExecutionReleased
		}
		if existing.Unresolved() {
			return Job{}, ErrUnknownUnresolved
		}
		// Consult durable admission even for an existing resolved handle:
		// a legacy completed release may not have installed RELEASED yet.
	} else if !errors.Is(err, store.ErrExecutionHandleNotFound) {
		return Job{}, err
	}
	// The creation's intent is durable before it is submitted, and acquiring
	// it is exclusive: a restart, a second Controller or a later 404 at the
	// deterministic name never authorizes another POST. When the intent
	// cannot be persisted nothing is submitted.
	external := unknownExternalPrefix + request.AttemptID
	if namer, ok := e.runtime.(JobNamer); ok {
		external = namer.JobName(request.TaskID, request.AttemptID)
	}
	handle, created, err := e.handles.BeginExecutionCreate(ctx, request.TaskID, request.AttemptID, executorName, external)
	if err != nil {
		return Job{}, fmt.Errorf("persist K3s create intent: %w", err)
	}
	if !created {
		if released(handle) {
			return Job{}, store.ErrExecutionReleased
		}
		if handle.Unresolved() {
			return Job{}, ErrUnknownUnresolved
		}
		e.advanceLifecycle(ctx, request.TaskID, request.AttemptID, domain.TaskDispatched, "")
		return jobFromHandle(handle, request), nil
	}
	e.advanceLifecycle(ctx, request.TaskID, request.AttemptID, domain.TaskQueued, "")
	if e.submitted == nil {
		e.submitted = map[string]*modelrouter.ResolvedRoute{}
	}
	if request.Route != nil {
		routeCopy := *request.Route
		e.submitted[request.AttemptID] = &routeCopy
	} else {
		e.submitted[request.AttemptID] = nil
	}
	if e.control != nil {
		request.CreationOperationID = handle.OperationID
	}
	job, err := e.runtime.CreateJob(ctx, request)
	// The submission has been made: persisting its outcome must not depend
	// on the caller's context, which a cancelled caller has already lost.
	fenceCtx, cancel := fenceContext(ctx)
	defer cancel()
	switch {
	case errors.Is(err, ErrUnknown):
		// The intent already says UNKNOWN. Report the identity the runtime
		// learned, so recovery observes that Job and never submits again.
		if job.ID != "" && job.ID != handle.ExternalID {
			_ = e.handles.BindExecutionOperationTarget(fenceCtx, request.AttemptID, handle.OperationID, job.ID)
		}
		return Job{}, ErrUnknown
	case err != nil && !definitiveRefusal(err):
		return Job{}, fmt.Errorf("%w: unproven create outcome: %v", ErrUnknown, err)
	case err != nil:
		// A definitive refusal: nothing was created. Clear the intent so a
		// later, deliberate creation can record its own. If that write
		// fails the handle stays unresolved, which fails closed.
		if abandonErr := e.handles.AbandonExecutionCreate(fenceCtx, request.AttemptID, handle.OperationID); abandonErr != nil {
			return Job{}, fmt.Errorf("%w: create intent could not be cleared: %w (create result: %v)", ErrUnknown, abandonErr, err)
		}
		return Job{}, err
	case job.ID == "":
		return Job{}, fmt.Errorf("%w: K3s runtime returned an empty job ID", ErrUnknown)
	case handleState(job.State) == string(HandleUnknown):
		// The runtime could not say what it created: the intent stays open.
		return Job{}, ErrUnknown
	}
	if e.control != nil {
		if err := e.control.PinCreated(fenceCtx, job); err != nil {
			return Job{}, fmt.Errorf("%w: original Job identity could not be pinned", ErrUnknown)
		}
	}
	if err := e.handles.ResolveExecutionOperation(fenceCtx, request.AttemptID, handle.OperationID, job.ID, handleState(job.State)); err != nil {
		// The Job was created but the ledger still says UNKNOWN: report
		// that, so the caller keeps the claim and nothing is replayed.
		return Job{}, fmt.Errorf("%w: record K3s execution handle: %w", ErrUnknown, err)
	}
	e.advanceLifecycle(fenceCtx, request.TaskID, request.AttemptID, domain.TaskDispatched, "")
	return job, nil
}

func (e *Executor) Observe(ctx context.Context, attemptID string) (Job, error) {
	if e.control != nil {
		h, err := e.handles.GetExecutionHandle(ctx, attemptID)
		if err != nil {
			return Job{}, err
		}
		if released(h) {
			return Job{}, store.ErrExecutionReleased
		}
		return e.control.Observe(ctx, h.TaskID, h.AttemptID)
	}

	handle, err := e.handle(ctx, attemptID)
	if err != nil {
		return Job{}, err
	}
	return e.observeHandle(ctx, handle)
}

// Reconcile settles an unresolved operation by observing the effect that
// belongs to it. A Job that merely exists is not evidence about a deletion or
// a delivery; an effect that cannot be observed leaves the handle UNKNOWN.
func (e *Executor) Reconcile(ctx context.Context, attemptID string) (Job, error) {
	handle, err := e.handles.GetExecutionHandle(ctx, attemptID)
	if err != nil {
		return Job{}, err
	}
	if released(handle) {
		return Job{}, store.ErrExecutionReleased
	}
	if !handle.Unresolved() {
		return e.observeHandle(ctx, handle)
	}
	switch handle.OperationKind {
	case store.ExecutionOperationCreate:
		return e.reconcileCreate(ctx, handle)
	case store.ExecutionOperationCancel:
		return e.reconcileCancel(ctx, handle)
	case store.ExecutionOperationMessage:
		return Job{}, fmt.Errorf("%w: the delivery of a message has no observable effect", ErrUnknownUnresolved)
	case store.ExecutionOperationRelease:
		return Job{}, fmt.Errorf("%w: a capacity release holds the handle's admission", ErrUnknownUnresolved)
	case store.ExecutionOperationObserve:
		if handle.OperationID != "" {
			// An observation that could not be completed: observing the
			// same Job again, with its route verified, settles it.
			return e.observeHandle(ctx, handle)
		}
	}
	// A handle that is UNKNOWN without an operation identity (recorded before
	// operations were tracked) or with a kind this executor does not know has
	// no evidence of what is unresolved. Job existence settles none of it.
	return Job{}, fmt.Errorf("%w: handle %q has no operation evidence (kind %q)", ErrUnknownUnresolved, handle.ExternalID, handle.OperationKind)
}

func (e *Executor) reconcileCreate(ctx context.Context, handle store.ExecutionHandle) (Job, error) {
	id := handle.ExternalID
	if strings.HasPrefix(id, unknownExternalPrefix) {
		namer, ok := e.runtime.(JobNamer)
		if !ok {
			return Job{}, ErrUnknown
		}
		id = namer.JobName(handle.TaskID, handle.AttemptID)
	}
	job, err := e.runtime.Observe(ctx, id, handle.TaskID, handle.AttemptID)
	if errors.Is(err, ErrUnknown) {
		// No Job is observable. That is not proof that none was created.
		return Job{}, ErrUnknown
	}
	if err != nil {
		return Job{}, err
	}
	if job.ID != id || job.TaskID != handle.TaskID || job.AttemptID != handle.AttemptID {
		return Job{}, fmt.Errorf("Kubernetes execution identity mismatch for %q", id)
	}
	if e.control != nil {
		if err := e.control.reconcileCreatedIdentity(ctx, handle, job); err != nil {
			return Job{}, err
		}
	}
	if err := e.verifyFrozenRoute(ctx, handle, job); err != nil {
		return Job{}, err
	}
	if err := e.handles.ResolveExecutionOperation(ctx, handle.AttemptID, handle.OperationID, job.ID, handleState(job.State)); err != nil {
		return Job{}, err
	}
	e.advanceLifecycle(ctx, handle.TaskID, handle.AttemptID, domain.TaskDispatched, "")
	return job, nil
}

func (e *Executor) reconcileCancel(ctx context.Context, handle store.ExecutionHandle) (Job, error) {
	inspector, ok := e.runtime.(Inspector)
	if !ok {
		return Job{}, fmt.Errorf("%w: the runtime cannot observe the removal of a Job", ErrUnknownUnresolved)
	}
	_, found, err := inspector.Inspect(ctx, handle.ExternalID, handle.TaskID, handle.AttemptID)
	if err != nil {
		return Job{}, err
	}
	if found {
		// The Job is still there, running or being deleted. Neither is the
		// effect of the cancellation.
		return Job{}, fmt.Errorf("%w: Job %q still exists, the cancellation has no observed effect", ErrUnknownUnresolved, handle.ExternalID)
	}
	if err := e.handles.ResolveExecutionOperation(ctx, handle.AttemptID, handle.OperationID, handle.ExternalID, string(HandleCancelled)); err != nil {
		return Job{}, err
	}
	return Job{ID: handle.ExternalID, TaskID: handle.TaskID, AttemptID: handle.AttemptID, State: JobCancelled}, nil
}

func (e *Executor) SendMessage(ctx context.Context, jobID, message string) error {
	if e.control != nil {
		h, err := e.handles.GetExecutionHandleByExternalID(ctx, jobID)
		if err != nil {
			return err
		}
		return e.SendMessageForAttempt(ctx, h.AttemptID, message)
	}

	return e.mutate(ctx, jobID, store.ExecutionOperationMessage, func(handle store.ExecutionHandle, route map[string]string) error {
		return e.sendMessage(ctx, handle, message, route)
	})
}

// SendMessageForAttempt resolves the durable execution handle before sending a
// continuation. A message POST has an ambiguous outcome when the runtime
// fails after accepting the request, so every runtime failure is surfaced as
// an unknown delivery rather than being retried by the controller.
func (e *Executor) SendMessageForAttempt(ctx context.Context, attemptID, message string) error {
	if e.control != nil {
		h, err := e.handles.GetExecutionHandle(ctx, attemptID)
		if err != nil {
			return err
		}
		if released(h) {
			return store.ErrExecutionReleased
		}
		if err = e.control.SendMessage(ctx, h.TaskID, h.AttemptID, message); err != nil {
			return fmt.Errorf("%w: worker operation not acknowledged", store.ErrContinuationDeliveryUnknown)
		}
		return nil
	}

	handle, err := e.handle(ctx, attemptID)
	if err != nil {
		if errors.Is(err, store.ErrExecutionHandleNotFound) {
			return err
		}
		return fmt.Errorf("%w: %v", store.ErrContinuationDeliveryUnknown, err)
	}
	if err := e.mutate(ctx, handle.ExternalID, store.ExecutionOperationMessage, func(current store.ExecutionHandle, route map[string]string) error {
		return e.sendMessage(ctx, current, message, route)
	}); err != nil {
		// A local completed-release fence refuses admission before submission.
		// A post-submission persistence error still carries ErrUnknown and must
		// not be reclassified from its underlying error as "never submitted".
		if errors.Is(err, store.ErrExecutionReleased) && !errors.Is(err, ErrUnknown) {
			return err
		}
		return fmt.Errorf("%w: %v", store.ErrContinuationDeliveryUnknown, err)
	}
	return nil
}

func (e *Executor) Cancel(ctx context.Context, jobID string) error {
	return e.mutate(ctx, jobID, store.ExecutionOperationCancel, func(handle store.ExecutionHandle, route map[string]string) error {
		if e.control != nil {
			// The handle now excludes new turns. A pre-submission refusal
			// restores this operation's admission without stranding UNKNOWN.
			if err := e.control.MayRelease(ctx, handle.TaskID, handle.AttemptID); err != nil {
				return fmt.Errorf("%w: %w", ErrRejected, err)
			}
			return e.control.cancelOriginalJob(ctx, handle, route)
		}

		if bound, ok := e.runtime.(RouteBoundRuntime); ok {
			return bound.CancelBound(ctx, jobID, handle.TaskID, handle.AttemptID, route)
		}
		return e.runtime.Cancel(ctx, jobID, handle.TaskID, handle.AttemptID)
	})
}

func (e *Executor) sendMessage(ctx context.Context, handle store.ExecutionHandle, message string, route map[string]string) error {
	if bound, ok := e.runtime.(RouteBoundRuntime); ok {
		return bound.SendMessageBound(ctx, handle.ExternalID, handle.TaskID, handle.AttemptID, message, route)
	}
	return e.runtime.SendMessage(ctx, handle.ExternalID, handle.TaskID, handle.AttemptID, message)
}

func (e *Executor) CollectResult(ctx context.Context, jobID string) (Result, error) {
	if e.control != nil {
		h, err := e.handles.GetExecutionHandleByExternalID(ctx, jobID)
		if err != nil {
			return Result{}, err
		}
		return e.control.Collect(ctx, h.TaskID, h.AttemptID)
	}

	handle, err := e.handles.GetExecutionHandleByExternalID(ctx, jobID)
	if err != nil {
		return Result{}, err
	}
	if released(handle) {
		return Result{}, store.ErrExecutionReleased
	}
	if handle.Unresolved() {
		return Result{}, ErrUnknownUnresolved
	}
	route, err := e.expectedRoute(ctx, handle)
	if err != nil {
		return Result{}, err
	}
	// The result read holds an OBSERVE admission on the handle. A continuation
	// or cancellation cannot be admitted, let alone complete and restore the
	// same state, while an older result is in flight: the state comparison
	// alone could not see such a completed mutation.
	operationID, err := e.handles.BeginExecutionOperation(ctx, jobID, store.ExecutionOperationObserve, handle.State)
	if errors.Is(err, store.ErrExecutionOperationInFlight) {
		return Result{}, ErrUnknownUnresolved
	}
	if err != nil {
		return Result{}, err
	}
	var result Result
	if bound, ok := e.runtime.(RouteBoundResultRuntime); ok {
		result, err = bound.CollectResultBound(ctx, jobID, handle.TaskID, handle.AttemptID, route)
	} else {
		// Legacy runtimes still need an attributable observation before collection.
		var job Job
		job, err = e.runtime.Observe(ctx, jobID, handle.TaskID, handle.AttemptID)
		if err == nil {
			if job.ID != jobID || job.TaskID != handle.TaskID || job.AttemptID != handle.AttemptID {
				return Result{}, fmt.Errorf("Kubernetes execution identity mismatch for %q", jobID)
			}
			err = e.verifyFrozenRoute(ctx, handle, job)
		}
		if err == nil {
			result, err = e.runtime.CollectResult(ctx, jobID, handle.TaskID, handle.AttemptID)
		}
	}
	if errors.Is(err, ErrUnknown) {
		// The handle keeps the OBSERVE operation: it is reconciled by a later
		// observation, never settled from this read.
		return Result{}, ErrUnknown
	}
	// Settle exactly this admission: SUCCEEDED on a result, the observed
	// state on a definitive failure. A failed settlement leaves it UNKNOWN.
	settle := handle.State
	if err == nil {
		settle = string(HandleSucceeded)
	}
	settleCtx, cancel := fenceContext(ctx)
	defer cancel()
	if settleErr := e.handles.ResolveExecutionOperation(settleCtx, handle.AttemptID, operationID, handle.ExternalID, settle); settleErr != nil {
		return Result{}, fmt.Errorf("%w: execution handle stays UNKNOWN, collection settlement failed: %w", ErrUnknown, settleErr)
	}
	if err != nil {
		return Result{}, err
	}
	return result, nil
}

func (e *Executor) handle(ctx context.Context, attemptID string) (store.ExecutionHandle, error) {
	handle, err := e.handles.GetExecutionHandle(ctx, attemptID)
	if err != nil {
		return store.ExecutionHandle{}, err
	}
	if released(handle) {
		return handle, store.ErrExecutionReleased
	}
	if handle.Unresolved() {
		return handle, ErrUnknownUnresolved
	}
	return handle, nil
}

// released reports a handle whose capacity release completed. It is terminal:
// no entry point submits, observes or writes for it.
func released(handle store.ExecutionHandle) bool {
	return handle.State == store.ExecutionHandleReleased
}

// fenceObservation marks a handle UNKNOWN after an observation that could not
// be completed. It is conditional on the handle still being the one that was
// observed, so it can neither overwrite a newer operation nor be repeated.
func (e *Executor) fenceObservation(ctx context.Context, handle store.ExecutionHandle) {
	if handle.Unresolved() {
		return
	}
	fenceCtx, cancel := fenceContext(ctx)
	defer cancel()
	_, _ = e.handles.BeginExecutionOperation(fenceCtx, handle.ExternalID, store.ExecutionOperationObserve, handle.State)
}

func (e *Executor) observeHandle(ctx context.Context, handle store.ExecutionHandle) (Job, error) {
	if strings.HasPrefix(handle.ExternalID, unknownExternalPrefix) {
		return Job{}, ErrUnknown
	}
	job, err := e.runtime.Observe(ctx, handle.ExternalID, handle.TaskID, handle.AttemptID)
	if errors.Is(err, ErrUnknown) {
		e.fenceObservation(ctx, handle)
		return Job{}, ErrUnknown
	}
	if err != nil {
		return Job{}, err
	}
	if job.ID != handle.ExternalID || job.TaskID != handle.TaskID || job.AttemptID != handle.AttemptID {
		return Job{}, fmt.Errorf("Kubernetes execution identity mismatch for %q", handle.ExternalID)
	}
	if err := e.verifyFrozenRoute(ctx, handle, job); err != nil {
		return Job{}, err
	}
	if handleState(job.State) == string(HandleUnknown) {
		// A Job whose phase cannot be read is itself an ambiguous observation.
		e.fenceObservation(ctx, handle)
		return Job{}, ErrUnknown
	}
	if handle.Unresolved() {
		if handle.OperationKind != store.ExecutionOperationObserve || handle.OperationID == "" {
			return Job{}, fmt.Errorf("%w: handle %q has no observation to settle", ErrUnknownUnresolved, handle.ExternalID)
		}
		if err := e.handles.ResolveExecutionOperation(ctx, handle.AttemptID, handle.OperationID, handle.ExternalID, handleState(job.State)); err != nil {
			return Job{}, err
		}
		return job, nil
	}
	// Conditional on the handle being exactly what was observed: a snapshot
	// taken before a mutation recorded its intent is dropped, not applied.
	if err := e.handles.UpdateExecutionHandleStateIf(ctx, handle.ExternalID, handle.State, handleState(job.State)); err != nil {
		if errors.Is(err, store.ErrExecutionHandleStale) {
			return Job{}, fmt.Errorf("%w: the handle changed while it was observed", ErrUnknownUnresolved)
		}
		return Job{}, err
	}
	return job, nil
}

// ExpectedRouteLabels returns the route labels the attempt's Job must carry,
// from the trusted durable source. A nil map with a nil error is trusted proof
// that the attempt froze no route.
func ExpectedRouteLabels(ctx context.Context, reader AttemptRouteReader, taskID, attemptID string) (map[string]string, error) {
	snapshot, err := reader.GetAttemptRoute(ctx, taskID, attemptID)
	switch {
	case err == nil:
		return routeLabels(modelrouter.ResolvedRoute{
			Mode: modelrouter.Mode(snapshot.Mode), Generation: snapshot.Generation, Role: modelrouter.Role(snapshot.Role),
			Provider: snapshot.Provider, Model: snapshot.Model, WireAPI: modelrouter.WireAPI(snapshot.WireAPI),
			ReasoningEffort: snapshot.ReasoningEffort, BaseURL: snapshot.BaseURL,
			SecretName: snapshot.SecretName, SecretKey: snapshot.SecretKey,
		}), nil
	case errors.Is(err, store.ErrAttemptRouteNotFound):
		return nil, nil
	default:
		return nil, fmt.Errorf("read frozen route of attempt %q: %w", attemptID, err)
	}
}

// expectedRoute is the complete route the attempt's Job must carry: the
// durable snapshot when the handle store provides it, else the route of the
// request this process submitted. Without a trusted source, including trusted
// proof that the attempt froze no route, there is nothing to compare with and
// the answer is ErrRouteMismatch.
func (e *Executor) expectedRoute(ctx context.Context, handle store.ExecutionHandle) (map[string]string, error) {
	if reader, ok := e.handles.(AttemptRouteReader); ok {
		return ExpectedRouteLabels(ctx, reader, handle.TaskID, handle.AttemptID)
	}
	e.mu.Lock()
	route, submitted := e.submitted[handle.AttemptID]
	e.mu.Unlock()
	if !submitted {
		return nil, fmt.Errorf("%w: no trusted source for the route of %q", ErrRouteMismatch, handle.ExternalID)
	}
	if route == nil {
		return nil, nil
	}
	return routeLabels(*route), nil
}

// verifyFrozenRoute compares the route labels of an observed Job with the
// complete route frozen for the attempt. A Job whose route cannot be verified
// is not accepted.
func (e *Executor) verifyFrozenRoute(ctx context.Context, handle store.ExecutionHandle, job Job) error {
	if e.control != nil {
		in, err := e.control.database.GetExecutionInput(ctx, handle.TaskID, handle.AttemptID)
		if err != nil || in.Binding.JobUID == "" || job.UID != in.Binding.JobUID {
			return ErrRouteMismatch
		}
	}

	expected, err := e.expectedRoute(ctx, handle)
	if err != nil {
		return err
	}
	if sameRoute(job.RouteLabels, expected) != nil {
		return fmt.Errorf("%w: %q", ErrRouteMismatch, handle.ExternalID)
	}
	return nil
}

// mutate submits one external mutation against an execution handle. Its
// intent is acquired first, exclusively and durably, with a fresh operation
// identity: of several callers that read the same handle exactly one is
// admitted, a crash, a lost reply or a failed later write leaves the handle
// UNKNOWN for a restarted executor, which reconciles it by observing the
// effect and never repeats the mutation. When the intent cannot be persisted
// nothing is submitted.
func (e *Executor) mutate(ctx context.Context, jobID, kind string, operation func(store.ExecutionHandle, map[string]string) error) error {
	handle, err := e.handles.GetExecutionHandleByExternalID(ctx, jobID)
	if err != nil {
		return err
	}
	if released(handle) {
		return store.ErrExecutionReleased
	}
	if handle.Unresolved() {
		return ErrUnknownUnresolved
	}
	// The complete frozen route is needed before anything is submitted: the
	// runtime binds the mutation to a Job that carries exactly it. Missing
	// evidence submits nothing and leaves the handle as it is.
	route, err := e.expectedRoute(ctx, handle)
	if err != nil {
		return err
	}
	operationID, err := e.handles.BeginExecutionOperation(ctx, jobID, kind, handle.State)
	if errors.Is(err, store.ErrExecutionOperationInFlight) {
		return ErrUnknownUnresolved
	}
	if err != nil {
		return fmt.Errorf("persist unresolved K3s mutation intent: %w", err)
	}
	err = operation(handle, route)
	if errors.Is(err, ErrUnknown) || (err != nil && !definitiveRefusal(err)) {
		// The handle already carries the unresolved operation.
		return ErrUnknown
	}
	// The mutation was definitively applied or definitively not applied:
	// release the fence, bound to this operation's identity. Should this
	// write fail the handle stays UNKNOWN, which fails closed until it is
	// reconciled by observation, and the caller is told so: the ledger no
	// longer knows the state, whatever the operation answered.
	restoreCtx, cancel := fenceContext(ctx)
	defer cancel()
	if restoreErr := e.handles.ResolveExecutionOperation(restoreCtx, handle.AttemptID, operationID, handle.ExternalID, handle.State); restoreErr != nil {
		return fmt.Errorf("%w: execution handle stays UNKNOWN, restore failed: %w (operation result: %v)", ErrUnknown, restoreErr, err)
	}
	return err
}
func jobFromHandle(handle store.ExecutionHandle, request JobRequest) Job {
	return Job{ID: handle.ExternalID, TaskID: request.TaskID, AttemptID: request.AttemptID, State: JobState(handle.State)}
}
func handleState(state JobState) string {
	switch state {
	case JobPending:
		return string(HandleCreated)
	case JobRunning:
		return string(HandleRunning)
	case JobSucceeded:
		return string(HandleSucceeded)
	case JobFailed:
		return string(HandleFailed)
	case JobCancelled:
		return string(HandleCancelled)
	default:
		return string(HandleUnknown)
	}
}
