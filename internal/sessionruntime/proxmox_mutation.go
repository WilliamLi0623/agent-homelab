package sessionruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

func (r *ProxmoxRuntime) PrepareMutation(ctx context.Context, request MutationRequest) (PreparedMutation, error) {
	if !validSessionVMID(request.VMID) {
		return PreparedMutation{}, ErrInvalidConfig
	}
	principal, secret, ok := strings.Cut(r.token, "=")
	if !ok || secret == "" || !validTaskPrincipal(principal) {
		return PreparedMutation{}, ErrInvalidConfig
	}
	expected := store.TaskExpectation{Version: 1, SessionID: request.SessionID, EpochID: request.EpochID, Generation: request.Generation, Node: r.node, Principal: principal, SourceVMID: request.VMID, TargetVMID: request.VMID, TaskType: issuanceTaskType(request.Kind), TaskID: strconv.Itoa(request.VMID)}
	path := "/nodes/" + url.PathEscape(r.node) + "/lxc/" + strconv.Itoa(request.VMID)
	method := http.MethodPost
	var form url.Values
	synchronous := false
	switch request.Kind {
	case "clone":
		q := request.Clone
		if q.VMID != request.VMID || q.TemplateVMID < 3900 || q.TemplateVMID > 3902 || q.SystemStorage != SessionSystemStorage || q.WorkspaceStorage != "pool" || q.WorkspaceSizeGiB < 1 || q.SessionID == "" || q.EpochID == "" || q.Generation == "" || q.Hostname == "" {
			return PreparedMutation{}, ErrInvalidConfig
		}
		if request.SessionID != "" && (request.SessionID != q.SessionID || request.EpochID != q.EpochID || request.Generation != q.Generation) {
			return PreparedMutation{}, ErrInvalidConfig
		}
		expected.SessionID, expected.EpochID, expected.Generation = q.SessionID, q.EpochID, q.Generation
		expected.SourceVMID, expected.TaskID = q.TemplateVMID, strconv.Itoa(q.TemplateVMID)
		var source struct {
			Data map[string]json.RawMessage `json:"data"`
		}
		path = "/nodes/" + url.PathEscape(r.node) + "/lxc/" + strconv.Itoa(q.TemplateVMID)
		if err := r.request(ctx, http.MethodGet, path+"/config", nil, &source); err != nil {
			return PreparedMutation{}, err
		}
		var template int
		if json.Unmarshal(source.Data["template"], &template) != nil || template != 1 {
			return PreparedMutation{}, errors.New("clone source is not a verified template")
		}
		owner, err := encodeOwnership(sessionOwnership{Version: 1, SessionID: q.SessionID, EpochID: q.EpochID, Generation: q.Generation})
		if err != nil {
			return PreparedMutation{}, err
		}
		form = url.Values{"newid": {strconv.Itoa(q.VMID)}, "full": {"1"}, "hostname": {q.Hostname}, "storage": {q.SystemStorage}, "pool": {SessionPoolName}, "description": {owner}}
		path += "/clone"
	case "config":
		expected.TaskType, expected.TaskID = "", ""
		q := request.Clone
		if q.VMID != request.VMID || q.WorkspaceStorage != "pool" || q.WorkspaceSizeGiB < 1 {
			return PreparedMutation{}, ErrInvalidConfig
		}
		config, err := r.containerConfig(ctx, request.VMID)
		if err != nil {
			return PreparedMutation{}, err
		}
		if config["lock"] != "" {
			return PreparedMutation{}, ErrGuestLocked
		}
		if _, exists := config["mp0"]; exists {
			return PreparedMutation{}, errors.New("refusing to replace unknown mp0")
		}
		if config["digest"] == "" {
			return PreparedMutation{}, errors.New("config digest missing")
		}
		form = url.Values{"onboot": {"0"}, "cmode": {"shell"}, "digest": {config["digest"]}}
		found := false
		for key, value := range config {
			if strings.HasPrefix(key, "net") {
				found = true
				form.Set(key, withDHCP(value))
			}
		}
		if !found {
			return PreparedMutation{}, errors.New("cloned guest has no network interface")
		}
		if !q.WithoutWorkspace {
			mount := fmt.Sprintf("pool:%d,mp=/workspace,backup=1", q.WorkspaceSizeGiB)
			if q.WorkspaceVolumeID != "" {
				if !strings.HasPrefix(q.WorkspaceVolumeID, "pool:") {
					return PreparedMutation{}, ErrInvalidConfig
				}
				mount = q.WorkspaceVolumeID + ",mp=/workspace,backup=1"
			}
			form.Set("mp0", mount)
		}
		method, path, synchronous = http.MethodPut, path+"/config", true
	case "start", "stop":
		path += "/status/" + request.Kind
	case "destroy":
		config, err := r.containerConfig(ctx, request.VMID)
		if err != nil {
			return PreparedMutation{}, err
		}
		if config["lock"] != "" {
			return PreparedMutation{}, ErrGuestLocked
		}
		for _, volume := range poolVolumeReferences(config) {
			if request.DiscardWorkspace == "" || volume != request.DiscardWorkspace {
				return PreparedMutation{}, ErrWorkspaceStillReferenced
			}
		}
		method = http.MethodDelete
		path += "?" + url.Values{"destroy-unreferenced-disks": {"0"}, "purge": {"0"}}.Encode()
	case "move":
		if !validSessionVMID(request.SourceVMID) || !validSessionVMID(request.TargetVMID) || request.SourceVMID == request.TargetVMID || request.VMID != request.TargetVMID || !strings.HasPrefix(request.VolumeID, "pool:") {
			return PreparedMutation{}, ErrInvalidConfig
		}
		source, err := r.containerConfig(ctx, request.SourceVMID)
		if err != nil {
			return PreparedMutation{}, err
		}
		target, err := r.containerConfig(ctx, request.TargetVMID)
		if err != nil {
			return PreparedMutation{}, err
		}
		if source["lock"] != "" || target["lock"] != "" {
			return PreparedMutation{}, ErrGuestLocked
		}
		if source["digest"] == "" || target["digest"] == "" {
			return PreparedMutation{}, errors.New("workspace move requires both digests")
		}
		if _, exists := target["mp0"]; exists {
			return PreparedMutation{}, errors.New("target already has mp0")
		}
		if len(poolVolumeReferences(target)) != 0 {
			return PreparedMutation{}, errors.New("target already references pool volumes")
		}
		key := ""
		for name, value := range source {
			if (strings.HasPrefix(name, "mp") || strings.HasPrefix(name, "unused")) && volumeIDFromMount(value) == request.VolumeID {
				if key != "" {
					return PreparedMutation{}, errors.New("duplicate source volume reference")
				}
				if strings.HasPrefix(name, "mp") && !hasMountPoint(value, "/workspace") {
					return PreparedMutation{}, errors.New("workspace mounted outside /workspace")
				}
				key = name
			}
		}
		if key == "" {
			return PreparedMutation{}, errors.New("source does not own exact workspace")
		}
		targetKey := "mp0"
		if strings.HasPrefix(key, "unused") {
			targetKey = freeUnusedKey(target)
		}
		expected.SourceVMID, expected.TargetVMID = request.SourceVMID, request.TargetVMID
		expected.SourceKey, expected.TargetKey, expected.VolumeID = key, targetKey, request.VolumeID
		expected.SourceDigest, expected.TargetDigest = source["digest"], target["digest"]
		expected.TaskID = fmt.Sprintf("%d-%s>%d-%s", request.SourceVMID, key, request.TargetVMID, targetKey)
		form = url.Values{"volume": {key}, "target-vmid": {strconv.Itoa(request.TargetVMID)}, "target-volume": {targetKey}, "digest": {source["digest"]}, "target-digest": {target["digest"]}}
		path = "/nodes/" + url.PathEscape(r.node) + "/lxc/" + strconv.Itoa(request.SourceVMID) + "/move_volume"
	case "attach":
		expected.TaskType, expected.TaskID = "", ""
		if !strings.HasPrefix(request.VolumeID, "pool:") {
			return PreparedMutation{}, ErrInvalidConfig
		}
		config, err := r.containerConfig(ctx, request.VMID)
		if err != nil {
			return PreparedMutation{}, err
		}
		if config["lock"] != "" {
			return PreparedMutation{}, ErrGuestLocked
		}
		if config["digest"] == "" {
			return PreparedMutation{}, errors.New("attach requires config digest")
		}
		if _, exists := config["mp0"]; exists {
			return PreparedMutation{}, errors.New("target already has mp0")
		}
		refs := poolVolumeReferences(config)
		if len(refs) != 1 {
			return PreparedMutation{}, errors.New("attach requires one exact unused pool volume")
		}
		held := false
		for key, volume := range refs {
			held = strings.HasPrefix(key, "unused") && volume == request.VolumeID
		}
		if !held {
			return PreparedMutation{}, errors.New("guest does not own exact unused workspace")
		}
		form = url.Values{"mp0": {request.VolumeID + ",mp=/workspace,backup=1"}, "digest": {config["digest"]}}
		method, path, synchronous = http.MethodPut, path+"/config", true
	default:
		return PreparedMutation{}, ErrInvalidConfig
	}
	return PreparedMutation{Request: request, Expectation: expected, issuer: r, requestSnapshot: request, expectationSnapshot: expected, method: method, path: path, form: form, synchronous: synchronous}, nil
}

