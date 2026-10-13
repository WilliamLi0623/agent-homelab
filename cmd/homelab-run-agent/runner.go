package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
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
	ID, Worktree, Harness, Session, State string
	Created                               time.Time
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
	if absolute, err := filepath.Abs(root); err == nil { root = absolute }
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
func (s *Store) read(id string) (record, error) {
	var r record
	b, e := os.ReadFile(s.recordPath(id))
	if e != nil {
		return r, e
	}
	e = json.Unmarshal(b, &r)
	return r, e
}
func (s *Store) write(r record) error {
	b, e := json.Marshal(r)
	if e != nil {
		return e
	}
	tmp := s.recordPath(r.ID) + ".tmp"
	if e = os.WriteFile(tmp, b, 0600); e != nil {
		return e
	}
	return os.Rename(tmp, s.recordPath(r.ID))
}
func (s *Store) append(id, typ, text string) error {
	p := filepath.Join(s.runDir(id), "events.ndjson")
	prior, readErr := os.ReadFile(p)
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
func (s *Store) Start(c Command) (record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := s.runDir(c.RunID)
	if r, e := s.read(c.RunID); e == nil {
		return r, nil
	}
	work, e := ValidateWorktree(c.Worktree, s.roots)
	if e != nil {
		return record{}, e
	}
	if e = os.MkdirAll(dir, 0700); e != nil {
		return record{}, e
	}
	lock := filepath.Join(dir, "writer.lock")
	lf, e := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return record{}, errors.New("run lock exists")
	}
	defer lf.Close()
	r := record{ID: c.RunID, Worktree: work, Harness: c.Harness, Session: "hra-" + c.RunID, State: "starting", Created: time.Now().UTC()}
	if e = s.write(r); e != nil {
		return record{}, e
	}
	_ = s.append(c.RunID, "started", "")
	exe, e := os.Executable()
	if e != nil {
		return record{}, e
	}
	commandParts := []string{exe, "__worker", c.RunID, c.Harness, work}
	for i := range commandParts {
		commandParts[i] = shellQuote(commandParts[i])
	}
	command := strings.Join(commandParts, " ")
	args := []string{"-L", "hra-" + c.RunID, "new-session", "-d", "-s", r.Session, "-c", work, command}
	tmuxCmd := exec.Command(s.tmux, args...)
	tmuxCmd.Env = selectedEnvironment(c.Harness)
	tmuxCmd.Env = append(tmuxCmd.Env, "HOMELAB_RUN_AGENT_STATE="+s.root)
	if out, e := tmuxCmd.CombinedOutput(); e != nil {
		r.State = "failed"
		_ = s.write(r)
		return r, fmt.Errorf("tmux start failed: %s", boundLine(string(out), 1024))
	}
	// The tmux worker can finish before new-session returns. Preserve its durable
	// completion record instead of racing it with a stale running update.
	if latest, readErr := s.read(c.RunID); readErr == nil && latest.State == "starting" {
		latest.State = "running"
		if e = s.write(latest); e != nil {
			return record{}, e
		}
		r = latest
	} else if readErr == nil {
		r = latest
	}
	return r, nil
}
func (s *Store) Execute(c Command) (string, error) {
	switch c.Action {
	case "start":
		r, e := s.Start(c)
		if e != nil {
			return "", e
		}
		return jsonString(r), nil
	case "status", "reconcile":
		r, e := s.read(c.RunID)
		if e != nil {
			return "", e
		}
		return jsonString(r), nil
	case "tail":
		b, e := os.ReadFile(filepath.Join(s.runDir(c.RunID), "events.ndjson"))
		return string(b), e
	case "cancel":
		r, e := s.read(c.RunID)
		if e != nil {
			return "", e
		}
		if r.State == "finished" || r.State == "cancelled" {
			return jsonString(r), nil
		}
		if r.State != "running" && r.State != "starting" {
			return "", errors.New("run state does not permit cancellation")
		}
		if r.ProcessGroup > 0 {
			_ = syscall.Kill(-r.ProcessGroup, syscall.SIGTERM)
			deadline := time.Now().Add(2 * time.Second)
			for processGroupExists(r.ProcessGroup) && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if processGroupExists(r.ProcessGroup) {
				_ = syscall.Kill(-r.ProcessGroup, syscall.SIGKILL)
			}
			deadline = time.Now().Add(time.Second)
			for processGroupExists(r.ProcessGroup) && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if processGroupExists(r.ProcessGroup) {
				return "", errors.New("run process group remains after cancellation")
			}
		}
		if _, e = exec.Command(s.tmux, "-L", "hra-"+c.RunID, "kill-session", "-t", r.Session).CombinedOutput(); e != nil {
			return "", e
		}
		_, _ = exec.Command(s.tmux, "-L", "hra-"+c.RunID, "kill-server").CombinedOutput()
		r.State = "cancelled"
		_ = s.write(r)
		return jsonString(r), nil
	case "collect":
		r, e := s.read(c.RunID)
		if e != nil {
			return "", e
		}
		if r.State != "finished" || r.ExitCode == nil {
			return "", errors.New("run has no completed result")
		}
		bundle := filepath.Join(s.runDir(c.RunID), "result.bundle")
		branch, e := exec.Command("git", "-C", r.Worktree, "branch", "--show-current").Output()
		if e != nil || strings.TrimSpace(string(branch)) == "" {
			return "", errors.New("run worktree has no current branch")
		}
		if out, e := exec.Command("git", "-C", r.Worktree, "bundle", "create", bundle, strings.TrimSpace(string(branch))).CombinedOutput(); e != nil {
			return "", fmt.Errorf("bundle creation failed: %s", boundLine(string(out), 512))
		}
		return bundle, nil
	}
	return "", errors.New("unsupported command")
}
func jsonString(v any) string { b, _ := json.Marshal(v); return string(b) }

