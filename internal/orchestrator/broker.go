package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// dispatchTimeout bounds one dispatch after it left its caller's context: the
// wait for earlier clones, then clone, start and Job creation. When it ends,
// the capacity adapter still records the outcome of an operation in progress.
const dispatchTimeout = 15 * time.Minute

type Claim struct {
	ID         string
	VMID       int
	TaskID     string
	AttemptID  string
	Generation string
	KubeNode   string
}
type ClaimRequest struct {
	TaskID    string
	AttemptID string
}
type Capacity interface {
	Create(context.Context, ClaimRequest) (Claim, error)
	Release(context.Context, Claim) error
}
type Request struct {
	TaskID            string
	AttemptID         string
	ModelProfile      string
	Route             *modelrouter.ResolvedRoute
	Prompt            string
	Repository        string
	BaseRef           string
	WorkspacePath     string
	ValidationCommand []string
}
type Dispatch struct {
	Claim Claim
	Job   k3s.Job
}
type Executor interface {
	CreateJob(context.Context, k3s.JobRequest) (k3s.Job, error)
	SendMessage(context.Context, string, string) error
	Cancel(context.Context, string) error
	CollectResult(context.Context, string) (k3s.Result, error)
}

// refusedDispatchSettler releases the worker of a definitely refused Job
// create and records that the attempt ended before any execution.
type refusedDispatchSettler interface {
	SettleRefusedDispatch(context.Context, Claim) error
}

type JobPreparer interface {
	PrepareJob(context.Context, k3s.JobRequest) (k3s.JobRequest, error)
}

type Broker struct {
	preparer JobPreparer
	capacity Capacity
	executor Executor
}

func New(capacity Capacity, executor Executor) *Broker {
	return &Broker{capacity: capacity, executor: executor}
}
func NewPrepared(capacity Capacity, executor Executor, preparer JobPreparer) (*Broker, error) {
	if capacity == nil || executor == nil || preparer == nil {
		return nil, errors.New("production execution preparation is required")
	}
	return &Broker{capacity: capacity, executor: executor, preparer: preparer}, nil
}

// Dispatch provisions capacity and creates the attempt's Job. An accepted
// dispatch belongs to the Controller, not to the connection that asked for it:
// a client that disconnects or times out does not stop it between two external
// operations. Stopping it is the task cancellation's job, which every admission
// checks in the ledger.
func (b *Broker) Dispatch(ctx context.Context, r Request) (Dispatch, error) {
	if r.TaskID == "" || r.AttemptID == "" {
		return Dispatch{}, fmt.Errorf("task and attempt IDs are required")
	}
	if r.Route == nil {
		return Dispatch{}, fmt.Errorf("frozen worker route is required")
	}
	if err := modelrouter.ValidateResolvedRoute(*r.Route); err != nil {
		return Dispatch{}, fmt.Errorf("invalid resolved route: %w", err)
	}
	if r.Route.Role != modelrouter.RoleWorker {
		return Dispatch{}, fmt.Errorf("invalid resolved route: role %q cannot be dispatched to a worker", r.Route.Role)
	}
	if err := ctx.Err(); err != nil {
		// The caller left before anything was recorded or submitted.
		return Dispatch{}, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dispatchTimeout)
	defer cancel()
	jobRequest := k3s.JobRequest{TaskID: r.TaskID, AttemptID: r.AttemptID, ModelProfile: r.ModelProfile, Route: r.Route, Prompt: r.Prompt, Repository: r.Repository, BaseRef: r.BaseRef, WorkspacePath: r.WorkspacePath, ValidationCommand: r.ValidationCommand}
	if b.preparer != nil {
		var err error
		original := jobRequest
		jobRequest, err = b.preparer.PrepareJob(ctx, jobRequest)
		if err != nil {
			if recorder, ok := b.preparer.(interface {
				PreparationFailed(context.Context, k3s.JobRequest) error
			}); ok {
				_ = recorder.PreparationFailed(ctx, original)
			}
			return Dispatch{}, err
		}
	}
	claim, err := b.capacity.Create(ctx, ClaimRequest{TaskID: r.TaskID, AttemptID: r.AttemptID})
	if err != nil {
		return Dispatch{}, err
	}
	jobRequest.NodeName = claim.KubeNode
	job, err := b.executor.CreateJob(ctx, jobRequest)
	if errors.Is(err, k3s.ErrUnknown) || errors.Is(err, k3s.ErrUnknownUnresolved) || errors.Is(err, store.ErrCancellationRequested) {
		// A Job may exist: the worker it runs on is not torn down until the
		// operation is reconciled.
		return Dispatch{Claim: claim}, err
	}
	if err != nil {
		// A definite refusal: no Job exists. Release the worker and, where the
		// capacity can prove it, record the attempt's terminal outcome so a
		// fresh attempt can be created. Either step that fails is resumed by
		// the observation loop from the durable release record.
		if settler, ok := b.capacity.(refusedDispatchSettler); ok {
			_ = settler.SettleRefusedDispatch(ctx, claim)
		} else {
			_ = b.capacity.Release(ctx, claim)
		}
		return Dispatch{}, err
	}
	return Dispatch{Claim: claim, Job: job}, nil
}
func (b *Broker) SendMessage(ctx context.Context, d Dispatch, message string) error {
	if d.Job.ID == "" {
		return fmt.Errorf("dispatch has no job")
	}
	return b.executor.SendMessage(ctx, d.Job.ID, message)
}
func (b *Broker) Cancel(ctx context.Context, d Dispatch) error {
	if d.Job.ID == "" {
		return fmt.Errorf("dispatch has no job")
	}
	if err := b.executor.Cancel(ctx, d.Job.ID); err != nil {
		return err
	}
	return b.capacity.Release(ctx, d.Claim)
}
func (b *Broker) CollectResult(ctx context.Context, d Dispatch) (k3s.Result, error) {
	if d.Job.ID == "" {
		return k3s.Result{}, fmt.Errorf("dispatch has no job")
	}
	return b.executor.CollectResult(ctx, d.Job.ID)
}
func (b *Broker) Complete(ctx context.Context, d Dispatch) (k3s.Result, error) {
	result, err := b.CollectResult(ctx, d)
	if err != nil {
		return k3s.Result{}, err
	}
	if err := b.capacity.Release(ctx, d.Claim); err != nil {
		return k3s.Result{}, err
	}
	return result, nil
}
