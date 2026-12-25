package k3s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workercontrol"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

var ErrWorkerControl = errors.New("worker control unavailable or unverified")

const headerWorkerPodUID = "X-Homelab-Pod-UID"
const headerWorkerJobUID = "X-Homelab-Job-UID"

type RepositoryResolver interface {
	Resolve(context.Context, string, string) (repositorysource.Pin, error)
	ValidatePin(repositorysource.Pin) error
}

// WorkerCoordinator binds platform identity, permanent execution revisions and
// independent local object custody. It never treats a SHA-only result as custody.
type WorkerCoordinator struct {
	runtime  *KubernetesRuntime
	database *store.Store
	resolver RepositoryResolver
	objects  *controllercustody.Store
	signer   *workercontrol.Signer
	keyID    string
	// intakePaused withholds the initial worker turn of an attempt that has
	// not started; see PauseIntake.
	intakePaused bool
}

// ErrIntakePaused reports that the Controller's intake is paused, so the
// initial turn of a not-yet-started attempt was withheld. Nothing was sent
// or recorded; observation resumes the attempt once intake is reopened.
var ErrIntakePaused = errors.New("Controller intake is paused: initial worker turn withheld")

// PauseIntake withholds the initial turn of every attempt whose worker has
// not started (revision 0): Observe then returns ErrIntakePaused before any
// target pin, worker request or turn intent. Attempts already started keep
// being observed, sealed, collected and cancelled. The Controller calls this
// from deployment configuration before the coordinator is shared with any
// request handler or loop; it is never cleared at run time.
func (c *WorkerCoordinator) PauseIntake() { c.intakePaused = true }

// IntakePaused reports whether PauseIntake was applied.
func (c *WorkerCoordinator) IntakePaused() bool { return c.intakePaused }

