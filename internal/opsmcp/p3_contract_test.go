package opsmcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Use the actual P3 binary as the forced-command peer. Only SSH and tmux are
// replaced; no network, provider or installed harness is invoked. Every runner
// invocation starts a new process and reads the same on-disk state.
type p3Fixture struct {
	t                      *testing.T
	client                 *ForcedSSH
	req                    StartRunRequest
	binary, root, launches string
	tmux                   string
}

func newP3Fixture(t *testing.T) *p3Fixture {
	t.Helper()
	dir := t.TempDir()
	f := &p3Fixture{t: t, binary: filepath.Join(dir, "run-agent"), root: filepath.Join(dir, "state"), launches: filepath.Join(dir, "launches")}
	build := exec.Command("go", "build", "-o", f.binary, "../../cmd/homelab-run-agent")
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build real P3: %v: %s", err, b)
	}
	work := filepath.Join(dir, "worktree")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", work}, args...)...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fixture git: %v: %s", err, b)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "-q", "--initial-branch=fixture")
	if err := os.WriteFile(filepath.Join(work, "objective.md"), []byte("Synthetic objective\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "objective.md")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture")
	tmux := filepath.Join(dir, "fake-tmux")
	f.tmux = tmux
	if err := os.WriteFile(tmux, []byte("#!/bin/sh\nprintf 'start\\n' >> "+remoteQuote(f.launches)+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	client, req := p3Client(t, "exit 1\n")
	req.Repo, req.BaseRef = work, git("rev-parse", "HEAD")
	digest := sha256.Sum256([]byte("Synthetic objective\n"))
	req.ObjectiveSHA256 = hex.EncodeToString(digest[:])
	f.client, f.req = client, req
	if err := client.pin(req); err != nil {
		t.Fatal(err)
	}
	body := "#!/bin/sh\nfor command do :; done\nexport SSH_ORIGINAL_COMMAND=\"$command\"\n" +
		"export PATH=" + remoteQuote(dir+":/usr/bin:/bin") + "\n" +
		"export HOMELAB_RUN_AGENT_HOST=pve-node\nexport HOMELAB_RUN_AGENT_WORKER_ID=3000\n" +
		"export HOMELAB_RUN_AGENT_STATE=" + remoteQuote(f.root) + "\n" +
		"export HOMELAB_RUN_AGENT_ROOTS=" + remoteQuote(work) + "\n" +
		"export HOMELAB_RUN_AGENT_TMUX=" + remoteQuote(tmux) + "\n" +
		"exec " + remoteQuote(f.binary) + "\n"
	if err := os.WriteFile(client.config.SSHBinary, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	return f
}

// Test-only submission bypass: production command/ValidateStart remain fenced.
func (f *p3Fixture) invoke(command string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.client.config.SSHBinary, command)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	cmd.WaitDelay = time.Second
	return cmd.Output()
}

func (f *p3Fixture) start() {
	f.t.Helper()
	b, _ := json.Marshal(nativeRequest(f.req))
	_, err := f.invoke("start --protocol-version 1 --request " + base64.RawURLEncoding.EncodeToString(b))
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *p3Fixture) recordPath() string { return filepath.Join(f.root, runIdentity(f.req), "run.json") }

func TestP3RealContractExchange(t *testing.T) {
	t.Parallel()
	f := newP3Fixture(t)
	f.start()
	ctx := context.Background()
	id := runIdentity(f.req)
	p, err := f.client.observeRun(ctx, id)
	if err != nil || p.RunID != id || p.Harness != "codex" || p.Base != f.req.BaseRef || !p.OutcomeUncertain {
		t.Fatalf("native P3 observation: %+v, %v", p, err)
	}
	events, err := f.client.observeEvents(ctx, id)
	if err != nil || len(events) != 1 || events[0].Sequence != 1 || events[0].Kind != "started" {
		t.Fatalf("native P3 events: %+v, %v", events, err)
	}
	if _, err := f.client.GetRun(ctx, id); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(err)
	}
	if _, err := f.client.FindRun(ctx, f.req); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(err)
	}
	if lines, err := f.client.tailRun(ctx, id, 50); err != nil || len(lines) != 1 {
		t.Fatal(err)
	}

	t.Run("denied-runner-contract-extensions", func(t *testing.T) {
		for _, command := range []string{
			"start --run-id " + id + " --worktree " + remoteQuote(f.req.Repo) + " --harness codex --base-ref main",
			"start --run-id " + id + " --worktree " + remoteQuote(f.req.Repo) + " --harness codex --objective-file objective.md",
			"status --run-id " + id + " --contract-version 1", "status --run-id " + id + " --card-id c1",
			"download --run-id " + id, "__worker " + id, "status --run-id " + id + "; true",
		} {
			if _, err := f.invoke(command); err == nil {
				t.Errorf("P3 unexpectedly accepts %q", command)
			}
		}
	})

	t.Run("cancel-before-worker-is-uncertain", func(t *testing.T) {
		b, err := f.invoke("cancel --protocol-version 1 --run-id " + id)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 3 {
			t.Fatalf("cancel before worker: %v", err)
		}
		obs, err := decodeP3Run(b, f.req)
		if err != nil || !obs.CancelRequested || !obs.OutcomeUncertain || obs.Quiescent {
			t.Fatal(obs, err)
		}
		if err := f.client.CancelRun(ctx, id, "c1:attempt:1:cancel"); !errors.Is(err, ErrUnsupportedRunContract) {
			t.Fatal(err)
		}
	})

	t.Run("terminal-metadata-cannot-release-or-collect", func(t *testing.T) {
		b, err := os.ReadFile(f.recordPath())
		if err != nil {
			t.Fatal(err)
		}
		var record map[string]any
		if err := json.Unmarshal(b, &record); err != nil {
			t.Fatal(err)
		}
		record["State"], record["Quiescent"], record["exit_code"], record["result_commit"] = "finished", true, 0, f.req.BaseRef
		b, _ = json.Marshal(record)
		if err := os.WriteFile(f.recordPath(), b, 0600); err != nil {
			t.Fatal(err)
		}
		obs, err := f.client.observeRun(ctx, id)
		if err != nil || obs.State != "finished" {
			t.Fatal(obs, err)
		}
		if _, err := f.client.GetRun(ctx, id); !errors.Is(err, ErrUnsupportedRunContract) {
			t.Fatal(err)
		}
		if _, err := f.client.CollectRun(ctx, id, "c1:attempt:1:collect"); !errors.Is(err, ErrUnsupportedRunContract) {
			t.Fatal(err)
		}
		// Real runner collect gives path/hash/size, never artifact bytes or a
		// custody receipt. Existing runner tests separately prove bundle objects.
		b, err = f.invoke("collect --protocol-version 1 --run-id " + id)
		if err != nil {
			t.Fatal(err)
		}
		var collection struct {
			Bundle struct {
				Path, SHA256 string
				Size         int64
			}
		}
		if json.Unmarshal(b, &collection) != nil || collection.Bundle.Path != id+"/result.bundle" || collection.Bundle.Size <= 0 || len(collection.Bundle.SHA256) != 64 {
			t.Fatal("invalid native collection metadata")
		}
		// A sealed worker-local bundle survives source loss, but still proves
		// no independent custody or cleanup authorization.
		if err := os.Rename(filepath.Join(f.req.Repo, ".git"), filepath.Join(f.req.Repo, "retained-git")); err != nil {
			t.Fatal(err)
		}
		if _, err := f.invoke("collect --protocol-version 1 --run-id " + id); err != nil {
			t.Fatal("sealed collection depended on source worktree")
		}
	})
}

