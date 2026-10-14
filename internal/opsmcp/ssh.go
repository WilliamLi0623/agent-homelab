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

// ForcedSSH uses only the six P3 commands. A deterministic run ID binds the
// complete request (including the operation key) before the first submission.
// P3 owns worktree validation, harness invocation and isolation.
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
		return StartRunRequest{}, ErrNotFound
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 65537))
	var r StartRunRequest
	if err != nil || len(b) > 65536 || json.Unmarshal(b, &r) != nil || runIdentity(r) != id || !contains(s.config.SSHHosts, r.Host) {
		return r, ErrOutcomeUncertain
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
	if !contains(s.config.SSHHosts, r.Host) || !sshHost.MatchString(r.Host) {
		return nil, ErrInvalidArguments
	}
	words := []string{action, "--run-id", runIdentity(r)}
	if action == "start" {
		if strings.ContainsAny(r.Repo, "\r\n\x00") {
			return nil, ErrInvalidArguments
		}
		words = append(words, "--worktree", r.Repo, "--harness", string(r.Harness))
	}
	for i := range words {
		words[i] = remoteQuote(words[i])
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.config.SSHBinary, "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "--", r.Host, strings.Join(words, " "))
	out := &boundedCapture{max: 65536}
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	// No inherited provider credentials are sent to an arbitrary subprocess.
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	if err := cmd.Run(); err != nil {
		return nil, ErrOutcomeUncertain
	}
	return out.buffer.Bytes(), nil
}
func decodePlatformRun(b []byte, r StartRunRequest) (RunRecord, error) {
	var p struct {
		ID, Worktree, Harness, State string
		ExitCode                     *int `json:"exit_code"`
	}
	if json.Unmarshal(b, &p) != nil || p.ID != runIdentity(r) || p.Worktree != r.Repo || p.Harness != string(r.Harness) {
		return RunRecord{}, ErrOutcomeUncertain
	}
	var status RunStatus
	switch p.State {
	case "running", "starting":
		status = RunStatusRunning
	case "finished":
		if p.ExitCode == nil {
			return RunRecord{}, ErrOutcomeUncertain
		}
		if *p.ExitCode == 0 {
			status = RunStatusDone
		} else {
			status = RunStatusFailed
		}
	case "failed":
		status = RunStatusFailed
	case "cancelled":
		status = RunStatusCanceled
	default:
		return RunRecord{}, ErrOutcomeUncertain
	}
	rec := RunRecord{RunID: p.ID, Status: status, CardID: r.CardID, Host: r.Host, Harness: r.Harness}
	return rec, validateRun(rec, p.ID, &r)
}

// ValidateStart fails before intent or SSH: the pinned P3 contract has no
// base/objective arguments or authoritative evidence for these semantics.
func (s *ForcedSSH) ValidateStart(StartRunRequest) error { return ErrUnsupportedRunContract }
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
	if n > 200 {
		n = 200
	}
	r, err := s.requestFor(id)
	if err != nil {
		return nil, err
	}
	b, err := s.command(ctx, r, "tail")
	if err != nil {
		return nil, err
	}
	// The run-agent tail contract is now NDJSON status telemetry only. Older
	// agents returning raw logs yield no events; raw bytes never cross this API.
	records := []string{}
	for _, line := range strings.Split(string(b), "\n") {
		if event, ok := decodeStatusEvent(line, id); ok {
			encoded, _ := json.Marshal(event)
			records = append(records, string(encoded))
		}
	}
	return records, nil
}
func (s *ForcedSSH) CancelRun(ctx context.Context, id, key string) error {
	r, err := s.requestFor(id)
	if err != nil {
		return err
	}
	if checkIdempotencyKey(r.CardID, key, "cancel") != nil {
		return ErrInvalidArguments
	}
	b, err := s.command(ctx, r, "cancel")
	if err != nil {
		return err
	}
	rec, err := decodePlatformRun(b, r)
	if err != nil || rec.Status != RunStatusCanceled {
		return ErrOutcomeUncertain
	}
	return nil
}

// CollectRun is a read-only completion view, never the P3 bundle export.
func (s *ForcedSSH) CollectRun(ctx context.Context, id, key string) (CollectResult, error) {
	r, err := s.GetRun(ctx, id)
	if err != nil {
		return CollectResult{}, err
	}
	if !terminal(r.Status) {
		return CollectResult{}, ErrOutcomeUncertain
	}
	return CollectResult{RunID: id, Status: r.Status}, nil
}

var _ SSHExecutor = (*ForcedSSH)(nil)

func runIdentity(r StartRunRequest) string { return RunIdentity(r) }
