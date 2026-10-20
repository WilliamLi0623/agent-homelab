package opsmcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// Exercise the real HTTP adapter without sockets. Every platform value is
// synthetic; the fake records actual requests, including refused replays.
type lxcPlatform struct {
	t            *testing.T
	exists       bool
	tagged       bool
	running      bool
	metadata     string
	writes       []string
	taskStatus   string
	taskExit     string
	foreign      bool
	lose         string
	readFail     string
	occupied     bool
	statePath    string
	taskPhase    string
	receipts     map[string]string
	leaveStopped bool
	loseBefore   bool
}

func (f *lxcPlatform) RoundTrip(r *http.Request) (*http.Response, error) {
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	reply := func(code int, data any) (*http.Response, error) {
		b, _ := json.Marshal(map[string]any{"data": data})
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(b))), Request: r}, nil
	}
	if strings.Contains(path, "/qemu/") {
		return reply(500, nil)
	}
	if r.Method != http.MethodGet {
		step := ""
		switch {
		case strings.HasSuffix(path, "/clone"):
			step = "clone"
		case strings.HasSuffix(path, "/config"):
			step = "config"
		case strings.HasSuffix(path, "/status/start"):
			step = "boot"
		case r.Method == http.MethodDelete:
			step = "destroy"
		}
		f.writes = append(f.writes, step)
		if step == "" {
			f.t.Errorf("unexpected mutation: %s %s", r.Method, path)
		}
		if r.Header.Get("Idempotency-Key") != "c1:attempt:1:create" && step != "destroy" {
			f.t.Error("lost original create identity")
		}
		if f.statePath != "" && step != "destroy" {
			data, err := os.ReadFile(f.statePath)
			var j journal
			if err != nil || json.Unmarshal(data, &j) != nil {
				f.t.Error("mutation without durable step intent")
			} else {
				o := j.Operations["c1:attempt:1:create"]
				if o == nil || o.Creation == nil {
					f.t.Error("missing create receipt")
				} else {
					c := o.Creation
					s := map[string]creationStep{"clone": c.Clone, "config": c.Config, "boot": c.Boot}[step]
					if !o.Unknown || !s.Intent || s.Receipt != "" || s.Observed ||
						step == "config" && (!c.Clone.Observed || c.Clone.Receipt == "") ||
						step == "boot" && (!c.Config.Observed || c.Config.Receipt == "") {
						f.t.Error("step dispatched without durable predecessor readback and fresh intent")
					}
				}
			}
		}
		_ = r.ParseForm()
		if f.loseBefore && f.lose == step {
			return nil, errors.New("synthetic interruption before effect")
		}
		var data any
		switch step {
		case "clone":
			if f.exists || path != "/nodes/pve-node/lxc/3900/clone" || r.Form.Get("newid") != "3000" {
				f.t.Error("clone target/source is not the allocated LXC")
			}
			f.exists = true
			f.metadata = r.Form.Get("description")
			data = "UPID:pve-node:001:002:003:vzclone:3900:<user>:"
		case "config":
			f.tagged = true
			f.metadata = r.Form.Get("description")
		case "boot":
			f.running = !f.leaveStopped
			data = "UPID:pve-node:001:002:004:vzstart:3000:<user>:"
		case "destroy":
			f.exists = false
			data = "UPID:pve-node:001:002:005:vzdestroy:3000:<user>:"
		}
		if f.foreign && data != nil {
			data = strings.ReplaceAll(data.(string), "pve-node", "foreign-node")
		}
		if receipt, ok := f.receipts[step]; ok {
			data = receipt
		}
		if f.lose == step {
			return nil, errors.New("synthetic lost reply")
		}
		return reply(200, data)
	}
	switch {
	case path == "/cluster/resources":
		if f.exists || f.occupied {
			kind := "lxc"
			if f.occupied {
				kind = "qemu"
			}
			return reply(200, []any{map[string]any{"vmid": 3000, "node": "pve-node", "pool": PoolCodexWorkers, "type": kind}})
		}
		return reply(200, []any{})
	case strings.Contains(path, "/tasks/"):
		if f.taskPhase != "" && !strings.Contains(path, ":"+f.taskPhase+":") {
			return reply(200, map[string]any{"status": "stopped", "exitstatus": "OK"})
		}
		return reply(200, map[string]any{"status": f.taskStatus, "exitstatus": f.taskExit})
	case strings.HasSuffix(path, "/config"):
		if !f.exists {
			return reply(404, nil)
		}
		if f.readFail == "clone" && !f.tagged || f.readFail == "config" && f.tagged && !f.running || f.readFail == "boot" && f.running {
			return reply(503, nil)
		}
		tags := ""
		if f.tagged {
			tags = TagWorker + ";card-c1"
		}
		return reply(200, map[string]any{"tags": tags, "description": f.metadata})
	case strings.HasSuffix(path, "/status/current"):
		status := "stopped"
		if f.running {
			status = "running"
		}
		return reply(200, map[string]any{"vmid": 3000, "status": status})
	case path == "/pools/codex-workers":
		return reply(200, map[string]any{"members": []any{map[string]any{"vmid": 3000, "node": "pve-node", "type": "lxc"}}})
	default:
		f.t.Errorf("unexpected read: %s", path)
		return reply(500, nil)
	}
}

