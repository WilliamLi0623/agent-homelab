package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maxLine  = 32 << 10
	maxTotal = 512 << 10
)

var ErrOutcomeUncertain = errors.New("launch outcome uncertain")
var errWorkerCancelled = errors.New("worker cancelled before launch")

var secretPatterns = []*regexp.Regexp{regexp.MustCompile(`(?i)(authorization\s*:\s*bearer\s+)[^\s,;]+`), regexp.MustCompile(`(?i)("?(?:access[_-]?token|refresh[_-]?token|api[_-]?key|token|password|secret)"?\s*[:=]\s*"?)[^\s,;"}]+`)}

func Redact(s string) string {
	for _, p := range secretPatterns {
		s = p.ReplaceAllString(s, `${1}[REDACTED]`)
	}
	return s
}
func boundLine(s string, n int) string {
	if len(s) > n {
		const suffix = "[TRUNCATED]"
		if n <= len(suffix) {
			return suffix[:n]
		}
		return s[:n-len(suffix)] + suffix
	}
	return s
}

type Command struct{ Action, RunID, Worktree, Harness string }

func ParseCommand(raw string) (Command, error) {
	words, err := split(raw)
	if err != nil || len(words) == 0 {
		return Command{}, errors.New("malformed command")
	}
	c := Command{Action: words[0]}
	switch c.Action {
	case "start", "status", "tail", "cancel", "collect", "reconcile":
	default:
		return c, errors.New("unsupported command")
	}
	seen := map[string]bool{}
	for i := 1; i < len(words); i++ {
		k := words[i]
		if k != "--run-id" && !(c.Action == "start" && (k == "--worktree" || k == "--harness")) {
			return c, errors.New("unsupported flag")
		}
		if seen[k] || i+1 >= len(words) || strings.HasPrefix(words[i+1], "--") {
			return c, errors.New("malformed flag")
		}
		seen[k] = true
		i++
		switch k {
		case "--run-id":
			c.RunID = words[i]
		case "--worktree":
			c.Worktree = words[i]
		case "--harness":
			c.Harness = words[i]
		}
	}
	if c.RunID == "" || !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`).MatchString(c.RunID) {
		return c, errors.New("invalid run id")
	}
	if c.Action == "start" && (c.Worktree == "" || c.Harness == "") {
		return c, errors.New("start requires worktree and harness")
	}
	if c.Action != "start" && (c.Worktree != "" || c.Harness != "") {
		return c, errors.New("unexpected start options")
	}
	if c.Harness != "" && c.Harness != "codex" && c.Harness != "claude-code" && c.Harness != "opencode" {
		return c, errors.New("unsupported harness")
	}
	return c, nil
}
func split(s string) ([]string, error) {
	var out []string
	var b strings.Builder
	quote := rune(0)
	escaped := false
	active := false
	for _, r := range s {
		if escaped {
			b.WriteRune(r)
			escaped = false
			active = true
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			active = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				b.WriteRune(r)
			}
			active = true
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			active = true
			continue
		}
		if r == ' ' || r == '\t' {
			if active {
				out = append(out, b.String())
				b.Reset()
				active = false
			}
			continue
		}
		if strings.ContainsRune(";&|<>`$()", r) {
			return nil, errors.New("shell syntax rejected")
		}
		b.WriteRune(r)
		active = true
	}
	if escaped || quote != 0 {
		return nil, errors.New("unterminated quoting")
	}
	if active {
		out = append(out, b.String())
	}
	return out, nil
}

func ValidateWorktree(path string, roots []string) (string, error) {
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		if part == ".." {
			return "", errors.New("traversal rejected")
		}
	}
	abs, e := filepath.Abs(path)
	if e != nil {
		return "", e
	}
	resolved, e := filepath.EvalSymlinks(abs)
	if e != nil {
		return "", e
	}
	resolved, e = filepath.Abs(resolved)
	if e != nil {
		return "", e
	}
	allowed := false
	for _, r := range roots {
		ar, e := filepath.Abs(r)
		if e != nil {
			continue
		}
		rr, e := filepath.EvalSymlinks(ar)
		if e != nil {
			continue
		}
		rel, e := filepath.Rel(rr, resolved)
		if e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			allowed = true
			break
		}
	}
	if !allowed {
		return "", errors.New("worktree outside configured roots")
	}
	st, e := os.Stat(resolved)
	if e != nil {
		return "", e
	}
	if !st.IsDir() {
		return "", errors.New("worktree is not a directory")
	}
	return resolved, nil
}

