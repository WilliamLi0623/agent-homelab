package opsmcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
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
	profile      Profile
	issuedTasks  map[string]bool
}

func (f *lxcPlatform) RoundTrip(r *http.Request) (*http.Response, error) {
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	reply := func(code int, data any) (*http.Response, error) {
		b, _ := json.Marshal(map[string]any{"data": data})
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(b))), Request: r}, nil
	}
	if !strings.HasPrefix(r.URL.Path, "/api2/json/") {
		return reply(400, nil)
	}
	profile, template := ProfileStandard, 3900
	if f.profile == ProfileLarge {
		profile, template = ProfileLarge, 3901
	}
	metadata, _ := json.Marshal(recordMetadata{
		CardID: "c1", Profile: profile, Key: "c1:attempt:1:create", VMID: 3000, Template: template,
		Binding: WorkerBinding{Kind: "lxc", Node: "pve-node", Host: "worker-1", HostKey: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
	})
	var body []byte
	if r.Body != nil {
		var err error
		body, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return reply(400, nil)
	}
	if r.Method != http.MethodGet {
		step, method := "", ""
		expected := url.Values{}
		switch path {
		case "/nodes/pve-node/lxc/" + strconv.Itoa(template) + "/clone":
			step, method = "clone", http.MethodPost
			expected = url.Values{"newid": {"3000"}, "full": {"1"}, "pool": {"codex-workers"},
				"hostname": {"worker-c1"}, "description": {string(metadata)}}
		case "/nodes/pve-node/lxc/3000/config":
			step, method = "config", http.MethodPut
			expected = url.Values{"tags": {"codex-worker;card-c1"}, "description": {string(metadata)}}
		case "/nodes/pve-node/lxc/3000/status/start":
			step, method = "boot", http.MethodPost
		case "/nodes/pve-node/lxc/3000":
			step, method = "destroy", http.MethodDelete
		}
		key := "c1:attempt:1:create"
		if step == "destroy" {
			key = "c1:attempt:1:destroy"
		}
		if step == "" || r.Method != method || r.URL.RawQuery != "" ||
			!reflect.DeepEqual(form, expected) || r.Header.Get("Idempotency-Key") != key {
			return reply(400, nil)
		}
		// Count submissions even when current platform state refuses a replay.
		f.writes = append(f.writes, step)
		if step == "clone" && (f.exists || f.occupied) || step != "clone" && !f.exists ||
			step == "boot" && (!f.tagged || f.running) {
			return reply(409, nil)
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
		if f.statePath != "" && step == "destroy" {
			j := recoveryJournal(f.t, f.statePath)
			o := j.Operations[key]
			if o == nil || !o.Unknown || o.Receipt != "" || !validDestruction(o, j.Operations["c1:attempt:1:create"]) ||
				len(o.Wire) != 1 || o.Wire[0] != (wireSubmission{http.MethodDelete, path}) {
				f.t.Error("DELETE without original durable source/target/key and wire intent")
			}
		}
		if f.loseBefore && f.lose == step {
			return nil, errors.New("synthetic interruption before effect")
		}
		var data any
		switch step {
		case "clone":
			f.exists = true
			f.metadata = form.Get("description")
			data = "UPID:pve-node:001:002:003:vzclone:" + strconv.Itoa(template) + ":<user>:"
		case "config":
			f.tagged = true
			f.metadata = form.Get("description")
		case "boot":
			f.running = !f.leaveStopped
			data = "UPID:pve-node:001:002:004:vzstart:3000:<user>:"
		case "destroy":
			f.exists = false
			data = "UPID:pve-node:001:002:005:vzdestroy:3000:<user>:"
		}
		if data != nil {
			if f.issuedTasks == nil {
				f.issuedTasks = map[string]bool{}
			}
			f.issuedTasks["/nodes/pve-node/tasks/"+data.(string)+"/status"] = true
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
	expectedQuery := ""
	if path == "/cluster/resources" {
		expectedQuery = "type=vm"
	}
	if len(body) != 0 || r.URL.RawQuery != expectedQuery {
		return reply(400, nil)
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
	case f.issuedTasks[path]:
		receipt := strings.TrimSuffix(strings.TrimPrefix(path, "/nodes/pve-node/tasks/"), "/status")
		if f.statePath != "" {
			j := recoveryJournal(f.t, f.statePath)
			saved := false
			for _, o := range j.Operations {
				if o.Receipt == receipt || o.Creation != nil && (o.Creation.Clone.Receipt == receipt || o.Creation.Boot.Receipt == receipt) {
					saved = true
				}
			}
			if !saved {
				f.t.Error("task observation preceded durable original receipt")
			}
		}
		parts := strings.Split(receipt, ":")
		pid, _ := strconv.ParseUint(parts[2], 16, 64)
		pstart, _ := strconv.ParseUint(parts[3], 16, 64)
		start, _ := strconv.ParseUint(parts[4], 16, 64)
		data := map[string]any{"upid": receipt, "node": parts[1], "pid": pid, "pstart": pstart,
			"starttime": start, "type": parts[5], "id": parts[6], "user": parts[7], "status": f.taskStatus}
		if f.taskExit != "" {
			data["exitstatus"] = f.taskExit
		}
		if f.taskPhase != "" && !strings.Contains(path, ":"+f.taskPhase+":") {
			data["status"], data["exitstatus"] = "stopped", "OK"
		}
		return reply(200, data)
	case path == "/nodes/pve-node/lxc/3000/config":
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
	case path == "/nodes/pve-node/lxc/3000/status/current":
		if !f.exists {
			return reply(404, nil)
		}
		status := "stopped"
		if f.running {
			status = "running"
		}
		return reply(200, map[string]any{"vmid": 3000, "status": status})
	case path == "/pools/codex-workers":
		if !f.exists {
			return reply(200, map[string]any{"members": []any{}})
		}
		return reply(200, map[string]any{"members": []any{map[string]any{"vmid": 3000, "node": "pve-node", "type": "lxc"}}})
	default:
		return reply(400, nil)
	}
}

func lxcServer(t *testing.T, f *lxcPlatform, cfg Config) *Server {
	t.Helper()
	pc := ProxmoxHTTPConfig{BaseURL: "https://pve-node.example.invalid", Node: "pve-node", Pool: PoolCodexWorkers,
		WorkerHosts: map[int]WorkerHost{3000: {Host: "worker-1", HostKey: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}},
		Client:      &http.Client{Transport: f}}
	f.statePath = cfg.StatePath
	p := NewProxmoxHTTP(pc)
	p.taskClock = &x3Clock{}
	return NewServer(p, newFakeSSH(), cfg, NullAudit())
}

func lxcRequest() CreateWorkerRequest {
	return CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"}
}

func TestW4LXCThreeWritesAndRunningReceipt(t *testing.T) {
	t.Parallel()
	for _, profile := range []Profile{ProfileStandard, ProfileLarge} {
		t.Run(string(profile), func(t *testing.T) {
			cfg := testConfig(t)
			f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK", profile: profile}
			s := lxcServer(t, f, cfg)
			req := lxcRequest()
			req.Profile = profile
			got, err := s.CreateWorker(context.Background(), req)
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
			again, err := restarted.CreateWorker(context.Background(), req)
			if err != nil || again != got || len(f.writes) != 3 {
				t.Fatalf("replay changed immutable receipt or repeated mutation: %+v %v %v", again, err, f.writes)
			}
		})
	}
}

func TestW4LXCFakeRejectsWrongRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method, path, form string
	}{
		{"config-method", "POST", "/nodes/pve-node/lxc/3000/config", "tags=codex-worker%3Bcard-c1"},
		{"boot-method", "PUT", "/nodes/pve-node/lxc/3000/status/start", ""},
		{"boot-template", "POST", "/nodes/pve-node/lxc/3900/status/start", ""},
		{"boot-large-template", "POST", "/nodes/pve-node/lxc/3901/status/start", ""},
		{"boot-foreign-worker", "POST", "/nodes/pve-node/lxc/3001/status/start", ""},
		{"boot-node", "POST", "/nodes/other-node/lxc/3000/status/start", ""},
		{"boot-fields", "POST", "/nodes/pve-node/lxc/3000/status/start", "force=1"},
		{"destroy-template", "DELETE", "/nodes/pve-node/lxc/3900", ""},
		{"destroy-node", "DELETE", "/nodes/other-node/lxc/3000", ""},
		{"destroy-fields", "DELETE", "/nodes/pve-node/lxc/3000", "purge=1"},
		{"read-node", "GET", "/nodes/other-node/lxc/3000/config", ""},
		{"read-template", "GET", "/nodes/pve-node/lxc/3900/status/current", ""},
		{"read-query", "GET", "/nodes/pve-node/lxc/3000/config?unexpected=1", ""},
		{"task-node", "GET", "/nodes/other-node/tasks/UPID:pve-node:001:002:003:vzclone:3900:<user>:/status", ""},
		{"task-foreign-receipt", "GET", "/nodes/pve-node/tasks/UPID:pve-node:001:002:099:vzstart:3000:<user>:/status", ""},
		{"task-unissued-receipt", "GET", "/nodes/pve-node/tasks/UPID:pve-node:001:002:004:vzstart:3000:<user>:/status", ""},
		{"config-fields", "PUT", "/nodes/pve-node/lxc/3000/config", "tags=codex-worker%3Bcard-c1&description=wrong"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &lxcPlatform{t: t, exists: true, tagged: true, metadata: "unchanged", taskStatus: "stopped", taskExit: "OK"}
			req, err := http.NewRequest(tc.method, "https://pve-node.example.invalid/api2/json"+tc.path, strings.NewReader(tc.form))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			key := "c1:attempt:1:create"
			if tc.method == "DELETE" {
				key = "c1:attempt:1:destroy"
			}
			req.Header.Set("Idempotency-Key", key)
			response, err := f.RoundTrip(req)
			if err == nil {
				defer response.Body.Close()
				if response.StatusCode < 400 {
					t.Errorf("fake accepted wrong method/target/receipt/form: %s", tc.name)
				}
			}
			if !f.exists || !f.tagged || f.running || f.metadata != "unchanged" {
				t.Fatal("rejected request changed the fake guest")
			}
		})
	}
}

