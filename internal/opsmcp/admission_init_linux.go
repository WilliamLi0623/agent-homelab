//go:build linux

package opsmcp

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Bootstrap requires a service-owned private directory. Walk every component
// without symlinks and pin the final directory for the entire installation.
// Ancestor ownership/trust for deployment inputs remains X1's separate gate.
func openInitializationDirectory(path string) (*os.File, string, error) {
	fd, err := syscall.Open("/", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, "", err
	}
	for _, part := range strings.Split(strings.TrimPrefix(filepath.Dir(path), "/"), "/") {
		if part == "" {
			continue
		}
		next, err := syscall.Openat(fd, part, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		syscall.Close(fd)
		if err != nil {
			return nil, "", err
		}
		fd = next
	}
	f := os.NewFile(uintptr(fd), "initialization-directory")
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || !initializationDirectoryStat(st) {
		f.Close()
		return nil, "", ErrInvalidArguments
	}
	return f, filepath.Join("/proc/self/fd", strconv.Itoa(fd), filepath.Base(path)), nil
}

func initializationDirectoryStat(st syscall.Stat_t) bool {
	return st.Mode&syscall.S_IFMT == syscall.S_IFDIR && st.Mode&07777 == 0700 && st.Uid == uint32(os.Geteuid())
}
