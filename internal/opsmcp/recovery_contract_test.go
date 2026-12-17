package opsmcp

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// All adapters are local fakes. Losing a reply happens AFTER the synthetic
// platform effect. Count submissions separately from platform idempotency.
type recoveryPlatform struct {
	*fakeProxmox
	lost  string
	reads []string
}

func (p *recoveryPlatform) CreateGuest(ctx context.Context, r CreateWorkerRequest, id int) (ProxmoxGuest, error) {
	g, err := p.fakeProxmox.CreateGuest(ctx, r, id)
	if err == nil && p.lost == "create" {
		return ProxmoxGuest{}, ErrOutcomeUncertain
	}
	return g, err
}
func (p *recoveryPlatform) DestroyGuest(ctx context.Context, id int, key string) error {
	err := p.fakeProxmox.DestroyGuest(ctx, id, key)
	if err == nil && p.lost == "destroy" {
		return ErrOutcomeUncertain
	}
	return err
}
func (p *recoveryPlatform) FindByCard(ctx context.Context, card string) (ProxmoxGuest, bool, error) {
	p.reads = append(p.reads, "card:"+card)
	return p.fakeProxmox.FindByCard(ctx, card)
}
func (p *recoveryPlatform) GetGuest(ctx context.Context, id int) (ProxmoxGuest, error) {
	p.reads = append(p.reads, "vmid")
	if id != DynamicVMIDMin {
		return ProxmoxGuest{}, ErrOutcomeUncertain
	}
	return p.fakeProxmox.GetGuest(ctx, id)
}

type recoveryRuns struct {
	custody bool
	*fakeSSH
	lost  string
	reads []string
}

func (r *recoveryRuns) StartRun(ctx context.Context, req StartRunRequest) (RunRecord, error) {
	v, err := r.fakeSSH.StartRun(ctx, req)
	if err == nil && r.lost == "start" {
		return RunRecord{}, ErrOutcomeUncertain
	}
	return v, err
}
func (r *recoveryRuns) CancelRun(ctx context.Context, id, key string) error {
	err := r.fakeSSH.CancelRun(ctx, id, key)
	if err == nil && r.lost == "cancel" {
		return ErrOutcomeUncertain
	}
	return err
}
func (r *recoveryRuns) GetRun(ctx context.Context, id string) (RunRecord, error) {
	r.reads = append(r.reads, id)
	return r.fakeSSH.GetRun(ctx, id)
}
func (r *recoveryRuns) FindRun(ctx context.Context, req StartRunRequest) (RunRecord, error) {
	return r.GetRun(ctx, runIdentity(req))
}

func recoveryRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func recoveryWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}
func recoveryJournal(t *testing.T, path string) journal {
	t.Helper()
	var j journal
	if err := json.Unmarshal(recoveryRead(t, path), &j); err != nil {
		t.Fatal(err)
	}
	return j
}

