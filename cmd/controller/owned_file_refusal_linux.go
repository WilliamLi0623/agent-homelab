//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ownedFileRefusalReason names which owned-file check a file failed after
// workerartifact.ReadOwnedFile refused it. It only explains a refusal that
// already happened; the decision stays with ReadOwnedFile. The reason is a
// fixed phrase (plus the expected owner uid), never a path or file content.
func ownedFileRefusalReason(path string, ownerUID uint32, max int64) string {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "path must be absolute and clean"
	}
	parent := "/"
	for _, part := range strings.Split(strings.TrimPrefix(filepath.Dir(path), "/"), "/") {
		if part == "" {
			continue
		}
		parent = filepath.Join(parent, part)
		var st syscall.Stat_t
		if err := syscall.Lstat(parent, &st); err != nil {
			if errors.Is(err, syscall.ENOENT) {
				return "a parent directory is missing"
			}
			return "a parent directory cannot be inspected"
		}
		switch st.Mode & syscall.S_IFMT {
		case syscall.S_IFLNK:
			return "a parent directory is a symlink"
		case syscall.S_IFDIR:
		default:
			return "a parent path component is not a directory"
		}
	}
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return "file is missing"
		}
		return "file cannot be inspected (check parent directory permissions)"
	}
	switch {
	case st.Mode&syscall.S_IFMT == syscall.S_IFLNK:
		return "final path component is a symlink"
	case st.Mode&syscall.S_IFMT != syscall.S_IFREG:
		return "not a regular file"
	case st.Uid != ownerUID:
		return fmt.Sprintf("owner must be uid %d", ownerUID)
	case st.Mode&07777 != 0o600:
		return "mode must be exactly 0600 (no group/other access, no setuid/setgid/sticky)"
	case st.Nlink != 1:
		return "must have exactly one link (no hard links)"
	case st.Size < 1 || st.Size > max:
		return fmt.Sprintf("size must be 1 byte to %d KiB", max>>10)
	}
	if f, err := os.Open(path); err != nil {
		return "file cannot be opened (check permissions)"
	} else {
		f.Close()
	}
	return "file changed while it was read"
}
