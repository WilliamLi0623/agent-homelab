package opsmcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

type x3Clock struct {
	now     time.Time
	sleeps  []time.Duration
	onSleep func(context.Context)
}

func (c *x3Clock) Now() time.Time { return c.now }
func (c *x3Clock) Sleep(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.sleeps = append(c.sleeps, delay)
	if c.onSleep != nil {
		c.onSleep(ctx)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c.now = c.now.Add(delay)
	return nil
}

var x3Receipts = map[string]string{
	"clone":   w6Clone,
	"config":  "UPID:pve-node:001:002:006:vzconfig:3000:<user>:",
	"boot":    "UPID:pve-node:001:002:004:vzstart:3000:<user>:",
	"destroy": "UPID:pve-node:001:002:005:vzdestroy:3000:<user>:",
}

// Reuse W4's validating mutation fake; script only the original task's GETs.
type x3Platform struct {
	*lxcPlatform
	step    string
	reads   []string
	pending int // -1 means running forever
	status  func(*http.Request, string) (*http.Response, error)
}

func x3TaskBody(receipt, status, exit string) string {
	parts := strings.Split(receipt, ":")
	start, _ := strconv.ParseUint(parts[4], 16, 64)
	data := map[string]any{"upid": receipt, "node": parts[1], "pid": 1, "pstart": 2,
		"starttime": start, "type": parts[5], "id": parts[6], "user": parts[7], "status": status}
	if status == "stopped" {
		data["exitstatus"] = exit
	}
	b, _ := json.Marshal(map[string]any{"data": data})
	return string(b)
}

func (f *x3Platform) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.Contains(r.URL.Path, "/tasks/") {
		receipt := strings.TrimSuffix(strings.Split(r.URL.Path, "/tasks/")[1], "/status")
		if receipt == x3Receipts[f.step] {
			if r.Method != http.MethodGet || r.URL.RawQuery != "" {
				f.t.Fatal("poll is not a read")
			}
			j := recoveryJournal(f.t, f.statePath)
			o := j.Operations[lxcRequest().IdempotencyKey]
			saved := ""
			if f.step == "destroy" {
				o = j.Operations["c1:attempt:1:destroy"]
				if o != nil {
					saved = o.Receipt
				}
			} else if o != nil && o.Creation != nil {
				saved = map[string]creationStep{"clone": o.Creation.Clone, "config": o.Creation.Config, "boot": o.Creation.Boot}[f.step].Receipt
			}
			if o == nil || saved != receipt {
				f.t.Fatal("poll before durable original UPID")
			}
			f.reads = append(f.reads, receipt)
			body := x3TaskBody(receipt, "stopped", "OK")
			if f.pending < 0 || len(f.reads) <= f.pending {
				body = x3TaskBody(receipt, "running", "")
			}
			if f.status != nil {
				return f.status(r, body)
			}
			return w6Response(r, 200, body)
		}
	}
	response, err := f.lxcPlatform.RoundTrip(r)
	if err == nil && f.step == "config" && r.Method == http.MethodPut && response.StatusCode == 200 {
		_ = response.Body.Close()
		b, _ := json.Marshal(map[string]any{"data": x3Receipts["config"]})
		return w6Response(r, 200, string(b))
	}
	return response, err
}

func x3Fixture(t *testing.T, step string) (*Server, *x3Platform) {
	t.Helper()
	f := &x3Platform{lxcPlatform: &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}, step: step}
	s := lxcServer(t, f.lxcPlatform, testConfig(t))
	s.proxmox.(*ProxmoxHTTP).client.Transport = f
	if step == "destroy" {
		if _, err := s.CreateWorker(context.Background(), lxcRequest()); err != nil {
			t.Fatal(err)
		}
		unitCustody(t, s)
	}
	return s, f
}