func NewWorkerCoordinator(runtime *KubernetesRuntime, database *store.Store, resolver RepositoryResolver, objects *controllercustody.Store, signer *workercontrol.Signer, keyID string) (*WorkerCoordinator, error) {
	if runtime == nil || database == nil || resolver == nil || objects == nil || signer == nil || !wp.ValidID(keyID) {
		return nil, ErrWorkerControl
	}
	if _, err := signer.Verifier(workercontrol.Identity{TaskID: "preflight", AttemptID: "preflight", SpecSHA256: strings.Repeat("0", 64), KeyID: keyID}); err != nil {
		return nil, ErrWorkerControl
	}
	c := runtime.config
	if c.ValidateConfig() != nil || !privateContainerPath(c.WorkerControlRoot) || !privateContainerPath(c.WorkerPolicyPath) || !secretNameValid(c.WorkerPolicySecretName) || !secretKeyValid(c.WorkerPolicySecretKey) {
		return nil, ErrWorkerControl
	}
	return &WorkerCoordinator{runtime: runtime, database: database, resolver: resolver, objects: objects, signer: signer, keyID: keyID}, nil
}
func protocolIdentity(b wp.Binding) workercontrol.Identity {
	return workercontrol.Identity{TaskID: b.TaskID, AttemptID: b.AttemptID, SpecSHA256: b.SpecSHA256, KeyID: b.KeyID}
}
func sourcePin(s wp.Spec) repositorysource.Pin {
	return repositorysource.Pin{Repository: s.Repository, RepositoryIdentity: s.RepositoryIdentity, CanonicalRef: s.CanonicalRef, CommitSHA: s.BaseCommit, ObjectFormat: s.ObjectFormat}
}
func (c *WorkerCoordinator) verifyKey(in store.ExecutionInput) error {
	v, e := c.signer.Verifier(protocolIdentity(in.Binding))
	if e != nil || v != in.VerifierSHA256 {
		return ErrWorkerControl
	}
	return nil
}
func (c *WorkerCoordinator) PrepareJob(ctx context.Context, request JobRequest) (JobRequest, error) {
	if c == nil || strings.TrimSpace(request.Prompt) == "" || strings.ContainsRune(request.Prompt, 0) || len(request.Prompt) > wp.MaxControlBody || request.Route == nil || modelrouter.ValidateResolvedRoute(*request.Route) != nil || request.Route.Role != modelrouter.RoleWorker || request.WorkspacePath != "/workspace/"+request.AttemptID {
		return JobRequest{}, ErrWorkerControl
	}
	wanted, err := ExpectedRouteLabels(ctx, c.database, request.TaskID, request.AttemptID)
	if err != nil || wanted == nil || sameRoute(wanted, routeLabels(*request.Route)) != nil {
		return JobRequest{}, ErrRouteMismatch
	}
	routeRaw, _ := json.Marshal(request.Route)
	var spec wp.Spec
	existing, err := c.database.GetExecutionInput(ctx, request.TaskID, request.AttemptID)
	if err == nil {
		spec = existing.Spec
		if spec.Repository != request.Repository || spec.RequestedRef != request.BaseRef || spec.InitialPromptSHA256 != wp.Hash([]byte(request.Prompt)) || spec.RouteSHA256 != wp.Hash(routeRaw) || !store.ProtocolCommandMatches(spec.ValidationCommand, request.ValidationCommand) || c.resolver.ValidatePin(sourcePin(spec)) != nil || c.verifyKey(existing) != nil {
			return JobRequest{}, ErrWorkerControl
		}
	} else if errors.Is(err, store.ErrExecutionProtocolNotFound) {
		pin, e := c.resolver.Resolve(ctx, request.Repository, request.BaseRef)
		if e != nil {
			return JobRequest{}, ErrWorkerControl
		}
		spec = wp.Spec{Version: wp.Version, TaskID: request.TaskID, AttemptID: request.AttemptID, Repository: pin.Repository, RepositoryIdentity: pin.RepositoryIdentity, RequestedRef: request.BaseRef, CanonicalRef: pin.CanonicalRef, BaseCommit: pin.CommitSHA, ObjectFormat: pin.ObjectFormat, Branch: wp.ExpectedBranch(request.TaskID, request.AttemptID), ValidationCommand: append([]string(nil), request.ValidationCommand...), InitialPromptSHA256: wp.Hash([]byte(request.Prompt)), RouteSHA256: wp.Hash(routeRaw)}
	} else {
		return JobRequest{}, ErrWorkerControl
	}
	digest, err := spec.Digest()
	if err != nil || wp.ValidateInitialEnvelopeBudget(spec, request.Prompt, c.keyID) != nil {
		return JobRequest{}, ErrWorkerControl
	}
	verifier, err := c.signer.Verifier(workercontrol.Identity{TaskID: spec.TaskID, AttemptID: spec.AttemptID, SpecSHA256: digest, KeyID: c.keyID})
	if err != nil {
		return JobRequest{}, ErrWorkerControl
	}
	if _, _, err = c.database.EnsureAttemptExecutionSpec(ctx, store.AttemptExecutionSpec{TaskID: spec.TaskID, AttemptID: spec.AttemptID, Branch: spec.Branch, ValidationCommand: spec.ValidationCommand}); err != nil {
		return JobRequest{}, err
	}
	in, _, err := c.database.PinExecutionInput(ctx, spec, request.Prompt, c.keyID, verifier)
	if err != nil {
		return JobRequest{}, err
	}
	request.BaseRef = in.Spec.BaseCommit
	request.Protocol = &ProtocolLaunch{Spec: in.Spec, VerifierSHA256: in.VerifierSHA256, KeyID: in.Binding.KeyID}
	if err = c.runtime.validateProtocolLaunch(request); err != nil {
		return JobRequest{}, err
	}
	c.advanceLifecycle(ctx, request.TaskID, request.AttemptID, domain.TaskWaitingForCapacity, "")
	return request, nil
}
func (c *WorkerCoordinator) PinCreated(ctx context.Context, job Job) error {
	if job.ID == "" || job.UID == "" {
		return ErrWorkerControl
	}
	in, err := c.database.GetExecutionInput(ctx, job.TaskID, job.AttemptID)
	if err != nil {
		return err
	}
	h, err := c.database.GetExecutionHandle(ctx, job.AttemptID)
	if err != nil {
		return err
	}
	if h.OperationKind != store.ExecutionOperationCreate || h.OperationID == "" || job.CreationOperationID != h.OperationID || job.SpecLabel != controlDigestLabel(in.Binding.SpecSHA256) {
		return ErrWorkerControl
	}
	_, err = c.database.PinExecutionJob(ctx, job.TaskID, job.AttemptID, job.ID, job.UID)
	return err
}
func (c *WorkerCoordinator) route(ctx context.Context, in store.ExecutionInput) (map[string]string, error) {
	labels, err := ExpectedRouteLabels(ctx, c.database, in.Spec.TaskID, in.Spec.AttemptID)
	if err != nil || labels == nil || labels[routeLabelPrefix+"fingerprint"] != controlDigestLabel(in.Spec.RouteSHA256) {
		return nil, ErrRouteMismatch
	}
	return labels, nil
}
func (r *KubernetesRuntime) protocolTarget(ctx context.Context, in store.ExecutionInput, route map[string]string, initial bool) (ProtocolTarget, error) {
	job, err := r.executionJobBound(ctx, in.JobID, in.Spec.TaskID, in.Spec.AttemptID, route, true)
	if err != nil {
		return ProtocolTarget{}, err
	}
	if job.Metadata.Labels[controlSpecLabel] != controlDigestLabel(in.Binding.SpecSHA256) || (in.Binding.JobUID != "" && job.Metadata.UID != in.Binding.JobUID) {
		return ProtocolTarget{}, ErrWorkerControl
	}
	target := ProtocolTarget{JobID: job.Metadata.Name, JobUID: job.Metadata.UID}
	var pods kPodList
	if initial && in.PodName == "" && in.Binding.PodUID == "" {
		selector := url.QueryEscape("job-name=" + in.JobID + ",task_id=" + in.Spec.TaskID + ",attempt_id=" + in.Spec.AttemptID)
		if err = r.exchange(ctx, http.MethodGet, r.path("api/v1/namespaces/"+url.PathEscape(r.config.Namespace)+"/pods?labelSelector="+selector), nil, &pods, true); err != nil {
			return target, err
		}
		if !pods.complete(pods.Items != nil) {
			return target, ErrUnknown
		}
		if len(pods.Items) == 0 {
			return target, ErrWorkerNotReady
		}
		if len(pods.Items) != 1 {
			return target, ErrWorkerControl
		}
	} else {
		if in.PodName == "" || in.Binding.PodUID == "" {
			return target, ErrWorkerControl
		}
		pods.Items = make([]kPod, 1)
		if err = r.exchange(ctx, http.MethodGet, r.path("api/v1/namespaces/"+url.PathEscape(r.config.Namespace)+"/pods/"+url.PathEscape(in.PodName)), nil, &pods.Items[0], true); err != nil {
			return target, err
		}
	}
	pod := pods.Items[0]
	// A list item may omit TypeMeta (the shared foreignType rule); a directly
	// read Pod must name core/v1 Pod.
	if (!initial && (pod.Kind != "Pod" || pod.APIVersion != "v1")) || pod.foreignType() {
		return target, ErrWorkerControl
	}
	if pod.Metadata.Name == "" || !wp.ValidID(pod.Metadata.UID) || !sameNamespace(pod.Metadata.Namespace, r.config.Namespace) || !sameLabels(pod.Metadata.Labels, map[string]string{"task_id": in.Spec.TaskID, "attempt_id": in.Spec.AttemptID, "executor": executorName, controlSpecLabel: controlDigestLabel(in.Binding.SpecSHA256)}) || sameRoute(observedRouteLabels(pod.Metadata.Labels), route) != nil {
		return target, ErrWorkerControl
	}
	owned := false
	for _, owner := range pod.Metadata.OwnerReferences {
		if owner.Kind == "Job" && owner.Name == in.JobID && owner.UID == job.Metadata.UID {
			owned = true
		}
	}
	if !owned || ((in.PodName != "" || in.Binding.PodUID != "") && (pod.Metadata.UID != in.Binding.PodUID || pod.Metadata.Name != in.PodName)) {
		return target, ErrWorkerControl
	}
	target.PodName, target.PodUID = pod.Metadata.Name, pod.Metadata.UID
	return target, nil
}