func TestW4LXCFakeRejectsWrongCloneFields(t *testing.T) {
	t.Parallel()
	metadata, _ := json.Marshal(recordMetadata{
		CardID: "c1", Profile: ProfileStandard, Key: "c1:attempt:1:create", VMID: 3000, Template: 3900,
		Binding: WorkerBinding{Kind: "lxc", Node: "pve-node", Host: "worker-1", HostKey: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
	})
	for _, field := range []string{"newid", "full", "pool", "hostname", "description", "extra", "duplicate"} {
		t.Run(field, func(t *testing.T) {
			form := url.Values{"newid": {"3000"}, "full": {"1"}, "pool": {"codex-workers"}, "hostname": {"worker-c1"}, "description": {string(metadata)}}
			if field == "duplicate" {
				form.Add("newid", "3000")
			} else {
				form.Set(field, "wrong")
			}
			f := &lxcPlatform{t: t}
			req, err := http.NewRequest("POST", "https://pve-node.example.invalid/api2/json/nodes/pve-node/lxc/3900/clone", strings.NewReader(form.Encode()))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Idempotency-Key", "c1:attempt:1:create")
			response, err := f.RoundTrip(req)
			if err == nil {
				defer response.Body.Close()
				if response.StatusCode < 400 {
					t.Error("fake accepted wrong clone fields")
				}
			}
			if f.exists {
				t.Fatal("invalid clone changed the fake guest")
			}
		})
	}
}

func TestW4LXCLostReplies(t *testing.T) {
	t.Parallel()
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
					_, err := s.ReconcileCreate(context.Background(), "c1", 1)
					// The adapter cannot know that this fake's lost config reply
					// was synchronous; no such contract preceded submission.
					if !errors.Is(err, ErrOutcomeUncertain) || len(f.writes) != before {
						t.Fatalf("missing UPID permitted settlement/replay: %v %v", err, f.writes)
					}
				}
			})
		}
	}
}

