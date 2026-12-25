//go:build linux

package opsmcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/resultcustody"
)

func x4JSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func x4Write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0700); err != nil {
		t.Fatal(err)
	}
}
func x4Status(r StartRunRequest) P3RunObservation {
	zero := 0
	return P3RunObservation{ProtocolVersion: 1, RequestHash: nativeRequest(r).Hash(), Attempt: 1, RunID: runIdentity(r), State: "finished", Created: "2026-10-22T00:00:00Z", Harness: string(r.Harness), Base: r.BaseRef, ResultCommit: r.BaseRef, ExitCode: &zero, Quiescent: true}
}
func x4Timeout(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}
func x4Count(t *testing.T, path, action string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "'"+action+"' ") {
			n++
		}
	}
	return n
}

// Only the transport and harness are fake. The pinned argv invokes the real
// runner's forced-command parser, supervisor, records, events and bundle verbs.
func x4Fixture(t *testing.T, mode, lose string) (*p3Fixture, *nativeSSH, string) {
	t.Helper()
	f := newP3Fixture(t)
	// Start must create its own pin; remove only this fresh fixture's pin.
	if err := os.Remove(f.client.recordPath(runIdentity(f.req))); err != nil {
		t.Fatal(err)
	}
	if mode == "budget" {
		f.req.Budget.RuntimeSeconds = 1
		f.client.config.RunBudget = f.req.Budget
	}
	dir := filepath.Dir(f.binary)
	calls := filepath.Join(dir, "calls")
	expectedPin := filepath.Join(dir, "expected-pin")
	if err := os.WriteFile(expectedPin, x4JSON(t, f.req), 0600); err != nil {
		t.Fatal(err)
	}
	prefix := "#!/bin/sh\nset -eu\nfor command do :; done\n" +
		"cmp -s " + remoteQuote(expectedPin) + " " + remoteQuote(f.client.recordPath(runIdentity(f.req))) + "\n" +
		"printf '%s\\n' \"$@\" > " + remoteQuote(filepath.Join(dir, "argv")) + "\n" +
		"cat /proc/$$/environ > " + remoteQuote(filepath.Join(dir, "environment")) + "\n" +
		"printf '%s\\n' \"$command\" >> " + remoteQuote(calls) + "\n" +
		"export SSH_ORIGINAL_COMMAND=\"$command\"\nexport PATH=" + remoteQuote(dir+":/usr/bin:/bin") + "\n" +
		"export HOMELAB_RUN_AGENT_HOST=pve-node HOMELAB_RUN_AGENT_WORKER_ID=3000\n" +
		"export HOMELAB_RUN_AGENT_STATE=" + remoteQuote(f.root) + "\nexport HOMELAB_RUN_AGENT_ROOTS=" + remoteQuote(f.req.Repo) + "\n" +
		"export HOMELAB_RUN_AGENT_TMUX=" + remoteQuote(f.tmux) + "\n"
	body := "exec " + remoteQuote(f.binary) + "\n"
	if lose != "" {
		body = "case \"$command\" in \"'" + lose + "' \"*) " + remoteQuote(f.binary) + " >/dev/null 2>&1; exit 255;; esac\n" + body
	}
	x4Write(t, f.client.config.SSHBinary, prefix+body)
	tmux := "#!/bin/sh\nset -eu\ntest \"$#\" -eq 9\nprintf 'start\\n' >> " + remoteQuote(f.launches) + "\ncd \"$8\"\n"
	switch mode {
	case "finish":
		tmux += "exec /bin/sh -c \"$9\"\n"
	case "async", "budget":
		tmux += "/bin/sh -c \"$9\" >/dev/null 2>&1 &\n"
	case "no-launch":
		tmux += "exit 1\n"
	}
	x4Write(t, f.tmux, tmux)
	secret := "sk-" + strings.Repeat("syntheticX4", 4)
	harness := "#!/bin/sh\nset -eu\nprintf '%s\\n' " + remoteQuote(secret) + "\n"
	if mode == "async" || mode == "budget" {
		harness += "exec sleep 20\n"
	} else {
		// Enough incompressible bytes for several 32 KiB binary windows.
		harness += "head -c 100000 /dev/urandom > result.bin\ngit add result.bin\ngit -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm result\n"
	}
	x4Write(t, filepath.Join(dir, "codex"), harness)
	return f, &nativeSSH{ssh: f.client}, calls
}