func TestRecoveryContractLostReplies(t *testing.T) {
	t.Parallel()
	// This proves the journal protocol with a full-contract fake SSHExecutor.
	// It does NOT say P3 supplies that contract: the native test below proves
	// production start/cancel/collect/release must remain fenced.
	for _, step := range []string{"create", "start", "cancel", "destroy"} {
		t.Run(step, func(t *testing.T) {
			ctx := context.Background()
			cfg := testConfig(t)
			cfg.SSHHosts = []string{"example.invalid"}
			cfg.WorkerHosts = map[int]WorkerHost{3000: x2Host("example.invalid")}
			p := &recoveryPlatform{fakeProxmox: newFakeProxmox(), lost: step}
			r := &recoveryRuns{fakeSSH: newFakeSSH(), lost: step}
			s := NewServer(p, r, cfg, NullAudit())
			req := StartRunRequest{Budget: testBudget(), WorkerID: 3000, ObjectiveSHA256: strings.Repeat("a", 64), Host: "example.invalid", Harness: HarnessCodex, Repo: "/work/example", BaseRef: strings.Repeat("a", 40), ObjectiveFile: "objective.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"}
			create := CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"}
			if step == "start" || step == "cancel" {
				prepareBoundStart(t, s, req)
			}
			if step == "cancel" {
				if _, err := s.StartRun(ctx, req); err != nil {
					t.Fatal(err)
				}
			}
			if step == "destroy" {
				if _, err := s.CreateWorker(ctx, create); err != nil {
					t.Fatal(err)
				}
				rec := attemptStart(t, s, req)
				rec.Status = RunStatusDone
				r.runs[rec.RunID] = rec
				r.custody = true
			}
			invoke := func(server *Server) error {
				switch step {
				case "create":
					_, err := server.CreateWorker(ctx, create)
					return err
				case "start":
					_, err := server.StartRun(ctx, req)
					return err
				case "cancel":
					return server.CancelRun(ctx, runIdentity(req), "c1", "c1:attempt:1:cancel")
				default:
					return server.DestroyWorker(ctx, DestroyWorkerParams{VMID: DynamicVMIDMin, CardID: "c1", IdempotencyKey: "c1:attempt:1:destroy"})
				}
			}
			if err := invoke(s); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal(err)
			}
			key := "c1:attempt:1:" + step
			if !recoveryJournal(t, cfg.StatePath).Operations[key].Unknown {
				t.Fatal("lost reply cleared intent")
			}
			// Restart on the original stable inode. Preserve a separate byte
			// snapshot; a copied lock is deliberately not an admission authority.
			copyCfg := cfg
			recoveryWrite(t, filepath.Join(t.TempDir(), "snapshot.json"), recoveryRead(t, cfg.StatePath))
			s = NewServer(p, r, copyCfg, NullAudit())
			creates, starts, destroys, cancels := p.createCalls, r.startCalls, len(p.destroyCalls), len(r.cancelCalls)
			// A simulated exit-75 requeue / concurrent independent stdio client
			// must use the SAME durable key. Cross-server flock serializes them.
			var wg sync.WaitGroup
			for i := 0; i < 2; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if err := invoke(NewServer(p, r, copyCfg, NullAudit())); !errors.Is(err, ErrOutcomeUncertain) {
						t.Error(err)
					}
				}()
			}
			wg.Wait()
			p.reads = nil
			r.reads = nil
			if _, err := s.reconcile(ctx, "c1", key); err != nil {
				t.Fatal(err)
			}
			if recoveryJournal(t, copyCfg.StatePath).Operations[key].Unknown {
				t.Fatal("exact read-back did not settle")
			}
			if step == "create" && (len(p.reads) != 1 || p.reads[0] != "card:c1") {
				t.Fatal("wrong create read identity")
			}
			if step == "destroy" && (len(p.reads) != 1 || p.reads[0] != "vmid") {
				t.Fatal("wrong destroy read identity")
			}
			if (step == "start" || step == "cancel") && (len(r.reads) != 1 || r.reads[0] != runIdentity(req)) {
				t.Fatal("wrong run read identity")
			}
			if p.createCalls != creates || r.startCalls != starts || len(p.destroyCalls) != destroys || len(r.cancelCalls) != cancels {
				t.Fatal("recovery repeated mutation")
			}
			// Completion first learned by reconciliation must be just as
			// durable as a successful initial reply, including after cleanup.
			before := recoveryRead(t, copyCfg.StatePath)
			p.guests = map[int]ProxmoxGuest{}
			r.runs = map[string]RunRecord{}
			p.reads, r.reads = nil, nil
			s = NewServer(p, r, copyCfg, NullAudit())
			if err := invoke(s); err != nil {
				t.Fatal("reconciled completion was reopened after cleanup", err)
			}
			if _, err := s.reconcile(ctx, "c1", key); err != nil {
				t.Fatal("reconciled receipt was not retained", err)
			}
			if len(p.reads) != 0 || len(r.reads) != 0 || string(recoveryRead(t, copyCfg.StatePath)) != string(before) {
				t.Fatal("completed recovery contacted platform or changed journal")
			}
			if p.createCalls != creates || r.startCalls != starts || len(p.destroyCalls) != destroys || len(r.cancelCalls) != cancels {
				t.Fatal("completed recovery replayed mutation")
			}
		})
	}
}