func processGroupExists(group int) bool {
	return syscall.Kill(-group, 0) == nil || errors.Is(syscall.Kill(-group, 0), syscall.EPERM)
}

// Worker is the only tmux command; all caller strings have already been reduced to validated fields.
func (s *Store) Worker(id, harness, worktree string) error {
	binary, ok := s.binaries[harness]
	if !ok {
		return errors.New("unknown harness")
	}
	env, e := s.runEnvironment(id, worktree, nil)
	if e != nil {
		return e
	}
	prompt := "Inspect the current worktree and complete the task described by its instructions. Make the needed changes, run relevant checks, and report the result."
	args := map[string][]string{"codex": {"exec", "--json", prompt}, "claude-code": {"-p", "--output-format", "stream-json", "--verbose", prompt}, "opencode": {"run", "--format", "json", prompt}}[harness]
	cmd := exec.Command(binary, args...)
	cmd.Dir = worktree
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Env = append(cmd.Env, selectedEnvironment(harness)...)
	pipe, e := cmd.StdoutPipe()
	if e != nil {
		return e
	}
	cmd.Stderr = cmd.Stdout
	if e = cmd.Start(); e != nil {
		return e
	}
	if r, re := s.read(id); re == nil {
		r.ProcessGroup = cmd.Process.Pid
		_ = s.write(r)
	}
	reader := bufio.NewReaderSize(pipe, 16<<10)
	for {
		var line strings.Builder
		truncated := false
		for {
			fragment, readErr := reader.ReadSlice('\n')
			if line.Len() < maxLine {
				keep := maxLine - line.Len()
				if len(fragment) > keep {
					fragment = fragment[:keep]
					truncated = true
				}
				_, _ = line.Write(fragment)
			} else if len(fragment) > 0 {
				truncated = true
			}
			if readErr == bufio.ErrBufferFull {
				continue
			}
			if line.Len() > 0 {
				value := strings.TrimSuffix(line.String(), "\n")
				if truncated {
					value = boundLine(value, maxLine-len("[TRUNCATED]")) + "[TRUNCATED]"
				}
				_ = s.append(id, "output", value)
			}
			if readErr != nil {
				break
			}
			break
		}
		if _, err := reader.Peek(1); err != nil {
			break
		}
	}
	wait := cmd.Wait()
	r, re := s.read(id)
	if re == nil {
		code := 0
		if wait != nil {
			code = 1
			var ee *exec.ExitError
			if errors.As(wait, &ee) {
				code = ee.ExitCode()
			}
		}
		r.ExitCode = &code
		if r.State != "cancelled" {
			r.State = "finished"
		}
		_ = s.write(r)
		_ = s.append(id, "exit", strconv.Itoa(code))
	}
	// Each run owns a private tmux server because its environment contains only
	// that harness's credentials. Stop the server when the harness finishes.
	_, _ = exec.Command(s.tmux, "-L", "hra-"+id, "kill-server").CombinedOutput()
	return wait
}