func TestX4NativeLostStartRestartAndBundle(t *testing.T) {
	t.Parallel()
	f, n, calls := x4Fixture(t, "finish", "start")
	ctx := x4Timeout(t, 20*time.Second)
	var audit bytes.Buffer
	f.client.config.WorkerHosts = map[int]WorkerHost{f.req.WorkerID: x2Host(f.req.Host)}
	platform := newFakeProxmox()
	server := NewServer(platform, n, f.client.config, NewAuditLogger(&audit))
	prepareBoundStart(t, server, f.req)
	create := recoveryJournal(t, f.client.config.StatePath).Operations["c1:attempt:1:create"]
	requireRetainedCreate(t, recoveryJournal(t, f.client.config.StatePath), create)
	assertLostStart := func() {
		t.Helper()
		o := recoveryJournal(t, f.client.config.StatePath).Operations[f.req.IdempotencyKey]
		if o == nil || o.Kind != "start_run" || o.Card != f.req.CardID || o.Attempt != 1 ||
			o.Key != f.req.IdempotencyKey || o.Start == nil || *o.Start != f.req ||
			!o.Unknown || o.Released || o.Completed != nil {
			t.Fatal("lost reply lacks the original durable UNKNOWN start intent")
		}
		if x4Count(t, calls, "start") != 1 || string(recoveryRead(t, f.launches)) != "start\n" {
			t.Fatal("lost reply must follow exactly one native submission and launch")
		}
		if string(recoveryRead(t, f.client.recordPath(runIdentity(f.req))+".start")) != nativeRequest(f.req).Hash() {
			t.Fatal("lost reply lacks the native start intent")
		}
		if _, err := os.Stat(f.recordPath()); err != nil {
			t.Fatal("lost reply has no native run record", err)
		}
	}
	args := x4JSON(t, map[string]any{"host": f.req.Host, "worker_id": f.req.WorkerID, "harness": f.req.Harness, "repo": f.req.Repo, "base_ref": f.req.BaseRef, "objective_file": f.req.ObjectiveFile, "objective_sha256": f.req.ObjectiveSHA256, "card_id": f.req.CardID, "idempotency_key": f.req.IdempotencyKey})
	if _, err := server.CallTool(ctx, "start_run", args); !errors.Is(err, ErrOutcomeUncertain) || ExitCodeFor(err) != 78 {
		t.Fatal("lost start must be UNKNOWN", err)
	}
	assertLostStart()
	restarted, err := newFixtureSSHExecutor(t, f.client.config)
	if err != nil {
		t.Fatal(err)
	}
	n = &nativeSSH{ssh: restarted}
	server = NewServer(platform, n, f.client.config, NewAuditLogger(&audit))
	// Requeue (including Hermes exit 75) cannot retry an UNKNOWN mutation.
	if _, err := server.StartRun(ctx, f.req); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("requeue escaped UNKNOWN", err)
	}
	assertLostStart()
	reads := x4Count(t, calls, "reconcile")
	value, err := server.reconcile(ctx, f.req.CardID, f.req.IdempotencyKey)
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := value.(RunRecord)
	if !ok || rec.Status != RunStatusDone || rec.RunID != runIdentity(f.req) ||
		rec.CardID != f.req.CardID || rec.Host != f.req.Host || rec.Harness != f.req.Harness {
		t.Fatal("original record not reconciled")
	}
	if x4Count(t, calls, "reconcile") <= reads || x4Count(t, calls, "start") != 1 {
		t.Fatal("reconciliation must read the original run without resubmitting start")
	}
	requireRetainedCreate(t, recoveryJournal(t, f.client.config.StatePath), create)
	if _, err = n.StartRun(ctx, f.req); err != nil {
		t.Fatal(err)
	}
	if x4Count(t, calls, "start") != 1 {
		t.Fatal("start resubmitted")
	}
	launches, err := os.ReadFile(f.launches)
	if err != nil || string(launches) != "start\n" {
		t.Fatal("not exactly one launch", err)
	}
	pinned, err := restarted.requestFor(rec.RunID)
	if err != nil || pinned != f.req {
		t.Fatal("full request not pinned", err)
	}
	lines, err := n.TailRun(ctx, rec.RunID, 200)
	if err != nil || len(lines) < 2 {
		t.Fatal(err)
	}
	receipt, err := n.Describe(ctx, f.req, rec)
	if err != nil {
		t.Fatal(err)
	}
	src, err := n.Open(ctx, receipt)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := io.ReadAll(src)
	closeErr := src.Close()
	if err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	sum := sha256.Sum256(bundle)
	if int64(len(bundle)) != receipt.Size || hex.EncodeToString(sum[:]) != receipt.SHA256 || x4Count(t, calls, "bundle") < 3 {
		t.Fatal("bundle not transferred in bounded chunks")
	}
	argv, err := os.ReadFile(filepath.Join(filepath.Dir(f.binary), "argv"))
	if err != nil {
		t.Fatal(err)
	}
	env, err := os.ReadFile(filepath.Join(filepath.Dir(f.binary), "environment"))
	if err != nil {
		t.Fatal(err)
	}
	if string(env) != "PATH=/usr/bin:/bin\x00LANG=C\x00" {
		t.Fatal("ambient SSH environment inherited")
	}
	words := strings.Split(strings.TrimSuffix(string(argv), "\n"), "\n")
	if len(words) == 0 {
		t.Fatal("missing SSH argv")
	}
	want := pinnedSSHCommand(ctx, restarted.config.SSHBinary, restarted.trust, f.req.Host, words[len(words)-1]).Args[1:]
	if !reflect.DeepEqual(words, want) {
		t.Fatal("native verb bypassed pinned SSH options")
	}
	if restarted.trust.identity == restarted.config.sshTrust.identity || restarted.trust.knownHosts == restarted.config.sshTrust.knownHosts {
		t.Fatal("native verb used source trust paths")
	}
	// Custody-layer proof in this test only; the native transport never grants it.
	retained := filepath.Join(t.TempDir(), "result.bundle")
	if err = os.WriteFile(retained, bundle, 0600); err != nil {
		t.Fatal(err)
	}
	if err = resultcustody.VerifyBundle(ctx, retained, receipt); err != nil {
		t.Fatal(err)
	}
	if _, err = n.Describe(ctx, f.req, rec); err != nil || x4Count(t, calls, "collect") != 1 {
		t.Fatal("collect replayed", err)
	}
	if settled, err := n.Settled(ctx, f.req, rec); settled || err != nil {
		t.Fatal("native bytes granted settlement", err)
	}
	j, err := os.ReadFile(f.client.config.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	var state journal
	if json.Unmarshal(j, &state) != nil || state.Operations[f.req.IdempotencyKey].Released || state.Operations[f.req.IdempotencyKey].Custody != nil {
		t.Fatal("reservation released")
	}
	secret := "sk-" + strings.Repeat("syntheticX4", 4)
	for _, out := range [][]byte{audit.Bytes(), j, []byte(strings.Join(lines, "\n")), x4JSON(t, rec), x4JSON(t, receipt)} {
		if bytes.Contains(out, []byte(secret)) {
			t.Fatal("harness text escaped")
		}
	}
}

