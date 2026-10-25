package opsmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

// Legacy unit adapters do not implement the per-step HTTP lifecycle. Give run
// tests explicit synthetic W4/W6 creation evidence; real lifecycle tests use
// the socket-free HTTP platform and its original task observations instead.
func prepareBoundStart(t *testing.T, s *Server, r StartRunRequest) {
	t.Helper()
	attempt, err := parseStepKey(r.CardID, r.IdempotencyKey, "start")
	if err != nil {
		t.Fatal(err)
	}
	key := stepKey(r.CardID, attempt, "create")
	unlock, err := s.lock()
	if err != nil {
		t.Fatal(err)
	}
	existing := s.operations[key]
	started := s.operations[r.IdempotencyKey] != nil
	unlock()
	if started {
		return
	}
	if existing == nil {
		if _, err = s.CreateWorker(context.Background(), CreateWorkerRequest{ProfileStandard, r.CardID, key}); err != nil {
			t.Fatal("prepare create:", err)
		}
	}
	unlock, err = s.lock()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	o := s.operations[key]
	if o == nil || o.Unknown || o.Completed == nil || o.VMID != r.WorkerID {
		t.Fatal("prepare requires completed matching worker")
	}
	if o.Creation != nil {
		return
	}
	binding := s.config.WorkerHosts[r.WorkerID]
	if binding.Host != r.Host {
		t.Fatal("fixture request differs from slot binding")
	}
	c := &workerCreation{Request: CreateWorkerRequest{o.Profile, o.Card, o.Key}, VMID: o.VMID, Template: 3900, Binding: WorkerBinding{Kind: "lxc", Node: "pve-node", Host: binding.Host, HostKey: binding.HostKey}}
	if o.Profile == ProfileLarge {
		c.Template = 3901
	}
	c.Clone = creationStep{Intent: true, Observed: true, Receipt: fmt.Sprintf("UPID:pve-node:001:002:003:vzclone:%d:<user>:", c.Template)}
	c.Config = creationStep{Intent: true, Observed: true, Receipt: "ack"}
	c.Boot = creationStep{Intent: true, Observed: true, Receipt: fmt.Sprintf("UPID:pve-node:001:002:004:vzstart:%d:<user>:", c.VMID)}
	o.Creation = c
	o.Worker.Kind, o.Worker.Node, o.Worker.Host, o.Worker.HostKey = c.Binding.Kind, c.Binding.Node, c.Binding.Host, c.Binding.HostKey
	o.Completed.Result, err = json.Marshal(o.Worker)
	if err != nil {
		t.Fatal(err)
	}
	binder, ok := s.proxmox.(interface{ bindGuest(int, WorkerBinding) })
	if !ok {
		t.Fatal("fixture cannot bind guest")
	}
	binder.bindGuest(o.VMID, c.Binding)
	if err = s.save(); err != nil {
		t.Fatal(err)
	}
}
func (f *fakeProxmox) bindGuest(id int, b WorkerBinding) {
	g := f.guests[id]
	g.Binding = b
	f.guests[id] = g
}
