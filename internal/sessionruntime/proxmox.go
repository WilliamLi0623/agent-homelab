package sessionruntime

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

const SessionPoolName = "codex-sessions"

// ErrWorkspaceStillReferenced means destroying the guest would also destroy a
// persistent workspace volume; nothing was sent to Proxmox.
var ErrWorkspaceStillReferenced = errors.New("refusing to destroy a Session LXC that still references a workspace volume")

// ErrGuestLocked means a PVE task holds the guest config lock; its volume
// references are in flux and cannot prove whether a step happened.
var ErrGuestLocked = errors.New("Session guest config is locked by a running Proxmox task")

type ProxmoxConfig struct {
	BaseURL string
	Node    string
	Token   string
	Client  *http.Client
}

type ProxmoxRuntime struct {
	baseURL string
	node    string
	token   string
	client  *http.Client
}

type proxmoxHTTPError struct {
	StatusCode int
	Status     string
	Body       string
}

func (e *proxmoxHTTPError) Error() string {
	return fmt.Sprintf("Proxmox returned %s: %s", e.Status, e.Body)
}

func NewProxmoxRuntime(config ProxmoxConfig) (*ProxmoxRuntime, error) {
	baseURL := strings.TrimSpace(config.BaseURL)
	parsed, err := url.Parse(baseURL)
	localHTTP := false
	if err == nil && parsed.Scheme == "http" {
		host := parsed.Hostname()
		ip := net.ParseIP(host)
		localHTTP = strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
	}
	if err != nil || (parsed.Scheme != "https" && !localHTTP) || parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" || strings.TrimSpace(config.Node) != config.Node || config.Node == "" || strings.TrimSpace(config.Token) != config.Token || config.Token == "" {
		return nil, fmt.Errorf("%w: base URL, node, and API token are required", ErrInvalidConfig)
	}
	client := config.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	return &ProxmoxRuntime{baseURL: strings.TrimRight(baseURL, "/"), node: config.Node, token: config.Token, client: client}, nil
}

type sessionOwnership struct {
	Version    int    `json:"version"`
	SessionID  string `json:"session_id"`
	EpochID    string `json:"epoch_id"`
	Generation string `json:"generation"`
}

