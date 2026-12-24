package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

var ErrReleaseOperationsUnavailable = errors.New("release operations are not configured")

type K3sNodeLifecycle interface {
	Cordon(context.Context, string) error
	CleanupExecution(context.Context, string, string) error
	Drain(context.Context, string) error
	RemoveNode(context.Context, string) error
	VerifyNodeRemoved(context.Context, string) error
}

type ProxmoxNodeLifecycle interface {
	VerifyIdentity(context.Context, capacity.Node) error
	Observe(context.Context, int) (capacity.Node, error)
	Stop(context.Context, int) error
	Destroy(context.Context, int) error
}

// ReleaseOperations composes the Kubernetes and Proxmox boundaries without
// allowing either subsystem to skip the mandatory release order.
type ReleaseOperations struct {
	inputs           *store.Store
	routes           k3s.AttemptRouteReader
	k3s              K3sNodeLifecycle
	proxmox          ProxmoxNodeLifecycle
	stopTimeout      time.Duration
	stopPollInterval time.Duration
}

func NewReleaseOperations(k3s K3sNodeLifecycle, proxmox ProxmoxNodeLifecycle) *ReleaseOperations {
	return &ReleaseOperations{k3s: k3s, proxmox: proxmox, stopTimeout: 30 * time.Second, stopPollInterval: 250 * time.Millisecond}
}

// WithRouteSource supplies the trusted source of each attempt's frozen route.
// A Kubernetes lifecycle that can bind its cleanup to that route is then only
// ever used with it.
func (o *ReleaseOperations) WithRouteSource(routes k3s.AttemptRouteReader) *ReleaseOperations {
	o.routes = routes
	return o
}

// WithExecutionSource requires durable original resource pins during cleanup.
func (o *ReleaseOperations) WithExecutionSource(database *store.Store) *ReleaseOperations {
	o.inputs = database
	return o
}

// routeBoundCleaner is implemented by lifecycles whose cleanup deletes the
// Job only when it carries exactly the attempt's frozen route.
type routeBoundCleaner interface {
	CleanupExecutionBound(ctx context.Context, taskID, attemptID string, route map[string]string) error
}

func (o *ReleaseOperations) validate() error {
	if o == nil || o.k3s == nil || o.proxmox == nil {
		return ErrReleaseOperationsUnavailable
	}
	return nil
}

func (o *ReleaseOperations) Cordon(ctx context.Context, node capacity.Node) error {
	if err := o.validate(); err != nil {
		return err
	}
	return o.k3s.Cordon(ctx, node.KubeNode)
}
func (o *ReleaseOperations) Drain(ctx context.Context, node capacity.Node) error {
	if err := o.validate(); err != nil {
		return err
	}
	if node.TaskID == "" || node.AttemptID == "" {
		return capacity.ErrReleaseInvalid
	}
	cleanup := func() error { return o.k3s.CleanupExecution(ctx, node.TaskID, node.AttemptID) }
	if bound, ok := o.k3s.(routeBoundCleaner); ok {
		// The cleanup deletes a Job: it is bound to the attempt's complete
		// frozen route, read from the durable source. Without that source it
		// submits nothing.
		if o.routes == nil {
			return fmt.Errorf("%w: no source for the frozen route of the attempt", ErrReleaseOperationsUnavailable)
		}
		route, err := k3s.ExpectedRouteLabels(ctx, o.routes, node.TaskID, node.AttemptID)
		if err != nil {
			return err
		}
		cleanup = func() error { return bound.CleanupExecutionBound(ctx, node.TaskID, node.AttemptID, route) }
		// A runtime that requires the original execution identity refuses
		// this route-bound form; it cleans up only with the complete durable
		// pin supplied below (WithExecutionSource).
	}
	if o.inputs != nil {
		bound, ok := o.k3s.(interface {
			CleanupExecutionPinned(context.Context, store.ExecutionInput, map[string]string) error
		})
		if !ok || o.routes == nil {
			return ErrReleaseOperationsUnavailable
		}
		in, err := o.inputs.GetExecutionInput(ctx, node.TaskID, node.AttemptID)
		if err != nil {
			return err
		}
		in, err = o.neverStartedCleanupPin(ctx, in)
		if err != nil {
			return err
		}
		route, err := k3s.ExpectedRouteLabels(ctx, o.routes, node.TaskID, node.AttemptID)
		if err != nil {
			return err
		}
		cleanup = func() error { return bound.CleanupExecutionPinned(ctx, in, route) }
	}
	if err := cleanup(); err != nil {
		return err
	}
	return o.k3s.Drain(ctx, node.KubeNode)
}

