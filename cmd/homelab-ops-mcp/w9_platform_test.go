//go:build linux

package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp"
	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp/testfixture"
)

var w9HostKey = func() string {
	_, encoded, _ := strings.Cut(testfixture.PublicKey(0), " ")
	wire, _ := base64.StdEncoding.DecodeString(encoded)
	digest := sha256.Sum256(wire)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(digest[:])
}()

type w9Guest struct {
	metadata        string
	card, key       string
	tagged, running bool
}

// This fake implements HTTP response shapes, not ProxmoxAPI. Requests still
// cross the actual HTTPS-only adapter and its W6 task receipt validation.
// Its state survives reconstruction of every ops/transport client.
type w9Platform struct {
	t         *testing.T
	mu        sync.Mutex
	guests    map[int]*w9Guest
	tasks     map[string]map[string]any
	writes    []string
	lose      string
	statePath string
}

func (p *w9Platform) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	reply := func(code int, data any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}
	bad := func() { p.t.Errorf("unexpected fake PVE request: %s %s", r.Method, r.URL.Path); reply(400, nil) }
	if !strings.HasPrefix(r.URL.Path, "/api2/json/") {
		bad()
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	if r.Method == "GET" {
		switch {
		case path == "/cluster/resources" && r.URL.RawQuery == "type=vm":
			rows := []any{}
			for _, id := range []int{3000, 3001} {
				if p.guests[id] != nil {
					rows = append(rows, map[string]any{"vmid": id, "node": "pve-node", "pool": "codex-workers", "type": "lxc"})
				}
			}
			reply(200, rows)
		case path == "/pools/codex-workers" && r.URL.RawQuery == "":
			rows := []any{}
			for _, id := range []int{3000, 3001} {
				if p.guests[id] != nil {
					rows = append(rows, map[string]any{"vmid": id, "node": "pve-node", "type": "lxc"})
				}
			}
			reply(200, map[string]any{"members": rows})
		case p.tasks[path] != nil && r.URL.RawQuery == "":
			reply(200, p.tasks[path])
		default:
			parts := strings.Split(strings.TrimPrefix(path, "/nodes/pve-node/lxc/"), "/")
			if !strings.HasPrefix(path, "/nodes/pve-node/lxc/") || len(parts) < 2 || r.URL.RawQuery != "" {
				bad()
				return
			}
			id, _ := strconv.Atoi(parts[0])
			g := p.guests[id]
			if g == nil {
				reply(404, nil)
				return
			}
			switch strings.Join(parts[1:], "/") {
			case "config":
				tags := ""
				if g.tagged {
					tags = "codex-worker;card-" + g.card
				}
				reply(200, map[string]any{"tags": tags, "description": g.metadata})
			case "status/current":
				status := "stopped"
				if g.running {
					status = "running"
				}
				reply(200, map[string]any{"vmid": id, "status": status})
			default:
				bad()
			}
		}
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 8193))
	form, parseErr := url.ParseQuery(string(body))
	if err != nil || parseErr != nil || len(body) > 8192 || r.URL.RawQuery != "" {
		bad()
		return
	}
	key := r.Header.Get("Idempotency-Key")
	keys := strings.Split(key, ":")
	if len(keys) != 4 || keys[1] != "attempt" {
		bad()
		return
	}
	id, step, kind, taskID := 0, "", "", ""
	switch {
	case path == "/nodes/pve-node/lxc/3900/clone" && r.Method == "POST":
		id, _ = strconv.Atoi(form.Get("newid"))
		step, kind, taskID = "clone", "vzclone", "3900"
		var meta struct {
			CardID, Profile, Key string
			VMID, Template       int
			Binding              opsmcp.WorkerBinding
		}
		if json.Unmarshal([]byte(form.Get("description")), &meta) != nil || meta.CardID != keys[0] || meta.Key != key || meta.VMID != id || meta.Template != 3900 || meta.Profile != "standard" || meta.Binding != (opsmcp.WorkerBinding{Kind: "lxc", Node: "pve-node", Host: fmt.Sprintf("worker-%d.example.invalid", id), HostKey: w9HostKey}) {
			bad()
			return
		}
		expected := url.Values{"newid": {strconv.Itoa(id)}, "full": {"1"}, "pool": {"codex-workers"}, "hostname": {"worker-" + keys[0]}, "description": {form.Get("description")}}
		if !reflect.DeepEqual(form, expected) || (id != 3000 && id != 3001) || p.guests[id] != nil || keys[3] != "create" {
			bad()
			return
		}
		p.guests[id] = &w9Guest{metadata: form.Get("description"), card: keys[0], key: key}
	default:
		parts := strings.Split(strings.TrimPrefix(path, "/nodes/pve-node/lxc/"), "/")
		if !strings.HasPrefix(path, "/nodes/pve-node/lxc/") {
			bad()
			return
		}
		id, _ = strconv.Atoi(parts[0])
		g := p.guests[id]
		if g == nil || (id != 3000 && id != 3001) {
			bad()
			return
		}
		switch {
		case len(parts) == 2 && parts[1] == "config" && r.Method == "PUT":
			if key != g.key || g.tagged || !reflect.DeepEqual(form, url.Values{"tags": {"codex-worker;card-" + g.card}, "description": {g.metadata}}) {
				bad()
				return
			}
			step = "config"
			g.tagged = true
		case len(parts) == 3 && parts[1] == "status" && parts[2] == "start" && r.Method == "POST":
			if key != g.key || !g.tagged || g.running || len(form) != 0 {
				bad()
				return
			}
			step, kind, taskID = "boot", "vzstart", strconv.Itoa(id)
			g.running = true
		case len(parts) == 1 && r.Method == "DELETE":
			if key != strings.TrimSuffix(g.key, "create")+"destroy" || len(form) != 0 {
				bad()
				return
			}
			step, kind, taskID = "destroy", "vzdestroy", strconv.Itoa(id)
			delete(p.guests, id)
		default:
			bad()
			return
		}
	}
	// Inspect the real persisted intent before acknowledging any effect.
	j := w9Journal(p.t, p.statePath)
	op := j.Operations[key]
	if op == nil || !op.Unknown || len(op.Wire) == 0 {
		p.t.Error("PVE effect without durable original-key wire intent")
	}
	p.writes = append(p.writes, step)
	if kind == "" {
		reply(200, nil)
		return
	}
	receipt := fmt.Sprintf("UPID:pve-node:001:002:%03X:%s:%s:<user>:", len(p.writes)+2, kind, taskID)
	p.tasks["/nodes/pve-node/tasks/"+receipt+"/status"] = map[string]any{"upid": receipt, "node": "pve-node", "pid": 1, "pstart": 2, "starttime": len(p.writes) + 2, "type": kind, "id": taskID, "user": "<user>", "status": "stopped", "exitstatus": "OK"}
	reply(200, receipt)
}

