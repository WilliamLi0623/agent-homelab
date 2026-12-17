package sessionruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func TestProxmoxRuntimeCannotClaimCodexReadinessWithoutBootstrap(t *testing.T) {
	t.Parallel()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		t.Errorf("unimplemented readiness must not issue bootstrap mutations: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}))
	defer server.Close()
	runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "token", Client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	err = runtime.CheckReady(context.Background(), store.SessionRuntimeBinding{VMID: 4000, SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if !errors.Is(err, ErrRuntimeNotReady) || requests != 0 {
		t.Fatalf("CheckReady() error=%v requests=%d; Codex bootstrap is not yet verified", err, requests)
	}
}

func TestTermproxyClientFramesUseByteLengthsAndExactControlFormat(t *testing.T) {
	t.Parallel()
	text, err := encodeTermproxyInput("pwd\n")
	if err != nil || string(text) != "0:4:pwd\n" {
		t.Fatalf("encodeTermproxyInput(ASCII) = %q, %v", text, err)
	}

	unicode, err := encodeTermproxyInput("目录\n")
	if err != nil || string(unicode) != "0:7:目录\n" {
		t.Fatalf("encodeTermproxyInput(Unicode) = %q, %v; want UTF-8 byte length 7", unicode, err)
	}

	resize, err := encodeTermproxyResize(120, 40)
	if err != nil || string(resize) != "1:120:40:" {
		t.Fatalf("encodeTermproxyResize() = %q, %v", resize, err)
	}
	if got := string(termproxyPingFrame()); got != "2" {
		t.Fatalf("termproxyPingFrame() = %q, want 2", got)
	}
}

func TestTermproxyResizeRejectsNonPositiveDimensions(t *testing.T) {
	t.Parallel()
	for _, dimensions := range [][2]int{{0, 24}, {80, 0}, {-1, 24}, {80, -1}} {
		if _, err := encodeTermproxyResize(dimensions[0], dimensions[1]); err == nil {
			t.Errorf("encodeTermproxyResize(%d,%d) unexpectedly succeeded", dimensions[0], dimensions[1])
		}
	}
}

func TestProxmoxCloneUsesSessionRangeSSDAndDHCP(t *testing.T) {
	t.Parallel()
	var cloneForm url.Values
	var dhcpForm url.Values
	workspaceAttached := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "PVEAPIToken=test-token" {
			t.Errorf("Authorization = %q, want configured API token", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api2/json/nodes/pve-node/lxc/3900/config":
			_, _ = w.Write([]byte(`{"data":{"template":1}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api2/json/nodes/pve-node/lxc/3900/clone":
			if err := r.ParseForm(); err != nil {
				t.Errorf("ParseForm: %v", err)
			}
			cloneForm = r.Form
			_, _ = w.Write([]byte(`{"data":"UPID:node:task"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api2/json/nodes/pve-node/tasks/UPID:node:task/status":
			_, _ = w.Write([]byte(`{"data":{"status":"stopped","exitstatus":"OK"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api2/json/nodes/pve-node/lxc/4000/config":
			if workspaceAttached {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"net0": dhcpForm.Get("net0"), "cmode": dhcpForm.Get("cmode"), "onboot": 0, "mp0": "pool:subvol-4000-disk-1,mp=/workspace,backup=1"}})
			} else {
				_, _ = w.Write([]byte(`{"data":{"net0":"name=eth0,bridge=vmbr0,ip=192.0.2.20/24,tag=20"}}`))
			}
		case r.Method == http.MethodPut && r.URL.Path == "/api2/json/nodes/pve-node/lxc/4000/config":
			if err := r.ParseForm(); err != nil {
				t.Errorf("ParseForm: %v", err)
			}
			dhcpForm = r.Form
			if r.Form.Get("mp0") != "pool:32,mp=/workspace,backup=1" {
				t.Errorf("mp0 = %q, want workspace volume allocation on pool", r.Form.Get("mp0"))
			}
			workspaceAttached = true
			_, _ = w.Write([]byte(`{"data":null}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "PVEAPIToken=test-token", Client: server.Client()})
	if err != nil {
		t.Fatalf("NewProxmoxRuntime() error = %v", err)
	}
	workspaceVolumeID, err := runtime.Clone(context.Background(), RuntimeRequest{VMID: 4000, SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1", TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32, Hostname: "codex-session-123"})
	if err != nil {
		t.Fatalf("Clone() error = %v", err)
	}
	if workspaceVolumeID != "pool:subvol-4000-disk-1" {
		t.Fatalf("Clone() workspace volume = %q", workspaceVolumeID)
	}
	if cloneForm.Get("newid") != "4000" || cloneForm.Get("storage") != "local" || cloneForm.Get("full") != "1" || cloneForm.Get("hostname") != "codex-session-123" {
		t.Fatalf("clone form = %v, want dedicated VMID and SSD root storage", cloneForm)
	}
	if cloneForm.Get("pool") != "codex-sessions" {
		t.Fatalf("clone pool = %q, want dedicated Session pool codex-sessions", cloneForm.Get("pool"))
	}
	if !strings.HasPrefix(cloneForm.Get("description"), "codex-session:v1:") {
		t.Fatalf("clone ownership metadata = %q", cloneForm.Get("description"))
	}
	if dhcpForm.Get("net0") != "name=eth0,bridge=vmbr0,ip=dhcp,tag=20,link_down=1" {
		t.Fatalf("DHCP network config = %q", dhcpForm.Get("net0"))
	}
	if dhcpForm.Get("onboot") != "0" || dhcpForm.Get("cmode") != "shell" {
		t.Fatalf("unsafe bootstrap startup/console config: %v", dhcpForm)
	}
}

func TestSessionOwnershipAcceptsOnlyOneTerminalPVELineEnding(t *testing.T) {
	t.Parallel()
	encoded, err := encodeOwnership(sessionOwnership{Version: 1, SessionID: "s", EpochID: "e", Generation: "g"})
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "\n", "\r\n"} {
		var owner sessionOwnership
		if err := decodeOwnership(encoded+suffix, &owner); err != nil || owner.SessionID != "s" {
			t.Errorf("PVE suffix %q: owner=%+v error=%v", suffix, owner, err)
		}
	}
	for _, description := range []string{" " + encoded, encoded + " ", encoded + "\n\n", encoded + "\r", encoded[:20] + "\n" + encoded[20:], encoded + "\nother"} {
		var owner sessionOwnership
		if err := decodeOwnership(description, &owner); err == nil {
			t.Errorf("accepted malformed description %q", description)
		}
	}
}

func TestDHCPBootstrapFencesExistingAndAdditionalInterfaces(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ input, want string }{
		{"name=eth0,ip=10.0.0.1/24,link_down=0,tag=20", "name=eth0,ip=dhcp,link_down=1,tag=20"}, // hygiene:allow-synthetic: private guest address response
		{"name=eth1,bridge=vmbr0", "name=eth1,bridge=vmbr0,ip=dhcp,link_down=1"},
	} {
		if got := withDHCP(test.input); got != test.want {
			t.Errorf("network %q: got %q want %q", test.input, got, test.want)
		}
	}
}

func TestBootstrapIsolationReadbackFailureIsUnknownAndNeverReplayed(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"net0", "cmode", "onboot", "unobserved-interface", "read-error"} {
		t.Run(fault, func(t *testing.T) {
			puts := 0
			config := map[string]any{"net0": "name=eth0,bridge=vmbr0,ip=dhcp", "net1": "name=eth1,bridge=vmbr0,link_down=0"}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api2/json/nodes/pve-node/lxc/4001/config" {
					t.Errorf("unexpected path %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				if r.Method == http.MethodPut {
					puts++
					if err := r.ParseForm(); err != nil {
						t.Error(err)
					}
					if r.Form.Get("net1") != "name=eth1,bridge=vmbr0,link_down=1,ip=dhcp" {
						t.Errorf("second NIC not fenced: %v", r.Form)
					}
					config["net0"], config["net1"], config["cmode"], config["onboot"] = r.Form.Get("net0"), r.Form.Get("net1"), r.Form.Get("cmode"), 0
					config["mp0"] = "pool:subvol-4001-disk-1,mp=/workspace,backup=1"
					switch fault {
					case "onboot":
						config["onboot"] = 1
					case "net0":
						config["net0"] = "name=eth0,bridge=vmbr0,ip=dhcp,link_down=0"
					case "cmode":
						config["cmode"] = "tty"
					case "unobserved-interface":
						config["net2"] = "name=eth2,bridge=vmbr0,ip=dhcp,link_down=0"
					}
					_, _ = w.Write([]byte(`{"data":null}`))
					return
				}
				if puts > 0 && fault == "read-error" {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": config})
			}))
			defer server.Close()
			runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "token", Client: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			err = runtime.configureNetworkAndWorkspace(context.Background(), RuntimeRequest{VMID: 4001, WorkspaceStorage: "pool", WorkspaceSizeGiB: 8})
			if !errors.Is(err, ErrOutcomeUnknown) || puts != 1 {
				t.Fatalf("error=%v puts=%d; want UNKNOWN without mutation replay", err, puts)
			}
		})
	}
}

func TestProxmoxTargetAvailabilityAndRuntimeRangeAreIsolated(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api2/json/cluster/nextid" || r.URL.Query().Get("vmid") != "4000" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"errors":{"vmid":"VM 4000 already exists"}}`))
	}))
	defer server.Close()
	runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "token", Client: server.Client()})
	if err != nil {
		t.Fatalf("NewProxmoxRuntime() error = %v", err)
	}
	if available, err := runtime.TargetAvailable(context.Background(), 4000); err != nil || available {
		t.Fatalf("TargetAvailable(4000) = %v, %v; want occupied", available, err)
	}
	if _, err := runtime.TargetAvailable(context.Background(), 3010); err == nil {
		t.Fatal("worker VMID was accepted by Session runtime adapter")
	}
}

