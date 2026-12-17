package opsmcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// Reproduce the reviewer's ambiguous-tags attack through the production HTTP
// adapter, including durable restart and both original-key entry points.
func TestW6AmbiguousTags(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"contradictory-unicode": `,"tags":"foreign","tagſ":"codex-worker;card-c1"`,
		"contradictory-escaped": `,"tags":"foreign","tag\u017f":"codex-worker;card-c1"`,
		"canonical-last":        `,"tagſ":"foreign","tags":"codex-worker;card-c1"`,
		"alias-only-unicode":    `,"tagſ":"codex-worker;card-c1"`,
		"alias-only-case":       `,"Tags":"codex-worker;card-c1"`,
		"duplicate-fold":        `,"tags":"codex-worker;card-c1","tagſ":"codex-worker;card-c1"`,
		"duplicate-case":        `,"tags":"codex-worker;card-c1","TAGS":"codex-worker;card-c1"`,
		"two-aliases":           `,"Tags":"foreign","tagſ":"codex-worker;card-c1"`,
		"duplicate-exact":       `,"tags":"foreign","tags":"codex-worker;card-c1"`,
		"missing":               ``,
		"null":                  `,"tags":null`,
		"number":                `,"tags":7`,
		"array":                 `,"tags":["codex-worker","card-c1"]`,
		"object":                `,"tags":{}`,
	}
	for _, mode := range []string{"memory", "tls"} {
		t.Run(mode, func(t *testing.T) {
			for name, tags := range cases {
				t.Run(name, func(t *testing.T) {
					cfg := testConfig(t)
					f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
					s := lxcServer(t, f, cfg)
					p := s.proxmox.(*ProxmoxHTTP)
					p.client = w6Client(t, mode, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/config") && f.tagged {
							metadata, _ := json.Marshal(f.metadata)
							io.WriteString(w, `{"data":{"description":`+string(metadata)+tags+`}}`)
							return
						}
						response, err := f.RoundTrip(r)
						if err != nil {
							t.Errorf("unexpected synthetic transport error: %v", err)
							w.WriteHeader(http.StatusServiceUnavailable)
							return
						}
						defer response.Body.Close()
						w.WriteHeader(response.StatusCode)
						io.Copy(w, response.Body)
					}))
					assertUnknown := func(label string) {
						t.Helper()
						o := recoveryJournal(t, cfg.StatePath).Operations[lxcRequest().IdempotencyKey]
						if o == nil || !o.Unknown || o.Completed != nil || o.Released || o.Creation == nil {
							t.Fatalf("%s: original create reservation lost UNKNOWN", label)
						}
						c := o.Creation
						if c.Request != lxcRequest() || c.VMID != 3000 || c.Template != 3900 ||
							c.Clone.Receipt != w6Clone || !c.Clone.Observed || !c.Config.Intent ||
							c.Config.Receipt != "ack" || c.Config.Observed || c.Boot != (creationStep{}) ||
							len(o.Wire) != 2 || strings.Join(f.writes, ",") != "clone,config" || f.running {
							t.Errorf("%s: ambiguous evidence advanced or replayed creation: %+v writes=%v", label, c, f.writes)
						}
					}
					if got, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) {
						t.Errorf("ambiguous tags accepted: worker=%+v err=%v writes=%v", got, err, f.writes)
					}
					assertUnknown("create")
					// Also require the adapter itself to classify incomplete tags as
					// uncertain evidence, rather than a guest with default/aliased tags.
					if _, err := p.GetGuest(context.Background(), 3000); !errors.Is(err, ErrOutcomeUncertain) {
						t.Errorf("adapter accepted unproven tag evidence: %v", err)
					}
					for i := 0; i < 2; i++ {
						s = NewServer(p, newFakeSSH(), cfg, NullAudit())
						if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) {
							t.Errorf("same-key restart settled ambiguous tags: %v", err)
						}
						assertUnknown("same-key restart")
						if _, err := s.ReconcileCreate(context.Background(), "c1", 1); !errors.Is(err, ErrOutcomeUncertain) {
							t.Errorf("reconciliation settled ambiguous tags: %v", err)
						}
						assertUnknown("reconciliation")
					}
				})
			}
		})
	}
}

