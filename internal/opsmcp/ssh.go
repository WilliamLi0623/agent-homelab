package opsmcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/runcontract"
)

// ForcedSSH observes the versioned native contract. Production mutations and
// settlement stay fenced pending custody and cancellation acceptance.
type ForcedSSH struct {
	config   Config
	trust    sshTrust
	mu       sync.RWMutex
	snapshot *sshSnapshot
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
	return &ForcedSSH{config: c, trust: snapshot.trust, snapshot: snapshot}, nil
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
	case "start", "cancel", "collect":
		return nil, ErrUnsupportedRunContract
	default:
		return nil, ErrInvalidArguments
	}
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
	words := []string{action, "--protocol-version", "1", "--run-id", runIdentity(r)}
	for i := range words {
		words[i] = remoteQuote(words[i])
	}
	cmd := pinnedSSHCommand(ctx, s.config.SSHBinary, s.trust, r.Host, strings.Join(words, " "))
	limit := 4096
	if action == "tail" {
		limit = p3MaxReply
	}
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
	if _, err := decodeP3Run(b, r); err != nil {
		return RunRecord{}, err
	}
	// Even a fully bound observation and terminal SHA do not prove
	// independent artifact custody. In particular, server
	// collection/reconciliation would release a slot on an accepted terminal run.
	return RunRecord{}, ErrUnsupportedRunContract
}

// ValidateStart fails before intent or SSH until independent custody and
// cancellation contracts are accepted. Wire compatibility alone cannot open it.
func (s *ForcedSSH) ValidateStart(StartRunRequest) error { return ErrUnsupportedRunContract }

// Settled remains false even for terminal metadata. The source-only custody
// fake is not a production storage/trust implementation or a fence bypass.
func (s *ForcedSSH) Settled(context.Context, StartRunRequest, RunRecord) (bool, error) {
	return false, nil
}

func (s *ForcedSSH) CustodyReceipt(context.Context, StartRunRequest, RunRecord) (CustodyReceipt, error) {
	return CustodyReceipt{}, ErrUnsupportedRunContract
}

func (s *ForcedSSH) StartRun(ctx context.Context, r StartRunRequest) (RunRecord, error) {
	return RunRecord{}, s.ValidateStart(r)
}
func (s *ForcedSSH) GetRun(ctx context.Context, id string) (RunRecord, error) {
	r, err := s.requestFor(id)
	if err != nil {
		return RunRecord{}, err
	}
	b, err := s.command(ctx, r, "status")
	if err != nil {
		return RunRecord{}, err
	}
	return decodePlatformRun(b, r)
}
func (s *ForcedSSH) FindRun(ctx context.Context, r StartRunRequest) (RunRecord, error) {
	b, err := s.command(ctx, r, "reconcile")
	if err != nil {
		return RunRecord{}, err
	}
	return decodePlatformRun(b, r)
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
	attempt, _ := parseStepKey(r.CardID, r.IdempotencyKey, "start")
	if key != stepKey(r.CardID, attempt, "cancel") {
		return ErrInvalidArguments
	}
	return ErrUnsupportedRunContract
}

// CollectRun cannot authorize production cleanup: no production custody
// transport is enabled. A worker-local bundle path or terminal SHA is insufficient.
func (s *ForcedSSH) CollectRun(ctx context.Context, id, key string) (CollectResult, error) {
	r, err := s.requestFor(id)
	if err != nil {
		return CollectResult{}, err
	}
	attempt, _ := parseStepKey(r.CardID, r.IdempotencyKey, "start")
	if key != stepKey(r.CardID, attempt, "collect") {
		return CollectResult{}, ErrInvalidArguments
	}
	return CollectResult{}, ErrUnsupportedRunContract
}

var _ SSHExecutor = (*ForcedSSH)(nil)

func runIdentity(r StartRunRequest) string { return RunIdentity(r) }

// The attempt is parsed from W5's canonical key, never inferred from sequence.
func nativeRequest(r StartRunRequest) runcontract.Request {
	attempt, _ := parseStepKey(r.CardID, r.IdempotencyKey, "start")
	return runcontract.Request{Budget: r.Budget, ProtocolVersion: runcontract.Version, RunID: runIdentity(r), CardID: r.CardID, Attempt: int64(attempt), Host: r.Host, WorkerID: r.WorkerID, Worktree: r.Repo, Base: r.BaseRef, ObjectiveFile: r.ObjectiveFile, ObjectiveSHA256: r.ObjectiveSHA256, Harness: string(r.Harness)}
}