func TestX4NativeExitThreeNeverRelaunches(t *testing.T) {
	t.Parallel()
	f, n, calls := x4Fixture(t, "no-launch", "")
	if _, err := n.StartRun(x4Timeout(t, time.Second), f.req); !errors.Is(err, ErrOutcomeUncertain) || ExitCodeFor(err) != 78 {
		t.Fatal(err)
	}
	s, err := newFixtureSSHExecutor(t, f.client.config)
	if err != nil {
		t.Fatal(err)
	}
	n = &nativeSSH{ssh: s}
	if _, err = n.StartRun(x4Timeout(t, 100*time.Millisecond), f.req); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	if x4Count(t, calls, "start") != 1 {
		t.Fatal("exit 3 replayed")
	}
	if p, err := s.observeRun(context.Background(), runIdentity(f.req)); err != nil || !p.OutcomeUncertain || p.Quiescent {
		t.Fatal("absence invented", p, err)
	}
}

func TestX4NativeCancelLostReplyAndBudget(t *testing.T) {
	t.Parallel()
	for _, budget := range []bool{false, true} {
		t.Run(strconv.FormatBool(budget), func(t *testing.T) {
			mode := "async"
			if budget {
				mode = "budget"
			}
			f, n, calls := x4Fixture(t, mode, "cancel")
			ctx := x4Timeout(t, 15*time.Second)
			rec, err := n.StartRun(ctx, f.req)
			if err != nil || (rec.Status != RunStatusRunning && !(budget && rec.Status == RunStatusCanceled)) {
				t.Fatal(rec, err)
			}
			if !budget {
				if err = n.CancelRun(ctx, rec.RunID, "c1:attempt:1:cancel"); !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatal(err)
				}
			}
			s, err := newFixtureSSHExecutor(t, n.ssh.config)
			if err != nil {
				t.Fatal(err)
			}
			n = &nativeSSH{ssh: s}
			obs, err := n.ObserveCancellation(ctx, f.req)
			if err != nil || obs.Receipt != nativeRequest(f.req).CancellationReceipt() || !obs.Quiescent || obs.LiveProcesses != 0 {
				t.Fatal(obs, err)
			}
			if !budget {
				if err = n.CancelRun(ctx, rec.RunID, "c1:attempt:1:cancel"); err != nil {
					t.Fatal(err)
				}
			}
			want := 1
			if budget {
				want = 0
			}
			if x4Count(t, calls, "cancel") != want {
				t.Fatal("cancel resubmitted or budget sent cancel")
			}
			rec, err = n.GetRun(ctx, rec.RunID)
			if err != nil || rec.Status != RunStatusCanceled {
				t.Fatal(rec, err)
			}
			if settled, err := n.Settled(ctx, f.req, rec); settled || err != nil {
				t.Fatal(err)
			}
			if _, err := n.Describe(ctx, f.req, rec); err == nil || x4Count(t, calls, "collect") != 0 {
				t.Fatal("cancellation granted collect")
			}
		})
	}
}