// workerRequestTimeout bounds one worker exchange, and separately the
// read-only target verification that precedes a durable admission.
const workerRequestTimeout = 5 * time.Second

// verifyTarget performs every fallible read-only check a worker request
// depends on: the frozen route and the pinned Job and Pod. A caller that is
// about to acquire durable submission ownership runs it first, so a failed
// read leaves nothing admitted.
func (c *WorkerCoordinator) verifyTarget(ctx context.Context, in store.ExecutionInput) error {
	if c.verifyKey(in) != nil || in.Binding.Validate() != nil || in.PodName == "" {
		return ErrWorkerControl
	}
	labels, err := c.route(ctx, in)
	if err != nil {
		return err
	}
	_, err = c.runtime.protocolTarget(ctx, in, labels, false)
	return err
}

// preflight is verifyTarget under its own bound, for use before admission.
func (c *WorkerCoordinator) preflight(ctx context.Context, in store.ExecutionInput) error {
	ctx, cancel := context.WithTimeout(ctx, workerRequestTimeout)
	defer cancel()
	return c.verifyTarget(ctx, in)
}

// prepareWorkerRequest uses independent inner credentials. The outer bearer is only
// for the Kubernetes API; the deployment must prove API auth strips it before
// Pod forwarding. No upgrade, redirect or arbitrary endpoint is accepted.
func (c *WorkerCoordinator) prepareWorkerRequest(ctx context.Context, in store.ExecutionInput, method, endpoint string, input any) (*http.Request, error) {
	if err := c.verifyTarget(ctx, in); err != nil {
		return nil, err
	}
	return c.buildWorkerRequest(ctx, in, method, endpoint, input)
}

// buildWorkerRequest makes no platform request: after an admission the only
// remaining step is local construction of the signed request.
func (c *WorkerCoordinator) buildWorkerRequest(ctx context.Context, in store.ExecutionInput, method, endpoint string, input any) (*http.Request, error) {
	if c.verifyKey(in) != nil || in.Binding.Validate() != nil || in.PodName == "" {
		return nil, ErrWorkerControl
	}
	var body io.Reader
	if input != nil {
		b, e := json.Marshal(input)
		if e != nil || len(b) > wp.MaxControlBody {
			return nil, ErrWorkerControl
		}
		body = bytes.NewReader(b)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.runtime.podProxyPath(in.PodName, endpoint), body)
	if err != nil {
		return nil, ErrWorkerControl
	}
	request.Header.Set("Authorization", "Bearer "+c.runtime.config.Token)
	if err = c.signer.AuthorizeRequest(request, protocolIdentity(in.Binding)); err != nil {
		return nil, ErrWorkerControl
	}
	request.Header.Set(headerWorkerPodUID, in.Binding.PodUID)
	request.Header.Set(headerWorkerJobUID, in.Binding.JobUID)
	request.Header.Set("Accept", "application/json")
	// This Controller decodes and validates TurnReceipt.ErrorDetail; a worker
	// returns the field only when asked, so older Controllers never see it.
	request.Header.Set(wp.HeaderReceiptDetail, wp.ReceiptDetailVersion)
	if input != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	return request, nil
}

// Sending a prepared request performs no fallible read-only preflight after
// the caller has acquired durable submission ownership.
func (c *WorkerCoordinator) sendWorkerRequest(request *http.Request) (*http.Response, error) {
	client := *c.runtime.config.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(request)
	if err != nil {
		return nil, ErrUnknown
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		response.Body.Close()
		return nil, ErrUnknown
	}
	return response, nil
}
func (c *WorkerCoordinator) workerRequest(ctx context.Context, in store.ExecutionInput, method, endpoint string, input any) (*http.Response, error) {
	request, err := c.prepareWorkerRequest(ctx, in, method, endpoint, input)
	if err != nil {
		return nil, err
	}
	return c.sendWorkerRequest(request)
}
func (c *WorkerCoordinator) workerJSON(ctx context.Context, in store.ExecutionInput, method, endpoint string, input, output any) error {
	ctx, cancel := context.WithTimeout(ctx, workerRequestTimeout)
	defer cancel()
	response, err := c.workerRequest(ctx, in, method, endpoint, input)
	if err != nil {
		return err
	}
	return decodeWorkerJSON(response, output)
}