func TestRecoveryContractWorkerDisagreement(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"missing", "denied", "wrong-vmid", "wrong-card", "wrong-profile", "wrong-tags", "unknown-status", "wrong-key"} {
		t.Run(variant, func(t *testing.T) {
			ctx := context.Background()
			cfg := testConfig(t)
			p := &recoveryPlatform{fakeProxmox: newFakeProxmox(), lost: "create"}
			s := NewServer(p, newFakeSSH(), cfg, NullAudit())
			req := CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"}
			if _, err := s.CreateWorker(ctx, req); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal(err)
			}
			g := p.guests[DynamicVMIDMin]
			switch variant {
			case "missing":
				delete(p.guests, DynamicVMIDMin)
			case "denied":
				// Read failure is injected by recoveryDenied below.
			case "wrong-vmid":
				g.VMID++
			case "wrong-card":
				g.CardID = "c2"
			case "wrong-profile":
				g.Profile = ProfileLarge
			case "wrong-tags":
				g.Tags = []string{TagWorker}
			case "unknown-status":
				g.Status = WorkerStatusUnknown
			case "wrong-key":
				g.IdempotencyKey = "c2:attempt:1:create"
			}
			if variant != "missing" {
				p.guests[DynamicVMIDMin] = g
			}
			// FindByCard fake has no error injection: use explicit denied adapter.
			var api ProxmoxAPI = p
			if variant == "denied" {
				api = recoveryDenied{p}
			}
			s = NewServer(api, newFakeSSH(), cfg, NullAudit())
			if _, err := s.reconcile(ctx, "c1", "c1:attempt:1:create"); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal(err)
			}
			if !recoveryJournal(t, cfg.StatePath).Operations["c1:attempt:1:create"].Unknown || p.createCalls != 1 {
				t.Fatal("disagreement replayed or cleared UNKNOWN")
			}
		})
	}
}

type recoveryDenied struct{ *recoveryPlatform }

func (p recoveryDenied) FindByCard(context.Context, string) (ProxmoxGuest, bool, error) {
	return ProxmoxGuest{}, false, ErrOutcomeUncertain
}

