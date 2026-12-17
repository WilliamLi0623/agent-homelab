package opsmcp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
)

const x3ReceiptCrash = "synthetic crash after decoding reply, before saving receipt"

type x3CrashOnClose struct{ io.ReadCloser }

func (b x3CrashOnClose) Close() error {
	_ = b.ReadCloser.Close()
	panic(x3ReceiptCrash)
}

// Reproduce B1 using the real Server, HTTP adapter, journal and W4/X3
// validating platform. Only the mutation reply is interrupted: the platform
// has already applied its visible effect, but its async task is still running.
func TestX3LostTaskReply(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"clone", "config", "boot", "destroy"} {
		for _, cut := range []string{"lost-reply", "crash-before-save"} {
			t.Run(step+"/"+cut, func(t *testing.T) {
				s, f := x3Fixture(t, step)
				f.pending = -1
				p := s.proxmox.(*ProxmoxHTTP)
				interrupted := false
				p.client.Transport = w6Transport(func(r *http.Request) (*http.Response, error) {
					response, err := f.RoundTrip(r)
					if err == nil && r.Method != http.MethodGet && len(f.writes) > 0 && f.writes[len(f.writes)-1] == step {
						if interrupted || response.StatusCode != http.StatusOK {
							t.Fatal("interruption did not follow exactly one accepted submission")
						}
						interrupted = true
						if cut == "crash-before-save" {
							// requestResult closes after decoding, before its caller can
							// save the receipt. Restart must use the on-disk intent.
							response.Body = x3CrashOnClose{response.Body}
							return response, nil
						}
						_ = response.Body.Close()
						return nil, io.ErrUnexpectedEOF
					}
					return response, err
				})
				func() {
					defer func() {
						if got := recover(); got != nil {
							if cut != "crash-before-save" || got != x3ReceiptCrash {
								panic(got)
							}
						} else if cut == "crash-before-save" {
							t.Error("crash point not reached")
						}
					}()
					if err := x3Call(context.Background(), s, step, false); !errors.Is(err, ErrOutcomeUncertain) {
						t.Fatalf("lost reply returned %v", err)
					}
				}()
				if !interrupted {
					t.Fatal("reply was not interrupted")
				}
				x3MissingReceipt(t, s, f)
				// Both ordinary replay and explicit reconciliation must retain the
				// reservation. Later task completion cannot supply a lost identity.
				for _, status := range []string{"running", "failed", "OK"} {
					if status != "running" {
						f.pending = 0
						f.status = func(r *http.Request, _ string) (*http.Response, error) {
							return w6Response(r, 200, x3TaskBody(x3Receipts[step], "stopped", status))
						}
					}
					// Rebuild the adapter too; no in-memory receipt survives.
					p = NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: p.baseURL, Node: p.node, Pool: p.pool,
						WorkerHosts: p.workerHosts, Client: &http.Client{Transport: f}})
					p.taskClock = &x3Clock{}
					s = NewServer(p, s.ssh, s.config, NullAudit())
					for _, reconcile := range []bool{false, true, true} {
						if err := x3Call(context.Background(), s, step, reconcile); !errors.Is(err, ErrOutcomeUncertain) {
							t.Errorf("status=%s reconcile=%v: missing receipt settled: %v; writes=%v task reads=%d",
								status, reconcile, err, f.writes, len(f.reads))
						}
						x3MissingReceipt(t, s, f)
					}
				}
			})
		}
	}
}

func x3MissingReceipt(t *testing.T, s *Server, f *x3Platform) {
	t.Helper()
	j := recoveryJournal(t, s.config.StatePath)
	key := lxcRequest().IdempotencyKey
	if f.step == "destroy" {
		key = "c1:attempt:1:destroy"
	}
	o, create := j.Operations[key], j.Operations[lxcRequest().IdempotencyKey]
	if o == nil || !o.Unknown || o.Completed != nil || o.Released || create == nil || create.Released {
		t.Fatal("missing receipt lost UNKNOWN or released its reservation")
	}
	if f.step == "destroy" {
		if o.Receipt != "" || !validDestruction(o, create) || o.Destruction.Failed {
			t.Fatal("lost destroy receipt changed its durable intent")
		}
	} else {
		c := o.Creation
		if c == nil {
			t.Fatal("lost durable creation intent")
		}
		got := map[string]creationStep{"clone": c.Clone, "config": c.Config, "boot": c.Boot}[f.step]
		if !got.Intent || got.Receipt != "" || got.Observed || got.Failed ||
			(f.step == "clone" && c.Config.Intent) || (f.step == "config" && c.Boot.Intent) {
			t.Fatalf("missing receipt acquired completion evidence or a successor: %+v", c)
		}
	}
	if len(f.reads) != 0 {
		t.Fatal("missing original identity was guessed")
	}
	x3Writes(t, f, false)
}

func TestX3LegacyConfigReadbackCannotAuthorizeBoot(t *testing.T) {
	t.Parallel()
	for _, observed := range []bool{false, true} {
		t.Run(map[bool]string{false: "unobserved", true: "observed"}[observed], func(t *testing.T) {
			f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK", readFail: "config"}
			s := lxcServer(t, f, testConfig(t))
			if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal(err)
			}
			// Model a legacy journal written by the old readback shortcut. No
			// pre-submission synchronous contract was saved with this marker.
			unlock, err := s.lockJournal()
			if err != nil {
				t.Fatal(err)
			}
			c := s.operations[lxcRequest().IdempotencyKey].Creation
			c.Config.Receipt, c.Config.Observed = "readback", observed
			err = s.save()
			unlock()
			if err != nil {
				t.Fatal(err)
			}
			f.readFail = ""
			s = lxcServer(t, f, s.config)
			if _, err := s.ReconcileCreate(context.Background(), "c1", 1); !errors.Is(err, ErrOutcomeUncertain) {
				t.Errorf("legacy readback authorized boot: %v", err)
			}
			if len(f.writes) != 2 || f.running {
				t.Fatal("legacy marker allowed a successor")
			}
			o := recoveryJournal(t, s.config.StatePath).Operations[lxcRequest().IdempotencyKey]
			if !o.Unknown || o.Released || o.Completed != nil || o.Creation.Boot.Intent {
				t.Fatal("legacy marker released the reservation")
			}
		})
	}
}