// submitWorkerJSON sends the one request a durable admission owns. Its target
// was verified by the caller before the admission; nothing fallible and
// read-only is repeated here, so a transient read can no longer strand an
// admitted operation that was never sent.
func (c *WorkerCoordinator) submitWorkerJSON(ctx context.Context, in store.ExecutionInput, method, endpoint string, input, output any) error {
	ctx, cancel := context.WithTimeout(ctx, workerRequestTimeout)
	defer cancel()
	request, err := c.buildWorkerRequest(ctx, in, method, endpoint, input)
	if err != nil {
		return err
	}
	response, err := c.sendWorkerRequest(request)
	if err != nil {
		return err
	}
	return decodeWorkerJSON(response, output)
}

// logTurnFailure writes one line for a settled setup failure. Every field is
// a validated identifier or an enumerated token; "none" marks an older worker
// that sent no detail.
func logTurnFailure(r wp.TurnReceipt) {
	if r.State != wp.Failed || r.ErrorCode != "setup_failed" {
		return
	}
	detail := r.ErrorDetail
	if detail == "" {
		detail = "none"
	}
	log.Printf("worker setup failed task=%s attempt=%s revision=%d code=%s detail=%s", r.Binding.TaskID, r.Binding.AttemptID, r.Revision, r.ErrorCode, detail)
}

func decodeWorkerJSON(response *http.Response, output any) error {
	defer response.Body.Close()
	b, err := io.ReadAll(io.LimitReader(response.Body, wp.MaxMetadata+1))
	if err != nil || len(b) > wp.MaxMetadata || wp.DecodeCanonical(bytes.TrimSpace(b), output) != nil {
		return ErrUnknown
	}
	return nil
}