type lostP3Reply struct {
	*ForcedSSH
	fixture *p3Fixture
}

func (s lostP3Reply) ValidateStart(StartRunRequest) error { return nil }
func (s lostP3Reply) StartRun(_ context.Context, r StartRunRequest) (RunRecord, error) {
	b, err := os.ReadFile(s.config.StatePath)
	var j journal
	if err != nil || json.Unmarshal(b, &j) != nil || j.Operations[r.IdempotencyKey] == nil ||
		!j.Operations[r.IdempotencyKey].Unknown || j.Operations[r.IdempotencyKey].Start == nil || *j.Operations[r.IdempotencyKey].Start != r {
		s.fixture.t.Fatal("start reached transport before durable exact intent")
	}
	// Count submissions independently of P3's duplicate-run launch suppression.
	counter, err := os.OpenFile(s.fixture.launches+".submissions", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		s.fixture.t.Fatal(err)
	}
	_, writeErr := counter.WriteString("submit\n")
	closeErr := counter.Close()
	if writeErr != nil || closeErr != nil {
		s.fixture.t.Fatal("submission counter failed")
	}
	s.fixture.start()
	return RunRecord{}, ErrOutcomeUncertain // drop the real platform reply
}

func (f *p3Fixture) assertLostStart(t *testing.T) {
	t.Helper()
	j := recoveryJournal(t, f.client.config.StatePath)
	o := j.Operations[f.req.IdempotencyKey]
	if o == nil || o.Kind != "start_run" || o.Card != f.req.CardID || o.Attempt != 1 ||
		o.Key != f.req.IdempotencyKey || o.Start == nil || *o.Start != f.req ||
		!o.Unknown || o.Released || o.Completed != nil {
		t.Fatal("lost reply lacks the original durable UNKNOWN start intent")
	}
	if string(recoveryRead(t, f.launches+".submissions")) != "submit\n" ||
		string(recoveryRead(t, f.launches)) != "start\n" {
		t.Fatal("lost reply must follow exactly one native submission and launch")
	}
	if _, err := os.Stat(f.recordPath()); err != nil {
		t.Fatal("lost reply has no native run record", err)
	}
}

