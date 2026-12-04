package capacity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/jsonstrict"
)

var (
	ErrJoinDelegated = errors.New("k3s join is delegated to the executor")
	ErrRejected      = errors.New("proxmox operation rejected")
)

const (
	// WorkerVMIDMin and WorkerVMIDMax bound every guest this runtime may touch,
	// whatever range it was constructed with.
	WorkerVMIDMin   = 3000
	WorkerVMIDMax   = 3899
	TemplateVMIDMin = 3900
	TemplateVMIDMax = 3902
)

type ProxmoxConfig struct {
	BaseURL string
	Node    string
	Token   string
	Pool    string
	Range   VMIDRange
	Client  *http.Client
}

type ProxmoxRuntime struct {
	baseURL   string
	node      string
	token     string
	pool      string
	range_    VMIDRange
	client    *http.Client
	cloneGate chan struct{}
}

// ValidateConfig checks the configuration required by the Proxmox runtime.
// Callers should validate configuration before constructing a runtime.
func (config ProxmoxConfig) ValidateConfig() error {
	baseURL := strings.TrimSpace(config.BaseURL)
	parsedURL, err := url.Parse(baseURL)
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" {
		return errors.New("proxmox BaseURL must be an http/https URL with a host")
	}
	if strings.TrimSpace(config.Node) == "" {
		return errors.New("proxmox node must not be empty")
	}
	if strings.TrimSpace(config.Token) == "" {
		return errors.New("proxmox token must not be empty")
	}
	// The store allocates the whole worker range, so the runtime range must be
	// exactly it: a narrower range strands allocations, a wider one lets the
	// runtime's own guard admit non-worker VMIDs.
	if config.Range.Min != WorkerVMIDMin || config.Range.Max != WorkerVMIDMax {
		return errors.New("proxmox dynamic VMID range must be exactly the worker range 3000-3899")
	}
	return nil
}

func NewProxmoxRuntime(config ProxmoxConfig) *ProxmoxRuntime {
	client := config.Client
	if client == nil {
		client = http.DefaultClient
	}
	ownedClient := *client
	ownedClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &ProxmoxRuntime{
		baseURL:   strings.TrimRight(config.BaseURL, "/"),
		node:      config.Node,
		token:     config.Token,
		pool:      defaultPool(config.Pool),
		range_:    config.Range,
		client:    &ownedClient,
		cloneGate: make(chan struct{}, 1),
	}
}

func defaultPool(pool string) string {
	if strings.TrimSpace(pool) == "" {
		return "codex-workers"
	}
	return strings.TrimSpace(pool)
}

func (r *ProxmoxRuntime) validate(vmid int) error {
	if vmid < WorkerVMIDMin || vmid > WorkerVMIDMax || !r.range_.Contains(vmid) {
		return fmt.Errorf("%w: %d not in %d-%d", ErrVMIDOutsideRange, vmid, r.range_.Min, r.range_.Max)
	}
	return nil
}

func (r *ProxmoxRuntime) endpoint(path string) string {
	return r.baseURL + "/api2/json" + path
}

