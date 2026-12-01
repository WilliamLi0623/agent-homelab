//go:build linux

package workerartifact

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type limitWriter struct {
	w   io.Writer
	n   int64
	max int64
}

func (w *limitWriter) Write(b []byte) (int, error) {
	if int64(len(b)) > w.max-w.n {
		return 0, ErrStorage
	}
	n, e := w.w.Write(b)
	w.n += int64(n)
	return n, e
}
func isolatedCommand(ctx context.Context, gitBinary string, dir *os.File, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, gitBinary, args...)
	// Go changes cwd before remapping inherited descriptors. Git then retains
	// the pinned cwd and descriptor 3, independent of any root path rebinding.
	cmd.Dir = fmt.Sprintf("/proc/self/fd/%d", dir.Fd())
	cmd.ExtraFiles = []*os.File{dir}
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/proc/self/fd/3", "TMPDIR=/proc/self/fd/3", "LANG=C", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_CONFIG_COUNT=3", "GIT_CONFIG_KEY_0=core.hooksPath", "GIT_CONFIG_VALUE_0=/dev/null", "GIT_CONFIG_KEY_1=protocol.allow", "GIT_CONFIG_VALUE_1=never", "GIT_CONFIG_KEY_2=pack.threads", "GIT_CONFIG_VALUE_2=1"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return unix.Kill(-cmd.Process.Pid, unix.SIGKILL)
	}
	cmd.WaitDelay = time.Second
	return cmd
}