func (r *ProxmoxRuntime) TargetAvailable(ctx context.Context, vmid int) (bool, error) {
	if !validSessionVMID(vmid) {
		return false, fmt.Errorf("VMID %d outside interactive Session range", vmid)
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	// Inventory is permission-filtered: a guest outside this token's pool can
	// be invisible but still occupy the global VMID. nextid checks all guests.
	// This is only a preflight; the clone API remains the atomic collision gate.
	path := "/cluster/nextid?vmid=" + strconv.Itoa(vmid)
	if err := r.request(ctx, http.MethodGet, path, nil, &envelope); err != nil {
		var statusErr *proxmoxHTTPError
		var failure struct {
			Errors map[string]string `json:"errors"`
		}
		if errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusBadRequest && json.Unmarshal([]byte(statusErr.Body), &failure) == nil && failure.Errors["vmid"] == fmt.Sprintf("VM %d already exists", vmid) {
			return false, nil
		}
		return false, fmt.Errorf("assert global Proxmox VMID availability: %w", err)
	}
	value := strings.TrimSpace(string(envelope.Data))
	var decimal string
	if json.Unmarshal(envelope.Data, &decimal) == nil {
		value = decimal
	}
	if value != strconv.Itoa(vmid) {
		return false, errors.New("Proxmox global availability check returned an invalid or different VMID")
	}
	return true, nil
}

func (r *ProxmoxRuntime) Clone(ctx context.Context, request RuntimeRequest) (string, error) {
	if !validSessionVMID(request.VMID) || request.TemplateVMID < 3900 || request.TemplateVMID > 3902 || request.SystemStorage != SessionSystemStorage || request.WorkspaceStorage != "pool" || request.WorkspaceSizeGiB < 1 || request.SessionID == "" || request.EpochID == "" || request.Generation == "" || request.Hostname == "" {
		return "", fmt.Errorf("%w: invalid Session clone request", ErrInvalidConfig)
	}
	var source struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	sourcePath := "/nodes/" + url.PathEscape(r.node) + "/lxc/" + strconv.Itoa(request.TemplateVMID) + "/config"
	if err := r.request(ctx, http.MethodGet, sourcePath, nil, &source); err != nil {
		return "", fmt.Errorf("verify Session clone source: %w", err)
	}
	var isTemplate int
	if raw, ok := source.Data["template"]; !ok || json.Unmarshal(raw, &isTemplate) != nil || isTemplate != 1 {
		return "", fmt.Errorf("configured Session clone source %d is not verified as a Proxmox template", request.TemplateVMID)
	}
	ownership, err := encodeOwnership(sessionOwnership{Version: 1, SessionID: request.SessionID, EpochID: request.EpochID, Generation: request.Generation})
	if err != nil {
		return "", err
	}
	form := url.Values{
		"newid":       {strconv.Itoa(request.VMID)},
		"full":        {"1"},
		"hostname":    {request.Hostname},
		"storage":     {request.SystemStorage},
		"pool":        {SessionPoolName},
		"description": {ownership},
	}
	upid, err := r.postTask(ctx, "/nodes/"+url.PathEscape(r.node)+"/lxc/"+strconv.Itoa(request.TemplateVMID)+"/clone", form)
	if err != nil {
		return "", err
	}
	if err := r.waitTask(ctx, upid); err != nil {
		return "", err
	}
	if err := r.configureNetworkAndWorkspace(ctx, request); err != nil {
		return "", fmt.Errorf("configure Session LXC network/workspace: %w", err)
	}
	if request.WithoutWorkspace {
		return "", nil
	}
	return r.WorkspaceVolume(ctx, request.VMID)
}

func (r *ProxmoxRuntime) configureNetworkAndWorkspace(ctx context.Context, request RuntimeRequest) error {
	path := "/nodes/" + url.PathEscape(r.node) + "/lxc/" + strconv.Itoa(request.VMID) + "/config"
	var envelope struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := r.request(ctx, http.MethodGet, path, nil, &envelope); err != nil {
		return err
	}
	// A clone may inherit worker startup and shared SSH identity. Keep it
	// disconnected until the separate trusted bootstrap has completed.
	form := url.Values{"onboot": {"0"}, "cmode": {"shell"}}
	found := false
	for key, raw := range envelope.Data {
		if !strings.HasPrefix(key, "net") {
			continue
		}
		var network string
		if err := json.Unmarshal(raw, &network); err != nil {
			return fmt.Errorf("decode %s: %w", key, err)
		}
		found = true
		form.Set(key, withDHCP(network))
	}
	if !found {
		return errors.New("cloned Session LXC has no network interface to configure")
	}
	if raw, exists := envelope.Data["mp0"]; exists && len(raw) > 0 && string(raw) != "null" {
		return errors.New("Session template already contains mp0; refusing to replace an unknown mount")
	}
	if !request.WithoutWorkspace {
		mount := fmt.Sprintf("%s:%d,mp=/workspace,backup=1", request.WorkspaceStorage, request.WorkspaceSizeGiB)
		if request.WorkspaceVolumeID != "" {
			if !strings.HasPrefix(request.WorkspaceVolumeID, request.WorkspaceStorage+":") {
				return errors.New("existing Session workspace volume is not on configured storage")
			}
			mount = request.WorkspaceVolumeID + ",mp=/workspace,backup=1"
		}
		form.Set("mp0", mount)
	}
	if err := r.request(ctx, http.MethodPut, path, form, nil); err != nil {
		return err
	}
	var configured struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := r.request(ctx, http.MethodGet, path, nil, &configured); err != nil {
		return fmt.Errorf("%w: verify bootstrap isolation: %v", ErrOutcomeUnknown, err)
	}
	for key := range configured.Data {
		if strings.HasPrefix(key, "net") && !form.Has(key) {
			return fmt.Errorf("%w: unexpected network interface %s during bootstrap isolation readback", ErrOutcomeUnknown, key)
		}
	}
	for key, expected := range form {
		if key == "mp0" {
			continue
		}
		var actual string
		raw := configured.Data[key]
		if key == "onboot" {
			var value int
			if json.Unmarshal(raw, &value) == nil {
				actual = strconv.Itoa(value)
			}
		} else {
			_ = json.Unmarshal(raw, &actual)
		}
		if strings.HasPrefix(key, "net") {
			// PVE canonicalises option order on readback; compare options.
			if !sameProxmoxOptions(actual, expected[0]) {
				return fmt.Errorf("%w: bootstrap isolation readback mismatch for %s", ErrOutcomeUnknown, key)
			}
			continue
		}
		if actual != expected[0] {
			return fmt.Errorf("%w: bootstrap isolation readback mismatch for %s", ErrOutcomeUnknown, key)
		}
	}
	if request.WithoutWorkspace {
		if references := poolVolumeReferences(stringConfig(configured.Data)); len(references) != 0 {
			return fmt.Errorf("%w: isolated replacement clone unexpectedly references a workspace volume", ErrOutcomeUnknown)
		}
		return nil
	}
	attached, err := r.WorkspaceVolume(ctx, request.VMID)
	if err != nil {
		return err
	}
	if request.WorkspaceVolumeID != "" && attached != request.WorkspaceVolumeID {
		return errors.New("Proxmox attached a different workspace volume than requested")
	}
	return nil
}

func (r *ProxmoxRuntime) WorkspaceVolume(ctx context.Context, vmid int) (string, error) {
	config, err := r.containerConfig(ctx, vmid)
	if err != nil {
		return "", err
	}
	value, ok := config["mp0"]
	if !ok {
		return "", errors.New("Session workspace mount mp0 is missing")
	}
	volumeID := volumeIDFromMount(value)
	if !strings.HasPrefix(volumeID, "pool:") || !hasMountPoint(value, "/workspace") {
		return "", errors.New("Session workspace mount is not the expected pool:/workspace volume")
	}
	return volumeID, nil
}

func (r *ProxmoxRuntime) WorkspaceReferences(ctx context.Context, vmid int) (map[string]string, error) {
	config, err := r.containerConfig(ctx, vmid)
	if err != nil {
		return nil, err
	}
	if config["lock"] != "" {
		return nil, fmt.Errorf("%w: %s", ErrGuestLocked, config["lock"])
	}
	return poolVolumeReferences(config), nil
}

func poolVolumeReferences(config map[string]string) map[string]string {
	references := make(map[string]string)
	for key, value := range config {
		if !strings.HasPrefix(key, "mp") && !strings.HasPrefix(key, "unused") {
			continue
		}
		if volumeID := volumeIDFromMount(value); strings.HasPrefix(volumeID, "pool:") {
			references[key] = volumeID
		}
	}
	return references
}

// undiscardedMountReferences returns every mp*/unused* mount of a guest config
// that destroying the guest would delete although it is not exactly the
// explicitly discarded workspace volume. PVE destroys every mp*/unused* volume
// with the guest whatever storage it is on, so the check is deliberately not
// limited to "pool:" volumes: any other mount, storage-backed or not, fails
// closed.
func undiscardedMountReferences(config map[string]string, discardWorkspace string) map[string]string {
	references := make(map[string]string)
	for key, value := range config {
		if !strings.HasPrefix(key, "mp") && !strings.HasPrefix(key, "unused") {
			continue
		}
		if volumeID := volumeIDFromMount(value); discardWorkspace == "" || volumeID != discardWorkspace {
			references[key] = volumeID
		}
	}
	return references
}

// MoveWorkspace reassigns the exact workspace volume to the target guest with
// PVE move_volume --target-vmid, guarded by both config digests so that a
// concurrent config change aborts instead of moving the wrong state. It is
// single-shot: any error after the request is sent is ErrOutcomeUnknown and
// must be resolved by observing WorkspaceReferences on both guests.
func (r *ProxmoxRuntime) MoveWorkspace(ctx context.Context, sourceVMID int, volumeID string, targetVMID int) (string, error) {
	if !validSessionVMID(sourceVMID) || !validSessionVMID(targetVMID) || sourceVMID == targetVMID || !strings.HasPrefix(volumeID, "pool:") {
		return "", fmt.Errorf("%w: invalid workspace move", ErrInvalidConfig)
	}
	source, err := r.containerConfig(ctx, sourceVMID)
	if err != nil {
		return "", err
	}
	target, err := r.containerConfig(ctx, targetVMID)
	if err != nil {
		return "", err
	}
	if _, exists := target["mp0"]; exists {
		return "", errors.New("replacement guest already has a mount point mp0")
	}
	sourceKey := ""
	for key, value := range source {
		if (strings.HasPrefix(key, "mp") || strings.HasPrefix(key, "unused")) && volumeIDFromMount(value) == volumeID {
			if strings.HasPrefix(key, "mp") && !hasMountPoint(value, "/workspace") {
				return "", errors.New("Session workspace volume is mounted somewhere other than /workspace")
			}
			sourceKey = key
		}
	}
	if sourceKey == "" {
		return "", errors.New("Session workspace volume is not referenced by the source guest")
	}
	// PVE reassigns an unused volume only to an unused key ("Moving an unused
	// volume to a used one is not possible"), so such a volume is moved to a
	// free unusedN and then attached as mp0.
	targetKey := "mp0"
	if strings.HasPrefix(sourceKey, "unused") {
		targetKey = freeUnusedKey(target)
	}
	form := url.Values{
		"volume":        {sourceKey},
		"target-vmid":   {strconv.Itoa(targetVMID)},
		"target-volume": {targetKey},
		"digest":        {source["digest"]},
		"target-digest": {target["digest"]},
	}
	upid, err := r.postTask(ctx, "/nodes/"+url.PathEscape(r.node)+"/lxc/"+strconv.Itoa(sourceVMID)+"/move_volume", form)
	if err != nil {
		return "", fmt.Errorf("%w: move Session workspace: %v", ErrOutcomeUnknown, err)
	}
	if err := r.waitTask(ctx, upid); err != nil {
		return "", fmt.Errorf("%w: move Session workspace: %v", ErrOutcomeUnknown, err)
	}
	if targetKey != "mp0" {
		moved, err := r.containerConfig(ctx, targetVMID)
		if err != nil {
			return "", fmt.Errorf("%w: read moved Session workspace: %v", ErrOutcomeUnknown, err)
		}
		if err := r.AttachWorkspace(ctx, targetVMID, volumeIDFromMount(moved[targetKey])); err != nil {
			return "", fmt.Errorf("%w: attach moved Session workspace: %v", ErrOutcomeUnknown, err)
		}
	}
	moved, err := r.WorkspaceVolume(ctx, targetVMID)
	if err != nil {
		return "", fmt.Errorf("%w: verify moved Session workspace: %v", ErrOutcomeUnknown, err)
	}
	return moved, nil
}

// ActiveTasks reports whether any Proxmox task is still running for the guest.
// A volume reassign holds only a file lock, which the config does not show.
func (r *ProxmoxRuntime) ActiveTasks(ctx context.Context, vmid int) (bool, error) {
	if !validSessionVMID(vmid) {
		return false, fmt.Errorf("VMID %d outside interactive Session range", vmid)
	}
	var envelope struct {
		Data []json.RawMessage `json:"data"`
	}
	query := url.Values{"source": {"active"}, "vmid": {strconv.Itoa(vmid)}}
	if err := r.request(ctx, http.MethodGet, "/nodes/"+url.PathEscape(r.node)+"/tasks?"+query.Encode(), nil, &envelope); err != nil {
		return false, fmt.Errorf("list active Proxmox tasks: %w", err)
	}
	return len(envelope.Data) > 0, nil
}

func freeUnusedKey(config map[string]string) string {
	for index := 0; ; index++ {
		key := "unused" + strconv.Itoa(index)
		if _, exists := config[key]; !exists {
			return key
		}
	}
}

// AttachWorkspace mounts a workspace volume the guest already owns as an
// unusedN entry at mp0:/workspace, with a digest-guarded config update. The
// result is fully observable from the config, so an interrupted attach is
// resolved by reading it back rather than by guessing.
func (r *ProxmoxRuntime) AttachWorkspace(ctx context.Context, vmid int, volumeID string) error {
	if !validSessionVMID(vmid) || !strings.HasPrefix(volumeID, "pool:") {
		return fmt.Errorf("%w: invalid workspace attach", ErrInvalidConfig)
	}
	config, err := r.containerConfig(ctx, vmid)
	if err != nil {
		return err
	}
	if config["lock"] != "" {
		return fmt.Errorf("%w: %s", ErrGuestLocked, config["lock"])
	}
	if _, exists := config["mp0"]; exists {
		return errors.New("Session guest already has a mount point mp0")
	}
	held := false
	for key, value := range config {
		if strings.HasPrefix(key, "unused") && volumeIDFromMount(value) == volumeID {
			held = true
		}
	}
	if !held {
		return errors.New("workspace volume is not an unused volume of this guest")
	}
	path := "/nodes/" + url.PathEscape(r.node) + "/lxc/" + strconv.Itoa(vmid) + "/config"
	if err := r.request(ctx, http.MethodPut, path, url.Values{"mp0": {volumeID + ",mp=/workspace,backup=1"}, "digest": {config["digest"]}}, nil); err != nil {
		return err
	}
	attached, err := r.WorkspaceVolume(ctx, vmid)
	if err != nil || attached != volumeID {
		return fmt.Errorf("%w: attached workspace readback mismatch", ErrOutcomeUnknown)
	}
	references, err := r.WorkspaceReferences(ctx, vmid)
	if err != nil || len(references) != 1 {
		return fmt.Errorf("%w: attached workspace is still also listed as unused (%v)", ErrOutcomeUnknown, references)
	}
	return nil
}

func (r *ProxmoxRuntime) WorkspaceVolumeExists(ctx context.Context, volumeID string) (bool, error) {
	if !strings.HasPrefix(volumeID, "pool:") {
		return false, errors.New("workspace volume is outside the configured pool storage")
	}
	var envelope struct {
		Data []struct {
			VolID string `json:"volid"`
		} `json:"data"`
	}
	path := "/nodes/" + url.PathEscape(r.node) + "/storage/pool/content?content=rootdir"
	if err := r.request(ctx, http.MethodGet, path, nil, &envelope); err != nil {
		return false, err
	}
	for _, item := range envelope.Data {
		if item.VolID == volumeID {
			return true, nil
		}
	}
	return false, nil
}

func (r *ProxmoxRuntime) containerConfig(ctx context.Context, vmid int) (map[string]string, error) {
	if !validSessionVMID(vmid) {
		return nil, fmt.Errorf("VMID %d outside interactive Session range", vmid)
	}
	var envelope struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	path := "/nodes/" + url.PathEscape(r.node) + "/lxc/" + strconv.Itoa(vmid) + "/config"
	if err := r.request(ctx, http.MethodGet, path, nil, &envelope); err != nil {
		return nil, err
	}
	config := make(map[string]string, len(envelope.Data))
	for key, raw := range envelope.Data {
		var value string
		if err := json.Unmarshal(raw, &value); err == nil {
			config[key] = value
		}
	}
	return config, nil
}

func stringConfig(data map[string]json.RawMessage) map[string]string {
	config := make(map[string]string, len(data))
	for key, raw := range data {
		var value string
		if json.Unmarshal(raw, &value) == nil {
			config[key] = value
		}
	}
	return config
}

func volumeIDFromMount(mount string) string {
	for _, option := range strings.Split(mount, ",") {
		if strings.HasPrefix(option, "volume=") {
			return strings.TrimPrefix(option, "volume=")
		}
	}
	parts := strings.SplitN(mount, ",", 2)
	return parts[0]
}

func hasMountPoint(mount, expected string) bool {
	for _, option := range strings.Split(mount, ",") {
		if strings.TrimSpace(option) == "mp="+expected {
			return true
		}
	}
	return false
}

// sameProxmoxOptions compares two comma-separated key=value property strings
// independent of order. Malformed or duplicate options never match.
func sameProxmoxOptions(actual, expected string) bool {
	parse := func(value string) (map[string]string, bool) {
		options := make(map[string]string)
		for _, option := range strings.Split(value, ",") {
			name, setting, ok := strings.Cut(option, "=")
			if !ok || name == "" {
				return nil, false
			}
			if _, duplicate := options[name]; duplicate {
				return nil, false
			}
			options[name] = setting
		}
		return options, true
	}
	left, ok := parse(actual)
	if !ok {
		return false
	}
	right, ok := parse(expected)
	if !ok || len(left) != len(right) {
		return false
	}
	for name, setting := range right {
		if got, exists := left[name]; !exists || got != setting {
			return false
		}
	}
	return true
}

func withDHCP(network string) string {
	parts := strings.Split(network, ",")
	foundIP := false
	foundLinkDown := false
	for index, part := range parts {
		if strings.HasPrefix(part, "ip=") {
			parts[index] = "ip=dhcp"
			foundIP = true
		}
		if strings.HasPrefix(part, "link_down=") {
			parts[index] = "link_down=1"
			foundLinkDown = true
		}
	}
	if !foundIP {
		parts = append(parts, "ip=dhcp")
	}
	if !foundLinkDown {
		parts = append(parts, "link_down=1")
	}
	return strings.Join(parts, ",")
}

func (r *ProxmoxRuntime) Start(ctx context.Context, vmid int) error {
	return r.action(ctx, vmid, "/status/start")
}

// CheckReady remains fail-closed until the selected epoch's guest bootstrap,
// identity adapter, and Codex App Server readiness have been verified. A PVE
// running status or root console probe does not establish those capabilities.
// This method is read-only so reconciliation cannot replay bootstrap effects.
func (r *ProxmoxRuntime) CheckReady(ctx context.Context, _ store.SessionRuntimeBinding) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fmt.Errorf("%w: Session guest/Codex bootstrap is not configured", ErrRuntimeNotReady)
}