func TestX4NativeStatusStrictAndReadOnly(t *testing.T) {
	t.Parallel()
	s, r := p3Client(t, "exit 1\n")
	n := &nativeSSH{ssh: s}
	good := x4JSON(t, x4Status(r))
	bad := map[string][]byte{
		"duplicate":     bytes.Replace(good, []byte(`"state":"finished"`), []byte(`"state":"finished","state":"finished"`), 1),
		"folded":        bytes.Replace(good, []byte(`"state"`), []byte(`"STATE"`), 1),
		"alias":         bytes.Replace(good, []byte(`"state"`), []byte(`"ſtate"`), 1),
		"trailing":      append(append([]byte{}, good...), []byte(`{}`)...),
		"oversized":     bytes.Repeat([]byte(" "), 4097),
		"cross-run":     bytes.Replace(good, []byte(runIdentity(r)), []byte("foreign"), 1),
		"foreign-hash":  bytes.Replace(good, []byte(nativeRequest(r).Hash()), []byte(strings.Repeat("f", 64)), 1),
		"unknown":       bytes.Replace(good, []byte(`"state"`), []byte(`"diagnostic":"synthetic-private-value","state"`), 1),
		"live":          bytes.Replace(good, []byte(`"live_processes":0`), []byte(`"live_processes":1`), 1),
		"not-quiescent": bytes.Replace(good, []byte(`"quiescent":true`), []byte(`"quiescent":false`), 1),
	}
	for name, b := range bad {
		t.Run(name, func(t *testing.T) {
			calls := filepath.Join(t.TempDir(), "calls")
			x4Write(t, s.config.SSHBinary, "#!/bin/sh\nfor command do :; done\nprintf '%s\\n' \"$command\" >> "+remoteQuote(calls)+"\nprintf '%s' "+remoteQuote(string(b))+"\n")
			for _, read := range []func(context.Context) (RunRecord, error){func(ctx context.Context) (RunRecord, error) { return n.GetRun(ctx, runIdentity(r)) }, func(ctx context.Context) (RunRecord, error) { return n.FindRun(ctx, r) }} {
				rec, err := read(x4Timeout(t, 100*time.Millisecond))
				if !errors.Is(err, ErrOutcomeUncertain) || rec.Status != RunStatusUnknown {
					t.Fatal("bad status accepted", rec, err)
				}
			}
			for _, a := range []string{"start", "cancel", "collect", "bundle"} {
				if x4Count(t, calls, a) != 0 {
					t.Fatal("read failure mutated")
				}
			}
		})
	}
	for _, state := range []string{"starting", "running", "finished", "failed", "cancelled", "outcome_uncertain"} {
		p := x4Status(r)
		p.State = state
		want := RunStatusUnknown
		switch state {
		case "running":
			want = RunStatusRunning
		case "finished":
			want = RunStatusDone
		case "failed":
			want = RunStatusFailed
		case "cancelled":
			want = RunStatusCanceled
			p.CancelRequested = true
			p.CancelReceipt = nativeRequest(r).CancellationReceipt()
		case "outcome_uncertain":
			p.OutcomeUncertain = true
		}
		rec, err := decodeNativeRun(x4JSON(t, p), r)
		if rec.Status != want || (want != RunStatusUnknown && err != nil) {
			t.Fatal(state, rec, err)
		}
	}
}