func TestProxmoxRuntimeRejectsInsecureRemoteHTTP(t *testing.T) {
	t.Parallel()
	if _, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: "http://pve.example.invalid:8006", Node: "pve-node", Token: "secret"}); err == nil {
		t.Fatal("Proxmox API token would be sent to a non-loopback HTTP endpoint")
	}
}

func TestProxmoxCloneRequiresConfiguredSourceToBeATemplate(t *testing.T) {
	t.Parallel()
	cloneCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api2/json/nodes/pve-node/lxc/3900/config" {
			_, _ = w.Write([]byte(`{"data":{"template":0}}`))
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api2/json/nodes/pve-node/lxc/3900/clone" {
			cloneCalls++
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}))
	defer server.Close()
	runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "token", Client: server.Client()})
	if err != nil {
		t.Fatalf("NewProxmoxRuntime() error = %v", err)
	}
	_, err = runtime.Clone(context.Background(), RuntimeRequest{VMID: 4000, SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1", TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32, Hostname: "codex-session-123"})
	if err == nil {
		t.Fatal("Clone() succeeded from a non-template LXC")
	}
	if cloneCalls != 0 {
		t.Fatalf("clone API calls = %d, want zero for a non-template source", cloneCalls)
	}
}

// A Session token's VM.Audit comes from pool membership, so a destroyed guest
// answers 403 (observed on PVE 9.2.21 after destroying LXC4002).
// Authorization failure alone never implies absence; only the global nextid
// check proving the VMID free does.
func TestObserveTreatsAuthorizationFailureAsMissingOnlyWhenVMIDIsGloballyFree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		nextid    func(http.ResponseWriter)
		wantState RuntimeState
		wantErr   bool
	}{
		{name: "VMID globally free", nextid: func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"data":"4002"}`)) }, wantState: RuntimeMissing},
		{name: "VMID still occupied", nextid: func(w http.ResponseWriter) {
			http.Error(w, `{"data":null,"errors":{"vmid":"VM 4002 already exists"}}`, http.StatusBadRequest)
		}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api2/json/nodes/pve-node/lxc/4002/status/current":
					http.Error(w, `{"message":"Permission check failed (/vms/4002, VM.Audit)
","data":null}`, http.StatusForbidden)
				case "/api2/json/cluster/nextid":
					tc.nextid(w)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "token", Client: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			state, err := runtime.Observe(context.Background(), 4002)
			if tc.wantErr != (err != nil) || (!tc.wantErr && state != tc.wantState) || (tc.wantErr && state == RuntimeMissing) {
				t.Fatalf("Observe() = %s, %v; want %s (error %t)", state, err, tc.wantState, tc.wantErr)
			}
		})
	}
}