func (r *ProxmoxRuntime) Stop(ctx context.Context, vmid int) error {
	return r.action(ctx, vmid, "/status/stop")
}

func (r *ProxmoxRuntime) Delete(ctx context.Context, vmid int, discardWorkspace string) error {
	if !validSessionVMID(vmid) {
		return fmt.Errorf("VMID %d outside interactive Session range", vmid)
	}
	// PVE destroys every mp*/unused* volume with the guest (include_unused),
	// so a referenced workspace volume would be lost. Refuse before acting.
	config, err := r.containerConfig(ctx, vmid)
	if err != nil {
		return err
	}
	for key, volumeID := range undiscardedMountReferences(config, discardWorkspace) {
		return fmt.Errorf("%w: %s references %s", ErrWorkspaceStillReferenced, key, volumeID)
	}
	// PVE rejects a DELETE request body (501); options go in the query.
	options := url.Values{"destroy-unreferenced-disks": {"0"}, "purge": {"0"}}
	upid, err := r.requestTask(ctx, http.MethodDelete, "/nodes/"+url.PathEscape(r.node)+"/lxc/"+strconv.Itoa(vmid)+"?"+options.Encode(), nil)
	if err != nil {
		return err
	}
	return r.waitTask(ctx, upid)
}

func (r *ProxmoxRuntime) action(ctx context.Context, vmid int, suffix string) error {
	if !validSessionVMID(vmid) {
		return fmt.Errorf("VMID %d outside interactive Session range", vmid)
	}
	upid, err := r.postTask(ctx, "/nodes/"+url.PathEscape(r.node)+"/lxc/"+strconv.Itoa(vmid)+suffix, nil)
	if err != nil {
		return err
	}
	return r.waitTask(ctx, upid)
}