func TestX4NativePreflightAndPollBound(t *testing.T) {
	t.Parallel()
	s, r := p3Client(t, "exit 1\n")
	n := &nativeSSH{ssh: s}
	calls := filepath.Join(t.TempDir(), "calls")
	x4Write(t, s.config.SSHBinary, "#!/bin/sh\nprintf called >> "+remoteQuote(calls)+"\nexit 1\n")
	for _, change := range []func(*StartRunRequest){
		func(r *StartRunRequest) { r.WorkerID = 101 }, func(r *StartRunRequest) { r.Host = s.config.VM101Host },
		func(r *StartRunRequest) {
			r.Repo = "/" + strings.Repeat("<", 900)
			r.ObjectiveFile = strings.Repeat("<", 900)
		},
		func(r *StartRunRequest) { r.Host = "-oProxyCommand=bad" }, func(r *StartRunRequest) { r.Budget.RuntimeSeconds++ },
		func(r *StartRunRequest) { r.IdempotencyKey = "c1:attempt:01:start" },
	} {
		changed := r
		change(&changed)
		if _, err := n.StartRun(context.Background(), changed); err == nil {
			t.Fatal("preflight accepted")
		}
		if _, err := os.Stat(s.recordPath(runIdentity(changed))); !os.IsNotExist(err) {
			t.Fatal("invalid request pinned")
		}
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatal("preflight contacted SSH")
	}
	p := x4Status(r)
	p.State = "starting"
	p.Quiescent = false
	p.ExitCode = nil
	p.ResultCommit = ""
	starting := remoteQuote(string(x4JSON(t, p)))
	p.State = "running"
	running := remoteQuote(string(x4JSON(t, p)))
	// Repetition is counted by the peer, not timed against the wall clock: it
	// answers "starting" to its first two status calls and "running" to its third.
	// GetRun runs in a synctest bubble. The three fake-SSH processes take real
	// time, during which the bubble's clock stands still: it advances only while
	// every goroutine in the bubble is durably blocked, which the two pauses are
	// and waiting for a process or reading its pipes is not. So sleeps and timers
	// on the Go clock during these three polls add up to exactly two intervals on
	// any machine. Not shown: a real wait (process, I/O, lock), a wait first taken
	// after the third poll, or that the waiting is done by nativePause.
	// synctest's documentation advises against external processes in a bubble.
	// This relies on process wait and pipe I/O not being durably blocking; do not
	// "fix" that. The cost: no deadline in here is real, so a hung peer is ended
	// only by go test's -timeout, which ends the whole test binary and loses the
	// package's other results. This peer therefore uses shell builtins only.
	repeats := filepath.Join(t.TempDir(), "calls")
	x4Write(t, s.config.SSHBinary, "#!/bin/sh\nfor command do :; done\nprintf '%s\\n' \"$command\" >> "+remoteQuote(repeats)+
		"\nseen=0\nwhile read -r line; do seen=$((seen+1)); done < "+remoteQuote(repeats)+
		"\nif test \"$seen\" -lt 3; then printf '%s' "+starting+"; else printf '%s' "+running+"; fi\n")
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		rec, err := n.GetRun(t.Context(), runIdentity(r))
		if elapsed := time.Since(started); err != nil || rec.Status != RunStatusRunning || elapsed != 2*nativePollInterval {
			t.Fatal("poll did not repeat at its interval", rec, err, elapsed)
		}
	})
	if count := x4Count(t, repeats, "status"); count != 3 {
		t.Fatal("poll did not stop at the first settled reply", count)
	}
	// The bound below once also required a second status call inside its 100 ms
	// deadline, which held only on a fast machine. This bounds the constant only;
	// the bubble above and TestX4NativePauseWaitsOneInterval check the Go-clock
	// waits that are actually taken.
	if nativePollInterval <= 0 || nativePollInterval > 75*time.Millisecond {
		t.Fatal("poll interval not positive or too long for a short caller deadline", nativePollInterval)
	}
	x4Write(t, s.config.SSHBinary, "#!/bin/sh\nfor command do :; done\nprintf '%s\\n' \"$command\" >> "+remoteQuote(calls)+"\nprintf '%s' "+starting+"\n")
	started := time.Now()
	rec, err := n.GetRun(x4Timeout(t, 100*time.Millisecond), runIdentity(r))
	if !errors.Is(err, ErrOutcomeUncertain) || rec.Status != RunStatusUnknown || time.Since(started) > 1500*time.Millisecond {
		t.Fatal("poll exceeded total bound", rec, err)
	}
	if count := x4Count(t, calls, "status"); count > 12 {
		t.Fatal("poll not bounded", count)
	}
	// A blocked individual SSH process cannot consume a fresh timeout per poll.
	x4Write(t, s.config.SSHBinary, "#!/bin/sh\nexec sleep 10\n")
	started = time.Now()
	_, err = n.GetRun(x4Timeout(t, 50*time.Millisecond), runIdentity(r))
	if !errors.Is(err, ErrOutcomeUncertain) || time.Since(started) > 1500*time.Millisecond {
		t.Fatal("transport exceeded bound", err)
	}
	for _, code := range []int{3, 75, 78} {
		x4Write(t, s.config.SSHBinary, "#!/bin/sh\nprintf 'synthetic-private-value' >&2\nexit "+strconv.Itoa(code)+"\n")
		_, err = n.GetRun(context.Background(), runIdentity(r))
		if !errors.Is(err, ErrOutcomeUncertain) || ExitCodeFor(err) != 78 || strings.Contains(err.Error(), "synthetic-private-value") {
			t.Fatal(code, err)
		}
	}
}

// nativePause is what paces pollRun. On synctest's fake clock its length is
// exact on any machine; a caller that has already given up is not held, and one
// that gives up midway is released at that moment.
func TestX4NativePauseWaitsOneInterval(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		if err := nativePause(t.Context()); err != nil || time.Since(started) != nativePollInterval {
			t.Fatal("pause differs from the poll interval", err, time.Since(started))
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		started = time.Now()
		if err := nativePause(ctx); !errors.Is(err, ErrOutcomeUncertain) || time.Since(started) != 0 {
			t.Fatal("cancelled pause waited", err, time.Since(started))
		}
		ctx, cancel = context.WithTimeout(t.Context(), nativePollInterval/2)
		defer cancel()
		started = time.Now()
		if err := nativePause(ctx); !errors.Is(err, ErrOutcomeUncertain) || time.Since(started) != nativePollInterval/2 {
			t.Fatal("pause outlasted its caller", err, time.Since(started))
		}
	})
}

