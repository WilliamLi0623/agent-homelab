package opsmcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// ProxmoxHTTPConfig configures the Proxmox HTTP boundary. The token arrives
// from deployment configuration (env var name in Config.TokenEnvVar), never
// from source.
type ProxmoxHTTPConfig struct {
	RootCAs     *x509.CertPool
	BaseURL     string
	Node        string
	Pool        string
	Token       string
	Client      *http.Client
	WorkerHosts map[int]WorkerHost
	// Deployment-owned bounds, never tool arguments. Zero selects 2 minutes
	// and 1 second respectively. Invalid values fail closed before issuance.
	// Timeout must be <= 10 minutes; interval must be 10ms..5s and <= timeout.
	TaskWaitTimeout  time.Duration
	TaskPollInterval time.Duration
}

// ProxmoxHTTP is the production Proxmox boundary. Tests use fakes; this type
// exists so the redirect-refusal and reply-framing policy is shared and
// reviewed in one place.
type ProxmoxHTTP struct {
	trust            *trustBundle
	baseURL          string
	node             string
	pool             string
	token            string
	client           *http.Client
	workerHosts      map[int]WorkerHost
	taskWaitTimeout  time.Duration
	taskPollInterval time.Duration
	taskClock        taskWaitClock
}

// NewProxmoxHTTPFromConfig retains the loader's input pins for the production
// credential boundary. TLS and worker bindings are already in-memory snapshots.
func NewProxmoxHTTPFromConfig(c Config) *ProxmoxHTTP {
	p := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: c.PVEBaseURL, Node: c.PVENode, Pool: c.Pool, Token: c.Token, WorkerHosts: c.WorkerHosts, RootCAs: c.PVERootCAs})
	p.trust = c.trust
	if p.trust == nil {
		p.trust = &trustBundle{} // A caller bypassing LoadConfig still fails closed.
	}
	return p
}

// NewProxmoxHTTP builds an HTTPS-only boundary with redirect refusal on the client.
// Each request validates its URL before attaching credentials, even when the
// caller bypasses LoadConfig. Plaintext loopback endpoints are also refused.
func NewProxmoxHTTP(config ProxmoxHTTPConfig) *ProxmoxHTTP {
	client := config.Client
	if client == nil {
		roots := x509.NewCertPool() // An absent pin trusts nothing, never system roots.
		if config.RootCAs != nil {
			roots = config.RootCAs.Clone()
		}
		client = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
			Proxy:               nil, // Ignore HTTP(S)_PROXY, ALL_PROXY and NO_PROXY.
			DialContext:         (&net.Dialer{Timeout: 30 * time.Second}).DialContext,
			TLSClientConfig:     &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout: 10 * time.Second,
		}}
	}
	// Never follow redirects: a redirect on a mutating call keeps the outcome
	// UNKNOWN (H4) instead of resubmitting credentials or bodies elsewhere.
	refusing := *client
	refusing.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	hosts := make(map[int]WorkerHost, len(config.WorkerHosts))
	for id, host := range config.WorkerHosts {
		hosts[id] = host
	}
	if config.TaskWaitTimeout == 0 {
		config.TaskWaitTimeout = 2 * time.Minute
	}
	if config.TaskPollInterval == 0 {
		config.TaskPollInterval = time.Second
	}
	return &ProxmoxHTTP{
		baseURL:          strings.TrimRight(config.BaseURL, "/"),
		node:             config.Node,
		pool:             config.Pool,
		token:            config.Token,
		client:           &refusing,
		workerHosts:      hosts,
		taskWaitTimeout:  config.TaskWaitTimeout,
		taskPollInterval: config.TaskPollInterval,
		taskClock:        realTaskWaitClock{},
	}
}

func (p *ProxmoxHTTP) endpoint(path string) string { return p.baseURL + "/api2/json" + path }

