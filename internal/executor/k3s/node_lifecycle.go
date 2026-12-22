package k3s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

var (
	ErrNodeStillPresent = errors.New("Kubernetes Node is still present")
	ErrDrainTimeout     = errors.New("Kubernetes Node drain timed out")
)

// isConflict reports a failed precondition: the object at the name is no
// longer the one the request was bound to.
func isConflict(err error) bool {
	var status *kubernetesHTTPError
	return !errors.Is(err, ErrUnknown) && errors.As(err, &status) && status.code == http.StatusConflict
}

type podReference struct {
	Namespace string
	Name      string
	UID       string
	Phase     string
	Mirror    bool
	DaemonSet bool
}

// podListEvidence binds a list to core/v1 Pods and requires a complete page.
// Metadata may be omitted, but explicit nulls and malformed pagination fields
// are not absence evidence. Raw fields distinguish omission from JSON null.
type podListEvidence struct {
	Kind       string          `json:"kind"`
	APIVersion string          `json:"apiVersion"`
	Metadata   json.RawMessage `json:"metadata"`
}

func (e podListEvidence) complete(itemsPresent bool) bool {
	if e.Kind != "PodList" || e.APIVersion != "v1" || !itemsPresent {
		return false
	}
	if len(e.Metadata) == 0 {
		return true
	}
	var metadata struct {
		Continue           json.RawMessage `json:"continue"`
		RemainingItemCount json.RawMessage `json:"remainingItemCount"`
	}
	if string(e.Metadata) == "null" || json.Unmarshal(e.Metadata, &metadata) != nil {
		return false
	}
	if len(metadata.Continue) != 0 {
		var token string
		if string(metadata.Continue) == "null" || json.Unmarshal(metadata.Continue, &token) != nil || token != "" {
			return false
		}
	}
	if len(metadata.RemainingItemCount) != 0 {
		var remaining int64
		if string(metadata.RemainingItemCount) == "null" || json.Unmarshal(metadata.RemainingItemCount, &remaining) != nil || remaining != 0 {
			return false
		}
	}
	return true
}

type podListResponse struct {
	podListEvidence
	Items []struct {
		// Retained so an item that explicitly names another kind or API
		// version is refused instead of being read as a Pod.
		podTypeMeta
		Metadata struct {
			Name            string            `json:"name"`
			Namespace       string            `json:"namespace"`
			UID             string            `json:"uid"`
			Annotations     map[string]string `json:"annotations"`
			OwnerReferences []ownerReference  `json:"ownerReferences"`
		} `json:"metadata"`
		// The Node the Pod is bound to. The field selector is the request;
		// this is the object's own statement, and it must agree.
		Spec struct {
			NodeName string `json:"nodeName"`
		} `json:"spec"`
		Status struct {
			Phase string `json:"phase"`
		} `json:"status"`
	} `json:"items"`
}

// ownerReference is a complete Kubernetes owner reference. An exemption is
// derived only from the reference that is the object's controller.
type ownerReference struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
	Controller *bool  `json:"controller"`
}

func (o ownerReference) isController() bool { return o.Controller != nil && *o.Controller }

// drainExemption classifies a listed Pod from its own fields. A DaemonSet Pod
// is one whose single controller reference is an apps/v1 DaemonSet with a name
// and UID; any other reference to a DaemonSet proves nothing. A mirror Pod
// carries a non-empty mirror annotation and, when it names a controller, that
// controller is this v1 Node. More than one controller reference is
// contradictory evidence and leaves the drain UNKNOWN.
func drainExemption(annotations map[string]string, owners []ownerReference, node string) (mirror, daemonSet bool, err error) {
	var controller *ownerReference
	for i := range owners {
		if !owners[i].isController() {
			continue
		}
		if controller != nil {
			return false, false, fmt.Errorf("%w: drain Pod list contains a Pod with more than one controller", ErrUnknown)
		}
		controller = &owners[i]
	}
	if controller != nil && controller.APIVersion == "apps/v1" && controller.Kind == "DaemonSet" && controller.Name != "" && controller.UID != "" {
		daemonSet = true
	}
	if value, annotated := annotations["kubernetes.io/config.mirror"]; annotated && value != "" {
		mirror = controller == nil || controller.APIVersion == "v1" && controller.Kind == "Node" && controller.Name == node && controller.UID != ""
	}
	return mirror, daemonSet, nil
}

