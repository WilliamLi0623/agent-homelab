package k3s

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

// ReconcileMaintenance submits a worker stop only when this call acquired its
// durable intent. Every subsequent call, including restart, is read-only until
// proof allows a separate resource-cleanup admission. The proof is the worker's
// own stop receipt, the platform's record that the original Job failed with no
// Pod left to run, or the complete absence of the original Job and Pods.
func (c *WorkerCoordinator) ReconcileMaintenance(ctx context.Context, m store.ExecutionMaintenance) error {
	var err error
	m, err = c.database.GetCancellation(ctx, m.ID)
	if err != nil {
		return err
	}
	if m.State == "SETTLED" {
		return nil
	}
	if m.OriginalOperationKind == store.ExecutionOperationCreate && m.OriginalOperationID != "" {
		if err := c.reconcilePendingCreate(ctx, m.TaskID, m.AttemptID, m.OriginalOperationID); err != nil {
			return err
		}
	}
	if settled, err := c.database.SettleNeverStarted(ctx, m.ID); err != nil {
		return err
	} else if settled {
		return nil
	}
	in, err := c.database.GetExecutionInput(ctx, m.TaskID, m.AttemptID)
	if err != nil || !in.CancelRequested || in.CancellationID != m.ID || in.Revision != m.Revision {
		return ErrUnknownUnresolved
	}
	// The worker of a Job that failed on the platform answers no stop, sent or
	// not. Its recorded end is the proof the stop was waiting for.
	if reason, proven := c.platformTerminal(ctx, in); proven {
		_, _, err := c.database.RecordPlatformTerminal(ctx, in, reason)
		return err
	}
	if in.Binding.Validate() != nil {
		return ErrUnknownUnresolved
	}
	if gone, e := c.originalExecutionGone(ctx, in); e == nil && gone {
		return c.database.RecordMaintenanceAbsence(ctx, m.ID, in.Binding)
	} else if e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var receipt wp.StopReceipt
	var req wp.StopRequest
	if m.StopRequest == nil {
		prepared := wp.StopRequest{Version: wp.Version, Binding: in.Binding, OperationID: m.ID, PreviousRevision: m.PreviousRevision, Revision: m.Revision}
		if prepared.Validate() != nil {
			return ErrWorkerControl
		}
		request, e := c.prepareWorkerRequest(ctx, in, http.MethodPost, "stop", prepared)
		if e != nil {
			return e
		}
		var created bool
		req, created, err = c.database.BeginMaintenanceStop(ctx, m.ID)
		if err != nil {
			return err
		}
		if req != prepared {
			return ErrWorkerControl
		}
		if created {
			var response *http.Response
			response, err = c.sendWorkerRequest(request)
			if err == nil {
				err = decodeWorkerJSON(response, &receipt)
			}
		} else {
			err = c.workerJSON(ctx, in, http.MethodGet, "cancellations/"+url.PathEscape(req.OperationID), nil, &receipt)
		}
	} else {
		req = *m.StopRequest
		err = c.workerJSON(ctx, in, http.MethodGet, "cancellations/"+url.PathEscape(req.OperationID), nil, &receipt)
	}
	if err != nil {
		_ = c.database.MarkMaintenanceUnknown(context.WithoutCancel(ctx), m.ID)
		return ErrUnknown
	}
	if err := receipt.ValidateFor(req); err != nil {
		return ErrUnknownUnresolved
	}
	if receipt.State == wp.StopUnknown {
		_ = c.database.MarkMaintenanceUnknown(context.WithoutCancel(ctx), m.ID)
		return ErrUnknown
	}
	if receipt.State != wp.StopQuiescent {
		return ErrUnknownUnresolved
	}
	return c.database.RecordMaintenanceQuiescence(ctx, m.ID, receipt)
}

func (c *WorkerCoordinator) originalExecutionGone(ctx context.Context, in store.ExecutionInput) (bool, error) {
	if in.Binding.Validate() != nil || in.JobID == "" || in.PodName == "" {
		return false, ErrWorkerControl
	}
	route, err := c.route(ctx, in)
	if err != nil {
		return false, err
	}
	job, err := c.runtime.executionJobBound(ctx, in.JobID, in.Spec.TaskID, in.Spec.AttemptID, route, true)
	if err == nil {
		if job.Metadata.UID != in.Binding.JobUID || job.Metadata.Labels[controlSpecLabel] != controlDigestLabel(in.Binding.SpecSHA256) {
			return false, ErrWorkerControl
		}
		return false, nil
	}
	if !errors.Is(err, ErrExecutionNotFound) {
		return false, err
	}
	// Enumerate the complete namespace, not a label-filtered subset: labels
	// may change while an original owned Pod still exists.
	var pods struct {
		podListEvidence
		Items []json.RawMessage `json:"items"`
	}
	if err = c.runtime.exchangeBounded(ctx, http.MethodGet, c.runtime.path("api/v1/namespaces/"+url.PathEscape(c.runtime.config.Namespace)+"/pods"), nil, &pods, true, maxPodListReplyBytes); err != nil {
		return false, err
	}
	if !pods.complete(pods.Items != nil) {
		return false, ErrUnknown
	}
	for _, raw := range pods.Items {
		var pod kPod
		if json.Unmarshal(raw, &pod) != nil || pod.Metadata.Name == "" || pod.Metadata.UID == "" || !sameNamespace(pod.Metadata.Namespace, c.runtime.config.Namespace) || pod.foreignType() {
			return false, ErrUnknown
		}
		if pod.Metadata.UID == in.Binding.PodUID || pod.Metadata.Name == in.PodName {
			return false, ErrUnknownUnresolved
		}
		for _, owner := range pod.Metadata.OwnerReferences {
			if !wp.ValidID(owner.Kind) || !wp.ValidID(owner.Name) || !wp.ValidID(owner.UID) {
				return false, ErrUnknown
			}
			if owner.Kind == "Job" && (owner.UID == in.Binding.JobUID || owner.Name == in.JobID) {
				return false, ErrUnknownUnresolved
			}
		}
	}
	// Read the originally pinned Pod by name too, guarding a list whose labels
	// were changed while the workload still exists.
	var original struct{ Metadata struct{ Name, UID string } }
	err = c.runtime.exchange(ctx, http.MethodGet, c.runtime.path("api/v1/namespaces/"+url.PathEscape(c.runtime.config.Namespace)+"/pods/"+url.PathEscape(in.PodName)), nil, &original, true)
	if err == nil {
		return false, ErrUnknownUnresolved
	}
	if !isNotFound(err) {
		return false, err
	}
	return true, nil
}

func (c *WorkerCoordinator) PreparationFailed(ctx context.Context, request JobRequest) error {
	// Only an already pinned, matching preparation is attributable. A refused
	// unpinned request cannot terminalize another request racing to pin input.
	in, err := c.database.GetExecutionInput(ctx, request.TaskID, request.AttemptID)
	if err != nil || request.Route == nil || request.WorkspacePath != "/workspace/"+request.AttemptID {
		return ErrWorkerControl
	}
	route, err := json.Marshal(request.Route)
	if err != nil || in.Spec.Repository != request.Repository || in.Spec.RequestedRef != request.BaseRef || in.Spec.InitialPromptSHA256 != wp.Hash([]byte(request.Prompt)) || in.Spec.RouteSHA256 != wp.Hash(route) || !store.ProtocolCommandMatches(in.Spec.ValidationCommand, request.ValidationCommand) {
		return ErrWorkerControl
	}
	return c.database.RecordPreparationFailure(ctx, in.Binding)
}
