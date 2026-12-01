package capacity

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	upidDestroy3010 = "UPID:pve-node:00000001:00000002:00000003:vzdestroy:3010:root@pam:"
	upidStart3010   = "UPID:pve-node:00000001:00000002:00000003:vzstart:3010:root@pam:"
	upidStop3010    = "UPID:pve-node:00000001:00000002:00000003:vzstop:3010:root@pam:"
	upidStart3011   = "UPID:pve-node:00000001:00000002:00000003:vzstart:3011:root@pam:"
	taskOK          = `{"data":{"status":"stopped","exitstatus":"OK"}}`
)

// malformedReplies are the replies a mutating client method must treat as
// unproven: nothing in them establishes which operation ran, or that it did.
func malformedReplies(foreignIdentity string) map[string]string {
	return map[string]string{
		"empty":            "",
		"null":             "null",
		"wrong_type":       `{"data":5}`,
		"wrong_type_array": `{"data":["` + upidDestroy3010 + `"]}`,
		"missing_identity": `{}`,
		"foreign_identity": foreignIdentity,
		"duplicate_keys":   `{"data":"` + upidDestroy3010 + `","data":"` + upidStart3011 + `"}`,
		"case_aliased_key": `{"data":"` + upidDestroy3010 + `","DATA":"` + upidStart3011 + `"}`,
		"oversized":        `{"data":"` + strings.Repeat("A", 3<<20) + `"}`,
		"truncated":        `{"data":"UPID:pve-node:0000`,
	}
}

type countingProxmox struct {
	runtime   *ProxmoxRuntime
	mutations *atomic.Int32
}

func newCountingProxmox(t *testing.T, mutationBody, taskStatus string) countingProxmox {
	t.Helper()
	var mutations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/tasks/"):
			_, _ = io.WriteString(w, taskStatus)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/status/current"):
			_, _ = io.WriteString(w, `{"data":{"vmid":3010,"name":"codex-3010","status":"running"}}`)
		default:
			mutations.Add(1)
			_, _ = io.WriteString(w, mutationBody)
		}
	}))
	t.Cleanup(server.Close)
	return countingProxmox{
		runtime:   NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "secret", Range: VMIDRange{Min: 3000, Max: 3899}, Client: server.Client()}),
		mutations: &mutations,
	}
}

func TestProxmoxStoppedTaskWithoutExplicitSuccessIsUnknown(t *testing.T) {
	for name, status := range map[string]string{
		"missing_exitstatus": `{"data":{"status":"stopped"}}`,
		"empty_exitstatus":   `{"data":{"status":"stopped","exitstatus":""}}`,
		"null_exitstatus":    `{"data":{"status":"stopped","exitstatus":null}}`,
		"numeric_exitstatus": `{"data":{"status":"stopped","exitstatus":0}}`,
	} {
		t.Run(name, func(t *testing.T) {
			p := newCountingProxmox(t, `{"data":"`+upidDestroy3010+`"}`, status)
			if err := p.runtime.Destroy(context.Background(), 3010); !errors.Is(err, ErrUnknown) {
				t.Fatalf("Destroy with task status %s = %v, want ErrUnknown", name, err)
			}
		})
	}
}

func TestProxmoxReceiptMustNameTheSubmittedOperation(t *testing.T) {
	cases := map[string]struct {
		call    func(*ProxmoxRuntime) error
		receipt string
		status  string
		unknown bool
	}{
		"destroy_with_a_start_receipt_of_another_guest": {func(r *ProxmoxRuntime) error { return r.Destroy(context.Background(), 3010) }, upidStart3011, taskOK, true},
		"destroy_with_a_start_receipt_of_the_guest":     {func(r *ProxmoxRuntime) error { return r.Destroy(context.Background(), 3010) }, upidStart3010, taskOK, true},
		"destroy_with_another_node_receipt":             {func(r *ProxmoxRuntime) error { return r.Destroy(context.Background(), 3010) }, "UPID:other-node:00000001:00000002:00000003:vzdestroy:3010:root@pam:", taskOK, true},
		"start_with_a_destroy_receipt":                  {func(r *ProxmoxRuntime) error { return r.Start(context.Background(), 3010) }, upidDestroy3010, taskOK, true},
		"stop_with_a_start_receipt":                     {func(r *ProxmoxRuntime) error { return r.Stop(context.Background(), 3010) }, upidStart3010, taskOK, true},
		"status_names_another_task": {func(r *ProxmoxRuntime) error { return r.Destroy(context.Background(), 3010) }, upidDestroy3010,
			`{"data":{"status":"stopped","exitstatus":"OK","type":"vzstart","id":"3011","node":"pve-node","upid":"` + upidStart3011 + `"}}`, true},
		"destroy_matches":        {func(r *ProxmoxRuntime) error { return r.Destroy(context.Background(), 3010) }, upidDestroy3010, taskOK, false},
		"destroy_status_matches": {func(r *ProxmoxRuntime) error { return r.Destroy(context.Background(), 3010) }, upidDestroy3010, `{"data":{"status":"stopped","exitstatus":"OK","type":"vzdestroy","id":"3010","node":"pve-node","upid":"` + upidDestroy3010 + `"}}`, false},
		"start_matches":          {func(r *ProxmoxRuntime) error { return r.Start(context.Background(), 3010) }, upidStart3010, taskOK, false},
		"stop_matches":           {func(r *ProxmoxRuntime) error { return r.Stop(context.Background(), 3010) }, upidStop3010, taskOK, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := newCountingProxmox(t, `{"data":"`+tc.receipt+`"}`, tc.status)
			err := tc.call(p.runtime)
			if tc.unknown != errors.Is(err, ErrUnknown) || (!tc.unknown && err != nil) {
				t.Fatalf("%s = %v, want unknown=%t", name, err, tc.unknown)
			}
		})
	}
}

func TestProxmoxMalformedReplyTable(t *testing.T) {
	methods := map[string]func(*ProxmoxRuntime) error{
		"create": func(r *ProxmoxRuntime) error {
			_, err := r.Create(context.Background(), CreateRequest{VMID: 3010, TemplateVMID: 3900, Generation: "gen", TaskID: "task", Hostname: "codex-3010"})
			return err
		},
		"start":   func(r *ProxmoxRuntime) error { return r.Start(context.Background(), 3010) },
		"stop":    func(r *ProxmoxRuntime) error { return r.Stop(context.Background(), 3010) },
		"destroy": func(r *ProxmoxRuntime) error { return r.Destroy(context.Background(), 3010) },
	}
	foreign := map[string]string{
		"create":  `{"data":"UPID:other-node:00000001:00000002:00000003:vzcreate:3010:root@pam:"}`,
		"start":   `{"data":"` + upidStart3011 + `"}`,
		"stop":    `{"data":"` + upidStart3011 + `"}`,
		"destroy": `{"data":"` + upidStart3011 + `"}`,
	}
	for method, call := range methods {
		for name, body := range malformedReplies(foreign[method]) {
			t.Run(method+"/"+name, func(t *testing.T) {
				p := newCountingProxmox(t, body, taskOK)
				if err := call(p.runtime); !errors.Is(err, ErrUnknown) {
					t.Fatalf("%s with a %s reply = %v, want ErrUnknown", method, name, err)
				}
				if got := p.mutations.Load(); got != 1 {
					t.Fatalf("mutating requests = %d, want exactly the one submission", got)
				}
			})
		}
	}
}
