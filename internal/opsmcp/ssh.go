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
	"regexp"
	"strings"
	"time"
)

// ForcedSSH observes the P3 public contract. Mutations stay fenced until P3 can
// attest the complete request and retained artifacts. A deterministic run ID
// identifies a local request; it does not prove the runner enforced its fields.
type ForcedSSH struct{ config Config }

func NewSSHExecutor(c Config) (*ForcedSSH, error) {
	if !filepath.IsAbs(c.SSHBinary) || c.StatePath == "" || len(c.SSHHosts) == 0 {
		return nil, ErrInvalidArguments
	}
	return &ForcedSSH{c}, nil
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
	return r, nil
}
func (s *ForcedSSH) pin(r StartRunRequest) error {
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

var sshHost = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@-]{0,253}$`)

func remoteQuote(v string) string { return "'" + strings.ReplaceAll(v, "'", "'\\''") + "'" }
func (s *ForcedSSH) command(ctx context.Context, r StartRunRequest, action string) ([]byte, error) {
	switch action {
	case "status", "tail", "reconcile":
	case "start", "cancel", "collect":
		return nil, ErrUnsupportedRunContract
	default:
		return nil, ErrInvalidArguments
	}
	if !contains(s.config.SSHHosts, r.Host) || !sshHost.MatchString(r.Host) {
		return nil, ErrInvalidArguments
	}
	words := []string{action, "--run-id", runIdentity(r)}
	for i := range words {
		words[i] = remoteQuote(words[i])
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Ignore ambient SSH configuration (including Match exec), multiplexed
	// sessions, proxies and all forwarding. Host-key verification stays mandatory.
	cmd := exec.CommandContext(ctx, s.config.SSHBinary,
		"-F", os.DevNull, "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
		"-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no",
		"-o", "PermitLocalCommand=no", "-o", "ProxyCommand=none", "-o", "ProxyJump=none",
		"-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "ControlPersist=no",
		"--", r.Host, strings.Join(words, " "))
	limit := 4096
	if action == "tail" {
		limit = p3MaxReply
	}
	out := &boundedCapture{max: limit}
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	// No inherited provider credentials are sent to an arbitrary subprocess.
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	// A descendant retaining stdout must not outlive the request indefinitely.
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return nil, ErrOutcomeUncertain
	}
	return out.buffer.Bytes(), nil
}
func decodePlatformRun(b []byte, r StartRunRequest) (RunRecord, error) {
	if _, err := decodeP3Run(b, r); err != nil {
		return RunRecord{}, err
	}
	// Neither copying local identity fields nor observing a terminal SHA proves
	// the missing platform binding and artifact custody. In particular, server
	// collection/reconciliation would release a slot on an accepted terminal run.
	return RunRecord{}, ErrUnsupportedRunContract
}

// ValidateStart fails before intent or SSH: the pinned P3 contract has no
// base/objective arguments or authoritative evidence for these semantics.
func (s *ForcedSSH) ValidateStart(StartRunRequest) error { return ErrUnsupportedRunContract }

// Settled remains false even for terminal metadata: independent durable custody
// is not implemented. This is not an alternative to the start/settlement fences.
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
	if _, err := s.ObserveEvents(ctx, id); err != nil {
		return nil, err
	}
	// P3 supplies sequence, not the attempt required by MCP StatusEvent. Keep
	// native observations separate instead of silently dropping every event.
	return nil, ErrUnsupportedRunContract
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

// CollectRun cannot authorize cleanup: P3 has no artifact transfer/retention
// receipt. A worker-local bundle path or terminal SHA is insufficient.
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