func lxcServer(t *testing.T, f *lxcPlatform, cfg Config) *Server {
	t.Helper()
	pc := ProxmoxHTTPConfig{BaseURL: "https://pve-node.example.invalid", Node: "pve-node", Pool: PoolCodexWorkers,
		WorkerHosts: map[int]WorkerHost{3000: {Host: "worker-1", HostKey: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}},
		Client:      &http.Client{Transport: f}}
	f.statePath = cfg.StatePath
	return NewServer(NewProxmoxHTTP(pc), newFakeSSH(), cfg, NullAudit())
}

func lxcRequest() CreateWorkerRequest {
	return CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"}
}

func TestW4LXCThreeWritesAndRunningReceipt(t *testing.T) {
	cfg := testConfig(t)
	f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
	s := lxcServer(t, f, cfg)
	got, err := s.CreateWorker(context.Background(), lxcRequest())
	if err != nil || got.Status != WorkerStatusRunning {
		t.Fatalf("LXC clone must be booted and observed running: %+v %v", got, err)
	}
	if !reflect.DeepEqual(f.writes, []string{"clone", "config", "boot"}) {
		t.Fatalf("writes = %v", f.writes)
	}
	if got.Kind != "lxc" || got.Node != "pve-node" || got.Host != "worker-1" || got.HostKey != "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" {
		t.Fatalf("worker receipt lost host/key binding: %+v", got)
	}
	restarted := lxcServer(t, f, cfg)
	again, err := restarted.CreateWorker(context.Background(), lxcRequest())
	if err != nil || again != got || len(f.writes) != 3 {
		t.Fatalf("replay changed immutable receipt or repeated mutation: %+v %v %v", again, err, f.writes)
	}
}

func TestW4LXCLostReplies(t *testing.T) {
	for _, beforeEffect := range []bool{false, true} {
		for _, step := range []string{"clone", "config", "boot"} {
			t.Run(step+map[bool]string{false: "/after-effect", true: "/before-effect"}[beforeEffect], func(t *testing.T) {
				cfg := testConfig(t)
				f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK", lose: step, loseBefore: beforeEffect}
				s := lxcServer(t, f, cfg)
				if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatalf("lost reply did not reserve UNKNOWN: %v", err)
				}
				before := len(f.writes)
				f.lose = ""
				s = lxcServer(t, f, cfg)
				if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) || len(f.writes) != before {
					t.Fatal("UNKNOWN was retried")
				}
				for i := 0; i < 2; i++ {
					got, err := s.ReconcileCreate(context.Background(), "c1", 1)
					if step == "config" && !beforeEffect {
						if err != nil || got.Status != WorkerStatusRunning || !reflect.DeepEqual(f.writes, []string{"clone", "config", "boot"}) {
							t.Fatalf("config readback did not resolve lost ack: %+v %v %v", got, err, f.writes)
						}
					} else if !errors.Is(err, ErrOutcomeUncertain) || len(f.writes) != before {
						t.Fatalf("missing UPID permitted settlement/replay: %v %v", err, f.writes)
					}
				}
			})
		}
	}
}

