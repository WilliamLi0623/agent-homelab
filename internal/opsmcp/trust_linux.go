//go:build linux

package opsmcp

import (
	"os"
	"strings"
	"syscall"
)

// Open every component relative to a directory descriptor: no leaf or ancestor
// symlinks, FIFO blocking, or race between an lstat check and a following open.
func openTrustDirectory(path string) (*os.File, error) {
	if path != "/" && !literalTrustPath(path) {
		return nil, ErrInvalidArguments
	}
	fd, err := syscall.Open("/", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrInvalidArguments
	}
	var parts []string
	if path != "/" {
		parts = strings.Split(strings.TrimPrefix(path, "/"), "/")
	}
	return walkTrustDirectory(fd, parts)
}

// Takes ownership of fd, including on failure. Production always starts at /;
// testing this walker from an isolated directory needs no host ownership changes.
func walkTrustDirectory(fd int, parts []string) (*os.File, error) {
	for {
		var st syscall.Stat_t
		if syscall.Fstat(fd, &st) != nil || !trustedDirectoryStat(st) {
			syscall.Close(fd)
			return nil, ErrInvalidArguments
		}
		if len(parts) == 0 {
			return os.NewFile(uintptr(fd), "trust-directory"), nil
		}
		part := parts[0]
		parts = parts[1:]
		if part == "" || part == "." || part == ".." || strings.Contains(part, "/") {
			syscall.Close(fd)
			return nil, ErrInvalidArguments
		}
		next, err := syscall.Openat(fd, part, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		syscall.Close(fd)
		if err != nil {
			return nil, ErrInvalidArguments
		}
		fd = next
	}
}

func trustedDirectoryStat(st syscall.Stat_t) bool {
	// Sticky directories permit traversal only when their owner is trusted.
	// The next component must also have a trusted owner, so an untrusted user
	// cannot rename it even in a shared temporary directory.
	return st.Mode&syscall.S_IFMT == syscall.S_IFDIR &&
		(st.Uid == 0 || st.Uid == uint32(os.Geteuid())) &&
		(st.Mode&0022 == 0 || st.Mode&syscall.S_ISVTX != 0)
}

func sameTrustMetadata(a, b os.FileInfo) bool {
	x, xok := a.Sys().(*syscall.Stat_t)
	y, yok := b.Sys().(*syscall.Stat_t)
	return xok && yok && os.SameFile(a, b) && x.Uid == y.Uid && x.Gid == y.Gid &&
		x.Mode == y.Mode && x.Nlink == y.Nlink && x.Size == y.Size && x.Mtim == y.Mtim && x.Ctim == y.Ctim
}

func openTrustPath(path string, directory bool) (*os.File, error) {
	if !literalTrustPath(path) {
		return nil, ErrInvalidArguments
	}
	cut := strings.LastIndexByte(path, '/')
	parent := path[:cut]
	if parent == "" {
		parent = "/"
	}
	d, err := openTrustDirectory(parent)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	flags := syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
	if directory {
		flags |= syscall.O_DIRECTORY
	}
	fd, err := syscall.Openat(int(d.Fd()), path[cut+1:], flags, 0)
	if err != nil {
		return nil, ErrInvalidArguments
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, ErrInvalidArguments
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	mode := os.FileMode(0600)
	if directory {
		mode = 0700
	}
	if !ok || (stat.Uid != 0 && stat.Uid != uint32(os.Geteuid())) || info.Mode().Perm() != mode || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 ||
		(directory && !info.IsDir()) || (!directory && (!info.Mode().IsRegular() || stat.Nlink != 1)) {
		f.Close()
		return nil, ErrInvalidArguments
	}
	return f, nil
}
