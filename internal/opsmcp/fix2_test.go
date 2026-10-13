package opsmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFix2DisconnectNeverReplays(t *testing.T) {
	var posts atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"data":[]}`)
			return
		}
		io.Copy(io.Discard, r.Body)
		if posts.Add(1) == 1 {
			c, _, e := w.(http.Hijacker).Hijack()
			if e != nil {
				t.Error(e)
				return
			}
			c.Close()
			return
		}
		io.WriteString(w, `{"data":"UPID:pve-node:001:002:003:qmsnapshot:101:<user>:"}`)
	}))
	defer api.Close()
	p := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: api.URL, Node: "pve-node", Pool: PoolCodexWorkers})
	if _, e := p.ListWorkers(context.Background()); e != nil {
		t.Fatal(e)
	}
	cfg := testConfig(t)
	s := NewServer(p, newFakeSSH(), cfg, NullAudit())
	args := json.RawMessage(`{"card_id":"c1","idempotency_key":"c1:snapshot","label":"safe"}`)
	if _, e := s.CallTool(context.Background(), "snapshot_vm101", args); !errors.Is(e, ErrOutcomeUncertain) {
		t.Errorf("disconnect = %v", e)
	}
	s = NewServer(p, newFakeSSH(), cfg, NullAudit())
	if _, e := s.CallTool(context.Background(), "snapshot_vm101", args); !errors.Is(e, ErrOutcomeUncertain) {
		t.Errorf("restart = %v", e)
	}
	if posts.Load() != 1 {
		t.Errorf("wire attempts = %d", posts.Load())
	}
	b, e := os.ReadFile(cfg.StatePath)
	if e != nil {
		t.Fatal(e)
	}
	var j struct {
		Operations map[string]struct {
			Wire []struct{ Method, Path string }
		}
	}
	if json.Unmarshal(b, &j) != nil || len(j.Operations["c1:snapshot"].Wire) != 1 {
		t.Errorf("wire intent missing: %s", b)
	}
}

type closedAudit struct{}

func (closedAudit) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func TestFix2AuditFailureRemainsUnknownUntilReconcile(t *testing.T) {
	cfg := testConfig(t)
	p := newFakeProxmox()
	args := json.RawMessage(`{"profile":"standard","card_id":"c1","idempotency_key":"c1:create"}`)
	s := NewServer(p, newFakeSSH(), cfg, NewAuditLogger(closedAudit{}))
	if _, e := s.CallTool(context.Background(), "create_worker", args); !errors.Is(e, ErrOutcomeUncertain) {
		t.Fatal(e)
	}
	s = NewServer(p, newFakeSSH(), cfg, NullAudit())
	if _, e := s.CallTool(context.Background(), "create_worker", args); !errors.Is(e, ErrOutcomeUncertain) {
		t.Errorf("repeat settled audit failure: %v", e)
	}
	if _, e := s.CallTool(context.Background(), "reconcile_worker", json.RawMessage(`{"card_id":"c1","idempotency_key":"c1:create"}`)); e != nil {
		t.Fatal(e)
	}
	if _, e := s.CallTool(context.Background(), "create_worker", args); e != nil {
		t.Fatal(e)
	}
	if p.createCalls != 1 {
		t.Fatal("replayed mutation")
	}
}
func TestFix2UnsupportedStartRefusedBeforeSSH(t *testing.T) {
	cfg := testConfig(t)
	cfg.SSHHosts = []string{"pve-node"}
	marker := filepath.Join(t.TempDir(), "called")
	cfg.SSHBinary = filepath.Join(t.TempDir(), "ssh")
	os.WriteFile(cfg.SSHBinary, []byte("#!/bin/sh\ntouch "+remoteQuote(marker)+"\n"), 0700)
	ssh, e := NewSSHExecutor(cfg)
	if e != nil {
		t.Fatal(e)
	}
	s := NewServer(newFakeProxmox(), ssh, cfg, NullAudit())
	req := StartRunRequest{Host: "pve-node", Harness: HarnessCodex, Repo: "/work/example", BaseRef: "main", ObjectiveFile: "objective.md", CardID: "c1", IdempotencyKey: "c1:start"}
	_, e = s.StartRun(context.Background(), req)
	if e == nil || !strings.Contains(e.Error(), "unsupported_run_contract") {
		t.Errorf("untyped refusal: %v", e)
	}
	if _, e = os.Stat(marker); !errors.Is(e, os.ErrNotExist) {
		t.Error("SSH executed")
	}
	if _, e = os.Stat(cfg.StatePath); !errors.Is(e, os.ErrNotExist) {
		t.Error("unsupported start journaled as submitted")
	}
}

type credentialSSH struct {
	*fakeSSH
	lines []string
}

func (s credentialSSH) TailRun(context.Context, string, int) ([]string, error) {
	return append([]string(nil), s.lines...), nil
}
func TestFix2TailCredentialsRedactedBeforeBounds(t *testing.T) {
	inert := "inert-harness-credential"
	token := "inert-configured-token"
	lines := []string{"Authorization: Bearer " + inert, "Authorization: Basic " + inert, "token=" + inert, "OPENAI_API_KEY=" + inert, "AWS_SECRET_ACCESS_KEY=" + inert, "password='" + inert + "'", strings.Repeat("x", 4090) + token}
	var audit bytes.Buffer
	s := NewServer(newFakeProxmox(), credentialSSH{newFakeSSH(), lines}, testConfig(t), NewAuditLogger(&audit))
	s.SetTokenForTest(token)
	v, e := s.CallTool(context.Background(), "tail_run", json.RawMessage(`{"run_id":"r-safe","lines":20}`))
	if e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(v)
	if strings.Contains(string(b)+audit.String(), inert) || strings.Contains(string(b), "inert-config") {
		t.Fatalf("credential leaked: %s", b)
	}
}
func TestFix2VM101AuditIdentity(t *testing.T) {
	var b bytes.Buffer
	s := NewServer(newFakeProxmox(), newFakeSSH(), testConfig(t), NewAuditLogger(&b))
	calls := []struct{ name, args string }{
		{"snapshot_vm101", `{"card_id":"c1","idempotency_key":"c1:snapshot","label":"safe"}`},
		{"rollback_vm101", `{"card_id":"c1","idempotency_key":"c1:rollback","snapshot":"safe","confirm":true,"confirmation":"rollback-vm101:c1"}`},
		{"reconcile_worker", `{"card_id":"c1","idempotency_key":"c1:snapshot"}`},
		{"reconcile_worker", `{"card_id":"c1","idempotency_key":"c1:rollback"}`},
	}
	for _, c := range calls {
		b.Reset()
		if _, e := s.CallTool(context.Background(), c.name, json.RawMessage(c.args)); e != nil {
			t.Fatal(e)
		}
		var event map[string]any
		if json.Unmarshal(b.Bytes(), &event) != nil || event["vmid"] != float64(101) {
			t.Errorf("%s missing identity: %s", c.name, b.String())
		}
	}
}

func TestFix2BodylessMutationsNeverReplay(t *testing.T) {
	for _, method := range []string{http.MethodDelete, http.MethodPut, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			var attempts atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					io.WriteString(w, `{"data":[]}`)
					return
				}
				io.Copy(io.Discard, r.Body)
				if attempts.Add(1) == 1 {
					c, _, e := w.(http.Hijacker).Hijack()
					if e != nil {
						t.Error(e)
						return
					}
					c.Close()
					return
				}
				io.WriteString(w, `{"data":null}`)
			}))
			defer api.Close()
			p := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: api.URL, Node: "pve-node", Pool: PoolCodexWorkers})
			if _, e := p.ListWorkers(context.Background()); e != nil {
				t.Fatal(e)
			}
			ctx := context.WithValue(context.Background(), operationKeyContext{}, "c1:step")
			if e := p.request(ctx, method, "/mutation", nil, nil); !errors.Is(e, ErrOutcomeUncertain) {
				t.Errorf("disconnect = %v", e)
			}
			if attempts.Load() != 1 {
				t.Errorf("attempts = %d", attempts.Load())
			}
		})
	}
}

func TestFix2UncertainMutationAuditCarriesPinnedTarget(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		cfg := testConfig(t)
		p := newFakeProxmox()
		p.createErr = io.EOF
		var b bytes.Buffer
		args := json.RawMessage(`{"profile":"standard","card_id":"c1","idempotency_key":"c1:create"}`)
		for i := 0; i < 2; i++ {
			b.Reset()
			s := NewServer(p, newFakeSSH(), cfg, NewAuditLogger(&b))
			if _, e := s.CallTool(context.Background(), "create_worker", args); !errors.Is(e, ErrOutcomeUncertain) {
				t.Fatal(e)
			}
			var event map[string]any
			if json.Unmarshal(b.Bytes(), &event) != nil || event["vmid"] != float64(3000) || event["result"] != "uncertain" {
				t.Fatalf("missing pinned target: %s", b.String())
			}
		}
		if p.createCalls != 1 {
			t.Fatal("replayed")
		}
	})
	t.Run("start", func(t *testing.T) {
		cfg := testConfig(t)
		ssh := newFakeSSH()
		ssh.startErr = io.EOF
		var b bytes.Buffer
		req := StartRunRequest{Host: "worker-1", Harness: HarnessCodex, Repo: "example", BaseRef: "main", ObjectiveFile: "objective.md", CardID: "c1", IdempotencyKey: "c1:start"}
		args := json.RawMessage(`{"host":"worker-1","harness":"codex","repo":"example","base_ref":"main","objective_file":"objective.md","card_id":"c1","idempotency_key":"c1:start"}`)
		for i := 0; i < 2; i++ {
			b.Reset()
			s := NewServer(newFakeProxmox(), ssh, cfg, NewAuditLogger(&b))
			if _, e := s.CallTool(context.Background(), "start_run", args); !errors.Is(e, ErrOutcomeUncertain) {
				t.Fatal(e)
			}
			var event map[string]any
			if json.Unmarshal(b.Bytes(), &event) != nil || event["run_id"] != runIdentity(req) || event["result"] != "uncertain" {
				t.Fatalf("missing pinned target: %s", b.String())
			}
		}
		if ssh.startCalls != 1 {
			t.Fatal("replayed")
		}
	})
}

func TestFix2ReconciliationAuditFailureKeepsFence(t *testing.T) {
	cfg := testConfig(t)
	p := newFakeProxmox()
	s := NewServer(p, newFakeSSH(), cfg, NullAudit())
	if _, e := s.CallTool(context.Background(), "snapshot_vm101", json.RawMessage(`{"card_id":"c1","idempotency_key":"c1:snapshot","label":"safe"}`)); e != nil {
		t.Fatal(e)
	}
	s = NewServer(p, newFakeSSH(), cfg, NewAuditLogger(closedAudit{}))
	if _, e := s.CallTool(context.Background(), "reconcile_worker", json.RawMessage(`{"card_id":"c1","idempotency_key":"c1:snapshot"}`)); !errors.Is(e, ErrOutcomeUncertain) {
		t.Fatal(e)
	}
	s = NewServer(p, newFakeSSH(), cfg, NullAudit())
	if _, e := s.CallTool(context.Background(), "snapshot_vm101", json.RawMessage(`{"card_id":"c1","idempotency_key":"c1:snapshot","label":"safe"}`)); !errors.Is(e, ErrOutcomeUncertain) {
		t.Fatal("failed reconciliation audit cleared fence", e)
	}
}