// Export copies only bounded regular Git object files into a new isolated bare
// store. It never loads workspace config/refs/hooks/alternates. The fixed result
// OID supplies the only export ref; later workspace ref movement has no effect.
func (s *Storage) Export(ctx context.Context, gitBinary, workspace string, a workerprotocol.Artifact) (workerprotocol.Artifact, error) {
	bad := func() (workerprotocol.Artifact, error) { return workerprotocol.Artifact{}, ErrStorage }
	if workspace != s.workspace || !filepath.IsAbs(gitBinary) || !workerprotocol.ValidObjectID(a.Base, a.ObjectFormat) || !workerprotocol.ValidObjectID(a.Result, a.ObjectFormat) || !strings.HasPrefix(a.Ref, "refs/heads/") {
		return bad()
	}
	probe := a
	probe.Size = 1
	probe.SHA256 = strings.Repeat("a", 64)
	if probe.Validate() != nil {
		return bad()
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if unix.Mkdirat(int(s.root.Fd()), "export.pending", 0700) != nil {
		return bad()
	}
	stageFD, e := unix.Openat(int(s.root.Fd()), "export.pending", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if e != nil {
		return bad()
	}
	stage := os.NewFile(uintptr(stageFD), "export-directory")
	defer stage.Close()
	cmd := isolatedCommand(ctx, gitBinary, stage, "init", "--bare", "--template=", "--object-format="+a.ObjectFormat, ".")
	if cmd.Run() != nil {
		return bad()
	}
	objects, e := directory(filepath.Join(workspace, ".git", "objects"))
	if e != nil {
		return bad()
	}
	defer objects.Close()
	count := 0
	size := int64(0)
	destFD, e := unix.Openat(stageFD, "objects", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if e != nil {
		return bad()
	}
	dest := os.NewFile(uintptr(destFD), "export-objects")
	defer dest.Close()
	if copyObjects(ctx, objects, dest, "", &count, &size) != nil {
		return bad()
	}
	for _, args := range [][]string{{"cat-file", "-e", a.Base + "^{commit}"}, {"cat-file", "-e", a.Result + "^{commit}"}, {"merge-base", "--is-ancestor", a.Base, a.Result}, {"fsck", "--full", "--strict"}, {"update-ref", a.Ref, a.Result}} {
		cmd = isolatedCommand(ctx, gitBinary, stage, args...)
		if cmd.Run() != nil {
			return bad()
		}
	}
	if privatize(stage) != nil {
		return bad()
	}
	fd, e := unix.Openat(int(s.root.Fd()), "bundle.pending", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if e != nil {
		return bad()
	}
	f := os.NewFile(uintptr(fd), "bundle-pending")
	h := sha256.New()
	writer := &limitWriter{w: io.MultiWriter(f, h), max: workerprotocol.MaxBundleSize}
	cmd = isolatedCommand(ctx, gitBinary, stage, "bundle", "create", "-", a.Ref)
	cmd.Stdout = writer
	e = cmd.Run()
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e != nil || closeErr != nil || writer.n == 0 {
		return bad()
	}
	a.Size = writer.n
	a.SHA256 = hex.EncodeToString(h.Sum(nil))
	pending, e := s.open("bundle.pending")
	if e != nil {
		return bad()
	}
	e = controllercustody.VerifyBundleFile(ctx, gitBinary, pending, a)
	pending.Close()
	if e != nil {
		return bad()
	}
	if unix.Renameat2(int(s.root.Fd()), "bundle.pending", int(s.root.Fd()), "bundle-"+a.SHA256+".bundle", unix.RENAME_NOREPLACE) != nil || s.root.Sync() != nil {
		return bad()
	}
	return a, nil
}

func copyObjects(ctx context.Context, source, dest *os.File, prefix string, count *int, total *int64) error {
	for {
		entries, readErr := source.ReadDir(128)
		if readErr != nil && readErr != io.EOF {
			return ErrStorage
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return ErrStorage
			}
			*count++
			if *count > 65536 {
				return ErrStorage
			}
			name := entry.Name()
			if entry.IsDir() {
				if prefix != "" || (name != "pack" && name != "info" && !hexText(name, 2)) {
					return ErrStorage
				}
				fd, e := unix.Openat(int(source.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
				if e != nil {
					return ErrStorage
				}
				child := os.NewFile(uintptr(fd), "object-directory")
				if e = unix.Mkdirat(int(dest.Fd()), name, 0700); e != nil && e != unix.EEXIST {
					child.Close()
					return ErrStorage
				}
				targetFD, openErr := unix.Openat(int(dest.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
				if openErr != nil {
					child.Close()
					return ErrStorage
				}
				target := os.NewFile(uintptr(targetFD), "export-object-directory")
				e = copyObjects(ctx, child, target, name+"/", count, total)
				target.Close()
				child.Close()
				if e != nil {
					return e
				}
				continue
			}
			if prefix == "info/" && (name == "commit-graph" || name == "packs") {
				// Derived maintenance hints are unnecessary for an independent
				// export. Inspect the entry without following it, then omit it;
				// no metadata bytes or pathname are supplied to Git.
				var st unix.Stat_t
				if unix.Fstatat(int(source.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
					return ErrStorage
				}
				continue
			}
			if prefix == "" || prefix == "info/" {
				return ErrStorage
			}
			valid := false
			if prefix == "pack/" {
				for _, suffix := range []string{".pack", ".idx", ".rev"} {
					if strings.HasPrefix(name, "pack-") && strings.HasSuffix(name, suffix) {
						oid := strings.TrimSuffix(strings.TrimPrefix(name, "pack-"), suffix)
						valid = hexText(oid, 40) || hexText(oid, 64)
					}
				}
			} else {
				valid = hexText(name, 38) || hexText(name, 62)
			}
			if !valid {
				return ErrStorage
			}
			fd, e := unix.Openat(int(source.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
			if e != nil {
				return ErrStorage
			}
			f := os.NewFile(uintptr(fd), "object-input")
			var before, after unix.Stat_t
			if unix.Fstat(fd, &before) != nil || before.Mode&unix.S_IFMT != unix.S_IFREG || before.Nlink != 1 || before.Size < 0 || before.Size > (256<<20)-*total {
				f.Close()
				return ErrStorage
			}
			outFD, e := unix.Openat(int(dest.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
			if e != nil {
				f.Close()
				return ErrStorage
			}
			out := os.NewFile(uintptr(outFD), "export-object")
			n, e := io.Copy(out, io.LimitReader(f, before.Size+1))
			ce := out.Close()
			statErr := unix.Fstat(fd, &after)
			f.Close()
			if e != nil || ce != nil || n != before.Size || statErr != nil || before.Size != after.Size || before.Mtim != after.Mtim || before.Ctim != after.Ctim || after.Nlink != 1 {
				return ErrStorage
			}
			*total += n
		}
		if readErr == io.EOF {
			return nil
		}
	}
}

func privatize(dir *os.File) error {
	if unix.Fchmod(int(dir.Fd()), 0700) != nil {
		return ErrStorage
	}
	entries, e := dir.ReadDir(-1)
	if e != nil {
		return ErrStorage
	}
	for _, entry := range entries {
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
		if entry.IsDir() {
			flags |= unix.O_DIRECTORY
		}
		fd, e := unix.Openat(int(dir.Fd()), entry.Name(), flags, 0)
		if e != nil {
			return ErrStorage
		}
		f := os.NewFile(uintptr(fd), "private-export-entry")
		if entry.IsDir() {
			e = privatize(f)
		} else {
			var st unix.Stat_t
			if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
				e = ErrStorage
			} else {
				e = unix.Fchmod(fd, 0600)
			}
		}
		f.Close()
		if e != nil {
			return ErrStorage
		}
	}
	return nil
}
func hexText(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if (c < 'a' || c > 'f') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}