func TestX4ProductionFenceHasNoNativeEntry(t *testing.T) {
	t.Parallel()
	s, r := p3Client(t, "exit 99\n")
	ctx := context.Background()
	id := runIdentity(r)
	if _, err := s.StartRun(ctx, r); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(err)
	}
	if err := s.CancelRun(ctx, id, "c1:attempt:1:cancel"); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(err)
	}
	if _, err := s.CollectRun(ctx, id, "c1:attempt:1:collect"); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(err)
	}
	if _, err := s.CustodyReceipt(ctx, r, RunRecord{}); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(err)
	}
	if ok, err := s.Settled(ctx, r, RunRecord{}); ok || !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(err)
	}
	if _, err := s.ObserveCancellation(ctx, r); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal("unconfigured cancellation opened", err)
	}
	if _, ok := any(s).(BundleSource); ok {
		t.Fatal("production bundle fence opened")
	}
	if err := (&FakeCustodyTransport{SSHExecutor: s}).ValidateStart(r); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(err)
	}
	testX5NativeConstructionBoundaries(t)
	typ := reflect.TypeOf(s).Elem()
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.PkgPath == "" {
			t.Errorf("exported production field %s", field.Name)
		}
	}
}

func TestX4PinnedCommandExact(t *testing.T) {
	r := x4Request()
	s := &ForcedSSH{config: Config{SSHBinary: "/usr/bin/ssh"}, trust: sshTrust{knownHosts: "/private/copy/known_hosts", identity: "/private/copy/identity", login: "runner"}}
	t.Setenv("OPENAI_API_KEY", "synthetic-private-value")
	t.Setenv("SSH_AUTH_SOCK", "/synthetic/socket")
	cmd := pinnedSSHCommand(context.Background(), s.config.SSHBinary, s.trust, r.Host, "status")
	want := []string{s.config.SSHBinary, "-F", os.DevNull, "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "PermitLocalCommand=no", "-o", "ProxyCommand=none", "-o", "ProxyJump=none", "-o", "UserKnownHostsFile=" + s.trust.knownHosts, "-o", "GlobalKnownHostsFile=" + os.DevNull, "-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none", "-i", s.trust.identity, "-l", s.trust.login, "-o", "CertificateFile=none", "-o", "KnownHostsCommand=none", "-o", "VerifyHostKeyDNS=no", "-o", "UpdateHostKeys=no", "-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "ControlPersist=no", "--", r.Host, "status"}
	if !reflect.DeepEqual(cmd.Args, want) || !reflect.DeepEqual(cmd.Env, []string{"PATH=/usr/bin:/bin", "LANG=C"}) {
		t.Fatal("SSH policy or environment differs")
	}
}

func x4Request() StartRunRequest {
	return StartRunRequest{Budget: testBudget(), WorkerID: 3000, ObjectiveSHA256: strings.Repeat("a", 64), Host: "worker.example.invalid", Harness: HarnessCodex, Repo: "/work/example", BaseRef: strings.Repeat("a", 40), ObjectiveFile: "objective.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"}
}