func TestP3LostReplyRestartKeepsFence(t *testing.T) {
	t.Parallel()
	f := newP3Fixture(t)
	ctx := context.Background()
	f.client.config.WorkerHosts = map[int]WorkerHost{f.req.WorkerID: x2Host(f.req.Host)}
	platform := newFakeProxmox()
	server := NewServer(platform, lostP3Reply{f.client, f}, f.client.config, NullAudit())
	prepareBoundStart(t, server, f.req)
	create := recoveryJournal(t, f.client.config.StatePath).Operations["c1:attempt:1:create"]
	requireRetainedCreate(t, recoveryJournal(t, f.client.config.StatePath), create)
	if _, err := server.StartRun(ctx, f.req); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	f.assertLostStart(t)
	client, err := newFixtureSSHExecutor(t, f.client.config)
	if err != nil {
		t.Fatal(err)
	}
	server = NewServer(platform, lostP3Reply{client, f}, client.config, NullAudit())
	if _, err := server.StartRun(ctx, f.req); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	f.assertLostStart(t)
	// Reconcile uses the production read-only adapter after both sides restart.
	server = NewServer(platform, client, client.config, NullAudit())
	for _, corrupt := range []string{"valid", "missing", "corrupt", "cross-run", "terminal"} {
		t.Run(corrupt, func(t *testing.T) {
			original, err := os.ReadFile(f.recordPath())
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := os.WriteFile(f.recordPath(), original, 0600); err != nil {
					t.Error(err)
				}
			}()
			switch corrupt {
			case "missing":
				if err := os.Remove(f.recordPath()); err != nil {
					t.Fatal(err)
				}
			case "corrupt":
				if err := os.WriteFile(f.recordPath(), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "cross-run", "terminal":
				var r map[string]any
				if err := json.Unmarshal(original, &r); err != nil {
					t.Fatal(err)
				}
				if corrupt == "cross-run" {
					r["Harness"] = "opencode"
				} else {
					r["State"], r["Quiescent"], r["exit_code"], r["result_commit"] = "finished", true, 0, f.req.BaseRef
				}
				changed, _ := json.Marshal(r)
				if err := os.WriteFile(f.recordPath(), changed, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := server.CallTool(ctx, "reconcile_run", json.RawMessage(`{"card_id":"c1","idempotency_key":"c1:attempt:1:start"}`)); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal("unproven P3 binding settled", err)
			}
			if _, err := server.CollectRun(ctx, runIdentity(f.req), "c1", "c1:attempt:1:collect"); err == nil {
				t.Fatal("metadata authorized collection")
			}
			b, err := os.ReadFile(client.config.StatePath)
			if err != nil {
				t.Fatal(err)
			}
			var j journal
			if json.Unmarshal(b, &j) != nil {
				t.Fatal("invalid recovery journal")
			}
			o := j.Operations[f.req.IdempotencyKey]
			if o == nil || !o.Unknown || o.Released || o.Completed != nil || o.Start == nil || *o.Start != f.req {
				t.Fatal("unknown reservation lost")
			}
			requireRetainedCreate(t, j, create)
		})
	}
	if _, err := server.StartRun(ctx, f.req); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(err)
	}
	b, err := os.ReadFile(f.launches)
	if err != nil || string(b) != "start\n" {
		t.Fatal("start replayed", err)
	}
	b, err = os.ReadFile(f.launches + ".submissions")
	if err != nil || string(b) != "submit\n" {
		t.Fatal("start transport replayed", err)
	}
}

