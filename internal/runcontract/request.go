// Package runcontract defines the native runner wire identity. It grants no
// execution, settlement, custody or deployment authority.
package runcontract

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

const Version = 1
const MaxRequest = 4096
const MaxObjective = 16 << 10

var ErrInvalid = errors.New("invalid or incompatible run contract")
var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,95}$`)
var runID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
var host = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@-]{0,253}$`)
var commit = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
var digest = regexp.MustCompile(`^[0-9a-f]{64}$`)

type Request struct {
	Budget
	ProtocolVersion int    `json:"protocol_version"`
	RunID           string `json:"run_id"`
	CardID          string `json:"card_id"`
	Attempt         int64  `json:"attempt"`
	Host            string `json:"host"`
	WorkerID        int    `json:"worker_id"`
	Worktree        string `json:"worktree"`
	Base            string `json:"base"`
	ObjectiveFile   string `json:"objective_file"`
	ObjectiveSHA256 string `json:"objective_sha256"`
	Harness         string `json:"harness"`
}

func safePath(s string) bool {
	return len(s) > 0 && len(s) <= 1024 && utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool { return r < 32 || r == 127 }) < 0 && !strings.Contains(s, "\\") && path.Clean(s) == s
}
func (r Request) Validate() error {
	if r.Budget.Validate() != nil {
		return ErrInvalid
	}
	if r.ProtocolVersion != Version || !runID.MatchString(r.RunID) || !identifier.MatchString(r.CardID) || r.Attempt < 1 || r.Attempt > 2147483647 || !host.MatchString(r.Host) || r.WorkerID < 3000 || r.WorkerID > 3899 || !safePath(r.Worktree) || !path.IsAbs(r.Worktree) || !safePath(r.ObjectiveFile) || path.IsAbs(r.ObjectiveFile) || r.ObjectiveFile == ".." || strings.HasPrefix(r.ObjectiveFile, "../") || !commit.MatchString(r.Base) || !digest.MatchString(r.ObjectiveSHA256) {
		return ErrInvalid
	}
	switch r.Harness {
	case "codex", "claude-code", "opencode":
	default:
		return ErrInvalid
	}
	b, _ := json.Marshal(r)
	if len(b) > MaxRequest {
		return ErrInvalid
	}
	return nil
}
func (r Request) Hash() string {
	b, _ := json.Marshal(r)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Decode requires every exact field once, without nulls, unknowns or trailing
// data. Key ordering is irrelevant; Hash always uses the typed canonical order.
func Decode(b []byte) (Request, error) {
	var r Request
	fields := map[string]any{"runtime_seconds": &r.RuntimeSeconds, "file_size_bytes": &r.FileSizeBytes, "protocol_version": &r.ProtocolVersion, "run_id": &r.RunID, "card_id": &r.CardID, "attempt": &r.Attempt, "host": &r.Host, "worker_id": &r.WorkerID, "worktree": &r.Worktree, "base": &r.Base, "objective_file": &r.ObjectiveFile, "objective_sha256": &r.ObjectiveSHA256, "harness": &r.Harness}
	if len(b) > MaxRequest {
		return r, ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(b))
	v, err := d.Token()
	if err != nil || v != json.Delim('{') {
		return r, ErrInvalid
	}
	for d.More() {
		v, err = d.Token()
		k, ok := v.(string)
		if err != nil || !ok {
			return Request{}, ErrInvalid
		}
		dest, ok := fields[k]
		var raw json.RawMessage
		if !ok || d.Decode(&raw) != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, dest) != nil {
			return Request{}, ErrInvalid
		}
		delete(fields, k)
	}
	if v, err = d.Token(); err != nil || v != json.Delim('}') || d.Decode(new(any)) != io.EOF || len(fields) != 0 || r.Validate() != nil {
		return Request{}, ErrInvalid
	}
	return r, nil
}
