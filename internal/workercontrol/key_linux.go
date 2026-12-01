//go:build linux

package workercontrol

import (
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// LoadSigner reads exactly 32 provisioned random bytes from an explicitly owned
// regular 0600 file with one link. The absolute, canonical path is walked using
// directory descriptors with O_NOFOLLOW on every component, including the leaf.
// Production callers must pass expectedUID=0; tests may use their own UID.
// File-path and operating-system errors are never returned to the caller.
func LoadSigner(privateKeyFile string, expectedUID uint32, keyID string) (*Signer, error) {
	if !validID(keyID) || len(privateKeyFile) > 4096 || !filepath.IsAbs(privateKeyFile) || filepath.Clean(privateKeyFile) != privateKeyFile || privateKeyFile == "/" {
		return nil, ErrKey
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrKey
	}
	parts := strings.Split(strings.TrimPrefix(privateKeyFile, "/"), "/")
	for _, component := range parts[:len(parts)-1] {
		next, openErr := unix.Openat(fd, component, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(fd)
		if openErr != nil {
			return nil, ErrKey
		}
		fd = next
	}
	keyFD, err := unix.Openat(fd, parts[len(parts)-1], unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	_ = unix.Close(fd)
	if err != nil {
		return nil, ErrKey
	}
	f := os.NewFile(uintptr(keyFD), "worker-control-key")
	defer f.Close()
	var before unix.Stat_t
	if unix.Fstat(keyFD, &before) != nil || !privateKeyStat(before, expectedUID) {
		return nil, ErrKey
	}
	// The extra byte detects growth without ever reading an unbounded file.
	key, err := io.ReadAll(io.LimitReader(f, keyBytes+1))
	defer clear(key)
	var after unix.Stat_t
	if err != nil || len(key) != keyBytes || unix.Fstat(keyFD, &after) != nil || !privateKeyStat(after, expectedUID) || !sameKeyStat(before, after) {
		return nil, ErrKey
	}
	return NewSigner(keyID, key)
}

func privateKeyStat(st unix.Stat_t, uid uint32) bool {
	return st.Mode&unix.S_IFMT == unix.S_IFREG && st.Mode&07777 == 0600 && st.Nlink == 1 && st.Uid == uid && st.Size == keyBytes
}

func sameKeyStat(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Mode == b.Mode && a.Uid == b.Uid && a.Gid == b.Gid && a.Nlink == b.Nlink && a.Size == b.Size && a.Mtim == b.Mtim && a.Ctim == b.Ctim
}
