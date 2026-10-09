//go:build linux

package sessionadmission

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// AcquireInstanceLock acquires the fixed Controller lock before opening its
// database for writes. The descriptor is retained until process exit: there
// is deliberately no Close or Unlock API. This alone is not PVE settlement
// evidence or an E5 capability.
func AcquireInstanceLock(databasePath string) (*InstanceLock, error) {
	if databasePath == "" || strings.HasPrefix(databasePath, "file:") || databasePath == ":memory:" {
		return nil, errors.New("instance lock requires a filesystem database")
	}
	absolute, err := filepath.Abs(databasePath)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(absolute); resolveErr == nil {
		absolute = resolved
	} else if !errors.Is(resolveErr, os.ErrNotExist) {
		return nil, fmt.Errorf("resolve database target: %w", resolveErr)
	} else if info, statErr := os.Lstat(absolute); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("instance lock cannot resolve database symlink")
	}
	directory, err := filepath.EvalSymlinks(filepath.Dir(absolute))
	if err != nil {
		return nil, fmt.Errorf("resolve database directory: %w", err)
	}
	path := filepath.Join(directory, "controller.lock")
	file, err := lockRegularInstanceFile(path)
	if err != nil {
		return nil, err
	}
	// A separate fixed side file can be bypassed through a hard link or bind
	// alias to the database in another directory. Also retain a flock on the
	// database inode. The fixed side lock is already held before this write
	// open; existing database bytes are never truncated or changed.
	databasePath = filepath.Join(directory, filepath.Base(absolute))
	databaseFile, err := lockRegularInstanceFile(databasePath)
	if err != nil {
		file.Close()
		return nil, err
	}
	lock := &InstanceLock{file: file, databaseFile: databaseFile, databasePath: databasePath, registry: NewRegistry()}
	lifetimeLocks.Lock()
	lifetimeLocks.held = append(lifetimeLocks.held, lock)
	lifetimeLocks.Unlock()
	return lock, nil
}

func lockRegularInstanceFile(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, fmt.Errorf("open Controller instance lock: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		file.Close()
		return nil, fmt.Errorf("inspect Controller instance lock: %w", err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		file.Close()
		return nil, errors.New("Controller instance lock must be a regular file")
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, ErrInstanceBusy
		}
		return nil, fmt.Errorf("acquire Controller instance lock: %w", err)
	}
	return file, nil
}
