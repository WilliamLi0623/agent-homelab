package opsmcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ProxmoxHTTPConfig configures the Proxmox HTTP boundary. The token arrives
// from deployment configuration (env var name in Config.TokenEnvVar), never
// from source.
type ProxmoxHTTPConfig struct {
	BaseURL string
	Node    string
	Pool    string
	Token   string
	Client  *http.Client
}

// ProxmoxHTTP is the production Proxmox boundary. Tests use fakes; this type
// exists so the redirect-refusal and reply-framing policy is shared and
// reviewed in one place.
type ProxmoxHTTP struct {
	baseURL string
	node    string
	pool    string
	token   string
	client  *http.Client
}

// NewProxmoxHTTP builds an HTTPS-only boundary with redirect refusal on the client.
// Each request validates its URL before attaching credentials, even when the
// caller bypasses LoadConfig. Plaintext loopback endpoints are also refused.
func NewProxmoxHTTP(config ProxmoxHTTPConfig) *ProxmoxHTTP {
	client := config.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	// Never follow redirects: a redirect on a mutating call keeps the outcome
	// UNKNOWN (H4) instead of resubmitting credentials or bodies elsewhere.
	refusing := *client
	refusing.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &ProxmoxHTTP{
		baseURL: strings.TrimRight(config.BaseURL, "/"),
		node:    config.Node,
		pool:    config.Pool,
		token:   config.Token,
		client:  &refusing,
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
	CardID  string
	Profile Profile
	Key     string
}

func (p *ProxmoxHTTP) request(ctx context.Context, method, path string, form url.Values, out any) error {
	response, err := p.do(ctx, method, path, form)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound && method == http.MethodGet {
		return ErrNotFound
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return ErrOutcomeUncertain
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(payload) > 1<<20 {
		return ErrOutcomeUncertain
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(payload, &envelope) != nil || len(envelope.Data) == 0 || (out != nil && string(envelope.Data) == "null") {
		return ErrOutcomeUncertain
	}
	if out != nil && json.Unmarshal(envelope.Data, out) != nil {
		return ErrOutcomeUncertain
	}
	return nil
}
func (p *ProxmoxHTTP) guestPath(id int) string {
	return "/nodes/" + url.PathEscape(p.node) + "/qemu/" + strconv.Itoa(id)
}
func (p *ProxmoxHTTP) ListWorkers(ctx context.Context) ([]ProxmoxGuest, error) {
	var records []struct {
		VMID int    `json:"vmid"`
		Pool string `json:"pool"`
		Node string `json:"node"`
		Type string `json:"type"`
	}
	if err := p.request(ctx, http.MethodGet, "/cluster/resources?type=vm", nil, &records); err != nil {
		return nil, err
	}
	out := []ProxmoxGuest{}
	for _, r := range records {
		if r.VMID < DynamicVMIDMin || r.VMID > DynamicVMIDMax {
			continue
		}
		// Reserve every dynamic ID, even when another pool/type owns it. Refuse
		// admission on an unproven census instead of allocating over that guest.
		if r.Node != p.node || r.Type != "qemu" || r.Pool != PoolCodexWorkers {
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
	if err := validateVMID(id); err != nil {
		return ProxmoxGuest{}, err
	}
	var conf struct {
		Tags        string `json:"tags"`
		Description string `json:"description"`
	}
	if err := p.request(ctx, http.MethodGet, p.guestPath(id)+"/config", nil, &conf); err != nil {
		return ProxmoxGuest{}, err
	}
	var state struct {
		VMID   int          `json:"vmid"`
		Status WorkerStatus `json:"status"`
	}
	if err := p.request(ctx, http.MethodGet, p.guestPath(id)+"/status/current", nil, &state); err != nil {
		return ProxmoxGuest{}, err
	}
	var pool struct {
		Members []struct {
			VMID int    `json:"vmid"`
			Node string `json:"node"`
			Type string `json:"type"`
		} `json:"members"`
	}
	if err := p.request(ctx, http.MethodGet, "/pools/"+url.PathEscape(p.pool), nil, &pool); err != nil {
		return ProxmoxGuest{}, err
	}
	inPool := false
	for _, member := range pool.Members {
		if member.VMID == id && member.Node == p.node && member.Type == "qemu" {
			inPool = true
		}
	}
	if !inPool || state.VMID != id {
		return ProxmoxGuest{}, ErrOutcomeUncertain
	}
	var metadata recordMetadata
	if json.Unmarshal([]byte(conf.Description), &metadata) != nil {
		return ProxmoxGuest{}, ErrOutcomeUncertain
	}
	g := ProxmoxGuest{VMID: state.VMID, Pool: p.pool, Tags: strings.Split(conf.Tags, ";"), Status: state.Status, CardID: metadata.CardID, Profile: metadata.Profile, IdempotencyKey: metadata.Key}
	if err := validateGuest(g, id, "", ""); err != nil {
		return ProxmoxGuest{}, err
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
func (p *ProxmoxHTTP) taskDone(ctx context.Context, receipt string, id int, kind string) (bool, error) {
	parts := strings.Split(receipt, ":")
	if len(parts) != 9 || parts[0] != "UPID" || parts[1] != p.node || parts[5] != kind || parts[6] != strconv.Itoa(id) {
		return false, ErrOutcomeUncertain
	}
	var result struct {
		Status     string `json:"status"`
		ExitStatus string `json:"exitstatus"`
	}
	if err := p.request(ctx, http.MethodGet, "/nodes/"+url.PathEscape(p.node)+"/tasks/"+url.PathEscape(receipt)+"/status", nil, &result); err != nil {
		return false, err
	}
	return result.Status == "stopped" && result.ExitStatus == "OK", nil
}

// waitTask only polls the receipt. It never repeats the clone submission.
func (p *ProxmoxHTTP) waitTask(ctx context.Context, receipt string, id int, kind string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		done, err := p.taskDone(ctx, receipt, id, kind)
		if err != nil || done {
			return done, err
		}
		select {
		case <-ctx.Done():
			return false, ErrOutcomeUncertain
		case <-ticker.C:
		}
	}
}
func (p *ProxmoxHTTP) CreateGuest(ctx context.Context, r CreateWorkerRequest, id int) (ProxmoxGuest, error) {
	ctx = context.WithValue(ctx, operationKeyContext{}, r.IdempotencyKey)
	if validateVMID(id) != nil || checkIdempotencyKey(r.CardID, r.IdempotencyKey, "create") != nil {
		return ProxmoxGuest{}, ErrInvalidArguments
	}
	template := 3900
	if r.Profile == ProfileLarge {
		template = 3901
	}
	metadata, _ := json.Marshal(recordMetadata{r.CardID, r.Profile, r.IdempotencyKey})
	form := url.Values{"newid": {strconv.Itoa(id)}, "full": {"1"}, "pool": {p.pool}, "name": {"worker-" + r.CardID}, "description": {string(metadata)}}
	var receipt string
	if err := p.request(ctx, http.MethodPost, p.guestPath(template)+"/clone", form, &receipt); err != nil {
		return ProxmoxGuest{}, ErrOutcomeUncertain
	}
	done, err := p.waitTask(ctx, receipt, template, "qmclone")
	if err != nil || !done {
		return ProxmoxGuest{}, ErrOutcomeUncertain
	}
	// Only a proven clone completion permits the distinct metadata operation.
	if err = p.request(ctx, http.MethodPut, p.guestPath(id)+"/config", url.Values{"tags": {TagWorker + ";" + CardTagPrefix + r.CardID}, "description": {string(metadata)}}, nil); err != nil {
		return ProxmoxGuest{}, ErrOutcomeUncertain
	}
	return p.GetGuest(ctx, id)
}
func (p *ProxmoxHTTP) DestroyGuest(ctx context.Context, id int, key string) error {
	ctx = context.WithValue(ctx, operationKeyContext{}, key)
	if validateVMID(id) != nil || key == "" {
		return ErrInvalidArguments
	}
	var receipt string
	if err := p.request(ctx, http.MethodDelete, p.guestPath(id), nil, &receipt); err != nil {
		return ErrOutcomeUncertain
	}
	done, err := p.taskDone(ctx, receipt, id, "qmdestroy")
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
	err := p.request(ctx, http.MethodPost, p.guestPath(101)+"/snapshot", url.Values{"snapname": {snapshotName(label, key)}, "description": {key}}, &receipt)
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
	err := p.request(ctx, http.MethodPost, p.guestPath(101)+"/snapshot/"+url.PathEscape(label)+"/rollback", nil, &receipt)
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
