package opsmcp

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func x2Host(host string) WorkerHost {
	return WorkerHost{Host: host, HostKey: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}
}

func TestX2AllocationBoundSlots(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		bindings map[int]WorkerHost
		occupied bool
		want     int
	}{
		{"lowest-bound", map[int]WorkerHost{3007: x2Host("worker-2"), 3003: x2Host("worker-1")}, false, 3003},
		{"no-bindings", nil, false, 0},
		{"all-bound-occupied", map[int]WorkerHost{3000: x2Host("worker-1")}, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.WorkerHosts = tc.bindings
			p := newFakeProxmox()
			if tc.occupied {
				p.guests[3000] = ProxmoxGuest{VMID: 3000, Pool: PoolCodexWorkers, Tags: []string{TagWorker, "card-other"}, Status: WorkerStatusRunning, CardID: "other", Profile: ProfileStandard, IdempotencyKey: "other:attempt:1:create"}
			}
			before := recoveryRead(t, cfg.StatePath)
			s := NewServer(p, newFakeSSH(), cfg, NullAudit())
			got, err := s.CreateWorker(context.Background(), lxcRequest())
			if tc.want == 0 {
				if err == nil || p.createCalls != 0 || !bytes.Equal(before, recoveryRead(t, cfg.StatePath)) {
					t.Fatal("refusal wrote intent or reached create", err)
				}
			} else if err != nil || got.VMID != tc.want || p.createCalls != 1 {
				t.Fatalf("allocation = %d, %v, calls %d", got.VMID, err, p.createCalls)
			}
		})
	}
}

func TestX2UnseenOccupantRefusesBeforeIntent(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.WorkerHosts = map[int]WorkerHost{3000: x2Host("worker-1")}
	f := &lxcPlatform{t: t, occupied: true}
	s := lxcServer(t, f, cfg)
	before := recoveryRead(t, cfg.StatePath)
	if _, err := s.CreateWorker(context.Background(), lxcRequest()); err == nil || len(f.writes) != 0 || !bytes.Equal(before, recoveryRead(t, cfg.StatePath)) {
		t.Fatal("occupied slot was submitted", err)
	}
}

func TestX2UsedHostRefusesCreateBeforeIntent(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.WorkerHosts = map[int]WorkerHost{3000: x2Host("worker-1")}
	p := newFakeProxmox()
	f := &attemptSSH{fakeSSH: newFakeSSH(), custody: map[string]bool{}}
	s := NewServer(p, f, cfg, NullAudit())
	ctx := context.Background()
	if _, err := s.CreateWorker(ctx, lxcRequest()); err != nil {
		t.Fatal(err)
	}
	req := attemptRequest("c1", 1, "worker-1")
	prepareBoundStart(t, s, req)
	rec, err := s.StartRun(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	rec.Status = RunStatusDone
	f.runs[rec.RunID] = rec
	f.custody[rec.RunID] = true
	if _, err = s.CollectRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err != nil {
		t.Fatal(err)
	}
	if err = s.DestroyWorker(ctx, DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}); err != nil {
		t.Fatal(err)
	}
	// Even an equivalent DNS spelling at a different VMID is the same used host.
	for _, host := range []string{"worker-1", "WORKER-1"} {
		cfg.WorkerHosts = map[int]WorkerHost{3001: x2Host(host)}
		cfg.SSHHosts = append(cfg.SSHHosts, host)
		s = NewServer(p, f, cfg, NullAudit())
		before := recoveryRead(t, cfg.StatePath)
		calls := p.createCalls
		_, err = s.CreateWorker(ctx, CreateWorkerRequest{ProfileStandard, "c2", "c2:attempt:1:create"})
		if !errors.Is(err, ErrV1Unsupported) || calls != p.createCalls || !bytes.Equal(before, recoveryRead(t, cfg.StatePath)) {
			t.Fatal("used host wrote a new intent", err)
		}
	}
}

