package opsmcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const w6Clone = "UPID:pve-node:001:002:003:vzclone:3900:<user>:"
const w6Task = `{"upid":"UPID:pve-node:001:002:003:vzclone:3900:<user>:","node":"pve-node","pid":1,"pstart":2,"starttime":3,"type":"vzclone","id":"3900","user":"<user>","status":"stopped","exitstatus":"OK"}`

type w6Transport func(*http.Request) (*http.Response, error)

func (f w6Transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func w6Response(r *http.Request, code int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// Both modes exercise the production adapter. The socket-free mode is not a
// substitute for TLS/framing acceptance when the sandbox forbids listeners.
func w6Client(t *testing.T, mode string, handler http.Handler) *http.Client {
	t.Helper()
	if mode == "memory" {
		return &http.Client{Transport: w6Transport(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			return w.Result(), nil
		})}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0") // synthetic fixture: loopback only
	if err != nil {
		t.Skipf("loopback unavailable: %v", err)
	}
	var serving sync.Mutex
	api := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serving.Lock()
		defer serving.Unlock()
		handler.ServeHTTP(w, r)
	}))
	api.Listener.Close()
	api.Listener = listener
	api.StartTLS()
	t.Cleanup(api.Close)
	client := api.Client()
	transport := client.Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.ServerName = "127.0.0.1" // synthetic fixture: httptest certificate
	// Keep the synthetic origin while dialing only the test listener.
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, listener.Addr().String())
	}
	client.Transport = w6Transport(func(r *http.Request) (*http.Response, error) {
		response, err := transport.RoundTrip(r)
		// An HTTP reply can arrive before ServeHTTP returns. Synchronize the
		// synthetic platform before the test inspects its submission counters.
		serving.Lock()
		serving.Unlock()
		return response, err
	})
	t.Cleanup(transport.CloseIdleConnections)
	return client
}

func TestW6TaskEvidence(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"memory", "tls"} {
		t.Run(mode, func(t *testing.T) {
			cases := map[string]string{
				"valid":  `{"data":` + w6Task + `}`,
				"absent": `{}`, "null": `{"data":null}`, "partial": `{"data":{"status":"stopped","exitstatus":"OK"}}`,
				"duplicate-status": `{"data":` + strings.Replace(w6Task, `"status":"stopped"`, `"status":"running","status":"stopped"`, 1) + `}`,
				"duplicate-data":   `{"data":null,"data":` + w6Task + `}`,
				"foreign-upid":     `{"data":` + strings.Replace(w6Task, ":003:", ":004:", 1) + `}`,
				"foreign-node":     `{"data":` + strings.Replace(w6Task, `"node":"pve-node"`, `"node":"other-node"`, 1) + `}`,
				"target-as-source": `{"data":` + strings.Replace(w6Task, `"id":"3900"`, `"id":"3000"`, 1) + `}`,
				"foreign-user":     `{"data":` + strings.Replace(w6Task, `"user":"<user>"`, `"user":"other"`, 1) + `}`,
				"foreign-pid":      `{"data":` + strings.Replace(w6Task, `"pid":1`, `"pid":9`, 1) + `}`,
				"null-pid":         `{"data":` + strings.Replace(w6Task, `"pid":1`, `"pid":null`, 1) + `}`,
				"foreign-type":     `{"data":` + strings.Replace(w6Task, `"type":"vzclone"`, `"type":"vzstart"`, 1) + `}`,
				"trailing":         `{"data":` + w6Task + `} {}`, "malformed": `{"data":`,
			}
			for name, body := range cases {
				t.Run(name, func(t *testing.T) {
					cfg := testConfig(t)
					f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
					s := lxcServer(t, f, cfg)
					p := s.proxmox.(*ProxmoxHTTP)
					p.client = w6Client(t, mode, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if strings.Contains(r.URL.Path, "/tasks/") {
							io.WriteString(w, body)
							return
						}
						response, err := f.RoundTrip(r)
						if err != nil {
							w.WriteHeader(503)
							return
						}
						defer response.Body.Close()
						w.WriteHeader(response.StatusCode)
						io.Copy(w, response.Body)
					}))
					done, err := p.taskDone(context.Background(), w6Clone, 3900, "vzclone")
					if name == "valid" {
						if err != nil || !done {
							t.Fatalf("valid task: %v %v", done, err)
						}
						return
					}
					if !errors.Is(err, ErrOutcomeUncertain) || done {
						t.Fatalf("unproven task accepted: %v %v", done, err)
					}
					if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) {
						t.Fatalf("unproven clone settled: %v", err)
					}
					for i := 0; i < 2; i++ {
						s = NewServer(p, newFakeSSH(), cfg, NullAudit())
						if _, err := s.ReconcileCreate(context.Background(), "c1", 1); !errors.Is(err, ErrOutcomeUncertain) {
							t.Fatalf("unproven clone settled on restart: %v", err)
						}
						o := recoveryJournal(t, cfg.StatePath).Operations[lxcRequest().IdempotencyKey]
						if !o.Unknown || len(f.writes) != 1 || o.Creation.Clone.Receipt != w6Clone {
							t.Fatalf("UNKNOWN lost original receipt or repeated submission: %v", f.writes)
						}
					}
				})
			}
		})
	}
}

