package sessionruntime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMutationKindsHaveExactlyOneLeafWithoutPolling(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"clone", "config", "start", "stop", "destroy", "move", "attach"} {
		t.Run(kind, func(t *testing.T) {
			var methods, paths []string
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				methods = append(methods, r.Method)
				paths = append(paths, r.URL.Path)
				if r.Method == "GET" {
					switch {
					case strings.Contains(r.URL.Path, "/3900/config"):
						fmt.Fprint(w, `{"data":{"template":1}}`)
					case kind == "attach":
						fmt.Fprint(w, `{"data":{"digest":"fixture-digest","unused0":"pool:subvol-4001-disk-1"}}`)
					case kind == "destroy" || kind == "move" && strings.Contains(r.URL.Path, "/4001/config"):
						fmt.Fprint(w, `{"data":{"digest":"source-digest","mp0":"pool:subvol-4001-disk-1,mp=/workspace,backup=1"}}`)
					default:
						fmt.Fprint(w, `{"data":{"digest":"fixture-digest","net0":"name=eth0,bridge=vmbr0,ip=dhcp,link_down=1"}}`)
					}
					return
				}
				if err := r.ParseForm(); err != nil {
					t.Fatal(err)
				}
				if kind == "config" && (r.Form.Get("onboot") != "0" || r.Form.Get("cmode") != "shell" || !strings.Contains(r.Form.Get("net0"), "link_down=1")) {
					t.Error("config lost isolation")
				}
				if kind == "move" && (r.Form.Get("digest") != "source-digest" || r.Form.Get("target-digest") != "fixture-digest") {
					t.Error("move lost digest guards")
				}
				if kind == "attach" && (r.Form.Get("digest") != "fixture-digest" || r.Form.Get("mp0") != "pool:subvol-4001-disk-1,mp=/workspace,backup=1") {
					t.Error("attach lost exact volume/digest")
				}
				if kind == "destroy" && (r.URL.Query().Get("destroy-unreferenced-disks") != "0" || r.ContentLength > 0) {
					t.Error("destroy options/body unsafe")
				}
				if kind == "config" || kind == "attach" {
					fmt.Fprint(w, `{"data":null}`)
				} else {
					fmt.Fprint(w, `{"data":"UPID:pve-node:001:002:003:task:4001:root@pam!unit:"}`)
				}
			}))
			defer s.Close()
			r, _ := NewProxmoxRuntime(ProxmoxConfig{BaseURL: s.URL, Node: "pve-node", Token: "root@pam!unit=" + "fixture-secret"})
			request := MutationRequest{Kind: kind, VMID: 4001, SourceVMID: 4001, TargetVMID: 4002, VolumeID: "pool:subvol-4001-disk-1", DiscardWorkspace: "pool:subvol-4001-disk-1", Clone: RuntimeRequest{VMID: 4001, TemplateVMID: 3900, SystemStorage: SessionSystemStorage, WorkspaceStorage: "pool", WorkspaceSizeGiB: 32, SessionID: "fixture-session", EpochID: "fixture-epoch", Generation: "fixture-generation", Hostname: "fixture-host"}}
			if kind == "move" {
				request.VMID = 4002
			}
			got, err := r.SubmitMutation(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			wantKind := MutationTaskAccepted
			if kind == "config" || kind == "attach" {
				wantKind = MutationSynchronousSucceeded
			}
			if got.Kind != wantKind {
				t.Fatalf("result=%+v", got)
			}
			mutations := 0
			for i, method := range methods {
				if method != "GET" {
					mutations++
					if i != len(methods)-1 {
						t.Fatalf("submission performed read/poll after mutation: %v %v", methods, paths)
					}
				}
			}
			if mutations != 1 {
				t.Fatalf("mutations=%d requests=%v %v", mutations, methods, paths)
			}
		})
	}
}

func TestMutationPreflight4xxNeverBecomesLeafRejection(t *testing.T) {
	t.Parallel()
	calls := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "GET" {
			t.Error("mutation sent despite failed preflight")
		}
		w.WriteHeader(403)
		fmt.Fprint(w, `{"errors":{}}`)
	}))
	defer s.Close()
	r, _ := NewProxmoxRuntime(ProxmoxConfig{BaseURL: s.URL, Node: "pve-node", Token: "root@pam!unit=" + "fixture-secret"})
	got, err := r.SubmitMutation(context.Background(), MutationRequest{Kind: "destroy", VMID: 4001})
	if err == nil || got.Kind != MutationAmbiguous || calls != 1 {
		t.Fatalf("preflight forged S0: %+v %v calls=%d", got, err, calls)
	}
}

func TestMutationSubmitOneRequestAndStrictEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		body    string
		code    int
		kind    MutationSubmissionKind
		wantErr bool
	}{
		{`{"data":"UPID:pve-node:001:002:003:vzstart:4001:root@pam!unit:"}`, 200, MutationTaskAccepted, false},
		{`{"data":null}`, 200, MutationAmbiguous, true},
		{`{}`, 200, MutationAmbiguous, true},
		{`{"data":"bad"}`, 200, MutationAmbiguous, true},
		{`{"data":"UPID:other:001:002:003:vzstart:4001:root@pam!unit:"}`, 200, MutationAmbiguous, true},
		{`{"data":"UPID:pve-node:001:002:003:vzstart:4001:root@pam!unit:"} trailing`, 200, MutationAmbiguous, true},
		{`{"errors":{"vmid":"denied"}}`, 403, MutationSynchronousRejected, false},
		{`{}`, 500, MutationAmbiguous, true},
	} {
		t.Run(fmt.Sprintf("%d/%s", tc.code, tc.body), func(t *testing.T) {
			calls := 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != "POST" || r.URL.Path != "/api2/json/nodes/pve-node/lxc/4001/status/start" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(tc.code)
				fmt.Fprint(w, tc.body)
			}))
			defer s.Close()
			r, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: s.URL, Node: "pve-node", Token: "root@pam!unit=" + "fixture-secret"})
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.SubmitMutation(context.Background(), MutationRequest{Kind: "start", VMID: 4001})
			if (err != nil) != tc.wantErr || got.Kind != tc.kind || calls != 1 {
				t.Fatalf("submission=%+v err=%v calls=%d", got, err, calls)
			}
		})
	}
}

func TestMutationObservationRequiresExplicitExitStatus(t *testing.T) {
	t.Parallel()
	upid := "UPID:pve-node:001:002:003:vzstart:4001:test@pve!unit:"
	for _, tc := range []struct {
		body     string
		complete bool
	}{
		{`{"data":{"status":"stopped","exitstatus":"OK"}}`, true},
		{`{"data":{"status":"stopped"}}`, false},
		{`{"data":{"status":"running","exitstatus":"OK"}}`, false},
	} {
		t.Run(tc.body, func(t *testing.T) {
			calls := 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != "GET" {
					t.Error("observation sent mutation")
				}
				body := strings.Replace(tc.body, `"data":{`, `"data":{"upid":"`+upid+`","node":"pve-node","type":"vzstart","id":"4001","user":"test@pve","tokenid":"unit",`, 1)
				fmt.Fprint(w, body)
			}))
			defer s.Close()
			r, _ := NewProxmoxRuntime(ProxmoxConfig{BaseURL: s.URL, Node: "pve-node", Token: "test@pve!unit=" + "fixture-secret"})
			got, err := r.ObserveMutationTask(context.Background(), upid)
			if err != nil || got.Complete != tc.complete || got.UPID != upid || got.Node != "pve-node" || calls != 1 {
				t.Fatalf("observation=%+v err=%v calls=%d", got, err, calls)
			}
		})
	}
}