// reconcilePendingCreate is read-only at the platform boundary. It reuses the
// exact original CREATE observation/CAS path; it never calls CreateJob, starts a
// turn, or interprets another kind of UNKNOWN. expectedOperation binds a
// cancellation to the operation captured when its request was admitted.
func (c *WorkerCoordinator) reconcilePendingCreate(ctx context.Context, task, attempt, expectedOperation string) error {
	h, err := c.database.GetExecutionHandle(ctx, attempt)
	if errors.Is(err, store.ErrExecutionHandleNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if h.TaskID != task {
		return ErrWorkerControl
	}
	if released(h) {
		return store.ErrExecutionReleased
	}
	if !h.Unresolved() || h.OperationKind != store.ExecutionOperationCreate {
		return nil
	}
	if h.OperationID == "" || (expectedOperation != "" && h.OperationID != expectedOperation) {
		return ErrUnknownUnresolved
	}
	reader, err := NewControlled(c.runtime, c.database, c)
	if err != nil {
		return err
	}
	// Keep this exact snapshot's operation identity. Calling the broad Reconcile
	// dispatcher after another read could select a newer, unrelated operation.
	_, err = reader.reconcileCreate(ctx, h)
	return err
}

func (c *WorkerCoordinator) advanceLifecycle(ctx context.Context, taskID, attemptID string, targetTask domain.TaskState, targetAttempt domain.AttemptState) {
	if c == nil || c.database == nil {
		return
	}
	if err := c.database.AdvanceAttemptLifecycle(ctx, taskID, attemptID, targetTask, targetAttempt); err != nil && !errors.Is(err, store.ErrTaskNotFound) && !errors.Is(err, store.ErrAttemptNotFound) {
		log.Printf("advance attempt lifecycle task=%s attempt=%s: %v", taskID, attemptID, err)
	}
}

func (c *WorkerCoordinator) ensureStarted(ctx context.Context, task, attempt string) (store.ExecutionInput, error) {
	in, err := c.database.GetExecutionInput(ctx, task, attempt)
	if err != nil || in.CancelRequested {
		return in, ErrWorkerControl
	}
	if err = c.reconcilePendingCreate(ctx, task, attempt, ""); err != nil {
		return in, err
	}
	// A cancellation may have committed during the platform read. Re-read the
	// permanent fence before readiness/start; BeginInitialTurn checks it again
	// atomically with its durable intent.
	in, err = c.database.GetExecutionInput(ctx, task, attempt)
	if err != nil || in.CancelRequested {
		return in, ErrWorkerControl
	}
	if in.Revision > 0 {
		c.advanceLifecycle(ctx, task, attempt, domain.TaskRunning, domain.AttemptRunning)
		return in, nil
	}
	handle, err := c.database.GetExecutionHandle(ctx, attempt)
	if err != nil || handle.Unresolved() || released(handle) {
		return in, ErrUnknownUnresolved
	}
	if in.JobID == "" {
		return in, ErrWorkerControl
	}
	if c.intakePaused {
		return in, ErrIntakePaused
	}
	labels, err := c.route(ctx, in)
	if err != nil {
		return in, err
	}
	target, err := c.runtime.protocolTarget(ctx, in, labels, true)
	if err != nil {
		return in, err
	}
	// Persist the target before any credential-bearing request. A competing
	// observer must win the same immutable pin, even before revision one.
	in, err = c.database.PinExecutionTarget(ctx, task, attempt, target.JobID, target.JobUID, target.PodName, target.PodUID)
	if err != nil {
		return in, err
	}
	c.advanceLifecycle(ctx, task, attempt, domain.TaskDispatched, domain.AttemptStarting)
	// The health read verifies the target; the admitted start below repeats
	// no read-only preparation.
	var health wp.Health
	if err = c.workerJSON(ctx, in, http.MethodGet, "healthz", nil, &health); err != nil || health.ValidateFor(in.Binding) != nil {
		return in, ErrWorkerNotReady
	}
	turn, created, err := c.database.BeginInitialTurn(ctx, task, attempt)
	if err != nil {
		return in, err
	}
	if created {
		var receipt wp.TurnReceipt
		err = c.submitWorkerJSON(ctx, in, http.MethodPost, "start", turn.Request, &receipt)
		if err != nil {
			return in, ErrUnknown
		}
		if receipt.ValidateFor(in.Binding, turn.Request.Revision, turn.Request.OperationID) != nil {
			return in, ErrUnknown
		}
		if err = c.database.SettleExecutionTurn(ctx, receipt); err != nil {
			return in, ErrUnknown
		}
		logTurnFailure(receipt)
	}
	c.advanceLifecycle(ctx, task, attempt, domain.TaskRunning, domain.AttemptRunning)
	return c.database.GetExecutionInput(ctx, task, attempt)
}
func (c *WorkerCoordinator) readTurn(ctx context.Context, in store.ExecutionInput) (wp.TurnReceipt, error) {
	turn, err := c.database.GetExecutionTurn(ctx, in.Spec.TaskID, in.Spec.AttemptID, in.Revision)
	if err != nil {
		return wp.TurnReceipt{}, err
	}
	if turn.Receipt != nil && (turn.Receipt.State == wp.Succeeded || turn.Receipt.State == wp.Failed || turn.Receipt.State == wp.Cancelled) {
		return *turn.Receipt, nil
	}
	var receipt wp.TurnReceipt
	if err = c.workerJSON(ctx, in, http.MethodGet, "operations/"+url.PathEscape(turn.Request.OperationID), nil, &receipt); err != nil {
		return receipt, err
	}
	if receipt.ValidateFor(in.Binding, in.Revision, turn.Request.OperationID) != nil {
		return receipt, ErrUnknown
	}
	if err = c.database.SettleExecutionTurn(ctx, receipt); err != nil {
		return receipt, err
	}
	logTurnFailure(receipt)
	return receipt, nil
}
func (c *WorkerCoordinator) Observe(ctx context.Context, task, attempt string) (Job, error) {
	if job, handled, err := c.observePlatformTerminal(ctx, task, attempt); handled {
		return job, err
	}
	in, err := c.ensureStarted(ctx, task, attempt)
	if err != nil {
		return Job{}, err
	}
	if in.SealID != "" && in.Sealed == nil {
		turn, e := c.database.GetExecutionTurn(ctx, task, attempt, in.Revision)
		if e != nil {
			return Job{}, e
		}
		var sealed wp.SealedResult
		if e = c.workerJSON(ctx, in, http.MethodGet, "seals/"+url.PathEscape(in.SealID), nil, &sealed); e != nil || sealed.ValidateFor(in.Spec, wp.SealRequest{Version: wp.Version, Binding: in.Binding, Revision: in.Revision, TurnID: turn.Request.OperationID, OperationID: in.SealID}) != nil || sealed.SealID != in.SealID || sealed.TurnID != turn.Request.OperationID {
			return Job{}, ErrUnknown
		}
		if e = c.database.SettleExecutionSeal(ctx, sealed); e != nil {
			return Job{}, e
		}
		in, e = c.database.GetExecutionInput(ctx, task, attempt)
		if e != nil {
			return Job{}, e
		}
	}
	if in.CustodyReference != "" {
		if _, err = c.Verify(ctx, task, attempt); err != nil {
			return Job{}, err
		}
		return Job{ID: in.JobID, UID: in.Binding.JobUID, TaskID: task, AttemptID: attempt, State: JobSucceeded}, nil
	}
	receipt, err := c.readTurn(ctx, in)
	if err != nil {
		return Job{}, err
	}
	state := JobRunning
	switch receipt.State {
	case wp.Failed:
		state = JobFailed
	case wp.Cancelled:
		state = JobCancelled
	case wp.Unknown:
		return Job{}, ErrUnknown
	}
	return Job{ID: in.JobID, UID: in.Binding.JobUID, TaskID: task, AttemptID: attempt, State: state}, nil
}

// settleMessage records the worker's receipt of a submitted message. Without a
// usable receipt, or when the ledger refuses it, a receipt that a concurrent
// observation already settled for the same operation is the evidence instead.
func (c *WorkerCoordinator) settleMessage(ctx context.Context, turn store.ExecutionTurn, receipt wp.TurnReceipt, readErr error) (wp.TurnReceipt, error) {
	request := turn.Request
	if readErr == nil && receipt.ValidateFor(request.Binding, request.Revision, request.OperationID) == nil && c.database.SettleExecutionTurn(ctx, receipt) == nil {
		logTurnFailure(receipt)
		return receipt, nil
	}
	settled, err := c.database.GetExecutionTurn(ctx, request.Binding.TaskID, request.Binding.AttemptID, request.Revision)
	if err != nil || settled.Request.OperationID != request.OperationID || settled.Receipt == nil {
		return wp.TurnReceipt{}, ErrUnknown
	}
	return *settled.Receipt, nil
}
func (c *WorkerCoordinator) SendMessage(ctx context.Context, task, attempt, message string) error {
	in, err := c.database.GetExecutionInput(ctx, task, attempt)
	if err != nil {
		return err
	}
	if in.Revision < 1 || in.CancelRequested {
		return ErrWorkerControl
	}
	if _, err = c.readTurn(ctx, in); err != nil {
		return err
	}
	// Read-only preparation completes before the revision is consumed.
	if err = c.preflight(ctx, in); err != nil {
		return err
	}
	turn, err := c.database.BeginExecutionTurn(ctx, task, attempt, in.Revision, message)
	if err != nil {
		return err
	}
	var receipt wp.TurnReceipt
	err = c.submitWorkerJSON(ctx, in, http.MethodPost, "messages", turn.Request, &receipt)
	// Whatever the worker did with the message is settled even when the caller
	// has gone meanwhile. The readback and the ledger each have their own
	// bound, so neither can hold this call or use up the other's time.
	if err != nil || receipt.ValidateFor(in.Binding, turn.Request.Revision, turn.Request.OperationID) != nil {
		// The worker replies only when the whole turn has ended, so a turn
		// longer than the request bound loses the reply of an accepted
		// message. It is never sent again: the worker's own record of this
		// exact operation is read once instead.
		receipt = wp.TurnReceipt{}
		err = c.workerJSON(context.WithoutCancel(ctx), in, http.MethodGet, "operations/"+url.PathEscape(turn.Request.OperationID), nil, &receipt)
	}
	settleCtx, cancel := fenceContext(ctx)
	defer cancel()
	if receipt, err = c.settleMessage(settleCtx, turn, receipt, err); err != nil {
		return ErrUnknown
	}
	if receipt.State == wp.Unknown {
		return ErrUnknown
	}
	if receipt.State == wp.Failed {
		return ErrWorkerControl
	}
	return nil
}
func (c *WorkerCoordinator) Collect(ctx context.Context, task, attempt string) (Result, error) {
	in, err := c.database.GetExecutionInput(ctx, task, attempt)
	if err != nil || in.CancelRequested || in.Revision < 1 {
		return Result{}, ErrWorkerControl
	}
	if in.CustodyReference != "" {
		receipt, e := c.Verify(ctx, task, attempt)
		if e != nil {
			return Result{}, e
		}
		return Result{CommitSHA: receipt.Sealed.Artifact.Result, CustodyReference: receipt.Reference}, nil
	}
	if in.Sealed == nil {
		turn, e := c.readTurn(ctx, in)
		if e != nil {
			return Result{}, e
		}
		if turn.State != wp.Succeeded {
			return Result{}, ErrWorkerNotReady
		}
		// Read-only preparation completes before a seal identity is allocated.
		if e := c.preflight(ctx, in); e != nil {
			return Result{}, e
		}
		seal, created, e := c.database.BeginExecutionSeal(ctx, task, attempt, in.Revision)
		if e != nil {
			return Result{}, e
		}
		var sealed wp.SealedResult
		if created {
			e = c.submitWorkerJSON(ctx, in, http.MethodPost, "seal", seal, &sealed)
		} else {
			e = c.workerJSON(ctx, in, http.MethodGet, "seals/"+url.PathEscape(seal.OperationID), nil, &sealed)
		}
		if e != nil || seal.Revision != in.Revision || sealed.ValidateFor(in.Spec, seal) != nil || sealed.TurnID != seal.TurnID || sealed.SealID != seal.OperationID {
			return Result{}, ErrUnknown
		}
		if e = c.database.SettleExecutionSeal(ctx, sealed); e != nil {
			return Result{}, ErrUnknown
		}
		in, e = c.database.GetExecutionInput(ctx, task, attempt)
		if e != nil {
			return Result{}, e
		}
	}
	receipt, err := c.objects.Read(ctx, in.Spec, in.Binding, in.Revision)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		receipt, err = c.objects.Recover(ctx, in.Spec, in.Binding, in.Revision)
	}
	if errors.Is(err, os.ErrNotExist) {
		downloadCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		response, e := c.workerRequest(downloadCtx, in, http.MethodGet, "bundle/"+in.Sealed.Artifact.SHA256, nil)
		if e != nil {
			return Result{}, e
		}
		defer response.Body.Close()
		if response.ContentLength != in.Sealed.Artifact.Size {
			return Result{}, ErrUnknown
		}
		receipt, err = c.objects.Retain(downloadCtx, in.Spec, in.Binding, *in.Sealed, response.Body)
	}
	if errors.Is(err, controllercustody.ErrResultInvalid) {
		// Terminal for this sealed result: its retained bytes match the seal but
		// fail verification. Surface the type; no transfer is repeated.
		return Result{}, fmt.Errorf("%w: %w", ErrWorkerControl, controllercustody.ErrResultInvalid)
	}
	if err != nil || receipt.ValidateFor(in.Spec, in.Binding, in.Revision) != nil || receipt.Sealed != *in.Sealed {
		return Result{}, ErrWorkerControl
	}
	if err = c.database.RecordExecutionCustody(ctx, receipt.Sealed, receipt.Reference); err != nil {
		return Result{}, ErrUnknown
	}
	return Result{CommitSHA: receipt.Sealed.Artifact.Result, CustodyReference: receipt.Reference}, nil
}