func (r *ProxmoxRuntime) Observe(ctx context.Context, vmid int) (RuntimeState, error) {
	if !validSessionVMID(vmid) {
		return RuntimeUnknown, fmt.Errorf("VMID %d outside interactive Session range", vmid)
	}
	path := "/nodes/" + url.PathEscape(r.node) + "/lxc/" + strconv.Itoa(vmid) + "/status/current"
	var envelope struct {
		Data struct {
			VMID   int    `json:"vmid"`
			Status string `json:"status"`
		} `json:"data"`
	}
	err := r.request(ctx, http.MethodGet, path, nil, &envelope)
	if err == nil {
		if envelope.Data.VMID != 0 && envelope.Data.VMID != vmid {
			return RuntimeUnknown, fmt.Errorf("Proxmox status VMID mismatch: got %d want %d", envelope.Data.VMID, vmid)
		}
		switch envelope.Data.Status {
		case "running":
			return RuntimeRunning, nil
		case "stopped":
			return RuntimeStopped, nil
		default:
			return RuntimeUnknown, fmt.Errorf("unknown Proxmox LXC state %q", envelope.Data.Status)
		}
	} else {
		var statusErr *proxmoxHTTPError
		// A pool-scoped token gets 403 for a destroyed guest (its VM.Audit came
		// from pool membership). Neither status implies absence by itself; the
		// global nextid check below must prove the VMID free.
		if !errors.As(err, &statusErr) || (statusErr.StatusCode != http.StatusNotFound && statusErr.StatusCode != http.StatusInternalServerError && statusErr.StatusCode != http.StatusForbidden) {
			return RuntimeUnknown, err
		}
	}
	available, availabilityErr := r.TargetAvailable(ctx, vmid)
	if availabilityErr != nil {
		return RuntimeUnknown, availabilityErr
	}
	if available {
		return RuntimeMissing, nil
	}
	return RuntimeUnknown, fmt.Errorf("Proxmox status request failed while VMID %d remains globally occupied", vmid)
}

