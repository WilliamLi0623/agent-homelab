package opsmcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProxmoxExactTaskReceiptAndNullWriteReply(t *testing.T) {
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			io.WriteString(w, `{"data":null}`)
			return
		}
		io.WriteString(w, `{"data":{"status":"stopped","exitstatus":"OK"}}`)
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
	if err = p.request(context.Background(), http.MethodPut, "/nodes/pve-node/qemu/3000/config", nil, nil); err != nil {
		t.Fatal("normal null write result rejected", err)
	}
}

func TestProxmoxWorkerLifecycleWithLocalAPI(t *testing.T) {
	guest := false
	tags := false
	submissions := 0
	metadata := `{"CardID":"c1","Profile":"standard","Key":"c1:attempt:1:create"}`
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			if r.Header.Get("Idempotency-Key") == "" {
				t.Error("mutation key not forwarded")
			}
			submissions++
		}
		switch {
		case r.URL.Path == "/api2/json/cluster/resources":
			if guest {
				io.WriteString(w, `{"data":[{"vmid":3000,"pool":"codex-workers","node":"pve-node","type":"qemu"}]}`)
			} else {
				io.WriteString(w, `{"data":[]}`)
			}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/clone"):
			guest = true
			io.WriteString(w, `{"data":"UPID:pve-node:001:002:003:qmclone:3900:<user>:"}`)
		case strings.Contains(r.URL.Path, "/tasks/"):
			io.WriteString(w, `{"data":{"status":"stopped","exitstatus":"OK"}}`)
		case r.Method == http.MethodPut:
			tags = true
			io.WriteString(w, `{"data":null}`)
		case r.Method == http.MethodDelete:
			guest = false
			io.WriteString(w, `{"data":"UPID:pve-node:001:002:003:qmdestroy:3000:<user>:"}`)
		case strings.HasSuffix(r.URL.Path, "/config"):
			if !guest {
				w.WriteHeader(404)
				return
			}
			tag := ""
			if tags {
				tag = "codex-worker;card-c1"
			}
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"tags": tag, "description": metadata}})
		case strings.HasSuffix(r.URL.Path, "/status/current"):
			io.WriteString(w, `{"data":{"vmid":3000,"status":"stopped"}}`)
		case r.URL.Path == "/api2/json/pools/codex-workers":
			io.WriteString(w, `{"data":{"members":[{"vmid":3000,"node":"pve-node","type":"qemu"}]}}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer api.Close()
	p := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: api.URL, Client: api.Client(), Node: "pve-node", Pool: PoolCodexWorkers})
	s := NewServer(p, newFakeSSH(), testConfig(t), NullAudit())
	ctx := context.Background()
	req := CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"}
	g, err := s.CreateWorker(ctx, req)
	if err != nil || g.VMID != 3000 {
		t.Fatal(g, err)
	}
	if _, err = s.CreateWorker(ctx, req); err != nil {
		t.Fatal(err)
	}
	if submissions != 2 {
		t.Fatal("creation replayed", submissions)
	}
	if err = s.DestroyWorker(ctx, DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}); err != nil {
		t.Fatal(err)
	}
	if err = s.DestroyWorker(ctx, DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}); err != nil {
		t.Fatal(err)
	}
	if submissions != 3 {
		t.Fatal("destruction replayed", submissions)
	}
}