// Verify has no worker or platform dependency: cold readback can succeed after
// the original Pod and repository source have become unreachable.
func (c *WorkerCoordinator) Verify(ctx context.Context, task, attempt string) (controllercustody.Receipt, error) {
	in, err := c.database.GetExecutionInput(ctx, task, attempt)
	if err != nil || in.CancelRequested || in.Sealed == nil || in.Sealed.Revision != in.Revision || in.CustodyReference == "" {
		return controllercustody.Receipt{}, ErrWorkerControl
	}
	receipt, err := c.objects.Read(ctx, in.Spec, in.Binding, in.Revision)
	if err != nil || receipt.Reference != in.CustodyReference || receipt.Sealed != *in.Sealed || receipt.ValidateFor(in.Spec, in.Binding, in.Revision) != nil {
		return controllercustody.Receipt{}, ErrWorkerControl
	}
	return receipt, nil
}

// MayRelease refuses started, unverified attempts. A never-submitted idle Job
// can be cleaned up without inventing a successful result.
func (c *WorkerCoordinator) MayRelease(ctx context.Context, task, attempt string) error {
	if m, e := c.database.GetExecutionMaintenance(ctx, task, attempt); e == nil {
		if m.State != "SETTLED" {
			return ErrWorkerControl
		}
		return c.database.MaintenanceAllowsRelease(ctx, task, attempt)
	} else if !errors.Is(e, store.ErrExecutionProtocolNotFound) {
		return e
	}
	in, err := c.database.GetExecutionInput(ctx, task, attempt)
	if err != nil {
		return ErrWorkerControl
	}
	if in.Revision == 0 {
		return nil
	}
	if in.CancelRequested {
		if _, e := c.database.GetExecutionTurn(ctx, task, attempt, 1); errors.Is(e, store.ErrExecutionProtocolNotFound) {
			return nil
		}
	}
	receipt, err := c.Verify(ctx, task, attempt)
	if err != nil {
		return err
	}
	validation, err := c.database.GetValidationResult(ctx, "completion-"+attempt)
	if err != nil || validation.State != "PASSED" || validation.OutputRef != receipt.Reference {
		return ErrWorkerControl
	}
	ref, err := c.database.GetGitRef(ctx, task, attempt)
	if err != nil || ref.CommitSHA != receipt.Sealed.Artifact.Result || ref.Branch != in.Spec.Branch {
		return ErrWorkerControl
	}
	return nil
}