func TestW6UntaggedClone(t *testing.T) {
	t.Parallel()
	for _, tags := range []string{"", `,"tags":""`} {
		t.Run(tags, func(t *testing.T) {
			cfg := testConfig(t)
			f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
			s := lxcServer(t, f, cfg)
			p := s.proxmox.(*ProxmoxHTTP)
			p.client.Transport = w6Transport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/config") && !f.tagged {
					metadata, _ := json.Marshal(f.metadata)
					return w6Response(r, 200, `{"data":{"description":`+string(metadata)+tags+`,"cores":2}}`)
				}
				return f.RoundTrip(r)
			})
			got, err := s.CreateWorker(context.Background(), lxcRequest())
			if err != nil || got.Status != WorkerStatusRunning || strings.Join(f.writes, ",") != "clone,config,boot" {
				t.Fatalf("legitimate untagged clone refused: %+v %v writes=%v", got, err, f.writes)
			}
			s = NewServer(p, newFakeSSH(), cfg, NullAudit())
			if _, err := s.CreateWorker(context.Background(), lxcRequest()); err != nil || len(f.writes) != 3 {
				t.Fatalf("completed create replayed on restart: %v writes=%v", err, f.writes)
			}
		})
	}
}

func TestW6EvidenceFieldAliases(t *testing.T) {
	t.Parallel()
	// Every consumed field in each platform response shape, including optional
	// fields, must reject aliases even when its canonical value is also present.
	for _, shape := range []struct {
		name, path string
		fields     []string
	}{
		{"census", "/cluster/resources", []string{"vmid", "node", "type", "pool"}},
		{"config", "/nodes/pve-node/lxc/3000/config", []string{"description", "tags"}},
		{"state", "/nodes/pve-node/lxc/3000/status/current", []string{"vmid", "status"}},
		{"pool", "/pools/codex-workers", []string{"members", "vmid", "node", "type"}},
		{"task", "/tasks/", []string{"upid", "node", "pid", "pstart", "starttime", "type", "id", "user", "status", "exitstatus"}},
		{"running-task", "/tasks/", []string{"exitstatus"}},
	} {
		for _, field := range shape.fields {
			aliases := []string{strings.ToUpper(field)}
			if strings.Contains(field, "s") {
				aliases = append(aliases, strings.ReplaceAll(field, "s", "ſ"))
			}
			for _, alias := range aliases {
				for _, duplicate := range []bool{false, true} {
					name := shape.name + "/" + alias + "/only"
					if duplicate {
						name = shape.name + "/" + alias + "/duplicate"
					}
					t.Run(name, func(t *testing.T) {
						cfg := testConfig(t)
						f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
						s := lxcServer(t, f, cfg)
						if _, err := s.CreateWorker(context.Background(), lxcRequest()); err != nil {
							t.Fatal(err)
						}
						p := s.proxmox.(*ProxmoxHTTP)
						injected := false
						p.client.Transport = w6Transport(func(r *http.Request) (*http.Response, error) {
							response, err := f.RoundTrip(r)
							if err != nil || !strings.Contains(r.URL.Path, shape.path) {
								return response, err
							}
							defer response.Body.Close()
							body, err := io.ReadAll(response.Body)
							if err != nil {
								t.Fatal(err)
							}
							original := string(body)
							if shape.name == "running-task" {
								original = strings.Replace(original, `"status":"stopped"`, `"status":"running"`, 1)
								original = strings.Replace(original, `"exitstatus":"OK"`, `"exitstatus":""`, 1)
							}
							replacement := `"` + alias + `":`
							if duplicate {
								replacement += `null,"` + field + `":`
							}
							changed := strings.Replace(original, `"`+field+`":`, replacement, 1)
							injected = changed != original
							return w6Response(r, response.StatusCode, changed)
						})
						var err error
						if shape.path == "/tasks/" {
							_, err = p.taskDone(context.Background(), "UPID:pve-node:001:002:004:vzstart:3000:<user>:", 3000, "vzstart")
						} else {
							_, err = p.readGuest(context.Background(), 3000, false)
						}
						if !injected || !errors.Is(err, ErrOutcomeUncertain) || strings.Join(f.writes, ",") != "clone,config,boot" {
							t.Fatalf("alias accepted: injected=%v err=%v writes=%v", injected, err, f.writes)
						}
					})
				}
			}
		}
	}
}
