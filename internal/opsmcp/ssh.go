package opsmcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/resultcustody"
	"github.com/WilliamLi0623/codex-homelab/internal/runcontract"
)

// ForcedSSH binds native operations to pinned deployment trust and independent
// custody. Start additionally requires the server's validated creation evidence.
type ForcedSSH struct {
	config   Config
	trust    sshTrust
	mu       sync.RWMutex
	snapshot *sshSnapshot
	storage  resultcustody.Storage
}

func NewSSHExecutor(c Config) (*ForcedSSH, error) {
	if !filepath.IsAbs(c.SSHBinary) || c.StatePath == "" || len(c.SSHHosts) == 0 {
		return nil, ErrInvalidArguments
	}
	if c.sshTrust.knownHosts == "" || c.sshTrust.identity == "" || !sshLogin.MatchString(c.sshTrust.login) {
		return nil, &ConfigError{"ssh_trust"}
	}
	if err := c.trust.validate(); err != nil {
		return nil, err
	}
	snapshot, err := newSSHSnapshot(c.sshTrust)
	if err != nil {
		return nil, err
	}
	s := &ForcedSSH{config: c, trust: snapshot.trust, snapshot: snapshot}
	if s.productionPins() == nil {
		s.storage, err = resultcustody.NewDurableFilesystem(c.CustodyRoot)
		if err != nil {
			snapshot.close()
			return nil, &ConfigError{"custody_root"}
		}
	}
	return s, nil
}

// Close removes the service-private SSH copies after all commands finish.
// A closed executor cannot be reused. No source trust files are removed.
func (s *ForcedSSH) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.snapshot.close()
	s.snapshot = nil
	return err
}