func TestX2StartRequiresBoundCompletedCreate(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"missing", "other-card", "other-attempt", "unfinished", "foreign-worker", "foreign-host", "changed-binding", "missing-receipt", "bad-receipt", "released", "restart"} {
		t.Run(name, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.WorkerHosts = map[int]WorkerHost{3000: x2Host("worker-1"), 3001: x2Host("worker-2")}
			cfg.SSHHosts = append(cfg.SSHHosts, "worker-2")
			f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
			s := lxcServer(t, f, cfg)
			ssh := newFakeSSH()
			s.ssh = ssh
			req := attemptRequest("c1", 1, "worker-1")
			if name != "missing" {
				if name == "unfinished" {
					f.lose = "boot"
				}
				_, err := s.CreateWorker(context.Background(), lxcRequest())
				if err != nil && name != "unfinished" {
					t.Fatal(err)
				}
			}
			switch name {
			case "other-card":
				req.CardID = "c2"
				req.IdempotencyKey = "c2:attempt:1:start"
			case "other-attempt":
				req.IdempotencyKey = "c1:attempt:2:start"
			case "foreign-worker":
				req.WorkerID = 3001
			case "foreign-host":
				req.Host = "worker-2"
			case "changed-binding":
				cfg.WorkerHosts[3000] = x2Host("worker-2")
			case "missing-receipt", "bad-receipt", "released":
				unlock, err := s.lock()
				if err != nil {
					t.Fatal(err)
				}
				o := s.operations[lxcRequest().IdempotencyKey]
				if name == "missing-receipt" {
					o.Completed = nil
				} else if name == "bad-receipt" {
					o.Completed.RequestDigest = strings.Repeat("0", 64)
				} else {
					o.Released = true
				}
				if err = s.save(); err != nil {
					t.Fatal(err)
				}
				unlock()
			}
			s = NewServer(s.proxmox, ssh, cfg, NullAudit())
			before := recoveryRead(t, cfg.StatePath)
			writes := len(f.writes)
			_, err := s.StartRun(context.Background(), req)
			if name == "restart" {
				if err != nil || ssh.startCalls != 1 {
					t.Fatal("bound start after restart failed", err)
				}
			} else if err == nil || ssh.startCalls != 0 || len(f.writes) != writes || !bytes.Equal(before, recoveryRead(t, cfg.StatePath)) {
				t.Fatal("unbound start had side effects", err)
			}
		})
	}
}

func TestX2HTTPBindingMustMatchAllocation(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.WorkerHosts = map[int]WorkerHost{3000: x2Host("worker-2")}
	cfg.SSHHosts = append(cfg.SSHHosts, "worker-2")
	f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
	p := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: cfg.PVEBaseURL, Node: cfg.PVENode, Pool: PoolCodexWorkers, WorkerHosts: map[int]WorkerHost{3000: x2Host("worker-1")}, Client: &http.Client{Transport: f}})
	s := NewServer(p, newFakeSSH(), cfg, NullAudit())
	before := recoveryRead(t, cfg.StatePath)
	if _, err := s.CreateWorker(context.Background(), lxcRequest()); err == nil || len(f.writes) != 0 || !bytes.Equal(before, recoveryRead(t, cfg.StatePath)) {
		t.Fatal("inconsistent binding was submitted", err)
	}
}

func TestX2InvalidStartDoesNotRecordOtherSettlement(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	platform := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
	s := lxcServer(t, platform, cfg)
	ssh := &attemptSSH{fakeSSH: newFakeSSH(), custody: map[string]bool{}}
	s.ssh = ssh
	if _, err := s.CreateWorker(context.Background(), lxcRequest()); err != nil {
		t.Fatal(err)
	}
	req := attemptRequest("c1", 1, "worker-1")
	rec, err := s.StartRun(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	rec.Status = RunStatusDone
	ssh.runs[rec.RunID] = rec
	ssh.custody[rec.RunID] = true
	before := recoveryRead(t, cfg.StatePath)
	req.CardID = "c2"
	req.IdempotencyKey = "c2:attempt:1:start"
	if _, err := s.StartRun(context.Background(), req); err == nil || ssh.startCalls != 1 || !bytes.Equal(before, recoveryRead(t, cfg.StatePath)) {
		t.Fatal("invalid start changed settlement evidence", err)
	}
}

func TestX2ProductionStartFencePrecedesBinding(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	s := NewServer(nil, &ForcedSSH{}, cfg, NullAudit())
	before := recoveryRead(t, cfg.StatePath)
	if _, err := s.StartRun(context.Background(), attemptRequest("c1", 1, "worker-1")); !errors.Is(err, ErrUnsupportedRunContract) || !bytes.Equal(before, recoveryRead(t, cfg.StatePath)) {
		t.Fatal("production start fence changed", err)
	}
}