// lifecycle bounds one complete lifecycle operation (every request it makes,
// from the first, and every wait between them) by DrainTimeout.
func (r *KubernetesRuntime) lifecycle(ctx context.Context) (context.Context, context.CancelFunc, time.Duration) {
	timeout := r.config.DrainTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	interval := r.config.DrainPollInterval
	if interval <= 0 {
		interval = 100 * time.Millisecond
	}
	bounded, cancel := context.WithTimeout(ctx, timeout)
	return bounded, cancel, interval
}

// lifecycleError reports an operation stopped by its own budget as the
// operation's timeout, keeping the cause (an UNKNOWN mutation stays UNKNOWN).
// A cancelled caller context is returned as it is.
func lifecycleError(parent, bounded context.Context, err, timeout error) error {
	if parent.Err() != nil || bounded.Err() == nil {
		if err == nil {
			return parent.Err()
		}
		return err
	}
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		return timeout
	}
	return fmt.Errorf("%w: %w", timeout, err)
}

// Cordon marks a worker Node unschedulable. It is idempotent because the
// patch sets the desired value rather than toggling the current value.
func (r *KubernetesRuntime) Cordon(ctx context.Context, node string) error {
	if err := r.config.ValidateConfig(); err != nil {
		return err
	}
	if strings.TrimSpace(node) == "" {
		return errors.New("Kubernetes Node name is required")
	}
	path := r.path("api/v1/nodes/" + url.PathEscape(node))
	// The reply is the patched Node: CORDON is complete only when it names
	// this Node and reports it unschedulable.
	var reply objectReply
	err := r.doJSON(ctx, http.MethodPatch, path, map[string]any{"spec": map[string]bool{"unschedulable": true}}, &reply)
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if reply.Kind != "Node" || reply.APIVersion != "v1" || !sameNamespace(reply.Metadata.Namespace, "") || reply.Metadata.Name != node || reply.Spec.Unschedulable == nil || !*reply.Spec.Unschedulable {
		return fmt.Errorf("%w: the reply does not show Node %q cordoned", ErrUnknown, node)
	}
	return nil
}