func TestX4NativeDecodeWithoutTransport(t *testing.T) {
	t.Parallel()
	r := x4Request()
	good := x4JSON(t, x4Status(r))
	for _, tc := range []struct {
		state string
		code  int
		want  RunStatus
	}{
		{"starting", 0, RunStatusUnknown}, {"running", 0, RunStatusRunning}, {"finished", 0, RunStatusDone}, {"finished", 1, RunStatusFailed}, {"failed", 1, RunStatusFailed}, {"cancelled", 0, RunStatusCanceled}, {"outcome_uncertain", 0, RunStatusUnknown},
	} {
		p := x4Status(r)
		p.State = tc.state
		p.ExitCode = &tc.code
		if p.State == "cancelled" {
			p.CancelRequested = true
			p.CancelReceipt = nativeRequest(r).CancellationReceipt()
		}
		if p.State == "outcome_uncertain" {
			p.OutcomeUncertain = true
		}
		got, err := decodeNativeRun(x4JSON(t, p), r)
		if err != nil || got.Status != tc.want {
			t.Fatal(tc, got, err)
		}
	}
	for name, b := range map[string][]byte{
		"duplicate":          bytes.Replace(good, []byte(`"state":"finished"`), []byte(`"state":"finished","state":"finished"`), 1),
		"folded":             bytes.Replace(good, []byte(`"state"`), []byte(`"STATE"`), 1),
		"alias":              bytes.Replace(good, []byte(`"state"`), []byte(`"ſtate"`), 1),
		"trailing":           append(append([]byte{}, good...), []byte(`{}`)...),
		"oversized":          bytes.Repeat([]byte(" "), 4097),
		"cross-run":          bytes.Replace(good, []byte(runIdentity(r)), []byte("foreign"), 1),
		"foreign-hash":       bytes.Replace(good, []byte(nativeRequest(r).Hash()), []byte(strings.Repeat("f", 64)), 1),
		"unknown":            bytes.Replace(good, []byte(`"state"`), []byte(`"diagnostic":"synthetic-private-value","state"`), 1),
		"live":               bytes.Replace(good, []byte(`"live_processes":0`), []byte(`"live_processes":1`), 1),
		"not-quiescent":      bytes.Replace(good, []byte(`"quiescent":true`), []byte(`"quiescent":false`), 1),
		"uncertain-terminal": bytes.Replace(good, []byte(`"outcome_uncertain":false`), []byte(`"outcome_uncertain":true`), 1),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := decodeNativeRun(b, r)
			if !errors.Is(err, ErrOutcomeUncertain) || got.Status != RunStatusUnknown {
				t.Fatal("invalid status accepted", got, err)
			}
		})
	}
	// Every W1 binding, including both budgets, affects the hash and identity.
	for _, change := range []func(*StartRunRequest){
		func(r *StartRunRequest) { r.CardID = "other"; r.IdempotencyKey = "other:attempt:1:start" }, func(r *StartRunRequest) { r.IdempotencyKey = "c1:attempt:2:start" },
		func(r *StartRunRequest) { r.Host = "other.example.invalid" }, func(r *StartRunRequest) { r.WorkerID++ }, func(r *StartRunRequest) { r.Repo += "-other" }, func(r *StartRunRequest) { r.BaseRef = strings.Repeat("b", 40) },
		func(r *StartRunRequest) { r.ObjectiveFile = "other.md" }, func(r *StartRunRequest) { r.ObjectiveSHA256 = strings.Repeat("b", 64) }, func(r *StartRunRequest) { r.Harness = HarnessOpencode },
		func(r *StartRunRequest) { r.Budget.RuntimeSeconds++ }, func(r *StartRunRequest) { r.Budget.FileSizeBytes++ },
	} {
		other := r
		change(&other)
		if _, err := decodeNativeRun(good, other); !errors.Is(err, ErrOutcomeUncertain) {
			t.Fatal("foreign request accepted")
		}
	}
	n := &nativeSSH{ssh: &ForcedSSH{config: Config{RunBudget: r.Budget, VM101Host: "vm101.example.invalid", SSHHosts: []string{r.Host}, AllowedHarnesses: []string{"codex"}}}}
	if err := n.ValidateStart(r); err != nil {
		t.Fatal(err)
	}
	oversized := r
	oversized.Repo = "/" + strings.Repeat("<", 900)
	oversized.ObjectiveFile = strings.Repeat("<", 900)
	if len(x4JSON(t, nativeRequest(oversized))) <= 4096 || n.ValidateStart(oversized) == nil {
		t.Fatal("oversized escaped request accepted")
	}
	for _, change := range []func(*StartRunRequest){func(r *StartRunRequest) { r.WorkerID = 101 }, func(r *StartRunRequest) { r.Host = "vm101.example.invalid" }} {
		other := r
		change(&other)
		if err := n.ValidateStart(other); !errors.Is(err, ErrUnsupportedRunContract) {
			t.Fatal("VM101 accepted", err)
		}
	}
}

func x4Collection(t *testing.T, r StartRunRequest, data []byte) ([]byte, RunRecord) {
	t.Helper()
	p := x4Status(r)
	rec, err := decodeNativeRun(x4JSON(t, p), r)
	if err != nil {
		t.Fatal(err)
	}
	ev := P3EventObservation{ProtocolVersion: 1, RequestHash: p.RequestHash, Attempt: p.Attempt, RunID: p.RunID, Sequence: 1, Time: p.Created, Kind: "exit", State: p.State, ExitCode: p.ExitCode, Quiescent: true}
	sum := sha256.Sum256(data)
	return x4JSON(t, map[string]any{"run": p, "events": []P3EventObservation{ev}, "bundle": map[string]any{"path": rec.RunID + "/result.bundle", "size": len(data), "sha256": hex.EncodeToString(sum[:])}}), rec
}
func TestX4CollectionStrictNestedSchema(t *testing.T) {
	t.Parallel()
	r := x4Request()
	good, rec := x4Collection(t, r, []byte("synthetic bundle"))
	if _, err := decodeNativeCollection(good, r, rec); err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{
		"duplicate-root":     bytes.Replace(good, []byte(`"events":`), []byte(`"events":[],"events":`), 1),
		"duplicate-nested":   bytes.Replace(good, []byte(`"size":16`), []byte(`"size":16,"size":16`), 1),
		"folded-nested":      bytes.Replace(good, []byte(`"path"`), []byte(`"PATH"`), 1),
		"folded-event":       bytes.Replace(good, []byte(`"state"`), []byte(`"ſtate"`), 1),
		"secret-nested":      bytes.Replace(good, []byte(`"path"`), []byte(`"text":"synthetic-private-value","path"`), 1),
		"secret-event":       bytes.Replace(good, []byte(`"kind"`), []byte(`"text":"synthetic-private-value","kind"`), 1),
		"cross-event":        bytes.Replace(good, []byte(`"run_id":"`+rec.RunID+`"`), []byte(`"run_id":"foreign"`), 1),
		"foreign-event-hash": bytes.Replace(good, []byte(nativeRequest(r).Hash()), []byte(strings.Repeat("f", 64)), 1),
		"trailing":           append(append([]byte{}, good...), []byte(`{}`)...),
		"oversized":          bytes.Repeat([]byte(" "), p3MaxReply+1),
		"null-events":        bytes.Replace(good, []byte(`"events":`), []byte(`"events":null,"extra":`), 1),
		"foreign-path":       bytes.Replace(good, []byte(rec.RunID+"/result.bundle"), []byte("foreign/result.bundle"), 1),
		"over-total-cap":     bytes.Replace(good, []byte(`"size":16`), []byte(`"size":67108865`), 1),
		"zero-size":          bytes.Replace(good, []byte(`"size":16`), []byte(`"size":0`), 1),
	} {
		t.Run(name, func(t *testing.T) {
			if bytes.Equal(b, good) {
				t.Fatal("ineffective mutation")
			}
			if _, err := decodeNativeCollection(b, r, rec); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal("invalid collection accepted", err)
			}
		})
	}
}