func TestProxmoxDeleteUsesDELETEAndIdentityRequiresExactOwnership(t *testing.T) {
	t.Parallel()
	deleteMethod := ""
	unprivileged := 0
	const vmid = 4001
	owner, err := encodeOwnership(sessionOwnership{Version: 1, SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if err != nil {
		t.Fatalf("encodeOwnership() error = %v", err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api2/json/nodes/pve-node/lxc/4001/config" && r.Method == http.MethodGet:
			data, _ := json.Marshal(map[string]any{"data": map[string]any{"vmid": vmid, "hostname": sessionHostname("session-a", "epoch-a", "gen-1"), "description": owner, "unprivileged": unprivileged, "rootfs": "local:4001/vm-4001-disk-0.raw,size=8G"}})
			_, _ = w.Write(data)
		case r.URL.Path == "/api2/json/nodes/pve-node/lxc/4001" && r.Method == http.MethodDelete:
			deleteMethod = r.Method
			_, _ = w.Write([]byte(`{"data":"UPID:node:delete"}`))
		case r.URL.Path == "/api2/json/nodes/pve-node/tasks/UPID:node:delete/status":
			_, _ = w.Write([]byte(`{"data":{"status":"stopped","exitstatus":"OK"}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "token", Client: server.Client()})
	if err != nil {
		t.Fatalf("NewProxmoxRuntime() error = %v", err)
	}
	binding := store.SessionRuntimeBinding{VMID: vmid, SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}
	if err := runtime.VerifyIdentity(context.Background(), binding); err != nil {
		t.Fatalf("VerifyIdentity() error = %v", err)
	}
	unprivileged = 1
	if err := runtime.VerifyIdentity(context.Background(), binding); err == nil {
		t.Fatal("VerifyIdentity() accepted unprivileged Session LXC")
	}
	unprivileged = 0
	if err := runtime.Delete(context.Background(), vmid, ""); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if deleteMethod != http.MethodDelete {
		t.Fatalf("delete HTTP method = %q", deleteMethod)
	}
	if err := runtime.VerifyIdentity(context.Background(), store.SessionRuntimeBinding{VMID: vmid, SessionID: "other-session", EpochID: "epoch-a", Generation: "gen-1"}); err == nil {
		t.Fatal("VerifyIdentity() accepted mismatched Session owner")
	}
}

func TestProxmoxIdentityRejectsRootDiskOutsideSSDStorage(t *testing.T) {
	t.Parallel()
	for _, rootfs := range []string{"", "pool:subvol-4001-disk-0,size=8G", "/pool/session-rootfs", "local-other:disk"} {
		t.Run(rootfs, func(t *testing.T) {
			owner, err := encodeOwnership(sessionOwnership{Version: 1, SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Fatalf("identity verification issued %s", r.Method)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"vmid": 4001, "hostname": sessionHostname("session-a", "epoch-a", "gen-1"), "description": owner, "rootfs": rootfs}})
			}))
			defer server.Close()
			runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "token", Client: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			if err := runtime.VerifyIdentity(context.Background(), store.SessionRuntimeBinding{VMID: 4001, SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}); err == nil {
				t.Fatalf("VerifyIdentity() accepted rootfs %q outside required SSD storage", rootfs)
			}
		})
	}
}

func TestProxmoxIdentityRejectsEachMismatchedEpochOwnershipField(t *testing.T) {
	t.Parallel()
	for _, owner := range []sessionOwnership{
		{Version: 2, SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"},
		{Version: 1, SessionID: "other-session", EpochID: "epoch-a", Generation: "gen-1"},
		{Version: 1, SessionID: "session-a", EpochID: "other-epoch", Generation: "gen-1"},
		{Version: 1, SessionID: "session-a", EpochID: "epoch-a", Generation: "other-generation"},
	} {
		t.Run(fmt.Sprintf("%d-%s-%s-%s", owner.Version, owner.SessionID, owner.EpochID, owner.Generation), func(t *testing.T) {
			description, err := encodeOwnership(owner)
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"vmid": 4001, "hostname": sessionHostname("session-a", "epoch-a", "gen-1"), "description": description, "rootfs": "local:4001/vm-4001-disk-0.raw,size=8G"}})
			}))
			defer server.Close()
			runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "token", Client: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			if err := runtime.VerifyIdentity(context.Background(), store.SessionRuntimeBinding{VMID: 4001, SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}); err == nil {
				t.Fatal("VerifyIdentity() accepted mismatched epoch ownership")
			}
		})
	}
}

func TestProxmoxCloneReadbackComparesNetworkOptionsNotOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		readback func(string) string
		wantErr  bool
	}{
		{name: "PVE canonical order", readback: func(sent string) string {
			parts := strings.Split(sent, ",")
			sort.Strings(parts)
			return strings.Join(parts, ",")
		}},
		{name: "link_down dropped", readback: func(sent string) string {
			return strings.Replace(sent, ",link_down=1", "", 1)
		}, wantErr: true},
		{name: "different bridge", readback: func(sent string) string {
			return strings.Replace(sent, "bridge=vmbr0", "bridge=vmbr1", 1)
		}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sentNet string
			attached := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api2/json/nodes/pve-node/lxc/3900/config":
					_, _ = w.Write([]byte(`{"data":{"template":1}}`))
				case r.Method == http.MethodPost && r.URL.Path == "/api2/json/nodes/pve-node/lxc/3900/clone":
					_, _ = w.Write([]byte(`{"data":"UPID:node:task"}`))
				case r.Method == http.MethodGet && r.URL.Path == "/api2/json/nodes/pve-node/tasks/UPID:node:task/status":
					_, _ = w.Write([]byte(`{"data":{"status":"stopped","exitstatus":"OK"}}`))
				case r.Method == http.MethodGet && r.URL.Path == "/api2/json/nodes/pve-node/lxc/4002/config":
					if attached {
						_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"net0": tc.readback(sentNet), "cmode": "shell", "onboot": 0, "mp0": "pool:subvol-4002-disk-0,mp=/workspace,backup=1,size=32G"}})
					} else {
						_, _ = w.Write([]byte(`{"data":{"net0":"name=eth0,bridge=vmbr0,hwaddr=02:00:00:B5:75:13,ip=dhcp,type=veth"}}`))
					}
				case r.Method == http.MethodPut && r.URL.Path == "/api2/json/nodes/pve-node/lxc/4002/config":
					_ = r.ParseForm()
					sentNet = r.Form.Get("net0")
					attached = true
					_, _ = w.Write([]byte(`{"data":null}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "PVEAPIToken=test-token", Client: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			_, err = runtime.Clone(context.Background(), RuntimeRequest{VMID: 4002, SessionID: "s", EpochID: "e", Generation: "g", TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32, Hostname: "codex-session-x"})
			if tc.wantErr != (err != nil) {
				t.Fatalf("Clone() error = %v, wantErr %t (sent %q)", err, tc.wantErr, sentNet)
			}
			if tc.wantErr && !errors.Is(err, ErrOutcomeUnknown) {
				t.Fatalf("Clone() error = %v, want ErrOutcomeUnknown for semantic mismatch", err)
			}
		})
	}
}

// PVE 9.2 destroy_lxc_container removes every mp*/unused* volume, so a
// detached workspace left as unusedN would be destroyed with the guest.
// Delete must refuse while any pool volume is still referenced, and must send
// its options as a query string (PVE rejects a DELETE request body with 501).
func TestProxmoxDeleteRefusesWhileAnyWorkspaceVolumeIsReferenced(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		config  map[string]any
		wantErr bool
	}{
		{name: "detached workspace kept as unused", config: map[string]any{"rootfs": "local:4002/vm-4002-disk-0.raw,size=16G", "unused0": "pool:subvol-4002-disk-0"}, wantErr: true},
		{name: "workspace still mounted", config: map[string]any{"rootfs": "local:4002/vm-4002-disk-0.raw,size=16G", "mp0": "pool:subvol-4002-disk-0,mp=/workspace"}, wantErr: true},
		{name: "root disk only", config: map[string]any{"rootfs": "local:4002/vm-4002-disk-0.raw,size=16G"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deleted := false
			var query url.Values
			var bodyLength int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api2/json/nodes/pve-node/lxc/4002/config" && r.Method == http.MethodGet:
					_ = json.NewEncoder(w).Encode(map[string]any{"data": tc.config})
				case r.URL.Path == "/api2/json/nodes/pve-node/lxc/4002" && r.Method == http.MethodDelete:
					deleted, query, bodyLength = true, r.URL.Query(), r.ContentLength
					_, _ = w.Write([]byte(`{"data":"UPID:node:delete"}`))
				case r.URL.Path == "/api2/json/nodes/pve-node/tasks/UPID:node:delete/status":
					_, _ = w.Write([]byte(`{"data":{"status":"stopped","exitstatus":"OK"}}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "token", Client: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			err = runtime.Delete(context.Background(), 4002, "")
			if tc.wantErr {
				if err == nil || deleted || errors.Is(err, ErrOutcomeUnknown) {
					t.Fatalf("Delete() error=%v deleted=%t; want refusal before any DELETE, not UNKNOWN", err, deleted)
				}
				return
			}
			if err != nil || !deleted {
				t.Fatalf("Delete() error=%v deleted=%t; want DELETE issued", err, deleted)
			}
			if bodyLength > 0 || query.Get("purge") != "0" || query.Get("destroy-unreferenced-disks") != "0" {
				t.Fatalf("DELETE body length=%d query=%v; want options in query string only", bodyLength, query)
			}
		})
	}
}

// fakePVEGuests models only the config endpoints and move_volume/delete tasks
// of the PVE API, with reassign semantics observed on PVE 9.2: the volume is
// renamed to the target VMID and removed from the source config.
type fakePVEGuests struct {
	t       *testing.T
	configs map[int]map[string]any
	moves   []url.Values
	puts    []url.Values
	deletes []url.Values
}

func (f *fakePVEGuests) handler(w http.ResponseWriter, r *http.Request) {
	var vmid int
	if _, err := fmt.Sscanf(strings.TrimPrefix(r.URL.Path, "/api2/json/nodes/pve-node/lxc/"), "%d", &vmid); err != nil && !strings.Contains(r.URL.Path, "/tasks/") {
		http.NotFound(w, r)
		return
	}
	switch {
	case strings.Contains(r.URL.Path, "/tasks/"):
		_, _ = w.Write([]byte(`{"data":{"status":"stopped","exitstatus":"OK"}}`))
	case strings.HasSuffix(r.URL.Path, "/config") && r.Method == http.MethodGet:
		config, ok := f.configs[vmid]
		if !ok {
			http.Error(w, "does not exist", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": config})
	case strings.HasSuffix(r.URL.Path, "/move_volume") && r.Method == http.MethodPost:
		_ = r.ParseForm()
		f.moves = append(f.moves, r.Form)
		source, target := f.configs[vmid], f.configs[atoiOrZero(r.Form.Get("target-vmid"))]
		if r.Form.Get("digest") != source["digest"] || r.Form.Get("target-digest") != target["digest"] {
			http.Error(w, "digest mismatch", http.StatusInternalServerError)
			return
		}
		key := r.Form.Get("volume")
		if strings.HasPrefix(key, "unused") && !strings.HasPrefix(r.Form.Get("target-volume"), "unused") {
			// Observed on PVE 9.2.21 for unused -> mp0.
			http.Error(w, `{"message":"Moving an unused volume to a used one is not possible
","data":null}`, http.StatusInternalServerError)
			return
		}
		mount := fmt.Sprint(source[key])
		delete(source, key)
		renamed := fmt.Sprintf("pool:subvol-%s-disk-0", r.Form.Get("target-vmid"))
		if strings.HasPrefix(key, "mp") {
			target[r.Form.Get("target-volume")] = strings.Replace(mount, volumeIDFromMount(mount), renamed, 1)
		} else {
			target[r.Form.Get("target-volume")] = renamed
		}
		target["digest"] = fmt.Sprint(target["digest"]) + "+moved"
		_, _ = w.Write([]byte(`{"data":"UPID:node:move"}`))
	case strings.HasSuffix(r.URL.Path, "/config") && r.Method == http.MethodPut:
		_ = r.ParseForm()
		f.puts = append(f.puts, r.Form)
		config := f.configs[vmid]
		if r.Form.Get("digest") != config["digest"] {
			http.Error(w, "digest mismatch", http.StatusInternalServerError)
			return
		}
		attached := volumeIDFromMount(r.Form.Get("mp0"))
		for key, value := range config {
			if strings.HasPrefix(key, "unused") && fmt.Sprint(value) == attached {
				delete(config, key)
			}
		}
		config["mp0"] = r.Form.Get("mp0")
		_, _ = w.Write([]byte(`{"data":null}`))
	case r.Method == http.MethodDelete:
		f.deletes = append(f.deletes, r.URL.Query())
		delete(f.configs, vmid)
		_, _ = w.Write([]byte(`{"data":"UPID:node:delete"}`))
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
}

func atoiOrZero(value string) int {
	number, _ := strconv.Atoi(value)
	return number
}

func newFakePVEGuests(t *testing.T, configs map[int]map[string]any) (*fakePVEGuests, *ProxmoxRuntime) {
	t.Helper()
	fake := &fakePVEGuests{t: t, configs: configs}
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	t.Cleanup(server.Close)
	runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "token", Client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return fake, runtime
}

func TestProxmoxMoveWorkspaceReassignsExactVolumeWithDigestGuards(t *testing.T) {
	t.Parallel()
	for _, sourceKey := range []string{"mp0", "unused0"} {
		t.Run(sourceKey, func(t *testing.T) {
			sourceMount := "pool:subvol-4002-disk-0,mp=/workspace,backup=1,size=32G"
			if sourceKey == "unused0" {
				sourceMount = "pool:subvol-4002-disk-0"
			}
			fake, runtime := newFakePVEGuests(t, map[int]map[string]any{
				4002: {"digest": "source-digest", "rootfs": "local:4002/vm-4002-disk-0.raw", sourceKey: sourceMount},
				4003: {"digest": "target-digest", "rootfs": "local:4003/vm-4003-disk-0.raw"},
			})
			moved, err := runtime.MoveWorkspace(context.Background(), 4002, "pool:subvol-4002-disk-0", 4003)
			if err != nil || moved != "pool:subvol-4003-disk-0" {
				t.Fatalf("MoveWorkspace() = %q, %v; want renamed target volume", moved, err)
			}
			if len(fake.moves) != 1 {
				t.Fatalf("move requests = %d, want exactly 1", len(fake.moves))
			}
			form := fake.moves[0]
			wantTarget := "mp0"
			if sourceKey == "unused0" {
				wantTarget = "unused0"
				if len(fake.puts) != 1 || fake.puts[0].Get("mp0") != "pool:subvol-4003-disk-0,mp=/workspace,backup=1" || fake.puts[0].Get("digest") != "target-digest+moved" {
					t.Fatalf("attach requests = %v; want one digest-guarded mp0 attach", fake.puts)
				}
			}
			if form.Get("volume") != sourceKey || form.Get("target-vmid") != "4003" || form.Get("target-volume") != wantTarget || form.Get("digest") != "source-digest" || form.Get("target-digest") != "target-digest" || form.Get("delete") != "" || form.Get("storage") != "" {
				t.Fatalf("move form = %v", form)
			}
			references, err := runtime.WorkspaceReferences(context.Background(), 4002)
			if err != nil || len(references) != 0 {
				t.Fatalf("source references after move = %v, %v; want none", references, err)
			}
			references, err = runtime.WorkspaceReferences(context.Background(), 4003)
			if err != nil || references["mp0"] != "pool:subvol-4003-disk-0" {
				t.Fatalf("target references after move = %v, %v", references, err)
			}
		})
	}
}

func TestProxmoxMoveWorkspaceRefusesBeforeRequestWhenPreconditionsFail(t *testing.T) {
	t.Parallel()
	for name, configs := range map[string]map[int]map[string]any{
		"volume not on source":   {4002: {"digest": "a", "mp0": "pool:subvol-4002-disk-9,mp=/workspace"}, 4003: {"digest": "b"}},
		"target already has mp0": {4002: {"digest": "a", "mp0": "pool:subvol-4002-disk-0,mp=/workspace"}, 4003: {"digest": "b", "mp0": "pool:subvol-4003-disk-0,mp=/workspace"}},
		"mounted elsewhere":      {4002: {"digest": "a", "mp0": "pool:subvol-4002-disk-0,mp=/srv"}, 4003: {"digest": "b"}},
	} {
		t.Run(name, func(t *testing.T) {
			fake, runtime := newFakePVEGuests(t, configs)
			if _, err := runtime.MoveWorkspace(context.Background(), 4002, "pool:subvol-4002-disk-0", 4003); err == nil || errors.Is(err, ErrOutcomeUnknown) {
				t.Fatalf("MoveWorkspace() error = %v, want precondition refusal", err)
			}
			if len(fake.moves) != 0 {
				t.Fatalf("move issued despite failed precondition: %v", fake.moves)
			}
		})
	}
	_, runtime := newFakePVEGuests(t, map[int]map[string]any{})
	if _, err := runtime.MoveWorkspace(context.Background(), 4002, "pool:subvol-4002-disk-0", 3004); err == nil {
		t.Fatal("MoveWorkspace() accepted a worker VMID target")
	}
}

func TestProxmoxDeleteDiscardsOnlyTheNamedWorkspace(t *testing.T) {
	t.Parallel()
	fake, runtime := newFakePVEGuests(t, map[int]map[string]any{
		4002: {"rootfs": "local:4002/vm-4002-disk-0.raw", "mp0": "pool:subvol-4002-disk-0,mp=/workspace", "unused0": "pool:subvol-4002-disk-1"},
	})
	if err := runtime.Delete(context.Background(), 4002, "pool:subvol-4002-disk-0"); !errors.Is(err, ErrWorkspaceStillReferenced) || len(fake.deletes) != 0 {
		t.Fatalf("Delete() with an extra pool volume error = %v deletes=%d; want refusal", err, len(fake.deletes))
	}
	delete(fake.configs[4002], "unused0")
	if err := runtime.Delete(context.Background(), 4002, "pool:subvol-4002-disk-0"); err != nil || len(fake.deletes) != 1 {
		t.Fatalf("Delete() discarding the named workspace error = %v deletes=%d", err, len(fake.deletes))
	}
}

func TestProxmoxCloneWithoutWorkspaceLeavesNoMountPoint(t *testing.T) {
	t.Parallel()
	var putForm url.Values
	attached := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api2/json/nodes/pve-node/lxc/3900/config":
			_, _ = w.Write([]byte(`{"data":{"template":1}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api2/json/nodes/pve-node/lxc/3900/clone":
			_, _ = w.Write([]byte(`{"data":"UPID:node:task"}`))
		case strings.Contains(r.URL.Path, "/tasks/"):
			_, _ = w.Write([]byte(`{"data":{"status":"stopped","exitstatus":"OK"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api2/json/nodes/pve-node/lxc/4003/config":
			if attached {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"net0": putForm.Get("net0"), "cmode": "shell", "onboot": 0}})
			} else {
				_, _ = w.Write([]byte(`{"data":{"net0":"name=eth0,bridge=vmbr0,ip=dhcp,type=veth"}}`))
			}
		case r.Method == http.MethodPut && r.URL.Path == "/api2/json/nodes/pve-node/lxc/4003/config":
			_ = r.ParseForm()
			putForm, attached = r.Form, true
			_, _ = w.Write([]byte(`{"data":null}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "token", Client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	volume, err := runtime.Clone(context.Background(), RuntimeRequest{VMID: 4003, SessionID: "s", EpochID: "e", Generation: "g2", TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32, Hostname: "codex-session-y", WithoutWorkspace: true})
	if err != nil || volume != "" {
		t.Fatalf("Clone(WithoutWorkspace) = %q, %v; want no workspace volume", volume, err)
	}
	if putForm.Has("mp0") || !strings.Contains(putForm.Get("net0"), "link_down=1") {
		t.Fatalf("configure form = %v; want isolated network and no mp0", putForm)
	}
}

func TestProxmoxActiveTasksQueriesOnlyRunningTasksForTheGuest(t *testing.T) {
	t.Parallel()
	var query url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api2/json/nodes/pve-node/tasks" || r.Method != http.MethodGet {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		query = r.URL.Query()
		if query.Get("vmid") == "4002" {
			_, _ = w.Write([]byte(`{"data":[{"upid":"UPID:node:1","type":"move_volume","status":"running"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer server.Close()
	runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "token", Client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if active, err := runtime.ActiveTasks(context.Background(), 4002); err != nil || !active {
		t.Fatalf("ActiveTasks(4002) = %t, %v; want active", active, err)
	}
	if query.Get("source") != "active" {
		t.Fatalf("task query = %v; want source=active", query)
	}
	if active, err := runtime.ActiveTasks(context.Background(), 4003); err != nil || active {
		t.Fatalf("ActiveTasks(4003) = %t, %v; want idle", active, err)
	}
}
