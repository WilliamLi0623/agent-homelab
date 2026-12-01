package capacity

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// Receipts whose process fields are the hexadecimal encodings of pid 123456,
// pstart 10597059 and starttime 1700000000.
const (
	upidDestroyProcess      = "UPID:pve-node:0001E240:00A1B2C3:6553F100:vzdestroy:3010:root@pam:"
	upidDestroyTokenProcess = "UPID:pve-node:0001E240:00A1B2C3:6553F100:vzdestroy:3010:root@pam!ctl:"
	upidStartProcess        = "UPID:pve-node:0001E240:00A1B2C3:6553F100:vzstart:3010:root@pam:"
	upidStopProcess         = "UPID:pve-node:0001E240:00A1B2C3:6553F100:vzstop:3010:root@pam:"
	upidShutdownProcess     = "UPID:pve-node:0001E240:00A1B2C3:6553F100:vzshutdown:3010:root@pam:"
)

// evidenceProxmox answers a guest mutation with receipt and every task status
// read with status, counting both kinds of request.
type evidenceProxmox struct {
	runtime     *ProxmoxRuntime
	mutations   *atomic.Int32
	statusReads *atomic.Int32
}

func newEvidenceProxmox(t *testing.T, receipt, status string) evidenceProxmox {
	t.Helper()
	var mutations, statusReads atomic.Int32
	transport := unicodeTransport(func(req *http.Request) (*http.Response, error) {
		body := ""
		switch {
		case strings.Contains(req.URL.Path, "/tasks/"):
			statusReads.Add(1)
			body = status
		case req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/status/current"):
			body = `{"data":{"vmid":3010,"name":"codex-3010","status":"running"}}`
		case req.Method == http.MethodGet:
			t.Errorf("unexpected read %s", req.URL.Path)
		default:
			mutations.Add(1)
			body = `{"data":"` + receipt + `"}`
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	return evidenceProxmox{
		runtime:     NewProxmoxRuntime(ProxmoxConfig{BaseURL: "https://example.invalid", Node: "pve-node", Token: "secret", Range: VMIDRange{Min: 3000, Max: 3899}, Client: &http.Client{Transport: transport}}),
		mutations:   &mutations,
		statusReads: &statusReads,
	}
}

func stoppedOK(fields string) string {
	if fields == "" {
		return taskOK
	}
	return `{"data":{"status":"stopped","exitstatus":"OK",` + fields + `}}`
}

// A task status that names another process, start or principal than the
// receipt is contradictory evidence: it never completes the mutation. A status
// that merely omits these optional fields keeps the earlier classification.
func TestTaskStatusProcessIdentityMustMatchTheReceipt(t *testing.T) {
	const matching = `"upid":"` + upidDestroyProcess + `","node":"pve-node","type":"vzdestroy","id":"3010","pid":123456,"pstart":10597059,"starttime":1700000000,"user":"root@pam"`
	cases := []struct {
		name, receipt, fields string
		unknown               bool
	}{
		{"pid_mismatch", upidDestroyProcess, `"pid":123457`, true},
		{"pstart_mismatch", upidDestroyProcess, `"pstart":10597060`, true},
		{"starttime_mismatch", upidDestroyProcess, `"starttime":1700000001`, true},
		{"user_mismatch", upidDestroyProcess, `"user":"other@pam"`, true},
		{"token_on_user_receipt", upidDestroyProcess, `"user":"root@pam","tokenid":"ctl"`, true},
		{"pid_as_text", upidDestroyProcess, `"pid":"123456"`, true},
		{"pid_negative", upidDestroyProcess, `"pid":-1`, true},
		{"pid_fraction", upidDestroyProcess, `"pid":123456.5`, true},
		{"starttime_as_text", upidDestroyProcess, `"starttime":"6553F100"`, true},
		{"user_not_text", upidDestroyProcess, `"user":5`, true},
		{"split_token_missing", upidDestroyTokenProcess, `"user":"root@pam"`, true},
		{"split_token_mismatch", upidDestroyTokenProcess, `"user":"root@pam","tokenid":"other"`, true},
		{"split_token_without_user", upidDestroyTokenProcess, `"tokenid":"ctl"`, true},
		{"split_token_not_text", upidDestroyTokenProcess, `"user":"root@pam","tokenid":5`, true},
		{"joined_token_repeated", upidDestroyTokenProcess, `"user":"root@pam!ctl","tokenid":"ctl"`, true},
		{"everything_matches", upidDestroyProcess, matching, false},
		{"fields_omitted", upidDestroyProcess, "", false},
		{"fields_null", upidDestroyProcess, `"pid":null,"pstart":null,"starttime":null,"user":null,"tokenid":null`, false},
		{"process_only", upidDestroyProcess, `"pid":123456,"pstart":10597059,"starttime":1700000000`, false},
		{"user_without_token", upidDestroyProcess, `"user":"root@pam","tokenid":""`, false},
		{"split_token_matches", upidDestroyTokenProcess, `"user":"root@pam","tokenid":"ctl"`, false},
		{"joined_token_matches", upidDestroyTokenProcess, `"user":"root@pam!ctl"`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newEvidenceProxmox(t, tc.receipt, stoppedOK(tc.fields))
			err := p.runtime.Destroy(context.Background(), 3010)
			if tc.unknown != errors.Is(err, ErrUnknown) || (!tc.unknown && err != nil) {
				t.Fatalf("Destroy with status fields %s = %v, want unknown=%t", tc.fields, err, tc.unknown)
			}
			if got := p.mutations.Load(); got != 1 {
				t.Fatalf("mutations = %d, want exactly one", got)
			}
			if got := p.statusReads.Load(); got != 1 {
				t.Fatalf("task status reads = %d, want one", got)
			}
		})
	}
}

func TestEveryMutationRejectsContradictoryProcessIdentity(t *testing.T) {
	actions := []struct {
		name    string
		receipt string
		call    func(*ProxmoxRuntime) error
	}{
		{"start", upidStartProcess, func(r *ProxmoxRuntime) error { return r.Start(context.Background(), 3010) }},
		{"stop", upidStopProcess, func(r *ProxmoxRuntime) error { return r.Stop(context.Background(), 3010) }},
		{"destroy", upidDestroyProcess, func(r *ProxmoxRuntime) error { return r.Destroy(context.Background(), 3010) }},
	}
	for _, action := range actions {
		for name, fields := range map[string]string{"pid": `"pid":2`, "pstart": `"pstart":2`, "starttime": `"starttime":2`, "user": `"user":"other@pam"`} {
			t.Run(action.name+"/"+name, func(t *testing.T) {
				p := newEvidenceProxmox(t, action.receipt, stoppedOK(fields))
				if err := action.call(p.runtime); !errors.Is(err, ErrUnknown) {
					t.Fatalf("%s with contradictory %s = %v, want ErrUnknown", action.name, name, err)
				}
				if got := p.mutations.Load(); got != 1 {
					t.Fatalf("mutations = %d, want exactly one", got)
				}
			})
		}
		t.Run(action.name+"/matching", func(t *testing.T) {
			p := newEvidenceProxmox(t, action.receipt, stoppedOK(`"pid":123456,"pstart":10597059,"starttime":1700000000,"user":"root@pam"`))
			if err := action.call(p.runtime); err != nil {
				t.Fatalf("%s with matching identity = %v, want nil", action.name, err)
			}
		})
	}
}

func TestCreateRejectsContradictoryProcessIdentity(t *testing.T) {
	const cloneReceipt = "UPID:pve-node:0001E240:00A1B2C3:6553F100:vzclone:3900:root@pam:"
	for name, tc := range map[string]struct {
		fields  string
		unknown bool
	}{
		"pid_mismatch": {`"pid":2`, true},
		"matching":     {`"pid":123456,"pstart":10597059,"starttime":1700000000,"user":"root@pam"`, false},
	} {
		t.Run(name, func(t *testing.T) {
			p := newEvidenceProxmox(t, cloneReceipt, stoppedOK(tc.fields))
			_, err := p.runtime.Create(context.Background(), CreateRequest{VMID: 3010, TemplateVMID: 3900, Generation: "gen", TaskID: "task"})
			if tc.unknown != errors.Is(err, ErrUnknown) || (!tc.unknown && err != nil) {
				t.Fatalf("Create = %v, want unknown=%t", err, tc.unknown)
			}
		})
	}
}

// The stop endpoint starts a vzstop task. A completed shutdown of the same
// guest is the evidence of another operation, not of the submitted stop.
func TestStopAcceptsOnlyAStopReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, receipt string
		unknown       bool
	}{
		{"shutdown_receipt_of_the_guest", upidShutdownProcess, true},
		{"stop_receipt_of_the_guest", upidStopProcess, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newEvidenceProxmox(t, tc.receipt, taskOK)
			err := p.runtime.Stop(context.Background(), 3010)
			if tc.unknown != errors.Is(err, ErrUnknown) || (!tc.unknown && err != nil) {
				t.Fatalf("Stop with %s = %v, want unknown=%t", tc.name, err, tc.unknown)
			}
			if got := p.mutations.Load(); got != 1 {
				t.Fatalf("mutations = %d, want exactly one", got)
			}
		})
	}
}