// RunIdentity binds the complete request to a stable platform run identifier.
func RunIdentity(r StartRunRequest) string {
	b, _ := json.Marshal(r)
	sum := sha256.Sum256(b)
	return "r-" + hex.EncodeToString(sum[:24])
}
func (s *ForcedSSH) recordPath(id string) string { return s.config.StatePath + ".run-" + id }
func (s *ForcedSSH) requestFor(id string) (StartRunRequest, error) {
	if !identifier.MatchString(id) {
		return StartRunRequest{}, ErrInvalidArguments
	}
	f, err := openJournal(s.recordPath(id))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return StartRunRequest{}, ErrNotFound
		}
		return StartRunRequest{}, ErrOutcomeUncertain
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 65537))
	var r StartRunRequest
	if err != nil || len(b) > 65536 || json.Unmarshal(b, &r) != nil || runIdentity(r) != id || !contains(s.config.SSHHosts, r.Host) {
		return r, ErrOutcomeUncertain
	}
	canonical, _ := json.Marshal(r)
	if !bytes.Equal(bytes.TrimSpace(b), canonical) || r.Repo == "" || r.BaseRef == "" || r.ObjectiveFile == "" || checkIdempotencyKey(r.CardID, r.IdempotencyKey, "start") != nil {
		return StartRunRequest{}, ErrOutcomeUncertain
	}
	if nativeRequest(r).Validate() != nil {
		return StartRunRequest{}, ErrOutcomeUncertain
	}
	return r, nil
}
func (s *ForcedSSH) pin(r StartRunRequest) error {
	if nativeRequest(r).Validate() != nil {
		return ErrInvalidArguments
	}
	b, err := json.Marshal(r)
	if err != nil || len(b) > 65536 {
		return ErrInvalidArguments
	}
	f, err := os.OpenFile(s.recordPath(runIdentity(r)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		old, e := s.requestFor(runIdentity(r))
		if e != nil || old != r {
			return ErrIdempotencyConflict
		}
		return nil
	}
	if err != nil {
		return ErrOutcomeUncertain
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	e := f.Close()
	if err != nil || e != nil {
		return ErrOutcomeUncertain
	}
	d, err := os.Open(filepath.Dir(s.config.StatePath))
	if err != nil {
		return ErrOutcomeUncertain
	}
	defer d.Close()
	if d.Sync() != nil {
		return ErrOutcomeUncertain
	}
	return nil
}

// boundedCapture stops a peer from materializing an unbounded reply in memory.
type boundedCapture struct {
	buffer bytes.Buffer
	max    int
}

func (b *boundedCapture) Write(p []byte) (int, error) {
	if len(p) > b.max-b.buffer.Len() {
		return 0, ErrOutcomeUncertain
	}
	return b.buffer.Write(p)
}

func remoteQuote(v string) string { return "'" + strings.ReplaceAll(v, "'", "'\\''") + "'" }
func (s *ForcedSSH) command(ctx context.Context, r StartRunRequest, action string) ([]byte, error) {
	switch action {
	case "status", "tail", "reconcile":
	case "start", "cancel", "collect", "bundle":
		return nil, ErrUnsupportedRunContract
	default:
		return nil, ErrInvalidArguments
	}
	limit := 4096
	if action == "tail" {
		limit = p3MaxReply
	}
	return s.invokePinned(ctx, r, []string{action, "--protocol-version", "1", "--run-id", runIdentity(r)}, limit)
}

// Both paths share the same pinned transport. words is constructed only by the
// closed verb builders below, never supplied by a tool argument or remote reply.
func (s *ForcedSSH) invokePinned(ctx context.Context, r StartRunRequest, words []string, limit int) ([]byte, error) {
	if !contains(s.config.SSHHosts, r.Host) || !validSSHHost(r.Host) {
		return nil, ErrInvalidArguments
	}
	if s.trust.knownHosts == "" || s.trust.identity == "" || !sshLogin.MatchString(s.trust.login) {
		return nil, &ConfigError{"ssh_trust"}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.snapshot == nil {
		return nil, &ConfigError{"ssh_snapshot"}
	}
	quoted := make([]string, len(words))
	for i, word := range words {
		quoted[i] = remoteQuote(word)
	}
	cmd := pinnedSSHCommand(ctx, s.config.SSHBinary, s.trust, r.Host, strings.Join(quoted, " "))
	out := &boundedCapture{max: limit}
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	// Check original identities/digests and the copies immediately before use.
	// OpenSSH reads only the copies in a directory inaccessible to other users;
	// a replacement of a source after this check cannot redirect its reads.
	if err := s.config.trust.validate(); err != nil {
		return nil, err
	}
	if err := s.snapshot.pins.validate(); err != nil {
		return nil, err
	}
	if err := cmd.Run(); err != nil {
		return nil, ErrOutcomeUncertain
	}
	return out.buffer.Bytes(), nil
}

// This builder is shared with offline OpenSSH effective-configuration probes.
func pinnedSSHCommand(ctx context.Context, binary string, trust sshTrust, host, remoteCommand string) *exec.Cmd {
	// Ignore ambient SSH configuration (including Match exec), multiplexed
	// sessions, proxies and all forwarding. Host-key verification stays mandatory.
	cmd := exec.CommandContext(ctx, binary,
		"-F", os.DevNull, "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
		"-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no",
		"-o", "PermitLocalCommand=no", "-o", "ProxyCommand=none", "-o", "ProxyJump=none",
		"-o", "UserKnownHostsFile="+trust.knownHosts, "-o", "GlobalKnownHostsFile="+os.DevNull,
		"-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none", "-i", trust.identity, "-l", trust.login,
		"-o", "CertificateFile=none", "-o", "KnownHostsCommand=none", "-o", "VerifyHostKeyDNS=no", "-o", "UpdateHostKeys=no",
		"-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "ControlPersist=no",
		"--", host, remoteCommand)
	// No inherited provider credentials are sent to an arbitrary subprocess.
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	// A descendant retaining stdout must not outlive the request indefinitely.
	cmd.WaitDelay = time.Second
	return cmd
}

func decodePlatformRun(b []byte, r StartRunRequest) (RunRecord, error) {
	return decodeNativeRun(b, r)
}

func (s *ForcedSSH) ValidateStart(r StartRunRequest) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.snapshot == nil || s.snapshot.pins.validate() != nil {
		return ErrUnsupportedRunContract
	}
	if s.storage == nil || s.productionPins() != nil {
		return ErrUnsupportedRunContract
	}
	if err := (&nativeSSH{ssh: s}).ValidateStart(r); err != nil {
		return err
	}
	binding, ok := s.config.WorkerHosts[r.WorkerID]
	if !ok || !validWorkerHost(binding) || binding.Host != r.Host {
		return ErrUnsupportedRunContract
	}
	return nil
}

type validatedStartContext struct{}

func (s *ForcedSSH) StartRun(ctx context.Context, r StartRunRequest) (RunRecord, error) {
	if err := s.ValidateStart(r); err != nil {
		return RunRecord{}, err
	}
	if pinned, ok := ctx.Value(validatedStartContext{}).(StartRunRequest); !ok || pinned != r {
		return RunRecord{}, ErrUnsupportedRunContract
	}
	return (&nativeSSH{ssh: s}).StartRun(ctx, r)
}
func (s *ForcedSSH) GetRun(ctx context.Context, id string) (RunRecord, error) {
	r, err := s.requestFor(id)
	if err != nil {
		return RunRecord{}, err
	}
	if err = s.ValidateStart(r); err != nil {
		return RunRecord{}, err
	}
	// Independent custody remains authoritative after worker loss. Read verifies
	// the original bytes and ancestry every time, without contacting that worker.
	if receipt, err := s.storage.Read(ctx, stepKey(r.CardID, int(nativeRequest(r).Attempt), "collect")); err == nil {
		rec := RunRecord{RunID: id, CardID: r.CardID, Host: r.Host, Harness: r.Harness, Status: RunStatus(receipt.Status), ResultCommit: receipt.Result}
		if validCustody(receipt, r, rec) {
			return rec, nil
		}
		return RunRecord{}, ErrOutcomeUncertain
	}
	return (&nativeSSH{ssh: s}).GetRun(ctx, id)
}
func (s *ForcedSSH) FindRun(ctx context.Context, r StartRunRequest) (RunRecord, error) {
	if err := s.ValidateStart(r); err != nil {
		return RunRecord{}, err
	}
	pinned, err := s.requestFor(runIdentity(r))
	if err != nil || pinned != r {
		return RunRecord{}, ErrOutcomeUncertain
	}
	return s.GetRun(ctx, runIdentity(r))
}
func (s *ForcedSSH) TailRun(ctx context.Context, id string, n int) ([]string, error) {
	if n < 1 {
		return nil, ErrInvalidArguments
	}
	events, err := s.ObserveEvents(ctx, id)
	if err != nil {
		return nil, err
	}
	if n > 200 {
		n = 200
	}
	dropped := false
	if len(events) > n {
		events = events[len(events)-n:]
		dropped = true
	}
	out := make([]string, len(events))
	total := 0
	for i, e := range events {
		p := projectP3Event(e)
		b, err := json.Marshal(p)
		if err != nil {
			return nil, ErrOutcomeUncertain
		}
		out[i] = string(b)
		total += len(b)
	}
	// Leave room for the window marker while preserving native truncation/counters.
	for total > 65000 && len(out) > 0 {
		total -= len(out[0])
		out = out[1:]
		dropped = true
	}
	if dropped && len(out) > 0 {
		var p StatusEvent
		if json.Unmarshal([]byte(out[0]), &p) != nil {
			return nil, ErrOutcomeUncertain
		}
		p.WindowTruncated = true
		b, _ := json.Marshal(p)
		out[0] = string(b)
	}
	return out, nil
}
func (s *ForcedSSH) CancelRun(ctx context.Context, id, key string) error {
	r, err := s.requestFor(id)
	if err != nil {
		return err
	}
	if err = s.ValidateStart(r); err != nil {
		return err
	}
	return (&nativeSSH{ssh: s}).CancelRun(ctx, id, key)
}
func (s *ForcedSSH) ObserveCancellation(ctx context.Context, r StartRunRequest) (CancellationObservation, error) {
	if err := s.ValidateStart(r); err != nil {
		return CancellationObservation{}, err
	}
	return (&nativeSSH{ssh: s}).ObserveCancellation(ctx, r)
}

// CollectRun only reads independently retained bytes; native collect is private
// to the journaled retain_run path.
func (s *ForcedSSH) CollectRun(ctx context.Context, id, key string) (CollectResult, error) {
	r, err := s.requestFor(id)
	if err != nil {
		return CollectResult{}, err
	}
	if err = s.ValidateStart(r); err != nil {
		return CollectResult{}, err
	}
	if key != stepKey(r.CardID, int(nativeRequest(r).Attempt), "collect") {
		return CollectResult{}, ErrInvalidArguments
	}
	receipt, err := s.storage.Read(ctx, key)
	rec := RunRecord{RunID: id, CardID: r.CardID, Host: r.Host, Harness: r.Harness, Status: RunStatus(receipt.Status), ResultCommit: receipt.Result}
	if err != nil || !validCustody(receipt, r, rec) {
		return CollectResult{}, ErrAttemptUnsettled
	}
	return CollectResult{RunID: id, Status: rec.Status}, nil
}

var _ SSHExecutor = (*ForcedSSH)(nil)

func runIdentity(r StartRunRequest) string { return RunIdentity(r) }

// The attempt is parsed from W5's canonical key, never inferred from sequence.
func nativeRequest(r StartRunRequest) runcontract.Request {
	attempt, _ := parseStepKey(r.CardID, r.IdempotencyKey, "start")
	return runcontract.Request{Budget: r.Budget, ProtocolVersion: runcontract.Version, RunID: runIdentity(r), CardID: r.CardID, Attempt: int64(attempt), Host: r.Host, WorkerID: r.WorkerID, Worktree: r.Repo, Base: r.BaseRef, ObjectiveFile: r.ObjectiveFile, ObjectiveSHA256: r.ObjectiveSHA256, Harness: string(r.Harness)}
}

// nativeSSH is the private W1/W3 wire implementation. ForcedSSH guards its use
// with X1/X2 and durable custody; native bytes alone never settle a run.
type nativeSSH struct{ ssh *ForcedSSH }

const nativePollWait = 10 * time.Second
const nativePollInterval = 25 * time.Millisecond
const nativeChunkSize = 32 << 10

func (n *nativeSSH) ValidateStart(r StartRunRequest) error {
	if r.WorkerID == 101 || r.Host == n.ssh.config.VM101Host {
		return ErrUnsupportedRunContract
	}
	if !contains(n.ssh.config.SSHHosts, r.Host) || !validSSHHost(r.Host) ||
		!validHarness(r.Harness, n.ssh.config.AllowedHarnesses) || r.Budget != n.ssh.config.RunBudget ||
		checkIdempotencyKey(r.CardID, r.IdempotencyKey, "start") != nil || nativeRequest(r).Validate() != nil {
		return ErrInvalidArguments
	}
	return nil
}
func (n *nativeSSH) request(id string) (StartRunRequest, error) {
	r, err := n.ssh.requestFor(id)
	if err != nil {
		return StartRunRequest{}, err
	}
	if err = n.ValidateStart(r); err != nil {
		return StartRunRequest{}, err
	}
	return r, nil
}

// An exclusive durable marker is submission intent, not a success receipt. Any
// existing marker (including a partial write) prohibits a second submission.
// Preserve these sidecars with the pinned requests across restart/recovery.
func nativeIntent(path string, data []byte) (bool, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, ErrOutcomeUncertain
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return false, ErrOutcomeUncertain
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return false, ErrOutcomeUncertain
	}
	defer dir.Close()
	if dir.Sync() != nil {
		return false, ErrOutcomeUncertain
	}
	return true, nil
}
func (n *nativeSSH) intent(r StartRunRequest, action string) (bool, error) {
	return nativeIntent(n.ssh.recordPath(runIdentity(r))+"."+action, []byte(nativeRequest(r).Hash()))
}

func (n *nativeSSH) StartRun(ctx context.Context, r StartRunRequest) (RunRecord, error) {
	if err := n.ValidateStart(r); err != nil {
		return RunRecord{}, err
	}
	if ctx.Err() != nil {
		return RunRecord{}, ErrOutcomeUncertain
	}
	// Validate includes the encoded JSON's 4096-byte ceiling, before pin or SSH.
	if err := n.ssh.pin(r); err != nil {
		return RunRecord{}, err
	}
	first, err := n.intent(r, "start")
	if err != nil {
		return RunRecord{}, err
	}
	if !first {
		return n.FindRun(ctx, r)
	}
	ctx, cancel := context.WithTimeout(ctx, nativePollWait)
	defer cancel()
	b, _ := json.Marshal(nativeRequest(r))
	b, err = n.ssh.invokePinned(ctx, r, []string{"start", "--protocol-version", "1", "--request", base64.RawURLEncoding.EncodeToString(b)}, 4096)
	// The native runner's exit 3 is launch uncertainty (even without a worker).
	// 75 is not a native retry permission; 78, timeouts and all other failures
	// likewise retain intent. Ignore diagnostic bytes, read the original run later.
	if err != nil {
		return unknownNativeRun(r), ErrOutcomeUncertain
	}
	if _, err = decodeP3Run(b, r); err != nil {
		return unknownNativeRun(r), ErrOutcomeUncertain
	}
	return n.pollRun(ctx, r, "status")
}
func unknownNativeRun(r StartRunRequest) RunRecord {
	return RunRecord{RunID: runIdentity(r), CardID: r.CardID, Host: r.Host, Harness: r.Harness, Status: RunStatusUnknown}
}
func nativePause(ctx context.Context) error {
	timer := time.NewTimer(nativePollInterval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ErrOutcomeUncertain
	case <-timer.C:
		return nil
	}
}
func (n *nativeSSH) pollRun(ctx context.Context, r StartRunRequest, action string) (RunRecord, error) {
	ctx, cancel := context.WithTimeout(ctx, nativePollWait)
	defer cancel()
	for {
		if ctx.Err() != nil {
			return unknownNativeRun(r), ErrOutcomeUncertain
		}
		b, err := n.ssh.command(ctx, r, action)
		if err != nil {
			return unknownNativeRun(r), ErrOutcomeUncertain
		}
		rec, err := decodeNativeRun(b, r)
		if err != nil {
			return unknownNativeRun(r), ErrOutcomeUncertain
		}
		if rec.Status != RunStatusUnknown {
			return rec, nil
		}
		if nativePause(ctx) != nil {
			return unknownNativeRun(r), ErrOutcomeUncertain
		}
	}
}
func (n *nativeSSH) GetRun(ctx context.Context, id string) (RunRecord, error) {
	r, err := n.request(id)
	if err != nil {
		return RunRecord{}, err
	}
	return n.pollRun(ctx, r, "status")
}
func (n *nativeSSH) FindRun(ctx context.Context, r StartRunRequest) (RunRecord, error) {
	pinned, err := n.request(runIdentity(r))
	if err != nil {
		return RunRecord{}, err
	}
	if pinned != r {
		return RunRecord{}, ErrOutcomeUncertain
	}
	return n.pollRun(ctx, r, "reconcile")
}
func (n *nativeSSH) TailRun(ctx context.Context, id string, lines int) ([]string, error) {
	if _, err := n.request(id); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, nativePollWait)
	defer cancel()
	return n.ssh.TailRun(ctx, id, lines)
}
func (n *nativeSSH) CancelRun(ctx context.Context, id, key string) error {
	r, err := n.request(id)
	if err != nil {
		return err
	}
	if key != stepKey(r.CardID, int(nativeRequest(r).Attempt), "cancel") {
		return ErrInvalidArguments
	}
	if ctx.Err() != nil {
		return ErrOutcomeUncertain
	}
	first, err := n.intent(r, "cancel")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, nativePollWait)
	defer cancel()
	if first {
		b, err := n.ssh.invokePinned(ctx, r, []string{"cancel", "--protocol-version", "1", "--run-id", id}, 4096)
		if err != nil {
			return ErrOutcomeUncertain
		}
		if _, err = decodeP3Run(b, r); err != nil {
			return ErrOutcomeUncertain
		}
	}
	_, err = n.ObserveCancellation(ctx, r)
	return err
}
func (n *nativeSSH) ObserveCancellation(ctx context.Context, r StartRunRequest) (CancellationObservation, error) {
	pinned, err := n.request(runIdentity(r))
	if err != nil || pinned != r {
		return CancellationObservation{}, ErrOutcomeUncertain
	}
	ctx, cancel := context.WithTimeout(ctx, nativePollWait)
	defer cancel()
	for {
		if ctx.Err() != nil {
			return CancellationObservation{}, ErrOutcomeUncertain
		}
		p, err := n.ssh.ObserveRun(ctx, runIdentity(r))
		if err != nil {
			return CancellationObservation{}, ErrOutcomeUncertain
		}
		if p.CancelRequested && !p.OutcomeUncertain && p.State == "cancelled" && p.Quiescent && p.LiveProcesses == 0 {
			return CancellationObservation{RunID: p.RunID, RequestHash: p.RequestHash, Receipt: p.CancelReceipt, Quiescent: p.Quiescent, LiveProcesses: p.LiveProcesses}, nil
		}
		if nativePause(ctx) != nil {
			return CancellationObservation{}, ErrOutcomeUncertain
		}
	}
}

