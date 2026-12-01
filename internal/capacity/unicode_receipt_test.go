package capacity

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestUnicodeTaskFieldsCannotProveAnyMutation(t *testing.T) {
	methods := map[string]struct {
		upid string
		call func(context.Context, *ProxmoxRuntime) error
	}{
		"create": {"UPID:pve-node:00000001:00000002:00000003:vzclone:3900:root@pam:", func(ctx context.Context, r *ProxmoxRuntime) error {
			_, err := r.Create(ctx, CreateRequest{VMID: 3010, TemplateVMID: 3900, Generation: "gen", TaskID: "task", Hostname: "codex-3010"})
			return err
		}},
		"start":   {upidStart3010, func(ctx context.Context, r *ProxmoxRuntime) error { return r.Start(ctx, 3010) }},
		"stop":    {upidStop3010, func(ctx context.Context, r *ProxmoxRuntime) error { return r.Stop(ctx, 3010) }},
		"destroy": {upidDestroy3010, func(ctx context.Context, r *ProxmoxRuntime) error { return r.Destroy(ctx, 3010) }},
	}
	for method, m := range methods {
		for _, field := range []struct{ normal, alias, a, b string }{
			{"exitstatus", "exitſtatus", `"command failed"`, `"OK"`},
			{"status", "ſtatus", `"invalid"`, `"stopped"`},
		} {
			for _, escaped := range []bool{false, true} {
				for _, reverse := range []bool{false, true} {
					name := method + "/" + field.normal + "/literal"
					quote := strconv.Quote
					if escaped {
						name = method + "/" + field.normal + "/escaped"
						quote = strconv.QuoteToASCII
					}
					first, second := quote(field.normal)+":"+field.a, quote(field.alias)+":"+field.b
					if reverse {
						name += "_reverse"
						first, second = second, first
					}
					status := `{"data":{` + first + "," + second
					if field.normal == "status" {
						status += `,"exitstatus":"OK"`
					} else {
						status += `,"status":"stopped"`
					}
					status += "}}"
					t.Run(name, func(t *testing.T) {
						p := newCountingProxmox(t, `{"data":"`+m.upid+`"}`, status)
						ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
						defer cancel()
						if err := m.call(ctx, p.runtime); !errors.Is(err, ErrUnknown) || p.mutations.Load() != 1 {
							t.Fatalf("ambiguous fields proved mutation: err=%v submissions=%d", err, p.mutations.Load())
						}
					})
				}
			}
		}
	}
}

func TestProxmoxReadEvidenceRejectsAliasesAndTrailingData(t *testing.T) {
	for _, method := range []string{"observe", "identity", "inventory"} {
		for _, bad := range []string{"aliases", "trailing", "null", "oversized"} {
			t.Run(method+"/"+bad, func(t *testing.T) {
				hostname, _ := DynamicHostname(3010, "gen")
				metadata, _ := WorkerMetadata("gen", "task", "2026-10-12T00:00:00Z")
				description, _ := EncodeMetadata(metadata)
				body := `{"data":{"vmid":3010,"name":"` + hostname + `","status":"running"}}`
				if method == "identity" {
					body = `{"data":{"vmid":3010,"hostname":"` + hostname + `","description":` + strconv.Quote(description) + `}}`
				}
				if method == "inventory" {
					body = `{"data":[]}`
				}
				switch bad {
				case "aliases":
					if method == "observe" {
						body = `{"data":{"vmid":3010,"name":"` + hostname + `","status":"stopped","ſtatus":"running"}}`
					}
					if method == "identity" {
						body = `{"data":{"vmid":3010,"hostname":"foreign","hoſtname":"` + hostname + `","description":` + strconv.Quote(description) + `}}`
					}
					if method == "inventory" {
						body = `{"data":[{"vmid":3010}],"DATA":[]}`
					}
				case "trailing":
					body += " {}"
				case "null":
					body = `{"data":null}`
				case "oversized":
					body = strings.TrimSuffix(body, "}") + `,"padding":"` + strings.Repeat("x", 3<<20) + `"}`
				}
				r := NewProxmoxRuntime(ProxmoxConfig{BaseURL: "https://example.invalid", Node: "pve-node", Range: VMIDRange{Min: 3000, Max: 3899}, Client: &http.Client{Transport: unicodeTransport(func(req *http.Request) (*http.Response, error) {
					if req.Method != http.MethodGet {
						t.Fatalf("read submitted mutation: %s", req.Method)
					}
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
				})}})
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				var err error
				switch method {
				case "observe":
					_, err = r.Observe(ctx, 3010)
				case "identity":
					err = r.VerifyIdentity(ctx, Node{VMID: 3010, Generation: "gen", TaskID: "task"})
				case "inventory":
					_, err = r.TargetAvailable(ctx, 3010)
				}
				if err == nil {
					t.Fatalf("%s accepted %s as attributable read evidence", method, bad)
				}
			})
		}
	}
}

type unicodeTransport func(*http.Request) (*http.Response, error)

func (f unicodeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