func (r *ProxmoxRuntime) VerifyIdentity(ctx context.Context, binding store.SessionRuntimeBinding) error {
	if !validSessionVMID(binding.VMID) {
		return errors.New("refusing Session identity check outside reserved VMID range")
	}
	path := "/nodes/" + url.PathEscape(r.node) + "/lxc/" + strconv.Itoa(binding.VMID) + "/config"
	var envelope struct {
		Data struct {
			VMID         int    `json:"vmid"`
			Hostname     string `json:"hostname"`
			Description  string `json:"description"`
			Unprivileged int    `json:"unprivileged"`
			RootFS       string `json:"rootfs"`
		} `json:"data"`
	}
	if err := r.request(ctx, http.MethodGet, path, nil, &envelope); err != nil {
		return err
	}
	var owner sessionOwnership
	if envelope.Data.VMID != 0 && envelope.Data.VMID != binding.VMID {
		return errors.New("Proxmox guest VMID does not match the Session reservation")
	}
	if err := decodeOwnership(envelope.Data.Description, &owner); err != nil {
		return err
	}
	if envelope.Data.Unprivileged != 0 {
		return errors.New("Session runtime must use privileged LXC mode")
	}
	if !strings.HasPrefix(volumeIDFromMount(envelope.Data.RootFS), SessionSystemStorage+":") {
		return errors.New("Session runtime root disk must be on local SSD storage")
	}
	if envelope.Data.Hostname != sessionHostname(binding.SessionID, binding.EpochID, binding.Generation) || owner.Version != 1 || owner.SessionID != binding.SessionID || owner.EpochID != binding.EpochID || owner.Generation != binding.Generation {
		return errors.New("Proxmox guest ownership metadata does not match the Session binding")
	}
	return nil
}

