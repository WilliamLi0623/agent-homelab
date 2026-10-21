//go:build linux

package opsmcp

import (
	"os"
	"syscall"
)

func openLocked(path string) (*os.File, error) {
	return openLock(path, 0)
}
func createLocked(path string) (*os.File, error) {
	return openLock(path, syscall.O_CREAT|syscall.O_EXCL)
}
func openLock(path string, flags int) (*os.File, error) {
	fd, err := syscall.Open(path, flags|syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	if err = syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	if _, _, err = lockIdentity(f); err == nil {
		err = sameLockPath(f)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
func sameLockPath(f *os.File) error {
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	named, err := os.Lstat(f.Name())
	if err != nil || !os.SameFile(opened, named) {
		return ErrOutcomeUncertain
	}
	return nil
}
func lockIdentity(f *os.File) (uint64, uint64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, 0, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || stat.Nlink != 1 {
		return 0, 0, ErrOutcomeUncertain
	}
	return uint64((*stat).Dev), stat.Ino, nil
}
func openJournal(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	if _, _, err = lockIdentity(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