func (r *ProxmoxRuntime) request(ctx context.Context, method, path string, form url.Values) (*http.Response, error) {
	var body *strings.Reader
	if form == nil {
		body = strings.NewReader("")
	} else {
		body = strings.NewReader(form.Encode())
	}
	request, err := http.NewRequestWithContext(ctx, method, r.endpoint(path), body)
	if err != nil {
		return nil, errors.New("Proxmox request could not be constructed")
	}
	if r.token != "" {
		request.Header.Set("Authorization", r.token)
	}
	if form != nil {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	response, err := r.client.Do(request)
	if err != nil {
		// url.Error can contain the configured URL, a malformed redirect
		// Location, or arbitrary transport diagnostics. Retain only safe
		// cause classification, never the original error or its unwrap chain.
		failure := &proxmoxTransportError{}
		if errors.Is(err, context.Canceled) {
			failure.cause = context.Canceled
		} else if errors.Is(err, context.DeadlineExceeded) {
			failure.cause = context.DeadlineExceeded
		}
		return nil, failure
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		defer response.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return nil, &proxmoxHTTPError{code: response.StatusCode, body: strings.TrimSpace(string(body))}
	}
	return response, nil
}

func (r *ProxmoxRuntime) Create(ctx context.Context, request CreateRequest) (Node, error) {
	if err := r.validate(request.VMID); err != nil {
		return Node{}, err
	}
	if request.TemplateVMID < TemplateVMIDMin || request.TemplateVMID > TemplateVMIDMax {
		err := fmt.Errorf("%w: %d not in %d-%d", ErrVMIDOutsideRange, request.TemplateVMID, TemplateVMIDMin, TemplateVMIDMax)
		return Node{}, fmt.Errorf("template vmid: %w", err)
	}
	form := url.Values{
		"newid": {strconv.Itoa(request.VMID)},
		"full":  {"1"},
	}
	if request.Hostname != "" {
		form.Set("hostname", request.Hostname)
	}
	if len(request.Metadata) > 0 {
		metadata, err := EncodeMetadata(request.Metadata)
		if err != nil {
			return Node{}, err
		}
		form.Set("description", metadata)
	}
	if request.Storage != "" {
		form.Set("storage", request.Storage)
	}
	if r.pool != "" {
		form.Set("pool", r.pool)
	}
	select {
	case r.cloneGate <- struct{}{}:
		defer func() { <-r.cloneGate }()
	case <-ctx.Done():
		return Node{}, fmt.Errorf("%w: waiting for template clone: %v", ErrRejected, ctx.Err())
	}
	path := "/nodes/" + url.PathEscape(r.node) + "/lxc/" + strconv.Itoa(request.TemplateVMID) + "/clone"
	response, err := r.request(ctx, http.MethodPost, path, form)
	if err != nil {
		if isVMIDOccupiedError(err, request.VMID) {
			return Node{VMID: request.VMID, Generation: request.Generation, TaskID: request.TaskID, State: NodeStopped}, fmt.Errorf("%w: %v", ErrVMIDOccupied, err)
		}
		if errors.Is(err, ErrRejected) {
			return Node{VMID: request.VMID, Generation: request.Generation, TaskID: request.TaskID, State: NodeStopped}, err
		}
		return Node{VMID: request.VMID, Generation: request.Generation, TaskID: request.TaskID, State: NodeUnknown}, fmt.Errorf("%w: %v", ErrUnknown, err)
	}
	upid, receiptErr := r.readTaskReceipt(response.Body)
	_ = response.Body.Close()
	if receiptErr != nil {
		return Node{VMID: request.VMID, Generation: request.Generation, TaskID: request.TaskID, State: NodeUnknown}, fmt.Errorf("%w: clone task receipt: %v", ErrUnknown, receiptErr)
	}
	// A clone task is a vzclone task whose guest is the source template. Any
	// other task of this node (a destroy of the target, a clone of another
	// template) is not the evidence of this clone.
	if _, err := r.checkTaskIdentity(upid, request.TemplateVMID, []string{"vzclone"}); err != nil {
		return Node{VMID: request.VMID, Generation: request.Generation, TaskID: request.TaskID, State: NodeUnknown}, fmt.Errorf("%w: clone task receipt: %v", ErrUnknown, err)
	}
	if err := r.waitForTask(ctx, upid); err != nil {
		return Node{VMID: request.VMID, Generation: request.Generation, TaskID: request.TaskID, State: NodeUnknown}, err
	}
	return Node{VMID: request.VMID, Generation: request.Generation, TaskID: request.TaskID, State: NodeCreating}, nil
}

// maxTaskReplyBytes bounds a task receipt or task status: they are a few
// hundred bytes, and an oversized body proves nothing.
const maxTaskReplyBytes = 64 << 10

// maxInventoryBytes bounds the cluster guest inventory, which is evidence of
// a different size than a task reply: one row per guest of the whole cluster.
// The worker range alone holds 900 guests and an inventory row is a few
// hundred bytes (under 1 KiB), so 2 MiB holds at least 2048 full rows, more
// than twice the worker range plus the other guests, while an unbounded or
// runaway body still proves nothing.
const maxInventoryBytes = 2 << 20

// taskIdentity is what a Proxmox UPID names: the node that runs the task, the
// process that runs it (pid, process start and task start time, hexadecimal in
// the UPID), the kind of task, the guest it concerns and the principal that
// submitted it.
type taskIdentity struct {
	Node, Type, ID, User   string
	PID, PStart, StartTime uint64
}

// parseUPIDNumber parses one hexadecimal process field of a UPID, with the
// same bounds as the Proxmox operations client's receipt check.
func parseUPIDNumber(field string) (uint64, bool) {
	if len(field) == 0 || len(field) > 16 {
		return 0, false
	}
	for _, c := range field {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return 0, false
		}
	}
	value, err := strconv.ParseUint(field, 16, 64)
	return value, err == nil
}