func TestRecoveryContractNativeRunnerStaysUnknown(t *testing.T) {
	t.Parallel()
	f := newP3Fixture(t)
	ctx := context.Background()
	f.client.config.WorkerHosts = map[int]WorkerHost{3000: x2Host(f.req.Host)}
	platform := newFakeProxmox()
	server := NewServer(platform, lostP3Reply{f.client, f}, f.client.config, NullAudit())
	prepareBoundStart(t, server, f.req)
	create := recoveryJournal(t, f.client.config.StatePath).Operations["c1:attempt:1:create"]
	requireRetainedCreate(t, recoveryJournal(t, f.client.config.StatePath), create)
	if _, err := server.StartRun(ctx, f.req); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	f.assertLostStart(t)
	// Model every issuer stopped before taking a coordinated snapshot of the
	// actual journal, lock, pin and native worker files. A new stdio client
	// invalidates that maintenance condition even though flock still works.
	issuers := map[string]bool{"gateway": false, "dispatcher": false, "planner": false, "scheduler": false, "runner": false, "stdio-client": false}
	snapshot := func() map[string][]byte {
		for _, active := range issuers {
			if active {
				return nil
			}
		}
		files := map[string][]byte{
			"ops/journal":                           recoveryRead(t, f.client.config.StatePath),
			"ops/journal.lock":                      recoveryRead(t, f.client.config.StatePath+".lock"),
			"ops/journal.run-" + runIdentity(f.req): recoveryRead(t, f.client.recordPath(runIdentity(f.req))),
		}
		if err := filepath.WalkDir(f.root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() {
				return errors.New("non-regular synthetic file")
			}
			rel, err := filepath.Rel(f.root, path)
			if err != nil {
				return err
			}
			files[filepath.Join("worker", rel)] = recoveryRead(t, path)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		// Kanban is an opaque fake adapter, not an invented native DB format.
		files["kanban/opaque"] = []byte("synthetic frozen Kanban adapter")
		return files
	}
	issuers["stdio-client"] = true
	if snapshot() != nil {
		t.Fatal("snapshot allowed concurrent stdio issuer")
	}
	issuers["stdio-client"] = false
	files := snapshot()
	if files == nil {
		t.Fatal("quiescent snapshot refused")
	}
	// Restore into a different temporary state root, preserving the originals.
	// Worktree/base objects remain at their unchanged synthetic source location;
	// no claim of portable live process identity is made.
	destination := t.TempDir()
	opsPath := filepath.Join(destination, "ops", "journal")
	if err := os.MkdirAll(filepath.Dir(opsPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(opsPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := InitializeJournal(opsPath); err != nil {
		t.Fatal(err)
	}
	fixtureConfig := f.client.config
	fixtureConfig.StatePath = opsPath
	// Test-only reconstruction to reach native record validation below. This
	// is NOT an accepted restore: real copied lock evidence must refuse.
	installRecoveryJournal(t, fixtureConfig, recoveryJournal(t, f.client.config.StatePath))
	for name, data := range files {
		if name == "ops/journal" || name == "ops/journal.lock" {
			continue
		}
		path := filepath.Join(destination, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		recoveryWrite(t, path, data)
	}
	originalFixture := f
	cfg := f.client.config
	cfg.StatePath = filepath.Join(destination, "ops", "journal")
	cfg.SSHBinary = filepath.Join(destination, "fake-ssh")
	client, err := newFixtureSSHExecutor(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	f = &p3Fixture{t: t, client: client, req: f.req, binary: f.binary, root: filepath.Join(destination, "worker"), launches: f.launches}
	body := "#!/bin/sh\nfor command do :; done\nexport SSH_ORIGINAL_COMMAND=\"$command\"\n" +
		"export HOMELAB_RUN_AGENT_STATE=" + remoteQuote(f.root) + "\n" +
		"export HOMELAB_RUN_AGENT_ROOTS=" + remoteQuote(f.req.Repo) + "\nexec " + remoteQuote(f.binary) + "\n"
	if err := os.WriteFile(cfg.SSHBinary, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	defer func() {
		for name, data := range files {
			var path string
			switch {
			case strings.HasPrefix(name, "worker/"):
				path = filepath.Join(originalFixture.root, strings.TrimPrefix(name, "worker/"))
			case strings.HasPrefix(name, "ops/journal"):
				path = originalFixture.client.config.StatePath + strings.TrimPrefix(name, "ops/journal")
			default:
				continue
			}
			if string(recoveryRead(t, path)) != string(data) {
				t.Error("original synthetic evidence changed")
			}
		}
	}()
	original := recoveryRead(t, f.recordPath())
	// Actual private runner record generated by the current binary; never print
	// its Token/process details. Version is a write counter, NOT a schema version.
	var native map[string]json.RawMessage
	if json.Unmarshal(original, &native) != nil || native["Version"] == nil || native["ID"] == nil {
		t.Fatal("native private format changed")
	}
	for _, variant := range []string{"unchanged", "missing-receipt", "corrupt", "new-wire-version", "cross-run", "changed-pin", "missing-pin", "cancel-reply-lost"} {
		t.Run(variant, func(t *testing.T) {
			pin := f.client.recordPath(runIdentity(f.req))
			pinned := recoveryRead(t, pin)
			defer recoveryWrite(t, f.recordPath(), original)
			defer recoveryWrite(t, pin, pinned)
			client, err := newFixtureSSHExecutor(t, f.client.config)
			if err != nil {
				t.Fatal(err)
			}
			s := NewServer(platform, client, client.config, NullAudit())
			switch variant {
			case "missing-receipt":
				if err := os.Remove(f.recordPath()); err != nil {
					t.Fatal(err)
				}
			case "corrupt":
				recoveryWrite(t, f.recordPath(), []byte("{"))
			case "cross-run":
				recoveryWrite(t, f.recordPath(), []byte(strings.Replace(string(original), `"Harness":"codex"`, `"Harness":"opencode"`, 1)))
			case "changed-pin":
				recoveryWrite(t, pin, []byte(strings.Replace(string(pinned), "objective.md", "other.md", 1)))
			case "missing-pin":
				if err := os.Remove(pin); err != nil {
					t.Fatal(err)
				}
			case "new-wire-version":
				// Native P3 is unversioned; reject any advertised version rather
				// than treating the durable write counter as compatibility proof.
				status, err := client.observeRun(ctx, runIdentity(f.req))
				if err != nil {
					t.Fatal(err)
				}
				b, _ := json.Marshal(status)
				b = append([]byte(`{"contract_version":2,`), b[1:]...)
				if _, err := decodeP3Run(b, f.req); !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatal("new wire version accepted")
				}
			case "cancel-reply-lost":
				// Test-only synthetic cut after an already-submitted cancel. The
				// production adapter cannot submit cancel. Native terminal proof
				// still lacks the full binding; keep both reservations UNKNOWN.
				var rec map[string]any
				if json.Unmarshal(original, &rec) != nil {
					t.Fatal("record")
				}
				rec["State"], rec["Quiescent"], rec["CancelRequested"], rec["LiveProcesses"] = "cancelled", true, true, 0
				rec["WorkerStarted"] = true
				b, _ := json.Marshal(rec)
				recoveryWrite(t, f.recordPath(), b)
				j := recoveryJournal(t, client.config.StatePath)
				j.Operations["c1:attempt:1:cancel"] = &operation{Attempt: 1, Kind: "cancel_run", Card: "c1", Key: "c1:attempt:1:cancel", RunID: runIdentity(f.req), Params: json.RawMessage(`{"run_id":"` + runIdentity(f.req) + `"}`), Unknown: true}
				installRecoveryJournal(t, client.config, j)
			}
			if _, err := s.reconcile(ctx, "c1", "c1:attempt:1:start"); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal("native evidence settled start", err)
			}
			if variant == "cancel-reply-lost" {
				if _, err := s.reconcile(ctx, "c1", "c1:attempt:1:cancel"); !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatal("native evidence settled cancel", err)
				}
			}
			j := recoveryJournal(t, client.config.StatePath)
			keys := []string{f.req.IdempotencyKey}
			if variant == "cancel-reply-lost" {
				keys = append(keys, "c1:attempt:1:cancel")
			}
			if len(j.Operations) != 1+len(keys) {
				t.Fatal("recovery added or removed an operation")
			}
			for _, key := range keys {
				o := j.Operations[key]
				if o == nil || o.Key != key || o.Card != f.req.CardID || o.Attempt != 1 ||
					!o.Unknown || o.Released || o.Completed != nil {
					t.Fatalf("unproven evidence cleared reservation %s", key)
				}
			}
			start := j.Operations[f.req.IdempotencyKey]
			if start.Kind != "start_run" || start.Start == nil || *start.Start != f.req {
				t.Fatal("recovery changed the start identity")
			}
			if cancel := j.Operations["c1:attempt:1:cancel"]; variant == "cancel-reply-lost" &&
				(cancel.Kind != "cancel_run" || cancel.RunID != runIdentity(f.req)) {
				t.Fatal("recovery changed the cancel identity")
			}
			requireRetainedCreate(t, j, create)
			if _, err := s.StartRun(ctx, f.req); !errors.Is(err, ErrUnsupportedRunContract) {
				t.Fatal("production start fence opened", err)
			}
			if _, err := s.CollectRun(ctx, runIdentity(f.req), "c1", "c1:attempt:1:collect"); err == nil {
				t.Fatal("unproven collection authorized release")
			}
		})
	}
	if string(recoveryRead(t, f.launches+".submissions")) != "submit\n" || string(recoveryRead(t, f.launches)) != "start\n" {
		t.Fatal("native transport or harness replayed")
	}
}

// installRecoveryJournal is a synthetic fixture writer, never a product restore
// or migration API. It preserves the new fixture's own stable lock evidence.
func installRecoveryJournal(t *testing.T, cfg Config, j journal) {
	t.Helper()
	s := NewServer(nil, nil, cfg, NullAudit())
	unlock, err := s.lockJournal()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	s.journal, s.operations = j, j.Operations
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryContractJournalRestoreLimits(t *testing.T) {
	// Native admission refusals now replace the former gap characterization.
	TestAdmissionRefusalsPreserveEvidence(t)
}

func (r *recoveryRuns) Settled(_ context.Context, req StartRunRequest, rec RunRecord) (bool, error) {
	return r.custody && terminal(rec.Status), nil
}
func (r *recoveryRuns) CustodyReceipt(_ context.Context, req StartRunRequest, rec RunRecord) (CustodyReceipt, error) {
	if !r.custody {
		return CustodyReceipt{}, ErrNotFound
	}
	return syntheticCustody(req, rec), nil
}
func (r *recoveryRuns) VerifyCustody(_ context.Context, req StartRunRequest, rec RunRecord, c CustodyReceipt) error {
	if !r.custody || c != syntheticCustody(req, rec) {
		return ErrOutcomeUncertain
	}
	return nil
}