func TestW4LXCPersistenceCrashBoundaries(t *testing.T) {
	// Fail each durable transition once. Reload the last successfully saved
	// receipt, never the possibly newer in-memory state.
	for failAt := 1; failAt <= 9; failAt++ {
		t.Run(strconv.Itoa(failAt), func(t *testing.T) {
			f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
			p := lxcServer(t, f, testConfig(t)).proxmox.(*ProxmoxHTTP)
			f.statePath = ""
			c, err := p.planCreate(context.Background(), lxcRequest(), 3000)
			if err != nil {
				t.Fatal(err)
			}
			durable, _ := json.Marshal(c)
			saves := 0
			save := func() error {
				saves++
				if saves == failAt {
					return errors.New("synthetic journal failure")
				}
				durable, err = json.Marshal(c)
				return err
			}
			if _, err := p.advanceCreate(context.Background(), c, save); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatalf("save failure did not fence lifecycle: %v", err)
			}
			c = &workerCreation{}
			if json.Unmarshal(durable, c) != nil {
				t.Fatal("bad durable receipt")
			}
			got, err := p.advanceCreate(context.Background(), c, func() error { return nil })
			if failAt == 2 || failAt == 8 {
				if !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatal("lost UPID was guessed")
				}
			} else if err != nil || got.Status != WorkerStatusRunning {
				t.Fatalf("readback could not continue unissued steps: %+v %v", got, err)
			}
			counts := map[string]int{}
			for _, step := range f.writes {
				counts[step]++
				if counts[step] > 1 {
					t.Fatalf("crash replayed %s: %v", step, f.writes)
				}
			}
		})
	}
}

func TestW4LXCForeignUPIDFields(t *testing.T) {
	for _, receipt := range []string{
		"UPID:other-node:001:002:003:vzclone:3900:<user>:",
		"UPID:pve-node:001:002:003:vzclone:3000:<user>:",
		"UPID:pve-node:001:002:003:qmclone:3900:<user>:",
		"UPID:pve-node:invalid:002:003:vzclone:3900:<user>:",
		"UPID:pve-node:001:002:003:vzclone:3900::",
		"UPID:pve-node:001:002:003:vzclone:3900:<user>:extra",
	} {
		t.Run(receipt, func(t *testing.T) {
			cfg := testConfig(t)
			f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK", receipts: map[string]string{"clone": receipt}}
			s := lxcServer(t, f, cfg)
			if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal("foreign UPID settled")
			}
			s = lxcServer(t, f, cfg)
			if _, err := s.ReconcileCreate(context.Background(), "c1", 1); !errors.Is(err, ErrOutcomeUncertain) || len(f.writes) != 1 {
				t.Fatal("foreign UPID enabled successor mutation")
			}
		})
	}
}

func TestW4LXCUnknownCannotEscapeOrDestroy(t *testing.T) {
	f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK", readFail: "boot"}
	s := lxcServer(t, f, testConfig(t))
	if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	f.readFail = ""
	for _, req := range []CreateWorkerRequest{
		{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:2:create"},
		{Profile: ProfileStandard, CardID: "other", IdempotencyKey: "other:attempt:1:create"},
	} {
		if _, err := s.CreateWorker(context.Background(), req); !errors.Is(err, ErrOutcomeUncertain) {
			t.Fatalf("UNKNOWN escaped: %v", err)
		}
	}
	if err := s.DestroyWorker(context.Background(), DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}); !errors.Is(err, ErrOutcomeUncertain) || len(f.writes) != 3 {
		t.Fatalf("UNKNOWN create allowed cleanup: %v %v", err, f.writes)
	}
}

func TestW4LXCUnexpectedConfigReceiptCannotSettle(t *testing.T) {
	f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK",
		receipts: map[string]string{"config": "UPID:foreign-node:001:002:003:vzconfig:3000:<user>:"}}
	s := lxcServer(t, f, testConfig(t))
	if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) || len(f.writes) != 2 {
		t.Fatalf("unexpected async config reply ignored: %v %v", err, f.writes)
	}
	if _, err := s.ReconcileCreate(context.Background(), "c1", 1); !errors.Is(err, ErrOutcomeUncertain) || len(f.writes) != 2 {
		t.Fatalf("unexpected config receipt discarded on reconcile: %v %v", err, f.writes)
	}
}