// checkTaskIdentity parses upid and requires it to name this runtime's node,
// the guest vmid (when vmid is not 0) and one of the allowed task types (when
// any are given). A receipt for another node, guest or operation is not the
// evidence of the submitted one.
func (r *ProxmoxRuntime) checkTaskIdentity(upid string, vmid int, types []string) (taskIdentity, error) {
	parts := strings.Split(upid, ":")
	if len(parts) != 9 || parts[0] != "UPID" || parts[8] != "" {
		return taskIdentity{}, errors.New("receipt is not a task identity")
	}
	identity := taskIdentity{Node: parts[1], Type: parts[5], ID: parts[6], User: parts[7]}
	var ok [3]bool
	identity.PID, ok[0] = parseUPIDNumber(parts[2])
	identity.PStart, ok[1] = parseUPIDNumber(parts[3])
	identity.StartTime, ok[2] = parseUPIDNumber(parts[4])
	if !ok[0] || !ok[1] || !ok[2] || identity.Type == "" || identity.User == "" {
		return taskIdentity{}, errors.New("receipt is not a task identity")
	}
	if identity.Node != r.node {
		return taskIdentity{}, errors.New("task runs on another node")
	}
	if vmid != 0 && identity.ID != strconv.Itoa(vmid) {
		return taskIdentity{}, errors.New("task concerns another guest")
	}
	if len(types) != 0 {
		allowed := false
		for _, taskType := range types {
			if identity.Type == taskType {
				allowed = true
			}
		}
		if !allowed {
			return taskIdentity{}, errors.New("task does not name the submitted operation")
		}
	}
	return identity, nil
}

// readTaskReceipt reads a mutation's reply and returns the task identity it
// carries. The reply must be one bounded, well-formed JSON object whose data
// is a string: anything else is not a receipt.
func (r *ProxmoxRuntime) readTaskReceipt(body io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxTaskReplyBytes+1))
	if err != nil {
		return "", errors.New("receipt is unreadable")
	}
	if len(data) > maxTaskReplyBytes {
		return "", errors.New("receipt is oversized")
	}
	if err := jsonstrict.Check(data); err != nil {
		return "", errors.New("receipt is malformed")
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return "", errors.New("receipt is malformed")
	}
	var upid string
	if err := json.Unmarshal(envelope.Data, &upid); err != nil || upid == "" {
		return "", errors.New("receipt carries no task identity")
	}
	return upid, nil
}