// Drain cordons first, then deletes only ordinary non-terminal Pods assigned
// to the Node. Mirror and DaemonSet Pods are left for the cluster to manage.
func (r *KubernetesRuntime) Drain(parent context.Context, node string) error {
	ctx, cancel, interval := r.lifecycle(parent)
	defer cancel()
	if err := r.Cordon(ctx, node); err != nil {
		return lifecycleError(parent, ctx, err, ErrDrainTimeout)
	}
	// A DELETE is submitted once per Pod identity under this intent. A Pod that
	// is still listed after an accepted DELETE is terminating: the loop only
	// reads. A Pod that replaces it has another UID and is a distinct target.
	deleted := map[string]struct{}{}
	for {
		pods, err := r.podsOnNode(ctx, node)
		if err != nil {
			return lifecycleError(parent, ctx, err, ErrDrainTimeout)
		}
		remaining := 0
		for _, pod := range pods {
			if pod.Mirror || pod.DaemonSet {
				continue
			}
			if r.requireControl {
				// Targeted cleanup already removed the original workload. A
				// remaining ordinary Pod is not authority to delete a new target.
				return ErrWorkerControl
			}
			if pod.Phase == "Succeeded" || pod.Phase == "Failed" {
				continue
			}
			remaining++
			if _, submitted := deleted[pod.UID]; submitted {
				continue
			}
			deleted[pod.UID] = struct{}{}
			podPath := r.path("api/v1/namespaces/" + url.PathEscape(pod.Namespace) + "/pods/" + url.PathEscape(pod.Name))
			// Bound to the listed Pod's UID: a Pod that replaced it under the
			// same name is not deleted, and the next listing decides.
			if err := r.deleteWithUID(ctx, podPath, "Pod", pod.Namespace, pod.Name, pod.UID, ""); err != nil && !isNotFound(err) && !isConflict(err) {
				return lifecycleError(parent, ctx, err, ErrDrainTimeout)
			}
		}
		if remaining == 0 {
			if ctx.Err() != nil {
				return lifecycleError(parent, ctx, nil, ErrDrainTimeout)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return lifecycleError(parent, ctx, nil, ErrDrainTimeout)
		case <-time.After(interval):
		}
	}
}

// CleanupExecution removes only the deterministic Job and Pods whose labels
// and owner references bind them to the requested task and attempt. It waits
// until both Job and Pods are absent before node teardown may proceed.
func (r *KubernetesRuntime) CleanupExecution(ctx context.Context, taskID, attemptID string) error {
	return r.cleanupExecution(ctx, taskID, attemptID, nil, false, nil)
}

// CleanupExecutionBound is CleanupExecution that deletes the Job only when its
// observed identity includes exactly the frozen route labels of the attempt.
func (r *KubernetesRuntime) CleanupExecutionBound(ctx context.Context, taskID, attemptID string, route map[string]string) error {
	return r.cleanupExecution(ctx, taskID, attemptID, route, true, nil)
}

// CleanupExecutionPinned carries the Controller's durable identity into every
// cleanup read and DELETE precondition, including recovery after Job absence.
func (r *KubernetesRuntime) CleanupExecutionPinned(ctx context.Context, in store.ExecutionInput, route map[string]string) error {
	return r.cleanupOriginalExecution(ctx, in.Spec.TaskID, in.Spec.AttemptID, route, true, &in, "", "", false)
}

func (r *KubernetesRuntime) cleanupExecution(ctx context.Context, taskID, attemptID string, route map[string]string, bound bool, pin *store.ExecutionInput) error {
	return r.cleanupOriginalExecution(ctx, taskID, attemptID, route, bound, pin, "", "", false)
}

// RequiresOriginalExecutionIdentity reports a runtime that cleans up only with
// the Controller's durable identity. Such a runtime accepts only the complete
// pinned input (CleanupExecutionPinned); the Job-only form below is refused.
func (r *KubernetesRuntime) RequiresOriginalExecutionIdentity() bool { return r.requireControl }
func (r *KubernetesRuntime) CleanupOriginalExecution(ctx context.Context, taskID, attemptID string, route map[string]string, jobID, jobUID string) error {
	return r.cleanupOriginalExecution(ctx, taskID, attemptID, route, true, nil, jobID, jobUID, true)
}
func (r *KubernetesRuntime) cleanupOriginalExecution(parent context.Context, taskID, attemptID string, route map[string]string, bound bool, pin *store.ExecutionInput, originalID, originalUID string, strict bool) error {
	ctx, cancel, interval := r.lifecycle(parent)
	defer cancel()
	remain := fmt.Errorf("Kubernetes execution resources remain for task %s attempt %s", taskID, attemptID)
	err := r.cleanupWithin(ctx, interval, taskID, attemptID, route, bound, pin, originalID, originalUID, strict)
	if err == nil && ctx.Err() != nil {
		return lifecycleError(parent, ctx, nil, remain)
	}
	if err != nil {
		return lifecycleError(parent, ctx, err, remain)
	}
	return nil
}

func (r *KubernetesRuntime) cleanupWithin(ctx context.Context, interval time.Duration, taskID, attemptID string, route map[string]string, bound bool, pin *store.ExecutionInput, originalID, originalUID string, strict bool) error {
	if r.requireControl && pin == nil || pin != nil && !validCleanupPin(*pin) {
		return ErrWorkerControl
	}
	if err := r.config.ValidateConfig(); err != nil {
		return err
	}
	if !validLabelValue(taskID) || !validLabelValue(attemptID) {
		return errors.New("task and attempt IDs are required Kubernetes label values")
	}
	id := jobName(taskID, attemptID)
	if strict && originalID != "" && id != originalID {
		return ErrWorkerControl
	}
	jobPath := r.path("apis/batch/v1/namespaces/" + url.PathEscape(r.config.Namespace) + "/jobs/" + url.PathEscape(id))
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	nextPoll := func() error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			return nil
		}
	}
	var job kJob
	err := r.exchange(ctx, http.MethodGet, jobPath, nil, &job, true)
	jobUID := originalUID
	if pin != nil {
		jobUID = pin.Binding.JobUID
		if err == nil && r.validateCleanupJob(job, *pin, route) != nil {
			return ErrWorkerControl
		}
		if err != nil && !isNotFound(err) {
			return err
		}
		// Validate all dependent Pods before the first foreground deletion. A
		// pinned Pod that vanished between the two reads is observed again:
		// nothing is deleted on that snapshot.
		for {
			_, err := r.controlledCleanupPods(ctx, *pin, route)
			if err == nil {
				break
			}
			if !errors.Is(err, errPinnedPodUnlisted) {
				return err
			}
			if err := nextPoll(); err != nil {
				return err
			}
		}
	}
	if err == nil {
		if strict && (originalUID == "" || job.Metadata.UID != originalUID) {
			return ErrWorkerControl
		}
		if !r.jobEvidence(job) || job.Metadata.Name != id || job.Metadata.UID == "" || !sameLabels(job.Metadata.Labels, map[string]string{"task_id": taskID, "attempt_id": attemptID, "executor": executorName}) {
			return errors.New("Kubernetes execution identity mismatch during cleanup")
		}
		if bound {
			if err := sameRoute(observedRouteLabels(job.Metadata.Labels), route); err != nil {
				return fmt.Errorf("%w: %q during cleanup", err, id)
			}
		}
		jobUID = job.Metadata.UID
		err = r.deleteWithUID(ctx, jobPath, "Job", r.config.Namespace, id, job.Metadata.UID, "Foreground")
		if err != nil && !isNotFound(err) {
			return err
		}
	} else if !isNotFound(err) {
		return err
	}

	selector := url.QueryEscape("job-name=" + id + ",task_id=" + taskID + ",attempt_id=" + attemptID)
	// Each Pod UID is deleted once under this intent; a Pod that stays listed
	// after an accepted DELETE is terminating and is only polled.
	podDeleted := map[string]struct{}{}
	for {
		var current kJob
		jobErr := r.exchange(ctx, http.MethodGet, jobPath, nil, &current, true)
		if jobErr != nil && !isNotFound(jobErr) {
			return jobErr
		}
		if jobErr == nil {
			if pin != nil && r.validateCleanupJob(current, *pin, route) != nil {
				return ErrWorkerControl
			}
			if jobUID == "" || !r.jobEvidence(current) || current.Metadata.Name != id || current.Metadata.UID != jobUID || !sameLabels(current.Metadata.Labels, map[string]string{"task_id": taskID, "attempt_id": attemptID, "executor": executorName}) {
				return errors.New("Kubernetes execution identity changed during cleanup")
			}
		}
		var pods kPodList
		var podsErr error
		if pin != nil {
			pods, podsErr = r.controlledCleanupPods(ctx, *pin, route)
		} else {
			podsErr = r.exchange(ctx, http.MethodGet, r.path("api/v1/namespaces/"+url.PathEscape(r.config.Namespace)+"/pods?labelSelector="+selector), nil, &pods, true)
		}
		if errors.Is(podsErr, errPinnedPodUnlisted) {
			// Not proof of absence: only a later snapshot in which the pinned
			// GET is NotFound too can complete the cleanup.
			if err := nextPoll(); err != nil {
				return err
			}
			continue
		}
		if podsErr != nil {
			return podsErr
		}
		// Validate the envelope before deleting Pods or accepting absence,
		// including readback after a deletion submitted under this intent.
		if !pods.complete(pods.Items != nil) {
			return fmt.Errorf("%w: cleanup has no complete Pod list", ErrUnknown)
		}
		for _, pod := range pods.Items {
			if pod.foreignType() || pod.Metadata.Name == "" || pod.Metadata.UID == "" || !sameNamespace(pod.Metadata.Namespace, r.config.Namespace) || !sameLabels(pod.Metadata.Labels, map[string]string{"task_id": taskID, "attempt_id": attemptID, "executor": executorName}) {
				return errors.New("Kubernetes worker Pod identity mismatch during cleanup")
			}
			ownedByJob := false
			for _, owner := range pod.Metadata.OwnerReferences {
				if owner.Kind == "Job" && owner.Name == id {
					ownedByJob = true
					break
				}
			}
			if !ownedByJob {
				return errors.New("Kubernetes worker Pod owner mismatch during cleanup")
			}
			if jobUID == "" {
				// A Pod found after its Job was already absent has no durable
				// owner identity to compare against. Let Kubernetes GC remove it;
				// never delete a same-name resource based on labels alone.
				continue
			}
			ownerUIDMatches := false
			for _, owner := range pod.Metadata.OwnerReferences {
				if owner.Kind == "Job" && owner.Name == id && owner.UID == jobUID {
					ownerUIDMatches = true
					break
				}
			}
			if !ownerUIDMatches {
				return errors.New("Kubernetes worker Pod owner UID mismatch during cleanup")
			}
			if _, submitted := podDeleted[pod.Metadata.UID]; submitted {
				continue
			}
			podDeleted[pod.Metadata.UID] = struct{}{}
			podPath := r.path("api/v1/namespaces/" + url.PathEscape(r.config.Namespace) + "/pods/" + url.PathEscape(pod.Metadata.Name))
			if err := r.deleteWithUID(ctx, podPath, "Pod", r.config.Namespace, pod.Metadata.Name, pod.Metadata.UID, ""); err != nil && !isNotFound(err) {
				return err
			}
		}
		if isNotFound(jobErr) && len(pods.Items) == 0 {
			return nil
		}
		if err := nextPoll(); err != nil {
			return err
		}
	}
}

