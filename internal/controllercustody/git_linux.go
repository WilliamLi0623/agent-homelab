//go:build linux

package controllercustody

import (
	"bytes"
	"context"
	"errors"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

func trustedGit(binary string) bool {
	if !filepath.IsAbs(binary) || filepath.Clean(binary) != binary {
		return false
	}
	st, err := os.Stat(binary)
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0111 != 0
}

type limitedOutput struct {
	mu       sync.Mutex
	b        bytes.Buffer
	overflow bool
	cancel   context.CancelFunc
}

func (w *limitedOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.b.Len()+len(p) > 64<<10 {
		w.overflow = true
		w.cancel()
		return len(p), nil
	}
	return w.b.Write(p)
}
type gitExitError struct {
	code   int
	stdout string
	stderr string
}

func (e *gitExitError) Error() string { return ErrCustody.Error() }
func (e *gitExitError) Unwrap() error { return ErrCustody }

func isOSErrorText(lower string) bool {
	for _, needle := range []string{
		"no space left",
		"input/output error",
		"out of memory",
		"cannot allocate memory",
		"too many open files",
		"permission denied",
		"read-only file system",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func isUnbundleContentRejection(err error) bool {
	var exitErr *gitExitError
	if !errors.As(err, &exitErr) || strings.TrimSpace(exitErr.stderr) == "" {
		return false
	}
	lower := strings.ToLower(exitErr.stderr)
	if isOSErrorText(lower) {
		return false
	}
	for _, needle := range []string{
		"failed to apply delta",
		"unresolved deltas left after unpacking",
		"pack has bad object",
		"did not receive expected object",
		"sha1 collision",
		"bad object",
		"corrupt",
		"delta offset",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func isUpdateRefMissingObject(err error) bool {
	var exitErr *gitExitError
	if !errors.As(err, &exitErr) || strings.TrimSpace(exitErr.stderr) == "" {
		return false
	}
	lower := strings.ToLower(exitErr.stderr)
	if isOSErrorText(lower) {
		return false
	}
	for _, needle := range []string{
		"not a valid sha1",
		"not a valid object name",
		"with nonexistent object",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func isNotAncestorRejection(err error) bool {
	var exitErr *gitExitError
	return errors.As(err, &exitErr) && exitErr.code == 1 && exitErr.stdout == "" && exitErr.stderr == ""
}

func isFsckContentRejection(err error) bool {
	var exitErr *gitExitError
	if !errors.As(err, &exitErr) || exitErr.code <= 0 || exitErr.code >= 128 {
		return false
	}
	combined := strings.TrimSpace(exitErr.stdout + exitErr.stderr)
	if combined == "" {
		return false
	}
	return !isOSErrorText(strings.ToLower(combined))
}

func (s *Store) git(ctx context.Context, dir *os.File, repo string, args ...string) (string, error) {
	return s.gitWithInput(ctx, dir, repo, nil, args...)
}

func (s *Store) gitWithInput(ctx context.Context, dir *os.File, repo string, stdin io.Reader, args ...string) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	prefix := []string{"-c", "protocol.allow=never", "-c", "core.hooksPath=/dev/null", "-c", "core.useReplaceRefs=false", "-c", "pack.threads=1", "-c", "pack.windowMemory=16m", "-c", "core.deltaBaseCacheLimit=16m", "-c", "core.packedGitLimit=64m", "-c", "pack.writeReverseIndex=false", "--git-dir=" + repo}
	command := exec.CommandContext(ctx, s.gitBinary, append(prefix, args...)...)
	command.Dir = "/proc/self/fd/" + strconv.FormatUint(uint64(dir.Fd()), 10)
	command.ExtraFiles = []*os.File{dir}
	command.Stdin = stdin
	command.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C", "HOME=/proc/self/fd/3", "XDG_CONFIG_HOME=/proc/self/fd/3", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_ATTR_NOSYSTEM=1"}
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		if command.Process == nil {
			return os.ErrProcessDone
		}
		return unix.Kill(-command.Process.Pid, unix.SIGKILL)
	}
	command.WaitDelay = 500 * time.Millisecond
	stdout := &limitedOutput{cancel: cancel}
	stderr := &limitedOutput{cancel: cancel}
	command.Stdout = stdout
	command.Stderr = stderr
	err := command.Run()
	if command.Process != nil {
		_ = unix.Kill(-command.Process.Pid, unix.SIGKILL)
	}
	if err != nil || stdout.overflow || stderr.overflow {
		if ctx.Err() == nil && !stdout.overflow && !stderr.overflow {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && exitErr.Exited() && exitErr.ExitCode() > 0 {
				return "", &gitExitError{code: exitErr.ExitCode(), stdout: stdout.b.String(), stderr: stderr.b.String()}
			}
		}
		return "", ErrCustody
	}
	return stdout.b.String(), nil
}
func bareConfig(format string) string {
	version := "0"
	extra := ""
	if format == "sha256" {
		version = "1"
		extra = "[extensions]\n\tobjectformat = sha256\n"
	}
	return "[core]\n\trepositoryformatversion = " + version + "\n\tfilemode = true\n\tbare = true\n" + extra
}
func (s *Store) createBare(parent *os.File, name string, a workerprotocol.Artifact) error {
	if unix.Mkdirat(int(parent.Fd()), name, 0700) != nil {
		return ErrCustody
	}
	dir, err := openDirAt(parent, name, s.owner)
	if err != nil {
		return ErrCustody
	}
	defer dir.Close()
	for _, entry := range []struct{ name, data string }{{"HEAD", "ref: " + a.Ref + "\n"}, {"config", bareConfig(a.ObjectFormat)}} {
		f, e := openFileAt(dir, entry.name, s.owner, true)
		if e != nil {
			return ErrCustody
		}
		_, e = f.WriteString(entry.data)
		ce := f.Close()
		if e != nil || ce != nil {
			return ErrCustody
		}
	}
	for _, entry := range []string{"objects", "refs"} {
		if unix.Mkdirat(int(dir.Fd()), entry, 0700) != nil {
			return ErrCustody
		}
	}
	objects, err := openDirAt(dir, "objects", s.owner)
	if err != nil {
		return ErrCustody
	}
	defer objects.Close()
	for _, entry := range []string{"info", "pack"} {
		if unix.Mkdirat(int(objects.Fd()), entry, 0700) != nil {
			return ErrCustody
		}
	}
	refs, err := openDirAt(dir, "refs", s.owner)
	if err != nil {
		return ErrCustody
	}
	defer refs.Close()
	if unix.Mkdirat(int(refs.Fd()), "heads", 0700) != nil {
		return ErrCustody
	}
	return nil
}
func (s *Store) bareShape(parent *os.File, name string, a workerprotocol.Artifact) error {
	dir, err := openDirAt(parent, name, s.owner)
	if err != nil {
		return ErrCustody
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil || len(entries) != 4 {
		return ErrCustody
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "HEAD", "config", "objects", "refs":
		default:
			return ErrCustody
		}
	}
	config, err := readAt(dir, "config", s.owner, 4096)
	if err != nil || string(config) != bareConfig(a.ObjectFormat) {
		return ErrCustody
	}
	head, err := readAt(dir, "HEAD", s.owner, 4096)
	if err != nil || string(head) != "ref: "+a.Ref+"\n" {
		return ErrCustody
	}
	objects, err := openDirAt(dir, "objects", s.owner)
	if err != nil {
		return ErrCustody
	}
	defer objects.Close()
	entries, err = objects.ReadDir(-1)
	if err != nil {
		return ErrCustody
	}
	for _, entry := range entries {
		if !entry.IsDir() || (entry.Name() != "info" && entry.Name() != "pack" && !exactHex(entry.Name(), 2)) {
			return ErrCustody
		}
		if exactHex(entry.Name(), 2) {
			loose, e := openDirAt(objects, entry.Name(), s.owner)
			if e != nil {
				return ErrCustody
			}
			files, e := loose.ReadDir(-1)
			loose.Close()
			if e != nil {
				return ErrCustody
			}
			for _, file := range files {
				if file.IsDir() || !exactHex(file.Name(), len(a.Result)-2) {
					return ErrCustody
				}
			}
		}
	}
	pack, err := openDirAt(objects, "pack", s.owner)
	if err != nil {
		return ErrCustody
	}
	files, err := pack.ReadDir(-1)
	pack.Close()
	if err != nil {
		return ErrCustody
	}
	pairs := make(map[string]uint8)
	for _, file := range files {
		name := file.Name()
		ext := filepath.Ext(name)
		stem := strings.TrimSuffix(name, ext)
		if file.IsDir() || !strings.HasPrefix(stem, "pack-") || !exactHex(strings.TrimPrefix(stem, "pack-"), len(a.Result)) {
			return ErrCustody
		}
		switch ext {
		case ".pack":
			pairs[stem] |= 1
		case ".idx":
			pairs[stem] |= 2
		default:
			// Promisor/keep/reverse-index/temporary files are not this format.
			return ErrCustody
		}
	}
	for _, pair := range pairs {
		if pair != 3 {
			return ErrCustody
		}
	}
	info, err := openDirAt(objects, "info", s.owner)
	if err != nil {
		return ErrCustody
	}
	defer info.Close()
	entries, err = info.ReadDir(-1)
	if err != nil || len(entries) != 0 {
		return ErrCustody
	}
	refs, err := openDirAt(dir, "refs", s.owner)
	if err != nil {
		return ErrCustody
	}
	defer refs.Close()
	return s.exactRefTree(refs, strings.Split(strings.TrimPrefix(a.Ref, "refs/"), "/"))
}

func (s *Store) exactRefTree(dir *os.File, parts []string) error {
	entries, err := dir.ReadDir(-1)
	if err != nil || len(entries) != 1 || len(parts) == 0 || entries[0].Name() != parts[0] {
		return ErrCustody
	}
	if len(parts) == 1 {
		if entries[0].IsDir() {
			return ErrCustody
		}
		return nil
	}
	next, err := openDirAt(dir, parts[0], s.owner)
	if err != nil {
		return ErrCustody
	}
	defer next.Close()
	return s.exactRefTree(next, parts[1:])
}
func (s *Store) importBare(ctx context.Context, dir *os.File, name, bundle string, a workerprotocol.Artifact) error {
	if s.createBare(dir, name, a) != nil {
		return ErrCustody
	}
	if _, err := s.git(ctx, dir, name, "bundle", "verify", bundle); err != nil {
		return ErrCustody
	}
	if _, err := s.git(ctx, dir, name, "bundle", "unbundle", bundle); err != nil {
		if isUnbundleContentRejection(err) {
			return ErrResultInvalid
		}
		return ErrCustody
	}
	if _, err := s.git(ctx, dir, name, "update-ref", a.Ref, a.Result); err != nil {
		if isUpdateRefMissingObject(err) {
			return ErrResultInvalid
		}
		return ErrCustody
	}
	repo, err := openDirAt(dir, name, s.owner)
	if err != nil {
		return ErrCustody
	}
	err = s.checkBareTree(repo, name, true, false)
	repo.Close()
	if err != nil {
		return ErrCustody
	}
	return s.verifyBare(ctx, dir, name, bundle, a, true)
}
func (s *Store) verifyBare(ctx context.Context, dir *os.File, name, bundle string, a workerprotocol.Artifact, classifyInvalid bool) error {
	if s.bareShape(dir, name, a) != nil {
		return ErrCustody
	}
	repo, err := openDirAt(dir, name, s.owner)
	if err != nil {
		return ErrCustody
	}
	err = s.checkBareTree(repo, name, false, false)
	repo.Close()
	if err != nil {
		return ErrCustody
	}
	if _, err := s.git(ctx, dir, name, "bundle", "verify", bundle); err != nil {
		return ErrCustody
	}
	out, err := s.gitWithInput(ctx, dir, name, strings.NewReader(a.Base+"\n"+a.Result+"\n"), "cat-file", "--batch-check=%(objecttype)")
	if err != nil {
		return ErrCustody
	}
	if out != "commit\ncommit\n" {
		if classifyInvalid {
			return ErrResultInvalid
		}
		return ErrCustody
	}
	for _, args := range [][]string{{"cat-file", "-e", a.Base + "^{commit}"}, {"cat-file", "-e", a.Result + "^{commit}"}} {
		if _, err := s.git(ctx, dir, name, args...); err != nil {
			return ErrCustody
		}
	}
	if _, err := s.git(ctx, dir, name, "fsck", "--full", "--strict", "--no-reflogs", a.Base, a.Result); err != nil {
		if classifyInvalid && isFsckContentRejection(err) {
			return ErrResultInvalid
		}
		return ErrCustody
	}
	if _, err := s.git(ctx, dir, name, "merge-base", "--is-ancestor", a.Base, a.Result); err != nil {
		if classifyInvalid && isNotAncestorRejection(err) {
			return ErrResultInvalid
		}
		return ErrCustody
	}
	refs, err := s.git(ctx, dir, name, "for-each-ref", "--format=%(objectname) %(refname)")
	if err != nil || refs != a.Result+" "+a.Ref+"\n" {
		return ErrCustody
	}
	for _, commit := range []string{a.Base, a.Result} {
		kind, err := s.git(ctx, dir, name, "cat-file", "-t", commit)
		if err != nil || kind != "commit\n" {
			return ErrCustody
		}
	}
	return nil
}

// VerifyBundle imports into an empty private bare repository and validates only
// local bytes. Its transient scratch is separate from durable Store evidence.
func VerifyBundle(ctx context.Context, gitBinary, bundlePath string, a workerprotocol.Artifact, values ...Limits) error {
	if !filepath.IsAbs(bundlePath) || filepath.Clean(bundlePath) != bundlePath {
		return ErrCustody
	}
	// Open each ancestor without following symlinks, but do not require a private
	// source parent: the bundle itself must be a private single-link regular file.
	parent, err := openSourceParent(filepath.Dir(bundlePath))
	if err != nil {
		return ErrCustody
	}
	defer parent.Close()
	source, err := openFileAt(parent, filepath.Base(bundlePath), uint32(os.Geteuid()), false)
	if err != nil {
		return ErrCustody
	}
	defer source.Close()
	return VerifyBundleFile(ctx, gitBinary, source, a, values...)
}

// VerifyBundleFile borrows an already opened regular file. It never opens its
// name, closes it, or changes its offset. A bounded private snapshot made with
// ReadAt is the only input to the independent verifier.
func VerifyBundleFile(ctx context.Context, gitBinary string, source *os.File, a workerprotocol.Artifact, values ...Limits) error {
	l, err := limitsFor(values)
	if err != nil || ctx == nil || source == nil || !trustedGit(gitBinary) || !validArtifact(a) {
		return ErrCustody
	}
	info, err := source.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != a.Size {
		return ErrCustody
	}
	ctx, cancel := context.WithTimeout(ctx, l.Timeout)
	defer cancel()
	root, err := os.MkdirTemp("", "controller-bundle-verify-")
	if err != nil {
		return ErrCustody
	}
	defer os.RemoveAll(root)
	dir, err := openDirectory(root, uint32(os.Geteuid()))
	if err != nil {
		return ErrCustody
	}
	defer dir.Close()
	copied, err := openFileAt(dir, "artifact.bundle", uint32(os.Geteuid()), true)
	if err != nil {
		return ErrCustody
	}
	n, err := io.Copy(copied, &checkedReader{ctx: ctx, r: io.NewSectionReader(source, 0, a.Size+1)})
	ce := copied.Close()
	if err != nil || ce != nil || n != a.Size {
		return ErrCustody
	}
	copied, err = openFileAt(dir, "artifact.bundle", uint32(os.Geteuid()), false)
	if err != nil {
		return ErrCustody
	}
	err = inspectBundle(ctx, copied, a, l)
	copied.Close()
	if err != nil {
		return ErrCustody
	}
	store := &Store{root: root, gitBinary: gitBinary, owner: uint32(os.Geteuid()), limits: l}
	return store.importBare(ctx, dir, "repo.pending", "artifact.bundle", a)
}
func openSourceParent(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, ErrCustody
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrCustody
	}
	if path != "/" {
		for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
			next, e := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			unix.Close(fd)
			if e != nil {
				return nil, ErrCustody
			}
			fd = next
		}
	}
	return os.NewFile(uintptr(fd), path), nil
}
