package opsmcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// WorkerHost is trusted deployment input, not a tool argument or discovered
// guest claim. HostKey is the enrolled SSH SHA256 fingerprint. This slice
// carries the pin; it does not enroll keys or enable the SSH start contract.
type WorkerHost struct {
	Host    string
	HostKey string
}

type WorkerBinding struct {
	Kind    string
	Node    string
	Host    string
	HostKey string
}

// Each step has write-ahead intent, its original reply (UPID for async steps,
// "ack" for the synchronous config write), and authoritative readback. An
// intent without a reply is never permission to resubmit.
type creationStep struct {
	Intent   bool
	Receipt  string
	Observed bool
}

type workerCreation struct {
	Request  CreateWorkerRequest
	VMID     int
	Template int
	Binding  WorkerBinding
	Clone    creationStep
	Config   creationStep
	Boot     creationStep
}

type workerLifecycle interface {
	planCreate(context.Context, CreateWorkerRequest, int) (*workerCreation, error)
	advanceCreate(context.Context, *workerCreation, func() error) (ProxmoxGuest, error)
}

func validWorkerHost(h WorkerHost) bool {
	key, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(h.HostKey, "SHA256:"))
	return validSSHHost(h.Host) && strings.HasPrefix(h.HostKey, "SHA256:") && err == nil && len(key) == 32 &&
		base64.RawStdEncoding.EncodeToString(key) == strings.TrimPrefix(h.HostKey, "SHA256:")
}

func validSSHHost(host string) bool {
	hostOK := net.ParseIP(host) != nil
	if !hostOK && len(host) <= 253 {
		hostOK = host != ""
		for _, label := range strings.Split(host, ".") {
			if len(label) == 0 || len(label) > 63 || strings.Trim(label, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != "" ||
				strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
				hostOK = false
			}
		}
	}
	return hostOK
}

// Canonical identity prevents case or equivalent IP spellings from assigning
// the same destination twice or disguising the protected VM101 destination.
func hostIdentity(host string) string {
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return strings.ToLower(host)
}

func validateCreation(c *workerCreation) error {
	template := 3900
	if c.Request.Profile == ProfileLarge {
		template = 3901
	}
	if validateVMID(c.VMID) != nil || checkIdempotencyKey(c.Request.CardID, c.Request.IdempotencyKey, "create") != nil ||
		(c.Request.Profile != ProfileStandard && c.Request.Profile != ProfileLarge) || c.Template != template ||
		c.Binding.Kind != "lxc" || !identifier.MatchString(c.Binding.Node) || !validWorkerHost(WorkerHost{c.Binding.Host, c.Binding.HostKey}) {
		return ErrOutcomeUncertain
	}
	for _, s := range []creationStep{c.Clone, c.Config, c.Boot} {
		if (!s.Intent && (s.Receipt != "" || s.Observed)) || (s.Observed && s.Receipt == "") {
			return ErrOutcomeUncertain
		}
	}
	if (c.Config.Intent && !c.Clone.Observed) || (c.Boot.Intent && !c.Config.Observed) ||
		(c.Config.Observed && c.Config.Receipt != "ack" && c.Config.Receipt != "readback") {
		return ErrOutcomeUncertain
	}
	// Unobserved foreign/malformed replies remain durable UNKNOWN evidence.
	if c.Clone.Observed && !validTaskReceipt(c.Clone.Receipt, c.Binding.Node, c.Template, "vzclone") ||
		c.Boot.Observed && !validTaskReceipt(c.Boot.Receipt, c.Binding.Node, c.VMID, "vzstart") {
		return ErrOutcomeUncertain
	}
	return nil
}

func creationMatchesGuest(c *workerCreation, g ProxmoxGuest) bool {
	return g.VMID == c.VMID && g.Binding == c.Binding && g.CardID == c.Request.CardID &&
		g.Profile == c.Request.Profile && g.IdempotencyKey == c.Request.IdempotencyKey && g.Pool == PoolCodexWorkers
}