// waitForTask observes the task named by upid until it stops. Completion needs
// explicit evidence: status "stopped" with exitstatus exactly "OK". A stopped
// task without an exit status, a failed one, or a status that names another
// task is an unknown outcome.
func (r *ProxmoxRuntime) waitForTask(ctx context.Context, upid string) error {
	identity, err := r.checkTaskIdentity(upid, 0, nil)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnknown, err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		path := "/nodes/" + url.PathEscape(r.node) + "/tasks/" + url.PathEscape(upid) + "/status"
		response, err := r.request(waitCtx, http.MethodGet, path, nil)
		if err == nil {
			data, readErr := io.ReadAll(io.LimitReader(response.Body, maxTaskReplyBytes+1))
			_ = response.Body.Close()
			if readErr != nil || len(data) > maxTaskReplyBytes {
				return fmt.Errorf("%w: task status is unreadable", ErrUnknown)
			}
			if err := jsonstrict.Check(data); err != nil {
				return fmt.Errorf("%w: task status is malformed", ErrUnknown)
			}
			var envelope struct {
				Data struct {
					Status     string          `json:"status"`
					ExitStatus json.RawMessage `json:"exitstatus"`
					UPID       *string         `json:"upid"`
					Node       *string         `json:"node"`
					Type       *string         `json:"type"`
					ID         json.RawMessage `json:"id"`
					PID        json.RawMessage `json:"pid"`
					PStart     json.RawMessage `json:"pstart"`
					StartTime  json.RawMessage `json:"starttime"`
					User       json.RawMessage `json:"user"`
					TokenID    json.RawMessage `json:"tokenid"`
				} `json:"data"`
			}
			if err := json.Unmarshal(data, &envelope); err != nil {
				return fmt.Errorf("%w: task status is malformed", ErrUnknown)
			}
			status := envelope.Data
			if (status.UPID != nil && *status.UPID != upid) || (status.Node != nil && *status.Node != identity.Node) || (status.Type != nil && *status.Type != identity.Type) {
				return fmt.Errorf("%w: task status identity mismatch", ErrUnknown)
			}
			if len(status.ID) != 0 && string(status.ID) != "null" {
				var id string
				if json.Unmarshal(status.ID, &id) != nil || id != identity.ID {
					return fmt.Errorf("%w: task status identity mismatch", ErrUnknown)
				}
			}
			if !numberMatches(status.PID, identity.PID) || !numberMatches(status.PStart, identity.PStart) || !numberMatches(status.StartTime, identity.StartTime) {
				return fmt.Errorf("%w: task status names another process", ErrUnknown)
			}
			if !principalMatches(status.User, status.TokenID, identity.User) {
				return fmt.Errorf("%w: task status names another principal", ErrUnknown)
			}
			if status.Status == "stopped" {
				var exit string
				if json.Unmarshal(status.ExitStatus, &exit) != nil || exit == "" {
					return fmt.Errorf("%w: task stopped without an exit status", ErrUnknown)
				}
				if exit != "OK" {
					return fmt.Errorf("%w: task failed", ErrUnknown)
				}
				return nil
			}
		} else if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("%w: observe task: %v", ErrUnknown, err)
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("%w: wait for task: %v", ErrUnknown, waitCtx.Err())
		case <-ticker.C:
		}
	}
}

// absentField reports whether an optional status field is omitted or null.
func absentField(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}

// numberMatches compares an optional numeric task status field with the
// value the receipt encodes. An omitted field proves nothing either way; a
// present one must be a non-negative integer equal to the receipt's.
func numberMatches(raw json.RawMessage, want uint64) bool {
	if absentField(raw) {
		return true
	}
	var got uint64
	return json.Unmarshal(raw, &got) == nil && got == want
}

// principalMatches compares the optional task status principal with the
// receipt's. The status API may split an API token principal into user and
// tokenid; they are joined as user!tokenid before the comparison, as the
// Session runtime's task observation does. A tokenid without a user, or a
// field that is not text, is not evidence of the receipt's principal.
func principalMatches(userRaw, tokenRaw json.RawMessage, want string) bool {
	if absentField(userRaw) {
		return absentField(tokenRaw)
	}
	var user, token string
	if json.Unmarshal(userRaw, &user) != nil {
		return false
	}
	if !absentField(tokenRaw) && json.Unmarshal(tokenRaw, &token) != nil {
		return false
	}
	if token != "" {
		user += "!" + token
	}
	return user == want
}

// readObservation decodes bounded, unambiguous read evidence. These reads
// authorize readiness or subsequent destructive steps, so the same duplicate
// field and trailing-value rules as mutation receipts apply. limit is the
// largest body that is still evidence.
func readObservation(body io.Reader, output any, limit int) error {
	data, err := io.ReadAll(io.LimitReader(body, int64(limit)+1))
	if err != nil || len(data) > limit {
		return fmt.Errorf("%w: unreadable Proxmox observation", ErrUnknown)
	}
	if err := jsonstrict.Check(data); err != nil {
		return fmt.Errorf("%w: malformed Proxmox observation", ErrUnknown)
	}
	if err := json.Unmarshal(data, output); err != nil {
		return fmt.Errorf("%w: malformed Proxmox observation", ErrUnknown)
	}
	return nil
}