func (p *ProxmoxHTTP) do(ctx context.Context, method, path string, form url.Values) (*http.Response, error) {
	var body *strings.Reader
	if form == nil {
		body = strings.NewReader("")
	} else {
		body = strings.NewReader(form.Encode())
	}
	request, err := http.NewRequestWithContext(ctx, method, p.endpoint(path), body)
	if err != nil {
		return nil, ErrInvalidArguments
	}
	// Enforce the preflight HTTPS policy at the credential boundary as well as
	// in LoadConfig. Do not resolve names or permit plaintext loopback aliases.
	if request.URL.Scheme != "https" || request.URL.Hostname() == "" || request.URL.User != nil {
		return nil, ErrInvalidArguments
	}
	if p.token != "" {
		request.Header.Set("Authorization", p.token)
	}
	if key, ok := ctx.Value(operationKeyContext{}).(string); ok {
		request.Header.Set("Idempotency-Key", key)
	}
	if form != nil {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if method != http.MethodGet && method != http.MethodHead {
		// Keep even an empty body non-nil and non-replayable: NewRequest's
		// http.NoBody optimization otherwise permits bodyless mutations with
		// Idempotency-Key to replay on a reused connection after disconnect.
		encoded := ""
		if form != nil {
			encoded = form.Encode()
		}
		request.Body = io.NopCloser(strings.NewReader(encoded))
		request.GetBody = nil
		request.Close = true
		if record, ok := ctx.Value(wireJournalContext{}).(func(string, string) error); ok {
			if record(method, path) != nil {
				return nil, ErrOutcomeUncertain
			}
		}
	}
	if p.trust != nil {
		if err := p.trust.validate(); err != nil {
			return nil, err
		}
	}
	response, err := p.client.Do(request)
	if err != nil {
		return nil, ErrOutcomeUncertain
	}
	// Refused redirects stay UNKNOWN on mutating calls (H4). Reads surface a
	// plain error so callers do not mistake a redirect for data.
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		_ = response.Body.Close()
		if method != http.MethodGet {
			return nil, fmt.Errorf("%w: proxmox %s %s redirect %s", ErrOutcomeUncertain, method, path, response.Status)
		}
		return nil, fmt.Errorf("proxmox %s %s redirect %s", method, path, response.Status)
	}
	return response, nil
}

// MutateForTest exposes the redirect-refusal policy to tests.
func (p *ProxmoxHTTP) MutateForTest(ctx context.Context, method, path string, form url.Values) error {
	response, err := p.do(ctx, method, path, form)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		_, _ = io.ReadAll(io.LimitReader(response.Body, 4096))
		if method != http.MethodGet {
			return fmt.Errorf("%w: proxmox %s %s returned %s", ErrOutcomeUncertain, method, path, response.Status)
		}
		return fmt.Errorf("proxmox %s %s returned %s", method, path, response.Status)
	}
	// Bounded, single-document JSON framing: trailing garbage or oversized
	// replies are unproven and never settle an operation.
	payload, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil {
		return fmt.Errorf("%w: read proxmox %s %s: %v", ErrOutcomeUncertain, method, path, err)
	}
	if len(payload) > 1<<20 {
		return fmt.Errorf("%w: proxmox %s %s response exceeds the size limit", ErrOutcomeUncertain, method, path)
	}
	var decoded any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return fmt.Errorf("%w: decode proxmox %s %s: %v", ErrOutcomeUncertain, method, path, err)
	}
	return nil
}

// recordMetadata is carried by the platform description and binds the card,
// profile and operation key. Tags alone cannot prove parameter equivalence.
type recordMetadata struct {
	CardID   string
	Profile  Profile
	Key      string
	VMID     int
	Template int
	Binding  WorkerBinding
}

func (p *ProxmoxHTTP) request(ctx context.Context, method, path string, form url.Values, out any) error {
	return p.requestResult(ctx, method, path, form, out, false)
}