func (s *Server) advanceCreation(ctx context.Context, o *operation) (WorkerView, error) {
	lifecycle, ok := s.proxmox.(workerLifecycle)
	if !ok || o.Creation == nil || validateCreation(o.Creation) != nil {
		return WorkerView{}, ErrOutcomeUncertain
	}
	ctx = context.WithValue(ctx, operationKeyContext{}, o.Key)
	ctx = context.WithValue(ctx, wireJournalContext{}, func(method, path string) error {
		// Reconciliation can issue only a previously unissued step. Preserve
		// the independent transport intent too, including across restart.
		for _, w := range o.Wire {
			if w.Method == method && w.Path == path {
				return ErrOutcomeUncertain
			}
		}
		o.Wire = append(o.Wire, wireSubmission{method, path})
		return s.save()
	})
	g, err := lifecycle.advanceCreate(ctx, o.Creation, s.save)
	if err != nil || validateGuest(g, o.VMID, o.Card, o.Profile) != nil ||
		!creationMatchesGuest(o.Creation, g) || !o.Creation.Boot.Observed || g.Status != WorkerStatusRunning {
		return WorkerView{}, ErrOutcomeUncertain
	}
	return workerView(g), nil
}

func (p *ProxmoxHTTP) planCreate(ctx context.Context, r CreateWorkerRequest, id int) (*workerCreation, error) {
	h := p.workerHosts[id]
	c := &workerCreation{Request: r, VMID: id, Template: 3900,
		Binding: WorkerBinding{Kind: "lxc", Node: p.node, Host: h.Host, HostKey: h.HostKey}}
	if r.Profile == ProfileLarge {
		c.Template = 3901
	}
	if p.pool != PoolCodexWorkers || validateCreation(c) != nil {
		return nil, ErrInvalidArguments
	}
	// A fresh all-kind census closes the planning window before any intent.
	// Proxmox's atomic clone/newid refusal covers occupancy after this read.
	if err := p.requireVacant(ctx, id); err != nil {
		return nil, err
	}
	return c, nil
}

func (p *ProxmoxHTTP) requireVacant(ctx context.Context, id int) error {
	records, err := p.census(ctx)
	if err != nil {
		return err
	}
	for _, r := range records {
		if r.VMID == id {
			return ErrOutcomeUncertain
		}
	}
	return nil
}

// Destruction binds the original create source and target to the destroy key
// before DELETE. The original UPID lives in operation.Receipt; no missing
// binding or receipt is reconstructed from today's configuration or inventory.
type workerDestruction struct {
	Request   DestroyWorkerParams
	CreateKey string
	Template  int
	Binding   WorkerBinding
}

func validDestruction(o, create *operation) bool {
	d := o.Destruction
	if o.Kind != "destroy_worker" || d == nil || create == nil || create.Creation == nil ||
		validateCreation(create.Creation) != nil || create.Unknown || create.Worker == nil {
		return false
	}
	var req DestroyWorkerParams
	return json.Unmarshal(o.Params, &req) == nil && req == d.Request && req.VMID == o.VMID &&
		req.CardID == o.Card && req.IdempotencyKey == o.Key &&
		d.CreateKey == stepKey(o.Card, o.Attempt, "create") && d.CreateKey == create.Key &&
		create.Card == o.Card && create.Attempt == o.Attempt && create.VMID == o.VMID &&
		d.Template == create.Creation.Template && d.Binding == create.Creation.Binding
}

type destructionObserver interface {
	observeDestruction(context.Context, *workerDestruction, string) (bool, error)
}

func (p *ProxmoxHTTP) observeDestruction(ctx context.Context, d *workerDestruction, receipt string) (bool, error) {
	if d == nil || d.Binding.Kind != "lxc" || d.Binding.Node != p.node || p.pool != PoolCodexWorkers ||
		p.workerHosts[d.Request.VMID] != (WorkerHost{d.Binding.Host, d.Binding.HostKey}) {
		return false, ErrOutcomeUncertain
	}
	done, err := p.ObserveDestroy(ctx, d.Request.VMID, receipt)
	if err != nil || !done {
		return false, ErrOutcomeUncertain
	}
	if err = p.requireVacant(ctx, d.Request.VMID); err != nil {
		return false, ErrOutcomeUncertain
	}
	return true, nil
}