// VerifyIsolated reads the guest config and requires the bootstrap isolation
// contract: no start at boot, shell console, and every NIC link_down DHCP.
func (r *ProxmoxRuntime) VerifyIsolated(ctx context.Context, vmid int) error {
	if !validSessionVMID(vmid) {
		return fmt.Errorf("VMID %d outside interactive Session range", vmid)
	}
	var envelope struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	path := "/nodes/" + url.PathEscape(r.node) + "/lxc/" + strconv.Itoa(vmid) + "/config"
	if err := r.request(ctx, http.MethodGet, path, nil, &envelope); err != nil {
		return err
	}
	if raw, exists := envelope.Data["onboot"]; exists {
		var onboot int
		if json.Unmarshal(raw, &onboot) != nil || onboot != 0 {
			return errors.New("Session guest starts at boot")
		}
	}
	config := stringConfig(envelope.Data)
	if config["cmode"] != "shell" {
		return errors.New("Session guest console is not the fenced shell mode")
	}
	networks := 0
	for key, value := range config {
		if !strings.HasPrefix(key, "net") {
			continue
		}
		networks++
		options := make(map[string]string)
		for _, option := range strings.Split(value, ",") {
			name, setting, _ := strings.Cut(option, "=")
			options[name] = setting
		}
		if options["link_down"] != "1" || options["ip"] != "dhcp" {
			return fmt.Errorf("Session guest %s is not a link_down DHCP interface", key)
		}
	}
	if networks == 0 {
		return errors.New("Session guest has no network interface")
	}
	return nil
}