func TestW6InventoryEvidence(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`{}`, `{"data":null}`, `{"data":[{"vmid":3900}]}`, `{"data":[{"vmid":3900,"node":"pve-node"}]}`, `{"data":[{"vmid":3900,"node":"pve-node","type":null}]}`, `{"data":[],"data":[{"vmid":3900}]}`} {
		t.Run(body, func(t *testing.T) {
			p := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: "https://pve-node.example.invalid", Node: "pve-node", Client: &http.Client{Transport: w6Transport(func(r *http.Request) (*http.Response, error) { return w6Response(r, 200, body) })}})
			if err := p.requireVacant(context.Background(), 3000); !errors.Is(err, ErrOutcomeUncertain) {
				t.Errorf("partial vacancy accepted: %v", err)
			}
			if _, err := p.ListWorkers(context.Background()); !errors.Is(err, ErrOutcomeUncertain) {
				t.Errorf("partial census accepted: %v", err)
			}
		})
	}
}

func TestW6DeniedReadIsNotAbsence(t *testing.T) {
	t.Parallel()
	for _, code := range []int{401, 403, 404, 500, 200} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			p := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: "https://pve-node.example.invalid", Node: "pve-node", Client: &http.Client{Transport: w6Transport(func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "/cluster/resources") {
					return w6Response(r, code, `{"data":[]}`)
				}
				return w6Response(r, 404, `{"errors":{"reason":"synthetic denied or missing"}}`)
			})}})
			_, err := p.GetGuest(context.Background(), 3000)
			if code == 200 {
				if !errors.Is(err, ErrNotFound) {
					t.Fatalf("explicit inventory absence: %v", err)
				}
			} else if !errors.Is(err, ErrOutcomeUncertain) || errors.Is(err, ErrNotFound) {
				t.Fatalf("failed inventory became absence: %v", err)
			}
		})
	}
}

func TestW6CreateRestartRejectsForeignTask(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
	s := lxcServer(t, f, cfg)
	p := s.proxmox.(*ProxmoxHTTP)
	p.client.Transport = w6Transport(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/tasks/") {
			return w6Response(r, 200, `{"data":`+strings.Replace(w6Task, `"id":"3900"`, `"id":"3000"`, 1)+`}`)
		}
		return f.RoundTrip(r)
	})
	if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("foreign readback settled: %v", err)
	}
	for i := 0; i < 2; i++ {
		s = NewServer(p, newFakeSSH(), cfg, NullAudit())
		if _, err := s.ReconcileCreate(context.Background(), "c1", 1); !errors.Is(err, ErrOutcomeUncertain) {
			t.Fatalf("foreign readback reconciled: %v", err)
		}
		j := recoveryJournal(t, cfg.StatePath)
		o := j.Operations[lxcRequest().IdempotencyKey]
		if len(f.writes) != 1 || !o.Unknown || o.Creation.Clone.Receipt != w6Clone || o.Creation.Template != 3900 || o.Creation.VMID != 3000 {
			b, _ := json.Marshal(o)
			t.Fatalf("lost original reservation or replay: %s writes=%v", b, f.writes)
		}
	}
}