func TestP3WorkerExitQuiescenceAndBundle(t *testing.T) {
	t.Parallel()
	f := newP3Fixture(t)
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "descendant")
	git := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("bundle import: %v: %s", err, b)
		}
		return b
	}
	// Retain the prerequisite base independently, before any result is created.
	destination := filepath.Join(dir, "imported.git")
	git("clone", "--bare", "--quiet", "--no-hardlinks", f.req.Repo, destination)
	// The supervisor must reap a setsid descendant that cleared its environment
	// and inherited the output pipe before the client can observe completion.
	body := "#!/bin/sh\nprintf 'synthetic-private-value\\n'\n" +
		"printf 'new result blob\\n' > result.txt\ngit add result.txt\n" +
		"git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm result || exit 1\n" +
		"setsid env -i PATH=/usr/bin:/bin /bin/sh -c " + remoteQuote("echo $$ > "+remoteQuote(pidPath)+"; exec sleep 30") + " &\n" +
		"while test ! -s " + remoteQuote(pidPath) + "; do sleep 0.01; done\nexit 0\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(f.binary), "codex"), []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	// Execute Start's exact tmux command/environment. Do not invoke __worker
	// directly or supply pins here: deployment config must survive Start's hop.
	tmux := "#!/bin/sh\nset -eu\n" +
		"test \"$#\" -eq 9\ntest \"$3\" = new-session\ntest \"$7\" = -c\n" +
		"printf 'start\\n' >> " + remoteQuote(f.launches) + "\n" +
		"cd \"$8\"\nexec /bin/sh -c \"$9\"\n"
	if err := os.WriteFile(f.tmux, []byte(tmux), 0700); err != nil {
		t.Fatal(err)
	}
	f.start()
	// Repeating the bound request must observe the same result, never replay.
	f.start()
	if b, err := os.ReadFile(f.launches); err != nil || string(b) != "start\n" {
		t.Fatal("expected one worker launch", err)
	}
	pidBytes, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil || pid <= 1 {
		t.Fatal("invalid fixture descendant")
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatal("descendant remained after worker exit", err)
	}
	obs, err := f.client.observeRun(context.Background(), runIdentity(f.req))
	if err != nil || obs.State != "finished" || !obs.Quiescent || obs.LiveProcesses != 0 || obs.ResultCommit == "" || obs.ResultCommit == f.req.BaseRef {
		t.Fatal(obs, err)
	}
	events, err := f.client.observeEvents(context.Background(), runIdentity(f.req))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(events)
	if len(events) < 2 || bytes.Contains(b, []byte("synthetic-private-value")) {
		t.Fatal("unsafe native worker telemetry")
	}
	if _, err := f.invoke("collect --protocol-version 1 --run-id " + runIdentity(f.req)); err != nil {
		t.Fatal(err)
	}
	bundle, err := os.ReadFile(filepath.Join(f.root, runIdentity(f.req), "result.bundle"))
	if err != nil {
		t.Fatal(err)
	}
	// Test-only local custody verifies actual objects after process exit. There
	// is no P3 SSH command for this copy, so production collection remains fenced.
	retained := filepath.Join(dir, "retained.bundle")
	if err := os.WriteFile(retained, bundle, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.req.Repo, f.req.Repo+"-retained-source"); err != nil {
		t.Fatal(err)
	}
	git("--git-dir="+destination, "fetch", "--quiet", retained, "refs/heads/fixture:refs/heads/result")
	if b := git("--git-dir="+destination, "show", obs.ResultCommit+":result.txt"); string(b) != "new result blob\n" {
		t.Fatal("bundle did not retain result objects")
	}
	if _, err := f.client.CollectRun(context.Background(), runIdentity(f.req), "c1:attempt:1:collect"); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(err)
	}
}

func TestP3EventSchemaBoundsAndDiagnostics(t *testing.T) {
	t.Parallel()
	s, r := p3Client(t, "exit 1\n")
	e := P3EventObservation{ProtocolVersion: 1, RequestHash: nativeRequest(r).Hash(), Attempt: 1, Sequence: 1, Time: "2026-10-15T00:00:00Z", Kind: "started", RunID: runIdentity(r), State: "starting"}
	line, _ := json.Marshal(e)
	valid := append(append([]byte{}, line...), '\n')
	if _, err := decodeP3Events(valid, runIdentity(r)); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string][]byte{
		"unterminated": line, "duplicate-sequence": append(append([]byte{}, valid...), valid...),
		"cross-run":       bytes.Replace(valid, []byte(runIdentity(r)), []byte("foreign"), 1),
		"unknown-version": bytes.Replace(valid, []byte(`"sequence":1`), []byte(`"sequence":1,"contract_version":1`), 1),
		"raw-text":        []byte("synthetic-private-value\n"),
		"oversize":        bytes.Repeat([]byte(" "), p3MaxReply+1),
		"duplicate-key":   bytes.Replace(valid, []byte(`"sequence":1`), []byte(`"sequence":1,"sequence":1`), 1),
		"negative-count":  bytes.Replace(valid, []byte(`"bytes":0`), []byte(`"bytes":-1`), 1),
		"unknown-field":   bytes.Replace(valid, []byte(`"sequence":1`), []byte(`"sequence":1,"text":"synthetic-private-value"`), 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeP3Events(bad, runIdentity(r)); err == nil {
				t.Fatal("invalid native events accepted")
			}
		})
	}
	if err := os.WriteFile(s.config.SSHBinary, []byte("#!/bin/sh\nprintf 'synthetic-private-value' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if obs, err := s.observeRun(context.Background(), runIdentity(r)); !errors.Is(err, ErrOutcomeUncertain) || obs.RunID != "" || strings.Contains(err.Error(), "synthetic-private-value") {
		t.Fatal("diagnostic bytes escaped")
	}
}

