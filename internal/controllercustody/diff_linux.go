//go:build linux

package controllercustody

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"golang.org/x/sys/unix"
)

const defaultMaxDiffBytes = 64 << 10

// ReadDiff verifies the retained custody receipt for (spec, binding, revision)
// and computes a bounded git diff --stat and patch from BaseCommit to the
// sealed result commit inside the retained bare repository.
func (s *Store) ReadDiff(ctx context.Context, spec workerprotocol.Spec, binding workerprotocol.Binding, revision int64, maxDiffBytes int) (AttemptDiff, error) {
	if s == nil {
		return AttemptDiff{}, ErrCustody
	}
	if maxDiffBytes <= 0 || maxDiffBytes > defaultMaxDiffBytes {
		maxDiffBytes = defaultMaxDiffBytes
	}
	key, _, err := requestKey(spec, binding, revision)
	if err != nil {
		return AttemptDiff{}, ErrCustody
	}
	ctx, cancel, err := s.context(ctx)
	if err != nil {
		return AttemptDiff{}, ErrCustody
	}
	defer cancel()
	root, err := s.locked(ctx)
	if err != nil {
		return AttemptDiff{}, ErrCustody
	}
	defer root.Close()
	dir, err := openDirAt(root, key, s.owner)
	if err != nil {
		return AttemptDiff{}, err
	}
	defer dir.Close()
	receipt, err := s.readLocked(ctx, root, dir, spec, binding, revision, false)
	if err != nil {
		return AttemptDiff{}, err
	}
	revRange := spec.BaseCommit + ".." + receipt.Sealed.Artifact.Result
	stat, statTruncated, err := s.gitBounded(ctx, dir, "repo.git", 16<<10, "diff", "--stat", "--no-ext-diff", "--no-color", revRange)
	if err != nil {
		return AttemptDiff{}, err
	}
	diffText, truncated, err := s.gitBounded(ctx, dir, "repo.git", maxDiffBytes, "diff", "--no-ext-diff", "--no-color", revRange)
	if err != nil {
		return AttemptDiff{}, err
	}
	return AttemptDiff{
		Branch:     spec.Branch,
		BaseCommit: spec.BaseCommit,
		CommitSHA:  receipt.Sealed.Artifact.Result,
		Stat:       stat,
		Diff:       diffText,
		Truncated:  truncated || statTruncated,
	}, nil
}

type boundedCapture struct {
	mu       sync.Mutex
	b        bytes.Buffer
	limit    int
	overflow bool
	cancel   context.CancelFunc
}

func (w *boundedCapture) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	rem := w.limit - w.b.Len()
	if rem <= 0 {
		if !w.overflow {
			w.overflow = true
			w.cancel()
		}
		return len(p), nil
	}
	if len(p) > rem {
		_, _ = w.b.Write(p[:rem])
		w.overflow = true
		w.cancel()
		return len(p), nil
	}
	return w.b.Write(p)
}

func (s *Store) gitBounded(ctx context.Context, dir *os.File, repo string, maxBytes int, args ...string) (string, bool, error) {
	cmdCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	prefix := []string{"-c", "protocol.allow=never", "-c", "core.hooksPath=/dev/null", "-c", "core.useReplaceRefs=false", "-c", "pack.threads=1", "-c", "pack.windowMemory=16m", "-c", "core.deltaBaseCacheLimit=16m", "-c", "core.packedGitLimit=64m", "-c", "pack.writeReverseIndex=false", "--git-dir=" + repo}
	command := exec.CommandContext(cmdCtx, s.gitBinary, append(prefix, args...)...)
	command.Dir = "/proc/self/fd/" + strconv.FormatUint(uint64(dir.Fd()), 10)
	command.ExtraFiles = []*os.File{dir}
	command.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C", "HOME=/proc/self/fd/3", "XDG_CONFIG_HOME=/proc/self/fd/3", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_ATTR_NOSYSTEM=1"}
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		if command.Process == nil {
			return os.ErrProcessDone
		}
		return unix.Kill(-command.Process.Pid, unix.SIGKILL)
	}
	command.WaitDelay = 500 * time.Millisecond
	stdout := &boundedCapture{limit: maxBytes, cancel: cancel}
	stderr := &limitedOutput{cancel: cancel}
	command.Stdout = stdout
	command.Stderr = stderr
	err := command.Run()
	if command.Process != nil {
		_ = unix.Kill(-command.Process.Pid, unix.SIGKILL)
	}
	if stderr.overflow {
		return "", false, ErrCustody
	}
	if stdout.overflow && ctx.Err() == nil {
		return stdout.b.String(), true, nil
	}
	if err != nil {
		return "", false, ErrCustody
	}
	return stdout.b.String(), false, nil
}