func (r *ProxmoxRuntime) Observe(ctx context.Context, vmid int) (Node, error) {
	if err := r.validate(vmid); err != nil {
		return Node{}, err
	}
	path := "/nodes/" + url.PathEscape(r.node) + "/lxc/" + strconv.Itoa(vmid) + "/status/current"
	response, err := r.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return Node{}, ErrNotFound
		}
		return Node{}, ErrUnknown
	}
	defer response.Body.Close()
	var envelope struct {
		Data *struct {
			VMID   int    `json:"vmid"`
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := readObservation(response.Body, &envelope, maxTaskReplyBytes); err != nil {
		return Node{}, fmt.Errorf("decode Proxmox status: %w", err)
	}
	if envelope.Data == nil {
		return Node{}, fmt.Errorf("%w: missing guest status", ErrUnknown)
	}
	state := NodeUnknown
	switch envelope.Data.Status {
	case "running":
		state = NodeRunning
	case "stopped":
		state = NodeStopped
	}
	return Node{VMID: envelope.Data.VMID, KubeNode: envelope.Data.Name, State: state}, nil
}

// TargetAvailable uses the cluster inventory endpoint because Proxmox may
// report a missing per-guest status path as HTTP 500 with plain text.
func (r *ProxmoxRuntime) TargetAvailable(ctx context.Context, vmid int) (bool, error) {
	if err := r.validate(vmid); err != nil {
		return false, err
	}
	response, err := r.request(ctx, http.MethodGet, "/cluster/resources?type=vm", nil)
	if err != nil {
		return false, fmt.Errorf("observe Proxmox VM inventory: %w", err)
	}
	defer response.Body.Close()
	var envelope struct {
		Data []struct {
			VMID int
		}
	}
	if err := readObservation(response.Body, &envelope, maxInventoryBytes); err != nil {
		return false, fmt.Errorf("decode Proxmox VM inventory: %w", err)
	}
	if envelope.Data == nil {
		return false, fmt.Errorf("%w: missing inventory", ErrUnknown)
	}
	for _, resource := range envelope.Data {
		if resource.VMID <= 0 {
			return false, fmt.Errorf("%w: inventory contains an incomplete guest identity", ErrUnknown)
		}
		if resource.VMID == vmid {
			return false, nil
		}
	}
	return true, nil
}

// proxmoxHTTPError is created only from an actual response to this request.
// Neither transport error text nor a server/redirect body proves refusal.
type proxmoxHTTPError struct {
	code int
	// Bounded response text is private evidence for the narrow occupied-VMID
	// classification below. It must never enter returned or durable messages.
	body string
}

func (e *proxmoxHTTPError) Error() string { return fmt.Sprintf("Proxmox HTTP %d", e.code) }

// Format also protects Go-syntax formatting, which otherwise prints private
// fields instead of calling Error. Never format the error itself recursively.
func (e *proxmoxHTTPError) Format(state fmt.State, verb rune) {
	message := e.Error()
	if verb == 'q' {
		message = strconv.Quote(message)
	}
	_, _ = io.WriteString(state, message)
}

func (e *proxmoxHTTPError) Unwrap() error {
	if e.code == http.StatusNotFound {
		return ErrNotFound
	}
	if e.code >= http.StatusBadRequest && e.code < http.StatusInternalServerError {
		return ErrRejected
	}
	return nil
}

// proxmoxTransportError retains only locally classified context sentinels.
// In particular, Unwrap must not expose the original transport/url.Error.
type proxmoxTransportError struct{ cause error }

func (e *proxmoxTransportError) Error() string {
	if e.cause == context.Canceled {
		return "Proxmox request canceled"
	}
	if e.cause == context.DeadlineExceeded {
		return "Proxmox request deadline exceeded"
	}
	return "Proxmox request failed"
}
func (e *proxmoxTransportError) Unwrap() error { return e.cause }

func isVMIDOccupiedError(err error, vmid int) bool {
	var reply *proxmoxHTTPError
	if !errors.As(err, &reply) || !errors.Is(err, ErrRejected) {
		return false
	}
	message := strings.ToLower(reply.body)
	return strings.Contains(message, fmt.Sprintf("ct %d already exists", vmid)) ||
		strings.Contains(message, fmt.Sprintf("vmid %d already exists", vmid))
}

// VerifyIdentity performs a read-only exact identity check before any release
// mutation. It verifies the dynamic VMID, deterministic hostname, and all
// ownership metadata stored in the LXC description.
func (r *ProxmoxRuntime) VerifyIdentity(ctx context.Context, node Node) error {
	if err := r.validate(node.VMID); err != nil {
		return err
	}
	if node.Generation == "" || node.TaskID == "" {
		return ErrIdentityInvalid
	}
	expectedHostname, err := DynamicHostname(node.VMID, node.Generation)
	if err != nil {
		return err
	}
	path := "/nodes/" + url.PathEscape(r.node) + "/lxc/" + strconv.Itoa(node.VMID) + "/config"
	response, err := r.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		return ErrUnknown
	}
	defer response.Body.Close()
	var envelope struct {
		Data struct {
			VMID        int    `json:"vmid"`
			Hostname    string `json:"hostname"`
			Description string `json:"description"`
		} `json:"data"`
	}
	if err := readObservation(response.Body, &envelope, maxTaskReplyBytes); err != nil {
		return fmt.Errorf("decode Proxmox identity: %w", err)
	}
	if (envelope.Data.VMID != 0 && envelope.Data.VMID != node.VMID) || envelope.Data.Hostname != expectedHostname {
		return fmt.Errorf("%w: identity fields mismatch", ErrIdentityInvalid)
	}
	metadata, err := DecodeMetadata(envelope.Data.Description)
	if err != nil {
		return fmt.Errorf("%w: metadata decode failed", ErrIdentityInvalid)
	}
	if err := ValidateWorkerMetadata(metadata, node.Generation, node.TaskID); err != nil {
		return fmt.Errorf("%w: metadata validation failed", ErrIdentityInvalid)
	}
	return nil
}