func TestW6DestroyReadback(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"denied-inventory", "null-inventory", "partial-inventory", "occupied-id", "lost-reply", "lost-task-read", "changed-host", "changed-node"} {
		t.Run(variant, func(t *testing.T) {
			cfg := testConfig(t)
			f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
			s := lxcServer(t, f, cfg)
			if _, err := s.CreateWorker(context.Background(), lxcRequest()); err != nil {
				t.Fatal(err)
			}
			ssh := unitCustody(t, s)
			p := s.proxmox.(*ProxmoxHTTP)
			if variant == "lost-reply" {
				f.lose = "destroy"
			} else {
				f.taskPhase = "vzdestroy"
				f.taskStatus = "running"
				f.taskExit = ""
			}
			if err := s.DestroyWorker(context.Background(), DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatalf("destroy not UNKNOWN: %v", err)
			}
			before := recoveryJournal(t, cfg.StatePath).Operations["c1:attempt:1:destroy"]
			// The original source/target binding must be present before any restart.
			data, _ := json.Marshal(before)
			var fields map[string]json.RawMessage
			json.Unmarshal(data, &fields)
			if len(fields["Destruction"]) == 0 || string(fields["Destruction"]) == "null" {
				t.Error("destroy has no durable original guest binding")
			}
			f.taskStatus, f.taskExit, f.lose = "stopped", "OK", ""
			if variant == "changed-host" {
				p.workerHosts[3000] = WorkerHost{Host: "other.example.invalid", HostKey: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}
			}
			if variant == "changed-node" {
				p.node = "other-node"
			}
			p.client.Transport = w6Transport(func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "/cluster/resources") {
					switch variant {
					case "denied-inventory":
						return w6Response(r, 403, `{"errors":{"reason":"synthetic denied"}}`)
					case "null-inventory":
						return w6Response(r, 200, `{"data":null}`)
					case "partial-inventory":
						return w6Response(r, 200, `{"data":[{"vmid":3900}]}`)
					case "occupied-id":
						return w6Response(r, 200, `{"data":[{"vmid":3000,"node":"pve-node","type":"qemu"}]}`)
					}
				}
				if variant == "lost-task-read" && strings.Contains(r.URL.Path, "/tasks/") {
					return w6Response(r, 404, `{"data":null}`)
				}
				return f.RoundTrip(r)
			})
			for i := 0; i < 2; i++ {
				s = NewServer(p, ssh, cfg, NullAudit())
				if _, err := s.reconcile(context.Background(), "c1", "c1:attempt:1:destroy"); !errors.Is(err, ErrOutcomeUncertain) {
					t.Errorf("unproven destroy settled: %v", err)
				}
				if err := s.DestroyWorker(context.Background(), DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}); !errors.Is(err, ErrOutcomeUncertain) {
					t.Errorf("UNKNOWN repeated: %v", err)
				}
				j := recoveryJournal(t, cfg.StatePath)
				o := j.Operations["c1:attempt:1:destroy"]
				if len(f.writes) != 4 || !o.Unknown || o.Receipt != before.Receipt || j.Operations["c1:attempt:1:create"].Released {
					t.Fatalf("destroy replayed or reservation released: %+v writes=%v", o, f.writes)
				}
			}
		})
	}
}

func TestW6LifecycleHTTP(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"memory", "tls"} {
		t.Run(mode, func(t *testing.T) {
			for _, step := range []string{"clone", "config", "boot"} {
				t.Run(step, func(t *testing.T) {
					for _, body := range []string{`{}`, `{"data":null}`, `{"data":{"description":null}}`, `{"data":{},"data":null}`} {
						t.Run(body, func(t *testing.T) {
							cfg := testConfig(t)
							f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
							s := lxcServer(t, f, cfg)
							p := s.proxmox.(*ProxmoxHTTP)
							p.client = w6Client(t, mode, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
								if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/config") && len(f.writes) > 0 && f.writes[len(f.writes)-1] == step {
									io.WriteString(w, body)
									return
								}
								response, err := f.RoundTrip(r)
								if err != nil {
									w.WriteHeader(503)
									io.WriteString(w, `{"errors":{"reason":"synthetic failure"}}`)
									return
								}
								defer response.Body.Close()
								w.WriteHeader(response.StatusCode)
								io.Copy(w, response.Body)
							}))
							if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) {
								t.Fatalf("partial readback accepted: %v", err)
							}
							count := map[string]int{"clone": 1, "config": 2, "boot": 3}[step]
							for i := 0; i < 2; i++ {
								s = NewServer(p, newFakeSSH(), cfg, NullAudit())
								if _, err := s.ReconcileCreate(context.Background(), "c1", 1); !errors.Is(err, ErrOutcomeUncertain) {
									t.Fatalf("partial readback settled on restart: %v", err)
								}
								o := recoveryJournal(t, cfg.StatePath).Operations[lxcRequest().IdempotencyKey]
								if !o.Unknown || len(f.writes) != count {
									t.Fatalf("readback replayed mutation: %v", f.writes)
								}
								for n, issued := range []string{"clone", "config", "boot"} {
									if n < count && f.writes[n] != issued {
										t.Fatalf("wrong issuance sequence: %v", f.writes)
									}
								}
							}
						})
					}
				})
			}
		})
	}
}