type w9RoundTripper func(*http.Request) (*http.Response, error)

func (f w9RoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (p *w9Platform) client(t *testing.T, loopback bool) (string, *http.Client) {
	t.Helper()
	var transport http.RoundTripper
	base := "https://pve-node.example.invalid"
	if loopback {
		// Probe explicitly: httptest.NewTLSServer panics rather than skips when a
		// sandbox forbids loopback. The recorder matrix below needs no sockets.
		listener, err := net.Listen("tcp", "127.0.0.1:0") // synthetic loopback fixture
		if err != nil {
			t.Skipf("W9 TLS httptest unavailable: %v (recorder matrix runs separately)", err)
		}
		server := httptest.NewUnstartedServer(p)
		_ = server.Listener.Close()
		server.Listener = listener
		server.StartTLS()
		t.Cleanup(server.Close)
		transport, base = server.Client().Transport, server.URL
	} else {
		transport = w9RoundTripper(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, r)
			response := rec.Result()
			response.Request = r
			return response, nil
		})
	}
	return base, &http.Client{Transport: w9RoundTripper(func(r *http.Request) (*http.Response, error) {
		response, err := transport.RoundTrip(r)
		p.mu.Lock()
		defer p.mu.Unlock()
		if err == nil && r.Method != "GET" && len(p.writes) > 0 && p.writes[len(p.writes)-1] == p.lose {
			_ = response.Body.Close()
			p.lose = ""
			return nil, io.ErrUnexpectedEOF
		}
		return response, err
	})}
}
