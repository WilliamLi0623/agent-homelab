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
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/WilliamLi0623/agent-homelab/internal/resultcustody"
	"github.com/WilliamLi0623/agent-homelab/internal/runcontract"
)

const (
	maxLine  = 32 << 10
	maxTotal = 512 << 10
)

var ErrOutcomeUncertain = errors.New("launch outcome uncertain")
var errWorkerCancelled = errors.New("worker cancelled before launch")

type Command struct {
	Action, RunID, Worktree, Harness string
	ProtocolVersion                  int
	Request                          runcontract.Request
	Offset                           int64
	Size                             int
	Digest                           string
}

func ParseCommand(raw string) (Command, error) {
	if len(raw) > 8192 {
		return Command{}, runcontract.ErrInvalid
	}
	words, err := split(raw)
	if err != nil || len(words) == 0 {
		return Command{}, runcontract.ErrInvalid
	}
	c := Command{Action: words[0]}
	switch c.Action {
	case "start", "status", "tail", "cancel", "collect", "reconcile", "bundle":
	default:
		return c, runcontract.ErrInvalid
	}
	seen := map[string]bool{}
	for i := 1; i < len(words); i += 2 {
		if i+1 >= len(words) || seen[words[i]] {
			return c, runcontract.ErrInvalid
		}
		seen[words[i]] = true
		switch words[i] {
		case "--protocol-version":
			if words[i+1] != "1" {
				return c, runcontract.ErrInvalid
			}
			c.ProtocolVersion = runcontract.Version
		case "--run-id":
			if c.Action == "start" {
				return c, runcontract.ErrInvalid
			}
			c.RunID = words[i+1]
		case "--offset", "--size":
			if c.Action != "bundle" {
				return c, runcontract.ErrInvalid
			}
			n, e := strconv.ParseInt(words[i+1], 10, 64)
			if e != nil || n < 0 || strconv.FormatInt(n, 10) != words[i+1] {
				return c, runcontract.ErrInvalid
			}
			if words[i] == "--offset" {
				c.Offset = n
			} else {
				if n > maxLine {
					return c, runcontract.ErrInvalid
				}
				c.Size = int(n)
			}
		case "--sha256":
			if c.Action != "bundle" || !hashPattern.MatchString(words[i+1]) {
				return c, runcontract.ErrInvalid
			}
			c.Digest = words[i+1]
		case "--request":
			if c.Action != "start" {
				return c, runcontract.ErrInvalid
			}
			b, e := base64.RawURLEncoding.Strict().DecodeString(words[i+1])
			if e != nil {
				return c, runcontract.ErrInvalid
			}
			c.Request, e = runcontract.Decode(b)
			if e != nil {
				return c, e
			}
			c.RunID, c.Worktree, c.Harness = c.Request.RunID, c.Request.Worktree, c.Request.Harness
		default:
			return c, runcontract.ErrInvalid
		}
	}
	if c.ProtocolVersion != runcontract.Version || !runIDPattern.MatchString(c.RunID) || (c.Action == "start" && c.Request.Validate() != nil) {
		return c, runcontract.ErrInvalid
	}
	if c.Action == "bundle" && (!seen["--offset"] || c.Size < 1 || c.Offset > resultcustody.MaxBundleSize || c.Digest == "") {
		return c, runcontract.ErrInvalid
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
	Request                               runcontract.Request `json:"request"`
	RequestHash                           string              `json:"request_hash"`
	OutputBytes, OutputLines              uint64
	OutputTruncated                       bool
	Quiescent                             bool
	LiveProcesses                         int
	ProofPath                             string
	ID, Worktree, Harness, Session, State string
	Created                               time.Time
	Version                               uint64
	Branch, Base, Token, ProcessStart     string
	ResultCommit                          string `json:"result_commit,omitempty"`
	WorkerStarted, CancelRequested        bool
	CancelReceipt                         string
	ExitCode                              *int `json:"exit_code,omitempty"`
	ProcessGroup                          int  `json:"process_group,omitempty"`
}
type Store struct {
	host     string
	workerID int
	root     string
	roots    []string
	tmux     string
	binaries map[string]string
	mu       sync.Mutex
	now      func() time.Time
	// Test barriers run inside the spawn transaction; never deployment inputs.
	beforeSpawn func()
	afterSpawn  func()
}

func (s *Store) timeNow() time.Time {
	if s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func runDeadline(r record) time.Time {
	return r.Created.Add(time.Duration(r.Request.RuntimeSeconds) * time.Second)
}

func requestCancellation(r *record) {
	r.CancelRequested = true
	r.CancelReceipt = r.Request.CancellationReceipt()
	if !terminal(r.State) {
		r.State = "outcome_uncertain"
	}
}

func (s *Store) expireBudget(r *record) {
	if !terminal(r.State) && !s.timeNow().Before(runDeadline(*r)) {
		requestCancellation(r)
	}
}

func NewStore(root string, roots []string, tmux string, _ string) *Store {
	if tmux == "" {
		tmux = "tmux"
	}
	if absolute, err := filepath.Abs(root); err == nil {
		root = absolute
	}
	workerID, _ := strconv.Atoi(os.Getenv("HOMELAB_RUN_AGENT_WORKER_ID"))
	return &Store{host: os.Getenv("HOMELAB_RUN_AGENT_HOST"), workerID: workerID, root: root, roots: roots, tmux: tmux, binaries: map[string]string{"codex": "codex", "claude-code": "claude", "opencode": "opencode"}}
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

// Run state is admitted only at the supervisor's final hop. Earlier hops must
// create private directories and process-proof identity instead of importing
// those fields from the caller's ambient environment.
func selectedEnvironment(harness string, source []string, includeRunState bool) []string {
	wanted := map[string]bool{
		"PATH": true, "LANG": true, "TERM": true,
		"HOMELAB_RUN_AGENT_STATE": true, "HOMELAB_RUN_AGENT_ROOTS": true, "HOMELAB_RUN_AGENT_TMUX": true,
		// The worker independently rechecks these deployment pins against the
		// durable request. Carry only the exact names, never a caller namespace.
		"HOMELAB_RUN_AGENT_HOST": true, "HOMELAB_RUN_AGENT_WORKER_ID": true,
	}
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
	if includeRunState {
		for _, name := range []string{
			"HOME", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "OPENCODE_CONFIG_DIR",
			"CODEX_WORKSPACE", "HOMELAB_RUN_TOKEN", "HOMELAB_RUN_PROOF",
		} {
			wanted[name] = true
		}
	}
	// Even an empty selection must disable exec.Cmd's implicit inheritance.
	selected := make([]string, 0, len(source))
	for _, item := range source {
		name, _, ok := strings.Cut(item, "=")
		if ok && wanted[name] {
			selected = append(selected, item)
		}
	}
	return selected
}

// Helpers get only ordinary process/Git settings, never provider credentials.
// All names are exact: LC_ is not a safe namespace for arbitrary variables.
// Keep Git names explicit: GIT_CONFIG_PARAMETERS and GIT_CONFIG_VALUE_* can
// carry credentials even though their names do not look like secrets.
// Preserve the ordinary helper contract, including repository settings. Agent
// repository operations must use repositoryGit instead: these settings are not
// safe when crossing from a live worktree into a collection repository.
func helperEnvironment(source []string) []string {
	wanted := map[string]bool{
		"PATH": true, "HOME": true, "LANG": true, "LANGUAGE": true,
		"LC_ALL": true, "LC_CTYPE": true, "LC_COLLATE": true, "LC_MESSAGES": true,
		"LC_MONETARY": true, "LC_NUMERIC": true, "LC_TIME": true, "LC_PAPER": true,
		"LC_NAME": true, "LC_ADDRESS": true, "LC_TELEPHONE": true,
		"LC_MEASUREMENT": true, "LC_IDENTIFICATION": true,
		"TZ": true, "TMPDIR": true, "TERM": true, "XDG_CONFIG_HOME": true,
		"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_COMMON_DIR": true,
		"GIT_INDEX_FILE": true, "GIT_OBJECT_DIRECTORY": true,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": true, "GIT_CEILING_DIRECTORIES": true,
		"GIT_DISCOVERY_ACROSS_FILESYSTEM": true,
		"GIT_CONFIG_GLOBAL":               true, "GIT_CONFIG_SYSTEM": true, "GIT_CONFIG_NOSYSTEM": true,
		"GIT_ATTR_NOSYSTEM": true, "GIT_TERMINAL_PROMPT": true, "GIT_OPTIONAL_LOCKS": true,
	}
	// A non-nil empty slice prevents exec.Cmd from falling back to inheritance.
	selected := make([]string, 0, len(source))
	for _, item := range source {
		name, _, ok := strings.Cut(item, "=")
		if !ok || !wanted[name] {
			continue
		}
		// Defense in depth for future allowlist additions: deny secret-like
		// names case-insensitively, including compound names such as TOKEN_FILE.
		secret := false
		upper := strings.ToUpper(name)
		for _, marker := range []string{"TOKEN", "KEY", "PASSWORD", "SECRET", "CREDENTIAL", "AUTH"} {
			if strings.Contains(upper, marker) {
				secret = true
				break
			}
		}
		if !secret {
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
		if old.Request != r.Request || old.RequestHash != r.RequestHash {
			return errors.New("run request is immutable")
		}
		if old.Created != r.Created || (old.CancelRequested && !r.CancelRequested) ||
			(old.CancelReceipt != "" && old.CancelReceipt != r.CancelReceipt) {
			return errors.New("run deadline and cancellation are immutable")
		}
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

// Completion and local collection are not independent custody. The production
// release protocol remains fenced; retain every native worktree lease, including
// terminal failures/cancellation, until that protocol is independently accepted.
func (s *Store) release(r record) error { return nil }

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
	if env == nil {
		env = os.Environ()
	}
	return externalWithEnvironment(binary, helperEnvironment(env), args...)
}

// Repository Git keeps ordinary process/locale settings, but accepts no ambient
// Git controls, including config, discovery, object stores, refs and templates.
// Fixed config sources also prevent HOME/XDG_CONFIG_HOME from importing global
// repository settings. Local repository metadata remains a trusted input.
func repositoryGitEnvironment(source []string) []string {
	env := helperEnvironment(source)
	selected := make([]string, 0, len(env)+5)
	for _, item := range env {
		if !strings.HasPrefix(item, "GIT_") {
			selected = append(selected, item)
		}
	}
	return append(selected,
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
}

// An explicit git-dir prevents parent discovery, even when the requested
// worktree has no .git entry. Git resolves a linked worktree's .git file itself.
// Empty worktree denotes a bare scratch repository, never the caller's cwd.
func repositoryGit(gitDir, worktree string, args ...string) (string, error) {
	if !filepath.IsAbs(gitDir) || (worktree != "" && !filepath.IsAbs(worktree)) {
		return "", errors.New("absolute Git repository paths required")
	}
	prefix := []string{"--git-dir=" + gitDir}
	if worktree != "" {
		prefix = append(prefix, "--work-tree="+worktree, "-C", worktree)
	}
	return externalWithEnvironment("git", repositoryGitEnvironment(os.Environ()), append(prefix, args...)...)
}

func worktreeGit(worktree string, args ...string) (string, error) {
	return repositoryGit(filepath.Join(worktree, ".git"), worktree, args...)
}

// Repository Git and the selected-harness transport construct their own filters.
// Callers must supply an explicit environment; nil must never imply inheritance.
func externalWithEnvironment(binary string, env []string, args ...string) (string, error) {
	if env == nil {
		return "", errors.New("explicit subprocess environment required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = env
	w := &cappedOutput{}
	cmd.Stdout = w
	cmd.Stderr = w
	cmd.WaitDelay = time.Second
	e := cmd.Run()
	return w.b.String(), e
}
func (s *Store) Start(c Command) (record, error) {
	if c.ProtocolVersion != runcontract.Version || c.Request.Validate() != nil || c.RunID != c.Request.RunID || c.Worktree != c.Request.Worktree || c.Harness != c.Request.Harness || s.host != c.Request.Host || s.workerID != c.Request.WorkerID {
		return record{}, runcontract.ErrInvalid
	}
	if !runIDPattern.MatchString(c.RunID) {
		return record{}, errors.New("invalid run id")
	}
	work, e := ValidateWorktree(c.Worktree, s.roots)
	if e != nil {
		return record{}, e
	}
	var r record
	existing := false
	e = s.locked(func() error {
		if old, err := s.read(c.RunID); err == nil {
			if old.Request != c.Request || old.RequestHash != c.Request.Hash() || old.Worktree != work || old.Harness != c.Harness {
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
		branch, err := worktreeGit(work, "symbolic-ref", "HEAD")
		if err != nil || !branchPattern.MatchString(strings.TrimSpace(branch)) {
			return errors.New("worktree requires a branch")
		}
		base, err := worktreeGit(work, "rev-parse", "HEAD")
		if err != nil || !commitPattern.MatchString(strings.TrimSpace(base)) {
			return errors.New("invalid worktree base")
		}
		if work != c.Request.Worktree || strings.TrimSpace(base) != c.Request.Base {
			return errors.New("worktree base mismatch")
		}
		if _, err = s.objective(c.Request); err != nil {
			return err
		}
		token := make([]byte, 32)
		if _, err = rand.Read(token); err != nil {
			return err
		}
		r = record{Request: c.Request, RequestHash: c.Request.Hash(), ID: c.RunID, Worktree: work, Harness: c.Harness, Session: "hra-" + c.RunID, State: "starting", Created: s.timeNow(), Branch: strings.TrimSpace(branch), Base: strings.TrimSpace(base), Token: hex.EncodeToString(token)}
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
		return s.appendUnlocked(c.RunID, "started", false)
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
	env := append(selectedEnvironment(c.Harness, os.Environ(), false), "HOMELAB_RUN_AGENT_STATE="+s.root)
	_, launchErr := externalWithEnvironment(s.tmux, env, "-L", "hra-"+c.RunID, "new-session", "-d", "-s", r.Session, "-c", work, strings.Join(parts, " "))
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
		s.expireBudget(r)
		owned, e := ownedProcesses(*r)
		if e != nil {
			return e
		}
		r.LiveProcesses = len(owned)
		if !terminal(r.State) {
			bound, err := processAlive(processIdentity{PID: r.ProcessGroup, Start: r.ProcessStart})
			if err != nil {
				return err
			}
			if len(owned) > 0 && bound && r.WorkerStarted && !r.CancelRequested {
				r.State = "running"
			} else {
				r.State = "outcome_uncertain"
			}
		}
		return nil
	})
}
func (s *Store) Execute(c Command) (string, error) {
	if c.ProtocolVersion != runcontract.Version {
		return "", runcontract.ErrInvalid
	}
	if !runIDPattern.MatchString(c.RunID) {
		return "", errors.New("invalid run id")
	}
	if c.Action != "start" {
		r, err := s.read(c.RunID)
		if err != nil {
			return "", err
		}
		if validateBoundRecord(r) != nil {
			return "", runcontract.ErrInvalid
		}
	}
	switch c.Action {
	case "start":
		r, e := s.Start(c)
		return statusReply(r, e)
	case "status", "reconcile":
		r, e := s.reconcile(c.RunID)
		return statusReply(r, e)
	case "tail":
		events, e := s.readEvents(c.RunID)
		if e != nil {
			return "", e
		}
		var out strings.Builder
		for _, ev := range events {
			b, e := marshalPublic(ev)
			if e != nil {
				return "", e
			}
			out.Write(b)
			out.WriteByte('\n')
		}
		return out.String(), nil
	case "cancel":
		r, e := s.update(c.RunID, func(r *record) error { requestCancellation(r); return nil })
		if e != nil {
			return "", e
		}
		// Publication of the process handle and spawn are in the same transaction as cancellation.
		if !r.WorkerStarted && !terminal(r.State) {
			return statusReply(r, ErrOutcomeUncertain)
		}
		if e = quiesce(r); e != nil {
			return statusReply(r, ErrOutcomeUncertain)
		}
		r, e = s.update(c.RunID, func(r *record) error {
			r.State = "cancelled"
			r.Quiescent = true
			r.LiveProcesses = 0
			return nil
		})
		if e != nil {
			return "", e
		}
		if e = s.release(r); e != nil {
			return "", e
		}
		return statusReply(r, nil)
	case "collect":
		r, e := s.read(c.RunID)
		if e != nil {
			return "", e
		}
		if r.State != "finished" || r.ExitCode == nil || r.ResultCommit == "" || !r.Quiescent || r.LiveProcesses != 0 || validateBoundRecord(r) != nil {
			return "", errors.New("no completed result")
		}
		receipt, e := s.collectBundle(r)
		if e != nil {
			return "", e
		}
		events, e := s.readEvents(c.RunID)
		if e != nil {
			return "", e
		}
		return publicJSON(collection{
			Run: projectStatus(r), Events: events,
			Bundle: artifact{Path: r.ID + "/result.bundle", SHA256: receipt.SHA256, Size: receipt.Size},
		})
	case "bundle":
		return s.bundleChunk(c)
	}
	return "", errors.New("unsupported command")
}

// Resolve only the recorded branch after checking HEAD's exact symbolic target.
// A shared ancestor alone does not establish which branch produced a result.
func recordedBranchTip(r record) (string, error) {
	if !branchPattern.MatchString(r.Branch) || !commitPattern.MatchString(r.Base) {
		return "", errors.New("invalid recorded branch identity")
	}
	branch, err := worktreeGit(r.Worktree, "symbolic-ref", "--quiet", "--no-recurse", "HEAD")
	if err != nil || strings.TrimSpace(branch) != r.Branch {
		return "", errors.New("worktree HEAD does not name recorded branch")
	}
	tip, err := worktreeGit(r.Worktree, "rev-parse", "--verify", r.Branch+"^{commit}")
	tip = strings.TrimSpace(tip)
	if err != nil || !commitPattern.MatchString(tip) {
		return "", errors.New("recorded branch tip unresolved")
	}
	if _, err := worktreeGit(r.Worktree, "merge-base", "--is-ancestor", r.Base, tip); err != nil {
		return "", errors.New("result does not descend from recorded base")
	}
	return tip, nil
}

// Recheck provenance before creating any artifact. The isolated ref store pins
// the verified immutable result without changing the live worktree's refs.
func (s *Store) resultBundle(r record, bundle string) error {
	tip, e := recordedBranchTip(r)
	if e != nil {
		return e
	}
	if tip != r.ResultCommit {
		return errors.New("recorded branch no longer matches completed result")
	}
	scratch, e := os.MkdirTemp(s.runDir(r.ID), "collect-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(scratch)
	// Do not import host templates (configuration, refs or hooks) into scratch.
	// W1 accepts SHA-1 and SHA-256 commits. The isolated ref store must use
	// the recorded base's format to resolve the source objects.
	format := "sha1"
	if len(r.Base) == 64 {
		format = "sha256"
	}
	if _, e = repositoryGit(scratch, "", "init", "--bare", "--quiet", "--template=", "--object-format="+format, scratch); e != nil {
		return e
	}
	objects, e := worktreeGit(r.Worktree, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if e != nil {
		return e
	}
	if e = os.WriteFile(filepath.Join(scratch, "objects", "info", "alternates"), []byte(strings.TrimSpace(objects)+"\n"), 0600); e != nil {
		return e
	}
	if _, e = repositoryGit(scratch, "", "update-ref", r.Branch, r.ResultCommit); e != nil {
		return e
	}
	if _, e = repositoryGit(scratch, "", "merge-base", "--is-ancestor", r.Base, r.ResultCommit); e != nil {
		return errors.New("result does not descend from recorded base")
	}
	return writeBoundedBundle(scratch, bundle, r.Branch)
}

// Linux process identities are bound to /proc start ticks; run tokens survive setsid and reparenting.
type processIdentity struct {
	PID    int
	Parent int
	Start  string
}

func processInfo(pid int) (processIdentity, int, byte, error) {
	for attempt := 0; ; attempt++ {
		b, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		// An already opened proc file can return ESRCH as its task exits.
		// Reopen it for fresh evidence; persistent read errors stay uncertain.
		if errors.Is(e, syscall.ESRCH) && attempt < 2 {
			time.Sleep(time.Millisecond)
			continue
		}
		if e != nil {
			return processIdentity{}, 0, 0, e
		}
		return parseProcessInfo(b, pid)
	}
}

func parseProcessInfo(b []byte, pid int) (processIdentity, int, byte, error) {
	i := strings.LastIndex(string(b), ") ")
	if i < 0 {
		return processIdentity{}, 0, 0, errors.New("invalid stat")
	}
	fields := strings.Fields(string(b[i+2:]))
	if len(fields) < 20 || len(fields[0]) != 1 || !strings.ContainsRune("RSDTtZXxKWPI", rune(fields[0][0])) {
		return processIdentity{}, 0, 0, errors.New("short stat")
	}
	group, e := strconv.Atoi(fields[2])
	parent, pe := strconv.Atoi(fields[1])
	_, se := strconv.ParseUint(fields[19], 10, 64)
	if pe != nil || parent < 0 || se != nil {
		return processIdentity{}, 0, 0, errors.New("invalid process identity")
	}
	return processIdentity{PID: pid, Parent: parent, Start: fields[19]}, group, fields[0][0], e
}

func processEnvironment(p processIdentity, readFile func(string) ([]byte, error), readInfo func(int) (processIdentity, int, byte, error)) ([]byte, error) {
	// An opened environ file can return ESRCH during exit. Retry only this
	// observation, with fresh identity evidence before each retry. ESRCH alone
	// never proves absence, nor does a zombie leader with potentially live tasks.
	// Callbacks allow fault injection; production supplies os.ReadFile/processInfo.
	for attempt := 0; ; attempt++ {
		b, err := readFile(fmt.Sprintf("/proc/%d/environ", p.PID))
		if !errors.Is(err, syscall.ESRCH) {
			return b, err
		}
		current, _, _, statErr := readInfo(p.PID)
		if errors.Is(statErr, os.ErrNotExist) || (statErr == nil && current.Start != p.Start) {
			return nil, nil // The observed identity is gone, not merely unreadable.
		}
		if statErr != nil {
			// Do not let the caller's optional-environment permission handling
			// swallow an incomplete identity observation.
			return nil, ErrOutcomeUncertain
		}
		if attempt == 2 {
			return nil, err
		}
		time.Sleep(time.Millisecond)
	}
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
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		all[pid] = p
	}
	leader, hasLeader := all[r.ProcessGroup]
	boundLeader := hasLeader && r.ProcessStart != "" && leader.Start == r.ProcessStart
	for _, ent := range entries {
		pid, e := strconv.Atoi(ent.Name())
		if e != nil {
			continue
		}
		p, g, _, e := processInfo(pid)
		if e != nil {
			if errors.Is(e, os.ErrNotExist) {
				continue
			}
			return nil, e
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
			b, e := processEnvironment(p, os.ReadFile, processInfo)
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
			alive, err := processAlive(p)
			if err != nil {
				return nil, err
			}
			if alive {
				out = append(out, p)
			}
		}
	}
	return out, nil
}
func quiesce(r record) error {
	// A never-spawned worker may already have acknowledged cancellation. Every
	// spawned worker needs the supervisor's bound child-exhaustion proof; neither
	// a previous flag nor an empty /proc scan substitutes for that proof.
	if !r.WorkerStarted && r.Quiescent {
		ps, err := ownedProcesses(r)
		if err != nil || len(ps) != 0 {
			return ErrOutcomeUncertain
		}
		return nil
	}
	if r.ProcessGroup <= 0 || r.ProcessStart == "" {
		return ErrOutcomeUncertain
	}
	deadline := time.Now().Add(3 * time.Second)
	empty := false
	for time.Now().Before(deadline) {
		ps, err := ownedProcesses(r)
		if err != nil {
			return err
		}
		for _, p := range ps {
			// Killing the subreaper would destroy our last discovery link to
			// detached, environment-free children. Kill the harness/descendants
			// and let the supervisor finish its authoritative cleanup instead.
			if p.PID != r.ProcessGroup {
				if err := killIdentity(p); err != nil {
					return err
				}
			}
		}
		alive, err := processAlive(processIdentity{PID: r.ProcessGroup, Start: r.ProcessStart})
		if err != nil {
			return err
		}
		if !alive {
			proof, err := readBounded(r.ProofPath, 256)
			if err != nil || string(proof) != r.ProcessStart {
				return ErrOutcomeUncertain
			}
			if len(ps) == 0 {
				if empty {
					return nil
				}
				empty = true
			} else {
				empty = false
			}
		} else {
			empty = false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return ErrOutcomeUncertain
}
func killIdentity(p processIdentity) error { return signalIdentity(p, syscall.SIGKILL) }
func processGroupExists(group int) bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return true // Incomplete evidence cannot prove absence.
	}
	for _, ent := range entries {
		pid, err := strconv.Atoi(ent.Name())
		if err != nil {
			continue
		}
		p, g, _, e := processInfo(pid)
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			return true
		}
		if e == nil && g == group {
			alive, err := processAlive(p)
			if err != nil || alive {
				return true
			}
		}
	}
	return false
}

func (s *Store) Worker(id, harness, worktree string) (result error) {
	initial, err := s.read(id)
	if err != nil {
		return err
	}
	if validateBoundRecord(initial) != nil || initial.Request.Host != s.host || initial.Request.WorkerID != s.workerID || initial.Harness != harness || initial.Worktree != worktree {
		return runcontract.ErrInvalid
	}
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
						r.LiveProcesses = 0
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
		s.expireBudget(&r)
		if r.CancelRequested && !r.WorkerStarted && !terminal(r.State) {
			r.State = "cancelled"
			r.Quiescent = true
			r.LiveProcesses = 0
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
	env, e := s.runEnvironment(id, canonical, selectedEnvironment(harness, os.Environ(), false))
	if e != nil {
		return e
	}
	prompt, e := s.objective(initial.Request)
	if e != nil {
		return e
	}
	args := map[string][]string{"codex": {"exec", "--json", "--", prompt}, "claude-code": {"-p", "--output-format", "stream-json", "--verbose", "--", prompt}, "opencode": {"run", "--format", "json", "--", prompt}}[harness]
	if _, e := exec.LookPath(binary); e != nil {
		return e
	}
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	supervisorArgs := append([]string{"__supervisor", binary,
		strconv.FormatInt(runDeadline(initial).UnixNano(), 10),
		strconv.FormatInt(initial.Request.FileSizeBytes, 10)}, args...)
	cmd := exec.Command(exe, supervisorArgs...)
	cmd.Env = make([]string, 0, len(env)+2)
	cmd.Dir = canonical
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	sink := &lineSink{s: s, id: id}
	cmd.Stdout = sink
	cmd.Stderr = sink
	// The supervisor may not invoke the harness until its identity is durable.
	admissionRead, admissionWrite, e := os.Pipe()
	if e != nil {
		return e
	}
	defer admissionRead.Close()
	defer admissionWrite.Close()
	cmd.ExtraFiles = []*os.File{admissionRead}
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
		if validateBoundRecord(r) != nil || r.Request != initial.Request {
			return runcontract.ErrInvalid
		}
		head, err := worktreeGit(canonical, "rev-parse", "HEAD")
		checkedPrompt, objectiveErr := s.objective(r.Request)
		if err != nil || strings.TrimSpace(head) != r.Base || objectiveErr != nil || checkedPrompt != prompt {
			return errors.New("execution input changed before launch")
		}
		if r.Harness != harness || r.Worktree != canonical {
			return errors.New("worker identity conflict")
		}
		s.expireBudget(&r)
		if r.CancelRequested && !r.WorkerStarted && !terminal(r.State) {
			r.State = "cancelled"
			r.Quiescent = true
			r.LiveProcesses = 0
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
		// Durable admission intent closes the crash-before-handle window.
		// A later worker cannot replay even if no PID was ever published.
		r.WorkerStarted = true
		r.State = "outcome_uncertain"
		if e = s.writeUnlocked(r); e != nil {
			return e
		}
		r.Version++
		if s.beforeSpawn != nil {
			s.beforeSpawn()
		}
		if e = cmd.Start(); e != nil {
			r.State = "failed"
			r.Quiescent = true
			r.LiveProcesses = 0
			if we := s.writeUnlocked(r); we != nil {
				return we
			}
			return e
		}
		spawned = true
		if s.afterSpawn != nil {
			s.afterSpawn()
		}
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
		if _, e = admissionWrite.Write([]byte{1}); e != nil {
			return e
		}
		_ = admissionWrite.Close()
		_ = admissionRead.Close()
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
	case <-time.After(runDeadline(r).Sub(s.timeNow())):
		r, e = s.update(id, func(r *record) error { requestCancellation(r); return nil })
		if e != nil {
			return e
		}
		if e = quiesce(r); e != nil {
			return e
		}
		wait = <-waited
		// The supervisor proved child exhaustion before exiting.
		r.Quiescent = true
	}
	// Another cancel caller may already have proved quiescence.
	if latest, err := s.read(id); err == nil && latest.Quiescent {
		r.Quiescent = true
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
	// Verify the recorded branch after quiescence, then persist its tip in the
	// completion transaction before releasing the lease. Errors leave it uncertain.
	r, e = s.update(id, func(r *record) error {
		s.expireBudget(r)
		r.ExitCode = &code
		if r.CancelRequested {
			r.State = "cancelled"
			r.Quiescent = true
			r.LiveProcesses = 0
		} else {
			tip, err := recordedBranchTip(*r)
			if err != nil {
				return err
			}
			r.ResultCommit = tip
			r.State = "finished"
			r.Quiescent = true
			r.LiveProcesses = 0
		}
		return nil
	})
	if e != nil {
		return e
	}
	if e = s.append(id, "exit"); e != nil {
		return e
	}
	if e = s.release(r); e != nil {
		return e
	}
	return wait
}

func validateBoundRecord(r record) error {
	if r.Request.Validate() != nil || r.RequestHash != r.Request.Hash() || r.ID != r.Request.RunID || r.Worktree != r.Request.Worktree || r.Harness != r.Request.Harness || r.Base != r.Request.Base {
		return runcontract.ErrInvalid
	}
	if (r.CancelRequested && r.CancelReceipt != r.Request.CancellationReceipt()) ||
		(!r.CancelRequested && r.CancelReceipt != "") {
		return runcontract.ErrInvalid
	}
	return nil
}

// The objective is a bounded regular file inside the exact canonical worktree.
// Its bytes become the harness prompt; text is never copied to public telemetry.
func (s *Store) objective(r runcontract.Request) (string, error) {
	canonical, err := ValidateWorktree(r.Worktree, s.roots)
	if err != nil || canonical != r.Worktree {
		return "", runcontract.ErrInvalid
	}
	p := filepath.Join(canonical, r.ObjectiveFile)
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil || resolved != p {
		return "", runcontract.ErrInvalid
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return "", runcontract.ErrInvalid
	}
	b, err := readBounded(p, runcontract.MaxObjective)
	if err != nil || len(bytes.TrimSpace(b)) == 0 || !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return "", runcontract.ErrInvalid
	}
	h := sha256.Sum256(b)
	if hex.EncodeToString(h[:]) != r.ObjectiveSHA256 {
		return "", runcontract.ErrInvalid
	}
	return string(b), nil
}