func TestW4LXCPersistenceCrashBoundaries(t *testing.T) {
	t.Parallel()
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
			if failAt == 2 || failAt == 5 || failAt == 8 {
				if !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatal("lost original receipt was guessed")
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	cfg := testConfig(t)
	f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
	s := lxcServer(t, f, cfg)
	if _, err := s.CreateWorker(context.Background(), lxcRequest()); err != nil {
		t.Fatal(err)
	}
	req := StartRunRequest{WorkerID: 3000, Budget: testBudget(), Host: "vm101", Harness: HarnessCodex, Repo: "/work/repo", BaseRef: "main",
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
	t.Parallel()
	f := newFakeProxmox()
	f.guests[3000] = ProxmoxGuest{VMID: 3000, Pool: PoolCodexWorkers, Tags: []string{TagWorker, "card-c1"}, Status: WorkerStatusStopped, CardID: "c1", Profile: ProfileStandard, IdempotencyKey: lxcRequest().IdempotencyKey}
	s := NewServer(f, newFakeSSH(), testConfig(t), NullAudit())
	if _, err := s.CreateWorker(context.Background(), lxcRequest()); err == nil {
		t.Fatal("stopped clone was reported usable")
	}
}

func TestW4LXCPartialReadbackNeverReplays(t *testing.T) {
	t.Parallel()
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