func (r *KubernetesRuntime) RemoveNode(ctx context.Context, node string) error {
	if err := r.config.ValidateConfig(); err != nil {
		return err
	}
	if strings.TrimSpace(node) == "" {
		return errors.New("Kubernetes Node name is required")
	}
	err := r.deleteAcknowledged(ctx, r.path("api/v1/nodes/"+url.PathEscape(node)), nil, "Node", "", node, "")
	if isNotFound(err) {
		return nil
	}
	return err
}

func (r *KubernetesRuntime) VerifyNodeRemoved(parent context.Context, node string) error {
	if err := r.config.ValidateConfig(); err != nil {
		return err
	}
	ctx, cancel, interval := r.lifecycle(parent)
	defer cancel()
	stillPresent := fmt.Errorf("%w: %s", ErrNodeStillPresent, node)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		// A bounded, strict read: an oversized or malformed reply is no
		// evidence, and only the NotFound Status for this Node is absence.
		var response map[string]any
		err := r.exchange(ctx, http.MethodGet, r.path("api/v1/nodes/"+url.PathEscape(node)), nil, &response, true)
		if isNotFound(err) {
			if ctx.Err() != nil {
				return lifecycleError(parent, ctx, nil, stillPresent)
			}
			return nil
		}
		if err != nil {
			return lifecycleError(parent, ctx, err, stillPresent)
		}
		// Verification only observes. The Node's deletion belongs to
		// REMOVE_NODE's own intent; a mutation repeated here would be
		// replayed by a restart that re-enters this step.
		select {
		case <-ctx.Done():
			return lifecycleError(parent, ctx, nil, stillPresent)
		case <-ticker.C:
		}
	}
}