// action submits one guest mutation and completes it only on evidence: the
// reply must carry the asynchronous task's identity (UPID) naming this node,
// this guest and the submitted operation, and that task must be observed to
// have exited OK. A missing, malformed, foreign or unproven receipt is an
// unknown outcome, never a success.
func (r *ProxmoxRuntime) action(ctx context.Context, method string, vmid int, suffix string, types []string) error {
	if err := r.validate(vmid); err != nil {
		return err
	}
	path := "/nodes/" + url.PathEscape(r.node) + "/lxc/" + strconv.Itoa(vmid) + suffix
	response, err := r.request(ctx, method, path, nil)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnknown, err)
	}
	defer response.Body.Close()
	upid, err := r.readTaskReceipt(response.Body)
	if err != nil {
		return fmt.Errorf("%w: mutation task receipt: %v", ErrUnknown, err)
	}
	if _, err := r.checkTaskIdentity(upid, vmid, types); err != nil {
		return fmt.Errorf("%w: mutation task receipt: %v", ErrUnknown, err)
	}
	return r.waitForTask(ctx, upid)
}

func (r *ProxmoxRuntime) Start(ctx context.Context, vmid int) error {
	return r.action(ctx, http.MethodPost, vmid, "/status/start", []string{"vzstart"})
}

func (r *ProxmoxRuntime) Join(context.Context, int) error {
	return ErrJoinDelegated
}

func (r *ProxmoxRuntime) Stop(ctx context.Context, vmid int) error {
	if err := r.validate(vmid); err != nil {
		return err
	}
	observed, err := r.Observe(ctx, vmid)
	if err != nil {
		return err
	}
	if observed.State == NodeStopped {
		return nil
	}
	// POST status/stop starts a vzstop task. A shutdown task of the same
	// guest is another operation and does not prove this one.
	return r.action(ctx, http.MethodPost, vmid, "/status/stop", []string{"vzstop"})
}

func (r *ProxmoxRuntime) Destroy(ctx context.Context, vmid int) error {
	return r.action(ctx, http.MethodDelete, vmid, "", []string{"vzdestroy"})
}