type record struct {
	Quiescent                             bool
	LiveProcesses                         int
	ProofPath                             string
	ID, Worktree, Harness, Session, State string
	Created                               time.Time
	Version                               uint64
	Branch, Base, Token, ProcessStart     string
	ResultCommit                          string `json:"result_commit,omitempty"`
	WorkerStarted, CancelRequested        bool
	ExitCode                              *int `json:"exit_code,omitempty"`
	ProcessGroup                          int  `json:"process_group,omitempty"`
}
type event struct {
	Sequence uint64 `json:"sequence"`
	Time     string `json:"time"`
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
}
type Store struct {
	root     string
	roots    []string
	tmux     string
	binaries map[string]string
	mu       sync.Mutex
}

func NewStore(root string, roots []string, tmux string, _ string) *Store {
	if tmux == "" {
		tmux = "tmux"
	}
	if absolute, err := filepath.Abs(root); err == nil {
		root = absolute
	}
	return &Store{root: root, roots: roots, tmux: tmux, binaries: map[string]string{"codex": "codex", "claude-code": "claude", "opencode": "opencode"}}
}
func (s *Store) runDir(id string) string { return filepath.Join(s.root, id) }
func (s *Store) runEnvironment(id, worktree string, extra []string) (map[string]string, error) {
	d := s.runDir(id)
	for _, p := range []string{filepath.Join(d, "home"), filepath.Join(d, "config"), filepath.Join(d, "codex"), filepath.Join(d, "claude"), filepath.Join(d, "opencode")} {
		if e := os.MkdirAll(p, 0700); e != nil {
			return nil, e
		}
	}
	env := map[string]string{"HOME": filepath.Join(d, "home"), "CODEX_HOME": filepath.Join(d, "codex"), "CLAUDE_CONFIG_DIR": filepath.Join(d, "claude"), "XDG_CONFIG_HOME": filepath.Join(d, "config"), "OPENCODE_CONFIG_DIR": filepath.Join(d, "opencode"), "CODEX_WORKSPACE": worktree}
	for _, v := range extra {
		if i := strings.IndexByte(v, '='); i > 0 {
			env[v[:i]] = v[i+1:]
		}
	}
	return env, nil
}
func selectedEnvironment(harness string) []string {
	wanted := map[string]bool{"PATH": true, "LANG": true, "TERM": true, "HOMELAB_RUN_AGENT_STATE": true, "HOMELAB_RUN_AGENT_ROOTS": true, "HOMELAB_RUN_AGENT_TMUX": true}
	switch harness {
	case "codex":
		wanted["OPENAI_API_KEY"] = true
		wanted["CODEX_API_KEY"] = true
	case "claude-code":
		wanted["ANTHROPIC_API_KEY"] = true
		wanted["CLAUDE_CODE_OAUTH_TOKEN"] = true
	case "opencode":
		wanted["OPENCODE_SERVER_PASSWORD"] = true
	}
	var selected []string
	for _, item := range os.Environ() {
		name, _, ok := strings.Cut(item, "=")
		if ok && wanted[name] {
			selected = append(selected, item)
		}
	}
	return selected
}