func validTaskPrincipal(principal string) bool {
	user, token, ok := strings.Cut(principal, "!")
	return ok && user != "" && token != "" && strings.Contains(user, "@") && !strings.Contains(token, "!") && !strings.ContainsAny(principal, "=:\t\r\n /?#")
}

func (r *ProxmoxRuntime) SubmitPreparedMutation(ctx context.Context, plan PreparedMutation) (MutationSubmission, error) {
	principal, secret, ok := strings.Cut(r.token, "=")
	if plan.issuer != r || plan.Request != plan.requestSnapshot || plan.Expectation != plan.expectationSnapshot || !ok || secret == "" || principal != plan.Expectation.Principal || r.node != plan.Expectation.Node {
		return MutationSubmission{}, ErrInvalidConfig
	}
	return r.submitLeaf(ctx, plan.method, plan.path, plan.form, plan.synchronous)
}

// SubmitMutation is a low-level compatibility wrapper. Manager uses the prepared
// boundary so its expectation is committed before this leaf can be sent.
func (r *ProxmoxRuntime) SubmitMutation(ctx context.Context, request MutationRequest) (MutationSubmission, error) {
	plan, err := r.PrepareMutation(ctx, request)
	if err != nil {
		return MutationSubmission{}, err
	}
	return r.SubmitPreparedMutation(ctx, plan)
}