func x3Call(ctx context.Context, s *Server, step string, reconcile bool) error {
	if reconcile {
		key := lxcRequest().IdempotencyKey
		if step == "destroy" {
			key = "c1:attempt:1:destroy"
		}
		_, err := s.reconcile(ctx, "c1", key)
		return err
	}
	if step == "destroy" {
		return s.DestroyWorker(ctx, DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"})
	}
	_, err := s.CreateWorker(ctx, lxcRequest())
	return err
}

func x3Writes(t *testing.T, f *x3Platform, completed bool) {
	t.Helper()
	want := map[string]string{"clone": "clone", "config": "clone,config", "boot": "clone,config,boot", "destroy": "clone,config,boot,destroy"}[f.step]
	if completed && f.step != "destroy" {
		want = "clone,config,boot"
	}
	if strings.Join(f.writes, ",") != want {
		t.Fatalf("submissions = %v, want %s", f.writes, want)
	}
}

func TestX3RunningThenOK(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"clone", "config", "boot", "destroy"} {
		t.Run(step, func(t *testing.T) {
			s, f := x3Fixture(t, step)
			f.pending = 1
			if err := x3Call(context.Background(), s, step, false); err != nil {
				t.Fatalf("running then OK must complete in one call: %v", err)
			}
			if len(f.reads) < 2 {
				t.Fatal("did not wait for original task")
			}
			x3Writes(t, f, true)
			if err := x3Call(context.Background(), s, step, false); err != nil {
				t.Fatal(err)
			}
			x3Writes(t, f, true)
		})
	}
}

func TestX3DeniedStatusRetainsOriginal(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"clone", "config", "boot", "destroy"} {
		t.Run(step, func(t *testing.T) {
			s, f := x3Fixture(t, step)
			f.status = func(r *http.Request, _ string) (*http.Response, error) { return w6Response(r, 403, `{"data":null}`) }
			if err := x3Call(context.Background(), s, step, false); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal(err)
			}
			x3Writes(t, f, false)
			f.status = nil
			s = NewServer(s.proxmox, s.ssh, s.config, NullAudit())
			if err := x3Call(context.Background(), s, step, true); err != nil {
				t.Fatal(err)
			}
			x3Writes(t, f, true)
		})
	}
}

func x3Unknown(t *testing.T, s *Server, f *x3Platform, failed bool) {
	t.Helper()
	j := recoveryJournal(t, s.config.StatePath)
	key := lxcRequest().IdempotencyKey
	if f.step == "destroy" {
		key = "c1:attempt:1:destroy"
	}
	o := j.Operations[key]
	if o == nil || !o.Unknown || o.Completed != nil || o.Released || j.Operations[lxcRequest().IdempotencyKey].Released {
		t.Fatal("unproven task released its original reservation")
	}
	receipt := o.Receipt
	var record any = o.Destruction
	if f.step != "destroy" {
		step := map[string]creationStep{"clone": o.Creation.Clone, "config": o.Creation.Config, "boot": o.Creation.Boot}[f.step]
		receipt, record = step.Receipt, step
		if step.Observed {
			t.Fatal("unproven task marked observed")
		}
	}
	if receipt != x3Receipts[f.step] {
		t.Fatalf("original UPID lost: %q", receipt)
	}
	b, _ := json.Marshal(record)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(b, &fields)
	if (string(fields["Failed"]) == "true") != failed {
		t.Fatalf("failure record = %s, want failed=%v", b, failed)
	}
	x3Writes(t, f, false)
}