// Describe is a single native collect submission with strict bound metadata.
// A lost reply has no read-only native descriptor verb; retain UNKNOWN. A fully
// received reply is saved for readback, never as independent custody evidence.
func (n *nativeSSH) Describe(ctx context.Context, r StartRunRequest, rec RunRecord) (CustodyReceipt, error) {
	pinned, err := n.request(runIdentity(r))
	if err != nil || pinned != r || validateRun(rec, runIdentity(r), &r) != nil ||
		(rec.Status != RunStatusDone && rec.Status != RunStatusFailed) || !p3Commit.MatchString(rec.ResultCommit) {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	if ctx.Err() != nil {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	first, err := n.intent(r, "collect")
	if err != nil {
		return CustodyReceipt{}, err
	}
	if !first {
		return n.readCollection(r, rec)
	}
	b, err := n.ssh.invokePinned(ctx, r, []string{"collect", "--protocol-version", "1", "--run-id", rec.RunID}, p3MaxReply)
	if err != nil {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	receipt, err := decodeNativeCollection(b, r, rec)
	if err != nil {
		return CustodyReceipt{}, err
	}
	saved, err := nativeIntent(n.ssh.recordPath(rec.RunID)+".collection", b)
	if err != nil || !saved {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	return receipt, nil
}
func (n *nativeSSH) readCollection(r StartRunRequest, rec RunRecord) (CustodyReceipt, error) {
	f, err := openJournal(n.ssh.recordPath(rec.RunID) + ".collection")
	if err != nil {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, p3MaxReply+1))
	if err != nil {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	return decodeNativeCollection(b, r, rec)
}

// Open stages at most 64 MiB under one total transfer deadline. Each read is an
// exact <=32 KiB window bound to the saved descriptor digest; no partial bytes
// escape on a short/long chunk or digest mismatch. X5 must independently import
// and verify base/result ancestry and durable custody before using these bytes.
func (n *nativeSSH) Open(ctx context.Context, receipt CustodyReceipt) (io.ReadCloser, error) {
	if receipt.Validate() != nil {
		return nil, ErrOutcomeUncertain
	}
	r, err := n.request(receipt.RunID)
	if err != nil {
		return nil, ErrOutcomeUncertain
	}
	rec := RunRecord{RunID: receipt.RunID, Status: RunStatus(receipt.Status), CardID: r.CardID, Host: r.Host, Harness: r.Harness, ResultCommit: receipt.Result}
	saved, err := n.readCollection(r, rec)
	if err != nil || saved != receipt {
		return nil, ErrOutcomeUncertain
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var data bytes.Buffer
	for offset := int64(0); offset < receipt.Size; {
		size := int64(nativeChunkSize)
		if size > receipt.Size-offset {
			size = receipt.Size - offset
		}
		if ctx.Err() != nil {
			return nil, ErrOutcomeUncertain
		}
		chunk, err := n.ssh.invokePinned(ctx, r, []string{"bundle", "--protocol-version", "1", "--run-id", receipt.RunID, "--offset", strconv.FormatInt(offset, 10), "--size", strconv.FormatInt(size, 10), "--sha256", receipt.SHA256}, int(size))
		if err != nil || int64(len(chunk)) != size {
			return nil, ErrOutcomeUncertain
		}
		data.Write(chunk)
		offset += size
	}
	digest := sha256.Sum256(data.Bytes())
	if hex.EncodeToString(digest[:]) != receipt.SHA256 {
		return nil, ErrOutcomeUncertain
	}
	return io.NopCloser(bytes.NewReader(data.Bytes())), nil
}
func (n *nativeSSH) CollectRun(ctx context.Context, id, key string) (CollectResult, error) {
	r, err := n.request(id)
	if err != nil {
		return CollectResult{}, err
	}
	if key != stepKey(r.CardID, int(nativeRequest(r).Attempt), "collect") {
		return CollectResult{}, ErrInvalidArguments
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rec, err := n.GetRun(ctx, id)
	if err != nil {
		return CollectResult{}, err
	}
	if _, err = n.Describe(ctx, r, rec); err != nil {
		return CollectResult{}, err
	}
	return CollectResult{RunID: id, Status: rec.Status}, nil
}
func (n *nativeSSH) Settled(context.Context, StartRunRequest, RunRecord) (bool, error) {
	return false, nil
}
func (n *nativeSSH) CustodyReceipt(context.Context, StartRunRequest, RunRecord) (CustodyReceipt, error) {
	return CustodyReceipt{}, ErrUnsupportedRunContract
}

var _ SSHExecutor = (*nativeSSH)(nil)
var _ BundleSource = (*nativeSSH)(nil)
var _ cancellationObserver = (*nativeSSH)(nil)
