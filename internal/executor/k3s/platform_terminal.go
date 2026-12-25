package k3s

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

// maxPodListReplyBytes bounds the namespace-wide Pod list of the
// platform-terminal proof and of a cancellation's absence proof. A list of a
// busy namespace exceeds maxMutationReplyBytes, which would make either proof
// unavailable.
const maxPodListReplyBytes = 16 << 20

// platformTerminal reads whether the attempt's original Job failed on the
// platform and none of its Pods can still run. It only reads: the Job, which
// must be exactly the pinned one, then every Pod of the namespace. A Pod being
// deleted that is not yet terminal still runs. Anything it cannot read, match
// or decode is no proof. reason is the platform's own failure reason; refused
// is a fixed token naming what withheld the proof of a Job that did fail.
func (r *KubernetesRuntime) platformTerminal(ctx context.Context, in store.ExecutionInput, route map[string]string) (reason string, proven bool, refused string) {
	if in.JobID == "" || in.Binding.JobUID == "" {
		return "", false, ""
	}
	job, err := r.executionJobBound(ctx, in.JobID, in.Spec.TaskID, in.Spec.AttemptID, route, true)
	if err != nil || job.Metadata.UID != in.Binding.JobUID || job.Metadata.Labels[controlSpecLabel] != controlDigestLabel(in.Binding.SpecSHA256) {
		return "", false, ""
	}
	reason, failed := job.failedCondition()
	if !failed || job.Status.Active != 0 || job.Status.Terminating != 0 {
		return "", false, ""
	}
	// A failed Job creates no further Pod, so the list read after it is
	// complete. It is not label-filtered: labels may change while a Pod runs.
	var pods struct {
		podListEvidence
		Items []json.RawMessage `json:"items"`
	}
	err = r.exchangeBounded(ctx, http.MethodGet, r.path("api/v1/namespaces/"+url.PathEscape(r.config.Namespace)+"/pods"), nil, &pods, true, maxPodListReplyBytes)
	if errors.Is(err, errReplyOversized) {
		return "", false, "pod-list-oversized"
	}
	if err != nil {
		return "", false, "pod-list-unreadable"
	}
	if !pods.complete(pods.Items != nil) {
		return "", false, "pod-list-incomplete"
	}
	for _, raw := range pods.Items {
		var pod struct {
			kPod
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		}
		if json.Unmarshal(raw, &pod) != nil || pod.Metadata.Name == "" || pod.Metadata.UID == "" || !sameNamespace(pod.Metadata.Namespace, r.config.Namespace) || pod.foreignType() {
			return "", false, "pod-malformed"
		}
		relevant := pod.Metadata.UID == in.Binding.PodUID || pod.Metadata.Name == in.PodName ||
			pod.Metadata.Labels["attempt_id"] == in.Spec.AttemptID || pod.Metadata.Labels["job-name"] == in.JobID
		for _, owner := range pod.Metadata.OwnerReferences {
			if !wp.ValidID(owner.Kind) || !wp.ValidID(owner.Name) || !wp.ValidID(owner.UID) {
				return "", false, "pod-malformed"
			}
			if owner.Kind != "Job" {
				continue
			}
			if owner.Name == in.JobID && owner.UID != in.Binding.JobUID {
				return "", false, "pod-owner-mismatch"
			}
			relevant = relevant || owner.UID == in.Binding.JobUID
		}
		if relevant && pod.Status.Phase != "Succeeded" && pod.Status.Phase != "Failed" {
			return "", false, "pod-not-terminal"
		}
	}
	return reason, true, ""
}

// failedCondition reports the Job controller's own verdict that the Job failed
// for good. Contradictory conditions are no verdict.
func (job kJob) failedCondition() (reason string, failed bool) {
	for _, condition := range job.Status.Conditions {
		switch condition.Type {
		case "Failed":
			if condition.Status != "True" {
				return "", false
			}
			reason, failed = condition.Reason, true
		case "Complete":
			if condition.Status == "True" {
				return "", false
			}
		}
	}
	return reason, failed
}

// platformTerminal is the runtime's proof for the attempt's frozen route. A
// failed Job whose proof is withheld is logged once per attempt and reason.
func (c *WorkerCoordinator) platformTerminal(ctx context.Context, in store.ExecutionInput) (reason string, proven bool) {
	if in.JobID == "" || in.Binding.JobUID == "" {
		return "", false
	}
	route, err := c.route(ctx, in)
	if err != nil {
		return "", false
	}
	reason, proven, refused := c.runtime.platformTerminal(ctx, in, route)
	if refused != "" {
		if _, logged := c.runtime.terminalRefusals.LoadOrStore(in.Spec.AttemptID+" "+refused, struct{}{}); !logged {
			log.Printf("worker Job failed but its Pods are not proven terminal task=%s attempt=%s reason=%s", in.Spec.TaskID, in.Spec.AttemptID, refused)
		}
	}
	return reason, proven
}

// platformTerminalCandidate returns the input of an attempt that a failed Job
// may still decide. A cancellation settles through maintenance, custody holds
// the result, and a worker's own failure keeps its classification.
func (c *WorkerCoordinator) platformTerminalCandidate(ctx context.Context, task, attempt string) (store.ExecutionInput, bool) {
	in, err := c.database.GetExecutionInput(ctx, task, attempt)
	if err != nil || in.CancelRequested || in.CustodyReference != "" {
		return in, false
	}
	if in.Revision > 0 {
		turn, err := c.database.GetExecutionTurn(ctx, task, attempt, in.Revision)
		if err != nil || turn.State == wp.Failed {
			return in, false
		}
	}
	return in, true
}

// observePlatformTerminal ends an attempt whose Job failed on the platform.
// Its worker can no longer answer, so an unsettled turn or seal and an unsealed
// success are a failure: the result is lost. The proof is recorded before it is
// reported. handled=false leaves the ordinary observation as it is; a refusal
// by the ledger is returned and sends nothing.
func (c *WorkerCoordinator) observePlatformTerminal(ctx context.Context, task, attempt string) (job Job, handled bool, err error) {
	if _, ok := c.platformTerminalCandidate(ctx, task, attempt); !ok {
		return Job{}, false, nil
	}
	// A lost CREATE reply is settled by its own readback first.
	if err := c.reconcilePendingCreate(ctx, task, attempt, ""); err != nil {
		return Job{}, true, err
	}
	in, ok := c.platformTerminalCandidate(ctx, task, attempt)
	if !ok {
		return Job{}, false, nil
	}
	reason, proven := c.platformTerminal(ctx, in)
	if !proven {
		return Job{}, false, nil
	}
	if in.Sealed != nil {
		// Collect needs no worker for bytes that are already held here. Only
		// their proven absence makes the sealed result lost.
		_, err := c.objects.Read(ctx, in.Spec, in.Binding, in.Revision)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			_, err = c.objects.Recover(ctx, in.Spec, in.Binding, in.Revision)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return Job{}, false, nil
		}
	}
	m, marked, err := c.database.RecordPlatformTerminal(ctx, in, reason)
	if err != nil {
		return Job{}, true, err
	}
	if !marked {
		return Job{}, true, ErrWorkerControl
	}
	job = Job{ID: in.JobID, UID: in.Binding.JobUID, TaskID: task, AttemptID: attempt, State: JobFailed}
	if m.Outcome == "CANCELLED" {
		job.State = JobCancelled
	}
	return job, true, nil
}