// allowNull is used only to retain the exact synchronous config acknowledgement.
// Reads and async task submissions still refuse null/missing evidence.
func (p *ProxmoxHTTP) requestResult(ctx context.Context, method, path string, form url.Values, out any, allowNull bool) error {
	response, err := p.do(ctx, method, path, form)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	// A route-level 404 (including a task/config 404) is not an inventory
	// assertion. Only a successful complete census can establish guest absence.
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return ErrOutcomeUncertain
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(payload) > 1<<20 {
		return ErrOutcomeUncertain
	}
	var envelope map[string]json.RawMessage
	// Decode first to apply encoding/json's syntax and nesting bound before
	// walking members for ambiguity. No decoded value is used before both pass.
	if json.Unmarshal(payload, &envelope) != nil || uniqueJSON(bytes.NewReader(payload)) != nil || len(envelope) != 1 {
		return ErrOutcomeUncertain
	}
	data, ok := envelope["data"]
	if !ok || (!allowNull && bytes.Equal(bytes.TrimSpace(data), []byte("null"))) {
		return ErrOutcomeUncertain
	}
	if out != nil && json.Unmarshal(data, out) != nil {
		return ErrOutcomeUncertain
	}
	return nil
}
func (p *ProxmoxHTTP) guestPath(id int) string {
	return "/nodes/" + url.PathEscape(p.node) + "/lxc/" + strconv.Itoa(id)
}
func (p *ProxmoxHTTP) vm101Path() string {
	return "/nodes/" + url.PathEscape(p.node) + "/qemu/101"
}

type censusGuest struct {
	VMID int    `json:"vmid"`
	Pool string `json:"pool"`
	Node string `json:"node"`
	Type string `json:"type"`
}

// census is the single absence authority, shared by allocation and reclaim.
// Pool is optional for unrelated guests; identity is required for every row,
// including protected/template IDs, before an omitted ID can mean absent.
func (p *ProxmoxHTTP) census(ctx context.Context) ([]censusGuest, error) {
	var rows []json.RawMessage
	if err := p.request(ctx, http.MethodGet, "/cluster/resources?type=vm", nil, &rows); err != nil {
		return nil, err
	}
	records := make([]censusGuest, 0, len(rows))
	seen := map[int]bool{}
	for _, row := range rows {
		var r censusGuest
		if requiredEvidence(row, &r, "vmid", "node", "type") != nil || r.VMID <= 0 || seen[r.VMID] ||
			!identifier.MatchString(r.Node) || (r.Type != "lxc" && r.Type != "qemu") {
			return nil, ErrOutcomeUncertain
		}
		seen[r.VMID] = true
		records = append(records, r)
	}
	return records, nil
}

// Require exact, non-null required fields while allowing other documented PVE
// properties (resource metrics, config options). Reject decoding aliases for
// every consumed field, including optional fields: encoding/json uses Unicode
// folding, so lowercasing keys or checking only required fields is insufficient.
// Response shapes are flat structs; nested objects are validated separately.
func requiredEvidence(data json.RawMessage, out any, required ...string) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || uniqueJSON(bytes.NewReader(data)) != nil || fields == nil {
		return ErrOutcomeUncertain
	}
	schema := reflect.TypeOf(out)
	if schema == nil || schema.Kind() != reflect.Pointer || schema.Elem().Kind() != reflect.Struct {
		return ErrOutcomeUncertain
	}
	schema = schema.Elem()
	for i := 0; i < schema.NumField(); i++ {
		member := schema.Field(i)
		// Embedded fields would need encoding/json's field promotion rules.
		// Refuse them instead of silently leaving a consumed field unchecked.
		if member.Anonymous {
			return ErrOutcomeUncertain
		}
		key, _, _ := strings.Cut(member.Tag.Get("json"), ",")
		if member.PkgPath != "" || key == "-" {
			continue
		}
		if key == "" {
			key = member.Name
		}
		for field := range fields {
			if field != key && strings.EqualFold(field, key) {
				return ErrOutcomeUncertain
			}
		}
	}
	for field := range fields {
		if field != strings.ToLower(field) {
			return ErrOutcomeUncertain
		}
	}
	for _, key := range required {
		value, ok := fields[key]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return ErrOutcomeUncertain
		}
	}
	if json.Unmarshal(data, out) != nil {
		return ErrOutcomeUncertain
	}
	return nil
}