// A receipt whose process, start or principal components are malformed is not
// a task identity; it is rejected before any task status read.
func TestMalformedReceiptIsRejectedBeforePolling(t *testing.T) {
	for name, receipt := range map[string]string{
		"empty_pid":          "UPID:pve-node::00000002:00000003:vzdestroy:3010:root@pam:",
		"empty_pstart":       "UPID:pve-node:00000001::00000003:vzdestroy:3010:root@pam:",
		"empty_starttime":    "UPID:pve-node:00000001:00000002::vzdestroy:3010:root@pam:",
		"non_hex_pid":        "UPID:pve-node:0000000G:00000002:00000003:vzdestroy:3010:root@pam:",
		"signed_pstart":      "UPID:pve-node:00000001:-0000002:00000003:vzdestroy:3010:root@pam:",
		"overlong_starttime": "UPID:pve-node:00000001:00000002:00000000000000003:vzdestroy:3010:root@pam:",
		"empty_principal":    "UPID:pve-node:00000001:00000002:00000003:vzdestroy:3010::",
	} {
		t.Run(name, func(t *testing.T) {
			p := newEvidenceProxmox(t, receipt, taskOK)
			if err := p.runtime.Destroy(context.Background(), 3010); !errors.Is(err, ErrUnknown) {
				t.Fatalf("Destroy with receipt %s = %v, want ErrUnknown", name, err)
			}
			if got := p.mutations.Load(); got != 1 {
				t.Fatalf("mutations = %d, want exactly one", got)
			}
			if got := p.statusReads.Load(); got != 0 {
				t.Fatalf("task status reads = %d, want none for a malformed receipt", got)
			}
		})
	}
	t.Run("well_formed_control", func(t *testing.T) {
		p := newEvidenceProxmox(t, upidDestroyProcess, taskOK)
		if err := p.runtime.Destroy(context.Background(), 3010); err != nil {
			t.Fatalf("Destroy with a well-formed receipt = %v", err)
		}
	})
}