func (r *ProxmoxRuntime) postTask(ctx context.Context, path string, form url.Values) (string, error) {
	return r.requestTask(ctx, http.MethodPost, path, form)
}

func (r *ProxmoxRuntime) requestTask(ctx context.Context, method, path string, form url.Values) (string, error) {
	var envelope struct {
		Data string `json:"data"`
	}
	if err := r.request(ctx, method, path, form, &envelope); err != nil {
		return "", err
	}
	if envelope.Data == "" {
		return "", fmt.Errorf("%w: Proxmox task response omitted UPID", ErrOutcomeUnknown)
	}
	return envelope.Data, nil
}

func (r *ProxmoxRuntime) waitTask(ctx context.Context, upid string) error {
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		var envelope struct {
			Data struct {
				Status     string `json:"status"`
				ExitStatus string `json:"exitstatus"`
			} `json:"data"`
		}
		path := "/nodes/" + url.PathEscape(r.node) + "/tasks/" + url.PathEscape(upid) + "/status"
		if err := r.request(waitCtx, http.MethodGet, path, nil, &envelope); err == nil && envelope.Data.Status == "stopped" {
			if envelope.Data.ExitStatus != "" && envelope.Data.ExitStatus != "OK" {
				return fmt.Errorf("Proxmox task %s failed with %s", upid, envelope.Data.ExitStatus)
			}
			return nil
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("%w: waiting for Proxmox task completion: %v", ErrOutcomeUnknown, waitCtx.Err())
		case <-ticker.C:
		}
	}
}