func (p *ProxmoxHTTP) ListWorkers(ctx context.Context) ([]ProxmoxGuest, error) {
	records, err := p.census(ctx)
	if err != nil {
		return nil, err
	}
	out := []ProxmoxGuest{}
	seen := map[int]bool{}
	for _, r := range records {
		if r.VMID <= 0 || seen[r.VMID] {
			return nil, ErrOutcomeUncertain
		}
		seen[r.VMID] = true
		if r.VMID < DynamicVMIDMin || r.VMID > DynamicVMIDMax {
			continue
		}
		// Reserve every dynamic ID, even when another pool/type owns it. Refuse
		// admission on an unproven census instead of allocating over that guest.
		if r.Node != p.node || r.Type != "lxc" || r.Pool != PoolCodexWorkers {
			return nil, ErrOutcomeUncertain
		}
		g, err := p.GetGuest(ctx, r.VMID)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}
func (p *ProxmoxHTTP) GetGuest(ctx context.Context, id int) (ProxmoxGuest, error) {
	return p.readGuest(ctx, id, true)
}
func (p *ProxmoxHTTP) readGuest(ctx context.Context, id int, requireTags bool) (ProxmoxGuest, error) {
	if err := validateVMID(id); err != nil {
		return ProxmoxGuest{}, err
	}
	records, err := p.census(ctx)
	if err != nil {
		return ProxmoxGuest{}, err
	}
	found := false
	for _, r := range records {
		if r.VMID == id {
			if r.Node != p.node || r.Type != "lxc" || r.Pool != p.pool || p.pool != PoolCodexWorkers {
				return ProxmoxGuest{}, ErrOutcomeUncertain
			}
			found = true
		}
	}
	if !found {
		return ProxmoxGuest{}, ErrNotFound
	}
	var conf struct {
		Tags        string `json:"tags"`
		Description string `json:"description"`
	}
	var data json.RawMessage
	if err := p.request(ctx, http.MethodGet, p.guestPath(id)+"/config", nil, &data); err != nil {
		return ProxmoxGuest{}, err
	}
	required := []string{"description"}
	if requireTags {
		required = append(required, "tags")
	}
	if requiredEvidence(data, &conf, required...) != nil {
		return ProxmoxGuest{}, ErrOutcomeUncertain
	}
	var state struct {
		VMID   int          `json:"vmid"`
		Status WorkerStatus `json:"status"`
	}
	if err := p.request(ctx, http.MethodGet, p.guestPath(id)+"/status/current", nil, &data); err != nil {
		return ProxmoxGuest{}, err
	}
	if requiredEvidence(data, &state, "vmid", "status") != nil {
		return ProxmoxGuest{}, ErrOutcomeUncertain
	}
	var pool struct {
		Members []json.RawMessage `json:"members"`
	}
	if err := p.request(ctx, http.MethodGet, "/pools/"+url.PathEscape(p.pool), nil, &data); err != nil {
		return ProxmoxGuest{}, err
	}
	if requiredEvidence(data, &pool, "members") != nil {
		return ProxmoxGuest{}, ErrOutcomeUncertain
	}
	inPool := false
	seen := map[int]bool{}
	for _, row := range pool.Members {
		var member censusGuest
		if requiredEvidence(row, &member, "type") != nil {
			return ProxmoxGuest{}, ErrOutcomeUncertain
		}
		// Pools may also contain storage entries, which have no guest VMID.
		if member.Type == "storage" {
			continue
		}
		if requiredEvidence(row, &member, "vmid", "node", "type") != nil || member.VMID <= 0 ||
			seen[member.VMID] || !identifier.MatchString(member.Node) || (member.Type != "qemu" && member.Type != "lxc") {
			return ProxmoxGuest{}, ErrOutcomeUncertain
		}
		seen[member.VMID] = true
		if member.VMID == id {
			if inPool || member.Node != p.node || member.Type != "lxc" {
				return ProxmoxGuest{}, ErrOutcomeUncertain
			}
			inPool = true
		}
	}
	if !inPool || state.VMID != id {
		return ProxmoxGuest{}, ErrOutcomeUncertain
	}
	var metadata recordMetadata
	if !json.Valid([]byte(conf.Description)) || decodeJournalJSON([]byte(conf.Description), &metadata) != nil {
		return ProxmoxGuest{}, ErrOutcomeUncertain
	}
	c := &workerCreation{Request: CreateWorkerRequest{CardID: metadata.CardID, Profile: metadata.Profile, IdempotencyKey: metadata.Key},
		VMID: metadata.VMID, Template: metadata.Template, Binding: metadata.Binding}
	if validateCreation(c) != nil || metadata.VMID != id || metadata.Binding.Node != p.node || p.pool != PoolCodexWorkers ||
		p.workerHosts[id] != (WorkerHost{metadata.Binding.Host, metadata.Binding.HostKey}) ||
		(state.Status != WorkerStatusRunning && state.Status != WorkerStatusStopped) {
		return ProxmoxGuest{}, ErrOutcomeUncertain
	}
	g := ProxmoxGuest{VMID: state.VMID, Pool: p.pool, Tags: strings.Split(conf.Tags, ";"), Status: state.Status, CardID: metadata.CardID, Profile: metadata.Profile, IdempotencyKey: metadata.Key, Binding: metadata.Binding}
	if requireTags {
		if err := validateGuest(g, id, "", ""); err != nil {
			return ProxmoxGuest{}, err
		}
	}
	return g, nil
}
func (p *ProxmoxHTTP) FindByCard(ctx context.Context, card string) (ProxmoxGuest, bool, error) {
	if !identifier.MatchString(card) {
		return ProxmoxGuest{}, false, ErrInvalidArguments
	}
	gs, err := p.ListWorkers(ctx)
	if err != nil {
		return ProxmoxGuest{}, false, err
	}
	var found *ProxmoxGuest
	for i, g := range gs {
		if g.CardID == card {
			if found != nil {
				return ProxmoxGuest{}, false, ErrOutcomeUncertain
			}
			found = &gs[i]
		}
	}
	if found != nil {
		return *found, true, nil
	}
	return ProxmoxGuest{}, false, nil
}

// The clock/sleeper is injectable without sockets or real delays in tests.
// The context deadline independently bounds HTTP I/O as well as sleeping.
type taskWaitClock interface {
	Now() time.Time
	Sleep(context.Context, time.Duration) error
}

type realTaskWaitClock struct{}

func (realTaskWaitClock) Now() time.Time { return time.Now() }
func (realTaskWaitClock) Sleep(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (p *ProxmoxHTTP) validTaskWait() bool {
	return p.taskWaitTimeout > 0 && p.taskWaitTimeout <= 10*time.Minute &&
		p.taskPollInterval >= 10*time.Millisecond && p.taskPollInterval <= 5*time.Second &&
		p.taskPollInterval <= p.taskWaitTimeout && p.taskClock != nil
}

type taskWaitContext struct{}
type taskWaitBudget struct {
	owner    *ProxmoxHTTP
	deadline time.Time
}

func (p *ProxmoxHTTP) withTaskWait(ctx context.Context) (context.Context, context.CancelFunc) {
	if budget, ok := ctx.Value(taskWaitContext{}).(taskWaitBudget); ok && budget.owner == p {
		return ctx, func() {}
	}
	ctx, cancel := context.WithTimeout(ctx, p.taskWaitTimeout)
	return context.WithValue(ctx, taskWaitContext{}, taskWaitBudget{p, p.taskClock.Now().Add(p.taskWaitTimeout)}), cancel
}

func (p *ProxmoxHTTP) taskWaitRemaining(ctx context.Context) time.Duration {
	if ctx.Err() != nil {
		return 0
	}
	budget, ok := ctx.Value(taskWaitContext{}).(taskWaitBudget)
	if !ok || budget.owner != p {
		return 0
	}
	return budget.deadline.Sub(p.taskClock.Now())
}

func (p *ProxmoxHTTP) waitTask(ctx context.Context, receipt string, id int, kind string) (bool, error) {
	if !p.validTaskWait() || !validTaskReceipt(receipt, p.node, id, kind) {
		return false, ErrOutcomeUncertain
	}
	ctx, cancel := p.withTaskWait(ctx)
	defer cancel()
	for p.taskWaitRemaining(ctx) > 0 {
		done, err := p.taskDone(ctx, receipt, id, kind)
		if err != nil {
			return false, err
		}
		remaining := p.taskWaitRemaining(ctx)
		if remaining <= 0 {
			break
		}
		if done {
			return true, nil
		}
		delay := p.taskPollInterval
		if delay > remaining {
			delay = remaining
		}
		if p.taskClock.Sleep(ctx, delay) != nil {
			break
		}
	}
	return false, ErrOutcomeUncertain
}

// A failed terminal task never authorizes release or a second submission.
// Keep the original receipt, and do not persist/log arbitrary platform text.
type taskFailure struct{ Receipt string }

func (*taskFailure) Error() string { return "original Proxmox task failed" }
func (*taskFailure) Unwrap() error { return ErrOutcomeUncertain }

func (p *ProxmoxHTTP) taskDone(ctx context.Context, receipt string, id int, kind string) (bool, error) {
	if !validTaskReceipt(receipt, p.node, id, kind) {
		return false, ErrOutcomeUncertain
	}
	var result struct {
		UPID       string `json:"upid"`
		Node       string `json:"node"`
		PID        uint64 `json:"pid"`
		PStart     uint64 `json:"pstart"`
		StartTime  uint64 `json:"starttime"`
		Type       string `json:"type"`
		ID         string `json:"id"`
		User       string `json:"user"`
		Status     string `json:"status"`
		ExitStatus string `json:"exitstatus"`
	}
	var data json.RawMessage
	if err := p.request(ctx, http.MethodGet, "/nodes/"+url.PathEscape(p.node)+"/tasks/"+url.PathEscape(receipt)+"/status", nil, &data); err != nil {
		return false, err
	}
	if requiredEvidence(data, &result, "upid", "node", "pid", "pstart", "starttime", "type", "id", "user", "status") != nil {
		return false, ErrOutcomeUncertain
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(data, &fields)
	if _, present := fields["exitstatus"]; present && requiredEvidence(data, &result, "exitstatus") != nil {
		return false, ErrOutcomeUncertain
	}
	parts := strings.Split(receipt, ":")
	pid, _ := strconv.ParseUint(parts[2], 16, 64)
	pstart, _ := strconv.ParseUint(parts[3], 16, 64)
	start, _ := strconv.ParseUint(parts[4], 16, 64)
	if result.UPID != receipt || result.Node != p.node || result.Type != kind || result.ID != strconv.Itoa(id) ||
		result.User != parts[7] || result.PID != pid || result.PStart != pstart || result.StartTime != start {
		return false, ErrOutcomeUncertain
	}
	if result.Status == "running" && result.ExitStatus == "" {
		return false, nil
	}
	if result.Status != "stopped" || requiredEvidence(data, &result, "exitstatus") != nil {
		return false, ErrOutcomeUncertain
	}
	if result.ExitStatus != "OK" {
		return false, &taskFailure{Receipt: receipt}
	}
	return true, nil
}

func validTaskReceipt(receipt, node string, id int, kind string) bool {
	parts := strings.Split(receipt, ":")
	if len(parts) != 9 || parts[0] != "UPID" || parts[1] != node || parts[5] != kind || parts[6] != strconv.Itoa(id) || parts[7] == "" || parts[8] != "" {
		return false
	}
	for _, field := range parts[2:5] {
		if len(field) == 0 || len(field) > 16 {
			return false
		}
		if _, err := strconv.ParseUint(field, 16, 64); err != nil {
			return false
		}
	}
	return true
}
func (p *ProxmoxHTTP) CreateGuest(ctx context.Context, r CreateWorkerRequest, id int) (ProxmoxGuest, error) {
	// The old monolithic entry cannot provide durable per-step evidence.
	// Server uses workerLifecycle under its locked journal instead.
	return ProxmoxGuest{}, ErrOutcomeUncertain
}
func (p *ProxmoxHTTP) DestroyGuest(ctx context.Context, id int, key string) error {
	ctx = context.WithValue(ctx, operationKeyContext{}, key)
	if validateVMID(id) != nil || key == "" || !p.validTaskWait() {
		return ErrInvalidArguments
	}
	ctx, cancel := p.withTaskWait(ctx)
	defer cancel()
	if p.taskWaitRemaining(ctx) <= 0 {
		return ErrOutcomeUncertain
	}
	save, ok := ctx.Value(destroyReceiptContext{}).(func(string) error)
	if !ok {
		return ErrOutcomeUncertain
	}
	var receipt string
	if err := p.request(ctx, http.MethodDelete, p.guestPath(id), nil, &receipt); err != nil {
		return ErrOutcomeUncertain
	}
	if save(receipt) != nil {
		return ErrOutcomeUncertain
	}
	done, err := p.ObserveDestroy(ctx, id, receipt)
	if err != nil || !done {
		return ErrOutcomeUncertain
	}
	return nil
}
func snapshotName(label, key string) string {
	digest := sha256.Sum256([]byte(key + "\x00" + label))
	return "ops-" + hex.EncodeToString(digest[:12])
}
func (p *ProxmoxHTTP) SnapshotVM101(ctx context.Context, label, key string) (string, error) {
	ctx = context.WithValue(ctx, operationKeyContext{}, key)
	var receipt string
	err := p.request(ctx, http.MethodPost, p.vm101Path()+"/snapshot", url.Values{"snapname": {snapshotName(label, key)}, "description": {key}}, &receipt)
	return receipt, err
}
func (p *ProxmoxHTTP) RollbackVM101(ctx context.Context, label, confirm, key string) (string, error) {
	ctx = context.WithValue(ctx, operationKeyContext{}, key)
	// snapshot is the exact platform snapshot name returned by a preceding
	// snapshot request; never interpret caller text as a URL path or shell.
	if !identifier.MatchString(label) || !strings.HasPrefix(label, "ops-") {
		return "", ErrInvalidArguments
	}
	var receipt string
	err := p.request(ctx, http.MethodPost, p.vm101Path()+"/snapshot/"+url.PathEscape(label)+"/rollback", nil, &receipt)
	return receipt, err
}
func (p *ProxmoxHTTP) ObserveVM101(ctx context.Context, receipt, kind string) (bool, error) {
	parts := strings.Split(receipt, ":")
	expected := map[string]string{"snapshot_vm101": "qmsnapshot", "rollback_vm101": "qmrollback"}[kind]
	if expected == "" || len(parts) != 9 || parts[5] != expected {
		return false, ErrOutcomeUncertain
	}
	return p.taskDone(ctx, receipt, 101, parts[5])
}

var _ ProxmoxAPI = (*ProxmoxHTTP)(nil)

type operationKeyContext struct{}

// A typed absence alone never establishes the outcome of our original DELETE.
type destroyReceiptContext struct{}
type destroyObserver interface {
	ObserveDestroy(context.Context, int, string) (bool, error)
}

func (p *ProxmoxHTTP) ObserveDestroy(ctx context.Context, id int, receipt string) (bool, error) {
	done, err := p.waitTask(ctx, receipt, id, "vzdestroy")
	var failure *taskFailure
	if errors.As(err, &failure) && failure.Receipt == receipt {
		if save, ok := ctx.Value(taskFailureContext{}).(func(string) error); ok {
			if save(receipt) != nil {
				return false, ErrOutcomeUncertain
			}
		}
	}
	return done, err
}