func TestW4LXCExistingWorkerWithoutJournalCannotBeAdopted(t *testing.T) {
	f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
	s := lxcServer(t, f, testConfig(t))
	if _, err := s.CreateWorker(context.Background(), lxcRequest()); err != nil {
		t.Fatal(err)
	}
	// A missing journal must not reconstruct issuance from tags or card name.
	s = lxcServer(t, f, testConfig(t))
	if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) || len(f.writes) != 3 {
		t.Fatalf("orphan adopted: %v %v", err, f.writes)
	}
	if err := s.DestroyWorker(context.Background(), DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}); !errors.Is(err, ErrOutcomeUncertain) || len(f.writes) != 3 {
		t.Fatalf("orphan destroyed: %v %v", err, f.writes)
	}
}

func TestW4ReadOnlyRunReconcileCannotAdvanceWorker(t *testing.T) {
	f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK", readFail: "clone"}
	s := lxcServer(t, f, testConfig(t))
	if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	f.readFail = ""
	_, err := s.CallTool(context.Background(), "reconcile_run", json.RawMessage(`{"card_id":"c1","idempotency_key":"c1:attempt:1:create"}`))
	if !errors.Is(err, ErrInvalidArguments) || len(f.writes) != 1 {
		t.Fatalf("read-only run reconciliation issued worker writes: %v %v", err, f.writes)
	}
}

func TestW4LXCTaskReadback(t *testing.T) {
	for _, phase := range []string{"vzclone", "vzstart"} {
		for _, outcome := range []string{"delayed", "failed", "foreign", "stopped-guest"} {
			t.Run(phase+"/"+outcome, func(t *testing.T) {
				cfg := testConfig(t)
				f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK", taskPhase: phase}
				switch outcome {
				case "delayed":
					f.taskStatus, f.taskExit = "running", ""
				case "failed":
					f.taskExit = "synthetic failure"
				case "foreign":
					f.receipts = map[string]string{}
					step, id := "clone", "3900"
					if phase == "vzstart" {
						step, id = "boot", "3000"
					}
					f.receipts[step] = "UPID:foreign-node:001:002:003:" + phase + ":" + id + ":<user>:"
				case "stopped-guest":
					f.leaveStopped = true
				}
				s := lxcServer(t, f, cfg)
				if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatalf("unproven task/guest settled: %v", err)
				}
				before := len(f.writes)
				s = lxcServer(t, f, cfg)
				if _, err := s.ReconcileCreate(context.Background(), "c1", 1); !errors.Is(err, ErrOutcomeUncertain) || len(f.writes) != before {
					t.Fatalf("unproven task repeated or settled: %v %v", err, f.writes)
				}
				if outcome == "delayed" {
					f.taskStatus, f.taskExit = "stopped", "OK"
					if got, err := s.ReconcileCreate(context.Background(), "c1", 1); err != nil || got.Status != WorkerStatusRunning ||
						!reflect.DeepEqual(f.writes, []string{"clone", "config", "boot"}) {
						t.Fatalf("delayed original task did not reconcile once: %+v %v %v", got, err, f.writes)
					}
				}
			})
		}
	}
}