func (r *KubernetesRuntime) podsOnNode(ctx context.Context, node string) ([]podReference, error) {
	var response podListResponse
	selector := url.QueryEscape("spec.nodeName=" + node)
	if err := r.exchange(ctx, http.MethodGet, r.path("api/v1/pods?fieldSelector="+selector), nil, &response, true); err != nil {
		return nil, err
	}
	if !response.complete(response.Items != nil) {
		return nil, fmt.Errorf("%w: drain has no complete Pod list", ErrUnknown)
	}
	pods := make([]podReference, 0, len(response.Items))
	for _, item := range response.Items {
		// Checked before any reference or exemption is derived: an explicit
		// non-Pod item is no evidence, so the drain stays unresolved.
		if item.foreignType() {
			return nil, fmt.Errorf("%w: drain Pod list contains an item of another kind or API version", ErrUnknown)
		}
		// The selector asked for this Node; a Pod that states another (or no)
		// Node is contradictory evidence, never a target or an exemption.
		if item.Spec.NodeName != node {
			return nil, fmt.Errorf("%w: drain Pod list contains a Pod not assigned to the Node", ErrUnknown)
		}
		pod := podReference{Namespace: item.Metadata.Namespace, Name: item.Metadata.Name, UID: item.Metadata.UID, Phase: item.Status.Phase}
		var err error
		if pod.Mirror, pod.DaemonSet, err = drainExemption(item.Metadata.Annotations, item.Metadata.OwnerReferences, node); err != nil {
			return nil, err
		}
		if pod.Namespace == "" || pod.Name == "" || pod.UID == "" {
			return nil, errors.New("Kubernetes Pod list contained an incomplete identity")
		}
		pods = append(pods, pod)
	}
	return pods, nil
}