func TestW6JournalCrashBetweenSteps(t *testing.T) {
	t.Parallel()
	for _, cut := range []string{"clone-receipt", "clone-observed", "config-receipt", "config-observed", "boot-receipt", "boot-observed"} {
		t.Run(cut, func(t *testing.T) {
			cfg := testConfig(t)
			f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
			s := lxcServer(t, f, cfg)
			crashed := false
			s.journalFault = func(point string) error {
				if point != "journal_renamed" || crashed {
					return nil
				}
				o := s.operations[lxcRequest().IdempotencyKey]
				if o == nil || o.Creation == nil {
					return nil
				}
				c := o.Creation
				reached := map[string]bool{"clone-receipt": c.Clone.Receipt != "", "clone-observed": c.Clone.Observed, "config-receipt": c.Config.Receipt != "", "config-observed": c.Config.Observed, "boot-receipt": c.Boot.Receipt != "", "boot-observed": c.Boot.Observed}[cut]
				if reached {
					crashed = true
					return errors.New("synthetic crash after durable receipt")
				}
				return nil
			}
			if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) || !crashed {
				t.Fatalf("crash not reached: %v", err)
			}
			original := recoveryJournal(t, cfg.StatePath).Operations[lxcRequest().IdempotencyKey]
			if !original.Unknown {
				t.Fatal("crash escaped UNKNOWN")
			}
			// Until readback is available, restarting must retain the reservation and
			// exact receipts, without replaying the already submitted step.
			p := s.proxmox.(*ProxmoxHTTP)
			p.client.Transport = w6Transport(func(r *http.Request) (*http.Response, error) {
				return w6Response(r, 403, `{"errors":{"reason":"synthetic denied"}}`)
			})
			s = NewServer(p, newFakeSSH(), cfg, NullAudit())
			before := len(f.writes)
			if _, err := s.ReconcileCreate(context.Background(), "c1", 1); !errors.Is(err, ErrOutcomeUncertain) || len(f.writes) != before {
				t.Fatalf("denied read replayed or settled: %v", err)
			}
			p.client.Transport = f
			s = NewServer(p, newFakeSSH(), cfg, NullAudit())
			if _, err := s.ReconcileCreate(context.Background(), "c1", 1); err != nil {
				t.Fatal(err)
			}
			final := recoveryJournal(t, cfg.StatePath).Operations[lxcRequest().IdempotencyKey]
			if final.Unknown || len(f.writes) != 3 || strings.Join(f.writes, ",") != "clone,config,boot" || final.Creation.Clone.Receipt != original.Creation.Clone.Receipt {
				t.Fatalf("original identity lost or mutation replayed: %+v", final)
			}
		})
	}
}

func TestW6AmbiguousGuestMetadata(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK", readFail: "clone"}
	s := lxcServer(t, f, cfg)
	if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	f.readFail = ""
	f.metadata = strings.Replace(f.metadata, `"VMID":3000`, `"VMID":3001,"VMID":3000`, 1)
	s = lxcServer(t, f, cfg)
	if _, err := s.ReconcileCreate(context.Background(), "c1", 1); !errors.Is(err, ErrOutcomeUncertain) || len(f.writes) != 1 {
		t.Fatalf("ambiguous target identity accepted: %v writes=%v", err, f.writes)
	}
}

func TestW6PartialPoolInventory(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
	s := lxcServer(t, f, cfg)
	p := s.proxmox.(*ProxmoxHTTP)
	p.client.Transport = w6Transport(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/pools/") {
			return w6Response(r, 200, `{"data":{"members":[{"vmid":3900},{"vmid":3000,"node":"pve-node","type":"lxc"}]}}`)
		}
		return f.RoundTrip(r)
	})
	if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("partial inventory accepted: %v", err)
	}
	s = NewServer(p, newFakeSSH(), cfg, NullAudit())
	if _, err := s.ReconcileCreate(context.Background(), "c1", 1); !errors.Is(err, ErrOutcomeUncertain) || len(f.writes) != 1 {
		t.Fatalf("partial inventory settled or repeated: %v %v", err, f.writes)
	}
}