func (r *ProxmoxRuntime) request(ctx context.Context, method, path string, form url.Values, output any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	request, err := http.NewRequestWithContext(ctx, method, r.baseURL+"/api2/json"+path, body)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", r.token)
	if form != nil {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	client := r.client
	if method != http.MethodGet {
		// A caller-supplied RoundTripper may retry invisibly. Only the standard
		// transport has a policy we can constrain before sending a mutation.
		transport, err := consoleHTTPTransport(client)
		if err != nil {
			return err
		}
		mutationTransport := transport.Clone()
		// Fresh HTTP/1 connections avoid the standard transport's retry paths
		// for reused connections and HTTP/2 streams. Preserve proxy, dialing,
		// timeout and TLS verification configuration from the supplied client.
		mutationTransport.DisableKeepAlives = true
		mutationTransport.ForceAttemptHTTP2 = false
		mutationHTTP1Only(mutationTransport)
		mutationTransport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
		if mutationTransport.TLSClientConfig != nil {
			mutationTransport.TLSClientConfig = mutationTransport.TLSClientConfig.Clone()
			mutationTransport.TLSClientConfig.NextProtos = []string{"http/1.1"}
		}
		mutationClient := *client
		mutationClient.Transport = mutationTransport
		mutationClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &mutationClient
		request.GetBody = nil
	}
	response, err := client.Do(request)
	if err != nil {
		if method != http.MethodGet {
			return fmt.Errorf("%w: Proxmox %s %s: %v", ErrOutcomeUnknown, method, path, err)
		}
		return fmt.Errorf("Proxmox %s %s: %w", method, path, err)
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		message, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		if method != http.MethodGet && (response.StatusCode >= http.StatusInternalServerError || response.StatusCode < http.StatusBadRequest) {
			return fmt.Errorf("%w: Proxmox %s %s returned %s: %s", ErrOutcomeUnknown, method, path, response.Status, strings.TrimSpace(string(message)))
		}
		return &proxmoxHTTPError{StatusCode: response.StatusCode, Status: response.Status, Body: strings.TrimSpace(string(message))}
	}
	if output == nil || response.StatusCode == http.StatusNoContent {
		return nil
	}
	// Read one bounded, complete JSON document. Decoding only its first value
	// would incorrectly accept trailing garbage or an oversized response.
	payload, decodeErr := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if decodeErr == nil {
		if len(payload) > 1<<20 {
			decodeErr = errors.New("Proxmox response exceeds the JSON size limit")
		} else {
			decodeErr = json.Unmarshal(payload, output)
		}
	}
	if decodeErr != nil {
		if method != http.MethodGet {
			return fmt.Errorf("%w: decode Proxmox %s %s response: %v", ErrOutcomeUnknown, method, path, decodeErr)
		}
		return fmt.Errorf("decode Proxmox %s %s response: %w", method, path, decodeErr)
	}
	return nil
}

func validSessionVMID(vmid int) bool {
	return vmid >= store.SessionVMIDMin && vmid <= store.SessionVMIDMax
}

func encodeOwnership(owner sessionOwnership) (string, error) {
	data, err := json.Marshal(owner)
	if err != nil {
		return "", fmt.Errorf("encode Session ownership metadata: %w", err)
	}
	return "codex-session:v1:" + base64.RawURLEncoding.EncodeToString(data), nil
}

func decodeOwnership(description string, owner *sessionOwnership) error {
	const prefix = "codex-session:v1:"
	// PVE appends one terminal line ending. Base64 decoding otherwise ignores
	// arbitrary CR/LF, which would silently accept malformed ownership text.
	if strings.HasSuffix(description, "\r\n") {
		description = strings.TrimSuffix(description, "\r\n")
	} else {
		description = strings.TrimSuffix(description, "\n")
	}
	if strings.ContainsAny(description, "\r\n") {
		return errors.New("Proxmox Session ownership metadata contains an unexpected line ending")
	}
	if !strings.HasPrefix(description, prefix) {
		return errors.New("Proxmox guest has no recognized Session ownership metadata")
	}
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(description, prefix))
	if err != nil {
		return fmt.Errorf("decode Session ownership metadata: %w", err)
	}
	if err := json.Unmarshal(data, owner); err != nil {
		return fmt.Errorf("parse Session ownership metadata: %w", err)
	}
	return nil
}