func (r *KubernetesRuntime) validateCleanupJob(job kJob, in store.ExecutionInput, route map[string]string) error {
	if in.JobID != jobName(in.Spec.TaskID, in.Spec.AttemptID) || in.Binding.JobUID == "" || !r.jobEvidence(job) || job.Metadata.Name != in.JobID || job.Metadata.UID != in.Binding.JobUID || !sameLabels(job.Metadata.Labels, map[string]string{"task_id": in.Spec.TaskID, "attempt_id": in.Spec.AttemptID, "executor": executorName, controlSpecLabel: controlDigestLabel(in.Binding.SpecSHA256)}) || sameRoute(observedRouteLabels(job.Metadata.Labels), route) != nil {
		return ErrWorkerControl
	}
	return nil
}

func validCleanupPin(in store.ExecutionInput) bool {
	if (in.JobID == "") != (in.Binding.JobUID == "") || (in.PodName == "") != (in.Binding.PodUID == "") {
		return false
	}
	if in.JobID != "" && (in.JobID != jobName(in.Spec.TaskID, in.Spec.AttemptID) || !wp.ValidID(in.Binding.JobUID)) {
		return false
	}
	if in.PodName != "" && (in.JobID == "" || !wp.ValidID(in.PodName) || !wp.ValidID(in.Binding.PodUID)) {
		return false
	}
	return in.Revision == 0 || in.PodName != ""
}

func (r *KubernetesRuntime) validateCleanupPod(pod kPod, in store.ExecutionInput, route map[string]string) error {
	id := jobName(in.Spec.TaskID, in.Spec.AttemptID)
	// List items may omit TypeMeta; an explicitly foreign kind or version is
	// never evidence for this Pod.
	if pod.foreignType() {
		return ErrWorkerControl
	}
	if in.JobID != id || in.Binding.JobUID == "" || !wp.ValidID(pod.Metadata.Name) || !wp.ValidID(pod.Metadata.UID) || !sameNamespace(pod.Metadata.Namespace, r.config.Namespace) || !sameLabels(pod.Metadata.Labels, map[string]string{"task_id": in.Spec.TaskID, "attempt_id": in.Spec.AttemptID, "executor": executorName, controlSpecLabel: controlDigestLabel(in.Binding.SpecSHA256)}) || sameRoute(observedRouteLabels(pod.Metadata.Labels), route) != nil {
		return ErrWorkerControl
	}
	if in.PodName != "" && (pod.Metadata.Name != in.PodName || pod.Metadata.UID != in.Binding.PodUID) {
		return ErrWorkerControl
	}
	for _, owner := range pod.Metadata.OwnerReferences {
		if owner.Kind == "Job" && owner.Name == id && owner.UID == in.Binding.JobUID {
			return nil
		}
	}
	return ErrWorkerControl
}

// errPinnedPodUnlisted reports a pinned Pod that its GET returned, with the
// exact pinned identity, but that the complete list read after it does not
// contain. The two reads are separate snapshots, so a Pod that finishes
// terminating between them looks like this. It proves neither presence nor
// absence: a caller may only observe again, and otherwise refuses it like
// every other ErrWorkerControl.
var errPinnedPodUnlisted = fmt.Errorf("%w: pinned Pod is not in the Pod list", ErrWorkerControl)