func TestP3StatusSchemaAndBinding(t *testing.T) {
	t.Parallel()
	_, r := p3Client(t, "exit 1\n")
	valid := map[string]any{"protocol_version": 1, "request_hash": nativeRequest(r).Hash(), "attempt": 1, "run_id": runIdentity(r), "state": "finished", "created": "2026-10-15T00:00:00Z", "harness": "codex", "base": r.BaseRef, "result_commit": strings.Repeat("b", 40), "exit_code": 0, "quiescent": true, "live_processes": 0, "cancel_requested": false, "bytes": 10, "lines": 1, "truncated": false, "outcome_uncertain": false}
	b, _ := json.Marshal(valid)
	if _, err := decodeP3Run(b, r); err != nil {
		t.Fatal(err)
	}
	for field := range valid {
		if field == "result_commit" || field == "exit_code" {
			continue
		}
		t.Run("missing-"+field, func(t *testing.T) {
			var v map[string]any
			_ = json.Unmarshal(b, &v)
			delete(v, field)
			bad, _ := json.Marshal(v)
			if _, err := decodeP3Run(bad, r); err == nil {
				t.Fatal("missing field accepted")
			}
		})
	}
	for field, value := range map[string]any{"run_id": "foreign", "harness": "opencode", "base": strings.Repeat("c", 40), "state": "complete", "created": "2026-10-15T00:00:00+00:00", "quiescent": false, "live_processes": 1, "outcome_uncertain": true, "exit_code": 256, "bytes": -1, "result_commit": "bad", "contract_version": 2, "Version": 1, "worktree": r.Repo, "diagnostic": "synthetic-private-value"} {
		t.Run(field, func(t *testing.T) {
			var v map[string]any
			_ = json.Unmarshal(b, &v)
			v[field] = value
			bad, _ := json.Marshal(v)
			if _, err := decodeP3Run(bad, r); err == nil {
				t.Fatal("invalid field accepted")
			}
		})
	}
	for _, bad := range [][]byte{append(append([]byte{}, b...), []byte(`{}`)...), []byte(`null`), bytes.Replace(b, []byte(`"quiescent":true`), []byte(`"quiescent":null`), 1), bytes.Replace(b, []byte(`"state":"finished"`), []byte(`"state":"running","state":"finished"`), 1), bytes.Replace(b, []byte(`"run_id"`), []byte(`"RUN_ID"`), 1)} {
		if _, err := decodeP3Run(bad, r); err == nil {
			t.Fatal("noncanonical framing accepted")
		}
	}
	for _, change := range []func(*StartRunRequest){func(r *StartRunRequest) { r.CardID = "c2" }, func(r *StartRunRequest) { r.Repo += "-other" }, func(r *StartRunRequest) { r.Harness = HarnessOpencode }, func(r *StartRunRequest) { r.BaseRef = "other" }, func(r *StartRunRequest) { r.ObjectiveFile = "other.md" }, func(r *StartRunRequest) { r.IdempotencyKey = "c1:attempt:1:start:2" }, func(r *StartRunRequest) { r.Host = "example.invalid" }} {
		changed := r
		change(&changed)
		if _, err := decodeP3Run(b, changed); err == nil {
			t.Fatal("cross-request observation accepted")
		}
	}
}

func TestP3TransportCancellationAndInjection(t *testing.T) {
	t.Parallel()
	s, r := p3Client(t, "exec sleep 30\n")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := s.command(ctx, r, "status"); !errors.Is(err, ErrOutcomeUncertain) || time.Since(start) > 2*time.Second {
		t.Fatal(err)
	}
	for _, host := range []string{"-oProxyCommand=bad", "pve-node;bad", "pve-node\n-oBad=yes", "$(bad)", "pve-node bad"} {
		r.Host = host
		s.config.SSHHosts = []string{host}
		if _, err := s.command(context.Background(), r, "status"); !errors.Is(err, ErrInvalidArguments) {
			t.Fatal("host injection accepted", err)
		}
	}
}