// largeInventory returns a valid cluster inventory with one realistic row per
// VMID in [first, last] plus padding guests outside the worker range.
func largeInventory(first, last int) string {
	var rows []string
	row := func(vmid int) string {
		return fmt.Sprintf(`{"id":"lxc/%d","type":"lxc","vmid":%d,"name":"codex-lxc-%d-generation-with-a-long-name","node":"pve-node","status":"running","template":0,"pool":"codex-workers","maxcpu":4,"maxmem":8589934592,"maxdisk":34359738368,"cpu":0.0123,"mem":1234567890,"disk":2345678901,"netin":123456789,"netout":98765432,"diskread":1234567,"diskwrite":7654321,"uptime":123456,"tags":"codex;worker"}`, vmid, vmid, vmid)
	}
	for vmid := 100; vmid < 400; vmid++ {
		rows = append(rows, row(vmid))
	}
	for vmid := first; vmid <= last; vmid++ {
		rows = append(rows, row(vmid))
	}
	return `{"data":[` + strings.Join(rows, ",") + `]}`
}

func inventoryRuntime(t *testing.T, body string) *ProxmoxRuntime {
	t.Helper()
	return NewProxmoxRuntime(ProxmoxConfig{BaseURL: "https://example.invalid", Node: "pve-node", Range: VMIDRange{Min: 3000, Max: 3899}, Client: &http.Client{Transport: unicodeTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || !strings.Contains(req.URL.Path, "/cluster/resources") {
			t.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}})
}

// A cluster with the whole worker range in use, plus other guests, is a
// valid inventory far larger than one task reply.
func TestLargeValidInventoryIsEvidence(t *testing.T) {
	body := largeInventory(3000, 3898)
	if len(body) <= 4*maxTaskReplyBytes {
		t.Fatalf("fixture is %d bytes; it must far exceed one task reply", len(body))
	}
	runtime := inventoryRuntime(t, body)
	if available, err := runtime.TargetAvailable(context.Background(), 3899); err != nil || !available {
		t.Fatalf("TargetAvailable(unused) on a %d-byte inventory = (%t, %v), want true", len(body), available, err)
	}
	if available, err := runtime.TargetAvailable(context.Background(), 3000); err != nil || available {
		t.Fatalf("TargetAvailable(used) on a %d-byte inventory = (%t, %v), want false", len(body), available, err)
	}
}

func TestOversizedInventoryRemainsUnknown(t *testing.T) {
	body := `{"data":[{"vmid":3001,"name":"` + strings.Repeat("a", maxInventoryBytes) + `"}]}`
	available, err := inventoryRuntime(t, body).TargetAvailable(context.Background(), 3010)
	if !errors.Is(err, ErrUnknown) || available {
		t.Fatalf("oversized inventory = (%t, %v), want ErrUnknown", available, err)
	}
}