func shellQuote(value string) string         { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
func (s *Store) recordPath(id string) string { return filepath.Join(s.runDir(id), "run.json") }

// A store-wide flock serializes durable lease and record transactions across processes.
func (s *Store) locked(fn func() error) error {
	if err := os.MkdirAll(s.root, 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(s.root, "transactions.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return fn()
}
func readBounded(path string, limit int64) ([]byte, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(b)) > limit {
		return nil, errors.New("file exceeds limit")
	}
	return b, e
}
func (s *Store) read(id string) (record, error) {
	var r record
	b, e := readBounded(s.recordPath(id), maxTotal)
	if e == nil {
		e = json.Unmarshal(b, &r)
	}
	return r, e
}
func atomicFile(path string, b []byte) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".transaction-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if e = f.Chmod(0600); e == nil {
		_, e = f.Write(b)
	}
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	if e = os.Rename(f.Name(), path); e != nil {
		return e
	}
	d, e := os.Open(filepath.Dir(path))
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}
func (s *Store) writeUnlocked(r record) error {
	old, e := s.read(r.ID)
	if e == nil {
		if old.ResultCommit != "" && r.ResultCommit != old.ResultCommit {
			return errors.New("result identity is immutable")
		}
		if old.Version != r.Version {
			return errors.New("stale record version")
		}
		if terminal(old.State) && old.State != r.State && r.State != "cancelled" {
			return errors.New("terminal transition rejected")
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	r.Version++
	b, e := json.Marshal(r)
	if e != nil {
		return e
	}
	return atomicFile(s.recordPath(r.ID), b)
}
func (s *Store) write(r record) error { return s.locked(func() error { return s.writeUnlocked(r) }) }
func (s *Store) update(id string, fn func(*record) error) (record, error) {
	var r record
	e := s.locked(func() error {
		var e error
		r, e = s.read(id)
		if e != nil {
			return e
		}
		if e = fn(&r); e != nil {
			return e
		}
		if e = s.writeUnlocked(r); e != nil {
			return e
		}
		r.Version++
		return nil
	})
	return r, e
}
func terminal(state string) bool {
	return state == "finished" || state == "cancelled" || state == "failed"
}
func (s *Store) leasePath(work string) string {
	h := sha256.Sum256([]byte(work))
	return filepath.Join(s.root, "lease-"+hex.EncodeToString(h[:]))
}
func (s *Store) release(r record) error {
	return s.locked(func() error {
		b, e := os.ReadFile(s.leasePath(r.Worktree))
		if errors.Is(e, os.ErrNotExist) {
			return nil
		}
		if e != nil {
			return e
		}
		if string(b) != r.ID {
			return nil
		}
		return os.Remove(s.leasePath(r.Worktree))
	})
}
func credentialForms(harness string) []string {
	var forms []string
	for _, v := range selectedEnvironment(harness) {
		k, x, _ := strings.Cut(v, "=")
		if !strings.Contains(k, "KEY") && !strings.Contains(k, "TOKEN") && !strings.Contains(k, "PASSWORD") {
			continue
		}
		if x == "" {
			continue
		}
		var percent strings.Builder
		for _, c := range []byte(x) {
			fmt.Fprintf(&percent, "%%%02X", c)
		}
		forms = append(forms, percent.String(), strings.ToLower(percent.String()))
		j, _ := json.Marshal(x)
		forms = append(forms, x, string(j[1:len(j)-1]), url.QueryEscape(x), url.PathEscape(x), base64.StdEncoding.EncodeToString([]byte(x)), base64.RawStdEncoding.EncodeToString([]byte(x)), base64.URLEncoding.EncodeToString([]byte(x)), base64.RawURLEncoding.EncodeToString([]byte(x)), hex.EncodeToString([]byte(x)), strings.ToUpper(hex.EncodeToString([]byte(x))), shellQuote(x))
	}
	return forms
}
func redactValues(text, harness string) string {
	for _, v := range credentialForms(harness) {
		text = strings.ReplaceAll(text, v, "[REDACTED]") // Also mask prefixes at truncation/chunk boundaries.
		for n := len(v) - 1; n >= 1; n-- {
			if strings.HasSuffix(text, v[:n]) && canonicalCredential([]byte(v[:n])) != "" {
				text = strings.TrimSuffix(text, v[:n]) + "[REDACTED]"
				break
			}
		}
	}
	return Redact(text)
}
func (s *Store) append(id, typ, text string) error {
	return s.locked(func() error { return s.appendUnlocked(id, typ, text) })
}
func (s *Store) appendUnlocked(id, typ, text string) error {
	if r, e := s.read(id); e == nil {
		text = redactValues(text, r.Harness)
	}
	p := filepath.Join(s.runDir(id), "events.ndjson")
	prior, readErr := readBounded(p, maxTotal)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	if len(prior) >= maxTotal {
		return nil
	}
	seq := uint64(1)
	for _, b := range prior {
		if b == '\n' {
			seq++
		}
	}
	f, e := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	ev := event{Sequence: seq, Time: time.Now().UTC().Format(time.RFC3339Nano), Type: typ, Text: boundLine(Redact(text), maxLine)}
	b, _ := json.Marshal(ev)
	remaining := maxTotal - len(prior)
	if len(b)+1 > remaining {
		// Keep the event stream parseable when the total-size boundary is reached.
		ev.Text = boundLine(ev.Text, maxLine/2)
		b, _ = json.Marshal(ev)
		if len(b)+1 > remaining {
			return nil
		}
	}
	_, e = f.Write(append(b, '\n'))
	return e
}

type cappedOutput struct{ b bytes.Buffer }

func (w *cappedOutput) Write(p []byte) (int, error) {
	n := len(p)
	if w.b.Len() < maxLine {
		keep := maxLine - w.b.Len()
		if keep > n {
			keep = n
		}
		w.b.Write(p[:keep])
	}
	return n, nil
}
func external(binary string, env []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	if env != nil {
		cmd.Env = env
	}
	w := &cappedOutput{}
	cmd.Stdout = w
	cmd.Stderr = w
	cmd.WaitDelay = time.Second
	e := cmd.Run()
	return w.b.String(), e
}
func (s *Store) Start(c Command) (record, error) {
	work, e := ValidateWorktree(c.Worktree, s.roots)
	if e != nil {
		return record{}, e
	}
	var r record
	existing := false
	e = s.locked(func() error {
		if old, err := s.read(c.RunID); err == nil {
			if old.Worktree != work || old.Harness != c.Harness {
				return errors.New("run identity conflict")
			}
			r = old
			existing = true
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if _, err := os.Stat(s.leasePath(work)); err == nil {
			return errors.New("worktree already leased")
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		branch, err := external("git", nil, "-C", work, "symbolic-ref", "HEAD")
		if err != nil {
			return errors.New("worktree requires a branch")
		}
		base, err := external("git", nil, "-C", work, "rev-parse", "HEAD")
		if err != nil {
			return errors.New("invalid worktree base")
		}
		token := make([]byte, 32)
		if _, err = rand.Read(token); err != nil {
			return err
		}
		r = record{ID: c.RunID, Worktree: work, Harness: c.Harness, Session: "hra-" + c.RunID, State: "starting", Created: time.Now().UTC(), Branch: strings.TrimSpace(branch), Base: strings.TrimSpace(base), Token: hex.EncodeToString(token)}
		if err = os.MkdirAll(s.runDir(c.RunID), 0700); err != nil {
			return err
		}
		if err = atomicFile(s.leasePath(work), []byte(c.RunID)); err != nil {
			return err
		}
		if err = s.writeUnlocked(r); err != nil {
			return err
		}
		r.Version++
		return s.appendUnlocked(c.RunID, "started", "")
	})
	if e != nil || existing {
		return r, e
	}
	exe, e := os.Executable()
	if e != nil {
		return r, e
	}
	parts := []string{exe, "__worker", c.RunID, c.Harness, work}
	for i := range parts {
		parts[i] = shellQuote(parts[i])
	}
	env := append(selectedEnvironment(c.Harness), "HOMELAB_RUN_AGENT_STATE="+s.root)
	_, launchErr := external(s.tmux, env, "-L", "hra-"+c.RunID, "new-session", "-d", "-s", r.Session, "-c", work, strings.Join(parts, " "))
	r, e = s.update(c.RunID, func(r *record) error {
		if !r.WorkerStarted && !terminal(r.State) {
			r.State = "outcome_uncertain"
		}
		return nil
	})
	if e != nil {
		return r, e
	}
	if launchErr != nil {
		return r, ErrOutcomeUncertain
	}
	return r, nil
}
func (s *Store) reconcile(id string) (record, error) {
	return s.update(id, func(r *record) error {
		owned, e := ownedProcesses(*r)
		if e != nil {
			return e
		}
		r.LiveProcesses = len(owned)
		if !terminal(r.State) {
			if len(owned) > 0 && r.WorkerStarted && !r.CancelRequested {
				r.State = "running"
			} else if len(owned) == 0 {
				r.State = "outcome_uncertain"
			}
		}
		return nil
	})
}
func (s *Store) Execute(c Command) (string, error) {
	switch c.Action {
	case "start":
		r, e := s.Start(c)
		return jsonString(r), e
	case "status", "reconcile":
		r, e := s.reconcile(c.RunID)
		return jsonString(r), e
	case "tail":
		b, e := readBounded(filepath.Join(s.runDir(c.RunID), "events.ndjson"), maxTotal)
		r, re := s.read(c.RunID)
		if re != nil {
			return "", re
		}
		return redactValues(string(b), r.Harness), e
	case "cancel":
		r, e := s.update(c.RunID, func(r *record) error { r.CancelRequested = true; return nil })
		if e != nil {
			return "", e
		}
		// Publication of the process handle and spawn are in the same transaction as cancellation.
		if !r.WorkerStarted && !terminal(r.State) {
			return jsonString(r), ErrOutcomeUncertain
		}
		if e = quiesce(r); e != nil {
			return "", e
		}
		r, e = s.update(c.RunID, func(r *record) error { r.State = "cancelled"; r.Quiescent = true; return nil })
		if e != nil {
			return "", e
		}
		if e = s.release(r); e != nil {
			return "", e
		}
		return jsonString(r), nil
	case "collect":
		r, e := s.read(c.RunID)
		if e != nil {
			return "", e
		}
		if r.State != "finished" || r.ExitCode == nil || r.ResultCommit == "" {
			return "", errors.New("no completed result")
		}
		if _, e = ValidateWorktree(r.Worktree, s.roots); e != nil {
			return "", e
		}
		bundle := filepath.Join(s.runDir(c.RunID), "result.bundle")
		if e = s.resultBundle(r, bundle); e != nil {
			return "", errors.New("bundle creation failed")
		}
		f, e := os.Open(bundle)
		if e != nil {
			return "", e
		}
		h := sha256.New()
		size, e := io.Copy(h, f)
		f.Close()
		if e != nil {
			return "", e
		}
		events, e := readBounded(filepath.Join(s.runDir(c.RunID), "events.ndjson"), maxTotal)
		if e != nil {
			return "", e
		}
		return jsonString(struct {
			Run    record `json:"run"`
			Events string `json:"events"`
			Bundle struct {
				Path   string `json:"path"`
				SHA256 string `json:"sha256"`
				Size   int64  `json:"size"`
			} `json:"bundle"`
		}{Run: r, Events: redactValues(string(events), r.Harness), Bundle: struct {
			Path   string `json:"path"`
			SHA256 string `json:"sha256"`
			Size   int64  `json:"size"`
		}{bundle, hex.EncodeToString(h.Sum(nil)), size}}), nil
	}
	return "", errors.New("unsupported command")
}

// Use an isolated ref store so the bundle's named head is immutable even when
// another run owns and advances the original branch. Never change worktree refs.
func (s *Store) resultBundle(r record, bundle string) error {
	scratch, e := os.MkdirTemp(s.runDir(r.ID), "collect-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(scratch)
	if _, e = external("git", nil, "init", "--bare", "--quiet", scratch); e != nil {
		return e
	}
	objects, e := external("git", nil, "-C", r.Worktree, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if e != nil {
		return e
	}
	if e = os.WriteFile(filepath.Join(scratch, "objects", "info", "alternates"), []byte(strings.TrimSpace(objects)+"\n"), 0600); e != nil {
		return e
	}
	if _, e = external("git", nil, "-C", scratch, "update-ref", r.Branch, r.ResultCommit); e != nil {
		return e
	}
	if _, e = external("git", nil, "-C", scratch, "merge-base", "--is-ancestor", r.Base, r.ResultCommit); e != nil {
		return errors.New("result does not descend from recorded base")
	}
	args := []string{"-C", scratch, "bundle", "create", bundle, r.Branch}
	if r.ResultCommit != r.Base {
		args = append(args, "^"+r.Base)
	}
	_, e = external("git", nil, args...)
	return e
}
func jsonString(v any) string { b, _ := json.Marshal(v); return string(b) }

// Linux process identities are bound to /proc start ticks; run tokens survive setsid and reparenting.
type processIdentity struct {
	PID    int
	Parent int
	Start  string
}

func processInfo(pid int) (processIdentity, int, byte, error) {
	b, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if e != nil {
		return processIdentity{}, 0, 0, e
	}
	i := strings.LastIndex(string(b), ") ")
	if i < 0 {
		return processIdentity{}, 0, 0, errors.New("invalid stat")
	}
	fields := strings.Fields(string(b[i+2:]))
	if len(fields) < 20 {
		return processIdentity{}, 0, 0, errors.New("short stat")
	}
	group, e := strconv.Atoi(fields[2])
	parent, pe := strconv.Atoi(fields[1])
	if pe != nil {
		return processIdentity{}, 0, 0, pe
	}
	return processIdentity{PID: pid, Parent: parent, Start: fields[19]}, group, fields[0][0], e
}
func ownedProcesses(r record) ([]processIdentity, error) {
	entries, e := os.ReadDir("/proc")
	if e != nil {
		return nil, e
	}
	var out []processIdentity
	all := map[int]processIdentity{}
	for _, ent := range entries {
		pid, err := strconv.Atoi(ent.Name())
		if err != nil {
			continue
		}
		p, _, _, err := processInfo(pid)
		if err == nil {
			all[pid] = p
		}
	}
	leader, hasLeader := all[r.ProcessGroup]
	boundLeader := hasLeader && r.ProcessStart != "" && leader.Start == r.ProcessStart
	for _, ent := range entries {
		pid, e := strconv.Atoi(ent.Name())
		if e != nil {
			continue
		}
		p, g, state, e := processInfo(pid)
		if e != nil || state == 'Z' {
			continue
		}
		owned := false
		if boundLeader {
			for cursor := p; cursor.PID > 0; {
				if cursor.PID == r.ProcessGroup {
					owned = true
					break
				}
				parent, ok := all[cursor.Parent]
				if !ok || parent.PID == cursor.PID {
					break
				}
				cursor = parent
			}
		}
		if r.Token != "" {
			b, e := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
			if e == nil {
				for _, v := range bytes.Split(b, []byte{0}) {
					if string(v) == "HOMELAB_RUN_TOKEN="+r.Token {
						owned = true
					}
				}
			} else if !errors.Is(e, os.ErrNotExist) && !errors.Is(e, os.ErrPermission) {
				return nil, e
			}
		}
		if r.ProcessGroup > 0 && g == r.ProcessGroup {
			leader, _, _, e := processInfo(r.ProcessGroup)
			if e == nil && r.ProcessStart != "" && leader.Start == r.ProcessStart {
				owned = true
			}
		}
		if owned {
			out = append(out, p)
		}
	}
	return out, nil
}
func quiesce(r record) error {
	if r.ProcessGroup > 0 && r.ProcessStart == "" {
		return errors.New("unbound process identity")
	}
	leader, _, _, le := processInfo(r.ProcessGroup)
	bound := le == nil && r.ProcessStart != "" && leader.Start == r.ProcessStart
	if r.WorkerStarted && !bound && !r.Quiescent {
		proof, e := readBounded(r.ProofPath, 256)
		if e != nil || string(proof) != r.ProcessStart || r.ProcessStart == "" {
			return ErrOutcomeUncertain
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	seen := map[int]processIdentity{}
	for {
		ps, e := ownedProcesses(r)
		if e != nil {
			return e
		}
		for _, p := range ps {
			seen[p.PID] = p
			current, _, state, e := processInfo(p.PID)
			if e == nil && state != 'Z' && current.Start == p.Start {
				if e = signalIdentity(p, syscall.SIGSTOP); e != nil {
					return e
				}
			}
		}
		// Rescan after all observed processes are stopped; newly forked descendants must also stop.
		next, e := ownedProcesses(r)
		if e != nil {
			return e
		}
		stable := true
		for _, p := range next {
			if prior, ok := seen[p.PID]; !ok || prior.Start != p.Start {
				stable = false
			}
		}
		if stable {
			for pid, p := range seen {
				if pid == r.ProcessGroup {
					continue
				}
				if e = killIdentity(p); e != nil {
					return e
				}
			}
			if p, ok := seen[r.ProcessGroup]; ok {
				if e = killIdentity(p); e != nil {
					return e
				}
			}
		}
		remaining := false
		for pid, p := range seen {
			current, _, state, e := processInfo(pid)
			if e == nil && current.Start == p.Start && state != 'Z' {
				remaining = true
			}
		}
		if stable && !remaining {
			ps, e = ownedProcesses(r)
			if e != nil {
				return e
			}
			if len(ps) == 0 {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return errors.New("descendant quiescence unproven")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
func killIdentity(p processIdentity) error { return signalIdentity(p, syscall.SIGKILL) }
func processGroupExists(group int) bool {
	entries, _ := os.ReadDir("/proc")
	for _, ent := range entries {
		pid, _ := strconv.Atoi(ent.Name())
		_, g, state, e := processInfo(pid)
		if e == nil && g == group && state != 'Z' {
			return true
		}
	}
	return false
}

// lineSink holds possible credential prefixes across writes and line boundaries.
// No candidate bytes reach the line buffer until a match is resolved.
type lineSink struct {
	s           *Store
	id          string
	mu          sync.Mutex
	line        []byte
	pending     []byte
	matchers    []credentialMatcher
	scanned     int
	escaped     bool
	masked      bool
	window      int
	matched     int
	forms       []string
	initialized bool
	err         error
	truncated   bool
}

func streamWhitespace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\v' || c == '\f'
}

// Canonical forms remove single-byte transport decoration. Escape letters stay
// significant here: the subsequence matcher can either consume them as credential
// content or ignore them as escaped wrapping. This avoids ambiguous decoding.
func streamNoise(c byte) bool {
	return streamWhitespace(c) || c == '\\' || c == '\'' || c == '"' || c == '+'
}
func canonicalCredential(b []byte) string {
	out := make([]byte, 0, len(b))
	for _, c := range b {
		if !streamNoise(c) {
			out = append(out, c)
		}
	}
	return string(out)
}

// Each encoding retains every viable progress position. An escaped n/r/t
// branches between literal content and wrapping noise; no guessed decoding can
// release a still-viable credential. Positions are bounded by encoding length.
type credentialMatcher struct {
	form      string
	positions map[int]bool
}

func (w *lineSink) resetMatcher() {
	w.matchers = nil
	for _, form := range w.forms {
		w.matchers = append(w.matchers, credentialMatcher{form, map[int]bool{0: true}})
	}
	w.scanned = 0
	w.escaped = false
}
func (w *lineSink) matchPending() (prefix, full bool) {
	for _, c := range w.pending[w.scanned:] {
		if streamNoise(c) {
			w.escaped = c == '\\'
			continue
		}
		for i := range w.matchers {
			m := &w.matchers[i]
			if len(m.positions) == 0 {
				continue
			}
			next := make(map[int]bool)
			for pos := range m.positions {
				if w.escaped && (c == 'n' || c == 'r' || c == 't') {
					next[pos] = true
				}
				if pos < len(m.form) && m.form[pos] == c {
					next[pos+1] = true
				}
			}
			m.positions = next
		}
		w.escaped = false
	}
	w.scanned = len(w.pending)
	for _, m := range w.matchers {
		for pos := range m.positions {
			if pos == len(m.form) {
				full = true
			} else {
				prefix = true
			}
		}
	}
	return prefix, full
}

func (w *lineSink) emitLine() {
	if len(w.line) == 0 && !w.truncated {
		return
	}
	text := string(w.line)
	if w.truncated {
		text = redactValues(text, w.harness()) + "[TRUNCATED]"
	}
	if e := w.s.append(w.id, "output", text); e != nil {
		w.err = e
	}
	w.line = nil
	w.truncated = false
}
func (w *lineSink) emit(b []byte) {
	for _, c := range b {
		if c == '\n' {
			w.emitLine()
		} else if len(w.line) < maxLine {
			w.line = append(w.line, c)
		} else {
			w.truncated = true
		}
	}
}
func (w *lineSink) flush() {
	// EOF may interrupt a credential at any read boundary. Already-masked
	// oversized candidates need no second marker.
	if len(w.pending) > 0 && !w.masked {
		sensitive := false
		for _, m := range w.matchers {
			for pos := range m.positions {
				sensitive = sensitive || pos > 0
			}
		}
		if sensitive {
			w.emit([]byte("[REDACTED]"))
		} else {
			w.emit(w.pending)
		}
	}
	w.pending = nil
	w.matched = 0
	w.masked = false
	w.resetMatcher()
	w.emitLine()
}
func (w *lineSink) harness() string { r, _ := w.s.read(w.id); return r.Harness }
func (w *lineSink) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.initialized {
		seen := make(map[string]bool)
		for _, v := range credentialForms(w.harness()) {
			if len(v) > w.window {
				w.window = len(v)
			}
			v = canonicalCredential([]byte(v))
			if v != "" && !seen[v] {
				w.forms = append(w.forms, v)
				seen[v] = true
			}
		}
		w.window += maxLine // encoded length plus generous transport-noise slack
		w.resetMatcher()
		w.initialized = true
	}
	for _, c := range b {
		if len(w.pending) == 0 && !w.masked && streamWhitespace(c) {
			w.emit([]byte{c})
			continue
		}
		w.pending = append(w.pending, c)
		for len(w.pending) > 0 {
			prefix, full := w.matchPending()
			if full {
				w.matched = len(w.pending)
			}
			if full && !prefix {
				if !w.masked {
					w.emit([]byte("[REDACTED]"))
				}
				w.pending = nil
				w.matched = 0
				w.masked = false
				w.resetMatcher()
				break
			}
			if prefix || full {
				if len(w.pending) > w.window {
					// Arbitrarily much noise cannot force unbounded storage or release
					// sensitive bytes. Mask the withheld span and retain all automaton
					// states across the sliding raw window until resolution.
					if !w.masked {
						w.emit([]byte("[REDACTED]"))
					}
					w.masked = true
					w.pending = nil
					w.scanned = 0
					w.matched = 0
				}
				break
			}
			if w.masked {
				// Earlier candidate bytes were already masked; only the byte that
				// disproved every candidate can start ordinary output or a new match.
				last := w.pending[len(w.pending)-1]
				w.pending = []byte{last}
				w.masked = false
				w.matched = 0
				w.resetMatcher()
				continue
			}
			if w.matched > 0 {
				w.emit([]byte("[REDACTED]"))
				w.pending = w.pending[w.matched:]
				w.matched = 0
				w.resetMatcher()
				continue
			}
			w.emit(w.pending[:1])
			w.pending = w.pending[1:]
			for len(w.pending) > 0 && streamWhitespace(w.pending[0]) {
				w.emit(w.pending[:1])
				w.pending = w.pending[1:]
			}
			w.resetMatcher()
		}
	}
	return len(b), w.err
}
func (s *Store) Worker(id, harness, worktree string) (result error) {
	spawned := false
	defer func() {
		if result != nil {
			latest, e := s.update(id, func(r *record) error {
				if terminal(r.State) {
					return nil
				}
				if r.WorkerStarted && !terminal(r.State) {
					r.State = "outcome_uncertain"
				}
				if !r.WorkerStarted && !r.CancelRequested {
					if spawned {
						r.State = "outcome_uncertain"
					} else {
						r.State = "failed"
						r.Quiescent = true
					}
				}
				return nil
			})
			if e != nil {
				result = e
			} else if latest.State == "failed" {
				if e = s.release(latest); e != nil {
					result = e
				}
			}
		}
	}()
	acknowledged := false
	var cancelled record
	if e := s.locked(func() error {
		r, e := s.read(id)
		if e != nil {
			return e
		}
		if r.Harness != harness || r.Worktree != worktree {
			return errors.New("worker identity conflict")
		}
		if r.CancelRequested && !r.WorkerStarted && !terminal(r.State) {
			r.State = "cancelled"
			r.Quiescent = true
			if e = s.writeUnlocked(r); e != nil {
				return e
			}
			cancelled = r
			acknowledged = true
		}
		return nil
	}); e != nil {
		return e
	}
	if acknowledged {
		return s.release(cancelled)
	}
	binary, ok := s.binaries[harness]
	if !ok {
		return errors.New("unknown harness")
	}
	canonical, e := ValidateWorktree(worktree, s.roots)
	if e != nil {
		return e
	}
	env, e := s.runEnvironment(id, canonical, selectedEnvironment(harness))
	if e != nil {
		return e
	}
	prompt := "Inspect the current worktree and complete the task described by its instructions. Make the needed changes, run relevant checks, and report the result."
	args := map[string][]string{"codex": {"exec", "--json", prompt}, "claude-code": {"-p", "--output-format", "stream-json", "--verbose", prompt}, "opencode": {"run", "--format", "json", prompt}}[harness]
	if _, e := exec.LookPath(binary); e != nil {
		return e
	}
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	supervisorArgs := append([]string{"__supervisor", binary}, args...)
	cmd := exec.Command(exe, supervisorArgs...)
	cmd.Dir = canonical
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	sink := &lineSink{s: s, id: id}
	cmd.Stdout = sink
	cmd.Stderr = sink
	var r record
	e = s.locked(func() error {
		var e error
		r, e = s.read(id)
		if e != nil {
			return e
		}
		if checked, err := ValidateWorktree(worktree, s.roots); err != nil || checked != canonical {
			return errors.New("worktree changed before launch")
		}
		if r.Harness != harness || r.Worktree != canonical {
			return errors.New("worker identity conflict")
		}
		if r.CancelRequested && !r.WorkerStarted && !terminal(r.State) {
			r.State = "cancelled"
			r.Quiescent = true
			if e = s.writeUnlocked(r); e != nil {
				return e
			}
			return errWorkerCancelled
		}
		if terminal(r.State) || r.CancelRequested || r.WorkerStarted {
			return errors.New("worker launch rejected")
		}
		if r.Token == "" {
			token := make([]byte, 32)
			if _, e = rand.Read(token); e != nil {
				return e
			}
			r.Token = hex.EncodeToString(token)
		}
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		r.ProofPath = filepath.Join(s.runDir(id), "quiescence-"+r.Token)
		cmd.Env = append(cmd.Env, "HOMELAB_RUN_TOKEN="+r.Token, "HOMELAB_RUN_PROOF="+r.ProofPath)
		if e = cmd.Start(); e != nil {
			r.State = "failed"
			r.Quiescent = true
			if we := s.writeUnlocked(r); we != nil {
				return we
			}
			return e
		}
		spawned = true
		p, _, _, e := processInfo(cmd.Process.Pid)
		if e != nil {
			return e
		}
		r.ProcessGroup = p.PID
		r.ProcessStart = p.Start
		r.WorkerStarted = true
		r.State = "running"
		if e = s.writeUnlocked(r); e != nil {
			return e
		}
		r.Version++
		return nil
	})
	if errors.Is(e, errWorkerCancelled) {
		return s.release(r)
	}
	if e != nil {
		if spawned {
			if qe := quiesce(r); qe != nil {
				return qe
			}
			_ = cmd.Wait()
		}
		return e
	}
	// Observe parent termination independently of inherited output descriptors.
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	var wait error
	select {
	case wait = <-waited:
	case <-time.After(24 * time.Hour):
		if e = quiesce(r); e != nil {
			return e
		}
		wait = <-waited
	}
	if e = quiesce(r); e != nil {
		return e
	}
	sink.mu.Lock()
	sink.flush()
	sink.mu.Unlock()
	if sink.err != nil {
		return sink.err
	}
	code := 0
	if wait != nil {
		code = 1
		var ee *exec.ExitError
		if errors.As(wait, &ee) {
			code = ee.ExitCode()
		}
	}
	// Record completion and HEAD in one transaction before releasing the lease.
	r, e = s.update(id, func(r *record) error {
		r.ExitCode = &code
		if r.CancelRequested {
			r.State = "cancelled"
			r.Quiescent = true
		} else {
			head, err := external("git", nil, "-C", canonical, "rev-parse", "--verify", "HEAD^{commit}")
			if err != nil {
				return errors.New("completed result identity unresolved")
			}
			r.ResultCommit = strings.TrimSpace(head)
			r.State = "finished"
			r.Quiescent = true
		}
		return nil
	})
	if e != nil {
		return e
	}
	if e = s.append(id, "exit", strconv.Itoa(code)); e != nil {
		return e
	}
	if e = s.release(r); e != nil {
		return e
	}
	return wait
}
