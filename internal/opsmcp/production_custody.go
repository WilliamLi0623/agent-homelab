package opsmcp

import (
	"context"
	"errors"
	"os"
	"reflect"
	"time"
)

var ErrResultUnavailable = errors.New("result_unavailable: terminal run has no collectable result; preserve reservation and obtain owner recovery")

// All six X1 pins must still describe the loaded configuration. A partially
// constructed Config can observe telemetry but never enable native mutations.
func (s *ForcedSSH) productionPins() error {
	if err := s.config.CheckProductionPins(); err != nil {
		return ErrUnsupportedRunContract
	}
	return nil
}

// CheckProductionPins revalidates the loaded production configuration without
// constructing an executor, creating SSH snapshots or opening custody storage.
// It reads the original trust inputs; it never writes or contacts a backend.
func (c Config) CheckProductionPins() error {
	refused := &ConfigError{"production_pins"}
	if c.trust == nil || len(c.trust.inputs) != 6 || c.PVERootCAs == nil || len(c.PVERootCAs.Subjects()) == 0 || c.CustodyRoot == "" || len(c.WorkerHosts) == 0 || c.sshTrust.knownHosts == "" || c.sshTrust.identity == "" || !sshLogin.MatchString(c.sshTrust.login) {
		return refused
	}
	if c.trust.validate() != nil {
		return refused
	}
	seen := map[string]bool{}
	for _, pin := range c.trust.inputs {
		if seen[pin.input] {
			return refused
		}
		seen[pin.input] = true
		switch pin.input {
		case "worker_hosts":
			data, _, err := readTrustInput(pin.path, pin.input, false)
			hosts, e := parseWorkerHosts(data, &c)
			if err != nil || e != nil || !reflect.DeepEqual(hosts, c.WorkerHosts) {
				return refused
			}
		case "known_hosts":
			if pin.path != c.sshTrust.knownHosts {
				return refused
			}
		case "ssh_identity":
			if pin.path != c.sshTrust.identity {
				return refused
			}
		case "custody_root":
			if pin.path != c.CustodyRoot {
				return refused
			}
		case "ssh_login", "pve_ca":
		default:
			return refused
		}
	}
	return nil
}

func (s *ForcedSSH) custodyReceipt(ctx context.Context, req StartRunRequest, rec RunRecord) (CustodyReceipt, error) {
	if err := s.validateStart(req); err != nil {
		return CustodyReceipt{}, err
	}
	if !terminal(rec.Status) || validateRun(rec, runIdentity(req), &req) != nil {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	r, err := s.storage.Read(ctx, stepKey(req.CardID, int(nativeRequest(req).Attempt), "collect"))
	if err != nil || !validCustody(r, req, rec) {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	return r, nil
}
func (s *ForcedSSH) settled(ctx context.Context, req StartRunRequest, rec RunRecord) (bool, error) {
	if s.validateStart(req) != nil {
		return false, nil
	}
	_, err := s.custodyReceipt(ctx, req, rec)
	return err == nil, err
}
func (s *ForcedSSH) verifyCustody(ctx context.Context, req StartRunRequest, rec RunRecord, want CustodyReceipt) error {
	got, err := s.custodyReceipt(ctx, req, rec)
	if err != nil || got != want {
		return ErrOutcomeUncertain
	}
	return nil
}

// collectCustody is inaccessible to unjournaled callers. The shared collect
// identity spans retain, collect and reconciliation, so there is no fresh-key
// retry path. A second call reads the original receipt only.
func (s *ForcedSSH) collectCustody(ctx context.Context, owner *Server, o *operation, req StartRunRequest, rec RunRecord) (CustodyReceipt, error) {
	if !s.submitted(owner, o, "collect_run") || o.RunID != runIdentity(req) || o.Key != stepKey(req.CardID, int(nativeRequest(req).Attempt), "collect") || s.validateStart(req) != nil {
		return CustodyReceipt{}, ErrUnsupportedRunContract
	}
	if !terminal(rec.Status) || validateRun(rec, runIdentity(req), &req) != nil {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	if rec.Status == RunStatusCanceled || rec.ResultCommit == "" {
		return CustodyReceipt{}, ErrResultUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	key := stepKey(req.CardID, int(nativeRequest(req).Attempt), "collect")
	if r, err := s.storage.Read(ctx, key); err == nil {
		if !validCustody(r, req, rec) {
			return CustodyReceipt{}, ErrOutcomeUncertain
		}
		return r, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	// This marker precedes native collect and all chunk reads. Even a crash
	// before the first chunk prevents a second transfer after restart.
	first, err := nativeIntent(s.recordPath(rec.RunID)+".retain", []byte(nativeRequest(req).Hash()))
	if err != nil || !first {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	n := &nativeSSH{ssh: s}
	r, err := n.Describe(ctx, req, rec)
	if err != nil || !validCustody(r, req, rec) {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	src, err := n.Open(ctx, r)
	if err != nil {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	defer src.Close()
	if s.storage.Put(ctx, r, src) != nil {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	return s.custodyReceipt(ctx, req, rec)
}

var _ AttemptSettler = (*ForcedSSH)(nil)
var _ cancellationObserver = (*ForcedSSH)(nil)
var _ custodyCollector = (*ForcedSSH)(nil)
var _ custodyVerifier = (*ForcedSSH)(nil)