func TestX3BoundedWaitAndResume(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"clone", "config", "boot", "destroy"} {
		for _, cut := range []string{"limit", "cancel", "crash"} {
			t.Run(step+"/"+cut, func(t *testing.T) {
				s, f := x3Fixture(t, step)
				p := s.proxmox.(*ProxmoxHTTP)
				p.taskWaitTimeout, p.taskPollInterval = 2500*time.Millisecond, time.Second
				clock := &x3Clock{}
				p.taskClock = clock
				f.pending = -1
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				const crash = "synthetic process crash during task sleep"
				clock.onSleep = func(context.Context) {
					if cut == "cancel" {
						cancel()
					}
					if cut == "crash" {
						panic(crash)
					}
				}
				func() {
					defer func() {
						if got := recover(); got != nil && (cut != "crash" || got != crash) {
							panic(got)
						} else if cut == "crash" && got == nil {
							t.Error("crash point not reached")
						}
					}()
					if err := x3Call(ctx, s, step, false); !errors.Is(err, ErrOutcomeUncertain) {
						t.Fatalf("wait did not retain UNKNOWN: %v", err)
					}
				}()
				x3Unknown(t, s, f, false)
				if cut == "limit" && (clock.Now().Sub(time.Time{}) != 2500*time.Millisecond || len(f.reads) != 3 || len(clock.sleeps) != 3 || clock.sleeps[2] != 500*time.Millisecond) {
					t.Fatalf("wait exceeded/reset budget: reads=%d sleeps=%v elapsed=%v", len(f.reads), clock.sleeps, clock.Now().Sub(time.Time{}))
				}
				if cut != "limit" && len(f.reads) != 1 {
					t.Fatalf("read after interruption: %v", f.reads)
				}
				// An ordinary replay remains UNKNOWN and issues no read or write.
				reads := len(f.reads)
				if err := x3Call(context.Background(), s, step, false); !errors.Is(err, ErrOutcomeUncertain) || len(f.reads) != reads {
					t.Fatal("mutation replay changed UNKNOWN")
				}
				// Rebuild both adapter and server using only durable journal state.
				pc := ProxmoxHTTPConfig{BaseURL: p.baseURL, Node: p.node, Pool: p.pool, WorkerHosts: p.workerHosts, Client: &http.Client{Transport: f}}
				p = NewProxmoxHTTP(pc)
				p.taskClock = &x3Clock{}
				s = NewServer(p, s.ssh, s.config, NullAudit())
				f.pending = 0
				if err := x3Call(context.Background(), s, step, true); err != nil {
					t.Fatalf("original UPID did not resume: %v", err)
				}
				if len(f.reads) <= reads {
					t.Fatal("restart did not read original UPID")
				}
				x3Writes(t, f, true)
			})
		}
	}
}

func TestX3UnprovenStatus(t *testing.T) {
	t.Parallel()
	variants := []string{"foreign-upid", "foreign-vmid", "foreign-type", "foreign-node", "foreign-user", "foreign-pid", "duplicate", "alias", "null", "null-field", "partial", "missing-exit", "null-exit", "running-exit", "malformed", "denied", "missing", "server-error", "transport-error"}
	for _, step := range []string{"clone", "config", "boot", "destroy"} {
		for _, variant := range variants {
			t.Run(step+"/"+variant, func(t *testing.T) {
				s, f := x3Fixture(t, step)
				f.status = func(r *http.Request, body string) (*http.Response, error) {
					switch variant {
					case "foreign-upid":
						body = strings.Replace(body, "UPID:pve-node:001", "UPID:pve-node:099", 1)
					case "foreign-vmid":
						body = strings.Replace(body, `"id":"`+strings.Split(x3Receipts[step], ":")[6]+`"`, `"id":"3001"`, 1)
					case "foreign-type":
						body = strings.Replace(body, `"type":"`+strings.Split(x3Receipts[step], ":")[5]+`"`, `"type":"qmstart"`, 1)
					case "foreign-node":
						body = strings.Replace(body, `"node":"pve-node"`, `"node":"other-node"`, 1)
					case "foreign-user":
						body = strings.Replace(body, `"user":"\u003cuser\u003e"`, `"user":"other"`, 1)
					case "foreign-pid":
						body = strings.Replace(body, `"pid":1`, `"pid":99`, 1)
					case "duplicate":
						body = strings.Replace(body, `"status":"stopped"`, `"status":"running","status":"stopped"`, 1)
					case "alias":
						body = strings.Replace(body, `"status":"stopped"`, `"status":"running","ſtatus":"stopped"`, 1)
					case "null":
						body = `{"data":null}`
					case "null-field":
						body = strings.Replace(body, `"pid":1`, `"pid":null`, 1)
					case "partial":
						body = `{"data":{"status":"stopped","exitstatus":"OK"}}`
					case "missing-exit":
						body = strings.Replace(body, `"exitstatus":"OK",`, "", 1)
					case "null-exit":
						body = strings.Replace(body, `"exitstatus":"OK"`, `"exitstatus":null`, 1)
					case "running-exit":
						body = strings.Replace(body, `"status":"stopped"`, `"status":"running"`, 1)
					case "malformed":
						body = `{"data":`
					case "denied":
						return w6Response(r, 403, body)
					case "missing":
						return w6Response(r, 404, body)
					case "server-error":
						return w6Response(r, 503, body)
					case "transport-error":
						return nil, errors.New("synthetic interrupted read")
					}
					return w6Response(r, 200, body)
				}
				if err := x3Call(context.Background(), s, step, false); !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatalf("unproven status accepted: %v", err)
				}
				x3Unknown(t, s, f, false)
				s = NewServer(s.proxmox, s.ssh, s.config, NullAudit())
				if err := x3Call(context.Background(), s, step, true); !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatalf("unproven status reconciled: %v", err)
				}
				x3Unknown(t, s, f, false)
				if len(f.reads) != 2 {
					t.Fatalf("unproven evidence polled repeatedly: %d", len(f.reads))
				}
			})
		}
	}
}