// neverStartedCleanupPin returns the pin cleanup is bound to. A cancellation
// advances the input revision, which the pinned cleanup otherwise reads as a
// possibly started turn that needs a Pod identity. When the durable ledger
// proves that no turn was ever admitted, the pin is presented at the revision
// the cancellation recorded as its predecessor. The proof is complete only if
// the settled cancellation is the one recorded on the input, it advanced
// revision 0 to 1 (an admitted turn would have advanced it first, and the
// cancellation fences every later one), no turn exists, no Pod is pinned, no
// seal exists, no stop was submitted and the settled maintenance allows
// release.
//
// The Job may have been created: it is then pinned by name and UID together,
// and the pin keeps both. Cleanup deletes only that UID, with its spec digest
// and route, and validates every listed Pod against the same Job owner, so a
// Pod the Controller never pinned is removed without inventing an identity for
// it. Without a Job pin, cleanup accepts only complete platform absence of the
// deterministic Job and its Pods. Every other input is returned unchanged and
// keeps the strict pin rules.
func (o *ReleaseOperations) neverStartedCleanupPin(ctx context.Context, in store.ExecutionInput) (store.ExecutionInput, error) {
	return neverStartedCleanupPinForStore(ctx, o.inputs, in), nil
}

func neverStartedCleanupPinForStore(ctx context.Context, inputs *store.Store, in store.ExecutionInput) store.ExecutionInput {
	if inputs == nil || !in.CancelRequested || in.Revision != 1 || (in.JobID == "") != (in.Binding.JobUID == "") || in.PodName != "" || in.Binding.PodUID != "" || in.SealID != "" || in.Sealed != nil {
		return in
	}
	m, err := inputs.GetExecutionMaintenance(ctx, in.Spec.TaskID, in.Spec.AttemptID)
	if err != nil {
		return in
	}
	if m.ID != in.CancellationID || m.State != "SETTLED" || !m.TerminalRecorded || m.Revision != in.Revision || m.PreviousRevision != 0 || m.StopRequest != nil || m.AbsenceBinding != nil {
		return in
	}
	if _, err := inputs.GetExecutionTurn(ctx, in.Spec.TaskID, in.Spec.AttemptID, 1); !errors.Is(err, store.ErrExecutionProtocolNotFound) {
		return in
	}
	if err := inputs.MaintenanceAllowsRelease(ctx, in.Spec.TaskID, in.Spec.AttemptID); err != nil {
		return in
	}
	pin := in
	pin.Revision = m.PreviousRevision
	return pin
}

func (o *ReleaseOperations) RemoveNode(ctx context.Context, node capacity.Node) error {
	if err := o.validate(); err != nil {
		return err
	}
	// A live k3s agent can immediately re-register the Node after the API
	// accepts its deletion. Verify the exact Proxmox identity and stop the
	// worker before deleting the Kubernetes Node. Stop is idempotent, and the
	// later STOP checkpoint remains as a durable compatibility/reverification
	// step for existing release progress.
	if err := o.proxmox.VerifyIdentity(ctx, node); err != nil {
		return err
	}
	if err := o.proxmox.Stop(ctx, node.VMID); err != nil {
		return err
	}
	return o.k3s.RemoveNode(ctx, node.KubeNode)
}
func (o *ReleaseOperations) VerifyNodeRemoved(ctx context.Context, node capacity.Node) error {
	if err := o.validate(); err != nil {
		return err
	}
	return o.k3s.VerifyNodeRemoved(ctx, node.KubeNode)
}
func (o *ReleaseOperations) VerifyIdentity(ctx context.Context, node capacity.Node) error {
	if err := o.validate(); err != nil {
		return err
	}
	return o.proxmox.VerifyIdentity(ctx, node)
}
func (o *ReleaseOperations) Stop(ctx context.Context, node capacity.Node) error {
	if err := o.validate(); err != nil {
		return err
	}
	return o.proxmox.Stop(ctx, node.VMID)
}
func (o *ReleaseOperations) VerifyStopped(ctx context.Context, node capacity.Node) error {
	if err := o.validate(); err != nil {
		return err
	}
	timeout := o.stopTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	interval := o.stopPollInterval
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}
	pollCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		observed, err := o.proxmox.Observe(pollCtx, node.VMID)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				return fmt.Errorf("worker VMID %d did not reach stopped state before timeout", node.VMID)
			}
			return err
		}
		if observed.VMID != node.VMID {
			return fmt.Errorf("Proxmox returned VMID %d while verifying worker VMID %d", observed.VMID, node.VMID)
		}
		// The status must name the expected worker: an earlier ownership
		// check cannot make a reply for another (or no) worker name evidence
		// that this worker stopped.
		if node.KubeNode == "" || observed.KubeNode != node.KubeNode {
			return fmt.Errorf("%w: Proxmox status for VMID %d does not name the expected worker", capacity.ErrIdentityInvalid, node.VMID)
		}
		if observed.State == capacity.NodeStopped {
			return nil
		}
		select {
		case <-pollCtx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("worker VMID %d did not reach stopped state (last state %s)", node.VMID, observed.State)
		case <-ticker.C:
		}
	}
}
func (o *ReleaseOperations) Destroy(ctx context.Context, node capacity.Node) error {
	if err := o.validate(); err != nil {
		return err
	}
	return o.proxmox.Destroy(ctx, node.VMID)
}