func TestX4BundleExactLengthAndDigest(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"exact", "short", "long", "wrong-digest", "exit", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			s, r := p3Client(t, "exit 1\n")
			n := &nativeSSH{ssh: s}
			data := bytes.Repeat([]byte("a"), nativeChunkSize+7)
			body, rec := x4Collection(t, r, data)
			receipt, err := decodeNativeCollection(body, r, rec)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = nativeIntent(s.recordPath(rec.RunID)+".collection", body); err != nil {
				t.Fatal(err)
			}
			fixture := filepath.Join(t.TempDir(), "bundle")
			if err = os.WriteFile(fixture, data, 0600); err != nil {
				t.Fatal(err)
			}
			// Fixed synthetic binary output fixtures, independent of the command builder.
			script := "#!/bin/sh\nfor command do :; done\ncase \"$command\" in *\"'--offset' '0'\"*) count=32768; offset=0;; *) count=7; offset=32768;; esac\n"
			switch mode {
			case "short":
				script += "count=$((count-1))\n"
			case "long":
				script += "printf x\n"
			case "wrong-digest":
				script += "printf x\ncount=$((count-1))\n"
			case "exit":
				script += "exit 78\n"
			case "timeout":
				script += "exec sleep 10\n"
			}
			script += "dd if=" + remoteQuote(fixture) + " bs=1 skip=\"$offset\" count=\"$count\" 2>/dev/null\n"
			x4Write(t, s.config.SSHBinary, script)
			src, err := n.Open(x4Timeout(t, 500*time.Millisecond), receipt)
			if mode != "exact" {
				if src != nil || !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatal("bad bundle escaped", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(src)
			_ = src.Close()
			if err != nil || !bytes.Equal(got, data) {
				t.Fatal("good bundle changed", err)
			}
		})
	}
}

func TestX4LostCollectReplyIsNotResubmitted(t *testing.T) {
	t.Parallel()
	f, n, calls := x4Fixture(t, "finish", "collect")
	ctx := x4Timeout(t, 15*time.Second)
	rec, err := n.StartRun(ctx, f.req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = n.Describe(ctx, f.req, rec); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	s, err := newFixtureSSHExecutor(t, f.client.config)
	if err != nil {
		t.Fatal(err)
	}
	n = &nativeSSH{ssh: s}
	if _, err = n.Describe(ctx, f.req, rec); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	if x4Count(t, calls, "collect") != 1 {
		t.Fatal("lost collect replayed")
	}
}

func TestX4IntentBeforeSubmissionAndNoReplay(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "intent")
	first, err := nativeIntent(path, []byte("synthetic-digest"))
	if err != nil || !first {
		t.Fatal(first, err)
	}
	first, err = nativeIntent(path, []byte("other"))
	if err != nil || first {
		t.Fatal("intent replayed", err)
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "synthetic-digest" {
		t.Fatal("intent overwritten", err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("unsafe intent", err)
	}
}

func TestX5NativeConstructionBoundaries(t *testing.T) { testX5NativeConstructionBoundaries(t) }
func testX5NativeConstructionBoundaries(t *testing.T) {
	// Only the guarded ForcedSSH implementation constructs the private native
	// transport. No unrelated production entry can acquire it.
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") || path == "ssh.go" || path == "production_custody.go" {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch x := node.(type) {
			case *ast.CompositeLit:
				if id, ok := x.Type.(*ast.Ident); ok && id.Name == "nativeSSH" {
					t.Error("production constructs nativeSSH")
				}
			case *ast.CallExpr:
				if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "new" && len(x.Args) == 1 {
					if typ, ok := x.Args[0].(*ast.Ident); ok && typ.Name == "nativeSSH" {
						t.Error("production allocates nativeSSH")
					}
				}
			}
			return true
		})
	}
}