func (r *ProxmoxRuntime) submitLeaf(ctx context.Context, method, path string, form url.Values, synchronous bool) (MutationSubmission, error) {
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := r.request(ctx, method, path, form, &envelope); err != nil {
		var status *proxmoxHTTPError
		if errors.As(err, &status) && status.StatusCode >= 400 && status.StatusCode < 500 {
			return MutationSubmission{Kind: MutationSynchronousRejected}, nil
		}
		return MutationSubmission{}, err
	}
	if synchronous && string(envelope.Data) == "null" {
		return MutationSubmission{Kind: MutationSynchronousSucceeded}, nil
	}
	var upid string
	if json.Unmarshal(envelope.Data, &upid) != nil || !validMutationUPID(upid, r.node) {
		return MutationSubmission{}, fmt.Errorf("%w: mutation returned no valid task or synchronous result", ErrOutcomeUnknown)
	}
	return MutationSubmission{Kind: MutationTaskAccepted, UPID: upid, Node: r.node}, nil
}

func validMutationUPID(upid, node string) bool {
	parts := strings.Split(upid, ":")
	return len(parts) == 9 && parts[0] == "UPID" && parts[1] == node && parts[2] != "" && parts[3] != "" && parts[4] != "" && parts[5] != "" && parts[6] != "" && parts[7] != "" && parts[8] == "" && !strings.ContainsAny(upid, " \t\r\n/?#")
}

func (r *ProxmoxRuntime) ObserveMutationTask(ctx context.Context, upid string) (MutationTaskObservation, error) {
	if !validMutationUPID(upid, r.node) {
		return MutationTaskObservation{}, ErrInvalidConfig
	}
	var envelope struct {
		Data struct {
			UPID       string `json:"upid"`
			Node       string `json:"node"`
			Status     string `json:"status"`
			ExitStatus string `json:"exitstatus"`
			Type       string `json:"type"`
			ID         string `json:"id"`
			User       string `json:"user"`
			TokenID    string `json:"tokenid"`
		} `json:"data"`
	}
	path := "/nodes/" + url.PathEscape(r.node) + "/tasks/" + url.PathEscape(upid) + "/status"
	if err := r.request(ctx, http.MethodGet, path, nil, &envelope); err != nil {
		return MutationTaskObservation{}, err
	}
	parts := strings.Split(upid, ":")
	user := envelope.Data.User
	if envelope.Data.TokenID != "" {
		user += "!" + envelope.Data.TokenID
	}
	if !validTaskPrincipal(user) ||
		envelope.Data.UPID != upid || envelope.Data.Node != r.node ||
		envelope.Data.Type != parts[5] || envelope.Data.ID != parts[6] ||
		user != parts[7] {
		// Never include observed identity or any part of the configured token
		// in errors or events. The status API may split user and tokenid.
		return MutationTaskObservation{}, ErrTaskIdentityMismatch
	}
	return MutationTaskObservation{UPID: upid, Node: r.node, TaskType: envelope.Data.Type, TaskID: envelope.Data.ID, TaskPrincipal: user, Status: envelope.Data.Status, ExitStatus: envelope.Data.ExitStatus, Complete: envelope.Data.Status == "stopped" && strings.TrimSpace(envelope.Data.ExitStatus) != ""}, nil
}
