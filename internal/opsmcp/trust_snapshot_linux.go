//go:build linux

package opsmcp

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"syscall"
)

type sshSnapshot struct {
	dir   *os.File
	path  string
	trust sshTrust
	pins  trustBundle
}

func newSSHSnapshot(trust sshTrust) (*sshSnapshot, error) {
	// Validate the complete temporary ancestry before creating anything.
	parent, err := openTrustDirectory(os.TempDir())
	if err != nil {
		return nil, &ConfigError{"ssh_snapshot"}
	}
	parent.Close()
	path, err := os.MkdirTemp(os.TempDir(), "homelab-ops-ssh-")
	if err != nil {
		return nil, &ConfigError{"ssh_snapshot"}
	}
	dir, err := openTrustPath(path, true)
	if err != nil {
		// Remove only the empty directory created by this call, never recurse.
		_ = os.Remove(path)
		return nil, &ConfigError{"ssh_snapshot"}
	}
	s, err := writeSSHSnapshot(dir, path, trust)
	if err != nil {
		return nil, err
	}
	if err := s.pins.validate(); err != nil {
		_ = s.close()
		return nil, err
	}
	return s, nil
}

// dir is a newly created, validated private directory; ownership transfers here.
func writeSSHSnapshot(dir *os.File, path string, trust sshTrust) (*sshSnapshot, error) {
	s := &sshSnapshot{dir: dir, path: path, trust: sshTrust{login: trust.login}}
	failed := true
	defer func() {
		if failed {
			_ = s.close()
		}
	}()
	for _, file := range []struct {
		name string
		data []byte
		dest *string
	}{{"known_hosts", trust.knownBytes, &s.trust.knownHosts}, {"identity", trust.identityBytes, &s.trust.identity}} {
		if len(file.data) == 0 {
			return nil, &ConfigError{"ssh_snapshot"}
		}
		fd, err := syscall.Openat(int(dir.Fd()), file.name, syscall.O_RDWR|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
		if err != nil {
			return nil, &ConfigError{"ssh_snapshot"}
		}
		f := os.NewFile(uintptr(fd), file.name)
		_, writeErr := f.Write(file.data)
		_, seekErr := f.Seek(0, 0)
		*file.dest = filepath.Join(path, file.name)
		_, pin, pinErr := pinTrustHandle(f, *file.dest, "ssh_snapshot", false)
		closeErr := f.Close()
		if writeErr != nil || seekErr != nil || pinErr != nil || closeErr != nil || pin.digest != sha256.Sum256(file.data) {
			return nil, &ConfigError{"ssh_snapshot"}
		}
		s.pins.inputs = append(s.pins.inputs, pin)
	}
	_, pin, err := pinTrustHandle(dir, path, "ssh_snapshot", true)
	if err != nil {
		return nil, err
	}
	s.pins.inputs = append(s.pins.inputs, pin)
	failed = false
	return s, nil
}

func (s *sshSnapshot) close() error {
	if s == nil || s.dir == nil {
		return nil
	}
	failed := false
	// Unlink only our two names relative to the retained directory handle.
	// Never traverse a replacement path or recursively remove its contents.
	for _, name := range []string{"identity", "known_hosts"} {
		if err := syscall.Unlinkat(int(s.dir.Fd()), name); err != nil && err != syscall.ENOENT {
			failed = true
		}
	}
	info, statErr := s.dir.Stat()
	current, pathErr := os.Lstat(s.path)
	if statErr != nil || pathErr != nil || !os.SameFile(info, current) {
		failed = true
	} else if err := os.Remove(s.path); err != nil {
		failed = true
	}
	if s.dir.Close() != nil {
		failed = true
	}
	s.dir = nil
	if failed {
		return &ConfigError{"ssh_snapshot"}
	}
	return nil
}