func TestX3FailedTaskIsDurable(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"clone", "config", "boot", "destroy"} {
		for _, exit := range []string{"synthetic failure", "ok", "OK ", ""} {
			t.Run(step+"/"+exit, func(t *testing.T) {
				s, f := x3Fixture(t, step)
				f.status = func(r *http.Request, _ string) (*http.Response, error) {
					return w6Response(r, 200, x3TaskBody(x3Receipts[step], "stopped", exit))
				}
				if err := x3Call(context.Background(), s, step, false); !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatal(err)
				}
				x3Unknown(t, s, f, true)
				// Contradictory later OK cannot erase durable terminal failure.
				f.status = nil
				s = NewServer(s.proxmox, s.ssh, s.config, NullAudit())
				if err := x3Call(context.Background(), s, step, true); !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatal("failure was forgotten on restart", err)
				}
				x3Unknown(t, s, f, true)
			})
		}
	}
}

func TestX3FailedTaskDuringReconciliation(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"clone", "config", "boot", "destroy"} {
		t.Run(step, func(t *testing.T) {
			s, f := x3Fixture(t, step)
			f.pending = -1
			if err := x3Call(context.Background(), s, step, false); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal(err)
			}
			f.status = func(r *http.Request, _ string) (*http.Response, error) {
				return w6Response(r, 200, x3TaskBody(x3Receipts[step], "stopped", "synthetic failure"))
			}
			s = NewServer(s.proxmox, s.ssh, s.config, NullAudit())
			if err := x3Call(context.Background(), s, step, true); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal(err)
			}
			x3Unknown(t, s, f, true)
		})
	}
}

func TestX3WaitPolicy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		timeout, interval time.Duration
	}{
		{"negative-timeout", -time.Second, time.Second},
		{"excessive-timeout", 10*time.Minute + 1, time.Second},
		{"negative-interval", time.Minute, -time.Second},
		{"busy-poll", time.Minute, time.Millisecond},
		{"excessive-interval", time.Minute, 6 * time.Second},
		{"interval-over-timeout", time.Second, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &lxcPlatform{t: t}
			p := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: "https://pve-node.example.invalid", Node: "pve-node", Pool: PoolCodexWorkers,
				WorkerHosts: map[int]WorkerHost{3000: {Host: "worker-1", HostKey: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}},
				Client:      &http.Client{Transport: f}, TaskWaitTimeout: tc.timeout, TaskPollInterval: tc.interval})
			if _, err := p.planCreate(context.Background(), lxcRequest(), 3000); err == nil {
				t.Fatal("invalid create policy accepted")
			}
			ctx := context.WithValue(context.Background(), destroyReceiptContext{}, func(string) error { return nil })
			if err := p.DestroyGuest(ctx, 3000, "c1:attempt:1:destroy"); err == nil {
				t.Fatal("invalid destroy policy accepted")
			}
			if len(f.writes) != 0 {
				t.Fatal("invalid wait policy allowed mutation")
			}
		})
	}
	p := NewProxmoxHTTP(ProxmoxHTTPConfig{})
	if !p.validTaskWait() || p.taskWaitTimeout != 2*time.Minute || p.taskPollInterval != time.Second {
		t.Fatal("unsafe default wait policy")
	}
}

