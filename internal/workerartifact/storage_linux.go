//go:build linux

// Package workerartifact retains worker control intents and immutable exports.
// It does not certify process quiescence or provide Controller-side custody.
package workerartifact

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"path/filepath"
	"strings"
)

var ErrStorage = errors.New("worker artifact unavailable")
var ErrMissing = errors.New("worker artifact missing")

type Storage struct {
	root      *os.File
	workspace string
}

func directory(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, ErrStorage
	}
	fd, e := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if e != nil {
		return nil, ErrStorage
	}
	if path != "/" {
		for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
			next, err := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			unix.Close(fd)
			if err != nil {
				return nil, ErrStorage
			}
			fd = next
		}
	}
	return os.NewFile(uintptr(fd), "private-directory"), nil
}

// Open holds an exclusive process lock for the lifetime of the control server.
// The caller creates the private root before startup; no workspace path is used
// to supply or recover control state.
func Open(root, workspace string) (*Storage, error) {
	if root == "/" || workspace == "/" || !filepath.IsAbs(workspace) || filepath.Clean(workspace) != workspace || root == workspace || strings.HasPrefix(root, workspace+"/") || strings.HasPrefix(workspace, root+"/") {
		return nil, ErrStorage
	}
	f, e := directory(root)
	if e != nil {
		return nil, e
	}
	var st unix.Stat_t
	if unix.Fstat(int(f.Fd()), &st) != nil || st.Mode&07777 != 0700 || st.Uid != uint32(os.Geteuid()) || unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		f.Close()
		return nil, ErrStorage
	}
	return &Storage{root: f, workspace: workspace}, nil
}
func (s *Storage) Close() error {
	if s == nil || s.root == nil {
		return nil
	}
	return s.root.Close()
}
func nameOK(name string) bool {
	if name == "" || len(name) > 180 || name == "." || name == ".." {
		return false
	}
	for _, c := range name {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '.' {
			return false
		}
	}
	return true
}
func (s *Storage) open(name string) (*os.File, error) {
	if !nameOK(name) {
		return nil, ErrStorage
	}
	fd, e := unix.Openat(int(s.root.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if e == unix.ENOENT {
		return nil, ErrMissing
	}
	if e != nil {
		return nil, ErrStorage
	}
	f := os.NewFile(uintptr(fd), "control-record")
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&07777 != 0600 || st.Nlink != 1 || st.Uid != uint32(os.Geteuid()) {
		f.Close()
		return nil, ErrStorage
	}
	return f, nil
}
func (s *Storage) Read(name string, max int64) ([]byte, error) {
	if max < 0 || max > 1<<20 {
		return nil, ErrStorage
	}
	f, e := s.open(name)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, max+1))
	if e != nil || int64(len(b)) > max || f.Sync() != nil || s.root.Sync() != nil {
		return nil, ErrStorage
	}
	return b, nil
}
func (s *Storage) Names() ([]string, error) {
	fd, e := unix.Openat(int(s.root.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if e != nil {
		return nil, ErrStorage
	}
	f := os.NewFile(uintptr(fd), "control-directory")
	defer f.Close()
	names, e := f.Readdirnames(20001)
	if e != nil && e != io.EOF || len(names) > 20000 {
		return nil, ErrStorage
	}
	return names, nil
}
func (s *Storage) Create(name string, b []byte) error {
	if !nameOK(name) || len(b) > 1<<20 {
		return ErrStorage
	}
	pending := name + ".pending"
	fd, e := unix.Openat(int(s.root.Fd()), pending, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if e != nil {
		return ErrStorage
	}
	f := os.NewFile(uintptr(fd), "pending-record")
	n, e := f.Write(b)
	if e == nil && n == len(b) {
		e = f.Sync()
	} else {
		e = ErrStorage
	}
	ce := f.Close()
	if e != nil || ce != nil {
		return ErrStorage
	}
	if unix.Renameat2(int(s.root.Fd()), pending, int(s.root.Fd()), name, unix.RENAME_NOREPLACE) != nil || s.root.Sync() != nil {
		return ErrStorage
	}
	return nil
}

// ReadOwnedFile reads deployment configuration through no-follow descriptors.
// Ownership is explicit; production policy loading passes root UID zero.
func ReadOwnedFile(path string, uid uint32, max int64) ([]byte, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, ErrStorage
	}
	dir, e := directory(filepath.Dir(path))
	if e != nil {
		return nil, e
	}
	defer dir.Close()
	fd, e := unix.Openat(int(dir.Fd()), filepath.Base(path), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if e != nil {
		return nil, ErrStorage
	}
	f := os.NewFile(uintptr(fd), "private-policy")
	defer f.Close()
	var before, after unix.Stat_t
	if unix.Fstat(fd, &before) != nil || before.Mode&unix.S_IFMT != unix.S_IFREG || before.Mode&07777 != 0600 || before.Uid != uid || before.Nlink != 1 || before.Size < 1 || before.Size > max {
		return nil, ErrStorage
	}
	b, e := io.ReadAll(io.LimitReader(f, max+1))
	if e != nil || int64(len(b)) != before.Size || unix.Fstat(fd, &after) != nil || before.Ino != after.Ino || before.Size != after.Size || before.Mode != after.Mode || before.Nlink != after.Nlink || before.Uid != after.Uid || before.Mtim != after.Mtim || before.Ctim != after.Ctim {
		return nil, ErrStorage
	}
	return b, nil
}

// Bundle opens retained bytes only; it never runs Git or regenerates artifacts.
func (s *Storage) Bundle(digest string, size int64) (*os.File, error) {
	if len(digest) != 64 || size < 1 || size > 64<<20 {
		return nil, ErrStorage
	}
	for _, c := range digest {
		if (c < 'a' || c > 'f') && (c < '0' || c > '9') {
			return nil, ErrStorage
		}
	}
	f, e := s.open("bundle-" + digest + ".bundle")
	if e != nil {
		return nil, e
	}
	st, e := f.Stat()
	if e != nil || st.Size() != size {
		f.Close()
		return nil, ErrStorage
	}
	h := sha256.New()
	n, e := io.Copy(h, io.LimitReader(f, size+1))
	if e != nil || n != size || hex.EncodeToString(h.Sum(nil)) != digest {
		f.Close()
		return nil, ErrStorage
	}
	if _, e = f.Seek(0, io.SeekStart); e != nil || f.Sync() != nil || s.root.Sync() != nil {
		f.Close()
		return nil, ErrStorage
	}
	return f, nil
}
