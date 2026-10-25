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
	if path != "/" {
		for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
			next, e := syscall.Openat(fd, part, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
			syscall.Close(fd)
			if e != nil {
				return nil, ErrInvalidArguments
			}
			fd = next
		}
	}
	return os.NewFile(uintptr(fd), path), nil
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