func TestW4LXCOccupiedAndForeignIdentity(t *testing.T) {
	t.Run("occupied", func(t *testing.T) {
		f := &lxcPlatform{t: t, occupied: true}
		s := lxcServer(t, f, testConfig(t))
		if _, err := s.CreateWorker(context.Background(), lxcRequest()); err == nil || len(f.writes) != 0 {
			t.Fatalf("occupied ID adopted or mutated: %v %v", err, f.writes)
		}
	})
	for _, field := range []string{"Host", "HostKey", "Node", "Kind", "VMID", "Template", "Key", "CardID"} {
		t.Run(field, func(t *testing.T) {
			cfg := testConfig(t)
			f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK", readFail: "clone"}
			s := lxcServer(t, f, cfg)
			if _, err := s.CreateWorker(context.Background(), lxcRequest()); err == nil {
				t.Fatal("expected partial creation")
			}
			var m recordMetadata
			if json.Unmarshal([]byte(f.metadata), &m) != nil {
				t.Fatal("missing platform identity")
			}
			switch field {
			case "Host":
				m.Binding.Host = "other.example.invalid"
			case "HostKey":
				m.Binding.HostKey = "SHA256:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBA"
			case "Node":
				m.Binding.Node = "other-node"
			case "Kind":
				m.Binding.Kind = "qemu"
			case "VMID":
				m.VMID = 3001
			case "Template":
				m.Template = 3902
			case "Key":
				m.Key = "c1:attempt:2:create"
			case "CardID":
				m.CardID = "other"
			}
			b, _ := json.Marshal(m)
			f.metadata, f.readFail = string(b), ""
			s = lxcServer(t, f, cfg)
			if _, err := s.ReconcileCreate(context.Background(), "c1", 1); !errors.Is(err, ErrOutcomeUncertain) || len(f.writes) != 1 {
				t.Fatalf("foreign identity adopted: %v %v", err, f.writes)
			}
		})
	}
}

func TestW4LXCHostMismatchAndActiveRunDestroy(t *testing.T) {
	cfg := testConfig(t)
	f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
	s := lxcServer(t, f, cfg)
	if _, err := s.CreateWorker(context.Background(), lxcRequest()); err != nil {
		t.Fatal(err)
	}
	req := StartRunRequest{Host: "vm101", Harness: HarnessCodex, Repo: "/work/repo", BaseRef: "main",
		ObjectiveFile: "/work/objective.txt", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"}
	if _, err := s.StartRun(context.Background(), req); err == nil || s.ssh.(*fakeSSH).startCalls != 0 {
		t.Fatal("independently supplied host bypassed worker receipt")
	}
	req.Host = "worker-1"
	run, err := s.StartRun(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DestroyWorker(context.Background(), DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}); !errors.Is(err, ErrAttemptUnsettled) || len(f.writes) != 3 {
		t.Fatalf("active run allowed destroy: %v %v", err, f.writes)
	}
	run.Status = RunStatusDone
	s.ssh.(*fakeSSH).runs[run.RunID] = run
	if err := s.DestroyWorker(context.Background(), DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}); !errors.Is(err, ErrAttemptUnsettled) || len(f.writes) != 3 {
		t.Fatalf("terminal metadata without custody allowed destroy: %v %v", err, f.writes)
	}
}

func TestW4StoppedCloneCannotSettle(t *testing.T) {
	f := newFakeProxmox()
	f.guests[3000] = ProxmoxGuest{VMID: 3000, Pool: PoolCodexWorkers, Tags: []string{TagWorker, "card-c1"}, Status: WorkerStatusStopped, CardID: "c1", Profile: ProfileStandard, IdempotencyKey: lxcRequest().IdempotencyKey}
	s := NewServer(f, newFakeSSH(), testConfig(t), NullAudit())
	if _, err := s.CreateWorker(context.Background(), lxcRequest()); err == nil {
		t.Fatal("stopped clone was reported usable")
	}
}

func TestW4LXCPartialReadbackNeverReplays(t *testing.T) {
	for _, step := range []string{"clone", "config", "boot"} {
		t.Run(step, func(t *testing.T) {
			cfg := testConfig(t)
			f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK", readFail: step}
			s := lxcServer(t, f, cfg)
			if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatalf("partial step did not remain UNKNOWN: %v", err)
			}
			f.readFail = ""
			s = lxcServer(t, f, cfg)
			got, err := s.ReconcileCreate(context.Background(), "c1", 1)
			if err != nil || got.Status != WorkerStatusRunning {
				t.Fatalf("original receipt readback failed: %+v %v", got, err)
			}
			if !reflect.DeepEqual(f.writes, []string{"clone", "config", "boot"}) {
				t.Fatalf("replayed or skipped mutation: %v", f.writes)
			}
		})
	}
}