func TestX3WaitBoundsInFlightRead(t *testing.T) {
	t.Parallel()
	for step, receipt := range x3Receipts {
		for _, bound := range []string{"deployment", "caller", "cancellation"} {
			t.Run(step+"/"+bound, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				limit := 50 * time.Millisecond
				if bound == "caller" {
					var end context.CancelFunc
					ctx, end = context.WithTimeout(ctx, 25*time.Millisecond)
					defer end()
					limit = time.Second
				}
				reads := 0
				p := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: "https://pve-node.example.invalid", Node: "pve-node", TaskWaitTimeout: limit, TaskPollInterval: 10 * time.Millisecond,
					Client: &http.Client{Transport: w6Transport(func(r *http.Request) (*http.Response, error) {
						reads++
						if r.Method != http.MethodGet || !strings.Contains(r.URL.Path, receipt) {
							t.Fatal("wait changed identity or mutated")
						}
						deadline, ok := r.Context().Deadline()
						if !ok || time.Until(deadline) > limit {
							t.Fatal("HTTP read has no bounded deadline")
						}
						if bound == "cancellation" {
							cancel()
						}
						<-r.Context().Done()
						return nil, r.Context().Err()
					})}})
				parts := strings.Split(receipt, ":")
				id, _ := strconv.Atoi(parts[6])
				start := time.Now()
				if done, err := p.waitTask(ctx, receipt, id, parts[5]); done || !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatal("interrupted read settled", err)
				}
				if reads != 1 || time.Since(start) > 500*time.Millisecond {
					t.Fatal("HTTP read exceeded caller/deployment bound")
				}
			})
		}
	}
}

func TestX3CreateSharesTotalBudget(t *testing.T) {
	t.Parallel()
	s, f := x3Fixture(t, "clone")
	p := s.proxmox.(*ProxmoxHTTP)
	p.taskWaitTimeout, p.taskPollInterval = 1500*time.Millisecond, time.Second
	clock := &x3Clock{}
	p.taskClock = clock
	reads := map[string]int{}
	p.client.Transport = w6Transport(func(r *http.Request) (*http.Response, error) {
		response, err := f.lxcPlatform.RoundTrip(r)
		if err == nil && strings.Contains(r.URL.Path, "/tasks/") {
			reads[r.URL.Path]++
			if reads[r.URL.Path] == 1 {
				_ = response.Body.Close()
				receipt := strings.TrimSuffix(strings.Split(r.URL.Path, "/tasks/")[1], "/status")
				return w6Response(r, 200, x3TaskBody(receipt, "running", ""))
			}
		}
		return response, err
	})
	if err := x3Call(context.Background(), s, "clone", false); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("successor restarted wait budget", err)
	}
	if clock.Now().Sub(time.Time{}) != 1500*time.Millisecond {
		t.Fatal("total budget exceeded")
	}
	f.step = "boot"
	x3Unknown(t, s, f, false)
}

func TestX3RealSleeperCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (realTaskWaitClock{}).Sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatal("sleep ignored cancellation", err)
	}
}

func TestX3DestroySharesTotalBudget(t *testing.T) {
	t.Parallel()
	s, f := x3Fixture(t, "destroy")
	p := s.proxmox.(*ProxmoxHTTP)
	p.taskWaitTimeout, p.taskPollInterval = 1500*time.Millisecond, time.Second
	clock := &x3Clock{}
	p.taskClock = clock
	f.pending = 1
	f.status = func(r *http.Request, body string) (*http.Response, error) {
		// A contradictory later pending read must not buy another wait budget.
		if len(f.reads) >= 3 {
			body = x3TaskBody(x3Receipts["destroy"], "running", "")
		}
		return w6Response(r, 200, body)
	}
	if err := x3Call(context.Background(), s, "destroy", false); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	if elapsed := clock.Now().Sub(time.Time{}); elapsed != 1500*time.Millisecond {
		t.Fatalf("destroy restarted total wait budget: %v", elapsed)
	}
	x3Unknown(t, s, f, false)
}

func TestX3LateReadCannotSettle(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"clone", "config", "boot", "destroy"} {
		t.Run(step, func(t *testing.T) {
			s, f := x3Fixture(t, step)
			p := s.proxmox.(*ProxmoxHTTP)
			clock := &x3Clock{}
			p.taskClock = clock
			f.status = func(r *http.Request, body string) (*http.Response, error) {
				clock.now = clock.now.Add(p.taskWaitTimeout)
				return w6Response(r, 200, body)
			}
			if err := x3Call(context.Background(), s, step, false); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal(err)
			}
			x3Unknown(t, s, f, false)
		})
	}
}