func (r *KubernetesRuntime) controlledCleanupPods(ctx context.Context, in store.ExecutionInput, route map[string]string) (kPodList, error) {
	var pods kPodList
	if !validCleanupPin(in) {
		return pods, ErrWorkerControl
	}
	pinnedPresent := false
	if in.PodName != "" {
		// A selector can hide a replacement whose labels changed. Read the
		// durable name independently before any foreground Job deletion.
		var pod kPod
		err := r.exchange(ctx, http.MethodGet, r.path("api/v1/namespaces/"+url.PathEscape(r.config.Namespace)+"/pods/"+url.PathEscape(in.PodName)), nil, &pod, true)
		if err == nil {
			// A direct Pod GET must identify core/v1 Pod, as for control targets.
			if pod.Kind != "Pod" || pod.APIVersion != "v1" {
				return pods, ErrWorkerControl
			}
			if err = r.validateCleanupPod(pod, in, route); err != nil {
				return pods, err
			}
			pinnedPresent = true
		} else if !isNotFound(err) {
			return pods, err
		}
	}
	id := jobName(in.Spec.TaskID, in.Spec.AttemptID)
	selector := url.QueryEscape("job-name=" + id + ",task_id=" + in.Spec.TaskID + ",attempt_id=" + in.Spec.AttemptID)
	if err := r.exchange(ctx, http.MethodGet, r.path("api/v1/namespaces/"+url.PathEscape(r.config.Namespace)+"/pods?labelSelector="+selector), nil, &pods, true); err != nil {
		return pods, err
	}
	// The same complete core/v1 PodList rule as every other list reader.
	if !pods.complete(pods.Items != nil) {
		return pods, ErrUnknown
	}
	for _, pod := range pods.Items {
		if err := r.validateCleanupPod(pod, in, route); err != nil {
			return pods, err
		}
	}
	if pinnedPresent && len(pods.Items) == 0 {
		return pods, errPinnedPodUnlisted
	}
	if in.PodName != "" && ((pinnedPresent && len(pods.Items) != 1) || (!pinnedPresent && len(pods.Items) != 0)) {
		return pods, ErrWorkerControl
	}
	return pods, nil
}

func (c *WorkerCoordinator) cancelOriginalJob(ctx context.Context, h store.ExecutionHandle, route map[string]string) error {
	in, err := c.database.GetExecutionInput(ctx, h.TaskID, h.AttemptID)
	if err != nil || in.JobID != h.ExternalID || in.Binding.JobUID == "" {
		return fmt.Errorf("%w: cleanup identity unavailable", ErrRejected)
	}
	job, err := c.runtime.executionJobBound(ctx, h.ExternalID, h.TaskID, h.AttemptID, route, true)
	if errors.Is(err, ErrExecutionNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: cleanup identity unavailable", ErrRejected)
	}
	if c.runtime.validateCleanupJob(job, in, route) != nil {
		return fmt.Errorf("%w: cleanup identity unavailable", ErrRejected)
	}
	if _, err := c.runtime.controlledCleanupPods(ctx, in, route); err != nil {
		return fmt.Errorf("%w: cleanup identity unavailable", ErrRejected)
	}
	return c.runtime.deleteWithUID(ctx, c.runtime.path("apis/batch/v1/namespaces/"+url.PathEscape(c.runtime.config.Namespace)+"/jobs/"+url.PathEscape(in.JobID)), "Job", c.runtime.config.Namespace, in.JobID, in.Binding.JobUID, "Foreground")
}

func (e *Executor) VerifyResultCustody(ctx context.Context, task, attempt, branch string, argv []string, commit string) error {
	if e.control == nil {
		return ErrWorkerControl
	}
	receipt, err := e.control.Verify(ctx, task, attempt)
	if err != nil {
		return err
	}
	in, err := e.control.database.GetExecutionInput(ctx, task, attempt)
	if err != nil || in.Spec.Branch != branch || !store.ProtocolCommandMatches(in.Spec.ValidationCommand, argv) || receipt.Sealed.Artifact.Result != commit {
		return ErrWorkerControl
	}
	validation, err := e.control.database.GetValidationResult(ctx, "completion-"+attempt)
	if err == nil && validation.OutputRef != receipt.Reference {
		return ErrWorkerControl
	}
	if err != nil && !errors.Is(err, store.ErrValidationResultNotFound) {
		return ErrWorkerControl
	}
	return nil
}
func (e *Executor) RecordCustodiedCompletion(ctx context.Context, task, attempt, branch string, argv []string, commit string) (store.CompletionRecord, error) {
	if err := e.VerifyResultCustody(ctx, task, attempt, branch, argv, commit); err != nil {
		return store.CompletionRecord{}, err
	}
	receipt, err := e.control.Verify(ctx, task, attempt)
	if err != nil {
		return store.CompletionRecord{}, err
	}
	return e.control.database.RecordVerifiedCompletion(ctx, task, attempt, branch, argv, commit, receipt.Reference)
}

// A lost creation reply can establish its first UID only from the exact durable
// CREATE operation's platform label, before any initial turn was submitted.
func (c *WorkerCoordinator) reconcileCreatedIdentity(ctx context.Context, h store.ExecutionHandle, job Job) error {
	in, err := c.database.GetExecutionInput(ctx, h.TaskID, h.AttemptID)
	if err != nil {
		return err
	}
	if in.Binding.JobUID != "" {
		if in.JobID != job.ID || in.Binding.JobUID != job.UID {
			return ErrWorkerControl
		}
		return nil
	}
	if h.OperationKind != store.ExecutionOperationCreate || h.OperationID == "" || job.CreationOperationID != h.OperationID || job.SpecLabel != controlDigestLabel(in.Binding.SpecSHA256) {
		return ErrWorkerControl
	}
	if _, err = c.database.GetExecutionTurn(ctx, h.TaskID, h.AttemptID, 1); !errors.Is(err, store.ErrExecutionProtocolNotFound) {
		return ErrWorkerControl
	}
	wanted, err := c.route(ctx, in)
	if err != nil || sameRoute(job.RouteLabels, wanted) != nil {
		return ErrRouteMismatch
	}
	return c.PinCreated(ctx, job)
}