func (p *ProxmoxHTTP) advanceCreate(ctx context.Context, c *workerCreation, save func() error) (ProxmoxGuest, error) {
	fail := func() (ProxmoxGuest, error) { return ProxmoxGuest{}, ErrOutcomeUncertain }
	if save == nil || validateCreation(c) != nil || c.Binding.Node != p.node || p.pool != PoolCodexWorkers ||
		p.workerHosts[c.VMID] != (WorkerHost{c.Binding.Host, c.Binding.HostKey}) {
		return fail()
	}
	ctx = context.WithValue(ctx, operationKeyContext{}, c.Request.IdempotencyKey)
	metadata, _ := json.Marshal(recordMetadata{CardID: c.Request.CardID, Profile: c.Request.Profile,
		Key: c.Request.IdempotencyKey, VMID: c.VMID, Template: c.Template, Binding: c.Binding})
	if !c.Clone.Intent {
		if p.requireVacant(ctx, c.VMID) != nil {
			return fail()
		}
		c.Clone.Intent = true
		if save() != nil {
			return fail()
		}
		form := url.Values{"newid": {strconv.Itoa(c.VMID)}, "full": {"1"}, "pool": {p.pool},
			"hostname": {"worker-" + c.Request.CardID}, "description": {string(metadata)}}
		if p.request(ctx, http.MethodPost, p.guestPath(c.Template)+"/clone", form, &c.Clone.Receipt) != nil {
			return fail()
		}
		if save() != nil {
			return fail()
		}
	}
	// No UPID means no authoritative task to poll. Do not search by card or
	// adopt a convenient guest/task. Retain the original reservation.
	done, err := p.taskDone(ctx, c.Clone.Receipt, c.Template, "vzclone")
	if err != nil || !done {
		return fail()
	}
	g, err := p.readGuest(ctx, c.VMID, false)
	if err != nil || !creationMatchesGuest(c, g) {
		return fail()
	}
	if !c.Clone.Observed {
		c.Clone.Observed = true
		if save() != nil {
			return fail()
		}
	}
	if !c.Config.Intent {
		c.Config.Intent = true
		if save() != nil {
			return fail()
		}
		var reply json.RawMessage
		if p.requestResult(ctx, http.MethodPut, p.guestPath(c.VMID)+"/config",
			url.Values{"tags": {TagWorker + ";" + CardTagPrefix + c.Request.CardID}, "description": {string(metadata)}}, &reply, true) != nil {
			return fail()
		}
		c.Config.Receipt = string(reply)
		if c.Config.Receipt == "null" {
			c.Config.Receipt = "ack"
		}
		if save() != nil {
			return fail()
		}
	}
	if c.Config.Receipt != "" && c.Config.Receipt != "ack" && c.Config.Receipt != "readback" {
		// This slice supports the synchronous LXC config contract only.
		// Persist unexpected replies; do not turn a foreign task into an ack.
		return fail()
	}
	g, err = p.GetGuest(ctx, c.VMID)
	if err != nil || !creationMatchesGuest(c, g) {
		return fail()
	}
	if !c.Config.Observed {
		// Config is synchronous (null response); exact config readback can
		// resolve a lost acknowledgement without another PUT.
		if c.Config.Receipt == "" {
			c.Config.Receipt = "readback"
		}
		c.Config.Observed = true
		if save() != nil {
			return fail()
		}
	}
	if !c.Boot.Intent {
		// A clone unexpectedly booted by another actor is not our boot receipt.
		if g.Status != WorkerStatusStopped {
			return fail()
		}
		c.Boot.Intent = true
		if save() != nil {
			return fail()
		}
		if p.request(ctx, http.MethodPost, p.guestPath(c.VMID)+"/status/start", nil, &c.Boot.Receipt) != nil {
			return fail()
		}
		if save() != nil {
			return fail()
		}
	}
	done, err = p.taskDone(ctx, c.Boot.Receipt, c.VMID, "vzstart")
	if err != nil || !done {
		return fail()
	}
	g, err = p.GetGuest(ctx, c.VMID)
	if err != nil || !creationMatchesGuest(c, g) || g.Status != WorkerStatusRunning {
		return fail()
	}
	c.Boot.Observed = true
	if save() != nil {
		return fail()
	}
	return g, nil
}
