package opsmcp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProxmoxExactTaskReceiptAndNullWriteReply(t *testing.T) {
	t.Parallel()
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			io.WriteString(w, `{"data":null}`)
			return
		}
		io.WriteString(w, `{"data":{"upid":"UPID:pve-node:001:002:003:qmsnapshot:101:<user>:","node":"pve-node","pid":1,"pstart":2,"starttime":3,"type":"qmsnapshot","id":"101","user":"<user>","status":"stopped","exitstatus":"OK"}}`)
	}))
	defer api.Close()
	p := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: api.URL, Client: api.Client(), Node: "pve-node", Pool: PoolCodexWorkers})
	done, err := p.ObserveVM101(context.Background(), "UPID:pve-node:001:002:003:qmsnapshot:101:<user>:", "snapshot_vm101")
	if err != nil || !done {
		t.Fatal("valid PVE task not observed", done, err)
	}
	for _, receipt := range []string{"UPID:other:001:002:003:qmsnapshot:101:<user>:", "UPID:pve-node:001:002:003:qmsnapshot:210:<user>:", "UPID:pve-node:001:002:003:qmdestroy:101:<user>:"} {
		if done, err = p.ObserveVM101(context.Background(), receipt, "snapshot_vm101"); err == nil && done {
			t.Fatal("foreign task settled")
		}
	}
	if err = p.requestResult(context.Background(), http.MethodPut, "/nodes/pve-node/lxc/3000/config", nil, nil, true); err != nil {
		t.Fatal("normal null write result rejected", err)
	}
}

func TestProxmoxWorkerLifecycleWithLocalAPI(t *testing.T) {
	t.Parallel()
	f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
	s := lxcServer(t, f, testConfig(t))
	ctx := context.Background()
	g, err := s.CreateWorker(ctx, lxcRequest())
	if err != nil || g.VMID != 3000 || g.Status != WorkerStatusRunning {
		t.Fatal(g, err)
	}
	if _, err = s.ListWorkers(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CreateWorker(ctx, lxcRequest()); err != nil || len(f.writes) != 3 {
		t.Fatal("creation replayed", f.writes, err)
	}
	unitCustody(t, s)
	for i := 0; i < 2; i++ {
		if err = s.DestroyWorker(ctx, DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.writes) != 4 || f.writes[3] != "destroy" {
		t.Fatal("destruction replayed", f.writes)
	}
}
